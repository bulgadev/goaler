package store

import (
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"goaler/internal/vault"
)

type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

func newTestStore(t *testing.T) (*Store, *UserStore, *clock) {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	// Wednesday 2026-12-09 10:00 UTC
	c := &clock{t: time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)}
	s.SetClock(c.now)
	_, us := newEncryptedUser(t, s, "alice", "", "UTC")
	return s, us, c
}

// newEncryptedUser creates an account with a fresh DEK, as auth.Register
// would, and returns it with a key-holding UserStore. The DEK is zeroed when
// the test ends.
func newEncryptedUser(t *testing.T, s *Store, username, email, tz string) (*User, *UserStore) {
	t.Helper()
	dek, err := vault.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { vault.Zero(dek) })
	kek, _ := vault.NewKey()
	defer vault.Zero(kek)
	u, err := s.CreateUser(NewUser{
		Username: username, Email: email, Timezone: tz, PasswordHash: "hash",
		WrapDEK: func(id int64) (string, string, error) {
			pw, err := vault.WrapKey(kek, dek, vault.PasswordWrapAAD(id))
			if err != nil {
				return "", "", err
			}
			rec, err := vault.WrapKey(kek, dek, vault.RecoveryWrapAAD(id))
			return pw, rec, err
		},
	}, dek)
	if err != nil {
		t.Fatal(err)
	}
	return u, s.ForUser(u.ID, u.Timezone, dek)
}

func mustPoints(t *testing.T, us *UserStore, total, today int) {
	t.Helper()
	p, err := us.Points()
	if err != nil {
		t.Fatal(err)
	}
	if p.Total != total || p.Today != today {
		t.Fatalf("points = %+v, want total=%d today=%d", p, total, today)
	}
}

func TestStartOfWeek(t *testing.T) {
	mon := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	for i := 0; i < 7; i++ {
		d := mon.AddDate(0, 0, i).Add(15 * time.Hour)
		if got := startOfWeek(d); !got.Equal(mon) {
			t.Errorf("startOfWeek(%s) = %s, want %s", d.Weekday(), got, mon)
		}
	}
}

func TestOnceGoal(t *testing.T) {
	_, s, c := newTestStore(t)
	g, _ := s.CreateGoal("ship mvp", KindOnce, 50)
	g, _ = s.Toggle(g.ID)
	if !g.Done {
		t.Fatal("expected done")
	}
	mustPoints(t, s, 50, 50)
	// completing again is a no-op
	g, _ = s.Complete(g.ID)
	mustPoints(t, s, 50, 50)
	// stays done forever
	c.t = c.t.AddDate(0, 1, 0)
	g, _ = s.Goal(g.ID)
	if !g.Done {
		t.Fatal("once goal should stay done")
	}
	mustPoints(t, s, 50, 0)
	g, _ = s.Toggle(g.ID)
	if g.Done {
		t.Fatal("expected undone")
	}
	mustPoints(t, s, 0, 0)
}

func TestDailyGoalResetsAndTimezone(t *testing.T) {
	root, _, c := newTestStore(t)
	// 2026-12-10 01:30 UTC is still Dec 9 22:30 in America/Sao_Paulo (UTC-3).
	c.t = time.Date(2026, 12, 9, 23, 0, 0, 0, time.UTC)
	_, sUTC := newEncryptedUser(t, root, "u_utc", "", "UTC")
	_, sBR := newEncryptedUser(t, root, "u_br", "", "America/Sao_Paulo")

	gUTC, _ := sUTC.CreateGoal("gym", KindDaily, 10)
	gBR, _ := sBR.CreateGoal("gym", KindDaily, 10)
	sUTC.Toggle(gUTC.ID)
	sBR.Toggle(gBR.ID)

	// Advance 2h30 -> Dec 10 01:30 UTC (new day for UTC, still Dec 9 for Sao Paulo).
	c.t = time.Date(2026, 12, 10, 1, 30, 0, 0, time.UTC)
	gUTC, _ = sUTC.Goal(gUTC.ID)
	gBR, _ = sBR.Goal(gBR.ID)
	if gUTC.Done {
		t.Fatal("UTC daily goal should have reset at 00:00 UTC")
	}
	if !gBR.Done {
		t.Fatal("Sao Paulo daily goal should still be done at 22:30 local")
	}

	// Advance past midnight in Sao Paulo -> Dec 10 03:30 UTC (00:30 local).
	c.t = time.Date(2026, 12, 10, 3, 30, 0, 0, time.UTC)
	gBR, _ = sBR.Goal(gBR.ID)
	if gBR.Done {
		t.Fatal("Sao Paulo daily goal should reset after local midnight")
	}
}

