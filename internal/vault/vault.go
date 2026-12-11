// Package vault holds Goaler's cryptography: password hashing and key
// derivation (Argon2id + HKDF-SHA256), authenticated field encryption
// (XChaCha20-Poly1305 with row-bound associated data), data-key wrapping,
// session-token splitting and human-readable recovery keys.
//
// Key hierarchy (see SECURITY.md for the full design):
//
//	password ──Argon2id──▶ master ──HKDF "goaler-v1-auth"────▶ auth verifier (SHA-256 stored)
//	                              └─HKDF "goaler-v1-kek-pw"──▶ KEK_pw ───────┐
//	recovery key ─────────HKDF "goaler-v1-kek-recovery"─────▶ KEK_recovery ─┼─wrap─▶ DEK (per user)
//	session token ────────HKDF "goaler-v1-session-key"──────▶ KEK_sess ─────┘          │
//	              └───────HKDF "goaler-v1-session-id"───────▶ session id (stored)      ▼
//	                                                              XChaCha20-Poly1305 field ciphertexts
//
// Nothing in this package touches the database; callers decide what is
// stored. Key-encryption keys (KEKs) and the data-encryption key (DEK) are
// plain []byte values that callers must Zero once they are done with them.
package vault

import (
	"crypto/rand"
	"crypto/subtle"
	"errors"
	"fmt"
)

// KeySize is the size in bytes of every symmetric key in the hierarchy
// (master secrets, KEKs, DEKs, raw session tokens and raw recovery keys).
const KeySize = 32

var (
	// ErrKeySize means a key had the wrong length.
	ErrKeySize = errors.New("vault: invalid key size")
	// ErrZeroKey means a key was all zeros: almost certainly one that was
	// already Zeroed (a request's DEK after the request ended), never a real
	// random key. It wraps ErrKeySize, so checks for ErrKeySize also match.
	ErrZeroKey = fmt.Errorf("%w: all-zero key", ErrKeySize)
	// ErrMalformed means a stored envelope or hash string could not be parsed.
	ErrMalformed = errors.New("vault: malformed ciphertext")
	// ErrDecrypt means authentication failed: wrong key, wrong associated
	// data (the ciphertext was moved to another user, table, column or row),
	// or the ciphertext was tampered with.
	ErrDecrypt = errors.New("vault: message authentication failed")
)

// Zero overwrites b with zeros. Use it (usually deferred) on every master
// secret, KEK and DEK once it is no longer needed.
//
// This is best-effort hygiene, not a guarantee: Go's garbage collector may
// already have copied the bytes, and strings derived from secrets cannot be
// cleared. It shortens the window in which a heap dump or core file holds key
// material; it does not defend against an attacker who can read process
// memory while a request is in flight.
func Zero(b []byte) { clear(b) }

// NewKey returns a fresh random 32-byte key (used for per-user DEKs).
func NewKey() ([]byte, error) {
	k := make([]byte, KeySize)
	if _, err := rand.Read(k); err != nil {
		return nil, fmt.Errorf("vault: random key: %w", err)
	}
	return k, nil
}

// checkKey rejects keys of the wrong size and all-zero keys, so a key that
// was Zeroed while still referenced (e.g. a DEK used after its request
// ended) fails closed instead of encrypting or decrypting under 0x00…00.
// It runs in constant time with respect to the key's contents.
func checkKey(k []byte) error {
	if len(k) != KeySize {
		return ErrKeySize
	}
	if subtle.ConstantTimeCompare(k, zeroKey[:]) == 1 {
		return ErrZeroKey
	}
	return nil
}

var zeroKey [KeySize]byte
