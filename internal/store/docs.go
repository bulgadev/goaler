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
	Version   int64 // bumped on every content/title save
	CreatedAt time.Time
	UpdatedAt time.Time
}

const docCols = `id, folder_id, title, content, version, created_at, updated_at`

// scanDoc reads one doc row and decrypts its title and content.
func (u *UserStore) scanDoc(sc interface{ Scan(...any) error }) (*Doc, error) {
	d := &Doc{}
	var folder sql.NullInt64
	var created, updated int64
	var title, content string
	if err := sc.Scan(&d.ID, &folder, &title, &content, &d.Version, &created, &updated); err != nil {
		return nil, err
	}
	var err error
	if d.Title, err = u.open("docs", "title", d.ID, title); err != nil {
		return nil, err
	}
	if d.Content, err = u.open("docs", "content", d.ID, content); err != nil {
		return nil, err
	}
	if folder.Valid {
		v := folder.Int64
		d.FolderID = &v
	}
	d.CreatedAt, d.UpdatedAt = time.Unix(created, 0), time.Unix(updated, 0)
	return d, nil
}

// cleanDocHTML sanitizes doc content and returns the images it shows. Images
// that are not the user's are dropped, and the sizes of the others come from
// the store rather than from the client.
func (u *UserStore) cleanDocHTML(q queryer, content string) (string, []string, error) {
	content = SanitizeHTML(content)
	ids := HTMLImageIDs(content)
	if len(ids) == 0 {
		return content, nil, nil
	}
	owned, err := u.ownedImages(q, ids)
	if err != nil {
		return "", nil, err
	}
	content = sanitizeHTML(content, func(id string) *Image { return owned[id] })
	var kept []string
	for _, id := range ids {
		if owned[id] != nil {
			kept = append(kept, id)
		}
	}
	return content, kept, nil
}

// DocHasImages reports whether a doc of the user shows any image.
func (u *UserStore) DocHasImages(id int64) (bool, error) {
	var has bool
	err := u.s.db.QueryRow(`SELECT EXISTS (SELECT 1 FROM doc_images l JOIN docs d ON d.id=l.doc_id WHERE d.id=? AND d.user_id=?)`, id, u.userID).Scan(&has)
	return has, err
}

func (u *UserStore) CreateDoc(title, content string) (*Doc, error) {
	return u.CreateDocInFolder(title, content, nil)
}

// The content is sanitized before it is encrypted: the server never stores
// (or later renders) HTML it has not cleaned.
func (u *UserStore) CreateDocInFolder(title, content string, folderID *int64) (*Doc, error) {
	if _, err := u.key(); err != nil {
		return nil, err
	}
	if folderID != nil && *folderID > 0 {
		ok, err := u.folderExists(*folderID)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, ErrInvalidParent
		}
	}
	tx, err := u.s.db.Begin()
	if err != nil {
		return nil, fmt.Errorf("insert doc: %w", err)
	}
	defer tx.Rollback()
	now := u.s.now().Unix()
	res, err := tx.Exec(
		`INSERT INTO docs(user_id, folder_id, title, content, created_at, updated_at) VALUES (?,?,?,?,?,?)`,
		u.userID, nullableID(folderID), "", "", now, now,
	)
	if err != nil {
		return nil, fmt.Errorf("insert doc: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return nil, fmt.Errorf("insert doc: %w", err)
	}
	content, images, err := u.cleanDocHTML(tx, content)
	if err != nil {
		return nil, err
	}
	if err := u.sealColumns(tx, "docs", id, []string{"title", "content"}, []string{title, content}); err != nil {
		return nil, fmt.Errorf("insert doc: %w", err)
	}
	if err := u.setImages(tx, docImages, id, images); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("insert doc: %w", err)
	}
	return u.Doc(id)
}

func (u *UserStore) Doc(id int64) (*Doc, error) {
	if _, err := u.key(); err != nil {
		return nil, err
	}
	d, err := u.scanDoc(u.s.db.QueryRow(`SELECT `+docCols+` FROM docs WHERE id=? AND user_id=?`, id, u.userID))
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
	if _, err := u.key(); err != nil {
		return nil, err
	}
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
		d, err := u.scanDoc(rows)
		if err != nil {
			return nil, err
		}
		docs = append(docs, d)
	}
	return docs, rows.Err()
}

func (u *UserStore) UpdateDoc(id int64, title, content string) (*Doc, error) {
	return u.updateDoc(id, title, content, nil)
}

// UpdateDocIfVersion saves only when the stored version still equals base,
// so an edit made elsewhere in the meantime is never silently overwritten.
// It returns ErrConflict (and the current doc) when the versions differ.
func (u *UserStore) UpdateDocIfVersion(id int64, title, content string, base int64) (*Doc, error) {
	return u.updateDoc(id, title, content, &base)
}

// updateDoc skips the write when nothing changed, so an unchanged save
// neither bumps the version (a spurious conflict elsewhere) nor updated_at.
func (u *UserStore) updateDoc(id int64, title, content string, base *int64) (*Doc, error) {
	content, images, err := u.cleanDocHTML(u.s.db, content)
	if err != nil {
		return nil, err
	}
	cur, err := u.Doc(id)
	if err != nil {
		return nil, err
	}
	if cur.Title == title && cur.Content == content {
		return cur, nil
	}
	sealedTitle, err := u.seal("docs", "title", id, title)
	if err != nil {
		return nil, err
	}
	sealedContent, err := u.seal("docs", "content", id, content)
	if err != nil {
		return nil, err
	}
	q := `UPDATE docs SET title=?, content=?, version=version+1, updated_at=? WHERE id=? AND user_id=?`
	args := []any{sealedTitle, sealedContent, u.s.now().Unix(), id, u.userID}
	if base != nil {
		q += ` AND version=?`
		args = append(args, *base)
	}
	tx, err := u.s.db.Begin()
	if err != nil {
		return nil, fmt.Errorf("update doc: %w", err)
	}
	defer tx.Rollback()
	res, err := tx.Exec(q, args...)
	if err != nil {
		return nil, fmt.Errorf("update doc: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		tx.Rollback() // frees the one connection
		cur, err := u.Doc(id)
		if err != nil {
			return nil, err
		}
		return cur, ErrConflict
	}
	if err := u.setImages(tx, docImages, id, images); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("update doc: %w", err)
	}
	return u.Doc(id)
}

// MoveDoc moves a note into folderID (or to root when nil).
func (u *UserStore) MoveDoc(id int64, folderID *int64) (*Doc, error) {
	if _, err := u.key(); err != nil {
		return nil, err
	}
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
	return u.deleteWithImages("docs", docImages, id)
}
