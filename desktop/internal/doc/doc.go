// Package doc is the rich note model behind the editor: blocks of styled
// text, a selection, and every edit (typing, Enter, Backspace, formatting,
// paste, undo). It knows nothing about drawing; the UI maps pixels to
// positions and calls in here.
package doc

import (
	"slices"
	"strings"
	"time"
	"unicode/utf16"

	"goaler/desktop/internal/api"
)

// Block types, as on the wire.
const (
	P      = "p"
	H1     = "h1"
	H2     = "h2"
	H3     = "h3"
	Bullet = "bullet"
	Number = "number"
	Quote  = "quote"
	Code   = "code"
	HR     = "hr"
	Image  = "image"
)

const maxIndent = 8

func IsList(t string) bool { return t == Bullet || t == Number }

func IsHeading(t string) bool { return t == H1 || t == H2 || t == H3 }

func validType(t string) bool {
	switch t {
	case P, H1, H2, H3, Bullet, Number, Quote, Code, HR, Image:
		return true
	}
	return false
}

// Style is the inline formatting of one character.
type Style struct {
	B, I, U, S, Code, Mark bool
	Spoiler                bool // hidden until the caret is in it
	Href                   string
	Size                   int
}

func (s Style) Zero() bool { return s == Style{} }

type Attr int

const (
	AttrB Attr = iota
	AttrI
	AttrU
	AttrS
	AttrCode
	AttrMark
	AttrSpoiler
)

func (s Style) Has(a Attr) bool {
	switch a {
	case AttrB:
		return s.B
	case AttrI:
		return s.I
	case AttrU:
		return s.U
	case AttrS:
		return s.S
	case AttrCode:
		return s.Code
	case AttrMark:
		return s.Mark
	case AttrSpoiler:
		return s.Spoiler
	}
	return false
}

func (s Style) With(a Attr, on bool) Style {
	switch a {
	case AttrB:
		s.B = on
	case AttrI:
		s.I = on
	case AttrU:
		s.U = on
	case AttrS:
		s.S = on
	case AttrCode:
		s.Code = on
	case AttrMark:
		s.Mark = on
	case AttrSpoiler:
		s.Spoiler = on
	}
	return s
}

var verSeq uint64

func nextVer() uint64 {
	verSeq++
	return verSeq
}

// Block is one paragraph. Text and Styles are never modified in place (undo
// snapshots share them); edits build new slices. Ver changes with any change
// to the block, so layouts can be cached by it.
type Block struct {
	Type   string
	Indent int
	Text   []rune
	Styles []Style // one per rune of Text
	Ver    uint64
	Image  *ImageRef // only for images; never modified in place
}

// ImageRef is the uploaded image an image block shows.
type ImageRef struct {
	ID, Alt string
	W, H    int
}

// Atomic blocks (rules and images) hold no text: the caret skips them.
func (b *Block) Atomic() bool { return b.Type == HR || b.Type == Image }

// clone copies an atomic block.
func (b *Block) clone() *Block {
	nb := newBlock(b.Type, 0, nil, nil)
	nb.Image = b.Image
	return nb
}

// imageText stands for an image in plain text.
func (b *Block) imageText() string {
	if b.Image != nil && b.Image.Alt != "" {
		return b.Image.Alt
	}
	return "[Image]"
}

func newBlock(typ string, indent int, text []rune, styles []Style) *Block {
	if styles == nil {
		styles = make([]Style, len(text))
	}
	return &Block{Type: typ, Indent: indent, Text: text, Styles: styles, Ver: nextVer()}
}

func (b *Block) touch() { b.Ver = nextVer() }

func (b *Block) Len() int { return len(b.Text) }

// splice returns text/styles with [from, to) replaced.
func splice(text []rune, styles []Style, from, to int, insText []rune, insStyles []Style) ([]rune, []Style) {
	nt := make([]rune, 0, len(text)-(to-from)+len(insText))
	nt = append(nt, text[:from]...)
	nt = append(nt, insText...)
	nt = append(nt, text[to:]...)
	ns := make([]Style, 0, len(nt))
	ns = append(ns, styles[:from]...)
	ns = append(ns, insStyles...)
	ns = append(ns, styles[to:]...)
	return nt, ns
}

func repeatStyle(s Style, n int) []Style {
	out := make([]Style, n)
	for i := range out {
		out[i] = s
	}
	return out
}

// Pos is a caret position: block index and rune offset in it.
type Pos struct{ B, O int }

func (p Pos) Less(q Pos) bool { return p.B < q.B || p.B == q.B && p.O < q.O }

type snapshot struct {
	blocks        []Block
	anchor, caret Pos
}

