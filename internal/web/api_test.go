package web

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"goaler/internal/auth"
	"goaler/internal/store"
)

func itoa64(n int64) string { return strconv.FormatInt(n, 10) }

type apiClient struct {
	t     *testing.T
	h     http.Handler
	token string
}

func (c *apiClient) do(method, path string, body any) *httptest.ResponseRecorder {
	c.t.Helper()
	var rd *bytes.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			c.t.Fatal(err)
		}
		rd = bytes.NewReader(b)
	} else {
		rd = bytes.NewReader(nil)
	}
	req := httptest.NewRequest(method, "/api/v1"+path, rd)
	req.Header.Set("Content-Type", "application/json")
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	rec := httptest.NewRecorder()
	c.h.ServeHTTP(rec, req)
	return rec
}

func (c *apiClient) json(method, path string, body any, wantStatus int, out any) {
	c.t.Helper()
	rec := c.do(method, path, body)
	if rec.Code != wantStatus {
		c.t.Fatalf("%s %s = %d, want %d: %s", method, path, rec.Code, wantStatus, rec.Body.String())
	}
	if out != nil {
		if err := json.Unmarshal(rec.Body.Bytes(), out); err != nil {
			c.t.Fatalf("%s %s: decode %q: %v", method, path, rec.Body.String(), err)
		}
	}
}

func newAPIUser(t *testing.T, h http.Handler, username string) *apiClient {
	t.Helper()
	c := &apiClient{t: t, h: h}
	var sess apiSession
	c.json("POST", "/signup", map[string]string{"username": username, "password": "password123", "timezone": "America/Sao_Paulo"}, http.StatusCreated, &sess)
	if sess.Token == "" || sess.User.Username != username || sess.User.Timezone != "America/Sao_Paulo" {
		t.Fatalf("signup session = %+v", sess)
	}
	c.token = sess.Token
	return c
}

func TestAPIAuth(t *testing.T) {
	_, h := newTestServer(t)
	anon := &apiClient{t: t, h: h}

	var server map[string]bool
	anon.json("GET", "/server", nil, http.StatusOK, &server)
	if !server["signup"] {
		t.Fatal("server should report open sign-ups")
	}
	anon.json("GET", "/me", nil, http.StatusUnauthorized, nil)
	anon.json("GET", "/nope", nil, http.StatusNotFound, nil)

	c := newAPIUser(t, h, "alice")
	var me apiUser
	c.json("GET", "/me", nil, http.StatusOK, &me)
	if me.Username != "alice" || me.Passcode {
		t.Fatalf("me = %+v", me)
	}

	anon.json("POST", "/signup", map[string]string{"username": "alice", "password": "password123"}, http.StatusConflict, nil)
	anon.json("POST", "/login", map[string]string{"username": "alice", "password": "wrong-password"}, http.StatusUnauthorized, nil)
	var sess apiSession
	anon.json("POST", "/login", map[string]string{"username": "alice", "password": "password123"}, http.StatusOK, &sess)
	if sess.Token == "" || sess.Token == c.token {
		t.Fatal("login should issue a fresh token")
	}

	// Browser cookies are not accepted by the API, and app tokens are not
	// accepted as browser cookies (either could skip the other's passcode).
	cookie := signUpAndCookie(t, h, "bob", "password123")
	req := httptest.NewRequest("GET", "/api/v1/me", nil)
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("cookie on API = %d", rec.Code)
	}
	req = httptest.NewRequest("GET", "/api/v1/me", nil)
	req.Header.Set("Authorization", "Bearer "+cookie.Value)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("web session token as Bearer = %d", rec.Code)
	}
	req = httptest.NewRequest("GET", "/settings", nil)
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: c.token})
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("app token as cookie = %d", rec.Code)
	}

	// Profile + password change (rotates the token).
	var updated apiUser
	c.json("PATCH", "/me", map[string]string{"email": "a@example.com"}, http.StatusOK, &updated)
	if updated.Email != "a@example.com" || updated.Timezone != "America/Sao_Paulo" {
		t.Fatalf("PATCH /me = %+v", updated)
	}
	c.json("PATCH", "/me", map[string]string{"timezone": "Mars/Base"}, http.StatusBadRequest, nil)
	c.json("POST", "/me/password", map[string]string{"current": "nope-nope", "new": "newpassword1"}, http.StatusForbidden, nil)
	old := c.token
	var rotated apiSession
	c.json("POST", "/me/password", map[string]string{"current": "password123", "new": "newpassword1"}, http.StatusOK, &rotated)
	c.json("GET", "/me", nil, http.StatusUnauthorized, nil) // old token revoked
	c.token = rotated.Token
	c.json("GET", "/me", nil, http.StatusOK, nil)
	if old == rotated.Token {
		t.Fatal("password change should rotate the token")
	}

	rec = c.do("POST", "/logout", nil)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("logout = %d", rec.Code)
	}
	c.json("GET", "/me", nil, http.StatusUnauthorized, nil)
}

