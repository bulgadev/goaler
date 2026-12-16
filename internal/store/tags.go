package store

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

// Flags are small colored tags a goal can carry (one per goal). A hidden
// flag hides its goals from the Todo list; the goals themselves, and the
// points they pay, are untouched.

// TagColors are the flag colors, in hue order (tapping a flag steps through them).
var TagColors = []string{"red", "orange", "yellow", "green", "teal", "blue", "purple", "pink"}

// newTagColors is the order new flags take colors in: far-apart hues first,
// so the first few flags are easy to tell apart.
var newTagColors = []string{"red", "blue", "green", "yellow", "purple", "teal", "orange", "pink"}

// MaxTagName is the longest flag name, in characters.
const MaxTagName = 40

// MaxTags caps how many flags one account can have.
const MaxTags = 50

// ErrTooManyTags is returned by CreateTag past MaxTags.
var ErrTooManyTags = errors.New("too many flags")

type Tag struct {
	ID        int64
	Name      string
	Color     string
	Hidden    bool
	CreatedAt time.Time
}

func validTagColor(c string) bool {
	for _, v := range TagColors {
		if c == v {
			return true
		}
	}
	return false
}

// NextTagColor is the color after c in TagColors, wrapping around.
func NextTagColor(c string) string {
	for i, v := range TagColors {
		if v == c {
			return TagColors[(i+1)%len(TagColors)]
		}
	}
	return TagColors[0]
}

// NewTagColor is the color CreateTag gives a new flag next to tags: the
// first color in newTagColors that no flag uses yet.
func NewTagColor(tags []*Tag) string {
	used := map[string]bool{}
	for _, t := range tags {
		used[t.Color] = true
	}
	for _, c := range newTagColors {
		if !used[c] {
			return c
		}
	}
	return newTagColors[len(tags)%len(newTagColors)]
}

// CleanTagName trims a flag name and cuts it to MaxTagName characters.
func CleanTagName(name string) string {
	name = strings.Join(strings.Fields(name), " ")
	if utf8.RuneCountInString(name) > MaxTagName {
		name = string([]rune(name)[:MaxTagName])
	}
	return name
}

func (u *UserStore) scanTag(sc interface{ Scan(...any) error }) (*Tag, error) {
	t := &Tag{}
	var name string
	var created int64
	if err := sc.Scan(&t.ID, &name, &t.Color, &t.Hidden, &created); err != nil {
		return nil, err
	}
	var err error
	if t.Name, err = u.open("tags", "name", t.ID, name); err != nil {
		return nil, err
	}
	t.CreatedAt = time.Unix(created, 0)
	return t, nil
}

// Tags lists the user's flags, oldest first.
func (u *UserStore) Tags() ([]*Tag, error) {
	if _, err := u.key(); err != nil {
		return nil, err
	}
	rows, err := u.s.db.Query(
		`SELECT id, name, color, hidden, created_at FROM tags WHERE user_id=? ORDER BY id`, u.userID)
	if err != nil {
		return nil, fmt.Errorf("list flags: %w", err)
	}
	defer rows.Close()
	var tags []*Tag
	for rows.Next() {
		t, err := u.scanTag(rows)
		if err != nil {
			return nil, err
		}
		tags = append(tags, t)
	}
	return tags, rows.Err()
}

func (u *UserStore) Tag(id int64) (*Tag, error) {
	if _, err := u.key(); err != nil {
		return nil, err
	}
	t, err := u.scanTag(u.s.db.QueryRow(
		`SELECT id, name, color, hidden, created_at FROM tags WHERE id=? AND user_id=?`, id, u.userID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get flag: %w", err)
	}
	return t, nil
}

// CreateTag adds a flag. An existing flag with the same name (ignoring
// case) is returned instead of a duplicate. An invalid or empty color takes
// the first color no flag uses yet.
func (u *UserStore) CreateTag(name, color string) (*Tag, error) {
	name = CleanTagName(name)
	if name == "" {
		return nil, errors.New("flag name required")
	}
	tags, err := u.Tags()
	if err != nil {
		return nil, err
	}
	for _, t := range tags {
		if strings.EqualFold(t.Name, name) {
			return t, nil
		}
	}
	if len(tags) >= MaxTags {
		return nil, ErrTooManyTags
	}
	if !validTagColor(color) {
		color = NewTagColor(tags)
	}
	tx, err := u.s.db.Begin()
	if err != nil {
		return nil, fmt.Errorf("insert flag: %w", err)
	}
	defer tx.Rollback()
	res, err := tx.Exec(`INSERT INTO tags(user_id, name, color, created_at) VALUES (?,?,?,?)`,
		u.userID, "", color, u.s.now().Unix())
	if err != nil {
		return nil, fmt.Errorf("insert flag: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return nil, fmt.Errorf("insert flag: %w", err)
	}
	if err := u.sealColumns(tx, "tags", id, []string{"name"}, []string{name}); err != nil {
		return nil, fmt.Errorf("insert flag: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("insert flag: %w", err)
	}
	return u.Tag(id)
}

// UpdateTag renames and recolors a flag. An empty name keeps the old one and
// an invalid color keeps the old color.
func (u *UserStore) UpdateTag(id int64, name, color string) (*Tag, error) {
	cur, err := u.Tag(id)
	if err != nil {
		return nil, err
	}
	if name = CleanTagName(name); name == "" {
		name = cur.Name
	}
	if !validTagColor(color) {
		color = cur.Color
	}
	sealed, err := u.seal("tags", "name", id, name)
	if err != nil {
		return nil, err
	}
	res, err := u.s.db.Exec(`UPDATE tags SET name=?, color=? WHERE id=? AND user_id=?`, sealed, color, id, u.userID)
	if err != nil {
		return nil, fmt.Errorf("update flag: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, ErrNotFound
	}
	return u.Tag(id)
}

// ToggleTagHidden shows or hides the goals carrying a flag.
func (u *UserStore) ToggleTagHidden(id int64) error {
	res, err := u.s.db.Exec(`UPDATE tags SET hidden = 1 - hidden WHERE id=? AND user_id=?`, id, u.userID)
	if err != nil {
		return fmt.Errorf("hide flag: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// SetTagHidden shows (false) or hides (true) the goals carrying a flag.
func (u *UserStore) SetTagHidden(id int64, hidden bool) error {
	_, err := u.s.db.Exec(`UPDATE tags SET hidden=? WHERE id=? AND user_id=?`, hidden, id, u.userID)
	if err != nil {
		return fmt.Errorf("hide flag: %w", err)
	}
	return nil
}

// DeleteTag removes a flag; its goals stay, without a flag.
func (u *UserStore) DeleteTag(id int64) error {
	_, err := u.s.db.Exec(`DELETE FROM tags WHERE id=? AND user_id=?`, id, u.userID)
	return err
}

// SetGoalTag puts flag tagID on a goal, or clears it with tagID 0.
func (u *UserStore) SetGoalTag(goalID, tagID int64) error {
	var res sql.Result
	var err error
	if tagID == 0 {
		res, err = u.s.db.Exec(`UPDATE goals SET tag_id=NULL WHERE id=? AND user_id=?`, goalID, u.userID)
	} else {
		// The subquery keeps another user's flag id from ever attaching.
		res, err = u.s.db.Exec(`UPDATE goals SET tag_id=(SELECT id FROM tags WHERE id=? AND user_id=?)
			WHERE id=? AND user_id=? AND EXISTS (SELECT 1 FROM tags WHERE id=? AND user_id=?)`,
			tagID, u.userID, goalID, u.userID, tagID, u.userID)
	}
	if err != nil {
		return fmt.Errorf("flag goal: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}
