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

// attemptState tracks failed attempts for one rate-limit key.
type attemptState struct {
	fails       int
	until       time.Time // locked out until this instant (zero if not locked)
	lastAttempt time.Time
}

// Login throttling uses two independent limits:
//   - per ip:username, with the iOS-style backoff (5 misses -> 1 min ... 8+ -> 1 h);
//   - per username across all IPs, deliberately gentler (see userBackoff) so a
//     distributed attacker is slowed down without being able to lock the real
//     user out for an hour with a handful of requests.
const (
	userLimitWindow = 15 * time.Minute // per-username failures decay after this much quiet
	signupLimit     = 5                // sign-ups per IP per signupWindow
	signupWindow    = time.Hour
	pruneIdle       = time.Hour        // drop expired limit entries idle at least this long
	pruneEvery      = 10 * time.Minute // opportunistic prune interval
	maxLimitEntries = 10000            // prune immediately when a map grows past this
)

type Service struct {
	s   *store.Store
	now func() time.Time

	mu           sync.Mutex
	loginLimits  map[string]*attemptState // "ip:username"
	userLimits   map[string]*attemptState // "username" (all IPs)
	pinLimits    map[int64]*attemptState
	pwLimits     map[int64]*attemptState  // password change, per user
	signupLimits map[string]*attemptState // per IP; fails = sign-ups in window, until = window end
	lastPrune    time.Time
	pinSessions  map[string]int64 // token -> userID (in-memory only)
}

