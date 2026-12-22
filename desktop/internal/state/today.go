package state

import (
	"slices"
	"sort"

	"goaler/desktop/internal/api"
)

// Slices in Today are replaced, never changed in place: the disk worker may
// still be writing an older copy.

func (a *App) patchGoal(id int64, f func(api.Goal) api.Goal, pointsDelta int) {
	if a.Today == nil {
		return
	}
	t := *a.Today
	t.Points.Total += pointsDelta
	t.Points.Today += pointsDelta
	t.Goals = slices.Clone(t.Goals)
	for i, g := range t.Goals {
		if g.ID == id {
			t.Goals[i] = f(g)
		}
	}
	a.Today = &t
}

func (a *App) applyResult(r api.GoalResult) {
	if a.Today == nil {
		return
	}
	t := *a.Today
	t.Points = r.Points
	t.Goals = slices.Clone(t.Goals)
	for i, g := range t.Goals {
		if g.ID == r.Goal.ID {
			t.Goals[i] = r.Goal
		}
	}
	a.Today = &t
	a.persistToday()
}

// goalCall sends a check-off in order with the others and shows the result
// (or undoes the optimistic change).
func (a *App) goalCall(call func() (api.GoalResult, error), revert func()) {
	tok := a.Token()
	a.goals <- func() {
		r, err := call()
		a.Post(func() {
			if tok != a.Token() {
				return
			}
			if err != nil {
				revert()
				a.Fail(err, false)
				return
			}
			a.applyResult(r)
		})
	}
}

// SetDone checks or unchecks a once/daily/weekly goal, showing it at once.
func (a *App) SetDone(g api.Goal, done bool) {
	delta := g.Points
	if !done {
		delta = -delta
	}
	count := 0
	if done {
		count = 1
	}
	a.patchGoal(g.ID, func(x api.Goal) api.Goal { x.Done, x.Count = done, count; return x }, delta)
	a.goalCall(func() (api.GoalResult, error) {
		if done {
			return a.API.CompleteGoal(g.ID)
		}
		return a.API.UndoGoal(g.ID)
	}, func() {
		a.patchGoal(g.ID, func(x api.Goal) api.Goal { x.Done, x.Count = !done, 1-count; return x }, -delta)
	})
}

// AddOne adds (or removes) one completion of a repeat goal for today.
func (a *App) AddOne(g api.Goal, add bool) {
	if !add && g.Count == 0 {
		return
	}
	step, delta := 1, g.Points
	if !add {
		step, delta = -1, -g.Points
	}
	a.patchGoal(g.ID, func(x api.Goal) api.Goal { x.Count += step; return x }, delta)
	a.goalCall(func() (api.GoalResult, error) {
		if add {
			return a.API.CompleteGoal(g.ID)
		}
		return a.API.UndoGoal(g.ID)
	}, func() {
		a.patchGoal(g.ID, func(x api.Goal) api.Goal { x.Count -= step; return x }, -delta)
	})
}

// SaveGoal creates (id 0) or updates a goal; done(false) on failure.
func (a *App) SaveGoal(id int64, title, kind string, points int, done func(bool)) {
	if id == 0 {
		Async(a, func() (api.Goal, error) { return a.API.CreateGoal(title, kind, points) }, func(g api.Goal, err error) {
			if err != nil {
				a.Fail(err, false)
				done(false)
				return
			}
			if a.Today != nil {
				t := *a.Today
				t.Goals = append([]api.Goal{g}, t.Goals...)
				a.Today = &t
				a.persistToday()
			}
			done(true)
		})
		return
	}
	Async(a, func() (api.GoalResult, error) { return a.API.UpdateGoal(id, title, kind, points) }, func(r api.GoalResult, err error) {
		if err != nil {
			a.Fail(err, false)
			done(false)
			return
		}
		a.applyResult(r)
		done(true)
	})
}

func (a *App) DeleteGoal(id int64, done func(bool)) {
	Async(a, func() (api.Points, error) { return a.API.DeleteGoal(id) }, func(p api.Points, err error) {
		if err != nil {
			a.Fail(err, false)
			done(false)
			return
		}
		if a.Today != nil {
			t := *a.Today
			t.Points = p
			t.Goals = slices.DeleteFunc(slices.Clone(t.Goals), func(g api.Goal) bool { return g.ID == id })
			a.Today = &t
			a.persistToday()
		}
		done(true)
	})
}

