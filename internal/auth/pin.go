package auth

import (
	"fmt"
	"strconv"
	"time"

	"golang.org/x/crypto/bcrypt"
)

// The passcode is an access gate in front of an already-unlocked session,
// not part of the key hierarchy: a 4-digit code has ~13 bits of entropy, so
// no KDF could make it a meaningful key. Its strength comes from the
// in-memory unlock state and from the hard sign-out after pinSignOutAfter
// misses, which deletes every session row and with it every session-wrapped
// DEK (see SECURITY.md).

// ---- per-user non-persistent 4-digit PIN lock ----

func (a *Service) PINEnabled(userID int64) bool {
	h, err := a.s.Settings(userID).Get(pinKey)
	return err == nil && h != ""
}

// CheckPIN verifies pin for userID. wait > 0 means the attempt was refused
// because of an active lockout, or that this miss has just triggered one.
func (a *Service) CheckPIN(userID int64, pin string) (ok bool, wait time.Duration, err error) {
	res, w := a.reservePerUser(a.pinLimits, userID)
	if w > 0 {
		return false, w, nil
	}

	us := a.s.Settings(userID)
	hash, err := us.Get(pinKey)
	if err != nil {
		a.undo(res)
		return false, 0, err
	}
	fails, _ := us.Get(pinFailsKey)
	if hash != "" && ValidPIN(pin) && bcrypt.CompareHashAndPassword([]byte(hash), []byte(pin)) == nil {
		a.mu.Lock()
		delete(a.pinLimits, userID)
		a.mu.Unlock()
		if fails != "" {
			_ = us.Delete(pinFailsKey)
		}
		return true, 0, nil
	}
	if hash == "" {
		return false, res.wait, nil
	}
	// The in-memory backoff resets on restart; this count doesn't. Past the
	// limit, signing in again needs the password, so a stolen session can't
	// keep guessing a 4-digit code.
	n, _ := strconv.Atoi(fails)
	n++
	if n >= pinSignOutAfter {
		if err := a.s.DeleteUserSessions(userID); err != nil {
			return false, 0, err
		}
		a.LockPIN(userID)
		a.mu.Lock()
		delete(a.pinLimits, userID)
		a.mu.Unlock()
		_ = us.Delete(pinFailsKey)
		return false, 0, ErrPINSignedOut
	}
	if err := us.Set(pinFailsKey, strconv.Itoa(n)); err != nil {
		return false, 0, err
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
	return a.s.Settings(userID).Set(pinKey, string(h))
}

func (a *Service) DisablePIN(userID int64) error {
	a.LockPIN(userID)
	a.mu.Lock()
	delete(a.pinLimits, userID)
	a.mu.Unlock()
	us := a.s.Settings(userID)
	_ = us.Delete(pinFailsKey)
	return us.Delete(pinKey)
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
