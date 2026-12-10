package auth

import (
	"errors"
	"path/filepath"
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

	// Changing password keeps tok1 and revokes tok2.
	if err := svc.ChangePassword(u.ID, "correct-horse-battery", "new-strong-password", tok1); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SessionUser(tok1); err != nil {
		t.Fatal("kept session should remain valid")
	}
	if _, err := svc.SessionUser(tok2); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("other session should be revoked, got %v", err)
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
