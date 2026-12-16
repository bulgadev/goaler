package store

import (
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"goaler/internal/vault"
)

// encryptedColumns lists every (table, column) that must never hold
// plaintext once an account is encrypted.
var encryptedColumns = [][2]string{
	{"users", "email"},
	{"goals", "title"},
	{"notes", "title"}, {"notes", "body"},
	{"folders", "name"},
	{"docs", "title"}, {"docs", "content"},
	{"events", "title"}, {"events", "day"}, {"events", "time_of_day"},
	{"tags", "name"},
}

// assertNoPlaintext reads the raw SQLite file contents through SQL (bypassing
// the store) and checks every encrypted column holds a v1 envelope and that
// none of the given secrets appear anywhere in those columns.
func assertNoPlaintext(t *testing.T, s *Store, secrets ...string) {
	t.Helper()
	legacy := map[int64]bool{}
	rows, err := s.db.Query(`SELECT id FROM users WHERE wrapped_dek_pw=''`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id int64
		_ = rows.Scan(&id)
		legacy[id] = true
	}
	rows.Close()
	for _, tc := range encryptedColumns {
		q := `SELECT id, ` + tc[1] + `, user_id FROM ` + tc[0]
		if tc[0] == "users" {
			q = `SELECT id, email, id FROM users`
		}
		rows, err := s.db.Query(q)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var id, owner int64
			var v string
			if err := rows.Scan(&id, &v, &owner); err != nil {
				t.Fatal(err)
			}
			if legacy[owner] {
				continue // not yet upgraded: plaintext by design
			}
			if !vault.IsEncrypted(v) {
				t.Errorf("%s.%s row %d stored as plaintext: %q", tc[0], tc[1], id, v)
			}
			for _, sec := range secrets {
				if strings.Contains(v, sec) {
					t.Errorf("%s.%s row %d contains %q", tc[0], tc[1], id, sec)
				}
			}
		}
		rows.Close()
	}
}

