package ui

import (
	"image"
	"image/color"
	"time"

	"gioui.org/f32"
	"gioui.org/font"
	"gioui.org/io/event"
	"gioui.org/io/pointer"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/op/paint"
	"gioui.org/text"
	"gioui.org/unit"
)

// ---- dialogs ----

// Dialog is a popup over a dimmed window (the web's <dialog>).
type Dialog struct {
	// Content draws the card, background included (note sheets are colored).
	Content func(gtx C) D
	// Dismiss runs on a scrim click or Escape; nil = those do nothing.
	Dismiss func()
	Width   unit.Dp

	t        tween
	closing  bool
	closedAt time.Time
	scrim    struct{}
}

func (u *UI) OpenDialog(d *Dialog) *Dialog {
	if d.Width == 0 {
		d.Width = 600
	}
	u.dialogs = append(u.dialogs, d)
	return d
}

// CloseDialog plays the closing animation, then removes the dialog.
func (u *UI) CloseDialog(d *Dialog) {
	if d == nil || d.closing {
		return
	}
	d.closing = true
	d.closedAt = time.Now()
	u.invalidate()
}

func (u *UI) topDialog() *Dialog {
	for i := len(u.dialogs) - 1; i >= 0; i-- {
		if !u.dialogs[i].closing {
			return u.dialogs[i]
		}
	}
	return nil
}

func (u *UI) dialogOpen(d *Dialog) bool {
	for _, x := range u.dialogs {
		if x == d && !x.closing {
			return true
		}
	}
	return false
}

func (u *UI) layoutDialogs(gtx C) {
	kept := u.dialogs[:0]
	for _, d := range u.dialogs {
		if d.closing && gtx.Now.Sub(d.closedAt) > 120*time.Millisecond {
			continue
		}
		kept = append(kept, d)
	}
	for i := len(kept); i < len(u.dialogs); i++ {
		u.dialogs[i] = nil
	}
	u.dialogs = kept
	for _, d := range u.dialogs {
		u.layoutDialog(gtx, d)
	}
}

func (u *UI) layoutDialog(gtx C, d *Dialog) {
	var p float32
	if d.closing {
		p = 1 - ease(min(1, float32(gtx.Now.Sub(d.closedAt))/float32(110*time.Millisecond)))
		gtx.Execute(op.InvalidateCmd{})
	} else {
		p = d.t.Animate(gtx, 1, 160*time.Millisecond)
		if !d.t.init || p == 0 {
			d.t.from, d.t.cur, d.t.to, d.t.start, d.t.dur = 0, 0, 1, gtx.Now, 160*time.Millisecond
			gtx.Execute(op.InvalidateCmd{})
		}
	}
	size := gtx.Constraints.Max
	full := clip.Rect{Max: size}.Push(gtx.Ops)
	fill(gtx, image.Rectangle{Max: size}, withAlpha(cScrim, p))
	if !d.closing {
		for {
			ev, ok := gtx.Event(pointer.Filter{Target: &d.scrim, Kinds: pointer.Press})
			if !ok {
				break
			}
			if e, ok := ev.(pointer.Event); ok && e.Kind == pointer.Press && d.Dismiss != nil {
				d.Dismiss()
			}
		}
	}
	event.Op(gtx.Ops, &d.scrim)
	pointer.CursorDefault.Add(gtx.Ops)
	full.Pop()

	margin := gtx.Dp(16)
	cg := gtx
	cg.Constraints.Max.X = min(gtx.Dp(d.Width), size.X-2*margin)
	cg.Constraints.Max.Y = size.Y - 2*margin
	cg.Constraints.Min = image.Pt(cg.Constraints.Max.X, 0)
	if d.closing {
		cg = cg.Disabled()
	}
	call, dims := rec(cg, d.Content)
	pos := image.Pt((size.X-dims.Size.X)/2, max(margin, (size.Y-dims.Size.Y)/2))
	r := image.Rectangle{Min: pos, Max: pos.Add(dims.Size)}

	// modal-in: from 6dp lower at .97 scale, fading in.
	s := .97 + .03*p
	dy := float32(gtx.Dp(6)) * (1 - p)
	center := f32.Pt(float32(r.Min.X+r.Dx()/2), float32(r.Min.Y+r.Dy()/2))
	tr := op.Affine(f32.Affine2D{}.Scale(center, f32.Pt(s, s)).Offset(f32.Pt(0, dy))).Push(gtx.Ops)
	op_ := paint.PushOpacity(gtx.Ops, p)
	shadow(gtx, r, gtx.Dp(8), shadowDialog, 1)
	cs := clip.UniformRRect(r, gtx.Dp(8)).Push(gtx.Ops)
	// The card (a sibling above the scrim) swallows its presses.
	swallow(gtx, &d.t)
	at(gtx, pos, call)
	cs.Pop()
	op_.Pop()
	tr.Pop()
}

