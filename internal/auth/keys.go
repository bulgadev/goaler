package auth

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"

	"goaler/internal/store"
	"goaler/internal/vault"
)

// Unlock is the result of a successful credential check: the account, its
// plaintext data key, and, only when one was just created, the one-time
// recovery key to show the user. The caller owns DEK and must call Close
// (usually deferred) once it has started a session with it.
type Unlock struct {
	User *store.User
	DEK  []byte
	// RecoveryKey is set right after sign-up or a legacy-account upgrade.
	// It is never stored; showing it is the caller's only chance. Until the
	// user confirms saving it (store.AckRecoveryKey with RecoveryKeyID) the
	// account stays flagged in store.RecoveryKeyPending.
	RecoveryKey   string
	RecoveryKeyID string
}

// Close zeroes the DEK.
func (u *Unlock) Close() {
	if u != nil {
		vault.Zero(u.DEK)
	}
}

// Recovery is the result of RecoverAccount: a fresh session and the rotated
// recovery key (the one just used no longer works).
type Recovery struct {
	User          *store.User
	Token         string
	RecoveryKey   string
	RecoveryKeyID string
}

// IssuedKey is a freshly issued recovery key: the display form (shown once)
// and the ID that acknowledges it (store.AckRecoveryKey).
type IssuedKey struct {
	Key string
	ID  string
}

// ---- key derivation helpers ----

// withKDF runs f while holding one of the bounded Argon2id slots.
func (a *Service) withKDF(f func()) {
	a.kdfSlots <- struct{}{}
	defer func() { <-a.kdfSlots }()
	f()
}

func (a *Service) hashPassword(password string) (hash string, kek []byte, err error) {
	a.withKDF(func() { hash, kek, err = vault.HashPassword(password, a.params) })
	return hash, kek, err
}

func (a *Service) verifyPassword(hash, password string) (kek []byte, ok bool, err error) {
	a.withKDF(func() { kek, ok, err = vault.VerifyPassword(hash, password) })
	return kek, ok, err
}

// burn spends the same Argon2id work as a real check, for unknown users.
func (a *Service) burn(password string) {
	a.withKDF(func() { vault.BurnPassword(password, a.params) })
}

// newRecoveryWrap creates a recovery key and wraps dek with it for userID.
// It returns the display form (shown once) and the stored wrap.
func newRecoveryWrap(userID int64, dek []byte) (display, wrapped string, err error) {
	raw, display, err := vault.NewRecoveryKey()
	if err != nil {
		return "", "", err
	}
	defer vault.Zero(raw)
	kek, err := vault.RecoveryKEK(raw)
	if err != nil {
		return "", "", err
	}
	defer vault.Zero(kek)
	wrapped, err = vault.WrapKey(kek, dek, vault.RecoveryWrapAAD(userID))
	return display, wrapped, err
}

// unwrapWithPassword verifies password against u and returns the DEK.
func (a *Service) unwrapWithPassword(u *store.User, password string) ([]byte, error) {
	if !u.Encrypted() {
		return nil, fmt.Errorf("user %d has no wrapped key", u.ID)
	}
	kek, ok, err := a.verifyPassword(u.PasswordHash, password)
	if err != nil {
		return nil, fmt.Errorf("verify password: %w", err)
	}
	if !ok {
		return nil, ErrInvalidCredentials
	}
	defer vault.Zero(kek)
	dek, err := vault.UnwrapKey(kek, u.WrappedDEKPw, vault.PasswordWrapAAD(u.ID))
	if err != nil {
		// The password was right, so a failure here is corruption or tampering.
		return nil, fmt.Errorf("unwrap password key for user %d: %w", u.ID, err)
	}
	return dek, nil
}

// ---- accounts ----