func TestWeeklyGoal(t *testing.T) {
	_, s, c := newTestStore(t) // Wednesday
	g, _ := s.CreateGoal("call mom", KindWeekly, 20)
	s.Toggle(g.ID)
	c.t = c.t.AddDate(0, 0, 4) // Sunday, same week
	if g, _ = s.Goal(g.ID); !g.Done {
		t.Fatal("should still be done on Sunday")
	}
	c.t = c.t.AddDate(0, 0, 1) // Monday
	if g, _ = s.Goal(g.ID); g.Done {
		t.Fatal("should reset on Monday")
	}
}

func TestRepeatGoal(t *testing.T) {
	_, s, _ := newTestStore(t)
	g, _ := s.CreateGoal("water", KindRepeat, 2)
	for i := 0; i < 3; i++ {
		g, _ = s.Complete(g.ID)
	}
	if g.CountToday != 3 || g.Done {
		t.Fatalf("got count=%d done=%v", g.CountToday, g.Done)
	}
	mustPoints(t, s, 6, 6)
	g, _ = s.Undo(g.ID)
	if g.CountToday != 2 {
		t.Fatalf("count after undo = %d", g.CountToday)
	}
	mustPoints(t, s, 4, 4)
}

func TestPointsSnapshot(t *testing.T) {
	_, s, _ := newTestStore(t)
	g, _ := s.CreateGoal("x", KindRepeat, 5)
	s.Complete(g.ID)
	s.UpdateGoal(g.ID, "x", KindRepeat, 100)
	mustPoints(t, s, 5, 5) // old completion keeps its points
	s.DeleteGoal(g.ID)
	mustPoints(t, s, 0, 0) // cascade
}

func TestMultiUserIsolation(t *testing.T) {
	root, alice, _ := newTestStore(t)
	_, bob := newEncryptedUser(t, root, "bob", "", "UTC")

	ag, _ := alice.CreateGoal("Alice goal", KindOnce, 30)
	alice.Complete(ag.ID)
	an, _ := alice.CreateNote("Alice note", "secret", "yellow")
	af, _ := alice.CreateFolder("Alice folder", nil)
	ad, _ := alice.CreateDocInFolder("Alice doc", "<p>private</p>", &af.ID)
	_ = alice.SetSetting("pin_hash", "alice-hash")

	// Bob must not see or mutate Alice's data.
	if goals, _ := bob.Goals(); len(goals) != 0 {
		t.Fatalf("bob sees %d goals", len(goals))
	}
	mustPoints(t, bob, 0, 0)
	if _, err := bob.Goal(ag.ID); err != ErrNotFound {
		t.Fatalf("bob Goal(alice) = %v, want ErrNotFound", err)
	}
	if _, err := bob.Toggle(ag.ID); err != ErrNotFound {
		t.Fatalf("bob Toggle(alice) = %v, want ErrNotFound", err)
	}
	if _, err := bob.Note(an.ID); err != ErrNotFound {
		t.Fatalf("bob Note(alice) = %v, want ErrNotFound", err)
	}
	if _, err := bob.Doc(ad.ID); err != ErrNotFound {
		t.Fatalf("bob Doc(alice) = %v, want ErrNotFound", err)
	}
	if _, err := bob.Folder(af.ID); err != ErrNotFound {
		t.Fatalf("bob Folder(alice) = %v, want ErrNotFound", err)
	}
	// Bob cannot create or move docs/folders into Alice's folder.
	if _, err := bob.CreateDocInFolder("Sneaky", "", &af.ID); err != ErrInvalidParent {
		t.Fatalf("bob CreateDocInFolder(aliceFolder) = %v, want ErrInvalidParent", err)
	}
	if _, err := bob.CreateFolder("Sneaky", &af.ID); err != ErrInvalidParent {
		t.Fatalf("bob CreateFolder(aliceFolder) = %v, want ErrInvalidParent", err)
	}
	if v, _ := bob.Setting("pin_hash"); v != "" {
		t.Fatalf("bob read alice setting: %q", v)
	}
	// Bob deleting Alice's IDs must be a no-op.
	_ = bob.DeleteGoal(ag.ID)
	_ = bob.DeleteNote(an.ID)
	_ = bob.DeleteDoc(ad.ID)
	_ = bob.DeleteFolder(af.ID)
	if _, err := alice.Goal(ag.ID); err != nil {
		t.Fatal("alice goal deleted by bob")
	}
	if _, err := alice.Doc(ad.ID); err != nil {
		t.Fatal("alice doc deleted by bob")
	}
}