// Doc is a note body being edited.
type Doc struct {
	Blocks        []*Block
	Anchor, Caret Pos
	// Typing is the formatting for the next typed characters, set by the
	// toolbar with no selection. Cleared when the caret moves.
	Typing *Style
	// Rev counts content changes; the saver watches it.
	Rev int

	undo, redo []snapshot
	lastKind   string
	lastAt     time.Time
	lastCaret  Pos
	Now        func() time.Time
}

// New loads blocks from the server.
func New(src []api.Block) *Doc {
	d := &Doc{Now: time.Now}
	d.Blocks = FromAPI(src)
	d.normalize()
	return d
}

// Load replaces the content (a fresh copy from the server), clearing history.
func (d *Doc) Load(src []api.Block) {
	d.Blocks = FromAPI(src)
	d.Anchor, d.Caret = Pos{}, Pos{}
	d.Typing = nil
	d.undo, d.redo = nil, nil
	d.lastKind = ""
	d.normalize()
	d.fixCaret()
}

// ---- conversion ----

// FromAPI converts wire blocks; span offsets are UTF-16 units.
func FromAPI(src []api.Block) []*Block {
	out := make([]*Block, 0, len(src)+1)
	for _, b := range src {
		typ := b.Type
		if !validType(typ) {
			typ = P
		}
		if typ == HR {
			out = append(out, newBlock(HR, 0, nil, nil))
			continue
		}
		if typ == Image {
			nb := newBlock(Image, 0, nil, nil)
			nb.Image = &ImageRef{ID: b.ImageID, Alt: b.Alt, W: b.Width, H: b.Height}
			out = append(out, nb)
			continue
		}
		text := []rune(b.Text)
		// UTF-16 offset -> rune index.
		u16 := make([]int, 0, len(text)+1)
		for i, r := range text {
			u16 = append(u16, i)
			if utf16.RuneLen(r) == 2 {
				u16 = append(u16, i+1) // inside a surrogate pair: round up
			}
		}
		u16 = append(u16, len(text))
		at := func(o int) int {
			if o <= 0 {
				return 0
			}
			if o >= len(u16) {
				return len(text)
			}
			return u16[o]
		}
		styles := make([]Style, len(text))
		if typ != Code {
			for _, sp := range b.Spans {
				for k := at(sp.Start); k < at(sp.End) && k < len(text); k++ {
					o := styles[k]
					s := Style{B: o.B || sp.Bold, I: o.I || sp.Italic, U: o.U || sp.Underline, S: o.S || sp.Strike,
						Code: o.Code || sp.Code, Mark: o.Mark || sp.Mark, Spoiler: o.Spoiler || sp.Spoiler, Href: o.Href, Size: o.Size}
					if sp.Href != "" {
						s.Href = sp.Href
					}
					if sp.Size > 0 {
						s.Size = sp.Size
					}
					styles[k] = s
				}
			}
		}
		indent := 0
		if IsList(typ) {
			indent = min(max(b.Indent, 0), maxIndent)
		}
		out = append(out, newBlock(typ, indent, text, styles))
	}
	return out
}

// ToAPI converts back to wire blocks.
func ToAPI(blocks []*Block) []api.Block {
	out := make([]api.Block, 0, len(blocks))
	for _, b := range blocks {
		if b.Type == HR {
			out = append(out, api.Block{Type: HR})
			continue
		}
		if b.Type == Image {
			if r := b.Image; r != nil {
				out = append(out, api.Block{Type: Image, ImageID: r.ID, Alt: r.Alt, Width: r.W, Height: r.H})
			}
			continue
		}
		ab := api.Block{Type: b.Type, Text: string(b.Text)}
		if IsList(b.Type) {
			ab.Indent = b.Indent
		}
		if b.Type != Code {
			ab.Spans = spans(b.Text, b.Styles)
		}
		out = append(out, ab)
	}
	return out
}

func spans(text []rune, styles []Style) []api.Span {
	var out []api.Span
	off := make([]int, len(text)+1) // rune index -> UTF-16 offset
	for i, r := range text {
		off[i+1] = off[i] + utf16.RuneLen(r)
	}
	for k := 0; k < len(styles); {
		st := styles[k]
		e := k + 1
		for e < len(styles) && styles[e] == st {
			e++
		}
		if !st.Zero() {
			out = append(out, api.Span{Start: off[k], End: off[e], Bold: st.B, Italic: st.I, Underline: st.U,
				Strike: st.S, Code: st.Code, Mark: st.Mark, Spoiler: st.Spoiler, Href: st.Href, Size: st.Size})
		}
		k = e
	}
	return out
}

// Snapshot is the content as wire blocks, for saving.
func (d *Doc) Snapshot() []api.Block { return ToAPI(d.Blocks) }