// SetHideDoneRecurring hides or shows completed recurring (daily/weekly) goals,
// updating locally at once and persisting on the server.
func (a *App) SetHideDoneRecurring(hide bool) {
	prev := false
	if a.Today != nil {
		prev = a.Today.HideDoneRecurring
		t := *a.Today
		t.HideDoneRecurring = hide
		a.Today = &t
		a.persistToday()
	}
	if a.User != nil {
		u := *a.User
		u.HideDoneRecurring = hide
		a.SetUser(u)
	}
	Async(a, func() (api.User, error) { return a.API.SetHideDoneRecurring(hide) }, func(u api.User, err error) {
		if err != nil {
			if a.Today != nil {
				t := *a.Today
				t.HideDoneRecurring = prev
				a.Today = &t
				a.persistToday()
			}
			if a.User != nil {
				cur := *a.User
				cur.HideDoneRecurring = prev
				a.SetUser(cur)
			}
			a.Fail(err, false)
			return
		}
		a.SetUser(u)
		if a.Today != nil {
			t := *a.Today
			t.HideDoneRecurring = u.HideDoneRecurring
			a.Today = &t
			a.persistToday()
		}
	})
}

// ---- sticky notes ----

func (a *App) setNotes(f func([]api.Note) []api.Note) {
	if a.Today == nil {
		return
	}
	t := *a.Today
	notes := f(slices.Clone(t.Notes))
	// Same order as the server: pinned first, then most recently edited.
	sort.SliceStable(notes, func(i, j int) bool {
		x, y := notes[i], notes[j]
		if x.Pinned != y.Pinned {
			return x.Pinned
		}
		if x.UpdatedAt != y.UpdatedAt {
			return x.UpdatedAt > y.UpdatedAt
		}
		return x.ID > y.ID
	})
	t.Notes = notes
	a.Today = &t
	a.persistToday()
}

// SaveNote creates (id 0) or updates a sticky note; an emptied note is
// deleted. done(false) on failure.
func (a *App) SaveNote(id int64, title, body, color string, pinned bool, images []api.Image, done func(bool)) {
	empty := title == "" && body == "" && len(images) == 0
	ids := make([]string, len(images))
	for i, img := range images {
		ids[i] = img.ID
	}
	if id == 0 {
		if empty {
			done(true)
			return
		}
		Async(a, func() (api.Note, error) { return a.API.CreateNote(title, body, color, pinned, ids) }, func(n api.Note, err error) {
			if err != nil {
				a.Fail(err, false)
				done(false)
				return
			}
			a.setNotes(func(l []api.Note) []api.Note { return append([]api.Note{n}, l...) })
			done(true)
		})
		return
	}
	Async(a, func() (*api.Note, error) { return a.API.UpdateNote(id, title, body, color, pinned, ids) }, func(n *api.Note, err error) {
		if err != nil {
			a.Fail(err, false)
			done(false)
			return
		}
		a.setNotes(func(l []api.Note) []api.Note {
			if n == nil {
				return slices.DeleteFunc(l, func(x api.Note) bool { return x.ID == id })
			}
			for i := range l {
				if l[i].ID == id {
					l[i] = *n
				}
			}
			return l
		})
		done(true)
	})
}

func (a *App) DeleteNote(id int64, done func(bool)) {
	Async(a, func() (struct{}, error) { return struct{}{}, a.API.DeleteNote(id) }, func(_ struct{}, err error) {
		if err != nil {
			a.Fail(err, false)
			done(false)
			return
		}
		a.setNotes(func(l []api.Note) []api.Note {
			return slices.DeleteFunc(l, func(x api.Note) bool { return x.ID == id })
		})
		done(true)
	})
}

// TogglePin pins or unpins a note from the grid.
func (a *App) TogglePin(n api.Note) {
	a.SaveNote(n.ID, n.Title, n.Body, n.Color, !n.Pinned, n.Images, func(bool) {})
}
