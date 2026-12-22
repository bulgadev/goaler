package doc

import (
	"reflect"
	"testing"
	"time"

	"goaler/desktop/internal/api"
)

// clock is a fake time source that only moves when told to.
type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

func newDoc(t *testing.T, blocks ...api.Block) (*Doc, *clock) {
	t.Helper()
	c := &clock{t: time.Unix(1_700_000_000, 0)}
	d := New(blocks)
	d.Now = c.now
	return d, c
}

func types(d *Doc) []string {
	var out []string
	for _, b := range d.Blocks {
		out = append(out, b.Type)
	}
	return out
}

func texts(d *Doc) []string {
	var out []string
	for _, b := range d.Blocks {
		out = append(out, string(b.Text))
	}
	return out
}

func typeText(d *Doc, s string) {
	for _, r := range s {
		d.Insert(string(r))
	}
}

func TestRoundTripUTF16Spans(t *testing.T) {
	src := []api.Block{
		{Type: "p", Text: "a😀b bold", Spans: []api.Span{{Start: 1, End: 3, Mark: true}, {Start: 5, End: 9, Bold: true}}},
		{Type: "bullet", Text: "x", Indent: 0},
		{Type: "bullet", Text: "y", Indent: 1},
		{Type: "hr"},
		{Type: "code", Text: "fn()\n  x", Spans: []api.Span{{Start: 0, End: 2, Bold: true}}},
		{Type: "weird", Text: "z"},
	}
	d := New(src)
	b := d.Blocks[0]
	if !b.Styles[1].Mark || b.Styles[0].Mark || b.Styles[2].Mark {
		t.Fatalf("emoji span mapped wrong: %+v", b.Styles)
	}
	if !b.Styles[4].B || b.Styles[3].B {
		t.Fatalf("bold span mapped wrong: %+v", b.Styles)
	}
	got := ToAPI(d.Blocks)
	want := []api.Block{
		{Type: "p", Text: "a😀b bold", Spans: []api.Span{{Start: 1, End: 3, Mark: true}, {Start: 5, End: 9, Bold: true}}},
		{Type: "bullet", Text: "x"},
		{Type: "bullet", Text: "y", Indent: 1},
		{Type: "hr"},
		{Type: "code", Text: "fn()\n  x"},
		{Type: "p", Text: "z"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("round trip\n got %+v\nwant %+v", got, want)
	}
}

func TestEmptyDocGetsParagraph(t *testing.T) {
	d := New(nil)
	if len(d.Blocks) != 1 || d.Blocks[0].Type != P {
		t.Fatalf("got %v", types(d))
	}
	d = New([]api.Block{{Type: "p", Text: "a"}, {Type: "hr"}})
	if got := types(d); !reflect.DeepEqual(got, []string{"p", "hr", "p"}) {
		t.Fatalf("trailing rule: %v", got)
	}
}

func TestTypingAndShortcuts(t *testing.T) {
	d, _ := newDoc(t)
	typeText(d, "# Title")
	if d.Blocks[0].Type != H1 || string(d.Blocks[0].Text) != "Title" {
		t.Fatalf("heading shortcut: %v %q", d.Blocks[0].Type, d.Blocks[0].Text)
	}
	d.Enter()
	typeText(d, "- one")
	d.Enter()
	typeText(d, "two")
	if got := types(d); !reflect.DeepEqual(got, []string{"h1", "bullet", "bullet"}) {
		t.Fatalf("types %v", got)
	}
	d.Enter()
	d.Enter() // empty item leaves the list
	if got := types(d); !reflect.DeepEqual(got, []string{"h1", "bullet", "bullet", "p"}) {
		t.Fatalf("leave list: %v", got)
	}
	typeText(d, "```")
	if d.Blocks[3].Type != Code {
		t.Fatalf("code shortcut: %v", types(d))
	}
	typeText(d, "x")
	d.Enter()
	typeText(d, "y")
	d.Enter()
	d.Enter() // empty last line leaves code
	if got := texts(d); got[3] != "x\ny" || len(got) != 5 || d.Blocks[4].Type != P {
		t.Fatalf("code: %q %v", got, types(d))
	}
}

func TestShortcutUndo(t *testing.T) {
	d, _ := newDoc(t)
	typeText(d, "- ")
	if d.Blocks[0].Type != Bullet {
		t.Fatal("no bullet")
	}
	d.Undo()
	if d.Blocks[0].Type != P || string(d.Blocks[0].Text) != "- " {
		t.Fatalf("undo shortcut: %v %q", d.Blocks[0].Type, d.Blocks[0].Text)
	}
}

func TestRuleShortcut(t *testing.T) {
	d, _ := newDoc(t)
	typeText(d, "---")
	d.Enter()
	if got := types(d); !reflect.DeepEqual(got, []string{"hr", "p"}) || d.Caret != (Pos{1, 0}) {
		t.Fatalf("rule: %v caret %v", got, d.Caret)
	}
	d.Backspace() // removes the rule
	if got := types(d); !reflect.DeepEqual(got, []string{"p"}) {
		t.Fatalf("backspace rule: %v", got)
	}
}

func TestEnterSplitsAndHeadingAtStart(t *testing.T) {
	d, _ := newDoc(t, api.Block{Type: "h2", Text: "Heading"})
	d.SetCaret(Pos{0, 4}, false)
	d.Enter()
	if got := texts(d); !reflect.DeepEqual(got, []string{"Head", "ing"}) || d.Blocks[1].Type != P {
		t.Fatalf("split heading: %q %v", got, types(d))
	}
	d2, _ := newDoc(t, api.Block{Type: "h2", Text: "Heading"})
	d2.Enter()
	if got := types(d2); !reflect.DeepEqual(got, []string{"p", "h2"}) {
		t.Fatalf("enter at heading start: %v", got)
	}
}

func TestBackspaceAtStart(t *testing.T) {
	d, _ := newDoc(t,
		api.Block{Type: "p", Text: "ab"},
		api.Block{Type: "bullet", Text: "c"},
		api.Block{Type: "bullet", Text: "d", Indent: 1},
	)
	d.SetCaret(Pos{2, 0}, false)
	d.Backspace()
	if d.Blocks[2].Indent != 0 {
		t.Fatal("outdent first")
	}
	d.Backspace()
	if d.Blocks[2].Type != P {
		t.Fatal("then paragraph")
	}
	d.Backspace()
	if got := texts(d); !reflect.DeepEqual(got, []string{"ab", "cd"}) || d.Caret != (Pos{1, 1}) {
		t.Fatalf("then join: %q caret %v", got, d.Caret)
	}
}

func TestBackspaceGrapheme(t *testing.T) {
	d, _ := newDoc(t, api.Block{Type: "p", Text: "a👍🏽"})
	d.DocEnd(false)
	d.Backspace()
	if got := string(d.Blocks[0].Text); got != "a" {
		t.Fatalf("grapheme backspace: %q", got)
	}
}

func TestDeleteAcrossBlocks(t *testing.T) {
	d, _ := newDoc(t,
		api.Block{Type: "h1", Text: "Hello"},
		api.Block{Type: "p", Text: "mid"},
		api.Block{Type: "bullet", Text: "world"},
	)
	d.Select(Pos{0, 2}, Pos{2, 3})
	d.Backspace()
	if got := texts(d); !reflect.DeepEqual(got, []string{"Held"}) || d.Blocks[0].Type != H1 {
		t.Fatalf("cross delete: %q %v", got, types(d))
	}
}

func TestUndoCoalescesTyping(t *testing.T) {
	d, c := newDoc(t)
	typeText(d, "hello")
	c.t = c.t.Add(3 * time.Second)
	typeText(d, " world")
	d.Undo()
	if got := string(d.Blocks[0].Text); got != "hello" {
		t.Fatalf("undo once: %q", got)
	}
	d.Undo()
	if got := string(d.Blocks[0].Text); got != "" {
		t.Fatalf("undo twice: %q", got)
	}
	d.Redo()
	d.Redo()
	if got := string(d.Blocks[0].Text); got != "hello world" {
		t.Fatalf("redo: %q", got)
	}
}

func TestToggleAttrAndTyping(t *testing.T) {
	d, _ := newDoc(t, api.Block{Type: "p", Text: "abc"})
	d.Select(Pos{0, 0}, Pos{0, 2})
	d.ToggleAttr(AttrB)
	if !d.AttrActive(AttrB) || !d.Blocks[0].Styles[1].B || d.Blocks[0].Styles[2].B {
		t.Fatalf("bold: %+v", d.Blocks[0].Styles)
	}
	d.ToggleAttr(AttrB)
	if d.Blocks[0].Styles[0].B {
		t.Fatal("unbold")
	}
	d.DocEnd(false)
	d.ToggleAttr(AttrI)
	typeText(d, "x")
	if !d.Blocks[0].Styles[3].I || d.Blocks[0].Styles[2].I {
		t.Fatalf("typing style: %+v", d.Blocks[0].Styles)
	}
}

func TestLinkNotExtended(t *testing.T) {
	d, _ := newDoc(t, api.Block{Type: "p", Text: "go", Spans: []api.Span{{Start: 0, End: 2, Href: "https://x"}}})
	d.DocEnd(false)
	typeText(d, "!")
	if d.Blocks[0].Styles[2].Href != "" {
		t.Fatal("link extended")
	}
}

func TestIndentClamp(t *testing.T) {
	d, _ := newDoc(t, api.Block{Type: "bullet", Text: "a"}, api.Block{Type: "bullet", Text: "b"})
	d.SetCaret(Pos{1, 0}, false)
	d.Indent(1)
	d.Indent(1)
	if d.Blocks[1].Indent != 1 {
		t.Fatalf("indent %d", d.Blocks[1].Indent)
	}
	d.SetCaret(Pos{0, 0}, false)
	d.ToggleType(Bullet) // first item becomes a paragraph: the second can't stay nested
	if d.Blocks[1].Indent != 0 {
		t.Fatalf("clamp after type change: %d", d.Blocks[1].Indent)
	}
}

func TestOrdinal(t *testing.T) {
	d, _ := newDoc(t,
		api.Block{Type: "number", Text: "a"},
		api.Block{Type: "number", Text: "b"},
		api.Block{Type: "bullet", Text: "c", Indent: 1},
		api.Block{Type: "number", Text: "d"},
		api.Block{Type: "p", Text: "e"},
		api.Block{Type: "number", Text: "f"},
	)
	for i, want := range map[int]int{0: 1, 1: 2, 3: 3, 5: 1} {
		if got := d.Ordinal(i); got != want {
			t.Errorf("ordinal %d = %d, want %d", i, got, want)
		}
	}
}

func TestPasteFragment(t *testing.T) {
	src, _ := newDoc(t,
		api.Block{Type: "p", Text: "one", Spans: []api.Span{{Start: 0, End: 3, Bold: true}}},
		api.Block{Type: "bullet", Text: "two"},
	)
	src.SelectAll()
	frag := src.SelectedFragment()
	if got := src.SelectedText(); got != "one\ntwo" {
		t.Fatalf("text %q", got)
	}
	d, _ := newDoc(t, api.Block{Type: "p", Text: "AB"})
	d.SetCaret(Pos{0, 1}, false)
	d.PasteFragment(frag)
	if got := texts(d); !reflect.DeepEqual(got, []string{"Aone", "twoB"}) {
		t.Fatalf("paste: %q", got)
	}
	if !d.Blocks[0].Styles[1].B || d.Blocks[0].Styles[0].B || d.Blocks[1].Type != Bullet {
		t.Fatalf("formatting lost: %+v %v", d.Blocks[0].Styles, types(d))
	}
	if d.Caret != (Pos{1, 3}) {
		t.Fatalf("caret %v", d.Caret)
	}
}

func TestPasteMultiline(t *testing.T) {
	d, _ := newDoc(t, api.Block{Type: "bullet", Text: "xy"})
	d.SetCaret(Pos{0, 1}, false)
	d.Insert("a\nb\nc")
	if got := texts(d); !reflect.DeepEqual(got, []string{"xa", "b", "cy"}) {
		t.Fatalf("paste lines: %q", got)
	}
	if got := types(d); !reflect.DeepEqual(got, []string{"bullet", "bullet", "bullet"}) {
		t.Fatalf("types %v", got)
	}
	if d.Caret != (Pos{2, 1}) {
		t.Fatalf("caret %v", d.Caret)
	}
}

func TestFlat(t *testing.T) {
	d, _ := newDoc(t, api.Block{Type: "p", Text: "ab"}, api.Block{Type: "hr"}, api.Block{Type: "p", Text: "cd"})
	if got := d.FlatText(0, d.FlatLen()); got != "ab\n\ncd" {
		t.Fatalf("flat %q", got)
	}
	if p := d.FlatPos(4); p != (Pos{2, 0}) {
		t.Fatalf("pos %v", p)
	}
	d.ReplaceFlat(5, 6, "X")
	if got := texts(d); got[2] != "cX" {
		t.Fatalf("replace %q", got)
	}
}

func TestCaretSkipsRule(t *testing.T) {
	d, _ := newDoc(t, api.Block{Type: "p", Text: "a"}, api.Block{Type: "hr"}, api.Block{Type: "p", Text: "b"})
	d.SetCaret(Pos{0, 1}, false)
	d.Right(false)
	if d.Caret != (Pos{2, 0}) {
		t.Fatalf("right over rule: %v", d.Caret)
	}
	d.Left(false)
	if d.Caret != (Pos{0, 1}) {
		t.Fatalf("left over rule: %v", d.Caret)
	}
}

func TestSetLinkOnWord(t *testing.T) {
	d, _ := newDoc(t, api.Block{Type: "p", Text: "see docs now"})
	d.SetCaret(Pos{0, 6}, false)
	d.SetLink("https://example.com")
	got := ToAPI(d.Blocks)[0].Spans
	if len(got) != 1 || got[0].Start != 4 || got[0].End != 8 || got[0].Href != "https://example.com" {
		t.Fatalf("link spans %+v", got)
	}
	d.SetCaret(Pos{0, 5}, false)
	d.SetLink("")
	if len(ToAPI(d.Blocks)[0].Spans) != 0 {
		t.Fatal("unlink")
	}
}

func TestMarkdown(t *testing.T) {
	d := New([]api.Block{
		{Type: "h2", Text: "Plan"},
		{Type: "p", Text: "Read the docs now", Spans: []api.Span{{Start: 0, End: 4, Bold: true}, {Start: 9, End: 13, Href: "https://x.dev"}}},
		{Type: "bullet", Text: "one"},
		{Type: "bullet", Text: "two", Indent: 1},
		{Type: "number", Text: "first"},
		{Type: "number", Text: "second"},
		{Type: "quote", Text: "wise\nwords"},
		{Type: "code", Text: "x := 1"},
		{Type: "hr"},
		{Type: "p", Text: "end", Spans: []api.Span{{Start: 0, End: 3, Code: true}}},
	})
	got := Markdown("Title", d.Blocks)
	want := "# Title\n\n## Plan\n\n**Read** the [docs](https://x.dev) now\n\n- one\n  - two\n1. first\n2. second\n\n> wise\n> words\n\n```\nx := 1\n```\n\n---\n\n`end`\n"
	if got != want {
		t.Fatalf("got:\n%q\nwant:\n%q", got, want)
	}
}

func TestSetSize(t *testing.T) {
	d := New([]api.Block{{Type: "p", Text: "hello"}})
	d.Select(Pos{0, 0}, Pos{0, 5})
	d.SetSize(24)
	if got := d.Snapshot()[0].Spans; len(got) != 1 || got[0].Size != 24 {
		t.Fatalf("spans %+v", got)
	}
	if d.SizeAtCaret() != 24 {
		t.Fatal("size at caret")
	}
	d.Undo()
	if len(d.Snapshot()[0].Spans) != 0 {
		t.Fatal("undo")
	}
}

func TestSpoilerRoundTripAndMarkdown(t *testing.T) {
	in := []api.Block{{Type: "p", Text: "Capital: Paris, big one", Spans: []api.Span{
		{Start: 9, End: 14, Spoiler: true},
		{Start: 16, End: 19, Bold: true, Spoiler: true},
		{Start: 19, End: 23, Spoiler: true},
	}}}
	d := New(in)
	if got := d.Snapshot(); !reflect.DeepEqual(got, in) {
		t.Fatalf("round trip\n got %+v\nwant %+v", got, in)
	}
	got := Markdown("", d.Blocks)
	want := "Capital: ||Paris||, ||**big** one||\n"
	if got != want {
		t.Fatalf("markdown %q, want %q", got, want)
	}
	d.Select(Pos{0, 0}, Pos{0, 7})
	d.ToggleAttr(AttrSpoiler)
	if !d.AttrActive(AttrSpoiler) {
		t.Fatal("toggle spoiler")
	}
}

var pic = api.Block{Type: "image", ImageID: "abcdefghijklmnopqrstuv", Alt: "A [cat]", Width: 640, Height: 480}

func TestImageRoundTripAndText(t *testing.T) {
	d, _ := newDoc(t, api.Block{Type: "p", Text: "a"}, pic, api.Block{Type: "p", Text: "b"})
	if got := d.Snapshot(); !reflect.DeepEqual(got[1], pic) {
		t.Fatalf("image changed: %+v", got[1])
	}
	if got, want := Markdown("", d.Blocks), "a\n\n![A \\[cat\\]](/images/abcdefghijklmnopqrstuv)\n\nb\n"; got != want {
		t.Fatalf("markdown %q, want %q", got, want)
	}
	d.SetCaret(Pos{0, 1}, false)
	d.Right(false)
	if d.Caret != (Pos{2, 0}) {
		t.Fatalf("right went to %v, want past the image", d.Caret)
	}
	d.Left(false)
	if d.Caret != (Pos{0, 1}) {
		t.Fatalf("left went to %v", d.Caret)
	}
	// An image alone is content, and there is still a line to type on.
	d, _ = newDoc(t, pic)
	if got := types(d); !reflect.DeepEqual(got, []string{"image", "p"}) {
		t.Fatalf("blocks %v", got)
	}
}

func TestInsertImage(t *testing.T) {
	ref := ImageRef{ID: "x", W: 10, H: 10}
	for _, c := range []struct {
		name  string
		block api.Block
		at    int
		types []string
		texts []string
		caret Pos
	}{
		{"empty note", api.Block{Type: "p"}, 0, []string{"image", "p"}, []string{"", ""}, Pos{1, 0}},
		{"start", api.Block{Type: "h1", Text: "ab"}, 0, []string{"image", "h1"}, []string{"", "ab"}, Pos{1, 0}},
		{"middle", api.Block{Type: "p", Text: "ab"}, 1, []string{"p", "image", "p"}, []string{"a", "", "b"}, Pos{2, 0}},
		{"end", api.Block{Type: "bullet", Text: "ab"}, 2, []string{"bullet", "image", "bullet"}, []string{"ab", "", ""}, Pos{2, 0}},
	} {
		d, _ := newDoc(t, c.block)
		d.SetCaret(Pos{0, c.at}, false)
		before := d.Snapshot()
		d.InsertImage(ref)
		after := d.Snapshot()
		if !reflect.DeepEqual(types(d), c.types) || !reflect.DeepEqual(texts(d), c.texts) || d.Caret != c.caret {
			t.Errorf("%s: %v %q caret %v", c.name, types(d), texts(d), d.Caret)
		}
		d.Undo()
		if !reflect.DeepEqual(d.Snapshot(), before) {
			t.Errorf("%s: undo left %+v", c.name, d.Snapshot())
		}
		d.Redo()
		if !reflect.DeepEqual(d.Snapshot(), after) {
			t.Errorf("%s: redo gave %+v", c.name, d.Snapshot())
		}
	}
}

func TestDeleteImage(t *testing.T) {
	load := func() *Doc {
		d, _ := newDoc(t, api.Block{Type: "p", Text: "a"}, pic, pic, api.Block{Type: "h2", Text: "b"})
		return d
	}
	del := map[string]func(d *Doc){
		"backspace after": func(d *Doc) { d.SetCaret(Pos{3, 0}, false); d.Blocks[3].Type = P; d.Backspace() },
		"delete before":   func(d *Doc) { d.SetCaret(Pos{0, 1}, false); d.Delete() },
		"select first":    func(d *Doc) { d.SelectAtomic(1); d.Backspace() },
		"select second":   func(d *Doc) { d.SelectAtomic(2); d.Delete() },
	}
	for name, f := range del {
		d := load()
		f(d)
		if got := types(d); len(got) != 3 || got[1] != "image" || d.Blocks[1].Image == nil || string(d.Blocks[2].Text) != "b" {
			t.Errorf("%s: %v", name, got)
			continue
		}
		if d.Blocks[d.Caret.B].Atomic() {
			t.Errorf("%s: caret on the image", name)
		}
		d.Undo()
		if got := d.Snapshot(); len(got) != 4 || got[1].ImageID != pic.ImageID || got[2].ImageID != pic.ImageID {
			t.Errorf("%s: undo gave %+v", name, got)
		}
	}
}

func TestCopyPasteImage(t *testing.T) {
	d, _ := newDoc(t, api.Block{Type: "p", Text: "a"}, pic, pic, api.Block{Type: "p", Text: "b"})
	d.SelectAtomic(1)
	if d.SelectedImage() != 1 {
		t.Fatal("not selected")
	}
	if got := d.SelectedText(); got != "A [cat]\n" {
		t.Fatalf("text %q", got)
	}
	f := d.SelectedFragment()
	d.SetCaret(Pos{3, 1}, false)
	d.PasteFragment(f)
	if got := types(d); !reflect.DeepEqual(got, []string{"p", "image", "image", "p", "image", "p"}) || d.Blocks[4].Image.ID != pic.ImageID {
		t.Fatalf("pasted %v", got)
	}
	d.SelectAll()
	f = d.SelectedFragment()
	d.DocEnd(false)
	d.PasteFragment(f)
	n := 0
	for _, b := range d.Snapshot() {
		if b.Type == "image" && b.ImageID == pic.ImageID {
			n++
		}
	}
	if n != 6 {
		t.Fatalf("%d images after pasting all, want 6", n)
	}
	// Typing over a selected image must not crash or lose the text around it.
	d, _ = newDoc(t, pic, pic)
	d.SelectAtomic(0)
	d.Insert("x")
	if got := d.PlainText(); got != "A [cat]\nx" && got != "A [cat]\nx\n" {
		t.Fatalf("typed over image: %q %v", got, types(d))
	}
}
