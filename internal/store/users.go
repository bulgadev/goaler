package store

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

type User struct {
	ID           int64
	Username     string
	Email        string
	PasswordHash string
	Timezone     string
	CreatedAt    time.Time
}

type LegacyStats struct {
	Goals    int64
	Notes    int64
	Folders  int64
	Docs     int64
	Settings int64
}

const userCols = `id, username, email, password_hash, timezone, created_at`

func scanUser(sc interface{ Scan(...any) error }) (*User, error) {
	u := &User{}
	var created int64
	if err := sc.Scan(&u.ID, &u.Username, &u.Email, &u.PasswordHash, &u.Timezone, &created); err != nil {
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

func (s *Store) CreateUser(username, passwordHash, email, timezone string) (*User, error) {
	username = strings.TrimSpace(username)
	email = strings.TrimSpace(email)
	timezone = normalizeTimezone(timezone)
	res, err := s.db.Exec(
		`INSERT INTO users(username, email, password_hash, timezone, created_at) VALUES (?,?,?,?,?)`,
		username, email, passwordHash, timezone, s.now().Unix(),
	)
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "unique") {
			return nil, ErrUsernameTaken
		}
		return nil, fmt.Errorf("create user: %w", err)
	}
	id, _ := res.LastInsertId()
	return s.UserByID(id)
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

func (s *Store) UpdateUserProfile(id int64, email, timezone string) (*User, error) {
	email = strings.TrimSpace(email)
	timezone = normalizeTimezone(timezone)
	res, err := s.db.Exec(`UPDATE users SET email=?, timezone=? WHERE id=?`, email, timezone, id)
	if err != nil {
		return nil, fmt.Errorf("update user profile: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, ErrNotFound
	}
	return s.UserByID(id)
}

func (s *Store) UpdateUserPassword(id int64, passwordHash string) error {
	res, err := s.db.Exec(`UPDATE users SET password_hash=? WHERE id=?`, passwordHash, id)
	if err != nil {
		return fmt.Errorf("update password: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// ResetUserPassword atomically stores a new password hash, revokes every login
// session of the user and creates one fresh session (tokenHash).
func (s *Store) ResetUserPassword(id int64, passwordHash, tokenHash string, expiresAt time.Time) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`UPDATE users SET password_hash=? WHERE id=?`, passwordHash, id)
	if err != nil {
		return fmt.Errorf("update password: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	if _, err := tx.Exec(`DELETE FROM sessions WHERE user_id=?`, id); err != nil {
		return fmt.Errorf("revoke sessions: %w", err)
	}
	if _, err := tx.Exec(
		`INSERT INTO sessions(token_hash, user_id, expires_at, created_at) VALUES (?,?,?,?)`,
		tokenHash, id, expiresAt.Unix(), s.now().Unix(),
	); err != nil {
		return fmt.Errorf("create session: %w", err)
	}
	return tx.Commit()
}

// ---- persistent login sessions ----

func (s *Store) CreateSession(tokenHash string, userID int64, expiresAt time.Time) error {
	_, err := s.db.Exec(
		`INSERT INTO sessions(token_hash, user_id, expires_at, created_at) VALUES (?,?,?,?)`,
		tokenHash, userID, expiresAt.Unix(), s.now().Unix(),
	)
	if err != nil {
		return fmt.Errorf("create session: %w", err)
	}
	return nil
}

func (s *Store) SessionUser(tokenHash string) (*User, error) {
	now := s.now().Unix()
	u, err := scanUser(s.db.QueryRow(
		`SELECT u.id, u.username, u.email, u.password_hash, u.timezone, u.created_at
		 FROM sessions s
		 JOIN users u ON u.id = s.user_id
		 WHERE s.token_hash=? AND s.expires_at>?`,
		tokenHash, now,
	))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("lookup session: %w", err)
	}
	return u, nil
}

func (s *Store) DeleteSession(tokenHash string) error {
	_, err := s.db.Exec(`DELETE FROM sessions WHERE token_hash=?`, tokenHash)
	return err
}

func (s *Store) DeleteUserSessions(userID int64) error {
	_, err := s.db.Exec(`DELETE FROM sessions WHERE user_id=?`, userID)
	return err
}

func (s *Store) DeleteOtherUserSessions(userID int64, keepTokenHash string) error {
	_, err := s.db.Exec(`DELETE FROM sessions WHERE user_id=? AND token_hash<>?`, userID, keepTokenHash)
	return err
}

func (s *Store) PruneExpiredSessions() error {
	_, err := s.db.Exec(`DELETE FROM sessions WHERE expires_at<=?`, s.now().Unix())
	return err
}

// ClaimLegacyData assigns rows from a pre-multiuser database (user_id=0) to userID.
func (s *Store) ClaimLegacyData(userID int64) (LegacyStats, error) {
	var st LegacyStats
	if _, err := s.UserByID(userID); err != nil {
		return st, err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return st, err
	}
	defer tx.Rollback()

	claim := func(table string, dst *int64) error {
		res, err := tx.Exec(`UPDATE `+table+` SET user_id=? WHERE user_id=0`, userID)
		if err != nil {
			return fmt.Errorf("claim %s: %w", table, err)
		}
		*dst, _ = res.RowsAffected()
		return nil
	}
	if err := claim("goals", &st.Goals); err != nil {
		return st, err
	}
	if err := claim("notes", &st.Notes); err != nil {
		return st, err
	}
	if err := claim("folders", &st.Folders); err != nil {
		return st, err
	}
	if err := claim("docs", &st.Docs); err != nil {
		return st, err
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
	return st, nil
}
