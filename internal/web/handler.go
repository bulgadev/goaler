// Package web serves the Goaler UI (templ + htmx), multi-user authentication,
// optional per-user 4-digit passcode lock, and the public homepage.
package web

import (
	"context"
	"embed"
	"errors"
	"io/fs"
	"log"
	"mime"
	"net"
	"net/http"
	"strconv"
	"strings"

	"github.com/a-h/templ"

	"goaler/internal/auth"
	"goaler/internal/mcp"
	"goaler/internal/store"
	"goaler/internal/vault"
	"goaler/internal/web/views"
)

//go:embed static
var staticFS embed.FS

func init() {
	// Not in Go's built-in table, and slim containers have no /etc/mime.types.
	_ = mime.AddExtensionType(".webmanifest", "application/manifest+json")
	if sub, err := fs.Sub(staticFS, "static"); err == nil {
		views.RegisterStaticHashes(sub)
	}
}

const (
	sessionCookie = "goaler_session"
	pinCookie     = "goaler_pin"
	maxBodyBytes  = 2 << 20 // 2 MiB max per form/doc write
)

type ctxKey int

const (
	userCtxKey ctxKey = iota + 1
	dekCtxKey
)

type handler struct {
	s           *store.Store
	auth        *auth.Service
	mcp         *mcp.Service
	allowSignup bool
	enableMCP   bool
	publicURL   string
	githubURL   string
	trustProxy  bool
	idem        *idemCache
}

type Option func(*handler)

// WithAllowSignup controls whether new accounts can be created via /signup.
func WithAllowSignup(allow bool) Option {
	return func(h *handler) { h.allowSignup = allow }
}

// WithPublicURL sets the canonical base URL (e.g. "https://goaler.bulgaaw.com")
// used for SEO tags, sitemap.xml, and Secure cookie hints.
func WithPublicURL(u string) Option {
	return func(h *handler) { h.publicURL = strings.TrimRight(strings.TrimSpace(u), "/") }
}

// WithGitHubURL sets the repository link shown on the homepage.
func WithGitHubURL(u string) Option {
	return func(h *handler) { h.githubURL = strings.TrimSpace(u) }
}

// WithKDFParams overrides the Argon2id cost for new password hashes. Keep
// the default (vault.DefaultParams) in production; tests use tiny values.
func WithKDFParams(p vault.Params) Option {
	return func(h *handler) {
		if err := h.auth.SetKDFParams(p); err != nil {
			panic(err)
		}
	}
}

// WithTrustProxy enables reading X-Forwarded-For / CF-Connecting-IP / X-Forwarded-Proto.
func WithTrustProxy(trust bool) Option {
	return func(h *handler) { h.trustProxy = trust }
}

// WithEnableMCP controls whether the opt-in remote MCP and OAuth 2.1 endpoints
// are mounted on the server. Even when enabled, individual user accounts start
// with MCP off until turned on in Settings.
func WithEnableMCP(enable bool) Option {
	return func(h *handler) { h.enableMCP = enable }
}

