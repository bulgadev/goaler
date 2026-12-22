package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"goaler/internal/imaging"
	"goaler/internal/vault"
)

// Images attached to sticky notes and embedded in docs.
//
// The pixels live in files next to the database, not in it: the pool has one
// connection, and VACUUM and sorting run in memory, so large blobs in SQLite
// would stall and bloat everything else. Each file is sealed with the
// owner's DEK and bound to its owner, image id and part (full or thumbnail);
// the images table holds the size, the encrypted metadata and the links.
//
// An image is kept while a note or doc refers to it. Without any reference
// it is marked orphaned, and CollectImages deletes it a day later. That
// leaves time to save the note an image was uploaded for, and to undo
// deleting it. None of this needs a DEK.

const (
	// MaxNoteImages is how many images one sticky note can hold.
	MaxNoteImages = 10
	// DefaultMaxUserStorage bounds one user's image files, in bytes.
	DefaultMaxUserStorage = 500 << 20

	orphanGrace = 24 * time.Hour
	// Files younger than this may belong to an upload that is still running.
	strayGrace = time.Hour
)

var (
	// ErrQuota means the image would exceed the user's storage quota.
	ErrQuota = errors.New("image storage is full")
	// ErrTooManyImages means a sticky note would hold over MaxNoteImages.
	ErrTooManyImages = errors.New("too many images on one note")
	// ErrUnknownImage means a note refers to an image that does not exist
	// or belongs to someone else.
	ErrUnknownImage = errors.New("unknown image")
)

// Image describes a stored image. Its bytes come from ImageData.
type Image struct {
	ID        string
	Mime      string
	Width     int
	Height    int
	HasThumb  bool // without one, the full image is served for both
	ThumbMime string
	ThumbW    int
	ThumbH    int
	SizeBytes int64 // on disk, thumbnail included
	CreatedAt time.Time
}

// URL is where the web app serves the image.
func (i *Image) URL() string { return imagePath + i.ID }

// ThumbURL is where the web app serves the thumbnail.
func (i *Image) ThumbURL() string { return i.URL() + "?size=thumb" }

// imageMeta is the encrypted part of an images row.
type imageMeta struct {
	Mime      string `json:"mime"`
	Width     int    `json:"width"`
	Height    int    `json:"height"`
	ThumbMime string `json:"thumb_mime,omitempty"`
	ThumbW    int    `json:"thumb_w,omitempty"`
	ThumbH    int    `json:"thumb_h,omitempty"`
}

const imagePath = "/images/"

var (
	imageIDRe  = regexp.MustCompile(`^[A-Za-z0-9_-]{22}$`)
	imageSrcRe = regexp.MustCompile(`^/images/([A-Za-z0-9_-]{22})$`)
)

// ValidImageID reports whether id has the form of an image id. Only such ids
// ever become part of a file path.
func ValidImageID(id string) bool { return imageIDRe.MatchString(id) }

func newImageID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b[:]), nil
}

// SetBlobDir changes where image files are kept (default: a "blobs"
// directory beside the database). Call it before serving requests.
func (s *Store) SetBlobDir(dir string) { s.blobDir = dir }

// SetMaxUserStorage changes the per-user quota for image files, in bytes.
// Call it before serving requests.
func (s *Store) SetMaxUserStorage(n int64) { s.maxUserStorage = n }

// ---- files ----

func (s *Store) blobPath(id string, part vault.ImagePart) string {
	name := id + ".enc"
	if part == vault.ImageThumb {
		name = id + ".thumb.enc"
	}
	return filepath.Join(s.blobDir, id[:2], name)
}

// writeBlob puts data at path in one step: other readers see the whole file
// or none. Temporary files stay inside the blob directory, the only place
// known to be writable (and on the same filesystem).
func (s *Store) writeBlob(path string, data []byte) error {
	tmpDir := filepath.Join(s.blobDir, ".tmp")
	for _, d := range []string{tmpDir, filepath.Dir(path)} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return err
		}
	}
	f, err := os.CreateTemp(tmpDir, "up-*") // mode 0600
	if err != nil {
		return err
	}
	defer os.Remove(f.Name()) // fails once renamed
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if err := os.Rename(f.Name(), path); err != nil {
		return err
	}
	if d, err := os.Open(filepath.Dir(path)); err == nil {
		_ = d.Sync() // makes the rename durable where the filesystem supports it
		d.Close()
	}
	return nil
}

func (s *Store) removeBlobs(id string) {
	for _, part := range []vault.ImagePart{vault.ImageBlob, vault.ImageThumb} {
		if err := os.Remove(s.blobPath(id, part)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			log.Printf("store: remove image file: %v", err) // CollectImages tries again
		}
	}
}

