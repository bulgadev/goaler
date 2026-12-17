//go:build shots

package ui

// Renders screens off-screen to PNGs for checking the look without a
// window: GOALER_SHOTS=/some/dir go test -tags 'novulkan shots' -run Shots ./desktop/internal/ui

import (
	"image"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gioui.org/f32"
	"gioui.org/gpu/headless"
	"gioui.org/io/input"
	"gioui.org/io/key"
	"gioui.org/io/pointer"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/unit"

	"goaler/desktop/internal/api"
	"goaler/desktop/internal/doc"
	"goaler/desktop/internal/state"
)

type shotRig struct {
	t    *testing.T
	u    *UI
	win  *headless.Window
	r    input.Router
	ops  op.Ops
	now  time.Time
	size image.Point
	dir  string
}

func newRig(t *testing.T, w, h int) *shotRig {
	dir := os.Getenv("GOALER_SHOTS")
	if dir == "" {
		t.Skip("GOALER_SHOTS not set")
	}
	home := t.TempDir()
	t.Setenv("GOALER_DESKTOP_HOME", home)
	win, err := headless.NewWindow(w, h)
	if err != nil {
		t.Fatal(err)
	}
	a := state.New(func() {})
	a.SetServer("http://127.0.0.1:1")
	u := New(a, nil, 1)
	return &shotRig{t: t, u: u, win: win, now: time.Unix(1_800_000_000, 0), size: image.Pt(w, h), dir: dir}
}

func (r *shotRig) frame(n int) {
	for range n {
		r.ops.Reset()
		gtx := layout.Context{
			Ops:         &r.ops,
			Now:         r.now,
			Metric:      unit.Metric{PxPerDp: 1, PxPerSp: 1},
			Constraints: layout.Exact(r.size),
			Source:      r.r.Source(),
		}
		r.u.Layout(gtx)
		r.r.Frame(&r.ops)
		r.now = r.now.Add(100 * time.Millisecond)
	}
}

func (r *shotRig) move(x, y float32) {
	r.r.Queue(pointer.Event{Kind: pointer.Move, Source: pointer.Mouse, Position: f32.Pt(x, y)})
	r.frame(4)
}

func (r *shotRig) click(x, y float32) {
	p := f32.Pt(x, y)
	r.r.Queue(
		pointer.Event{Kind: pointer.Move, Source: pointer.Mouse, Position: p},
		pointer.Event{Kind: pointer.Press, Source: pointer.Mouse, Buttons: pointer.ButtonPrimary, Position: p},
		pointer.Event{Kind: pointer.Release, Source: pointer.Mouse, Position: p},
	)
	r.frame(5)
}

func (r *shotRig) shot(name string) {
	r.frame(6)
	if err := r.win.Frame(&r.ops); err != nil {
		r.t.Fatal(err)
	}
	img := image.NewRGBA(image.Rectangle{Max: r.size})
	if err := r.win.Screenshot(img); err != nil {
		r.t.Fatal(err)
	}
	f, err := os.Create(filepath.Join(r.dir, name+".png"))
	if err != nil {
		r.t.Fatal(err)
	}
	defer f.Close()
	if err := png.Encode(f, img); err != nil {
		r.t.Fatal(err)
	}
}

func (r *shotRig) signIn() {
	a := r.u.A
	usr := api.User{Username: "ana", Email: "ana@example.com", Timezone: "Europe/Lisbon"}
	a.User = &usr
	r.u.token = a.Token()
	a.Today = &api.Today{
		Points: api.Points{Total: 145, Today: 20},
		Goals: []api.Goal{
			{ID: 1, Title: "Read 20 pages", Kind: api.KindDaily, Points: 15},
			{ID: 2, Title: "Drink a glass of water", Kind: api.KindRepeat, Points: 5, Count: 3},
			{ID: 3, Title: "Weekly review", Kind: api.KindWeekly, Points: 30},
			{ID: 4, Title: "Renew passport", Kind: api.KindOnce, Points: 50, Done: true},
		},
		Notes: []api.Note{
			{ID: 1, Title: "Groceries", Body: "Eggs\nMilk\nBread\nCoffee beans", Color: "yellow", Pinned: true},
			{ID: 2, Title: "", Body: "Call the dentist on Monday about the appointment that got moved.", Color: "default"},
			{ID: 3, Title: "Book ideas", Body: "A lighthouse keeper who collects lost letters.\n\nA city where it rains upward.", Color: "blue"},
			{ID: 4, Title: "Gift list", Body: "Mom: scarf\nDad: the record he mentioned", Color: "pink"},
			{ID: 5, Title: "Wi-Fi", Body: "network: home-5g", Color: "green"},
		},
	}
	f1, f2 := int64(10), int64(11)
	a.Tree = &api.DocTree{
		Folders: []api.Folder{{ID: 10, Name: "Work"}, {ID: 11, Name: "Projects", ParentID: &f1}},
		Docs: []api.DocSummary{
			{ID: 100, Title: "Quarterly plan", Snippet: "Goals for the next three months", FolderID: &f1},
			{ID: 101, Title: "Launch checklist", Snippet: "Domains, emails, the press kit", FolderID: &f2},
			{ID: 102, Title: "Reading notes", Snippet: "Thinking, Fast and Slow"},
			{ID: 103, Title: "", Snippet: ""},
		},
	}
}

