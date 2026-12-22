package vault

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"strings"
	"testing"
)

// fast keeps tests quick; production uses DefaultParams.
var fast = Params{Memory: 64, Time: 1, Threads: 1}

func mustKey(t *testing.T) []byte {
	t.Helper()
	k, err := NewKey()
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func TestDefaultParamsAreOWASP(t *testing.T) {
	if DefaultParams != (Params{Memory: 65536, Time: 3, Threads: 1}) {
		t.Fatalf("DefaultParams = %+v", DefaultParams)
	}
	if err := DefaultParams.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, p := range []Params{{0, 1, 1}, {64, 0, 1}, {64, 1, 0}, {7, 1, 1}, {maxMemoryKiB + 1, 1, 1}} {
		if p.Validate() == nil {
			t.Errorf("Validate(%+v) accepted", p)
		}
	}
}

func TestPasswordHashFormatAndVerify(t *testing.T) {
	hash, kek, err := HashPassword("correct horse", fast)
	if err != nil {
		t.Fatal(err)
	}
	defer Zero(kek)
	parts := strings.Split(hash, "$")
	if len(parts) != 5 || parts[0] != "argon2id" || parts[1] != "v=19" || parts[2] != "m=64,t=1,p=1" {
		t.Fatalf("hash format = %q", hash)
	}
	if len(kek) != KeySize {
		t.Fatalf("kek len = %d", len(kek))
	}

	got, ok, err := VerifyPassword(hash, "correct horse")
	if err != nil || !ok || !bytes.Equal(got, kek) {
		t.Fatalf("verify right password: ok=%v err=%v same=%v", ok, err, bytes.Equal(got, kek))
	}
	if got, ok, err := VerifyPassword(hash, "correct horsE"); err != nil || ok || got != nil {
		t.Fatalf("verify wrong password: ok=%v err=%v kek=%v", ok, err, got)
	}

	// Same password, new salt: different hash and different KEK.
	hash2, kek2, _ := HashPassword("correct horse", fast)
	if hash2 == hash || bytes.Equal(kek2, kek) {
		t.Fatal("salt did not randomize hash/KEK")
	}

	// Production parameters are encoded and honored on verify.
	hp, kp, err := HashPassword("pw", DefaultParams)
	if err != nil || !strings.Contains(hp, "$m=65536,t=3,p=1$") {
		t.Fatalf("default hash = %q %v", hp, err)
	}
	if k, ok, _ := VerifyPassword(hp, "pw"); !ok || !bytes.Equal(k, kp) {
		t.Fatal("default-params verify failed")
	}
	if !NeedsRehash(hash, DefaultParams) || NeedsRehash(hp, DefaultParams) || NeedsRehash(hash, fast) == true {
		t.Fatal("NeedsRehash wrong")
	}
}

// The stored digest and the KEK come from the same Argon2id output but
// different HKDF labels: neither equals (or hashes to) the other.
func TestDomainSeparation(t *testing.T) {
	hash, kek, _ := HashPassword("pw-123456", fast)
	parts := strings.Split(hash, "$")
	salt, _ := base64.RawStdEncoding.DecodeString(parts[3])
	digest, _ := base64.RawStdEncoding.DecodeString(parts[4])

	m := master("pw-123456", salt, fast)
	verifier := hkdfKey(m, salt, infoAuth)
	if sum := sha256.Sum256(verifier); !bytes.Equal(sum[:], digest) {
		t.Fatal("stored digest is not SHA-256(HKDF(master, salt, auth))")
	}
	if bytes.Equal(verifier, kek) || bytes.Equal(digest, kek) || bytes.Equal(m, kek) || bytes.Equal(m, verifier) {
		t.Fatal("auth verifier, master and KEK must all differ")
	}
	if !bytes.Equal(hkdfKey(m, salt, infoKEKPassword), kek) {
		t.Fatal("KEK is not HKDF(master, salt, kek-pw)")
	}
	labels := []string{infoAuth, infoKEKPassword, infoKEKRecovery, infoSessionID, infoSessionKey}
	seen := map[string]bool{}
	for _, l := range labels {
		k := string(hkdfKey(m, salt, l))
		if seen[k] {
			t.Fatalf("label %q collides", l)
		}
		seen[k] = true
	}
}

func TestVerifyPasswordRejectsBadHashes(t *testing.T) {
	if _, _, err := VerifyPassword("$2a$10$abcdefghijklmnopqrstuv", "x"); !errors.Is(err, ErrLegacyHash) {
		t.Fatalf("bcrypt hash: %v", err)
	}
	for _, h := range []string{
		"", "hash", "argon2id$v=19$m=64,t=1,p=1$c2FsdHNhbHQ$",
		"argon2id$v=18$m=64,t=1,p=1$c2FsdHNhbHRzYWx0$AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA",
		"argon2id$v=19$m=99999999,t=1,p=1$c2FsdHNhbHRzYWx0$AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA",
		"argon2id$v=19$m=64,t=1,p=300$c2FsdHNhbHRzYWx0$AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA",
		"argon2id$v=19$m=64,t=1,x=1$c2FsdHNhbHRzYWx0$AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA",
	} {
		if _, ok, err := VerifyPassword(h, "x"); ok || !errors.Is(err, ErrMalformed) {
			t.Errorf("VerifyPassword(%q) ok=%v err=%v", h, ok, err)
		}
	}
	for _, h := range []string{"$2a$x", "$2b$x", "$2y$x"} {
		if !IsLegacyHash(h) {
			t.Errorf("IsLegacyHash(%q) = false", h)
		}
	}
	if IsLegacyHash("argon2id$v=19$") {
		t.Error("argon2id hash reported as legacy")
	}
}

func TestSealOpenRoundTrip(t *testing.T) {
	key := mustKey(t)
	aad := FieldAAD(7, "notes", "body", 42)
	if aad != "goaler:v1:user:7:notes:body:42" {
		t.Fatalf("FieldAAD = %q", aad)
	}
	for _, pt := range []string{"", "hello", strings.Repeat("ü✓", 5000), "enc:v1:looks-like-a-ciphertext"} {
		env, err := SealString(key, pt, aad)
		if err != nil {
			t.Fatal(err)
		}
		if !IsEncrypted(env) || strings.Contains(env, "hello") {
			t.Fatalf("envelope %q", env[:min(len(env), 40)])
		}
		got, err := OpenString(key, env, aad)
		if err != nil || got != pt {
			t.Fatalf("round trip %q: got %q err %v", pt[:min(len(pt), 20)], got[:min(len(got), 20)], err)
		}
	}
	// Fresh nonce per encryption.
	a, _ := SealString(key, "same", aad)
	b, _ := SealString(key, "same", aad)
	if a == b {
		t.Fatal("two seals of the same plaintext must differ")
	}
	raw, _ := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(a, EnvelopePrefix))
	if len(raw) != 24+len("same")+16 {
		t.Fatalf("envelope body = %d bytes, want nonce(24)+pt+tag(16)", len(raw))
	}
}

