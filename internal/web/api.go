package web

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"

	"goaler/internal/auth"
	"goaler/internal/store"
	"goaler/internal/vault"
)

// JSON API for the native app, mounted at /api/v1/ outside the cookie gate.
//
// Auth is a Bearer token from POST /api/v1/login or /signup. Only app sessions
// are accepted here, and browser cookies never are, so the API has no CSRF
// surface and a stolen browser cookie can't be replayed to skip the web
// passcode lock. The app enforces the passcode itself (it works offline).
//
// Errors are {"error": "<code>", "message": "<text>"} with a matching status:
// 400 bad_request, 401 unauthorized / signed_out (sign in again),
// 403 signup_closed / invalid_passcode / invalid_credentials (wrong secret
// while signed in), 404 not_found, 409 conflict / username_taken / busy,
// 413 too_large, 415 unsupported_media_type, 422 client_outdated,
// 429 rate_limited (Retry-After), 507 storage_full.
//
// Writes with a body must be Content-Type: application/json, except image
// uploads (multipart/form-data). POST creates accept an Idempotency-Key header
// (see idem.go).
//
// Images: POST /images uploads one and returns its id. A sticky note lists
// its images' ids in "image_ids", a note has blocks of type "image". An image
// nothing uses is deleted after a day. Clients that show images say so with
// "X-Goaler-Features: images"; without it, saving over a note that has images
// is refused (422 client_outdated), since a client that doesn't know them
// would silently delete them.
//
// Encryption at rest is transparent to clients: the Bearer token both
// identifies the session and unwraps the user's data key on the server for
// the duration of each request. Sign-up (and the first login of an account
// created before encryption) returns a one-time "recovery_key", the only way
// to reset a forgotten password without losing data; clients should show it
// once and never store it, then confirm with POST /me/recovery-key/ack
// {"recovery_key_id": ...} once the user has saved it. Until then the user
// object reports "recovery_key_pending": true (and the web app shows a
// warning), which also catches clients that ignore recovery_key.

const apiPrefix = "/api/v1"

func (h *handler) api() http.Handler {
	mux := http.NewServeMux()
	pub := func(pattern string, f http.HandlerFunc) { mux.HandleFunc(pattern, f) }
	priv := func(pattern string, f http.HandlerFunc) { mux.Handle(pattern, h.apiAuth(f)) }
	p := func(method, path string) string { return method + " " + apiPrefix + path }

	pub(p("GET", "/server"), h.apiServer)
	pub(p("POST", "/login"), h.apiLogin)
	pub(p("POST", "/signup"), h.apiSignup)
	pub(p("POST", "/recover"), h.apiRecover)

	priv(p("POST", "/logout"), h.apiLogout)
	priv(p("GET", "/me"), h.apiMe)
	priv(p("PATCH", "/me"), h.apiUpdateMe)
	priv(p("POST", "/me/password"), h.apiChangePassword)
	priv(p("POST", "/me/recovery-key"), h.apiRegenerateRecoveryKey)
	priv(p("POST", "/me/recovery-key/ack"), h.apiAckRecoveryKey)
	priv(p("POST", "/passcode/check"), h.apiCheckPasscode)
	priv(p("PUT", "/passcode"), h.apiSetPasscode)
	priv(p("DELETE", "/passcode"), h.apiDisablePasscode)

	priv(p("GET", "/today"), h.apiToday)
	priv(p("POST", "/goals"), h.idempotent(h.apiCreateGoal))
	priv(p("PUT", "/goals/{id}"), h.apiUpdateGoal)
	priv(p("DELETE", "/goals/{id}"), h.apiDeleteGoal)
	priv(p("POST", "/goals/{id}/toggle"), h.apiGoalAction((*store.UserStore).Toggle))
	priv(p("POST", "/goals/{id}/complete"), h.apiGoalAction((*store.UserStore).Complete))
	priv(p("POST", "/goals/{id}/undo"), h.apiGoalAction((*store.UserStore).Undo))

	priv(p("POST", "/tags"), h.idempotent(h.apiCreateTag))
	priv(p("PATCH", "/tags/{id}"), h.apiUpdateTag)
	priv(p("DELETE", "/tags/{id}"), h.apiDeleteTag)

	priv(p("POST", "/notes"), h.idempotent(h.apiCreateNote))
	priv(p("PUT", "/notes/{id}"), h.apiUpdateNote)
	priv(p("DELETE", "/notes/{id}"), h.apiDeleteNote)

	priv(p("POST", "/images"), h.idempotent(h.apiUploadImage))
	priv(p("GET", "/images/{id}"), h.apiImage)

	priv(p("GET", "/docs"), h.apiDocs)
	priv(p("POST", "/docs"), h.idempotent(h.apiCreateDoc))
	priv(p("GET", "/docs/{id}"), h.apiDoc)
	priv(p("PUT", "/docs/{id}"), h.apiUpdateDoc)
	priv(p("PUT", "/docs/{id}/folder"), h.apiMoveDoc)
	priv(p("GET", "/docs/{id}/markdown"), h.apiDocMarkdown)
	priv(p("DELETE", "/docs/{id}"), h.apiDeleteDoc)

	priv(p("POST", "/folders"), h.idempotent(h.apiCreateFolder))
	priv(p("PATCH", "/folders/{id}"), h.apiRenameFolder)
	priv(p("PUT", "/folders/{id}/parent"), h.apiMoveFolder)
	priv(p("DELETE", "/folders/{id}"), h.apiDeleteFolder)

	mux.HandleFunc(apiPrefix+"/", func(w http.ResponseWriter, r *http.Request) {
		apiError(w, http.StatusNotFound, "not_found", "No such endpoint.")
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if hasBody(r) && !isJSON(r.Header.Get("Content-Type")) && !isImageUpload(r) {
			// Also keeps browsers from posting forms here cross-site.
			apiError(w, http.StatusUnsupportedMediaType, "unsupported_media_type", "Send JSON.")
			return
		}
		mux.ServeHTTP(w, r)
	})
}

