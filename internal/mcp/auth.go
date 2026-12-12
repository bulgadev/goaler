package mcp

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"goaler/internal/store"
	"goaler/internal/vault"
)

const (
	authCodeLifetime     = 2 * time.Minute
	accessTokenLifetime  = 1 * time.Hour
	refreshTokenLifetime = 90 * 24 * time.Hour

	clientIDPrefix = "glr_cid_"
)

// ErrMCPDisabled means the user has not enabled MCP access in Settings.
var ErrMCPDisabled = errors.New("mcp access is disabled for this account")

// TokenResponse is the RFC 6749 / OAuth 2.1 token endpoint JSON response.
type TokenResponse struct {
	AccessToken  string `json:"access_token"`
	TokenType    string `json:"token_type"`
	ExpiresIn    int64  `json:"expires_in"`
	RefreshToken string `json:"refresh_token,omitempty"`
	Scope        string `json:"scope,omitempty"`
}

// OAuthError is a structured OAuth 2.1 error returned by token/register endpoints.
type OAuthError struct {
	Status      int    `json:"-"`
	Code        string `json:"error"`
	Description string `json:"error_description,omitempty"`
}

func (e *OAuthError) Error() string { return e.Code + ": " + e.Description }

// Option configures an MCP Service.
type Option func(*Service)

// WithPublicURL sets the canonical base URL (e.g. "https://goaler.bulgaaw.com")
// used as the OAuth issuer and MCP resource identifier.
func WithPublicURL(u string) Option {
	return func(s *Service) { s.publicURL = strings.TrimRight(strings.TrimSpace(u), "/") }
}

// WithTrustProxy mirrors web.WithTrustProxy so scheme detection and
// StreamableHTTPHandler localhost protection behave correctly behind reverse
// proxies such as Cloudflare Tunnel.
func WithTrustProxy(trust bool) Option {
	return func(s *Service) { s.trustProxy = trust }
}

// WithClientIP supplies the client IP resolver for rate limiting.
func WithClientIP(fn func(*http.Request) string) Option {
	return func(s *Service) {
		if fn != nil {
			s.clientIP = fn
		}
	}
}

// WithClock overrides the time source (for tests).
func WithClock(now func() time.Time) Option {
	return func(s *Service) {
		if now != nil {
			s.now = now
		}
	}
}

// Service owns Goaler's OAuth 2.1 provider, Personal Access Tokens, and
// Streamable HTTP MCP endpoint.
type Service struct {
	s          *store.Store
	publicURL  string
	trustProxy bool
	clientIP   func(*http.Request) string
	now        func() time.Time

	regLimit   *windowLimiter
	tokenLimit *windowLimiter
	mcpLimit   *windowLimiter
	mcpHandler http.Handler
}

// New creates a self-contained MCP + OAuth 2.1 service backed by s.
func New(s *store.Store, opts ...Option) *Service {
	svc := &Service{
		s:   s,
		now: time.Now,
		clientIP: func(r *http.Request) string {
			return r.RemoteAddr
		},
	}
	for _, o := range opts {
		o(svc)
	}
	svc.regLimit = newWindowLimiter(20, time.Hour, svc.now)
	svc.tokenLimit = newWindowLimiter(60, time.Minute, svc.now)
	svc.mcpLimit = newWindowLimiter(180, time.Minute, svc.now)
	svc.mcpHandler = svc.buildMCPHandler()
	return svc
}

// SetClock overrides the time source (for tests).
func (svc *Service) SetClock(now func() time.Time) {
	svc.now = now
	svc.regLimit.now = now
	svc.tokenLimit.now = now
	svc.mcpLimit.now = now
}

// newClientID generates an opaque OAuth client identifier.
func newClientID() (string, error) {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return clientIDPrefix + base64.RawURLEncoding.EncodeToString(b), nil
}

