package doc

import (
	"slices"
	"strings"
	"unicode"

	"github.com/go-text/typesetting/segmenter"
)

// ---- selection ----

// Sel is the selection, start before end.
func (d *Doc) Sel() (Pos, Pos) {
	if d.Caret.Less(d.Anchor) {
		return d.Caret, d.Anchor
	}
	return d.Anchor, d.Caret
}

func (d *Doc) HasSel() bool { return d.Anchor != d.Caret }

// SetCaret moves the caret; extend keeps the anchor (shift-click, drag).
func (d *Doc) SetCaret(p Pos, extend bool) {
	p = d.clamp(p)
	if p != d.Caret || !extend && d.Anchor != p {
		d.Typing = nil
	}
	d.Caret = p
	if !extend {
		d.Anchor = p
	}
	d.breakHistory()
}

// Select sets anchor and caret.
func (d *Doc) Select(anchor, caret Pos) {
	d.Anchor, d.Caret = d.clamp(anchor), d.clamp(caret)
	d.Typing = nil
	d.breakHistory()
}

func (d *Doc) SelectAll() {
	last := len(d.Blocks) - 1
	d.Select(Pos{}, Pos{last, d.Blocks[last].Len()})
}

// ---- graphemes & words ----

var seg segmenter.Segmenter

// graphemeStops lists the offsets where the caret may stand in text.
func graphemeStops(text []rune) []int {
	stops := []int{0}
	if len(text) == 0 {
		return stops
	}
	seg.Init(text)
	it := seg.GraphemeIterator()
	for it.Next() {
		g := it.Grapheme()
		stops = append(stops, g.Offset+len(g.Text))
	}
	if stops[len(stops)-1] != len(text) {
		stops = append(stops, len(text))
	}
	return stops
}

func prevStop(text []rune, o int) int {
	stops := graphemeStops(text)
	for i := len(stops) - 1; i >= 0; i-- {
		if stops[i] < o {
			return stops[i]
		}
	}
	return 0
}

func nextStop(text []rune, o int) int {
	for _, s := range graphemeStops(text) {
		if s > o {
			return s
		}
	}
	return len(text)
}

func isWord(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || unicode.Is(unicode.Mn, r)
}

type class int

func classOf(r rune) class {
	switch {
	case isWord(r):
		return 1
	case unicode.IsSpace(r):
		return 0
	default:
		return 2
	}
}

// wordLeft: start of the word before o (skipping spaces first).
func wordLeft(text []rune, o int) int {
	for o > 0 && classOf(text[o-1]) == 0 {
		o--
	}
	if o == 0 {
		return 0
	}
	c := classOf(text[o-1])
	for o > 0 && classOf(text[o-1]) == c {
		o--
	}
	return o
}

// wordRight: end of the word after o (skipping spaces first).
func wordRight(text []rune, o int) int {
	for o < len(text) && classOf(text[o]) == 0 {
		o++
	}
	if o == len(text) {
		return o
	}
	c := classOf(text[o])
	for o < len(text) && classOf(text[o]) == c {
		o++
	}
	return o
}

// WordAt is the word (or run of spaces / punctuation) around offset o.
func WordAt(text []rune, o int) (int, int) {
	if len(text) == 0 {
		return 0, 0
	}
	at := min(o, len(text)-1)
	if o == len(text) || o > 0 && classOf(text[at]) == 0 && classOf(text[o-1]) != 0 {
		at = o - 1 // just after a word: take that word
	}
	c := classOf(text[at])
	s, e := at, at+1
	for s > 0 && classOf(text[s-1]) == c {
		s--
	}
	for e < len(text) && classOf(text[e]) == c {
		e++
	}
	return s, e
}

// ---- caret movement ----

func (d *Doc) Left(extend bool) {
	if d.HasSel() && !extend {
		s, _ := d.Sel()
		if d.Blocks[s.B].Atomic() {
			if i := d.prevText(s.B); i >= 0 {
				s = Pos{i, d.Blocks[i].Len()}
			} else {
				s = Pos{d.nextText(s.B), 0} // the last block always holds text
			}
		}
		d.SetCaret(s, false)
		return
	}
	c := d.Caret
	if c.O > 0 {
		c.O = prevStop(d.Blocks[c.B].Text, c.O)
	} else if i := d.prevText(c.B); i >= 0 {
		c = Pos{i, d.Blocks[i].Len()}
	}
	d.SetCaret(c, extend)
}

