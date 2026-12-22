package ui

import (
	"image"
	"slices"
	"strconv"
	"strings"
	"time"

	"gioui.org/font"
	"gioui.org/io/key"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/paint"
	"gioui.org/unit"

	"goaler/desktop/internal/api"
)

// todoScreen is the Todo tab: the goals card, the notes masonry, the FAB
// and the settings corner button.
type todoScreen struct {
	u           *UI
	scroll      Scroller
	goals       map[int64]*goalRow
	notes       map[int64]*noteCard
	hideDoneBtn Btn
	fab         Btn
	fabRot      tween
	gear        Btn
	fabMenu     *Menu
}

type goalRow struct {
	row, tick, undo Btn
	tickFill, hov   tween
}

type noteCard struct {
	card, pin Btn
	lift      tween
}

func newTodoScreen(u *UI) *todoScreen {
	return &todoScreen{u: u, goals: map[int64]*goalRow{}, notes: map[int64]*noteCard{}}
}

func (s *todoScreen) Layout(gtx C) D {
	a := s.u.A
	now := gtx.Now
	if s.fab.Clicked(gtx) {
		if s.u.menu != nil && s.u.menu == s.fabMenu {
			s.u.CloseMenu()
		} else {
			s.openFabMenu(gtx)
		}
	}
	if s.gear.Clicked(gtx) {
		s.u.openSettings()
	}
	var today api.Today
	if a.Today != nil {
		today = a.Today.Fresh(now.Unix())
		if next := today.NextReset(now.Unix()); next > 0 {
			gtx.Execute(op.InvalidateCmd{At: time.Unix(next, 0)})
		}
	}
	size := gtx.Constraints.Max
	s.scroll.Layout(gtx, func(gtx C) D {
		w := gtx.Constraints.Max.X
		padX := max(gtx.Dp(16), w*3/100)
		gtx.Constraints.Max.X = w - 2*padX
		gtx.Constraints.Min.X = gtx.Constraints.Max.X
		c, d := rec(gtx, func(gtx C) D {
			return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
				layout.Rigid(func(gtx C) D {
					if len(today.Goals) == 0 {
						return D{}
					}
					return layout.Inset{Bottom: 40}.Layout(gtx, func(gtx C) D {
						return maxWidth(gtx, 600, func(gtx C) D { return s.goalsCard(gtx, today.Goals, today.HideDoneRecurring) })
					})
				}),
				layout.Rigid(func(gtx C) D {
					return maxWidth(gtx, 1280, func(gtx C) D { return s.masonry(gtx, today.Notes) })
				}),
			)
		})
		at(gtx, image.Pt(padX, gtx.Dp(32)), c)
		return D{Size: image.Pt(w, d.Size.Y+gtx.Dp(32+120))}
	})

	// FAB, bottom right; settings, bottom left.
	padX := max(gtx.Dp(16), size.X*3/100)
	fs := gtx.Dp(56)
	fpos := image.Pt(size.X-padX-fs, size.Y-gtx.Dp(24)-fs)
	fc, _ := rec(gtx, s.fabButton)
	at(gtx, fpos, fc)
	gs := gtx.Dp(48)
	gc, _ := rec(gtx, func(gtx C) D {
		return IconButton(gtx, &s.gear, icGear, IconStyle{Size: 48, Icon: 22})
	})
	at(gtx, image.Pt(padX, size.Y-gtx.Dp(28)-gs), gc)
	return D{Size: size}
}

func (s *todoScreen) openFabMenu(gtx C) {
	m := &Menu{
		Up: true, Right: true, MinW: 148,
		Anchor: s.u.anchorOf(&s.fab, image.Pt(gtx.Dp(56), gtx.Dp(56))),
		Items: []MenuItem{
			{Label: "Note", Icon: icNote, Act: func() { s.u.openNoteDialog(nil) }},
			{Label: "Goal", Icon: icGoal, Act: func() { s.u.openGoalDialog(nil) }},
		},
	}
	// Gap of 12dp above the FAB, as on the web.
	m.Anchor.Min.Y -= gtx.Dp(8)
	s.fabMenu = m
	s.u.OpenMenu(m)
}

