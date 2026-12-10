package store

import (
	"database/sql"
	"path/filepath"
	"testing"
	"time"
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
	u, err := s.CreateUser("alice", "hash", "", "UTC")
	if err != nil {
		t.Fatal(err)
	}
	return s, s.ForUser(u.ID, u.Timezone), c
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
	uUTC, _ := root.CreateUser("u_utc", "h", "", "UTC")
	uBR, _ := root.CreateUser("u_br", "h", "", "America/Sao_Paulo")
	sUTC := root.ForUser(uUTC.ID, uUTC.Timezone)
	sBR := root.ForUser(uBR.ID, uBR.Timezone)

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
	uBob, err := root.CreateUser("bob", "hash", "", "UTC")
	if err != nil {
		t.Fatal(err)
	}
	bob := root.ForUser(uBob.ID, uBob.Timezone)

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

	u, err := s.CreateUser("owner", "hash", "", "America/Sao_Paulo")
	if err != nil {
		t.Fatal(err)
	}
	stats, err := s.ClaimLegacyData(u.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stats.Goals != 1 || stats.Notes != 1 || stats.Folders != 1 || stats.Docs != 1 || stats.Settings != 1 {
		t.Fatalf("unexpected claim stats: %+v", stats)
	}

	us := s.ForUser(u.ID, u.Timezone)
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
