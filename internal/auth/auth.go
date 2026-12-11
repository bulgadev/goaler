// Package auth implements multi-user authentication (username + password with
// persistent SQLite sessions), the key hierarchy behind encryption at rest
// (see keys.go and SECURITY.md), and an optional per-user 4-digit passcode
// lock whose unlock state stays strictly in memory (see pin.go).
package auth

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"runtime"
	"strings"
	"sync"
	"time"

	"goaler/internal/store"
	"goaler/internal/vault"
)

const (
	pinKey          = "pin_hash"
	pinFailsKey     = "pin_fails" // consecutive wrong passcodes, survives restarts
	pinSignOutAfter = 10
	SessionLifetime = 30 * 24 * time.Hour
	// AppSessionLifetime is longer: the app keeps its token in the device
	// keystore and locks itself; re-entering a password monthly is friction.
	AppSessionLifetime = 365 * 24 * time.Hour
)

var (
	ErrInvalidUsername    = errors.New("username must be 3 to 32 characters (letters, numbers, _ or -)")
	ErrInvalidPassword    = errors.New("password must be 8 to 72 characters")
	ErrInvalidEmail       = errors.New("invalid email address")
	ErrInvalidCredentials = errors.New("invalid username or password")
	// ErrPINSignedOut means too many wrong passcodes in a row: every session
	// of the user was revoked and they must sign in with the password again.
	ErrPINSignedOut = errors.New("too many wrong passcodes; signed out")
	// ErrInvalidRecovery means the username / recovery key pair did not
	// unlock an account (deliberately not saying which part was wrong).
	ErrInvalidRecovery = errors.New("invalid username or recovery key")
	// ErrRecoveryKeyTypo means the input is not a well-formed recovery key
	// (wrong length, characters or checksum); nothing was looked up.
	ErrRecoveryKeyTypo = errors.New("recovery key is mistyped")
	// ErrBusy means a concurrent change to the same account won; retry.
	ErrBusy = errors.New("account changed concurrently; try again")
)

// attemptState tracks failed attempts for one rate-limit key.
type attemptState struct {
	fails       int
	until       time.Time // locked out until this instant (zero if not locked)
	lastAttempt time.Time
}

// Credential throttling (login and recovery) uses two independent limits:
//   - per ip:username, with the iOS-style backoff (5 misses -> 1 min ... 8+ -> 1 h);
//   - per username across all IPs, deliberately gentler (see userBackoff) so a
//     distributed attacker is slowed down without being able to lock the real
//     user out for an hour with a handful of requests.
const (
	userLimitWindow = 15 * time.Minute // per-username failures decay after this much quiet
	signupLimit     = 5                // sign-ups per IP per signupWindow
	signupWindow    = time.Hour
	pruneIdle       = time.Hour        // drop expired limit entries idle at least this long
	pruneIdleLocked = 24 * time.Hour   // ...or this long once they have reached a lockout
	pruneEvery      = 10 * time.Minute // opportunistic prune interval
	maxLimitEntries = 10000            // prune immediately when a map grows past this
)

// throttle is one dual (ip:username + username) limit.
type throttle struct {
	byIP   map[string]*attemptState // "ip:username"
	byUser map[string]*attemptState // "username" (all IPs)
}

func newThrottle() throttle {
	return throttle{byIP: map[string]*attemptState{}, byUser: map[string]*attemptState{}}
}

type Service struct {
	s      *store.Store
	now    func() time.Time
	params vault.Params
	// kdfSlots bounds concurrent Argon2id runs: each costs params.Memory
	// (64 MiB by default), so unbounded parallel logins would be a cheap
	// memory-exhaustion attack.
	kdfSlots chan struct{}

	mu           sync.Mutex
	login        throttle
	recovery     throttle
	pinLimits    map[int64]*attemptState
	pwLimits     map[int64]*attemptState  // password change / recovery-key regeneration, per user
	signupLimits map[string]*attemptState // per IP; fails = sign-ups in window, until = window end
	lastPrune    time.Time
	pinSessions  map[string]int64 // token -> userID (in-memory only)
}

func New(s *store.Store) *Service {
	return &Service{
		s:            s,
		now:          time.Now,
		params:       vault.DefaultParams,
		kdfSlots:     make(chan struct{}, min(max(runtime.GOMAXPROCS(0), 2), 4)),
		login:        newThrottle(),
		recovery:     newThrottle(),
		pinLimits:    map[int64]*attemptState{},
		pwLimits:     map[int64]*attemptState{},
		signupLimits: map[string]*attemptState{},
		pinSessions:  map[string]int64{},
	}
}

func (a *Service) SetClock(now func() time.Time) { a.now = now }

// SetKDFParams overrides the Argon2id parameters used for new password
// hashes. Production keeps vault.DefaultParams; tests pass tiny parameters
// to stay fast. Existing hashes always verify with the parameters recorded
// in them, and are upgraded to these on the next successful login.
func (a *Service) SetKDFParams(p vault.Params) error {
	if err := p.Validate(); err != nil {
		return err
	}
	a.params = p
	return nil
}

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

