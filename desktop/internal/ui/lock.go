package ui

import (
	"image"
	"math"
	"time"

	"gioui.org/f32"
	"gioui.org/font"
	"gioui.org/io/key"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/unit"

	"goaler/desktop/internal/api"
	"goaler/desktop/internal/state"
)

type pinMode int

const (
	pinUnlock pinMode = iota
	pinSet
	pinChange
	pinOff
)

type pinStep struct {
	title          string
	verify         bool // check against the current passcode
	fresh, confirm bool
}

var pinFlows = map[pinMode][]pinStep{
	pinUnlock: {{title: "Enter Passcode", verify: true}},
	pinSet:    {{title: "Enter a passcode", fresh: true}, {title: "Re-enter your passcode", confirm: true}},
	pinChange: {{title: "Enter your old passcode", verify: true}, {title: "Enter your new passcode", fresh: true}, {title: "Re-enter your new passcode", confirm: true}},
	pinOff:    {{title: "Enter Passcode", verify: true}},
}

// pinScreen is the iOS-style passcode pad (the web's PinPage).
type pinScreen struct {
	u    *UI
	mode pinMode
	// done runs after a settings flow (set, change, off) ends.
	done func(changed bool)

	step                  int
	entry, fresh, current string
	busy                  bool
	sub                   string

	keys    [10]Btn
	keyDown [10]time.Time
	del     Btn
	signOut Btn
	tag     struct{}

	shakeAt time.Time
	popAt   [4]time.Time
	titleAt time.Time
}

func newPinScreen(u *UI, mode pinMode) *pinScreen {
	return &pinScreen{u: u, mode: mode}
}

func (p *pinScreen) steps() []pinStep { return pinFlows[p.mode] }

func (p *pinScreen) digit(gtx C, d int) {
	if p.busy || len(p.entry) >= 4 {
		return
	}
	p.keyDown[d] = gtx.Now
	p.popAt[len(p.entry)] = gtx.Now
	p.entry += string(rune('0' + d))
	if len(p.entry) == 4 {
		p.submit()
	}
}

func (p *pinScreen) back() {
	if p.busy {
		return
	}
	if p.entry != "" {
		p.entry = p.entry[:len(p.entry)-1]
		return
	}
	if p.mode != pinUnlock && p.done != nil {
		p.done(false)
	}
}

func (p *pinScreen) shake(msg string) {
	p.busy = true
	p.shakeAt = time.Now()
	p.u.A.After(450*time.Millisecond, func() {
		p.busy = false
		p.entry = ""
		p.sub = msg
	})
}

func (p *pinScreen) next() {
	p.step++
	p.entry = ""
	p.sub = ""
	p.titleAt = time.Now()
	if p.step >= len(p.steps()) {
		p.finish()
	}
}

func (p *pinScreen) finish() {
	a := p.u.A
	switch p.mode {
	case pinUnlock:
		a.Unlocked()
		a.RefreshAll(true)
	case pinSet, pinChange:
		fresh, cur := p.fresh, p.current
		p.busy = true
		state.Async(a, func() (api.User, error) { return a.API.SetPasscode(fresh, cur) }, func(usr api.User, err error) {
			p.busy = false
			if err != nil {
				if a.SessionRejected(err) {
					return
				}
				p.step, p.fresh = 0, ""
				p.shake("Something went wrong. Try again.")
				return
			}
			a.Cfg.SetPin(fresh)
			a.SetUser(usr)
			a.Say("Passcode set")
			p.done(true)
		})
	case pinOff:
		p.done(true)
	}
}

func (p *pinScreen) submit() {
	a := p.u.A
	s := p.steps()[p.step]
	pin := p.entry
	switch {
	case s.fresh:
		p.fresh = pin
		p.next()
	case s.confirm:
		if pin != p.fresh {
			p.step = 0
			for i, st := range p.steps() {
				if st.fresh {
					p.step = i
				}
			}
			p.fresh = ""
			p.shake("Passcodes did not match. Try again.")
			return
		}
		p.next()
	case s.verify && p.mode == pinUnlock:
		p.busy = true
		a.VerifyPin(pin, func(ok bool, msg string) {
			p.busy = false
			if ok {
				p.next()
				return
			}
			p.shake(msg)
		})
	case s.verify && p.mode == pinOff:
		p.busy = true
		state.Async(a, func() (api.User, error) { return a.API.DisablePasscode(pin) }, func(usr api.User, err error) {
			p.busy = false
			if err != nil {
				if a.SessionRejected(err) {
					return
				}
				msg := ""
				if api.StatusOf(err) != 403 {
					msg = api.Message(err)
				}
				p.shake(msg)
				return
			}
			a.SetUser(usr)
			a.Say("Passcode off")
			p.next()
		})
	case s.verify:
		p.busy = true
		state.Async(a, func() (struct{}, error) { return struct{}{}, a.API.CheckPasscode(pin) }, func(_ struct{}, err error) {
			p.busy = false
			if err != nil {
				if a.SessionRejected(err) {
					return
				}
				msg := ""
				if api.StatusOf(err) != 403 {
					msg = api.Message(err)
				}
				p.shake(msg)
				return
			}
			p.current = pin
			p.next()
		})
	}
}

