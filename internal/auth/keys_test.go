package auth

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"goaler/internal/store"
	"goaler/internal/vault"
)

type env struct {
	svc  *Service
	s    *store.Store
	raw  *sql.DB // second connection for inspecting what is really on disk
	now  *time.Time
	path string
}

func newEnvAt(t *testing.T, path string) *env {
	t.Helper()
	s, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	raw, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { raw.Close() })
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	e := &env{s: s, raw: raw, now: &now, path: path}
	s.SetClock(func() time.Time { return *e.now })
	e.svc = New(s)
	e.svc.SetClock(func() time.Time { return *e.now })
	if err := e.svc.SetKDFParams(fastKDF); err != nil {
		t.Fatal(err)
	}
	return e
}

func newEnv(t *testing.T) *env { return newEnvAt(t, filepath.Join(t.TempDir(), "k.db")) }

func (e *env) rawString(t *testing.T, q string, args ...any) string {
	t.Helper()
	var v string
	if err := e.raw.QueryRow(q, args...).Scan(&v); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	return v
}

// assertDiskHasNo scans every text column of every table for the secrets.
func (e *env) assertDiskHasNo(t *testing.T, secrets ...string) {
	t.Helper()
	for _, tc := range [][2]string{
		{"users", "email"}, {"goals", "title"}, {"notes", "title"}, {"notes", "body"},
		{"folders", "name"}, {"docs", "title"}, {"docs", "content"},
		{"users", "password_hash"}, {"users", "wrapped_dek_pw"}, {"users", "wrapped_dek_recovery"},
		{"sessions", "wrapped_dek"}, {"sessions", "token_hash"}, {"settings", "value"},
	} {
		rows, err := e.raw.Query(`SELECT ` + tc[1] + ` FROM ` + tc[0])
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var v string
			_ = rows.Scan(&v)
			for _, sec := range secrets {
				if sec != "" && strings.Contains(v, sec) {
					t.Errorf("%s.%s contains %q", tc[0], tc[1], sec)
				}
			}
		}
		rows.Close()
	}
}

func TestRegisterCreatesEncryptedAccount(t *testing.T) {
	e := newEnv(t)
	un, err := e.svc.Register("alice", "correct-horse-battery", "alice@example.com", "UTC")
	if err != nil {
		t.Fatal(err)
	}
	defer un.Close()
	u := un.User
	if !u.Encrypted() || u.Email != "alice@example.com" || len(un.DEK) != vault.KeySize {
		t.Fatalf("register = %+v", u)
	}
	if _, err := vault.ParseRecoveryKey(un.RecoveryKey); err != nil {
		t.Fatalf("recovery key %q: %v", un.RecoveryKey, err)
	}
	if !strings.HasPrefix(u.PasswordHash, "argon2id$v=19$m=64,t=1,p=1$") {
		t.Fatalf("hash = %q", u.PasswordHash)
	}
	for _, w := range []string{u.WrappedDEKPw, u.WrappedDEKRecovery} {
		if !vault.IsEncrypted(w) {
			t.Fatalf("wrap = %q", w)
		}
	}

	tok, err := e.svc.NewLoginSession(u.ID, un.DEK)
	if err != nil {
		t.Fatal(err)
	}
	su, dek, err := e.svc.SessionUser(tok)
	if err != nil || su.Email != "alice@example.com" || !bytes.Equal(dek, un.DEK) {
		t.Fatalf("SessionUser = %+v %v", su, err)
	}
	// The stored session id is an HKDF output, not the token or its SHA-256.
	stored := e.rawString(t, `SELECT token_hash FROM sessions`)
	legacy := sha256.Sum256([]byte(tok))
	wantID, _ := vault.SessionID(tok)
	if stored != wantID || stored == hex.EncodeToString(legacy[:]) || strings.Contains(stored, tok) {
		t.Fatalf("session id = %q", stored)
	}
	if !vault.IsEncrypted(e.rawString(t, `SELECT wrapped_dek FROM sessions`)) {
		t.Fatal("session wrap not stored")
	}
	// A browser token is not an app token.
	if _, _, err := e.svc.AppSessionUser(tok); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("web token as app: %v", err)
	}
	for _, bad := range []string{"", "garbage", tok[:20], strings.Repeat("A", 43)} {
		if _, _, err := e.svc.SessionUser(bad); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("SessionUser(%q) = %v", bad, err)
		}
	}
	e.assertDiskHasNo(t, "alice@example.com", "correct-horse-battery", tok, un.RecoveryKey,
		strings.ReplaceAll(un.RecoveryKey, "-", ""))

	if err := e.svc.DeleteLoginSession(tok); err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.svc.SessionUser(tok); !errors.Is(err, store.ErrNotFound) {
		t.Fatal("logout left the session alive")
	}
}

