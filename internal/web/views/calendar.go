package views

import (
	"fmt"
	"time"

	"goaler/internal/store"
)

// maxCellEvents is how many events a month cell lists before "+N".
const maxCellEvents = 3

// CalendarData is one month grid plus the selected day's details.
type CalendarData struct {
	Points    store.Points
	Month     time.Time // first day of the shown month
	Selected  time.Time
	Today     time.Time
	Weeks     [][]CalDay
	DayEvents []*store.Event
	Done      []*store.DoneGoal
}

type CalDay struct {
	Date   time.Time
	Events []*store.Event // at most maxCellEvents
	More   int            // events beyond those
}

// NewCalendarData lays out the month containing selected, Monday first like
// weekly goals. occ holds the events of every day on the grid.
func NewCalendarData(selected, today time.Time, occ map[time.Time][]*store.Event, done []*store.DoneGoal) CalendarData {
	month := time.Date(selected.Year(), selected.Month(), 1, 0, 0, 0, 0, time.UTC)
	d := CalendarData{Month: month, Selected: selected, Today: today, DayEvents: occ[selected], Done: done}
	for day := GridStart(month); ; {
		week := make([]CalDay, 7)
		for i := range week {
			evs := occ[day]
			cd := CalDay{Date: day, Events: evs}
			if len(evs) > maxCellEvents {
				cd.Events, cd.More = evs[:maxCellEvents-1], len(evs)-maxCellEvents+1
			}
			week[i] = cd
			day = day.AddDate(0, 0, 1)
		}
		d.Weeks = append(d.Weeks, week)
		if day.Month() != month.Month() {
			break
		}
	}
	return d
}

// GridStart is the Monday on or before the first of month.
func GridStart(month time.Time) time.Time {
	return month.AddDate(0, 0, -((int(month.Weekday()) + 6) % 7))
}

// GridEnd is the Sunday on or after the last day of month.
func GridEnd(month time.Time) time.Time {
	last := month.AddDate(0, 1, -1)
	return last.AddDate(0, 0, (7-int(last.Weekday()))%7)
}

func (d CalendarData) inMonth(day time.Time) bool { return day.Month() == d.Month.Month() }

// shiftMonth moves the selection by n months, keeping the day of the month
// (clamped), or landing on today when that month contains it.
func (d CalendarData) shiftMonth(n int) time.Time {
	first := d.Month.AddDate(0, n, 0)
	if first.Year() == d.Today.Year() && first.Month() == d.Today.Month() {
		return d.Today
	}
	last := first.AddDate(0, 1, -1).Day()
	return first.AddDate(0, 0, min(d.Selected.Day(), last)-1)
}

func (d CalendarData) points() int {
	n := 0
	for _, g := range d.Done {
		n += g.Points
	}
	return n
}

var weekdays = []struct{ Long, Short string }{
	{"Mon", "M"}, {"Tue", "T"}, {"Wed", "W"}, {"Thu", "T"}, {"Fri", "F"}, {"Sat", "S"}, {"Sun", "S"},
}

func dayParam(t time.Time) string { return t.Format(store.DateLayout) }
func calURL(t time.Time) string   { return "/calendar?d=" + dayParam(t) }
func newEventURL(t time.Time) string {
	return "/calendar/events/new?d=" + dayParam(t)
}
func eventURL(e *store.Event, suffix string) string {
	return fmt.Sprintf("/calendar/events/%d%s", e.ID, suffix)
}

func monthTitle(t time.Time) string { return t.Format("January 2006") }

// dayTitle is "December 12", with the year when it isn't this year.
func dayTitle(t, today time.Time) string {
	if t.Year() != today.Year() {
		return t.Format("January 2, 2006")
	}
	return t.Format("January 2")
}

func dayLabel(t time.Time) string { return t.Format("Monday, January 2, 2006") }

func eventColor(e *store.Event) string { return "c-" + e.Color }

func eventDay(e *store.Event, fallback time.Time) string {
	if e == nil {
		return dayParam(fallback)
	}
	return dayParam(e.Day)
}

func eventTime(e *store.Event) string {
	if e == nil {
		return ""
	}
	return e.Time
}
