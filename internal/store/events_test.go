package store

import (
	"errors"
	"testing"
	"time"
)

func day(s string) time.Time {
	d, ok := ParseDay(s)
	if !ok {
		panic(s)
	}
	return d
}

func TestEventsCRUDAndEncryption(t *testing.T) {
	s, us, _ := newTestStore(t)

	if on, err := s.CalendarEnabled(us.UserID()); err != nil || on {
		t.Fatalf("calendar should start off: %v %v", on, err)
	}
	if err := s.SetCalendarEnabled(us.UserID(), true); err != nil {
		t.Fatal(err)
	}
	if on, _ := s.CalendarEnabled(us.UserID()); !on {
		t.Fatal("calendar did not turn on")
	}

	e, err := us.CreateEvent(EventInput{Title: "Dentist appointment", Day: day("2026-12-15"), Time: "09:30", Color: "blue"})
	if err != nil {
		t.Fatal(err)
	}
	if e.Title != "Dentist appointment" || !e.Day.Equal(day("2026-12-15")) || e.Time != "09:30" || e.Color != "blue" || e.Repeat != RepeatNone {
		t.Fatalf("created %+v", e)
	}
	e, err = us.UpdateEvent(e.ID, EventInput{Title: "Dentist", Day: day("2026-12-16"), Color: "nope", Repeat: RepeatYearly})
	if err != nil {
		t.Fatal(err)
	}
	if e.Title != "Dentist" || e.Time != "" || e.Color != "default" || e.Repeat != RepeatYearly {
		t.Fatalf("updated %+v", e)
	}

	for _, bad := range []EventInput{
		{Title: " ", Day: day("2026-12-16")},
		{Title: "x"},
		{Title: "x", Day: day("2026-12-16"), Time: "9:30"},
		{Title: "x", Day: day("2026-12-16"), Time: "25:00"},
		{Title: "x", Day: day("2026-12-16"), Repeat: "daily"},
	} {
		if _, err := us.CreateEvent(bad); err == nil {
			t.Errorf("CreateEvent(%+v) accepted", bad)
		}
	}

	// Another user can neither see nor touch it.
	_, bob := newEncryptedUser(t, s, "bob", "", "UTC")
	if _, err := bob.Event(e.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("bob read alice's event: %v", err)
	}
	if _, err := bob.UpdateEvent(e.ID, EventInput{Title: "x", Day: day("2026-12-16")}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("bob updated alice's event: %v", err)
	}
	if evs, _ := bob.Events(); len(evs) != 0 {
		t.Fatalf("bob sees %d events", len(evs))
	}

	assertNoPlaintext(t, s, "Dentist", "2026-12-16")

	if err := us.DeleteEvent(e.ID); err != nil {
		t.Fatal(err)
	}
	if evs, _ := us.Events(); len(evs) != 0 {
		t.Fatalf("event not deleted: %d left", len(evs))
	}
}

func TestEventOccurrences(t *testing.T) {
	once := &Event{ID: 1, Title: "Once", Day: day("2026-12-10")}
	weekly := &Event{ID: 2, Title: "Gym", Day: day("2026-12-07"), Time: "18:00", Repeat: RepeatWeekly} // Monday
	monthly := &Event{ID: 3, Title: "Rent", Day: day("2026-01-31"), Repeat: RepeatMonthly}
	leap := &Event{ID: 4, Title: "Leap birthday", Day: day("2024-02-29"), Repeat: RepeatYearly}
	early := &Event{ID: 5, Title: "Standup", Day: day("2026-12-07"), Time: "09:00", Repeat: RepeatWeekly}

	cases := []struct {
		e    *Event
		on   string
		want bool
	}{
		{once, "2026-12-10", true},
		{once, "2026-12-11", false},
		{weekly, "2026-11-30", false}, // before the series starts
		{weekly, "2026-12-14", true},
		{weekly, "2026-12-15", false},
		{monthly, "2026-02-28", false}, // no Feb 31: skipped
		{monthly, "2026-03-31", true},
		{monthly, "2026-04-30", false},
		{leap, "2025-02-28", false},
		{leap, "2028-02-29", true},
	}
	for _, c := range cases {
		if got := c.e.OccursOn(day(c.on)); got != c.want {
			t.Errorf("%s on %s = %v, want %v", c.e.Title, c.on, got, c.want)
		}
	}

	occ := Occurrences([]*Event{weekly, once, early, monthly}, day("2026-12-01"), day("2026-12-31"))
	if got := occ[day("2026-12-14")]; len(got) != 2 || got[0] != early || got[1] != weekly {
		t.Fatalf("Dec 14 = %v, want standup then gym", titles(got))
	}
	if got := occ[day("2026-12-31")]; len(got) != 1 || got[0] != monthly {
		t.Fatalf("Dec 31 = %v", titles(got))
	}
	if got := occ[day("2026-12-10")]; len(got) != 1 || got[0] != once {
		t.Fatalf("Dec 10 = %v", titles(got))
	}
	if _, ok := occ[day("2026-12-11")]; ok {
		t.Fatal("Dec 11 should be empty")
	}
}

func titles(evs []*Event) []string {
	out := make([]string, len(evs))
	for i, e := range evs {
		out[i] = e.Title
	}
	return out
}

func TestDoneOnUsesLocalDay(t *testing.T) {
	s, _, c := newTestStore(t)
	_, us := newEncryptedUser(t, s, "saopaulo", "", "America/Sao_Paulo")

	water, _ := us.CreateGoal("Water", KindRepeat, 5)
	walk, _ := us.CreateGoal("Walk", KindDaily, 20)
	gone, _ := us.CreateGoal("Gone", KindOnce, 50)

	// 2026-12-09 10:00 UTC is 07:00 in São Paulo.
	us.Complete(walk.ID)
	c.t = c.t.Add(time.Minute)
	us.Complete(water.ID)
	us.Complete(water.ID)
	us.Complete(gone.ID)
	us.DeleteGoal(gone.ID)
	// 2026-12-10 01:00 UTC is still Dec 9, 22:00 in São Paulo.
	c.t = time.Date(2026, 12, 10, 1, 0, 0, 0, time.UTC)
	us.Complete(water.ID)

	got, err := us.DoneOn(day("2026-12-09"))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Title != "Walk" || got[0].Points != 20 || got[1].Title != "Water" || got[1].Count != 3 || got[1].Points != 15 {
		t.Fatalf("DoneOn = %+v", got)
	}
	if got, _ := us.DoneOn(day("2026-12-10")); len(got) != 0 {
		t.Fatalf("Dec 10 should be empty, got %+v", got)
	}
	if !us.Today().Equal(day("2026-12-09")) {
		t.Fatalf("Today = %v", us.Today())
	}
}
