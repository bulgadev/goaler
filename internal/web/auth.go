package web

import (
	"errors"
	"fmt"
	"log"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/a-h/templ"

	"goaler/internal/auth"
	"goaler/internal/store"
	"goaler/internal/vault"
	"goaler/internal/web/views"
)

func (h *handler) routesAuth(mux *http.ServeMux) {
	mux.HandleFunc("GET /login", h.loginPage)
	mux.HandleFunc("POST /login", h.loginSubmit)
	mux.HandleFunc("GET /signup", h.signupPage)
	mux.HandleFunc("POST /signup", h.signupSubmit)
	mux.HandleFunc("GET /recover", h.recoverPage)
	mux.HandleFunc("POST /recover", h.recoverSubmit)
	mux.HandleFunc("POST /logout", h.logout)
	mux.HandleFunc("POST /recovery-key/ack", h.ackRecoveryKey)
}

func isPublicPath(p string) bool {
	if strings.HasPrefix(p, "/static/") {
		return true
	}
	switch p {
	case "/home", "/login", "/signup", "/recover", "/logout", "/robots.txt", "/sitemap.xml", "/healthz":
		return true
	}
	return false
}

// gate resolves the persistent login session and enforces authentication plus
// the optional per-user non-persistent 4-digit passcode lock. The session
// cookie unwraps the user's DEK for this request only; it is zeroed when the
// request ends.
func (h *handler) gate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if c, err := r.Cookie(sessionCookie); err == nil && c.Value != "" {
			u, dek, err := h.auth.SessionUser(c.Value)
			switch {
			case err == nil:
				defer vault.Zero(dek)
				r = withUser(r, u, dek)
				if strings.HasPrefix(r.URL.Path, "/static/") {
					break
				}
				if pending, err := h.s.RecoveryKeyPending(u.ID); err != nil {
					log.Printf("recovery key pending: %v", err)
				} else if pending != "" {
					r = r.WithContext(views.WithRecoveryPending(r.Context(), true))
				}
				if on, err := h.s.CalendarEnabled(u.ID); err != nil {
					log.Printf("calendar setting: %v", err)
				} else if on {
					r = r.WithContext(views.WithCalendar(r.Context(), true))
				}
			case !errors.Is(err, store.ErrNotFound):
				log.Printf("session lookup: %v", err)
			}
		}

		p := r.URL.Path
		// Private pages must never be stored by the browser or intermediaries
		// (Back/Forward cache, shared proxies). Static assets stay cacheable.
		if !strings.HasPrefix(p, "/static/") && (currentUser(r) != nil || !isPublicPath(p)) {
			w.Header().Set("Cache-Control", "no-store")
		}
		if isPublicPath(p) {
			next.ServeHTTP(w, r)
			return
		}

		u := currentUser(r)
		if u == nil {
			// Anonymous visitors on "/" see the public homepage (or /login on desktop).
			if p == "/" && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
				next.ServeHTTP(w, r)
				return
			}
			if r.Header.Get("HX-Request") != "" {
				w.Header().Set("HX-Redirect", "/login")
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			target := "/login"
			if p == "/oauth/authorize" && r.Method == http.MethodGet {
				target = "/login?next=" + url.QueryEscape(r.URL.RequestURI())
			}
			http.Redirect(w, r, target, http.StatusSeeOther)
			return
		}

		// Signed in: enforce the non-persistent 4-digit passcode if enabled.
		if p == "/lock" || !h.auth.PINEnabled(u.ID) || h.isPINUnlocked(r, u.ID) {
			next.ServeHTTP(w, r)
			return
		}
		if r.Header.Get("HX-Request") != "" {
			w.Header().Set("HX-Redirect", "/lock")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		render(w, r, views.PinPage("unlock"))
	})
}

func (h *handler) isPINUnlocked(r *http.Request, userID int64) bool {
	c, err := r.Cookie(pinCookie)
	return err == nil && h.auth.ValidPINSession(userID, c.Value)
}

