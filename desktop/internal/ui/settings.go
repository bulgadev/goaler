package ui

import (
	"image"
	"io"
	"slices"
	"strings"
	"time"

	"gioui.org/font"
	"gioui.org/io/clipboard"
	"gioui.org/io/key"
	"gioui.org/layout"
	"gioui.org/unit"

	"goaler/desktop/internal/api"
	"goaler/desktop/internal/local"
	"goaler/desktop/internal/state"
)

var commonTimezones = []string{
	"UTC", "America/Sao_Paulo", "America/New_York", "America/Chicago", "America/Denver",
	"America/Los_Angeles", "America/Toronto", "America/Mexico_City", "America/Argentina/Buenos_Aires",
	"Europe/London", "Europe/Lisbon", "Europe/Paris", "Europe/Berlin", "Europe/Madrid", "Europe/Amsterdam",
	"Asia/Tokyo", "Asia/Seoul", "Asia/Singapore", "Asia/Kolkata", "Australia/Sydney",
}

type settingsScreen struct {
	u      *UI
	scroll Scroller
	pin    *pinScreen

	email     *Input
	tz        string
	tzBtn     Btn
	onceClear string
	ocBtn     Btn
	saveProf  Btn
	profBusy  bool
	passSw    Toggle
	changePin Btn
	lockNow   Btn

	curPass, newPass, confirm *Input
	updPass                   Btn
	passBusy                  bool

	keyPass   *Input
	newKey    Btn
	keyBusy   bool
	server    Btn
	signOut   Btn
	back_     Btn
	notice    string
	errMsg    string
	msgAt     time.Time
	revealKey bool
	keyY      int
}

func newSettingsScreen(u *UI) *settingsScreen {
	s := &settingsScreen{u: u,
		email:   NewInput("Not set", true),
		curPass: NewPassword(""), newPass: NewPassword(""), confirm: NewPassword(""),
		keyPass: NewPassword(""),
	}
	s.email.InputHint = key.HintEmail
	if usr := u.A.User; usr != nil {
		s.email.SetText(usr.Email)
		s.tz = usr.Timezone
		s.onceClear = usr.OnceClear
	}
	if s.onceClear == "" {
		s.onceClear = api.OnceClearNextDay
	}
	return s
}

func (s *settingsScreen) back() {
	if s.pin != nil {
		s.pin = nil
		return
	}
	s.u.showSettings = false
	s.u.settings = nil
}

func (s *settingsScreen) say(ok bool, msg string) {
	if ok {
		s.notice, s.errMsg = msg, ""
	} else {
		s.notice, s.errMsg = "", msg
	}
	s.scroll.ScrollTo(0)
}

func (s *settingsScreen) fail(err error) {
	if s.u.A.SessionRejected(err) {
		return
	}
	s.say(false, api.Message(err))
}

func (s *settingsScreen) startPin(mode pinMode) {
	p := newPinScreen(s.u, mode)
	p.done = func(changed bool) { s.pin = nil }
	s.pin = p
}

func (s *settingsScreen) Layout(gtx C) D {
	if s.pin != nil {
		return s.pin.Layout(gtx)
	}
	a := s.u.A
	usr := a.User
	if usr == nil {
		return D{}
	}
	if s.back_.Clicked(gtx) {
		s.back()
		return D{}
	}
	if s.tzBtn.Clicked(gtx) {
		s.openTzMenu(gtx)
	}
	if s.ocBtn.Clicked(gtx) {
		s.openOnceClearMenu(gtx)
	}
	if s.saveProf.Clicked(gtx) || s.email.Submitted(gtx) {
		s.saveProfile()
	}
	if s.passSw.Clicked(gtx) {
		if usr.Passcode {
			s.startPin(pinOff)
		} else {
			s.startPin(pinSet)
		}
	}
	if s.changePin.Clicked(gtx) {
		s.startPin(pinChange)
	}
	if s.lockNow.Clicked(gtx) {
		s.u.lockNow()
	}
	for i, in := range []*Input{s.curPass, s.newPass, s.confirm} {
		if in.Submitted(gtx) {
			if i < 2 {
				[]*Input{s.curPass, s.newPass, s.confirm}[i+1].Focus(gtx)
			} else {
				s.changePassword()
			}
		}
	}
	if s.updPass.Clicked(gtx) {
		s.changePassword()
	}
	if s.newKey.Clicked(gtx) || s.keyPass.Submitted(gtx) {
		s.regenerateKey()
	}
	if s.server.Clicked(gtx) {
		s.u.openServerDialog()
	}
	if s.signOut.Clicked(gtx) {
		a.SignOut()
		return D{}
	}

	return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
		layout.Rigid(func(gtx C) D { return pageBar(gtx, &s.back_, "Settings") }),
		layout.Flexed(1, func(gtx C) D {
			return s.scroll.Layout(gtx, func(gtx C) D {
				return layout.Inset{Top: 28, Bottom: 80, Left: 16, Right: 16}.Layout(gtx, func(gtx C) D {
					return maxWidth(gtx, 560-32, s.content)
				})
			})
		}),
	)
}