// span formats the first sub in s (ASCII, so byte offsets are UTF-16 ones).
func span(s, sub string, st api.Span) api.Span {
	st.Start = strings.Index(s, sub)
	st.End = st.Start + len(sub)
	return st
}

func sampleDoc() *api.Doc {
	f := int64(10)
	p1 := "Goals for the next three months, with a bold claim, some italic flavor, a link and inline code."
	p2 := "Underlined and struck words, and a bigger one."
	return &api.Doc{
		DocSummary: api.DocSummary{ID: 100, Title: "Quarterly plan", FolderID: &f, Version: 3},
		Blocks: []api.Block{
			{Type: "p", Text: p1, Spans: []api.Span{span(p1, "a bold claim", api.Span{Bold: true}), span(p1, "italic flavor", api.Span{Italic: true}),
				span(p1, "a link", api.Span{Href: "https://example.com"}), span(p1, "inline code", api.Span{Code: true})}},
			{Type: "h1", Text: "Product"},
			{Type: "bullet", Text: "Ship the native desktop client"},
			{Type: "bullet", Text: "Offline drafts", Indent: 1},
			{Type: "bullet", Text: "Faster sync"},
			{Type: "h2", Text: "Numbers"},
			{Type: "number", Text: "Signups up 20%"},
			{Type: "number", Text: "Churn under 3%", Spans: []api.Span{{Start: 0, End: 5, Mark: true}}},
			{Type: "p", Text: "Capital of France? Paris, on the Seine.", Spans: []api.Span{{Start: 19, End: 39, Spoiler: true}}},
			{Type: "quote", Text: "Make it work, make it right, make it fast."},
			{Type: "code", Text: "go build -tags novulkan ./desktop\n./goaler"},
			{Type: "hr"},
			{Type: "p", Text: p2, Spans: []api.Span{span(p2, "Underlined", api.Span{Underline: true}), span(p2, "struck", api.Span{Strike: true}), span(p2, "bigger", api.Span{Size: 24})}},
		},
	}
}

func TestShots(t *testing.T) {
	r := newRig(t, 1000, 720)
	r.shot("01-signin")
	r.u.auth.setMode(modeSignUp)
	r.shot("02-signup")
	r.u.auth.setMode(modeRecover)
	r.shot("03-recover")

	r.signIn()
	r.shot("04-todo")
	r.move(400, 140)
	r.shot("05-todo-hover")
	r.click(1000-30-28, 720-24-28)
	r.shot("06-fab-menu")
	r.u.menu = nil
	r.u.openNoteDialog(&r.u.A.Today.Notes[0])
	r.shot("07-note-dialog")
	r.u.dialogs = nil
	r.u.openGoalDialog(&r.u.A.Today.Goals[0])
	r.shot("08-goal-dialog")
	r.u.dialogs = nil

	r.u.openSettings()
	r.shot("09-settings")
	r.u.settings.startPin(pinSet)
	r.shot("10-pin")
	r.u.showSettings = false

	r.u.tab = tabNotes
	r.shot("11-notes")
	r.u.notes.open(100, sampleDoc())
	r.shot("13-doc")
	r.click(560, 236) // into the body, on "with"
	r.r.Queue(key.Event{Name: key.NameRightArrow, Modifiers: key.ModShift | key.ModShortcut, State: key.Press})
	r.shot("14-doc-selection")
	r.move(140, 140) // folder row hover
	r.shot("15-folder-hover")
	r.u.notes.startCreate(nil)
	r.shot("16-folder-create")
	r.u.notes.edit = nil
	r.u.notes.cur.delAt = r.now
	r.shot("17-delete-armed")
	r.u.notes.cur.delAt = time.Time{}
	rp := f32.Pt(120, 178)
	r.r.Queue(
		pointer.Event{Kind: pointer.Move, Source: pointer.Mouse, Position: rp},
		pointer.Event{Kind: pointer.Press, Source: pointer.Mouse, Buttons: pointer.ButtonSecondary, Position: rp},
		pointer.Event{Kind: pointer.Release, Source: pointer.Mouse, Position: rp},
	)
	r.shot("20-folder-menu")
	r.u.menu = nil

	nr := newRig(t, 420, 720)
	nr.signIn()
	nr.u.tab = tabNotes
	nr.shot("18-notes-narrow")
	nr.u.notes.open(100, sampleDoc())
	nr.shot("19-doc-narrow")

	r.u.A.RecoveryKey = &state.IssuedKey{Key: "ABCD-EFGH-IJKL-MNOP-QRST-UVWX-YZ23-4567", ID: "k"}
	r.shot("12-recovery-key")
}