func (h *handler) setLoginCookie(w http.ResponseWriter, r *http.Request, token string) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookie,
		Value:    token,
		Path:     "/",
		MaxAge:   int(auth.SessionLifetime.Seconds()),
		HttpOnly: true,
		Secure:   h.isHTTPS(r),
		SameSite: http.SameSiteLaxMode,
	})
}

func (h *handler) clearLoginCookie(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookie,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   h.isHTTPS(r),
		SameSite: http.SameSiteLaxMode,
	})
}

func (h *handler) setPINCookie(w http.ResponseWriter, r *http.Request, userID int64) {
	// No MaxAge / Expires: browser session cookie only, backed by in-memory map.
	http.SetCookie(w, &http.Cookie{
		Name:     pinCookie,
		Value:    h.auth.NewPINSession(userID),
		Path:     "/",
		HttpOnly: true,
		Secure:   h.isHTTPS(r),
		SameSite: http.SameSiteLaxMode,
	})
}

func (h *handler) clearPINCookie(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(pinCookie); err == nil && c.Value != "" {
		h.auth.RevokePINToken(c.Value)
	}
	http.SetCookie(w, &http.Cookie{
		Name:     pinCookie,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   h.isHTTPS(r),
		SameSite: http.SameSiteLaxMode,
	})
}

func (h *handler) loginPage(w http.ResponseWriter, r *http.Request) {
	next := localRedirect(r.URL.Query().Get("next"))
	if currentUser(r) != nil {
		http.Redirect(w, r, next, http.StatusSeeOther)
		return
	}
	render(w, r, views.AuthPage(views.AuthPageData{
		Mode:        "login",
		AllowSignup: h.allowSignup,
		Next:        next,
		Desktop:     isDesktopRequest(r),
		ServerURL:   desktopServerURL(r),
	}))
}

func (h *handler) loginSubmit(w http.ResponseWriter, r *http.Request) {
	username := strings.TrimSpace(r.FormValue("username"))
	password := r.FormValue("password")
	tz := strings.TrimSpace(r.FormValue("timezone"))
	next := localRedirect(r.FormValue("next"))
	page := func(msg string) templ.Component {
		return views.AuthPage(views.AuthPageData{
			Mode:        "login",
			AllowSignup: h.allowSignup,
			Username:    username,
			Next:        next,
			Error:       msg,
			Desktop:     isDesktopRequest(r),
			ServerURL:   desktopServerURL(r),
		})
	}

	un, wait, err := h.auth.Login(username, password, h.clientIP(r))
	if wait > 0 {
		retryAfter(w, wait)
		w.WriteHeader(http.StatusTooManyRequests)
		render(w, r, page(fmt.Sprintf("Too many failed attempts. Try again in %d minute(s).", minutes(wait))))
		return
	}
	if errors.Is(err, auth.ErrInvalidCredentials) {
		w.WriteHeader(http.StatusUnauthorized)
		render(w, r, page("Invalid username or password."))
		return
	}
	if err != nil {
		fail(w, r, err)
		return
	}
	defer un.Close()
	u := un.User

	// If the account still has default UTC and browser sent a valid timezone, set it once.
	if u.Timezone == "UTC" && store.ValidTimezone(tz) && tz != "UTC" {
		_ = h.s.SetUserTimezone(u.ID, tz)
	}

	if !h.startLoginSession(w, r, u.ID, un.DEK) {
		return
	}
	if un.RecoveryKey != "" {
		// A legacy account was just encrypted: this is the only time its
		// recovery key exists in readable form.
		h.renderRecoveryKey(w, r, views.RecoveryKeyData{Key: un.RecoveryKey, KeyID: un.RecoveryKeyID, Reason: "upgrade", Next: next})
		return
	}
	http.Redirect(w, r, next, http.StatusSeeOther)
}

// startLoginSession replaces any session the request came with by a fresh
// one holding dek (no session fixation) and, since a full credential was
// just presented, also unlocks the passcode for this browser session.
func (h *handler) startLoginSession(w http.ResponseWriter, r *http.Request, userID int64, dek []byte) bool {
	h.revokeRequestSession(r)
	tok, err := h.auth.NewLoginSession(userID, dek)
	if err != nil {
		fail(w, r, err)
		return false
	}
	h.setLoginCookie(w, r, tok)
	if h.auth.PINEnabled(userID) {
		h.setPINCookie(w, r, userID)
	}
	return true
}