func (d *Doc) Right(extend bool) {
	if d.HasSel() && !extend {
		_, e := d.Sel()
		if d.Blocks[e.B].Atomic() {
			e = Pos{d.nextText(e.B), 0}
		}
		d.SetCaret(e, false)
		return
	}
	c := d.Caret
	if c.O < d.Blocks[c.B].Len() {
		c.O = nextStop(d.Blocks[c.B].Text, c.O)
	} else if i := d.nextText(c.B); i >= 0 {
		c = Pos{i, 0}
	}
	d.SetCaret(c, extend)
}

func (d *Doc) WordLeft(extend bool) {
	c := d.Caret
	if c.O > 0 {
		c.O = wordLeft(d.Blocks[c.B].Text, c.O)
	} else if i := d.prevText(c.B); i >= 0 {
		c = Pos{i, d.Blocks[i].Len()}
	}
	d.SetCaret(c, extend)
}

func (d *Doc) WordRight(extend bool) {
	c := d.Caret
	if c.O < d.Blocks[c.B].Len() {
		c.O = wordRight(d.Blocks[c.B].Text, c.O)
	} else if i := d.nextText(c.B); i >= 0 {
		c = Pos{i, 0}
	}
	d.SetCaret(c, extend)
}

func (d *Doc) DocStart(extend bool) {
	p := Pos{}
	if d.Blocks[0].Atomic() {
		p = Pos{max(d.nextText(0), 0), 0}
	}
	d.SetCaret(p, extend)
}

func (d *Doc) DocEnd(extend bool) {
	last := len(d.Blocks) - 1
	d.SetCaret(Pos{last, d.Blocks[last].Len()}, extend)
}

// SelectWord selects the word around p (double-click).
func (d *Doc) SelectWord(p Pos) {
	p = d.clamp(p)
	s, e := WordAt(d.Blocks[p.B].Text, p.O)
	d.Select(Pos{p.B, s}, Pos{p.B, e})
}

// SelectBlock selects the whole paragraph around p (triple-click).
func (d *Doc) SelectBlock(p Pos) {
	p = d.clamp(p)
	d.Select(Pos{p.B, 0}, Pos{p.B, d.Blocks[p.B].Len()})
}

// ---- editing primitives ----

// deleteRange removes [s, e); the caret ends at s.
func (d *Doc) deleteRange(s, e Pos) {
	if s == e {
		return
	}
	sb, eb := d.Blocks[s.B], d.Blocks[e.B]
	if s.B == e.B {
		sb.Text, sb.Styles = splice(sb.Text, sb.Styles, s.O, e.O, nil, nil)
		sb.touch()
	} else {
		typ, ind := sb.Type, sb.Indent
		var img *ImageRef
		if sb.Atomic() {
			typ, ind, img = eb.Type, eb.Indent, eb.Image
		}
		text := append(append([]rune{}, sb.Text[:s.O]...), eb.Text[e.O:]...)
		styles := append(append([]Style{}, sb.Styles[:s.O]...), eb.Styles[e.O:]...)
		if typ == Code {
			styles = make([]Style, len(text))
		}
		nb := newBlock(typ, ind, text, styles)
		nb.Image = img
		blocks := append([]*Block{}, d.Blocks[:s.B]...)
		blocks = append(blocks, nb)
		d.Blocks = append(blocks, d.Blocks[e.B+1:]...)
	}
	d.Anchor, d.Caret = s, s
}

func (d *Doc) deleteSel() bool {
	if !d.HasSel() {
		return false
	}
	s, e := d.Sel()
	d.deleteRange(s, e)
	return true
}

// insertStyle is the formatting for text typed at offset at of b: the
// toolbar's pending style, else the previous character's. Typing right
// after a link doesn't extend it.
func (d *Doc) insertStyle(b *Block, at int) Style {
	if b.Type == Code {
		return Style{}
	}
	if d.Typing != nil {
		return *d.Typing
	}
	var prev Style
	switch {
	case at > 0:
		prev = b.Styles[at-1]
	case at < len(b.Styles):
		prev = b.Styles[at]
	}
	if prev.Href != "" && (at >= len(b.Styles) || b.Styles[at].Href != prev.Href) {
		prev.Href = ""
	}
	return prev
}

