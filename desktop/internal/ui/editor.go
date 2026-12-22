package ui

import (
	"image"
	"io"
	"math"
	"os/exec"
	"strings"
	"time"

	"gioui.org/f32"
	"gioui.org/font"
	"gioui.org/io/clipboard"
	"gioui.org/io/event"
	"gioui.org/io/key"
	"gioui.org/io/pointer"
	"gioui.org/io/transfer"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/unit"

	"goaler/desktop/internal/doc"
)

// bodyEditor is the rich text editor for a note's body: it lays the blocks
// out with the rich text engine, paints only what is on screen, and turns
// pointer, keyboard, clipboard and input method events into doc.Doc edits.
type bodyEditor struct {
	u *UI
	d *doc.Doc

	cache map[*doc.Block]*paraEntry
	gen   int
	boxes []bbox
	width int
	h     int

	// Owner wiring: the scroll view the body sits in and the body's top in
	// it, so the caret can be kept in view and off-screen blocks skipped.
	scroll *Scroller
	offY   int
	// onUp is pressing Up on the first line (to the title).
	onUp func()

	focused  bool
	blinkAt  time.Time
	clicks   int
	lastDown time.Time
	lastPos  f32.Point
	dragging bool
	dragPos  f32.Point
	unitA    doc.Pos // the word or paragraph a multi-click drag started on
	unitB    doc.Pos
	wantX    float32
	haveX    bool
	reveal   bool
	plain    bool // the pending paste is Ctrl+Shift+V

	ime struct {
		start, end int
		snippet    key.Snippet
		sel        key.Range
		caret      key.Caret
		comp       key.Range
	}
	copiedText string
	copiedFrag doc.Fragment
	// pending runs at the next frame with a context (menu actions).
	pending []func(gtx C)
	link    *linkDialog
}

type paraEntry struct {
	ver   uint64
	width int
	px    float32
	p     *rpara
	gen   int
}

type bbox struct {
	b      *doc.Block
	p      *rpara
	x, y   int // text origin
	top    int // painted extent (code backgrounds, quote bars)
	bottom int
	marker string
	img    image.Point // painted size of an image
}

func newBodyEditor(u *UI, d *doc.Doc) *bodyEditor {
	e := &bodyEditor{u: u, d: d, cache: map[*doc.Block]*paraEntry{}}
	e.ime.comp = key.Range{Start: -1, End: -1}
	return e
}

// blockLook is a block type's paragraph style, margins and padding (dp),
// from the web editor's CSS.
func blockLook(t string) (ps paraStyle, top, bottom float32) {
	ps = paraStyle{Font: font.Font{Typeface: sans}, Size: 16, LineH: 1.65, Color: cInk}
	switch t {
	case doc.H1:
		ps.Font.Weight, ps.Size, ps.LineH = font.SemiBold, 28, 1.3
		return ps, 20, 8
	case doc.H2:
		ps.Font.Weight, ps.Size, ps.LineH = font.Medium, 22, 1.35
		return ps, 18, 6
	case doc.H3:
		ps.Font.Weight, ps.Size, ps.LineH = font.Medium, 18, 1.4
		return ps, 14, 4
	case doc.Quote:
		ps.Color = cMuted
		return ps, 12, 12
	case doc.Code:
		ps.Font, ps.Size, ps.LineH = font.Font{Typeface: mono}, 14, 1.5
		return ps, 12, 12
	case doc.HR:
		return ps, 18, 18
	case doc.Image:
		return ps, 12, 12
	}
	return ps, 0, 8
}

func (e *bodyEditor) para(gtx C, b *doc.Block, ps paraStyle, w int) *rpara {
	ent := e.cache[b]
	px := gtx.Metric.PxPerSp
	if ent == nil || ent.ver != b.Ver || ent.width != w || ent.px != px {
		var st []doc.Style
		if b.Type != doc.Code {
			st = b.Styles
		}
		ent = &paraEntry{ver: b.Ver, width: w, px: px, p: layoutPara(gtx, b.Text, st, ps, w)}
		e.cache[b] = ent
	}
	ent.gen = e.gen
	return ent.p
}

