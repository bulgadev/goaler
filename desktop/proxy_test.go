package main

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"goaler/internal/auth"
	"goaler/internal/store"
	"goaler/internal/web"
)

func TestDesktopProxySessionPersistenceAndPINReset(t *testing.T) {
	s, err := store.Open(filepath.Join(t.TempDir(), "server.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	svc := auth.New(s)
	un, err := svc.Register("alice", "alice-password-1", "", "UTC")
	if err != nil {
		t.Fatal(err)
	}
	defer un.Close()
	u := un.User
	if err := svc.SetPIN(u.ID, "4321"); err != nil {
		t.Fatal(err)
	}
	d, err := s.ForUser(u.ID, u.Timezone, un.DEK).CreateDoc("Cloud Note", "<p>synced</p>")
	if err != nil {
		t.Fatal(err)
	}

	srv := httptest.NewServer(web.NewHandler(s))
	defer srv.Close()

	cfgPath := filepath.Join(t.TempDir(), "client.json")
	var exportedName, exportedBody string
	saveDialog := func(name string, data []byte) (bool, error) {
		exportedName = name
		exportedBody = string(data)
		return true, nil
	}

	proxy1, err := newDesktopProxy(cfgPath, srv.URL, saveDialog)
	if err != nil {
		t.Fatal(err)
	}

	// Unauthenticated GET / redirects via JS to /login.
	rec := httptest.NewRecorder()
	proxy1.ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `location.replace("/login")`) {
		t.Fatalf("expected JS redirect to /login, got %d %q", rec.Code, rec.Body.String())
	}

	// Sign in through the proxy -> persists session_token to disk and unlocks PIN in memory.
	form := url.Values{"username": {"alice"}, "password": {"alice-password-1"}}
	req := httptest.NewRequest("POST", "/login", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec = httptest.NewRecorder()
	proxy1.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `location.replace("/")`) {
		t.Fatalf("login via proxy failed: %d %q", rec.Code, rec.Body.String())
	}

	// Native export intercepts POST /docs/{id}/export.md and invokes saveDialog.
	rec = httptest.NewRecorder()
	proxy1.ServeHTTP(rec, httptest.NewRequest("POST", "/docs/1/export.md", nil))
	if rec.Code != http.StatusNoContent || rec.Header().Get("X-Export-Status") != "saved" {
		t.Fatalf("native export failed: %d hdr=%q", rec.Code, rec.Header().Get("X-Export-Status"))
	}
	if exportedName != "cloud-note.md" || !strings.Contains(exportedBody, "# Cloud Note") {
		t.Fatalf("unexpected exported file: %q %q", exportedName, exportedBody)
	}

	// Simulate reopening the desktop app: reloads client.json (session persists, PIN does not!).
	proxy2, err := newDesktopProxy(cfgPath, "", saveDialog)
	if err != nil {
		t.Fatal(err)
	}
	rec = httptest.NewRecorder()
	proxy2.ServeHTTP(rec, httptest.NewRequest("GET", "/docs/1", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Enter Passcode") || strings.Contains(rec.Body.String(), d.Title) {
		t.Fatalf("after restart, desktop should stay logged in but require PIN; got %d", rec.Code)
	}

	// Unlocking PIN in the new session restores access.
	form = url.Values{"pin": {"4321"}}
	req = httptest.NewRequest("POST", "/lock", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec = httptest.NewRecorder()
	proxy2.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("PIN unlock failed: %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	proxy2.ServeHTTP(rec, httptest.NewRequest("GET", "/docs/1", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Cloud Note") {
		t.Fatalf("unlocked desktop should show doc, got %d", rec.Code)
	}
}

func TestDesktopProxyRejectsCrossSitePOST(t *testing.T) {
	s, err := store.Open(filepath.Join(t.TempDir(), "server.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	srv := httptest.NewServer(web.NewHandler(s))
	defer srv.Close()

	proxy, err := newDesktopProxy(filepath.Join(t.TempDir(), "client.json"), srv.URL, nil)
	if err != nil {
		t.Fatal(err)
	}

	post := func(path string, hdr map[string]string) int {
		req := httptest.NewRequest("POST", "http://localhost:34115"+path, strings.NewReader("username=x&password=y&server_url=https://evil.example"))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		proxy.ServeHTTP(rec, req)
		return rec.Code
	}

	// A web page on another site posting to the `wails dev` localhost server.
	for _, path := range []string{"/goals", "/login", "/_desktop/server", "/docs/1/export.md"} {
		if code := post(path, map[string]string{"Sec-Fetch-Site": "cross-site", "Origin": "https://evil.example"}); code != http.StatusForbidden {
			t.Errorf("cross-site POST %s = %d, want 403", path, code)
		}
		if code := post(path, map[string]string{"Origin": "https://evil.example"}); code != http.StatusForbidden {
			t.Errorf("cross-origin POST %s (Origin only) = %d, want 403", path, code)
		}
	}

	// The app's own webview requests still pass.
	if code := post("/login", map[string]string{"Sec-Fetch-Site": "same-origin"}); code == http.StatusForbidden {
		t.Error("same-origin POST rejected")
	}
	if code := post("/login", map[string]string{"Origin": "wails://wails"}); code == http.StatusForbidden {
		t.Error("wails:// origin POST rejected")
	}
}