func (s *todoScreen) fabButton(gtx C) D {
	open := s.u.menu != nil && s.u.menu == s.fabMenu && !s.u.menu.closing
	rot := s.fabRot.Animate(gtx, b2f(open), 180*time.Millisecond)
	return s.fab.layout(gtx, .06, func(gtx C, hover, press float32) D {
		sz := gtx.Dp(56)
		r := image.Rect(0, 0, sz, sz)
		shadow(gtx, r, sz/2, shadowCard, 1-hover)
		shadow(gtx, r, sz/2, shadowRaised, hover)
		rrect(gtx, r, sz/2, cAccent)
		is := gtx.Dp(26)
		off := (sz - is) / 2
		t := op.Affine(rotateAround(image.Pt(sz/2, sz/2), rot*0.7853982)).Push(gtx.Ops)
		tt := op.Offset(image.Pt(off, off)).Push(gtx.Ops)
		icPlus.LayoutW(gtx, 26, 2.2, cInk)
		tt.Pop()
		t.Pop()
		return D{Size: r.Max}
	})
}

// ---- goals ----

func (s *todoScreen) row(id int64) *goalRow {
	r := s.goals[id]
	if r == nil {
		r = &goalRow{}
		s.goals[id] = r
	}
	return r
}

func (s *todoScreen) goalsCard(gtx C, goals []api.Goal, hideDoneRecurring bool) D {
	if s.hideDoneBtn.Clicked(gtx) {
		s.u.A.SetHideDoneRecurring(!hideDoneRecurring)
	}
	var open, done []api.Goal
	doneRecurring := 0
	for _, g := range goals {
		if g.Done {
			done = append(done, g)
			if g.Kind != api.KindOnce {
				doneRecurring++
			}
		} else {
			open = append(open, g)
		}
	}
	var visibleDone []api.Goal
	for _, g := range done {
		if hideDoneRecurring && g.Kind != api.KindOnce {
			continue
		}
		visibleDone = append(visibleDone, g)
	}
	c, d := rec(gtx, func(gtx C) D {
		gtx.Constraints.Min.X = gtx.Constraints.Max.X
		var kids []layout.FlexChild
		for _, g := range open {
			g := g
			kids = append(kids, layout.Rigid(func(gtx C) D { return s.goalRow(gtx, g) }))
		}
		if len(done) > 0 && len(open) > 0 {
			kids = append(kids, layout.Rigid(func(gtx C) D {
				return layout.Inset{Top: 6, Bottom: 6}.Layout(gtx, rule)
			}))
		}
		if doneRecurring > 0 {
			kids = append(kids, layout.Rigid(func(gtx C) D {
				return s.doneRecurringToggle(gtx, hideDoneRecurring, doneRecurring)
			}))
		}
		for _, g := range visibleDone {
			g := g
			kids = append(kids, layout.Rigid(func(gtx C) D { return s.goalRow(gtx, g) }))
		}
		return layout.Inset{Top: 6, Bottom: 6}.Layout(gtx, func(gtx C) D {
			return layout.Flex{Axis: layout.Vertical}.Layout(gtx, kids...)
		})
	})
	r := image.Rectangle{Max: d.Size}
	rad := gtx.Dp(8)
	shadow(gtx, r, rad, shadowCard, 1)
	rrect(gtx, r, rad, cBg)
	border(gtx, r, rad, gtx.Dp(1), cLine)
	st := clipRRect(gtx, r, rad)
	c.Add(gtx.Ops)
	st.Pop()
	return d
}

func (s *todoScreen) doneRecurringToggle(gtx C, hidden bool, count int) D {
	ic, label, baseCol := icEyeOff, "Hide recurring", cFaint
	if hidden {
		ic, label, baseCol = icEye, "Show recurring ("+strconv.Itoa(count)+")", cMuted
	}
	return layout.Inset{Left: 10, Right: 10, Top: 2, Bottom: 2}.Layout(gtx, func(gtx C) D {
		return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
			layout.Rigid(func(gtx C) D {
				return s.hideDoneBtn.layout(gtx, .04, func(gtx C, hover, press float32) D {
					col := mix(baseCol, cInk, hover)
					c, d := rec(gtx, func(gtx C) D {
						return layout.Inset{Left: 8, Right: 10, Top: 6, Bottom: 6}.Layout(gtx, func(gtx C) D {
							return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
								layout.Rigid(func(gtx C) D { return ic.Layout(gtx, 14, col) }),
								layout.Rigid(layout.Spacer{Width: 6}.Layout),
								layout.Rigid(func(gtx C) D { return txt(12, font.Normal, col).Layout(gtx, label) }),
							)
						})
					})
					if hover > 0 {
						r := image.Rectangle{Max: d.Size}
						rrect(gtx, r, d.Size.Y/2, withAlpha(cHover, hover))
					}
					c.Add(gtx.Ops)
					return d
				})
			}),
		)
	})
}