// Register creates an encrypted account: a fresh random DEK wrapped by the
// password KEK and by a new recovery key. The caller must Close the result
// and show RecoveryKey to the user exactly once.
func (a *Service) Register(username, password, email, timezone string) (*Unlock, error) {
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
	hash, kek, err := a.hashPassword(password)
	if err != nil {
		return nil, fmt.Errorf("hash password: %w", err)
	}
	defer vault.Zero(kek)
	dek, err := vault.NewKey()
	if err != nil {
		return nil, err
	}
	var display, wRec string
	u, err := a.s.CreateUser(store.NewUser{
		Username: username, Email: email, Timezone: timezone, PasswordHash: hash,
		WrapDEK: func(id int64) (string, string, error) {
			wPw, err := vault.WrapKey(kek, dek, vault.PasswordWrapAAD(id))
			if err != nil {
				return "", "", err
			}
			display, wRec, err = newRecoveryWrap(id, dek)
			return wPw, wRec, err
		},
	}, dek)
	if err != nil {
		vault.Zero(dek)
		return nil, err
	}
	return &Unlock{User: u, DEK: dek, RecoveryKey: display, RecoveryKeyID: store.RecoveryKeyID(wRec)}, nil
}

// Login verifies credentials and unwraps the user's DEK. rateKey identifies
// the client (its IP). wait > 0 means the attempt was refused or has just
// triggered a lockout. The caller must Close the result.
//
// A legacy account (bcrypt hash, plaintext rows) is upgraded here, in one
// transaction: Argon2id hash, new DEK and recovery key, every row encrypted.
// The returned Unlock then carries the one-time RecoveryKey.
func (a *Service) Login(username, password, rateKey string) (*Unlock, time.Duration, error) {
	username = strings.TrimSpace(username)
	r := a.reserveDual(a.login, rateKey, username)
	if r.refusedFor > 0 {
		return nil, r.refusedFor, nil
	}
	u, err := a.s.UserByUsername(username)
	if errors.Is(err, store.ErrNotFound) {
		a.burn(password)
		return nil, r.failWait(), ErrInvalidCredentials
	}
	if err != nil {
		a.undo(r.ip, r.user)
		return nil, 0, err
	}
	un, err := a.unlock(u, password)
	if errors.Is(err, ErrInvalidCredentials) {
		return nil, r.failWait(), err
	}
	if err != nil {
		a.undo(r.ip, r.user)
		return nil, 0, err
	}
	a.succeed(r)
	return un, 0, nil
}

func (a *Service) unlock(u *store.User, password string) (*Unlock, error) {
	if !u.Encrypted() {
		un, err := a.upgradeLegacy(u, password)
		if !errors.Is(err, store.ErrConflict) {
			return un, err
		}
		// Another request upgraded (or changed) the account first.
		if u, err = a.s.UserByID(u.ID); err != nil {
			return nil, err
		}
		if !u.Encrypted() {
			return nil, ErrInvalidCredentials
		}
	}
	dek, err := a.unwrapWithPassword(u, password)
	if err != nil {
		return nil, err
	}
	if err := store.DecryptUser(u, dek); err != nil {
		vault.Zero(dek)
		return nil, err
	}
	if vault.NeedsRehash(u.PasswordHash, a.params) {
		a.rehash(u, password, dek)
	}
	return &Unlock{User: u, DEK: dek}, nil
}

// rehash re-derives the password hash and wrap with the current Argon2id
// parameters. It is opportunistic: on any failure the old hash keeps working.
func (a *Service) rehash(u *store.User, password string, dek []byte) {
	hash, kek, err := a.hashPassword(password)
	if err != nil {
		return
	}
	defer vault.Zero(kek)
	wPw, err := vault.WrapKey(kek, dek, vault.PasswordWrapAAD(u.ID))
	if err != nil {
		return
	}
	if a.s.RewrapPassword(u.ID, u.PasswordHash, hash, wPw) == nil {
		u.PasswordHash, u.WrappedDEKPw = hash, wPw
	}
}

