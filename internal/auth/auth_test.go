package auth

import (
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"goaler/internal/store"
)

func newService(t *testing.T) (*Service, *store.User, *time.Time) {
	t.Helper()
	s, err := store.Open(filepath.Join(t.TempDir(), "a.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	s.SetClock(func() time.Time { return now })
	svc := New(s)
	svc.SetClock(func() time.Time { return now })
	u, err := svc.Register("alice", "correct-horse-battery", "", "UTC")
	if err != nil {
		t.Fatal(err)
	}
	return svc, u, &now
}

func TestValidInputs(t *testing.T) {
	for u, want := range map[string]bool{"alice": true, "user_1-a": true, "ab": false, "_bad": false, "bad name": false} {
		if ValidUsername(u) != want {
			t.Errorf("ValidUsername(%q) != %v", u, want)
		}
	}
	for e, want := range map[string]bool{"": true, "a@b.com": true, "not-an-email": false, "a@b": false} {
		if ValidEmail(e) != want {
			t.Errorf("ValidEmail(%q) != %v", e, want)
		}
	}
	for p, want := range map[string]bool{"1234": true, "0000": true, "123": false, "12345": false, "12a4": false, "": false, "١٢٣٤": false} {
		if ValidPIN(p) != want {
			t.Errorf("ValidPIN(%q) != %v", p, want)
		}
	}
}

func TestRegisterLoginSessionsAndPasswordChange(t *testing.T) {
	svc, u, _ := newService(t)

	// Duplicate username (case-insensitive) must fail.
	if _, err := svc.Register("ALICE", "another-password", "", "UTC"); !errors.Is(err, store.ErrUsernameTaken) {
		t.Fatalf("expected ErrUsernameTaken, got %v", err)
	}

	// Wrong password fails.
	if _, _, err := svc.Login("alice", "wrong-pass", "1.2.3.4"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("expected ErrInvalidCredentials, got %v", err)
	}

	// Right password works and creates persistent session.
	got, wait, err := svc.Login("ALICE", "correct-horse-battery", "1.2.3.4")
	if err != nil || wait != 0 || got.ID != u.ID {
		t.Fatalf("login failed: u=%+v wait=%v err=%v", got, wait, err)
	}

	tok1, err := svc.NewLoginSession(u.ID)
	if err != nil {
		t.Fatal(err)
	}
	tok2, err := svc.NewLoginSession(u.ID)
	if err != nil {
		t.Fatal(err)
	}
	if su, err := svc.SessionUser(tok1); err != nil || su.ID != u.ID {
		t.Fatalf("SessionUser failed: %+v %v", su, err)
	}

	// Changing password revokes every session (including the caller's) and
	// returns a fresh token for the caller.
	tok3, wait, err := svc.ChangePassword(u.ID, "correct-horse-battery", "new-strong-password")
	if err != nil || wait != 0 || tok3 == "" {
		t.Fatalf("ChangePassword: tok=%q wait=%v err=%v", tok3, wait, err)
	}
	for _, tok := range []string{tok1, tok2} {
		if _, err := svc.SessionUser(tok); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("old session should be revoked, got %v", err)
		}
	}
	if su, err := svc.SessionUser(tok3); err != nil || su.ID != u.ID {
		t.Fatalf("rotated session invalid: %+v %v", su, err)
	}
	if _, _, err := svc.Login("alice", "new-strong-password", "1.2.3.4"); err != nil {
		t.Fatalf("login with new password failed: %v", err)
	}
}

func TestPerUserPINAndLockout(t *testing.T) {
	svc, u, now := newService(t)
	bob, err := svc.Register("bob", "bob-password-123", "", "UTC")
	if err != nil {
		t.Fatal(err)
	}

	if svc.PINEnabled(u.ID) {
		t.Fatal("should start disabled")
	}
	if err := svc.SetPIN(u.ID, "4821"); err != nil {
		t.Fatal(err)
	}
	if err := svc.SetPIN(bob.ID, "9999"); err != nil {
		t.Fatal(err)
	}
	if !svc.PINEnabled(u.ID) {
		t.Fatal("should be enabled")
	}

	tok := svc.NewPINSession(u.ID)
	if !svc.ValidPINSession(u.ID, tok) || svc.ValidPINSession(bob.ID, tok) {
		t.Fatal("PIN token must be bound to its user")
	}

	// 5 wrong attempts lock out Alice, not Bob.
	for i := 1; i <= 4; i++ {
		if _, wait, _ := svc.CheckPIN(u.ID, "0000"); wait != 0 {
			t.Fatalf("miss %d: unexpected wait %v", i, wait)
		}
	}
	if _, wait, _ := svc.CheckPIN(u.ID, "0000"); wait != time.Minute {
		t.Fatalf("5th miss: wait %v, want 1m", wait)
	}
	if ok, wait, _ := svc.CheckPIN(u.ID, "4821"); ok || wait <= 0 {
		t.Fatal("must refuse alice during lockout")
	}
	if ok, _, _ := svc.CheckPIN(bob.ID, "9999"); !ok {
		t.Fatal("bob must not be affected by alice lockout")
	}

	*now = now.Add(61 * time.Second)
	if ok, _, _ := svc.CheckPIN(u.ID, "4821"); !ok {
		t.Fatal("right pin after lockout should work")
	}

	if err := svc.DisablePIN(u.ID); err != nil {
		t.Fatal(err)
	}
	if svc.PINEnabled(u.ID) || svc.ValidPINSession(u.ID, tok) {
		t.Fatal("disable should clear pin and in-memory pin sessions")
	}
}

// parallel runs fn n times concurrently and waits for all of them.
func parallel(n int, fn func(i int)) {
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			fn(i)
		}()
	}
	close(start)
	wg.Wait()
}