func TestOpenRejections(t *testing.T) {
	key, other := mustKey(t), mustKey(t)
	aad := FieldAAD(1, "goals", "title", 1)
	env, _ := SealString(key, "secret goal", aad)

	if _, err := OpenString(other, env, aad); !errors.Is(err, ErrDecrypt) {
		t.Errorf("wrong key: %v", err)
	}
	for _, wrong := range []string{
		FieldAAD(2, "goals", "title", 1), // another user
		FieldAAD(1, "notes", "title", 1), // another table
		FieldAAD(1, "goals", "kind", 1),  // another column
		FieldAAD(1, "goals", "title", 2), // another row
	} {
		if _, err := OpenString(key, env, wrong); !errors.Is(err, ErrDecrypt) {
			t.Errorf("aad %q: %v", wrong, err)
		}
	}

	raw, _ := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(env, EnvelopePrefix))
	flip := func(i int) string {
		b := bytes.Clone(raw)
		b[i] ^= 0x01
		return EnvelopePrefix + base64.RawURLEncoding.EncodeToString(b)
	}
	for name, i := range map[string]int{"nonce": 0, "ciphertext": 24, "tag": len(raw) - 1} {
		if _, err := OpenString(key, flip(i), aad); !errors.Is(err, ErrDecrypt) {
			t.Errorf("tampered %s: %v", name, err)
		}
	}
	truncated := EnvelopePrefix + base64.RawURLEncoding.EncodeToString(raw[:len(raw)-1])
	if _, err := OpenString(key, truncated, aad); !errors.Is(err, ErrDecrypt) {
		t.Errorf("truncated: %v", err)
	}
	for _, bad := range []string{"", "secret goal", "enc:v2:" + strings.TrimPrefix(env, EnvelopePrefix), EnvelopePrefix + "!!!", EnvelopePrefix + "AAAA"} {
		if _, err := OpenString(key, bad, aad); !errors.Is(err, ErrMalformed) {
			t.Errorf("Open(%q) = %v, want ErrMalformed", bad, err)
		}
	}
	if _, err := SealString(key[:16], "x", aad); !errors.Is(err, ErrKeySize) {
		t.Errorf("short key: %v", err)
	}
}