// swallow registers tag on the current area so presses stop there.
func swallow(gtx C, tag event.Tag) {
	for {
		if _, ok := gtx.Event(pointer.Filter{Target: tag, Kinds: pointer.Press}); !ok {
			break
		}
	}
	event.Op(gtx.Ops, tag)
	pointer.CursorDefault.Add(gtx.Ops)
}

// ---- menus ----

type MenuItem struct {
	Label   string
	Icon    *Icon
	Danger  bool
	Checked bool
	Act     func()
	// Indent, in levels (folder pickers).
	Indent int
}

type Menu struct {
	Items  []MenuItem
	Anchor image.Rectangle // window coordinates
	Up     bool            // open above the anchor (the FAB)
	Right  bool            // align right edges
	MinW   unit.Dp

	btns     []Btn
	t        tween
	closing  bool
	closedAt time.Time
	sel      int
	catcher  struct{}
	scroll   Scroller
}

func (u *UI) OpenMenu(m *Menu) {
	m.btns = make([]Btn, len(m.Items))
	m.sel = -1
	u.menu = m
}

func (u *UI) CloseMenu() {
	if u.menu != nil && !u.menu.closing {
		u.menu.closing = true
		u.menu.closedAt = time.Now()
		u.invalidate()
	}
}

// anchorOf is a button's rectangle in window coordinates, from where the
// press that clicked it landed.
func (u *UI) anchorOf(b *Btn, size image.Point) image.Rectangle {
	o := u.pressAt.Sub(b.lastPress())
	return image.Rectangle{Min: o, Max: o.Add(size)}
}

func (u *UI) layoutMenu(gtx C) {
	m := u.menu
	if m == nil {
		return
	}
	var p float32
	if m.closing {
		p = 1 - ease(min(1, float32(gtx.Now.Sub(m.closedAt))/float32(100*time.Millisecond)))
		if p <= 0 {
			u.menu = nil
			return
		}
		gtx.Execute(op.InvalidateCmd{})
		gtx = gtx.Disabled()
	} else {
		p = m.t.Animate(gtx, 1, 150*time.Millisecond)
		if p == 0 || m.t.start.IsZero() {
			m.t.from, m.t.cur, m.t.to, m.t.start, m.t.dur = 0, 0, 1, gtx.Now, 150*time.Millisecond
			gtx.Execute(op.InvalidateCmd{})
		}
	}
	size := gtx.Constraints.Max
	full := clip.Rect{Max: size}.Push(gtx.Ops)
	if !m.closing {
		for {
			ev, ok := gtx.Event(pointer.Filter{Target: &m.catcher, Kinds: pointer.Press | pointer.Scroll})
			if !ok {
				break
			}
			if _, ok := ev.(pointer.Event); ok {
				u.CloseMenu()
			}
		}
	}
	event.Op(gtx.Ops, &m.catcher)
	full.Pop()

	// Measure.
	itemH := gtx.Dp(40)
	padY := gtx.Dp(6)
	w := gtx.Dp(max(m.MinW, 160))
	for _, it := range m.Items {
		tw := measure(gtx, txt(15, font.Normal, cInk), it.Label).X
		iw := gtx.Dp(18) + gtx.Dp(18) + gtx.Dp(unit.Dp(16*it.Indent))
		if it.Icon != nil || it.Checked {
			iw += gtx.Dp(20 + 14)
		}
		w = max(w, tw+iw)
	}
	w = min(w, size.X-gtx.Dp(16))
	h := len(m.Items)*itemH + 2*padY
	maxH := size.Y - gtx.Dp(16)
	h = min(h, maxH)

	a := m.Anchor
	x := a.Min.X
	if m.Right {
		x = a.Max.X - w
	}
	y := a.Max.Y + gtx.Dp(4)
	if m.Up || y+h > size.Y-gtx.Dp(8) {
		if a.Min.Y-gtx.Dp(4)-h >= gtx.Dp(8) || m.Up {
			y = a.Min.Y - gtx.Dp(4) - h
		} else {
			y = size.Y - gtx.Dp(8) - h
		}
	}
	x = max(gtx.Dp(8), min(x, size.X-gtx.Dp(8)-w))
	y = max(gtx.Dp(8), y)
	r := image.Rect(x, y, x+w, y+h)
	rad := gtx.Dp(12)

	// fab-menu: rise 8dp from .96 scale toward the anchor corner.
	ox, oy := float32(r.Min.X), float32(r.Max.Y)
	if m.Right {
		ox = float32(r.Max.X)
	}
	if !m.Up && y > a.Min.Y {
		oy = float32(r.Min.Y)
	}
	s := .96 + .04*p
	dy := float32(gtx.Dp(8)) * (1 - p)
	if !(m.Up || y < a.Min.Y) {
		dy = -dy
	}
	tr := op.Affine(f32.Affine2D{}.Scale(f32.Pt(ox, oy), f32.Pt(s, s)).Offset(f32.Pt(0, dy))).Push(gtx.Ops)
	opa := paint.PushOpacity(gtx.Ops, p)
	shadow(gtx, r, rad, shadowCard, 1)
	rrect(gtx, r, rad, cBg)
	cs := clip.UniformRRect(r, rad).Push(gtx.Ops)
	swallow(gtx, &m.t)
	off := op.Offset(r.Min).Push(gtx.Ops)
	mg := gtx
	mg.Constraints = layout.Exact(r.Size())
	m.scroll.Layout(mg, func(gtx C) D {
		return layout.Inset{Top: unit.Dp(6), Bottom: unit.Dp(6)}.Layout(gtx, func(gtx C) D {
			var children []layout.FlexChild
			for i := range m.Items {
				i := i
				children = append(children, layout.Rigid(func(gtx C) D { return u.menuItem(gtx, m, i, itemH) }))
			}
			return layout.Flex{Axis: layout.Vertical}.Layout(gtx, children...)
		})
	})
	off.Pop()
	cs.Pop()
	opa.Pop()
	tr.Pop()
}