func TestConcurrentPINGuessesCannotBypassLockout(t *testing.T) {
	svc, u, _ := newService(t)
	if err := svc.SetPIN(u.ID, "4821"); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	evaluatedNoWait := 0
	parallel(50, func(i int) {
		ok, wait, err := svc.CheckPIN(u.ID, fmt.Sprintf("%04d", i%10)) // never 4821
		if err != nil || ok {
			t.Errorf("guess %d: ok=%v err=%v", i, ok, err)
		}
		if wait == 0 {
			mu.Lock()
			evaluatedNoWait++
			mu.Unlock()
		}
	})
	if evaluatedNoWait != 4 {
		t.Fatalf("%d guesses ran without lockout, want exactly 4 (5th triggers it)", evaluatedNoWait)
	}
	svc.mu.Lock()
	fails := svc.pinLimits[u.ID].fails
	svc.mu.Unlock()
	if fails != 5 {
		t.Fatalf("counted %d failures, want 5 (later guesses must be refused unevaluated)", fails)
	}
	if ok, wait, _ := svc.CheckPIN(u.ID, "4821"); ok || wait <= 0 {
		t.Fatalf("correct PIN must be refused while locked: ok=%v wait=%v", ok, wait)
	}
}

func TestConcurrentLoginCannotBypassLockout(t *testing.T) {
	svc, _, now := newService(t)

	var mu sync.Mutex
	noWait := 0
	parallel(50, func(int) {
		_, wait, err := svc.Login("alice", "wrong-password", "9.9.9.9")
		if err != nil && !errors.Is(err, ErrInvalidCredentials) {
			t.Errorf("unexpected error: %v", err)
		}
		if wait == 0 {
			mu.Lock()
			noWait++
			mu.Unlock()
		}
	})
	if noWait != 4 {
		t.Fatalf("%d attempts ran without lockout, want 4", noWait)
	}
	if u, wait, _ := svc.Login("alice", "correct-horse-battery", "9.9.9.9"); u != nil || wait <= 0 {
		t.Fatal("correct password must be refused while ip:user is locked")
	}
	// Another IP is not affected by this IP's lockout.
	if u, _, err := svc.Login("alice", "correct-horse-battery", "8.8.8.8"); err != nil || u == nil {
		t.Fatalf("other IP should log in: %v", err)
	}
	*now = now.Add(time.Minute + time.Second)
	if u, _, err := svc.Login("alice", "correct-horse-battery", "9.9.9.9"); err != nil || u == nil {
		t.Fatalf("login after lockout expiry failed: %v", err)
	}
}

func TestPerUsernameThrottleAcrossIPs(t *testing.T) {
	svc, _, now := newService(t)
	for i := range 19 {
		if _, wait, _ := svc.Login("alice", "nope-nope", fmt.Sprintf("10.0.0.%d", i)); wait != 0 {
			t.Fatalf("attempt %d from a fresh IP throttled too early: %v", i+1, wait)
		}
	}
	if _, wait, _ := svc.Login("alice", "nope-nope", "10.0.1.1"); wait != time.Minute {
		t.Fatalf("20th distributed miss: wait %v, want 1m", wait)
	}
	if u, wait, _ := svc.Login("alice", "correct-horse-battery", "10.0.2.2"); u != nil || wait <= 0 {
		t.Fatal("username throttle must apply to every IP")
	}
	// Gentle: one minute later the real user gets in.
	*now = now.Add(61 * time.Second)
	if u, _, err := svc.Login("alice", "correct-horse-battery", "10.0.2.2"); err != nil || u == nil {
		t.Fatalf("login after username cooldown failed: %v", err)
	}
	// Failures decay after a quiet window.
	*now = now.Add(userLimitWindow + time.Second)
	if _, wait, _ := svc.Login("alice", "nope-nope", "10.0.3.3"); wait != 0 {
		t.Fatalf("username counter should have decayed, wait=%v", wait)
	}
}

