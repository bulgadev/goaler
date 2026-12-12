package ui

import (
	"image"
	"image/color"
	"time"

	"gioui.org/font"
	"gioui.org/io/key"
	"gioui.org/io/pointer"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/text"
	"gioui.org/unit"
	"gioui.org/widget"
)

// Btn is anything clickable: it tracks hover and press for the web app's
// .12s fades and the slight press-in scale.
type Btn struct {
	widget.Clickable
	hov, prs tween
}

// layout wraps w (given hover and press amounts, 0..1) in the clickable
// area with a pointer cursor and a press scale of 1-shrink.
func (b *Btn) layout(gtx C, shrink float32, w func(gtx C, hover, press float32) D) D {
	hover := b.hov.Animate(gtx, b2f(b.Hovered() && gtx.Enabled()), 120*time.Millisecond)
	press := b.prs.Animate(gtx, b2f(b.Pressed()), 80*time.Millisecond)
	return b.Clickable.Layout(gtx, func(gtx C) D {
		if gtx.Enabled() {
			pointer.CursorPointer.Add(gtx.Ops)
		}
		if shrink == 0 || press == 0 {
			return w(gtx, hover, press)
		}
		c, d := rec(gtx, func(gtx C) D { return w(gtx, hover, press) })
		t := scaleAround(gtx, d.Size, 1-shrink*press)
		c.Add(gtx.Ops)
		t.Pop()
		return d
	})
}

// lastPress is where the last press landed inside the button.
func (b *Btn) lastPress() image.Point {
	h := b.History()
	if len(h) == 0 {
		return image.Point{}
	}
	return h[len(h)-1].Position
}

func enabled(gtx C, on bool) C {
	if !on {
		return gtx.Disabled()
	}
	return gtx
}

type btnKind int

const (
	btnPrimary btnKind = iota
	btnSecondary
	btnText
	btnDanger
)

type ButtonStyle struct {
	Kind  btnKind
	Small bool
	Full  bool // stretch to the available width
	Icon  *Icon
	Off   bool // disabled (busy)
}

// Button draws the web's .btn-primary / .btn-secondary / .text-btn.
func Button(gtx C, b *Btn, label string, st ButtonStyle) D {
	gtx = enabled(gtx, !st.Off)
	padX, padY, size := unit.Dp(18), unit.Dp(10), unit.Sp(15)
	rad := gtx.Dp(8)
	if st.Small {
		padX, padY, size = 14, 8, 14
	}
	if st.Kind == btnText {
		padX, padY, rad = 22, 8, gtx.Dp(4)
	}
	shrink := float32(.02)
	if st.Kind == btnText {
		shrink = .03
	}
	return b.layout(gtx, shrink, func(gtx C, hover, press float32) D {
		alpha := float32(1)
		if st.Off {
			alpha = .55
		}
		ink := cInk
		if st.Kind == btnDanger {
			ink = cDanger
		}
		content := func(gtx C) D {
			gtx.Constraints.Min = image.Point{}
			return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
				layout.Rigid(func(gtx C) D {
					if st.Icon == nil {
						return D{}
					}
					return st.Icon.Layout(gtx, 18, withAlpha(ink, alpha))
				}),
				layout.Rigid(func(gtx C) D {
					if st.Icon == nil {
						return D{}
					}
					return layout.Spacer{Width: 8}.Layout(gtx)
				}),
				layout.Rigid(func(gtx C) D {
					return txt(size, font.Medium, withAlpha(ink, alpha)).Layout(gtx, label)
				}),
			)
		}
		inset := layout.Inset{Left: padX, Right: padX, Top: padY, Bottom: padY}
		c, d := rec(gtx, func(gtx C) D { return inset.Layout(gtx, content) })
		size := d.Size
		if st.Full {
			size.X = max(size.X, gtx.Constraints.Max.X)
		}
		size.X = max(size.X, gtx.Constraints.Min.X)
		r := image.Rectangle{Max: size}
		switch st.Kind {
		case btnPrimary:
			shadow(gtx, r, rad, []shadowLayer{{1, 2, 0, .2}}, alpha)
			rrect(gtx, r, rad, mix(cAccent, rgb(0xf3b604), hover))
			border(gtx, r, rad, gtx.Dp(1), argb(0x14202124))
		case btnSecondary, btnDanger:
			rrect(gtx, r, rad, mix(cBg, cHover, hover))
			border(gtx, r, rad, gtx.Dp(1), cLine)
		case btnText:
			rrect(gtx, r, rad, withAlpha(cIconHover, hover))
		}
		at(gtx, image.Pt((size.X-d.Size.X)/2, 0), c)
		return D{Size: size}
	})
}

