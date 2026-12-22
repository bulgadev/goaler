package ui

import (
	"image"
	"time"

	"gioui.org/app"
	"gioui.org/font"
	"gioui.org/io/event"
	"gioui.org/io/key"
	"gioui.org/io/pointer"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/text"
	"gioui.org/unit"
	"gioui.org/x/explorer"

	"goaler/desktop/internal/state"
)

const (
	tabTodo = iota
	tabNotes
)

// UI is the whole window.
type UI struct {
	A   *state.App
	W   *app.Window
	Exp *explorer.Explorer
	// Zoom scales everything (Ctrl+= / Ctrl+- / Ctrl+0).
	Zoom, DefaultZoom float32

	tab          int
	showSettings bool

	auth     *authScreen
	lock     *pinScreen
	todo     *todoScreen
	notes    *notesScreen
	settings *settingsScreen

	dialogs   []*Dialog
	menu      *Menu
	toastT    tween
	toastText string
	keyDlg    *recoveryKeyDialog
	// keyReason picks the recovery key dialog's wording: "", upgrade, rotated.
	keyReason string

	images *imageCache

	pressTag struct{}
	pressAt  image.Point
	win      image.Point

	token    string
	tabBtns  [2]Btn
	brand    Btn
	banner   Btn
	tabSlide tween
}

func New(a *state.App, w *app.Window, zoom float32) *UI {
	if shaper == nil {
		shaper = NewShaper()
	}
	u := &UI{A: a, W: w, DefaultZoom: zoom, Zoom: zoom}
	if w != nil {
		u.Exp = explorer.NewExplorer(w)
	}
	if a.Cfg.Zoom > 0 {
		u.Zoom = a.Cfg.Zoom
	}
	u.reset()
	return u
}

// reset builds fresh screens (start, sign-in, sign-out).
func (u *UI) reset() {
	if u.notes != nil {
		u.notes.close()
	}
	u.token = u.A.Token()
	u.auth = newAuthScreen(u)
	u.lock = newPinScreen(u, pinUnlock)
	u.images = newImageCache(u)
	u.todo = newTodoScreen(u)
	u.notes = newNotesScreen(u)
	u.settings = nil
	u.showSettings = false
	u.dialogs = nil
	u.menu = nil
	u.keyDlg = nil
}

// Close is the window closing: send what is unsaved.
func (u *UI) Close() {
	if u.notes != nil {
		u.notes.close()
	}
}

func (u *UI) invalidate() {
	if u.W != nil {
		u.W.Invalidate()
	}
}

// Event lets the explorer see window events (file dialogs).
func (u *UI) Event(e event.Event) { u.Exp.ListenEvents(e) }

func (u *UI) shortcuts(gtx C) {
	for {
		ev, ok := gtx.Event(
			key.Filter{Name: "=", Required: key.ModShortcut, Optional: key.ModShift},
			key.Filter{Name: "+", Required: key.ModShortcut, Optional: key.ModShift},
			key.Filter{Name: "-", Required: key.ModShortcut},
			key.Filter{Name: "0", Required: key.ModShortcut},
			key.Filter{Name: "L", Required: key.ModShortcut},
			key.Filter{Name: key.NameEscape},
		)
		if !ok {
			break
		}
		e, ok := ev.(key.Event)
		if !ok || e.State != key.Press {
			continue
		}
		switch e.Name {
		case "=", "+":
			u.setZoom(u.Zoom + .1)
		case "-":
			u.setZoom(u.Zoom - .1)
		case "0":
			u.setZoom(u.DefaultZoom)
		case "L":
			if u.A.User != nil && u.A.User.Passcode && !u.A.Locked {
				u.lockNow()
			}
		case key.NameEscape:
			u.escape()
		}
	}
}

func (u *UI) setZoom(z float32) {
	z = clampf(float32(int(z*100+.5))/100, .5, 3)
	u.Zoom = z
	if z == u.DefaultZoom {
		u.A.Cfg.Zoom = 0
	} else {
		u.A.Cfg.Zoom = z
	}
	_ = u.A.Cfg.Save()
}

func (u *UI) lockNow() {
	if u.notes != nil {
		u.notes.flush()
	}
	u.menu = nil
	u.lock = newPinScreen(u, pinUnlock)
	u.A.Lock()
}

func (u *UI) escape() {
	switch {
	case u.menu != nil:
		u.CloseMenu()
	case u.topDialog() != nil:
		if d := u.topDialog(); d.Dismiss != nil {
			d.Dismiss()
		}
	case u.A.Locked:
	case u.showSettings && u.settings != nil:
		u.settings.back()
	case u.A.User != nil && u.tab == tabNotes:
		u.notes.escape()
	}
}

