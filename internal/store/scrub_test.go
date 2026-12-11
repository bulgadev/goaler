package store

import (
	"bytes"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"goaler/internal/vault"
)

// fileBytes returns the database file and its -wal and -shm companions.
func fileBytes(t *testing.T, path string) map[string][]byte {
	t.Helper()
	out := map[string][]byte{}
	for _, f := range []string{path, path + "-wal", path + "-shm"} {
		b, err := os.ReadFile(f)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		out[filepath.Base(f)] = b
	}
	return out
}

func onDisk(t *testing.T, path, marker string) bool {
	t.Helper()
	for _, b := range fileBytes(t, path) {
		if bytes.Contains(b, []byte(marker)) {
			return true
		}
	}
	return false
}

// deleteWithoutSecureDelete writes and deletes a large doc the way a build
// without secure_delete did: the record's bytes stay behind in free pages.
func deleteWithoutSecureDelete(t *testing.T, path string, userID int64, marker string) {
	t.Helper()
	raw, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(5000)&_pragma=secure_delete(0)&_pragma=foreign_keys(0)")
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	big := strings.Repeat(marker+" ", 16*1024/(len(marker)+1))
	res, err := raw.Exec(`INSERT INTO docs(user_id, title, content, created_at, updated_at) VALUES (?, 'gone', ?, 1, 1)`, userID, big)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	if _, err := raw.Exec(`DELETE FROM docs WHERE id=?`, id); err != nil {
		t.Fatal(err)
	}
	if !onDisk(t, path, marker) {
		t.Fatal("test setup: deleted record should still be on disk before scrubbing")
	}
}