func TestNotes(t *testing.T) {
	_, s, c := newTestStore(t)
	a, _ := s.CreateNote("a", "first", "blue")
	c.t = c.t.Add(time.Minute)
	b, _ := s.CreateNote("b", "second", "nope")
	if b.Color != "default" {
		t.Fatalf("invalid color should normalise, got %q", b.Color)
	}
	notes, _ := s.Notes()
	if notes[0].ID != b.ID {
		t.Fatal("newest first")
	}
	s.TogglePin(a.ID)
	notes, _ = s.Notes()
	if notes[0].ID != a.ID || !notes[0].Pinned {
		t.Fatal("pinned first")
	}
	s.UpdateNote(b.ID, "b2", "edited", "green")
	n, _ := s.Note(b.ID)
	if n.Title != "b2" || n.Color != "green" {
		t.Fatalf("update failed: %+v", n)
	}
	s.DeleteNote(a.ID)
	if _, err := s.Note(a.ID); err != ErrNotFound {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
}

func TestDocs(t *testing.T) {
	_, s, c := newTestStore(t)
	a, err := s.CreateDoc("Project XYZ", "<h1>PROJECT XYZ</h1><p>Go + Htmx</p>")
	if err != nil {
		t.Fatal(err)
	}
	c.t = c.t.Add(time.Minute)
	b, err := s.CreateDoc("Trading journal", "<p><b>Entry</b> 1</p>")
	if err != nil {
		t.Fatal(err)
	}

	docs, err := s.Docs()
	if err != nil {
		t.Fatal(err)
	}
	if len(docs) != 2 || docs[0].ID != b.ID || docs[1].ID != a.ID {
		t.Fatalf("expected newest first, got %+v", docs)
	}

	c.t = c.t.Add(time.Minute)
	updated, err := s.UpdateDoc(a.ID, "Project XYZ v2", `<p><span style="font-size:24px;color:red">Stack</span><script>alert(1)</script></p>`)
	if err != nil {
		t.Fatal(err)
	}
	if updated.Title != "Project XYZ v2" {
		t.Fatalf("got title %q", updated.Title)
	}
	wantHTML := `<p><span style="font-size:24px">Stack</span></p>`
	if updated.Content != wantHTML {
		t.Fatalf("got content %q, want %q", updated.Content, wantHTML)
	}

	docs, _ = s.Docs()
	if docs[0].ID != a.ID {
		t.Fatal("updated doc should bubble to top")
	}

	if _, err := s.UpdateDoc(9999, "x", "y"); err != ErrNotFound {
		t.Fatalf("want ErrNotFound, got %v", err)
	}

	if err := s.DeleteDoc(a.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Doc(a.ID); err != ErrNotFound {
		t.Fatalf("want ErrNotFound after delete, got %v", err)
	}
}

func TestSanitizeHTML(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "strips script and event handlers",
			in:   `<p onclick="evil()">Hello</p><script>alert(1)</script><img src=x onerror=alert(2)>`,
			want: `<p>Hello</p>`,
		},
		{
			name: "clamps font-size and drops other styles",
			in:   `<span style="color:red; font-size: 99px">big</span><span style="font-size:4px">small</span>`,
			want: `<span style="font-size:72px">big</span><span style="font-size:10px">small</span>`,
		},
		{
			name: "blocks javascript links and hardens https links",
			in:   `<a href="javascript:alert(1)">bad</a><a href="https://example.com">ok</a>`,
			want: `<a>bad</a><a href="https://example.com" target="_blank" rel="noopener noreferrer">ok</a>`,
		},
		{
			name: "strips zero width space placeholders",
			in:   `<p><span style="font-size:18px">` + "\u200B" + `hi</span></p>`,
			want: `<p><span style="font-size:18px">hi</span></p>`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := SanitizeHTML(tc.in); got != tc.want {
				t.Fatalf("SanitizeHTML(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}

	if got := PlainText("<h1>PROJECT XYZ</h1><p>Go + Htmx</p><script>bad()</script>"); got != "PROJECT XYZ Go + Htmx" {
		t.Fatalf("PlainText = %q", got)
	}
}

func TestFoldersAndMigration(t *testing.T) {
	_, s, _ := newTestStore(t)

	root, err := s.CreateFolder("Projects", nil)
	if err != nil {
		t.Fatal(err)
	}
	sub, err := s.CreateFolder("Backend", &root.ID)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := s.CreateFolder("Go", &sub.ID)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := s.MoveFolder(root.ID, &leaf.ID); err != ErrInvalidParent {
		t.Fatalf("expected ErrInvalidParent on cycle, got %v", err)
	}
	if _, err := s.MoveFolder(root.ID, &root.ID); err != ErrInvalidParent {
		t.Fatalf("expected ErrInvalidParent on self-parent, got %v", err)
	}

	d1, err := s.CreateDocInFolder("API", "<p>spec</p>", &sub.ID)
	if err != nil {
		t.Fatal(err)
	}
	d2, err := s.CreateDoc("Scratch", "<p>loose</p>")
	if err != nil {
		t.Fatal(err)
	}

	folders, _ := s.Folders()
	docs, _ := s.Docs()
	roots, rootDocs := BuildFolderTree(folders, docs)
	if len(roots) != 1 || roots[0].TotalDocs != 1 || len(rootDocs) != 1 || rootDocs[0].ID != d2.ID {
		t.Fatalf("unexpected tree: roots=%d rootDocs=%d", len(roots), len(rootDocs))
	}
	opts := FlattenFolders(roots)
	if len(opts) != 3 || opts[2].Label != "Projects / Backend / Go" {
		t.Fatalf("unexpected flattened options: %+v", opts)
	}

	renamed, err := s.RenameFolder(sub.ID, "Services")
	if err != nil || renamed.Name != "Services" {
		t.Fatalf("rename failed: %+v %v", renamed, err)
	}

	if err := s.DeleteFolder(sub.ID); err != nil {
		t.Fatal(err)
	}
	d1After, err := s.Doc(d1.ID)
	if err != nil || d1After.FolderID == nil || *d1After.FolderID != root.ID {
		t.Fatalf("expected d1 promoted to root folder %d, got %+v %v", root.ID, d1After, err)
	}
	leafAfter, err := s.Folder(leaf.ID)
	if err != nil || leafAfter.ParentID == nil || *leafAfter.ParentID != root.ID {
		t.Fatalf("expected leaf promoted to root folder %d, got %+v %v", root.ID, leafAfter, err)
	}

	d1Root, err := s.MoveDoc(d1.ID, nil)
	if err != nil || d1Root.FolderID != nil {
		t.Fatalf("expected d1 at root, got %+v %v", d1Root, err)
	}
}

func TestMigrateLegacySingleUserDB(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "legacy.db")
	raw, err := sql.Open("sqlite", "file:"+dbPath)
	if err != nil {
		t.Fatal(err)
	}
	_, err = raw.Exec(`
	CREATE TABLE goals (id INTEGER PRIMARY KEY AUTOINCREMENT, title TEXT NOT NULL, kind TEXT NOT NULL, points INTEGER NOT NULL, created_at INTEGER NOT NULL);
	CREATE TABLE completions (id INTEGER PRIMARY KEY AUTOINCREMENT, goal_id INTEGER NOT NULL, points INTEGER NOT NULL, completed_at INTEGER NOT NULL);
	CREATE TABLE notes (id INTEGER PRIMARY KEY AUTOINCREMENT, title TEXT NOT NULL DEFAULT '', body TEXT NOT NULL DEFAULT '', color TEXT NOT NULL DEFAULT 'default', pinned INTEGER NOT NULL DEFAULT 0, created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL);
	CREATE TABLE folders (id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT NOT NULL, parent_id INTEGER, created_at INTEGER NOT NULL);
	CREATE TABLE docs (id INTEGER PRIMARY KEY AUTOINCREMENT, folder_id INTEGER, title TEXT NOT NULL DEFAULT '', content TEXT NOT NULL DEFAULT '', created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL);
	CREATE TABLE settings (key TEXT PRIMARY KEY, value TEXT NOT NULL);
	INSERT INTO goals(title, kind, points, created_at) VALUES ('Legacy goal', 'once', 25, 1);
	INSERT INTO completions(goal_id, points, completed_at) VALUES (1, 25, 2);
	INSERT INTO notes(title, body, color, pinned, created_at, updated_at) VALUES ('Legacy note', 'hello', 'yellow', 1, 1, 1);
	INSERT INTO folders(name, parent_id, created_at) VALUES ('Legacy folder', NULL, 1);
	INSERT INTO docs(folder_id, title, content, created_at, updated_at) VALUES (1, 'Legacy doc', '<p>hi</p>', 1, 1);
	INSERT INTO settings(key, value) VALUES ('pin_hash', 'legacy-pin-hash');
	`)
	raw.Close()
	if err != nil {
		t.Fatal(err)
	}

	s, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open legacy db: %v", err)
	}
	defer s.Close()

	u, us := newEncryptedUser(t, s, "owner", "", "America/Sao_Paulo")
	if _, err := s.ClaimLegacyData(u.ID, nil); !errors.Is(err, ErrLocked) {
		t.Fatalf("claiming into an encrypted account without its key = %v, want ErrLocked", err)
	}
	stats, err := s.ClaimLegacyData(u.ID, us.dek)
	if err != nil {
		t.Fatal(err)
	}
	if stats.Goals != 1 || stats.Notes != 1 || stats.Folders != 1 || stats.Docs != 1 || stats.Settings != 1 {
		t.Fatalf("unexpected claim stats: %+v", stats)
	}
	assertNoPlaintext(t, s, "Legacy goal", "Legacy note", "hello", "Legacy folder", "Legacy doc", "<p>hi</p>")
	if fs, err := us.Folders(); err != nil || len(fs) != 1 || fs[0].Name != "Legacy folder" {
		t.Fatalf("claimed folders = %+v, %v", fs, err)
	}
	if pts, _ := us.Points(); pts.Total != 25 {
		t.Fatalf("migrated points = %+v", pts)
	}
	if notes, _ := us.Notes(); len(notes) != 1 || notes[0].Title != "Legacy note" {
		t.Fatalf("migrated notes = %+v", notes)
	}
	if docs, _ := us.Docs(); len(docs) != 1 || docs[0].Title != "Legacy doc" {
		t.Fatalf("migrated docs = %+v", docs)
	}
	if pin, _ := us.Setting("pin_hash"); pin != "legacy-pin-hash" {
		t.Fatalf("migrated pin_hash = %q", pin)
	}
}

func TestHTMLToMarkdown(t *testing.T) {
	html := `<h2>Stack</h2>` +
		`<p><b>Go</b> + <i>Htmx</i> + <s>jQuery</s> + <u>plain</u> + <span style="font-size:24px">sized</span> + <code>templ</code></p>` +
		`<p>Link: <a href="https://go.dev">Go site</a></p>` +
		`<blockquote><p>Keep it simple</p></blockquote>` +
		`<ul><li>One<ul><li>Nested</li></ul></li><li>Two</li></ul>` +
		`<ol><li>First</li><li>Second</li></ol>` +
		`<hr>` +
		`<pre><code>fmt.Println("hi")</code></pre>`

	got := HTMLToMarkdown("Project XYZ", html)
	want := "# Project XYZ\n\n" +
		"## Stack\n\n" +
		"**Go** + *Htmx* + ~~jQuery~~ + plain + sized + `templ`\n\n" +
		"Link: [Go site](https://go.dev)\n\n" +
		"> Keep it simple\n\n" +
		"- One\n" +
		"  - Nested\n" +
		"- Two\n\n" +
		"1. First\n" +
		"2. Second\n\n" +
		"---\n\n" +
		"```\nfmt.Println(\"hi\")\n```\n"

	if got != want {
		t.Fatalf("HTMLToMarkdown mismatch:\ngot:\n%q\nwant:\n%q", got, want)
	}

	if fn := DocFilename("Estrutura do projeto xyz!"); fn != "estrutura-do-projeto-xyz.md" {
		t.Fatalf("DocFilename = %q", fn)
	}
	if fn := DocFilename("   "); fn != "untitled.md" {
		t.Fatalf("DocFilename empty = %q", fn)
	}
}

func runParallel(n int, fn func(i int)) {
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			fn(i)
		}()
	}
	close(start)
	wg.Wait()
}

