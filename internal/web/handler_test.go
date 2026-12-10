package web

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"goaler/internal/auth"
	"goaler/internal/store"
)

func newTestServer(t *testing.T, opts ...Option) (*store.Store, http.Handler) {
	t.Helper()
	s, err := store.Open(filepath.Join(t.TempDir(), "web.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s, NewHandler(s, opts...)
}

func signUpAndCookie(t *testing.T, h http.Handler, username, password string) *http.Cookie {
	t.Helper()
	form := url.Values{"username": {username}, "password": {password}, "timezone": {"UTC"}}
	req := httptest.NewRequest("POST", "/signup", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("signup %s status=%d body=%s", username, rec.Code, rec.Body.String())
	}
	for _, c := range rec.Result().Cookies() {
		if c.Name == sessionCookie && c.Value != "" {
			return c
		}
	}
	t.Fatalf("signup %s did not return session cookie", username)
	return nil
}

func TestHomepageAndSEO(t *testing.T) {
	_, h := newTestServer(t, WithPublicURL("https://goaler.bulgaaw.com"), WithAllowSignup(false))

	// Anonymous GET / renders the homepage with SEO tags.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET / status=%d", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "Goals that pay points") || !strings.Contains(body, `rel="canonical"`) {
		t.Fatal("GET / missing homepage content or canonical link")
	}
	if !strings.Contains(body, "application/ld+json") {
		t.Fatal("GET / missing JSON-LD")
	}

	// Anonymous HEAD / also succeeds (health monitors / SEO crawlers).
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("HEAD", "/", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("HEAD / status=%d", rec.Code)
	}

	// Desktop anonymous GET / redirects straight to /login.
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("X-Goaler-Desktop", "1")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/login" {
		t.Fatalf("desktop GET / = %d loc=%q", rec.Code, rec.Header().Get("Location"))
	}

	// Closed signup rejects POST /signup.
	form := url.Values{"username": {"newbie"}, "password": {"password123"}}
	req = httptest.NewRequest("POST", "/signup", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("closed signup status=%d, want 403", rec.Code)
	}

	// SEO routes.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/robots.txt", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "https://goaler.bulgaaw.com/sitemap.xml") {
		t.Fatalf("robots.txt unexpected: %d %q", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/sitemap.xml", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "https://goaler.bulgaaw.com/") {
		t.Fatalf("sitemap.xml unexpected: %d %q", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/healthz", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("healthz status=%d", rec.Code)
	}
}

func TestDocsAndMultiUserFlow(t *testing.T) {
	s, h := newTestServer(t)
	aliceCookie := signUpAndCookie(t, h, "alice", "alice-password-1")
	bobCookie := signUpAndCookie(t, h, "bob", "bob-password-123")

	// Signed-in GET / renders the app with Todo | Notes tabs.
	req := httptest.NewRequest("GET", "/", nil)
	req.AddCookie(aliceCookie)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `href="/docs"`) {
		t.Fatalf("signed-in GET / status=%d", rec.Code)
	}

	// Alice creates a doc.
	form := url.Values{"title": {"Alice Secret Plan"}, "content": {"<h1>PLAN</h1><script>x()</script>"}}
	req = httptest.NewRequest("POST", "/docs", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(aliceCookie)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Header().Get("HX-Push-Url") != "/docs/1" {
		t.Fatalf("POST /docs status=%d push=%q", rec.Code, rec.Header().Get("HX-Push-Url"))
	}

	// Bob must get 404 trying to read or export Alice's doc.
	req = httptest.NewRequest("GET", "/docs/1/editor", nil)
	req.AddCookie(bobCookie)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("bob reading alice doc got %d, want 404", rec.Code)
	}

	req = httptest.NewRequest("GET", "/docs/1/export.md", nil)
	req.AddCookie(bobCookie)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("bob exporting alice doc got %d, want 404", rec.Code)
	}

	// Alice exports her own doc cleanly.
	req = httptest.NewRequest("GET", "/docs/1/export.md", nil)
	req.AddCookie(aliceCookie)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "# Alice Secret Plan") {
		t.Fatalf("alice export status=%d body=%q", rec.Code, rec.Body.String())
	}

	// Verify script tag was sanitized.
	u, _ := s.UserByUsername("alice")
	d, err := s.ForUser(u.ID, u.Timezone).Doc(1)
	if err != nil || strings.Contains(d.Content, "<script>") {
		t.Fatalf("unexpected doc content: %+v %v", d, err)
	}
}

func TestPasscodeGatePerUser(t *testing.T) {
	s, h := newTestServer(t)
	aliceCookie := signUpAndCookie(t, h, "alice", "alice-password-1")
	bobCookie := signUpAndCookie(t, h, "bob", "bob-password-123")

	alice, _ := s.UserByUsername("alice")
	if err := auth.New(s).SetPIN(alice.ID, "1234"); err != nil {
		t.Fatal(err)
	}
	d, err := s.ForUser(alice.ID, alice.Timezone).CreateDoc("Private", "<p>hidden</p>")
	if err != nil {
		t.Fatal(err)
	}

	// Alice without PIN cookie is gated by the passcode screen.
	req := httptest.NewRequest("GET", fmt.Sprintf("/docs/%d", d.ID), nil)
	req.AddCookie(aliceCookie)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if strings.Contains(rec.Body.String(), "Private") || !strings.Contains(rec.Body.String(), "Enter Passcode") {
		t.Fatalf("expected lock screen for alice on /docs/%d", d.ID)
	}

	// Bob (no PIN enabled) is not blocked by Alice's PIN.
	req = httptest.NewRequest("GET", "/docs", nil)
	req.AddCookie(bobCookie)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "Enter Passcode") {
		t.Fatalf("bob should not see lock screen, status=%d", rec.Code)
	}

	// Alice unlocks with her PIN and gets an in-memory PIN cookie.
	form := url.Values{"pin": {"1234"}}
	req = httptest.NewRequest("POST", "/lock", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(aliceCookie)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("POST /lock status=%d", rec.Code)
	}
	var pinC *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == pinCookie {
			pinC = c
		}
	}
	if pinC == nil || pinC.MaxAge != 0 {
		t.Fatalf("expected session-only PIN cookie, got %+v", pinC)
	}

	// Now Alice sees her doc.
	req = httptest.NewRequest("GET", fmt.Sprintf("/docs/%d", d.ID), nil)
	req.AddCookie(aliceCookie)
	req.AddCookie(pinC)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Private") {
		t.Fatalf("unlocked alice could not read doc: status=%d", rec.Code)
	}
}

func TestFoldersAndProfileSettings(t *testing.T) {
	s, h := newTestServer(t)
	cookie := signUpAndCookie(t, h, "alice", "alice-password-1")

	// Create folder & nested folder.
	form := url.Values{"name": {"Projects"}}
	req := httptest.NewRequest("POST", "/folders", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Projects") {
		t.Fatalf("POST /folders status=%d", rec.Code)
	}

	// Update optional email & timezone in settings.
	form = url.Values{"email": {"alice@example.com"}, "timezone": {"America/Sao_Paulo"}}
	req = httptest.NewRequest("POST", "/settings/profile", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(cookie)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Account settings saved") {
		t.Fatalf("POST /settings/profile status=%d", rec.Code)
	}
	u, _ := s.UserByUsername("alice")
	if u.Email != "alice@example.com" || u.Timezone != "America/Sao_Paulo" {
		t.Fatalf("profile not saved: %+v", u)
	}
}