// upgradeLegacy verifies a bcrypt password and encrypts the account.
func (a *Service) upgradeLegacy(u *store.User, password string) (*Unlock, error) {
	if !vault.IsLegacyHash(u.PasswordHash) ||
		bcrypt.CompareHashAndPassword([]byte(u.PasswordHash), []byte(password)) != nil {
		return nil, ErrInvalidCredentials
	}
	hash, kek, err := a.hashPassword(password)
	if err != nil {
		return nil, fmt.Errorf("hash password: %w", err)
	}
	defer vault.Zero(kek)
	dek, err := vault.NewKey()
	if err != nil {
		return nil, err
	}
	ok := false
	defer func() {
		if !ok {
			vault.Zero(dek)
		}
	}()
	wPw, err := vault.WrapKey(kek, dek, vault.PasswordWrapAAD(u.ID))
	if err != nil {
		return nil, err
	}
	display, wRec, err := newRecoveryWrap(u.ID, dek)
	if err != nil {
		return nil, err
	}
	if err := a.s.UpgradeLegacyUser(u.ID, u.PasswordHash, hash, wPw, wRec, dek); err != nil {
		return nil, err
	}
	nu, err := a.s.UserByID(u.ID)
	if err != nil {
		return nil, err
	}
	if err := store.DecryptUser(nu, dek); err != nil {
		return nil, err
	}
	ok = true
	return &Unlock{User: nu, DEK: dek, RecoveryKey: display, RecoveryKeyID: store.RecoveryKeyID(wRec)}, nil
}

// ---- sessions ----

func sessionLifetime(kind store.SessionKind) time.Duration {
	if kind == store.SessionApp {
		return AppSessionLifetime
	}
	return SessionLifetime
}

// prepareSession mints a bearer token and the session row that stores the
// DEK wrapped by the token's session KEK.
func (a *Service) prepareSession(userID int64, dek []byte, kind store.SessionKind) (store.NewSession, string, error) {
	tok, err := vault.NewSessionToken()
	if err != nil {
		return store.NewSession{}, "", err
	}
	id, kek, err := vault.SplitSessionToken(tok)
	if err != nil {
		return store.NewSession{}, "", err
	}
	defer vault.Zero(kek)
	wrapped, err := vault.WrapKey(kek, dek, vault.SessionWrapAAD(userID, id))
	if err != nil {
		return store.NewSession{}, "", err
	}
	return store.NewSession{ID: id, WrappedDEK: wrapped, Kind: kind, ExpiresAt: a.now().Add(sessionLifetime(kind))}, tok, nil
}

// NewLoginSession starts a browser (cookie) session holding dek.
func (a *Service) NewLoginSession(userID int64, dek []byte) (string, error) {
	return a.newSession(userID, dek, store.SessionWeb)
}

// NewAppSession starts an app (Bearer token) session holding dek.
func (a *Service) NewAppSession(userID int64, dek []byte) (string, error) {
	return a.newSession(userID, dek, store.SessionApp)
}

func (a *Service) newSession(userID int64, dek []byte, kind store.SessionKind) (string, error) {
	ns, tok, err := a.prepareSession(userID, dek, kind)
	if err != nil {
		return "", err
	}
	if err := a.s.CreateSession(userID, ns); err != nil {
		return "", err
	}
	return tok, nil
}

// SessionUser resolves a browser session cookie to its user (email
// decrypted) and DEK. The caller must Zero the DEK when the request ends.
func (a *Service) SessionUser(rawToken string) (*store.User, []byte, error) {
	return a.sessionUser(rawToken, store.SessionWeb)
}

// AppSessionUser resolves an app Bearer token; see SessionUser.
func (a *Service) AppSessionUser(rawToken string) (*store.User, []byte, error) {
	return a.sessionUser(rawToken, store.SessionApp)
}

func (a *Service) sessionUser(rawToken string, kind store.SessionKind) (*store.User, []byte, error) {
	id, kek, err := vault.SplitSessionToken(rawToken)
	if err != nil {
		return nil, nil, store.ErrNotFound
	}
	defer vault.Zero(kek)
	u, wrapped, err := a.s.SessionUser(id, kind)
	if err != nil {
		return nil, nil, err
	}
	dek, err := vault.UnwrapKey(kek, wrapped, vault.SessionWrapAAD(u.ID, id))
	if err != nil {
		return nil, nil, fmt.Errorf("unwrap session key for user %d: %w", u.ID, err)
	}
	if err := store.DecryptUser(u, dek); err != nil {
		vault.Zero(dek)
		return nil, nil, err
	}
	return u, dek, nil
}

