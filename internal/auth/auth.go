// Package auth implements multi-user authentication (username + password with
// persistent SQLite sessions) and an optional per-user 4-digit passcode lock
// whose unlock state stays strictly in memory.
package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/bcrypt"

	"goaler/internal/store"
)

const (
	pinKey          = "pin_hash"
	SessionLifetime = 30 * 24 * time.Hour
)

var (
	ErrInvalidUsername    = errors.New("username must be 3 to 32 characters (letters, numbers, _ or -)")
	ErrInvalidPassword    = errors.New("password must be 8 to 72 characters")
	ErrInvalidEmail       = errors.New("invalid email address")
	ErrInvalidCredentials = errors.New("invalid username or password")
)

// dummyHash is compared when a username does not exist so response timing stays
// closer to a real password check.
var dummyHash, _ = bcrypt.GenerateFromPassword([]byte("goaler-dummy-password"), bcrypt.DefaultCost)

type attemptState struct {
	fails int
	until time.Time
}

type Service struct {
	s   *store.Store
	now func() time.Time

	mu          sync.Mutex
	loginLimits map[string]*attemptState
	pinLimits   map[int64]*attemptState
	pinSessions map[string]int64 // token -> userID (in-memory only)
}

func New(s *store.Store) *Service {
	return &Service{
		s:           s,
		now:         time.Now,
		loginLimits: map[string]*attemptState{},
		pinLimits:   map[int64]*attemptState{},
		pinSessions: map[string]int64{},
	}
}

func (a *Service) SetClock(now func() time.Time) { a.now = now }

// ---- validation ----

func ValidUsername(u string) bool {
	if len(u) < 3 || len(u) > 32 {
		return false
	}
	for i := 0; i < len(u); i++ {
		c := u[i]
		isAlphaNum := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
		if i == 0 && !isAlphaNum {
			return false
		}
		if !isAlphaNum && c != '_' && c != '-' {
			return false
		}
	}
	return true
}

func ValidPassword(p string) bool {
	return len(p) >= 8 && len(p) <= 72
}

func ValidEmail(e string) bool {
	e = strings.TrimSpace(e)
	if e == "" {
		return true // optional
	}
	if len(e) > 254 || strings.ContainsAny(e, " \t\r\n") {
		return false
	}
	at := strings.IndexByte(e, '@')
	if at <= 0 || at != strings.LastIndexByte(e, '@') {
		return false
	}
	dom := e[at+1:]
	return len(dom) >= 3 && strings.Contains(dom, ".") && !strings.HasPrefix(dom, ".") && !strings.HasSuffix(dom, ".")
}