func completionCount(t *testing.T, s *Store, goalID int64) int {
	t.Helper()
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM completions WHERE goal_id=?`, goalID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestConcurrentCompleteNeverPaysTwice(t *testing.T) {
	root, s, _ := newTestStore(t)
	daily, _ := s.CreateGoal("gym", KindDaily, 10)
	once, _ := s.CreateGoal("ship", KindOnce, 50)

	runParallel(40, func(i int) {
		if _, err := s.Complete(daily.ID); err != nil {
			t.Error(err)
		}
		// Mix Complete and Toggle on the once goal.
		var err error
		if i%2 == 0 {
			_, err = s.Complete(once.ID)
		} else {
			_, err = s.Toggle(once.ID)
		}
		if err != nil {
			t.Error(err)
		}
	})
	if n := completionCount(t, root, daily.ID); n != 1 {
		t.Fatalf("daily goal paid %d times, want 1", n)
	}
	if n := completionCount(t, root, once.ID); n > 1 {
		t.Fatalf("once goal paid %d times, want at most 1", n)
	}

	// Pure concurrent toggles must also never stack completions.
	weekly, _ := s.CreateGoal("call mom", KindWeekly, 20)
	runParallel(31, func(int) {
		if _, err := s.Toggle(weekly.ID); err != nil {
			t.Error(err)
		}
	})
	if n := completionCount(t, root, weekly.ID); n != 1 { // odd number of serialized toggles
		t.Fatalf("weekly goal has %d completions after 31 toggles, want 1", n)
	}

	if _, err := s.Complete(999999); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Complete(missing) = %v, want ErrNotFound", err)
	}
	if _, err := s.Toggle(999999); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Toggle(missing) = %v, want ErrNotFound", err)
	}
}

func TestUndoAfterSwitchingRepeatToDaily(t *testing.T) {
	_, s, _ := newTestStore(t)
	g, _ := s.CreateGoal("water", KindRepeat, 5)
	for range 3 {
		s.Complete(g.ID)
	}
	mustPoints(t, s, 15, 15)
	g, err := s.UpdateGoal(g.ID, "water", KindDaily, 5)
	if err != nil || !g.Done {
		t.Fatalf("switched goal should show done: %+v %v", g, err)
	}
	g, err = s.Toggle(g.ID) // one click unchecks it
	if err != nil || g.Done {
		t.Fatalf("one toggle should uncheck: %+v %v", g, err)
	}
	mustPoints(t, s, 0, 0)
}

func TestConcurrentMoveFolderCannotCreateCycle(t *testing.T) {
	_, s, _ := newTestStore(t)
	for round := range 20 {
		a, _ := s.CreateFolder("A", nil)
		b, _ := s.CreateFolder("B", nil)
		var errs [2]error
		runParallel(2, func(i int) {
			if i == 0 {
				_, errs[0] = s.MoveFolder(a.ID, &b.ID)
			} else {
				_, errs[1] = s.MoveFolder(b.ID, &a.ID)
			}
		})
		ok := 0
		for _, err := range errs {
			if err == nil {
				ok++
			} else if !errors.Is(err, ErrInvalidParent) {
				t.Fatal(err)
			}
		}
		if ok != 1 {
			t.Fatalf("round %d: %d moves succeeded, want exactly 1", round, ok)
		}
		a, _ = s.Folder(a.ID)
		b, _ = s.Folder(b.ID)
		if a.ParentID != nil && b.ParentID != nil {
			t.Fatalf("round %d: cycle created: A.parent=%d B.parent=%d", round, *a.ParentID, *b.ParentID)
		}
	}
}

func TestBuildFolderTreeSurvivesCycle(t *testing.T) {
	id := func(v int64) *int64 { return &v }
	folders := []*Folder{
		{ID: 1, Name: "A", ParentID: id(2)},
		{ID: 2, Name: "B", ParentID: id(1)}, // A <-> B cycle
		{ID: 3, Name: "C", ParentID: id(1)}, // hangs off the cycle
		{ID: 4, Name: "D"},
		{ID: 5, Name: "Self", ParentID: id(5)},
	}
	docs := []*Doc{{ID: 10, FolderID: id(2)}, {ID: 11, FolderID: id(3)}, {ID: 12, FolderID: id(5)}, {ID: 13}}
	roots, rootDocs := BuildFolderTree(folders, docs)

	seen := map[int64]int{}
	docTotal := 0
	var walk func(ns []*FolderNode)
	walk = func(ns []*FolderNode) {
		for _, n := range ns {
			seen[n.Folder.ID]++
			docTotal += len(n.Docs)
			walk(n.Children)
		}
	}
	walk(roots)
	for _, f := range folders {
		if seen[f.ID] != 1 {
			t.Fatalf("folder %d appears %d times, want 1 (seen=%v)", f.ID, seen[f.ID], seen)
		}
	}
	if docTotal+len(rootDocs) != len(docs) {
		t.Fatalf("docs dropped: %d in folders + %d at root, want %d", docTotal, len(rootDocs), len(docs))
	}
	if got := len(FlattenFolders(roots)); got != len(folders) {
		t.Fatalf("FlattenFolders returned %d options, want %d", got, len(folders))
	}
}

func TestMarkdownLinkDestinations(t *testing.T) {
	got := HTMLToMarkdown("", `<p><a href="https://example.com/a b(c)">spaced</a> <a href="https://go.dev/x_y">plain</a> <a href="https://en.wikipedia.org/wiki/Go_(game)">wiki</a></p>`)
	for _, want := range []string{
		"[spaced](<https://example.com/a b(c)>)",
		"[plain](https://go.dev/x_y)",
		"[wiki](<https://en.wikipedia.org/wiki/Go_(game)>)",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("markdown %q missing %q", got, want)
		}
	}
}

// A database from before app sessions and encryption at rest: its sessions
// hold no wrapped DEK, so they are dropped on open and can never resolve.
func TestMigrateSessionKindAndDocVersion(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "v1.db")
	raw, err := sql.Open("sqlite", "file:"+dbPath)
	if err != nil {
		t.Fatal(err)
	}
	_, err = raw.Exec(`
	CREATE TABLE users (id INTEGER PRIMARY KEY AUTOINCREMENT, username TEXT NOT NULL UNIQUE COLLATE NOCASE, email TEXT NOT NULL DEFAULT '', password_hash TEXT NOT NULL, timezone TEXT NOT NULL DEFAULT 'UTC', created_at INTEGER NOT NULL);
	CREATE TABLE sessions (token_hash TEXT PRIMARY KEY, user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE, expires_at INTEGER NOT NULL, created_at INTEGER NOT NULL);
	CREATE TABLE docs (id INTEGER PRIMARY KEY AUTOINCREMENT, user_id INTEGER NOT NULL DEFAULT 0, folder_id INTEGER, title TEXT NOT NULL DEFAULT '', content TEXT NOT NULL DEFAULT '', created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL);
	INSERT INTO users(username, password_hash, created_at) VALUES ('alice', '$2a$10$legacy', 1);
	INSERT INTO sessions(token_hash, user_id, expires_at, created_at) VALUES ('h1', 1, 9999999999, 1);
	INSERT INTO docs(user_id, title, content, created_at, updated_at) VALUES (1, 'Old', '<p>hi</p>', 1, 1);
	`)
	raw.Close()
	if err != nil {
		t.Fatal(err)
	}
	s, err := Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, kind := range []SessionKind{SessionWeb, SessionApp} {
		if _, _, err := s.SessionUser("h1", kind); err != ErrNotFound {
			t.Fatalf("legacy session must not resolve as %s: %v", kind, err)
		}
	}
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM sessions`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("legacy sessions left: %d %v", n, err)
	}
	u, err := s.UserByID(1)
	if err != nil || u.Encrypted() || u.WrappedDEKRecovery != "" {
		t.Fatalf("legacy user = %+v, %v", u, err)
	}
	// Reopening is idempotent.
	s.Close()
	if s, err = Open(dbPath); err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var version int64
	if err := s.db.QueryRow(`SELECT version FROM docs WHERE id=1`).Scan(&version); err != nil || version != 0 {
		t.Fatalf("doc version = %d, %v", version, err)
	}
}

