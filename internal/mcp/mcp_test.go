package mcp_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"goaler/internal/auth"
	"goaler/internal/mcp"
	"goaler/internal/store"
	"goaler/internal/vault"
)

func newTestEnv(t *testing.T) (*store.Store, *auth.Service, *mcp.Service, *auth.Unlock, *httptest.Server) {
	t.Helper()
	s, err := store.Open(filepath.Join(t.TempDir(), "goaler.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })

	authSvc := auth.New(s)
	if err := authSvc.SetKDFParams(vault.Params{Memory: 64, Time: 1, Threads: 1}); err != nil {
		t.Fatal(err)
	}
	un, err := authSvc.Register("alice", "alice-password-1", "alice@example.com", "UTC")
	if err != nil {
		t.Fatalf("register: %v", err)
	}
	t.Cleanup(un.Close)

	var srv *httptest.Server
	mcpSvc := mcp.New(s)
	mux := http.NewServeMux()
	mcpSvc.MountPublic(mux)
	srv = httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	return s, authSvc, mcpSvc, un, srv
}

type bearerTransport struct {
	token string
	base  http.RoundTripper
}

func (b *bearerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r2 := r.Clone(r.Context())
	r2.Header.Set("Authorization", "Bearer "+b.token)
	base := b.base
	if base == nil {
		base = http.DefaultTransport
	}
	return base.RoundTrip(r2)
}

func connectMCPClient(t *testing.T, endpoint, token string) *sdkmcp.ClientSession {
	t.Helper()
	client := sdkmcp.NewClient(&sdkmcp.Implementation{Name: "test-agent", Version: "1.0"}, nil)
	httpClient := &http.Client{Transport: &bearerTransport{token: token}}
	cs, err := client.Connect(context.Background(), &sdkmcp.StreamableClientTransport{
		Endpoint:   endpoint,
		HTTPClient: httpClient,
	}, nil)
	if err != nil {
		t.Fatalf("mcp connect: %v", err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs
}

func pkcePair() (verifier, challenge string) {
	verifier = "0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ-_"
	sum := sha256.Sum256([]byte(verifier))
	challenge = base64.RawURLEncoding.EncodeToString(sum[:])
	return verifier, challenge
}

func TestMCPOffByDefaultAndToggleRevokesAll(t *testing.T) {
	s, _, mcpSvc, un, srv := newTestEnv(t)

	// Off by default.
	enabled, err := s.MCPEnabled(un.User.ID)
	if err != nil || enabled {
		t.Fatalf("expected MCP off by default, got enabled=%v err=%v", enabled, err)
	}
	if _, _, err := mcpSvc.CreatePAT(un.User.ID, un.DEK, "laptop", "write", 0); err != mcp.ErrMCPDisabled {
		t.Fatalf("expected ErrMCPDisabled when creating PAT while off, got %v", err)
	}

	// Enable MCP and mint a PAT.
	if err := s.SetMCPEnabled(un.User.ID, true); err != nil {
		t.Fatal(err)
	}
	pat, _, err := mcpSvc.CreatePAT(un.User.ID, un.DEK, "laptop", "write", 0)
	if err != nil {
		t.Fatalf("create pat: %v", err)
	}
	if !strings.HasPrefix(pat, vault.PATPrefix) {
		t.Fatalf("expected PAT prefix %q, got %q", vault.PATPrefix, pat)
	}

	// PAT works on /mcp.
	cs := connectMCPClient(t, srv.URL+"/mcp", pat)
	res, err := cs.CallTool(context.Background(), &sdkmcp.CallToolParams{Name: "get_today"})
	if err != nil || res.IsError {
		t.Fatalf("get_today failed: err=%v res=%+v", err, res)
	}

	// Disabling MCP revokes and deletes everything immediately.
	if err := s.SetMCPEnabled(un.User.ID, false); err != nil {
		t.Fatal(err)
	}
	pats, err := s.ListMCPPATS(un.User.ID)
	if err != nil || len(pats) != 0 {
		t.Fatalf("expected PATs wiped on disable, got %d (err=%v)", len(pats), err)
	}

	req, _ := http.NewRequest("POST", srv.URL+"/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	req.Header.Set("Authorization", "Bearer "+pat)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 after disabling MCP, got %d", resp.StatusCode)
	}
}

func TestOAuth21FlowRefreshReplayAndAllMCPTools(t *testing.T) {
	s, _, mcpSvc, un, srv := newTestEnv(t)
	if err := s.SetMCPEnabled(un.User.ID, true); err != nil {
		t.Fatal(err)
	}

	// 1. Unauthenticated probe returns 401 with RFC 9728 WWW-Authenticate header.
	resp, err := http.Post(srv.URL+"/mcp", "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", resp.StatusCode)
	}
	if www := resp.Header.Get("WWW-Authenticate"); !strings.Contains(www, "/.well-known/oauth-protected-resource") {
		t.Fatalf("missing resource_metadata in WWW-Authenticate: %q", www)
	}

	// 2. Discovery metadata endpoints.
	for _, path := range []string{"/.well-known/oauth-protected-resource", "/.well-known/oauth-protected-resource/mcp", "/.well-known/oauth-authorization-server"} {
		r, err := http.Get(srv.URL + path)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		if r.StatusCode != http.StatusOK {
			t.Fatalf("GET %s status %d", path, r.StatusCode)
		}
		r.Body.Close()
	}

	// 3. Dynamic Client Registration rejects plain http non-loopback redirect URIs.
	badReg, _ := http.Post(srv.URL+"/oauth/register", "application/json", strings.NewReader(`{"client_name":"Bad","redirect_uris":["http://evil.example.com/cb"]}`))
	badReg.Body.Close()
	if badReg.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for non-loopback http redirect_uri, got %d", badReg.StatusCode)
	}

	// Valid registration.
	regResp, err := http.Post(srv.URL+"/oauth/register", "application/json", strings.NewReader(`{
		"client_name": "Claude",
		"redirect_uris": ["https://claude.ai/api/mcp/auth_callback"]
	}`))
	if err != nil {
		t.Fatal(err)
	}
	var reg struct {
		ClientID string `json:"client_id"`
	}
	if err := json.NewDecoder(regResp.Body).Decode(&reg); err != nil {
		t.Fatal(err)
	}
	regResp.Body.Close()
	if regResp.StatusCode != http.StatusCreated || reg.ClientID == "" {
		t.Fatalf("unexpected register response: status=%d client_id=%q", regResp.StatusCode, reg.ClientID)
	}

	client, err := s.OAuthClient(reg.ClientID)
	if err != nil {
		t.Fatal(err)
	}
	verifier, challenge := pkcePair()
	rawCode, err := mcpSvc.IssueAuthCode(un.User.ID, un.DEK, client, "https://claude.ai/api/mcp/auth_callback", challenge, srv.URL+"/mcp", "write")
	if err != nil {
		t.Fatalf("issue code: %v", err)
	}

	// 4. Token exchange with wrong PKCE verifier fails AND consumes code (one-time).
	form := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {rawCode},
		"code_verifier": {"wrong-verifier-00000000000000000000000000000000000"},
		"client_id":     {reg.ClientID},
		"redirect_uri":  {"https://claude.ai/api/mcp/auth_callback"},
	}
	badTok, _ := http.PostForm(srv.URL+"/oauth/token", form)
	badTok.Body.Close()
	if badTok.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 on bad PKCE verifier, got %d", badTok.StatusCode)
	}

	// Mint fresh code and exchange with valid PKCE verifier.
	rawCode, err = mcpSvc.IssueAuthCode(un.User.ID, un.DEK, client, "https://claude.ai/api/mcp/auth_callback", challenge, srv.URL+"/mcp", "write")
	if err != nil {
		t.Fatal(err)
	}
	form.Set("code", rawCode)
	form.Set("code_verifier", verifier)
	tokResp, err := http.PostForm(srv.URL+"/oauth/token", form)
	if err != nil {
		t.Fatal(err)
	}
	var tok mcp.TokenResponse
	if err := json.NewDecoder(tokResp.Body).Decode(&tok); err != nil {
		t.Fatal(err)
	}
	tokResp.Body.Close()
	if tokResp.StatusCode != http.StatusOK || tok.AccessToken == "" || tok.RefreshToken == "" {
		t.Fatalf("unexpected token response: status=%d tok=%+v", tokResp.StatusCode, tok)
	}

	// 5. Exercise MCP tools end-to-end via official SDK client!
	cs := connectMCPClient(t, srv.URL+"/mcp", tok.AccessToken)
	ctx := context.Background()

	call := func(name string, args map[string]any) map[string]any {
		t.Helper()
		res, err := cs.CallTool(ctx, &sdkmcp.CallToolParams{Name: name, Arguments: args})
		if err != nil {
			t.Fatalf("tool %s protocol error: %v", name, err)
		}
		if res.IsError {
			t.Fatalf("tool %s returned error: %+v", name, res.Content)
		}
		b, _ := json.Marshal(res.StructuredContent)
		var out map[string]any
		_ = json.Unmarshal(b, &out)
		return out
	}

	// Goals lifecycle.
	g := call("create_goal", map[string]any{"title": "Drink water", "kind": "repeat", "points": 5})
	goalID := int64(g["id"].(float64))
	call("complete_goal", map[string]any{"id": goalID})
	act := call("complete_goal", map[string]any{"id": goalID})
	if int(act["points"].(map[string]any)["today"].(float64)) != 10 {
		t.Fatalf("expected 10 points today, got %+v", act["points"])
	}
	call("undo_goal", map[string]any{"id": goalID})
	call("update_goal", map[string]any{"id": goalID, "title": "Drink 2L water"})

	// Sticky notes lifecycle.
	n := call("create_note", map[string]any{"title": "Groceries", "body": "Apples and oats", "color": "yellow", "pinned": true})
	noteID := int64(n["id"].(float64))
	if !n["pinned"].(bool) {
		t.Fatalf("expected note pinned")
	}
	call("update_note", map[string]any{"id": noteID, "body": "Apples, oats, milk"})

	// Folders & Markdown Docs lifecycle (with XSS stripping & version conflict check).
	f := call("create_folder", map[string]any{"name": "Work"})
	folderID := int64(f["id"].(float64))
	call("rename_folder", map[string]any{"id": folderID, "name": "Projects"})

	doc := call("create_doc", map[string]any{
		"title":     "Launch Plan",
		"folder_id": folderID,
		"markdown":  "## Checklist\n\n- **Ship MCP**\n- <script>alert(1)</script>Safe text",
	})
	docID := int64(doc["id"].(float64))
	docVersion := int64(doc["version"].(float64))
	if strings.Contains(doc["markdown"].(string), "<script>") {
		t.Fatalf("expected script tag stripped/escaped, got %q", doc["markdown"])
	}
	if !strings.Contains(doc["markdown"].(string), "Ship MCP") {
		t.Fatalf("expected markdown preserved, got %q", doc["markdown"])
	}

	// Update with valid base_version succeeds; stale base_version returns tool error.
	updatedDoc := call("update_doc", map[string]any{
		"id":           docID,
		"markdown":     "## Updated\n\nAll green.",
		"base_version": docVersion,
	})
	if int64(updatedDoc["version"].(float64)) <= docVersion {
		t.Fatalf("expected bumped doc version")
	}
	staleRes, err := cs.CallTool(ctx, &sdkmcp.CallToolParams{
		Name:      "update_doc",
		Arguments: map[string]any{"id": docID, "markdown": "stale", "base_version": docVersion},
	})
	if err != nil || !staleRes.IsError {
		t.Fatalf("expected conflict error on stale base_version, got err=%v res=%+v", err, staleRes)
	}

	// Search across decrypted goals, notes, folders, docs (with highlighted snippet).
	sr := call("search", map[string]any{"query": "apples"})
	hits := sr["hits"].([]any)
	if len(hits) != 1 || hits[0].(map[string]any)["type"] != "note" || !strings.Contains(hits[0].(map[string]any)["snippet"].(string), "**Apples**") {
		t.Fatalf("unexpected search hits: %+v", hits)
	}

	// Today overview & list_docs.
	today := call("get_today", nil)
	if len(today["goals"].([]any)) != 1 || len(today["pinned_notes"].([]any)) != 1 {
		t.Fatalf("unexpected today output: %+v", today)
	}
	ld := call("list_docs", nil)
	if len(ld["folders"].([]any)) != 1 || len(ld["docs"].([]any)) != 1 {
		t.Fatalf("unexpected list_docs output: %+v", ld)
	}

	// Delete tools.
	call("move_doc", map[string]any{"id": docID})
	call("delete_doc", map[string]any{"id": docID})
	call("delete_folder", map[string]any{"id": folderID})
	call("delete_note", map[string]any{"id": noteID})
	call("delete_goal", map[string]any{"id": goalID})

	// 6. Refresh token rotation and replay detection.
	refResp, err := http.PostForm(srv.URL+"/oauth/token", url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {tok.RefreshToken},
		"client_id":     {reg.ClientID},
	})
	if err != nil {
		t.Fatal(err)
	}
	var tok2 mcp.TokenResponse
	_ = json.NewDecoder(refResp.Body).Decode(&tok2)
	refResp.Body.Close()
	if refResp.StatusCode != http.StatusOK || tok2.AccessToken == "" || tok2.RefreshToken == tok.RefreshToken {
		t.Fatalf("expected rotated tokens, got status=%d tok2=%+v", refResp.StatusCode, tok2)
	}

	// Replaying the spent refresh token revokes the ENTIRE grant (including tok2!).
	replayResp, _ := http.PostForm(srv.URL+"/oauth/token", url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {tok.RefreshToken},
		"client_id":     {reg.ClientID},
	})
	replayResp.Body.Close()
	if replayResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 on refresh replay, got %d", replayResp.StatusCode)
	}
	// tok2.AccessToken must now be rejected with 401!
	req, _ := http.NewRequest("POST", srv.URL+"/mcp", bytes.NewReader([]byte(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)))
	req.Header.Set("Authorization", "Bearer "+tok2.AccessToken)
	req.Header.Set("Content-Type", "application/json")
	checkResp, _ := http.DefaultClient.Do(req)
	checkResp.Body.Close()
	if checkResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 after refresh replay revoked grant, got %d", checkResp.StatusCode)
	}
}