// ---- attempt limiting ----

// reservation is one pre-counted attempt. Attempts are counted under a.mu
// before the slow DB lookup + KDF run, so concurrent requests cannot all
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

// dualReservation is one attempt counted against both halves of a throttle.
type dualReservation struct {
	t          throttle
	ipKey      string
	ip, user   reservation
	refusedFor time.Duration // > 0: locked out, nothing was counted
}

// failWait is the lockout this attempt triggers if it turns out to fail.
func (r dualReservation) failWait() time.Duration { return max(r.ip.wait, r.user.wait) }

// reserveDual counts one credential attempt for rateKey (the client IP) and
// username, or reports an active lockout in refusedFor.
func (a *Service) reserveDual(t throttle, rateKey, username string) dualReservation {
	userKey := strings.ToLower(username)
	key := strings.ToLower(rateKey) + ":" + userKey
	now := a.now()

	a.mu.Lock()
	defer a.mu.Unlock()
	a.maybePruneLocked(now)
	ipSt := limitEntry(t.byIP, key)
	userSt := limitEntry(t.byUser, userKey)
	if lockRemaining(userSt, now) == 0 && now.Sub(userSt.lastAttempt) > userLimitWindow {
		userSt.fails = 0
	}
	if wait := max(lockRemaining(ipSt, now), lockRemaining(userSt, now)); wait > 0 {
		return dualReservation{refusedFor: wait}
	}
	return dualReservation{
		t: t, ipKey: key,
		ip:   reserveLocked(ipSt, now, backoff),
		user: reserveLocked(userSt, now, userBackoff),
	}
}

// succeed clears this client's ip:username failures. Earlier misses against
// the username (possibly from other IPs) only decay with time.
func (a *Service) succeed(r dualReservation) {
	a.mu.Lock()
	delete(r.t.byIP, r.ipKey)
	r.user.undoLocked()
	a.mu.Unlock()
}

// maybePruneLocked prunes stale limit entries every pruneEvery, or right away
// when any map has grown past maxLimitEntries. Caller holds a.mu.
func (a *Service) maybePruneLocked(now time.Time) {
	big := false
	for _, n := range []int{len(a.login.byIP), len(a.login.byUser), len(a.recovery.byIP), len(a.recovery.byUser),
		len(a.pinLimits), len(a.pwLimits), len(a.signupLimits)} {
		big = big || n > maxLimitEntries
	}
	if big || now.Sub(a.lastPrune) >= pruneEvery {
		a.pruneLimitsLocked()
	}
}

// pruneLimitsLocked drops entries whose lockout has expired and that have been
// idle for over an hour, whatever their failure count. Recently touched entries
// (including ones still below the lockout threshold) are kept. Caller holds a.mu.
func (a *Service) pruneLimitsLocked() {
	now := a.now()
	a.lastPrune = now
	pruneLimitMap(a.login.byIP, now)
	pruneLimitMap(a.login.byUser, now)
	pruneLimitMap(a.recovery.byIP, now)
	pruneLimitMap(a.recovery.byUser, now)
	pruneLimitMap(a.pinLimits, now)
	pruneLimitMap(a.pwLimits, now)
	pruneLimitMap(a.signupLimits, now)
}

func pruneLimitMap[K comparable](m map[K]*attemptState, now time.Time) {
	for k, st := range m {
		idle := pruneIdle
		if st.fails >= 5 {
			// Keep the escalated backoff; otherwise an attacker regains
			// five quick tries every idle hour.
			idle = pruneIdleLocked
		}
		if now.After(st.until) && now.Sub(st.lastAttempt) > idle {
			delete(m, k)
		}
	}
}

// backoff mirrors iOS: 5 misses -> 1 min, 6 -> 5 min, 7 -> 15 min, 8+ -> 1 h.
// Used per ip:username for login and recovery, per user for the PIN and
// password change.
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

// userBackoff is the gentler per-username throttle across all IPs:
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

// reservePerUser counts one attempt against a per-user backoff map, or
// returns the active lockout.
func (a *Service) reservePerUser(m map[int64]*attemptState, userID int64) (reservation, time.Duration) {
	now := a.now()
	a.mu.Lock()
	defer a.mu.Unlock()
	a.maybePruneLocked(now)
	st := limitEntry(m, userID)
	if w := lockRemaining(st, now); w > 0 {
		return reservation{}, w
	}
	return reserveLocked(st, now, backoff), 0
}

// lockedFor reports an active per-user lockout without counting an attempt.
func (a *Service) lockedFor(m map[int64]*attemptState, userID int64) time.Duration {
	a.mu.Lock()
	defer a.mu.Unlock()
	return lockRemaining(m[userID], a.now())
}

func (a *Service) clearPerUser(m map[int64]*attemptState, userID int64) {
	a.mu.Lock()
	delete(m, userID)
	a.mu.Unlock()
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

// randomToken is an opaque in-memory token (passcode unlocks).
func randomToken() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}