func (u *UI) menuItem(gtx C, m *Menu, i, h int) D {
	it := m.Items[i]
	b := &m.btns[i]
	if b.Clicked(gtx) && !m.closing {
		u.CloseMenu()
		if it.Act != nil {
			it.Act()
		}
	}
	return b.layout(gtx, 0, func(gtx C, hover, press float32) D {
		size := image.Pt(gtx.Constraints.Max.X, h)
		if m.sel == i {
			hover = 1
		}
		fill(gtx, image.Rectangle{Max: size}, withAlpha(cHover, hover))
		col := cInk
		icol := cMuted
		if it.Danger {
			col, icol = cDanger, cDanger
		}
		x := gtx.Dp(unit.Dp(18 + 16*it.Indent))
		switch {
		case it.Checked:
			at(gtx, image.Pt(x, (h-gtx.Dp(20))/2), recOnly(gtx, func(gtx C) D { return icCheck.Layout(gtx, 20, cInk) }))
		case it.Icon != nil:
			at(gtx, image.Pt(x, (h-gtx.Dp(20))/2), recOnly(gtx, func(gtx C) D { return it.Icon.Layout(gtx, 20, icol) }))
		}
		if it.Icon != nil || it.Checked {
			x += gtx.Dp(20 + 14)
		}
		lg := gtx
		lg.Constraints.Max.X = max(0, size.X-x-gtx.Dp(18))
		lc, ld := rec(lg, func(gtx C) D { return Text{Size: 15, Color: col, MaxLines: 1}.Layout(gtx, it.Label) })
		at(gtx, image.Pt(x, (h-ld.Size.Y)/2), lc)
		return D{Size: size}
	})
}

// ---- toast ----

func (u *UI) layoutToast(gtx C) {
	t := u.A.Toast
	show := t != nil && gtx.Now.Before(t.Until)
	if show {
		u.toastText = t.Text
		gtx.Execute(op.InvalidateCmd{At: t.Until})
	}
	p := u.toastT.Animate(gtx, b2f(show), 180*time.Millisecond)
	if p <= 0 || u.toastText == "" {
		return
	}
	size := gtx.Constraints.Max
	cg := gtx
	cg.Constraints.Min = image.Point{}
	cg.Constraints.Max.X = min(gtx.Dp(560), size.X-gtx.Dp(32))
	call, d := rec(cg, func(gtx C) D {
		return layout.Inset{Left: 16, Right: 16, Top: 12, Bottom: 12}.Layout(gtx, func(gtx C) D {
			return Text{Size: 14, Color: color.NRGBA{0xf1, 0xf3, 0xf4, 0xff}, MaxLines: 3, Align: text.Start}.Layout(gtx, u.toastText)
		})
	})
	pos := image.Pt((size.X-d.Size.X)/2, size.Y-gtx.Dp(24)-d.Size.Y+int(float32(gtx.Dp(12))*(1-p)))
	r := image.Rectangle{Min: pos, Max: pos.Add(d.Size)}
	opa := paint.PushOpacity(gtx.Ops, p)
	shadow(gtx, r, gtx.Dp(8), shadowCard, 1)
	rrect(gtx, r, gtx.Dp(8), rgb(0x323232))
	at(gtx, pos, call)
	opa.Pop()
}