func TestAPISignupClosed(t *testing.T) {
	_, h := newTestServer(t, WithAllowSignup(false))
	anon := &apiClient{t: t, h: h}
	var server map[string]bool
	anon.json("GET", "/server", nil, http.StatusOK, &server)
	if server["signup"] {
		t.Fatal("server should report closed sign-ups")
	}
	anon.json("POST", "/signup", map[string]string{"username": "x_user", "password": "password123"}, http.StatusForbidden, nil)
}

func TestAPIGoalsNotesAndPeriodEnd(t *testing.T) {
	s, h := newTestServer(t)
	// Tuesday 2026-12-08 15:00 in São Paulo (UTC-3).
	s.SetClock(func() time.Time { return time.Date(2026, 12, 8, 18, 0, 0, 0, time.UTC) })
	c := newAPIUser(t, h, "alice")
	sp, _ := time.LoadLocation("America/Sao_Paulo")

	var daily, weekly, once, rep apiGoal
	c.json("POST", "/goals", map[string]any{"title": "Run", "kind": "daily", "points": 20}, http.StatusCreated, &daily)
	c.json("POST", "/goals", map[string]any{"title": "Clean", "kind": "weekly"}, http.StatusCreated, &weekly)
	c.json("POST", "/goals", map[string]any{"title": "Passport"}, http.StatusCreated, &once)
	c.json("POST", "/goals", map[string]any{"title": "Water", "kind": "repeat", "points": 2}, http.StatusCreated, &rep)
	c.json("POST", "/goals", map[string]any{"title": " "}, http.StatusBadRequest, nil)

	if want := time.Date(2026, 12, 9, 0, 0, 0, 0, sp).Unix(); daily.PeriodEnd != want {
		t.Fatalf("daily period_end = %d, want %d", daily.PeriodEnd, want)
	}
	if want := time.Date(2026, 12, 14, 0, 0, 0, 0, sp).Unix(); weekly.PeriodEnd != want {
		t.Fatalf("weekly period_end = %d, want next Monday %d", weekly.PeriodEnd, want)
	}
	if once.PeriodEnd != 0 || once.Kind != store.KindOnce || once.Points != 10 {
		t.Fatalf("once goal = %+v", once)
	}

	type goalResp struct {
		Goal   apiGoal   `json:"goal"`
		Points apiPoints `json:"points"`
	}
	var gr goalResp
	c.json("POST", "/goals/"+itoa64(daily.ID)+"/toggle", nil, http.StatusOK, &gr)
	if !gr.Goal.Done || gr.Points.Total != 20 || gr.Points.Today != 20 {
		t.Fatalf("toggle = %+v", gr)
	}
	c.json("POST", "/goals/"+itoa64(rep.ID)+"/complete", nil, http.StatusOK, &gr)
	c.json("POST", "/goals/"+itoa64(rep.ID)+"/complete", nil, http.StatusOK, &gr)
	if gr.Goal.Count != 2 || gr.Points.Total != 24 {
		t.Fatalf("repeat = %+v", gr)
	}
	c.json("POST", "/goals/"+itoa64(rep.ID)+"/undo", nil, http.StatusOK, &gr)
	if gr.Goal.Count != 1 || gr.Points.Total != 22 {
		t.Fatalf("undo = %+v", gr)
	}
	c.json("PUT", "/goals/"+itoa64(daily.ID), map[string]any{"title": "Run 5k", "kind": "daily", "points": 30}, http.StatusOK, &gr)
	if gr.Goal.Title != "Run 5k" || gr.Goal.Points != 30 || gr.Points.Total != 22 {
		t.Fatalf("update keeps past points: %+v", gr)
	}
	var del struct {
		Points apiPoints `json:"points"`
	}
	c.json("DELETE", "/goals/"+itoa64(daily.ID), nil, http.StatusOK, &del)
	if del.Points.Total != 2 {
		t.Fatalf("delete points = %+v", del)
	}

	var n apiNote
	c.json("POST", "/notes", map[string]any{"title": "Groceries", "body": "eggs\n", "color": "yellow"}, http.StatusCreated, &n)
	if n.Body != "eggs" || n.Color != "yellow" || n.Pinned {
		t.Fatalf("note = %+v", n)
	}
	c.json("PUT", "/notes/"+itoa64(n.ID), map[string]any{"title": "Groceries", "body": "eggs", "color": "nope", "pinned": true}, http.StatusOK, &n)
	if !n.Pinned || n.Color != "default" {
		t.Fatalf("updated note = %+v", n)
	}
	c.json("POST", "/notes", map[string]any{"title": " ", "body": " "}, http.StatusBadRequest, nil)

	var today struct {
		Points apiPoints `json:"points"`
		Goals  []apiGoal `json:"goals"`
		Notes  []apiNote `json:"notes"`
	}
	c.json("GET", "/today", nil, http.StatusOK, &today)
	if len(today.Goals) != 3 || len(today.Notes) != 1 || today.Points.Total != 2 {
		t.Fatalf("today = %+v", today)
	}

	// Emptying a note deletes it, like the web.
	if rec := c.do("PUT", "/notes/"+itoa64(n.ID), map[string]any{"title": "", "body": ""}); rec.Code != http.StatusNoContent {
		t.Fatalf("empty note = %d", rec.Code)
	}
	c.json("PUT", "/notes/"+itoa64(n.ID), map[string]any{"title": "", "body": ""}, http.StatusNotFound, nil)

	// Other users can't touch these.
	other := newAPIUser(t, h, "mallory")
	other.json("POST", "/goals/"+itoa64(once.ID)+"/toggle", nil, http.StatusNotFound, nil)
	other.json("PUT", "/goals/"+itoa64(once.ID), map[string]any{"title": "x", "kind": "once"}, http.StatusNotFound, nil)
}