func TestTamperedSessionWrapIsRejected(t *testing.T) {
	e := newEnv(t)
	a := register(t, e.svc, "alice", "correct-horse-battery")
	b := register(t, e.svc, "bob", "bob-password-123")
	ta, _ := e.svc.NewLoginSession(a.ID, a.DEK)
	tb, _ := e.svc.NewLoginSession(b.ID, b.DEK)
	ida, _ := vault.SessionID(ta)
	idb, _ := vault.SessionID(tb)

	// Graft Bob's wrapped DEK onto Alice's session: wrong KEK and wrong AAD.
	wb := e.rawString(t, `SELECT wrapped_dek FROM sessions WHERE token_hash=?`, idb)
	if _, err := e.raw.Exec(`UPDATE sessions SET wrapped_dek=? WHERE token_hash=?`, wb, ida); err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.svc.SessionUser(ta); err == nil {
		t.Fatal("grafted session wrap accepted")
	}
	// Re-point Bob's session row at Alice: the AAD binds the user id.
	if _, err := e.raw.Exec(`UPDATE sessions SET user_id=? WHERE token_hash=?`, a.ID, idb); err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.svc.SessionUser(tb); !errors.Is(err, vault.ErrDecrypt) {
		t.Fatalf("re-owned session = %v", err)
	}
}

func TestChangePasswordRewrapsWithoutReencrypting(t *testing.T) {
	e := newEnv(t)
	u := register(t, e.svc, "alice", "correct-horse-battery")
	us := e.s.ForUser(u.ID, u.Timezone, u.DEK)
	n, err := us.CreateNote("Secret", "the body", "default")
	if err != nil {
		t.Fatal(err)
	}
	bodyBefore := e.rawString(t, `SELECT body FROM notes WHERE id=?`, n.ID)
	wrapBefore := e.rawString(t, `SELECT wrapped_dek_pw FROM users WHERE id=?`, u.ID)
	recBefore := e.rawString(t, `SELECT wrapped_dek_recovery FROM users WHERE id=?`, u.ID)
	web, _ := e.svc.NewLoginSession(u.ID, u.DEK)
	app, _ := e.svc.NewAppSession(u.ID, u.DEK)

	if _, _, err := e.svc.ChangePassword(u.ID, "correct-horse-battery", "short"); !errors.Is(err, ErrInvalidPassword) {
		t.Fatalf("short new password: %v", err)
	}
	tok, wait, err := e.svc.ChangeAppPassword(u.ID, "correct-horse-battery", "brand-new-password")
	if err != nil || wait != 0 {
		t.Fatal(err)
	}
	// Rows untouched (same ciphertext), only the password wrap changed.
	if got := e.rawString(t, `SELECT body FROM notes WHERE id=?`, n.ID); got != bodyBefore {
		t.Fatal("password change must not re-encrypt rows")
	}
	if e.rawString(t, `SELECT wrapped_dek_pw FROM users WHERE id=?`, u.ID) == wrapBefore {
		t.Fatal("password wrap not replaced")
	}
	if e.rawString(t, `SELECT wrapped_dek_recovery FROM users WHERE id=?`, u.ID) != recBefore {
		t.Fatal("password change must keep the recovery wrap")
	}
	for _, old := range []string{web, app} {
		if _, _, err := e.svc.SessionUser(old); err == nil {
			t.Fatal("old session survived")
		}
		if _, _, err := e.svc.AppSessionUser(old); err == nil {
			t.Fatal("old session survived")
		}
	}
	_, dek, err := e.svc.AppSessionUser(tok)
	if err != nil || !bytes.Equal(dek, u.DEK) {
		t.Fatalf("new session DEK differs: %v", err)
	}
	if got, err := e.s.ForUser(u.ID, "UTC", dek).Note(n.ID); err != nil || got.Body != "the body" {
		t.Fatalf("data unreadable after password change: %+v %v", got, err)
	}
	if _, _, err := e.svc.Login("alice", "correct-horse-battery", "1.1.1.1"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatal("old password still works")
	}
	un, _, err := e.svc.Login("alice", "brand-new-password", "1.1.1.1")
	if err != nil || !bytes.Equal(un.DEK, u.DEK) {
		t.Fatalf("new password login: %v", err)
	}
	// The recovery key from sign-up still unlocks the same DEK.
	rec, _, err := e.svc.RecoverAccount("alice", u.RecoveryKey, "third-password-1", "1.1.1.1")
	if err != nil || rec.Token == "" {
		t.Fatalf("recovery after password change: %v", err)
	}
}