var pinLetters = [10]string{"", "", "ABC", "DEF", "GHI", "JKL", "MNO", "PQRS", "TUV", "WXYZ"}

func (p *pinScreen) Layout(gtx C) D {
	// Typing digits works too.
	for {
		ev, ok := gtx.Event(
			key.Filter{Focus: nil, Name: key.NameDeleteBackward},
			key.Filter{Name: "0"}, key.Filter{Name: "1"}, key.Filter{Name: "2"}, key.Filter{Name: "3"}, key.Filter{Name: "4"},
			key.Filter{Name: "5"}, key.Filter{Name: "6"}, key.Filter{Name: "7"}, key.Filter{Name: "8"}, key.Filter{Name: "9"},
		)
		if !ok {
			break
		}
		e, ok := ev.(key.Event)
		if !ok || e.State != key.Press {
			continue
		}
		if e.Name == key.NameDeleteBackward {
			p.back()
		} else if len(e.Name) == 1 && e.Name[0] >= '0' && e.Name[0] <= '9' {
			p.digit(gtx, int(e.Name[0]-'0'))
		}
	}
	for i := range p.keys {
		if p.keys[i].Clicked(gtx) {
			p.digit(gtx, i)
		}
	}
	if p.del.Clicked(gtx) {
		p.back()
	}
	if p.signOut.Clicked(gtx) {
		p.u.A.SignOut()
	}

	size := gtx.Constraints.Max
	fill(gtx, image.Rectangle{Max: size}, cBg)
	gapY := int(clampf(float32(size.Y)*.09, float32(gtx.Dp(40)), float32(gtx.Dp(88))))
	keyS := gtx.Dp(78)
	if size.X < gtx.Dp(380) || size.Y < gtx.Dp(620) {
		keyS = gtx.Dp(68)
	}

	head, hd := rec(gtx, p.head)
	keys, kd := rec(gtx, func(gtx C) D { return p.keypad(gtx, keyS) })
	var foot op.CallOp
	var fd D
	if p.mode == pinUnlock {
		foot, fd = rec(gtx, func(gtx C) D {
			return Button(gtx, &p.signOut, "Sign out", ButtonStyle{Kind: btnText, Small: true})
		})
	}
	total := hd.Size.Y + gapY + kd.Size.Y
	if fd.Size.Y > 0 {
		total += gtx.Dp(22) + fd.Size.Y
	}
	y := max(gtx.Dp(32), (size.Y-total)/2)
	at(gtx, image.Pt((size.X-hd.Size.X)/2, y), head)
	y += hd.Size.Y + gapY
	at(gtx, image.Pt((size.X-kd.Size.X)/2, y), keys)
	y += kd.Size.Y + gtx.Dp(22)
	if fd.Size.Y > 0 {
		at(gtx, image.Pt((size.X-fd.Size.X)/2, y), foot)
	}
	return D{Size: size}
}

func (p *pinScreen) head(gtx C) D {
	w := gtx.Dp(320)
	gtx.Constraints = layout.Exact(image.Pt(w, gtx.Constraints.Max.Y))
	gtx.Constraints.Min = image.Point{}
	title := p.steps()[min(p.step, len(p.steps())-1)].title
	return layout.Flex{Axis: layout.Vertical, Alignment: layout.Middle}.Layout(gtx,
		layout.Rigid(func(gtx C) D { return icLock.Layout(gtx, 22, cMuted) }),
		layout.Rigid(vgap(18)),
		layout.Rigid(func(gtx C) D {
			// New step: the title fades in from slightly below.
			t := min(1, float32(gtx.Now.Sub(p.titleAt))/float32(220*time.Millisecond))
			if t < 1 {
				gtx.Execute(op.InvalidateCmd{})
			}
			e := ease(t)
			tr := op.Offset(image.Pt(0, int(float32(gtx.Dp(6))*(1-e)))).Push(gtx.Ops)
			d := txt(20, font.Normal, withAlpha(cInk, .3+.7*e)).Layout(gtx, title)
			tr.Pop()
			return d
		}),
		layout.Rigid(vgap(22)),
		layout.Rigid(p.dots),
		layout.Rigid(vgap(16)),
		layout.Rigid(func(gtx C) D {
			gtx.Constraints.Min.Y = gtx.Sp(20)
			return centerText(gtx, p.sub, Text{Size: 14, Color: cMuted, MaxLines: 2})
		}),
	)
}

