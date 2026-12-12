package ui

import (
	"image"
	"math"
	"time"

	"gioui.org/f32"
	"gioui.org/gesture"
	"gioui.org/io/event"
	"gioui.org/io/pointer"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/unit"
)

// Scroller is a vertical scroll view. Mouse wheel notches glide (like a
// browser's smooth scrolling); touchpad deltas apply directly, so they
// follow the fingers. The scrollbar shows while scrolling or hovered and
// can be dragged.
type Scroller struct {
	Off     float32
	target  float32
	max     float32
	view    int
	content int
	last    time.Time

	hovered    bool
	scrolledAt time.Time
	vis        tween
	thick      tween

	drag         gesture.Drag
	dragging     bool
	dragFrom     float32
	dragFromOff  float32
	barHover     bool
	reveal       [2]int
	revealWanted bool
}

// Visible is the shown part of the content, in content coordinates.
func (s *Scroller) Visible() (top, bottom int) {
	return int(s.Off), int(s.Off) + s.view
}

func (s *Scroller) View() int { return s.view }

// Reveal scrolls (at once) so content rows [top, bottom] are in view.
func (s *Scroller) Reveal(top, bottom int) {
	s.reveal = [2]int{top, bottom}
	s.revealWanted = true
}

// ScrollTo jumps to an offset.
func (s *Scroller) ScrollTo(y float32) {
	s.Off, s.target = y, y
}

// ScrollBy glides by dy pixels (keyboard paging).
func (s *Scroller) ScrollBy(dy float32) {
	s.target = clampf(s.target+dy, 0, s.max)
}

func clampf(v, lo, hi float32) float32 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func (s *Scroller) update(gtx C) {
	for {
		ev, ok := gtx.Event(pointer.Filter{
			Target:  s,
			Kinds:   pointer.Scroll | pointer.Enter | pointer.Leave | pointer.Move,
			ScrollY: pointer.ScrollRange{Min: -int(math.Ceil(float64(s.target))), Max: int(s.max - s.target)},
		})
		if !ok {
			break
		}
		e, ok := ev.(pointer.Event)
		if !ok {
			continue
		}
		switch e.Kind {
		case pointer.Enter, pointer.Move:
			s.hovered = true
		case pointer.Leave:
			s.hovered = false
		case pointer.Scroll:
			// Gio trims the delta to the range left, so near an edge a
			// wheel notch arrives small (or as 0 at the edge itself).
			dy := e.Scroll.Y
			s.scrolledAt = gtx.Now
			if dy == 0 {
				break
			}
			if math.Abs(float64(dy)) >= 50 {
				// A wheel notch (Gio reports 150 px): glide about 100 dp.
				step := float32(gtx.Dp(100))
				if dy < 0 {
					step = -step
				}
				n := float32(math.Round(math.Abs(float64(dy)) / 150))
				s.target = clampf(s.target+step*max(n, 1), 0, s.max)
			} else {
				// Touchpad deltas follow the fingers. A delta that hits an
				// edge, or lands while a glide runs, may be a trimmed
				// notch, so it glides instead of snapping.
				gliding := s.Off != s.target
				s.target = clampf(s.target+dy, 0, s.max)
				if !gliding && s.target > 0 && s.target < s.max {
					s.Off = s.target
				}
			}
		}
	}
	// Scrollbar drag.
	for {
		e, ok := s.drag.Update(gtx.Metric, gtx.Source, gesture.Vertical)
		if !ok {
			break
		}
		track := float32(s.view)
		thumb := s.thumbLen()
		switch e.Kind {
		case pointer.Press:
			s.dragging = true
			top := s.Off / max(s.max, 1) * (track - thumb)
			if e.Position.Y < top || e.Position.Y > top+thumb {
				// Jump so the thumb centers on the press.
				s.Off = clampf((e.Position.Y-thumb/2)/max(track-thumb, 1)*s.max, 0, s.max)
				s.target = s.Off
			}
			s.dragFrom, s.dragFromOff = e.Position.Y, s.Off
		case pointer.Drag:
			if track > thumb {
				s.Off = clampf(s.dragFromOff+(e.Position.Y-s.dragFrom)/(track-thumb)*s.max, 0, s.max)
				s.target = s.Off
			}
			s.scrolledAt = gtx.Now
		case pointer.Release, pointer.Cancel:
			s.dragging = false
		}
	}
	for {
		ev, ok := gtx.Event(pointer.Filter{Target: &s.barHover, Kinds: pointer.Enter | pointer.Leave})
		if !ok {
			break
		}
		if e, ok := ev.(pointer.Event); ok {
			s.barHover = e.Kind == pointer.Enter
		}
	}
}