func TestReadOnlyScopeEnforcement(t *testing.T) {
	s, _, mcpSvc, un, srv := newTestEnv(t)
	if err := s.SetMCPEnabled(un.User.ID, true); err != nil {
		t.Fatal(err)
	}
	roPat, _, err := mcpSvc.CreatePAT(un.User.ID, un.DEK, "reader", "read", 24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}

	cs := connectMCPClient(t, srv.URL+"/mcp", roPat)
	ctx := context.Background()
	listed, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("list tools: %v", err)
	}
	for _, tool := range listed.Tools {
		if strings.HasPrefix(tool.Name, "create_") || strings.HasPrefix(tool.Name, "update_") || strings.HasPrefix(tool.Name, "delete_") {
			t.Fatalf("read-only token should not see write tool %q", tool.Name)
		}
	}

	// Attempting to call a write tool directly is rejected.
	if _, err := cs.CallTool(ctx, &sdkmcp.CallToolParams{
		Name:      "create_goal",
		Arguments: map[string]any{"title": "hack", "kind": "once"},
	}); err == nil {
		t.Fatalf("expected write tool call with read-only token to fail")
	}
}

func TestPasswordChangeAndSessionWipeRevokeMCP(t *testing.T) {
	s, authSvc, mcpSvc, un, _ := newTestEnv(t)
	if err := s.SetMCPEnabled(un.User.ID, true); err != nil {
		t.Fatal(err)
	}
	pat, _, err := mcpSvc.CreatePAT(un.User.ID, un.DEK, "cli", "write", 0)
	if err != nil {
		t.Fatal(err)
	}

	// Password change revokes all sessions AND MCP tokens.
	if _, _, err := authSvc.ChangePassword(un.User.ID, "alice-password-1", "alice-password-2"); err != nil {
		t.Fatalf("change password: %v", err)
	}
	if _, dek, _, err := mcpSvc.AuthenticateBearer(pat); err == nil {
		vault.Zero(dek)
		t.Fatalf("expected PAT to be revoked after password change")
	}
}

func TestScopedTokenDomainSeparation(t *testing.T) {
	raw, err := vault.NewSessionToken()
	if err != nil {
		t.Fatal(err)
	}
	sessID, sessKEK, err := vault.SplitSessionToken(raw)
	if err != nil {
		t.Fatal(err)
	}
	defer vault.Zero(sessKEK)

	seenIDs := map[string]string{"session": sessID}
	for _, d := range []vault.TokenDomain{vault.TokenOAuthCode, vault.TokenOAuthAccess, vault.TokenOAuthRefresh} {
		id, kek, err := vault.SplitToken(d, raw)
		if err != nil {
			t.Fatalf("split %s: %v", d, err)
		}
		defer vault.Zero(kek)
		for prev, prevID := range seenIDs {
			if id == prevID {
				t.Fatalf("domain %s collided with %s", d, prev)
			}
		}
		seenIDs[string(d)] = id
	}

	// PAT must reject tokens without glr_pat_ prefix.
	if _, _, err := vault.SplitToken(vault.TokenPAT, raw); err == nil {
		t.Fatalf("expected TokenPAT to reject unprefixed token")
	}
}