// layoutBlocks positions every block (cheap when the paragraphs are cached).
func (e *bodyEditor) layoutBlocks(gtx C, width int) {
	e.gen++
	e.width = width
	e.boxes = e.boxes[:0]
	blocks := e.d.Blocks
	y := 0
	prevBottom := 0
	counters := map[int]int{}
	for i, b := range blocks {
		ps, mt, mb := blockLook(b.Type)
		isList := doc.IsList(b.Type)
		if isList {
			mt, mb = 6, 12
			if i > 0 && doc.IsList(blocks[i-1].Type) {
				mt = 3
			}
			if i+1 < len(blocks) && doc.IsList(blocks[i+1].Type) {
				mb = 3
			}
		}
		if b.Type == doc.Quote && i > 0 && blocks[i-1].Type == doc.Quote {
			mt = 0
		}
		if b.Type == doc.Quote && i+1 < len(blocks) && blocks[i+1].Type == doc.Quote {
			mb = 0
		}
		// Ordinals, like doc.Ordinal but in one pass.
		if !isList {
			clear(counters)
		} else {
			for k := range counters {
				if k > b.Indent {
					delete(counters, k)
				}
			}
			if b.Type == doc.Number {
				counters[b.Indent]++
			} else {
				delete(counters, b.Indent)
			}
		}
		gapPx := gtx.Dp(unit.Dp(max(mt, float32(prevBottom))))
		if i == 0 {
			gapPx = gtx.Dp(unit.Dp(mt))
		}
		y += gapPx
		bx := bbox{b: b}
		x := 0
		padT, padB := 0, 0
		switch {
		case isList:
			x = gtx.Dp(unit.Dp(24 * (b.Indent + 1)))
			if b.Type == doc.Number {
				bx.marker = itoa(counters[b.Indent]) + "."
			} else {
				bx.marker = [3]string{"•", "◦", "▪"}[b.Indent%3]
			}
		case b.Type == doc.Quote:
			x = gtx.Dp(19)
			if i == 0 || blocks[i-1].Type != doc.Quote {
				padT = gtx.Dp(4)
			}
			if i+1 >= len(blocks) || blocks[i+1].Type != doc.Quote {
				padB = gtx.Dp(4)
			}
		case b.Type == doc.Code:
			x = gtx.Dp(14)
			padT, padB = gtx.Dp(12), gtx.Dp(12)
		}
		bx.top = y
		y += padT
		bx.x, bx.y = x, y
		switch b.Type {
		case doc.HR:
			y += max(1, gtx.Dp(1))
		case doc.Image:
			bx.img = imageSize(gtx, b.Image, width)
			y += bx.img.Y
		default:
			tw := width - x
			if b.Type == doc.Code {
				tw -= gtx.Dp(14)
			}
			bx.p = e.para(gtx, b, ps, max(tw, gtx.Dp(40)))
			y += int(math.Ceil(float64(bx.p.h)))
		}
		y += padB
		bx.bottom = y
		e.boxes = append(e.boxes, bx)
		prevBottom = int(mb)
		if i == len(blocks)-1 {
			y += gtx.Dp(unit.Dp(mb))
		}
	}
	e.h = y
	for k, v := range e.cache {
		if v.gen != e.gen {
			delete(e.cache, k)
		}
	}
}

// caretRect is the caret in body coordinates.
func (e *bodyEditor) caretRect(p doc.Pos) (x, top, bottom float32) {
	if p.B >= len(e.boxes) {
		return 0, 0, 0
	}
	bx := e.boxes[p.B]
	if bx.p == nil {
		return float32(bx.x), float32(bx.top), float32(bx.bottom)
	}
	cx, ct, cb := bx.p.caret(p.O)
	return float32(bx.x) + cx, float32(bx.y) + ct, float32(bx.y) + cb
}

// hit maps a body point to a caret position (never on a rule or image).
func (e *bodyEditor) hit(pt f32.Point) doc.Pos {
	if len(e.boxes) == 0 {
		return doc.Pos{}
	}
	idx := len(e.boxes) - 1
	for i, bx := range e.boxes {
		next := e.h
		if i+1 < len(e.boxes) {
			next = e.boxes[i+1].top
		}
		if pt.Y < float32(bx.bottom+next)/2 {
			idx = i
			break
		}
	}
	if e.boxes[idx].p == nil {
		// A rule or image: the nearest text block.
		for d := 1; d < len(e.boxes); d++ {
			if i := idx + d; i < len(e.boxes) && e.boxes[i].p != nil {
				return doc.Pos{B: i}
			}
			if i := idx - d; i >= 0 && e.boxes[i].p != nil {
				return doc.Pos{B: i, O: e.boxes[i].p.n}
			}
		}
		return doc.Pos{}
	}
	bx := e.boxes[idx]
	return doc.Pos{B: idx, O: bx.p.hit(pt.X-float32(bx.x), pt.Y-float32(bx.y))}
}

