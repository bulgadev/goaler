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

const (
	settingOnceClear         = "once_clear"
	settingHideDoneRecurring = "hide_done_recurring"
)

// OnceClear controls when completed one-time goals drop off the active list.
// Completed goals and their completions stay in the database so points and
// calendar history are never lost.
type OnceClear string

const (
	OnceClearNextDay OnceClear = "next_day"
	OnceClear3Days   OnceClear = "3d"
	OnceClear7Days   OnceClear = "7d"
	OnceClear30Days  OnceClear = "30d"
	OnceClearNever   OnceClear = "never"
)

var OnceClearOptions = []OnceClear{
	OnceClearNextDay,
	OnceClear3Days,
	OnceClear7Days,
	OnceClear30Days,
	OnceClearNever,
}

func (o OnceClear) Valid() bool {
	for _, v := range OnceClearOptions {
		if o == v {
			return true
		}
	}
	return false
}

func (o OnceClear) Label() string {
	switch o {
	case OnceClearNextDay:
		return "Next day"
	case OnceClear3Days:
		return "After 3 days"
	case OnceClear7Days:
		return "After 7 days"
	case OnceClear30Days:
		return "After 30 days"
	case OnceClearNever:
		return "Never"
	}
	return string(o)
}

// Days is the number of local calendar days after completion before a done
// one-time goal disappears from the list, or 0 for never.
func (o OnceClear) Days() int {
	switch o {
	case OnceClearNextDay:
		return 1
	case OnceClear3Days:
		return 3
	case OnceClear7Days:
		return 7
	case OnceClear30Days:
		return 30
	case OnceClearNever:
		return 0
	}
	return 1
}

// OnceClear returns the user's setting for clearing completed one-time goals,
// defaulting to OnceClearNextDay.
func (s *Store) OnceClear(userID int64) (OnceClear, error) {
	v, err := s.Settings(userID).Get(settingOnceClear)
	if err != nil {
		return OnceClearNextDay, err
	}
	if oc := OnceClear(v); oc.Valid() {
		return oc, nil
	}
	return OnceClearNextDay, nil
}

func (s *Store) SetOnceClear(userID int64, v OnceClear) error {
	if !v.Valid() {
		return fmt.Errorf("invalid once_clear %q", v)
	}
	return s.Settings(userID).Set(settingOnceClear, string(v))
}

func (u *UserStore) OnceClear() (OnceClear, error) { return u.s.OnceClear(u.userID) }
func (u *UserStore) SetOnceClear(v OnceClear) error {
	return u.s.SetOnceClear(u.userID, v)
}

// HideDoneRecurring reports whether completed recurring (daily/weekly) goals
// are collapsed behind the hide toggle on the Todo card.
func (s *Store) HideDoneRecurring(userID int64) (bool, error) {
	v, err := s.Settings(userID).Get(settingHideDoneRecurring)
	return v == "1", err
}

func (s *Store) SetHideDoneRecurring(userID int64, hide bool) error {
	if hide {
		return s.Settings(userID).Set(settingHideDoneRecurring, "1")
	}
	return s.Settings(userID).Delete(settingHideDoneRecurring)
}

func (s *Store) ToggleHideDoneRecurring(userID int64) (bool, error) {
	cur, err := s.HideDoneRecurring(userID)
	if err != nil {
		return false, err
	}
	next := !cur
	return next, s.SetHideDoneRecurring(userID, next)
}

func (u *UserStore) HideDoneRecurring() (bool, error) { return u.s.HideDoneRecurring(u.userID) }
func (u *UserStore) SetHideDoneRecurring(hide bool) error {
	return u.s.SetHideDoneRecurring(u.userID, hide)
}
func (u *UserStore) ToggleHideDoneRecurring() (bool, error) {
	return u.s.ToggleHideDoneRecurring(u.userID)
}