// Layout draws a frame.
func (u *UI) Layout(gtx C) {
	u.A.Drain()
	u.shortcuts(gtx)
	gtx.Metric.PxPerDp *= u.Zoom
	gtx.Metric.PxPerSp *= u.Zoom
	if u.token != u.A.Token() {
		u.reset()
	}
	size := gtx.Constraints.Max
	u.win = size
	gtx.Constraints.Min = size

	root := clip.Rect{Max: size}.Push(gtx.Ops)
	for {
		ev, ok := gtx.Event(pointer.Filter{Target: &u.pressTag, Kinds: pointer.Press})
		if !ok {
			break
		}
		if e, ok := ev.(pointer.Event); ok {
			u.pressAt = e.Position.Round()
		}
	}
	event.Op(gtx.Ops, &u.pressTag)
	fill(gtx, image.Rectangle{Max: size}, cBg)

	switch {
	case u.A.User == nil:
		u.auth.Layout(gtx)
	case u.A.Locked:
		u.menu = nil
		u.lock.Layout(gtx)
	default:
		if u.A.RecoveryKey != nil && u.keyDlg == nil {
			u.keyDlg = newRecoveryKeyDialog(u)
		}
		if u.showSettings {
			if u.settings == nil {
				u.settings = newSettingsScreen(u)
			}
			u.settings.Layout(gtx)
		} else {
			u.layoutMain(gtx)
		}
	}
	if !u.A.Locked {
		u.layoutDialogs(gtx)
		u.layoutMenu(gtx)
	}
	u.layoutToast(gtx)
	root.Pop()
}

func (u *UI) openSettings() {
	u.CloseMenu()
	if u.notes != nil {
		u.notes.flush()
	}
	u.settings = newSettingsScreen(u)
	u.showSettings = true
}

func (u *UI) layoutMain(gtx C) D {
	return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
		layout.Rigid(u.topBar),
		layout.Rigid(u.keyBanner),
		layout.Flexed(1, func(gtx C) D {
			if u.tab == tabNotes {
				return u.notes.Layout(gtx)
			}
			return u.todo.Layout(gtx)
		}),
	)
}

func (u *UI) setTab(t int) {
	if t == u.tab {
		return
	}
	if u.tab == tabNotes {
		u.notes.flush()
	}
	u.tab = t
	if t == tabNotes {
		u.A.RefreshDocs(true)
	} else {
		u.A.RefreshToday(true)
	}
}

// topBar is the web's .bar: brand, segmented Todo/Notes, points.
func (u *UI) topBar(gtx C) D {
	h := gtx.Dp(64)
	w := gtx.Constraints.Max.X
	gtx.Constraints = layout.Exact(image.Pt(w, h))
	fill(gtx, image.Rect(0, h-max(1, gtx.Dp(1)), w, h), cLine)
	padX := max(gtx.Dp(16), w*3/100)

	for i := range u.tabBtns {
		if u.tabBtns[i].Clicked(gtx) {
			u.setTab(i)
		}
	}
	if u.brand.Clicked(gtx) {
		u.setTab(tabTodo)
	}

	// Brand.
	bc, bd := rec(gtx, func(gtx C) D {
		return u.brand.layout(gtx, 0, func(gtx C, hover, press float32) D {
			return txt(22, font.Normal, mix(cMuted, cInk, hover)).Layout(gtx, "Goaler")
		})
	})
	at(gtx, image.Pt(padX, (h-bd.Size.Y)/2), bc)

	// Points.
	pts := 0
	if t := u.A.Today; t != nil {
		pts = t.Fresh(time.Now().Unix()).Points.Total
	}
	pc, pd := rec(gtx, func(gtx C) D {
		return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
			layout.Rigid(func(gtx C) D { return icStar.Layout(gtx, 22, cAccent) }),
			layout.Rigid(layout.Spacer{Width: 6}.Layout),
			layout.Rigid(func(gtx C) D { return txt(18, font.Medium, cInk).Layout(gtx, itoa(pts)) }),
		)
	})
	at(gtx, image.Pt(w-padX-pd.Size.X, (h-pd.Size.Y)/2), pc)

	// Tabs, centered.
	tc, td := rec(gtx, u.tabs)
	at(gtx, image.Pt((w-td.Size.X)/2, (h-td.Size.Y)/2), tc)
	return D{Size: image.Pt(w, h)}
}

