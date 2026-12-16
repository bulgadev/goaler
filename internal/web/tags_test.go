package web

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func sendForm(t *testing.T, h http.Handler, method, path string, form url.Values, c *http.Cookie) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(c)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("%s %s = %d %s", method, path, rec.Code, rec.Body.String())
	}
	return rec
}

func TestGoalFlags(t *testing.T) {
	s, h := newTestServer(t)
	c := signUpAndCookie(t, h, "alice", "correct horse battery")
	_, us := userStoreFor(t, s, c)

	// Typing a new flag in the goal popup creates it and flags the goal.
	body := sendForm(t, h, "POST", "/goals", url.Values{"title": {"Ship it"}, "kind": {"once"}, "points": {"5"}, "new_tag": {"Work"}}, c).Body.String()
	if !strings.Contains(body, `class="flag-bar"`) || !strings.Contains(body, `class="flag f-red"`) {
		t.Fatalf("flagged goal not rendered: %s", body)
	}
	tags, _ := us.Tags()
	if len(tags) != 1 || tags[0].Name != "Work" {
		t.Fatalf("tags = %+v", tags)
	}
	work := tags[0]
	sendForm(t, h, "POST", "/goals", url.Values{"title": {"Plain"}, "kind": {"once"}, "points": {"1"}}, c)

	// Hiding the flag hides its goals, not the others.
	body = sendForm(t, h, "POST", fmt.Sprintf("/tags/%d/hide", work.ID), nil, c).Body.String()
	if strings.Contains(body, "Ship it") || !strings.Contains(body, "Plain") || !strings.Contains(body, `aria-pressed="false"`) {
		t.Fatalf("hidden flag still shows its goal: %s", body)
	}

	// Picking a hidden flag for a goal shows the flag again.
	goals, _ := us.Goals()
	var plain int64
	for _, g := range goals {
		if g.Title == "Plain" {
			plain = g.ID
		}
	}
	body = sendForm(t, h, "PUT", fmt.Sprintf("/goals/%d", plain),
		url.Values{"title": {"Plain"}, "kind": {"once"}, "points": {"1"}, "tag": {fmt.Sprint(work.ID)}}, c).Body.String()
	if !strings.Contains(body, "Ship it") || !strings.Contains(body, `aria-pressed="true"`) {
		t.Fatalf("assigning a hidden flag should show it: %s", body)
	}

	// Edit popup: rename, then tap the flag for the next color.
	sendForm(t, h, "PUT", fmt.Sprintf("/tags/%d", work.ID), url.Values{"name": {"Job"}}, c)
	row := sendForm(t, h, "PUT", fmt.Sprintf("/tags/%d", work.ID), url.Values{"name": {"Job"}, "cycle": {"1"}}, c).Body.String()
	if !strings.Contains(row, `value="Job"`) || !strings.Contains(row, "f-orange") {
		t.Fatalf("tag row = %s", row)
	}
	if body := sendForm(t, h, "POST", "/tags", url.Values{"name": {"Home"}}, c).Body.String(); !strings.Contains(body, `value="Home"`) {
		t.Fatalf("new flag missing from popup: %s", body)
	}

	// Saving a goal with no flag picked clears it.
	sendForm(t, h, "PUT", fmt.Sprintf("/goals/%d", plain), url.Values{"title": {"Plain"}, "kind": {"once"}, "points": {"1"}}, c)
	if g, _ := us.Goal(plain); g.TagID != 0 {
		t.Fatal("flag not cleared")
	}

	// Deleting a flag keeps its goals.
	sendForm(t, h, "DELETE", fmt.Sprintf("/tags/%d", work.ID), nil, c)
	body = sendForm(t, h, "GET", "/goals/list", nil, c).Body.String()
	if !strings.Contains(body, "Ship it") || strings.Contains(body, "Job") {
		t.Fatalf("after delete: %s", body)
	}

	// Another account can't touch these flags.
	bob := signUpAndCookie(t, h, "bob", "correct horse battery")
	tags, _ = us.Tags()
	req := httptest.NewRequest("POST", fmt.Sprintf("/tags/%d/hide", tags[0].ID), nil)
	req.AddCookie(bob)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("bob hid alice's flag: %d", rec.Code)
	}
}

func TestAPIGoalTagID(t *testing.T) {
	_, h := newTestServer(t)
	c := newAPIUser(t, h, "alice")

	var g apiGoal
	c.json("POST", "/goals", map[string]any{"title": "Run"}, http.StatusCreated, &g)
	if g.TagID != nil {
		t.Fatalf("new goal has flag %d", *g.TagID)
	}
	c.json("PUT", "/goals/"+itoa64(g.ID), map[string]any{"tag_id": 999}, http.StatusBadRequest, nil)
	c.json("POST", "/goals", map[string]any{"title": "Lift", "tag_id": 999}, http.StatusBadRequest, nil)
	c.json("PUT", "/goals/"+itoa64(g.ID), map[string]any{"tag_id": 0}, http.StatusOK, nil)

	var today struct {
		Tags  []apiTag  `json:"tags"`
		Goals []apiGoal `json:"goals"`
	}
	c.json("GET", "/today", nil, http.StatusOK, &today)
	if today.Tags == nil || len(today.Goals) != 1 {
		t.Fatalf("today = %+v", today)
	}
}
