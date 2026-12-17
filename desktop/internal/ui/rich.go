package ui

import (
	"image"
	"image/color"
	"math"
	"unicode"

	"gioui.org/f32"
	"gioui.org/font"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/op/paint"
	"gioui.org/text"
	"gioui.org/unit"
	"github.com/go-text/typesetting/segmenter"
	"golang.org/x/image/math/fixed"

	"goaler/desktop/internal/doc"
)

// The rich text engine: lays out a paragraph of per-character styled text
// (doc.Style) with line wrapping at Unicode line-break opportunities, and
// paints it with marks, inline code, links, underline, strike-through and
// a slanted stand-in for italics. Gio's own text widgets take one style per
// widget, so the editor needs this.

// ---- shaping ----

type shapeKey struct {
	s  string
	f  font.Font
	px int
}

type shaped struct {
	glyphs    []text.Glyph
	first     []int // index of the first glyph of each rune's cluster (-1 inside)
	adv       []float32
	asc, desc float32
}

var shapeCache = map[shapeKey]*shaped{}

func fx(v fixed.Int26_6) float32 { return float32(v) / 64 }

func shapeRun(s string, f font.Font, px int) *shaped {
	k := shapeKey{s, f, px}
	if v, ok := shapeCache[k]; ok {
		return v
	}
	if len(shapeCache) > 40000 {
		shapeCache = map[shapeKey]*shaped{}
	}
	runes := []rune(s)
	n := len(runes)
	sh := &shaped{adv: make([]float32, n), first: make([]int, n)}
	for i := range sh.first {
		sh.first[i] = -1
	}
	shaper.LayoutString(text.Parameters{Font: f, PxPerEm: fixed.I(px), MaxWidth: 1 << 24}, s)
	ri := 0
	var clusterAdv fixed.Int26_6
	clusterStart := 0
	for {
		g, ok := shaper.NextGlyph()
		if !ok {
			break
		}
		if g.Flags&text.FlagParagraphBreak != 0 {
			continue
		}
		sh.glyphs = append(sh.glyphs, g)
		clusterAdv += g.Advance
		sh.asc = max(sh.asc, fx(g.Ascent))
		sh.desc = max(sh.desc, fx(g.Descent))
		if g.Flags&text.FlagClusterBreak != 0 {
			r := max(int(g.Runes), 1)
			per := fx(clusterAdv) / float32(r)
			for j := 0; j < r && ri < n; j++ {
				sh.adv[ri] = per
				if j == 0 {
					sh.first[ri] = clusterStart
				}
				ri++
			}
			clusterAdv = 0
			clusterStart = len(sh.glyphs)
		}
	}
	shapeCache[k] = sh
	return sh
}

// glyphRange is the glyphs of runes [a, b) of a shaped run.
func (sh *shaped) glyphRange(a, b int) []text.Glyph {
	if a >= b || len(sh.glyphs) == 0 {
		return nil
	}
	ga := -1
	for i := a; i < b; i++ {
		if sh.first[i] >= 0 {
			ga = sh.first[i]
			break
		}
	}
	if ga < 0 {
		return nil
	}
	gb := len(sh.glyphs)
	for i := b; i < len(sh.first); i++ {
		if sh.first[i] >= 0 {
			gb = sh.first[i]
			break
		}
	}
	return sh.glyphs[ga:gb]
}

type fontMetrics struct{ asc, desc float32 }

func metricsOf(f font.Font, px int) fontMetrics {
	sh := shapeRun("x", f, px)
	return fontMetrics{sh.asc, sh.desc}
}

// ---- layout ----

// paraStyle is a paragraph's base formatting.
type paraStyle struct {
	Font   font.Font
	Size   unit.Sp
	LineH  float32 // multiple of the font size
	Color  color.NRGBA
	NoWrap bool
}

