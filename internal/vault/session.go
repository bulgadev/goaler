package vault

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
)

// ErrBadToken means a session token is not a well-formed Goaler token.
var ErrBadToken = errors.New("vault: malformed session token")

// PATPrefix marks personal access tokens so users and secret scanners can
// recognize them at a glance. The 32 random bytes follow this prefix.
const PATPrefix = "glr_pat_"

// TokenDomain separates HKDF derivations and key-wrap AADs for distinct token
// classes so a token issued for one surface can never unwrap keys on another.
type TokenDomain string

const (
	TokenOAuthCode    TokenDomain = "oauth-code"
	TokenOAuthAccess  TokenDomain = "oauth-access"
	TokenOAuthRefresh TokenDomain = "oauth-refresh"
	TokenPAT          TokenDomain = "mcp-pat"
)

func (d TokenDomain) valid() bool {
	switch d {
	case TokenOAuthCode, TokenOAuthAccess, TokenOAuthRefresh, TokenPAT:
		return true
	}
	return false
}

// NewPAT returns a fresh personal access token (PATPrefix + 32 random bytes
// encoded as base64url). The server never stores it; see SplitToken.
func NewPAT() (string, error) {
	tok, err := NewSessionToken()
	if err != nil {
		return "", err
	}
	return PATPrefix + tok, nil
}

// SplitToken derives a database lookup id and a 32-byte key-encryption key
// from a domain-scoped bearer token. Domain separation guarantees that a token
// minted for one TokenDomain yields unrelated id and KEK values in any other
// domain (and unrelated to browser/app sessions). The caller must Zero kek.
func SplitToken(domain TokenDomain, token string) (id string, kek []byte, err error) {
	if !domain.valid() {
		return "", nil, ErrBadToken
	}
	body := token
	if domain == TokenPAT {
		var ok bool
		body, ok = strings.CutPrefix(token, PATPrefix)
		if !ok {
			return "", nil, ErrBadToken
		}
	}
	raw, err := base64.RawURLEncoding.DecodeString(body)
	if err != nil || len(raw) != KeySize {
		return "", nil, ErrBadToken
	}
	defer Zero(raw)
	idKey := hkdfKey(raw, nil, "goaler-v1-"+string(domain)+"-id")
	id = hex.EncodeToString(idKey)
	Zero(idKey)
	return id, hkdfKey(raw, nil, "goaler-v1-"+string(domain)+"-key"), nil
}

// TokenID derives only the database lookup id of a domain-scoped token.
func TokenID(domain TokenDomain, token string) (string, error) {
	id, kek, err := SplitToken(domain, token)
	Zero(kek)
	return id, err
}

// NewSessionToken returns a fresh bearer token: 32 random bytes, base64url
// encoded without padding (43 characters), for a cookie or Authorization
// header. The server never stores it; see SplitSessionToken.
func NewSessionToken() (string, error) {
	b := make([]byte, KeySize)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("vault: session token: %w", err)
	}
	defer Zero(b)
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// SplitSessionToken derives two independent values from a raw token:
//
//   - id: hex(HKDF(token, "goaler-v1-session-id")), the database primary key;
//   - kek: HKDF(token, "goaler-v1-session-key"), which wraps the user's DEK
//     for the lifetime of the session and is never stored.
//
// A database dump therefore holds session ids and wrapped DEKs but nothing
// that unwraps them; only the client holding the token can. The caller must
// Zero kek.
func SplitSessionToken(token string) (id string, kek []byte, err error) {
	raw, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil || len(raw) != KeySize {
		return "", nil, ErrBadToken
	}
	defer Zero(raw)
	idKey := hkdfKey(raw, nil, infoSessionID)
	id = hex.EncodeToString(idKey)
	Zero(idKey)
	return id, hkdfKey(raw, nil, infoSessionKey), nil
}

// SessionID derives only the database id of a token (for logout, where the
// DEK is not needed).
func SessionID(token string) (string, error) {
	id, kek, err := SplitSessionToken(token)
	Zero(kek)
	return id, err
}