func TestWrapUnwrap(t *testing.T) {
	kek, dek := mustKey(t), mustKey(t)
	w, err := WrapKey(kek, dek, PasswordWrapAAD(5))
	if err != nil {
		t.Fatal(err)
	}
	got, err := UnwrapKey(kek, w, PasswordWrapAAD(5))
	if err != nil || !bytes.Equal(got, dek) {
		t.Fatalf("unwrap: %v", err)
	}
	if _, err := UnwrapKey(kek, w, PasswordWrapAAD(6)); !errors.Is(err, ErrDecrypt) {
		t.Fatal("password wrap moved to another user must fail")
	}
	if _, err := UnwrapKey(kek, w, RecoveryWrapAAD(5)); !errors.Is(err, ErrDecrypt) {
		t.Fatal("password wrap used as recovery wrap must fail")
	}
	sw, _ := WrapKey(kek, dek, SessionWrapAAD(5, "abc"))
	if _, err := UnwrapKey(kek, sw, SessionWrapAAD(5, "abd")); !errors.Is(err, ErrDecrypt) {
		t.Fatal("session wrap moved to another session must fail")
	}
	if _, err := WrapKey(kek, dek[:31], PasswordWrapAAD(5)); !errors.Is(err, ErrKeySize) {
		t.Fatal("wrapping a short DEK must fail")
	}
	notKey, _ := Seal(kek, []byte("short"), PasswordWrapAAD(5))
	if _, err := UnwrapKey(kek, notKey, PasswordWrapAAD(5)); !errors.Is(err, ErrKeySize) {
		t.Fatal("unwrapping a non-key must fail")
	}
	if got := SessionWrapAAD(5, "abc"); got != "goaler:v1:dek:sess:user:5:abc" {
		t.Fatalf("SessionWrapAAD = %q", got)
	}
	if got := RecoveryWrapAAD(5); got != "goaler:v1:dek:recovery:user:5" {
		t.Fatalf("RecoveryWrapAAD = %q", got)
	}
}

func TestSessionTokenSplit(t *testing.T) {
	tok, err := NewSessionToken()
	if err != nil || len(tok) != 43 {
		t.Fatalf("token %q %v", tok, err)
	}
	id, kek, err := SplitSessionToken(tok)
	if err != nil || len(id) != 64 || len(kek) != KeySize {
		t.Fatalf("split: id=%q kek=%d err=%v", id, len(kek), err)
	}
	id2, kek2, _ := SplitSessionToken(tok)
	if id != id2 || !bytes.Equal(kek, kek2) {
		t.Fatal("split must be deterministic")
	}
	if idOnly, _ := SessionID(tok); idOnly != id {
		t.Fatal("SessionID mismatch")
	}
	// id and KEK are independent derivations (not each other, not the token).
	raw, _ := base64.RawURLEncoding.DecodeString(tok)
	if strings.Contains(id, tok) || bytes.Equal(kek, raw) || id == strings.ToLower(string(kek)) {
		t.Fatal("id/kek leak the token")
	}
	sum := sha256.Sum256([]byte(tok))
	if id == string(sum[:]) {
		t.Fatal("id must not be the legacy sha256 token hash")
	}
	other, _ := NewSessionToken()
	if oid, _, _ := SplitSessionToken(other); oid == id {
		t.Fatal("different tokens share an id")
	}
	for _, bad := range []string{"", "short", tok + "A", strings.Repeat("!", 43), base64.RawURLEncoding.EncodeToString(make([]byte, 31))} {
		if _, _, err := SplitSessionToken(bad); !errors.Is(err, ErrBadToken) {
			t.Errorf("SplitSessionToken(%q) = %v", bad, err)
		}
	}
}

