// Package store persists users, sessions, goals, completions, notes, folders,
// docs, and per-user settings in SQLite.
package store

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
	_ "time/tzdata"

	_ "modernc.org/sqlite"
)

// ErrNotFound is returned when a row does not exist (or belongs to another user).
var ErrNotFound = errors.New("not found")

// ErrInvalidParent is returned when a folder move would create a cycle or reference a missing parent.
var ErrInvalidParent = errors.New("invalid parent folder")

// ErrUsernameTaken is returned when creating a user with an existing username.
var ErrUsernameTaken = errors.New("username already taken")

type Store struct {
	db  *sql.DB
	now func() time.Time
}

// UserStore scopes all data operations to a single user and their timezone.
type UserStore struct {
	s      *Store
	userID int64
	loc    *time.Location
}

const schema = `
CREATE TABLE IF NOT EXISTS users (
	id            INTEGER PRIMARY KEY AUTOINCREMENT,
	username      TEXT    NOT NULL UNIQUE COLLATE NOCASE,
	email         TEXT    NOT NULL DEFAULT '',
	password_hash TEXT    NOT NULL,
	timezone      TEXT    NOT NULL DEFAULT 'UTC',
	created_at    INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS sessions (
	token_hash TEXT    PRIMARY KEY,
	user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	expires_at INTEGER NOT NULL,
	created_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_sessions_user ON sessions(user_id);
CREATE INDEX IF NOT EXISTS idx_sessions_expires ON sessions(expires_at);

CREATE TABLE IF NOT EXISTS goals (
	id         INTEGER PRIMARY KEY AUTOINCREMENT,
	user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	title      TEXT    NOT NULL,
	kind       TEXT    NOT NULL CHECK (kind IN ('once','daily','weekly','repeat')),
	points     INTEGER NOT NULL DEFAULT 10,
	created_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS completions (
	id           INTEGER PRIMARY KEY AUTOINCREMENT,
	goal_id      INTEGER NOT NULL REFERENCES goals(id) ON DELETE CASCADE,
	points       INTEGER NOT NULL,
	completed_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_completions_goal ON completions(goal_id, completed_at);
CREATE TABLE IF NOT EXISTS notes (
	id         INTEGER PRIMARY KEY AUTOINCREMENT,
	user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	title      TEXT    NOT NULL DEFAULT '',
	body       TEXT    NOT NULL DEFAULT '',
	color      TEXT    NOT NULL DEFAULT 'default',
	pinned     INTEGER NOT NULL DEFAULT 0,
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS folders (
	id         INTEGER PRIMARY KEY AUTOINCREMENT,
	user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	name       TEXT    NOT NULL,
	parent_id  INTEGER REFERENCES folders(id) ON DELETE SET NULL,
	created_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_folders_parent ON folders(parent_id);
CREATE TABLE IF NOT EXISTS docs (
	id         INTEGER PRIMARY KEY AUTOINCREMENT,
	user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	folder_id  INTEGER REFERENCES folders(id) ON DELETE SET NULL,
	title      TEXT    NOT NULL DEFAULT '',
	content    TEXT    NOT NULL DEFAULT '',
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS settings (
	user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	key     TEXT    NOT NULL,
	value   TEXT    NOT NULL,
	PRIMARY KEY (user_id, key)
);
`

// Open opens (creating if needed) the SQLite database at path.
func Open(path string) (*Store, error) {
	if dir := filepath.Dir(path); dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, fmt.Errorf("create db dir: %w", err)
		}
	}
	dsn := "file:" + path + "?_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open db: %w", err)
	}
	db.SetMaxOpenConns(1) // SQLite: one writer, keeps things simple
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("init schema: %w", err)
	}
	if err := migrate(db); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrate: %w", err)
	}
	return &Store{db: db, now: time.Now}, nil
}