func hasBody(r *http.Request) bool {
	return r.Method != http.MethodGet && r.Method != http.MethodHead && r.ContentLength != 0
}

func isJSON(ct string) bool {
	mt, _, err := mime.ParseMediaType(ct)
	return err == nil && mt == "application/json"
}

func (h *handler) apiAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || strings.TrimSpace(tok) == "" {
			apiError(w, http.StatusUnauthorized, "unauthorized", "Sign in required.")
			return
		}
		u, dek, err := h.auth.AppSessionUser(strings.TrimSpace(tok))
		if err != nil {
			if !errors.Is(err, store.ErrNotFound) {
				log.Printf("api session lookup: %v", err)
			}
			apiError(w, http.StatusUnauthorized, "unauthorized", "Sign in required.")
			return
		}
		defer vault.Zero(dek)
		next.ServeHTTP(w, withUser(r, u, dek))
	})
}

// ---- JSON helpers ----

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		log.Printf("api encode: %v", err)
	}
}

func apiError(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, map[string]string{"error": code, "message": msg})
}

func apiRetry(w http.ResponseWriter, wait time.Duration, msg string) {
	w.Header().Set("Retry-After", strconv.Itoa(max(int(math.Ceil(wait.Seconds())), 1)))
	apiError(w, http.StatusTooManyRequests, "rate_limited", msg)
}

// apiFail maps store errors to JSON responses.
func apiFail(w http.ResponseWriter, r *http.Request, err error) {
	var maxErr *http.MaxBytesError
	switch {
	case errors.Is(err, store.ErrNotFound):
		apiError(w, http.StatusNotFound, "not_found", "Not found.")
	case errors.Is(err, store.ErrInvalidParent):
		apiError(w, http.StatusBadRequest, "bad_request", "Invalid folder.")
	case errors.Is(err, auth.ErrBusy):
		apiError(w, http.StatusConflict, "busy", "Your account changed elsewhere. Try again.")
	case errors.Is(err, store.ErrUnknownImage):
		apiError(w, http.StatusBadRequest, "bad_request", "An image is no longer available. Add it again.")
	case errors.Is(err, store.ErrTooManyImages):
		apiError(w, http.StatusBadRequest, "bad_request", fmt.Sprintf("A note can hold up to %d images.", store.MaxNoteImages))
	case errors.Is(err, store.ErrDocTooLarge):
		apiError(w, http.StatusRequestEntityTooLarge, "too_large", "This note is too large.")
	case errors.As(err, &maxErr):
		apiError(w, http.StatusRequestEntityTooLarge, "too_large", "Too large.")
	default:
		log.Printf("api %s %s: %v", r.Method, r.URL.Path, err)
		apiError(w, http.StatusInternalServerError, "internal", "Something went wrong.")
	}
}

func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := json.NewDecoder(r.Body).Decode(v); err != nil && !errors.Is(err, io.EOF) {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			apiError(w, http.StatusRequestEntityTooLarge, "too_large", "Too large.")
		} else {
			apiError(w, http.StatusBadRequest, "bad_request", "Invalid JSON.")
		}
		return false
	}
	return true
}

func apiID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		apiError(w, http.StatusNotFound, "not_found", "Not found.")
		return 0, false
	}
	return id, true
}

// folderRef maps a JSON folder id that is null, absent or 0 to "root".
func folderRef(id *int64) *int64 {
	if id == nil || *id <= 0 {
		return nil
	}
	return id
}

// ---- wire types ----

type apiUser struct {
	Username string `json:"username"`
	Email    string `json:"email"`
	Timezone string `json:"timezone"`
	Passcode bool   `json:"passcode"`
	// RecoveryKeyPending: the current recovery key was never confirmed saved.
	RecoveryKeyPending bool   `json:"recovery_key_pending"`
	OnceClear          string `json:"once_clear"`
	HideDoneRecurring  bool   `json:"hide_done_recurring"`
}

type apiPoints struct {
	Total int `json:"total"`
	Today int `json:"today"`
}

type apiGoal struct {
	ID     int64      `json:"id"`
	Title  string     `json:"title"`
	Kind   store.Kind `json:"kind"`
	Points int        `json:"points"`
	Done   bool       `json:"done"`
	Count  int        `json:"count"`
	// Unix seconds when Done/Count reset (local midnight / Monday), 0 = never.
	// Lets a cached copy stop showing yesterday's state before it syncs.
	PeriodEnd int64 `json:"period_end"`
	// Unix seconds when a completed once goal drops off the list, 0 = never.
	ExpiresAt int64 `json:"expires_at,omitempty"`
	// Flag id (see tags in /today), null = no flag.
	TagID *int64 `json:"tag_id"`
}

// apiTag is a goal flag. Goals whose flag is hidden are left off the
// web Todo list; clients decide for themselves.
type apiTag struct {
	ID     int64  `json:"id"`
	Name   string `json:"name"`
	Color  string `json:"color"`
	Hidden bool   `json:"hidden"`
}

type apiNote struct {
	ID        int64         `json:"id"`
	Title     string        `json:"title"`
	Body      string        `json:"body"`
	Color     string        `json:"color"`
	Pinned    bool          `json:"pinned"`
	UpdatedAt int64         `json:"updated_at"`
	Images    []apiImageRef `json:"images"`
}

