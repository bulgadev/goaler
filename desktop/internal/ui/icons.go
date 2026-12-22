package ui

import (
	"image"
	"image/color"
	"math"
	"strconv"

	"gioui.org/f32"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/op/paint"
	"gioui.org/unit"
	"gioui.org/x/stroke"
)

// Icons are the web app's 24-unit stroked icons (internal/web/views/
// icons.templ), drawn from their SVG path data. A path prefixed "F" is
// filled instead of stroked.
type Icon struct {
	name  string
	parts []iconPart
}

type iconPart struct {
	fill bool
	segs []seg
}

type segKind uint8

const (
	segMove segKind = iota
	segLine
	segCube
	segClose
)

type seg struct {
	kind segKind
	p    [3]f32.Point
}

func circle(cx, cy, r float64) string {
	f := func(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }
	return "M" + f(cx-r) + "," + f(cy) + "a" + f(r) + "," + f(r) + " 0 1,0 " + f(2*r) + ",0a" + f(r) + "," + f(r) + " 0 1,0 " + f(-2*r) + ",0"
}

func newIcon(name string, paths ...string) *Icon {
	ic := &Icon{name: name}
	for _, p := range paths {
		fill := false
		if len(p) > 0 && p[0] == 'F' {
			fill, p = true, p[1:]
		}
		ic.parts = append(ic.parts, iconPart{fill: fill, segs: parsePath(p)})
	}
	return ic
}

const folderPath = "M20 20a2 2 0 0 0 2-2V8a2 2 0 0 0-2-2h-7.9a2 2 0 0 1-1.69-.9L9.6 3.9A2 2 0 0 0 7.93 3H4a2 2 0 0 0-2 2v13a2 2 0 0 0 2 2Z"
const pinPath = "M9 10.76a2 2 0 0 1-1.11 1.79l-1.78.9A2 2 0 0 0 5 15.24V16a1 1 0 0 0 1 1h12a1 1 0 0 0 1-1v-.76a2 2 0 0 0-1.11-1.79l-1.78-.9A2 2 0 0 1 15 10.76V7a1 1 0 0 1 1-1 2 2 0 0 0 0-4H8a2 2 0 0 0 0 4 1 1 0 0 1 1 1z"

