package web

import (
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"goaler/internal/auth"
	"goaler/internal/store"
	"goaler/internal/vault"
)

// fastKDF keeps tests quick; production uses vault.DefaultParams.
var fastKDF = vault.Params{Memory: 64, Time: 1, Threads: 1}

func newTestServer(t *testing.T, opts ...Option) (*store.Store, http.Handler) {
	t.Helper()
	s, err := store.Open(filepath.Join(t.TempDir(), "web.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s, NewHandler(s, append([]Option{WithKDFParams(fastKDF)}, opts...)...)
}

// userStoreFor opens the data of the session behind a browser cookie, the
// way the gate does for a request.
func userStoreFor(t *testing.T, s *store.Store, c *http.Cookie) (*store.User, *store.UserStore) {
	t.Helper()
	u, dek, err := auth.New(s).SessionUser(c.Value)
	if err != nil {
		t.Fatalf("session for cookie: %v", err)
	}
	t.Cleanup(func() { vault.Zero(dek) })
	return u, s.ForUser(u.ID, u.Timezone, dek)
}

func signUpAndCookie(t *testing.T, h http.Handler, username, password string) *http.Cookie {
	t.Helper()
	form := url.Values{"username": {username}, "password": {password}, "timezone": {"UTC"}}
	req := httptest.NewRequest("POST", "/signup", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	// Sign-up shows the one-time recovery key instead of redirecting.
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `id="recovery-key"`) {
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
	_, us := userStoreFor(t, s, aliceCookie)
	d, err := us.Doc(1)
	if err != nil || strings.Contains(d.Content, "<script>") {
		t.Fatalf("unexpected doc content: %+v %v", d, err)
	}
}

func TestPasscodeGatePerUser(t *testing.T) {
	s, h := newTestServer(t)
	aliceCookie := signUpAndCookie(t, h, "alice", "alice-password-1")
	bobCookie := signUpAndCookie(t, h, "bob", "bob-password-123")

	alice, aliceStore := userStoreFor(t, s, aliceCookie)
	if err := auth.New(s).SetPIN(alice.ID, "1234"); err != nil {
		t.Fatal(err)
	}
	d, err := aliceStore.CreateDoc("Private", "<p>hidden</p>")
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
	_, us := userStoreFor(t, s, cookie)
	u, err := us.Profile()
	if err != nil || u.Email != "alice@example.com" || u.Timezone != "America/Sao_Paulo" {
		t.Fatalf("profile not saved: %+v %v", u, err)
	}
	if plain, _ := s.UserByUsername("alice"); plain.Email != "" {
		t.Fatal("email must only be readable with the key")
	}
}

func postForm(t *testing.T, h http.Handler, path string, form url.Values, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest("POST", path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for _, c := range cookies {
		req.AddCookie(c)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func cookieNamed(rec *httptest.ResponseRecorder, name string) *http.Cookie {
	for _, c := range rec.Result().Cookies() {
		if c.Name == name {
			return c
		}
	}
	return nil
}

func TestClientIPTrustProxy(t *testing.T) {
	cases := []struct {
		name    string
		trust   bool
		headers map[string][]string
		want    string
	}{
		{"no proxy ignores headers", false, map[string][]string{"X-Forwarded-For": {"6.6.6.6"}, "Cf-Connecting-Ip": {"7.7.7.7"}}, "192.0.2.1"},
		{"rightmost XFF hop", true, map[string][]string{"X-Forwarded-For": {"6.6.6.6, 203.0.113.9"}}, "203.0.113.9"},
		{"spoofed left entries ignored", true, map[string][]string{"X-Forwarded-For": {"1.1.1.1, 2.2.2.2,203.0.113.9 , "}}, "203.0.113.9"},
		{"multiple XFF lines", true, map[string][]string{"X-Forwarded-For": {"6.6.6.6", "203.0.113.9"}}, "203.0.113.9"},
		{"XFF wins over CF header", true, map[string][]string{"X-Forwarded-For": {"203.0.113.9"}, "Cf-Connecting-Ip": {"6.6.6.6"}}, "203.0.113.9"},
		{"CF header without XFF", true, map[string][]string{"Cf-Connecting-Ip": {"198.51.100.4"}}, "198.51.100.4"},
		{"IPv6 hop", true, map[string][]string{"X-Forwarded-For": {"2001:db8::1"}}, "2001:db8::1"},
		{"garbage falls back", true, map[string][]string{"X-Forwarded-For": {"not-an-ip"}}, "192.0.2.1"},
	}
	for _, tc := range cases {
		h := &handler{trustProxy: tc.trust}
		req := httptest.NewRequest("GET", "/", nil) // RemoteAddr 192.0.2.1:1234
		for k, vs := range tc.headers {
			for _, v := range vs {
				req.Header.Add(k, v)
			}
		}
		if got := h.clientIP(req); got != tc.want {
			t.Errorf("%s: clientIP = %q, want %q", tc.name, got, tc.want)
		}
	}
	h := &handler{}
	req := httptest.NewRequest("GET", "/", nil)
	req.RemoteAddr = "[2001:db8::2]:5555"
	if got := h.clientIP(req); got != "2001:db8::2" {
		t.Errorf("IPv6 RemoteAddr: %q", got)
	}
}

func TestSignupRateLimitPerIP(t *testing.T) {
	_, h := newTestServer(t)
	for i := range 5 {
		signUpAndCookie(t, h, fmt.Sprintf("user%d", i), "password-123")
	}
	rec := postForm(t, h, "/signup", url.Values{"username": {"user9"}, "password": {"password-123"}})
	if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") == "" {
		t.Fatalf("6th signup status=%d retry=%q", rec.Code, rec.Header().Get("Retry-After"))
	}
	if !strings.Contains(rec.Body.String(), "Too many accounts") {
		t.Fatal("429 should render a friendly error on the signup page")
	}
	// Another client IP is unaffected.
	req := httptest.NewRequest("POST", "/signup", strings.NewReader(url.Values{"username": {"user9"}, "password": {"password-123"}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.RemoteAddr = "198.51.100.7:4000"
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || cookieNamed(rec, sessionCookie) == nil {
		t.Fatalf("signup from other IP status=%d", rec.Code)
	}
}

func TestSecurityAndCacheHeaders(t *testing.T) {
	_, h := newTestServer(t)
	cookie := signUpAndCookie(t, h, "alice", "alice-password-1")

	for _, path := range []string{"/", "/docs", "/settings"} {
		req := httptest.NewRequest("GET", path, nil)
		req.AddCookie(cookie)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s status=%d", path, rec.Code)
		}
		if got := rec.Header().Get("Cache-Control"); got != "no-store" {
			t.Errorf("GET %s Cache-Control=%q, want no-store", path, got)
		}
		csp := rec.Header().Get("Content-Security-Policy")
		if !strings.Contains(csp, "script-src 'self'") || !strings.Contains(csp, "frame-ancestors 'none'") || strings.Contains(csp, "unsafe-eval") {
			t.Errorf("GET %s CSP=%q", path, csp)
		}
		body := rec.Body.String()
		if strings.Contains(body, "<script>") {
			t.Errorf("GET %s contains an inline <script> blocked by the CSP", path)
		}
		if strings.Contains(path, "docs") || path == "/" {
			if !strings.Contains(body, `"historyCacheSize":0`) {
				t.Errorf("GET %s missing htmx-config with historyCacheSize 0", path)
			}
		}
	}

	// Static assets stay cacheable; anonymous login page is CSP-protected too.
	req := httptest.NewRequest("GET", "/static/app.css", nil)
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Header().Get("Cache-Control") == "no-store" {
		t.Error("static assets should not be no-store")
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/login", nil))
	if rec.Header().Get("Content-Security-Policy") == "" || strings.Contains(rec.Body.String(), "<script>") {
		t.Error("login page must have a CSP and no inline scripts")
	}
	if !strings.Contains(rec.Body.String(), `src="/static/auth.js?v=`) {
		t.Error("login page should load versioned /static/auth.js")
	}
}

func TestDocRenderIsSanitized(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "web.db")
	s, err := store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	h := NewHandler(s, WithKDFParams(fastKDF))
	cookie := signUpAndCookie(t, h, "alice", "alice-password-1")
	u, us := userStoreFor(t, s, cookie)
	d, _ := us.CreateDoc("x", "<p>ok</p>")

	// Simulate content stored by an older build that did not sanitize on
	// write (encrypted, as an upgraded account would hold it).
	raw, err := sql.Open("sqlite", "file:"+dbPath+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	_, dek, _ := auth.New(s).SessionUser(cookie.Value)
	sealed, err := vault.SealString(dek, `<p>ok</p><img src=x onerror="alert(1)"><script>alert(2)</script>`,
		vault.FieldAAD(u.ID, "docs", "content", d.ID))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`UPDATE docs SET content=? WHERE id=?`, sealed, d.ID); err != nil {
		t.Fatal(err)
	}

	if stored, _ := us.Doc(d.ID); stored == nil || !strings.Contains(stored.Content, "onerror") {
		t.Fatal("test setup: raw unsanitized content was not stored")
	}

	req := httptest.NewRequest("GET", fmt.Sprintf("/docs/%d", d.ID), nil)
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	body := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.Contains(body, "<p>ok</p>") || strings.Contains(body, "onerror") || strings.Contains(body, "alert(2)") {
		t.Fatalf("stored HTML rendered unsanitized: status=%d", rec.Code)
	}
}

func TestBadDocURLRedirects(t *testing.T) {
	s, h := newTestServer(t)
	alice := signUpAndCookie(t, h, "alice", "alice-password-1")
	bob := signUpAndCookie(t, h, "bob", "bob-password-123")
	_, bobStore := userStoreFor(t, s, bob)
	bobDoc, _ := bobStore.CreateDoc("Bob only", "<p>b</p>")
	_ = bob

	for _, path := range []string{"/docs/abc", "/docs/99999", fmt.Sprintf("/docs/%d", bobDoc.ID)} {
		req := httptest.NewRequest("GET", path, nil)
		req.AddCookie(alice)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/docs" {
			t.Errorf("GET %s = %d loc=%q, want 303 /docs", path, rec.Code, rec.Header().Get("Location"))
		}
	}
}

func TestCrossSitePOSTRejected(t *testing.T) {
	_, h := newTestServer(t)
	cookie := signUpAndCookie(t, h, "alice", "alice-password-1")
	req := httptest.NewRequest("POST", "/goals", strings.NewReader("title=x&kind=once&points=1"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	req.Header.Set("Origin", "https://evil.example")
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("cross-site POST status=%d, want 403", rec.Code)
	}
}

func TestPasswordChangeRotatesSessionAndRateLimits(t *testing.T) {
	s, h := newTestServer(t)
	cookie := signUpAndCookie(t, h, "alice", "alice-password-1")
	other := postForm(t, h, "/login", url.Values{"username": {"alice"}, "password": {"alice-password-1"}})
	otherCookie := cookieNamed(other, sessionCookie)
	if otherCookie == nil {
		t.Fatal("second login gave no cookie")
	}

	rec := postForm(t, h, "/settings/password", url.Values{
		"current_password": {"alice-password-1"}, "new_password": {"brand-new-pass"}, "confirm_password": {"brand-new-pass"},
	}, cookie)
	if rec.Code != http.StatusOK {
		t.Fatalf("change password status=%d", rec.Code)
	}
	rotated := cookieNamed(rec, sessionCookie)
	if rotated == nil || rotated.Value == "" || rotated.Value == cookie.Value {
		t.Fatalf("expected a rotated session cookie, got %+v", rotated)
	}
	for _, c := range []*http.Cookie{cookie, otherCookie} {
		req := httptest.NewRequest("GET", "/settings", nil)
		req.AddCookie(c)
		r := httptest.NewRecorder()
		h.ServeHTTP(r, req)
		if r.Code != http.StatusSeeOther {
			t.Fatalf("old session still valid after password change: %d", r.Code)
		}
	}
	if u, err := s.UserByUsername("alice"); err != nil || u == nil {
		t.Fatal(err)
	}

	// Wrong current passwords are throttled: 5th miss -> 429 + Retry-After.
	var last *httptest.ResponseRecorder
	for range 5 {
		last = postForm(t, h, "/settings/password", url.Values{
			"current_password": {"wrong-wrong"}, "new_password": {"another-pass-1"}, "confirm_password": {"another-pass-1"},
		}, rotated)
	}
	if last.Code != http.StatusTooManyRequests || last.Header().Get("Retry-After") == "" {
		t.Fatalf("5th wrong current password: status=%d retry=%q", last.Code, last.Header().Get("Retry-After"))
	}
	if !strings.Contains(last.Body.String(), "Too many incorrect passwords") {
		t.Fatal("429 should render Settings with an error")
	}
	rec = postForm(t, h, "/settings/password", url.Values{
		"current_password": {"brand-new-pass"}, "new_password": {"another-pass-1"}, "confirm_password": {"another-pass-1"},
	}, rotated)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("correct password during lockout status=%d, want 429", rec.Code)
	}
}

func TestLoginRevokesPreviousSession(t *testing.T) {
	_, h := newTestServer(t)
	old := signUpAndCookie(t, h, "alice", "alice-password-1")
	rec := postForm(t, h, "/login", url.Values{"username": {"alice"}, "password": {"alice-password-1"}}, old)
	if rec.Code != http.StatusSeeOther || cookieNamed(rec, sessionCookie) == nil {
		t.Fatalf("login status=%d", rec.Code)
	}
	req := httptest.NewRequest("GET", "/settings", nil)
	req.AddCookie(old)
	r := httptest.NewRecorder()
	h.ServeHTTP(r, req)
	if r.Code != http.StatusSeeOther {
		t.Fatalf("pre-login session should be revoked, got %d", r.Code)
	}
}

func TestHideDoneRecurringAndOnceClearSettings(t *testing.T) {
	s, h := newTestServer(t)
	cookie := signUpAndCookie(t, h, "alice", "alice-password-1")

	// Create once, daily, and weekly goals, then complete all three.
	postForm(t, h, "/goals", url.Values{"title": {"Ship once"}, "kind": {"once"}, "points": {"50"}}, cookie)
	postForm(t, h, "/goals", url.Values{"title": {"Daily walk"}, "kind": {"daily"}, "points": {"10"}}, cookie)
	postForm(t, h, "/goals", url.Values{"title": {"Weekly sync"}, "kind": {"weekly"}, "points": {"20"}}, cookie)

	u, err := s.UserByUsername("alice")
	if err != nil {
		t.Fatal(err)
	}
	// Complete all three via HTTP toggle.
	for _, id := range []string{"1", "2", "3"} {
		rec := postForm(t, h, "/goals/"+id+"/toggle", url.Values{}, cookie)
		if rec.Code != http.StatusOK {
			t.Fatalf("toggle %s status=%d", id, rec.Code)
		}
	}

	// Initially all three appear and the Hide recurring button is shown.
	req := httptest.NewRequest("GET", "/goals/list", nil)
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	body := rec.Body.String()
	for _, want := range []string{"Ship once", "Daily walk", "Weekly sync", "Hide recurring"} {
		if !strings.Contains(body, want) {
			t.Fatalf("initial list missing %q:\n%s", want, body)
		}
	}

	// Toggle hide-recurring ON: hides daily & weekly, keeps completed once goal!
	rec = postForm(t, h, "/goals/hide-recurring", url.Values{}, cookie)
	if rec.Code != http.StatusOK {
		t.Fatalf("hide-recurring status=%d", rec.Code)
	}
	body = rec.Body.String()
	if !strings.Contains(body, "Ship once") {
		t.Fatalf("completed once goal should stay visible when recurring are hidden:\n%s", body)
	}
	if strings.Contains(body, "Daily walk") || strings.Contains(body, "Weekly sync") {
		t.Fatalf("completed daily/weekly goals should be hidden:\n%s", body)
	}
	if !strings.Contains(body, "Show recurring (2)") {
		t.Fatalf("expected Show recurring (2) button:\n%s", body)
	}

	// Toggle hide-recurring OFF: shows all three again.
	rec = postForm(t, h, "/goals/hide-recurring", url.Values{}, cookie)
	if rec.Code != http.StatusOK {
		t.Fatalf("unhide status=%d", rec.Code)
	}
	body = rec.Body.String()
	for _, want := range []string{"Ship once", "Daily walk", "Weekly sync", "Hide recurring"} {
		if !strings.Contains(body, want) {
			t.Fatalf("unhidden list missing %q:\n%s", want, body)
		}
	}

	// Settings: update once_clear via /settings/profile and reject invalid values.
	rec = postForm(t, h, "/settings/profile", url.Values{
		"email": {""}, "timezone": {"UTC"}, "once_clear": {"7d"},
	}, cookie)
	if rec.Code != http.StatusOK {
		t.Fatalf("save once_clear status=%d", rec.Code)
	}
	if oc, err := s.OnceClear(u.ID); err != nil || oc != store.OnceClear7Days {
		t.Fatalf("OnceClear = %q, %v; want 7d", oc, err)
	}
	rec = postForm(t, h, "/settings/profile", url.Values{
		"email": {""}, "timezone": {"UTC"}, "once_clear": {"bogus"},
	}, cookie)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid once_clear status=%d, want 400", rec.Code)
	}
}