func (s *settingsScreen) content(gtx C) D {
	usr := s.u.A.User
	sec := func(w layout.Widget) layout.FlexChild {
		return layout.Rigid(func(gtx C) D { return layout.Inset{Bottom: 28}.Layout(gtx, w) })
	}
	form := func(gtx C, kids ...layout.FlexChild) D {
		return Group(gtx, layout.Rigid(func(gtx C) D {
			return layout.UniformInset(16).Layout(gtx, func(gtx C) D {
				var spaced []layout.FlexChild
				for i, k := range kids {
					if i > 0 {
						spaced = append(spaced, layout.Rigid(vgap(14)))
					}
					spaced = append(spaced, k)
				}
				return layout.Flex{Axis: layout.Vertical}.Layout(gtx, spaced...)
			})
		}))
	}
	actions := func(w layout.Widget) layout.FlexChild {
		return layout.Rigid(func(gtx C) D {
			return layout.Flex{Spacing: layout.SpaceStart}.Layout(gtx, layout.Rigid(w))
		})
	}
	field := func(label string, in *Input) layout.FlexChild {
		return layout.Rigid(func(gtx C) D { return Field(gtx, label, "", in, InputStyle{}) })
	}
	var kids []layout.FlexChild
	if s.notice != "" || s.errMsg != "" {
		kids = append(kids, layout.Rigid(func(gtx C) D {
			return layout.Inset{Bottom: 18}.Layout(gtx, func(gtx C) D {
				if s.notice != "" {
					return Message(gtx, s.notice, true)
				}
				return Message(gtx, s.errMsg, false)
			})
		}))
	}
	kids = append(kids,
		sec(func(gtx C) D {
			return form(gtx,
				layout.Rigid(func(gtx C) D {
					return s.labelRow(gtx, "Username", usr.Username)
				}),
				field("Email", s.email),
				layout.Rigid(func(gtx C) D {
					return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
						layout.Rigid(func(gtx C) D { return FieldLabel(gtx, "Timezone", "") }),
						layout.Rigid(vgap(6)),
						layout.Rigid(s.tzSelect),
					)
				}),
				layout.Rigid(func(gtx C) D {
					return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
						layout.Rigid(func(gtx C) D { return FieldLabel(gtx, "Clear completed one-time goals", "") }),
						layout.Rigid(vgap(6)),
						layout.Rigid(s.onceClearSelect),
						layout.Rigid(vgap(6)),
						layout.Rigid(func(gtx C) D {
							return Text{Size: 13, Color: cMuted, LineHeight: 1.45}.Layout(gtx, "Completed one-time goals keep their points and calendar history after leaving the list.")
						}),
					)
				}),
				actions(func(gtx C) D {
					return Button(gtx, &s.saveProf, "Save changes", ButtonStyle{Small: true, Off: s.profBusy})
				}),
			)
		}),
		sec(func(gtx C) D {
			rows := []layout.FlexChild{
				layout.Rigid(func(gtx C) D {
					return Row(gtx, &s.passSw.Btn, true, func(gtx C) D {
						return rowContent(gtx, icLock, "4-digit Passcode", func(gtx C) D { return s.passSw.Switch(gtx, usr.Passcode) })
					})
				}),
			}
			if usr.Passcode {
				rows = append(rows,
					layout.Rigid(func(gtx C) D {
						return Row(gtx, &s.changePin, false, func(gtx C) D { return rowContent(gtx, nil, "Change Passcode", chevron) })
					}),
					layout.Rigid(func(gtx C) D {
						return Row(gtx, &s.lockNow, false, func(gtx C) D { return rowContent(gtx, nil, "Lock Now", chevron) })
					}),
				)
			}
			return Group(gtx, rows...)
		}),
		sec(func(gtx C) D {
			return form(gtx,
				field("Current password", s.curPass),
				field("New password", s.newPass),
				field("Confirm new password", s.confirm),
				actions(func(gtx C) D {
					return Button(gtx, &s.updPass, "Update password", ButtonStyle{Kind: btnSecondary, Small: true, Off: s.passBusy})
				}),
			)
		}),
		sec(func(gtx C) D {
			c, d := rec(gtx, func(gtx C) D {
				return form(gtx,
					layout.Rigid(func(gtx C) D { return s.labelRow(gtx, "Recovery key", "") }),
					layout.Rigid(func(gtx C) D {
						return layout.Inset{Top: -4}.Layout(gtx, func(gtx C) D {
							return Text{Size: 13, Color: cMuted, LineHeight: 1.5}.Layout(gtx, "Resets a forgotten password without losing your notes. A new key replaces the old one.")
						})
					}),
					field("Current password", s.keyPass),
					actions(func(gtx C) D {
						return Button(gtx, &s.newKey, "New recovery key", ButtonStyle{Kind: btnSecondary, Small: true, Off: s.keyBusy})
					}),
				)
			})
			c.Add(gtx.Ops)
			return d
		}),
		sec(func(gtx C) D {
			return Group(gtx, layout.Rigid(func(gtx C) D {
				return Row(gtx, &s.server, true, func(gtx C) D {
					return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
						layout.Rigid(func(gtx C) D { return txt(15, font.Normal, cInk).Layout(gtx, "Server") }),
						layout.Rigid(layout.Spacer{Width: 16}.Layout),
						layout.Flexed(1, func(gtx C) D {
							return layout.Flex{Spacing: layout.SpaceStart}.Layout(gtx, layout.Rigid(func(gtx C) D {
								return txt(15, font.Medium, cInk).Layout(gtx, s.u.A.Server())
							}))
						}),
						layout.Rigid(layout.Spacer{Width: 16}.Layout),
						layout.Rigid(chevron),
					)
				})
			}))
		}),
		sec(func(gtx C) D {
			return Group(gtx, layout.Rigid(func(gtx C) D {
				return Row(gtx, &s.signOut, true, func(gtx C) D {
					return txt(15, font.Medium, cDanger).Layout(gtx, "Sign out")
				})
			}))
		}),
	)
	// The banner's "Get a new one" lands on the recovery key section.
	if s.revealKey {
		s.revealKey = false
		s.keyPass.Focus(gtx)
	}
	return layout.Flex{Axis: layout.Vertical}.Layout(gtx, kids...)
}