// DeleteLoginSession revokes one session. Its wrapped DEK goes with it.
func (a *Service) DeleteLoginSession(rawToken string) error {
	id, err := vault.SessionID(rawToken)
	if err != nil {
		return nil // never a valid session
	}
	return a.s.DeleteSession(id)
}

// ---- password change ----

// ChangePassword verifies currentPassword, re-wraps the DEK under the new
// password (rows are not re-encrypted: the DEK does not change), revokes every
// session of the user and returns a fresh session token for the caller.
// Wrong current passwords are rate-limited per user; wait > 0 means the
// attempt was refused or has just triggered a lockout.
func (a *Service) ChangePassword(userID int64, currentPassword, newPassword string) (newToken string, wait time.Duration, err error) {
	return a.changePassword(userID, currentPassword, newPassword, store.SessionWeb)
}

// ChangeAppPassword is ChangePassword for the app API: the fresh session it
// returns is an app (Bearer) session.
func (a *Service) ChangeAppPassword(userID int64, currentPassword, newPassword string) (newToken string, wait time.Duration, err error) {
	return a.changePassword(userID, currentPassword, newPassword, store.SessionApp)
}

// checkCurrentPassword rate-limits and verifies the signed-in user's password
// and returns the user and DEK (caller zeroes).
func (a *Service) checkCurrentPassword(userID int64, password string) (*store.User, []byte, time.Duration, error) {
	res, w := a.reservePerUser(a.pwLimits, userID)
	if w > 0 {
		return nil, nil, w, nil
	}
	u, err := a.s.UserByID(userID)
	if err != nil {
		a.undo(res)
		return nil, nil, 0, err
	}
	dek, err := a.unwrapWithPassword(u, password)
	if errors.Is(err, ErrInvalidCredentials) {
		return nil, nil, res.wait, err
	}
	if err != nil {
		a.undo(res)
		return nil, nil, 0, err
	}
	a.clearPerUser(a.pwLimits, userID)
	return u, dek, 0, nil
}

func (a *Service) changePassword(userID int64, currentPassword, newPassword string, kind store.SessionKind) (string, time.Duration, error) {
	if !ValidPassword(newPassword) {
		if w := a.lockedFor(a.pwLimits, userID); w > 0 {
			return "", w, nil
		}
		return "", 0, ErrInvalidPassword
	}
	u, dek, wait, err := a.checkCurrentPassword(userID, currentPassword)
	if wait > 0 || err != nil {
		return "", wait, err
	}
	defer vault.Zero(dek)

	hash, kek, err := a.hashPassword(newPassword)
	if err != nil {
		return "", 0, fmt.Errorf("hash password: %w", err)
	}
	defer vault.Zero(kek)
	wPw, err := vault.WrapKey(kek, dek, vault.PasswordWrapAAD(userID))
	if err != nil {
		return "", 0, err
	}
	ns, tok, err := a.prepareSession(userID, dek, kind)
	if err != nil {
		return "", 0, err
	}
	err = a.s.ChangeCredentials(store.CredentialChange{
		UserID: userID, IfPasswordHash: u.PasswordHash,
		PasswordHash: hash, WrappedDEKPw: wPw, Session: ns,
	})
	if errors.Is(err, store.ErrConflict) {
		return "", 0, ErrBusy
	}
	if err != nil {
		return "", 0, err
	}
	return tok, 0, nil
}

// ---- recovery key ----

// RegenerateRecoveryKey verifies the signed-in user's password and wraps the
// DEK under a brand-new recovery key, which replaces (invalidates) the old
// one. Same per-user limits as ChangePassword. The new key is pending
// acknowledgement until the user confirms saving it.
func (a *Service) RegenerateRecoveryKey(userID int64, currentPassword string) (IssuedKey, time.Duration, error) {
	u, dek, wait, err := a.checkCurrentPassword(userID, currentPassword)
	if wait > 0 || err != nil {
		return IssuedKey{}, wait, err
	}
	defer vault.Zero(dek)
	display, wrapped, err := newRecoveryWrap(userID, dek)
	if err != nil {
		return IssuedKey{}, 0, err
	}
	if err := a.s.SetRecoveryWrap(userID, u.WrappedDEKRecovery, wrapped); err != nil {
		if errors.Is(err, store.ErrConflict) {
			return IssuedKey{}, 0, ErrBusy
		}
		return IssuedKey{}, 0, err
	}
	return IssuedKey{Key: display, ID: store.RecoveryKeyID(wrapped)}, 0, nil
}