// vertical moves the caret one line up (-1) or down (+1).
func (e *bodyEditor) vertical(dir int, extend bool) {
	c := e.d.Caret
	cx, _, _ := e.caretRect(c)
	if !e.haveX {
		e.wantX, e.haveX = cx, true
	}
	bx := e.boxes[c.B]
	if bx.p == nil { // an image is selected
		if dir < 0 {
			e.d.Left(false)
		} else {
			e.d.Right(false)
		}
		return
	}
	li := bx.p.lineOf(c.O)
	target := li + dir
	bi := c.B
	if target < 0 || target >= len(bx.p.lines) {
		bi = c.B + dir
		for bi >= 0 && bi < len(e.boxes) && e.boxes[bi].p == nil {
			bi += dir
		}
		if bi < 0 {
			if e.onUp != nil && !extend {
				e.onUp()
				return
			}
			e.d.DocStart(extend)
			return
		}
		if bi >= len(e.boxes) {
			e.d.DocEnd(extend)
			return
		}
		target = 0
		if dir < 0 {
			target = len(e.boxes[bi].p.lines) - 1
		}
	}
	tb := e.boxes[bi]
	o := tb.p.hitLine(target, e.wantX-float32(tb.x))
	x := e.wantX
	e.d.SetCaret(doc.Pos{B: bi, O: o}, extend)
	e.wantX, e.haveX = x, true
}

func (e *bodyEditor) lineEdge(end, extend bool) {
	c := e.d.Caret
	bx := e.boxes[c.B]
	if bx.p == nil {
		return
	}
	li := bx.p.lineOf(c.O)
	o := bx.p.lines[li].a
	if end {
		o = bx.p.lineEnd(li)
	}
	e.d.SetCaret(doc.Pos{B: c.B, O: o}, extend)
}

func (e *bodyEditor) page(gtx C, dir int, extend bool) {
	if e.scroll == nil {
		return
	}
	_, top, _ := e.caretRect(e.d.Caret)
	view := float32(e.scroll.View() - gtx.Dp(80))
	cx, _, _ := e.caretRect(e.d.Caret)
	if !e.haveX {
		e.wantX, e.haveX = cx, true
	}
	x := e.wantX
	p := e.hit(f32.Pt(x, top+float32(dir)*view))
	e.d.SetCaret(p, extend)
	e.scroll.ScrollBy(float32(dir) * view)
	e.wantX, e.haveX = x, true
}

// ---- events ----

func (e *bodyEditor) keyFilters() []event.Filter {
	f := []event.Filter{
		key.FocusFilter{Target: e},
		transfer.TargetFilter{Target: e, Type: "application/text"},
	}
	for _, n := range []key.Name{key.NameLeftArrow, key.NameRightArrow, key.NameUpArrow, key.NameDownArrow} {
		f = append(f, key.Filter{Focus: e, Name: n, Optional: key.ModShortcutAlt | key.ModShift | key.ModCtrl})
	}
	for _, n := range []key.Name{key.NameHome, key.NameEnd} {
		f = append(f, key.Filter{Focus: e, Name: n, Optional: key.ModShortcut | key.ModShift})
	}
	for _, n := range []key.Name{key.NamePageUp, key.NamePageDown, key.NameReturn, key.NameEnter, key.NameTab} {
		f = append(f, key.Filter{Focus: e, Name: n, Optional: key.ModShift})
	}
	for _, n := range []key.Name{key.NameDeleteBackward, key.NameDeleteForward} {
		f = append(f, key.Filter{Focus: e, Name: n, Optional: key.ModShortcutAlt | key.ModShift})
	}
	for _, n := range []key.Name{"A", "B", "I", "U", "K", "C", "X", "Y"} {
		f = append(f, key.Filter{Focus: e, Name: n, Required: key.ModShortcut})
	}
	for _, n := range []key.Name{"Z", "V"} {
		f = append(f, key.Filter{Focus: e, Name: n, Required: key.ModShortcut, Optional: key.ModShift})
	}
	f = append(f, key.Filter{Focus: e, Name: "H", Required: key.ModShortcut | key.ModShift})
	return f
}

// Focus puts the keyboard in the body.
func (e *bodyEditor) Focus(gtx C) { gtx.Execute(key.FocusCmd{Tag: e}) }

func (e *bodyEditor) edited() {
	e.reveal = true
	e.haveX = false
	e.blinkAt = time.Now()
}

func (e *bodyEditor) moved() {
	e.reveal = true
	e.blinkAt = time.Now()
}

func (e *bodyEditor) later(f func(gtx C)) { e.pending = append(e.pending, f); e.u.invalidate() }