// PlainText is the whole body as text, blocks on their own lines.
func (d *Doc) PlainText() string {
	var sb strings.Builder
	for i, b := range d.Blocks {
		if i > 0 {
			sb.WriteByte('\n')
		}
		if b.Type == Image {
			sb.WriteString(b.imageText())
		}
		sb.WriteString(string(b.Text))
	}
	return sb.String()
}

// ---- invariants ----

// normalize keeps at least one block, and a text block after a final rule or image.
func (d *Doc) normalize() {
	if len(d.Blocks) == 0 || d.Blocks[len(d.Blocks)-1].Atomic() {
		d.Blocks = append(d.Blocks, newBlock(P, 0, nil, nil))
	}
	d.clampIndents()
}

// clampIndents applies the server's rule: a list item nests at most one
// level below the block before it, 0 after a non-list block.
func (d *Doc) clampIndents() {
	var prev *Block
	for _, b := range d.Blocks {
		limit := 0
		if prev != nil && IsList(prev.Type) {
			limit = prev.Indent + 1
		}
		n := 0
		if IsList(b.Type) {
			n = min(max(b.Indent, 0), min(limit, maxIndent))
		}
		if n != b.Indent {
			b.Indent = n
			b.touch()
		}
		prev = b
	}
}

func (d *Doc) clamp(p Pos) Pos {
	p.B = min(max(p.B, 0), len(d.Blocks)-1)
	p.O = min(max(p.O, 0), d.Blocks[p.B].Len())
	return p
}

// fixCaret keeps the caret out of rules and images (they hold no text).
func (d *Doc) fixCaret() {
	d.Anchor = d.clamp(d.Anchor)
	d.Caret = d.clamp(d.Caret)
	if !d.Blocks[d.Caret.B].Atomic() {
		return
	}
	collapsed := d.Anchor == d.Caret
	if i := d.nextText(d.Caret.B); i >= 0 {
		d.Caret = Pos{i, 0}
	} else if i := d.prevText(d.Caret.B); i >= 0 {
		d.Caret = Pos{i, d.Blocks[i].Len()}
	}
	if collapsed {
		d.Anchor = d.Caret
	}
}

func (d *Doc) nextText(i int) int {
	for k := i + 1; k < len(d.Blocks); k++ {
		if !d.Blocks[k].Atomic() {
			return k
		}
	}
	return -1
}

func (d *Doc) prevText(i int) int {
	for k := i - 1; k >= 0; k-- {
		if !d.Blocks[k].Atomic() {
			return k
		}
	}
	return -1
}

// ---- history ----

func (d *Doc) capture() snapshot {
	s := snapshot{blocks: make([]Block, len(d.Blocks)), anchor: d.Anchor, caret: d.Caret}
	for i, b := range d.Blocks {
		s.blocks[i] = *b
	}
	return s
}

func (d *Doc) restore(s snapshot) {
	d.Blocks = make([]*Block, len(s.blocks))
	for i := range s.blocks {
		b := s.blocks[i]
		d.Blocks[i] = &b
	}
	d.Anchor, d.Caret = s.anchor, s.caret
	d.Typing = nil
	d.fixCaret()
}

// begin records an undo step before an edit of the given kind. Runs of
// typing (or of deleting) with the caret where the last one left it are one
// step, until a pause.
func (d *Doc) begin(kind string) {
	now := d.Now()
	coalesce := (kind == "type" || kind == "delete") && kind == d.lastKind &&
		d.Anchor == d.Caret && d.Caret == d.lastCaret && now.Sub(d.lastAt) < 1500*time.Millisecond
	if !coalesce {
		d.undo = append(d.undo, d.capture())
		if len(d.undo) > 300 {
			d.undo = slices.Delete(d.undo, 0, len(d.undo)-300)
		}
	}
	d.redo = nil
	d.lastKind = kind
	d.lastAt = now
}

// changed finishes an edit.
func (d *Doc) changed() {
	d.normalize()
	d.fixCaret()
	d.lastCaret = d.Caret
	d.Rev++
}

// breakHistory makes the next edit its own undo step.
func (d *Doc) breakHistory() { d.lastKind = "" }

func (d *Doc) CanUndo() bool { return len(d.undo) > 0 }
func (d *Doc) CanRedo() bool { return len(d.redo) > 0 }

func (d *Doc) Undo() bool {
	if len(d.undo) == 0 {
		return false
	}
	d.redo = append(d.redo, d.capture())
	s := d.undo[len(d.undo)-1]
	d.undo = d.undo[:len(d.undo)-1]
	d.restore(s)
	d.lastKind = ""
	d.Rev++
	return true
}

func (d *Doc) Redo() bool {
	if len(d.redo) == 0 {
		return false
	}
	d.undo = append(d.undo, d.capture())
	s := d.redo[len(d.redo)-1]
	d.redo = d.redo[:len(d.redo)-1]
	d.restore(s)
	d.lastKind = ""
	d.Rev++
	return true
}
