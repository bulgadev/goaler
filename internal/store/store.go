// Package store persists users, sessions, goals, goal flags, completions, notes, folders,
// docs, calendar events, and per-user settings in SQLite, and images in
// encrypted files beside it (images.go).
//
// Personal content (goal titles, flag names, sticky notes, folder names, docs, images, events, email) is
// encrypted at rest with the owning user's data key (DEK); see crypt.go and
// SECURITY.md. Content is only reachable through a UserStore built with that
// key (ForUser). Plaintext metadata that the server needs without the key,
// such as passcode hashes, goes through Settings instead.
package store

import (
	"database/sql"
	"errors"
	"fmt"
	"log"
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

// ErrConflict means the record changed since the caller last read it.
var ErrConflict = errors.New("changed elsewhere")

type Store struct {
	db  *sql.DB
	now func() time.Time

	blobDir        string // encrypted image files, see images.go
	maxUserStorage int64  // bytes of image files per user
}

// UserStore scopes all data operations to a single user and their timezone.
// It borrows the user's DEK: the caller owns the slice and zeroes it when the
// request ends, after which every encrypted operation fails with ErrLocked.
type UserStore struct {
	s      *Store
	userID int64
	loc    *time.Location
	dek    []byte
}

const schema = `
CREATE TABLE IF NOT EXISTS users (
	id            INTEGER PRIMARY KEY AUTOINCREMENT,
	username      TEXT    NOT NULL UNIQUE COLLATE NOCASE,
	email         TEXT    NOT NULL DEFAULT '',
	password_hash TEXT    NOT NULL,
	timezone      TEXT    NOT NULL DEFAULT 'UTC',
	created_at    INTEGER NOT NULL,
	wrapped_dek_pw       TEXT NOT NULL DEFAULT '',
	wrapped_dek_recovery TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS sessions (
	token_hash TEXT    PRIMARY KEY,
	user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	kind       TEXT    NOT NULL DEFAULT 'web',
	expires_at INTEGER NOT NULL,
	created_at INTEGER NOT NULL,
	wrapped_dek TEXT   NOT NULL DEFAULT ''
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
CREATE TABLE IF NOT EXISTS tags (
	id         INTEGER PRIMARY KEY AUTOINCREMENT,
	user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	name       TEXT    NOT NULL DEFAULT '',
	color      TEXT    NOT NULL DEFAULT 'red',
	hidden     INTEGER NOT NULL DEFAULT 0,
	created_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_tags_user ON tags(user_id, id);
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
	version    INTEGER NOT NULL DEFAULT 0,
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS events (
	id          INTEGER PRIMARY KEY AUTOINCREMENT,
	user_id     INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	title       TEXT    NOT NULL DEFAULT '',
	day         TEXT    NOT NULL DEFAULT '',
	time_of_day TEXT    NOT NULL DEFAULT '',
	color       TEXT    NOT NULL DEFAULT 'default',
	recur       TEXT    NOT NULL DEFAULT '' CHECK (recur IN ('','weekly','monthly','yearly')),
	created_at  INTEGER NOT NULL,
	updated_at  INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_events_user ON events(user_id);
CREATE TABLE IF NOT EXISTS images (
	id          TEXT    PRIMARY KEY,
	user_id     INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	size_bytes  INTEGER NOT NULL,
	meta        TEXT    NOT NULL,
	has_thumb   INTEGER NOT NULL DEFAULT 0,
	created_at  INTEGER NOT NULL,
	orphaned_at INTEGER
);
CREATE INDEX IF NOT EXISTS idx_images_user ON images(user_id);
CREATE INDEX IF NOT EXISTS idx_images_orphaned ON images(orphaned_at) WHERE orphaned_at IS NOT NULL;
CREATE TABLE IF NOT EXISTS note_images (
	note_id  INTEGER NOT NULL REFERENCES notes(id) ON DELETE CASCADE,
	image_id TEXT    NOT NULL REFERENCES images(id) ON DELETE CASCADE,
	position INTEGER NOT NULL,
	PRIMARY KEY (note_id, image_id)
);
CREATE INDEX IF NOT EXISTS idx_note_images_image ON note_images(image_id);
CREATE TABLE IF NOT EXISTS doc_images (
	doc_id   INTEGER NOT NULL REFERENCES docs(id) ON DELETE CASCADE,
	image_id TEXT    NOT NULL REFERENCES images(id) ON DELETE CASCADE,
	PRIMARY KEY (doc_id, image_id)
);
CREATE INDEX IF NOT EXISTS idx_doc_images_image ON doc_images(image_id);
CREATE TABLE IF NOT EXISTS settings (
	user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	key     TEXT    NOT NULL,
	value   TEXT    NOT NULL,
	PRIMARY KEY (user_id, key)
);
CREATE TABLE IF NOT EXISTS oauth_clients (
	client_id     TEXT    PRIMARY KEY,
	client_name   TEXT    NOT NULL,
	redirect_uris TEXT    NOT NULL,
	created_at    INTEGER NOT NULL,
	last_used_at  INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS oauth_grants (
	id           INTEGER PRIMARY KEY AUTOINCREMENT,
	user_id      INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	client_id    TEXT    NOT NULL REFERENCES oauth_clients(client_id) ON DELETE CASCADE,
	client_name  TEXT    NOT NULL,
	scope        TEXT    NOT NULL,
	created_at   INTEGER NOT NULL,
	last_used_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_oauth_grants_user ON oauth_grants(user_id);
CREATE TABLE IF NOT EXISTS oauth_codes (
	code_id        TEXT    PRIMARY KEY,
	user_id        INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	client_id      TEXT    NOT NULL REFERENCES oauth_clients(client_id) ON DELETE CASCADE,
	client_name    TEXT    NOT NULL,
	redirect_uri   TEXT    NOT NULL,
	code_challenge TEXT    NOT NULL,
	resource       TEXT    NOT NULL DEFAULT '',
	scope          TEXT    NOT NULL,
	wrapped_dek    TEXT    NOT NULL,
	expires_at     INTEGER NOT NULL,
	created_at     INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_oauth_codes_expires ON oauth_codes(expires_at);
CREATE TABLE IF NOT EXISTS oauth_tokens (
	token_id    TEXT    PRIMARY KEY,
	grant_id    INTEGER NOT NULL REFERENCES oauth_grants(id) ON DELETE CASCADE,
	user_id     INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	kind        TEXT    NOT NULL CHECK (kind IN ('access','refresh')),
	scope       TEXT    NOT NULL,
	wrapped_dek TEXT    NOT NULL,
	used_at     INTEGER NOT NULL DEFAULT 0,
	expires_at  INTEGER NOT NULL,
	created_at  INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_oauth_tokens_grant ON oauth_tokens(grant_id);
CREATE INDEX IF NOT EXISTS idx_oauth_tokens_user ON oauth_tokens(user_id);
CREATE INDEX IF NOT EXISTS idx_oauth_tokens_expires ON oauth_tokens(expires_at);
CREATE TABLE IF NOT EXISTS mcp_pats (
	id           INTEGER PRIMARY KEY AUTOINCREMENT,
	token_id     TEXT    NOT NULL UNIQUE,
	user_id      INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	name         TEXT    NOT NULL,
	scope        TEXT    NOT NULL,
	wrapped_dek  TEXT    NOT NULL,
	expires_at   INTEGER NOT NULL DEFAULT 0,
	created_at   INTEGER NOT NULL,
	last_used_at INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_mcp_pats_user ON mcp_pats(user_id);
`

// Open opens (creating if needed) the SQLite database at path.
func Open(path string) (*Store, error) {
	if dir := filepath.Dir(path); dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, fmt.Errorf("create db dir: %w", err)
		}
	}
	// secure_delete zeroes the space of deleted and overwritten records, so a
	// row rewritten as ciphertext (legacy upgrade) leaves no plaintext behind
	// in free pages of the file. It only covers space freed while it is on;
	// older free pages are scrubbed by VACUUM (see ScrubFreePages).
	//
	// temp_store=MEMORY keeps SQLite's transient files (the copy VACUUM
	// builds, large sorts) in RAM, so VACUUM also works in a container with a
	// read-only root filesystem and never spills database pages to /tmp.
	dsn := "file:" + path + "?_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)" +
		"&_pragma=secure_delete(1)&_pragma=temp_store(MEMORY)"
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
	s := &Store{db: db, now: time.Now,
		blobDir: filepath.Join(filepath.Dir(path), "blobs"), maxUserStorage: DefaultMaxUserStorage}
	if err := s.scrubOnce(); err != nil {
		db.Close()
		return nil, fmt.Errorf("scrub free pages: %w", err)
	}
	return s, nil
}