func NewHandler(s *store.Store, opts ...Option) http.Handler {
	h := &handler{
		s:           s,
		auth:        auth.New(s),
		allowSignup: true,
		enableMCP:   true,
		githubURL:   "https://github.com/bulgadev/goaler",
		idem:        newIdemCache(),
	}
	for _, o := range opts {
		o(h)
	}
	if h.enableMCP {
		h.mcp = mcp.New(
			s,
			mcp.WithPublicURL(h.publicURL),
			mcp.WithTrustProxy(h.trustProxy),
			mcp.WithClientIP(h.clientIP),
		)
	}
	mux := http.NewServeMux()

	static, _ := fs.Sub(staticFS, "static")
	staticServer := http.StripPrefix("/static/", http.FileServerFS(static))
	mux.Handle("GET /static/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("v") != "" {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			w.Header().Set("Cache-Control", "public, max-age=300")
		}
		staticServer.ServeHTTP(w, r)
	}))

	h.routesSEO(mux)
	h.routesAuth(mux)

	mux.HandleFunc("GET /{$}", h.root)
	mux.HandleFunc("GET /home", h.homePage)

	mux.HandleFunc("GET /goals/list", h.renderGoals)
	mux.HandleFunc("POST /goals/hide-recurring", h.toggleHideDoneRecurring)
	mux.HandleFunc("GET /goals/new", h.goalNew)
	mux.HandleFunc("GET /goals/{id}/edit", h.goalEdit)
	mux.HandleFunc("POST /goals", h.createGoal)
	mux.HandleFunc("PUT /goals/{id}", h.updateGoal)
	mux.HandleFunc("DELETE /goals/{id}", h.deleteGoal)
	mux.HandleFunc("POST /goals/{id}/toggle", h.goalAction((*store.UserStore).Toggle))
	mux.HandleFunc("POST /goals/{id}/complete", h.goalAction((*store.UserStore).Complete))
	mux.HandleFunc("POST /goals/{id}/undo", h.goalAction((*store.UserStore).Undo))

	mux.HandleFunc("GET /tags/edit", h.tagsEdit)
	mux.HandleFunc("POST /tags", h.createTag)
	mux.HandleFunc("PUT /tags/{id}", h.updateTag)
	mux.HandleFunc("DELETE /tags/{id}", h.deleteTag)
	mux.HandleFunc("POST /tags/{id}/hide", h.toggleTagHidden)

	mux.HandleFunc("GET /notes/new", h.noteNew)
	mux.HandleFunc("GET /notes/{id}/edit", h.noteEdit)
	mux.HandleFunc("POST /notes", h.createNote)
	mux.HandleFunc("PUT /notes/{id}", h.updateNote)
	mux.HandleFunc("POST /notes/{id}/pin", h.pinNote)
	mux.HandleFunc("DELETE /notes/{id}", h.deleteNote)

	h.routesDocs(mux)
	h.routesImages(mux)
	h.routesSettings(mux)
	h.routesCalendar(mux)
	if h.enableMCP {
		h.routesMCP(mux)
	}

	// The app API authenticates with Bearer tokens only (no cookies), so it
	// sits beside the cookie/passcode gate rather than behind it.
	root := http.NewServeMux()
	root.Handle(apiPrefix+"/", h.api())
	if h.enableMCP {
		h.mcp.MountPublic(root)
	} else {
		for _, pat := range []string{
			"/mcp",
			"/.well-known/oauth-protected-resource",
			"/.well-known/oauth-protected-resource/mcp",
			"/.well-known/oauth-authorization-server",
			"/oauth/",
		} {
			root.HandleFunc(pat, http.NotFound)
		}
	}
	// Security headers -> body limit -> cross-origin check -> auth & PIN gate.
	root.Handle("/", http.NewCrossOriginProtection().Handler(h.gate(mux)))
	return h.securityHeaders(h.limitBody(root))
}

// ---- middleware & helpers ----

// contentSecurityPolicy allows only same-origin scripts (no inline scripts, no
// eval: htmx runs with allowEval=false). Inline style attributes stay allowed
// for templ-generated indentation and htmx's indicator styles. blob: images
// are local previews of files being uploaded.
const contentSecurityPolicy = "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; " +
	"img-src 'self' data: blob:; font-src 'self'; object-src 'none'; base-uri 'self'; " +
	"frame-ancestors 'none'; form-action 'self'"

func (h *handler) securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "same-origin")
		w.Header().Set("Content-Security-Policy", contentSecurityPolicy)
		next.ServeHTTP(w, r)
	})
}

func (h *handler) limitBody(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Body != nil && (r.Method == http.MethodPost || r.Method == http.MethodPut || r.Method == http.MethodPatch) {
			limit := int64(maxBodyBytes)
			if isImageUpload(r) {
				limit = maxImageBody
			}
			r.Body = http.MaxBytesReader(w, r.Body, limit)
		}
		next.ServeHTTP(w, r)
	})
}

func currentUser(r *http.Request) *store.User {
	u, _ := r.Context().Value(userCtxKey).(*store.User)
	return u
}

// withUser attaches the signed-in user and their DEK to the request. The
// middleware that calls it owns the DEK and zeroes it when the request ends.
func withUser(r *http.Request, u *store.User, dek []byte) *http.Request {
	ctx := context.WithValue(r.Context(), userCtxKey, u)
	return r.WithContext(context.WithValue(ctx, dekCtxKey, dek))
}

func currentDEK(r *http.Request) []byte {
	dek, _ := r.Context().Value(dekCtxKey).([]byte)
	return dek
}

// userStore is the signed-in user's data, decrypted with the request's DEK.
func (h *handler) userStore(r *http.Request) *store.UserStore {
	u := currentUser(r)
	return h.s.ForUser(u.ID, u.Timezone, currentDEK(r))
}

func isDesktopRequest(r *http.Request) bool {
	return r.Header.Get("X-Goaler-Desktop") == "1"
}

func desktopServerURL(r *http.Request) string {
	return strings.TrimSpace(r.Header.Get("X-Goaler-Server"))
}

