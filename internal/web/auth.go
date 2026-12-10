package web

import (
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"

	"goaler/internal/auth"
	"goaler/internal/store"
	"goaler/internal/web/views"
)

func (h *handler) routesAuth(mux *http.ServeMux) {
	mux.HandleFunc("GET /login", h.loginPage)
	mux.HandleFunc("POST /login", h.loginSubmit)
	mux.HandleFunc("GET /signup", h.signupPage)
	mux.HandleFunc("POST /signup", h.signupSubmit)
	mux.HandleFunc("POST /logout", h.logout)
}

func isPublicPath(p string) bool {
	if strings.HasPrefix(p, "/static/") {
		return true
	}
	switch p {
	case "/home", "/login", "/signup", "/logout", "/robots.txt", "/sitemap.xml", "/healthz":
		return true
	}
	return false
}

// gate resolves the persistent login session and enforces authentication plus
// the optional per-user non-persistent 4-digit passcode lock.
func (h *handler) gate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if c, err := r.Cookie(sessionCookie); err == nil && c.Value != "" {
			if u, err := h.auth.SessionUser(c.Value); err == nil {
				r = withUser(r, u)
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
			http.Redirect(w, r, "/login", http.StatusSeeOther)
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
	if currentUser(r) != nil {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	render(w, r, views.AuthPage(views.AuthPageData{
		Mode:        "login",
		AllowSignup: h.allowSignup,
		Desktop:     isDesktopRequest(r),
		ServerURL:   desktopServerURL(r),
	}))
}

func (h *handler) loginSubmit(w http.ResponseWriter, r *http.Request) {
	username := strings.TrimSpace(r.FormValue("username"))
	password := r.FormValue("password")
	tz := strings.TrimSpace(r.FormValue("timezone"))

	u, wait, err := h.auth.Login(username, password, h.clientIP(r))
	if wait > 0 {
		mins := int(math.Ceil(wait.Minutes()))
		msg := fmt.Sprintf("Too many failed attempts. Try again in %d minute(s).", max(mins, 1))
		w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(wait.Seconds()))))
		w.WriteHeader(http.StatusTooManyRequests)
		render(w, r, views.AuthPage(views.AuthPageData{
			Mode:        "login",
			AllowSignup: h.allowSignup,
			Username:    username,
			Error:       msg,
			Desktop:     isDesktopRequest(r),
			ServerURL:   desktopServerURL(r),
		}))
		return
	}
	if errors.Is(err, auth.ErrInvalidCredentials) {
		w.WriteHeader(http.StatusUnauthorized)
		render(w, r, views.AuthPage(views.AuthPageData{
			Mode:        "login",
			AllowSignup: h.allowSignup,
			Username:    username,
			Error:       "Invalid username or password.",
			Desktop:     isDesktopRequest(r),
			ServerURL:   desktopServerURL(r),
		}))
		return
	}
	if err != nil {
		fail(w, r, err)
		return
	}

	// If the account still has default UTC and browser sent a valid timezone, set it once.
	if u.Timezone == "UTC" && store.ValidTimezone(tz) && tz != "UTC" {
		_, _ = h.s.UpdateUserProfile(u.ID, u.Email, tz)
	}

	// Never keep a pre-existing session alive next to the new one (session fixation).
	h.revokeRequestSession(r)
	tok, err := h.auth.NewLoginSession(u.ID)
	if err != nil {
		fail(w, r, err)
		return
	}
	h.setLoginCookie(w, r, tok)
	// Logging in with full password counts as unlocked for this browser/app session.
	if h.auth.PINEnabled(u.ID) {
		h.setPINCookie(w, r, u.ID)
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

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
		mins := max(int(math.Ceil(wait.Minutes())), 1)
		w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(wait.Seconds()))))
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

	u, err := h.auth.Register(username, password, email, tz)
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

	h.revokeRequestSession(r)
	tok, err := h.auth.NewLoginSession(u.ID)
	if err != nil {
		fail(w, r, err)
		return
	}
	h.setLoginCookie(w, r, tok)
	http.Redirect(w, r, "/", http.StatusSeeOther)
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