// scrubbedVersion is the PRAGMA user_version recorded once the database file
// has been VACUUMed under secure_delete. Databases from before encryption at
// rest (or opened by an earlier build of it) may hold deleted or overwritten
// plaintext in free pages, which secure_delete never revisits.
const scrubbedVersion = 1

// scrubOnce runs ScrubFreePages the first time a database is opened by this
// build and records that in user_version. A fresh database is cheap to
// VACUUM, so new installs take the same path.
func (s *Store) scrubOnce() error {
	var v int
	if err := s.db.QueryRow(`PRAGMA user_version`).Scan(&v); err != nil {
		return err
	}
	if v >= scrubbedVersion {
		return nil
	}
	if err := s.ScrubFreePages(); err != nil {
		return err
	}
	_, err := s.db.Exec(fmt.Sprintf(`PRAGMA user_version=%d`, scrubbedVersion))
	return err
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

	// Columns added after release: sessions.kind (web/app), docs.version
	// (optimistic concurrency for app edits).
	for _, c := range []struct{ table, col, def string }{
		{"sessions", "kind", `TEXT NOT NULL DEFAULT 'web'`},
		{"docs", "version", `INTEGER NOT NULL DEFAULT 0`},
	} {
		has, err := tableHasColumn(db, c.table, c.col)
		if err != nil {
			return err
		}
		if !has {
			if _, err := db.Exec(`ALTER TABLE ` + c.table + ` ADD COLUMN ` + c.col + ` ` + c.def); err != nil {
				return fmt.Errorf("add %s.%s: %w", c.table, c.col, err)
			}
		}
	}

	// Encryption at rest: users carry their DEK wrapped by the password KEK
	// and by the recovery KEK; each session carries it wrapped by its own
	// session KEK. Sessions from before this upgrade have no wrapped DEK and
	// can never unlock data, so they are dropped (users sign in once more,
	// which also upgrades their account, see auth.Login).
	hasSessionDEK, err := tableHasColumn(db, "sessions", "wrapped_dek")
	if err != nil {
		return err
	}
	for _, c := range []struct{ table, col string }{
		{"users", "wrapped_dek_pw"},
		{"users", "wrapped_dek_recovery"},
		{"sessions", "wrapped_dek"},
	} {
		has, err := tableHasColumn(db, c.table, c.col)
		if err != nil {
			return err
		}
		if !has {
			if _, err := db.Exec(`ALTER TABLE ` + c.table + ` ADD COLUMN ` + c.col + ` TEXT NOT NULL DEFAULT ''`); err != nil {
				return fmt.Errorf("add %s.%s: %w", c.table, c.col, err)
			}
		}
	}
	if !hasSessionDEK {
		if _, err := db.Exec(`DELETE FROM sessions WHERE wrapped_dek = ''`); err != nil {
			return fmt.Errorf("drop legacy sessions: %w", err)
		}
		// Plaintext deleted or edited before this upgrade may still sit in
		// free pages; Open scrubs them right after migrating (scrubOnce).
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

	// Goal flags (tags.go): at most one per goal, cleared when the flag is deleted.
	hasGoalTag, err := tableHasColumn(db, "goals", "tag_id")
	if err != nil {
		return err
	}
	if !hasGoalTag {
		if _, err := db.Exec(`ALTER TABLE goals ADD COLUMN tag_id INTEGER REFERENCES tags(id) ON DELETE SET NULL`); err != nil {
			return fmt.Errorf("add goals.tag_id: %w", err)
		}
	}

	indexes := []string{
		`CREATE INDEX IF NOT EXISTS idx_goals_tag ON goals(tag_id)`,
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

// ScrubFreePages rewrites the database file without its free pages (VACUUM)
// and then copies the result out of the write-ahead log and truncates it
// (wal_checkpoint(TRUNCATE)). Afterwards no deleted or overwritten record,
// including plaintext from before an account was encrypted, survives in
// goaler.db or goaler.db-wal. VACUUM builds its copy in memory
// (temp_store=MEMORY), so it needs about the database's size in free RAM but
// no writable temp directory.
//
// It must not run inside a transaction. The pool has one connection, so other
// requests wait while it runs (milliseconds for a typical Goaler database).
func (s *Store) ScrubFreePages() error {
	if _, err := s.db.Exec(`VACUUM`); err != nil {
		return fmt.Errorf("vacuum: %w", err)
	}
	var busy, logPages, done int
	if err := s.db.QueryRow(`PRAGMA wal_checkpoint(TRUNCATE)`).Scan(&busy, &logPages, &done); err != nil {
		return fmt.Errorf("checkpoint: %w", err)
	}
	if busy != 0 {
		// Another connection (another process) held the log open; the
		// next checkpoint finishes the job.
		return errors.New("checkpoint: database busy, write-ahead log not truncated")
	}
	return nil
}

// scrubAfterUpgrade is ScrubFreePages for paths that just rewrote plaintext
// rows as ciphertext. The rewrite has committed either way, so a failure is
// logged rather than returned; the operator can rerun it with -vacuum.
func (s *Store) scrubAfterUpgrade() {
	if err := s.ScrubFreePages(); err != nil {
		log.Printf("store: scrub free pages after encrypting legacy rows: %v (run goaler -vacuum)", err)
	}
}

// SetClock overrides the time source (for tests).
func (s *Store) SetClock(now func() time.Time) { s.now = now }

// ForUser returns a view of the store scoped to userID and timezone that
// encrypts and decrypts with dek (borrowed, not copied). With a nil or zeroed
// dek the view is locked: content methods return ErrLocked, while metadata
// such as Points and Settings still works.
func (s *Store) ForUser(userID int64, timezone string, dek []byte) *UserStore {
	loc := loadLocation(timezone)
	return &UserStore{s: s, userID: userID, loc: loc, dek: dek}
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
