package web

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func getWith(t *testing.T, h http.Handler, path string, c *http.Cookie, headers ...string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest("GET", path, nil)
	req.AddCookie(c)
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestCalendarIsOptIn(t *testing.T) {
	s, h := newTestServer(t)
	c := signUpAndCookie(t, h, "cal", "password123")

	// Off by default: no tab, the page sends you home, the rest is a 404.
	if body := getWith(t, h, "/", c).Body.String(); strings.Contains(body, `href="/calendar"`) {
		t.Fatal("calendar tab shown while off")
	}
	if rec := getWith(t, h, "/calendar", c); rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/" {
		t.Fatalf("GET /calendar while off = %d %q", rec.Code, rec.Header().Get("Location"))
	}
	if rec := postForm(t, h, "/calendar/events", url.Values{"title": {"x"}, "day": {"2026-12-15"}}, c); rec.Code != http.StatusNotFound {
		t.Fatalf("POST event while off = %d", rec.Code)
	}
	if body := getWith(t, h, "/settings", c).Body.String(); !strings.Contains(body, `role="switch" aria-checked="false"`) {
		t.Fatal("settings missing the calendar switch")
	}

	// Turn it on from Settings.
	if rec := postForm(t, h, "/settings/calendar", url.Values{"enabled": {"true"}}, c); rec.Code != http.StatusSeeOther {
		t.Fatalf("toggle = %d", rec.Code)
	}
	if body := getWith(t, h, "/docs", c).Body.String(); !strings.Contains(body, `href="/calendar"`) {
		t.Fatal("calendar tab missing once on")
	}

	// Create, see it in the month and the day, edit, delete.
	rec := postForm(t, h, "/calendar/events", url.Values{
		"title": {"Dentist <b>"}, "day": {"2026-12-15"}, "time": {"09:30:00"}, "color": {"blue"}, "repeat": {""}, "at": {"2026-12-01"},
	}, c)
	if rec.Code != http.StatusOK || rec.Header().Get("HX-Trigger") != "closeModal" {
		t.Fatalf("create = %d %q %s", rec.Code, rec.Header().Get("HX-Trigger"), rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, `id="cal"`) || !strings.Contains(body, "Dentist &lt;b&gt;") || !strings.Contains(body, "09:30") || strings.Contains(body, "<html") {
		t.Fatalf("create response is not the calendar fragment with the event:\n%s", body)
	}
	if !strings.Contains(body, `aria-label="Tuesday, December 15, 2026" aria-pressed="true"`) {
		t.Fatal("new event's day not selected")
	}

	_, us := userStoreFor(t, s, c)
	evs, err := us.Events()
	if err != nil || len(evs) != 1 || evs[0].Time != "09:30" {
		t.Fatalf("stored events = %+v %v", evs, err)
	}
	id := evs[0].ID

	page := getWith(t, h, "/calendar?d=2026-12-15", c).Body.String()
	if !strings.Contains(page, "<html") || !strings.Contains(page, "December 2026") || !strings.Contains(page, "Dentist") {
		t.Fatal("full calendar page missing the event")
	}
	frag := getWith(t, h, "/calendar?d=2027-01-15", c, "HX-Request", "true", "HX-Target", "cal").Body.String()
	if strings.Contains(frag, "<html") || !strings.Contains(frag, "January 2027") || strings.Contains(frag, "Dentist") {
		t.Fatal("January fragment wrong")
	}

	edit := getWith(t, h, "/calendar/events/"+itoa64(id)+"/edit?at=2026-12-15", c).Body.String()
	if !strings.Contains(edit, `value="2026-12-15"`) || !strings.Contains(edit, `value="09:30"`) {
		t.Fatalf("edit dialog:\n%s", edit)
	}

	req := httptest.NewRequest("PUT", "/calendar/events/"+itoa64(id), strings.NewReader(url.Values{
		"title": {"Gym"}, "day": {"2026-12-07"}, "time": {""}, "color": {"green"}, "repeat": {"weekly"}, "at": {"2026-12-21"},
	}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(c)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || strings.Count(rec.Body.String(), ">Gym</button>") < 4 {
		t.Fatalf("weekly update = %d, Gym shown %d times", rec.Code, strings.Count(rec.Body.String(), ">Gym</button>"))
	}
	if !strings.Contains(rec.Body.String(), `aria-label="Monday, December 21, 2026" aria-pressed="true"`) {
		t.Fatal("repeating edit should stay on the day it was opened from")
	}

	req = httptest.NewRequest("DELETE", "/calendar/events/"+itoa64(id)+"?at=2026-12-21", nil)
	req.AddCookie(c)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "Gym") {
		t.Fatalf("delete = %d", rec.Code)
	}

	// Bad input is rejected.
	for _, f := range []url.Values{
		{"title": {""}, "day": {"2026-12-15"}},
		{"title": {"x"}, "day": {"15/12/2026"}},
		{"title": {"x"}, "day": {"2026-12-15"}, "time": {"9am"}},
		{"title": {"x"}, "day": {"2026-12-15"}, "repeat": {"hourly"}},
	} {
		if rec := postForm(t, h, "/calendar/events", f, c); rec.Code != http.StatusBadRequest {
			t.Errorf("POST %v = %d, want 400", f, rec.Code)
		}
	}

	// Turning it off hides it again.
	postForm(t, h, "/settings/calendar", url.Values{"enabled": {"false"}}, c)
	if rec := getWith(t, h, "/calendar", c); rec.Code != http.StatusSeeOther {
		t.Fatalf("GET /calendar after turning off = %d", rec.Code)
	}
}