// renderRecoveryKey shows a just-generated recovery key once. The response
// must never be cached: it is the only copy of the key outside the user's
// head. The account stays flagged (store.RecoveryKeyPending) until the page's
// form is submitted to ackRecoveryKey.
func (h *handler) renderRecoveryKey(w http.ResponseWriter, r *http.Request, d views.RecoveryKeyData) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	render(w, r, views.RecoveryKeyPage(d))
}

// ackRecoveryKey records that the user saved the recovery key shown on the
// one-time page (the "I saved my recovery key" box must be ticked) and moves
// on to next. Cross-site posts are refused by the CrossOriginProtection in
// front of every cookie-authenticated route.
func (h *handler) ackRecoveryKey(w http.ResponseWriter, r *http.Request) {
	next := localRedirect(r.FormValue("next"))
	if r.FormValue("saved") == "1" {
		if err := h.s.AckRecoveryKey(currentUser(r).ID, strings.TrimSpace(r.FormValue("key_id"))); err != nil {
			fail(w, r, err)
			return
		}
	}
	http.Redirect(w, r, next, http.StatusSeeOther)
}

// localRedirect returns target if it is a path on this site ("/settings"),
// and "/" for anything that could leave it (absolute or scheme-relative
// URLs, backslash tricks, control characters).
func localRedirect(target string) string {
	if target == "" || target[0] != '/' || len(target) > 1 && (target[1] == '/' || target[1] == '\\') {
		return "/"
	}
	for _, c := range target {
		if c < 0x20 || c == 0x7f || c == '\\' {
			return "/"
		}
	}
	u, err := url.Parse(target)
	if err != nil || u.Scheme != "" || u.Host != "" || u.User != nil {
		return "/"
	}
	return target
}

func retryAfter(w http.ResponseWriter, wait time.Duration) {
	w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(wait.Seconds()))))
}

func minutes(wait time.Duration) int { return max(int(math.Ceil(wait.Minutes())), 1) }

