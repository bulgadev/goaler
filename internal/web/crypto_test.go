package web

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"golang.org/x/crypto/bcrypt"

	"goaler/internal/store"
	"goaler/internal/vault"
)

var recoveryKeyRe = regexp.MustCompile(`id="recovery-key"[^>]*>([^<]+)<`)

// shownRecoveryKey extracts the one-time key from a recovery-key page and
// checks the page is never cached.
func shownRecoveryKey(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	m := recoveryKeyRe.FindStringSubmatch(rec.Body.String())
	if rec.Code != http.StatusOK || m == nil {
		t.Fatalf("no recovery key shown: status=%d body=%s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("recovery key page cacheable: %q", rec.Header().Get("Cache-Control"))
	}
	if _, err := vault.ParseRecoveryKey(m[1]); err != nil {
		t.Fatalf("shown key %q: %v", m[1], err)
	}
	return m[1]
}

func get(t *testing.T, h http.Handler, path string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest("GET", path, nil)
	for _, c := range cookies {
		req.AddCookie(c)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func signUpWithKey(t *testing.T, h http.Handler, username, password string) (*http.Cookie, string) {
	t.Helper()
	rec := postForm(t, h, "/signup", url.Values{"username": {username}, "password": {password}, "email": {username + "@example.com"}})
	key := shownRecoveryKey(t, rec)
	c := cookieNamed(rec, sessionCookie)
	if c == nil {
		t.Fatal("signup set no session cookie")
	}
	return c, key
}

// rawDB opens a second connection to inspect what is actually on disk.
func rawDB(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

// assertNotOnDisk checks no text column of the content tables holds secret.
func assertNotOnDisk(t *testing.T, db *sql.DB, secrets ...string) {
	t.Helper()
	for _, q := range []string{
		`SELECT email FROM users`, `SELECT title FROM goals`, `SELECT title || body FROM notes`,
		`SELECT name FROM folders`, `SELECT title || content FROM docs`,
		`SELECT password_hash || wrapped_dek_pw || wrapped_dek_recovery FROM users`,
		`SELECT token_hash || wrapped_dek FROM sessions`,
	} {
		rows, err := db.Query(q)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var v string
			_ = rows.Scan(&v)
			for _, sec := range secrets {
				if strings.Contains(v, sec) {
					t.Errorf("%s: found %q on disk", q, sec)
				}
			}
		}
		rows.Close()
	}
}

func newServerAt(t *testing.T, path string, opts ...Option) (*store.Store, http.Handler) {
	t.Helper()
	s, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s, NewHandler(s, append([]Option{WithKDFParams(fastKDF)}, opts...)...)
}

func TestSignupShowsRecoveryKeyAndEncryptsData(t *testing.T) {
	path := filepath.Join(t.TempDir(), "web.db")
	_, h := newServerAt(t, path)
	cookie, key := signUpWithKey(t, h, "alice", "alice-password-1")

	if rec := postForm(t, h, "/goals", url.Values{"title": {"Secret ambition"}, "kind": {"once"}, "points": {"10"}}, cookie); rec.Code != http.StatusOK {
		t.Fatalf("create goal = %d", rec.Code)
	}
	if rec := postForm(t, h, "/notes", url.Values{"title": {"Private note"}, "body": {"Hidden body"}}, cookie); rec.Code != http.StatusOK {
		t.Fatalf("create note = %d", rec.Code)
	}
	if rec := postForm(t, h, "/folders", url.Values{"name": {"Hidden folder"}}, cookie); rec.Code != http.StatusOK {
		t.Fatalf("create folder = %d", rec.Code)
	}
	if rec := postForm(t, h, "/docs", url.Values{"title": {"Doc title"}, "content": {"<p>Doc body</p>"}}, cookie); rec.Code != http.StatusOK {
		t.Fatalf("create doc = %d", rec.Code)
	}
	home := get(t, h, "/", cookie)
	if !strings.Contains(home.Body.String(), "Secret ambition") || !strings.Contains(home.Body.String(), "Hidden body") {
		t.Fatal("encrypted data does not render back")
	}
	if strings.Contains(home.Body.String(), key) {
		t.Fatal("recovery key must only appear on its one-time page")
	}
	if !strings.Contains(get(t, h, "/settings", cookie).Body.String(), "alice@example.com") {
		t.Fatal("settings should show the decrypted email")
	}
	assertNotOnDisk(t, rawDB(t, path), key, strings.ReplaceAll(key, "-", ""), "alice@example.com",
		"Secret ambition", "Private note", "Hidden body", "Hidden folder", "Doc title", "Doc body", "alice-password-1", cookie.Value)
}

func TestLoginLinksToRecovery(t *testing.T) {
	_, h := newTestServer(t)
	if !strings.Contains(get(t, h, "/login").Body.String(), `href="/recover"`) {
		t.Fatal("login page should link to /recover")
	}
	rec := get(t, h, "/recover")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `name="recovery_key"`) {
		t.Fatalf("GET /recover = %d", rec.Code)
	}
	cookie, _ := signUpWithKey(t, h, "alice", "alice-password-1")
	if rec := get(t, h, "/recover", cookie); rec.Code != http.StatusSeeOther {
		t.Fatalf("signed-in GET /recover = %d, want redirect", rec.Code)
	}
}

func TestRecoverWithKeyWeb(t *testing.T) {
	path := filepath.Join(t.TempDir(), "web.db")
	_, h := newServerAt(t, path)
	cookie, key := signUpWithKey(t, h, "alice", "alice-password-1")
	postForm(t, h, "/goals", url.Values{"title": {"Survives recovery"}, "kind": {"once"}}, cookie)

	_, wrongKey, _ := vault.NewRecoveryKey()
	form := func(k, pw, confirm string) url.Values {
		return url.Values{"username": {"alice"}, "recovery_key": {k}, "new_password": {pw}, "confirm_password": {confirm}}
	}
	for _, tc := range []struct {
		name   string
		in     url.Values
		status int
		msg    string
	}{
		{"mismatch", form(key, "new-password-1", "other-password"), 400, "did not match"},
		{"typo", form("ABCD-EFGH", "new-password-1", "new-password-1"), 400, "mistyped"},
		{"short", form(key, "short", "short"), 400, "8 to 72"},
		{"wrong key", form(wrongKey, "new-password-1", "new-password-1"), 401, "Invalid username or recovery key"},
	} {
		rec := postForm(t, h, "/recover", tc.in)
		if rec.Code != tc.status || !strings.Contains(rec.Body.String(), tc.msg) {
			t.Errorf("%s: status=%d", tc.name, rec.Code)
		}
		if strings.Contains(rec.Body.String(), key) || strings.Contains(rec.Body.String(), wrongKey) {
			t.Errorf("%s: recovery key echoed back", tc.name)
		}
	}

	rec := postForm(t, h, "/recover", form(strings.ToLower(key), "recovered-pass-1", "recovered-pass-1"))
	newKey := shownRecoveryKey(t, rec)
	if newKey == key || !strings.Contains(rec.Body.String(), "no longer works") {
		t.Fatal("recovery should show a rotated key")
	}
	newCookie := cookieNamed(rec, sessionCookie)
	if newCookie == nil {
		t.Fatal("recovery set no session cookie")
	}
	if r := get(t, h, "/settings", cookie); r.Code != http.StatusSeeOther {
		t.Fatalf("pre-recovery session still valid: %d", r.Code)
	}
	if r := get(t, h, "/", newCookie); !strings.Contains(r.Body.String(), "Survives recovery") {
		t.Fatal("data lost across recovery")
	}
	if r := postForm(t, h, "/login", url.Values{"username": {"alice"}, "password": {"alice-password-1"}}); r.Code != http.StatusUnauthorized {
		t.Fatalf("old password = %d", r.Code)
	}
	if r := postForm(t, h, "/login", url.Values{"username": {"alice"}, "password": {"recovered-pass-1"}}); r.Code != http.StatusSeeOther {
		t.Fatalf("new password = %d", r.Code)
	}
	if r := postForm(t, h, "/recover", form(key, "x-password-1", "x-password-1")); r.Code != http.StatusUnauthorized {
		t.Fatalf("used key = %d", r.Code)
	}
	assertNotOnDisk(t, rawDB(t, path), newKey, "recovered-pass-1")

	// Rate limited like login: the 5th wrong key from one IP locks it out.
	var last *httptest.ResponseRecorder
	for range 5 {
		last = postForm(t, h, "/recover", form(wrongKey, "new-password-1", "new-password-1"))
	}
	if last.Code != http.StatusTooManyRequests || last.Header().Get("Retry-After") == "" {
		t.Fatalf("recovery throttle: status=%d", last.Code)
	}
	if r := postForm(t, h, "/recover", form(newKey, "new-password-1", "new-password-1")); r.Code != http.StatusTooManyRequests {
		t.Fatalf("right key during lockout = %d", r.Code)
	}
}

func TestSettingsRegenerateRecoveryKey(t *testing.T) {
	_, h := newTestServer(t)
	cookie, key := signUpWithKey(t, h, "alice", "alice-password-1")
	page := get(t, h, "/settings", cookie).Body.String()
	if !strings.Contains(page, `action="/settings/recovery-key"`) {
		t.Fatal("settings is missing the recovery key card")
	}
	if r := postForm(t, h, "/settings/recovery-key", url.Values{"current_password": {"wrong-pass"}}, cookie); r.Code != http.StatusUnauthorized {
		t.Fatalf("wrong password = %d", r.Code)
	}
	rec := postForm(t, h, "/settings/recovery-key", url.Values{"current_password": {"alice-password-1"}}, cookie)
	newKey := shownRecoveryKey(t, rec)
	if newKey == key || !strings.Contains(rec.Body.String(), `name="next" value="/settings"`) {
		t.Fatal("regenerated page should show a new key and return to settings")
	}
	if r := get(t, h, "/settings", cookie); r.Code != http.StatusOK {
		t.Fatal("regenerating must keep the session")
	}
	form := url.Values{"username": {"alice"}, "new_password": {"next-password-1"}, "confirm_password": {"next-password-1"}}
	form.Set("recovery_key", key)
	if r := postForm(t, h, "/recover", form); r.Code != http.StatusUnauthorized {
		t.Fatalf("old key after regeneration = %d", r.Code)
	}
	form.Set("recovery_key", newKey)
	if r := postForm(t, h, "/recover", form); r.Code != http.StatusOK {
		t.Fatalf("new key = %d", r.Code)
	}
}

func TestPasswordChangeKeepsEncryptedData(t *testing.T) {
	_, h := newTestServer(t)
	cookie, _ := signUpWithKey(t, h, "alice", "alice-password-1")
	postForm(t, h, "/notes", url.Values{"title": {"Keep"}, "body": {"still readable"}}, cookie)
	rec := postForm(t, h, "/settings/password", url.Values{
		"current_password": {"alice-password-1"}, "new_password": {"brand-new-pass"}, "confirm_password": {"brand-new-pass"},
	}, cookie)
	rotated := cookieNamed(rec, sessionCookie)
	if rec.Code != http.StatusOK || rotated == nil {
		t.Fatalf("change password = %d", rec.Code)
	}
	if r := get(t, h, "/", rotated); !strings.Contains(r.Body.String(), "still readable") {
		t.Fatal("note unreadable after password change")
	}
}

// legacyServer is a server over a database written by the pre-encryption
// release: bcrypt hash, plaintext rows and an old-style session.
func legacyServer(t *testing.T) (string, http.Handler) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "legacy.db")
	s, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	hash, _ := bcrypt.GenerateFromPassword([]byte("legacy-password"), bcrypt.MinCost)
	db := rawDB(t, path)
	if _, err := db.Exec(`
	INSERT INTO users(id, username, email, password_hash, timezone, created_at) VALUES (1, 'legacy', 'legacy@example.com', ?, 'UTC', 1);
	INSERT INTO goals(user_id, title, kind, points, created_at) VALUES (1, 'Old plaintext goal', 'once', 10, 1);
	INSERT INTO notes(user_id, title, body, color, created_at, updated_at) VALUES (1, 'Old note', 'old body', 'default', 1, 1);
	INSERT INTO docs(user_id, title, content, created_at, updated_at) VALUES (1, 'Old doc', '<p>old content</p>', 1, 1);
	INSERT INTO sessions(token_hash, user_id, kind, expires_at, created_at) VALUES ('legacy-session', 1, 'app', 9999999999, 1);
	`, string(hash)); err != nil {
		t.Fatal(err)
	}
	_, h := newServerAt(t, path)
	return path, h
}