func (e *bodyEditor) update(gtx C) {
	d := e.d
	for len(e.pending) > 0 {
		f := e.pending[0]
		e.pending = e.pending[1:]
		f(gtx)
	}
	for {
		ev, ok := gtx.Event(e.keyFilters()...)
		if !ok {
			break
		}
		switch ev := ev.(type) {
		case key.FocusEvent:
			e.focused = ev.Focus
			e.blinkAt = gtx.Now
			e.ime.comp = key.Range{Start: -1, End: -1}
			if ev.Focus {
				gtx.Execute(key.SoftKeyboardCmd{Show: true})
			}
		case key.Event:
			if ev.State != key.Press {
				break
			}
			e.command(gtx, ev)
		case key.EditEvent:
			d.ReplaceFlat(ev.Range.Start, ev.Range.End, ev.Text)
			e.edited()
		case key.SnippetEvent:
			e.ime.start, e.ime.end = ev.Start, ev.End
		case key.SelectionEvent:
			a, c := d.FlatPos(ev.Start), d.FlatPos(ev.End)
			d.Select(a, c)
			e.moved()
		case key.CompositionEvent:
			e.ime.comp = key.Range(ev)
		case transfer.DataEvent:
			data, err := io.ReadAll(ev.Open())
			if err == nil {
				e.paste(string(data))
			}
		}
	}
	e.pointer(gtx)
}

func (e *bodyEditor) command(gtx C, k key.Event) {
	d := e.d
	shift := k.Modifiers.Contain(key.ModShift)
	word := k.Modifiers.Contain(key.ModShortcutAlt)
	keepX := false
	switch k.Name {
	case key.NameLeftArrow:
		if word {
			d.WordLeft(shift)
		} else {
			d.Left(shift)
		}
	case key.NameRightArrow:
		if word {
			d.WordRight(shift)
		} else {
			d.Right(shift)
		}
	case key.NameUpArrow:
		e.vertical(-1, shift)
		keepX = true
	case key.NameDownArrow:
		e.vertical(1, shift)
		keepX = true
	case key.NameHome:
		if k.Modifiers.Contain(key.ModShortcut) {
			d.DocStart(shift)
		} else {
			e.lineEdge(false, shift)
		}
	case key.NameEnd:
		if k.Modifiers.Contain(key.ModShortcut) {
			d.DocEnd(shift)
		} else {
			e.lineEdge(true, shift)
		}
	case key.NamePageUp:
		e.page(gtx, -1, shift)
		keepX = true
	case key.NamePageDown:
		e.page(gtx, 1, shift)
		keepX = true
	case key.NameDeleteBackward:
		if word && !d.HasSel() {
			d.DeleteWord(-1)
		} else {
			d.Backspace()
		}
		e.edited()
		return
	case key.NameDeleteForward:
		if word && !d.HasSel() {
			d.DeleteWord(1)
		} else {
			d.Delete()
		}
		e.edited()
		return
	case key.NameReturn, key.NameEnter:
		if shift {
			d.SoftBreak()
		} else {
			d.Enter()
		}
		e.edited()
		return
	case key.NameTab:
		switch {
		case d.CanIndent():
			if shift {
				d.Indent(-1)
			} else {
				d.Indent(1)
			}
		case d.BlockType() == doc.Code && !shift:
			d.Insert("\t")
		}
		e.edited()
		return
	case "A":
		d.SelectAll()
	case "Z":
		if shift {
			d.Redo()
		} else {
			d.Undo()
		}
		e.edited()
		return
	case "Y":
		d.Redo()
		e.edited()
		return
	case "B":
		d.ToggleAttr(doc.AttrB)
	case "I":
		d.ToggleAttr(doc.AttrI)
	case "U":
		d.ToggleAttr(doc.AttrU)
	case "H":
		d.ToggleAttr(doc.AttrSpoiler)
	case "K":
		e.openLink()
	case "C", "X":
		if !d.HasSel() {
			return
		}
		e.copy(gtx)
		if k.Name == "X" {
			d.Backspace()
			e.edited()
		}
		return
	case "V":
		e.plain = shift
		gtx.Execute(clipboard.ReadCmd{Tag: e})
		return
	}
	if !keepX {
		e.haveX = false
	}
	e.moved()
}

func (e *bodyEditor) copy(gtx C) {
	text := e.d.SelectedText()
	e.copiedText = text
	e.copiedFrag = e.d.SelectedFragment()
	gtx.Execute(clipboard.WriteCmd{Type: "application/text", Data: io.NopCloser(strings.NewReader(text))})
}