func (s *todoScreen) goalRow(gtx C, g api.Goal) D {
	r := s.row(g.ID)
	a := s.u.A
	repeat := g.Kind == api.KindRepeat
	if r.tick.Clicked(gtx) {
		if repeat {
			a.AddOne(g, true)
		} else {
			a.SetDone(g, !g.Done)
		}
	}
	if r.undo.Clicked(gtx) {
		a.AddOne(g, false)
	}
	if r.row.Clicked(gtx) {
		s.u.openGoalDialog(&g)
	}
	hover := r.hov.Animate(gtx, b2f(r.row.Hovered() || r.tick.Hovered() || r.undo.Hovered()), 120*time.Millisecond)
	// The row is the click target for editing; the tick and undo sit above it.
	call, d := rec(gtx, func(gtx C) D {
		gtx.Constraints.Min.X = gtx.Constraints.Max.X
		return layout.Inset{Left: 8, Right: 16}.Layout(gtx, func(gtx C) D {
			return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
				layout.Rigid(func(gtx C) D { return s.tick(gtx, r, g) }),
				layout.Rigid(layout.Spacer{Width: 4}.Layout),
				layout.Flexed(1, func(gtx C) D {
					return layout.Inset{Top: 10, Bottom: 10, Left: 8, Right: 8}.Layout(gtx, func(gtx C) D {
						col := cInk
						if g.Done {
							col = cFaint
						}
						return richLabel(gtx, g.Title, Text{Size: 16, Color: col, LineHeight: 1.4}, g.Done)
					})
				}),
				layout.Rigid(func(gtx C) D { return s.meta(gtx, r, g, hover) }),
				layout.Rigid(layout.Spacer{Width: 4}.Layout),
				layout.Rigid(func(gtx C) D {
					return rightText(gtx, gtx.Dp(36), "+"+strconv.Itoa(g.Points), txt(13, font.Normal, cFaint))
				}),
			)
		})
	})
	size := image.Pt(d.Size.X, max(d.Size.Y, gtx.Dp(44)))
	fill(gtx, image.Rectangle{Max: size}, withAlpha(cHover, hover))
	gtx.Constraints = layout.Exact(size)
	r.row.layout(gtx, 0, func(gtx C, _, _ float32) D { return D{Size: size} })
	at(gtx, image.Pt(0, (size.Y-d.Size.Y)/2), call)
	return D{Size: size}
}

func (s *todoScreen) meta(gtx C, r *goalRow, g api.Goal, rowHover float32) D {
	switch g.Kind {
	case api.KindDaily:
		return txt(13, font.Normal, cFaint).Layout(gtx, "daily")
	case api.KindWeekly:
		return txt(13, font.Normal, cFaint).Layout(gtx, "weekly")
	case api.KindRepeat:
		if g.Count <= 0 {
			return D{}
		}
		return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
			layout.Rigid(func(gtx C) D {
				// Fades in with the row hover.
				o := paint.PushOpacity(gtx.Ops, rowHover)
				d := IconButton(gtx, &r.undo, icMinus, IconStyle{Size: 28, Icon: 16, Color: cFaint, Hover: cInk})
				o.Pop()
				return d
			}),
			layout.Rigid(layout.Spacer{Width: 4}.Layout),
			layout.Rigid(func(gtx C) D { return txt(13, font.Normal, cMuted).Layout(gtx, "×"+strconv.Itoa(g.Count)) }),
		)
	}
	return D{}
}