func chevron(gtx C) D { return icChevron.Layout(gtx, 20, cMuted) }

func rowContent(gtx C, ic *Icon, label string, trailing layout.Widget) D {
	return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
		layout.Rigid(func(gtx C) D {
			s := gtx.Dp(20)
			if ic != nil {
				ic.Layout(gtx, 20, cMuted)
			}
			return D{Size: image.Pt(s, s)}
		}),
		layout.Rigid(layout.Spacer{Width: 16}.Layout),
		layout.Flexed(1, func(gtx C) D { return txt(15, font.Normal, cInk).Layout(gtx, label) }),
		layout.Rigid(trailing),
	)
}

func (s *settingsScreen) labelRow(gtx C, label, value string) D {
	c, d := rec(gtx, func(gtx C) D {
		gtx.Constraints.Min.X = gtx.Constraints.Max.X
		return layout.Inset{Bottom: 10}.Layout(gtx, func(gtx C) D {
			return layout.Flex{Alignment: layout.Middle, Spacing: layout.SpaceBetween}.Layout(gtx,
				layout.Rigid(func(gtx C) D { return txt(15, font.Normal, cMuted).Layout(gtx, label) }),
				layout.Rigid(func(gtx C) D { return txt(15, font.Medium, cInk).Layout(gtx, value) }),
			)
		})
	})
	c.Add(gtx.Ops)
	fill(gtx, image.Rect(0, d.Size.Y-max(1, gtx.Dp(1)), d.Size.X, d.Size.Y), cLine)
	return d
}