// paste keeps formatting when the text is what was copied from a note here.
func (e *bodyEditor) paste(text string) {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	if !e.plain && e.copiedFrag != nil && text == e.copiedText {
		e.d.PasteFragment(e.copiedFrag)
	} else if text != "" {
		e.d.Insert(text)
	}
	e.plain = false
	e.edited()
}

func (e *bodyEditor) pointer(gtx C) {
	d := e.d
	for {
		ev, ok := gtx.Event(pointer.Filter{Target: e, Kinds: pointer.Press | pointer.Drag | pointer.Release | pointer.Cancel})
		if !ok {
			break
		}
		pe, ok := ev.(pointer.Event)
		if !ok {
			continue
		}
		switch pe.Kind {
		case pointer.Press:
			if pe.Buttons.Contain(pointer.ButtonSecondary) {
				p := e.hit(pe.Position)
				s, en := d.Sel()
				if i := e.imageAt(pe.Position); i >= 0 {
					d.SelectAtomic(i)
				} else if !d.HasSel() || p.Less(s) || en.Less(p) {
					d.SetCaret(p, false)
				}
				gtx.Execute(key.FocusCmd{Tag: e})
				e.contextMenu(gtx)
				continue
			}
			if !pe.Buttons.Contain(pointer.ButtonPrimary) {
				continue
			}
			gtx.Execute(key.FocusCmd{Tag: e})
			p := e.hit(pe.Position)
			if pe.Modifiers.Contain(key.ModShortcut) {
				if href := e.linkAt(p); href != "" {
					openURL(href)
					continue
				}
			}
			if i := e.imageAt(pe.Position); i >= 0 {
				// A click selects an image, a click on a selected one opens it.
				if d.SelectedImage() == i {
					e.u.openImage(d.Blocks[i].Image.ID)
				}
				d.SelectAtomic(i)
				e.clicks, e.haveX = 0, false
				continue
			}
			dv := pe.Position.Sub(e.lastPos)
			if gtx.Now.Sub(e.lastDown) < 400*time.Millisecond && dv.X*dv.X+dv.Y*dv.Y < float32(gtx.Dp(5)*gtx.Dp(5)) {
				e.clicks++
			} else {
				e.clicks = 1
			}
			e.lastDown, e.lastPos = gtx.Now, pe.Position
			switch {
			case e.clicks == 1 && pe.Modifiers.Contain(key.ModShift):
				d.SetCaret(p, true)
			case e.clicks == 1:
				d.SetCaret(p, false)
			case e.clicks == 2:
				d.SelectWord(p)
			default:
				d.SelectBlock(p)
			}
			e.unitA, e.unitB = d.Sel()
			e.dragging = true
			e.dragPos = pe.Position
			e.haveX = false
			e.blinkAt = gtx.Now
			gtx.Execute(pointer.GrabCmd{Tag: e, ID: pe.PointerID})
		case pointer.Drag:
			if e.dragging {
				e.dragPos = pe.Position
				e.dragTo(pe.Position)
			}
		case pointer.Release, pointer.Cancel:
			e.dragging = false
		}
	}
	// Auto-scroll while dragging past the top or bottom.
	if e.dragging && e.scroll != nil {
		vy := float32(e.offY) + e.dragPos.Y - e.scroll.Off
		edge := float32(gtx.Dp(24))
		var dy float32
		if vy < edge {
			dy = (vy - edge) / 4
		} else if vy > float32(e.scroll.View())-edge {
			dy = (vy - float32(e.scroll.View()) + edge) / 4
		}
		if dy != 0 {
			dy = clampf(dy, -40, 40)
			before := e.scroll.Off
			e.scroll.ScrollTo(clampf(e.scroll.Off+dy, 0, e.scroll.max))
			e.dragPos.Y += e.scroll.Off - before
			e.dragTo(e.dragPos)
			gtx.Execute(op.InvalidateCmd{})
		}
	}
}

func (e *bodyEditor) dragTo(pt f32.Point) {
	d := e.d
	p := e.hit(pt)
	switch {
	case e.clicks <= 1:
		d.SetCaret(p, true)
	case e.clicks == 2:
		s, en := doc.WordAt(d.Blocks[p.B].Text, p.O)
		if p.Less(e.unitA) {
			d.Select(e.unitB, doc.Pos{B: p.B, O: s})
		} else {
			d.Select(e.unitA, doc.Pos{B: p.B, O: max(en, p.O)})
		}
	default:
		if p.Less(e.unitA) {
			d.Select(e.unitB, doc.Pos{B: p.B})
		} else {
			d.Select(e.unitA, doc.Pos{B: p.B, O: d.Blocks[p.B].Len()})
		}
	}
	e.reveal = false
}