var (
	icPlus       = newIcon("plus", "M12 5v14M5 12h14")
	icMinus      = newIcon("minus", "M5 12h14")
	icCheck      = newIcon("check", "M20 6 9 17l-5-5")
	icClose      = newIcon("close", "M18 6 6 18M6 6l12 12")
	icNote       = newIcon("note", "M16 3H5a2 2 0 0 0-2 2v14a2 2 0 0 0 2 2h14a2 2 0 0 0 2-2V8Z", "M15 3v4a2 2 0 0 0 2 2h4")
	icGoal       = newIcon("goal", circle(12, 12, 9), "m8.5 12 2.5 2.5 4.5-5")
	icPin        = newIcon("pin", "M12 17v5", pinPath)
	icPinFilled  = newIcon("pin-filled", "M12 17v5", "F"+pinPath, pinPath)
	icTrash      = newIcon("trash", "M3 6h18", "M19 6v14a2 2 0 0 1-2 2H7a2 2 0 0 1-2-2V6", "M8 6V4a2 2 0 0 1 2-2h4a2 2 0 0 1 2 2v2")
	icGear       = newIcon("gear", "M12.22 2h-.44a2 2 0 0 0-2 2v.18a2 2 0 0 1-1 1.73l-.43.25a2 2 0 0 1-2 0l-.15-.08a2 2 0 0 0-2.73.73l-.22.38a2 2 0 0 0 .73 2.73l.15.1a2 2 0 0 1 1 1.72v.51a2 2 0 0 1-1 1.74l-.15.09a2 2 0 0 0-.73 2.73l.22.38a2 2 0 0 0 2.73.73l.15-.08a2 2 0 0 1 2 0l.43.25a2 2 0 0 1 1 1.73V20a2 2 0 0 0 2 2h.44a2 2 0 0 0 2-2v-.18a2 2 0 0 1 1-1.73l.43-.25a2 2 0 0 1 2 0l.15.08a2 2 0 0 0 2.73-.73l.22-.39a2 2 0 0 0-.73-2.73l-.15-.08a2 2 0 0 1-1-1.74v-.5a2 2 0 0 1 1-1.74l.15-.09a2 2 0 0 0 .73-2.73l-.22-.38a2 2 0 0 0-2.73-.73l-.15.08a2 2 0 0 1-2 0l-.43-.25a2 2 0 0 1-1-1.73V4a2 2 0 0 0-2-2z", circle(12, 12, 3))
	icBack       = newIcon("back", "m12 19-7-7 7-7", "M19 12H5")
	icChevron    = newIcon("chevron", "m9 18 6-6-6-6")
	icChevDown   = newIcon("chevron-down", "m6 9 6 6 6-6")
	icLock       = newIcon("lock", "M6 11h12a2 2 0 0 1 2 2v6a2 2 0 0 1-2 2H6a2 2 0 0 1-2-2v-6a2 2 0 0 1 2-2z", "M8 11V7a4 4 0 0 1 8 0v4")
	icStar       = newIcon("star", "FM12 2.5l2.9 6 6.6.9-4.8 4.6 1.2 6.5L12 17.4l-5.9 3.1 1.2-6.5L2.5 9.4l6.6-.9z")
	icListUl     = newIcon("list-ul", "M9 6h11", "M9 12h11", "M9 18h11", "F"+circle(4.5, 6, 1.5), "F"+circle(4.5, 12, 1.5), "F"+circle(4.5, 18, 1.5))
	icListOl     = newIcon("list-ol", "M10 6h10", "M10 12h10", "M10 18h10", "M4 6h1v4", "M4 10h2", "M6 18H4c0-1 2-2 2-3s-1-1.5-2-1")
	icQuote      = newIcon("quote", "M10 11H6a1 1 0 0 1-1-1V7a1 1 0 0 1 1-1h3a1 1 0 0 1 1 1v6c0 2.667-1.333 4.333-4 5", "M19 11h-4a1 1 0 0 1-1-1V7a1 1 0 0 1 1-1h3a1 1 0 0 1 1 1v6c0 2.667-1.333 4.333-4 5")
	icCode       = newIcon("code", "M16 18l6-6-6-6", "M8 6l-6 6 6 6")
	icEye        = newIcon("eye", "M2.06 12.35a1 1 0 0 1 0-.7 10.75 10.75 0 0 1 19.88 0 1 1 0 0 1 0 .7 10.75 10.75 0 0 1-19.88 0Z", circle(12, 12, 3))
	icEyeOff     = newIcon("eye-off", "M10.73 5.08A10.74 10.74 0 0 1 21.94 11.65a1 1 0 0 1 0 .7 10.75 10.75 0 0 1-1.44 2.49", "M14.08 14.16a3 3 0 0 1-4.24-4.24", "M17.48 17.5A10.75 10.75 0 0 1 2.06 12.35a1 1 0 0 1 0-.7 10.75 10.75 0 0 1 4.45-5.14", "m2 2 20 20")
	icMenu       = newIcon("menu", "M4 7h16", "M4 12h16", "M4 17h16")
	icFolder     = newIcon("folder", folderPath)
	icFolderPlus = newIcon("folder-plus", "M12 10v6", "M9 13h6", folderPath)
	icEdit       = newIcon("edit", "M17 3a2.85 2.83 0 1 1 4 4L7.5 20.5 2 22l1.5-5.5Z")
	icMove       = newIcon("move", folderPath, "M10 13h6", "m13 10 3 3-3 3")
	icDownload   = newIcon("download", "M21 15v4a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2v-4", "M7 10l5 5 5-5", "M12 15V3")
	icCopy       = newIcon("copy", "M11 9h9a2 2 0 0 1 2 2v9a2 2 0 0 1-2 2h-9a2 2 0 0 1-2-2v-9a2 2 0 0 1 2-2z", "M5 15H4a2 2 0 0 1-2-2V4a2 2 0 0 1 2-2h9a2 2 0 0 1 2 2v1")
	icIndent     = newIcon("indent", "M21 6H11", "M21 12H11", "M21 18H11", "m3 8 4 4-4 4")
	icOutdent    = newIcon("outdent", "M21 6H11", "M21 12H11", "M21 18H11", "m7 8-4 4 4 4")
	icLink       = newIcon("link", "M10 13a5 5 0 0 0 7.54.54l3-3a5 5 0 0 0-7.07-7.07l-1.72 1.71", "M14 11a5 5 0 0 0-7.54-.54l-3 3a5 5 0 0 0 7.07 7.07l1.71-1.71")
	icMore       = newIcon("more", "F"+circle(12, 5, 1.6), "F"+circle(12, 12, 1.6), "F"+circle(12, 19, 1.6))
	icUndo       = newIcon("undo", "M9 14 4 9l5-5", "M4 9h10.5a5.5 5.5 0 0 1 0 11H11")
	icRedo       = newIcon("redo", "m15 14 5-5-5-5", "M20 9H9.5a5.5 5.5 0 0 0 0 11H13")
	icImage      = newIcon("image", "M5 3h14a2 2 0 0 1 2 2v14a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2z", circle(9, 9, 2), "m21 15-3.09-3.09a2 2 0 0 0-2.82 0L6 21")
	icPalette    = newIcon("palette", circle(12, 12, 9), "F"+circle(7.5, 10.5, 1.2), "F"+circle(10.5, 7, 1.2), "F"+circle(15, 7.5, 1.2), "F"+circle(17, 11.5, 1.2))
	icCloud      = newIcon("cloud-off", "m2 2 20 20", "M5.78 5.78A7 7 0 0 0 9 19h8.5a4.5 4.5 0 0 0 1.31-.2", "M21.53 16.5A4.5 4.5 0 0 0 17.5 10h-1.79A7 7 0 0 0 10.14 5.07")
	icBrandCheck = newIcon("brand", "M9 16.5l4.5 4.5L23 11.5")
	icDelBack    = newIcon("backspace", "M21 4H8l-7 8 7 8h13a2 2 0 0 0 2-2V6a2 2 0 0 0-2-2z", "M18 9l-6 6", "M12 9l6 6")
)