func (s *settingsScreen) selectBox(gtx C, btn *Btn, label string) D {
	return btn.layout(gtx, 0, func(gtx C, hover, press float32) D {
		c, d := rec(gtx, func(gtx C) D {
			gtx.Constraints.Min.X = gtx.Constraints.Max.X
			return layout.Inset{Left: 12, Right: 10, Top: 10, Bottom: 10}.Layout(gtx, func(gtx C) D {
				return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
					layout.Flexed(1, func(gtx C) D { return txt(15, font.Normal, cInk).Layout(gtx, label) }),
					layout.Rigid(func(gtx C) D { return icChevDown.Layout(gtx, 18, cMuted) }),
				)
			})
		})
		r := image.Rectangle{Max: d.Size}
		rrect(gtx, r, gtx.Dp(8), mix(cBg, cHover, hover*.6))
		border(gtx, r, gtx.Dp(8), gtx.Dp(1), cLine)
		c.Add(gtx.Ops)
		return d
	})
}

func (s *settingsScreen) tzSelect(gtx C) D        { return s.selectBox(gtx, &s.tzBtn, s.tz) }
func (s *settingsScreen) onceClearSelect(gtx C) D { return s.selectBox(gtx, &s.ocBtn, api.OnceClearLabel(s.onceClear)) }

func (s *settingsScreen) openOnceClearMenu(gtx C) {
	var items []MenuItem
	for _, opt := range api.OnceClearOptions {
		opt := opt
		items = append(items, MenuItem{Label: opt.Label, Checked: opt.Value == s.onceClear, Act: func() { s.onceClear = opt.Value }})
	}
	w := gtx.Constraints.Max.X
	anchor := s.u.anchorOf(&s.ocBtn, image.Pt(min(w, gtx.Dp(528)), gtx.Dp(44)))
	s.u.OpenMenu(&Menu{Items: items, Anchor: anchor, MinW: 220})
}

func (s *settingsScreen) openTzMenu(gtx C) {
	opts := []string{}
	add := func(tz string) {
		if tz != "" && !slices.Contains(opts, tz) {
			opts = append(opts, tz)
		}
	}
	add(s.tz)
	add(localTimezone())
	for _, tz := range commonTimezones {
		add(tz)
	}
	var items []MenuItem
	for _, tz := range opts {
		tz := tz
		items = append(items, MenuItem{Label: tz, Checked: tz == s.tz, Act: func() { s.tz = tz }})
	}
	w := gtx.Constraints.Max.X
	anchor := s.u.anchorOf(&s.tzBtn, image.Pt(min(w, gtx.Dp(528)), gtx.Dp(44)))
	s.u.OpenMenu(&Menu{Items: items, Anchor: anchor, MinW: 260})
}

func (s *settingsScreen) saveProfile() {
	if s.profBusy {
		return
	}
	a := s.u.A
	email, tz, oc := strings.TrimSpace(s.email.Text()), s.tz, s.onceClear
	s.profBusy = true
	state.Async(a, func() (api.User, error) { return a.API.UpdateMe(email, tz, oc) }, func(usr api.User, err error) {
		s.profBusy = false
		if err != nil {
			s.fail(err)
			return
		}
		a.SetUser(usr)
		a.RefreshToday(true) // a new zone or clear window changes today's list
		s.say(true, "Saved")
	})
}

func (s *settingsScreen) changePassword() {
	if s.passBusy {
		return
	}
	cur, np, cf := s.curPass.Text(), s.newPass.Text(), s.confirm.Text()
	switch {
	case cur == "":
		s.say(false, "Enter your current password.")
		return
	case len(np) < 8 || len(np) > 72:
		s.say(false, "Passwords are 8 to 72 characters.")
		return
	case np != cf:
		s.say(false, "The new passwords don't match.")
		return
	}
	a := s.u.A
	s.passBusy = true
	state.Async(a, func() (api.Session, error) { return a.API.ChangePassword(cur, np) }, func(sess api.Session, err error) {
		s.passBusy = false
		if err != nil {
			s.fail(err)
			return
		}
		a.ReplaceSession(sess)
		s.u.token = a.Token() // same account: keep the screens
		s.curPass.SetText("")
		s.newPass.SetText("")
		s.confirm.SetText("")
		s.say(true, "Password updated")
	})
}

