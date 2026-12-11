package store

import (
	"cmp"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// Folder organizes rich-text docs into a collapsible hierarchy.
type Folder struct {
	ID        int64
	Name      string
	ParentID  *int64
	CreatedAt time.Time
}

// FolderNode is a node in the rendered folder/doc tree.
type FolderNode struct {
	Folder    *Folder
	Depth     int
	Children  []*FolderNode
	Docs      []*Doc
	TotalDocs int
}

// FolderOption is a flat breadcrumb label for folder <select> menus.
type FolderOption struct {
	ID    int64
	Label string
}

const folderCols = `id, name, parent_id, created_at`

// scanFolder reads one folder row and decrypts its name.
func (u *UserStore) scanFolder(sc interface{ Scan(...any) error }) (*Folder, error) {
	f := &Folder{}
	var parent sql.NullInt64
	var created int64
	var name string
	if err := sc.Scan(&f.ID, &name, &parent, &created); err != nil {
		return nil, err
	}
	var err error
	if f.Name, err = u.open("folders", "name", f.ID, name); err != nil {
		return nil, err
	}
	if parent.Valid {
		v := parent.Int64
		f.ParentID = &v
	}
	f.CreatedAt = time.Unix(created, 0)
	return f, nil
}

func nullableID(id *int64) sql.NullInt64 {
	if id == nil || *id <= 0 {
		return sql.NullInt64{}
	}
	return sql.NullInt64{Int64: *id, Valid: true}
}

func (u *UserStore) folderExists(id int64) (bool, error) {
	var one int
	err := u.s.db.QueryRow(`SELECT 1 FROM folders WHERE id=? AND user_id=?`, id, u.userID).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

func (u *UserStore) CreateFolder(name string, parentID *int64) (*Folder, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, errors.New("folder name required")
	}
	if _, err := u.key(); err != nil {
		return nil, err
	}
	if parentID != nil && *parentID > 0 {
		ok, err := u.folderExists(*parentID)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, ErrInvalidParent
		}
	}
	tx, err := u.s.db.Begin()
	if err != nil {
		return nil, fmt.Errorf("insert folder: %w", err)
	}
	defer tx.Rollback()
	res, err := tx.Exec(
		`INSERT INTO folders(user_id, name, parent_id, created_at) VALUES (?,?,?,?)`,
		u.userID, "", nullableID(parentID), u.s.now().Unix(),
	)
	if err != nil {
		return nil, fmt.Errorf("insert folder: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return nil, fmt.Errorf("insert folder: %w", err)
	}
	if err := u.sealColumns(tx, "folders", id, []string{"name"}, []string{name}); err != nil {
		return nil, fmt.Errorf("insert folder: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("insert folder: %w", err)
	}
	return u.Folder(id)
}

func (u *UserStore) Folder(id int64) (*Folder, error) {
	if _, err := u.key(); err != nil {
		return nil, err
	}
	f, err := u.scanFolder(u.s.db.QueryRow(`SELECT `+folderCols+` FROM folders WHERE id=? AND user_id=?`, id, u.userID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get folder: %w", err)
	}
	return f, nil
}

// Folders lists all folders alphabetically (case-insensitive, then by id).
// Names are encrypted, so SQLite cannot order them; sorting happens here
// after decryption.
func (u *UserStore) Folders() ([]*Folder, error) {
	if _, err := u.key(); err != nil {
		return nil, err
	}
	rows, err := u.s.db.Query(
		`SELECT `+folderCols+` FROM folders WHERE user_id=?`,
		u.userID,
	)
	if err != nil {
		return nil, fmt.Errorf("list folders: %w", err)
	}
	defer rows.Close()
	var folders []*Folder
	for rows.Next() {
		f, err := u.scanFolder(rows)
		if err != nil {
			return nil, err
		}
		folders = append(folders, f)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	slices.SortFunc(folders, func(a, b *Folder) int {
		return cmp.Or(strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)), cmp.Compare(a.ID, b.ID))
	})
	return folders, nil
}

func (u *UserStore) RenameFolder(id int64, name string) (*Folder, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, errors.New("folder name required")
	}
	sealed, err := u.seal("folders", "name", id, name)
	if err != nil {
		return nil, err
	}
	res, err := u.s.db.Exec(`UPDATE folders SET name=? WHERE id=? AND user_id=?`, sealed, id, u.userID)
	if err != nil {
		return nil, fmt.Errorf("rename folder: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, ErrNotFound
	}
	return u.Folder(id)
}

// MoveFolder reparents a folder (nil parentID moves it to root), rejecting cycles.
// The existence check, the ancestor walk and the update share one transaction,
// so two concurrent moves (A under B, B under A) cannot create a cycle.
func (u *UserStore) MoveFolder(id int64, parentID *int64) (*Folder, error) {
	if _, err := u.key(); err != nil {
		return nil, err
	}
	tx, err := u.s.db.Begin()
	if err != nil {
		return nil, fmt.Errorf("move folder: %w", err)
	}
	defer tx.Rollback()

	parentOf := func(fid int64) (sql.NullInt64, error) {
		var p sql.NullInt64
		err := tx.QueryRow(`SELECT parent_id FROM folders WHERE id=? AND user_id=?`, fid, u.userID).Scan(&p)
		if errors.Is(err, sql.ErrNoRows) {
			return p, ErrNotFound
		}
		return p, err
	}
	if _, err := parentOf(id); err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("move folder: %w", err)
	}
	if parentID != nil && *parentID > 0 {
		if *parentID == id {
			return nil, ErrInvalidParent
		}
		// Walk up from parentID to ensure id is not an ancestor.
		cur := *parentID
		seen := map[int64]bool{id: true}
		for {
			if seen[cur] {
				return nil, ErrInvalidParent
			}
			seen[cur] = true
			p, err := parentOf(cur)
			if errors.Is(err, ErrNotFound) {
				return nil, ErrInvalidParent
			}
			if err != nil {
				return nil, fmt.Errorf("move folder: %w", err)
			}
			if !p.Valid || p.Int64 <= 0 {
				break
			}
			cur = p.Int64
		}
	}
	if _, err := tx.Exec(`UPDATE folders SET parent_id=? WHERE id=? AND user_id=?`, nullableID(parentID), id, u.userID); err != nil {
		return nil, fmt.Errorf("move folder: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("move folder: %w", err)
	}
	return u.Folder(id)
}

// DeleteFolder removes a folder, promoting its direct notes and subfolders to its parent.
// It only touches ids, so it needs no key.
func (u *UserStore) DeleteFolder(id int64) error {
	tx, err := u.s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var parent sql.NullInt64
	err = tx.QueryRow(`SELECT parent_id FROM folders WHERE id=? AND user_id=?`, id, u.userID).Scan(&parent)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("delete folder: %w", err)
	}
	if _, err := tx.Exec(`UPDATE docs SET folder_id=? WHERE folder_id=? AND user_id=?`, parent, id, u.userID); err != nil {
		return fmt.Errorf("reparent docs: %w", err)
	}
	if _, err := tx.Exec(`UPDATE folders SET parent_id=? WHERE parent_id=? AND user_id=?`, parent, id, u.userID); err != nil {
		return fmt.Errorf("reparent subfolders: %w", err)
	}
	if _, err := tx.Exec(`DELETE FROM folders WHERE id=? AND user_id=?`, id, u.userID); err != nil {
		return fmt.Errorf("delete folder: %w", err)
	}
	return tx.Commit()
}

// BuildFolderTree organizes folders and docs into a nested tree plus root-level docs.
func BuildFolderTree(folders []*Folder, docs []*Doc) (roots []*FolderNode, rootDocs []*Doc) {
	byID := make(map[int64]*FolderNode, len(folders))
	for _, f := range folders {
		byID[f.ID] = &FolderNode{Folder: f}
	}
	for _, f := range folders {
		node := byID[f.ID]
		if f.ParentID != nil {
			if parent, ok := byID[*f.ParentID]; ok {
				parent.Children = append(parent.Children, node)
				continue
			}
		}
		roots = append(roots, node)
	}
	for _, d := range docs {
		if d.FolderID != nil {
			if node, ok := byID[*d.FolderID]; ok {
				node.Docs = append(node.Docs, d)
				continue
			}
		}
		rootDocs = append(rootDocs, d)
	}
	// Depths and doc totals. visited guards against parent_id cycles already in
	// the DB (no node is reachable from a root then): each unvisited node is
	// promoted to a root and its edge from the cycle is cut, so every folder and
	// doc still shows up and recursion always terminates.
	visited := make(map[*FolderNode]bool, len(folders))
	var compute func(n *FolderNode, depth int) int
	compute = func(n *FolderNode, depth int) int {
		visited[n] = true
		n.Depth = depth
		total := len(n.Docs)
		kids := n.Children[:0]
		for _, c := range n.Children {
			if visited[c] {
				continue // cycle edge: drop it
			}
			kids = append(kids, c)
			total += compute(c, depth+1)
		}
		n.Children = kids
		n.TotalDocs = total
		return total
	}
	for _, r := range roots {
		compute(r, 0)
	}
	for _, f := range folders {
		node := byID[f.ID]
		if visited[node] {
			continue
		}
		// Detach from its in-cycle parent and promote to root.
		if f.ParentID != nil {
			if parent, ok := byID[*f.ParentID]; ok {
				for i, c := range parent.Children {
					if c == node {
						parent.Children = append(parent.Children[:i], parent.Children[i+1:]...)
						break
					}
				}
			}
		}
		roots = append(roots, node)
		compute(node, 0)
	}
	return roots, rootDocs
}

// FlattenFolders returns depth-first breadcrumb labels (e.g. "Projects / Backend").
func FlattenFolders(roots []*FolderNode) []FolderOption {
	var out []FolderOption
	var walk func(nodes []*FolderNode, prefix string)
	walk = func(nodes []*FolderNode, prefix string) {
		for _, n := range nodes {
			label := n.Folder.Name
			if prefix != "" {
				label = prefix + " / " + label
			}
			out = append(out, FolderOption{ID: n.Folder.ID, Label: label})
			walk(n.Children, label)
		}
	}
	walk(roots, "")
	return out
}