// wrapForToken mints a fresh 256-bit token for domain and wraps dek under its
// domain-separated KEK. The caller receives the raw bearer secret (never stored)
// along with the database lookup ID and wrapped DEK ciphertext.
func wrapForToken(domain vault.TokenDomain, userID int64, dek []byte) (rawToken, tokenID, wrappedDEK string, err error) {
	if domain == vault.TokenPAT {
		rawToken, err = vault.NewPAT()
	} else {
		rawToken, err = vault.NewSessionToken()
	}
	if err != nil {
		return "", "", "", err
	}
	tokenID, kek, err := vault.SplitToken(domain, rawToken)
	if err != nil {
		return "", "", "", err
	}
	defer vault.Zero(kek)
	wrappedDEK, err = vault.WrapKey(kek, dek, vault.TokenWrapAAD(domain, userID, tokenID))
	if err != nil {
		return "", "", "", err
	}
	return rawToken, tokenID, wrappedDEK, nil
}

// ---- Personal Access Tokens ----

// CreatePAT mints a new Personal Access Token holding a PAT-wrapped copy of dek.
// The raw token is returned once and never persisted.
func (svc *Service) CreatePAT(userID int64, dek []byte, name, scope string, expiresIn time.Duration) (string, *store.MCPPAT, error) {
	enabled, err := svc.s.MCPEnabled(userID)
	if err != nil {
		return "", nil, err
	}
	if !enabled {
		return "", nil, ErrMCPDisabled
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return "", nil, errors.New("token name is required")
	}
	if len(name) > 64 {
		name = name[:64]
	}
	scope = ParseScopeSelection(scope)

	rawToken, tokenID, wrapped, err := wrapForToken(vault.TokenPAT, userID, dek)
	if err != nil {
		return "", nil, err
	}
	var expiresAt time.Time
	if expiresIn > 0 {
		expiresAt = svc.now().Add(expiresIn)
	}
	pat, err := svc.s.CreateMCPPAT(userID, tokenID, name, scope, wrapped, expiresAt)
	if err != nil {
		return "", nil, err
	}
	return rawToken, pat, nil
}

// ---- OAuth 2.1 token operations ----

// IssueAuthCode mints a short-lived, single-use OAuth 2.1 authorization code
// holding a code-wrapped copy of the user's DEK.
func (svc *Service) IssueAuthCode(userID int64, dek []byte, client *store.OAuthClient, redirectURI, codeChallenge, resource, scope string) (string, error) {
	enabled, err := svc.s.MCPEnabled(userID)
	if err != nil {
		return "", err
	}
	if !enabled {
		return "", ErrMCPDisabled
	}
	scope = ParseScopeSelection(scope)
	rawCode, codeID, wrapped, err := wrapForToken(vault.TokenOAuthCode, userID, dek)
	if err != nil {
		return "", err
	}
	err = svc.s.CreateOAuthCode(store.OAuthCode{
		CodeID:        codeID,
		UserID:        userID,
		ClientID:      client.ClientID,
		ClientName:    client.ClientName,
		RedirectURI:   redirectURI,
		CodeChallenge: codeChallenge,
		Resource:      resource,
		Scope:         scope,
		WrappedDEK:    wrapped,
		ExpiresAt:     svc.now().Add(authCodeLifetime),
	})
	if err != nil {
		return "", err
	}
	return rawCode, nil
}