// continueType is the type of a block split off b by Enter or a newline.
func continueType(t string) string {
	switch t {
	case Bullet, Number, Quote:
		return t
	}
	return P
}

// insertPlain inserts s at the (collapsed) caret. Newlines split blocks,
// except in code blocks.
func (d *Doc) insertPlain(s string, style Style) {
	c := d.Caret
	b := d.Blocks[c.B]
	if b.Atomic() {
		nb := newBlock(P, 0, nil, nil)
		d.Blocks = append(d.Blocks[:c.B+1], append([]*Block{nb}, d.Blocks[c.B+1:]...)...)
		c = Pos{c.B + 1, 0}
		b = nb
	}
	if b.Type == Code {
		style = Style{}
		r := []rune(s)
		b.Text, b.Styles = splice(b.Text, b.Styles, c.O, c.O, r, repeatStyle(style, len(r)))
		b.touch()
		c.O += len(r)
		d.Anchor, d.Caret = c, c
		return
	}
	parts := strings.Split(s, "\n")
	if len(parts) == 1 {
		r := []rune(s)
		b.Text, b.Styles = splice(b.Text, b.Styles, c.O, c.O, r, repeatStyle(style, len(r)))
		b.touch()
		c.O += len(r)
		d.Anchor, d.Caret = c, c
		return
	}
	tailText := append([]rune{}, b.Text[c.O:]...)
	tailStyles := append([]Style{}, b.Styles[c.O:]...)
	first := []rune(parts[0])
	b.Text = append(append([]rune{}, b.Text[:c.O]...), first...)
	b.Styles = append(append([]Style{}, b.Styles[:c.O]...), repeatStyle(style, len(first))...)
	b.touch()
	next := continueType(b.Type)
	indent := 0
	if IsList(next) {
		indent = b.Indent
	}
	var add []*Block
	for i, p := range parts[1:] {
		r := []rune(p)
		st := repeatStyle(style, len(r))
		caretO := len(r)
		if i == len(parts)-2 {
			r = append(r, tailText...)
			st = append(st, tailStyles...)
		}
		nb := newBlock(next, indent, r, st)
		add = append(add, nb)
		c = Pos{d.indexOf(b) + len(add), caretO}
	}
	at := d.indexOf(b) + 1
	d.Blocks = append(d.Blocks[:at], append(add, d.Blocks[at:]...)...)
	d.Anchor, d.Caret = c, c
}

func (d *Doc) indexOf(b *Block) int {
	for i, x := range d.Blocks {
		if x == b {
			return i
		}
	}
	return -1
}

// ---- typing ----

// Insert types or pastes plain text over the selection.
func (d *Doc) Insert(s string) {
	if s == "" && !d.HasSel() {
		return
	}
	s = strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\r", "\n")
	kind := "type"
	if strings.Contains(s, "\n") || len([]rune(s)) > 1 {
		kind = "paste"
	}
	d.begin(kind)
	d.deleteSel()
	c := d.Caret
	b := d.Blocks[c.B]
	style := d.insertStyle(b, c.O)
	d.insertPlain(s, style)
	d.changed()
	if kind == "type" {
		d.shortcut(s)
	}
}

// shortcut applies Markdown-like shortcuts typed at the start of a
// paragraph: "# ", "## ", "### ", "- ", "* ", "1. ", "> ", and "```".
// It is its own undo step, so Undo brings the typed characters back.
func (d *Doc) shortcut(typed string) {
	c := d.Caret
	b := d.Blocks[c.B]
	if b.Type != P {
		return
	}
	head := string(b.Text[:c.O])
	if typed == "`" && string(b.Text) == "```" {
		d.begin("shortcut")
		b.Type = Code
		b.Text, b.Styles = nil, nil
		b.touch()
		d.Anchor, d.Caret = Pos{c.B, 0}, Pos{c.B, 0}
		d.changed()
		d.breakHistory()
		return
	}
	if typed != " " {
		return
	}
	var typ string
	switch head {
	case "# ":
		typ = H1
	case "## ":
		typ = H2
	case "### ":
		typ = H3
	case "- ", "* ":
		typ = Bullet
	case "1. ":
		typ = Number
	case "> ":
		typ = Quote
	default:
		return
	}
	d.begin("shortcut")
	b.Type = typ
	b.Indent = 0
	b.Text, b.Styles = splice(b.Text, b.Styles, 0, c.O, nil, nil)
	b.touch()
	d.Anchor, d.Caret = Pos{c.B, 0}, Pos{c.B, 0}
	d.changed()
	d.breakHistory()
}

