package vault

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base32"
	"errors"
	"fmt"
	"strings"
)

// Recovery keys are 256 random bits plus a 24-bit checksum, written in
// Crockford base32 (no I, L, O or U, so nothing is ambiguous to read aloud or
// copy by hand) as 14 groups of four characters:
//
//	7QXK-3M9V-…-A4TR
//
// The checksum only catches typos before a request is made; it is public
// information and adds no secrecy.
const (
	recoveryChecksumSize = 3
	recoveryGroup        = 4
	recoveryChars        = (KeySize + recoveryChecksumSize) * 8 / 5 // 56
	crockfordAlphabet    = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"
)

var crockford = base32.NewEncoding(crockfordAlphabet).WithPadding(base32.NoPadding)

var (
	// ErrRecoveryKeyFormat means the input is not shaped like a recovery key.
	ErrRecoveryKeyFormat = errors.New("vault: recovery key has the wrong format")
	// ErrRecoveryKeyChecksum means the input has a typo.
	ErrRecoveryKeyChecksum = errors.New("vault: recovery key checksum mismatch")
)

func recoveryChecksum(key []byte) []byte {
	h := sha256.New()
	h.Write([]byte("goaler-v1-recovery-check"))
	h.Write(key)
	return h.Sum(nil)[:recoveryChecksumSize]
}

// NewRecoveryKey returns a fresh recovery key as the raw 32 bytes (the
// caller must Zero them) and its display form, which is shown to the user
// once and never stored.
func NewRecoveryKey() (raw []byte, display string, err error) {
	raw = make([]byte, KeySize)
	if _, err := rand.Read(raw); err != nil {
		return nil, "", fmt.Errorf("vault: recovery key: %w", err)
	}
	return raw, FormatRecoveryKey(raw), nil
}

// FormatRecoveryKey renders a raw recovery key for display.
func FormatRecoveryKey(raw []byte) string {
	buf := make([]byte, 0, KeySize+recoveryChecksumSize)
	buf = append(append(buf, raw...), recoveryChecksum(raw)...)
	enc := crockford.EncodeToString(buf)
	Zero(buf)
	var b strings.Builder
	for i := 0; i < len(enc); i += recoveryGroup {
		if i > 0 {
			b.WriteByte('-')
		}
		b.WriteString(enc[i:min(i+recoveryGroup, len(enc))])
	}
	return b.String()
}

// ParseRecoveryKey accepts a recovery key the way people actually paste or
// type it: any case, with or without hyphens and whitespace, and with the
// Crockford look-alikes O→0 and I/L→1. It returns the raw key (Zero it).
func ParseRecoveryKey(s string) ([]byte, error) {
	var b strings.Builder
	for _, r := range strings.ToUpper(s) {
		switch {
		case r == '-' || r == ' ' || r == '\t' || r == '\n' || r == '\r':
			continue
		case r == 'O':
			r = '0'
		case r == 'I' || r == 'L':
			r = '1'
		}
		if r > 0x7f || !strings.ContainsRune(crockfordAlphabet, r) {
			return nil, ErrRecoveryKeyFormat
		}
		b.WriteRune(r)
	}
	if b.Len() != recoveryChars {
		return nil, ErrRecoveryKeyFormat
	}
	buf, err := crockford.DecodeString(b.String())
	if err != nil || len(buf) != KeySize+recoveryChecksumSize {
		Zero(buf)
		return nil, ErrRecoveryKeyFormat
	}
	raw := buf[:KeySize:KeySize]
	if subtle.ConstantTimeCompare(recoveryChecksum(raw), buf[KeySize:]) != 1 {
		Zero(buf)
		return nil, ErrRecoveryKeyChecksum
	}
	Zero(buf[KeySize:])
	if checkKey(raw) != nil {
		// All zeros: well-formed, but never a key this package issued.
		Zero(raw)
		return nil, ErrRecoveryKeyFormat
	}
	return raw, nil
}

// RecoveryKEK derives the key that wraps the DEK for recovery. The recovery
// key already has 256 bits of entropy, so a fast KDF is enough: there is no
// password to stretch. The caller must Zero the result.
func RecoveryKEK(raw []byte) ([]byte, error) {
	if err := checkKey(raw); err != nil {
		return nil, err
	}
	return hkdfKey(raw, nil, infoKEKRecovery), nil
}
