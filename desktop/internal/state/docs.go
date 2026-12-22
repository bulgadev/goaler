package state

import (
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"

	"goaler/desktop/internal/api"
)

// Draft is an unsent edit of a note, kept on disk until the server has it.
type Draft struct {
	Title  string      `json:"title"`
	Blocks []api.Block `json:"blocks"`
	Base   *int64      `json:"base"`
}

func draftName(id int64) string { return fmt.Sprintf("doc-%d.json", id) }

// DocLock serializes saves, draft syncs and loads of one note.
func (a *App) DocLock(id int64) *sync.Mutex {
	m, _ := a.docLocks.LoadOrStore(id, new(sync.Mutex))
	return m.(*sync.Mutex)
}

// SetOpen marks a note as open in the editor; its saver owns its draft.
func (a *App) SetOpen(id int64, open bool) {
	if open {
		a.openDocs.Store(id, struct{}{})
	} else {
		a.openDocs.Delete(id)
	}
}

func (a *App) isOpen(id int64) bool {
	_, ok := a.openDocs.Load(id)
	return ok
}

// ReadLocal reads a note's draft and cached copy (call off the UI goroutine,
// holding the note's lock).
func (a *App) ReadLocal(id int64) (draft *Draft, cached *api.Doc) {
	var d Draft
	if a.Drafts().Read(draftName(id), &d) {
		draft = &d
	}
	var c api.Doc
	if a.cache.Read(fmt.Sprintf("doc-%d.json", id), &c) {
		cached = &c
	}
	return
}

// writeDocCache stores a server copy (any goroutine).
func (a *App) writeDocCache(d api.Doc) {
	_ = a.cache.Write(fmt.Sprintf("doc-%d.json", d.ID), d)
}

// StoreDoc records a newer server copy: cache file and the tree entry.
func (a *App) StoreDoc(d api.Doc) {
	c := a.cache
	a.disk <- func() { _ = c.Write(fmt.Sprintf("doc-%d.json", d.ID), d) }
	a.treeDoc(d.DocSummary)
}

func (a *App) treeDoc(s api.DocSummary) {
	if a.Tree == nil {
		return
	}
	t := *a.Tree
	docs := slices.DeleteFunc(slices.Clone(t.Docs), func(x api.DocSummary) bool { return x.ID == s.ID })
	docs = append([]api.DocSummary{s}, docs...)
	sort.SliceStable(docs, func(i, j int) bool { return docs[i].UpdatedAt > docs[j].UpdatedAt })
	t.Docs = docs
	a.Tree = &t
	a.persistTree()
}

// Snippet is the start of a note's text, like the server's.
func Snippet(blocks []api.Block) string {
	var parts []string
	for _, b := range blocks {
		if s := strings.TrimSpace(strings.ReplaceAll(b.Text, "\n", " ")); s != "" {
			parts = append(parts, s)
		}
	}
	if len(parts) == 0 && slices.ContainsFunc(blocks, func(b api.Block) bool { return b.Type == "image" }) {
		return "[Image]"
	}
	r := []rune(strings.Join(parts, " "))
	if len(r) > 140 {
		r = r[:140]
	}
	return string(r)
}

// CreateDoc makes a note in folder (nil = top level).
func (a *App) CreateDoc(folder *int64, title string, blocks []api.Block, done func(*api.Doc)) {
	Async(a, func() (api.Doc, error) { return a.API.CreateDoc(folder, title, blocks) }, func(d api.Doc, err error) {
		if err != nil {
			a.Fail(err, false)
			done(nil)
			return
		}
		a.StoreDoc(d)
		done(&d)
	})
}

// AppendImage adds an image to the end of a note that isn't open (it was
// closed while the image uploaded).
func (a *App) AppendImage(id int64, img api.Image) {
	lock, drafts := a.DocLock(id), a.Drafts()
	block := api.Block{Type: "image", ImageID: img.ID, Width: img.Width, Height: img.Height}
	Async(a, func() (*api.Doc, error) {
		lock.Lock()
		defer lock.Unlock()
		var draft Draft
		if drafts.Read(draftName(id), &draft) {
			// Edits not sent yet: the image goes along with them.
			draft.Blocks = append(draft.Blocks, block)
			return nil, drafts.Write(draftName(id), draft)
		}
		d, err := a.API.Doc(id)
		if err != nil {
			return nil, err
		}
		d, err = a.API.SaveDoc(id, d.Title, append(d.Blocks, block), d.Version)
		return &d, err
	}, func(d *api.Doc, err error) {
		if err != nil {
			a.Fail(err, false)
			return
		}
		if d != nil {
			a.StoreDoc(*d)
		}
	})
}

// UploadImage sends an image file; done gets nil when it failed.
func (a *App) UploadImage(data []byte, done func(*api.Image)) {
	if len(data) > api.MaxImageUpload {
		a.Say("Images can be up to 10 MB.")
		done(nil)
		return
	}
	a.bg.Add(1)
	Async(a, func() (api.Image, error) {
		defer a.bg.Done()
		return a.API.UploadImage(data)
	}, func(i api.Image, err error) {
		if err != nil {
			a.Fail(err, false)
			done(nil)
			return
		}
		done(&i)
	})
}

// ForgetDoc drops every local trace of a note (cache, draft, tree entry).
func (a *App) ForgetDoc(id int64) {
	drafts, cache := a.Drafts(), a.cache
	lock := a.DocLock(id)
	go func() {
		lock.Lock()
		cache.Delete(fmt.Sprintf("doc-%d.json", id))
		drafts.Delete(draftName(id))
		lock.Unlock()
	}()
	a.dropTreeDoc(id)
}