func TestRecoveryKeyFormatAndParse(t *testing.T) {
	raw, display, err := NewRecoveryKey()
	if err != nil {
		t.Fatal(err)
	}
	groups := strings.Split(display, "-")
	if len(groups) != 14 {
		t.Fatalf("display %q has %d groups", display, len(groups))
	}
	for _, g := range groups {
		if len(g) != 4 || strings.ContainsAny(g, "ILOU") || strings.ToUpper(g) != g {
			t.Fatalf("bad group %q in %q", g, display)
		}
	}

	compact := strings.ReplaceAll(display, "-", "")
	spaced := strings.Join(groups, " ")
	confusable := strings.NewReplacer("0", "o", "1", "l").Replace(strings.ToLower(display))
	for _, in := range []string{display, strings.ToLower(display), compact, " " + spaced + "\n", confusable} {
		got, err := ParseRecoveryKey(in)
		if err != nil || !bytes.Equal(got, raw) {
			t.Fatalf("ParseRecoveryKey(%q) = %v", in, err)
		}
	}

	// A single typo is caught by the checksum.
	typo := []byte(compact)
	if typo[10] == 'A' {
		typo[10] = 'B'
	} else {
		typo[10] = 'A'
	}
	if _, err := ParseRecoveryKey(string(typo)); !errors.Is(err, ErrRecoveryKeyChecksum) {
		t.Fatalf("typo: %v", err)
	}
	for _, bad := range []string{"", "ABCD-EFGH", compact + "0", compact[:55], strings.Replace(compact, compact[:1], "U", 1), compact[:55] + "é"} {
		if _, err := ParseRecoveryKey(bad); err == nil {
			t.Errorf("ParseRecoveryKey(%q) accepted", bad)
		}
	}

	k1, _ := RecoveryKEK(raw)
	k2, _ := RecoveryKEK(raw)
	if !bytes.Equal(k1, k2) || bytes.Equal(k1, raw) {
		t.Fatal("RecoveryKEK must be deterministic and differ from the raw key")
	}
	if _, err := RecoveryKEK(raw[:5]); !errors.Is(err, ErrKeySize) {
		t.Fatal("short recovery key accepted")
	}
}

func TestZero(t *testing.T) {
	b := []byte{1, 2, 3}
	Zero(b)
	if !bytes.Equal(b, []byte{0, 0, 0}) {
		t.Fatal("Zero did not clear")
	}
	Zero(nil)
}

// A DEK zeroed while still referenced (a request's key after the request
// ended) must never encrypt, decrypt, wrap or be unwrapped.
func TestZeroKeysAreRejected(t *testing.T) {
	zero := make([]byte, KeySize)
	key := mustKey(t)
	isZeroErr := func(err error) bool { return errors.Is(err, ErrZeroKey) && errors.Is(err, ErrKeySize) }

	if _, err := Seal(zero, []byte("x"), "aad"); !isZeroErr(err) {
		t.Fatalf("Seal with zero key: %v", err)
	}
	env, _ := Seal(key, []byte("x"), "aad")
	if _, err := Open(zero, env, "aad"); !isZeroErr(err) {
		t.Fatalf("Open with zero key: %v", err)
	}
	if _, err := WrapKey(key, zero, "aad"); !isZeroErr(err) {
		t.Fatalf("WrapKey of zero DEK: %v", err)
	}
	if _, err := WrapKey(zero, key, "aad"); !isZeroErr(err) {
		t.Fatalf("WrapKey under zero KEK: %v", err)
	}
	// A wrap of an all-zero DEK (made by hand: WrapKey refuses) must not unwrap.
	wrappedZero, _ := Seal(key, zero, "aad")
	if _, err := UnwrapKey(key, wrappedZero, "aad"); !isZeroErr(err) {
		t.Fatalf("UnwrapKey of zero DEK: %v", err)
	}
	if _, err := RecoveryKEK(zero); !isZeroErr(err) {
		t.Fatalf("RecoveryKEK of zero key: %v", err)
	}
	if _, err := ParseRecoveryKey(FormatRecoveryKey(zero)); !errors.Is(err, ErrRecoveryKeyFormat) {
		t.Fatalf("ParseRecoveryKey of an all-zero key: %v", err)
	}
	// Zeroing a live key in place (end of request) locks it.
	live := mustKey(t)
	Zero(live)
	if _, err := SealString(live, "x", "aad"); !isZeroErr(err) {
		t.Fatalf("Seal after Zero: %v", err)
	}
}

