package web

import (
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"goaler/internal/auth"
	"goaler/internal/store"
	"goaler/internal/web/views"
)

func (h *handler) routesSettings(mux *http.ServeMux) {
	mux.HandleFunc("GET /lock", h.lockPage)
	mux.HandleFunc("POST /lock", h.unlock)
	mux.HandleFunc("POST /lock/now", h.lockNow)

	mux.HandleFunc("GET /settings", h.settings)
	mux.HandleFunc("POST /settings/profile", h.updateProfile)
	mux.HandleFunc("POST /settings/password", h.updatePassword)
	mux.HandleFunc("POST /settings/recovery-key", h.regenerateRecoveryKey)
	mux.HandleFunc("GET /settings/passcode", h.passcodePage) // set or change
	mux.HandleFunc("GET /settings/passcode/off", h.passcodeOffPage)
	mux.HandleFunc("POST /settings/passcode", h.setPasscode)
	mux.HandleFunc("POST /settings/passcode/check", h.checkPasscode)
	mux.HandleFunc("POST /settings/passcode/off", h.disablePasscode)
}

// verifyPIN checks the pin form value for the current user and writes the failure response if wrong.
func (h *handler) verifyPIN(w http.ResponseWriter, r *http.Request, field string) bool {
	u := currentUser(r)
	ok, wait, err := h.auth.CheckPIN(u.ID, r.FormValue(field))
	switch {
	case errors.Is(err, auth.ErrPINSignedOut):
		h.clearLoginCookie(w, r)
		h.clearPINCookie(w, r)
		w.Header().Set("HX-Redirect", "/login")
		w.WriteHeader(http.StatusUnauthorized)
	case err != nil:
		fail(w, r, err)
	case ok:
		return true
	case wait > 0:
		w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(wait.Seconds()))))
		w.WriteHeader(http.StatusTooManyRequests)
	default:
		w.WriteHeader(http.StatusUnauthorized)
	}
	return false
}

// ---- lock screen ----