func TestOnceGoalAutoClear(t *testing.T) {
	root, _, c := newTestStore(t)
	sp, _ := time.LoadLocation("America/Sao_Paulo")
	// 2026-12-09 22:00 São Paulo (2026-12-10 01:00 UTC)
	c.t = time.Date(2026, 12, 10, 1, 0, 0, 0, time.UTC)
	_, us := newEncryptedUser(t, root, "bruno", "", "America/Sao_Paulo")

	oc, err := us.OnceClear()
	if err != nil || oc != OnceClearNextDay {
		t.Fatalf("default OnceClear = %q, %v; want %q", oc, err, OnceClearNextDay)
	}

	g, err := us.CreateGoal("File taxes", KindOnce, 40)
	if err != nil {
		t.Fatal(err)
	}
	g, err = us.Complete(g.ID)
	if err != nil || !g.Done {
		t.Fatalf("complete: %+v %v", g, err)
	}

	// Same local day (23:30 São Paulo): still in Goals(), expires at next local midnight.
	c.t = time.Date(2026, 12, 9, 23, 30, 0, 0, sp).UTC()
	goals, err := us.Goals()
	if err != nil || len(goals) != 1 {
		t.Fatalf("same local day goals = %d (%v), want 1", len(goals), err)
	}
	wantExp := time.Date(2026, 12, 10, 0, 0, 0, 0, sp)
	if exp := us.OnceExpiresAt(goals[0], OnceClearNextDay); !exp.Equal(wantExp) {
		t.Fatalf("OnceExpiresAt = %v, want %v", exp, wantExp)
	}

	// Next local day (00:00 São Paulo): disappears from Goals(), points stay intact!
	c.t = wantExp.UTC()
	goals, err = us.Goals()
	if err != nil || len(goals) != 0 {
		t.Fatalf("next day goals = %d (%v), want 0", len(goals), err)
	}
	mustPoints(t, us, 40, 0)
	// Direct lookup by ID still sees it as done.
	got, err := us.Goal(g.ID)
	if err != nil || !got.Done {
		t.Fatalf("Goal(%d) = %+v, %v", g.ID, got, err)
	}

	// Changing to 3 days brings it back until Dec 12 00:00 São Paulo.
	if err := us.SetOnceClear(OnceClear3Days); err != nil {
		t.Fatal(err)
	}
	c.t = time.Date(2026, 12, 11, 23, 59, 0, 0, sp).UTC()
	goals, err = us.Goals()
	if err != nil || len(goals) != 1 {
		t.Fatalf("within 3d goals = %d (%v), want 1", len(goals), err)
	}
	c.t = time.Date(2026, 12, 12, 0, 0, 0, 0, sp).UTC()
	goals, err = us.Goals()
	if err != nil || len(goals) != 0 {
		t.Fatalf("after 3d goals = %d (%v), want 0", len(goals), err)
	}

	// Changing to Never keeps it visible indefinitely.
	if err := us.SetOnceClear(OnceClearNever); err != nil {
		t.Fatal(err)
	}
	c.t = c.t.AddDate(1, 0, 0)
	goals, err = us.Goals()
	if err != nil || len(goals) != 1 {
		t.Fatalf("never clear goals = %d (%v), want 1", len(goals), err)
	}
	mustPoints(t, us, 40, 0)
}

func TestHideDoneRecurringSetting(t *testing.T) {
	_, us, _ := newTestStore(t)
	if v, err := us.HideDoneRecurring(); err != nil || v {
		t.Fatalf("default HideDoneRecurring = %v, %v", v, err)
	}
	v, err := us.ToggleHideDoneRecurring()
	if err != nil || !v {
		t.Fatalf("first toggle = %v, %v", v, err)
	}
	if got, err := us.HideDoneRecurring(); err != nil || !got {
		t.Fatalf("after toggle = %v, %v", got, err)
	}
	v, err = us.ToggleHideDoneRecurring()
	if err != nil || v {
		t.Fatalf("second toggle = %v, %v", v, err)
	}
}
