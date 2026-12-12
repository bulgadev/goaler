package state

import (
	"bytes"
	"encoding/json"
	"sync/atomic"
	"time"

	"goaler/desktop/internal/api"
)

// Saver saves one open note in the background, 800 ms after the last edit,
// always over the version this copy is based on (409 = changed elsewhere).
// Every save first writes a draft file, removed once the server has the
// text, so edits survive crashes, sign-outs and lost connections.
type Saver struct {
	a  *App
	ID int64
	// snapshot returns the editor's title and blocks.
	snapshot func() (string, []api.Block)

	Status string
	// Conflict is the server copy after a 409, until the user picks a version.
	Conflict *api.Doc
	// Gone: the note was deleted elsewhere (404); the text is still in the draft.
	Gone bool

	base     *int64
	sent     []byte // JSON of the last title+blocks the server has
	timer    *time.Timer
	closed   bool
	inflight bool
	again    bool
	edits    atomic.Int64
}

// NewSaver starts saving note id; the note counts as open (draft syncs leave
// it alone) until the saver is closed and its last save is done.
func NewSaver(a *App, id int64, snapshot func() (string, []api.Block)) *Saver {
	a.SetOpen(id, true)
	return &Saver{a: a, ID: id, snapshot: snapshot}
}

// release lets draft syncs have the note once nothing is left to send.
func (s *Saver) release() {
	if s.closed && !s.inflight {
		s.a.SetOpen(s.ID, false)
	}
}

type snap struct {
	Title  string      `json:"title"`
	Blocks []api.Block `json:"blocks"`
}

func encodeSnap(title string, blocks []api.Block) []byte {
	b, _ := json.Marshal(snap{title, blocks})
	return b
}

// Loaded: the editor now shows version base; fromDraft = not on the server yet.
func (s *Saver) Loaded(base *int64, fromDraft bool) {
	s.base = base
	if fromDraft {
		s.sent = nil
	} else {
		s.sent = encodeSnap(s.snapshot())
	}
}

// Edited schedules a save.
func (s *Saver) Edited() {
	if s.closed {
		return
	}
	s.edits.Add(1)
	s.schedule(800 * time.Millisecond)
}

func (s *Saver) schedule(d time.Duration) {
	if s.timer != nil {
		s.timer.Stop()
	}
	s.timer = s.a.After(d, s.save)
}

// Close is leaving the editor: one last save, no retries after it.
func (s *Saver) Close() {
	if s.closed {
		return
	}
	s.closed = true
	if s.timer != nil {
		s.timer.Stop()
	}
	s.save()
	s.release()
}

// Pause holds off pending saves (while a delete runs).
func (s *Saver) Pause() {
	if s.timer != nil {
		s.timer.Stop()
	}
}

// Stop ends saving for good (note deleted or replaced).
func (s *Saver) Stop() {
	s.closed = true
	s.Pause()
	s.release()
}

// KeepMine saves this copy over the server's after a conflict.
func (s *Saver) KeepMine() {
	theirs := s.Conflict
	if theirs == nil {
		return
	}
	v := theirs.Version
	s.base = &v
	s.sent = nil
	s.Conflict = nil
	s.save()
}

// UseTheirs takes the server's copy after a conflict; load shows it.
func (s *Saver) UseTheirs(load func(api.Doc)) {
	theirs := s.Conflict
	if theirs == nil {
		return
	}
	load(*theirs)
	v := theirs.Version
	s.Loaded(&v, false)
	s.Conflict = nil
	s.Status = ""
	s.a.StoreDoc(*theirs)
	drafts, lock, id := s.a.Drafts(), s.a.DocLock(s.ID), s.ID
	go func() {
		lock.Lock()
		drafts.Delete(draftName(id))
		lock.Unlock()
	}()
}

// SaveNow saves at once if there are unsaved edits.
func (s *Saver) SaveNow() {
	if s.timer != nil {
		s.timer.Stop()
	}
	s.save()
}

func (s *Saver) save() {
	if s.base == nil || s.Conflict != nil || s.Gone {
		return // not loaded yet: never save an empty editor over the note
	}
	title, blocks := s.snapshot()
	enc := encodeSnap(title, blocks)
	if bytes.Equal(enc, s.sent) {
		return
	}
	if s.inflight {
		s.again = true
		return
	}
	s.inflight = true
	s.Status = "Saving…"
	base := *s.base
	gen := s.edits.Load()
	a, id, drafts, lock := s.a, s.ID, s.a.Drafts(), s.a.DocLock(s.ID)
	a.bg.Add(1)
	go func() {
		defer a.bg.Done()
		lock.Lock()
		defer lock.Unlock()
		_ = drafts.Write(draftName(id), Draft{Title: title, Blocks: blocks, Base: &base})
		d, err := a.API.SaveDoc(id, title, blocks, base)
		if err == nil {
			d.Title = title // the server trims; keep what is on screen
			a.writeDocCache(d)
			v := d.Version
			if s.edits.Load() == gen {
				drafts.Delete(draftName(id))
			} else {
				// Newer edits are coming: keep a draft against the new version.
				_ = drafts.Write(draftName(id), Draft{Title: title, Blocks: blocks, Base: &v})
			}
		}
		a.Post(func() { s.saved(enc, d, err) })
	}()
}

func (s *Saver) saved(enc []byte, d api.Doc, err error) {
	s.inflight = false
	defer s.release()
	a := s.a
	switch {
	case err == nil:
		v := d.Version
		s.base = &v
		s.sent = enc
		a.treeDoc(d.DocSummary)
		s.Status = "Saved"
		if s.again {
			s.again = false
			s.save()
		}
		return
	case api.StatusOf(err) == 409:
		s.Conflict = api.ConflictDoc(err)
		if s.Conflict == nil {
			// No copy came with it: fetch the server's to compare.
			Async(a, func() (api.Doc, error) { return a.API.Doc(s.ID) }, func(d api.Doc, err error) {
				if err == nil {
					s.Conflict = &d
				}
			})
		}
		s.Status = ""
	case api.StatusOf(err) == 404:
		s.Gone = true
		s.Status = ""
	case api.IsUnauthorized(err):
		a.sessionRejected(err)
		s.Status = "Not saved"
	case api.IsOffline(err) || api.StatusOf(err) >= 500 || api.StatusOf(err) == 429:
		s.Status = "Not saved"
		if api.IsOffline(err) {
			s.Status = "Offline"
		}
		if !s.closed {
			s.schedule(15 * time.Second)
		}
	default:
		// 400/413: retrying the same text can't help.
		s.Status = "Not saved"
		a.Say(api.Message(err))
	}
	s.again = false
}