// ExchangeAuthCode validates an authorization code and PKCE S256 verifier,
// unwraps the DEK from the one-time code, and re-wraps it into fresh access
// and refresh tokens bound to a new OAuth grant.
func (svc *Service) ExchangeAuthCode(rawCode, codeVerifier, clientID, redirectURI, resource, expectedResource string) (*TokenResponse, *OAuthError) {
	if rawCode == "" || codeVerifier == "" || clientID == "" || redirectURI == "" {
		return nil, &OAuthError{Status: http.StatusBadRequest, Code: "invalid_request", Description: "Missing required token parameters."}
	}
	codeID, codeKEK, err := vault.SplitToken(vault.TokenOAuthCode, rawCode)
	if err != nil {
		return nil, &OAuthError{Status: http.StatusBadRequest, Code: "invalid_grant", Description: "Invalid authorization code."}
	}
	defer vault.Zero(codeKEK)

	rec, err := svc.s.ConsumeOAuthCode(codeID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, &OAuthError{Status: http.StatusBadRequest, Code: "invalid_grant", Description: "Authorization code is invalid or expired."}
	}
	if err != nil {
		return nil, &OAuthError{Status: http.StatusInternalServerError, Code: "server_error", Description: "Could not redeem authorization code."}
	}

	if rec.ClientID != clientID || rec.RedirectURI != redirectURI {
		return nil, &OAuthError{Status: http.StatusBadRequest, Code: "invalid_grant", Description: "Authorization code mismatch."}
	}
	if !verifyPKCES256(codeVerifier, rec.CodeChallenge) {
		return nil, &OAuthError{Status: http.StatusBadRequest, Code: "invalid_grant", Description: "Invalid PKCE code_verifier."}
	}
	if resource != "" && !resourceMatches(resource, expectedResource) {
		return nil, &OAuthError{Status: http.StatusBadRequest, Code: "invalid_target", Description: "Resource does not match this server."}
	}
	if rec.Resource != "" && resource != "" && strings.TrimRight(rec.Resource, "/") != strings.TrimRight(resource, "/") {
		return nil, &OAuthError{Status: http.StatusBadRequest, Code: "invalid_grant", Description: "Resource mismatch."}
	}

	enabled, err := svc.s.MCPEnabled(rec.UserID)
	if err != nil || !enabled {
		return nil, &OAuthError{Status: http.StatusBadRequest, Code: "invalid_grant", Description: "MCP access is disabled for this account."}
	}

	dek, err := vault.UnwrapKey(codeKEK, rec.WrappedDEK, vault.TokenWrapAAD(vault.TokenOAuthCode, rec.UserID, codeID))
	if err != nil {
		return nil, &OAuthError{Status: http.StatusBadRequest, Code: "invalid_grant", Description: "Authorization code key verification failed."}
	}
	defer vault.Zero(dek)

	rawAccess, accessID, wrappedAccess, err := wrapForToken(vault.TokenOAuthAccess, rec.UserID, dek)
	if err != nil {
		return nil, &OAuthError{Status: http.StatusInternalServerError, Code: "server_error", Description: "Could not issue access token."}
	}
	rawRefresh, refreshID, wrappedRefresh, err := wrapForToken(vault.TokenOAuthRefresh, rec.UserID, dek)
	if err != nil {
		return nil, &OAuthError{Status: http.StatusInternalServerError, Code: "server_error", Description: "Could not issue refresh token."}
	}

	now := svc.now()
	_, err = svc.s.CreateOAuthGrantAndTokens(
		rec.UserID, rec.ClientID, rec.ClientName, rec.Scope,
		store.NewOAuthToken{TokenID: accessID, Kind: "access", Scope: rec.Scope, WrappedDEK: wrappedAccess, ExpiresAt: now.Add(accessTokenLifetime)},
		store.NewOAuthToken{TokenID: refreshID, Kind: "refresh", Scope: rec.Scope, WrappedDEK: wrappedRefresh, ExpiresAt: now.Add(refreshTokenLifetime)},
	)
	if err != nil {
		return nil, &OAuthError{Status: http.StatusInternalServerError, Code: "server_error", Description: "Could not persist tokens."}
	}

	return &TokenResponse{
		AccessToken:  rawAccess,
		TokenType:    "Bearer",
		ExpiresIn:    int64(accessTokenLifetime.Seconds()),
		RefreshToken: rawRefresh,
		Scope:        rec.Scope,
	}, nil
}