func TestEditorInteractions(t *testing.T) {
	r := newRig(t, 1000, 720)
	r.signIn()
	r.u.tab = tabNotes
	r.frame(2)
	r.u.notes.open(100, sampleDoc())
	r.frame(3)
	o := r.u.notes.cur
	d := o.d

	// Click before "with" and type through the input method path.
	r.click(562, 236)
	c := d.Caret
	t.Logf("caret after click %+v", c)
	flat := d.Flat(c)
	r.r.Queue(key.EditEvent{Range: key.Range{Start: flat, End: flat}, Text: "X"})
	r.frame(2)
	if got := string(d.Blocks[0].Text); !strings.Contains(got, "Xwith") && !strings.Contains(got, "wXith") && !strings.Contains(got, "Xith") {
		t.Fatalf("typing: %q", got)
	}
	n := len(d.Blocks)
	r.r.Queue(key.Event{Name: key.NameReturn, State: key.Press})
	r.frame(2)
	if len(d.Blocks) != n+1 {
		t.Fatalf("enter: %d blocks, want %d", len(d.Blocks), n+1)
	}
	r.r.Queue(key.Event{Name: "Z", Modifiers: key.ModShortcut, State: key.Press})
	r.frame(2)
	if len(d.Blocks) != n {
		t.Fatalf("undo: %d blocks, want %d", len(d.Blocks), n)
	}

	// Drag to select.
	p0, p1 := f32.Pt(340, 236), f32.Pt(500, 236)
	r.r.Queue(
		pointer.Event{Kind: pointer.Move, Source: pointer.Mouse, Position: p0},
		pointer.Event{Kind: pointer.Press, Source: pointer.Mouse, Buttons: pointer.ButtonPrimary, Position: p0},
	)
	r.frame(2)
	r.r.Queue(pointer.Event{Kind: pointer.Move, Source: pointer.Mouse, Buttons: pointer.ButtonPrimary, Position: p1})
	r.frame(2)
	r.r.Queue(pointer.Event{Kind: pointer.Release, Source: pointer.Mouse, Position: p1})
	r.frame(2)
	if !d.HasSel() {
		t.Fatal("drag did not select")
	}
	t.Logf("selected %q", d.SelectedText())

	// Bold via the toolbar.
	r.click(309, 86)
	if !d.AttrActive(doc.AttrB) {
		t.Fatal("bold button did nothing")
	}

	// Edits reach the saver (the server is unreachable here).
	time.Sleep(1200 * time.Millisecond)
	r.frame(2)
	time.Sleep(300 * time.Millisecond)
	r.frame(2)
	t.Logf("status %q", o.saver.Status)
	if o.saver.Status == "" {
		t.Fatal("no save attempted")
	}

	// Wheel scrolling.
	r.r.Queue(pointer.Event{Kind: pointer.Scroll, Source: pointer.Mouse, Position: f32.Pt(600, 400), Scroll: f32.Pt(0, 150)})
	r.frame(10)
	if o.scroll.Off <= 0 {
		t.Fatalf("wheel did not scroll: %v", o.scroll.Off)
	}
}