// imageAt is the index of the image block painted at pt, or -1.
func (e *bodyEditor) imageAt(pt f32.Point) int {
	p := pt.Round()
	for i, bx := range e.boxes {
		if bx.b.Type == doc.Image && p.In(image.Rectangle{Max: bx.img}.Add(image.Pt(bx.x, bx.y))) {
			return i
		}
	}
	return -1
}

func (e *bodyEditor) linkAt(p doc.Pos) string {
	b := e.d.Blocks[p.B]
	if b.Type == doc.Code || b.Len() == 0 {
		return ""
	}
	k := min(p.O, b.Len()-1)
	if h := b.Styles[k].Href; h != "" {
		return h
	}
	if p.O > 0 {
		return b.Styles[p.O-1].Href
	}
	return ""
}

func openURL(href string) {
	l := strings.ToLower(href)
	if !strings.HasPrefix(l, "http://") && !strings.HasPrefix(l, "https://") && !strings.HasPrefix(l, "mailto:") {
		href = "https://" + href
	}
	go func() { _ = exec.Command("xdg-open", href).Run() }()
}

func (e *bodyEditor) contextMenu(gtx C) {
	d := e.d
	has := d.HasSel()
	items := []MenuItem{}
	if has {
		items = append(items,
			MenuItem{Label: "Cut", Act: func() { e.later(func(gtx C) { e.copy(gtx); d.Backspace(); e.edited() }) }},
			MenuItem{Label: "Copy", Act: func() { e.later(func(gtx C) { e.copy(gtx) }) }},
		)
	}
	items = append(items, MenuItem{Label: "Paste", Act: func() {
		e.later(func(gtx C) { gtx.Execute(clipboard.ReadCmd{Tag: e}) })
	}})
	if i := d.SelectedImage(); i >= 0 {
		items = append(items, MenuItem{Label: "Open", Act: func() { e.u.openImage(d.Blocks[i].Image.ID) }})
	} else if href := d.LinkAtCaret(); href != "" {
		items = append(items,
			MenuItem{Label: "Open link", Act: func() { openURL(href) }},
			MenuItem{Label: "Edit link", Act: func() { e.openLink() }},
		)
	} else {
		items = append(items, MenuItem{Label: "Add link", Act: func() { e.openLink() }})
	}
	items = append(items, MenuItem{Label: "Select all", Act: func() { d.SelectAll() }})
	at := e.u.pressAt
	e.u.OpenMenu(&Menu{Items: items, Anchor: image.Rectangle{Min: at, Max: at}, MinW: 180})
}

// ---- IME state ----

func (e *bodyEditor) updateIME(gtx C) {
	d := e.d
	s, en := d.Flat(d.Anchor), d.Flat(d.Caret)
	rng := key.Range{Start: s, End: en}
	cx, ct, cb := e.caretRect(d.Caret)
	caret := key.Caret{Pos: f32.Pt(cx, cb-2), Ascent: cb - 2 - ct, Descent: 2}
	if rng != e.ime.sel || caret != e.ime.caret {
		e.ime.sel, e.ime.caret = rng, caret
		gtx.Execute(key.SelectionCmd{Tag: e, Range: rng, Caret: caret})
	}
	a, b := e.ime.start, e.ime.end
	if a > b {
		a, b = b, a
	}
	n := d.FlatLen()
	a, b = max(0, min(a, n)), max(0, min(b, n))
	snip := key.Snippet{Range: key.Range{Start: a, End: b}, Text: d.FlatText(a, b)}
	if snip != e.ime.snippet {
		e.ime.snippet = snip
		gtx.Execute(key.SnippetCmd{Tag: e, Snippet: snip})
	}
}

// ---- layout and paint ----