// tick is the round check (or + for repeat goals).
func (s *todoScreen) tick(gtx C, r *goalRow, g api.Goal) D {
	repeat := g.Kind == api.KindRepeat
	on := r.tickFill.Animate(gtx, b2f(g.Done && !repeat), 150*time.Millisecond)
	return r.tick.layout(gtx, .08, func(gtx C, hover, press float32) D {
		sz := gtx.Dp(36)
		circleAt(gtx, image.Pt(sz/2, sz/2), sz/2, withAlpha(cIconHover, hover))
		ring := gtx.Dp(20)
		o := (sz - ring) / 2
		rr := image.Rect(o, o, o+ring, o+ring)
		fillAmt := on
		if repeat {
			fillAmt = press
		}
		if fillAmt > 0 {
			rrect(gtx, rr, ring/2, withAlpha(cAccent, fillAmt))
		}
		border(gtx, rr, ring/2, gtx.Dp(2), mix(cMuted, cAccent, fillAmt))
		is := gtx.Dp(16)
		t := op.Offset(image.Pt((sz-is)/2, (sz-is)/2)).Push(gtx.Ops)
		if repeat {
			icPlus.LayoutW(gtx, 16, 3, mix(cMuted, cInk, press))
		} else if on > 0 {
			icCheck.LayoutW(gtx, 16, 3, withAlpha(cInk, on))
		}
		t.Pop()
		return D{Size: image.Pt(sz, sz)}
	})
}

// ---- notes ----

func (s *todoScreen) card(id int64) *noteCard {
	c := s.notes[id]
	if c == nil {
		c = &noteCard{}
		s.notes[id] = c
	}
	return c
}

// masonry places notes in the shortest column, like Keep.
func (s *todoScreen) masonry(gtx C, notes []api.Note) D {
	if len(notes) == 0 {
		return D{}
	}
	w := gtx.Constraints.Max.X
	gp := gtx.Dp(16)
	colMin := gtx.Dp(240)
	cols := max(1, (w+gp)/(colMin+gp))
	if w < gtx.Dp(600) {
		gp = gtx.Dp(10)
		cols = max(1, min(2, (w+gp)/(gtx.Dp(150)+gp)))
	}
	cw := (w - (cols-1)*gp) / cols
	heights := make([]int, cols)
	for _, n := range notes {
		n := n
		col := 0
		for i := range heights {
			if heights[i] < heights[col] {
				col = i
			}
		}
		cg := gtx
		cg.Constraints = layout.Exact(image.Pt(cw, 0))
		cg.Constraints.Max.Y = 1 << 24
		c, d := rec(cg, func(gtx C) D { return s.noteCard(gtx, n) })
		at(gtx, image.Pt(col*(cw+gp), heights[col]), c)
		heights[col] += d.Size.Y + gp
	}
	h := 0
	for _, v := range heights {
		h = max(h, v)
	}
	return D{Size: image.Pt(w, h)}
}

func (s *todoScreen) noteCard(gtx C, n api.Note) D {
	c := s.card(n.ID)
	if c.pin.Clicked(gtx) {
		s.u.A.TogglePin(n)
	}
	if c.card.Clicked(gtx) {
		s.u.openNoteDialog(&n)
	}
	hasText := n.Title != "" || n.Body != ""
	hover := c.lift.Animate(gtx, b2f(c.card.Hovered() || c.pin.Hovered()), 160*time.Millisecond)
	bg := noteColor(n.Color)
	rad := gtx.Dp(8)
	strip, sd := rec(gtx, func(gtx C) D { return s.u.noteImages(gtx, n.Images) })
	content, d := rec(gtx, func(gtx C) D {
		if !hasText && len(n.Images) > 0 {
			return D{}
		}
		return layout.Inset{Top: 12, Bottom: 12, Left: 16, Right: 16}.Layout(gtx, func(gtx C) D {
			return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
				layout.Rigid(func(gtx C) D {
					if n.Title == "" {
						return D{}
					}
					return layout.Inset{Bottom: 8, Right: 28}.Layout(gtx, func(gtx C) D {
						return Text{Size: 16, Weight: font.Medium, Color: cInk, LineHeight: 1.35}.Layout(gtx, n.Title)
					})
				}),
				layout.Rigid(func(gtx C) D {
					if n.Body == "" {
						return D{}
					}
					right := unit.Dp(0)
					if n.Title == "" {
						right = 28
					}
					return layout.Inset{Right: right}.Layout(gtx, func(gtx C) D {
						return Text{Size: 14, Color: cInk, LineHeight: 1.45, MaxLines: 15}.Layout(gtx, strings.TrimRight(n.Body, "\n"))
					})
				}),
			)
		})
	})
	size := image.Pt(gtx.Constraints.Max.X, sd.Size.Y+d.Size.Y)
	r := image.Rectangle{Max: size}
	shadow(gtx, r, rad, shadowCard, hover)
	rrect(gtx, r, rad, bg)
	if len(n.Images) > 0 {
		cl := clipRRect(gtx, r, rad)
		strip.Add(gtx.Ops)
		cl.Pop()
	}
	if n.Color == "" || n.Color == "default" {
		border(gtx, r, rad, gtx.Dp(1), cLine)
	}
	cg := gtx
	cg.Constraints = layout.Exact(size)
	c.card.layout(cg, 0, func(gtx C, _, _ float32) D {
		pointerDefault(gtx)
		return D{Size: size}
	})
	at(gtx, image.Pt(0, sd.Size.Y), content)
	// Pin: shown on hover or when pinned.
	vis := max(hover, b2f(n.Pinned))
	if vis > 0 {
		pc, pd := rec(gtx, func(gtx C) D {
			ic := icPin
			if n.Pinned {
				ic = icPinFilled
			}
			o := paint.PushOpacity(gtx.Ops, vis)
			st := IconStyle{Size: 32, Color: cMuted, Hover: cInk}
			if len(n.Images) > 0 {
				st.Color, st.Bg = cInk, withAlpha(cBg, .85)
			}
			d := IconButton(gtx, &c.pin, ic, st)
			o.Pop()
			return d
		})
		at(gtx, image.Pt(size.X-gtx.Dp(6)-pd.Size.X, gtx.Dp(6)), pc)
	}
	return D{Size: size}
}