// SoftBreak inserts a line break inside the block (Shift+Enter).
func (d *Doc) SoftBreak() {
	d.begin("enter")
	d.deleteSel()
	c := d.Caret
	b := d.Blocks[c.B]
	if b.Atomic() {
		d.changed()
		return
	}
	st := d.insertStyle(b, c.O)
	b.Text, b.Styles = splice(b.Text, b.Styles, c.O, c.O, []rune{'\n'}, []Style{st})
	b.touch()
	c.O++
	d.Anchor, d.Caret = c, c
	d.changed()
}

// Enter splits the block at the caret, with the editor's rules for lists,
// quotes, headings, code and "---".
func (d *Doc) Enter() {
	d.begin("enter")
	d.deleteSel()
	c := d.Caret
	b := d.Blocks[c.B]
	defer d.changed()
	d.Typing = nil
	switch {
	case b.Type == Code:
		if c.O == b.Len() && b.Len() > 0 && b.Text[b.Len()-1] == '\n' {
			// Enter on an empty last line leaves the code block.
			b.Text, b.Styles = b.Text[:b.Len()-1:b.Len()-1], b.Styles[:b.Len()-1:b.Len()-1]
			b.touch()
			d.insertBlockAfter(c.B, newBlock(P, 0, nil, nil))
			return
		}
		b.Text, b.Styles = splice(b.Text, b.Styles, c.O, c.O, []rune{'\n'}, []Style{{}})
		b.touch()
		d.Anchor, d.Caret = Pos{c.B, c.O + 1}, Pos{c.B, c.O + 1}
		return
	case b.Len() == 0 && (IsList(b.Type) || b.Type == Quote):
		// Enter in an empty list item or quote leaves it.
		if IsList(b.Type) && b.Indent > 0 {
			b.Indent--
		} else {
			b.Type, b.Indent = P, 0
		}
		b.touch()
		return
	case b.Type == P && string(b.Text[:c.O]) == "---" && c.O == b.Len():
		b.Type, b.Text, b.Styles = HR, nil, nil
		b.touch()
		if c.B+1 < len(d.Blocks) && !d.Blocks[c.B+1].Atomic() {
			d.Anchor, d.Caret = Pos{c.B + 1, 0}, Pos{c.B + 1, 0}
			return
		}
		d.insertBlockAfter(c.B, newBlock(P, 0, nil, nil))
		return
	}
	headText := b.Text[:c.O:c.O]
	headStyles := b.Styles[:c.O:c.O]
	tailText := append([]rune{}, b.Text[c.O:]...)
	tailStyles := append([]Style{}, b.Styles[c.O:]...)
	next := continueType(b.Type)
	if IsHeading(b.Type) && c.O == 0 && b.Len() > 0 {
		// Enter at the start of a heading pushes the heading down.
		next = b.Type
		b.Type = P
	}
	indent := 0
	if IsList(next) {
		indent = b.Indent
	}
	b.Text, b.Styles = headText, headStyles
	b.touch()
	d.insertBlockAfter(c.B, newBlock(next, indent, tailText, tailStyles))
}

func (d *Doc) insertBlockAfter(i int, nb *Block) {
	d.Blocks = append(d.Blocks[:i+1], append([]*Block{nb}, d.Blocks[i+1:]...)...)
	d.Anchor, d.Caret = Pos{i + 1, 0}, Pos{i + 1, 0}
}

// Backspace deletes the selection or the character before the caret. At
// the start of a block it outdents, then turns the block into a paragraph,
// then joins it to the one above.
func (d *Doc) Backspace() {
	if d.HasSel() {
		d.begin("cut")
		d.deleteSel()
		d.changed()
		return
	}
	c := d.Caret
	b := d.Blocks[c.B]
	if c.O > 0 {
		d.begin("delete")
		p := prevStop(b.Text, c.O)
		d.deleteRange(Pos{c.B, p}, c)
		d.changed()
		return
	}
	switch {
	case IsList(b.Type) && b.Indent > 0:
		d.begin("block")
		b.Indent--
		b.touch()
	case b.Type != P:
		d.begin("block")
		b.Type, b.Indent = P, 0
		b.touch()
	case c.B > 0:
		d.begin("block")
		prev := d.Blocks[c.B-1]
		if prev.Atomic() {
			d.Blocks = append(d.Blocks[:c.B-1], d.Blocks[c.B:]...)
			d.Anchor, d.Caret = Pos{c.B - 1, 0}, Pos{c.B - 1, 0}
		} else {
			d.deleteRange(Pos{c.B - 1, prev.Len()}, c)
		}
	default:
		return
	}
	d.Typing = nil
	d.changed()
}