func rawValue(t *testing.T, s *Store, table, col string, id int64) string {
	t.Helper()
	var v string
	if err := s.db.QueryRow(`SELECT `+col+` FROM `+table+` WHERE id=?`, id).Scan(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

func setRaw(t *testing.T, s *Store, table, col string, id int64, v string) {
	t.Helper()
	if _, err := s.db.Exec(`UPDATE `+table+` SET `+col+`=? WHERE id=?`, v, id); err != nil {
		t.Fatal(err)
	}
}

func TestEncryptedCRUDRoundTrip(t *testing.T) {
	s, _, _ := newTestStore(t)
	u, us := newEncryptedUser(t, s, "carol", "carol@example.com", "UTC")
	if u.Email != "carol@example.com" {
		t.Fatalf("CreateUser email = %q", u.Email)
	}

	// users.email: plain lookups never see it; the DEK decrypts it.
	plain, _ := s.UserByUsername("carol")
	if plain.Email != "" || !plain.Encrypted() {
		t.Fatalf("lookup without key exposed email: %+v", plain)
	}
	if err := DecryptUser(plain, us.dek); err != nil || plain.Email != "carol@example.com" {
		t.Fatalf("DecryptUser = %q %v", plain.Email, err)
	}
	if p, err := us.UpdateProfile("  new@example.com ", "Europe/Berlin"); err != nil || p.Email != "new@example.com" || p.Timezone != "Europe/Berlin" {
		t.Fatalf("UpdateProfile = %+v %v", p, err)
	}
	// An empty email is still encrypted (no plaintext path, and blanking it
	// in the database is detectable).
	if p, err := us.UpdateProfile("", "UTC"); err != nil || p.Email != "" {
		t.Fatalf("clear email = %+v %v", p, err)
	}
	if raw := rawValue(t, s, "users", "email", u.ID); !vault.IsEncrypted(raw) {
		t.Fatalf("empty email stored as %q", raw)
	}
	if _, err := us.UpdateProfile("carol@example.com", "UTC"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetUserTimezone(u.ID, "Asia/Tokyo"); err != nil {
		t.Fatal(err)
	}
	if p, _ := us.Profile(); p.Timezone != "Asia/Tokyo" || p.Email != "carol@example.com" {
		t.Fatalf("SetUserTimezone changed email or failed: %+v", p)
	}

	// Goals.
	g, err := us.CreateGoal("Run a marathon", KindOnce, 50)
	if err != nil || g.Title != "Run a marathon" {
		t.Fatalf("CreateGoal = %+v %v", g, err)
	}
	if g, err = us.UpdateGoal(g.ID, "Run two marathons", KindWeekly, 60); err != nil || g.Title != "Run two marathons" {
		t.Fatalf("UpdateGoal = %+v %v", g, err)
	}
	if g, err = us.Toggle(g.ID); err != nil || !g.Done || g.Title != "Run two marathons" {
		t.Fatalf("Toggle = %+v %v", g, err)
	}

	// Notes.
	n, err := us.CreateNote("Diary", "I feel great", "blue")
	if err != nil || n.Title != "Diary" || n.Body != "I feel great" {
		t.Fatalf("CreateNote = %+v %v", n, err)
	}
	if n, err = us.UpdateNote(n.ID, "Diary 2", "Even better", "red"); err != nil || n.Body != "Even better" || n.Color != "red" {
		t.Fatalf("UpdateNote = %+v %v", n, err)
	}
	if n, err = us.TogglePin(n.ID); err != nil || !n.Pinned || n.Title != "Diary 2" {
		t.Fatalf("TogglePin = %+v %v", n, err)
	}
	untitled, err := us.CreateNote("", "body only", "default")
	if err != nil || untitled.Title != "" {
		t.Fatalf("empty title note = %+v %v", untitled, err)
	}

	// Folders: names are encrypted, so sorting happens after decryption.
	var ids []int64
	for _, name := range []string{"zeta", "Alpha", "beta", "alpha", "Gamma"} {
		f, err := us.CreateFolder(name, nil)
		if err != nil || f.Name != name {
			t.Fatalf("CreateFolder(%q) = %+v %v", name, f, err)
		}
		ids = append(ids, f.ID)
	}
	fs, err := us.Folders()
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, f := range fs {
		got = append(got, f.Name)
	}
	// Case-insensitive, ties broken by id ("Alpha" was created before "alpha").
	if strings.Join(got, ",") != "Alpha,alpha,beta,Gamma,zeta" {
		t.Fatalf("folder order = %v", got)
	}
	if f, err := us.RenameFolder(ids[0], "Aardvark"); err != nil || f.Name != "Aardvark" {
		t.Fatalf("RenameFolder = %+v %v", f, err)
	}
	if fs, _ := us.Folders(); fs[0].Name != "Aardvark" {
		t.Fatalf("renamed folder should sort first, got %q", fs[0].Name)
	}
	if f, err := us.MoveFolder(ids[1], &ids[2]); err != nil || f.ParentID == nil || f.Name != "Alpha" {
		t.Fatalf("MoveFolder = %+v %v", f, err)
	}

	// Docs: sanitized before encryption, versioned, optimistic concurrency.
	d, err := us.CreateDocInFolder("Plan", `<p onclick="x()">Secret plan</p><script>bad()</script>`, &ids[2])
	if err != nil || d.Title != "Plan" || strings.Contains(d.Content, "script") || strings.Contains(d.Content, "onclick") || !strings.Contains(d.Content, "Secret plan") {
		t.Fatalf("CreateDoc = %+v %v", d, err)
	}
	if d, err = us.UpdateDocIfVersion(d.ID, "Plan v2", "<p>Revised <img src=x onerror=alert(1)></p>", 0); err != nil || d.Version != 1 || strings.Contains(d.Content, "onerror") {
		t.Fatalf("UpdateDocIfVersion = %+v %v", d, err)
	}
	if cur, err := us.UpdateDocIfVersion(d.ID, "stale", "<p>stale</p>", 0); !errors.Is(err, ErrConflict) || cur.Title != "Plan v2" {
		t.Fatalf("stale save = %+v %v", cur, err)
	}
	if same, err := us.UpdateDoc(d.ID, "Plan v2", d.Content); err != nil || same.Version != 1 {
		t.Fatalf("unchanged save bumped version: %+v %v", same, err)
	}
	if d, err = us.MoveDoc(d.ID, nil); err != nil || d.FolderID != nil || d.Title != "Plan v2" {
		t.Fatalf("MoveDoc = %+v %v", d, err)
	}
	if docs, err := us.Docs(); err != nil || len(docs) != 1 || docs[0].Content != d.Content {
		t.Fatalf("Docs = %+v %v", docs, err)
	}
	if md := HTMLToMarkdown(d.Title, d.Content); !strings.Contains(md, "# Plan v2") {
		t.Fatalf("markdown export from decrypted doc = %q", md)
	}
	if err := us.DeleteFolder(ids[2]); err != nil {
		t.Fatal(err)
	}

	assertNoPlaintext(t, s, "carol@example.com", "marathon", "Diary", "feel great", "Even better", "body only",
		"zeta", "Alpha", "Gamma", "Aardvark", "Plan", "Secret plan", "Revised")
}

func TestLockedUserStore(t *testing.T) {
	s, alice, _ := newTestStore(t)
	g, _ := alice.CreateGoal("goal", KindDaily, 5)
	n, _ := alice.CreateNote("note", "", "default")
	f, _ := alice.CreateFolder("folder", nil)
	d, _ := alice.CreateDoc("doc", "<p>x</p>")
	_ = alice.SetSetting("pin_hash", "h")

	zeroed := make([]byte, vault.KeySize)
	for name, locked := range map[string]*UserStore{
		"nil":    s.ForUser(alice.userID, "UTC", nil),
		"short":  s.ForUser(alice.userID, "UTC", []byte("short")),
		"zeroed": s.ForUser(alice.userID, "UTC", zeroed),
	} {
		calls := map[string]func() error{
			"Goals":      func() error { _, err := locked.Goals(); return err },
			"Goal":       func() error { _, err := locked.Goal(g.ID); return err },
			"CreateGoal": func() error { _, err := locked.CreateGoal("x", KindOnce, 1); return err },
			"UpdateGoal": func() error { _, err := locked.UpdateGoal(g.ID, "x", KindOnce, 1); return err },
			"Toggle":     func() error { _, err := locked.Toggle(g.ID); return err },
			"Complete":   func() error { _, err := locked.Complete(g.ID); return err },
			"Notes":      func() error { _, err := locked.Notes(); return err },
			"Note":       func() error { _, err := locked.Note(n.ID); return err },
			"CreateNote": func() error { _, err := locked.CreateNote("x", "", ""); return err },
			"UpdateNote": func() error { _, err := locked.UpdateNote(n.ID, "x", "", ""); return err },
			"TogglePin":  func() error { _, err := locked.TogglePin(n.ID); return err },
			"Folders":    func() error { _, err := locked.Folders(); return err },
			"CreateFldr": func() error { _, err := locked.CreateFolder("x", nil); return err },
			"RenameFldr": func() error { _, err := locked.RenameFolder(f.ID, "x"); return err },
			"Docs":       func() error { _, err := locked.Docs(); return err },
			"Doc":        func() error { _, err := locked.Doc(d.ID); return err },
			"CreateDoc":  func() error { _, err := locked.CreateDoc("x", ""); return err },
			"UpdateDoc":  func() error { _, err := locked.UpdateDoc(d.ID, "x", ""); return err },
			"MoveDoc":    func() error { _, err := locked.MoveDoc(d.ID, nil); return err },
			"Profile":    func() error { _, err := locked.Profile(); return err },
			"UpdateProf": func() error { _, err := locked.UpdateProfile("a@b.co", "UTC"); return err },
		}
		for op, call := range calls {
			if err := call(); !errors.Is(err, ErrLocked) {
				t.Errorf("%s key: %s = %v, want ErrLocked", name, op, err)
			}
		}
		// Metadata stays reachable without the key.
		if _, err := locked.Points(); err != nil {
			t.Errorf("%s key: Points = %v", name, err)
		}
		if v, err := locked.Setting("pin_hash"); err != nil || v != "h" {
			t.Errorf("%s key: Setting = %q %v", name, v, err)
		}
	}
	// Nothing was written by the locked views.
	if goals, _ := alice.Goals(); len(goals) != 1 || goals[0].Done {
		t.Fatalf("locked view changed data: %+v", goals)
	}
}

// A ciphertext moved to another row, column or user fails to decrypt, so an
// attacker with write access to the database cannot shuffle data around.
func TestCiphertextSwapsAreRejected(t *testing.T) {
	s, alice, _ := newTestStore(t)
	_, bob := newEncryptedUser(t, s, "bob", "", "UTC")

	n1, _ := alice.CreateNote("first", "one", "default")
	n2, _ := alice.CreateNote("second", "two", "default")
	bn, _ := bob.CreateNote("bob", "bob's", "default")
	g, _ := alice.CreateGoal("goal", KindOnce, 1)

	// Swap two of Alice's rows.
	b1, b2 := rawValue(t, s, "notes", "body", n1.ID), rawValue(t, s, "notes", "body", n2.ID)
	setRaw(t, s, "notes", "body", n1.ID, b2)
	if _, err := alice.Note(n1.ID); !errors.Is(err, vault.ErrDecrypt) {
		t.Fatalf("row swap: %v", err)
	}
	setRaw(t, s, "notes", "body", n1.ID, b1)

	// Title into body of the same row.
	setRaw(t, s, "notes", "body", n1.ID, rawValue(t, s, "notes", "title", n1.ID))
	if _, err := alice.Note(n1.ID); !errors.Is(err, vault.ErrDecrypt) {
		t.Fatalf("column swap: %v", err)
	}
	setRaw(t, s, "notes", "body", n1.ID, b1)

	// Note title into a goal title (same row id space, different table).
	gt := rawValue(t, s, "goals", "title", g.ID)
	setRaw(t, s, "goals", "title", g.ID, rawValue(t, s, "notes", "title", g.ID))
	if _, err := alice.Goal(g.ID); !errors.Is(err, vault.ErrDecrypt) {
		t.Fatalf("table swap: %v", err)
	}
	setRaw(t, s, "goals", "title", g.ID, gt)

	// Bob's ciphertext copied into Alice's row: wrong key and wrong user.
	setRaw(t, s, "notes", "body", n1.ID, rawValue(t, s, "notes", "body", bn.ID))
	if _, err := alice.Note(n1.ID); !errors.Is(err, vault.ErrDecrypt) {
		t.Fatalf("cross-user swap: %v", err)
	}
	// Reassigning Bob's row to Alice changes user_id but not the key/AAD.
	setRaw(t, s, "notes", "body", n1.ID, b1)
	if _, err := s.db.Exec(`UPDATE notes SET user_id=? WHERE id=?`, alice.userID, bn.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := alice.Note(bn.ID); !errors.Is(err, vault.ErrDecrypt) {
		t.Fatalf("re-owned row: %v", err)
	}
	if _, err := s.db.Exec(`UPDATE notes SET user_id=? WHERE id=?`, bob.userID, bn.ID); err != nil {
		t.Fatal(err)
	}

	// Plaintext injected into an encrypted column is rejected, not trusted.
	setRaw(t, s, "notes", "title", n2.ID, "injected")
	if _, err := alice.Note(n2.ID); !errors.Is(err, vault.ErrMalformed) {
		t.Fatalf("plaintext injection: %v", err)
	}
	if _, err := alice.Notes(); err == nil {
		t.Fatal("listing must fail closed on a tampered row")
	}
	// Blanking a field is tampering too.
	setRaw(t, s, "notes", "title", n2.ID, "")
	if _, err := alice.Note(n2.ID); !errors.Is(err, vault.ErrMalformed) {
		t.Fatalf("blanked field: %v", err)
	}
	if n, err := alice.Note(n1.ID); err != nil || n.Body != "one" {
		t.Fatalf("untouched row: %+v %v", n, err)
	}
}

func TestCreateUserRequiresKeyAndCredentials(t *testing.T) {
	s, _, _ := newTestStore(t)
	dek, _ := vault.NewKey()
	wrap := func(int64) (string, string, error) { return "w", "r", nil }
	nu := NewUser{Username: "dave", PasswordHash: "h", WrapDEK: wrap}
	if _, err := s.CreateUser(nu, nil); !errors.Is(err, ErrLocked) {
		t.Fatalf("no DEK: %v", err)
	}
	bad := nu
	bad.WrapDEK = func(int64) (string, string, error) { return "", "r", nil }
	if _, err := s.CreateUser(bad, dek); err == nil {
		t.Fatal("missing wrap accepted")
	}
	if _, err := s.UserByUsername("dave"); !errors.Is(err, ErrNotFound) {
		t.Fatal("failed CreateUser left a row behind")
	}
	if _, err := s.CreateUser(nu, dek); err != nil {
		t.Fatal(err)
	}
	nu.Username = "DAVE"
	if _, err := s.CreateUser(nu, dek); !errors.Is(err, ErrUsernameTaken) {
		t.Fatalf("duplicate: %v", err)
	}
	if err := s.CreateSession(1, NewSession{ID: "x", Kind: SessionWeb}); err == nil {
		t.Fatal("session without wrapped DEK accepted")
	}
}

func TestCredentialChangePreconditions(t *testing.T) {
	s, alice, c := newTestStore(t)
	sess := func(id string) NewSession {
		return NewSession{ID: id, WrappedDEK: "w-" + id, Kind: SessionWeb, ExpiresAt: c.t.Add(1e12)}
	}
	uid := alice.userID
	_ = s.CreateSession(uid, sess("old1"))
	_ = s.CreateSession(uid, sess("old2"))

	err := s.ChangeCredentials(CredentialChange{UserID: uid, IfPasswordHash: "not-current",
		PasswordHash: "h2", WrappedDEKPw: "pw2", Session: sess("new")})
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("stale precondition = %v", err)
	}
	if _, _, err := s.SessionUser("old1", SessionWeb); err != nil {
		t.Fatal("failed change must not revoke sessions")
	}
	err = s.ChangeCredentials(CredentialChange{UserID: uid, IfPasswordHash: "hash",
		PasswordHash: "h2", WrappedDEKPw: "pw2", Session: sess("new")})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"old1", "old2"} {
		if _, _, err := s.SessionUser(id, SessionWeb); !errors.Is(err, ErrNotFound) {
			t.Fatalf("session %s survived: %v", id, err)
		}
	}
	u, wrapped, err := s.SessionUser("new", SessionWeb)
	if err != nil || wrapped != "w-new" || u.PasswordHash != "h2" || u.WrappedDEKPw != "pw2" {
		t.Fatalf("new session = %+v %q %v", u, wrapped, err)
	}
	rec := u.WrappedDEKRecovery
	if err := s.SetRecoveryWrap(uid, "stale", "r2"); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale recovery wrap: %v", err)
	}
	if err := s.SetRecoveryWrap(uid, rec, "r2"); err != nil {
		t.Fatal(err)
	}
	if err := s.RewrapPassword(uid, "stale", "h3", "pw3"); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale rewrap: %v", err)
	}
	if err := s.RewrapPassword(uid, "h2", "h3", "pw3"); err != nil {
		t.Fatal(err)
	}
	if err := s.ChangeCredentials(CredentialChange{UserID: 999, PasswordHash: "h", WrappedDEKPw: "w", Session: sess("x")}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown user: %v", err)
	}
}