type rfrag struct {
	a, b      int // paragraph runes
	x, w      float32
	sh        *shaped
	sa        int // rune offset of a inside sh
	st        doc.Style
	px        int
	asc, desc float32
}

type rline struct {
	a, b      int // runes on the line; b excludes a hard break
	top, h    float32
	base      float32
	xs        []float32 // caret x for offsets a..b
	frags     []rfrag
	brk       bool // ends at a "\n"
	asc, desc float32
}

type rpara struct {
	lines []rline
	h     float32
	n     int
	stops []int
	ps    paraStyle
	px    int
	width int
}

var lineSeg segmenter.Segmenter

func (ps paraStyle) runFont(st doc.Style) font.Font {
	f := ps.Font
	if st.Code {
		f = font.Font{Typeface: mono}
	}
	if st.B {
		f.Weight = font.Bold
	}
	return f
}

func (ps paraStyle) runPx(gtx C, st doc.Style, base int) int {
	px := base
	if st.Size > 0 {
		px = gtx.Sp(unit.Sp(st.Size))
	}
	if st.Code && ps.Font.Typeface != mono {
		px = int(math.Round(float64(px) * .9))
	}
	return max(px, 1)
}

// sameRun: characters shaped and painted as one piece (each piece is
// painted with one style, so every attribute counts).
func sameRun(a, b doc.Style) bool { return a == b }

type piece struct {
	a, b int
	sh   *shaped
	st   doc.Style
	px   int
	w    float32
}

