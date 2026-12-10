package store

import (
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"time"
)

type Kind string

const (
	KindOnce   Kind = "once"
	KindDaily  Kind = "daily"
	KindWeekly Kind = "weekly"
	KindRepeat Kind = "repeat"
)

var Kinds = []Kind{KindOnce, KindDaily, KindWeekly, KindRepeat}

func (k Kind) Valid() bool {
	for _, v := range Kinds {
		if k == v {
			return true
		}
	}
	return false
}

func (k Kind) Label() string {
	switch k {
	case KindOnce:
		return "Once"
	case KindDaily:
		return "Daily"
	case KindWeekly:
		return "Weekly"
	case KindRepeat:
		return "Repeat"
	}
	return string(k)
}

type Goal struct {
	ID        int64
	Title     string
	Kind      Kind
	Points    int
	CreatedAt time.Time

	// Derived for the current period.
	Done       bool // once/daily/weekly: completed in current period
	CountToday int  // repeat: completions today
}

type Points struct {
	Total int
	Today int
}

// periodStart is the start of the window in which a completion counts as "done".
// For once goals it's the zero time (any completion ever).
func (u *UserStore) periodStart(k Kind) time.Time {
	now := u.now()
	switch k {
	case KindDaily, KindRepeat:
		return startOfDay(now)
	case KindWeekly:
		return startOfWeek(now)
	}
	return time.Unix(0, 0)
}

func (u *UserStore) CreateGoal(title string, kind Kind, points int) (*Goal, error) {
	if !kind.Valid() {
		return nil, fmt.Errorf("invalid kind %q", kind)
	}
	res, err := u.s.db.Exec(
		`INSERT INTO goals(user_id, title, kind, points, created_at) VALUES (?,?,?,?,?)`,
		u.userID, title, kind, points, u.s.now().Unix(),
	)
	if err != nil {
		return nil, fmt.Errorf("insert goal: %w", err)
	}
	id, _ := res.LastInsertId()
	return u.Goal(id)
}

func (u *UserStore) UpdateGoal(id int64, title string, kind Kind, points int) (*Goal, error) {
	if !kind.Valid() {
		return nil, fmt.Errorf("invalid kind %q", kind)
	}
	res, err := u.s.db.Exec(
		`UPDATE goals SET title=?, kind=?, points=? WHERE id=? AND user_id=?`,
		title, kind, points, id, u.userID,
	)
	if err != nil {
		return nil, fmt.Errorf("update goal: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, ErrNotFound
	}
	return u.Goal(id)
}

func (u *UserStore) DeleteGoal(id int64) error {
	_, err := u.s.db.Exec(`DELETE FROM goals WHERE id=? AND user_id=?`, id, u.userID)
	return err
}

func (u *UserStore) Goal(id int64) (*Goal, error) {
	g := &Goal{}
	var created int64
	err := u.s.db.QueryRow(
		`SELECT id, title, kind, points, created_at FROM goals WHERE id=? AND user_id=?`,
		id, u.userID,
	).Scan(&g.ID, &g.Title, &g.Kind, &g.Points, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get goal: %w", err)
	}
	g.CreatedAt = time.Unix(created, 0)
	if err := u.fillState(g); err != nil {
		return nil, err
	}
	return g, nil
}

func (u *UserStore) fillState(g *Goal) error {
	var n int
	err := u.s.db.QueryRow(
		`SELECT COUNT(*) FROM completions WHERE goal_id=? AND completed_at>=?`,
		g.ID, u.periodStart(g.Kind).Unix(),
	).Scan(&n)
	if err != nil {
		return fmt.Errorf("goal state: %w", err)
	}
	if g.Kind == KindRepeat {
		g.CountToday = n
	} else {
		g.Done = n > 0
	}
	return nil
}

// Goals lists all goals for the user, open ones first, then newest first.
func (u *UserStore) Goals() ([]*Goal, error) {
	rows, err := u.s.db.Query(
		`SELECT id, title, kind, points, created_at FROM goals WHERE user_id=? ORDER BY id DESC`,
		u.userID,
	)
	if err != nil {
		return nil, fmt.Errorf("list goals: %w", err)
	}
	var goals []*Goal
	for rows.Next() {
		g := &Goal{}
		var created int64
		if err := rows.Scan(&g.ID, &g.Title, &g.Kind, &g.Points, &created); err != nil {
			rows.Close()
			return nil, err
		}
		g.CreatedAt = time.Unix(created, 0)
		goals = append(goals, g)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for _, g := range goals {
		if err := u.fillState(g); err != nil {
			return nil, err
		}
	}
	sort.SliceStable(goals, func(i, j int) bool { return !goals[i].Done && goals[j].Done })
	return goals, nil
}

// Complete records a completion. For non-repeat goals already done in the
// current period it's a no-op.
func (u *UserStore) Complete(id int64) (*Goal, error) {
	g, err := u.Goal(id)
	if err != nil {
		return nil, err
	}
	if g.Done {
		return g, nil
	}
	if _, err := u.s.db.Exec(
		`INSERT INTO completions(goal_id, points, completed_at) VALUES (?,?,?)`,
		g.ID, g.Points, u.s.now().Unix(),
	); err != nil {
		return nil, fmt.Errorf("complete: %w", err)
	}
	return u.Goal(id)
}

// Undo removes the latest completion within the current period.
func (u *UserStore) Undo(id int64) (*Goal, error) {
	g, err := u.Goal(id)
	if err != nil {
		return nil, err
	}
	_, err = u.s.db.Exec(`DELETE FROM completions WHERE id = (
		SELECT id FROM completions WHERE goal_id=? AND completed_at>=? ORDER BY completed_at DESC, id DESC LIMIT 1)`,
		g.ID, u.periodStart(g.Kind).Unix())
	if err != nil {
		return nil, fmt.Errorf("undo: %w", err)
	}
	return u.Goal(id)
}

// Toggle completes an open goal or undoes a done one (non-repeat goals).
func (u *UserStore) Toggle(id int64) (*Goal, error) {
	g, err := u.Goal(id)
	if err != nil {
		return nil, err
	}
	if g.Done {
		return u.Undo(id)
	}
	return u.Complete(id)
}

func (u *UserStore) Points() (Points, error) {
	var p Points
	err := u.s.db.QueryRow(`SELECT
		COALESCE(SUM(c.points),0),
		COALESCE(SUM(CASE WHEN c.completed_at>=? THEN c.points ELSE 0 END),0)
		FROM completions c
		JOIN goals g ON g.id = c.goal_id
		WHERE g.user_id=?`, startOfDay(u.now()).Unix(), u.userID).Scan(&p.Total, &p.Today)
	if err != nil {
		return p, fmt.Errorf("points: %w", err)
	}
	return p, nil
}