func TestOpenUsesMemoryTempStoreAndScrubsOnce(t *testing.T) {
	// A read-only container has no writable temp directory. SQLite falls
	// back through TMPDIR, /var/tmp and /tmp on its own, so this alone
	// cannot prove no temp file is written; temp_store=MEMORY is what does.
	missing := filepath.Join(t.TempDir(), "does-not-exist")
	t.Setenv("TMPDIR", missing)
	t.Setenv("SQLITE_TMPDIR", missing)

	path := filepath.Join(t.TempDir(), "t.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var tempStore, secure, version int
	_ = s.db.QueryRow(`PRAGMA temp_store`).Scan(&tempStore)
	_ = s.db.QueryRow(`PRAGMA secure_delete`).Scan(&secure)
	_ = s.db.QueryRow(`PRAGMA user_version`).Scan(&version)
	if tempStore != 2 || secure != 1 {
		t.Fatalf("temp_store=%d secure_delete=%d, want 2 (MEMORY) and 1", tempStore, secure)
	}
	if version != scrubbedVersion {
		t.Fatalf("user_version=%d after Open, want %d", version, scrubbedVersion)
	}
	if _, err := s.db.Exec(`INSERT INTO users(username, password_hash, created_at) VALUES ('x', 'h', 1)`); err != nil {
		t.Fatal(err)
	}
	if err := s.ScrubFreePages(); err != nil {
		t.Fatalf("VACUUM with no usable TMPDIR: %v", err)
	}
	if st, err := os.Stat(path + "-wal"); err == nil && st.Size() != 0 {
		t.Fatalf("write-ahead log not truncated: %d bytes", st.Size())
	}
}

func TestUpgradeLegacyUserScrubsOlderFreePages(t *testing.T) {
	path := legacyDB(t)
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	// An older build deleted this after the startup scrub had already run.
	deleteWithoutSecureDelete(t, path, 1, "DELETED-BEFORE-UPGRADE")

	dek, _ := vault.NewKey()
	if err := s.UpgradeLegacyUser(1, "$2a$10$legacyhash", "argon", "wpw", "wrec", dek); err != nil {
		t.Fatal(err)
	}
	for _, m := range []string{"DELETED-BEFORE-UPGRADE", "legacy@example.com", "Legacy note", "legacy body", "legacy content"} {
		if onDisk(t, path, m) {
			t.Errorf("%q still in the database files after the upgrade", m)
		}
	}
}

func TestEncryptedClaimScrubsFreePages(t *testing.T) {
	s, alice, _ := newTestStore(t)
	path := s.path(t)
	deleteWithoutSecureDelete(t, path, 0, "DELETED-PRE-MULTIUSER")
	if _, err := s.db.Exec(`PRAGMA foreign_keys=OFF`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO notes(user_id, title, body, created_at, updated_at) VALUES (0, 'Orphan note', 'orphan body', 1, 1)`); err != nil {
		t.Fatal(err)
	}
	_, _ = s.db.Exec(`PRAGMA foreign_keys=ON`)
	if _, err := s.ClaimLegacyData(alice.userID, alice.dek); err != nil {
		t.Fatal(err)
	}
	for _, m := range []string{"DELETED-PRE-MULTIUSER", "Orphan note", "orphan body"} {
		if onDisk(t, path, m) {
			t.Errorf("%q still in the database files after the claim", m)
		}
	}
}

// path returns the main database file of s.
func (s *Store) path(t *testing.T) string {
	t.Helper()
	var seq int
	var name, file string
	if err := s.db.QueryRow(`PRAGMA database_list`).Scan(&seq, &name, &file); err != nil {
		t.Fatal(err)
	}
	return file
}

// If the account is upgraded between ClaimLegacyData's lookup and its
// transaction, plaintext rows must not be attached to the encrypted account.
func TestClaimLegacyDataRechecksEncryptionInTransaction(t *testing.T) {
	s, err := Open(legacyDB(t))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.db.Exec(`PRAGMA foreign_keys=OFF`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO goals(user_id, title, kind, points, created_at) VALUES (0, 'orphan', 'once', 1, 1)`); err != nil {
		t.Fatal(err)
	}
	_, _ = s.db.Exec(`PRAGMA foreign_keys=ON`)

	dek, _ := vault.NewKey()
	testHookBeforeClaimTx = func() {
		if err := s.UpgradeLegacyUser(1, "$2a$10$legacyhash", "argon", "wpw", "wrec", dek); err != nil {
			t.Errorf("concurrent upgrade: %v", err)
		}
	}
	t.Cleanup(func() { testHookBeforeClaimTx = nil })
	if _, err := s.ClaimLegacyData(1, nil); !errors.Is(err, ErrConflict) {
		t.Fatalf("claim into an account upgraded meanwhile = %v, want ErrConflict", err)
	}
	testHookBeforeClaimTx = nil

	var owner int64
	if err := s.db.QueryRow(`SELECT user_id FROM goals WHERE title='orphan'`).Scan(&owner); err != nil || owner != 0 {
		t.Fatalf("orphan goal owner = %d %v, want it left unclaimed", owner, err)
	}
	// Retrying with the account's key now encrypts the rows.
	if st, err := s.ClaimLegacyData(1, dek); err != nil || st.Goals != 1 {
		t.Fatalf("retry = %+v %v", st, err)
	}
	assertNoPlaintext(t, s, "orphan")
}

func TestRecoveryKeyPendingLifecycle(t *testing.T) {
	s, _, c := newTestStore(t)
	dek, _ := vault.NewKey()
	pending := func(id int64) string {
		t.Helper()
		v, err := s.RecoveryKeyPending(id)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	u, err := s.CreateUser(NewUser{Username: "erin", PasswordHash: "h",
		WrapDEK: func(int64) (string, string, error) { return "pw1", "rec1", nil }}, dek)
	if err != nil {
		t.Fatal(err)
	}
	if got := pending(u.ID); got != RecoveryKeyID("rec1") {
		t.Fatalf("after sign-up pending = %q, want %q", got, RecoveryKeyID("rec1"))
	}
	if RecoveryKeyID("rec1") == RecoveryKeyID("rec2") || strings.Contains(RecoveryKeyID("rec1"), "rec1") {
		t.Fatal("RecoveryKeyID must be a distinct opaque hash")
	}

	// Another key is issued (another window); acknowledging the old page
	// must not hide it.
	if err := s.SetRecoveryWrap(u.ID, "rec1", "rec2"); err != nil {
		t.Fatal(err)
	}
	_ = s.AckRecoveryKey(u.ID, RecoveryKeyID("rec1"))
	if got := pending(u.ID); got != RecoveryKeyID("rec2") {
		t.Fatalf("stale ack cleared the newer key: pending = %q", got)
	}
	if err := s.AckRecoveryKey(u.ID, RecoveryKeyID("rec2")); err != nil || pending(u.ID) != "" {
		t.Fatalf("ack = %v, pending = %q", err, pending(u.ID))
	}

	sess := NewSession{ID: "s1", WrappedDEK: "w", Kind: SessionWeb, ExpiresAt: c.t.Add(1e12)}
	// A password change keeps the recovery key: nothing new to save.
	if err := s.ChangeCredentials(CredentialChange{UserID: u.ID, PasswordHash: "h2", WrappedDEKPw: "pw2", Session: sess}); err != nil {
		t.Fatal(err)
	}
	if got := pending(u.ID); got != "" {
		t.Fatalf("password change marked a key pending: %q", got)
	}
	// Recovery rotates the key: pending again.
	sess.ID = "s2"
	if err := s.ChangeCredentials(CredentialChange{UserID: u.ID, PasswordHash: "h3", WrappedDEKPw: "pw3",
		WrappedDEKRecovery: "rec3", Session: sess}); err != nil {
		t.Fatal(err)
	}
	if got := pending(u.ID); got != RecoveryKeyID("rec3") {
		t.Fatalf("after recovery pending = %q", got)
	}
	// An empty ID (older clients) clears whatever is pending.
	if err := s.AckRecoveryKey(u.ID, ""); err != nil || pending(u.ID) != "" {
		t.Fatalf("ack without id = %v, pending = %q", err, pending(u.ID))
	}
	// A conflicting regeneration changes nothing.
	if err := s.SetRecoveryWrap(u.ID, "stale", "rec4"); !errors.Is(err, ErrConflict) || pending(u.ID) != "" {
		t.Fatalf("stale regeneration = %v, pending = %q", err, pending(u.ID))
	}
}

func TestLegacyUpgradeMarksRecoveryKeyPending(t *testing.T) {
	s, err := Open(legacyDB(t))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	dek, _ := vault.NewKey()
	if err := s.UpgradeLegacyUser(1, "$2a$10$legacyhash", "argon", "wpw", "wrec", dek); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.RecoveryKeyPending(1); got != RecoveryKeyID("wrec") {
		t.Fatalf("pending = %q", got)
	}
	if got, _ := s.RecoveryKeyPending(2); got != "" {
		t.Fatalf("untouched legacy user pending = %q", got)
	}
}