func layoutPara(gtx C, runes []rune, styles []doc.Style, ps paraStyle, width int) *rpara {
	base := gtx.Sp(ps.Size)
	p := &rpara{n: len(runes), ps: ps, px: base, width: width}
	p.stops = graphemeStopsUI(runes)
	if styles == nil || len(styles) != len(runes) {
		styles = make([]doc.Style, len(runes))
	}
	maxW := float32(width)
	if ps.NoWrap {
		maxW = 1 << 24
	}

	// Words: text between line-break opportunities.
	type word struct {
		pieces    []piece
		w, trailW float32
		hard      bool // ends with "\n" (not in pieces)
	}
	var words []word
	if len(runes) > 0 {
		lineSeg.Init(runes)
		it := lineSeg.LineIterator()
		for it.Next() {
			l := it.Line()
			a, b := l.Offset, l.Offset+len(l.Text)
			wd := word{}
			if b > a && runes[b-1] == '\n' {
				wd.hard = true
				b--
			}
			for i := a; i < b; {
				j := i + 1
				for j < b && sameRun(styles[j], styles[i]) {
					j++
				}
				st := styles[i]
				px := ps.runPx(gtx, st, base)
				sh := shapeRun(string(runes[i:j]), ps.runFont(st), px)
				pw := float32(0)
				for _, v := range sh.adv {
					pw += v
				}
				wd.pieces = append(wd.pieces, piece{a: i, b: j, sh: sh, st: st, px: px, w: pw})
				wd.w += pw
				i = j
			}
			// Trailing spaces may hang past the edge.
			for k := b - 1; k >= a && unicode.IsSpace(runes[k]); k-- {
				for _, pc := range wd.pieces {
					if k >= pc.a && k < pc.b {
						wd.trailW += pc.sh.adv[k-pc.a]
					}
				}
			}
			words = append(words, wd)
		}
	}

	cur := rline{}
	x := float32(0)
	lines := []rline{}
	startLine := func(a int) {
		cur = rline{a: a, b: a}
		x = 0
	}
	endLine := func(brk bool) {
		cur.brk = brk
		lines = append(lines, cur)
	}
	addFrag := func(pc piece, a, b int) {
		w := float32(0)
		for i := a; i < b; i++ {
			w += pc.sh.adv[i-pc.a]
		}
		f := rfrag{a: a, b: b, x: x, w: w, sh: pc.sh, sa: a - pc.a, st: pc.st, px: pc.px, asc: pc.sh.asc, desc: pc.sh.desc}
		// Merge with the previous fragment of the same run.
		if n := len(cur.frags); n > 0 && cur.frags[n-1].sh == pc.sh && cur.frags[n-1].b == a {
			cur.frags[n-1].b = b
			cur.frags[n-1].w += w
		} else {
			cur.frags = append(cur.frags, f)
		}
		x += w
		cur.b = b
	}
	startLine(0)
	for _, wd := range words {
		fit := wd.w - wd.trailW
		if x > 0 && x+fit > maxW && len(wd.pieces) > 0 {
			endLine(false)
			startLine(wd.pieces[0].a)
		}
		if fit > maxW && len(wd.pieces) > 0 {
			// Longer than a line: break between graphemes.
			for _, pc := range wd.pieces {
				i := pc.a
				for i < pc.b {
					j := nextStopUI(p.stops, i)
					j = min(j, pc.b)
					cw := float32(0)
					for k := i; k < j; k++ {
						cw += pc.sh.adv[k-pc.a]
					}
					if x > 0 && x+cw > maxW && !unicode.IsSpace(runes[i]) {
						endLine(false)
						startLine(i)
					}
					addFrag(pc, i, j)
					i = j
				}
			}
		} else {
			for _, pc := range wd.pieces {
				addFrag(pc, pc.a, pc.b)
			}
		}
		if wd.hard {
			endLine(true)
			end := cur.b + 1
			if len(wd.pieces) == 0 {
				// An empty word: just the "\n".
				end = lines[len(lines)-1].a + 1
				lines[len(lines)-1].b = lines[len(lines)-1].a
			}
			startLine(end)
		}
	}
	endLine(false)

	// Metrics, carets.
	bm := metricsOf(ps.Font, base)
	y := float32(0)
	for i := range lines {
		l := &lines[i]
		strutL := float32(base) * ps.LineH
		above := bm.asc + (strutL-(bm.asc+bm.desc))/2
		below := strutL - above
		l.asc, l.desc = bm.asc, bm.desc
		for _, f := range l.frags {
			L := float32(f.px) * ps.LineH
			ab := f.asc + (L-(f.asc+f.desc))/2
			above = max(above, ab)
			below = max(below, L-ab)
			l.asc = max(l.asc, f.asc)
			l.desc = max(l.desc, f.desc)
		}
		l.top = y
		l.h = above + below
		l.base = y + above
		y += l.h
		l.xs = make([]float32, l.b-l.a+1)
		xx := float32(0)
		for _, f := range l.frags {
			for k := f.a; k < f.b; k++ {
				l.xs[k-l.a] = xx
				xx += f.sh.adv[f.sa+k-f.a]
			}
		}
		l.xs[l.b-l.a] = xx
	}
	p.lines = lines
	p.h = y
	return p
}

var graphemeSeg segmenter.Segmenter

func graphemeStopsUI(text []rune) []int {
	stops := []int{0}
	if len(text) == 0 {
		return stops
	}
	graphemeSeg.Init(text)
	it := graphemeSeg.GraphemeIterator()
	for it.Next() {
		g := it.Grapheme()
		stops = append(stops, g.Offset+len(g.Text))
	}
	if stops[len(stops)-1] != len(text) {
		stops = append(stops, len(text))
	}
	return stops
}

func nextStopUI(stops []int, o int) int {
	for _, s := range stops {
		if s > o {
			return s
		}
	}
	return o + 1
}

// lineOf is the line showing offset o (a wrap point belongs to the next line).
func (p *rpara) lineOf(o int) int {
	for i := range p.lines {
		l := &p.lines[i]
		if o < l.b || (o == l.b && (l.brk || i == len(p.lines)-1)) {
			if o >= l.a {
				return i
			}
		}
	}
	return len(p.lines) - 1
}