func (h *handler) isHTTPS(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	if h.trustProxy && strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
		return true
	}
	return strings.HasPrefix(h.publicURL, "https://") && !strings.HasPrefix(r.Host, "localhost") && !strings.HasPrefix(r.Host, "127.0.0.1")
}

// clientIP returns the address used for rate limiting. With -trust-proxy it
// takes the rightmost X-Forwarded-For entry, i.e. the hop appended by the
// trusted reverse proxy (Cloudflare included); entries to its left are
// client-controlled and trivially spoofed. CF-Connecting-IP is only consulted
// when no X-Forwarded-For is present (e.g. a bare Cloudflare Tunnel).
func (h *handler) clientIP(r *http.Request) string {
	if h.trustProxy {
		if ip := rightmostForwardedFor(r.Header.Values("X-Forwarded-For")); ip != "" {
			return ip
		}
		if ip := strings.TrimSpace(r.Header.Get("CF-Connecting-IP")); net.ParseIP(ip) != nil {
			return ip
		}
	}
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		return host
	}
	return r.RemoteAddr
}

// rightmostForwardedFor returns the last non-empty X-Forwarded-For hop across
// all header lines, or "" if it is not a valid IP.
func rightmostForwardedFor(values []string) string {
	for i := len(values) - 1; i >= 0; i-- {
		parts := strings.Split(values[i], ",")
		for j := len(parts) - 1; j >= 0; j-- {
			hop := strings.TrimSpace(parts[j])
			if hop == "" {
				continue
			}
			if host, _, err := net.SplitHostPort(hop); err == nil {
				hop = host
			}
			hop = strings.Trim(hop, "[]")
			if net.ParseIP(hop) == nil {
				return ""
			}
			return hop
		}
	}
	return ""
}

func render(w http.ResponseWriter, r *http.Request, cs ...templ.Component) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	for _, c := range cs {
		if err := c.Render(r.Context(), w); err != nil {
			log.Printf("render %s %s: %v", r.Method, r.URL.Path, err)
			return
		}
	}
}

// closeModal tells the page (via htmx) to close the popup after a save.
func closeModal(w http.ResponseWriter) { w.Header().Set("HX-Trigger", "closeModal") }

func fail(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, store.ErrNotFound) {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	var maxErr *http.MaxBytesError
	if errors.As(err, &maxErr) {
		http.Error(w, "request too large", http.StatusRequestEntityTooLarge)
		return
	}
	log.Printf("%s %s: %v", r.Method, r.URL.Path, err)
	http.Error(w, "internal error", http.StatusInternalServerError)
}

func pathID(r *http.Request) (int64, error) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		return 0, store.ErrNotFound
	}
	return id, nil
}

type goalInput struct {
	title  string
	kind   store.Kind
	points int
}

func parseGoal(r *http.Request) (goalInput, bool) {
	in := goalInput{
		title: strings.TrimSpace(r.FormValue("title")),
		kind:  store.Kind(r.FormValue("kind")),
	}
	p, err := strconv.Atoi(r.FormValue("points"))
	if err != nil {
		p = 10
	}
	in.points = min(max(p, 0), 10000)
	return in, in.title != "" && in.kind.Valid()
}

func goalsData(us *store.UserStore) (views.GoalsData, error) {
	goals, err := us.Goals()
	if err != nil {
		return views.GoalsData{}, err
	}
	tags, err := us.Tags()
	if err != nil {
		return views.GoalsData{}, err
	}
	hide, err := us.HideDoneRecurring()
	return views.GoalsData{Goals: goals, Tags: tags, HideDoneRecurring: hide}, err
}

// renderGoals re-renders the whole goal list plus the points badge (OOB).
func (h *handler) renderGoals(w http.ResponseWriter, r *http.Request) {
	us := h.userStore(r)
	gd, err := goalsData(us)
	if err != nil {
		fail(w, r, err)
		return
	}
	pts, err := us.Points()
	if err != nil {
		fail(w, r, err)
		return
	}
	render(w, r, views.GoalList(gd), views.Points(pts, true))
}

func (h *handler) renderNotes(w http.ResponseWriter, r *http.Request) {
	notes, err := h.userStore(r).Notes()
	if err != nil {
		fail(w, r, err)
		return
	}
	render(w, r, views.NotesGrid(notes))
}

// ---- root & homepage ----

func (h *handler) root(w http.ResponseWriter, r *http.Request) {
	if currentUser(r) == nil {
		if isDesktopRequest(r) {
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}
		h.homePage(w, r)
		return
	}
	h.index(w, r)
}