// legacyDB writes a database the way the pre-encryption release left it:
// bcrypt hash, no wrapped keys, plaintext rows, a cookie session.
func legacyDB(t *testing.T) string {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "legacy.db")
	s, err := Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	raw, err := sql.Open("sqlite", "file:"+dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	_, err = raw.Exec(`
	INSERT INTO users(id, username, email, password_hash, timezone, created_at) VALUES
		(1, 'legacy', 'legacy@example.com', '$2a$10$legacyhash', 'UTC', 1),
		(2, 'other', 'other@example.com', '$2a$10$otherhash', 'UTC', 1);
	INSERT INTO sessions(token_hash, user_id, kind, expires_at, created_at) VALUES ('old', 1, 'web', 9999999999, 1);
	INSERT INTO goals(user_id, title, kind, points, created_at) VALUES (1, 'Legacy goal', 'once', 5, 1), (2, 'Other goal', 'once', 5, 1);
	INSERT INTO notes(user_id, title, body, color, created_at, updated_at) VALUES (1, 'Legacy note', 'legacy body', 'red', 1, 1), (1, '', 'enc:v1:typed by user', 'default', 1, 1);
	INSERT INTO folders(user_id, name, created_at) VALUES (1, 'Legacy folder', 1);
	INSERT INTO docs(user_id, folder_id, title, content, created_at, updated_at) VALUES (1, 1, 'Legacy doc', '<p>legacy content</p>', 1, 1);
	`)
	if err != nil {
		t.Fatal(err)
	}
	return dbPath
}