// caret is the caret box for offset o.
func (p *rpara) caret(o int) (x, top, bottom float32) {
	li := p.lineOf(o)
	l := &p.lines[li]
	i := o - l.a
	i = max(0, min(i, len(l.xs)-1))
	x = l.xs[i]
	asc, desc := l.asc, l.desc
	for _, f := range l.frags {
		if o > f.a && o <= f.b || o == f.a && f.a == l.a {
			asc, desc = f.asc, f.desc
			break
		}
	}
	return x, l.base - asc - 1, l.base + desc + 1
}

// hitLine is the offset on line li nearest to x.
func (p *rpara) hitLine(li int, x float32) int {
	l := &p.lines[li]
	hi := l.b
	if !l.brk && li < len(p.lines)-1 && hi > l.a {
		hi-- // the wrap point shows on the next line
	}
	best, bestD := l.a, float32(math.MaxFloat32)
	for _, s := range p.stops {
		if s < l.a || s > hi {
			continue
		}
		d := abs32(l.xs[s-l.a] - x)
		if d < bestD {
			best, bestD = s, d
		}
	}
	return best
}

// hit is the offset nearest to a point in paragraph coordinates.
func (p *rpara) hit(x, y float32) int {
	li := len(p.lines) - 1
	for i, l := range p.lines {
		if y < l.top+l.h {
			li = i
			break
		}
	}
	return p.hitLine(li, x)
}

// lineEnd is where End puts the caret on line li.
func (p *rpara) lineEnd(li int) int {
	l := &p.lines[li]
	if l.brk || li == len(p.lines)-1 || l.b == l.a {
		return l.b
	}
	return l.b - 1
}

// ---- painting ----

type paintOpts struct {
	selA, selB int  // selected runes; selA == selB: none
	selNL      bool // the selection continues past the paragraph end
	selColor   color.NRGBA
	clipTop    float32 // paint only lines within [clipTop, clipBottom)
	clipBottom float32
	links      bool // links in link color
	// A spoiler touching runes [showA, showB] is drawn; any other is a flat
	// bar. showA < 0: none shown (the caret is elsewhere).
	showA, showB int
}

// hiddenRunes marks the runes of each spoiler the options leave hidden, or
// returns nil when the paragraph has none.
func (p *rpara) hiddenRunes(o paintOpts) []bool {
	var hid []bool
	for li := range p.lines {
		for _, f := range p.lines[li].frags {
			if !f.st.Spoiler {
				continue
			}
			if hid == nil {
				hid = make([]bool, p.n+1)
			}
			for k := f.a; k < f.b && k < p.n; k++ {
				hid[k] = true
			}
		}
	}
	if hid == nil {
		return nil
	}
	for a := 0; a < p.n; {
		if !hid[a] {
			a++
			continue
		}
		b := a
		for b < p.n && hid[b] {
			b++
		}
		if o.showA >= 0 && o.showA <= b && o.showB >= a {
			for k := a; k < b; k++ {
				hid[k] = false
			}
		}
		a = b
	}
	return hid
}