// ExchangeRefreshToken validates and rotates a refresh token. Presenting an
// already-spent refresh token triggers reuse detection and immediately revokes
// the entire OAuth grant.
func (svc *Service) ExchangeRefreshToken(rawRefresh, clientID string) (*TokenResponse, *OAuthError) {
	if rawRefresh == "" {
		return nil, &OAuthError{Status: http.StatusBadRequest, Code: "invalid_request", Description: "Missing refresh_token."}
	}
	refreshID, refreshKEK, err := vault.SplitToken(vault.TokenOAuthRefresh, rawRefresh)
	if err != nil {
		return nil, &OAuthError{Status: http.StatusBadRequest, Code: "invalid_grant", Description: "Invalid refresh token."}
	}
	defer vault.Zero(refreshKEK)

	rec, err := svc.s.LookupOAuthRefreshToken(refreshID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, &OAuthError{Status: http.StatusBadRequest, Code: "invalid_grant", Description: "Refresh token is invalid or revoked."}
	}
	if err != nil {
		return nil, &OAuthError{Status: http.StatusInternalServerError, Code: "server_error", Description: "Could not verify refresh token."}
	}

	// Reuse detection: a previously rotated refresh token was replayed.
	// Revoke the entire grant immediately.
	if !rec.UsedAt.IsZero() {
		_ = svc.s.RevokeOAuthGrantByID(rec.GrantID)
		return nil, &OAuthError{Status: http.StatusBadRequest, Code: "invalid_grant", Description: "Refresh token reuse detected; grant revoked."}
	}
	if !rec.ExpiresAt.After(svc.now()) {
		return nil, &OAuthError{Status: http.StatusBadRequest, Code: "invalid_grant", Description: "Refresh token expired."}
	}
	if clientID != "" && rec.ClientID != clientID {
		return nil, &OAuthError{Status: http.StatusBadRequest, Code: "invalid_grant", Description: "Client mismatch."}
	}
	enabled, err := svc.s.MCPEnabled(rec.User.ID)
	if err != nil || !enabled {
		return nil, &OAuthError{Status: http.StatusBadRequest, Code: "invalid_grant", Description: "MCP access is disabled for this account."}
	}

	dek, err := vault.UnwrapKey(refreshKEK, rec.WrappedDEK, vault.TokenWrapAAD(vault.TokenOAuthRefresh, rec.User.ID, refreshID))
	if err != nil {
		return nil, &OAuthError{Status: http.StatusBadRequest, Code: "invalid_grant", Description: "Refresh token key verification failed."}
	}
	defer vault.Zero(dek)

	rawAccess, accessID, wrappedAccess, err := wrapForToken(vault.TokenOAuthAccess, rec.User.ID, dek)
	if err != nil {
		return nil, &OAuthError{Status: http.StatusInternalServerError, Code: "server_error", Description: "Could not issue access token."}
	}
	rawNewRefresh, newRefreshID, wrappedNewRefresh, err := wrapForToken(vault.TokenOAuthRefresh, rec.User.ID, dek)
	if err != nil {
		return nil, &OAuthError{Status: http.StatusInternalServerError, Code: "server_error", Description: "Could not issue refresh token."}
	}

	now := svc.now()
	err = svc.s.RotateOAuthRefreshToken(
		refreshID, rec.GrantID, rec.User.ID,
		store.NewOAuthToken{TokenID: accessID, Kind: "access", Scope: rec.Scope, WrappedDEK: wrappedAccess, ExpiresAt: now.Add(accessTokenLifetime)},
		store.NewOAuthToken{TokenID: newRefreshID, Kind: "refresh", Scope: rec.Scope, WrappedDEK: wrappedNewRefresh, ExpiresAt: now.Add(refreshTokenLifetime)},
	)
	if errors.Is(err, store.ErrConflict) {
		_ = svc.s.RevokeOAuthGrantByID(rec.GrantID)
		return nil, &OAuthError{Status: http.StatusBadRequest, Code: "invalid_grant", Description: "Refresh token already used; grant revoked."}
	}
	if err != nil {
		return nil, &OAuthError{Status: http.StatusInternalServerError, Code: "server_error", Description: "Could not rotate refresh token."}
	}

	return &TokenResponse{
		AccessToken:  rawAccess,
		TokenType:    "Bearer",
		ExpiresIn:    int64(accessTokenLifetime.Seconds()),
		RefreshToken: rawNewRefresh,
		Scope:        rec.Scope,
	}, nil
}