// ---- upload & read ----

// AddImage processes an upload (see package imaging) and stores it. The
// image starts unreferenced; saving a note or doc that uses it keeps it.
func (u *UserStore) AddImage(ctx context.Context, raw []byte) (*Image, error) {
	key, err := u.key()
	if err != nil {
		return nil, err
	}
	// Refuse before the expensive part when there is no room at all.
	if err := u.checkQuota(u.s.db, 1); err != nil {
		return nil, err
	}
	res, err := imaging.Process(ctx, raw)
	if err != nil {
		return nil, err
	}
	defer vault.Zero(res.Full.Data)
	id, err := newImageID()
	if err != nil {
		return nil, err
	}
	seal := func(part vault.ImagePart, b []byte) ([]byte, error) {
		return vault.SealBytes(key, b, vault.ImageAAD(u.userID, part, id))
	}
	full, err := seal(vault.ImageBlob, res.Full.Data)
	if err != nil {
		return nil, fmt.Errorf("encrypt image: %w", err)
	}
	size := int64(len(full))
	meta := imageMeta{Mime: res.Full.Mime, Width: res.Full.Width, Height: res.Full.Height}
	var thumb []byte
	if t := res.Thumb; t != nil {
		defer vault.Zero(t.Data)
		if thumb, err = seal(vault.ImageThumb, t.Data); err != nil {
			return nil, fmt.Errorf("encrypt image: %w", err)
		}
		size += int64(len(thumb))
		meta.ThumbMime, meta.ThumbW, meta.ThumbH = t.Mime, t.Width, t.Height
	}
	metaJSON, err := json.Marshal(meta)
	if err != nil {
		return nil, err
	}
	sealedMeta, err := vault.Seal(key, metaJSON, vault.ImageAAD(u.userID, vault.ImageMeta, id))
	if err != nil {
		return nil, fmt.Errorf("encrypt image: %w", err)
	}

	// Files first: a crash in between leaves stray files, which
	// CollectImages removes, never a row without its files.
	stored := false
	defer func() {
		if !stored {
			u.s.removeBlobs(id)
		}
	}()
	if err := u.s.writeBlob(u.s.blobPath(id, vault.ImageBlob), full); err != nil {
		return nil, fmt.Errorf("write image: %w", err)
	}
	if thumb != nil {
		if err := u.s.writeBlob(u.s.blobPath(id, vault.ImageThumb), thumb); err != nil {
			return nil, fmt.Errorf("write image: %w", err)
		}
	}

	tx, err := u.s.db.Begin()
	if err != nil {
		return nil, fmt.Errorf("insert image: %w", err)
	}
	defer tx.Rollback()
	if err := u.checkQuota(tx, size); err != nil {
		return nil, err
	}
	now := u.s.now().Unix()
	if _, err := tx.Exec(
		`INSERT INTO images(id, user_id, size_bytes, meta, has_thumb, created_at, orphaned_at) VALUES (?,?,?,?,?,?,?)`,
		id, u.userID, size, sealedMeta, thumb != nil, now, now,
	); err != nil {
		return nil, fmt.Errorf("insert image: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("insert image: %w", err)
	}
	stored = true
	return newImage(id, size, thumb != nil, now, meta), nil
}

type queryer interface {
	Query(string, ...any) (*sql.Rows, error)
	QueryRow(string, ...any) *sql.Row
}

func (u *UserStore) checkQuota(q queryer, add int64) error {
	used, err := u.imageStorage(q)
	if err != nil {
		return err
	}
	if used+add > u.s.maxUserStorage {
		return ErrQuota
	}
	return nil
}

func (u *UserStore) imageStorage(q queryer) (used int64, err error) {
	if err := q.QueryRow(`SELECT COALESCE(SUM(size_bytes), 0) FROM images WHERE user_id=?`, u.userID).Scan(&used); err != nil {
		return 0, fmt.Errorf("image storage: %w", err)
	}
	return used, nil
}

// ImageStorage is the bytes the user's images take on disk.
func (u *UserStore) ImageStorage() (int64, error) { return u.imageStorage(u.s.db) }

func newImage(id string, size int64, hasThumb bool, created int64, m imageMeta) *Image {
	img := &Image{ID: id, Mime: m.Mime, Width: m.Width, Height: m.Height, HasThumb: hasThumb,
		ThumbMime: m.ThumbMime, ThumbW: m.ThumbW, ThumbH: m.ThumbH, SizeBytes: size, CreatedAt: time.Unix(created, 0)}
	if !hasThumb {
		img.ThumbMime, img.ThumbW, img.ThumbH = m.Mime, m.Width, m.Height
	}
	return img
}

const imageCols = `i.id, i.size_bytes, i.meta, i.has_thumb, i.created_at`

// scanImage reads imageCols (after any leading columns) and decrypts meta.
func (u *UserStore) scanImage(sc interface{ Scan(...any) error }, lead ...any) (*Image, error) {
	var id, sealed string
	var size, created int64
	var hasThumb bool
	if err := sc.Scan(append(lead, &id, &size, &sealed, &hasThumb, &created)...); err != nil {
		return nil, err
	}
	key, err := u.key()
	if err != nil {
		return nil, err
	}
	raw, err := vault.Open(key, sealed, vault.ImageAAD(u.userID, vault.ImageMeta, id))
	if err != nil {
		return nil, fmt.Errorf("decrypt image %s: %w", id, err)
	}
	var m imageMeta
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("image %s: %w", id, err)
	}
	return newImage(id, size, hasThumb, created, m), nil
}