func (p *pinScreen) dots(gtx C) D {
	ds := gtx.Dp(13)
	gp := gtx.Dp(24)
	w := 4*ds + 3*gp
	// shake: a decaying sideways wobble over .45s.
	dx := 0
	if el := gtx.Now.Sub(p.shakeAt); el < 450*time.Millisecond {
		t := float64(el) / float64(450*time.Millisecond)
		dx = int(float64(gtx.Dp(16)) * math.Sin(t*math.Pi*5) * (1 - t))
		gtx.Execute(op.InvalidateCmd{})
	}
	for i := range 4 {
		cx := dx + i*(ds+gp) + ds/2
		r := float32(ds) / 2
		on := i < len(p.entry)
		if on {
			if el := gtx.Now.Sub(p.popAt[i]); el < 160*time.Millisecond {
				t := float32(el) / float32(160*time.Millisecond)
				s := float32(1)
				if t < .55 {
					s = .85 + (1.22-.85)*t/.55
				} else {
					s = 1.22 - .22*(t-.55)/.45
				}
				r *= s
				gtx.Execute(op.InvalidateCmd{})
			}
			circleAt(gtx, image.Pt(cx, ds/2), int(r+.5), cInk)
		} else {
			rr := image.Rect(cx-ds/2, 0, cx+ds/2, ds)
			border(gtx, rr, ds/2, max(1, gtx.Dp(1.5)), cInk)
		}
	}
	return D{Size: image.Pt(w, ds)}
}

func (p *pinScreen) keypad(gtx C, s int) D {
	gx, gy := gtx.Dp(26), gtx.Dp(16)
	if s < gtx.Dp(78) {
		gx, gy = gtx.Dp(22), gtx.Dp(10)
	}
	w := 3*s + 2*gx
	h := 4*s + 3*gy
	place := func(col, row int, wd layout.Widget) {
		t := op.Offset(image.Pt(col*(s+gx), row*(s+gy))).Push(gtx.Ops)
		g := gtx
		g.Constraints = layout.Exact(image.Pt(s, s))
		wd(g)
		t.Pop()
	}
	for d := 1; d <= 9; d++ {
		d := d
		place((d-1)%3, (d-1)/3, func(gtx C) D { return p.key(gtx, d, s) })
	}
	place(1, 3, func(gtx C) D { return p.key(gtx, 0, s) })
	label := ""
	if p.entry != "" {
		label = "Delete"
	} else if p.mode != pinUnlock {
		label = "Cancel"
	}
	if label != "" {
		place(2, 3, func(gtx C) D {
			return p.del.layout(gtx, .05, func(gtx C, hover, press float32) D {
				return layout.Center.Layout(gtx, func(gtx C) D { return txt(16, font.Normal, cInk).Layout(gtx, label) })
			})
		})
	}
	return D{Size: image.Pt(w, h)}
}

func (p *pinScreen) key(gtx C, d, s int) D {
	b := &p.keys[d]
	gtx = enabled(gtx, !p.busy)
	return b.layout(gtx, 0, func(gtx C, hover, press float32) D {
		// Typed digits flash like a press.
		if el := gtx.Now.Sub(p.keyDown[d]); el < 140*time.Millisecond {
			press = max(press, 1-float32(el)/float32(140*time.Millisecond))
			gtx.Execute(op.InvalidateCmd{})
		}
		sc := 1 - .06*press
		tr := op.Affine(f32.Affine2D{}.Scale(f32.Pt(float32(s)/2, float32(s)/2), f32.Pt(sc, sc))).Push(gtx.Ops)
		circleAt(gtx, image.Pt(s/2, s/2), s/2, mix(cKeyBg, cKeyDown, press))
		alpha := float32(1)
		if p.busy {
			alpha = .35
		}
		layout.Center.Layout(gtx, func(gtx C) D {
			return layout.Flex{Axis: layout.Vertical, Alignment: layout.Middle}.Layout(gtx,
				layout.Rigid(func(gtx C) D {
					return Text{Size: 36, Color: withAlpha(cInk, alpha), LineHeight: 1}.Layout(gtx, itoa(d))
				}),
				layout.Rigid(func(gtx C) D {
					if d == 0 {
						return D{}
					}
					gtx.Constraints.Min.Y = gtx.Sp(12)
					return layout.Inset{Top: 2}.Layout(gtx, func(gtx C) D {
						return txt(10, font.SemiBold, withAlpha(cInk, alpha)).Layout(gtx, spaced(pinLetters[d]))
					})
				}),
			)
		})
		tr.Pop()
		return D{Size: image.Pt(s, s)}
	})
}

// spaced fakes letter-spacing with thin spaces.
func spaced(s string) string {
	if s == "" {
		return ""
	}
	r := []rune(s)
	out := make([]rune, 0, 2*len(r))
	for i, c := range r {
		if i > 0 {
			out = append(out, ' ')
		}
		out = append(out, c)
	}
	return string(out)
}

var _ = unit.Dp(0)