func TestChangePasswordRateLimit(t *testing.T) {
	svc, u, now := newService(t)
	for i := 1; i <= 4; i++ {
		if _, wait, err := svc.ChangePassword(u.ID, "wrong-current", "new-strong-password"); !errors.Is(err, ErrInvalidCredentials) || wait != 0 {
			t.Fatalf("miss %d: wait=%v err=%v", i, wait, err)
		}
	}
	if _, wait, _ := svc.ChangePassword(u.ID, "wrong-current", "new-strong-password"); wait != time.Minute {
		t.Fatalf("5th miss: wait %v, want 1m", wait)
	}
	if tok, wait, _ := svc.ChangePassword(u.ID, "correct-horse-battery", "new-strong-password"); tok != "" || wait <= 0 {
		t.Fatal("correct current password must be refused while locked")
	}
	*now = now.Add(61 * time.Second)
	if tok, _, err := svc.ChangePassword(u.ID, "correct-horse-battery", "new-strong-password"); err != nil || tok == "" {
		t.Fatalf("change after lockout failed: %v", err)
	}
}

func TestPruneLimits(t *testing.T) {
	svc, _, now := newService(t)
	base := *now
	svc.mu.Lock()
	// Locked out long ago, lockout expired, idle > 1h: must go even though fails >= 5.
	svc.loginLimits["old:alice"] = &attemptState{fails: 8, until: base.Add(-2 * time.Hour), lastAttempt: base.Add(-3 * time.Hour)}
	// Still locked: kept.
	svc.loginLimits["locked:alice"] = &attemptState{fails: 8, until: base.Add(30 * time.Minute), lastAttempt: base.Add(-30 * time.Minute)}
	// Below threshold but touched seconds ago: kept.
	svc.loginLimits["recent:alice"] = &attemptState{fails: 3, lastAttempt: base.Add(-5 * time.Second)}
	svc.pinLimits[42] = &attemptState{fails: 5, until: base.Add(-90 * time.Minute), lastAttempt: base.Add(-2 * time.Hour)}
	svc.pruneLimitsLocked()
	_, old := svc.loginLimits["old:alice"]
	_, locked := svc.loginLimits["locked:alice"]
	_, recent := svc.loginLimits["recent:alice"]
	_, pin := svc.pinLimits[42]
	svc.mu.Unlock()
	if old || pin {
		t.Fatal("expired idle entries with fails >= 5 should be pruned")
	}
	if !locked || !recent {
		t.Fatal("active lockouts and recently touched entries must be kept")
	}
}

func TestReserveSignup(t *testing.T) {
	svc, _, now := newService(t)
	for i := range signupLimit {
		if _, wait := svc.ReserveSignup("1.1.1.1"); wait != 0 {
			t.Fatalf("signup %d throttled: %v", i+1, wait)
		}
	}
	if _, wait := svc.ReserveSignup("1.1.1.1"); wait <= 0 {
		t.Fatal("signup over quota should be throttled")
	}
	if _, wait := svc.ReserveSignup("2.2.2.2"); wait != 0 {
		t.Fatal("other IP must not be throttled")
	}
	*now = now.Add(signupWindow + time.Second)
	release, wait := svc.ReserveSignup("1.1.1.1")
	if wait != 0 {
		t.Fatal("quota should reset after the window")
	}
	release()
	svc.mu.Lock()
	n := svc.signupLimits["1.1.1.1"].fails
	svc.mu.Unlock()
	if n != 0 {
		t.Fatalf("release should un-count the attempt, fails=%d", n)
	}
}

func TestInfraErrorDoesNotCountAsFailure(t *testing.T) {
	s, err := store.Open(filepath.Join(t.TempDir(), "a.db"))
	if err != nil {
		t.Fatal(err)
	}
	svc := New(s)
	u, err := svc.Register("carol", "carol-password-1", "", "UTC")
	if err != nil {
		t.Fatal(err)
	}
	s.Close() // every lookup now fails with a non-NotFound error
	for range 10 {
		if _, _, err := svc.CheckPIN(u.ID, "0000"); err == nil {
			t.Fatal("expected DB error")
		}
		if _, _, err := svc.Login("carol", "x", "1.2.3.4"); err == nil || errors.Is(err, ErrInvalidCredentials) {
			t.Fatalf("expected DB error, got %v", err)
		}
	}
	svc.mu.Lock()
	defer svc.mu.Unlock()
	if st := svc.pinLimits[u.ID]; st != nil && (st.fails != 0 || !st.until.IsZero()) {
		t.Fatalf("PIN infra errors were counted: %+v", st)
	}
	if st := svc.loginLimits["1.2.3.4:carol"]; st != nil && st.fails != 0 {
		t.Fatalf("login infra errors were counted: %+v", st)
	}
}