func TestRecoverAccount(t *testing.T) {
	e := newEnv(t)
	u := register(t, e.svc, "alice", "correct-horse-battery")
	other := register(t, e.svc, "bob", "bob-password-123")
	if _, err := e.s.ForUser(u.ID, "UTC", u.DEK).CreateGoal("Keep me", store.KindOnce, 5); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.SetPIN(u.ID, "1234"); err != nil {
		t.Fatal(err)
	}
	oldSess, _ := e.svc.NewLoginSession(u.ID, u.DEK)

	_, wrongKey, _ := vault.NewRecoveryKey()
	typo := []byte(u.RecoveryKey)
	if typo[0] == 'A' {
		typo[0] = 'B'
	} else {
		typo[0] = 'A'
	}
	for _, tc := range []struct {
		name, user, key, pw string
		want                error
	}{
		{"typo", "alice", string(typo), "new-password-1", ErrRecoveryKeyTypo},
		{"garbage", "alice", "not a key", "new-password-1", ErrRecoveryKeyTypo},
		{"short password", "alice", u.RecoveryKey, "short", ErrInvalidPassword},
		{"wrong key", "alice", wrongKey, "new-password-1", ErrInvalidRecovery},
		{"another user's key", "alice", other.RecoveryKey, "new-password-1", ErrInvalidRecovery},
		{"unknown user", "nobody", u.RecoveryKey, "new-password-1", ErrInvalidRecovery},
	} {
		if _, _, err := e.svc.RecoverAccount(tc.user, tc.key, tc.pw, "1.1.1.1"); !errors.Is(err, tc.want) {
			t.Errorf("%s: %v, want %v", tc.name, err, tc.want)
		}
	}

	// Forgiving input: lower case, spaces instead of hyphens.
	messy := " " + strings.ToLower(strings.ReplaceAll(u.RecoveryKey, "-", " ")) + "\n"
	rec, wait, err := e.svc.RecoverAccount("ALICE", messy, "recovered-password", "1.1.1.1")
	if err != nil || wait != 0 {
		t.Fatalf("recover: wait=%v err=%v", wait, err)
	}
	if rec.RecoveryKey == "" || rec.RecoveryKey == u.RecoveryKey || rec.User.ID != u.ID {
		t.Fatalf("recovery result = %+v", rec)
	}
	su, dek, err := e.svc.SessionUser(rec.Token)
	if err != nil || su.ID != u.ID || !bytes.Equal(dek, u.DEK) {
		t.Fatalf("recovered session: %v", err)
	}
	if goals, err := e.s.ForUser(u.ID, "UTC", dek).Goals(); err != nil || goals[0].Title != "Keep me" {
		t.Fatalf("data after recovery = %+v %v", goals, err)
	}
	if _, _, err := e.svc.SessionUser(oldSess); err == nil {
		t.Fatal("recovery must revoke existing sessions")
	}
	if !e.svc.PINEnabled(u.ID) {
		t.Fatal("recovery must not drop the passcode")
	}
	if _, _, err := e.svc.Login("alice", "correct-horse-battery", "2.2.2.2"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatal("old password still works after recovery")
	}
	if _, _, err := e.svc.Login("alice", "recovered-password", "2.2.2.2"); err != nil {
		t.Fatalf("new password: %v", err)
	}
	// The used key is rotated out; the new one works (once more).
	if _, _, err := e.svc.RecoverAccount("alice", u.RecoveryKey, "another-password", "3.3.3.3"); !errors.Is(err, ErrInvalidRecovery) {
		t.Fatalf("used recovery key still works: %v", err)
	}
	rec2, _, err := e.svc.RecoverAppAccount("alice", rec.RecoveryKey, "another-password", "3.3.3.3")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.svc.AppSessionUser(rec2.Token); err != nil {
		t.Fatalf("app recovery session: %v", err)
	}
	e.assertDiskHasNo(t, rec.RecoveryKey, rec2.RecoveryKey, "recovered-password", "another-password")
}