func (s *settingsScreen) regenerateKey() {
	if s.keyBusy {
		return
	}
	pass := s.keyPass.Text()
	if pass == "" {
		s.say(false, "Enter your current password.")
		return
	}
	a := s.u.A
	s.keyBusy = true
	type issued struct{ key, id string }
	state.Async(a, func() (issued, error) {
		k, id, err := a.API.RegenerateRecoveryKey(pass)
		return issued{k, id}, err
	}, func(r issued, err error) {
		s.keyBusy = false
		if err != nil {
			s.fail(err)
			return
		}
		s.keyPass.SetText("")
		s.u.keyReason = "rotated"
		a.RecoveryKey = &state.IssuedKey{Key: r.key, ID: r.id}
	})
}

// ---- recovery key ----

type recoveryKeyDialog struct {
	u      *UI
	dlg    *Dialog
	copy   Btn
	check  Btn
	saved  bool
	cont   Btn
	busy   bool
	err    string
	copied time.Time
}

func newRecoveryKeyDialog(u *UI) *recoveryKeyDialog {
	d := &recoveryKeyDialog{u: u}
	d.dlg = u.OpenDialog(&Dialog{Content: d.layout, Width: 440})
	return d
}

func (d *recoveryKeyDialog) layout(gtx C) D {
	a := d.u.A
	k := a.RecoveryKey
	if k == nil {
		d.u.CloseDialog(d.dlg)
		return D{}
	}
	if d.copy.Clicked(gtx) {
		gtx.Execute(clipboard.WriteCmd{Type: "application/text", Data: io.NopCloser(strings.NewReader(k.Key))})
		d.copied = gtx.Now
	}
	if d.check.Clicked(gtx) {
		d.saved = !d.saved
	}
	if d.cont.Clicked(gtx) && d.saved && !d.busy {
		d.busy = true
		a.AcknowledgeRecoveryKey(func(err error) {
			d.busy = false
			if err != nil {
				if a.SessionRejected(err) {
					return
				}
				d.err = api.Message(err)
				return
			}
			d.u.CloseDialog(d.dlg)
			d.u.keyDlg = nil
			d.u.keyReason = ""
		})
	}
	title, msg := "Save your recovery key", "If you forget your password, this key is the only way back into your notes."
	switch d.u.keyReason {
	case "upgrade":
		msg = "Your notes are now encrypted. If you forget your password, this key is the only way back in."
	case "rotated":
		title = "Your new recovery key"
		msg = "Your previous recovery key no longer works. If you forget your password, this key is the only way back in."
	}
	copyLabel := "Copy"
	if gtx.Now.Sub(d.copied) < 2*time.Second {
		copyLabel = "Copied"
		gtx.Execute(opInvalidateAt(d.copied.Add(2 * time.Second)))
	}
	c, dims := rec(gtx, func(gtx C) D {
		gtx.Constraints.Min.X = gtx.Constraints.Max.X
		return layout.Inset{Top: 28, Bottom: 24, Left: 26, Right: 26}.Layout(gtx, func(gtx C) D {
			return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
				layout.Rigid(func(gtx C) D { return txt(22, font.SemiBold, cInk).Layout(gtx, title) }),
				layout.Rigid(vgap(18)),
				layout.Rigid(func(gtx C) D {
					return Text{Size: 15, Color: cMuted, LineHeight: 1.5}.Layout(gtx, msg+" It won't be shown again.")
				}),
				layout.Rigid(vgap(14)),
				layout.Rigid(func(gtx C) D {
					c, dd := rec(gtx, func(gtx C) D {
						gtx.Constraints.Min.X = gtx.Constraints.Max.X
						return layout.Inset{Top: 14, Bottom: 14, Left: 16, Right: 16}.Layout(gtx, func(gtx C) D {
							return Text{Size: 15, Mono: true, Color: cInk, LineHeight: 1.7}.Layout(gtx, spacedKey(k.Key))
						})
					})
					r := image.Rectangle{Max: dd.Size}
					rrect(gtx, r, gtx.Dp(8), cPage)
					border(gtx, r, gtx.Dp(8), gtx.Dp(1), cFaint)
					c.Add(gtx.Ops)
					return dd
				}),
				layout.Rigid(func(gtx C) D {
					return layout.Inset{Top: 10, Bottom: 18}.Layout(gtx, func(gtx C) D {
						return layout.Flex{Spacing: layout.SpaceStart}.Layout(gtx, layout.Rigid(func(gtx C) D {
							return Button(gtx, &d.copy, copyLabel, ButtonStyle{Kind: btnSecondary, Small: true})
						}))
					})
				}),
				layout.Rigid(func(gtx C) D {
					if d.err == "" {
						return D{}
					}
					return layout.Inset{Bottom: 14}.Layout(gtx, func(gtx C) D { return Message(gtx, d.err, false) })
				}),
				layout.Rigid(func(gtx C) D {
					return d.check.layout(gtx, 0, func(gtx C, hover, press float32) D {
						return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
							layout.Rigid(func(gtx C) D { return Checkbox(gtx, d.saved, hover) }),
							layout.Rigid(layout.Spacer{Width: 10}.Layout),
							layout.Rigid(func(gtx C) D { return txt(14, font.Normal, cInk).Layout(gtx, "I saved my recovery key") }),
						)
					})
				}),
				layout.Rigid(vgap(18)),
				layout.Rigid(func(gtx C) D {
					return Button(gtx, &d.cont, "Continue", ButtonStyle{Full: true, Off: !d.saved || d.busy})
				}),
			)
		})
	})
	rrect(gtx, image.Rectangle{Max: dims.Size}, gtx.Dp(8), cBg)
	c.Add(gtx.Ops)
	return dims
}