func (p *rpara) paint(gtx C, o paintOpts) {
	if o.clipBottom == 0 {
		o.clipBottom = 1 << 30
	}
	codeBg := cHover
	hidden := p.hiddenRunes(o)
	isHidden := func(f rfrag) bool { return hidden != nil && f.a < len(hidden) && hidden[f.a] }
	for li := range p.lines {
		l := &p.lines[li]
		if l.top+l.h < o.clipTop || l.top > o.clipBottom {
			continue
		}
		// Selection.
		last := li == len(p.lines)-1
		if (o.selA < o.selB || o.selNL) && o.selA <= l.b && o.selB >= l.a {
			sa, sb := max(o.selA, l.a), max(min(o.selB, l.b), max(o.selA, l.a))
			x0, x1 := l.xs[sa-l.a], l.xs[sb-l.a]
			if l.brk && o.selB > l.b || last && o.selNL {
				x1 += float32(p.px) * .3
			}
			if x1 > x0 {
				fillF(gtx, x0, l.top, x1, l.top+l.h, o.selColor)
			}
		}
		for _, f := range l.frags {
			if f.st.Spoiler {
				bg := cHover
				if isHidden(f) {
					bg = cSpoiler
				}
				r := image.Rect(int(f.x), int(l.base-f.asc), int(math.Ceil(float64(f.x+f.w))), int(math.Ceil(float64(l.base+f.desc))))
				rrect(gtx, r, gtx.Dp(3), bg)
				if isHidden(f) {
					continue
				}
			}
			if f.st.Mark {
				fillF(gtx, f.x, l.base-f.asc, f.x+f.w, l.base+f.desc, cMark)
			}
			if f.st.Code && p.ps.Font.Typeface != mono {
				pad := float32(gtx.Dp(3))
				r := image.Rect(int(f.x-pad), int(l.base-f.asc-1), int(math.Ceil(float64(f.x+f.w+pad))), int(math.Ceil(float64(l.base+f.desc+1))))
				rrect(gtx, r, gtx.Dp(4), codeBg)
			}
		}
		for _, f := range l.frags {
			if isHidden(f) {
				continue
			}
			col := p.ps.Color
			if f.st.Href != "" && o.links {
				col = cLink
			}
			gs := f.sh.glyphRange(f.sa, f.sa+(f.b-f.a))
			if len(gs) > 0 {
				org := f32.Pt(f.x, l.base)
				aff := f32.AffineId().Offset(org)
				if f.st.I {
					aff = f32.AffineId().Shear(f32.Point{}, -.2, 0).Offset(org)
				}
				t := op.Affine(aff).Push(gtx.Ops)
				path := shaper.Shape(gs)
				outline := clip.Outline{Path: path}.Op().Push(gtx.Ops)
				paint.ColorOp{Color: col}.Add(gtx.Ops)
				paint.PaintOp{}.Add(gtx.Ops)
				outline.Pop()
				if call := shaper.Bitmaps(gs); call != (op.CallOp{}) {
					call.Add(gtx.Ops)
				}
				t.Pop()
			}
			th := max(1, float32(f.px)/15)
			if f.st.U || f.st.Href != "" && o.links {
				y := l.base + max(1, float32(f.px)*.1)
				fillF(gtx, f.x, y, f.x+f.w, y+th, col)
			}
			if f.st.S {
				y := l.base - f.asc*.3
				fillF(gtx, f.x, y-th/2, f.x+f.w, y+th/2, col)
			}
		}
	}
}

func fillF(gtx C, x0, y0, x1, y1 float32, c color.NRGBA) {
	r := image.Rect(int(math.Floor(float64(x0))), int(math.Floor(float64(y0))), int(math.Ceil(float64(x1))), int(math.Ceil(float64(y1))))
	fill(gtx, r, c)
}

// ---- a simple styled label ----

// richLabel draws a wrapped string in one style, with an optional strike.
func richLabel(gtx C, s string, t Text, strike bool) D {
	if t.Size == 0 {
		t.Size = 15
	}
	lh := t.LineHeight
	if lh == 0 {
		lh = 1.3
	}
	runes := []rune(s)
	var styles []doc.Style
	if strike {
		styles = make([]doc.Style, len(runes))
		for i := range styles {
			styles[i].S = true
		}
	}
	p := layoutPara(gtx, runes, styles, paraStyle{Font: t.font(), Size: t.Size, LineH: lh, Color: t.Color}, gtx.Constraints.Max.X)
	p.paint(gtx, paintOpts{})
	w := float32(0)
	for _, l := range p.lines {
		w = max(w, l.xs[len(l.xs)-1])
	}
	return D{Size: image.Pt(max(gtx.Constraints.Min.X, int(math.Ceil(float64(w)))), int(math.Ceil(float64(p.h)))), Baseline: 0}
}
