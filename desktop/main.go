// Command desktop is Goaler's native desktop client: a Gio window (GPU
// drawn, no web view) talking to a Goaler server's JSON API. The session
// token and settings live in ~/.config/goaler, unsent note edits in
// ~/.local/share/goaler, cached copies in ~/.cache/goaler.
package main

import (
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"gioui.org/app"
	"gioui.org/op"
	"gioui.org/unit"

	"goaler/desktop/internal/state"
	"goaler/desktop/internal/ui"
)

func main() {
	go func() {
		run(new(app.Window))
		os.Exit(0)
	}()
	app.Main()
}

// defaultZoom follows the desktop's text scaling (GNOME's text-scaling-
// factor, which browsers honour too), unless GOALER_SCALE says otherwise.
func defaultZoom() float32 {
	if v, err := strconv.ParseFloat(os.Getenv("GOALER_SCALE"), 32); err == nil && v >= .5 && v <= 3 {
		return float32(v)
	}
	out, err := exec.Command("gsettings", "get", "org.gnome.desktop.interface", "text-scaling-factor").Output()
	if err == nil {
		if v, err := strconv.ParseFloat(strings.TrimSpace(string(out)), 32); err == nil && v >= .5 && v <= 3 {
			return float32(v)
		}
	}
	return 1
}

func run(w *app.Window) {
	a := state.New(w.Invalidate)
	if s := strings.TrimRight(os.Getenv("GOALER_SERVER"), "/"); s != "" && a.User == nil {
		a.SetServer(s)
	}
	width, height := a.Cfg.Width, a.Cfg.Height
	if width < 380 || height < 400 {
		width, height = 1000, 760
	}
	w.Option(
		app.Title("Goaler"),
		app.Size(unit.Dp(width), unit.Dp(height)),
		app.MinSize(unit.Dp(380), unit.Dp(400)),
	)
	u := ui.New(a, w, defaultZoom())
	a.RefreshAll(true)

	var ops op.Ops
	focused := false
	var pxPerDp float32 = 1
	var size struct{ x, y int }
	for {
		e := w.Event()
		u.Event(e)
		switch e := e.(type) {
		case app.DestroyEvent:
			u.Close()
			a.Wait(5 * time.Second)
			if size.x > 0 && pxPerDp > 0 {
				a.Cfg.Width = int(float32(size.x) / pxPerDp)
				a.Cfg.Height = int(float32(size.y) / pxPerDp)
				_ = a.Cfg.Save()
			}
			return
		case app.ConfigEvent:
			if e.Config.Focused && !focused {
				a.Focused()
			}
			focused = e.Config.Focused
		case app.FrameEvent:
			pxPerDp = e.Metric.PxPerDp
			size.x, size.y = e.Size.X, e.Size.Y
			gtx := app.NewContext(&ops, e)
			u.Layout(gtx)
			e.Frame(gtx.Ops)
		}
	}
}
