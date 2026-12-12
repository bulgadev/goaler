package ui

import (
	"image"
	"image/color"
	"math"
	"time"

	"gioui.org/f32"
	"gioui.org/font"
	"gioui.org/io/pointer"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/op/paint"
	"gioui.org/text"
	"gioui.org/unit"
	"gioui.org/widget"
)

// shaper is the window's text shaper (UI goroutine only).
var shaper *text.Shaper

type (
	C = layout.Context
	D = layout.Dimensions
)

func fill(gtx C, r image.Rectangle, c color.NRGBA) {
	paint.FillShape(gtx.Ops, c, clip.Rect(r).Op())
}

func rrect(gtx C, r image.Rectangle, rad int, c color.NRGBA) {
	if c.A == 0 {
		return
	}
	paint.FillShape(gtx.Ops, c, clip.UniformRRect(r, rad).Op(gtx.Ops))
}

func circleAt(gtx C, center image.Point, rad int, c color.NRGBA) {
	r := image.Rect(center.X-rad, center.Y-rad, center.X+rad, center.Y+rad)
	paint.FillShape(gtx.Ops, c, clip.Ellipse(r).Op(gtx.Ops))
}

// border strokes a rounded rectangle inside r.
func border(gtx C, r image.Rectangle, rad, width int, c color.NRGBA) {
	if width <= 0 || c.A == 0 {
		return
	}
	w := float32(width)
	inset := w / 2
	var p clip.Path
	p.Begin(gtx.Ops)
	x0, y0 := float32(r.Min.X)+inset, float32(r.Min.Y)+inset
	x1, y1 := float32(r.Max.X)-inset, float32(r.Max.Y)-inset
	rr := float32(rad) - inset
	if rr < 0 {
		rr = 0
	}
	roundRectPath(&p, x0, y0, x1, y1, rr)
	paint.FillShape(gtx.Ops, c, clip.Stroke{Path: p.End(), Width: w}.Op())
}

// roundRectPath appends a closed rounded rectangle.
func roundRectPath(p *clip.Path, x0, y0, x1, y1, r float32) {
	const k = 0.5522847498
	if m := min(x1-x0, y1-y0) / 2; r > m {
		r = m
	}
	c := r * (1 - k)
	p.MoveTo(f32.Pt(x0+r, y0))
	p.LineTo(f32.Pt(x1-r, y0))
	p.CubeTo(f32.Pt(x1-c, y0), f32.Pt(x1, y0+c), f32.Pt(x1, y0+r))
	p.LineTo(f32.Pt(x1, y1-r))
	p.CubeTo(f32.Pt(x1, y1-c), f32.Pt(x1-c, y1), f32.Pt(x1-r, y1))
	p.LineTo(f32.Pt(x0+r, y1))
	p.CubeTo(f32.Pt(x0+c, y1), f32.Pt(x0, y1-c), f32.Pt(x0, y1-r))
	p.LineTo(f32.Pt(x0, y0+r))
	p.CubeTo(f32.Pt(x0, y0+c), f32.Pt(x0+c, y0), f32.Pt(x0+r, y0))
	p.Close()
}

// shadowLayer approximates a CSS box-shadow (offset y, blur, spread, all
// in dp) by stacking rounded rects whose alphas sum to a soft edge.
type shadowLayer struct {
	y, blur, spread float32
	alpha           float32
}

var (
	shadowCard   = []shadowLayer{{1, 2, 0, .3}, {2, 6, 2, .15}}
	shadowRaised = []shadowLayer{{2, 4, 0, .3}, {6, 12, 4, .15}}
	shadowDialog = []shadowLayer{{1, 3, 0, .3}, {4, 8, 3, .15}}
	shadowSoft   = []shadowLayer{{1, 3, 0, .1}, {6, 18, 0, .06}}
	shadowTab    = []shadowLayer{{1, 2, 0, .18}}
)