// IconButton is the round .icon-btn (36dp, muted, ink on hover).
func IconButton(gtx C, b *Btn, ic *Icon, st IconStyle) D {
	if st.Size == 0 {
		st.Size = 36
	}
	if st.Icon == 0 {
		st.Icon = 20
	}
	if st.Color.A == 0 {
		st.Color = cMuted
	}
	if st.Hover.A == 0 {
		st.Hover = cInk
	}
	gtx = enabled(gtx, !st.Off)
	return b.layout(gtx, .08, func(gtx C, hover, press float32) D {
		s := gtx.Dp(st.Size)
		sz := image.Pt(s, s)
		bg := st.Bg
		if st.Active {
			bg = st.ActiveBg
		}
		circleAt(gtx, image.Pt(s/2, s/2), s/2, over2(bg, withAlpha(cIconHover, hover)))
		col := mix(st.Color, st.Hover, hover)
		if st.Active && st.ActiveColor.A != 0 {
			col = st.ActiveColor
		}
		if st.Off {
			col = withAlpha(col, .4)
		}
		return centerIn(gtx, sz, func(gtx C) D { return ic.LayoutW(gtx, st.Icon, max(st.Stroke, 2), col) })
	})
}

type IconStyle struct {
	Size, Icon   unit.Dp
	Stroke       float32
	Color, Hover color.NRGBA
	Bg           color.NRGBA
	Active       bool
	ActiveBg     color.NRGBA
	ActiveColor  color.NRGBA
	Off          bool
}

// over2 layers fg over bg where bg may itself be transparent.
func over2(bg, fg color.NRGBA) color.NRGBA {
	if bg.A == 0 {
		return fg
	}
	if bg.A == 255 {
		return over(bg, fg)
	}
	return mix(bg, color.NRGBA{fg.R, fg.G, fg.B, max(bg.A, fg.A)}, float32(fg.A)/255)
}

// Link is inline clickable text (the web's "a" in auth footers).
func Link(gtx C, b *Btn, label string, size unit.Sp, col color.NRGBA) D {
	return b.layout(gtx, 0, func(gtx C, hover, press float32) D {
		d := txt(size, font.Medium, col).Layout(gtx, label)
		if hover > 0 {
			y := d.Size.Y - gtx.Dp(2)
			fill(gtx, image.Rect(0, y, d.Size.X, y+max(1, gtx.Dp(1))), withAlpha(col, hover))
		}
		return d
	})
}

// ---- text inputs ----

type Input struct {
	widget.Editor
	Hint string
	foc  tween
}

func NewInput(hint string, singleLine bool) *Input {
	in := &Input{Hint: hint}
	in.SingleLine = singleLine
	in.Submit = singleLine
	return in
}

func NewPassword(hint string) *Input {
	in := NewInput(hint, true)
	in.Mask = '•'
	return in
}

// Submitted reports Enter in a single-line input.
func (in *Input) Submitted(gtx C) bool {
	sub := false
	for {
		e, ok := in.Editor.Update(gtx)
		if !ok {
			break
		}
		if _, ok := e.(widget.SubmitEvent); ok {
			sub = true
		}
	}
	return sub
}

func (in *Input) Focus(gtx C) { gtx.Execute(key.FocusCmd{Tag: &in.Editor}) }

func (in *Input) Focused(gtx C) bool { return gtx.Focused(&in.Editor) }

type InputStyle struct {
	Size   unit.Sp
	Weight font.Weight
	Mono   bool
	Bare   bool // no box (dialog sheets, titles)
	Color  color.NRGBA
	Hint   color.NRGBA
	// LineHeight in multiples of Size.
	LineHeight float32
	MinLines   int
}