// Delete deletes the selection or the character after the caret; at the end
// of a block it pulls the next block up.
func (d *Doc) Delete() {
	if d.HasSel() {
		d.begin("cut")
		d.deleteSel()
		d.changed()
		return
	}
	c := d.Caret
	b := d.Blocks[c.B]
	if c.O < b.Len() {
		d.begin("delete")
		d.deleteRange(c, Pos{c.B, nextStop(b.Text, c.O)})
		d.changed()
		return
	}
	if c.B+1 >= len(d.Blocks) {
		return
	}
	d.begin("block")
	if d.Blocks[c.B+1].Atomic() {
		d.Blocks = append(d.Blocks[:c.B+1], d.Blocks[c.B+2:]...)
	} else {
		d.deleteRange(c, Pos{c.B + 1, 0})
	}
	d.changed()
}

// DeleteWord deletes to the previous (dir < 0) or next word boundary.
func (d *Doc) DeleteWord(dir int) {
	if d.HasSel() {
		d.Backspace()
		return
	}
	c := d.Caret
	b := d.Blocks[c.B]
	if dir < 0 && c.O == 0 {
		d.Backspace()
		return
	}
	if dir > 0 && c.O == b.Len() {
		d.Delete()
		return
	}
	d.begin("word")
	if dir < 0 {
		d.deleteRange(Pos{c.B, wordLeft(b.Text, c.O)}, c)
	} else {
		d.deleteRange(c, Pos{c.B, wordRight(b.Text, c.O)})
	}
	d.changed()
}

// ---- formatting ----

// eachSelected calls f for every selected character range of text blocks
// (code blocks excluded: they have no inline formatting).
func (d *Doc) eachSelected(f func(b *Block, s, e int)) {
	s, e := d.Sel()
	for i := s.B; i <= e.B; i++ {
		b := d.Blocks[i]
		if b.Atomic() || b.Type == Code {
			continue
		}
		from, to := 0, b.Len()
		if i == s.B {
			from = s.O
		}
		if i == e.B {
			to = e.O
		}
		if from < to {
			f(b, from, to)
		}
	}
}

// styleAtCaret is the formatting typing would use.
func (d *Doc) styleAtCaret() Style {
	if d.Typing != nil {
		return *d.Typing
	}
	b := d.Blocks[d.Caret.B]
	if d.Caret.O > 0 && b.Type != Code {
		return b.Styles[d.Caret.O-1]
	}
	return Style{}
}

// AttrActive: every selected character has a (or, with no selection, typing would).
func (d *Doc) AttrActive(a Attr) bool {
	if !d.HasSel() {
		return d.styleAtCaret().Has(a)
	}
	any, all := false, true
	d.eachSelected(func(b *Block, s, e int) {
		for k := s; k < e; k++ {
			any = true
			if !b.Styles[k].Has(a) {
				all = false
			}
		}
	})
	return any && all
}

// ToggleAttr turns a on or off for the selection, or for what is typed next.
func (d *Doc) ToggleAttr(a Attr) {
	if b := d.Blocks[d.Caret.B]; !d.HasSel() {
		if b.Type == Code || b.Atomic() {
			return
		}
		st := d.styleAtCaret()
		st = st.With(a, !st.Has(a))
		d.Typing = &st
		return
	}
	on := !d.AttrActive(a)
	d.begin("format")
	d.eachSelected(func(b *Block, s, e int) {
		ns := append([]Style{}, b.Styles...)
		for k := s; k < e; k++ {
			ns[k] = ns[k].With(a, on)
		}
		b.Styles = ns
		b.touch()
	})
	d.changed()
}

// SizeAtCaret is the explicit font size (px) at the caret or selection
// start; 0 = the block's default.
func (d *Doc) SizeAtCaret() int {
	if !d.HasSel() {
		return d.styleAtCaret().Size
	}
	s, _ := d.Sel()
	b := d.Blocks[s.B]
	if b.Len() == 0 || b.Type == Code || b.Atomic() {
		return 0
	}
	return b.Styles[min(s.O, b.Len()-1)].Size
}