// Layout draws the body at the given width; minH stretches the click area.
func (e *bodyEditor) Layout(gtx C, minH int, placeholder string) D {
	e.update(gtx)
	width := gtx.Constraints.Max.X
	e.layoutBlocks(gtx, width)
	if e.reveal && e.scroll != nil {
		e.reveal = false
		_, t, b := e.caretRect(e.d.Caret)
		e.scroll.Reveal(e.offY+int(t), e.offY+int(b))
	}
	h := max(e.h, minH)
	size := image.Pt(width, h)

	area := clip.Rect{Max: size}.Push(gtx.Ops)
	event.Op(gtx.Ops, e)
	pointer.CursorText.Add(gtx.Ops)
	key.InputHintOp{Tag: e, Hint: key.HintText}.Add(gtx.Ops)
	area.Pop()
	if e.focused {
		e.updateIME(gtx)
	}

	// Only what is in view.
	visTop, visBottom := float32(-1<<30), float32(1<<30)
	if e.scroll != nil {
		t, b := e.scroll.Visible()
		visTop, visBottom = float32(t-e.offY-200), float32(b-e.offY+200)
	}
	d := e.d
	s, en := d.Sel()
	selCol := cSelection
	if !e.focused {
		selCol = cSelBlur
	}
	for i, bx := range e.boxes {
		if float32(bx.bottom) < visTop || float32(bx.top) > visBottom {
			continue
		}
		b := bx.b
		switch b.Type {
		case doc.Code:
			rrect(gtx, image.Rect(0, bx.top, width, bx.bottom), gtx.Dp(6), cHover)
		case doc.Quote:
			fill(gtx, image.Rect(0, bx.top, gtx.Dp(3), bx.bottom), cAccent)
		case doc.HR:
			y := bx.y
			if d.HasSel() && i >= s.B && i <= en.B && !(i == en.B && en.O == 0 && i != s.B) {
				fill(gtx, image.Rect(0, bx.top-gtx.Dp(6), width, bx.bottom+gtx.Dp(6)), selCol)
			}
			fill(gtx, image.Rect(0, y, width, y+max(1, gtx.Dp(1))), cLine)
			continue
		}
		if b.Type == doc.Image {
			r := image.Rectangle{Max: bx.img}.Add(image.Pt(bx.x, bx.y))
			e.u.images.draw(gtx, r, gtx.Dp(4), b.Image.ID, false)
			if d.HasSel() && i >= s.B && i <= en.B && !(i == en.B && en.O == 0 && i != s.B) {
				border(gtx, r.Inset(-gtx.Dp(4)), gtx.Dp(6), gtx.Dp(2), cAccent)
			}
			continue
		}
		if bx.marker != "" {
			e.paintMarker(gtx, bx)
		}
		po := paintOpts{selColor: selCol, links: true, showA: -1}
		if d.HasSel() && i >= s.B && i <= en.B {
			po.selA, po.selB = 0, b.Len()
			if i == s.B {
				po.selA = s.O
			}
			if i == en.B {
				po.selB = en.O
			}
			po.selNL = i < en.B
			if e.focused {
				po.showA, po.showB = po.selA, po.selB
			}
		} else if e.focused && d.Caret.B == i {
			po.showA, po.showB = d.Caret.O, d.Caret.O
		}
		po.clipTop, po.clipBottom = visTop-float32(bx.y), visBottom-float32(bx.y)
		t := op.Offset(image.Pt(bx.x, bx.y)).Push(gtx.Ops)
		bx.p.paint(gtx, po)
		e.paintComposition(gtx, i, bx)
		t.Pop()
	}
	// Placeholder.
	if len(d.Blocks) == 1 && d.Blocks[0].Len() == 0 && d.Blocks[0].Type == doc.P && placeholder != "" {
		t := op.Offset(image.Pt(e.boxes[0].x, e.boxes[0].y)).Push(gtx.Ops)
		Text{Size: 16, Color: cPlace, LineHeight: 1.65, MaxLines: 1}.Layout(gtx, placeholder)
		t.Pop()
	}
	// Caret.
	if e.focused && !d.HasSel() {
		// Solid for a moment after any change, then 500ms on, 500ms off.
		el := gtx.Now.Sub(e.blinkAt)
		const solid, half = 600 * time.Millisecond, 500 * time.Millisecond
		on := true
		next := e.blinkAt.Add(solid)
		if el >= solid {
			k := (el - solid) / half
			on = k%2 == 1
			next = e.blinkAt.Add(solid + (k+1)*half)
		}
		if on {
			x, t, b := e.caretRect(d.Caret)
			w := float32(max(1, gtx.Dp(1.5)))
			x = min(x, float32(width)-w)
			fillF(gtx, x, t, x+w, b, cInk)
		}
		gtx.Execute(op.InvalidateCmd{At: next})
	}
	return D{Size: size}
}

func (e *bodyEditor) paintMarker(gtx C, bx bbox) {
	if len(bx.p.lines) == 0 {
		return
	}
	l := bx.p.lines[0]
	col := cInk
	sz := unit.Sp(16)
	if bx.b.Type == doc.Bullet {
		sz = 16
	}
	c, dims := rec(gtx, func(gtx C) D { return Text{Size: sz, Color: col, MaxLines: 1}.Layout(gtx, bx.marker) })
	base := dims.Size.Y - dims.Baseline
	x := bx.x - gtx.Dp(6) - dims.Size.X
	at(gtx, image.Pt(x, bx.y+int(l.base)-base), c)
}