// Layout draws the web's input box (.field input) or a bare editor.
func (in *Input) Layout(gtx C, st InputStyle) D {
	if st.Size == 0 {
		st.Size = 15
	}
	if st.Color.A == 0 {
		st.Color = cInk
	}
	if st.Hint.A == 0 {
		st.Hint = cFaint
	}
	if st.LineHeight > 0 {
		in.LineHeightScale = st.LineHeight
	}
	f := Text{Weight: st.Weight, Mono: st.Mono}.font()
	editor := func(gtx C) D {
		gtx.Constraints.Min.Y = 0
		if st.MinLines > 0 {
			lh := gtx.Sp(st.Size)
			if st.LineHeight > 0 {
				lh = int(float32(lh) * st.LineHeight)
			} else {
				lh = int(float32(lh) * 1.2)
			}
			gtx.Constraints.Min.Y = min(lh*st.MinLines, gtx.Constraints.Max.Y)
		}
		gtx.Constraints.Min.X = gtx.Constraints.Max.X
		var hint op.CallOp
		showHint := in.Len() == 0 && in.Hint != ""
		if showHint {
			hint, _ = rec(gtx, func(gtx C) D {
				return Text{Size: st.Size, Weight: st.Weight, Mono: st.Mono, Color: st.Hint, LineHeight: st.LineHeight}.Layout(gtx, in.Hint)
			})
		}
		d := in.Editor.Layout(gtx, shaper, f, st.Size, material(gtx, st.Color), material(gtx, cSelection))
		if showHint {
			hint.Add(gtx.Ops)
		}
		return d
	}
	if st.Bare {
		return editor(gtx)
	}
	focus := in.foc.Animate(gtx, b2f(in.Focused(gtx)), 120*time.Millisecond)
	inset := layout.Inset{Left: 12, Right: 12, Top: 10, Bottom: 10}
	c, d := rec(gtx, func(gtx C) D { return inset.Layout(gtx, editor) })
	r := image.Rectangle{Max: d.Size}
	rad := gtx.Dp(8)
	if focus > 0 {
		ring := gtx.Dp(2)
		rrect(gtx, r.Inset(-ring), rad+ring, withAlpha(argb(0x59fbbc04), focus))
	}
	rrect(gtx, r, rad, cBg)
	border(gtx, r, rad, gtx.Dp(1), mix(cLine, cInk, focus))
	c.Add(gtx.Ops)
	return d
}

// ---- toggles ----

type Toggle struct {
	Btn
	knob tween
}

// Switch is the iOS-style .switch (51x31). It reports a click; the owner
// flips the value.
func (t *Toggle) Switch(gtx C, on bool) D {
	k := t.knob.Animate(gtx, b2f(on), 200*time.Millisecond)
	w, h := gtx.Dp(51), gtx.Dp(31)
	r := image.Rect(0, 0, w, h)
	rrect(gtx, r, h/2, mix(rgb(0xe9e9ea), cAccent, k))
	ks := gtx.Dp(27)
	x := gtx.Dp(2) + int(k*float32(gtx.Dp(20)))
	kr := image.Rect(x, gtx.Dp(2), x+ks, gtx.Dp(2)+ks)
	shadow(gtx, kr, ks/2, []shadowLayer{{3, 8, 0, .15 / .3 * .3}, {3, 1, 0, .06}}, .8)
	rrect(gtx, kr, ks/2, cBg)
	return D{Size: image.Pt(w, h)}
}

// Checkbox draws an 18dp box; accent fill with a check when on.
func Checkbox(gtx C, on bool, hover float32) D {
	s := gtx.Dp(18)
	r := image.Rect(0, 0, s, s)
	rad := gtx.Dp(3)
	if on {
		rrect(gtx, r, rad, cAccent)
		t := op.Offset(image.Pt(gtx.Dp(2), gtx.Dp(2))).Push(gtx.Ops)
		icCheck.LayoutW(gtx, 14, 3.2, cInk)
		t.Pop()
	} else {
		rrect(gtx, r, rad, cBg)
		border(gtx, r, rad, max(1, gtx.Dp(1.5)), mix(cFaint, cMuted, hover))
	}
	return D{Size: image.Pt(s, s)}
}

// Chip is the web's .chip radio.
func Chip(gtx C, b *Btn, label string, selected bool) D {
	return b.layout(gtx, .04, func(gtx C, hover, press float32) D {
		col := cMuted
		if selected {
			col = cInk
		}
		in := layout.Inset{Left: 14, Right: 14, Top: 5, Bottom: 5}
		c, d := rec(gtx, func(gtx C) D {
			return in.Layout(gtx, func(gtx C) D { return txt(14, font.Normal, col).Layout(gtx, label) })
		})
		r := image.Rectangle{Max: d.Size}
		rad := gtx.Dp(8)
		if selected {
			rrect(gtx, r, rad, cChip)
		} else {
			rrect(gtx, r, rad, mix(cBg, cHover, hover))
			border(gtx, r, rad, gtx.Dp(1), cLine)
		}
		c.Add(gtx.Ops)
		return d
	})
}

// Swatch is a note color circle.
func Swatch(gtx C, b *Btn, c color.NRGBA, selected bool) D {
	return b.layout(gtx, .06, func(gtx C, hover, press float32) D {
		s := gtx.Dp(26)
		grow := hover * .06 * float32(s)
		g := int(grow / 2)
		r := image.Rect(-g, -g, s+g, s+g)
		rrect(gtx, r, r.Dx()/2, c)
		border(gtx, r, r.Dx()/2, gtx.Dp(1), argb(0x1f000000))
		bw := gtx.Dp(2)
		switch {
		case selected:
			border(gtx, r, r.Dx()/2, bw, cInk)
		case hover > 0:
			border(gtx, r, r.Dx()/2, bw, withAlpha(cFaint, hover))
		}
		return D{Size: image.Pt(s, s)}
	})
}

