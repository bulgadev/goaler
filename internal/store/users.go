package store

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"
)

// User is an account row. Email holds the decrypted address only when the
// user was loaded together with their DEK (CreateUser, DecryptUser,
// UserStore.Profile); a plain lookup such as UserByUsername leaves it "".
type User struct {
	ID           int64
	Username     string
	Email        string
	PasswordHash string
	Timezone     string
	CreatedAt    time.Time
	// WrappedDEKPw is the user's DEK wrapped by the password KEK. Empty means
	// a legacy (pre-encryption) account whose rows are still plaintext.
	WrappedDEKPw string
	// WrappedDEKRecovery is the DEK wrapped by the recovery-key KEK.
	WrappedDEKRecovery string

	sealedEmail string // users.email as stored
}

// Encrypted reports whether the account has been upgraded to encryption at
// rest. Legacy accounts are upgraded on their next password login.
func (u *User) Encrypted() bool { return u.WrappedDEKPw != "" }

type LegacyStats struct {
	Goals    int64
	Notes    int64
	Folders  int64
	Docs     int64
	Settings int64
}

const userCols = `id, username, email, password_hash, timezone, created_at, wrapped_dek_pw, wrapped_dek_recovery`

func scanUser(sc interface{ Scan(...any) error }) (*User, error) {
	u := &User{}
	var created int64
	if err := sc.Scan(&u.ID, &u.Username, &u.sealedEmail, &u.PasswordHash, &u.Timezone, &created,
		&u.WrappedDEKPw, &u.WrappedDEKRecovery); err != nil {
		return nil, err
	}
	u.CreatedAt = time.Unix(created, 0)
	return u, nil
}

func normalizeTimezone(tz string) string {
	tz = strings.TrimSpace(tz)
	if ValidTimezone(tz) {
		return tz
	}
	return "UTC"
}

// emailAAD names users.email for field encryption: the row is the user.
func emailAAD(userID int64) (table, col string, row int64) { return "users", "email", userID }

// DecryptUser fills u.Email by decrypting it with the user's DEK.
func DecryptUser(u *User, dek []byte) error {
	t, c, row := emailAAD(u.ID)
	email, err := openField(dek, u.ID, t, c, row, u.sealedEmail)
	if err != nil {
		return err
	}
	u.Email = email
	return nil
}

// NewUser describes an account to create. The caller has already derived
// the password hash (see auth.Register).
type NewUser struct {
	Username     string
	Email        string
	Timezone     string
	PasswordHash string
	// WrapDEK wraps the new user's DEK by the password KEK and the recovery
	// KEK. It is called inside the INSERT transaction because both wraps are
	// bound to the user id (vault.PasswordWrapAAD), which only exists then.
	WrapDEK func(userID int64) (wrappedPw, wrappedRecovery string, err error)
}

// CreateUser inserts an encrypted account. The DEK wraps and the encrypted
// email are written in the same transaction as the INSERT, so no row ever
// exists without its keys.
func (s *Store) CreateUser(nu NewUser, dek []byte) (*User, error) {
	if !validDEK(dek) {
		return nil, ErrLocked
	}
	if nu.PasswordHash == "" || nu.WrapDEK == nil {
		return nil, errors.New("create user: missing credentials")
	}
	username := strings.TrimSpace(nu.Username)
	email := strings.TrimSpace(nu.Email)
	timezone := normalizeTimezone(nu.Timezone)

	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	res, err := tx.Exec(
		`INSERT INTO users(username, email, password_hash, timezone, created_at) VALUES (?,?,?,?,?)`,
		username, "", nu.PasswordHash, timezone, s.now().Unix(),
	)
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "unique") {
			return nil, ErrUsernameTaken
		}
		return nil, fmt.Errorf("create user: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return nil, err
	}
	wPw, wRec, err := nu.WrapDEK(id)
	if err != nil {
		return nil, fmt.Errorf("create user: %w", err)
	}
	if wPw == "" || wRec == "" {
		return nil, errors.New("create user: missing credentials")
	}
	t, c, row := emailAAD(id)
	sealed, err := sealField(dek, id, t, c, row, email)
	if err != nil {
		return nil, err
	}
	if _, err := tx.Exec(`UPDATE users SET email=?, wrapped_dek_pw=?, wrapped_dek_recovery=? WHERE id=?`,
		sealed, wPw, wRec, id); err != nil {
		return nil, fmt.Errorf("create user: %w", err)
	}
	if err := markRecoveryKeyPending(tx, id, wRec); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	u, err := s.UserByID(id)
	if err != nil {
		return nil, err
	}
	u.Email = email
	return u, nil
}

