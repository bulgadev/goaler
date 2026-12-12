package ui

import (
	"image"
	"testing"
	"time"

	"gioui.org/f32"
	"gioui.org/io/input"
	"gioui.org/io/pointer"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/unit"
)

type scrollRig struct {
	s   Scroller
	r   input.Router
	ops op.Ops
	now time.Time
}

// frame lays out 500px of view onto 1000px of content, 16ms apart.
func (g *scrollRig) frame() {
	g.ops.Reset()
	gtx := layout.Context{
		Ops:         &g.ops,
		Now:         g.now,
		Metric:      unit.Metric{PxPerDp: 1, PxPerSp: 1},
		Constraints: layout.Exact(image.Pt(400, 500)),
		Source:      g.r.Source(),
	}
	g.s.Layout(gtx, func(gtx C) D { return D{Size: image.Pt(400, 1000)} })
	g.r.Frame(&g.ops)
	g.now = g.now.Add(16 * time.Millisecond)
}

func (g *scrollRig) wheel(dy float32) {
	g.r.Queue(pointer.Event{Kind: pointer.Scroll, Source: pointer.Mouse, Position: f32.Pt(200, 250), Scroll: f32.Pt(0, dy)})
	g.frame()
}

func (g *scrollRig) settle() {
	for range 120 {
		g.frame()
	}
}

func TestScrollerGlidesIntoEdges(t *testing.T) {
	g := &scrollRig{now: time.Unix(1_800_000_000, 0)}
	g.frame()
	g.r.Queue(pointer.Event{Kind: pointer.Move, Source: pointer.Mouse, Position: f32.Pt(200, 250)})
	g.frame()

	// Notches that reach the bottom, then one more while the glide runs:
	// that one arrives trimmed to 0 and must not snap to the end.
	for range 5 {
		g.wheel(150)
	}
	if g.s.target != 500 {
		t.Fatalf("target %v, want 500", g.s.target)
	}
	g.frame() // real notches come frames apart; the range is now 0
	g.wheel(150)
	if g.s.Off >= 500 {
		t.Fatalf("snapped to the bottom mid-glide: off %v", g.s.Off)
	}
	g.settle()
	if g.s.Off != 500 {
		t.Fatalf("did not reach the bottom: %v", g.s.Off)
	}

	// Up near the top, then a notch trimmed to the 30px left.
	g.s.ScrollTo(30)
	g.frame()
	g.wheel(-150)
	if g.s.Off <= 0 {
		t.Fatalf("snapped to the top: off %v", g.s.Off)
	}
	g.settle()
	if g.s.Off != 0 {
		t.Fatalf("did not reach the top: %v", g.s.Off)
	}

	// Touchpad deltas away from the edges still follow at once.
	g.s.ScrollTo(200)
	g.frame()
	g.wheel(12)
	if g.s.Off != 212 {
		t.Fatalf("touchpad delta glided: off %v, want 212", g.s.Off)
	}
}