func TestRecoverAccountRateLimited(t *testing.T) {
	e := newEnv(t)
	u := register(t, e.svc, "alice", "correct-horse-battery")
	_, wrongKey, _ := vault.NewRecoveryKey()
	for i := 1; i <= 4; i++ {
		if _, wait, err := e.svc.RecoverAccount("alice", wrongKey, "new-password-1", "6.6.6.6"); wait != 0 || !errors.Is(err, ErrInvalidRecovery) {
			t.Fatalf("miss %d: wait=%v err=%v", i, wait, err)
		}
	}
	if _, wait, _ := e.svc.RecoverAccount("alice", wrongKey, "new-password-1", "6.6.6.6"); wait != time.Minute {
		t.Fatalf("5th miss: wait=%v", wait)
	}
	if r, wait, _ := e.svc.RecoverAccount("alice", u.RecoveryKey, "new-password-1", "6.6.6.6"); r != nil || wait <= 0 {
		t.Fatal("correct key must be refused while locked out")
	}
	// Separate from the login limiter.
	if _, wait, err := e.svc.Login("alice", "correct-horse-battery", "6.6.6.6"); wait != 0 || err != nil {
		t.Fatalf("login blocked by recovery lockout: %v %v", wait, err)
	}
	// Distributed guessing hits the per-username limit.
	for i := range 15 {
		_, _, _ = e.svc.RecoverAccount("alice", wrongKey, "new-password-1", "10.0.0."+string(rune('a'+i)))
	}
	if _, wait, _ := e.svc.RecoverAccount("alice", wrongKey, "new-password-1", "10.9.9.9"); wait <= 0 {
		t.Fatal("per-username recovery throttle missing")
	}
	*e.now = e.now.Add(2 * time.Hour)
	if _, _, err := e.svc.RecoverAccount("alice", u.RecoveryKey, "new-password-1", "6.6.6.6"); err != nil {
		t.Fatalf("after cooldown: %v", err)
	}
}

func TestRegenerateRecoveryKey(t *testing.T) {
	e := newEnv(t)
	u := register(t, e.svc, "alice", "correct-horse-battery")
	sess, _ := e.svc.NewLoginSession(u.ID, u.DEK)
	if _, _, err := e.svc.RegenerateRecoveryKey(u.ID, "wrong-password"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("wrong password: %v", err)
	}
	issued, wait, err := e.svc.RegenerateRecoveryKey(u.ID, "correct-horse-battery")
	key := issued.Key
	if err != nil || wait != 0 || key == u.RecoveryKey || issued.ID == "" || issued.ID == u.RecoveryKeyID {
		t.Fatalf("regenerate: %+v %v", issued, err)
	}
	if _, _, err := e.svc.SessionUser(sess); err != nil {
		t.Fatal("regenerating the recovery key must not sign anyone out")
	}
	if _, _, err := e.svc.RecoverAccount("alice", u.RecoveryKey, "new-password-1", "1.1.1.1"); !errors.Is(err, ErrInvalidRecovery) {
		t.Fatalf("old recovery key still valid: %v", err)
	}
	if _, _, err := e.svc.RecoverAccount("alice", key, "new-password-1", "1.1.1.1"); err != nil {
		t.Fatalf("new recovery key: %v", err)
	}
	// Shares the per-user password limiter.
	for range 4 {
		_, _, _ = e.svc.RegenerateRecoveryKey(u.ID, "wrong-password")
	}
	if _, wait, _ := e.svc.RegenerateRecoveryKey(u.ID, "wrong-password"); wait != time.Minute {
		t.Fatalf("5th wrong password: wait=%v", wait)
	}
}