// ValidPIN reports whether p is exactly four ASCII digits.
func ValidPIN(p string) bool {
	if len(p) != 4 {
		return false
	}
	for _, c := range []byte(p) {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// ---- accounts & persistent login sessions ----

func (a *Service) Register(username, password, email, timezone string) (*store.User, error) {
	username = strings.TrimSpace(username)
	email = strings.TrimSpace(email)
	if !ValidUsername(username) {
		return nil, ErrInvalidUsername
	}
	if !ValidPassword(password) {
		return nil, ErrInvalidPassword
	}
	if !ValidEmail(email) {
		return nil, ErrInvalidEmail
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return nil, fmt.Errorf("hash password: %w", err)
	}
	return a.s.CreateUser(username, string(hash), email, timezone)
}

func (a *Service) Login(username, password, rateKey string) (*store.User, time.Duration, error) {
	username = strings.TrimSpace(username)
	key := strings.ToLower(rateKey + ":" + username)

	a.mu.Lock()
	if st := a.loginLimits[key]; st != nil && a.now().Before(st.until) {
		wait := st.until.Sub(a.now())
		a.mu.Unlock()
		return nil, wait, nil
	}
	a.mu.Unlock()

	u, err := a.s.UserByUsername(username)
	if errors.Is(err, store.ErrNotFound) {
		_ = bcrypt.CompareHashAndPassword(dummyHash, []byte(password))
		wait := a.recordLoginFail(key)
		return nil, wait, ErrInvalidCredentials
	}
	if err != nil {
		return nil, 0, err
	}
	if bcrypt.CompareHashAndPassword([]byte(u.PasswordHash), []byte(password)) != nil {
		wait := a.recordLoginFail(key)
		return nil, wait, ErrInvalidCredentials
	}

	a.mu.Lock()
	delete(a.loginLimits, key)
	a.mu.Unlock()
	return u, 0, nil
}

func (a *Service) recordLoginFail(key string) time.Duration {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.loginLimits) > 10000 {
		a.pruneLimitsLocked()
	}
	st := a.loginLimits[key]
	if st == nil {
		st = &attemptState{}
		a.loginLimits[key] = st
	}
	st.fails++
	if d := backoff(st.fails); d > 0 {
		st.until = a.now().Add(d)
		return d
	}
	return 0
}

func (a *Service) pruneLimitsLocked() {
	now := a.now()
	for k, st := range a.loginLimits {
		if now.After(st.until) && st.fails < 5 {
			delete(a.loginLimits, k)
		}
	}
}

func (a *Service) ChangePassword(userID int64, currentPassword, newPassword, keepRawSessionToken string) error {
	if !ValidPassword(newPassword) {
		return ErrInvalidPassword
	}
	u, err := a.s.UserByID(userID)
	if err != nil {
		return err
	}
	if bcrypt.CompareHashAndPassword([]byte(u.PasswordHash), []byte(currentPassword)) != nil {
		return ErrInvalidCredentials
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(newPassword), bcrypt.DefaultCost)
	if err != nil {
		return fmt.Errorf("hash password: %w", err)
	}
	if err := a.s.UpdateUserPassword(userID, string(hash)); err != nil {
		return err
	}
	if keepRawSessionToken != "" {
		return a.s.DeleteOtherUserSessions(userID, hashToken(keepRawSessionToken))
	}
	return nil
}

func (a *Service) NewLoginSession(userID int64) (string, error) {
	tok := randomToken()
	expires := a.now().Add(SessionLifetime)
	if err := a.s.CreateSession(hashToken(tok), userID, expires); err != nil {
		return "", err
	}
	return tok, nil
}

func (a *Service) SessionUser(rawToken string) (*store.User, error) {
	if rawToken == "" {
		return nil, store.ErrNotFound
	}
	return a.s.SessionUser(hashToken(rawToken))
}

func (a *Service) DeleteLoginSession(rawToken string) error {
	if rawToken == "" {
		return nil
	}
	return a.s.DeleteSession(hashToken(rawToken))
}

// ---- per-user non-persistent 4-digit PIN lock ----

// backoff mirrors iOS: 5 misses -> 1 min, 6 -> 5 min, 7 -> 15 min, 8+ -> 1 h.
func backoff(fails int) time.Duration {
	switch {
	case fails < 5:
		return 0
	case fails == 5:
		return time.Minute
	case fails == 6:
		return 5 * time.Minute
	case fails == 7:
		return 15 * time.Minute
	}
	return time.Hour
}

func (a *Service) PINEnabled(userID int64) bool {
	h, err := a.s.ForUser(userID, "UTC").Setting(pinKey)
	return err == nil && h != ""
}

func (a *Service) CheckPIN(userID int64, pin string) (ok bool, wait time.Duration, err error) {
	a.mu.Lock()
	if st := a.pinLimits[userID]; st != nil && a.now().Before(st.until) {
		wait := st.until.Sub(a.now())
		a.mu.Unlock()
		return false, wait, nil
	}
	a.mu.Unlock()

	hash, err := a.s.ForUser(userID, "UTC").Setting(pinKey)
	if err != nil {
		return false, 0, err
	}
	if hash != "" && ValidPIN(pin) && bcrypt.CompareHashAndPassword([]byte(hash), []byte(pin)) == nil {
		a.mu.Lock()
		delete(a.pinLimits, userID)
		a.mu.Unlock()
		return true, 0, nil
	}

	a.mu.Lock()
	st := a.pinLimits[userID]
	if st == nil {
		st = &attemptState{}
		a.pinLimits[userID] = st
	}
	st.fails++
	d := backoff(st.fails)
	if d > 0 {
		st.until = a.now().Add(d)
	}
	a.mu.Unlock()
	return false, d, nil
}

func (a *Service) SetPIN(userID int64, pin string) error {
	if !ValidPIN(pin) {
		return fmt.Errorf("passcode must be 4 digits")
	}
	h, err := bcrypt.GenerateFromPassword([]byte(pin), bcrypt.DefaultCost)
	if err != nil {
		return err
	}
	return a.s.ForUser(userID, "UTC").SetSetting(pinKey, string(h))
}

func (a *Service) DisablePIN(userID int64) error {
	a.LockPIN(userID)
	a.mu.Lock()
	delete(a.pinLimits, userID)
	a.mu.Unlock()
	return a.s.ForUser(userID, "UTC").DeleteSetting(pinKey)
}

// LockPIN invalidates all in-memory PIN unlock tokens for userID.
func (a *Service) LockPIN(userID int64) {
	a.mu.Lock()
	for tok, uid := range a.pinSessions {
		if uid == userID {
			delete(a.pinSessions, tok)
		}
	}
	a.mu.Unlock()
}

// RevokePINToken invalidates a single in-memory PIN unlock token.
func (a *Service) RevokePINToken(tok string) {
	if tok == "" {
		return
	}
	a.mu.Lock()
	delete(a.pinSessions, tok)
	a.mu.Unlock()
}

func (a *Service) NewPINSession(userID int64) string {
	tok := randomToken()
	a.mu.Lock()
	a.pinSessions[tok] = userID
	a.mu.Unlock()
	return tok
}

func (a *Service) ValidPINSession(userID int64, tok string) bool {
	if tok == "" {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	uid, ok := a.pinSessions[tok]
	return ok && uid == userID
}

func randomToken() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

func hashToken(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}
