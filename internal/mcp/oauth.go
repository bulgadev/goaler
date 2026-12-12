package mcp

import (
	"encoding/json"
	"errors"
	"io"
	"log"
	"math"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"goaler/internal/store"
)

// AuthorizeRequest holds validated OAuth 2.1 authorization request parameters
// ready to display on the browser consent screen.
type AuthorizeRequest struct {
	Client        *store.OAuthClient
	RedirectURI   string
	CodeChallenge string
	State         string
	Resource      string
	Requested     string // normalized requested scope ("read" or "read write")
}

// BaseURL returns the canonical external base URL (e.g. https://goaler.bulgaaw.com).
func (svc *Service) BaseURL(r *http.Request) string {
	if svc.publicURL != "" {
		return svc.publicURL
	}
	scheme := "http"
	if r.TLS != nil || (svc.trustProxy && strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")) {
		scheme = "https"
	}
	return scheme + "://" + r.Host
}

// MCPURL returns the canonical MCP endpoint URL (<base>/mcp).
func (svc *Service) MCPURL(r *http.Request) string {
	return svc.BaseURL(r) + "/mcp"
}

// MountPublic registers the machine-to-machine OAuth 2.1 discovery, DCR, token,
// revocation, and Streamable HTTP MCP endpoints on mux (outside cookie auth and
// browser CSRF middleware).
func (svc *Service) MountPublic(mux *http.ServeMux) {
	wrap := func(h http.HandlerFunc) http.Handler {
		return recoverJSON(corsMiddleware(h))
	}
	mux.Handle("GET /.well-known/oauth-protected-resource", wrap(svc.handleProtectedResourceMetadata))
	mux.Handle("GET /.well-known/oauth-protected-resource/mcp", wrap(svc.handleProtectedResourceMetadata))
	mux.Handle("OPTIONS /.well-known/oauth-protected-resource", wrap(okNoContent))
	mux.Handle("OPTIONS /.well-known/oauth-protected-resource/mcp", wrap(okNoContent))

	mux.Handle("GET /.well-known/oauth-authorization-server", wrap(svc.handleAuthServerMetadata))
	mux.Handle("OPTIONS /.well-known/oauth-authorization-server", wrap(okNoContent))

	mux.Handle("POST /oauth/register", wrap(svc.handleRegister))
	mux.Handle("OPTIONS /oauth/register", wrap(okNoContent))

	mux.Handle("POST /oauth/token", wrap(svc.handleToken))
	mux.Handle("OPTIONS /oauth/token", wrap(okNoContent))

	mux.Handle("POST /oauth/revoke", wrap(svc.handleRevoke))
	mux.Handle("OPTIONS /oauth/revoke", wrap(okNoContent))

	mux.Handle("/mcp", recoverJSON(corsMiddleware(svc.handleMCP)))
}

func okNoContent(w http.ResponseWriter, r *http.Request) {
	w.WriteHeader(http.StatusNoContent)
}

func corsMiddleware(next http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if origin := r.Header.Get("Origin"); origin != "" {
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Vary", "Origin")
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, DELETE, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type, Accept, Mcp-Protocol-Version, Mcp-Session-Id")
			w.Header().Set("Access-Control-Expose-Headers", "Mcp-Session-Id, WWW-Authenticate")
		}
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next(w, r)
	})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		log.Printf("mcp json encode: %v", err)
	}
}

func writeRateLimit(w http.ResponseWriter, wait time.Duration) {
	w.Header().Set("Retry-After", strconv.Itoa(max(int(math.Ceil(wait.Seconds())), 1)))
	writeJSON(w, http.StatusTooManyRequests, OAuthError{
		Code:        "rate_limited",
		Description: "Too many requests. Try again shortly.",
	})
}

// ---- Discovery metadata ----

func (svc *Service) handleProtectedResourceMetadata(w http.ResponseWriter, r *http.Request) {
	base := svc.BaseURL(r)
	writeJSON(w, http.StatusOK, map[string]any{
		"resource":                 base + "/mcp",
		"authorization_servers":    []string{base},
		"scopes_supported":         AllScopes,
		"bearer_methods_supported": []string{"header"},
	})
}

func (svc *Service) handleAuthServerMetadata(w http.ResponseWriter, r *http.Request) {
	base := svc.BaseURL(r)
	writeJSON(w, http.StatusOK, map[string]any{
		"issuer":                                base,
		"authorization_endpoint":                base + "/oauth/authorize",
		"token_endpoint":                        base + "/oauth/token",
		"registration_endpoint":                 base + "/oauth/register",
		"revocation_endpoint":                   base + "/oauth/revoke",
		"response_types_supported":              []string{"code"},
		"grant_types_supported":                 []string{"authorization_code", "refresh_token"},
		"token_endpoint_auth_methods_supported": []string{"none"},
		"code_challenge_methods_supported":      []string{"S256"},
		"scopes_supported":                      AllScopes,
	})
}