// SetSize sets the font size (px, 0 = default) of the selection, or of
// what is typed next.
func (d *Doc) SetSize(px int) {
	if px != 0 {
		px = max(10, min(72, px))
	}
	if !d.HasSel() {
		if b := d.Blocks[d.Caret.B]; b.Type == Code || b.Atomic() {
			return
		}
		st := d.styleAtCaret()
		st.Size = px
		d.Typing = &st
		return
	}
	d.begin("format")
	d.eachSelected(func(b *Block, s, e int) {
		ns := append([]Style{}, b.Styles...)
		for k := s; k < e; k++ {
			ns[k].Size = px
		}
		b.Styles = ns
		b.touch()
	})
	d.changed()
}

// LinkAtCaret is the link under the caret or selection start, if any.
func (d *Doc) LinkAtCaret() string {
	s, _ := d.Sel()
	b := d.Blocks[s.B]
	if b.Type == Code || b.Atomic() || b.Len() == 0 {
		return ""
	}
	k := min(s.O, b.Len()-1)
	if !d.HasSel() && s.O > 0 {
		k = s.O - 1
	}
	return b.Styles[k].Href
}

// SetLink links (or with href "", unlinks) the selection. With no
// selection it applies to the link or word under the caret.
func (d *Doc) SetLink(href string) {
	if !d.HasSel() {
		c := d.Caret
		b := d.Blocks[c.B]
		if b.Len() == 0 || b.Type == Code || b.Atomic() {
			return
		}
		cur := d.LinkAtCaret()
		var s, e int
		if cur != "" {
			k := min(c.O, b.Len()-1)
			if c.O > 0 {
				k = c.O - 1
			}
			s, e = k, k+1
			for s > 0 && b.Styles[s-1].Href == cur {
				s--
			}
			for e < b.Len() && b.Styles[e].Href == cur {
				e++
			}
		} else {
			s, e = WordAt(b.Text, c.O)
			if s == e || classOf(b.Text[s]) == 0 {
				return
			}
		}
		d.Anchor, d.Caret = Pos{c.B, s}, Pos{c.B, e}
	}
	d.begin("format")
	d.eachSelected(func(b *Block, s, e int) {
		ns := append([]Style{}, b.Styles...)
		for k := s; k < e; k++ {
			ns[k].Href = href
		}
		b.Styles = ns
		b.touch()
	})
	d.changed()
}

// BlockType is the type shared by every selected block, or "".
func (d *Doc) BlockType() string {
	s, e := d.Sel()
	t := ""
	for i := s.B; i <= e.B; i++ {
		bt := d.Blocks[i].Type
		if d.Blocks[i].Atomic() {
			continue
		}
		if t == "" {
			t = bt
		} else if t != bt {
			return ""
		}
	}
	return t
}

// ToggleType makes the selected blocks t, or paragraphs if they all are t.
func (d *Doc) ToggleType(t string) {
	next := t
	if d.BlockType() == t {
		next = P
	}
	s, e := d.Sel()
	d.begin("block")
	for i := s.B; i <= e.B; i++ {
		b := d.Blocks[i]
		if b.Atomic() {
			continue
		}
		if next == Code {
			b.Styles = make([]Style, b.Len()) // code has no inline formatting
		}
		if !IsList(next) {
			b.Indent = 0
		}
		b.Type = next
		b.touch()
	}
	d.Typing = nil
	d.changed()
}

// CanIndent: the selection touches a list item.
func (d *Doc) CanIndent() bool {
	s, e := d.Sel()
	for i := s.B; i <= e.B; i++ {
		if IsList(d.Blocks[i].Type) {
			return true
		}
	}
	return false
}

// Indent nests (delta 1) or un-nests (-1) the selected list items.
func (d *Doc) Indent(delta int) bool {
	if !d.CanIndent() {
		return false
	}
	s, e := d.Sel()
	d.begin("block")
	changed := false
	for i := s.B; i <= e.B; i++ {
		b := d.Blocks[i]
		if !IsList(b.Type) {
			continue
		}
		limit := 0
		if i > 0 && IsList(d.Blocks[i-1].Type) {
			limit = d.Blocks[i-1].Indent + 1
		}
		n := min(max(b.Indent+delta, 0), min(limit, maxIndent))
		if n != b.Indent {
			b.Indent = n
			b.touch()
			changed = true
		}
	}
	d.changed()
	return changed
}