func (h *handler) homePage(w http.ResponseWriter, r *http.Request) {
	render(w, r, views.HomePage(views.HomeData{
		PublicURL:   h.publicURL,
		GitHubURL:   h.githubURL,
		AllowSignup: h.allowSignup,
		SignedIn:    currentUser(r) != nil,
	}))
}

func (h *handler) index(w http.ResponseWriter, r *http.Request) {
	us := h.userStore(r)
	gd, err := goalsData(us)
	if err != nil {
		fail(w, r, err)
		return
	}
	notes, err := us.Notes()
	if err != nil {
		fail(w, r, err)
		return
	}
	pts, err := us.Points()
	if err != nil {
		fail(w, r, err)
		return
	}
	render(w, r, views.Page(pts, gd, notes))
}

// ---- goals ----

func (h *handler) createGoal(w http.ResponseWriter, r *http.Request) {
	in, ok := parseGoal(r)
	if !ok {
		http.Error(w, "title and valid kind required", http.StatusBadRequest)
		return
	}
	us := h.userStore(r)
	g, err := us.CreateGoal(in.title, in.kind, in.points)
	if err == nil {
		err = applyGoalTag(us, g.ID, r)
	}
	if err != nil {
		fail(w, r, err)
		return
	}
	closeModal(w)
	h.renderGoals(w, r)
}

// applyGoalTag sets the goal's flag from the popup: a typed new flag name
// wins over the picked one. A goal given a hidden flag shows the flag again,
// so the goal just saved doesn't vanish.
func applyGoalTag(us *store.UserStore, goalID int64, r *http.Request) error {
	var tagID int64
	if name := store.CleanTagName(r.FormValue("new_tag")); name != "" {
		t, err := us.CreateTag(name, "")
		if err != nil {
			return err
		}
		tagID = t.ID
	} else if id, err := strconv.ParseInt(r.FormValue("tag"), 10, 64); err == nil {
		tagID = id
	}
	err := us.SetGoalTag(goalID, tagID)
	if errors.Is(err, store.ErrNotFound) && tagID != 0 {
		// The flag was deleted meanwhile: save the goal without one.
		tagID, err = 0, us.SetGoalTag(goalID, 0)
	}
	if err != nil || tagID == 0 {
		return err
	}
	return us.SetTagHidden(tagID, false)
}

func (h *handler) goalNew(w http.ResponseWriter, r *http.Request) {
	tags, err := h.userStore(r).Tags()
	if err != nil {
		fail(w, r, err)
		return
	}
	render(w, r, views.GoalDialog(nil, tags))
}

func (h *handler) goalEdit(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		fail(w, r, err)
		return
	}
	us := h.userStore(r)
	g, err := us.Goal(id)
	if err != nil {
		fail(w, r, err)
		return
	}
	tags, err := us.Tags()
	if err != nil {
		fail(w, r, err)
		return
	}
	render(w, r, views.GoalDialog(g, tags))
}

func (h *handler) updateGoal(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		fail(w, r, err)
		return
	}
	in, ok := parseGoal(r)
	if !ok {
		http.Error(w, "title and valid kind required", http.StatusBadRequest)
		return
	}
	us := h.userStore(r)
	_, err = us.UpdateGoal(id, in.title, in.kind, in.points)
	if err == nil {
		err = applyGoalTag(us, id, r)
	}
	if err != nil {
		fail(w, r, err)
		return
	}
	closeModal(w)
	h.renderGoals(w, r)
}

func (h *handler) deleteGoal(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		fail(w, r, err)
		return
	}
	if err := h.userStore(r).DeleteGoal(id); err != nil {
		fail(w, r, err)
		return
	}
	closeModal(w)
	h.renderGoals(w, r)
}

func (h *handler) goalAction(action func(*store.UserStore, int64) (*store.Goal, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, err := pathID(r)
		if err != nil {
			fail(w, r, err)
			return
		}
		if _, err := action(h.userStore(r), id); err != nil {
			fail(w, r, err)
			return
		}
		h.renderGoals(w, r)
	}
}

func (h *handler) toggleHideDoneRecurring(w http.ResponseWriter, r *http.Request) {
	if _, err := h.userStore(r).ToggleHideDoneRecurring(); err != nil {
		fail(w, r, err)
		return
	}
	h.renderGoals(w, r)
}

// ---- flags ----

func (h *handler) tagsEdit(w http.ResponseWriter, r *http.Request) {
	tags, err := h.userStore(r).Tags()
	if err != nil {
		fail(w, r, err)
		return
	}
	render(w, r, views.TagsDialog(tags, false))
}