func TestRehashOnLoginWithStrongerParams(t *testing.T) {
	e := newEnv(t)
	u := register(t, e.svc, "alice", "correct-horse-battery")
	stronger := vault.Params{Memory: 128, Time: 2, Threads: 1}
	if err := e.svc.SetKDFParams(stronger); err != nil {
		t.Fatal(err)
	}
	un, _, err := e.svc.Login("alice", "correct-horse-battery", "1.1.1.1")
	if err != nil || !bytes.Equal(un.DEK, u.DEK) {
		t.Fatal(err)
	}
	if h := e.rawString(t, `SELECT password_hash FROM users WHERE id=?`, u.ID); !strings.Contains(h, "$m=128,t=2,p=1$") {
		t.Fatalf("hash not upgraded: %q", h)
	}
	if _, _, err := e.svc.Login("alice", "correct-horse-battery", "1.1.1.1"); err != nil {
		t.Fatalf("login after rehash: %v", err)
	}
	if err := e.svc.SetKDFParams(vault.Params{}); err == nil {
		t.Fatal("invalid params accepted")
	}
}

// legacyDBFile writes a database as the pre-encryption release left it.
func legacyDBFile(t *testing.T, password string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "legacy.db")
	raw, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	hash, _ := bcrypt.GenerateFromPassword([]byte(password), bcrypt.MinCost)
	_, err = raw.Exec(`
	CREATE TABLE users (id INTEGER PRIMARY KEY AUTOINCREMENT, username TEXT NOT NULL UNIQUE COLLATE NOCASE, email TEXT NOT NULL DEFAULT '', password_hash TEXT NOT NULL, timezone TEXT NOT NULL DEFAULT 'UTC', created_at INTEGER NOT NULL);
	CREATE TABLE sessions (token_hash TEXT PRIMARY KEY, user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE, kind TEXT NOT NULL DEFAULT 'web', expires_at INTEGER NOT NULL, created_at INTEGER NOT NULL);
	CREATE TABLE goals (id INTEGER PRIMARY KEY AUTOINCREMENT, user_id INTEGER NOT NULL, title TEXT NOT NULL, kind TEXT NOT NULL, points INTEGER NOT NULL DEFAULT 10, created_at INTEGER NOT NULL);
	CREATE TABLE completions (id INTEGER PRIMARY KEY AUTOINCREMENT, goal_id INTEGER NOT NULL, points INTEGER NOT NULL, completed_at INTEGER NOT NULL);
	CREATE TABLE notes (id INTEGER PRIMARY KEY AUTOINCREMENT, user_id INTEGER NOT NULL, title TEXT NOT NULL DEFAULT '', body TEXT NOT NULL DEFAULT '', color TEXT NOT NULL DEFAULT 'default', pinned INTEGER NOT NULL DEFAULT 0, created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL);
	CREATE TABLE folders (id INTEGER PRIMARY KEY AUTOINCREMENT, user_id INTEGER NOT NULL, name TEXT NOT NULL, parent_id INTEGER, created_at INTEGER NOT NULL);
	CREATE TABLE docs (id INTEGER PRIMARY KEY AUTOINCREMENT, user_id INTEGER NOT NULL, folder_id INTEGER, title TEXT NOT NULL DEFAULT '', content TEXT NOT NULL DEFAULT '', version INTEGER NOT NULL DEFAULT 0, created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL);
	CREATE TABLE settings (user_id INTEGER NOT NULL, key TEXT NOT NULL, value TEXT NOT NULL, PRIMARY KEY (user_id, key));
	INSERT INTO users(username, email, password_hash, timezone, created_at) VALUES ('legacy', 'legacy@example.com', ?, 'America/Sao_Paulo', 1);
	INSERT INTO sessions(token_hash, user_id, kind, expires_at, created_at) VALUES ('oldsessionhash', 1, 'web', 9999999999, 1);
	INSERT INTO goals(user_id, title, kind, points, created_at) VALUES (1, 'Plaintext goal', 'daily', 10, 1);
	INSERT INTO completions(goal_id, points, completed_at) VALUES (1, 10, 1);
	INSERT INTO notes(user_id, title, body, color, created_at, updated_at) VALUES (1, 'Plaintext note', 'plaintext body', 'yellow', 1, 1);
	INSERT INTO folders(user_id, name, created_at) VALUES (1, 'Plaintext folder', 1);
	INSERT INTO docs(user_id, folder_id, title, content, created_at, updated_at) VALUES (1, 1, 'Plaintext doc', '<p>plaintext content</p>', 1, 1);
	INSERT INTO settings(user_id, key, value) VALUES (1, 'pin_hash', 'kept');
	`, string(hash))
	if err != nil {
		t.Fatal(err)
	}
	return path
}