func shadow(gtx C, r image.Rectangle, rad int, layers []shadowLayer, opacity float32) {
	if opacity <= 0 {
		return
	}
	for _, l := range layers {
		blur := float32(gtx.Dp(unit.Dp(l.blur)))
		spread := float32(gtx.Dp(unit.Dp(l.spread)))
		dy := gtx.Dp(unit.Dp(l.y))
		steps := int(math.Max(2, math.Min(float64(blur), 8)))
		a := l.alpha * opacity / float32(steps)
		for i := range steps {
			// From the blur's inner edge out to its outer edge.
			t := (float32(i) + 0.5) / float32(steps)
			grow := int(math.Round(float64(spread + blur*(t-0.5))))
			rr := image.Rect(r.Min.X-grow, r.Min.Y-grow+dy, r.Max.X+grow, r.Max.Y+grow+dy)
			if rr.Dx() <= 0 || rr.Dy() <= 0 {
				continue
			}
			rd := rad + grow
			if rd < 0 {
				rd = 0
			}
			rrect(gtx, rr, rd, color.NRGBA{R: 60, G: 64, B: 67, A: uint8(math.Min(255, float64(a*255)+0.5))})
		}
	}
}

func withAlpha(c color.NRGBA, a float32) color.NRGBA {
	c.A = uint8(float32(c.A)*a + 0.5)
	return c
}

func mix(a, b color.NRGBA, t float32) color.NRGBA {
	if t <= 0 {
		return a
	}
	if t >= 1 {
		return b
	}
	l := func(x, y uint8) uint8 { return uint8(float32(x) + (float32(y)-float32(x))*t + 0.5) }
	return color.NRGBA{l(a.R, b.R), l(a.G, b.G), l(a.B, b.B), l(a.A, b.A)}
}

// over composites a translucent color onto an opaque one.
func over(bg, fg color.NRGBA) color.NRGBA {
	t := float32(fg.A) / 255
	fg.A = 255
	return mix(bg, fg, t)
}

func material(gtx C, c color.NRGBA) op.CallOp {
	m := op.Record(gtx.Ops)
	paint.ColorOp{Color: c}.Add(gtx.Ops)
	return m.Stop()
}

// scaleAround applies a scale about the center of a size.
func scaleAround(gtx C, size image.Point, s float32) op.TransformStack {
	c := f32.Pt(float32(size.X)/2, float32(size.Y)/2)
	return op.Affine(f32.Affine2D{}.Scale(c, f32.Pt(s, s))).Push(gtx.Ops)
}

// ---- text ----

type Text struct {
	Size     unit.Sp
	Weight   font.Weight
	Color    color.NRGBA
	Mono     bool
	MaxLines int
	Align    text.Alignment
	// LineHeight in multiples of Size (0 = font default).
	LineHeight float32
}

func (t Text) font() font.Font {
	f := font.Font{Typeface: sans, Weight: t.Weight}
	if t.Mono {
		f = font.Font{Typeface: mono}
		if t.Weight >= font.SemiBold {
			f.Weight = font.Bold
		}
	}
	return f
}

func (t Text) Layout(gtx C, s string) D {
	if t.Size == 0 {
		t.Size = 15
	}
	if t.Color.A == 0 {
		t.Color = cInk
	}
	l := widget.Label{MaxLines: t.MaxLines, Alignment: t.Align}
	if t.LineHeight > 0 {
		l.LineHeightScale = t.LineHeight
	}
	minY := gtx.Constraints.Min.Y
	if minY == 0 {
		return l.Layout(gtx, shaper, t.font(), t.Size, s, material(gtx, t.Color))
	}
	// Stretched vertically (a Flex row's cross size): center the text.
	gtx.Constraints.Min.Y = 0
	m := op.Record(gtx.Ops)
	d := l.Layout(gtx, shaper, t.font(), t.Size, s, material(gtx, t.Color))
	c := m.Stop()
	natural := d.Size.Y
	off := max(0, (minY-natural)/2)
	at(gtx, image.Pt(0, off), c)
	d.Size.Y = max(natural, minY)
	d.Baseline += d.Size.Y - natural - off
	return d
}

// One-line shortcuts.
func txt(size unit.Sp, w font.Weight, c color.NRGBA) Text {
	return Text{Size: size, Weight: w, Color: c, MaxLines: 1}
}

// measure lays a text out off-screen for its size.
func measure(gtx C, t Text, s string) image.Point {
	m := op.Record(gtx.Ops)
	gtx.Constraints.Min = image.Point{}
	d := t.Layout(gtx, s)
	m.Stop()
	return d.Size
}