// spacedKey lets a long key wrap at its dashes.
func spacedKey(k string) string { return strings.ReplaceAll(k, "-", "-​") }

// ---- server ----

type serverDialog struct {
	u      *UI
	dlg    *Dialog
	in     *Input
	ok     Btn
	cancel Btn
	focus  bool
}

func (u *UI) openServerDialog() {
	d := &serverDialog{u: u, in: NewInput(local.DefaultServer, true), focus: true}
	d.in.SetText(u.A.Server())
	d.in.SetCaret(d.in.Len(), d.in.Len())
	d.dlg = u.OpenDialog(&Dialog{Content: d.layout, Width: 440, Dismiss: func() { u.CloseDialog(d.dlg) }})
}

func (d *serverDialog) layout(gtx C) D {
	if d.cancel.Clicked(gtx) {
		d.u.CloseDialog(d.dlg)
	}
	if d.ok.Clicked(gtx) || d.in.Submitted(gtx) {
		v := strings.TrimSpace(d.in.Text())
		if v != "" && strings.TrimRight(v, "/") != d.u.A.Server() {
			d.u.CloseDialog(d.dlg)
			d.u.A.SignOut()
			d.u.reset()
			d.u.auth.server.SetText(v)
			d.u.auth.mode = modeServer
			d.u.auth.send()
		} else {
			d.u.CloseDialog(d.dlg)
		}
	}
	if d.focus {
		d.focus = false
		d.in.Focus(gtx)
	}
	c, dims := rec(gtx, func(gtx C) D {
		gtx.Constraints.Min.X = gtx.Constraints.Max.X
		return layout.UniformInset(24).Layout(gtx, func(gtx C) D {
			return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
				layout.Rigid(func(gtx C) D { return txt(20, font.Medium, cInk).Layout(gtx, "Server") }),
				layout.Rigid(vgap(8)),
				layout.Rigid(func(gtx C) D {
					return Text{Size: 14, Color: cMuted, LineHeight: 1.5}.Layout(gtx, "Switching servers signs you out. Unsent note edits stay on this computer.")
				}),
				layout.Rigid(vgap(16)),
				layout.Rigid(func(gtx C) D { return d.in.Layout(gtx, InputStyle{Mono: true}) }),
				layout.Rigid(vgap(16)),
				layout.Rigid(func(gtx C) D {
					return layout.Flex{Spacing: layout.SpaceStart}.Layout(gtx,
						layout.Rigid(func(gtx C) D { return Button(gtx, &d.cancel, "Cancel", ButtonStyle{Kind: btnText}) }),
						layout.Rigid(layout.Spacer{Width: 8}.Layout),
						layout.Rigid(func(gtx C) D { return Button(gtx, &d.ok, "Switch", ButtonStyle{Small: true}) }),
					)
				}),
			)
		})
	})
	rrect(gtx, image.Rectangle{Max: dims.Size}, gtx.Dp(8), cBg)
	c.Add(gtx.Ops)
	return dims
}

var _ = unit.Dp(0)
