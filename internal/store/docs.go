package store

import (
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// Doc is a rich-text, long-form note shown in the Notes workspace.
type Doc struct {
	ID        int64
	FolderID  *int64
	Title     string
	Content   string
	CreatedAt time.Time
	UpdatedAt time.Time
}

const docCols = `id, folder_id, title, content, created_at, updated_at`

func scanDoc(sc interface{ Scan(...any) error }) (*Doc, error) {
	d := &Doc{}
	var folder sql.NullInt64
	var created, updated int64
	if err := sc.Scan(&d.ID, &folder, &d.Title, &d.Content, &created, &updated); err != nil {
		return nil, err
	}
	if folder.Valid {
		v := folder.Int64
		d.FolderID = &v
	}
	d.CreatedAt, d.UpdatedAt = time.Unix(created, 0), time.Unix(updated, 0)
	return d, nil
}

func (u *UserStore) CreateDoc(title, content string) (*Doc, error) {
	return u.CreateDocInFolder(title, content, nil)
}

func (u *UserStore) CreateDocInFolder(title, content string, folderID *int64) (*Doc, error) {
	if folderID != nil && *folderID > 0 {
		ok, err := u.folderExists(*folderID)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, ErrInvalidParent
		}
	}
	now := u.s.now().Unix()
	res, err := u.s.db.Exec(
		`INSERT INTO docs(user_id, folder_id, title, content, created_at, updated_at) VALUES (?,?,?,?,?,?)`,
		u.userID, nullableID(folderID), title, SanitizeHTML(content), now, now,
	)
	if err != nil {
		return nil, fmt.Errorf("insert doc: %w", err)
	}
	id, _ := res.LastInsertId()
	return u.Doc(id)
}

func (u *UserStore) Doc(id int64) (*Doc, error) {
	d, err := scanDoc(u.s.db.QueryRow(`SELECT `+docCols+` FROM docs WHERE id=? AND user_id=?`, id, u.userID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get doc: %w", err)
	}
	return d, nil
}

// Docs lists elaborate notes, most recently updated first.
func (u *UserStore) Docs() ([]*Doc, error) {
	rows, err := u.s.db.Query(
		`SELECT `+docCols+` FROM docs WHERE user_id=? ORDER BY updated_at DESC, id DESC`,
		u.userID,
	)
	if err != nil {
		return nil, fmt.Errorf("list docs: %w", err)
	}
	defer rows.Close()
	var docs []*Doc
	for rows.Next() {
		d, err := scanDoc(rows)
		if err != nil {
			return nil, err
		}
		docs = append(docs, d)
	}
	return docs, rows.Err()
}

func (u *UserStore) UpdateDoc(id int64, title, content string) (*Doc, error) {
	res, err := u.s.db.Exec(
		`UPDATE docs SET title=?, content=?, updated_at=? WHERE id=? AND user_id=?`,
		title, SanitizeHTML(content), u.s.now().Unix(), id, u.userID,
	)
	if err != nil {
		return nil, fmt.Errorf("update doc: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, ErrNotFound
	}
	return u.Doc(id)
}

// MoveDoc moves a note into folderID (or to root when nil).
func (u *UserStore) MoveDoc(id int64, folderID *int64) (*Doc, error) {
	if folderID != nil && *folderID > 0 {
		ok, err := u.folderExists(*folderID)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, ErrInvalidParent
		}
	}
	res, err := u.s.db.Exec(`UPDATE docs SET folder_id=? WHERE id=? AND user_id=?`, nullableID(folderID), id, u.userID)
	if err != nil {
		return nil, fmt.Errorf("move doc: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, ErrNotFound
	}
	return u.Doc(id)
}

func (u *UserStore) DeleteDoc(id int64) error {
	_, err := u.s.db.Exec(`DELETE FROM docs WHERE id=? AND user_id=?`, id, u.userID)
	return err
}