// RevokeToken revokes an OAuth access token or refresh token (best-effort per RFC 7009).
func (svc *Service) RevokeToken(rawToken string) error {
	rawToken = strings.TrimSpace(rawToken)
	if rawToken == "" {
		return nil
	}
	if id, err := vault.TokenID(vault.TokenOAuthRefresh, rawToken); err == nil {
		if err := svc.s.RevokeOAuthToken(id); err != nil {
			return err
		}
	}
	if id, err := vault.TokenID(vault.TokenOAuthAccess, rawToken); err == nil {
		if err := svc.s.RevokeOAuthToken(id); err != nil {
			return err
		}
	}
	return nil
}

// AuthenticateBearer validates an MCP Bearer token (either an OAuth 2.1 access
// token or a Personal Access Token) and returns the owning user, their unwrapped
// DEK, and the granted scope. The caller MUST Zero dek when the request ends.
func (svc *Service) AuthenticateBearer(rawToken string) (u *store.User, dek []byte, scope string, err error) {
	rawToken = strings.TrimSpace(rawToken)
	if rawToken == "" {
		return nil, nil, "", store.ErrNotFound
	}
	if strings.HasPrefix(rawToken, vault.PATPrefix) {
		id, kek, err := vault.SplitToken(vault.TokenPAT, rawToken)
		if err != nil {
			return nil, nil, "", store.ErrNotFound
		}
		defer vault.Zero(kek)
		user, patID, sc, wrapped, err := svc.s.MCPPATUser(id)
		if err != nil {
			return nil, nil, "", err
		}
		var unwrapErr error
		dek, unwrapErr = vault.UnwrapKey(kek, wrapped, vault.TokenWrapAAD(vault.TokenPAT, user.ID, id))
		if unwrapErr != nil {
			return nil, nil, "", fmt.Errorf("unwrap pat key for user %d: %w", user.ID, unwrapErr)
		}
		if err := store.DecryptUser(user, dek); err != nil {
			vault.Zero(dek)
			return nil, nil, "", err
		}
		svc.s.TouchMCPPAT(patID)
		return user, dek, sc, nil
	}

	id, kek, err := vault.SplitToken(vault.TokenOAuthAccess, rawToken)
	if err != nil {
		return nil, nil, "", store.ErrNotFound
	}
	defer vault.Zero(kek)
	user, grantID, sc, wrapped, err := svc.s.OAuthAccessTokenUser(id)
	if err != nil {
		return nil, nil, "", err
	}
	dek, err = vault.UnwrapKey(kek, wrapped, vault.TokenWrapAAD(vault.TokenOAuthAccess, user.ID, id))
	if err != nil {
		return nil, nil, "", fmt.Errorf("unwrap oauth access key for user %d: %w", user.ID, err)
	}
	if err := store.DecryptUser(user, dek); err != nil {
		vault.Zero(dek)
		return nil, nil, "", err
	}
	svc.s.TouchOAuthGrant(grantID)
	return user, dek, sc, nil
}

// verifyPKCES256 validates RFC 7636 S256 code_verifier against code_challenge.
func verifyPKCES256(verifier, challenge string) bool {
	if len(verifier) < 43 || len(verifier) > 128 || challenge == "" {
		return false
	}
	sum := sha256.Sum256([]byte(verifier))
	computed := base64.RawURLEncoding.EncodeToString(sum[:])
	return subtle.ConstantTimeCompare([]byte(computed), []byte(challenge)) == 1
}