func New(s *store.Store) *Service {
	return &Service{
		s:            s,
		now:          time.Now,
		loginLimits:  map[string]*attemptState{},
		userLimits:   map[string]*attemptState{},
		pinLimits:    map[int64]*attemptState{},
		pwLimits:     map[int64]*attemptState{},
		signupLimits: map[string]*attemptState{},
		pinSessions:  map[string]int64{},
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

// ---- attempt limiting ----

// reservation is one pre-counted attempt. Attempts are counted under a.mu
// before the slow DB lookup + bcrypt run, so concurrent requests cannot all
// slip past the threshold while the first ones are still being verified.
type reservation struct {
	st        *attemptState
	prevUntil time.Time
	setUntil  time.Time
	wait      time.Duration // lockout triggered by this attempt (0 if none)
}

func limitEntry[K comparable](m map[K]*attemptState, k K) *attemptState {
	st := m[k]
	if st == nil {
		st = &attemptState{}
		m[k] = st
	}
	return st
}

// lockRemaining returns how long st is still locked out (0 if not locked).
func lockRemaining(st *attemptState, now time.Time) time.Duration {
	if st != nil && now.Before(st.until) {
		return st.until.Sub(now)
	}
	return 0
}

// reserveLocked pre-counts one attempt against st. Caller holds a.mu and has
// already checked lockRemaining.
func reserveLocked(st *attemptState, now time.Time, policy func(int) time.Duration) reservation {
	r := reservation{st: st, prevUntil: st.until}
	st.fails++
	st.lastAttempt = now
	if d := policy(st.fails); d > 0 {
		st.until = now.Add(d)
		r.setUntil = st.until
		r.wait = d
	}
	return r
}

// undoLocked rolls a pre-counted attempt back (unexpected infrastructure error,
// or a success that must not count as a failure). Caller holds a.mu.
func (r reservation) undoLocked() {
	if r.st == nil {
		return
	}
	if r.st.fails > 0 {
		r.st.fails--
	}
	if !r.setUntil.IsZero() && r.st.until.Equal(r.setUntil) {
		r.st.until = r.prevUntil
	}
}

func (a *Service) undo(rs ...reservation) {
	a.mu.Lock()
	for _, r := range rs {
		r.undoLocked()
	}
	a.mu.Unlock()
}

// maybePruneLocked prunes stale limit entries every pruneEvery, or right away
// when any map has grown past maxLimitEntries. Caller holds a.mu.
func (a *Service) maybePruneLocked(now time.Time) {
	if now.Sub(a.lastPrune) >= pruneEvery ||
		len(a.loginLimits) > maxLimitEntries || len(a.userLimits) > maxLimitEntries ||
		len(a.pinLimits) > maxLimitEntries || len(a.pwLimits) > maxLimitEntries ||
		len(a.signupLimits) > maxLimitEntries {
		a.pruneLimitsLocked()
	}
}

// pruneLimitsLocked drops entries whose lockout has expired and that have been
// idle for over an hour, whatever their failure count. Recently touched entries
// (including ones still below the lockout threshold) are kept. Caller holds a.mu.
func (a *Service) pruneLimitsLocked() {
	now := a.now()
	a.lastPrune = now
	pruneLimitMap(a.loginLimits, now)
	pruneLimitMap(a.userLimits, now)
	pruneLimitMap(a.pinLimits, now)
	pruneLimitMap(a.pwLimits, now)
	pruneLimitMap(a.signupLimits, now)
}

func pruneLimitMap[K comparable](m map[K]*attemptState, now time.Time) {
	for k, st := range m {
		if now.After(st.until) && now.Sub(st.lastAttempt) > pruneIdle {
			delete(m, k)
		}
	}
}

// backoff mirrors iOS: 5 misses -> 1 min, 6 -> 5 min, 7 -> 15 min, 8+ -> 1 h.
// Used per ip:username for login, per user for the PIN and password change.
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

// userBackoff is the gentler per-username login throttle across all IPs:
// 20 misses -> 1 min per further miss, 30+ -> 5 min. Counts decay after
// userLimitWindow without attempts.
func userBackoff(fails int) time.Duration {
	switch {
	case fails < 20:
		return 0
	case fails < 30:
		return time.Minute
	}
	return 5 * time.Minute
}

// ReserveSignup counts one sign-up attempt for ip (signupLimit per signupWindow).
// If the quota is used up it returns the time until the window resets. release
// un-counts the attempt, for input rejected before touching the database.
func (a *Service) ReserveSignup(ip string) (release func(), wait time.Duration) {
	now := a.now()
	a.mu.Lock()
	defer a.mu.Unlock()
	a.maybePruneLocked(now)
	st := a.signupLimits[ip]
	if st == nil || !now.Before(st.until) {
		st = &attemptState{until: now.Add(signupWindow)}
		a.signupLimits[ip] = st
	}
	if st.fails >= signupLimit {
		return func() {}, st.until.Sub(now)
	}
	st.fails++
	st.lastAttempt = now
	return func() {
		a.mu.Lock()
		if st.fails > 0 {
			st.fails--
		}
		a.mu.Unlock()
	}, 0
}

// ---- login & password ----

// Login verifies credentials. rateKey identifies the client (its IP). wait > 0
// means the attempt was refused or has just triggered a lockout.
func (a *Service) Login(username, password, rateKey string) (*store.User, time.Duration, error) {
	username = strings.TrimSpace(username)
	userKey := strings.ToLower(username)
	key := strings.ToLower(rateKey) + ":" + userKey
	now := a.now()

	a.mu.Lock()
	a.maybePruneLocked(now)
	ipSt := limitEntry(a.loginLimits, key)
	userSt := limitEntry(a.userLimits, userKey)
	if lockRemaining(userSt, now) == 0 && now.Sub(userSt.lastAttempt) > userLimitWindow {
		userSt.fails = 0
	}
	if wait := max(lockRemaining(ipSt, now), lockRemaining(userSt, now)); wait > 0 {
		a.mu.Unlock()
		return nil, wait, nil
	}
	ipRes := reserveLocked(ipSt, now, backoff)
	userRes := reserveLocked(userSt, now, userBackoff)
	a.mu.Unlock()
	failWait := max(ipRes.wait, userRes.wait)

	u, err := a.s.UserByUsername(username)
	if errors.Is(err, store.ErrNotFound) {
		_ = bcrypt.CompareHashAndPassword(dummyHash, []byte(password))
		return nil, failWait, ErrInvalidCredentials
	}
	if err != nil {
		a.undo(ipRes, userRes)
		return nil, 0, err
	}
	if bcrypt.CompareHashAndPassword([]byte(u.PasswordHash), []byte(password)) != nil {
		return nil, failWait, ErrInvalidCredentials
	}

	a.mu.Lock()
	delete(a.loginLimits, key)
	// A success is not a failure, but earlier misses against this username
	// (possibly from other IPs) only decay with time.
	userRes.undoLocked()
	a.mu.Unlock()
	return u, 0, nil
}

// ChangePassword verifies currentPassword, stores newPassword, revokes every
// login session of the user and returns a fresh session token for the caller.
// Wrong current passwords are rate-limited per user; wait > 0 means the
// attempt was refused or has just triggered a lockout.
func (a *Service) ChangePassword(userID int64, currentPassword, newPassword string) (newToken string, wait time.Duration, err error) {
	now := a.now()
	a.mu.Lock()
	a.maybePruneLocked(now)
	st := limitEntry(a.pwLimits, userID)
	if w := lockRemaining(st, now); w > 0 {
		a.mu.Unlock()
		return "", w, nil
	}
	if !ValidPassword(newPassword) {
		a.mu.Unlock()
		return "", 0, ErrInvalidPassword
	}
	res := reserveLocked(st, now, backoff)
	a.mu.Unlock()

	u, err := a.s.UserByID(userID)
	if err != nil {
		a.undo(res)
		return "", 0, err
	}
	if bcrypt.CompareHashAndPassword([]byte(u.PasswordHash), []byte(currentPassword)) != nil {
		return "", res.wait, ErrInvalidCredentials
	}
	a.mu.Lock()
	delete(a.pwLimits, userID)
	a.mu.Unlock()

	hash, err := bcrypt.GenerateFromPassword([]byte(newPassword), bcrypt.DefaultCost)
	if err != nil {
		return "", 0, fmt.Errorf("hash password: %w", err)
	}
	tok := randomToken()
	if err := a.s.ResetUserPassword(userID, string(hash), hashToken(tok), now.Add(SessionLifetime)); err != nil {
		return "", 0, err
	}
	return tok, 0, nil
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

func (a *Service) PINEnabled(userID int64) bool {
	h, err := a.s.ForUser(userID, "UTC").Setting(pinKey)
	return err == nil && h != ""
}

// CheckPIN verifies pin for userID. wait > 0 means the attempt was refused
// because of an active lockout, or that this miss has just triggered one.
func (a *Service) CheckPIN(userID int64, pin string) (ok bool, wait time.Duration, err error) {
	now := a.now()
	a.mu.Lock()
	a.maybePruneLocked(now)
	st := limitEntry(a.pinLimits, userID)
	if w := lockRemaining(st, now); w > 0 {
		a.mu.Unlock()
		return false, w, nil
	}
	res := reserveLocked(st, now, backoff)
	a.mu.Unlock()

	hash, err := a.s.ForUser(userID, "UTC").Setting(pinKey)
	if err != nil {
		a.undo(res)
		return false, 0, err
	}
	if hash != "" && ValidPIN(pin) && bcrypt.CompareHashAndPassword([]byte(hash), []byte(pin)) == nil {
		a.mu.Lock()
		delete(a.pinLimits, userID)
		a.mu.Unlock()
		return true, 0, nil
	}
	return false, res.wait, nil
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