func TestAPIDocsBlocksAndConflicts(t *testing.T) {
	_, h := newTestServer(t)
	c := newAPIUser(t, h, "alice")

	var folder apiFolder
	c.json("POST", "/folders", map[string]any{"name": "Trips"}, http.StatusCreated, &folder)
	var sub apiFolder
	c.json("POST", "/folders", map[string]any{"name": "2027", "parent_id": folder.ID}, http.StatusCreated, &sub)
	if sub.ParentID == nil || *sub.ParentID != folder.ID {
		t.Fatalf("subfolder = %+v", sub)
	}

	blocks := []store.Block{
		{Type: "h1", Text: "Lisboa"},
		{Type: "p", Text: "Book trains ação 😀", Spans: []store.Span{{Start: 0, End: 4, Bold: true}}},
		{Type: "bullet", Text: "passport"},
		{Type: "bullet", Text: "charger", Indent: 1},
	}
	var d apiDoc
	c.json("POST", "/docs", map[string]any{"title": "Trip", "folder_id": sub.ID, "blocks": blocks}, http.StatusCreated, &d)
	if d.FolderID == nil || *d.FolderID != sub.ID || d.Version != 0 {
		t.Fatalf("created doc = %+v", d.apiDocSummary)
	}
	var got apiDoc
	c.json("GET", "/docs/"+itoa64(d.ID), nil, http.StatusOK, &got)
	gb, _ := json.Marshal(got.Blocks)
	wb, _ := json.Marshal(blocks)
	if string(gb) != string(wb) {
		t.Fatalf("blocks round trip\n got %s\nwant %s", gb, wb)
	}

	// The web editor sees the same note as HTML.
	var list struct {
		Folders []apiFolder     `json:"folders"`
		Docs    []apiDocSummary `json:"docs"`
	}
	c.json("GET", "/docs", nil, http.StatusOK, &list)
	if len(list.Folders) != 2 || len(list.Docs) != 1 || !strings.HasPrefix(list.Docs[0].Snippet, "Lisboa") {
		t.Fatalf("docs list = %+v", list)
	}

	// Save with the version we read: ok, version bumps.
	blocks[0].Text = "Lisbon"
	var saved apiDoc
	c.json("PUT", "/docs/"+itoa64(d.ID), map[string]any{"title": "Trip", "blocks": blocks, "base_version": got.Version}, http.StatusOK, &saved)
	if saved.Version != got.Version+1 {
		t.Fatalf("version = %d", saved.Version)
	}
	// A second device still on the old version gets 409 with the current doc.
	var conflict struct {
		Error string `json:"error"`
		Doc   apiDoc `json:"doc"`
	}
	c.json("PUT", "/docs/"+itoa64(d.ID), map[string]any{"title": "Mine", "blocks": blocks, "base_version": got.Version}, http.StatusConflict, &conflict)
	if conflict.Error != "conflict" || conflict.Doc.Version != saved.Version || conflict.Doc.Blocks[0].Text != "Lisbon" {
		t.Fatalf("conflict = %+v", conflict)
	}
	// "Keep mine": save without base_version.
	c.json("PUT", "/docs/"+itoa64(d.ID), map[string]any{"title": "Mine", "blocks": blocks}, http.StatusOK, &saved)
	if saved.Title != "Mine" {
		t.Fatalf("forced save = %+v", saved.apiDocSummary)
	}

	rec := c.do("GET", "/docs/"+itoa64(d.ID)+"/markdown", nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "**Book**") || !strings.Contains(rec.Body.String(), "- passport") {
		t.Fatalf("markdown = %d %q", rec.Code, rec.Body.String())
	}

	var moved apiDocSummary
	c.json("PUT", "/docs/"+itoa64(d.ID)+"/folder", map[string]any{"folder_id": nil}, http.StatusOK, &moved)
	if moved.FolderID != nil {
		t.Fatalf("moved doc = %+v", moved)
	}
	c.json("PUT", "/docs/"+itoa64(d.ID)+"/folder", map[string]any{"folder_id": 99999}, http.StatusBadRequest, nil)
	c.json("PATCH", "/folders/"+itoa64(folder.ID), map[string]any{"name": "Travel"}, http.StatusOK, &folder)
	if folder.Name != "Travel" {
		t.Fatalf("renamed = %+v", folder)
	}
	c.json("PUT", "/folders/"+itoa64(folder.ID)+"/parent", map[string]any{"parent_id": sub.ID}, http.StatusBadRequest, nil) // cycle

	other := newAPIUser(t, h, "mallory")
	other.json("GET", "/docs/"+itoa64(d.ID), nil, http.StatusNotFound, nil)
	other.json("PUT", "/docs/"+itoa64(d.ID), map[string]any{"title": "x", "blocks": []store.Block{}}, http.StatusNotFound, nil)

	if rec := c.do("DELETE", "/docs/"+itoa64(d.ID), nil); rec.Code != http.StatusNoContent {
		t.Fatalf("delete doc = %d", rec.Code)
	}
	if rec := c.do("DELETE", "/folders/"+itoa64(folder.ID), nil); rec.Code != http.StatusNoContent {
		t.Fatalf("delete folder = %d", rec.Code)
	}
	c.json("GET", "/docs/"+itoa64(d.ID), nil, http.StatusNotFound, nil)
}