func TestLegacyLoginUpgradesAndShowsRecoveryKey(t *testing.T) {
	path, h := legacyServer(t)
	// The old session row has no wrapped key: rejected, user must sign in.
	if r := get(t, h, "/settings", &http.Cookie{Name: sessionCookie, Value: "legacy-session"}); r.Code != http.StatusSeeOther {
		t.Fatalf("legacy cookie = %d", r.Code)
	}
	rec := postForm(t, h, "/login", url.Values{"username": {"legacy"}, "password": {"legacy-password"}})
	key := shownRecoveryKey(t, rec)
	if !strings.Contains(rec.Body.String(), "now encrypted") {
		t.Fatal("upgrade page should explain the change")
	}
	cookie := cookieNamed(rec, sessionCookie)
	if r := get(t, h, "/", cookie); !strings.Contains(r.Body.String(), "Old plaintext goal") || !strings.Contains(r.Body.String(), "old body") {
		t.Fatal("legacy data unreadable after upgrade")
	}
	if r := get(t, h, "/docs", cookie); !strings.Contains(r.Body.String(), "old content") {
		t.Fatal("legacy doc unreadable after upgrade")
	}
	assertNotOnDisk(t, rawDB(t, path), "legacy@example.com", "Old plaintext goal", "Old note", "old body", "Old doc", "old content", key)
	// Second login: ordinary redirect, no new key.
	if r := postForm(t, h, "/login", url.Values{"username": {"legacy"}, "password": {"legacy-password"}}); r.Code != http.StatusSeeOther {
		t.Fatalf("second login = %d", r.Code)
	}
}