// apiImageRef is an image attached to a sticky note.
type apiImageRef struct {
	ID     string `json:"id"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
	Mime   string `json:"mime"`
}

type apiFolder struct {
	ID       int64  `json:"id"`
	Name     string `json:"name"`
	ParentID *int64 `json:"parent_id"`
}

type apiDocSummary struct {
	ID        int64  `json:"id"`
	FolderID  *int64 `json:"folder_id"`
	Title     string `json:"title"`
	Snippet   string `json:"snippet"`
	Version   int64  `json:"version"`
	UpdatedAt int64  `json:"updated_at"`
}

type apiDoc struct {
	apiDocSummary
	Blocks []store.Block `json:"blocks"`
}

func (h *handler) toAPIUser(u *store.User) apiUser {
	pending, err := h.s.RecoveryKeyPending(u.ID)
	if err != nil {
		log.Printf("api recovery key pending: %v", err)
	}
	onceClear, err := h.s.OnceClear(u.ID)
	if err != nil {
		log.Printf("api once_clear: %v", err)
	}
	hideRecurring, err := h.s.HideDoneRecurring(u.ID)
	if err != nil {
		log.Printf("api hide_done_recurring: %v", err)
	}
	return apiUser{
		Username:           u.Username,
		Email:              u.Email,
		Timezone:           u.Timezone,
		Passcode:           h.auth.PINEnabled(u.ID),
		RecoveryKeyPending: pending != "",
		OnceClear:          string(onceClear),
		HideDoneRecurring:  hideRecurring,
	}
}

func toAPIGoal(us *store.UserStore, g *store.Goal, onceClear store.OnceClear) apiGoal {
	var end int64
	if t := us.PeriodEnd(g.Kind); !t.IsZero() {
		end = t.Unix()
	}
	var exp int64
	if t := us.OnceExpiresAt(g, onceClear); !t.IsZero() {
		exp = t.Unix()
	}
	out := apiGoal{ID: g.ID, Title: g.Title, Kind: g.Kind, Points: g.Points, Done: g.Done, Count: g.CountToday, PeriodEnd: end, ExpiresAt: exp}
	if g.TagID != 0 {
		out.TagID = &g.TagID
	}
	return out
}

func toAPINote(n *store.Note) apiNote {
	images := make([]apiImageRef, 0, len(n.Images))
	for _, i := range n.Images {
		images = append(images, apiImageRef{ID: i.ID, Width: i.Width, Height: i.Height, Mime: i.Mime})
	}
	return apiNote{ID: n.ID, Title: n.Title, Body: n.Body, Color: n.Color, Pinned: n.Pinned, UpdatedAt: n.UpdatedAt.Unix(), Images: images}
}

func toAPIDocSummary(d *store.Doc) apiDocSummary {
	snippet := []rune(store.PreviewText(d.Content))
	if len(snippet) > 140 {
		snippet = snippet[:140]
	}
	return apiDocSummary{ID: d.ID, FolderID: d.FolderID, Title: d.Title, Snippet: string(snippet), Version: d.Version, UpdatedAt: d.UpdatedAt.Unix()}
}

func toAPIDoc(d *store.Doc) apiDoc {
	return apiDoc{apiDocSummary: toAPIDocSummary(d), Blocks: store.DocBlocks(d.Content)}
}

// ---- server & auth ----

func (h *handler) apiServer(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"signup": h.allowSignup})
}

type apiSession struct {
	Token string  `json:"token"`
	User  apiUser `json:"user"`
	// RecoveryKey is present only when one was just created (sign-up,
	// first login of a pre-encryption account, recovery). Show it once, then
	// acknowledge it with RecoveryKeyID.
	RecoveryKey   string `json:"recovery_key,omitempty"`
	RecoveryKeyID string `json:"recovery_key_id,omitempty"`
}

func (h *handler) apiLogin(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Username string `json:"username"`
		Password string `json:"password"`
		Timezone string `json:"timezone"`
	}
	if !decode(w, r, &in) {
		return
	}
	un, wait, err := h.auth.Login(in.Username, in.Password, h.clientIP(r))
	if wait > 0 && un == nil {
		apiRetry(w, wait, "Too many attempts. Try again later.")
		return
	}
	if errors.Is(err, auth.ErrInvalidCredentials) {
		apiError(w, http.StatusUnauthorized, "invalid_credentials", "Invalid username or password.")
		return
	}
	if err != nil {
		apiFail(w, r, err)
		return
	}
	defer un.Close()
	u := un.User
	if u.Timezone == "UTC" && in.Timezone != "UTC" && store.ValidTimezone(in.Timezone) {
		if err := h.s.SetUserTimezone(u.ID, in.Timezone); err == nil {
			u.Timezone = in.Timezone
		}
	}
	h.issueAppSession(w, r, un, http.StatusOK)
}

func (h *handler) issueAppSession(w http.ResponseWriter, r *http.Request, un *auth.Unlock, status int) {
	tok, err := h.auth.NewAppSession(un.User.ID, un.DEK)
	if err != nil {
		apiFail(w, r, err)
		return
	}
	writeJSON(w, status, apiSession{Token: tok, User: h.toAPIUser(un.User), RecoveryKey: un.RecoveryKey, RecoveryKeyID: un.RecoveryKeyID})
}

func (h *handler) apiSignup(w http.ResponseWriter, r *http.Request) {
	if !h.allowSignup {
		apiError(w, http.StatusForbidden, "signup_closed", "Sign-ups are closed on this server.")
		return
	}
	var in struct {
		Username string `json:"username"`
		Password string `json:"password"`
		Email    string `json:"email"`
		Timezone string `json:"timezone"`
	}
	if !decode(w, r, &in) {
		return
	}
	release, wait := h.auth.ReserveSignup(h.clientIP(r))
	if wait > 0 {
		apiRetry(w, wait, "Too many accounts created from this network. Try again later.")
		return
	}
	un, err := h.auth.Register(in.Username, in.Password, in.Email, in.Timezone)
	if err != nil {
		if !errors.Is(err, store.ErrUsernameTaken) {
			release()
		}
		switch {
		case errors.Is(err, store.ErrUsernameTaken):
			apiError(w, http.StatusConflict, "username_taken", "That username is already taken.")
		case errors.Is(err, auth.ErrInvalidUsername):
			apiError(w, http.StatusBadRequest, "bad_request", "Username must be 3 to 32 characters (letters, numbers, _ or -).")
		case errors.Is(err, auth.ErrInvalidPassword):
			apiError(w, http.StatusBadRequest, "bad_request", "Password must be 8 to 72 characters.")
		case errors.Is(err, auth.ErrInvalidEmail):
			apiError(w, http.StatusBadRequest, "bad_request", "Enter a valid email address, or leave it blank.")
		default:
			apiFail(w, r, err)
		}
		return
	}
	defer un.Close()
	h.issueAppSession(w, r, un, http.StatusCreated)
}

// apiRecover resets a forgotten password with the recovery key. It revokes
// every session, returns a new token and the rotated recovery key.
func (h *handler) apiRecover(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Username    string `json:"username"`
		RecoveryKey string `json:"recovery_key"`
		NewPassword string `json:"new_password"`
	}
	if !decode(w, r, &in) {
		return
	}
	rec, wait, err := h.auth.RecoverAppAccount(in.Username, in.RecoveryKey, in.NewPassword, h.clientIP(r))
	switch {
	case wait > 0:
		apiRetry(w, wait, "Too many attempts. Try again later.")
	case errors.Is(err, auth.ErrInvalidPassword):
		apiError(w, http.StatusBadRequest, "bad_request", "Password must be 8 to 72 characters.")
	case errors.Is(err, auth.ErrRecoveryKeyTypo):
		apiError(w, http.StatusBadRequest, "bad_request", "That recovery key looks mistyped.")
	case errors.Is(err, auth.ErrInvalidRecovery):
		apiError(w, http.StatusUnauthorized, "invalid_credentials", "Invalid username or recovery key.")
	case err != nil:
		apiFail(w, r, err)
	default:
		writeJSON(w, http.StatusOK, apiSession{Token: rec.Token, User: h.toAPIUser(rec.User),
			RecoveryKey: rec.RecoveryKey, RecoveryKeyID: rec.RecoveryKeyID})
	}
}

// apiRegenerateRecoveryKey replaces the recovery key (the old one stops
// working) after checking the current password.
func (h *handler) apiRegenerateRecoveryKey(w http.ResponseWriter, r *http.Request) {
	var in struct {
		CurrentPassword string `json:"current_password"`
	}
	if !decode(w, r, &in) {
		return
	}
	key, wait, err := h.auth.RegenerateRecoveryKey(currentUser(r).ID, in.CurrentPassword)
	switch {
	case wait > 0:
		apiRetry(w, wait, "Too many incorrect passwords. Try again later.")
	case errors.Is(err, auth.ErrInvalidCredentials):
		apiError(w, http.StatusForbidden, "invalid_credentials", "Current password is incorrect.")
	case err != nil:
		apiFail(w, r, err)
	default:
		writeJSON(w, http.StatusOK, map[string]string{"recovery_key": key.Key, "recovery_key_id": key.ID})
	}
}

// apiAckRecoveryKey records that the user saved their recovery key. With
// {"recovery_key_id": ...} only that key is acknowledged (a newer one issued
// meanwhile stays pending); with no body any pending key is.
func (h *handler) apiAckRecoveryKey(w http.ResponseWriter, r *http.Request) {
	var in struct {
		RecoveryKeyID string `json:"recovery_key_id"`
	}
	if !decode(w, r, &in) {
		return
	}
	if err := h.s.AckRecoveryKey(currentUser(r).ID, strings.TrimSpace(in.RecoveryKeyID)); err != nil {
		apiFail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *handler) apiLogout(w http.ResponseWriter, r *http.Request) {
	tok, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if err := h.auth.DeleteLoginSession(strings.TrimSpace(tok)); err != nil {
		apiFail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *handler) apiMe(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, h.toAPIUser(currentUser(r)))
}

func (h *handler) apiUpdateMe(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	var in struct {
		Email             *string `json:"email"`
		Timezone          *string `json:"timezone"`
		OnceClear         *string `json:"once_clear"`
		HideDoneRecurring *bool   `json:"hide_done_recurring"`
	}
	if !decode(w, r, &in) {
		return
	}
	email, tz := u.Email, u.Timezone
	if in.Email != nil {
		email = strings.TrimSpace(*in.Email)
	}
	if in.Timezone != nil {
		tz = strings.TrimSpace(*in.Timezone)
	}
	if !auth.ValidEmail(email) {
		apiError(w, http.StatusBadRequest, "bad_request", "Enter a valid email address, or leave it blank.")
		return
	}
	if !store.ValidTimezone(tz) {
		apiError(w, http.StatusBadRequest, "bad_request", "Invalid timezone.")
		return
	}
	if in.OnceClear != nil && !store.OnceClear(strings.TrimSpace(*in.OnceClear)).Valid() {
		apiError(w, http.StatusBadRequest, "bad_request", "Invalid setting for completed one-time goals.")
		return
	}
	us := h.userStore(r)
	updated, err := us.UpdateProfile(email, tz)
	if err != nil {
		apiFail(w, r, err)
		return
	}
	if in.OnceClear != nil {
		if err := us.SetOnceClear(store.OnceClear(strings.TrimSpace(*in.OnceClear))); err != nil {
			apiFail(w, r, err)
			return
		}
	}
	if in.HideDoneRecurring != nil {
		if err := us.SetHideDoneRecurring(*in.HideDoneRecurring); err != nil {
			apiFail(w, r, err)
			return
		}
	}
	writeJSON(w, http.StatusOK, h.toAPIUser(updated))
}

// apiChangePassword revokes every session and returns a fresh token.
func (h *handler) apiChangePassword(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Current string `json:"current"`
		New     string `json:"new"`
	}
	if !decode(w, r, &in) {
		return
	}
	u := currentUser(r)
	tok, wait, err := h.auth.ChangeAppPassword(u.ID, in.Current, in.New)
	switch {
	case wait > 0:
		apiRetry(w, wait, "Too many incorrect passwords. Try again later.")
	case errors.Is(err, auth.ErrInvalidCredentials):
		apiError(w, http.StatusForbidden, "invalid_credentials", "Current password is incorrect.")
	case errors.Is(err, auth.ErrInvalidPassword):
		apiError(w, http.StatusBadRequest, "bad_request", "Password must be 8 to 72 characters.")
	case err != nil:
		apiFail(w, r, err)
	default:
		writeJSON(w, http.StatusOK, apiSession{Token: tok, User: h.toAPIUser(u)})
	}
}

// apiCheckPasscode verifies the account passcode, for devices without a
// screen lock to unlock with. Same attempt limits as the web lock screen.
func (h *handler) apiCheckPasscode(w http.ResponseWriter, r *http.Request) {
	var in struct {
		PIN string `json:"pin"`
	}
	if !decode(w, r, &in) {
		return
	}
	if h.apiVerifyPIN(w, r, in.PIN) {
		w.WriteHeader(http.StatusNoContent)
	}
}

// apiSetPasscode turns the passcode on or changes it ("current" required when
// one is already set).
func (h *handler) apiSetPasscode(w http.ResponseWriter, r *http.Request) {
	var in struct {
		PIN     string `json:"pin"`
		Current string `json:"current"`
	}
	if !decode(w, r, &in) {
		return
	}
	u := currentUser(r)
	if h.auth.PINEnabled(u.ID) && !h.apiVerifyPIN(w, r, in.Current) {
		return
	}
	if !auth.ValidPIN(in.PIN) {
		apiError(w, http.StatusBadRequest, "bad_request", "The passcode must be 4 digits.")
		return
	}
	if err := h.auth.SetPIN(u.ID, in.PIN); err != nil {
		apiFail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, h.toAPIUser(u))
}

func (h *handler) apiDisablePasscode(w http.ResponseWriter, r *http.Request) {
	var in struct {
		PIN string `json:"pin"`
	}
	if !decode(w, r, &in) {
		return
	}
	u := currentUser(r)
	if !h.auth.PINEnabled(u.ID) {
		writeJSON(w, http.StatusOK, h.toAPIUser(u))
		return
	}
	if !h.apiVerifyPIN(w, r, in.PIN) {
		return
	}
	if err := h.auth.DisablePIN(u.ID); err != nil {
		apiFail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, h.toAPIUser(u))
}

func (h *handler) apiVerifyPIN(w http.ResponseWriter, r *http.Request, pin string) bool {
	ok, wait, err := h.auth.CheckPIN(currentUser(r).ID, pin)
	switch {
	case errors.Is(err, auth.ErrPINSignedOut):
		apiError(w, http.StatusUnauthorized, "signed_out", "Too many wrong passcodes. Sign in again.")
	case err != nil:
		apiFail(w, r, err)
	case ok:
		return true
	case wait > 0:
		apiRetry(w, wait, "Too many attempts. Try again later.")
	default:
		apiError(w, http.StatusForbidden, "invalid_passcode", "Wrong passcode.")
	}
	return false
}

// ---- goals & sticky notes ----

func (h *handler) apiPoints(us *store.UserStore) (apiPoints, error) {
	p, err := us.Points()
	return apiPoints{Total: p.Total, Today: p.Today}, err
}

func (h *handler) apiToday(w http.ResponseWriter, r *http.Request) {
	us := h.userStore(r)
	goals, err := us.Goals()
	if err != nil {
		apiFail(w, r, err)
		return
	}
	tags, err := us.Tags()
	if err != nil {
		apiFail(w, r, err)
		return
	}
	notes, err := us.Notes()
	if err != nil {
		apiFail(w, r, err)
		return
	}
	pts, err := h.apiPoints(us)
	if err != nil {
		apiFail(w, r, err)
		return
	}
	onceClear, err := us.OnceClear()
	if err != nil {
		apiFail(w, r, err)
		return
	}
	hideRecurring, err := us.HideDoneRecurring()
	if err != nil {
		apiFail(w, r, err)
		return
	}
	out := struct {
		Points apiPoints `json:"points"`
		// Unix seconds of the next local midnight, when points.today resets.
		DayEnd            int64     `json:"day_end"`
		HideDoneRecurring bool      `json:"hide_done_recurring"`
		Goals             []apiGoal `json:"goals"`
		Tags              []apiTag  `json:"tags"`
		Notes             []apiNote `json:"notes"`
	}{
		Points:            pts,
		DayEnd:            us.PeriodEnd(store.KindDaily).Unix(),
		HideDoneRecurring: hideRecurring,
		Goals:             []apiGoal{},
		Tags:              []apiTag{},
		Notes:             []apiNote{},
	}
	for _, t := range tags {
		out.Tags = append(out.Tags, toAPITag(t))
	}
	for _, g := range goals {
		out.Goals = append(out.Goals, toAPIGoal(us, g, onceClear))
	}
	for _, n := range notes {
		out.Notes = append(out.Notes, toAPINote(n))
	}
	writeJSON(w, http.StatusOK, out)
}

// goalBody is a goal create (defaults for missing fields) or a partial
// update (missing fields keep their value).
type goalBody struct {
	Title  *string     `json:"title"`
	Kind   *store.Kind `json:"kind"`
	Points *int        `json:"points"`
	// Flag id; 0 clears it, absent keeps it.
	TagID *int64 `json:"tag_id"`
}

// applyTag sets the flag named in a goal body, if any. An unknown flag id
// is a bad request rather than a silent no-op.
func (b goalBody) applyTag(w http.ResponseWriter, r *http.Request, us *store.UserStore, g *store.Goal) (*store.Goal, bool) {
	if b.TagID == nil {
		return g, true
	}
	if err := us.SetGoalTag(g.ID, *b.TagID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			apiError(w, http.StatusBadRequest, "bad_request", "Unknown flag.")
		} else {
			apiFail(w, r, err)
		}
		return nil, false
	}
	// Like the web popup: flagging a goal shows that flag's goals again, so
	// the goal doesn't vanish from the list as it is saved.
	if *b.TagID != 0 {
		if err := us.SetTagHidden(*b.TagID, false); err != nil {
			apiFail(w, r, err)
			return nil, false
		}
	}
	g, err := us.Goal(g.ID)
	if err != nil {
		apiFail(w, r, err)
		return nil, false
	}
	return g, true
}

func (b goalBody) apply(title string, kind store.Kind, points int) (string, store.Kind, int, bool) {
	if b.Title != nil {
		title = strings.TrimSpace(*b.Title)
	}
	if b.Kind != nil {
		kind = *b.Kind
	}
	if b.Points != nil {
		points = min(max(*b.Points, 0), 10000)
	}
	return title, kind, points, title != "" && kind.Valid()
}

func (h *handler) apiCreateGoal(w http.ResponseWriter, r *http.Request) {
	var in goalBody
	if !decode(w, r, &in) {
		return
	}
	title, kind, points, ok := in.apply("", store.KindOnce, 10)
	if !ok {
		apiError(w, http.StatusBadRequest, "bad_request", "A goal needs a title and a valid kind.")
		return
	}
	us := h.userStore(r)
	if in.TagID != nil && *in.TagID != 0 {
		if _, err := us.Tag(*in.TagID); err != nil {
			if errors.Is(err, store.ErrNotFound) {
				apiError(w, http.StatusBadRequest, "bad_request", "Unknown flag.")
			} else {
				apiFail(w, r, err)
			}
			return
		}
	}
	g, err := us.CreateGoal(title, kind, points)
	if err != nil {
		apiFail(w, r, err)
		return
	}
	if g, ok = in.applyTag(w, r, us, g); !ok {
		return
	}
	writeJSON(w, http.StatusCreated, toAPIGoal(us, g, store.OnceClearNever))
}

func (h *handler) apiUpdateGoal(w http.ResponseWriter, r *http.Request) {
	id, ok := apiID(w, r)
	if !ok {
		return
	}
	var in goalBody
	if !decode(w, r, &in) {
		return
	}
	us := h.userStore(r)
	cur, err := us.Goal(id)
	if err != nil {
		apiFail(w, r, err)
		return
	}
	title, kind, points, ok := in.apply(cur.Title, cur.Kind, cur.Points)
	if !ok {
		apiError(w, http.StatusBadRequest, "bad_request", "A goal needs a title and a valid kind.")
		return
	}
	g, err := us.UpdateGoal(id, title, kind, points)
	if err != nil {
		apiFail(w, r, err)
		return
	}
	if g, ok = in.applyTag(w, r, us, g); !ok {
		return
	}
	h.writeGoalAndPoints(w, r, us, g)
}

func (h *handler) writeGoalAndPoints(w http.ResponseWriter, r *http.Request, us *store.UserStore, g *store.Goal) {
	pts, err := h.apiPoints(us)
	if err != nil {
		apiFail(w, r, err)
		return
	}
	onceClear, err := us.OnceClear()
	if err != nil {
		apiFail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, struct {
		Goal   apiGoal   `json:"goal"`
		Points apiPoints `json:"points"`
	}{toAPIGoal(us, g, onceClear), pts})
}

func (h *handler) apiDeleteGoal(w http.ResponseWriter, r *http.Request) {
	id, ok := apiID(w, r)
	if !ok {
		return
	}
	us := h.userStore(r)
	if err := us.DeleteGoal(id); err != nil {
		apiFail(w, r, err)
		return
	}
	// Deleting a goal deletes its completions, so the total can drop.
	pts, err := h.apiPoints(us)
	if err != nil {
		apiFail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, struct {
		Points apiPoints `json:"points"`
	}{pts})
}

func (h *handler) apiGoalAction(act func(*store.UserStore, int64) (*store.Goal, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, ok := apiID(w, r)
		if !ok {
			return
		}
		us := h.userStore(r)
		g, err := act(us, id)
		if err != nil {
			apiFail(w, r, err)
			return
		}
		h.writeGoalAndPoints(w, r, us, g)
	}
}

// noteBody is a note create or a partial update (missing fields keep
// their value).
type noteBody struct {
	Title  *string `json:"title"`
	Body   *string `json:"body"`
	Color  *string `json:"color"`
	Pinned *bool   `json:"pinned"`
	// Ids from POST /images, in order: absent keeps the images, [] removes
	// them all.
	ImageIDs *[]string `json:"image_ids"`
}

// apply returns the note's new text and whether it is then empty. images is
// how many it has now.
func (b noteBody) apply(title, body, color string, images int) (string, string, string, bool) {
	if b.Title != nil {
		title = strings.TrimSpace(*b.Title)
	}
	if b.Body != nil {
		body = strings.TrimRight(*b.Body, " \t\r\n")
	}
	if b.Color != nil {
		color = *b.Color
	}
	if b.ImageIDs != nil {
		images = len(*b.ImageIDs)
	}
	return title, body, color, title == "" && strings.TrimSpace(body) == "" && images == 0
}

func (h *handler) apiCreateNote(w http.ResponseWriter, r *http.Request) {
	var in noteBody
	if !decode(w, r, &in) {
		return
	}
	title, body, color, empty := in.apply("", "", "", 0)
	if empty {
		apiError(w, http.StatusBadRequest, "bad_request", "A note needs a title, text or an image.")
		return
	}
	us := h.userStore(r)
	var images []string
	if in.ImageIDs != nil {
		images = *in.ImageIDs
	}
	n, err := us.CreateNoteWithImages(title, body, color, images)
	if err == nil && in.Pinned != nil && *in.Pinned {
		n, err = us.TogglePin(n.ID)
	}
	if err != nil {
		apiFail(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, toAPINote(n))
}

// apiUpdateNote saves a sticky note. Like Keep (and the web), emptying a note
// deletes it: the response is then 204.
func (h *handler) apiUpdateNote(w http.ResponseWriter, r *http.Request) {
	id, ok := apiID(w, r)
	if !ok {
		return
	}
	var in noteBody
	if !decode(w, r, &in) {
		return
	}
	us := h.userStore(r)
	cur, err := us.Note(id)
	if err != nil {
		apiFail(w, r, err)
		return
	}
	title, body, color, empty := in.apply(cur.Title, cur.Body, cur.Color, len(cur.Images))
	if empty {
		if err := us.DeleteNote(id); err != nil {
			apiFail(w, r, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	n, err := us.UpdateNoteWithImages(id, title, body, color, in.ImageIDs)
	if err == nil && in.Pinned != nil && *in.Pinned != n.Pinned {
		n, err = us.TogglePin(id)
	}
	if err != nil {
		apiFail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, toAPINote(n))
}

func (h *handler) apiDeleteNote(w http.ResponseWriter, r *http.Request) {
	id, ok := apiID(w, r)
	if !ok {
		return
	}
	if err := h.userStore(r).DeleteNote(id); err != nil {
		apiFail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ---- long-form notes & folders ----

func (h *handler) apiDocs(w http.ResponseWriter, r *http.Request) {
	us := h.userStore(r)
	folders, err := us.Folders()
	if err != nil {
		apiFail(w, r, err)
		return
	}
	docs, err := us.Docs()
	if err != nil {
		apiFail(w, r, err)
		return
	}
	out := struct {
		Folders []apiFolder     `json:"folders"`
		Docs    []apiDocSummary `json:"docs"`
	}{Folders: []apiFolder{}, Docs: []apiDocSummary{}}
	for _, f := range folders {
		out.Folders = append(out.Folders, apiFolder{ID: f.ID, Name: f.Name, ParentID: f.ParentID})
	}
	for _, d := range docs {
		out.Docs = append(out.Docs, toAPIDocSummary(d))
	}
	writeJSON(w, http.StatusOK, out)
}

func (h *handler) apiDoc(w http.ResponseWriter, r *http.Request) {
	id, ok := apiID(w, r)
	if !ok {
		return
	}
	d, err := h.userStore(r).Doc(id)
	if err != nil {
		apiFail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, toAPIDoc(d))
}

func (h *handler) apiCreateDoc(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Title    string        `json:"title"`
		FolderID *int64        `json:"folder_id"`
		Blocks   []store.Block `json:"blocks"`
	}
	if !decode(w, r, &in) {
		return
	}
	content, err := store.BlocksHTML(in.Blocks)
	if err != nil {
		apiFail(w, r, err)
		return
	}
	d, err := h.userStore(r).CreateDocInFolder(strings.TrimSpace(in.Title), content, folderRef(in.FolderID))
	if err != nil {
		apiFail(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, toAPIDoc(d))
}

// apiUpdateDoc saves title and blocks. With base_version set, the save only
// applies if nobody else saved in between; otherwise 409 with the current doc.
// Omitting base_version overwrites (for "keep mine" after a conflict).
// blocks is required; a missing title keeps the current one.
func (h *handler) apiUpdateDoc(w http.ResponseWriter, r *http.Request) {
	id, ok := apiID(w, r)
	if !ok {
		return
	}
	var in struct {
		Title       *string        `json:"title"`
		Blocks      *[]store.Block `json:"blocks"`
		BaseVersion *int64         `json:"base_version"`
	}
	if !decode(w, r, &in) {
		return
	}
	if in.Blocks == nil {
		// Never read a missing field as "empty the note".
		apiError(w, http.StatusBadRequest, "bad_request", "blocks is required.")
		return
	}
	us := h.userStore(r)
	if !clientFeature(r, "images") {
		has, err := us.DocHasImages(id)
		if err != nil {
			apiFail(w, r, err)
			return
		}
		if has {
			apiError(w, http.StatusUnprocessableEntity, "client_outdated", "This note has images. Update the app to edit it.")
			return
		}
	}
	content, err := store.BlocksHTML(*in.Blocks)
	if err != nil {
		apiFail(w, r, err)
		return
	}
	var title string
	if in.Title != nil {
		title = strings.TrimSpace(*in.Title)
	} else {
		cur, err := us.Doc(id)
		if err != nil {
			apiFail(w, r, err)
			return
		}
		title = cur.Title
	}
	var d *store.Doc
	if in.BaseVersion != nil {
		d, err = us.UpdateDocIfVersion(id, title, content, *in.BaseVersion)
	} else {
		d, err = us.UpdateDoc(id, title, content)
	}
	if errors.Is(err, store.ErrConflict) {
		writeJSON(w, http.StatusConflict, struct {
			Error   string `json:"error"`
			Message string `json:"message"`
			Doc     apiDoc `json:"doc"`
		}{"conflict", "This note changed on another device.", toAPIDoc(d)})
		return
	}
	if err != nil {
		apiFail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, toAPIDoc(d))
}

func (h *handler) apiMoveDoc(w http.ResponseWriter, r *http.Request) {
	id, ok := apiID(w, r)
	if !ok {
		return
	}
	var in struct {
		FolderID *int64 `json:"folder_id"`
	}
	if !decode(w, r, &in) {
		return
	}
	d, err := h.userStore(r).MoveDoc(id, folderRef(in.FolderID))
	if err != nil {
		apiFail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, toAPIDocSummary(d))
}

func (h *handler) apiDocMarkdown(w http.ResponseWriter, r *http.Request) {
	id, ok := apiID(w, r)
	if !ok {
		return
	}
	d, err := h.userStore(r).Doc(id)
	if err != nil {
		apiFail(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
	_, _ = io.WriteString(w, store.HTMLToMarkdown(d.Title, d.Content))
}

func (h *handler) apiDeleteDoc(w http.ResponseWriter, r *http.Request) {
	id, ok := apiID(w, r)
	if !ok {
		return
	}
	if err := h.userStore(r).DeleteDoc(id); err != nil {
		apiFail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func toAPIFolder(f *store.Folder) apiFolder {
	return apiFolder{ID: f.ID, Name: f.Name, ParentID: f.ParentID}
}

func (h *handler) apiCreateFolder(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name     string `json:"name"`
		ParentID *int64 `json:"parent_id"`
	}
	if !decode(w, r, &in) {
		return
	}
	name := strings.TrimSpace(in.Name)
	if name == "" {
		apiError(w, http.StatusBadRequest, "bad_request", "A folder needs a name.")
		return
	}
	f, err := h.userStore(r).CreateFolder(name, folderRef(in.ParentID))
	if err != nil {
		apiFail(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, toAPIFolder(f))
}

func (h *handler) apiRenameFolder(w http.ResponseWriter, r *http.Request) {
	id, ok := apiID(w, r)
	if !ok {
		return
	}
	var in struct {
		Name string `json:"name"`
	}
	if !decode(w, r, &in) {
		return
	}
	name := strings.TrimSpace(in.Name)
	if name == "" {
		apiError(w, http.StatusBadRequest, "bad_request", "A folder needs a name.")
		return
	}
	f, err := h.userStore(r).RenameFolder(id, name)
	if err != nil {
		apiFail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, toAPIFolder(f))
}

func (h *handler) apiMoveFolder(w http.ResponseWriter, r *http.Request) {
	id, ok := apiID(w, r)
	if !ok {
		return
	}
	var in struct {
		ParentID *int64 `json:"parent_id"`
	}
	if !decode(w, r, &in) {
		return
	}
	f, err := h.userStore(r).MoveFolder(id, folderRef(in.ParentID))
	if err != nil {
		apiFail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, toAPIFolder(f))
}

func (h *handler) apiDeleteFolder(w http.ResponseWriter, r *http.Request) {
	id, ok := apiID(w, r)
	if !ok {
		return
	}
	if err := h.userStore(r).DeleteFolder(id); err != nil {
		apiFail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func toAPITag(t *store.Tag) apiTag {
	return apiTag{ID: t.ID, Name: t.Name, Color: t.Color, Hidden: t.Hidden}
}

// apiCreateTag adds a flag. A flag with the same name (ignoring case) is
// returned instead of a duplicate; a missing or unknown color takes the
// first one no flag uses yet.
func (h *handler) apiCreateTag(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name  string `json:"name"`
		Color string `json:"color"`
	}
	if !decode(w, r, &in) {
		return
	}
	name := store.CleanTagName(in.Name)
	if name == "" {
		apiError(w, http.StatusBadRequest, "bad_request", "A flag needs a name.")
		return
	}
	t, err := h.userStore(r).CreateTag(name, in.Color)
	if errors.Is(err, store.ErrTooManyTags) {
		apiError(w, http.StatusConflict, "too_many", "Too many flags.")
		return
	}
	if err != nil {
		apiFail(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, toAPITag(t))
}

// apiUpdateTag renames, recolors, hides or shows a flag. Absent fields keep
// their value; an empty name or unknown color is ignored.
func (h *handler) apiUpdateTag(w http.ResponseWriter, r *http.Request) {
	id, ok := apiID(w, r)
	if !ok {
		return
	}
	var in struct {
		Name   *string `json:"name"`
		Color  *string `json:"color"`
		Hidden *bool   `json:"hidden"`
	}
	if !decode(w, r, &in) {
		return
	}
	us := h.userStore(r)
	t, err := us.Tag(id)
	if err != nil {
		apiFail(w, r, err)
		return
	}
	if in.Name != nil || in.Color != nil {
		name, color := "", ""
		if in.Name != nil {
			name = *in.Name
		}
		if in.Color != nil {
			color = *in.Color
		}
		if t, err = us.UpdateTag(id, name, color); err != nil {
			apiFail(w, r, err)
			return
		}
	}
	if in.Hidden != nil && *in.Hidden != t.Hidden {
		if err := us.SetTagHidden(id, *in.Hidden); err != nil {
			apiFail(w, r, err)
			return
		}
		t.Hidden = *in.Hidden
	}
	writeJSON(w, http.StatusOK, toAPITag(t))
}

// apiDeleteTag removes a flag; its goals stay, without a flag.
func (h *handler) apiDeleteTag(w http.ResponseWriter, r *http.Request) {
	id, ok := apiID(w, r)
	if !ok {
		return
	}
	if err := h.userStore(r).DeleteTag(id); err != nil {
		apiFail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