func TestAPIPasscodeCheck(t *testing.T) {
	s, h := newTestServer(t)
	c := newAPIUser(t, h, "alice")
	u, err := s.UserByUsername("alice")
	if err != nil {
		t.Fatal(err)
	}
	// PIN state is in the database, so a second Service sees it.
	if err := auth.New(s).SetPIN(u.ID, "1234"); err != nil {
		t.Fatal(err)
	}
	var me apiUser
	c.json("GET", "/me", nil, http.StatusOK, &me)
	if !me.Passcode {
		t.Fatal("me.passcode should be true")
	}
	if rec := c.do("POST", "/passcode/check", map[string]string{"pin": "1234"}); rec.Code != http.StatusNoContent {
		t.Fatalf("right pin = %d", rec.Code)
	}
	c.json("POST", "/passcode/check", map[string]string{"pin": "0000"}, http.StatusForbidden, nil)
	c.json("PUT", "/passcode", map[string]string{"pin": "5678", "current": "1111"}, http.StatusForbidden, nil)
	c.json("PUT", "/passcode", map[string]string{"pin": "56a8", "current": "1234"}, http.StatusBadRequest, nil)
	c.json("PUT", "/passcode", map[string]string{"pin": "5678", "current": "1234"}, http.StatusOK, &me)
	c.json("DELETE", "/passcode", map[string]string{"pin": "1234"}, http.StatusForbidden, nil)
	c.json("DELETE", "/passcode", map[string]string{"pin": "5678"}, http.StatusOK, &me)
	if me.Passcode {
		t.Fatal("passcode should be off")
	}
	c.json("PUT", "/passcode", map[string]string{"pin": "2468"}, http.StatusOK, &me)
	if !me.Passcode {
		t.Fatal("passcode should be on")
	}
	// API data stays reachable with a passcode on: the app locks itself.
	c.json("GET", "/today", nil, http.StatusOK, nil)
}

