package ui

import (
	"image"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"gioui.org/font"
	"gioui.org/io/key"
	"gioui.org/layout"
	"gioui.org/text"
	"gioui.org/unit"

	"goaler/desktop/internal/api"
	"goaler/desktop/internal/local"
	"goaler/desktop/internal/state"
)

type authMode int

const (
	modeSignIn authMode = iota
	modeSignUp
	modeRecover
	modeServer
)

type authScreen struct {
	u      *UI
	mode   authMode
	scroll Scroller

	user, pass, email, key, newPass, confirm, server *Input

	submit, toSignUp, toSignIn, toRecover, toServer, cancel Btn

	busy       bool
	err        string
	signupOK   bool
	infoFor    string
	focusFirst bool
}

func newAuthScreen(u *UI) *authScreen {
	s := &authScreen{u: u,
		user:    NewInput("", true),
		pass:    NewPassword(""),
		email:   NewInput("You can add this later", true),
		key:     NewInput("XXXX-XXXX-XXXX-…", false),
		newPass: NewPassword(""),
		confirm: NewPassword(""),
		server:  NewInput(local.DefaultServer, true),
	}
	s.signupOK = true
	s.key.Submit = false
	s.user.InputHint = key.HintText
	s.email.InputHint = key.HintEmail
	s.server.InputHint = key.HintURL
	s.focusFirst = true
	return s
}

var usernameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{2,31}$`)

// localTimezone is the IANA name of the system zone (the server keeps
// days in it).
func localTimezone() string {
	if tz := os.Getenv("TZ"); tz != "" && !strings.HasPrefix(tz, ":") {
		return tz
	}
	if p, err := filepath.EvalSymlinks("/etc/localtime"); err == nil {
		if i := strings.Index(p, "zoneinfo/"); i >= 0 {
			return p[i+len("zoneinfo/"):]
		}
	}
	if b, err := os.ReadFile("/etc/timezone"); err == nil {
		if s := strings.TrimSpace(string(b)); s != "" {
			return s
		}
	}
	return "UTC"
}

func (s *authScreen) setMode(m authMode) {
	s.mode = m
	s.err = ""
	s.focusFirst = true
	if m == modeServer {
		s.server.SetText(s.u.A.Server())
	}
}

// loadInfo asks the server whether sign-ups are open.
func (s *authScreen) loadInfo() {
	srv := s.u.A.Server()
	if s.infoFor == srv {
		return
	}
	s.infoFor = srv
	state.Async(s.u.A, func() (api.ServerInfo, error) { return s.u.A.API.Server() }, func(i api.ServerInfo, err error) {
		if s.infoFor != srv {
			return
		}
		if err != nil {
			if api.IsOffline(err) {
				s.err = "Can't reach " + srv
			}
			return
		}
		s.signupOK = i.Signup
	})
}

func (s *authScreen) done(sess api.Session, err error) {
	s.busy = false
	if err != nil {
		switch {
		case api.IsOffline(err):
			s.err = "Can't reach " + s.u.A.Server()
		default:
			s.err = api.Message(err)
		}
		return
	}
	s.pass.SetText("")
	s.newPass.SetText("")
	s.confirm.SetText("")
	s.key.SetText("")
	switch s.mode {
	case modeSignIn:
		s.u.keyReason = "upgrade"
	case modeRecover:
		s.u.keyReason = "rotated"
	default:
		s.u.keyReason = ""
	}
	s.u.A.SignedIn(sess)
}

func (s *authScreen) send() {
	if s.busy {
		return
	}
	a := s.u.A
	user := strings.TrimSpace(s.user.Text())
	tz := localTimezone()
	s.err = ""
	switch s.mode {
	case modeSignIn:
		pass := s.pass.Text()
		if user == "" || pass == "" {
			s.err = "Enter your username and password."
			return
		}
		s.busy = true
		state.Async(a, func() (api.Session, error) { return a.API.Login(user, pass, tz) }, s.done)
	case modeSignUp:
		pass := s.pass.Text()
		email := strings.TrimSpace(s.email.Text())
		switch {
		case !usernameRe.MatchString(user):
			s.err = "Usernames are 3 to 32 letters, digits, - or _, starting with a letter or digit."
			return
		case len(pass) < 8 || len(pass) > 72:
			s.err = "Passwords are 8 to 72 characters."
			return
		}
		s.busy = true
		state.Async(a, func() (api.Session, error) { return a.API.Signup(user, pass, email, tz) }, s.done)
	case modeRecover:
		k := strings.ToUpper(strings.Join(strings.Fields(s.key.Text()), ""))
		np, cf := s.newPass.Text(), s.confirm.Text()
		switch {
		case user == "" || k == "":
			s.err = "Enter your username and recovery key."
			return
		case len(np) < 8 || len(np) > 72:
			s.err = "Passwords are 8 to 72 characters."
			return
		case np != cf:
			s.err = "The new passwords don't match."
			return
		}
		s.busy = true
		state.Async(a, func() (api.Session, error) { return a.API.Recover(user, k, np) }, s.done)
	case modeServer:
		v := strings.TrimSpace(s.server.Text())
		if v == "" {
			v = local.DefaultServer
		}
		if !strings.Contains(v, "://") {
			v = "https://" + v
		}
		pu, err := url.Parse(v)
		if err != nil || pu.Host == "" || (pu.Scheme != "http" && pu.Scheme != "https") {
			s.err = "Enter a server address like https://goaler.example.com"
			return
		}
		v = strings.TrimRight(pu.Scheme+"://"+pu.Host+pu.Path, "/")
		a.SetServer(v)
		s.infoFor = ""
		s.signupOK = true
		s.setMode(modeSignIn)
	}
}

func (s *authScreen) Layout(gtx C) D {
	s.loadInfo()
	if s.submit.Clicked(gtx) {
		s.send()
	}
	if s.toSignUp.Clicked(gtx) {
		s.setMode(modeSignUp)
	}
	if s.toSignIn.Clicked(gtx) || s.cancel.Clicked(gtx) {
		s.setMode(modeSignIn)
	}
	if s.toRecover.Clicked(gtx) {
		s.setMode(modeRecover)
	}
	if s.toServer.Clicked(gtx) {
		s.setMode(modeServer)
	}
	// Enter moves to the next field, or sends from the last one.
	chain := s.fields()
	for i, in := range chain {
		if in.Submitted(gtx) {
			if i+1 < len(chain) {
				chain[i+1].Focus(gtx)
			} else {
				s.send()
			}
		}
	}
	if s.focusFirst && len(chain) > 0 {
		s.focusFirst = false
		chain[0].Focus(gtx)
	}

	fill(gtx, image.Rectangle{Max: gtx.Constraints.Max}, cPage)
	return s.scroll.Layout(gtx, func(gtx C) D {
		view := s.scroll.View()
		pad := gtx.Dp(24)
		gtx.Constraints.Max.X -= 2 * pad
		call, d := rec(gtx, func(gtx C) D { return maxWidth(gtx, 390, s.card) })
		h := max(view, d.Size.Y+2*pad)
		at(gtx, image.Pt(pad, (h-d.Size.Y)/2), call)
		return D{Size: image.Pt(gtx.Constraints.Max.X+2*pad, h)}
	})
}

func (s *authScreen) fields() []*Input {
	switch s.mode {
	case modeSignIn:
		return []*Input{s.user, s.pass}
	case modeSignUp:
		return []*Input{s.user, s.pass, s.email}
	case modeRecover:
		return []*Input{s.user, s.newPass, s.confirm}
	case modeServer:
		return []*Input{s.server}
	}
	return nil
}

func (s *authScreen) card(gtx C) D {
	call, d := rec(gtx, func(gtx C) D {
		gtx.Constraints.Min.X = gtx.Constraints.Max.X
		return layout.Inset{Top: 28, Bottom: 24, Left: 26, Right: 26}.Layout(gtx, s.cardContent)
	})
	r := image.Rectangle{Max: d.Size}
	rad := gtx.Dp(12)
	shadow(gtx, r, rad, shadowSoft, 1)
	rrect(gtx, r, rad, cBg)
	border(gtx, r, rad, gtx.Dp(1), cLine)
	call.Add(gtx.Ops)
	return d
}

func brandMark(gtx C, size unit.Dp) D {
	px := gtx.Dp(size)
	rrect(gtx, image.Rect(0, 0, px, px), px/4, cAccent)
	icBrandCheck.LayoutW(gtx, unit.Dp(float32(size)*24/32), 3, cInk)
	return D{Size: image.Pt(px, px)}
}

func (s *authScreen) cardContent(gtx C) D {
	var kids []layout.FlexChild
	add := func(w layout.Widget) { kids = append(kids, layout.Rigid(w)) }
	space := func(dp unit.Dp) { add(vgap(dp)) }

	add(func(gtx C) D {
		return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
			layout.Rigid(func(gtx C) D { return brandMark(gtx, 36) }),
			layout.Rigid(layout.Spacer{Width: 10}.Layout),
			layout.Rigid(func(gtx C) D { return txt(20, font.Bold, cInk).Layout(gtx, "Goaler") }),
		)
	})
	space(18)
	title := map[authMode]string{modeSignIn: "Sign in", modeSignUp: "Create account", modeRecover: "Recover account", modeServer: "Server"}[s.mode]
	add(func(gtx C) D { return txt(22, font.SemiBold, cInk).Layout(gtx, title) })
	space(18)
	if s.err != "" {
		add(func(gtx C) D { return Message(gtx, s.err, false) })
		space(14)
	}
	field := func(label, small string, in *Input, st InputStyle) {
		add(func(gtx C) D { return Field(gtx, label, small, in, st) })
		space(14)
	}
	submit := func(label string) {
		add(func(gtx C) D {
			return layout.Inset{Top: 4}.Layout(gtx, func(gtx C) D {
				return Button(gtx, &s.submit, label, ButtonStyle{Full: true, Off: s.busy})
			})
		})
	}
	foot := func(lead string, b *Btn, link string, top unit.Dp) {
		add(func(gtx C) D {
			return layout.Inset{Top: top}.Layout(gtx, func(gtx C) D {
				gtx.Constraints.Min.X = gtx.Constraints.Max.X
				return layout.Flex{Spacing: layout.SpaceSides, Alignment: layout.Baseline}.Layout(gtx,
					layout.Rigid(func(gtx C) D {
						if lead == "" {
							return D{}
						}
						return txt(14, font.Normal, cMuted).Layout(gtx, lead+" ")
					}),
					layout.Rigid(func(gtx C) D { return Link(gtx, b, link, 14, cInk) }),
				)
			})
		})
	}

	switch s.mode {
	case modeSignIn:
		field("Username", "", s.user, InputStyle{})
		field("Password", "", s.pass, InputStyle{})
		submit("Sign in")
		foot("Forgot password?", &s.toRecover, "Recover with key", 12)
		if s.signupOK {
			foot("No account yet?", &s.toSignUp, "Create one", 18)
		}
	case modeSignUp:
		if !s.signupOK {
			add(func(gtx C) D {
				return Text{Size: 15, Color: cMuted, LineHeight: 1.5}.Layout(gtx, "Sign-ups are currently closed on this server.")
			})
		} else {
			field("Username", "", s.user, InputStyle{})
			field("Password", "", s.pass, InputStyle{})
			field("Email", "(optional)", s.email, InputStyle{})
			submit("Create account")
		}
		foot("Already have an account?", &s.toSignIn, "Sign in", 18)
	case modeRecover:
		field("Username", "", s.user, InputStyle{})
		field("Recovery key", "", s.key, InputStyle{Mono: true, MinLines: 2})
		field("New password", "", s.newPass, InputStyle{})
		field("Confirm new password", "", s.confirm, InputStyle{})
		submit("Reset password")
		foot("", &s.toSignIn, "Back to sign in", 18)
	case modeServer:
		field("Server address", "", s.server, InputStyle{Mono: true})
		submit("Save")
		foot("", &s.cancel, "Cancel", 18)
	}
	if s.mode != modeServer {
		add(func(gtx C) D {
			return layout.Inset{Top: 18}.Layout(gtx, func(gtx C) D {
				gtx.Constraints.Min.X = gtx.Constraints.Max.X
				return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
					layout.Rigid(rule),
					layout.Rigid(vgap(14)),
					layout.Rigid(func(gtx C) D {
						return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
							layout.Rigid(func(gtx C) D { return txt(13, font.Normal, cMuted).Layout(gtx, "Server: ") }),
							layout.Flexed(1, func(gtx C) D {
								return Text{Size: 13, Mono: true, Color: cInk, MaxLines: 1}.Layout(gtx, s.u.A.Server())
							}),
							layout.Rigid(layout.Spacer{Width: 10}.Layout),
							layout.Rigid(func(gtx C) D { return Link(gtx, &s.toServer, "Change", 13, cInk) }),
						)
					}),
				)
			})
		})
	}
	return layout.Flex{Axis: layout.Vertical}.Layout(gtx, kids...)
}

var _ = text.Start
