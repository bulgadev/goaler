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
	Images    []*Image // in order, at most MaxNoteImages
	CreatedAt time.Time
	UpdatedAt time.Time
}

const noteCols = `id, title, body, color, pinned, created_at, updated_at`

// scanNote reads one note row and decrypts its title and body.
func (u *UserStore) scanNote(sc interface{ Scan(...any) error }) (*Note, error) {
	n := &Note{}
	var created, updated int64
	var title, body string
	if err := sc.Scan(&n.ID, &title, &body, &n.Color, &n.Pinned, &created, &updated); err != nil {
		return nil, err
	}
	var err error
	if n.Title, err = u.open("notes", "title", n.ID, title); err != nil {
		return nil, err
	}
	if n.Body, err = u.open("notes", "body", n.ID, body); err != nil {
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

// noteImages loads the images of the user's notes (of all of them when
// noteID is 0), by note id, in order.
func (u *UserStore) noteImages(noteID int64) (map[int64][]*Image, error) {
	q := `SELECT l.note_id, ` + imageCols + ` FROM note_images l
		JOIN images i ON i.id=l.image_id JOIN notes n ON n.id=l.note_id
		WHERE n.user_id=? AND i.user_id=?`
	args := []any{u.userID, u.userID}
	if noteID != 0 {
		q += ` AND n.id=?`
		args = append(args, noteID)
	}
	rows, err := u.s.db.Query(q+` ORDER BY l.note_id, l.position`, args...)
	if err != nil {
		return nil, fmt.Errorf("list note images: %w", err)
	}
	defer rows.Close()
	out := map[int64][]*Image{}
	for rows.Next() {
		var note int64
		img, err := u.scanImage(rows, &note)
		if err != nil {
			return nil, err
		}
		out[note] = append(out[note], img)
	}
	return out, rows.Err()
}

// setNoteImages checks ids and makes them the images of a note.
func (u *UserStore) setNoteImages(tx *sql.Tx, noteID int64, ids []string) error {
	var unique []string
	seen := map[string]bool{}
	for _, id := range ids {
		if !seen[id] {
			seen[id] = true
			unique = append(unique, id)
		}
	}
	if len(unique) > MaxNoteImages {
		return ErrTooManyImages
	}
	owned, err := u.ownedImages(tx, unique)
	if err != nil {
		return err
	}
	if len(owned) != len(unique) {
		return ErrUnknownImage
	}
	return u.setImages(tx, noteImages, noteID, unique)
}

func (u *UserStore) CreateNote(title, body, color string) (*Note, error) {
	return u.CreateNoteWithImages(title, body, color, nil)
}

// CreateNoteWithImages creates a note showing the images imageIDs, in order.
func (u *UserStore) CreateNoteWithImages(title, body, color string, imageIDs []string) (*Note, error) {
	if _, err := u.key(); err != nil {
		return nil, err
	}
	tx, err := u.s.db.Begin()
	if err != nil {
		return nil, fmt.Errorf("insert note: %w", err)
	}
	defer tx.Rollback()
	now := u.s.now().Unix()
	res, err := tx.Exec(
		`INSERT INTO notes(user_id, title, body, color, created_at, updated_at) VALUES (?,?,?,?,?,?)`,
		u.userID, "", "", normColor(color), now, now,
	)
	if err != nil {
		return nil, fmt.Errorf("insert note: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return nil, fmt.Errorf("insert note: %w", err)
	}
	if err := u.sealColumns(tx, "notes", id, []string{"title", "body"}, []string{title, body}); err != nil {
		return nil, fmt.Errorf("insert note: %w", err)
	}
	if err := u.setNoteImages(tx, id, imageIDs); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("insert note: %w", err)
	}
	return u.Note(id)
}

func (u *UserStore) Note(id int64) (*Note, error) {
	if _, err := u.key(); err != nil {
		return nil, err
	}
	n, err := u.scanNote(u.s.db.QueryRow(`SELECT `+noteCols+` FROM notes WHERE id=? AND user_id=?`, id, u.userID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get note: %w", err)
	}
	images, err := u.noteImages(id)
	if err != nil {
		return nil, err
	}
	n.Images = images[id]
	return n, nil
}

// Notes lists notes: pinned first, then most recently updated.
func (u *UserStore) Notes() ([]*Note, error) {
	if _, err := u.key(); err != nil {
		return nil, err
	}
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
		n, err := u.scanNote(rows)
		if err != nil {
			return nil, err
		}
		notes = append(notes, n)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close() // frees the one connection for the next query
	images, err := u.noteImages(0)
	if err != nil {
		return nil, err
	}
	for _, n := range notes {
		n.Images = images[n.ID]
	}
	return notes, nil
}

// UpdateNote saves a note and leaves its images alone.
func (u *UserStore) UpdateNote(id int64, title, body, color string) (*Note, error) {
	return u.UpdateNoteWithImages(id, title, body, color, nil)
}

// UpdateNoteWithImages saves a note. Unless imageIDs is nil, those become its
// images, in order.
func (u *UserStore) UpdateNoteWithImages(id int64, title, body, color string, imageIDs *[]string) (*Note, error) {
	sealedTitle, err := u.seal("notes", "title", id, title)
	if err != nil {
		return nil, err
	}
	sealedBody, err := u.seal("notes", "body", id, body)
	if err != nil {
		return nil, err
	}
	tx, err := u.s.db.Begin()
	if err != nil {
		return nil, fmt.Errorf("update note: %w", err)
	}
	defer tx.Rollback()
	res, err := tx.Exec(
		`UPDATE notes SET title=?, body=?, color=?, updated_at=? WHERE id=? AND user_id=?`,
		sealedTitle, sealedBody, normColor(color), u.s.now().Unix(), id, u.userID,
	)
	if err != nil {
		return nil, fmt.Errorf("update note: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, ErrNotFound
	}
	if imageIDs != nil {
		if err := u.setNoteImages(tx, id, *imageIDs); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("update note: %w", err)
	}
	return u.Note(id)
}

func (u *UserStore) TogglePin(id int64) (*Note, error) {
	if _, err := u.key(); err != nil {
		return nil, err
	}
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
	return u.deleteWithImages("notes", noteImages, id)
}