func TestAPIBadJSONAndSize(t *testing.T) {
	_, h := newTestServer(t)
	c := newAPIUser(t, h, "alice")
	req := httptest.NewRequest("POST", "/api/v1/goals", strings.NewReader("{nope"))
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"bad_request"`) {
		t.Fatalf("bad json = %d %s", rec.Code, rec.Body.String())
	}
	// A form post (what a cross-site page can send) is refused before auth.
	req = httptest.NewRequest("POST", "/api/v1/login", strings.NewReader(`{"username":"alice","password":"password123"}`))
	req.Header.Set("Content-Type", "text/plain")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("text/plain login = %d", rec.Code)
	}
	big := `{"title":"x","blocks":[{"type":"p","text":"` + strings.Repeat("a", 3<<20) + `"}]}`
	req = httptest.NewRequest("POST", "/api/v1/docs", strings.NewReader(big))
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("big body = %d", rec.Code)
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("API responses must not be cached")
	}
}

func TestAPIPartialUpdatesAndIdempotency(t *testing.T) {
	_, h := newTestServer(t)
	c := newAPIUser(t, h, "alice")

	var g apiGoal
	c.json("POST", "/goals", map[string]any{"title": "Run", "kind": "daily", "points": 25}, http.StatusCreated, &g)
	var gp struct {
		Goal apiGoal `json:"goal"`
	}
	c.json("PUT", "/goals/"+itoa64(g.ID), map[string]any{"points": 5}, http.StatusOK, &gp)
	if gp.Goal.Title != "Run" || gp.Goal.Kind != store.KindDaily || gp.Goal.Points != 5 {
		t.Fatalf("partial goal update = %+v", gp.Goal)
	}

	var n apiNote
	c.json("POST", "/notes", map[string]any{"title": "T", "body": "B", "color": "yellow"}, http.StatusCreated, &n)
	c.json("PUT", "/notes/"+itoa64(n.ID), map[string]any{"pinned": true}, http.StatusOK, &n)
	if n.Title != "T" || n.Body != "B" || !n.Pinned {
		t.Fatalf("partial note update = %+v", n)
	}

	var d apiDoc
	c.json("POST", "/docs", map[string]any{"title": "Doc", "blocks": []store.Block{{Type: "p", Text: "keep"}}}, http.StatusCreated, &d)
	c.json("PUT", "/docs/"+itoa64(d.ID), map[string]any{"title": "Renamed"}, http.StatusBadRequest, nil)
	var d2 apiDoc
	c.json("PUT", "/docs/"+itoa64(d.ID), map[string]any{"blocks": []store.Block{{Type: "p", Text: "keep"}}, "base_version": d.Version}, http.StatusOK, &d2)
	if d2.Title != "Doc" || d2.Version != d.Version {
		t.Fatalf("unchanged save should keep title and version: %+v", d2)
	}

	// Same Idempotency-Key: one goal, same response.
	post := func() *httptest.ResponseRecorder {
		b, _ := json.Marshal(map[string]any{"title": "Once"})
		req := httptest.NewRequest("POST", "/api/v1/goals", bytes.NewReader(b))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+c.token)
		req.Header.Set("Idempotency-Key", "k-1")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	r1, r2 := post(), post()
	if r1.Code != http.StatusCreated || r2.Code != http.StatusCreated || r1.Body.String() != r2.Body.String() {
		t.Fatalf("replay: %d %s / %d %s", r1.Code, r1.Body, r2.Code, r2.Body)
	}
	if r2.Header().Get("Idempotent-Replayed") != "true" {
		t.Fatal("second response should be a replay")
	}
	var today struct {
		Goals []apiGoal `json:"goals"`
	}
	c.json("GET", "/today", nil, http.StatusOK, &today)
	count := 0
	for _, g := range today.Goals {
		if g.Title == "Once" {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("%d goals created, want 1", count)
	}
}

func TestAPIOnceClearAndHideDoneRecurring(t *testing.T) {
	s, h := newTestServer(t)
	sp, _ := time.LoadLocation("America/Sao_Paulo")
	now := time.Date(2026, 12, 8, 15, 0, 0, 0, sp).UTC()
	s.SetClock(func() time.Time { return now })
	c := newAPIUser(t, h, "alice")

	var me apiUser
	c.json("GET", "/me", nil, http.StatusOK, &me)
	if me.OnceClear != string(store.OnceClearNextDay) || me.HideDoneRecurring {
		t.Fatalf("default me = %+v", me)
	}

	var once apiGoal
	c.json("POST", "/goals", map[string]any{"title": "Passport", "kind": "once", "points": 25}, http.StatusCreated, &once)
	var gr struct {
		Goal   apiGoal   `json:"goal"`
		Points apiPoints `json:"points"`
	}
	c.json("POST", "/goals/"+itoa64(once.ID)+"/complete", nil, http.StatusOK, &gr)
	wantExp := time.Date(2026, 12, 9, 0, 0, 0, 0, sp).Unix()
	if !gr.Goal.Done || gr.Goal.PeriodEnd != 0 || gr.Goal.ExpiresAt != wantExp {
		t.Fatalf("completed once goal = %+v, want expires_at=%d", gr.Goal, wantExp)
	}

	// Next local midnight: gone from /today, points preserved.
	now = time.Date(2026, 12, 9, 0, 0, 0, 0, sp).UTC()
	var today struct {
		Points            apiPoints `json:"points"`
		HideDoneRecurring bool      `json:"hide_done_recurring"`
		Goals             []apiGoal `json:"goals"`
	}
	c.json("GET", "/today", nil, http.StatusOK, &today)
	if len(today.Goals) != 0 || today.Points.Total != 25 || today.HideDoneRecurring {
		t.Fatalf("next day today = %+v", today)
	}

	// PATCH /me: set once_clear=never and hide_done_recurring=true.
	c.json("PATCH", "/me", map[string]any{"once_clear": "invalid"}, http.StatusBadRequest, nil)
	c.json("PATCH", "/me", map[string]any{"once_clear": "never", "hide_done_recurring": true}, http.StatusOK, &me)
	if me.OnceClear != "never" || !me.HideDoneRecurring {
		t.Fatalf("updated me = %+v", me)
	}
	c.json("GET", "/today", nil, http.StatusOK, &today)
	if len(today.Goals) != 1 || today.Goals[0].ExpiresAt != 0 || !today.HideDoneRecurring {
		t.Fatalf("after never+hide today = %+v", today)
	}
}

func TestAPITags(t *testing.T) {
	_, h := newTestServer(t)
	c := newAPIUser(t, h, "alice")

	var work apiTag
	c.json("POST", "/tags", map[string]string{"name": "  Work  "}, http.StatusCreated, &work)
	if work.Name != "Work" || work.Color == "" || work.Hidden {
		t.Fatalf("created = %+v", work)
	}
	var dup apiTag
	c.json("POST", "/tags", map[string]string{"name": "work"}, http.StatusCreated, &dup)
	if dup.ID != work.ID {
		t.Fatalf("same name made a second flag: %+v", dup)
	}
	c.json("POST", "/tags", map[string]string{"name": " "}, http.StatusBadRequest, nil)

	var g apiGoal
	c.json("POST", "/goals", map[string]any{"title": "Ship", "kind": "once", "points": 5, "tag_id": work.ID}, http.StatusCreated, &g)
	if g.TagID == nil || *g.TagID != work.ID {
		t.Fatalf("goal tag = %v", g.TagID)
	}

	var up apiTag
	c.json("PATCH", "/tags/"+itoa64(work.ID), map[string]any{"name": "Job", "color": "teal", "hidden": true}, http.StatusOK, &up)
	if up.Name != "Job" || up.Color != "teal" || !up.Hidden {
		t.Fatalf("updated = %+v", up)
	}
	c.json("PATCH", "/tags/"+itoa64(work.ID), map[string]any{"color": "nope", "name": ""}, http.StatusOK, &up)
	if up.Name != "Job" || up.Color != "teal" || !up.Hidden {
		t.Fatalf("bad fields should keep values: %+v", up)
	}

	// Flagging a goal with a hidden flag shows the flag again.
	c.json("PUT", "/goals/"+itoa64(g.ID), map[string]any{"tag_id": work.ID}, http.StatusOK, nil)
	var today struct {
		Goals []apiGoal `json:"goals"`
		Tags  []apiTag  `json:"tags"`
	}
	c.json("GET", "/today", nil, http.StatusOK, &today)
	if len(today.Tags) != 1 || today.Tags[0].Hidden {
		t.Fatalf("flagging a goal should show its flag: %+v", today.Tags)
	}
	c.json("PATCH", "/tags/"+itoa64(work.ID), map[string]any{"hidden": true}, http.StatusOK, &up)
	if !up.Hidden {
		t.Fatal("hidden = true not applied")
	}

	other := newAPIUser(t, h, "mallory")
	other.json("PATCH", "/tags/"+itoa64(work.ID), map[string]any{"name": "x"}, http.StatusNotFound, nil)
	other.json("POST", "/goals", map[string]any{"title": "Steal", "kind": "once", "points": 1, "tag_id": work.ID}, http.StatusBadRequest, nil)
	other.json("DELETE", "/tags/"+itoa64(work.ID), nil, http.StatusNoContent, nil)
	c.json("GET", "/today", nil, http.StatusOK, &today)
	if len(today.Tags) != 1 || today.Tags[0].Name != "Job" {
		t.Fatalf("tags = %+v (another user's delete must not reach them)", today.Tags)
	}

	c.json("DELETE", "/tags/"+itoa64(work.ID), nil, http.StatusNoContent, nil)
	c.json("GET", "/today", nil, http.StatusOK, &today)
	if len(today.Tags) != 0 || len(today.Goals) != 1 || today.Goals[0].TagID != nil {
		t.Fatalf("after delete: tags=%+v goals=%+v", today.Tags, today.Goals)
	}
}
