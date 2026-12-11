package vault

import (
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"golang.org/x/crypto/argon2"
)

// HKDF info strings. Each derived key has its own label, so a key derived for
// one purpose can never be confused with (or reveal) a key for another.
const (
	infoAuth        = "goaler-v1-auth"
	infoKEKPassword = "goaler-v1-kek-pw"
	infoKEKRecovery = "goaler-v1-kek-recovery"
	infoSessionID   = "goaler-v1-session-id"
	infoSessionKey  = "goaler-v1-session-key"
)

const (
	saltSize   = 16
	hashPrefix = "argon2id$"

	// Upper bounds accepted when parsing a stored hash, so a corrupted or
	// hostile row cannot make one login allocate gigabytes or spin for minutes.
	maxMemoryKiB = 1 << 20 // 1 GiB
	maxTime      = 64
	maxThreads   = 64
)

// Params are Argon2id cost parameters. Memory is in KiB.
type Params struct {
	Memory  uint32
	Time    uint32
	Threads uint8
}

// DefaultParams follow the OWASP Password Storage Cheat Sheet's Argon2id
// recommendation for a single-core budget: 64 MiB, 3 passes, 1 lane.
var DefaultParams = Params{Memory: 64 * 1024, Time: 3, Threads: 1}

// Validate reports whether p is structurally usable by Argon2id. It does not
// enforce a minimum strength: tests deliberately use tiny parameters.
func (p Params) Validate() error {
	switch {
	case p.Threads < 1 || p.Threads > maxThreads:
		return fmt.Errorf("vault: argon2 threads %d out of range", p.Threads)
	case p.Time < 1 || p.Time > maxTime:
		return fmt.Errorf("vault: argon2 time %d out of range", p.Time)
	case p.Memory < 8*uint32(p.Threads) || p.Memory > maxMemoryKiB:
		return fmt.Errorf("vault: argon2 memory %d KiB out of range", p.Memory)
	}
	return nil
}

// ErrLegacyHash is returned by VerifyPassword for a bcrypt hash: the caller
// must verify it with bcrypt and then upgrade the account.
var ErrLegacyHash = errors.New("vault: legacy bcrypt hash")

// IsLegacyHash reports whether h is a bcrypt hash from before encryption at
// rest ($2a$, $2b$ or $2y$).
func IsLegacyHash(h string) bool {
	return strings.HasPrefix(h, "$2a$") || strings.HasPrefix(h, "$2b$") || strings.HasPrefix(h, "$2y$")
}

// hkdfKey derives a 32-byte subkey. The arguments are always valid for
// SHA-256 (output far below 255*32 bytes), so an error is a programming bug.
func hkdfKey(secret, salt []byte, info string) []byte {
	k, err := hkdf.Key(sha256.New, secret, salt, info, KeySize)
	if err != nil {
		panic("vault: hkdf: " + err.Error())
	}
	return k
}

// master runs Argon2id. The result must be zeroed by the caller.
func master(password string, salt []byte, p Params) []byte {
	return argon2.IDKey([]byte(password), salt, p.Time, p.Memory, p.Threads, KeySize)
}

// splitMaster derives the stored-verifier digest and KEK_pw from one Argon2id
// output. The verifier only proves knowledge of the password; KEK_pw (which
// never leaves memory) unwraps the user's DEK. HKDF domain separation means
// the stored digest reveals nothing about KEK_pw.
func splitMaster(m, salt []byte) (digest [sha256.Size]byte, kek []byte) {
	verifier := hkdfKey(m, salt, infoAuth)
	digest = sha256.Sum256(verifier)
	Zero(verifier)
	return digest, hkdfKey(m, salt, infoKEKPassword)
}

// HashPassword derives a new self-describing password hash and the matching
// password KEK from a fresh random salt. The hash looks like
//
//	argon2id$v=19$m=65536,t=3,p=1$<salt>$<SHA-256(auth verifier)>
//
// (unpadded standard base64). The caller must Zero kek.
func HashPassword(password string, p Params) (hash string, kek []byte, err error) {
	if err := p.Validate(); err != nil {
		return "", nil, err
	}
	salt := make([]byte, saltSize)
	if _, err := rand.Read(salt); err != nil {
		return "", nil, fmt.Errorf("vault: salt: %w", err)
	}
	m := master(password, salt, p)
	defer Zero(m)
	digest, kek := splitMaster(m, salt)
	b64 := base64.RawStdEncoding
	hash = fmt.Sprintf("%sv=%d$m=%d,t=%d,p=%d$%s$%s",
		hashPrefix, argon2.Version, p.Memory, p.Time, p.Threads,
		b64.EncodeToString(salt), b64.EncodeToString(digest[:]))
	return hash, kek, nil
}

// VerifyPassword checks password against a hash from HashPassword using the
// parameters recorded in the hash. On success it returns KEK_pw (the caller
// must Zero it). A wrong password returns ok=false and a nil error; err is
// reserved for unparseable hashes (ErrMalformed) and bcrypt hashes
// (ErrLegacyHash).
func VerifyPassword(hash, password string) (kek []byte, ok bool, err error) {
	if IsLegacyHash(hash) {
		return nil, false, ErrLegacyHash
	}
	p, salt, want, err := parseHash(hash)
	if err != nil {
		return nil, false, err
	}
	m := master(password, salt, p)
	defer Zero(m)
	digest, kek := splitMaster(m, salt)
	if subtle.ConstantTimeCompare(digest[:], want) != 1 {
		Zero(kek)
		return nil, false, nil
	}
	return kek, true, nil
}

// BurnPassword runs one Argon2id derivation with p and throws the result
// away. Login calls it for unknown usernames so the response takes as long
// as a real check and does not reveal which usernames exist.
func BurnPassword(password string, p Params) {
	salt := make([]byte, saltSize)
	Zero(master(password, salt, p))
}

// NeedsRehash reports whether hash was made with parameters different from p
// (for example after DefaultParams were raised), so a successful login can
// transparently re-derive it.
func NeedsRehash(hash string, p Params) bool {
	hp, _, _, err := parseHash(hash)
	return err != nil || hp != p
}

func parseHash(hash string) (p Params, salt, digest []byte, err error) {
	rest, ok := strings.CutPrefix(hash, hashPrefix)
	if !ok {
		return p, nil, nil, ErrMalformed
	}
	parts := strings.Split(rest, "$")
	if len(parts) != 4 || parts[0] != "v="+strconv.Itoa(argon2.Version) {
		return p, nil, nil, ErrMalformed
	}
	var m, t, th uint64
	for _, kv := range strings.Split(parts[1], ",") {
		k, v, ok := strings.Cut(kv, "=")
		if !ok {
			return p, nil, nil, ErrMalformed
		}
		n, err := strconv.ParseUint(v, 10, 32)
		if err != nil {
			return p, nil, nil, ErrMalformed
		}
		switch k {
		case "m":
			m = n
		case "t":
			t = n
		case "p":
			th = n
		default:
			return p, nil, nil, ErrMalformed
		}
	}
	if th > maxThreads {
		return p, nil, nil, ErrMalformed
	}
	p = Params{Memory: uint32(m), Time: uint32(t), Threads: uint8(th)}
	if p.Validate() != nil {
		return p, nil, nil, ErrMalformed
	}
	b64 := base64.RawStdEncoding
	salt, err1 := b64.DecodeString(parts[2])
	digest, err2 := b64.DecodeString(parts[3])
	if err1 != nil || err2 != nil || len(salt) < 8 || len(digest) != sha256.Size {
		return p, nil, nil, ErrMalformed
	}
	return p, salt, digest, nil
}