var legacySecrets = []string{"legacy@example.com", "Plaintext goal", "Plaintext note", "plaintext body",
	"Plaintext folder", "Plaintext doc", "plaintext content"}

func TestLegacyAccountUpgradesOnLogin(t *testing.T) {
	e := newEnvAt(t, legacyDBFile(t, "legacy-password"))

	// Pre-upgrade sessions are gone and cannot be resolved.
	var n int
	_ = e.raw.QueryRow(`SELECT COUNT(*) FROM sessions`).Scan(&n)
	if n != 0 {
		t.Fatalf("legacy sessions left: %d", n)
	}
	// A wrong password neither logs in nor upgrades anything.
	if _, _, err := e.svc.Login("legacy", "wrong-password", "1.1.1.1"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("wrong password: %v", err)
	}
	if h := e.rawString(t, `SELECT password_hash FROM users`); !vault.IsLegacyHash(h) {
		t.Fatal("failed login upgraded the account")
	}
	// No recovery for a legacy account (it has no recovery wrap yet).
	_, someKey, _ := vault.NewRecoveryKey()
	if _, _, err := e.svc.RecoverAccount("legacy", someKey, "new-password-1", "1.1.1.1"); !errors.Is(err, ErrInvalidRecovery) {
		t.Fatalf("legacy recovery: %v", err)
	}

	un, wait, err := e.svc.Login("legacy", "legacy-password", "1.1.1.1")
	if err != nil || wait != 0 {
		t.Fatalf("legacy login: %v", err)
	}
	defer un.Close()
	if un.RecoveryKey == "" || !un.User.Encrypted() || un.User.Email != "legacy@example.com" {
		t.Fatalf("upgrade result = %+v key=%q", un.User, un.RecoveryKey)
	}
	if h := e.rawString(t, `SELECT password_hash FROM users`); !strings.HasPrefix(h, "argon2id$") {
		t.Fatalf("hash not upgraded: %q", h)
	}
	e.assertDiskHasNo(t, legacySecrets...)
	e.assertDiskHasNo(t, "legacy-password", un.RecoveryKey)
	if v := e.rawString(t, `SELECT value FROM settings WHERE key='pin_hash'`); v != "kept" {
		t.Fatal("settings must survive the upgrade")
	}

	us := e.s.ForUser(un.User.ID, un.User.Timezone, un.DEK)
	goals, err := us.Goals()
	if err != nil || len(goals) != 1 || goals[0].Title != "Plaintext goal" {
		t.Fatalf("goals = %+v %v", goals, err)
	}
	if p, _ := us.Points(); p.Total != 10 {
		t.Fatalf("points = %+v", p)
	}
	notes, _ := us.Notes()
	docs, _ := us.Docs()
	folders, _ := us.Folders()
	if notes[0].Body != "plaintext body" || docs[0].Content != "<p>plaintext content</p>" || folders[0].Name != "Plaintext folder" {
		t.Fatalf("decrypted data mismatch: %+v %+v %+v", notes[0], docs[0], folders[0])
	}

	// Later logins are normal: same DEK, no new recovery key.
	un2, _, err := e.svc.Login("legacy", "legacy-password", "1.1.1.1")
	if err != nil || un2.RecoveryKey != "" || !bytes.Equal(un2.DEK, un.DEK) {
		t.Fatalf("second login: %+v %v", un2, err)
	}
	// The recovery key handed out during the upgrade works.
	if _, _, err := e.svc.RecoverAccount("legacy", un.RecoveryKey, "fresh-password-1", "1.1.1.1"); err != nil {
		t.Fatalf("recovery with upgrade key: %v", err)
	}
}