func TestSealBytes(t *testing.T) {
	key := mustKey(t)
	aad := ImageAAD(7, ImageBlob, "abc")
	if aad != "goaler:v1:user:7:images:blob:abc" {
		t.Fatalf("aad = %q", aad)
	}
	for _, pt := range [][]byte{nil, []byte("x"), bytes.Repeat([]byte("pixels"), 5000)} {
		sealed, err := SealBytes(key, pt, aad)
		if err != nil {
			t.Fatal(err)
		}
		if len(sealed) != 1+24+len(pt)+16 || sealed[0] != 1 {
			t.Fatalf("sealed %d bytes into %d, version %d", len(pt), len(sealed), sealed[0])
		}
		if len(pt) > 1 && bytes.Contains(sealed, []byte("pixels")) {
			t.Fatal("plaintext visible")
		}
		got, err := OpenBytes(key, sealed, aad)
		if err != nil || !bytes.Equal(got, pt) {
			t.Fatalf("round trip: %v", err)
		}

		for _, other := range []string{ImageAAD(8, ImageBlob, "abc"), ImageAAD(7, ImageThumb, "abc"), ImageAAD(7, ImageMeta, "abc"), ImageAAD(7, ImageBlob, "abd"), ""} {
			if _, err := OpenBytes(key, sealed, other); !errors.Is(err, ErrDecrypt) {
				t.Fatalf("aad %q: %v", other, err)
			}
		}
		if _, err := OpenBytes(mustKey(t), sealed, aad); !errors.Is(err, ErrDecrypt) {
			t.Fatalf("wrong key: %v", err)
		}
		for _, i := range []int{1, 24, 25, len(sealed) - 1} {
			bad := bytes.Clone(sealed)
			bad[i] ^= 1
			if _, err := OpenBytes(key, bad, aad); !errors.Is(err, ErrDecrypt) {
				t.Fatalf("flipped byte %d: %v", i, err)
			}
		}
		// Failed attempts leave the input usable.
		if _, err := OpenBytes(key, sealed, aad); err != nil {
			t.Fatalf("after failed attempts: %v", err)
		}
	}
	a, _ := SealBytes(key, []byte("same"), aad)
	b, _ := SealBytes(key, []byte("same"), aad)
	if bytes.Equal(a, b) {
		t.Fatal("nonce reused")
	}
	a[0] = 2
	for _, bad := range [][]byte{nil, {1}, make([]byte, 40), a, []byte("enc:v1:" + strings.Repeat("A", 60))} {
		if _, err := OpenBytes(key, bad, aad); !errors.Is(err, ErrMalformed) {
			t.Fatalf("malformed %d bytes: %v", len(bad), err)
		}
	}
	for _, k := range [][]byte{nil, key[:31], make([]byte, KeySize)} {
		if _, err := SealBytes(k, []byte("x"), aad); !errors.Is(err, ErrKeySize) {
			t.Fatalf("SealBytes with bad key: %v", err)
		}
		if _, err := OpenBytes(k, b, aad); !errors.Is(err, ErrKeySize) {
			t.Fatalf("OpenBytes with bad key: %v", err)
		}
	}
}