func (u *UI) tabs(gtx C) D {
	labels := [2]string{"Todo", "Notes"}
	pad := gtx.Dp(3)
	tabW := 0
	var sizes [2]image.Point
	for i, l := range labels {
		s := measure(gtx, txt(14, font.Medium, cInk), l)
		sizes[i] = s
		tabW = max(tabW, s.X+gtx.Dp(40))
	}
	tabH := sizes[0].Y + gtx.Dp(12)
	outer := image.Rect(0, 0, tabW*2+2*pad, tabH+2*pad)
	rrect(gtx, outer, gtx.Dp(10), cHover)
	border(gtx, outer, gtx.Dp(10), gtx.Dp(1), cLine)
	x := u.tabSlide.Animate(gtx, float32(u.tab), 150*time.Millisecond)
	ind := image.Rect(pad+int(x*float32(tabW)), pad, pad+int(x*float32(tabW))+tabW, pad+tabH)
	shadow(gtx, ind, gtx.Dp(7), shadowTab, 1)
	rrect(gtx, ind, gtx.Dp(7), cBg)
	for i, l := range labels {
		i, l := i, l
		t := op.Offset(image.Pt(pad+i*tabW, pad)).Push(gtx.Ops)
		gtx := gtx
		gtx.Constraints = layout.Exact(image.Pt(tabW, tabH))
		u.tabBtns[i].layout(gtx, 0, func(gtx C, hover, press float32) D {
			col := mix(cMuted, cInk, max(hover, 1-min(1, abs32(x-float32(i)))))
			return layout.Center.Layout(gtx, func(gtx C) D { return txt(14, font.Medium, col).Layout(gtx, l) })
		})
		t.Pop()
	}
	return D{Size: outer.Max}
}

// keyBanner warns while the recovery key isn't confirmed saved.
func (u *UI) keyBanner(gtx C) D {
	if u.A.User == nil || !u.A.User.RecoveryKeyPending || u.A.RecoveryKey != nil {
		return D{}
	}
	if u.banner.Clicked(gtx) {
		u.openSettings()
		u.settings.revealKey = true
	}
	return u.banner.layout(gtx, 0, func(gtx C, hover, press float32) D {
		c, d := rec(gtx, func(gtx C) D {
			gtx.Constraints.Min.X = gtx.Constraints.Max.X
			return layout.Inset{Top: 10, Bottom: 10, Left: 16, Right: 16}.Layout(gtx, func(gtx C) D {
				return layout.Center.Layout(gtx, func(gtx C) D {
					return layout.Flex{Alignment: layout.Baseline}.Layout(gtx,
						layout.Rigid(func(gtx C) D {
							return txt(14, font.Normal, cWarnInk).Layout(gtx, "Your recovery key isn't confirmed saved.")
						}),
						layout.Rigid(layout.Spacer{Width: 12}.Layout),
						layout.Rigid(func(gtx C) D {
							d := txt(14, font.Medium, cWarnInk).Layout(gtx, "Get a new one")
							y := d.Size.Y - gtx.Dp(2)
							fill(gtx, image.Rect(0, y, d.Size.X, y+max(1, gtx.Dp(1))), withAlpha(cWarnInk, .4+.6*hover))
							return d
						}),
					)
				})
			})
		})
		r := image.Rectangle{Max: d.Size}
		fill(gtx, r, cAccentSoft)
		fill(gtx, image.Rect(0, r.Max.Y-max(1, gtx.Dp(1)), r.Max.X, r.Max.Y), rgb(0xf9e3a3))
		c.Add(gtx.Ops)
		return d
	})
}

func abs32(v float32) float32 {
	if v < 0 {
		return -v
	}
	return v
}

func itoa(n int) string {
	neg := n < 0
	if neg {
		n = -n
	}
	var b [20]byte
	i := len(b)
	for {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
		if n == 0 {
			break
		}
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
}

// pageBar is the settings page's bar: back arrow and a title.
func pageBar(gtx C, back *Btn, title string) D {
	h := gtx.Dp(64)
	w := gtx.Constraints.Max.X
	gtx.Constraints = layout.Exact(image.Pt(w, h))
	fill(gtx, image.Rect(0, h-max(1, gtx.Dp(1)), w, h), cLine)
	padX := max(gtx.Dp(16), w*3/100) - gtx.Dp(8)
	return layout.Center.Layout(gtx, func(gtx C) D {
		gtx.Constraints.Max.X = w
		return layout.Inset{Left: unit.Dp(float32(padX) / gtx.Metric.PxPerDp)}.Layout(gtx, func(gtx C) D {
			return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
				layout.Rigid(func(gtx C) D { return IconButton(gtx, back, icBack, IconStyle{}) }),
				layout.Rigid(layout.Spacer{Width: 8}.Layout),
				layout.Rigid(func(gtx C) D { return txt(22, font.Normal, cMuted).Layout(gtx, title) }),
			)
		})
	})
}

var _ = text.Start