// Two devices signing in at once must not both create a DEK: exactly one
// upgrade wins and the other login unlocks the winner's key.
func TestConcurrentLegacyLoginsUpgradeOnce(t *testing.T) {
	e := newEnvAt(t, legacyDBFile(t, "legacy-password"))
	var mu sync.Mutex
	var results []*Unlock
	parallel(6, func(i int) {
		un, _, err := e.svc.Login("legacy", "legacy-password", "1.1.1."+string(rune('0'+i)))
		if err != nil {
			t.Errorf("login %d: %v", i, err)
			return
		}
		mu.Lock()
		results = append(results, un)
		mu.Unlock()
	})
	keys := 0
	for _, r := range results {
		if r.RecoveryKey != "" {
			keys++
		}
		if !bytes.Equal(r.DEK, results[0].DEK) {
			t.Fatal("logins returned different DEKs")
		}
	}
	if len(results) != 6 || keys != 1 {
		t.Fatalf("%d logins, %d recovery keys (want 6, 1)", len(results), keys)
	}
	if g, err := e.s.ForUser(1, "UTC", results[0].DEK).Goals(); err != nil || g[0].Title != "Plaintext goal" {
		t.Fatalf("goals after concurrent upgrade: %+v %v", g, err)
	}
}

// After an upgrade the old plaintext must not linger in the database file's
// free space or in the write-ahead log: the leaked-file threat model is about
// bytes on disk, not just about what SELECT returns. That includes records
// deleted or shortened before the upgrade, while secure_delete was off.
func TestLegacyUpgradeLeavesNoPlaintextBytesOnDisk(t *testing.T) {
	path := legacyDBFile(t, "legacy-password")
	const deletedMarker = "PRE-UPGRADE-DELETED-DOC-MARKER"
	const shortenedMarker = "PRE-UPGRADE-SHORTENED-NOTE-MARKER"
	func() {
		old, err := sql.Open("sqlite", "file:"+path+"?_pragma=secure_delete(0)")
		if err != nil {
			t.Fatal(err)
		}
		defer old.Close()
		big := strings.Repeat(deletedMarker+" ", 16*1024/(len(deletedMarker)+1)) // ~16 KB, spills into overflow pages
		if _, err := old.Exec(`INSERT INTO docs(user_id, title, content, created_at, updated_at) VALUES (1, 'Deleted doc', ?, 1, 1)`, big); err != nil {
			t.Fatal(err)
		}
		if _, err := old.Exec(`DELETE FROM docs WHERE title='Deleted doc'`); err != nil {
			t.Fatal(err)
		}
		long := strings.Repeat(shortenedMarker+" ", 200)
		if _, err := old.Exec(`INSERT INTO notes(user_id, title, body, created_at, updated_at) VALUES (1, 'Edited note', ?, 1, 1)`, long); err != nil {
			t.Fatal(err)
		}
		if _, err := old.Exec(`UPDATE notes SET body='short now' WHERE title='Edited note'`); err != nil {
			t.Fatal(err)
		}
	}()
	diskHas := func(marker string) []string {
		var where []string
		for _, f := range []string{path, path + "-wal", path + "-shm"} {
			b, err := os.ReadFile(f)
			if os.IsNotExist(err) {
				continue
			}
			if err != nil {
				t.Fatal(err)
			}
			if bytes.Contains(b, []byte(marker)) {
				where = append(where, filepath.Base(f))
			}
		}
		return where
	}
	for _, m := range []string{deletedMarker, shortenedMarker} {
		if len(diskHas(m)) == 0 {
			t.Fatalf("test setup: %q should be in free space before the upgrade", m)
		}
	}

	e := newEnvAt(t, path)
	un, _, err := e.svc.Login("legacy", "legacy-password", "1.1.1.1")
	if err != nil {
		t.Fatal(err)
	}
	defer un.Close()
	for _, sec := range append([]string{deletedMarker, shortenedMarker, "Edited note", "short now"}, legacySecrets...) {
		if where := diskHas(sec); len(where) > 0 {
			t.Errorf("%q still on disk in %v", sec, where)
		}
	}
	// The live rows survived, encrypted.
	notes, err := e.s.ForUser(un.User.ID, un.User.Timezone, un.DEK).Notes()
	if err != nil || len(notes) != 2 {
		t.Fatalf("notes after upgrade = %+v %v", notes, err)
	}
}

