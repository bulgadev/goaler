package store

import (
	"bytes"
	"fmt"
	"html"
	"sort"
	"strings"
	"unicode/utf16"

	xhtml "golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// Block is one paragraph-level unit of a note, as exchanged with the native
// app. Notes are stored as sanitized HTML; DocBlocks and BlocksHTML convert
// between the two so clients never have to parse browser HTML.
//
// Text uses "\n" for line breaks inside a block. Span offsets count UTF-16
// code units (what Kotlin/Java and JavaScript string indices count), not
// bytes or runes.
type Block struct {
	Type   string `json:"type"`             // p h1 h2 h3 bullet number quote code hr image
	Text   string `json:"text"`             // empty for hr and image
	Indent int    `json:"indent,omitempty"` // list nesting, 0 = top level
	Spans  []Span `json:"spans,omitempty"`  // inline formatting, sorted, non-overlapping

	// Only for images. The size is in pixels, and set by the server on save.
	ImageID string `json:"image_id,omitempty"`
	Alt     string `json:"alt,omitempty"`
	Width   int    `json:"width,omitempty"`
	Height  int    `json:"height,omitempty"`
}

// Span applies inline formatting to Text[Start:End] (UTF-16 offsets).
type Span struct {
	Start     int    `json:"start"`
	End       int    `json:"end"`
	Bold      bool   `json:"b,omitempty"`
	Italic    bool   `json:"i,omitempty"`
	Underline bool   `json:"u,omitempty"`
	Strike    bool   `json:"s,omitempty"`
	Code      bool   `json:"code,omitempty"`
	Mark      bool   `json:"mark,omitempty"`
	Spoiler   bool   `json:"spoiler,omitempty"` // hidden until revealed
	Href      string `json:"href,omitempty"`
	Size      int    `json:"size,omitempty"` // font size in px, 0 = default
}

// BlockTypes lists every valid Block.Type.
var BlockTypes = []string{"p", "h1", "h2", "h3", "bullet", "number", "quote", "code", "hr", "image"}

const (
	maxIndent        = 8
	maxSpansPerBlock = 1000
	maxSpans         = 20000
	maxHrefLen       = 2048
	// MaxDocHTML bounds the HTML BlocksHTML may produce, so a small request
	// can't expand into a huge stored note.
	MaxDocHTML = 4 << 20
)

// ErrDocTooLarge is returned when blocks would render to more than MaxDocHTML.
var ErrDocTooLarge = fmt.Errorf("note too large")

// style is the inline formatting in effect while walking HTML.
type style struct {
	b, i, u, s, code, mark, spoiler bool
	href                            string
	size                            int
}

func (st style) zero() bool { return st == style{} }

func (st style) span(start, end int) Span {
	return Span{Start: start, End: end, Bold: st.b, Italic: st.i, Underline: st.u, Strike: st.s,
		Code: st.code, Mark: st.mark, Spoiler: st.spoiler, Href: st.href, Size: st.size}
}

func (sp Span) style() style {
	return style{b: sp.Bold, i: sp.Italic, u: sp.Underline, s: sp.Strike, code: sp.Code,
		mark: sp.Mark, spoiler: sp.Spoiler, href: sp.Href, size: sp.Size}
}

// ---- HTML -> blocks ----

type blockBuilder struct {
	typ      string
	indent   int
	text     strings.Builder
	n16      int // UTF-16 length of text
	spans    []Span
	implicit bool // started by loose inline content, not by a block element
	touched  bool // anything (even a <br>) was added
}

type converter struct {
	out    []Block
	cur    *blockBuilder
	st     style
	lists  []string // "bullet"/"number" per open list
	quote  int
	inPre  bool
	inItem bool // inside an <li>: nested p/div continue the item
}

// DocBlocks converts stored note HTML into blocks.
func DocBlocks(raw string) []Block {
	if strings.TrimSpace(raw) == "" {
		return []Block{}
	}
	ctx := &xhtml.Node{Type: xhtml.ElementNode, Data: "div", DataAtom: atom.Div}
	nodes, err := xhtml.ParseFragment(strings.NewReader(SanitizeHTML(raw)), ctx)
	if err != nil {
		return []Block{{Type: "p", Text: PlainText(raw)}}
	}
	c := &converter{}
	for _, n := range nodes {
		c.walk(n)
	}
	c.flush()
	if c.out == nil {
		return []Block{}
	}
	return c.out
}

func (c *converter) blockType(tag string) string {
	switch {
	case c.inPre:
		return "code"
	case c.quote > 0 && (tag == "p" || tag == ""):
		return "quote"
	}
	if tag == "" {
		return "p"
	}
	return tag
}

func (c *converter) start(typ string, implicit bool) {
	indent := 0
	if typ == "bullet" || typ == "number" {
		indent = min(max(len(c.lists)-1, 0), maxIndent)
	}
	c.cur = &blockBuilder{typ: typ, indent: indent, implicit: implicit}
}

// flush closes the open block. A wrapper element that only held nested blocks
// (nothing added) leaves no block behind.
func (c *converter) flush() {
	b := c.cur
	c.cur = nil
	if b == nil || !b.touched {
		return
	}
	text := b.text.String()
	if b.typ != "code" {
		// Trailing whitespace and one trailing <br> don't render in a browser.
		text = strings.TrimRight(text, " ")
		text = strings.TrimSuffix(text, "\n")
		text = strings.TrimRight(text, " ")
	}
	// Non-breaking spaces only exist to stop a browser from collapsing
	// spaces; to the app they are plain spaces. Same UTF-16 length.
	text = strings.ReplaceAll(text, "\u00a0", " ")
	n := len16(text)
	var spans []Span
	if b.typ != "code" {
		for _, sp := range b.spans {
			sp.End = min(sp.End, n)
			if sp.Start < sp.End {
				spans = append(spans, sp)
			}
		}
	}
	c.out = append(c.out, Block{Type: b.typ, Text: text, Indent: b.indent, Spans: spans})
}

func (c *converter) ensureBlock() {
	if c.cur != nil {
		return
	}
	if c.inItem && len(c.lists) > 0 && !c.inPre {
		// <li>a<ul>…</ul>tail</li>: the tail stays in the list.
		c.start(c.lists[len(c.lists)-1], false)
		return
	}
	c.start(c.blockType(""), true)
}

func (c *converter) appendText(s string) {
	if !c.inPre {
		s = collapseSpace(s)
		if s == "" {
			return
		}
		if c.cur == nil || c.cur.n16 == 0 || strings.HasSuffix(c.cur.text.String(), " ") || strings.HasSuffix(c.cur.text.String(), "\n") {
			s = strings.TrimLeft(s, " ")
		}
		if s == "" {
			return
		}
	}
	s = strings.ReplaceAll(s, "​", "")
	if s == "" {
		return
	}
	c.ensureBlock()
	b := c.cur
	start := b.n16
	b.text.WriteString(s)
	b.n16 += len16(s)
	b.touched = true
	if c.st.zero() || c.inPre {
		return
	}
	if k := len(b.spans) - 1; k >= 0 && b.spans[k].End == start && b.spans[k].style() == c.st {
		b.spans[k].End = b.n16
		return
	}
	b.spans = append(b.spans, c.st.span(start, b.n16))
}

func (c *converter) lineBreak() {
	if c.cur == nil {
		// A loose <br> between blocks is an empty line.
		c.start(c.blockType(""), true)
		c.cur.touched = true
		c.flush()
		return
	}
	if c.cur.implicit && !c.inPre && c.quote == 0 && !c.inItem {
		c.cur.touched = true
		c.flush()
		return
	}
	c.cur.text.WriteString("\n")
	c.cur.n16++
	c.cur.touched = true
}

func (c *converter) children(n *xhtml.Node) {
	for ch := n.FirstChild; ch != nil; ch = ch.NextSibling {
		c.walk(ch)
	}
}

func (c *converter) withStyle(n *xhtml.Node, f func(*style)) {
	saved := c.st
	f(&c.st)
	c.children(n)
	c.st = saved
}

func (c *converter) walk(n *xhtml.Node) {
	switch n.Type {
	case xhtml.TextNode:
		c.appendText(n.Data)
		return
	case xhtml.ElementNode:
	default:
		c.children(n)
		return
	}

	switch n.DataAtom {
	case atom.Br:
		c.lineBreak()
	case atom.B, atom.Strong:
		c.withStyle(n, func(s *style) { s.b = true })
	case atom.I, atom.Em:
		c.withStyle(n, func(s *style) { s.i = true })
	case atom.U:
		c.withStyle(n, func(s *style) { s.u = true })
	case atom.S, atom.Strike, atom.Del:
		c.withStyle(n, func(s *style) { s.s = true })
	case atom.Code:
		c.withStyle(n, func(s *style) { s.code = true })
	case atom.Mark:
		c.withStyle(n, func(s *style) { s.mark = true })
	case atom.A:
		href := attr(n, "href")
		c.withStyle(n, func(s *style) {
			if href != "" {
				s.href = href
			}
		})
	case atom.Span:
		size := 0
		if m := fontSizeRe.FindStringSubmatch(attr(n, "style")); len(m) == 2 {
			fmt.Sscan(m[1], &size)
		}
		spoiler := isSpoiler(n)
		c.withStyle(n, func(s *style) {
			if size > 0 {
				s.size = size
			}
			if spoiler {
				s.spoiler = true
			}
		})

	case atom.P, atom.Div, atom.H1, atom.H2, atom.H3:
		if c.inItem && len(c.lists) > 0 {
			// <li><p>a</p><p>b</p></li>: further paragraphs are new lines.
			c.ensureBlock()
			c.cur.touched = true
			if c.cur.n16 > 0 && !strings.HasSuffix(c.cur.text.String(), "\n") {
				c.cur.text.WriteString("\n")
				c.cur.n16++
			}
			c.children(n)
			return
		}
		tag := "p"
		switch n.DataAtom {
		case atom.H1:
			tag = "h1"
		case atom.H2:
			tag = "h2"
		case atom.H3:
			tag = "h3"
		}
		if c.quote > 0 && tag != "p" {
			tag = "quote"
		}
		c.flush()
		c.start(c.blockType(tag), false)
		c.children(n)
		c.flush()

	case atom.Ul, atom.Ol:
		c.flush()
		typ := "bullet"
		if n.DataAtom == atom.Ol {
			typ = "number"
		}
		savedItem := c.inItem
		c.inItem = false
		c.lists = append(c.lists, typ)
		c.children(n)
		c.flush()
		c.lists = c.lists[:len(c.lists)-1]
		c.inItem = savedItem

	case atom.Li:
		c.flush()
		typ := "bullet"
		if len(c.lists) > 0 {
			typ = c.lists[len(c.lists)-1]
		}
		c.start(typ, false)
		c.cur.touched = true // an empty bullet is still a bullet
		saved := c.inItem
		c.inItem = true
		c.children(n)
		c.inItem = saved
		c.flush()

	case atom.Blockquote:
		c.flush()
		c.quote++
		c.children(n)
		c.flush()
		c.quote--

	case atom.Pre:
		if c.inItem && c.cur != nil && c.cur.n16 == 0 {
			c.cur = nil // <li><pre>…</pre></li>: no empty bullet before the code
		}
		c.flush()
		c.inPre = true
		c.start("code", false)
		c.cur.touched = true
		c.children(n)
		c.flush()
		c.inPre = false

	case atom.Hr:
		c.flush()
		c.out = append(c.out, Block{Type: "hr"})

	case atom.Img:
		if id, alt, w, h := htmlImage(n); id != "" {
			if c.inItem && c.cur != nil && c.cur.n16 == 0 {
				c.cur = nil // <li><figure>…</figure></li>: no empty bullet before the image
			}
			c.flush()
			c.out = append(c.out, Block{Type: "image", ImageID: id, Alt: alt, Width: w, Height: h})
		}

	default:
		c.children(n)
	}
}

func attr(n *xhtml.Node, key string) string {
	for _, a := range n.Attr {
		if strings.EqualFold(a.Key, key) {
			return a.Val
		}
	}
	return ""
}

// collapseSpace folds HTML whitespace runs into one space, as browsers render
// them. Non-breaking spaces are content and stay.
func collapseSpace(s string) string {
	var b strings.Builder
	space := false
	for _, r := range s {
		switch r {
		case ' ', '\t', '\n', '\r', '\f':
			if !space {
				b.WriteByte(' ')
			}
			space = true
		default:
			b.WriteRune(r)
			space = false
		}
	}
	return b.String()
}

func len16(s string) int {
	n := 0
	for _, r := range s {
		n += utf16.RuneLen(r)
	}
	return n
}

// ---- blocks -> HTML ----

// ValidateBlocks normalizes client blocks in place: unknown types become
// paragraphs, indents and span ranges are clamped, spans sorted. Images
// without a valid id are dropped.
func ValidateBlocks(blocks []Block) []Block {
	out := make([]Block, 0, len(blocks))
	total := 0
	for _, b := range blocks {
		if !validBlockType(b.Type) {
			b.Type = "p"
		}
		b.Text, b.Spans = normalizeNewlines(b.Text, b.Spans)
		if b.Type == "hr" || b.Type == "image" {
			b.Text, b.Spans = "", nil
		}
		if b.Type == "image" {
			if !ValidImageID(b.ImageID) {
				continue
			}
			b.Alt = cleanAlt(b.Alt)
			b.Width, b.Height = imageSize(b.Width, b.Height)
		} else {
			b.ImageID, b.Alt, b.Width, b.Height = "", "", 0, 0
		}
		if b.Type == "bullet" || b.Type == "number" {
			// A list item nests at most one level below the item before it
			// (HTML can't express skipping a level).
			limit := 0
			if k := len(out) - 1; k >= 0 && (out[k].Type == "bullet" || out[k].Type == "number") {
				limit = out[k].Indent + 1
			}
			b.Indent = min(max(b.Indent, 0), maxIndent, limit)
		} else {
			b.Indent = 0
		}
		units := utf16.Encode([]rune(b.Text))
		n := len(units)
		// An offset between the halves of a surrogate pair moves past it.
		snap := func(off int) int {
			if off > 0 && off < n && units[off] >= 0xDC00 && units[off] <= 0xDFFF {
				return off + 1
			}
			return off
		}
		var spans []Span
		for _, sp := range b.Spans {
			sp.Start, sp.End = snap(max(sp.Start, 0)), snap(min(sp.End, n))
			if len(sp.Href) > maxHrefLen {
				sp.Href = ""
			}
			if sp.Start < sp.End && !sp.style().zero() && b.Type != "code" && len(spans) < maxSpansPerBlock && total < maxSpans {
				spans = append(spans, sp)
				total++
			}
		}
		sort.SliceStable(spans, func(i, j int) bool { return spans[i].Start < spans[j].Start })
		b.Spans = spans
		out = append(out, b)
	}
	return out
}

// normalizeNewlines turns CRLF and CR into LF and moves span offsets (UTF-16)
// to match the shortened text.
func normalizeNewlines(text string, spans []Span) (string, []Span) {
	if !strings.Contains(text, "\r") {
		return text, spans
	}
	units := utf16.Encode([]rune(text))
	newPos := make([]int, len(units)+1) // old offset -> new offset
	out := make([]uint16, 0, len(units))
	for i, u := range units {
		newPos[i] = len(out)
		if u == '\r' {
			if i+1 < len(units) && units[i+1] == '\n' {
				continue // dropped; the \n follows
			}
			u = '\n'
		}
		out = append(out, u)
	}
	newPos[len(units)] = len(out)
	at := func(off int) int { return newPos[min(max(off, 0), len(units))] }
	moved := make([]Span, len(spans))
	for i, sp := range spans {
		sp.Start, sp.End = at(sp.Start), at(sp.End)
		moved[i] = sp
	}
	return string(utf16.Decode(out)), moved
}

func validBlockType(t string) bool {
	for _, v := range BlockTypes {
		if t == v {
			return true
		}
	}
	return false
}

type listFrame struct {
	tag    string
	liOpen bool
}

// BlocksHTML renders blocks as canonical note HTML (sanitized on save).
// It fails with ErrDocTooLarge past MaxDocHTML.
func BlocksHTML(blocks []Block) (string, error) {
	blocks = ValidateBlocks(blocks)
	var b strings.Builder
	var lists []listFrame
	closeLists := func(depth int) {
		for len(lists) > depth {
			top := lists[len(lists)-1]
			if top.liOpen {
				b.WriteString("</li>")
			}
			b.WriteString("</" + top.tag + ">")
			lists = lists[:len(lists)-1]
		}
	}
	for i := 0; i < len(blocks); i++ {
		bl := blocks[i]
		if bl.Type == "bullet" || bl.Type == "number" {
			tag := "ul"
			if bl.Type == "number" {
				tag = "ol"
			}
			d := min(bl.Indent, len(lists))
			closeLists(d + 1)
			if len(lists) == d+1 && lists[d].tag != tag {
				closeLists(d)
			}
			if len(lists) == d+1 {
				if lists[d].liOpen {
					b.WriteString("</li>")
				}
			} else {
				b.WriteString("<" + tag + ">")
				lists = append(lists, listFrame{tag: tag})
			}
			b.WriteString("<li>")
			writeInline(&b, bl.Text, bl.Spans)
			lists[d].liOpen = true
			if b.Len() > MaxDocHTML {
				return "", ErrDocTooLarge
			}
			continue
		}
		closeLists(0)
		if b.Len() > MaxDocHTML {
			return "", ErrDocTooLarge
		}
		switch bl.Type {
		case "hr":
			b.WriteString("<hr>")
		case "image":
			var fig bytes.Buffer
			imageFigure(&fig, bl.ImageID, bl.Alt, bl.Width, bl.Height)
			b.Write(fig.Bytes())
		case "code":
			// The parser drops one newline right after <pre>; write one so a
			// leading newline in the text survives.
			b.WriteString("<pre>\n")
			b.WriteString(html.EscapeString(bl.Text))
			b.WriteString("</pre>")
		case "quote":
			// Consecutive quote blocks share one <blockquote>.
			j := i
			for j+1 < len(blocks) && blocks[j+1].Type == "quote" {
				j++
			}
			b.WriteString("<blockquote>")
			if j == i {
				writeInline(&b, bl.Text, bl.Spans)
			} else {
				for k := i; k <= j; k++ {
					b.WriteString("<p>")
					writeInline(&b, blocks[k].Text, blocks[k].Spans)
					b.WriteString("</p>")
				}
			}
			b.WriteString("</blockquote>")
			i = j
		default: // p h1 h2 h3
			b.WriteString("<" + bl.Type + ">")
			writeInline(&b, bl.Text, bl.Spans)
			b.WriteString("</" + bl.Type + ">")
		}
	}
	closeLists(0)
	if b.Len() > MaxDocHTML {
		return "", ErrDocTooLarge
	}
	return b.String(), nil
}

// writeInline renders text with spans. Empty text gets a <br> so the line
// keeps its height, as contenteditable does.
func writeInline(b *strings.Builder, text string, spans []Span) {
	if text == "" {
		b.WriteString("<br>")
		return
	}
	units := utf16.Encode([]rune(protectSpaces(text)))
	// Sweep the boundaries where formatting changes, keeping the spans that
	// cover the current segment (spans arrive sorted by Start).
	cuts := []int{0, len(units)}
	for _, sp := range spans {
		cuts = append(cuts, sp.Start, sp.End)
	}
	sort.Ints(cuts)
	var active []Span
	next := 0
	var prev style
	var run []uint16
	flushRun := func() {
		if len(run) > 0 {
			writeRun(b, string(utf16.Decode(run)), prev)
			run = run[:0]
		}
	}
	for k := 0; k+1 < len(cuts); k++ {
		lo, hi := cuts[k], cuts[k+1]
		if lo >= hi {
			continue
		}
		kept := active[:0]
		for _, sp := range active {
			if sp.End > lo {
				kept = append(kept, sp)
			}
		}
		active = kept
		for next < len(spans) && spans[next].Start <= lo {
			if spans[next].End > lo {
				active = append(active, spans[next])
			}
			next++
		}
		var st style
		for _, sp := range active {
			st = mergeStyle(st, sp.style())
		}
		// Neighbouring segments with the same formatting are written once.
		if st != prev {
			flushRun()
			prev = st
		}
		run = append(run, units[lo:hi]...)
	}
	flushRun()
}

func mergeStyle(a, b style) style {
	a.b = a.b || b.b
	a.i = a.i || b.i
	a.u = a.u || b.u
	a.s = a.s || b.s
	a.code = a.code || b.code
	a.mark = a.mark || b.mark
	a.spoiler = a.spoiler || b.spoiler
	if b.href != "" {
		a.href = b.href
	}
	if b.size != 0 {
		a.size = b.size
	}
	return a
}

func writeRun(b *strings.Builder, text string, st style) {
	var open, closeTags []string
	push := func(o, c string) {
		open = append(open, o)
		closeTags = append([]string{c}, closeTags...)
	}
	if st.href != "" {
		push(`<a href="`+html.EscapeString(st.href)+`" target="_blank" rel="noopener noreferrer">`, "</a>")
	}
	if st.size != 0 {
		push(fmt.Sprintf(`<span style="font-size:%dpx">`, st.size), "</span>")
	}
	if st.spoiler {
		push(`<span class="spoiler">`, "</span>")
	}
	if st.b {
		push("<b>", "</b>")
	}
	if st.i {
		push("<i>", "</i>")
	}
	if st.u {
		push("<u>", "</u>")
	}
	if st.s {
		push("<s>", "</s>")
	}
	if st.mark {
		push("<mark>", "</mark>")
	}
	if st.code {
		push("<code>", "</code>")
	}
	for _, o := range open {
		b.WriteString(o)
	}
	writeText(b, text)
	for _, c := range closeTags {
		b.WriteString(c)
	}
}

// protectSpaces swaps the spaces a browser would collapse (at a line's start
// or end, or after another space) for non-breaking spaces. Lengths stay equal.
func protectSpaces(text string) string {
	rs := []rune(text)
	for k, r := range rs {
		if r != ' ' {
			continue
		}
		atStart := k == 0 || rs[k-1] == '\n'
		atEnd := k == len(rs)-1 || rs[k+1] == '\n'
		if atStart || atEnd || rs[k-1] == ' ' || rs[k-1] == '\u00a0' {
			rs[k] = '\u00a0'
		}
	}
	return string(rs)
}

// writeText escapes text and turns "\n" into <br>.
func writeText(b *strings.Builder, text string) {
	defer func() {
		// A trailing <br> doesn't render, so a final empty line needs two.
		if strings.HasSuffix(text, "\n") {
			b.WriteString("<br>")
		}
	}()
	for li, line := range strings.Split(text, "\n") {
		if li > 0 {
			b.WriteString("<br>")
		}
		b.WriteString(html.EscapeString(line))
	}
}