func TestAPIRecoveryKeyFlows(t *testing.T) {
	path := filepath.Join(t.TempDir(), "web.db")
	_, h := newServerAt(t, path)
	anon := &apiClient{t: t, h: h}

	var sess apiSession
	anon.json("POST", "/signup", map[string]string{"username": "alice", "password": "password123", "email": "a@example.com"}, http.StatusCreated, &sess)
	if _, err := vault.ParseRecoveryKey(sess.RecoveryKey); err != nil || sess.User.Email != "a@example.com" {
		t.Fatalf("signup recovery_key %q: %v", sess.RecoveryKey, err)
	}
	c := &apiClient{t: t, h: h, token: sess.Token}
	c.json("POST", "/goals", map[string]any{"title": "API goal", "kind": "daily"}, http.StatusCreated, nil)

	var login map[string]any
	anon.json("POST", "/login", map[string]string{"username": "alice", "password": "password123"}, http.StatusOK, &login)
	if _, ok := login["recovery_key"]; ok {
		t.Fatal("ordinary login must not return a recovery key")
	}

	// Regenerate.
	c.json("POST", "/me/recovery-key", map[string]string{"current_password": "wrong-one"}, http.StatusForbidden, nil)
	var regen map[string]string
	c.json("POST", "/me/recovery-key", map[string]string{"current_password": "password123"}, http.StatusOK, &regen)
	if regen["recovery_key"] == "" || regen["recovery_key"] == sess.RecoveryKey {
		t.Fatalf("regenerated = %+v", regen)
	}

	// Recover.
	_, wrongKey, _ := vault.NewRecoveryKey()
	anon.json("POST", "/recover", map[string]string{"username": "alice", "recovery_key": sess.RecoveryKey, "new_password": "new-password-1"}, http.StatusUnauthorized, nil)
	anon.json("POST", "/recover", map[string]string{"username": "alice", "recovery_key": "nope", "new_password": "new-password-1"}, http.StatusBadRequest, nil)
	anon.json("POST", "/recover", map[string]string{"username": "alice", "recovery_key": regen["recovery_key"], "new_password": "short"}, http.StatusBadRequest, nil)
	var rec apiSession
	anon.json("POST", "/recover", map[string]string{"username": "alice", "recovery_key": regen["recovery_key"], "new_password": "new-password-1"}, http.StatusOK, &rec)
	if rec.Token == "" || rec.RecoveryKey == "" || rec.RecoveryKey == regen["recovery_key"] {
		t.Fatalf("recover = %+v", rec)
	}
	c.json("GET", "/me", nil, http.StatusUnauthorized, nil) // revoked
	c.token = rec.Token
	var today struct {
		Goals []apiGoal `json:"goals"`
	}
	c.json("GET", "/today", nil, http.StatusOK, &today)
	if len(today.Goals) != 1 || today.Goals[0].Title != "API goal" {
		t.Fatalf("data after API recovery = %+v", today)
	}
	for range 5 {
		anon.do("POST", "/recover", map[string]string{"username": "alice", "recovery_key": wrongKey, "new_password": "new-password-1"})
	}
	if r := anon.do("POST", "/recover", map[string]string{"username": "alice", "recovery_key": rec.RecoveryKey, "new_password": "new-password-1"}); r.Code != http.StatusTooManyRequests || r.Header().Get("Retry-After") == "" {
		t.Fatalf("API recovery throttle = %d", r.Code)
	}
	assertNotOnDisk(t, rawDB(t, path), "a@example.com", "API goal", rec.RecoveryKey, regen["recovery_key"])
}