// Image returns the metadata of one of the user's images.
func (u *UserStore) Image(id string) (*Image, error) {
	if _, err := u.key(); err != nil {
		return nil, err
	}
	if !ValidImageID(id) {
		return nil, ErrNotFound
	}
	img, err := u.scanImage(u.s.db.QueryRow(`SELECT `+imageCols+` FROM images i WHERE i.id=? AND i.user_id=?`, id, u.userID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return img, err
}

// ImageData returns the decrypted bytes and type of an image, or of its
// thumbnail.
func (u *UserStore) ImageData(id string, thumb bool) (data []byte, mime string, err error) {
	img, err := u.Image(id)
	if err != nil {
		return nil, "", err
	}
	part, mime := vault.ImageBlob, img.Mime
	if thumb && img.HasThumb {
		part, mime = vault.ImageThumb, img.ThumbMime
	}
	sealed, err := os.ReadFile(u.s.blobPath(id, part))
	if errors.Is(err, fs.ErrNotExist) {
		// Deleted just now, or a database restored without its files.
		log.Printf("store: image %s has no %s file", id, part)
		return nil, "", ErrNotFound
	}
	if err != nil {
		return nil, "", fmt.Errorf("read image: %w", err)
	}
	key, err := u.key()
	if err != nil {
		return nil, "", err
	}
	data, err = vault.OpenBytes(key, sealed, vault.ImageAAD(u.userID, part, id))
	if err != nil {
		return nil, "", fmt.Errorf("decrypt image %s: %w", id, err)
	}
	return data, mime, nil
}

// OwnedImages returns those of ids that are the user's images.
func (u *UserStore) OwnedImages(ids []string) (map[string]*Image, error) {
	return u.ownedImages(u.s.db, ids)
}

func (u *UserStore) ownedImages(q queryer, ids []string) (map[string]*Image, error) {
	out := map[string]*Image{}
	seen := map[string]bool{}
	var args []any
	for _, id := range ids {
		if ValidImageID(id) && !seen[id] {
			seen[id] = true
			args = append(args, id)
		}
	}
	// In chunks: SQLite bounds the number of parameters.
	for len(args) > 0 {
		n := min(len(args), 500)
		chunk := append([]any{u.userID}, args[:n]...)
		args = args[n:]
		rows, err := q.Query(`SELECT `+imageCols+` FROM images i WHERE i.user_id=? AND i.id IN (?`+strings.Repeat(",?", n-1)+`)`, chunk...)
		if err != nil {
			return nil, fmt.Errorf("find images: %w", err)
		}
		for rows.Next() {
			img, err := u.scanImage(rows)
			if err != nil {
				rows.Close()
				return nil, err
			}
			out[img.ID] = img
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// ---- references ----

// imageLinks is a table linking images to the items that show them.
type imageLinks struct{ table, col string }

var (
	noteImages = imageLinks{"note_images", "note_id"}
	docImages  = imageLinks{"doc_images", "doc_id"}
)

func queryIDs(q queryer, query string, args ...any) ([]string, error) {
	rows, err := q.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// linked lists the images of an item (which the caller knows to be the
// user's).
func (l imageLinks) linked(q queryer, itemID int64) ([]string, error) {
	ids, err := queryIDs(q, `SELECT image_id FROM `+l.table+` WHERE `+l.col+`=?`, itemID)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", l.table, err)
	}
	return ids, nil
}

// setImages makes ids, already checked to be the user's, the images of an
// item. Images it drops become orphans unless something else shows them.
func (u *UserStore) setImages(tx *sql.Tx, l imageLinks, itemID int64, ids []string) error {
	old, err := l.linked(tx, itemID)
	if err != nil {
		return err
	}
	if len(old) == 0 && len(ids) == 0 {
		return nil
	}
	if _, err := tx.Exec(`DELETE FROM `+l.table+` WHERE `+l.col+`=?`, itemID); err != nil {
		return fmt.Errorf("unlink images: %w", err)
	}
	for i, id := range ids {
		var err error
		if l == noteImages {
			_, err = tx.Exec(`INSERT INTO note_images(note_id, image_id, position) VALUES (?,?,?)`, itemID, id, i)
		} else {
			_, err = tx.Exec(`INSERT INTO doc_images(doc_id, image_id) VALUES (?,?)`, itemID, id)
		}
		if err != nil {
			return fmt.Errorf("link image: %w", err)
		}
		if _, err := tx.Exec(`UPDATE images SET orphaned_at=NULL WHERE id=? AND user_id=?`, id, u.userID); err != nil {
			return fmt.Errorf("link image: %w", err)
		}
	}
	return u.markOrphans(tx, old)
}

// deleteWithImages deletes a note or doc and orphans the images only it had.
func (u *UserStore) deleteWithImages(table string, l imageLinks, itemID int64) error {
	tx, err := u.s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	ids, err := queryIDs(tx, `SELECT l.image_id FROM `+l.table+` l JOIN `+table+` t ON t.id=l.`+l.col+` WHERE t.id=? AND t.user_id=?`, itemID, u.userID)
	if err != nil {
		return fmt.Errorf("read %s: %w", l.table, err)
	}
	if _, err := tx.Exec(`DELETE FROM `+table+` WHERE id=? AND user_id=?`, itemID, u.userID); err != nil {
		return err
	}
	if err := u.markOrphans(tx, ids); err != nil {
		return err
	}
	return tx.Commit()
}

const unreferenced = `NOT EXISTS (SELECT 1 FROM note_images n WHERE n.image_id=images.id)
	AND NOT EXISTS (SELECT 1 FROM doc_images d WHERE d.image_id=images.id)`

// markOrphans starts the clock on those of ids that nothing shows any more.
func (u *UserStore) markOrphans(tx *sql.Tx, ids []string) error {
	now := u.s.now().Unix()
	for _, id := range ids {
		if _, err := tx.Exec(`UPDATE images SET orphaned_at=? WHERE id=? AND user_id=? AND orphaned_at IS NULL AND `+unreferenced, now, id, u.userID); err != nil {
			return fmt.Errorf("mark image: %w", err)
		}
	}
	return nil
}

// ---- cleanup ----

// CollectImages deletes images unreferenced for a day, and files that belong
// to no image (left by a crash mid-upload or a deleted user). It returns how
// many of each it removed. It needs no user's key.
func (s *Store) CollectImages() (images, files int, err error) {
	cutoff := s.now().Add(-orphanGrace).Unix()
	ids, err := queryIDs(s.db, `DELETE FROM images WHERE orphaned_at < ? AND `+unreferenced+` RETURNING id`, cutoff)
	if err != nil {
		return 0, 0, fmt.Errorf("delete orphaned images: %w", err)
	}
	for _, id := range ids {
		s.removeBlobs(id)
	}

	// The ids are read before the directory, and young files are skipped, so
	// an upload running right now is never mistaken for a stray.
	all, err := queryIDs(s.db, `SELECT id FROM images`)
	if err != nil {
		return len(ids), 0, fmt.Errorf("list images: %w", err)
	}
	known := make(map[string]bool, len(all))
	for _, id := range all {
		known[id] = true
	}
	oldest := time.Now().Add(-strayGrace) // file times are wall clock times
	err = filepath.WalkDir(s.blobDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil // nothing uploaded yet, or removed meanwhile
			}
			return err
		}
		if d.IsDir() {
			return nil
		}
		dir := filepath.Base(filepath.Dir(path))
		if dir != ".tmp" {
			// Only ever delete what writeBlob could have written: the
			// directory is configurable and may hold other things.
			id, ok := strings.CutSuffix(d.Name(), ".enc")
			id = strings.TrimSuffix(id, ".thumb")
			if !ok || !ValidImageID(id) || dir != id[:2] || known[id] {
				return nil
			}
		} else if !strings.HasPrefix(d.Name(), "up-") {
			return nil
		}
		info, err := d.Info()
		if err != nil || info.ModTime().After(oldest) {
			return nil
		}
		if err := os.Remove(path); err != nil {
			return err
		}
		files++
		return nil
	})
	if err != nil {
		return len(ids), files, fmt.Errorf("clean image files: %w", err)
	}
	return len(ids), files, nil
}
