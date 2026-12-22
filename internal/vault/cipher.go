package vault

import (
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"strconv"
	"strings"

	"golang.org/x/crypto/chacha20poly1305"
)

// EnvelopePrefix starts every ciphertext this package produces. The version
// lets a future format (new cipher, key rotation) coexist with v1 rows.
const EnvelopePrefix = "enc:v1:"

// IsEncrypted reports whether s is a v1 envelope. It is a cheap syntactic
// check for diagnostics and tests; decryption never trusts it.
func IsEncrypted(s string) bool { return strings.HasPrefix(s, EnvelopePrefix) }

// FieldAAD is the associated data for one encrypted column value. Binding the
// owner, table, column and row means a ciphertext copied anywhere else in the
// database (another user, another column, another row) fails to decrypt.
func FieldAAD(userID int64, table, column string, rowID int64) string {
	return "goaler:v1:user:" + strconv.FormatInt(userID, 10) + ":" + table + ":" + column + ":" + strconv.FormatInt(rowID, 10)
}

// PasswordWrapAAD binds a password-wrapped DEK to its user.
func PasswordWrapAAD(userID int64) string {
	return "goaler:v1:dek:pw:user:" + strconv.FormatInt(userID, 10)
}

// RecoveryWrapAAD binds a recovery-wrapped DEK to its user.
func RecoveryWrapAAD(userID int64) string {
	return "goaler:v1:dek:recovery:user:" + strconv.FormatInt(userID, 10)
}

// SessionWrapAAD binds a session-wrapped DEK to its user and session.
func SessionWrapAAD(userID int64, sessionID string) string {
	return "goaler:v1:dek:sess:user:" + strconv.FormatInt(userID, 10) + ":" + sessionID
}

// TokenWrapAAD binds a domain-scoped token's wrapped DEK (OAuth code, access
// token, refresh token, or personal access token) to its domain, user and id.
func TokenWrapAAD(domain TokenDomain, userID int64, tokenID string) string {
	return "goaler:v1:dek:" + string(domain) + ":user:" + strconv.FormatInt(userID, 10) + ":" + tokenID
}

// ImagePart names one encrypted piece of an image; it is part of the
// associated data, so a thumbnail can't stand in for the full image.
type ImagePart string

const (
	ImageBlob  ImagePart = "blob"
	ImageThumb ImagePart = "thumb"
	ImageMeta  ImagePart = "meta"
)

// ImageAAD binds one part of an image to its owner and id. Image ids are
// random strings chosen before anything is written, so both the files and the
// metadata row can be bound from the first write.
func ImageAAD(userID int64, part ImagePart, imageID string) string {
	return "goaler:v1:user:" + strconv.FormatInt(userID, 10) + ":images:" + string(part) + ":" + imageID
}

// Seal encrypts plaintext under key with XChaCha20-Poly1305 and a fresh
// random 192-bit nonce, returning
//
//	enc:v1:<base64url(nonce || ciphertext || tag)>
//
// The 24-byte nonce makes random nonces safe for any realistic number of
// messages under one key, which is why XChaCha20 is used rather than AES-GCM
// (whose 96-bit random nonces need per-key message limits).
func Seal(key, plaintext []byte, aad string) (string, error) {
	if err := checkKey(key); err != nil {
		return "", err
	}
	aead, err := chacha20poly1305.NewX(key)
	if err != nil {
		return "", err
	}
	buf := make([]byte, chacha20poly1305.NonceSizeX, chacha20poly1305.NonceSizeX+len(plaintext)+chacha20poly1305.Overhead)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("vault: nonce: %w", err)
	}
	buf = aead.Seal(buf, buf[:chacha20poly1305.NonceSizeX], plaintext, []byte(aad))
	return EnvelopePrefix + base64.RawURLEncoding.EncodeToString(buf), nil
}

// Open authenticates and decrypts an envelope from Seal. It fails with
// ErrMalformed for anything that is not a v1 envelope and ErrDecrypt for a
// wrong key, wrong aad or modified bytes.
func Open(key []byte, envelope, aad string) ([]byte, error) {
	if err := checkKey(key); err != nil {
		return nil, err
	}
	body, ok := strings.CutPrefix(envelope, EnvelopePrefix)
	if !ok {
		return nil, ErrMalformed
	}
	raw, err := base64.RawURLEncoding.DecodeString(body)
	if err != nil || len(raw) < chacha20poly1305.NonceSizeX+chacha20poly1305.Overhead {
		return nil, ErrMalformed
	}
	aead, err := chacha20poly1305.NewX(key)
	if err != nil {
		return nil, err
	}
	nonce, ct := raw[:chacha20poly1305.NonceSizeX], raw[chacha20poly1305.NonceSizeX:]
	pt, err := aead.Open(ct[:0], nonce, ct, []byte(aad))
	if err != nil {
		return nil, ErrDecrypt
	}
	return pt, nil
}

// binaryV1 starts every SealBytes output, like EnvelopePrefix for strings.
const binaryV1 = 0x01

// SealBytes is Seal for binary files: the result is raw bytes, without the
// third that base64 would add.
//
//	0x01 || nonce(24) || ciphertext || tag(16)
func SealBytes(key, plaintext []byte, aad string) ([]byte, error) {
	if err := checkKey(key); err != nil {
		return nil, err
	}
	aead, err := chacha20poly1305.NewX(key)
	if err != nil {
		return nil, err
	}
	const head = 1 + chacha20poly1305.NonceSizeX
	buf := make([]byte, head, head+len(plaintext)+chacha20poly1305.Overhead)
	buf[0] = binaryV1
	if _, err := rand.Read(buf[1:head]); err != nil {
		return nil, fmt.Errorf("vault: nonce: %w", err)
	}
	return aead.Seal(buf, buf[1:head], plaintext, []byte(aad)), nil
}

// OpenBytes authenticates and decrypts the output of SealBytes, with the same
// errors as Open. sealed is left untouched.
func OpenBytes(key, sealed []byte, aad string) ([]byte, error) {
	if err := checkKey(key); err != nil {
		return nil, err
	}
	const head = 1 + chacha20poly1305.NonceSizeX
	if len(sealed) < head+chacha20poly1305.Overhead || sealed[0] != binaryV1 {
		return nil, ErrMalformed
	}
	aead, err := chacha20poly1305.NewX(key)
	if err != nil {
		return nil, err
	}
	pt, err := aead.Open(nil, sealed[1:head], sealed[head:], []byte(aad))
	if err != nil {
		return nil, ErrDecrypt
	}
	return pt, nil
}

// SealString is Seal for string values.
func SealString(key []byte, plaintext, aad string) (string, error) {
	return Seal(key, []byte(plaintext), aad)
}

// OpenString is Open for string values.
func OpenString(key []byte, envelope, aad string) (string, error) {
	pt, err := Open(key, envelope, aad)
	if err != nil {
		return "", err
	}
	s := string(pt)
	Zero(pt)
	return s, nil
}

// WrapKey encrypts a DEK under a KEK (the wrapped form is what gets stored).
func WrapKey(kek, dek []byte, aad string) (string, error) {
	if err := checkKey(dek); err != nil {
		return "", err
	}
	return Seal(kek, dek, aad)
}

// UnwrapKey recovers a DEK wrapped by WrapKey. The caller must Zero it.
func UnwrapKey(kek []byte, wrapped, aad string) ([]byte, error) {
	dek, err := Open(kek, wrapped, aad)
	if err != nil {
		return nil, err
	}
	if err := checkKey(dek); err != nil {
		Zero(dek)
		return nil, err
	}
	return dek, nil
}