func (h *handler) createTag(w http.ResponseWriter, r *http.Request) {
	us := h.userStore(r)
	if name := store.CleanTagName(r.FormValue("name")); name != "" {
		if _, err := us.CreateTag(name, ""); err != nil && !errors.Is(err, store.ErrTooManyTags) {
			fail(w, r, err)
			return
		}
	}
	tags, err := us.Tags()
	if err != nil {
		fail(w, r, err)
		return
	}
	render(w, r, views.TagsDialog(tags, true))
}

// updateTag renames a flag; with cycle=1 (tapping the flag) it also moves
// to the next color.
func (h *handler) updateTag(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		fail(w, r, err)
		return
	}
	us := h.userStore(r)
	cur, err := us.Tag(id)
	if err != nil {
		fail(w, r, err)
		return
	}
	color := cur.Color
	if r.FormValue("cycle") == "1" {
		color = store.NextTagColor(color)
	}
	t, err := us.UpdateTag(id, r.FormValue("name"), color)
	if err != nil {
		fail(w, r, err)
		return
	}
	render(w, r, views.TagRow(t))
}

func (h *handler) deleteTag(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		fail(w, r, err)
		return
	}
	if err := h.userStore(r).DeleteTag(id); err != nil {
		fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusOK)
}

func (h *handler) toggleTagHidden(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		fail(w, r, err)
		return
	}
	if err := h.userStore(r).ToggleTagHidden(id); err != nil {
		fail(w, r, err)
		return
	}
	h.renderGoals(w, r)
}

// ---- notes ----

func noteForm(r *http.Request) (title, body, color string) {
	return strings.TrimSpace(r.FormValue("title")),
		strings.TrimRight(r.FormValue("body"), " \t\r\n"),
		r.FormValue("color")
}

// noteFormImages reads the popup's images, in order. One that is gone
// (uploaded, then left in an open popup for over a day) is skipped rather
// than losing the text with it.
func noteFormImages(us *store.UserStore, r *http.Request) ([]string, error) {
	ids := []string{}
	owned, err := us.OwnedImages(r.Form["image_ids"])
	if err != nil {
		return nil, err
	}
	for _, id := range r.Form["image_ids"] {
		if owned[id] != nil {
			ids = append(ids, id)
			delete(owned, id)
		}
	}
	return ids, nil
}

func failNote(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, store.ErrTooManyImages) {
		http.Error(w, "too many images", http.StatusBadRequest)
		return
	}
	fail(w, r, err)
}

func (h *handler) createNote(w http.ResponseWriter, r *http.Request) {
	title, body, color := noteForm(r)
	us := h.userStore(r)
	images, err := noteFormImages(us, r)
	if err != nil {
		fail(w, r, err)
		return
	}
	if title == "" && strings.TrimSpace(body) == "" && len(images) == 0 {
		closeModal(w)
		w.WriteHeader(http.StatusNoContent) // nothing to save; htmx leaves the grid alone
		return
	}
	if _, err := us.CreateNoteWithImages(title, body, color, images); err != nil {
		failNote(w, r, err)
		return
	}
	closeModal(w)
	h.renderNotes(w, r)
}

func (h *handler) noteNew(w http.ResponseWriter, r *http.Request) {
	render(w, r, views.NoteDialog(nil))
}

func (h *handler) noteEdit(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		fail(w, r, err)
		return
	}
	n, err := h.userStore(r).Note(id)
	if err != nil {
		fail(w, r, err)
		return
	}
	render(w, r, views.NoteDialog(n))
}

func (h *handler) updateNote(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		fail(w, r, err)
		return
	}
	title, body, color := noteForm(r)
	us := h.userStore(r)
	images, err := noteFormImages(us, r)
	if err != nil {
		fail(w, r, err)
		return
	}
	if title == "" && strings.TrimSpace(body) == "" && len(images) == 0 {
		// Keep-style: emptying a note deletes it.
		err = us.DeleteNote(id)
	} else {
		_, err = us.UpdateNoteWithImages(id, title, body, color, &images)
	}
	if err != nil {
		failNote(w, r, err)
		return
	}
	closeModal(w)
	h.renderNotes(w, r)
}

func (h *handler) pinNote(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		fail(w, r, err)
		return
	}
	if _, err := h.userStore(r).TogglePin(id); err != nil {
		fail(w, r, err)
		return
	}
	h.renderNotes(w, r)
}

func (h *handler) deleteNote(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		fail(w, r, err)
		return
	}
	if err := h.userStore(r).DeleteNote(id); err != nil {
		fail(w, r, err)
		return
	}
	closeModal(w)
	h.renderNotes(w, r)
}