func migrate(db *sql.DB) error {
	// Legacy single-user DB migrations.
	hasFolderCol, err := tableHasColumn(db, "docs", "folder_id")
	if err != nil {
		return err
	}
	if !hasFolderCol {
		if _, err := db.Exec(`ALTER TABLE docs ADD COLUMN folder_id INTEGER REFERENCES folders(id) ON DELETE SET NULL`); err != nil {
			return err
		}
	}

	for _, tbl := range []string{"goals", "notes", "folders", "docs"} {
		hasUser, err := tableHasColumn(db, tbl, "user_id")
		if err != nil {
			return err
		}
		if !hasUser {
			if _, err := db.Exec(`ALTER TABLE ` + tbl + ` ADD COLUMN user_id INTEGER NOT NULL DEFAULT 0`); err != nil {
				return fmt.Errorf("add user_id to %s: %w", tbl, err)
			}
		}
	}

	// Legacy settings table had PRIMARY KEY (key) without user_id.
	hasSettingsUser, err := tableHasColumn(db, "settings", "user_id")
	if err != nil {
		return err
	}
	if !hasSettingsUser {
		tx, err := db.Begin()
		if err != nil {
			return err
		}
		defer tx.Rollback()
		stmts := []string{
			`CREATE TABLE settings_new (
				user_id INTEGER NOT NULL DEFAULT 0,
				key     TEXT    NOT NULL,
				value   TEXT    NOT NULL,
				PRIMARY KEY (user_id, key)
			)`,
			`INSERT INTO settings_new(user_id, key, value) SELECT 0, key, value FROM settings`,
			`DROP TABLE settings`,
			`ALTER TABLE settings_new RENAME TO settings`,
		}
		for _, q := range stmts {
			if _, err := tx.Exec(q); err != nil {
				return fmt.Errorf("migrate settings: %w", err)
			}
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}

	indexes := []string{
		`CREATE INDEX IF NOT EXISTS idx_goals_user ON goals(user_id, id)`,
		`CREATE INDEX IF NOT EXISTS idx_notes_user ON notes(user_id, pinned, updated_at)`,
		`CREATE INDEX IF NOT EXISTS idx_folders_user ON folders(user_id, parent_id)`,
		`CREATE INDEX IF NOT EXISTS idx_docs_folder ON docs(folder_id)`,
		`CREATE INDEX IF NOT EXISTS idx_docs_user ON docs(user_id, folder_id, updated_at)`,
	}
	for _, idx := range indexes {
		if _, err := db.Exec(idx); err != nil {
			return err
		}
	}
	return nil
}

func tableHasColumn(db *sql.DB, table, col string) (bool, error) {
	rows, err := db.Query(`PRAGMA table_info(` + table + `)`)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var cid int
		var name, ctype string
		var notnull int
		var dflt sql.NullString
		var pk int
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
			return false, err
		}
		if name == col {
			return true, nil
		}
	}
	return false, rows.Err()
}

func (s *Store) Close() error { return s.db.Close() }

// SetClock overrides the time source (for tests).
func (s *Store) SetClock(now func() time.Time) { s.now = now }

// ForUser returns a view of the store scoped to userID and timezone.
func (s *Store) ForUser(userID int64, timezone string) *UserStore {
	loc := loadLocation(timezone)
	return &UserStore{s: s, userID: userID, loc: loc}
}

// UserID returns the owner ID of this scoped store.
func (u *UserStore) UserID() int64 { return u.userID }

func (u *UserStore) now() time.Time {
	return u.s.now().In(u.loc)
}

func loadLocation(tz string) *time.Location {
	if tz == "" {
		return time.UTC
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return time.UTC
	}
	return loc
}

// ValidTimezone reports whether tz is a valid IANA timezone name.
func ValidTimezone(tz string) bool {
	if tz == "" || tz == "Local" {
		return false
	}
	_, err := time.LoadLocation(tz)
	return err == nil
}

func startOfDay(t time.Time) time.Time {
	y, m, d := t.Date()
	return time.Date(y, m, d, 0, 0, 0, 0, t.Location())
}

// startOfWeek returns Monday 00:00 of t's week.
func startOfWeek(t time.Time) time.Time {
	day := startOfDay(t)
	offset := (int(day.Weekday()) + 6) % 7 // Monday=0 ... Sunday=6
	return day.AddDate(0, 0, -offset)
}