func (s *Store) UserByID(id int64) (*User, error) {
	u, err := scanUser(s.db.QueryRow(`SELECT `+userCols+` FROM users WHERE id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get user: %w", err)
	}
	return u, nil
}

func (s *Store) UserByUsername(username string) (*User, error) {
	u, err := scanUser(s.db.QueryRow(`SELECT `+userCols+` FROM users WHERE username=? COLLATE NOCASE`, strings.TrimSpace(username)))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get user by username: %w", err)
	}
	return u, nil
}

// SetUserTimezone changes only the (plaintext) timezone; it needs no key.
func (s *Store) SetUserTimezone(id int64, timezone string) error {
	res, err := s.db.Exec(`UPDATE users SET timezone=? WHERE id=?`, normalizeTimezone(timezone), id)
	if err != nil {
		return fmt.Errorf("set timezone: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// Profile loads the user with the email decrypted.
func (u *UserStore) Profile() (*User, error) {
	if _, err := u.key(); err != nil {
		return nil, err
	}
	usr, err := u.s.UserByID(u.userID)
	if err != nil {
		return nil, err
	}
	if err := DecryptUser(usr, u.dek); err != nil {
		return nil, err
	}
	return usr, nil
}

// UpdateProfile encrypts and stores the email and sets the timezone.
func (u *UserStore) UpdateProfile(email, timezone string) (*User, error) {
	email = strings.TrimSpace(email)
	t, c, row := emailAAD(u.userID)
	sealed, err := u.seal(t, c, row, email)
	if err != nil {
		return nil, err
	}
	res, err := u.s.db.Exec(`UPDATE users SET email=?, timezone=? WHERE id=? AND wrapped_dek_pw<>''`,
		sealed, normalizeTimezone(timezone), u.userID)
	if err != nil {
		return nil, fmt.Errorf("update user profile: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, ErrNotFound
	}
	return u.Profile()
}

// ---- credentials ----

// SessionKind separates browser sessions (cookie) from app sessions (Bearer
// token). Each is only accepted on its own surface, so a browser cookie can't
// be replayed against the API to skip the web passcode lock, and vice versa.
type SessionKind string

const (
	SessionWeb SessionKind = "web"
	SessionApp SessionKind = "app"
)

// NewSession is a session row: ID is derived from the bearer token and
// WrappedDEK is the user's DEK wrapped by the session KEK (see
// vault.SplitSessionToken). Neither unwraps anything without the token.
type NewSession struct {
	ID         string
	WrappedDEK string
	Kind       SessionKind
	ExpiresAt  time.Time
}

func (ns NewSession) insert(ex interface {
	Exec(string, ...any) (sql.Result, error)
}, userID int64, now time.Time) error {
	if ns.ID == "" || ns.WrappedDEK == "" {
		return errors.New("create session: missing id or wrapped key")
	}
	_, err := ex.Exec(
		`INSERT INTO sessions(token_hash, user_id, kind, expires_at, created_at, wrapped_dek) VALUES (?,?,?,?,?,?)`,
		ns.ID, userID, string(ns.Kind), ns.ExpiresAt.Unix(), now.Unix(), ns.WrappedDEK,
	)
	if err != nil {
		return fmt.Errorf("create session: %w", err)
	}
	return nil
}

// CredentialChange atomically replaces a user's password (and optionally
// recovery) wrapping of the DEK, revokes every session and starts one new
// session. Rows are not re-encrypted: the DEK itself never changes.
//
// The If* fields are optimistic-concurrency preconditions: when set, the row
// must still hold that value or ErrConflict is returned and nothing changes.
type CredentialChange struct {
	UserID            int64
	IfPasswordHash    string
	IfWrappedRecovery string

	PasswordHash       string
	WrappedDEKPw       string
	WrappedDEKRecovery string // "" keeps the current recovery wrap
	Session            NewSession
}

func (s *Store) ChangeCredentials(c CredentialChange) error {
	if c.PasswordHash == "" || c.WrappedDEKPw == "" {
		return errors.New("change credentials: missing password wrap")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	q := `UPDATE users SET password_hash=?, wrapped_dek_pw=?`
	args := []any{c.PasswordHash, c.WrappedDEKPw}
	if c.WrappedDEKRecovery != "" {
		q += `, wrapped_dek_recovery=?`
		args = append(args, c.WrappedDEKRecovery)
	}
	q += ` WHERE id=? AND wrapped_dek_pw<>''`
	args = append(args, c.UserID)
	if c.IfPasswordHash != "" {
		q += ` AND password_hash=?`
		args = append(args, c.IfPasswordHash)
	}
	if c.IfWrappedRecovery != "" {
		q += ` AND wrapped_dek_recovery=?`
		args = append(args, c.IfWrappedRecovery)
	}
	res, err := tx.Exec(q, args...)
	if err != nil {
		return fmt.Errorf("change credentials: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		// Inside the transaction: the pool has a single connection.
		var one int
		if err := tx.QueryRow(`SELECT 1 FROM users WHERE id=?`, c.UserID).Scan(&one); errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		return ErrConflict
	}
	if c.WrappedDEKRecovery != "" {
		if err := markRecoveryKeyPending(tx, c.UserID, c.WrappedDEKRecovery); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`DELETE FROM sessions WHERE user_id=?`, c.UserID); err != nil {
		return fmt.Errorf("revoke sessions: %w", err)
	}
	if err := deleteUserMCPTx(tx, c.UserID); err != nil {
		return fmt.Errorf("revoke mcp credentials: %w", err)
	}
	if err := c.Session.insert(tx, c.UserID, s.now()); err != nil {
		return err
	}
	return tx.Commit()
}

// RewrapPassword stores a re-derived password hash and password wrap (same
// password, new Argon2id parameters). It is a no-op returning ErrConflict if
// the hash changed in the meantime.
func (s *Store) RewrapPassword(userID int64, ifPasswordHash, passwordHash, wrappedDEKPw string) error {
	res, err := s.db.Exec(`UPDATE users SET password_hash=?, wrapped_dek_pw=?
		WHERE id=? AND password_hash=? AND wrapped_dek_pw<>''`,
		passwordHash, wrappedDEKPw, userID, ifPasswordHash)
	if err != nil {
		return fmt.Errorf("rewrap password: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrConflict
	}
	return nil
}

// SetRecoveryWrap replaces the recovery wrapping of the DEK (a new recovery
// key), invalidating the previous recovery key. ErrConflict if the stored
// wrap is no longer ifWrapped (another regeneration won the race).
//
// The new key is marked unacknowledged in the same transaction (see
// RecoveryKeyPending).
func (s *Store) SetRecoveryWrap(userID int64, ifWrapped, wrapped string) error {
	if wrapped == "" {
		return errors.New("set recovery wrap: empty")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`UPDATE users SET wrapped_dek_recovery=?
		WHERE id=? AND wrapped_dek_recovery=? AND wrapped_dek_pw<>''`, wrapped, userID, ifWrapped)
	if err != nil {
		return fmt.Errorf("set recovery wrap: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrConflict
	}
	if err := markRecoveryKeyPending(tx, userID, wrapped); err != nil {
		return err
	}
	return tx.Commit()
}

// UpgradeLegacyUser turns a pre-encryption account into an encrypted one in
// a single transaction: it stores the Argon2id hash and both DEK wraps, and
// encrypts every plaintext row the user owns (email, goals, notes, folders,
// docs) with dek. If anything fails nothing changes, so a crash can never
// leave half-encrypted data. ErrConflict means the account was upgraded (or
// its password changed) concurrently; the caller should retry as a normal
// login.
func (s *Store) UpgradeLegacyUser(userID int64, legacyHash, passwordHash, wrappedDEKPw, wrappedDEKRecovery string, dek []byte) error {
	if !validDEK(dek) {
		return ErrLocked
	}
	if passwordHash == "" || wrappedDEKPw == "" || wrappedDEKRecovery == "" {
		return errors.New("upgrade legacy user: missing credentials")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var email string
	err = tx.QueryRow(`SELECT email FROM users WHERE id=? AND password_hash=? AND wrapped_dek_pw=''`,
		userID, legacyHash).Scan(&email)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrConflict
	}
	if err != nil {
		return fmt.Errorf("upgrade legacy user: %w", err)
	}
	t, c, row := emailAAD(userID)
	sealedEmail, err := sealField(dek, userID, t, c, row, strings.TrimSpace(email))
	if err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE users SET password_hash=?, wrapped_dek_pw=?, wrapped_dek_recovery=?, email=? WHERE id=?`,
		passwordHash, wrappedDEKPw, wrappedDEKRecovery, sealedEmail, userID); err != nil {
		return fmt.Errorf("upgrade legacy user: %w", err)
	}
	for _, et := range encryptedTables {
		if _, err := sealTableRows(tx, dek, et.table, et.cols, userID, userID); err != nil {
			return err
		}
	}
	// Any session of a legacy account predates encryption and holds no key.
	if _, err := tx.Exec(`DELETE FROM sessions WHERE user_id=? AND wrapped_dek=''`, userID); err != nil {
		return fmt.Errorf("upgrade legacy user: %w", err)
	}
	if err := markRecoveryKeyPending(tx, userID, wrappedDEKRecovery); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.scrubAfterUpgrade()
	return nil
}

// ---- persistent login sessions ----

// CreateSession stores a new session for userID.
func (s *Store) CreateSession(userID int64, ns NewSession) error {
	return ns.insert(s.db, userID, s.now())
}

// SessionUser resolves a live session of kind. It returns the user and the
// session's wrapped DEK; sessions without one (from before encryption at
// rest) are rejected like unknown ones.
func (s *Store) SessionUser(sessionID string, kind SessionKind) (*User, string, error) {
	now := s.now().Unix()
	row := s.db.QueryRow(
		`SELECT u.id, u.username, u.email, u.password_hash, u.timezone, u.created_at,
		        u.wrapped_dek_pw, u.wrapped_dek_recovery, s.wrapped_dek
		 FROM sessions s
		 JOIN users u ON u.id = s.user_id
		 WHERE s.token_hash=? AND s.kind=? AND s.expires_at>? AND s.wrapped_dek<>'' AND u.wrapped_dek_pw<>''`,
		sessionID, string(kind), now,
	)
	u := &User{}
	var created int64
	var wrapped string
	err := row.Scan(&u.ID, &u.Username, &u.sealedEmail, &u.PasswordHash, &u.Timezone, &created,
		&u.WrappedDEKPw, &u.WrappedDEKRecovery, &wrapped)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, "", ErrNotFound
	}
	if err != nil {
		return nil, "", fmt.Errorf("lookup session: %w", err)
	}
	u.CreatedAt = time.Unix(created, 0)
	return u, wrapped, nil
}

