package web

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"goaler/internal/mcp"
	"goaler/internal/store"
	"goaler/internal/vault"
)

func newMCPWebHandler(t *testing.T, enableMCP bool) http.Handler {
	t.Helper()
	s, err := store.Open(filepath.Join(t.TempDir(), "goaler.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return NewHandler(
		s,
		WithPublicURL("https://goaler.example.com"),
		WithEnableMCP(enableMCP),
		WithKDFParams(vault.Params{Memory: 64, Time: 1, Threads: 1}),
	)
}

func TestWebMCPServerFlagOffReturns404(t *testing.T) {
	h := newMCPWebHandler(t, false)
	for _, tc := range []struct{ method, path string }{
		{"POST", "/mcp"},
		{"GET", "/.well-known/oauth-protected-resource"},
		{"GET", "/.well-known/oauth-authorization-server"},
		{"POST", "/oauth/register"},
		{"POST", "/oauth/token"},
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(tc.method, tc.path, nil))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("%s %s with enableMCP=false: expected 404, got %d", tc.method, tc.path, rec.Code)
		}
	}
}

func TestWebOAuthConsentFlowAndPATLifecycle(t *testing.T) {
	h := newMCPWebHandler(t, true)

	// Sign up alice.
	rec := postForm(t, h, "/signup", url.Values{
		"username": {"alice"},
		"password": {"alice-password-1"},
		"timezone": {"UTC"},
	})
	var sessionCookie *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == "goaler_session" {
			sessionCookie = c
		}
	}
	if sessionCookie == nil {
		t.Fatalf("expected session cookie after signup")
	}

	// Register an OAuth client via DCR.
	regRec := httptest.NewRecorder()
	regReq := httptest.NewRequest("POST", "/oauth/register", strings.NewReader(`{
		"client_name": "Claude",
		"redirect_uris": ["https://claude.ai/api/mcp/auth_callback"]
	}`))
	regReq.Header.Set("Content-Type", "application/json")
	h.ServeHTTP(regRec, regReq)
	if regRec.Code != http.StatusCreated {
		t.Fatalf("register status=%d body=%s", regRec.Code, regRec.Body.String())
	}
	var reg struct {
		ClientID string `json:"client_id"`
	}
	_ = json.Unmarshal(regRec.Body.Bytes(), &reg)

	verifier := "0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ-_"
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])

	authQuery := url.Values{
		"response_type":         {"code"},
		"client_id":             {reg.ClientID},
		"redirect_uri":          {"https://claude.ai/api/mcp/auth_callback"},
		"code_challenge":        {challenge},
		"code_challenge_method": {"S256"},
		"state":                 {"xyz123"},
		"scope":                 {"read write"},
		"resource":              {"https://goaler.example.com/mcp"},
	}
	authURL := "/oauth/authorize?" + authQuery.Encode()

	// 1. Unauthenticated visitor to /oauth/authorize is redirected to /login?next=...
	anonRec := httptest.NewRecorder()
	h.ServeHTTP(anonRec, httptest.NewRequest("GET", authURL, nil))
	if anonRec.Code != http.StatusSeeOther || !strings.HasPrefix(anonRec.Header().Get("Location"), "/login?next=") {
		t.Fatalf("expected redirect to /login?next=..., got %d %q", anonRec.Code, anonRec.Header().Get("Location"))
	}

	// 2. Signed-in user with MCP OFF sees "MCP is turned off" (403).
	offRec := httptest.NewRecorder()
	offReq := httptest.NewRequest("GET", authURL, nil)
	offReq.AddCookie(sessionCookie)
	h.ServeHTTP(offRec, offReq)
	if offRec.Code != http.StatusForbidden || !strings.Contains(offRec.Body.String(), "MCP is turned off") {
		t.Fatalf("expected 403 MCP turned off, got %d", offRec.Code)
	}

	// 3. User turns MCP ON in Settings.
	toggleRec := postForm(t, h, "/settings/mcp/toggle", url.Values{"enabled": {"1"}}, sessionCookie)
	if toggleRec.Code != http.StatusOK || !strings.Contains(toggleRec.Body.String(), "https://goaler.example.com/mcp") {
		t.Fatalf("expected settings page with MCP URL, got %d", toggleRec.Code)
	}

	// 4. Consent page now loads and relaxes CSP form-action to the registered callback origin.
	consentRec := httptest.NewRecorder()
	consentReq := httptest.NewRequest("GET", authURL, nil)
	consentReq.AddCookie(sessionCookie)
	h.ServeHTTP(consentRec, consentReq)
	if consentRec.Code != http.StatusOK || !strings.Contains(consentRec.Body.String(), "Connect Claude?") {
		t.Fatalf("expected consent page, got %d", consentRec.Code)
	}
	if csp := consentRec.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "https://claude.ai") {
		t.Fatalf("expected CSP form-action to include https://claude.ai, got %q", csp)
	}

	// 5. User approves with downgraded Read-only scope.
	approveForm := url.Values{
		"response_type":         {"code"},
		"client_id":             {reg.ClientID},
		"redirect_uri":          {"https://claude.ai/api/mcp/auth_callback"},
		"code_challenge":        {challenge},
		"code_challenge_method": {"S256"},
		"state":                 {"xyz123"},
		"resource":              {"https://goaler.example.com/mcp"},
		"requested_scope":       {"read write"},
		"scope":                 {"read"},
		"decision":              {"allow"},
	}
	appRec := postForm(t, h, "/oauth/authorize", approveForm, sessionCookie)
	if appRec.Code != http.StatusFound {
		t.Fatalf("expected 302 redirect on allow, got %d body=%s", appRec.Code, appRec.Body.String())
	}
	cb, err := url.Parse(appRec.Header().Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	if cb.Host != "claude.ai" || cb.Query().Get("state") != "xyz123" || cb.Query().Get("code") == "" {
		t.Fatalf("unexpected callback URL: %q", cb.String())
	}

	// 6. Exchange code at /oauth/token -> gets downgraded "read" scope!
	tokRec := httptest.NewRecorder()
	tokForm := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {cb.Query().Get("code")},
		"code_verifier": {verifier},
		"client_id":     {reg.ClientID},
		"redirect_uri":  {"https://claude.ai/api/mcp/auth_callback"},
	}
	tokReq := httptest.NewRequest("POST", "/oauth/token", strings.NewReader(tokForm.Encode()))
	tokReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	h.ServeHTTP(tokRec, tokReq)
	if tokRec.Code != http.StatusOK {
		t.Fatalf("token exchange failed: %d %s", tokRec.Code, tokRec.Body.String())
	}
	var tok mcp.TokenResponse
	_ = json.Unmarshal(tokRec.Body.Bytes(), &tok)
	if tok.Scope != "read" {
		t.Fatalf("expected downgraded read scope, got %q", tok.Scope)
	}

	// 7. Create a Personal Access Token from Settings; response must be no-store & no-referrer.
	patRec := postForm(t, h, "/settings/mcp/pats", url.Values{
		"name":   {"Codex CLI"},
		"scope":  {"write"},
		"expiry": {"90d"},
	}, sessionCookie)
	if patRec.Code != http.StatusOK {
		t.Fatalf("create PAT status=%d", patRec.Code)
	}
	if patRec.Header().Get("Cache-Control") != "no-store" || patRec.Header().Get("Referrer-Policy") != "no-referrer" {
		t.Fatalf("expected no-store & no-referrer on PAT page, got cc=%q rp=%q",
			patRec.Header().Get("Cache-Control"), patRec.Header().Get("Referrer-Policy"))
	}
	if !strings.Contains(patRec.Body.String(), vault.PATPrefix) {
		t.Fatalf("expected PAT token in one-time response")
	}

	// 8. Turning MCP OFF revokes both the OAuth grant and the PAT.
	offToggle := postForm(t, h, "/settings/mcp/toggle", url.Values{"enabled": {"0"}}, sessionCookie)
	if offToggle.Code != http.StatusOK {
		t.Fatalf("disable toggle status=%d", offToggle.Code)
	}
	probeRec := httptest.NewRecorder()
	probeReq := httptest.NewRequest("POST", "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	probeReq.Header.Set("Authorization", "Bearer "+tok.AccessToken)
	probeReq.Header.Set("Content-Type", "application/json")
	h.ServeHTTP(probeRec, probeReq)
	if probeRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 after turning MCP off, got %d", probeRec.Code)
	}
}