func TestAPILegacyLoginReturnsRecoveryKey(t *testing.T) {
	path, h := legacyServer(t)
	anon := &apiClient{t: t, h: h}
	(&apiClient{t: t, h: h, token: "legacy-session"}).json("GET", "/me", nil, http.StatusUnauthorized, nil)
	var sess apiSession
	anon.json("POST", "/login", map[string]string{"username": "legacy", "password": "legacy-password"}, http.StatusOK, &sess)
	if sess.RecoveryKey == "" || sess.User.Email != "legacy@example.com" {
		t.Fatalf("legacy API login = %+v", sess)
	}
	c := &apiClient{t: t, h: h, token: sess.Token}
	var today struct {
		Notes []apiNote `json:"notes"`
	}
	c.json("GET", "/today", nil, http.StatusOK, &today)
	if len(today.Notes) != 1 || today.Notes[0].Body != "old body" {
		t.Fatalf("legacy notes via API = %+v", today)
	}
	var updated apiUser
	c.json("PATCH", "/me", map[string]string{"email": "moved@example.com"}, http.StatusOK, &updated)
	if updated.Email != "moved@example.com" {
		t.Fatalf("PATCH /me = %+v", updated)
	}
	assertNotOnDisk(t, rawDB(t, path), "moved@example.com", "legacy@example.com", "old body", sess.RecoveryKey)
}