// RecoverAccount resets a forgotten password with the recovery key. It
// unwraps the DEK from the recovery wrap, sets newPassword, rotates the
// recovery key (the one used stops working), revokes every session and
// starts a browser session. Attempts are throttled per ip:username and per
// username, like Login.
func (a *Service) RecoverAccount(username, recoveryKey, newPassword, rateKey string) (*Recovery, time.Duration, error) {
	return a.recoverAccount(username, recoveryKey, newPassword, rateKey, store.SessionWeb)
}

// RecoverAppAccount is RecoverAccount for the app API (Bearer session).
func (a *Service) RecoverAppAccount(username, recoveryKey, newPassword, rateKey string) (*Recovery, time.Duration, error) {
	return a.recoverAccount(username, recoveryKey, newPassword, rateKey, store.SessionApp)
}

func (a *Service) recoverAccount(username, recoveryKey, newPassword, rateKey string, kind store.SessionKind) (*Recovery, time.Duration, error) {
	username = strings.TrimSpace(username)
	if !ValidPassword(newPassword) {
		return nil, 0, ErrInvalidPassword
	}
	raw, err := vault.ParseRecoveryKey(recoveryKey)
	if err != nil {
		// Typos are caught before anything is looked up or counted.
		return nil, 0, ErrRecoveryKeyTypo
	}
	defer vault.Zero(raw)

	r := a.reserveDual(a.recovery, rateKey, username)
	if r.refusedFor > 0 {
		return nil, r.refusedFor, nil
	}
	u, err := a.s.UserByUsername(username)
	if errors.Is(err, store.ErrNotFound) {
		return nil, r.failWait(), ErrInvalidRecovery
	}
	if err != nil {
		a.undo(r.ip, r.user)
		return nil, 0, err
	}
	if !u.Encrypted() || u.WrappedDEKRecovery == "" {
		return nil, r.failWait(), ErrInvalidRecovery
	}
	recKEK, err := vault.RecoveryKEK(raw)
	if err != nil {
		a.undo(r.ip, r.user)
		return nil, 0, err
	}
	dek, err := vault.UnwrapKey(recKEK, u.WrappedDEKRecovery, vault.RecoveryWrapAAD(u.ID))
	vault.Zero(recKEK)
	if err != nil {
		return nil, r.failWait(), ErrInvalidRecovery
	}
	defer vault.Zero(dek)
	a.succeed(r)

	hash, kek, err := a.hashPassword(newPassword)
	if err != nil {
		return nil, 0, fmt.Errorf("hash password: %w", err)
	}
	defer vault.Zero(kek)
	wPw, err := vault.WrapKey(kek, dek, vault.PasswordWrapAAD(u.ID))
	if err != nil {
		return nil, 0, err
	}
	display, wRec, err := newRecoveryWrap(u.ID, dek)
	if err != nil {
		return nil, 0, err
	}
	ns, tok, err := a.prepareSession(u.ID, dek, kind)
	if err != nil {
		return nil, 0, err
	}
	err = a.s.ChangeCredentials(store.CredentialChange{
		UserID: u.ID, IfWrappedRecovery: u.WrappedDEKRecovery,
		PasswordHash: hash, WrappedDEKPw: wPw, WrappedDEKRecovery: wRec, Session: ns,
	})
	if errors.Is(err, store.ErrConflict) {
		// A concurrent recovery or regeneration already replaced this key.
		return nil, 0, ErrInvalidRecovery
	}
	if err != nil {
		return nil, 0, err
	}
	if err := store.DecryptUser(u, dek); err != nil {
		return nil, 0, err
	}
	u.PasswordHash, u.WrappedDEKPw, u.WrappedDEKRecovery = hash, wPw, wRec
	return &Recovery{User: u, Token: tok, RecoveryKey: display, RecoveryKeyID: store.RecoveryKeyID(wRec)}, 0, nil
}