func (s *Scroller) thumbLen() float32 {
	if s.content <= 0 {
		return 0
	}
	t := float32(s.view) * float32(s.view) / float32(s.content)
	return max(t, 32)
}

// Layout lays w out with unbounded height and shows the window onto it.
func (s *Scroller) Layout(gtx C, w func(gtx C) D) D {
	s.update(gtx)
	size := gtx.Constraints.Max
	s.view = size.Y

	// Glide toward the target.
	dt := float32(gtx.Now.Sub(s.last).Seconds())
	s.last = gtx.Now
	if s.Off != s.target {
		dt = clampf(dt, 0, .05)
		k := 1 - float32(math.Exp(float64(-dt/.07)))
		s.Off += (s.target - s.Off) * k
		if math.Abs(float64(s.target-s.Off)) < .5 {
			s.Off = s.target
		}
		gtx.Execute(op.InvalidateCmd{})
	}

	cgtx := gtx
	cgtx.Constraints.Min = image.Pt(size.X, 0)
	cgtx.Constraints.Max = image.Pt(size.X, 1<<24)

	defer clip.Rect{Max: size}.Push(gtx.Ops).Pop()
	event.Op(gtx.Ops, s)

	m := op.Record(gtx.Ops)
	d := w(cgtx)
	call := m.Stop()
	s.content = d.Size.Y
	s.max = float32(max(0, s.content-s.view))
	if s.revealWanted {
		s.revealWanted = false
		margin := gtx.Dp(24)
		top, bottom := s.reveal[0]-margin, s.reveal[1]+margin
		if bottom-top > s.view {
			bottom = top + s.view
		}
		if float32(top) < s.Off {
			s.Off = float32(top)
		} else if float32(bottom) > s.Off+float32(s.view) {
			s.Off = float32(bottom - s.view)
		}
		s.Off = clampf(s.Off, 0, s.max)
		s.target = s.Off
	}
	s.Off = clampf(s.Off, 0, s.max)
	s.target = clampf(s.target, 0, s.max)

	t := op.Affine(f32.Affine2D{}.Offset(f32.Pt(0, -float32(math.Round(float64(s.Off)))))).Push(gtx.Ops)
	call.Add(gtx.Ops)
	t.Pop()

	s.layoutBar(gtx, size)
	return D{Size: size}
}

func (s *Scroller) layoutBar(gtx C, size image.Point) {
	if s.max <= 0 {
		return
	}
	recent := gtx.Now.Sub(s.scrolledAt) < 900*time.Millisecond
	want := b2f(recent || s.hovered || s.dragging)
	if recent {
		// Wake up to fade out.
		gtx.Execute(op.InvalidateCmd{At: s.scrolledAt.Add(900 * time.Millisecond)})
	}
	vis := s.vis.Animate(gtx, want, 200*time.Millisecond)
	strip := gtx.Dp(12)
	area := image.Rect(size.X-strip, 0, size.X, size.Y)
	st := clip.Rect(area).Push(gtx.Ops)
	pointer.CursorDefault.Add(gtx.Ops)
	event.Op(gtx.Ops, &s.barHover)
	tr := op.Offset(area.Min).Push(gtx.Ops)
	s.drag.Add(gtx.Ops)
	tr.Pop()
	st.Pop()
	if vis <= 0 {
		return
	}
	thick := s.thick.Animate(gtx, b2f(s.barHover || s.dragging), 120*time.Millisecond)
	wpx := float32(gtx.Dp(unit.Dp(5 + 3*thick)))
	thumb := s.thumbLen()
	top := s.Off / s.max * (float32(size.Y) - thumb)
	pad := float32(gtx.Dp(3))
	r := image.Rect(int(float32(size.X)-wpx-pad), int(top+pad), int(float32(size.X)-pad), int(top+thumb-pad))
	rrect(gtx, r, r.Dx()/2, withAlpha(argb(0xff000000), vis*(.25+.15*thick)))
}