// The idempotency cache keeps created-item responses for a day; it must hold
// them only as ciphertext under the user's DEK.
func TestIdempotencyCacheHoldsOnlyCiphertext(t *testing.T) {
	h := &handler{idem: newIdemCache()}
	dek, _ := vault.NewKey()
	other, _ := vault.NewKey()
	create := h.idempotent(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusCreated, map[string]string{"title": "Top secret goal"})
	})
	call := func(key []byte) *httptest.ResponseRecorder {
		req := withUser(httptest.NewRequest("POST", "/api/v1/goals", nil), &store.User{ID: 7}, key)
		req.Header.Set("Idempotency-Key", "k-1")
		rec := httptest.NewRecorder()
		create(rec, req)
		return rec
	}
	if r := call(dek); r.Code != http.StatusCreated {
		t.Fatalf("create = %d", r.Code)
	}
	for _, e := range h.idem.entries {
		if !vault.IsEncrypted(e.sealed) || strings.Contains(e.sealed, "Top secret") {
			t.Fatalf("cached body not sealed: %q", e.sealed)
		}
	}
	if r := call(dek); r.Code != http.StatusCreated || r.Header().Get("Idempotent-Replayed") != "true" ||
		!strings.Contains(r.Body.String(), "Top secret goal") {
		t.Fatalf("replay = %d %q", r.Code, r.Body.String())
	}
	if r := call(other); r.Code != http.StatusConflict || strings.Contains(r.Body.String(), "Top secret") {
		t.Fatalf("replay with another key = %d %q", r.Code, r.Body.String())
	}
	// A DEK zeroed while still referenced fails closed: no replay, and
	// nothing gets cached under the all-zero key.
	zeroed := make([]byte, vault.KeySize)
	if r := call(zeroed); r.Code != http.StatusConflict || strings.Contains(r.Body.String(), "Top secret") {
		t.Fatalf("replay with zeroed key = %d %q", r.Code, r.Body.String())
	}
	req := withUser(httptest.NewRequest("POST", "/api/v1/goals", nil), &store.User{ID: 7}, zeroed)
	req.Header.Set("Idempotency-Key", "k-2")
	create(httptest.NewRecorder(), req)
	for k := range h.idem.entries {
		if strings.HasSuffix(k, " k-2") {
			t.Fatal("response cached under a zeroed key")
		}
	}
}