func (a *App) dropTreeDoc(id int64) {
	if a.Tree == nil {
		return
	}
	t := *a.Tree
	t.Docs = slices.DeleteFunc(slices.Clone(t.Docs), func(x api.DocSummary) bool { return x.ID == id })
	a.Tree = &t
	a.persistTree()
}

func (a *App) DeleteDoc(id int64, done func(bool)) {
	Async(a, func() (struct{}, error) { return struct{}{}, a.API.DeleteDoc(id) }, func(_ struct{}, err error) {
		if err != nil && api.StatusOf(err) != 404 {
			a.Fail(err, false)
			done(false)
			return
		}
		a.ForgetDoc(id)
		done(true)
	})
}

func (a *App) MoveDoc(id int64, folder *int64, done func(bool)) {
	Async(a, func() (struct{}, error) { return struct{}{}, a.API.MoveDoc(id, folder) }, func(_ struct{}, err error) {
		if err != nil {
			a.Fail(err, false)
			done(false)
			return
		}
		if a.Tree != nil {
			t := *a.Tree
			t.Docs = slices.Clone(t.Docs)
			for i := range t.Docs {
				if t.Docs[i].ID == id {
					t.Docs[i].FolderID = folder
				}
			}
			a.Tree = &t
			a.persistTree()
		}
		done(true)
	})
}

func (a *App) CreateFolder(name string, parent *int64, done func(*api.Folder)) {
	Async(a, func() (api.Folder, error) { return a.API.CreateFolder(name, parent) }, func(f api.Folder, err error) {
		if err != nil {
			a.Fail(err, false)
			done(nil)
			return
		}
		if a.Tree != nil {
			t := *a.Tree
			t.Folders = append(slices.Clone(t.Folders), f)
			sort.SliceStable(t.Folders, func(i, j int) bool {
				return strings.ToLower(t.Folders[i].Name) < strings.ToLower(t.Folders[j].Name)
			})
			a.Tree = &t
			a.persistTree()
		}
		done(&f)
	})
}

func (a *App) RenameFolder(id int64, name string, done func(bool)) {
	Async(a, func() (api.Folder, error) { return a.API.RenameFolder(id, name) }, func(f api.Folder, err error) {
		if err != nil {
			a.Fail(err, false)
			done(false)
			return
		}
		if a.Tree != nil {
			t := *a.Tree
			t.Folders = slices.Clone(t.Folders)
			for i := range t.Folders {
				if t.Folders[i].ID == id {
					t.Folders[i] = f
				}
			}
			a.Tree = &t
			a.persistTree()
		}
		done(true)
	})
}

func (a *App) MoveFolder(id int64, parent *int64, done func(bool)) {
	Async(a, func() (struct{}, error) { return struct{}{}, a.API.MoveFolder(id, parent) }, func(_ struct{}, err error) {
		if err != nil {
			a.Fail(err, false)
			done(false)
			return
		}
		a.RefreshDocs(true)
		done(true)
	})
}

func (a *App) DeleteFolder(id int64, done func(bool)) {
	Async(a, func() (struct{}, error) { return struct{}{}, a.API.DeleteFolder(id) }, func(_ struct{}, err error) {
		if err != nil {
			a.Fail(err, false)
			done(false)
			return
		}
		a.RefreshDocs(true) // its contents move up a level on the server
		done(true)
	})
}

// SyncDrafts sends drafts of notes that aren't open. A draft that conflicts
// stays put (opening the note resolves it); one whose note was deleted
// elsewhere becomes a new note, so no text is lost. then runs afterwards on
// the UI goroutine.
func (a *App) SyncDrafts(then func()) {
	store := a.Drafts()
	session := a.Token()
	if session == "" {
		then()
		return
	}
	var folderOf func(int64) *int64
	if a.Tree != nil {
		tree := *a.Tree
		folderOf = func(id int64) *int64 {
			for _, d := range tree.Docs {
				if d.ID == id {
					return d.FolderID
				}
			}
			return nil
		}
	} else {
		folderOf = func(int64) *int64 { return nil }
	}
	go func() {
		defer a.Post(then)
		for _, name := range store.Names() {
			if a.Token() != session {
				return // account switched: these drafts belong to the other one
			}
			id, err := strconv.ParseInt(strings.TrimSuffix(strings.TrimPrefix(name, "doc-"), ".json"), 10, 64)
			if err != nil || a.isOpen(id) {
				continue
			}
			if stop := a.syncDraft(store, session, id, folderOf); stop {
				return
			}
		}
	}()
}

func (a *App) syncDraft(store interface {
	Read(string, any) bool
	Delete(string)
}, session string, id int64, folderOf func(int64) *int64) (stop bool) {
	lock := a.DocLock(id)
	lock.Lock()
	defer lock.Unlock()
	if a.isOpen(id) {
		return false
	}
	var d Draft
	if !store.Read(draftName(id), &d) || d.Base == nil {
		return false
	}
	saved, err := a.API.SaveDoc(id, d.Title, d.Blocks, *d.Base)
	if a.Token() != session {
		return true
	}
	switch {
	case err == nil:
		saved.Title = d.Title
		a.writeDocCache(saved)
		store.Delete(draftName(id))
		a.Post(func() { a.treeDoc(saved.DocSummary) })
	case api.IsUnauthorized(err):
		a.Post(func() { a.sessionRejected(err) })
		return true
	case api.IsOffline(err):
		return true
	case api.StatusOf(err) == 404:
		// Deleted elsewhere while edited here: keep the text as a new note.
		copy, err := a.API.CreateDoc(folderOf(id), d.Title, d.Blocks)
		if err != nil || a.Token() != session {
			return false
		}
		a.writeDocCache(copy)
		store.Delete(draftName(id))
		a.Post(func() {
			a.dropTreeDoc(id)
			a.treeDoc(copy.DocSummary)
		})
	}
	return false
}