// Ordinal is the number shown for the numbered item at i.
func (d *Doc) Ordinal(i int) int {
	b := d.Blocks[i]
	n := 1
	for k := i - 1; k >= 0; k-- {
		o := d.Blocks[k]
		if !IsList(o.Type) || o.Indent < b.Indent {
			break
		}
		if o.Indent == b.Indent {
			if o.Type != Number {
				break
			}
			n++
		}
	}
	return n
}

// ---- clipboard ----

// SelectedText is the selection as plain text, one block per line.
func (d *Doc) SelectedText() string {
	s, e := d.Sel()
	var sb strings.Builder
	for i := s.B; i <= e.B; i++ {
		b := d.Blocks[i]
		from, to := 0, b.Len()
		if i == s.B {
			from = s.O
		}
		if i == e.B {
			to = e.O
		}
		if i > s.B {
			sb.WriteByte('\n')
		}
		switch b.Type {
		case HR:
			sb.WriteString("---")
			continue
		case Image:
			if i < e.B || s.B == e.B {
				sb.WriteString(b.imageText())
			}
			continue
		}
		sb.WriteString(string(b.Text[from:to]))
	}
	return sb.String()
}

// Fragment is a copied piece of a note, keeping its formatting.
type Fragment []Block

// SelectedFragment copies the selection with its formatting.
func (d *Doc) SelectedFragment() Fragment {
	s, e := d.Sel()
	var out Fragment
	for i := s.B; i <= e.B; i++ {
		b := *d.Blocks[i]
		from, to := 0, b.Len()
		if i == s.B {
			from = s.O
		}
		if i == e.B {
			to = e.O
		}
		if b.Atomic() && i == e.B && i > s.B {
			break // the selection ends before it
		}
		b.Text = b.Text[from:to:to]
		b.Styles = b.Styles[from:to:to]
		out = append(out, b)
	}
	return out
}

// PasteFragment inserts copied blocks at the caret, keeping their formatting.
func (d *Doc) PasteFragment(f Fragment) {
	if len(f) == 0 {
		return
	}
	if f[0].Image != nil && (len(f) == 1 || len(f) == 2 && !f[1].Atomic() && f[1].Len() == 0) {
		d.InsertImage(*f[0].Image)
		return
	}
	d.begin("paste")
	d.deleteSel()
	c := d.Caret
	b := d.Blocks[c.B]
	if b.Atomic() {
		d.insertPlain("", Style{})
		c = d.Caret
		b = d.Blocks[c.B]
	}
	stylesFor := func(target string, st []Style) []Style {
		if target == Code {
			return make([]Style, len(st))
		}
		return st
	}
	if len(f) == 1 && !f[0].Atomic() {
		fb := f[0]
		b.Text, b.Styles = splice(b.Text, b.Styles, c.O, c.O, fb.Text, stylesFor(b.Type, fb.Styles))
		b.touch()
		c.O += len(fb.Text)
		d.Anchor, d.Caret = c, c
		d.changed()
		return
	}
	tailText := append([]rune{}, b.Text[c.O:]...)
	tailStyles := append([]Style{}, b.Styles[c.O:]...)
	first := f[0]
	if b.Len() == 0 && b.Type == P && !first.Atomic() {
		b.Type, b.Indent = first.Type, first.Indent
	}
	var add []*Block
	if first.Atomic() {
		b.Text, b.Styles = b.Text[:c.O:c.O], b.Styles[:c.O:c.O]
		add = append(add, first.clone())
	} else {
		b.Text = append(append([]rune{}, b.Text[:c.O]...), first.Text...)
		b.Styles = append(append([]Style{}, b.Styles[:c.O]...), stylesFor(b.Type, first.Styles)...)
	}
	b.touch()
	for _, fb := range f[1:] {
		if fb.Atomic() {
			add = append(add, fb.clone())
			continue
		}
		add = append(add, newBlock(fb.Type, fb.Indent, append([]rune{}, fb.Text...), stylesFor(fb.Type, append([]Style{}, fb.Styles...))))
	}
	last := add[len(add)-1]
	caret := last.Len()
	if last.Atomic() {
		last = newBlock(P, 0, nil, nil)
		add = append(add, last)
		caret = 0
	}
	last.Text = append(last.Text, tailText...)
	last.Styles = append(last.Styles, stylesFor(last.Type, tailStyles)...)
	at := c.B + 1
	d.Blocks = append(d.Blocks[:at], append(add, d.Blocks[at:]...)...)
	p := Pos{at + len(add) - 1, caret}
	d.Anchor, d.Caret = p, p
	d.changed()
}

