package store

import (
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// NoteColors are the allowed note colors (Keep-ish palette).
var NoteColors = []string{"default", "red", "orange", "yellow", "green", "teal", "blue", "purple", "pink"}

func ValidColor(c string) bool {
	for _, v := range NoteColors {
		if c == v {
			return true
		}
	}
	return false
}

type Note struct {
	ID        int64
	Title     string
	Body      string
	Color     string
	Pinned    bool
	CreatedAt time.Time
	UpdatedAt time.Time
}

const noteCols = `id, title, body, color, pinned, created_at, updated_at`

func scanNote(sc interface{ Scan(...any) error }) (*Note, error) {
	n := &Note{}
	var created, updated int64
	if err := sc.Scan(&n.ID, &n.Title, &n.Body, &n.Color, &n.Pinned, &created, &updated); err != nil {
		return nil, err
	}
	n.CreatedAt, n.UpdatedAt = time.Unix(created, 0), time.Unix(updated, 0)
	return n, nil
}

func normColor(c string) string {
	if ValidColor(c) {
		return c
	}
	return "default"
}

func (u *UserStore) CreateNote(title, body, color string) (*Note, error) {
	now := u.s.now().Unix()
	res, err := u.s.db.Exec(
		`INSERT INTO notes(user_id, title, body, color, created_at, updated_at) VALUES (?,?,?,?,?,?)`,
		u.userID, title, body, normColor(color), now, now,
	)
	if err != nil {
		return nil, fmt.Errorf("insert note: %w", err)
	}
	id, _ := res.LastInsertId()
	return u.Note(id)
}

func (u *UserStore) Note(id int64) (*Note, error) {
	n, err := scanNote(u.s.db.QueryRow(`SELECT `+noteCols+` FROM notes WHERE id=? AND user_id=?`, id, u.userID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get note: %w", err)
	}
	return n, nil
}

// Notes lists notes: pinned first, then most recently updated.
func (u *UserStore) Notes() ([]*Note, error) {
	rows, err := u.s.db.Query(
		`SELECT `+noteCols+` FROM notes WHERE user_id=? ORDER BY pinned DESC, updated_at DESC, id DESC`,
		u.userID,
	)
	if err != nil {
		return nil, fmt.Errorf("list notes: %w", err)
	}
	defer rows.Close()
	var notes []*Note
	for rows.Next() {
		n, err := scanNote(rows)
		if err != nil {
			return nil, err
		}
		notes = append(notes, n)
	}
	return notes, rows.Err()
}

func (u *UserStore) UpdateNote(id int64, title, body, color string) (*Note, error) {
	res, err := u.s.db.Exec(
		`UPDATE notes SET title=?, body=?, color=?, updated_at=? WHERE id=? AND user_id=?`,
		title, body, normColor(color), u.s.now().Unix(), id, u.userID,
	)
	if err != nil {
		return nil, fmt.Errorf("update note: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, ErrNotFound
	}
	return u.Note(id)
}

func (u *UserStore) TogglePin(id int64) (*Note, error) {
	res, err := u.s.db.Exec(`UPDATE notes SET pinned = 1 - pinned WHERE id=? AND user_id=?`, id, u.userID)
	if err != nil {
		return nil, fmt.Errorf("pin note: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, ErrNotFound
	}
	return u.Note(id)
}

func (u *UserStore) DeleteNote(id int64) error {
	_, err := u.s.db.Exec(`DELETE FROM notes WHERE id=? AND user_id=?`, id, u.userID)
	return err
}