func (h *handler) signupPage(w http.ResponseWriter, r *http.Request) {
	if currentUser(r) != nil {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	render(w, r, views.AuthPage(views.AuthPageData{
		Mode:        "signup",
		AllowSignup: h.allowSignup,
		Desktop:     isDesktopRequest(r),
		ServerURL:   desktopServerURL(r),
	}))
}

func (h *handler) signupSubmit(w http.ResponseWriter, r *http.Request) {
	if !h.allowSignup {
		w.WriteHeader(http.StatusForbidden)
		render(w, r, views.AuthPage(views.AuthPageData{
			Mode:        "signup",
			AllowSignup: false,
			Desktop:     isDesktopRequest(r),
			ServerURL:   desktopServerURL(r),
		}))
		return
	}

	username := strings.TrimSpace(r.FormValue("username"))
	password := r.FormValue("password")
	email := strings.TrimSpace(r.FormValue("email"))
	tz := strings.TrimSpace(r.FormValue("timezone"))

	release, wait := h.auth.ReserveSignup(h.clientIP(r))
	if wait > 0 {
		mins := minutes(wait)
		retryAfter(w, wait)
		w.WriteHeader(http.StatusTooManyRequests)
		render(w, r, views.AuthPage(views.AuthPageData{
			Mode:        "signup",
			AllowSignup: h.allowSignup,
			Username:    username,
			Email:       email,
			Error:       fmt.Sprintf("Too many accounts created from this network. Try again in %d minute(s).", mins),
			Desktop:     isDesktopRequest(r),
			ServerURL:   desktopServerURL(r),
		}))
		return
	}

	un, err := h.auth.Register(username, password, email, tz)
	if err != nil {
		msg := "Could not create account."
		status := http.StatusBadRequest
		if !errors.Is(err, store.ErrUsernameTaken) {
			release() // rejected before creating anything; only real sign-ups and name probes count
		}
		switch {
		case errors.Is(err, store.ErrUsernameTaken):
			msg = "That username is already taken."
			status = http.StatusConflict
		case errors.Is(err, auth.ErrInvalidUsername):
			msg = "Username must be 3 to 32 characters (letters, numbers, _ or -)."
		case errors.Is(err, auth.ErrInvalidPassword):
			msg = "Password must be 8 to 72 characters."
		case errors.Is(err, auth.ErrInvalidEmail):
			msg = "Enter a valid email address, or leave it blank."
		default:
			fail(w, r, err)
			return
		}
		w.WriteHeader(status)
		render(w, r, views.AuthPage(views.AuthPageData{
			Mode:        "signup",
			AllowSignup: h.allowSignup,
			Username:    username,
			Email:       email,
			Error:       msg,
			Desktop:     isDesktopRequest(r),
			ServerURL:   desktopServerURL(r),
		}))
		return
	}

	defer un.Close()
	if !h.startLoginSession(w, r, un.User.ID, un.DEK) {
		return
	}
	h.renderRecoveryKey(w, r, views.RecoveryKeyData{Key: un.RecoveryKey, KeyID: un.RecoveryKeyID, Reason: "signup", Next: "/"})
}

// ---- password recovery with the recovery key ----

func (h *handler) recoverPage(w http.ResponseWriter, r *http.Request) {
	if currentUser(r) != nil {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	render(w, r, views.AuthPage(views.AuthPageData{
		Mode:      "recover",
		Desktop:   isDesktopRequest(r),
		ServerURL: desktopServerURL(r),
	}))
}

func (h *handler) recoverSubmit(w http.ResponseWriter, r *http.Request) {
	username := strings.TrimSpace(r.FormValue("username"))
	key := r.FormValue("recovery_key")
	next := r.FormValue("new_password")
	confirm := r.FormValue("confirm_password")
	// The recovery key is never echoed back into the form.
	page := func(status int, msg string) {
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(status)
		render(w, r, views.AuthPage(views.AuthPageData{
			Mode:      "recover",
			Username:  username,
			Error:     msg,
			Desktop:   isDesktopRequest(r),
			ServerURL: desktopServerURL(r),
		}))
	}
	if next != confirm {
		page(http.StatusBadRequest, "New passwords did not match.")
		return
	}
	rec, wait, err := h.auth.RecoverAccount(username, key, next, h.clientIP(r))
	switch {
	case wait > 0:
		retryAfter(w, wait)
		page(http.StatusTooManyRequests, fmt.Sprintf("Too many failed attempts. Try again in %d minute(s).", minutes(wait)))
		return
	case errors.Is(err, auth.ErrInvalidPassword):
		page(http.StatusBadRequest, "Password must be 8 to 72 characters.")
		return
	case errors.Is(err, auth.ErrRecoveryKeyTypo):
		page(http.StatusBadRequest, "That recovery key looks mistyped. Check it and try again.")
		return
	case errors.Is(err, auth.ErrInvalidRecovery):
		page(http.StatusUnauthorized, "Invalid username or recovery key.")
		return
	case err != nil:
		fail(w, r, err)
		return
	}
	// Every session was revoked and this one created in the same transaction.
	h.setLoginCookie(w, r, rec.Token)
	if h.auth.PINEnabled(rec.User.ID) {
		h.setPINCookie(w, r, rec.User.ID)
	}
	h.renderRecoveryKey(w, r, views.RecoveryKeyData{Key: rec.RecoveryKey, KeyID: rec.RecoveryKeyID, Reason: "rotated", Next: "/"})
}

// revokeRequestSession deletes the login session named by the request cookie, if any.
func (h *handler) revokeRequestSession(r *http.Request) {
	if c, err := r.Cookie(sessionCookie); err == nil && c.Value != "" {
		_ = h.auth.DeleteLoginSession(c.Value)
	}
}

func (h *handler) logout(w http.ResponseWriter, r *http.Request) {
	h.revokeRequestSession(r)
	h.clearPINCookie(w, r)
	h.clearLoginCookie(w, r)
	if isDesktopRequest(r) {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
}
