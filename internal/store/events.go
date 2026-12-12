package store

import (
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

// settingCalendarEnabled turns the Calendar tab on for a user. Off by default.
const settingCalendarEnabled = "calendar_enabled"

// CalendarEnabled reports whether the user turned the calendar on in Settings.
func (s *Store) CalendarEnabled(userID int64) (bool, error) {
	v, err := s.Settings(userID).Get(settingCalendarEnabled)
	return v == "1", err
}

// SetCalendarEnabled shows or hides the calendar. Hiding it keeps the events.
func (s *Store) SetCalendarEnabled(userID int64, enabled bool) error {
	if enabled {
		return s.Settings(userID).Set(settingCalendarEnabled, "1")
	}
	return s.Settings(userID).Delete(settingCalendarEnabled)
}

// DateLayout is how event days travel in forms, URLs and the database.
const DateLayout = "2006-01-02"

// TimeLayout is an event's optional start time (24-hour clock).
const TimeLayout = "15:04"

type Repeat string

const (
	RepeatNone    Repeat = ""
	RepeatWeekly  Repeat = "weekly"
	RepeatMonthly Repeat = "monthly"
	RepeatYearly  Repeat = "yearly"
)

var Repeats = []Repeat{RepeatNone, RepeatWeekly, RepeatMonthly, RepeatYearly}

func (r Repeat) Valid() bool {
	for _, v := range Repeats {
		if r == v {
			return true
		}
	}
	return false
}

func (r Repeat) Label() string {
	switch r {
	case RepeatWeekly:
		return "Weekly"
	case RepeatMonthly:
		return "Monthly"
	case RepeatYearly:
		return "Yearly"
	}
	return "Once"
}

// Event is a calendar entry. Day is its first (or only) occurrence; Time is
// empty for an all-day event. Title, Day and Time are encrypted at rest:
// unlike goal kinds or note colors, a schedule says a lot about a person.
type Event struct {
	ID        int64
	Title     string
	Day       time.Time // midnight UTC of the calendar date; only Y/M/D matter
	Time      string    // "15:04" or ""
	Color     string
	Repeat    Repeat
	CreatedAt time.Time
	UpdatedAt time.Time
}

// EventInput is a validated create or update.
type EventInput struct {
	Title  string
	Day    time.Time
	Time   string
	Color  string
	Repeat Repeat
}

// ParseDay reads a "2006-01-02" date as midnight UTC.
func ParseDay(s string) (time.Time, bool) {
	d, err := time.Parse(DateLayout, strings.TrimSpace(s))
	return d, err == nil
}

// ValidTime reports whether s is "" (all day) or a "15:04" time.
func ValidTime(s string) bool {
	if s == "" {
		return true
	}
	_, err := time.Parse(TimeLayout, s)
	return err == nil && len(s) == 5
}

// DayOf returns the calendar date of t (in t's location) as midnight UTC, the
// form every day in this file is compared in.
func DayOf(t time.Time) time.Time {
	y, m, d := t.Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

// Today is the user's current calendar date in their timezone.
func (u *UserStore) Today() time.Time { return DayOf(u.now()) }

func (in EventInput) check() error {
	if strings.TrimSpace(in.Title) == "" {
		return errors.New("event title required")
	}
	if in.Day.IsZero() {
		return errors.New("event day required")
	}
	if !ValidTime(in.Time) {
		return fmt.Errorf("invalid event time %q", in.Time)
	}
	if !in.Repeat.Valid() {
		return fmt.Errorf("invalid repeat %q", in.Repeat)
	}
	return nil
}

var eventSealed = []string{"title", "day", "time_of_day"}

func (in EventInput) sealedValues() []string {
	return []string{in.Title, in.Day.Format(DateLayout), in.Time}
}

const eventCols = `id, title, day, time_of_day, color, recur, created_at, updated_at`

func (u *UserStore) scanEvent(sc interface{ Scan(...any) error }) (*Event, error) {
	e := &Event{}
	var title, day, tod, repeat string
	var created, updated int64
	if err := sc.Scan(&e.ID, &title, &day, &tod, &e.Color, &repeat, &created, &updated); err != nil {
		return nil, err
	}
	var err error
	if e.Title, err = u.open("events", "title", e.ID, title); err != nil {
		return nil, err
	}
	if day, err = u.open("events", "day", e.ID, day); err != nil {
		return nil, err
	}
	if e.Time, err = u.open("events", "time_of_day", e.ID, tod); err != nil {
		return nil, err
	}
	var ok bool
	if e.Day, ok = ParseDay(day); !ok {
		return nil, fmt.Errorf("event %d: bad day %q", e.ID, day)
	}
	e.Repeat = Repeat(repeat)
	e.CreatedAt, e.UpdatedAt = time.Unix(created, 0), time.Unix(updated, 0)
	return e, nil
}

func (u *UserStore) CreateEvent(in EventInput) (*Event, error) {
	if err := in.check(); err != nil {
		return nil, err
	}
	if _, err := u.key(); err != nil {
		return nil, err
	}
	tx, err := u.s.db.Begin()
	if err != nil {
		return nil, fmt.Errorf("insert event: %w", err)
	}
	defer tx.Rollback()
	now := u.s.now().Unix()
	res, err := tx.Exec(
		`INSERT INTO events(user_id, title, day, time_of_day, color, recur, created_at, updated_at) VALUES (?,?,?,?,?,?,?,?)`,
		u.userID, "", "", "", normColor(in.Color), string(in.Repeat), now, now,
	)
	if err != nil {
		return nil, fmt.Errorf("insert event: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return nil, fmt.Errorf("insert event: %w", err)
	}
	if err := u.sealColumns(tx, "events", id, eventSealed, in.sealedValues()); err != nil {
		return nil, fmt.Errorf("insert event: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("insert event: %w", err)
	}
	return u.Event(id)
}

func (u *UserStore) UpdateEvent(id int64, in EventInput) (*Event, error) {
	if err := in.check(); err != nil {
		return nil, err
	}
	vals := in.sealedValues()
	sealed := make([]any, 0, len(vals)+4)
	for i, col := range eventSealed {
		env, err := u.seal("events", col, id, vals[i])
		if err != nil {
			return nil, err
		}
		sealed = append(sealed, env)
	}
	sealed = append(sealed, normColor(in.Color), string(in.Repeat), u.s.now().Unix(), id, u.userID)
	res, err := u.s.db.Exec(
		`UPDATE events SET title=?, day=?, time_of_day=?, color=?, recur=?, updated_at=? WHERE id=? AND user_id=?`,
		sealed...,
	)
	if err != nil {
		return nil, fmt.Errorf("update event: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, ErrNotFound
	}
	return u.Event(id)
}

func (u *UserStore) DeleteEvent(id int64) error {
	_, err := u.s.db.Exec(`DELETE FROM events WHERE id=? AND user_id=?`, id, u.userID)
	return err
}

func (u *UserStore) Event(id int64) (*Event, error) {
	if _, err := u.key(); err != nil {
		return nil, err
	}
	e, err := u.scanEvent(u.s.db.QueryRow(`SELECT `+eventCols+` FROM events WHERE id=? AND user_id=?`, id, u.userID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get event: %w", err)
	}
	return e, nil
}

// Events returns every event of the user. Days are encrypted, so filtering by
// date happens in Go (see Occurrences); a personal calendar is small.
func (u *UserStore) Events() ([]*Event, error) {
	if _, err := u.key(); err != nil {
		return nil, err
	}
	rows, err := u.s.db.Query(`SELECT `+eventCols+` FROM events WHERE user_id=? ORDER BY id`, u.userID)
	if err != nil {
		return nil, fmt.Errorf("list events: %w", err)
	}
	defer rows.Close()
	var out []*Event
	for rows.Next() {
		e, err := u.scanEvent(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// OccursOn reports whether e falls on day. A monthly event on the 31st skips
// shorter months and a yearly one on Feb 29 only shows in leap years, as in
// most calendar apps.
func (e *Event) OccursOn(day time.Time) bool {
	day = DayOf(day)
	if day.Before(e.Day) {
		return false
	}
	switch e.Repeat {
	case RepeatWeekly:
		return day.Weekday() == e.Day.Weekday()
	case RepeatMonthly:
		return day.Day() == e.Day.Day()
	case RepeatYearly:
		return day.Day() == e.Day.Day() && day.Month() == e.Day.Month()
	}
	return day.Equal(e.Day)
}

// Occurrences maps each day in [from, to] (inclusive, by date) to the events
// on it: all-day events first, then by time, then by title.
func Occurrences(events []*Event, from, to time.Time) map[time.Time][]*Event {
	from, to = DayOf(from), DayOf(to)
	out := map[time.Time][]*Event{}
	for d := from; !d.After(to); d = d.AddDate(0, 0, 1) {
		for _, e := range events {
			if e.OccursOn(d) {
				out[d] = append(out[d], e)
			}
		}
	}
	for _, list := range out {
		sort.SliceStable(list, func(i, j int) bool {
			a, b := list[i], list[j]
			if a.Time != b.Time {
				return a.Time < b.Time // "" (all day) sorts first
			}
			return strings.ToLower(a.Title) < strings.ToLower(b.Title)
		})
	}
	return out
}

// DoneGoal is one goal's completions on a single day.
type DoneGoal struct {
	GoalID int64
	Title  string
	Count  int
	Points int
}

// DoneOn lists the goals completed on day (a date in the user's timezone),
// in the order they were first completed that day. Goals that were deleted
// took their completions with them, so they don't show.
func (u *UserStore) DoneOn(day time.Time) ([]*DoneGoal, error) {
	if _, err := u.key(); err != nil {
		return nil, err
	}
	start := time.Date(day.Year(), day.Month(), day.Day(), 0, 0, 0, 0, u.loc)
	end := start.AddDate(0, 0, 1)
	rows, err := u.s.db.Query(`SELECT g.id, g.title, COUNT(*), SUM(c.points), MIN(c.completed_at) AS first
		FROM completions c JOIN goals g ON g.id = c.goal_id
		WHERE g.user_id=? AND c.completed_at>=? AND c.completed_at<?
		GROUP BY g.id ORDER BY first, g.id`, u.userID, start.Unix(), end.Unix())
	if err != nil {
		return nil, fmt.Errorf("done on: %w", err)
	}
	defer rows.Close()
	var out []*DoneGoal
	for rows.Next() {
		d := &DoneGoal{}
		var title string
		var first int64
		if err := rows.Scan(&d.GoalID, &title, &d.Count, &d.Points, &first); err != nil {
			return nil, err
		}
		if d.Title, err = u.open("goals", "title", d.GoalID, title); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}