// ---- Dynamic Client Registration (RFC 7591) ----

func (svc *Service) handleRegister(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if ok, wait := svc.regLimit.allow(svc.clientIP(r)); !ok {
		writeRateLimit(w, wait)
		return
	}

	var req struct {
		ClientName              string   `json:"client_name"`
		RedirectURIs            []string `json:"redirect_uris"`
		GrantTypes              []string `json:"grant_types"`
		ResponseTypes           []string `json:"response_types"`
		TokenEndpointAuthMethod string   `json:"token_endpoint_auth_method"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 32<<10)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, OAuthError{Code: "invalid_client_metadata", Description: "Invalid JSON payload."})
		return
	}
	if len(req.RedirectURIs) == 0 || len(req.RedirectURIs) > 10 {
		writeJSON(w, http.StatusBadRequest, OAuthError{Code: "invalid_redirect_uri", Description: "Provide between 1 and 10 redirect_uris."})
		return
	}
	cleanedURIs := make([]string, 0, len(req.RedirectURIs))
	for _, raw := range req.RedirectURIs {
		raw = strings.TrimSpace(raw)
		if !validRedirectURI(raw) {
			writeJSON(w, http.StatusBadRequest, OAuthError{Code: "invalid_redirect_uri", Description: "Redirect URIs must use https:// or a loopback http:// address without fragments."})
			return
		}
		if !slices.Contains(cleanedURIs, raw) {
			cleanedURIs = append(cleanedURIs, raw)
		}
	}

	name := strings.TrimSpace(req.ClientName)
	if name == "" {
		name = "MCP Client"
	}
	if len(name) > 80 {
		name = name[:80]
	}

	clientID, err := newClientID()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, OAuthError{Code: "server_error", Description: "Could not create client."})
		return
	}
	now := svc.now()
	if err := svc.s.CreateOAuthClient(store.OAuthClient{
		ClientID:     clientID,
		ClientName:   name,
		RedirectURIs: cleanedURIs,
		CreatedAt:    now,
		LastUsedAt:   now,
	}); err != nil {
		log.Printf("mcp register client: %v", err)
		writeJSON(w, http.StatusInternalServerError, OAuthError{Code: "server_error", Description: "Could not save client."})
		return
	}

	writeJSON(w, http.StatusCreated, map[string]any{
		"client_id":                  clientID,
		"client_id_issued_at":        now.Unix(),
		"client_name":                name,
		"redirect_uris":              cleanedURIs,
		"grant_types":                []string{"authorization_code", "refresh_token"},
		"response_types":             []string{"code"},
		"token_endpoint_auth_method": "none",
	})
}

// validRedirectURI enforces OAuth 2.1 redirect URI rules: HTTPS anywhere, or
// HTTP strictly on loopback (localhost, 127.0.0.1, ::1), no fragments, no
// embedded credentials.
func validRedirectURI(raw string) bool {
	if raw == "" || len(raw) > 2048 {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Fragment != "" || u.User != nil || u.Host == "" {
		return false
	}
	switch strings.ToLower(u.Scheme) {
	case "https":
		return true
	case "http":
		host := strings.ToLower(u.Hostname())
		if host == "localhost" {
			return true
		}
		if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
			return true
		}
		return false
	default:
		return false
	}
}

// RedirectOrigin returns the scheme://host[:port] origin of a validated
// redirect URI (used to narrow CSP form-action on the consent screen).
func RedirectOrigin(redirectURI string) string {
	u, err := url.Parse(redirectURI)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return ""
	}
	return u.Scheme + "://" + u.Host
}

// ---- Authorization validation (called by web handler inside h.gate) ----

// ValidateAuthorize validates query or form parameters for /oauth/authorize.
// Errors returned here should be rendered directly to the user on Goaler
// (never redirected to an unverified redirect_uri).
func (svc *Service) ValidateAuthorize(r *http.Request) (*AuthorizeRequest, string) {
	q := r.URL.Query()
	get := func(k string) string {
		if r.Method == http.MethodPost {
			if v := strings.TrimSpace(r.FormValue(k)); v != "" {
				return v
			}
		}
		return strings.TrimSpace(q.Get(k))
	}

	clientID := get("client_id")
	redirectURI := get("redirect_uri")
	responseType := get("response_type")
	codeChallenge := get("code_challenge")
	challengeMethod := get("code_challenge_method")
	state := get("state")
	resource := get("resource")
	scope := get("scope")
	if r.Method == http.MethodPost {
		if reqScope := strings.TrimSpace(r.FormValue("requested_scope")); reqScope != "" {
			scope = reqScope
		}
	}

	if clientID == "" {
		return nil, "Missing client_id."
	}
	client, err := svc.s.OAuthClient(clientID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, "Unknown OAuth client. Try re-adding the connector."
	}
	if err != nil {
		log.Printf("mcp lookup client: %v", err)
		return nil, "Could not verify OAuth client."
	}
	if redirectURI == "" {
		if len(client.RedirectURIs) == 1 {
			redirectURI = client.RedirectURIs[0]
		} else {
			return nil, "Missing redirect_uri."
		}
	}
	if !slices.Contains(client.RedirectURIs, redirectURI) {
		return nil, "The redirect_uri is not registered for this client."
	}
	if responseType != "code" {
		return nil, "Unsupported response_type (expected code)."
	}
	if codeChallenge == "" || challengeMethod != "S256" {
		return nil, "PKCE with code_challenge_method=S256 is required."
	}
	if resource != "" && !resourceMatches(resource, svc.MCPURL(r)) {
		return nil, "Requested resource does not match this Goaler server."
	}

	return &AuthorizeRequest{
		Client:        client,
		RedirectURI:   redirectURI,
		CodeChallenge: codeChallenge,
		State:         state,
		Resource:      resource,
		Requested:     NormalizeScope(scope),
	}, ""
}

// BuildCallbackURL appends query params (code/state or error/state) to a
// validated redirect URI.
func BuildCallbackURL(redirectURI string, params map[string]string) string {
	u, err := url.Parse(redirectURI)
	if err != nil {
		return redirectURI
	}
	q := u.Query()
	for k, v := range params {
		if v != "" {
			q.Set(k, v)
		}
	}
	u.RawQuery = q.Encode()
	return u.String()
}

func resourceMatches(got, wantMCP string) bool {
	got = strings.TrimRight(strings.TrimSpace(got), "/")
	wantMCP = strings.TrimRight(wantMCP, "/")
	wantBase := strings.TrimSuffix(wantMCP, "/mcp")
	return got == wantMCP || got == wantBase
}

// ---- Token & Revocation endpoints ----

func (svc *Service) handleToken(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
	if ok, wait := svc.tokenLimit.allow(svc.clientIP(r)); !ok {
		writeRateLimit(w, wait)
		return
	}

	params, err := readTokenParams(r)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, OAuthError{Code: "invalid_request", Description: "Invalid token request body."})
		return
	}

	grantType := params["grant_type"]
	var resp *TokenResponse
	var oauthErr *OAuthError

	switch grantType {
	case "authorization_code":
		resp, oauthErr = svc.ExchangeAuthCode(
			params["code"],
			params["code_verifier"],
			params["client_id"],
			params["redirect_uri"],
			params["resource"],
			svc.MCPURL(r),
		)
	case "refresh_token":
		resp, oauthErr = svc.ExchangeRefreshToken(params["refresh_token"], params["client_id"])
	default:
		oauthErr = &OAuthError{Status: http.StatusBadRequest, Code: "unsupported_grant_type", Description: "Supported grant types are authorization_code and refresh_token."}
	}

	if oauthErr != nil {
		writeJSON(w, oauthErr.Status, oauthErr)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (svc *Service) handleRevoke(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if ok, wait := svc.tokenLimit.allow(svc.clientIP(r)); !ok {
		writeRateLimit(w, wait)
		return
	}
	params, err := readTokenParams(r)
	if err == nil && params["token"] != "" {
		if err := svc.RevokeToken(params["token"]); err != nil {
			log.Printf("mcp revoke: %v", err)
		}
	}
	w.WriteHeader(http.StatusOK)
}

func readTokenParams(r *http.Request) (map[string]string, error) {
	ct := r.Header.Get("Content-Type")
	if strings.HasPrefix(strings.ToLower(ct), "application/json") {
		var m map[string]string
		if err := json.NewDecoder(io.LimitReader(r.Body, 32<<10)).Decode(&m); err != nil {
			return nil, err
		}
		return m, nil
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 32<<10))
	if err != nil {
		return nil, err
	}
	vals, err := url.ParseQuery(string(body))
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, len(vals))
	for k, v := range vals {
		if len(v) > 0 {
			out[k] = strings.TrimSpace(v[0])
		}
	}
	return out, nil
}