func (s *Store) DeleteSession(sessionID string) error {
	_, err := s.db.Exec(`DELETE FROM sessions WHERE token_hash=?`, sessionID)
	return err
}

func (s *Store) DeleteUserSessions(userID int64) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM sessions WHERE user_id=?`, userID); err != nil {
		return err
	}
	if err := deleteUserMCPTx(tx, userID); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) PruneExpiredSessions() error {
	now := s.now().Unix()
	if _, err := s.db.Exec(`DELETE FROM sessions WHERE expires_at<=?`, now); err != nil {
		return err
	}
	return s.PruneExpiredMCP()
}

// ClaimLegacyData assigns rows from a pre-multiuser database (user_id=0) to
// userID. For an encrypted account dek is required and the rows are
// encrypted in the same transaction; for a legacy account (dek nil) they stay
// plaintext and are encrypted with the rest on its first login.
func (s *Store) ClaimLegacyData(userID int64, dek []byte) (LegacyStats, error) {
	var st LegacyStats
	u, err := s.UserByID(userID)
	if err != nil {
		return st, err
	}
	if u.Encrypted() && !validDEK(dek) {
		return st, ErrLocked
	}
	if testHookBeforeClaimTx != nil {
		testHookBeforeClaimTx()
	}
	tx, err := s.db.Begin()
	if err != nil {
		return st, err
	}
	defer tx.Rollback()
	// Re-check inside the transaction: if the account was upgraded (or
	// otherwise changed encryption state) since the lookup above, plaintext
	// rows must not be attached to an encrypted account, nor ciphertext
	// sealed for a key the account no longer expects.
	var wrappedPw string
	if err := tx.QueryRow(`SELECT wrapped_dek_pw FROM users WHERE id=?`, userID).Scan(&wrappedPw); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return st, ErrNotFound
		}
		return st, fmt.Errorf("claim: %w", err)
	}
	if (wrappedPw != "") != u.Encrypted() {
		return st, ErrConflict
	}

	counts := map[string]*int64{"goals": &st.Goals, "notes": &st.Notes, "folders": &st.Folders, "docs": &st.Docs}
	for _, et := range encryptedTables {
		dst := counts[et.table]
		if u.Encrypted() {
			if *dst, err = sealTableRows(tx, dek, et.table, et.cols, 0, userID); err != nil {
				return st, fmt.Errorf("claim %s: %w", et.table, err)
			}
			continue
		}
		res, err := tx.Exec(`UPDATE `+et.table+` SET user_id=? WHERE user_id=0`, userID)
		if err != nil {
			return st, fmt.Errorf("claim %s: %w", et.table, err)
		}
		*dst, _ = res.RowsAffected()
	}
	// Avoid primary key collision if the user already has a setting with the same key.
	res, err := tx.Exec(`INSERT OR IGNORE INTO settings(user_id, key, value)
		SELECT ?, key, value FROM settings WHERE user_id=0`, userID)
	if err != nil {
		return st, fmt.Errorf("claim settings: %w", err)
	}
	st.Settings, _ = res.RowsAffected()
	if _, err := tx.Exec(`DELETE FROM settings WHERE user_id=0`); err != nil {
		return st, fmt.Errorf("cleanup legacy settings: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return st, err
	}
	if u.Encrypted() {
		s.scrubAfterUpgrade()
	}
	return st, nil
}

// testHookBeforeClaimTx, when set by a test, runs between ClaimLegacyData's
// account lookup and its transaction.
var testHookBeforeClaimTx func()

// ---- recovery-key acknowledgement ----

// settingRecoveryKeyPending is set (to the key's RecoveryKeyID) whenever a
// recovery key is issued and cleared only when the user confirms saving it.
// A key that was never confirmed (closed tab, lost response, an app build
// that ignores recovery_key) keeps the account flagged, so the web UI can
// warn until a new key is issued and acknowledged.
const settingRecoveryKeyPending = "recovery_key_pending"

// RecoveryKeyID names a recovery key without revealing anything about it: a
// short hash of its stored wrap, which is ciphertext already in the database.
func RecoveryKeyID(wrapped string) string {
	sum := sha256.Sum256([]byte("goaler-v1-recovery-key-id\x00" + wrapped))
	return hex.EncodeToString(sum[:8])
}

func markRecoveryKeyPending(tx *sql.Tx, userID int64, wrapped string) error {
	_, err := tx.Exec(`INSERT INTO settings(user_id, key, value) VALUES (?,?,?)
		ON CONFLICT(user_id, key) DO UPDATE SET value=excluded.value`,
		userID, settingRecoveryKeyPending, RecoveryKeyID(wrapped))
	if err != nil {
		return fmt.Errorf("mark recovery key pending: %w", err)
	}
	return nil
}

// RecoveryKeyPending returns the ID of the user's recovery key that has not
// been confirmed saved yet, or "" if there is none.
func (s *Store) RecoveryKeyPending(userID int64) (string, error) {
	return s.Settings(userID).Get(settingRecoveryKeyPending)
}

// AckRecoveryKey records that the user saved their recovery key. With a
// keyID it only clears that key: confirming an old page must not hide a newer
// key issued in another window. An empty keyID clears whatever is pending.
func (s *Store) AckRecoveryKey(userID int64, keyID string) error {
	q := `DELETE FROM settings WHERE user_id=? AND key=?`
	args := []any{userID, settingRecoveryKeyPending}
	if keyID != "" {
		q += ` AND value=?`
		args = append(args, keyID)
	}
	if _, err := s.db.Exec(q, args...); err != nil {
		return fmt.Errorf("acknowledge recovery key: %w", err)
	}
	return nil
}