// ---- rows (settings groups) ----

// Group draws the bordered, rounded settings card around rows.
func Group(gtx C, rows ...layout.FlexChild) D {
	c, d := rec(gtx, func(gtx C) D {
		gtx.Constraints.Min.X = gtx.Constraints.Max.X
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx, rows...)
	})
	r := image.Rectangle{Max: d.Size}
	rad := gtx.Dp(8)
	defer clip.UniformRRect(r, rad).Push(gtx.Ops).Pop()
	c.Add(gtx.Ops)
	border(gtx, r, rad, gtx.Dp(1), cLine)
	return d
}

// Row is one .row: hover background, padding 14x16, a top rule unless first.
func Row(gtx C, b *Btn, first bool, content layout.Widget) D {
	return b.layout(gtx, 0, func(gtx C, hover, press float32) D {
		c, d := rec(gtx, func(gtx C) D {
			gtx.Constraints.Min.X = gtx.Constraints.Max.X
			return layout.Inset{Left: 16, Right: 16, Top: 14, Bottom: 14}.Layout(gtx, content)
		})
		r := image.Rectangle{Max: d.Size}
		fill(gtx, r, withAlpha(cHover, hover))
		if !first {
			fill(gtx, image.Rect(0, 0, d.Size.X, max(1, gtx.Dp(1))), cLine)
		}
		c.Add(gtx.Ops)
		return d
	})
}

func rule(gtx C) D {
	h := max(1, gtx.Dp(1))
	fill(gtx, image.Rect(0, 0, gtx.Constraints.Max.X, h), cLine)
	return D{Size: image.Pt(gtx.Constraints.Max.X, h)}
}

// Message is the web's .settings-msg / .auth-error box.
func Message(gtx C, s string, ok bool) D {
	bg, fg := cDangerSoft, cErrInk
	if ok {
		bg, fg = cOkBg, cOkInk
	}
	c, d := rec(gtx, func(gtx C) D {
		gtx.Constraints.Min.X = gtx.Constraints.Max.X
		return layout.Inset{Left: 12, Right: 12, Top: 10, Bottom: 10}.Layout(gtx, func(gtx C) D {
			return Text{Size: 14, Color: fg}.Layout(gtx, s)
		})
	})
	rrect(gtx, image.Rectangle{Max: d.Size}, gtx.Dp(8), bg)
	c.Add(gtx.Ops)
	return d
}

// FieldLabel is a label above an input (".field span": 14/500).
func FieldLabel(gtx C, label, small string) D {
	return layout.Flex{Alignment: layout.Baseline}.Layout(gtx,
		layout.Rigid(func(gtx C) D { return txt(14, font.Medium, cInk).Layout(gtx, label) }),
		layout.Rigid(func(gtx C) D {
			if small == "" {
				return D{}
			}
			return layout.Inset{Left: 4}.Layout(gtx, func(gtx C) D { return txt(13, font.Normal, cMuted).Layout(gtx, small) })
		}),
	)
}

// Field is a labelled input.
func Field(gtx C, label, small string, in *Input, st InputStyle) D {
	return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
		layout.Rigid(func(gtx C) D { return FieldLabel(gtx, label, small) }),
		layout.Rigid(vgap(6)),
		layout.Rigid(func(gtx C) D { return in.Layout(gtx, st) }),
	)
}

// Spinner is a small rotating arc for loading states.
func Spinner(gtx C, size unit.Dp, col color.NRGBA) D {
	s := gtx.Dp(size)
	t := float32(gtx.Now.UnixMilli()%1000) / 1000
	gtx.Execute(op.InvalidateCmd{})
	a := t * 6.2831855
	tr := op.Affine(rotateAround(image.Pt(s/2, s/2), a)).Push(gtx.Ops)
	icSpin.LayoutW(gtx, size, 2.4, col)
	tr.Pop()
	return D{Size: image.Pt(s, s)}
}

var icSpin = newIcon("spin", "M21 12a9 9 0 1 1-6.22-8.56")

func centerText(gtx C, s string, t Text) D {
	t.Align = text.Middle
	gtx.Constraints.Min.X = gtx.Constraints.Max.X
	return t.Layout(gtx, s)
}

// rightText right-aligns s in at least minW.
func rightText(gtx C, minW int, s string, t Text) D {
	c, d := rec(gtx, func(gtx C) D {
		gtx.Constraints.Min = image.Point{}
		return t.Layout(gtx, s)
	})
	w := max(minW, d.Size.X)
	at(gtx, image.Pt(w-d.Size.X, 0), c)
	return D{Size: image.Pt(w, d.Size.Y), Baseline: d.Baseline}
}