// paintComposition underlines text an input method is still composing.
func (e *bodyEditor) paintComposition(gtx C, i int, bx bbox) {
	r := e.ime.comp
	if r.Start < 0 || r.End <= r.Start || bx.p == nil {
		return
	}
	a, b := e.d.FlatPos(r.Start), e.d.FlatPos(r.End)
	if i < a.B || i > b.B {
		return
	}
	from, to := 0, bx.p.n
	if i == a.B {
		from = a.O
	}
	if i == b.B {
		to = b.O
	}
	for _, l := range bx.p.lines {
		sa, sb := max(from, l.a), min(to, l.b)
		if sa >= sb {
			continue
		}
		x0, x1 := l.xs[sa-l.a], l.xs[sb-l.a]
		y := l.base + 2
		fillF(gtx, x0, y, x1, y+float32(max(1, gtx.Dp(1))), cInk)
	}
}

// ---- link dialog ----

type linkDialog struct {
	e      *bodyEditor
	dlg    *Dialog
	in     *Input
	anchor doc.Pos
	caret  doc.Pos
	had    bool
	ok     Btn
	cancel Btn
	remove Btn
	focus  bool
}

func (e *bodyEditor) openLink() {
	d := e.d
	b := d.Blocks[d.Caret.B]
	if b.Type == doc.Code || b.Atomic() {
		return
	}
	cur := d.LinkAtCaret()
	l := &linkDialog{e: e, in: NewInput("https://", true), anchor: d.Anchor, caret: d.Caret, had: cur != "", focus: true}
	l.in.SetText(cur)
	l.in.SetCaret(l.in.Len(), l.in.Len())
	e.link = l
	l.dlg = e.u.OpenDialog(&Dialog{Content: l.layout, Width: 420, Dismiss: l.close})
}

func (l *linkDialog) close() {
	l.e.u.CloseDialog(l.dlg)
	l.e.later(func(gtx C) { l.e.Focus(gtx) })
}

func (l *linkDialog) apply(href string) {
	d := l.e.d
	d.Select(l.anchor, l.caret)
	if href != "" && !d.HasSel() && d.LinkAtCaret() == "" {
		b := d.Blocks[d.Caret.B]
		if s, en := doc.WordAt(b.Text, d.Caret.O); s == en {
			// Nothing to link: insert the address itself.
			start := d.Caret
			d.Insert(href)
			d.Select(start, d.Caret)
			d.SetLink(href)
			d.SetCaret(d.Caret, false)
			l.e.edited()
			return
		}
	}
	d.SetLink(href)
	l.e.edited()
}

func (l *linkDialog) layout(gtx C) D {
	if l.cancel.Clicked(gtx) {
		l.close()
	}
	if l.remove.Clicked(gtx) {
		l.apply("")
		l.close()
	}
	if l.ok.Clicked(gtx) || l.in.Submitted(gtx) {
		if v := strings.TrimSpace(l.in.Text()); v != "" {
			l.apply(v)
		}
		l.close()
	}
	if l.focus {
		l.focus = false
		l.in.Focus(gtx)
	}
	c, dims := rec(gtx, func(gtx C) D {
		gtx.Constraints.Min.X = gtx.Constraints.Max.X
		return layout.UniformInset(24).Layout(gtx, func(gtx C) D {
			return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
				layout.Rigid(func(gtx C) D { return txt(20, font.Medium, cInk).Layout(gtx, "Link") }),
				layout.Rigid(vgap(16)),
				layout.Rigid(func(gtx C) D { return l.in.Layout(gtx, InputStyle{}) }),
				layout.Rigid(vgap(16)),
				layout.Rigid(func(gtx C) D {
					return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
						layout.Rigid(func(gtx C) D {
							if !l.had {
								return D{}
							}
							return Button(gtx, &l.remove, "Remove", ButtonStyle{Kind: btnText})
						}),
						layout.Flexed(1, func(gtx C) D { return D{Size: image.Pt(gtx.Constraints.Min.X, 0)} }),
						layout.Rigid(func(gtx C) D { return Button(gtx, &l.cancel, "Cancel", ButtonStyle{Kind: btnText}) }),
						layout.Rigid(layout.Spacer{Width: 8}.Layout),
						layout.Rigid(func(gtx C) D { return Button(gtx, &l.ok, "Save", ButtonStyle{Small: true}) }),
					)
				}),
			)
		})
	})
	rrect(gtx, image.Rectangle{Max: dims.Size}, gtx.Dp(8), cBg)
	c.Add(gtx.Ops)
	return dims
}