var ackKeyIDRe = regexp.MustCompile(`name="key_id" value="([0-9a-f]+)"`)

// shownKeyID returns the acknowledgement ID on a one-time recovery-key page.
func shownKeyID(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	body := rec.Body.String()
	m := ackKeyIDRe.FindStringSubmatch(body)
	if m == nil || !strings.Contains(body, `method="post" action="/recovery-key/ack"`) {
		t.Fatalf("recovery-key page has no acknowledgement form: %s", body)
	}
	return m[1]
}

func hasKeyBanner(t *testing.T, h http.Handler, path string, c *http.Cookie) bool {
	t.Helper()
	r := get(t, h, path, c)
	if r.Code != http.StatusOK {
		t.Fatalf("GET %s = %d", path, r.Code)
	}
	return strings.Contains(r.Body.String(), `class="key-banner"`)
}

func TestRecoveryKeyAckAndBanner(t *testing.T) {
	_, h := newTestServer(t)
	rec := postForm(t, h, "/signup", url.Values{"username": {"alice"}, "password": {"alice-password-1"}})
	shownRecoveryKey(t, rec)
	keyID := shownKeyID(t, rec)
	cookie := cookieNamed(rec, sessionCookie)

	// Closed the tab without confirming: every signed-in page warns.
	for _, p := range []string{"/", "/docs", "/settings"} {
		if !hasKeyBanner(t, h, p, cookie) {
			t.Fatalf("%s shows no unsaved-recovery-key banner", p)
		}
	}
	if b := get(t, h, "/", cookie).Body.String(); !strings.Contains(b, `href="/settings#recovery-key"`) {
		t.Fatal("banner must link to the recovery key settings")
	}
	if b := get(t, h, "/settings", cookie).Body.String(); !strings.Contains(b, `id="recovery-key"`) {
		t.Fatal("settings has no #recovery-key anchor")
	}

	// Unticked box: no acknowledgement.
	if r := postForm(t, h, "/recovery-key/ack", url.Values{"key_id": {keyID}, "next": {"/"}}, cookie); r.Code != http.StatusSeeOther {
		t.Fatalf("ack without box = %d", r.Code)
	}
	// Cross-site posts are refused.
	req := httptest.NewRequest("POST", "/recovery-key/ack", strings.NewReader(url.Values{"key_id": {keyID}, "saved": {"1"}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	req.Header.Set("Origin", "https://evil.example")
	req.AddCookie(cookie)
	cross := httptest.NewRecorder()
	h.ServeHTTP(cross, req)
	if cross.Code != http.StatusForbidden {
		t.Fatalf("cross-site ack = %d, want 403", cross.Code)
	}
	// Anonymous posts go to the login page.
	if r := postForm(t, h, "/recovery-key/ack", url.Values{"key_id": {keyID}, "saved": {"1"}}); r.Code != http.StatusSeeOther || r.Header().Get("Location") != "/login" {
		t.Fatalf("anonymous ack = %d %q", r.Code, r.Header().Get("Location"))
	}
	if !hasKeyBanner(t, h, "/", cookie) {
		t.Fatal("banner cleared without a valid acknowledgement")
	}

	// Confirmed: the banner goes away and Continue lands on next.
	r := postForm(t, h, "/recovery-key/ack", url.Values{"key_id": {keyID}, "saved": {"1"}, "next": {"/settings"}}, cookie)
	if r.Code != http.StatusSeeOther || r.Header().Get("Location") != "/settings" {
		t.Fatalf("ack = %d %q", r.Code, r.Header().Get("Location"))
	}
	if hasKeyBanner(t, h, "/", cookie) {
		t.Fatal("banner still shown after acknowledgement")
	}

	// A regenerated key is pending again; confirming an older page doesn't clear it.
	regen := postForm(t, h, "/settings/recovery-key", url.Values{"current_password": {"alice-password-1"}}, cookie)
	shownRecoveryKey(t, regen)
	newID := shownKeyID(t, regen)
	if newID == keyID || !hasKeyBanner(t, h, "/settings", cookie) {
		t.Fatal("regenerated key should be pending under a new ID")
	}
	postForm(t, h, "/recovery-key/ack", url.Values{"key_id": {keyID}, "saved": {"1"}}, cookie)
	if !hasKeyBanner(t, h, "/", cookie) {
		t.Fatal("acknowledging a superseded key cleared the new one")
	}
	postForm(t, h, "/recovery-key/ack", url.Values{"key_id": {newID}, "saved": {"1"}}, cookie)
	if hasKeyBanner(t, h, "/", cookie) {
		t.Fatal("banner still shown after acknowledging the new key")
	}
}

func TestAckRedirectStaysOnSite(t *testing.T) {
	for in, want := range map[string]string{
		"/": "/", "/settings": "/settings", "/docs?id=3": "/docs?id=3",
		"": "/", "settings": "/", "//evil.example": "/", "/\\evil.example": "/",
		"https://evil.example/": "/", "/\tevil": "/", "javascript:alert(1)": "/",
	} {
		if got := localRedirect(in); got != want {
			t.Errorf("localRedirect(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestAPIRecoveryKeyAck(t *testing.T) {
	_, h := newTestServer(t)
	anon := &apiClient{t: t, h: h}
	var sess apiSession
	anon.json("POST", "/signup", map[string]string{"username": "bob", "password": "password123"}, http.StatusCreated, &sess)
	if sess.RecoveryKey == "" || sess.RecoveryKeyID == "" || !sess.User.RecoveryKeyPending {
		t.Fatalf("signup = %+v", sess)
	}
	c := &apiClient{t: t, h: h, token: sess.Token}
	var me apiUser
	c.json("GET", "/me", nil, http.StatusOK, &me)
	if !me.RecoveryKeyPending {
		t.Fatal("GET /me should report the unacknowledged key")
	}
	(&apiClient{t: t, h: h}).json("POST", "/me/recovery-key/ack", nil, http.StatusUnauthorized, nil)
	c.json("POST", "/me/recovery-key/ack", map[string]string{"recovery_key_id": sess.RecoveryKeyID}, http.StatusNoContent, nil)
	c.json("GET", "/me", nil, http.StatusOK, &me)
	if me.RecoveryKeyPending {
		t.Fatal("still pending after ack")
	}

	var regen map[string]string
	c.json("POST", "/me/recovery-key", map[string]string{"current_password": "password123"}, http.StatusOK, &regen)
	if regen["recovery_key_id"] == "" || regen["recovery_key_id"] == sess.RecoveryKeyID {
		t.Fatalf("regenerate = %+v", regen)
	}
	c.json("POST", "/me/recovery-key/ack", map[string]string{"recovery_key_id": sess.RecoveryKeyID}, http.StatusNoContent, nil)
	if c.json("GET", "/me", nil, http.StatusOK, &me); !me.RecoveryKeyPending {
		t.Fatal("stale ack cleared the regenerated key")
	}
	// No body (a client that doesn't track IDs) acknowledges the current key.
	c.json("POST", "/me/recovery-key/ack", nil, http.StatusNoContent, nil)
	if c.json("GET", "/me", nil, http.StatusOK, &me); me.RecoveryKeyPending {
		t.Fatal("ack without body did not clear")
	}
}

// An app build that predates recovery keys drops recovery_key on the
// floor. The account stays flagged, and the web app warns on next visit.
func TestOldAppLegacyLoginIsCaughtByWebBanner(t *testing.T) {
	_, h := legacyServer(t)
	var old struct {
		Token string `json:"token"`
	}
	(&apiClient{t: t, h: h}).json("POST", "/login", map[string]string{"username": "legacy", "password": "legacy-password"}, http.StatusOK, &old)
	rec := postForm(t, h, "/login", url.Values{"username": {"legacy"}, "password": {"legacy-password"}})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("web login after app upgrade = %d", rec.Code)
	}
	if !hasKeyBanner(t, h, "/", cookieNamed(rec, sessionCookie)) {
		t.Fatal("web shows no warning for a recovery key the app never displayed")
	}
}
