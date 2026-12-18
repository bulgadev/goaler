package api

import "testing"

func TestTodayFreshAndNextReset(t *testing.T) {
	today := Today{
		Points: Points{Total: 100, Today: 30},
		DayEnd: 1000,
		Goals: []Goal{
			{ID: 1, Title: "Once done", Kind: KindOnce, Done: true, ExpiresAt: 1000},
			{ID: 2, Title: "Once never", Kind: KindOnce, Done: true, ExpiresAt: 0},
			{ID: 3, Title: "Daily done", Kind: KindDaily, Done: true, PeriodEnd: 1000},
			{ID: 4, Title: "Weekly done", Kind: KindWeekly, Done: true, PeriodEnd: 5000},
			{ID: 5, Title: "Once 3d", Kind: KindOnce, Done: true, ExpiresAt: 3000},
		},
	}

	// Before 1000: nothing changes; next reset is 1000.
	if got := today.NextReset(500); got != 1000 {
		t.Fatalf("NextReset(500) = %d, want 1000", got)
	}
	if f := today.Fresh(500); len(f.Goals) != 5 || !f.Goals[0].Done || !f.Goals[2].Done {
		t.Fatalf("Fresh(500) = %+v", f)
	}

	// At 1000: ID 1 drops, ID 3 resets, Today points reset, ID 2/4/5 stay; next reset is 3000.
	f := today.Fresh(1000)
	if f.Points.Today != 0 || f.Points.Total != 100 {
		t.Fatalf("Fresh(1000) points = %+v", f.Points)
	}
	if len(f.Goals) != 4 {
		t.Fatalf("Fresh(1000) len(Goals) = %d, want 4", len(f.Goals))
	}
	for _, g := range f.Goals {
		if g.ID == 1 {
			t.Fatal("expired once goal 1 should be dropped")
		}
		if g.ID == 3 && g.Done {
			t.Fatal("daily goal 3 should reset")
		}
		if g.ID == 4 && !g.Done {
			t.Fatal("weekly goal 4 should still be done")
		}
	}
	if got := today.NextReset(1000); got != 3000 {
		t.Fatalf("NextReset(1000) = %d, want 3000", got)
	}
}