// ---- SVG path parsing ----

type pathLexer struct {
	s string
	i int
}

func (l *pathLexer) skip() {
	for l.i < len(l.s) && (l.s[l.i] == ' ' || l.s[l.i] == ',' || l.s[l.i] == '\n' || l.s[l.i] == '\t') {
		l.i++
	}
}

func (l *pathLexer) cmd() (byte, bool) {
	l.skip()
	if l.i < len(l.s) {
		c := l.s[l.i]
		if c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' {
			if c != 'e' && c != 'E' {
				l.i++
				return c, true
			}
		}
	}
	return 0, false
}

func (l *pathLexer) hasNum() bool {
	l.skip()
	if l.i >= len(l.s) {
		return false
	}
	c := l.s[l.i]
	return c == '-' || c == '+' || c == '.' || c >= '0' && c <= '9'
}

func (l *pathLexer) num() float64 {
	l.skip()
	start := l.i
	if l.i < len(l.s) && (l.s[l.i] == '-' || l.s[l.i] == '+') {
		l.i++
	}
	dot := false
	for l.i < len(l.s) {
		c := l.s[l.i]
		if c >= '0' && c <= '9' {
			l.i++
		} else if c == '.' && !dot {
			dot = true
			l.i++
		} else if (c == 'e' || c == 'E') && l.i+1 < len(l.s) {
			l.i++
			if l.s[l.i] == '-' || l.s[l.i] == '+' {
				l.i++
			}
		} else {
			break
		}
	}
	v, _ := strconv.ParseFloat(l.s[start:l.i], 64)
	return v
}

// flag reads an arc flag, which may be packed with no separator ("01").
func (l *pathLexer) flag() bool {
	l.skip()
	if l.i < len(l.s) {
		c := l.s[l.i]
		l.i++
		return c == '1'
	}
	return false
}