// ---- animation ----

// tween eases a value toward a target (cubic-bezier(.2,0,0,1)-like).
type tween struct {
	from, to, cur float32
	start         time.Time
	dur           time.Duration
	init          bool
}

func (t *tween) Snap(v float32) { t.from, t.to, t.cur, t.init = v, v, v, true; t.start = time.Time{} }

// Animate sets the target and returns the current value, asking for frames
// while it moves.
func (t *tween) Animate(gtx C, target float32, dur time.Duration) float32 {
	if !t.init {
		t.Snap(target)
		return target
	}
	if target != t.to {
		t.from, t.to, t.start, t.dur = t.cur, target, gtx.Now, dur
	}
	if t.cur == t.to {
		return t.cur
	}
	p := float32(gtx.Now.Sub(t.start)) / float32(t.dur)
	if t.dur <= 0 || p >= 1 {
		t.cur = t.to
		return t.cur
	}
	if p < 0 {
		p = 0
	}
	t.cur = t.from + (t.to-t.from)*ease(p)
	gtx.Execute(op.InvalidateCmd{})
	return t.cur
}

// ease is an ease-out close to the web app's cubic-bezier(.2, 0, 0, 1).
func ease(p float32) float32 {
	q := 1 - p
	return 1 - q*q*q*q
}

func b2f(b bool) float32 {
	if b {
		return 1
	}
	return 0
}

// ---- layout helpers ----

func gap(dp unit.Dp) layout.FlexChild {
	return layout.Rigid(layout.Spacer{Width: dp, Height: dp}.Layout)
}

func vgap(dp unit.Dp) layout.Widget {
	return layout.Spacer{Height: dp}.Layout
}

// maxWidth centers w in at most dp width.
func maxWidth(gtx C, dp unit.Dp, w layout.Widget) D {
	mw := gtx.Dp(dp)
	full := gtx.Constraints.Max.X
	if full <= mw {
		return w(gtx)
	}
	gtx.Constraints.Max.X = mw
	gtx.Constraints.Min.X = min(gtx.Constraints.Min.X, mw)
	off := (full - mw) / 2
	t := op.Offset(image.Pt(off, 0)).Push(gtx.Ops)
	d := w(gtx)
	t.Pop()
	d.Size.X = full
	return d
}

// fixedSize lays w out in exactly the given size.
func fixedSize(gtx C, size image.Point, w layout.Widget) D {
	gtx.Constraints = layout.Exact(size)
	w(gtx)
	return D{Size: size}
}

// centerIn draws w centered in size.
func centerIn(gtx C, size image.Point, w layout.Widget) D {
	gtx.Constraints = layout.Exact(size)
	return layout.Center.Layout(gtx, w)
}

// rec records w for placing after measuring.
func rec(gtx C, w layout.Widget) (op.CallOp, D) {
	gtx.Constraints.Min = image.Point{}
	m := op.Record(gtx.Ops)
	d := w(gtx)
	return m.Stop(), d
}

func at(gtx C, p image.Point, c op.CallOp) {
	t := op.Offset(p).Push(gtx.Ops)
	c.Add(gtx.Ops)
	t.Pop()
}

func rotateAround(c image.Point, rad float32) f32.Affine2D {
	return f32.Affine2D{}.Rotate(f32.Pt(float32(c.X), float32(c.Y)), rad)
}

func opInvalidateAt(t time.Time) op.InvalidateCmd { return op.InvalidateCmd{At: t} }

type colorT = color.NRGBA

func colorNRGBA(r, g, b float32) color.NRGBA {
	c := func(v float32) uint8 { return uint8(clampf(v, 0, 255) + .5) }
	return color.NRGBA{c(r), c(g), c(b), 255}
}

func clipRRect(gtx C, r image.Rectangle, rad int) clip.Stack {
	return clip.UniformRRect(r, rad).Push(gtx.Ops)
}

func pointerDefault(gtx C) { pointer.CursorDefault.Add(gtx.Ops) }

func recOnly(gtx C, w layout.Widget) op.CallOp {
	c, _ := rec(gtx, w)
	return c
}
