package vault

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
)

// ErrBadToken means a session token is not a well-formed Goaler token.
var ErrBadToken = errors.New("vault: malformed session token")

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