func parsePath(s string) []seg {
	l := &pathLexer{s: s}
	var out []seg
	var cur, start, lastCtrl f32.Point
	var prev byte
	pt := func(x, y float64) f32.Point { return f32.Pt(float32(x), float32(y)) }
	line := func(p f32.Point) { out = append(out, seg{kind: segLine, p: [3]f32.Point{p}}); cur = p }
	cube := func(c1, c2, p f32.Point) {
		out = append(out, seg{kind: segCube, p: [3]f32.Point{c1, c2, p}})
		lastCtrl, cur = c2, p
	}
	var c byte
	for {
		if nc, ok := l.cmd(); ok {
			c = nc
		} else if !l.hasNum() || c == 0 {
			break
		}
		rel := c >= 'a'
		base := f32.Point{}
		if rel {
			base = cur
		}
		switch c | 0x20 {
		case 'm':
			p := base.Add(pt(l.num(), l.num()))
			out = append(out, seg{kind: segMove, p: [3]f32.Point{p}})
			cur, start = p, p
			// Following pairs are implicit line-tos.
			if rel {
				c = 'l'
			} else {
				c = 'L'
			}
		case 'l':
			line(base.Add(pt(l.num(), l.num())))
		case 'h':
			x := float32(l.num())
			if rel {
				x += cur.X
			}
			line(f32.Pt(x, cur.Y))
		case 'v':
			y := float32(l.num())
			if rel {
				y += cur.Y
			}
			line(f32.Pt(cur.X, y))
		case 'c':
			c1 := base.Add(pt(l.num(), l.num()))
			c2 := base.Add(pt(l.num(), l.num()))
			cube(c1, c2, base.Add(pt(l.num(), l.num())))
		case 's':
			c1 := cur
			if p := prev | 0x20; p == 'c' || p == 's' {
				c1 = cur.Mul(2).Sub(lastCtrl)
			}
			c2 := base.Add(pt(l.num(), l.num()))
			cube(c1, c2, base.Add(pt(l.num(), l.num())))
		case 'q':
			q := base.Add(pt(l.num(), l.num()))
			p := base.Add(pt(l.num(), l.num()))
			cube(cur.Add(q.Sub(cur).Mul(2.0/3)), p.Add(q.Sub(p).Mul(2.0/3)), p)
		case 'a':
			rx, ry, rot := l.num(), l.num(), l.num()
			large, sweep := l.flag(), l.flag()
			p := base.Add(pt(l.num(), l.num()))
			for _, cb := range arcToCubics(cur, p, rx, ry, rot, large, sweep) {
				cube(cb[0], cb[1], cb[2])
			}
			cur = p
		case 'z':
			out = append(out, seg{kind: segClose})
			cur = start
		}
		prev = c
		if c|0x20 == 'z' {
			c = 0
		}
	}
	return out
}

// arcToCubics converts an SVG endpoint arc to cubic Béziers.
func arcToCubics(p0, p1 f32.Point, rx, ry, rotDeg float64, large, sweep bool) [][3]f32.Point {
	x0, y0, x1, y1 := float64(p0.X), float64(p0.Y), float64(p1.X), float64(p1.Y)
	if rx == 0 || ry == 0 || (x0 == x1 && y0 == y1) {
		return [][3]f32.Point{{p0, p1, p1}}
	}
	rx, ry = math.Abs(rx), math.Abs(ry)
	phi := rotDeg * math.Pi / 180
	cos, sin := math.Cos(phi), math.Sin(phi)
	dx, dy := (x0-x1)/2, (y0-y1)/2
	x1p := cos*dx + sin*dy
	y1p := -sin*dx + cos*dy
	if lam := x1p*x1p/(rx*rx) + y1p*y1p/(ry*ry); lam > 1 {
		s := math.Sqrt(lam)
		rx, ry = rx*s, ry*s
	}
	num := rx*rx*ry*ry - rx*rx*y1p*y1p - ry*ry*x1p*x1p
	den := rx*rx*y1p*y1p + ry*ry*x1p*x1p
	co := 0.0
	if den != 0 && num > 0 {
		co = math.Sqrt(num / den)
	}
	if large == sweep {
		co = -co
	}
	cxp, cyp := co*rx*y1p/ry, -co*ry*x1p/rx
	cx := cos*cxp - sin*cyp + (x0+x1)/2
	cy := sin*cxp + cos*cyp + (y0+y1)/2
	ang := func(ux, uy, vx, vy float64) float64 {
		a := math.Atan2(ux*vy-uy*vx, ux*vx+uy*vy)
		return a
	}
	t1 := ang(1, 0, (x1p-cxp)/rx, (y1p-cyp)/ry)
	dt := ang((x1p-cxp)/rx, (y1p-cyp)/ry, (-x1p-cxp)/rx, (-y1p-cyp)/ry)
	if !sweep && dt > 0 {
		dt -= 2 * math.Pi
	} else if sweep && dt < 0 {
		dt += 2 * math.Pi
	}
	n := int(math.Ceil(math.Abs(dt) / (math.Pi / 2)))
	if n < 1 {
		n = 1
	}
	step := dt / float64(n)
	k := 4.0 / 3 * math.Tan(step/4)
	point := func(t float64) (float64, float64) {
		x, y := rx*math.Cos(t), ry*math.Sin(t)
		return cos*x - sin*y + cx, sin*x + cos*y + cy
	}
	deriv := func(t float64) (float64, float64) {
		x, y := -rx*math.Sin(t), ry*math.Cos(t)
		return cos*x - sin*y, sin*x + cos*y
	}
	out := make([][3]f32.Point, 0, n)
	t := t1
	for range n {
		ax, ay := point(t)
		bx, by := point(t + step)
		dax, day := deriv(t)
		dbx, dby := deriv(t + step)
		out = append(out, [3]f32.Point{
			f32.Pt(float32(ax+k*dax), float32(ay+k*day)),
			f32.Pt(float32(bx-k*dbx), float32(by-k*dby)),
			f32.Pt(float32(bx), float32(by)),
		})
		t += step
	}
	out[n-1][2] = p1
	return out
}