// ---- goal dialog ----

type goalDialog struct {
	u      *UI
	g      *api.Goal
	dlg    *Dialog
	title  *Input
	points *Input
	kind   string
	chips  [4]Btn
	del    Btn
	save   Btn
	focus  bool
	busy   bool
}

var goalKinds = []struct{ k, label string }{
	{api.KindOnce, "Once"}, {api.KindDaily, "Daily"}, {api.KindWeekly, "Weekly"}, {api.KindRepeat, "Repeat"},
}

func (u *UI) openGoalDialog(g *api.Goal) {
	d := &goalDialog{u: u, g: g, title: NewInput("Goal", true), points: NewInput("", true), kind: api.KindOnce, focus: true}
	d.points.Filter = "0123456789"
	d.points.MaxLen = 5
	d.points.InputHint = key.HintNumeric
	d.points.SetText("10")
	if g != nil {
		d.title.SetText(g.Title)
		d.points.SetText(strconv.Itoa(g.Points))
		d.kind = g.Kind
	}
	d.title.SetCaret(d.title.Len(), d.title.Len())
	d.dlg = u.OpenDialog(&Dialog{Content: d.layout, Dismiss: func() { u.CloseDialog(d.dlg) }})
}

func (d *goalDialog) submit() {
	title := strings.TrimSpace(d.title.Text())
	if title == "" || d.busy {
		if title == "" {
			d.focus = true
		}
		return
	}
	pts, _ := strconv.Atoi(d.points.Text())
	pts = min(max(pts, 0), 10000)
	var id int64
	if d.g != nil {
		id = d.g.ID
	}
	d.busy = true
	d.u.A.SaveGoal(id, title, d.kind, pts, func(ok bool) {
		d.busy = false
		if ok {
			d.u.CloseDialog(d.dlg)
		}
	})
}

func (d *goalDialog) layout(gtx C) D {
	if d.title.Submitted(gtx) || d.points.Submitted(gtx) {
		d.submit()
	}
	if d.save.Clicked(gtx) {
		d.submit()
	}
	for i := range d.chips {
		if d.chips[i].Clicked(gtx) {
			d.kind = goalKinds[i].k
		}
	}
	if d.del.Clicked(gtx) && d.g != nil {
		id := d.g.ID
		d.u.A.DeleteGoal(id, func(ok bool) {
			if ok {
				d.u.CloseDialog(d.dlg)
			}
		})
	}
	if d.focus {
		d.focus = false
		d.title.Focus(gtx)
	}
	return sheet(gtx, cBg, func(gtx C) D {
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
			layout.Rigid(func(gtx C) D {
				return layout.Inset{Top: 6, Bottom: 6}.Layout(gtx, func(gtx C) D {
					return d.title.Layout(gtx, InputStyle{Bare: true, Size: 20, Weight: font.Medium})
				})
			}),
			layout.Rigid(func(gtx C) D {
				return layout.Inset{Top: 10}.Layout(gtx, func(gtx C) D {
					return layout.Flex{Alignment: layout.Middle, Spacing: layout.SpaceBetween}.Layout(gtx,
						layout.Rigid(func(gtx C) D {
							var kids []layout.FlexChild
							for i, k := range goalKinds {
								i, k := i, k
								if i > 0 {
									kids = append(kids, layout.Rigid(layout.Spacer{Width: 6}.Layout))
								}
								kids = append(kids, layout.Rigid(func(gtx C) D { return Chip(gtx, &d.chips[i], k.label, d.kind == k.k) }))
							}
							return layout.Flex{}.Layout(gtx, kids...)
						}),
						layout.Rigid(layout.Spacer{Width: 12}.Layout),
						layout.Rigid(d.pointsField),
					)
				})
			}),
			layout.Rigid(func(gtx C) D {
				return layout.Inset{Top: 8}.Layout(gtx, func(gtx C) D {
					return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
						layout.Rigid(func(gtx C) D {
							if d.g == nil {
								return D{}
							}
							return IconButton(gtx, &d.del, icTrash, IconStyle{})
						}),
						layout.Flexed(1, func(gtx C) D { return D{Size: image.Pt(gtx.Constraints.Min.X, 0)} }),
						layout.Rigid(func(gtx C) D { return Button(gtx, &d.save, "Save", ButtonStyle{Kind: btnText, Off: d.busy}) }),
					)
				})
			}),
		)
	})
}