func TestUpgradeLegacyUser(t *testing.T) {
	s, err := Open(legacyDB(t))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var secure int
	if err := s.db.QueryRow(`PRAGMA secure_delete`).Scan(&secure); err != nil || secure != 1 {
		t.Fatalf("secure_delete = %d %v; rewritten plaintext would linger in free pages", secure, err)
	}
	dek, _ := vault.NewKey()

	if err := s.UpgradeLegacyUser(1, "$2a$10$wrong", "argon", "wpw", "wrec", dek); !errors.Is(err, ErrConflict) {
		t.Fatalf("wrong legacy hash = %v", err)
	}
	if err := s.UpgradeLegacyUser(1, "$2a$10$legacyhash", "argon", "wpw", "wrec", dek); err != nil {
		t.Fatal(err)
	}
	// A second (concurrent) upgrade loses.
	if err := s.UpgradeLegacyUser(1, "$2a$10$legacyhash", "argon", "wpw", "wrec", dek); !errors.Is(err, ErrConflict) {
		t.Fatalf("double upgrade = %v", err)
	}
	u, _ := s.UserByID(1)
	if !u.Encrypted() || u.PasswordHash != "argon" || u.WrappedDEKRecovery != "wrec" {
		t.Fatalf("upgraded user = %+v", u)
	}
	if err := DecryptUser(u, dek); err != nil || u.Email != "legacy@example.com" {
		t.Fatalf("email = %q %v", u.Email, err)
	}
	us := s.ForUser(1, "UTC", dek)
	notes, err := us.Notes()
	if err != nil || len(notes) != 2 {
		t.Fatalf("notes = %+v %v", notes, err)
	}
	bodies := notes[0].Body + "|" + notes[1].Body
	if !strings.Contains(bodies, "legacy body") || !strings.Contains(bodies, "enc:v1:typed by user") {
		t.Fatalf("note bodies = %q", bodies)
	}
	if goals, err := us.Goals(); err != nil || len(goals) != 1 || goals[0].Title != "Legacy goal" {
		t.Fatalf("goals = %+v %v", goals, err)
	}
	if fs, err := us.Folders(); err != nil || fs[0].Name != "Legacy folder" {
		t.Fatalf("folders = %+v %v", fs, err)
	}
	if d, err := us.Doc(1); err != nil || d.Title != "Legacy doc" || d.Content != "<p>legacy content</p>" || d.FolderID == nil {
		t.Fatalf("doc = %+v %v", d, err)
	}
	var n int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM sessions WHERE user_id=1`).Scan(&n)
	if n != 0 {
		t.Fatalf("legacy sessions left: %d", n)
	}

	assertNoPlaintext(t, s, "legacy@example.com", "Legacy goal", "Legacy note", "legacy body", "typed by user", "Legacy folder", "Legacy doc", "legacy content")
	// The other (still legacy) user is untouched.
	if v := rawValue(t, s, "goals", "title", 2); v != "Other goal" {
		t.Fatalf("other user's row changed: %q", v)
	}
}

// A failure halfway through leaves the legacy account exactly as it was.
func TestUpgradeLegacyUserIsAtomic(t *testing.T) {
	s, err := Open(legacyDB(t))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	// Make the docs update fail after users, goals, notes and folders were
	// already rewritten inside the transaction.
	if _, err := s.db.Exec(`CREATE TRIGGER no_docs BEFORE UPDATE ON docs BEGIN SELECT RAISE(ABORT, 'boom'); END`); err != nil {
		t.Fatal(err)
	}
	dek, _ := vault.NewKey()
	if err := s.UpgradeLegacyUser(1, "$2a$10$legacyhash", "argon", "wpw", "wrec", dek); err == nil {
		t.Fatal("expected failure")
	}
	u, _ := s.UserByID(1)
	if u.Encrypted() || u.PasswordHash != "$2a$10$legacyhash" {
		t.Fatalf("partial upgrade committed: %+v", u)
	}
	for table, want := range map[string]string{"goals": "Legacy goal", "folders": "Legacy folder"} {
		col := "title"
		if table == "folders" {
			col = "name"
		}
		if v := rawValue(t, s, table, col, 1); v != want {
			t.Fatalf("%s rewritten despite rollback: %q", table, v)
		}
	}
	if v := rawValue(t, s, "users", "email", 1); v != "legacy@example.com" {
		t.Fatalf("email rewritten despite rollback: %q", v)
	}
}

func TestClaimLegacyIntoLegacyAccountStaysPlaintext(t *testing.T) {
	s, err := Open(legacyDB(t))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	// Pre-multiuser rows have user_id=0, which no users row matches.
	for _, q := range []string{`PRAGMA foreign_keys=OFF`,
		`INSERT INTO goals(user_id, title, kind, points, created_at) VALUES (0, 'orphan', 'once', 1, 1)`,
		`PRAGMA foreign_keys=ON`} {
		if _, err := s.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	st, err := s.ClaimLegacyData(2, nil)
	if err != nil || st.Goals != 1 {
		t.Fatalf("claim = %+v %v", st, err)
	}
	var owner int64
	var title string
	_ = s.db.QueryRow(`SELECT user_id, title FROM goals WHERE title='orphan'`).Scan(&owner, &title)
	if owner != 2 || title != "orphan" {
		t.Fatalf("orphan = owner %d title %q", owner, title)
	}
}