// ---- drawing ----

type iconKey struct {
	ic    *Icon
	px    int
	width float32
}

// iconCache keeps built outlines in an op list that lives across frames.
var iconCache = struct {
	ops   *op.Ops
	shape map[iconKey][]iconShape
}{ops: new(op.Ops), shape: map[iconKey][]iconShape{}}

type iconShape struct {
	clip clip.Op
}

func (ic *Icon) shapes(px int, width float32) []iconShape {
	k := iconKey{ic, px, width}
	if s, ok := iconCache.shape[k]; ok {
		return s
	}
	if len(iconCache.shape) > 600 {
		iconCache.ops = new(op.Ops)
		iconCache.shape = map[iconKey][]iconShape{}
	}
	ops := iconCache.ops
	sc := float32(px) / 24
	var out []iconShape
	for _, part := range ic.parts {
		if part.fill {
			var p clip.Path
			p.Begin(ops)
			for _, s := range part.segs {
				switch s.kind {
				case segMove:
					p.MoveTo(s.p[0].Mul(sc))
				case segLine:
					p.LineTo(s.p[0].Mul(sc))
				case segCube:
					p.CubeTo(s.p[0].Mul(sc), s.p[1].Mul(sc), s.p[2].Mul(sc))
				case segClose:
					p.Close()
				}
			}
			out = append(out, iconShape{clip.Outline{Path: p.End()}.Op()})
			continue
		}
		var sp stroke.Path
		var start f32.Point
		for _, s := range part.segs {
			switch s.kind {
			case segMove:
				start = s.p[0].Mul(sc)
				sp.Segments = append(sp.Segments, stroke.MoveTo(start))
			case segLine:
				sp.Segments = append(sp.Segments, stroke.LineTo(s.p[0].Mul(sc)))
			case segCube:
				sp.Segments = append(sp.Segments, stroke.CubeTo(s.p[0].Mul(sc), s.p[1].Mul(sc), s.p[2].Mul(sc)))
			case segClose:
				sp.Segments = append(sp.Segments, stroke.LineTo(start))
			}
		}
		out = append(out, iconShape{stroke.Stroke{Path: sp, Width: width * sc, Cap: stroke.RoundCap, Join: stroke.RoundJoin}.Op(ops)})
	}
	iconCache.shape[k] = out
	return out
}

// Layout draws the icon size dp square in col.
func (ic *Icon) Layout(gtx layout.Context, size unit.Dp, col color.NRGBA) layout.Dimensions {
	return ic.LayoutW(gtx, size, 2, col)
}

// LayoutW draws with a stroke width in 24-unit icon space.
func (ic *Icon) LayoutW(gtx layout.Context, size unit.Dp, width float32, col color.NRGBA) layout.Dimensions {
	px := gtx.Dp(size)
	for _, s := range ic.shapes(px, width) {
		paint.FillShape(gtx.Ops, col, s.clip)
	}
	return layout.Dimensions{Size: image.Pt(px, px)}
}