// Every newly issued recovery key stays flagged until it is acknowledged,
// so a key that was never seen (closed tab, lost response, an app that
// ignores recovery_key) keeps warning the user.
func TestRecoveryKeyPendingUntilAcknowledged(t *testing.T) {
	e := newEnv(t)
	pending := func(id int64) string {
		t.Helper()
		v, err := e.s.RecoveryKeyPending(id)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	u := register(t, e.svc, "alice", "correct-horse-battery")
	if u.RecoveryKeyID == "" || pending(u.ID) != u.RecoveryKeyID {
		t.Fatalf("after sign-up: pending=%q id=%q", pending(u.ID), u.RecoveryKeyID)
	}
	if err := e.s.AckRecoveryKey(u.ID, u.RecoveryKeyID); err != nil || pending(u.ID) != "" {
		t.Fatalf("ack: %v pending=%q", err, pending(u.ID))
	}
	// A normal login issues nothing.
	un, _, err := e.svc.Login("alice", "correct-horse-battery", "1.1.1.1")
	if err != nil || un.RecoveryKeyID != "" || pending(u.ID) != "" {
		t.Fatalf("login: %+v %v pending=%q", un, err, pending(u.ID))
	}
	un.Close()

	issued, _, err := e.svc.RegenerateRecoveryKey(u.ID, "correct-horse-battery")
	if err != nil || pending(u.ID) != issued.ID {
		t.Fatalf("regenerate: %v pending=%q id=%q", err, pending(u.ID), issued.ID)
	}
	rec, _, err := e.svc.RecoverAccount("alice", issued.Key, "new-password-1", "1.1.1.1")
	if err != nil || rec.RecoveryKeyID == "" || rec.RecoveryKeyID == issued.ID || pending(u.ID) != rec.RecoveryKeyID {
		t.Fatalf("recover: %v pending=%q", err, pending(u.ID))
	}
	// Acknowledging the superseded key leaves the new one pending.
	_ = e.s.AckRecoveryKey(u.ID, issued.ID)
	if pending(u.ID) != rec.RecoveryKeyID {
		t.Fatal("stale acknowledgement cleared the current key")
	}
}

func TestLegacyUpgradeMarksRecoveryKeyPendingOnce(t *testing.T) {
	e := newEnvAt(t, legacyDBFile(t, "legacy-password"))
	var mu sync.Mutex
	var ids []string
	parallel(4, func(i int) {
		un, _, err := e.svc.Login("legacy", "legacy-password", "2.2.2."+string(rune('0'+i)))
		if err != nil {
			t.Errorf("login %d: %v", i, err)
			return
		}
		defer un.Close()
		if un.RecoveryKey != "" {
			mu.Lock()
			ids = append(ids, un.RecoveryKeyID)
			mu.Unlock()
		}
	})
	got, _ := e.s.RecoveryKeyPending(1)
	if len(ids) != 1 || got != ids[0] {
		t.Fatalf("pending=%q, issued ids=%v (want exactly the winner's)", got, ids)
	}
}