func (h *handler) lockPage(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	if !h.auth.PINEnabled(u.ID) || h.isPINUnlocked(r, u.ID) {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	render(w, r, views.PinPage("unlock"))
}

func (h *handler) unlock(w http.ResponseWriter, r *http.Request) {
	if !h.verifyPIN(w, r, "pin") {
		return
	}
	h.setPINCookie(w, r, currentUser(r).ID)
	w.WriteHeader(http.StatusNoContent)
}

func (h *handler) lockNow(w http.ResponseWriter, r *http.Request) {
	h.clearPINCookie(w, r)
	http.Redirect(w, r, "/lock", http.StatusSeeOther)
}

// ---- settings ----

func (h *handler) renderSettings(w http.ResponseWriter, r *http.Request, u *store.User, notice, errMsg string) {
	onceClear, _ := h.s.OnceClear(u.ID)
	d := views.SettingsData{
		User:         u,
		Passcode:     h.auth.PINEnabled(u.ID),
		Notice:       notice,
		Error:        errMsg,
		Desktop:      isDesktopRequest(r),
		ServerURL:    desktopServerURL(r),
		MCPAvailable: h.enableMCP,
		Calendar:     views.CalendarOn(r.Context()),
		OnceClear:    onceClear,
	}
	if h.enableMCP {
		d.MCPURL = h.mcp.MCPURL(r)
		if enabled, err := h.s.MCPEnabled(u.ID); err == nil {
			d.MCPEnabled = enabled
		}
		if d.MCPEnabled {
			if grants, err := h.s.ListOAuthGrants(u.ID); err == nil {
				d.MCPGrants = grants
			}
			if pats, err := h.s.ListMCPPATS(u.ID); err == nil {
				d.MCPPATS = pats
			}
		}
	}
	render(w, r, views.SettingsPage(d))
}

func (h *handler) settings(w http.ResponseWriter, r *http.Request) {
	h.renderSettings(w, r, currentUser(r), "", "")
}

func (h *handler) updateProfile(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	email := strings.TrimSpace(r.FormValue("email"))
	tz := strings.TrimSpace(r.FormValue("timezone"))
	ocRaw := strings.TrimSpace(r.FormValue("once_clear"))

	if !auth.ValidEmail(email) {
		w.WriteHeader(http.StatusBadRequest)
		h.renderSettings(w, r, u, "", "Enter a valid email address, or leave it blank.")
		return
	}
	if !store.ValidTimezone(tz) {
		w.WriteHeader(http.StatusBadRequest)
		h.renderSettings(w, r, u, "", "Invalid timezone selected.")
		return
	}
	if ocRaw != "" && !store.OnceClear(ocRaw).Valid() {
		w.WriteHeader(http.StatusBadRequest)
		h.renderSettings(w, r, u, "", "Invalid setting for completed one-time goals.")
		return
	}
	us := h.userStore(r)
	updated, err := us.UpdateProfile(email, tz)
	if err != nil {
		fail(w, r, err)
		return
	}
	if ocRaw != "" {
		if err := us.SetOnceClear(store.OnceClear(ocRaw)); err != nil {
			fail(w, r, err)
			return
		}
	}
	h.renderSettings(w, r, updated, "Account settings saved.", "")
}

func (h *handler) updatePassword(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	cur := r.FormValue("current_password")
	next := r.FormValue("new_password")
	confirm := r.FormValue("confirm_password")

	if next != confirm {
		w.WriteHeader(http.StatusBadRequest)
		h.renderSettings(w, r, u, "", "New passwords did not match.")
		return
	}
	tok, wait, err := h.auth.ChangePassword(u.ID, cur, next)
	if h.passwordCheckFailed(w, r, u, wait, err) {
		return
	}
	switch {
	case errors.Is(err, auth.ErrInvalidPassword):
		w.WriteHeader(http.StatusBadRequest)
		h.renderSettings(w, r, u, "", "Password must be 8 to 72 characters.")
		return
	case err != nil:
		fail(w, r, err)
		return
	}
	// Every session (including this one) was revoked; rotate this browser onto the new one.
	h.setLoginCookie(w, r, tok)
	h.renderSettings(w, r, u, "Password updated. Other sessions have been signed out.", "")
}

// passwordCheckFailed renders Settings with the error for a failed
// current-password check (lockout, wrong password, concurrent change).
func (h *handler) passwordCheckFailed(w http.ResponseWriter, r *http.Request, u *store.User, wait time.Duration, err error) bool {
	switch {
	case wait > 0:
		retryAfter(w, wait)
		w.WriteHeader(http.StatusTooManyRequests)
		h.renderSettings(w, r, u, "", fmt.Sprintf("Too many incorrect passwords. Try again in %d minute(s).", minutes(wait)))
	case errors.Is(err, auth.ErrInvalidCredentials):
		w.WriteHeader(http.StatusUnauthorized)
		h.renderSettings(w, r, u, "", "Current password is incorrect.")
	case errors.Is(err, auth.ErrBusy):
		w.WriteHeader(http.StatusConflict)
		h.renderSettings(w, r, u, "", "Your account changed in another window. Try again.")
	default:
		return false
	}
	return true
}

// regenerateRecoveryKey replaces the recovery key after a password check and
// shows the new one once. The old key stops working immediately.
func (h *handler) regenerateRecoveryKey(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	key, wait, err := h.auth.RegenerateRecoveryKey(u.ID, r.FormValue("current_password"))
	if h.passwordCheckFailed(w, r, u, wait, err) {
		return
	}
	if err != nil {
		fail(w, r, err)
		return
	}
	h.renderRecoveryKey(w, r, views.RecoveryKeyData{Key: key.Key, KeyID: key.ID, Reason: "rotated", Next: "/settings"})
}

func (h *handler) passcodePage(w http.ResponseWriter, r *http.Request) {
	mode := "set"
	if h.auth.PINEnabled(currentUser(r).ID) {
		mode = "change"
	}
	render(w, r, views.PinPage(mode))
}

func (h *handler) passcodeOffPage(w http.ResponseWriter, r *http.Request) {
	if !h.auth.PINEnabled(currentUser(r).ID) {
		h.settings(w, r)
		return
	}
	render(w, r, views.PinPage("off"))
}

// setPasscode sets a new passcode. Changing an existing one needs "current".
func (h *handler) setPasscode(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	enabled := h.auth.PINEnabled(u.ID)
	if enabled && !h.verifyPIN(w, r, "current") {
		return
	}
	pin := r.FormValue("pin")
	if !auth.ValidPIN(pin) {
		http.Error(w, "passcode must be 4 digits", http.StatusBadRequest)
		return
	}
	if err := h.auth.SetPIN(u.ID, pin); err != nil {
		fail(w, r, err)
		return
	}
	if !enabled {
		h.setPINCookie(w, r, u.ID) // the user who just enabled it stays unlocked for this session
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *handler) checkPasscode(w http.ResponseWriter, r *http.Request) {
	if h.verifyPIN(w, r, "pin") {
		w.WriteHeader(http.StatusNoContent)
	}
}

func (h *handler) disablePasscode(w http.ResponseWriter, r *http.Request) {
	if !h.verifyPIN(w, r, "pin") {
		return
	}
	if err := h.auth.DisablePIN(currentUser(r).ID); err != nil {
		fail(w, r, err)
		return
	}
	h.clearPINCookie(w, r)
	w.WriteHeader(http.StatusNoContent)
}
