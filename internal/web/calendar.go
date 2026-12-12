package web

import (
	"net/http"
	"strings"
	"time"

	"goaler/internal/store"
	"goaler/internal/web/views"
)

func (h *handler) routesCalendar(mux *http.ServeMux) {
	mux.HandleFunc("POST /settings/calendar", h.calendarToggle)

	mux.HandleFunc("GET /calendar", h.calendarOnly(h.calendar))
	mux.HandleFunc("GET /calendar/events/new", h.calendarOnly(h.eventNew))
	mux.HandleFunc("GET /calendar/events/{id}/edit", h.calendarOnly(h.eventEdit))
	mux.HandleFunc("POST /calendar/events", h.calendarOnly(h.createEvent))
	mux.HandleFunc("PUT /calendar/events/{id}", h.calendarOnly(h.updateEvent))
	mux.HandleFunc("DELETE /calendar/events/{id}", h.calendarOnly(h.deleteEvent))
}

// calendarOnly hides the calendar from users who haven't turned it on: the
// page sends them home, everything else is a 404. The gate already looked the
// setting up for the top bar.
func (h *handler) calendarOnly(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if views.CalendarOn(r.Context()) {
			next(w, r)
			return
		}
		if r.Method == http.MethodGet && r.URL.Path == "/calendar" && r.Header.Get("HX-Request") == "" {
			http.Redirect(w, r, "/", http.StatusSeeOther)
			return
		}
		http.NotFound(w, r)
	}
}

func (h *handler) calendarToggle(w http.ResponseWriter, r *http.Request) {
	enable := r.FormValue("enabled") == "true"
	if err := h.s.SetCalendarEnabled(currentUser(r).ID, enable); err != nil {
		fail(w, r, err)
		return
	}
	http.Redirect(w, r, "/settings", http.StatusSeeOther)
}

// dayValue reads a "2006-01-02" value, falling back to today.
func dayValue(us *store.UserStore, v string) time.Time {
	if d, ok := store.ParseDay(v); ok {
		return d
	}
	return us.Today()
}

func (h *handler) calendarData(us *store.UserStore, selected time.Time) (views.CalendarData, error) {
	events, err := us.Events()
	if err != nil {
		return views.CalendarData{}, err
	}
	month := time.Date(selected.Year(), selected.Month(), 1, 0, 0, 0, 0, time.UTC)
	occ := store.Occurrences(events, views.GridStart(month), views.GridEnd(month))
	done, err := us.DoneOn(selected)
	if err != nil {
		return views.CalendarData{}, err
	}
	return views.NewCalendarData(selected, us.Today(), occ, done), nil
}

func (h *handler) calendar(w http.ResponseWriter, r *http.Request) {
	us := h.userStore(r)
	d, err := h.calendarData(us, dayValue(us, r.URL.Query().Get("d")))
	if err != nil {
		fail(w, r, err)
		return
	}
	if r.Header.Get("HX-Target") == "cal" {
		render(w, r, views.CalendarView(d))
		return
	}
	if d.Points, err = us.Points(); err != nil {
		fail(w, r, err)
		return
	}
	render(w, r, views.CalendarPage(d))
}

// renderCalendar answers a save or delete: the popup closes and the calendar
// re-renders on selected.
func (h *handler) renderCalendar(w http.ResponseWriter, r *http.Request, us *store.UserStore, selected time.Time) {
	d, err := h.calendarData(us, selected)
	if err != nil {
		fail(w, r, err)
		return
	}
	closeModal(w)
	render(w, r, views.CalendarView(d))
}

func (h *handler) eventNew(w http.ResponseWriter, r *http.Request) {
	us := h.userStore(r)
	day := dayValue(us, r.URL.Query().Get("d")).Format(store.DateLayout)
	render(w, r, views.EventDialog(nil, day, day))
}

func (h *handler) eventEdit(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		fail(w, r, err)
		return
	}
	us := h.userStore(r)
	e, err := us.Event(id)
	if err != nil {
		fail(w, r, err)
		return
	}
	at := dayValue(us, r.URL.Query().Get("at")).Format(store.DateLayout)
	render(w, r, views.EventDialog(e, e.Day.Format(store.DateLayout), at))
}

func parseEvent(r *http.Request) (store.EventInput, bool) {
	day, ok := store.ParseDay(r.FormValue("day"))
	in := store.EventInput{
		Title:  strings.TrimSpace(r.FormValue("title")),
		Day:    day,
		Time:   strings.TrimSpace(r.FormValue("time")),
		Color:  r.FormValue("color"),
		Repeat: store.Repeat(r.FormValue("repeat")),
	}
	// Some browsers send seconds ("09:30:00") from a time input.
	if len(in.Time) == 8 && strings.Count(in.Time, ":") == 2 {
		in.Time = in.Time[:5]
	}
	return in, ok && in.Title != "" && len([]rune(in.Title)) <= 500 && store.ValidTime(in.Time) && in.Repeat.Valid()
}

func (h *handler) createEvent(w http.ResponseWriter, r *http.Request) {
	in, ok := parseEvent(r)
	if !ok {
		http.Error(w, "title and valid date required", http.StatusBadRequest)
		return
	}
	us := h.userStore(r)
	if _, err := us.CreateEvent(in); err != nil {
		fail(w, r, err)
		return
	}
	h.renderCalendar(w, r, us, in.Day)
}

func (h *handler) updateEvent(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		fail(w, r, err)
		return
	}
	in, ok := parseEvent(r)
	if !ok {
		http.Error(w, "title and valid date required", http.StatusBadRequest)
		return
	}
	us := h.userStore(r)
	if _, err := us.UpdateEvent(id, in); err != nil {
		fail(w, r, err)
		return
	}
	// A one-off event is followed to its (possibly new) day; a repeating one
	// was opened from one of its occurrences, so stay there.
	selected := in.Day
	if in.Repeat != store.RepeatNone {
		selected = dayValue(us, r.FormValue("at"))
	}
	h.renderCalendar(w, r, us, selected)
}

func (h *handler) deleteEvent(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		fail(w, r, err)
		return
	}
	us := h.userStore(r)
	if err := us.DeleteEvent(id); err != nil {
		fail(w, r, err)
		return
	}
	h.renderCalendar(w, r, us, dayValue(us, r.URL.Query().Get("at")))
}