// InsertImage puts an image at the caret, on its own between paragraphs,
// and the caret after it.
func (d *Doc) InsertImage(ref ImageRef) {
	d.begin("paste")
	d.deleteSel()
	c := d.Caret
	b := d.Blocks[c.B]
	img := newBlock(Image, 0, nil, nil)
	img.Image = &ref
	switch {
	case b.Atomic():
		d.Blocks = slices.Insert(d.Blocks, c.B+1, img, newBlock(P, 0, nil, nil))
		c.B++
	case c.O == 0:
		d.Blocks = slices.Insert(d.Blocks, c.B, img)
	default:
		typ, indent := continueType(b.Type), 0
		if IsList(typ) {
			indent = b.Indent
		}
		if b.Type == Code && c.O < b.Len() {
			typ = Code
		}
		tail := newBlock(typ, indent, append([]rune{}, b.Text[c.O:]...), append([]Style{}, b.Styles[c.O:]...))
		b.Text, b.Styles = b.Text[:c.O:c.O], b.Styles[:c.O:c.O]
		b.touch()
		d.Blocks = slices.Insert(d.Blocks, c.B+1, img, tail)
		c.B++
	}
	d.Anchor, d.Caret = Pos{c.B + 1, 0}, Pos{c.B + 1, 0}
	d.Typing = nil
	d.changed()
}

// SelectAtomic selects the rule or image at i, so that Backspace or a cut
// removes just that.
func (d *Doc) SelectAtomic(i int) { d.Select(Pos{i, 0}, Pos{i + 1, 0}) }

// SelectedImage is the index of the image that is all of the selection, or -1.
func (d *Doc) SelectedImage() int {
	s, e := d.Sel()
	if d.Blocks[s.B].Type == Image && e == (Pos{s.B + 1, 0}) {
		return s.B
	}
	return -1
}

// ---- input method support: the body as one flat text, blocks joined by "\n" ----

// Flat is p as an offset into the flat text.
func (d *Doc) Flat(p Pos) int {
	n := 0
	for i := 0; i < p.B && i < len(d.Blocks); i++ {
		n += d.Blocks[i].Len() + 1
	}
	return n + p.O
}

// FlatPos is the position of a flat offset.
func (d *Doc) FlatPos(n int) Pos {
	for i, b := range d.Blocks {
		if n <= b.Len() {
			return Pos{i, max(n, 0)}
		}
		n -= b.Len() + 1
	}
	last := len(d.Blocks) - 1
	return Pos{last, d.Blocks[last].Len()}
}

func (d *Doc) FlatLen() int { return d.Flat(Pos{len(d.Blocks) - 1, d.Blocks[len(d.Blocks)-1].Len()}) }

// FlatText is the flat text between two offsets.
func (d *Doc) FlatText(start, end int) string {
	if end <= start {
		return ""
	}
	s, e := d.FlatPos(start), d.FlatPos(end)
	var sb strings.Builder
	for i := s.B; i <= e.B; i++ {
		b := d.Blocks[i]
		from, to := 0, b.Len()
		if i == s.B {
			from = s.O
		}
		if i == e.B {
			to = e.O
		}
		if i > s.B {
			sb.WriteByte('\n')
		}
		sb.WriteString(string(b.Text[from:to]))
	}
	return sb.String()
}

// ReplaceFlat replaces a flat range with text from an input method.
func (d *Doc) ReplaceFlat(start, end int, text string) {
	if start > end {
		start, end = end, start
	}
	a, c := d.Anchor, d.Caret
	d.Anchor, d.Caret = d.FlatPos(start), d.FlatPos(end)
	if text == "\n" {
		d.Enter()
		return
	}
	if text == "" && start == end {
		d.Anchor, d.Caret = a, c
		return
	}
	typing := d.Typing
	d.Insert(text)
	d.Typing = typing
}