func (d *goalDialog) pointsField(gtx C) D {
	foc := d.points.Focused(gtx)
	c, dims := rec(gtx, func(gtx C) D {
		return layout.Inset{Left: 10, Right: 4}.Layout(gtx, func(gtx C) D {
			return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
				layout.Rigid(func(gtx C) D { return icStar.Layout(gtx, 18, cAccent) }),
				layout.Rigid(layout.Spacer{Width: 4}.Layout),
				layout.Rigid(func(gtx C) D {
					gtx.Constraints = layout.Exact(image.Pt(gtx.Sp(15)*3, gtx.Constraints.Max.Y))
					gtx.Constraints.Min.Y = 0
					return layout.Inset{Top: 5, Bottom: 5}.Layout(gtx, func(gtx C) D {
						return d.points.Layout(gtx, InputStyle{Bare: true, Size: 15})
					})
				}),
			)
		})
	})
	r := image.Rectangle{Max: dims.Size}
	col := cLine
	if foc {
		col = cFaint
	}
	border(gtx, r, gtx.Dp(8), gtx.Dp(1), col)
	c.Add(gtx.Ops)
	return dims
}

// sheet is the dialog card: background color and the web's padding.
func sheet(gtx C, bg colorT, w layout.Widget) D {
	c, d := rec(gtx, func(gtx C) D {
		gtx.Constraints.Min.X = gtx.Constraints.Max.X
		return layout.Inset{Top: 12, Bottom: 8, Left: 16, Right: 16}.Layout(gtx, w)
	})
	rrect(gtx, image.Rectangle{Max: d.Size}, gtx.Dp(8), bg)
	c.Add(gtx.Ops)
	return d
}

// ---- note dialog ----

type noteDialog struct {
	u      *UI
	n      *api.Note
	dlg    *Dialog
	title  *Input
	body   *Input
	color  string
	pinned bool
	sw     [9]Btn
	pin    Btn
	del    Btn
	close  Btn
	bg     [3]tween
	focus  bool
	done   bool

	images  []*sheetImage
	addImg  Btn
	deleted bool
	imgView Scroller
}

func (u *UI) openNoteDialog(n *api.Note) {
	d := &noteDialog{u: u, n: n, title: NewInput("Title", true), body: NewInput("Note", false), color: "default", focus: true}
	if n != nil {
		d.title.SetText(n.Title)
		d.body.SetText(n.Body)
		d.color = n.Color
		d.pinned = n.Pinned
		for _, img := range n.Images {
			d.images = append(d.images, &sheetImage{img: img})
		}
	}
	d.body.SetCaret(d.body.Len(), d.body.Len())
	d.dlg = u.OpenDialog(&Dialog{Content: d.layout, Dismiss: d.finish})
}

// finish saves (an empty new note is dropped) and closes. With uploads still
// running, the save waits for them.
func (d *noteDialog) finish() {
	if d.done {
		return
	}
	d.done = true
	d.u.CloseDialog(d.dlg)
	if !d.uploading() {
		d.save()
	}
}