type Goal struct {
	ID        int64
	Title     string
	Kind      Kind
	Points    int
	TagID     int64 // flag (tags.go), 0 = none
	CreatedAt time.Time

	// Derived for the current period.
	Done        bool      // once/daily/weekly: completed in current period
	CountToday  int       // repeat: completions today
	CompletedAt time.Time // latest completion time in current period (zero if not done or repeat)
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

// PeriodEnd is when a goal of kind k resets (done/count go back to zero):
// next local midnight for daily and repeat, next Monday 00:00 for weekly,
// zero time for once goals, which never reset.
func (u *UserStore) PeriodEnd(k Kind) time.Time {
	now := u.now()
	switch k {
	case KindDaily, KindRepeat:
		return startOfDay(now).AddDate(0, 0, 1)
	case KindWeekly:
		return startOfWeek(now).AddDate(0, 0, 7)
	}
	return time.Time{}
}

// OnceExpiresAt returns the local midnight when a completed one-time goal
// drops off the active list under mode, or the zero time if it does not expire.
func (u *UserStore) OnceExpiresAt(g *Goal, mode OnceClear) time.Time {
	if g == nil || g.Kind != KindOnce || !g.Done || g.CompletedAt.IsZero() {
		return time.Time{}
	}
	days := mode.Days()
	if days <= 0 {
		return time.Time{}
	}
	return startOfDay(g.CompletedAt.In(u.loc)).AddDate(0, 0, days)
}

func (u *UserStore) CreateGoal(title string, kind Kind, points int) (*Goal, error) {
	if !kind.Valid() {
		return nil, fmt.Errorf("invalid kind %q", kind)
	}
	if _, err := u.key(); err != nil {
		return nil, err
	}
	tx, err := u.s.db.Begin()
	if err != nil {
		return nil, fmt.Errorf("insert goal: %w", err)
	}
	defer tx.Rollback()
	res, err := tx.Exec(
		`INSERT INTO goals(user_id, title, kind, points, created_at) VALUES (?,?,?,?,?)`,
		u.userID, "", kind, points, u.s.now().Unix(),
	)
	if err != nil {
		return nil, fmt.Errorf("insert goal: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return nil, fmt.Errorf("insert goal: %w", err)
	}
	if err := u.sealColumns(tx, "goals", id, []string{"title"}, []string{title}); err != nil {
		return nil, fmt.Errorf("insert goal: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("insert goal: %w", err)
	}
	return u.Goal(id)
}

func (u *UserStore) UpdateGoal(id int64, title string, kind Kind, points int) (*Goal, error) {
	if !kind.Valid() {
		return nil, fmt.Errorf("invalid kind %q", kind)
	}
	sealed, err := u.seal("goals", "title", id, title)
	if err != nil {
		return nil, err
	}
	res, err := u.s.db.Exec(
		`UPDATE goals SET title=?, kind=?, points=? WHERE id=? AND user_id=?`,
		sealed, kind, points, id, u.userID,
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
	if _, err := u.key(); err != nil {
		return nil, err
	}
	g, err := u.scanGoal(u.s.db.QueryRow(
		`SELECT id, title, kind, points, COALESCE(tag_id, 0), created_at FROM goals WHERE id=? AND user_id=?`,
		id, u.userID,
	))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get goal: %w", err)
	}
	if err := u.fillState(g); err != nil {
		return nil, err
	}
	return g, nil
}

// scanGoal reads one goal row and decrypts its title.
func (u *UserStore) scanGoal(sc interface{ Scan(...any) error }) (*Goal, error) {
	g := &Goal{}
	var created int64
	var title string
	if err := sc.Scan(&g.ID, &title, &g.Kind, &g.Points, &g.TagID, &created); err != nil {
		return nil, err
	}
	var err error
	if g.Title, err = u.open("goals", "title", g.ID, title); err != nil {
		return nil, err
	}
	g.CreatedAt = time.Unix(created, 0)
	return g, nil
}

func (u *UserStore) fillState(g *Goal) error {
	var n int
	var maxAt int64
	err := u.s.db.QueryRow(
		`SELECT COUNT(*), COALESCE(MAX(completed_at), 0) FROM completions WHERE goal_id=? AND completed_at>=?`,
		g.ID, u.periodStart(g.Kind).Unix(),
	).Scan(&n, &maxAt)
	if err != nil {
		return fmt.Errorf("goal state: %w", err)
	}
	if g.Kind == KindRepeat {
		g.CountToday = n
	} else {
		g.Done = n > 0
		if g.Done && maxAt > 0 {
			g.CompletedAt = time.Unix(maxAt, 0)
		}
	}
	return nil
}

// Goals lists active goals for the user, open ones first, then newest first.
// Completed one-time goals past the user's OnceClear window are omitted (their
// rows and completions remain in the database so points and history stay intact).
func (u *UserStore) Goals() ([]*Goal, error) {
	if _, err := u.key(); err != nil {
		return nil, err
	}
	onceClear, err := u.OnceClear()
	if err != nil {
		return nil, err
	}
	rows, err := u.s.db.Query(
		`SELECT id, title, kind, points, COALESCE(tag_id, 0), created_at FROM goals WHERE user_id=? ORDER BY id DESC`,
		u.userID,
	)
	if err != nil {
		return nil, fmt.Errorf("list goals: %w", err)
	}
	var all []*Goal
	for rows.Next() {
		g, err := u.scanGoal(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		all = append(all, g)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	now := u.now()
	goals := make([]*Goal, 0, len(all))
	for _, g := range all {
		if err := u.fillState(g); err != nil {
			return nil, err
		}
		if exp := u.OnceExpiresAt(g, onceClear); !exp.IsZero() && !now.Before(exp) {
			continue
		}
		goals = append(goals, g)
	}
	sort.SliceStable(goals, func(i, j int) bool { return !goals[i].Done && goals[j].Done })
	return goals, nil
}

// execer is the common subset of *sql.DB and *sql.Tx used by goal writes.
type execer interface {
	Exec(query string, args ...any) (sql.Result, error)
	QueryRow(query string, args ...any) *sql.Row
}

// Complete records a completion. For non-repeat goals already done in the
// current period it's a no-op. The check and the insert are one statement, so
// concurrent requests can never pay a once/daily/weekly goal twice.
func (u *UserStore) Complete(id int64) (*Goal, error) {
	if _, err := u.key(); err != nil {
		return nil, err
	}
	if err := u.complete(u.s.db, id); err != nil {
		return nil, err
	}
	return u.Goal(id)
}

func (u *UserStore) complete(db execer, id int64) error {
	var kind Kind
	err := db.QueryRow(`SELECT kind FROM goals WHERE id=? AND user_id=?`, id, u.userID).Scan(&kind)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("complete: %w", err)
	}
	// periodStart depends on the kind read above; the kind check is repeated in
	// SQL so a concurrent kind change can only make this a no-op, never a double pay.
	if _, err := db.Exec(`INSERT INTO completions(goal_id, points, completed_at)
		SELECT g.id, g.points, ?
		FROM goals g
		WHERE g.id = ? AND g.user_id = ? AND g.kind = ?
		  AND (g.kind = 'repeat' OR NOT EXISTS (
		    SELECT 1 FROM completions c WHERE c.goal_id = g.id AND c.completed_at >= ?
		  ))`,
		u.s.now().Unix(), id, u.userID, kind, u.periodStart(kind).Unix(),
	); err != nil {
		return fmt.Errorf("complete: %w", err)
	}
	return nil
}

// Undo removes completions within the current period: the latest one for
// repeat goals, all of them otherwise (so a goal switched from repeat to daily
// with several completions today unchecks in one click).
func (u *UserStore) Undo(id int64) (*Goal, error) {
	if _, err := u.key(); err != nil {
		return nil, err
	}
	if err := u.undo(u.s.db, id); err != nil {
		return nil, err
	}
	return u.Goal(id)
}

func (u *UserStore) undo(db execer, id int64) error {
	var kind Kind
	err := db.QueryRow(`SELECT kind FROM goals WHERE id=? AND user_id=?`, id, u.userID).Scan(&kind)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("undo: %w", err)
	}
	since := u.periodStart(kind).Unix()
	if kind == KindRepeat {
		_, err = db.Exec(`DELETE FROM completions WHERE id = (
			SELECT id FROM completions WHERE goal_id=? AND completed_at>=? ORDER BY completed_at DESC, id DESC LIMIT 1)`,
			id, since)
	} else {
		_, err = db.Exec(`DELETE FROM completions WHERE goal_id=? AND completed_at>=?`, id, since)
	}
	if err != nil {
		return fmt.Errorf("undo: %w", err)
	}
	return nil
}

// Toggle completes an open goal or undoes a done one (non-repeat goals). The
// state read and the write share one transaction so concurrent toggles cannot race.
func (u *UserStore) Toggle(id int64) (*Goal, error) {
	if _, err := u.key(); err != nil {
		return nil, err
	}
	tx, err := u.s.db.Begin()
	if err != nil {
		return nil, fmt.Errorf("toggle: %w", err)
	}
	defer tx.Rollback()

	var kind Kind
	err = tx.QueryRow(`SELECT kind FROM goals WHERE id=? AND user_id=?`, id, u.userID).Scan(&kind)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("toggle: %w", err)
	}
	var n int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM completions WHERE goal_id=? AND completed_at>=?`,
		id, u.periodStart(kind).Unix()).Scan(&n); err != nil {
		return nil, fmt.Errorf("toggle: %w", err)
	}
	if kind != KindRepeat && n > 0 {
		err = u.undo(tx, id)
	} else {
		err = u.complete(tx, id)
	}
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("toggle: %w", err)
	}
	return u.Goal(id)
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