func (d *noteDialog) save() {
	images := make([]api.Image, 0, len(d.images))
	for _, si := range d.images {
		images = append(images, si.img)
	}
	title, body := strings.TrimSpace(d.title.Text()), strings.TrimRight(d.body.Text(), " \n\t")
	a := d.u.A
	if d.n == nil {
		if title != "" || body != "" || len(images) > 0 {
			a.SaveNote(0, title, body, d.color, d.pinned, images, func(bool) {})
		}
	} else if title != d.n.Title || body != d.n.Body || d.color != d.n.Color || d.pinned != d.n.Pinned ||
		!slices.EqualFunc(images, d.n.Images, func(x, y api.Image) bool { return x.ID == y.ID }) {
		a.SaveNote(d.n.ID, title, body, d.color, d.pinned, images, func(bool) {})
	}
}

func (d *noteDialog) layout(gtx C) D {
	if d.title.Submitted(gtx) {
		d.body.Focus(gtx)
	}
	for i := range d.sw {
		if d.sw[i].Clicked(gtx) {
			d.color = NoteColors[i].Name
		}
	}
	if d.pin.Clicked(gtx) {
		d.pinned = !d.pinned
	}
	if d.close.Clicked(gtx) {
		d.finish()
	}
	if d.addImg.Clicked(gtx) {
		d.addImages()
	}
	if d.del.Clicked(gtx) && d.n != nil {
		d.done, d.deleted = true, true
		id := d.n.ID
		d.u.A.DeleteNote(id, func(bool) {})
		d.u.CloseDialog(d.dlg)
	}
	if d.focus {
		d.focus = false
		d.body.Focus(gtx)
	}
	target := noteColor(d.color)
	bg := colorNRGBA(
		d.bg[0].Animate(gtx, float32(target.R), 180*time.Millisecond),
		d.bg[1].Animate(gtx, float32(target.G), 180*time.Millisecond),
		d.bg[2].Animate(gtx, float32(target.B), 180*time.Millisecond),
	)
	maxBody := int(float32(d.u.win.Y) * .6)
	if len(d.images) > 0 {
		maxBody = int(float32(d.u.win.Y) * .3)
	}
	return sheet(gtx, bg, func(gtx C) D {
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
			layout.Rigid(d.imageList),
			layout.Rigid(func(gtx C) D {
				return layout.Inset{Top: 6, Bottom: 6}.Layout(gtx, func(gtx C) D {
					return d.title.Layout(gtx, InputStyle{Bare: true, Size: 20, Weight: font.Medium})
				})
			}),
			layout.Rigid(func(gtx C) D {
				return layout.Inset{Top: 6, Bottom: 6}.Layout(gtx, func(gtx C) D {
					gtx.Constraints.Max.Y = min(gtx.Constraints.Max.Y, maxBody)
					return d.body.Layout(gtx, InputStyle{Bare: true, Size: 15, LineHeight: 1.5, MinLines: 3})
				})
			}),
			layout.Rigid(func(gtx C) D {
				return layout.Inset{Top: 8}.Layout(gtx, func(gtx C) D {
					return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
						layout.Rigid(func(gtx C) D {
							var kids []layout.FlexChild
							for i, c := range NoteColors {
								i, c := i, c
								if i > 0 {
									kids = append(kids, layout.Rigid(layout.Spacer{Width: 6}.Layout))
								}
								kids = append(kids, layout.Rigid(func(gtx C) D { return Swatch(gtx, &d.sw[i], c.C, d.color == c.Name) }))
							}
							return layout.Flex{Alignment: layout.Middle}.Layout(gtx, kids...)
						}),
						layout.Flexed(1, func(gtx C) D { return D{Size: image.Pt(gtx.Constraints.Min.X, 0)} }),
						layout.Rigid(func(gtx C) D { return IconButton(gtx, &d.addImg, icImage, IconStyle{}) }),
						layout.Rigid(func(gtx C) D {
							if d.n == nil {
								return D{}
							}
							ic := icPin
							if d.pinned {
								ic = icPinFilled
							}
							return IconButton(gtx, &d.pin, ic, IconStyle{})
						}),
						layout.Rigid(func(gtx C) D {
							if d.n == nil {
								return D{}
							}
							return IconButton(gtx, &d.del, icTrash, IconStyle{})
						}),
						layout.Rigid(func(gtx C) D { return Button(gtx, &d.close, "Close", ButtonStyle{Kind: btnText}) }),
					)
				})
			}),
		)
	})
}
