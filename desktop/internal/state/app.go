// Package state is the desktop app's data: the session, the server copies
// of goals, notes and folders, and every server call. All fields are owned
// by the UI goroutine; network and disk work runs in goroutines and hands
// its results back through Post.
package state

import (
	"crypto/sha256"
	"encoding/hex"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"goaler/desktop/internal/api"
	"goaler/desktop/internal/local"
)

// IssuedKey is a recovery key the server just issued. Memory only.
type IssuedKey struct {
	Key, ID string
}

// Toast is a short message (failures, confirmations).
type Toast struct {
	Text  string
	Until time.Time
}

type App struct {
	Cfg *local.Config
	API *api.Client

	// UI-goroutine state.
	User        *api.User
	Today       *api.Today
	Tree        *api.DocTree
	Locked      bool
	RecoveryKey *IssuedKey
	Toast       *Toast

	token  atomic.Value // string
	server atomic.Value // string
	drafts atomic.Value // local.Files
	cache  local.Files

	mu         sync.Mutex
	queue      []func()
	invalidate func()

	goals    chan func() // goal check-offs, sent in order
	disk     chan func() // cache writes, in order
	docLocks sync.Map    // int64 -> *sync.Mutex
	openDocs sync.Map    // int64 -> struct{}

	refreshedAt time.Time
	// bg counts note saves in flight, so quitting can wait for them.
	bg sync.WaitGroup
}

// New loads settings and the last cached copies. invalidate asks the window
// for a new frame; it may be called from any goroutine.
func New(invalidate func()) *App {
	a := &App{Cfg: local.LoadConfig(), invalidate: invalidate,
		goals: make(chan func(), 256), disk: make(chan func(), 256)}
	a.server.Store(a.Cfg.Server)
	a.token.Store(a.Cfg.Token)
	a.API = api.New(a.Server, a.Token)
	a.cache = local.Files{Dir: local.CacheDir()}
	go worker(a.goals)
	go worker(a.disk)
	if a.Cfg.Token != "" && a.Cfg.User != nil {
		u := *a.Cfg.User
		a.User = &u
		a.Locked = u.Passcode
	} else if a.Cfg.Token != "" {
		a.Cfg.ClearAccount()
		a.token.Store("")
	}
	a.drafts.Store(a.draftsFor(a.User))
	if a.User != nil {
		var t api.Today
		if a.cache.Read("today.json", &t) {
			a.Today = &t
		}
		var tr api.DocTree
		if a.cache.Read("docs.json", &tr) {
			a.Tree = &tr
		}
	}
	return a
}

func worker(ch chan func()) {
	for f := range ch {
		f()
	}
}

func (a *App) Server() string { return a.server.Load().(string) }
func (a *App) Token() string  { return a.token.Load().(string) }

func (a *App) Drafts() local.Files { return a.drafts.Load().(local.Files) }

// draftsFor is the per account and server folder of unsent note edits. They
// survive sign-out so offline work is never thrown away, and sync on the
// next sign-in as the same account.
func (a *App) draftsFor(u *api.User) local.Files {
	key := "none"
	if u != nil {
		sum := sha256.Sum256([]byte(a.Cfg.Server + "\n" + u.Username))
		key = hex.EncodeToString(sum[:12])
	}
	return local.Files{Dir: filepath.Join(local.DataDir(), "drafts", key)}
}

// Wait blocks until note saves in flight finish, or d passes. Their drafts
// are on disk before the network call, so a timeout loses nothing.
func (a *App) Wait(d time.Duration) {
	done := make(chan struct{})
	go func() {
		a.bg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(d):
	}
}

// Post runs f on the UI goroutine before the next frame.
func (a *App) Post(f func()) {
	a.mu.Lock()
	a.queue = append(a.queue, f)
	a.mu.Unlock()
	a.invalidate()
}

// Drain runs posted functions; the UI loop calls it at every frame.
func (a *App) Drain() {
	for {
		a.mu.Lock()
		q := a.queue
		a.queue = nil
		a.mu.Unlock()
		if len(q) == 0 {
			return
		}
		for _, f := range q {
			f()
		}
	}
}

// Async runs work in a goroutine and done with its result on the UI goroutine.
func Async[T any](a *App, work func() (T, error), done func(T, error)) {
	go func() {
		v, err := work()
		a.Post(func() { done(v, err) })
	}()
}

// After runs f on the UI goroutine after d.
func (a *App) After(d time.Duration, f func()) *time.Timer {
	return time.AfterFunc(d, func() { a.Post(f) })
}

// Say shows a short message.
func (a *App) Say(text string) {
	a.Toast = &Toast{Text: text, Until: time.Now().Add(4 * time.Second)}
	a.After(4*time.Second+50*time.Millisecond, func() {})
}

// Fail reports a failed call: a rejected session signs out quietly,
// anything else shows a message unless quiet.
func (a *App) Fail(err error, quiet bool) {
	if a.sessionRejected(err) || quiet {
		return
	}
	a.Say(api.Message(err))
}

// sessionRejected signs out on a 401 for the current session. A 401 for a
// token that was already replaced (password change, new sign-in) is ignored.
func (a *App) sessionRejected(err error) bool {
	if !api.IsUnauthorized(err) {
		return false
	}
	if e, ok := err.(*api.Error); ok && e.Token != "" && e.Token == a.Token() {
		a.signedOutLocally()
	}
	return true
}

// SessionRejected is sessionRejected for screens that handle errors themselves.
func (a *App) SessionRejected(err error) bool { return a.sessionRejected(err) }

func (a *App) saveCfg() {
	if err := a.Cfg.Save(); err != nil {
		a.Say("Could not save settings: " + err.Error())
	}
}

// ---- session ----

// SetServer switches servers (signed out only).
func (a *App) SetServer(u string) {
	a.Cfg.Server = u
	a.server.Store(u)
	a.saveCfg()
}

// SignedIn starts a new session.
func (a *App) SignedIn(s api.Session) {
	a.cache.Clear()
	a.Cfg.Token = s.Token
	u := s.User
	a.Cfg.User = &u
	a.Cfg.ClearPin()
	a.saveCfg()
	a.token.Store(s.Token)
	a.User = &u
	a.drafts.Store(a.draftsFor(&u))
	a.RecoveryKey = nil
	if s.RecoveryKey != "" {
		a.RecoveryKey = &IssuedKey{Key: s.RecoveryKey, ID: s.RecoveryKeyID}
	}
	a.Locked = false
	a.Today, a.Tree = nil, nil
	a.RefreshAll(false)
}

// AcknowledgeRecoveryKey tells the server the shown key was saved.
func (a *App) AcknowledgeRecoveryKey(done func(error)) {
	k := a.RecoveryKey
	if k == nil {
		done(nil)
		return
	}
	Async(a, func() (struct{}, error) { return struct{}{}, a.API.AckRecoveryKey(k.ID) }, func(_ struct{}, err error) {
		if err == nil {
			if a.RecoveryKey == k {
				a.RecoveryKey = nil
			}
			if a.User != nil {
				u := *a.User
				u.RecoveryKeyPending = false
				a.SetUser(u)
			}
		}
		done(err)
	})
}

func (a *App) SignOut() {
	tok := a.Token()
	if tok != "" {
		// Best effort: the token is dropped locally either way.
		go func() { _ = a.API.Logout() }()
	}
	a.signedOutLocally()
}

func (a *App) signedOutLocally() {
	a.token.Store("")
	a.Cfg.ClearAccount()
	a.saveCfg()
	a.cache.Clear()
	a.User = nil
	a.RecoveryKey = nil
	a.Today, a.Tree = nil, nil
	a.Locked = false
}

func (a *App) SetUser(u api.User) {
	a.User = &u
	a.Cfg.User = &u
	if !u.Passcode {
		a.Cfg.ClearPin()
	}
	a.saveCfg()
}

// ReplaceSession keeps using the app with a new token (password change).
func (a *App) ReplaceSession(s api.Session) {
	a.Cfg.Token = s.Token
	a.token.Store(s.Token)
	a.SetUser(s.User)
}

// Lock shows the passcode lock (when one is set).
func (a *App) Lock() {
	if a.User != nil && a.User.Passcode {
		a.Locked = true
	}
}

func (a *App) Unlocked() { a.Locked = false }

// VerifyPin checks a passcode: with the server, or offline against the
// local verifier. done gets "" for right, or a message ("" message with
// wrong = just shake).
func (a *App) VerifyPin(pin string, done func(ok bool, msg string)) {
	Async(a, func() (struct{}, error) { return struct{}{}, a.API.CheckPasscode(pin) }, func(_ struct{}, err error) {
		switch {
		case err == nil:
			a.Cfg.SetPin(pin)
			a.saveCfg()
			done(true, "")
		case api.StatusOf(err) == 403:
			done(false, "")
		case api.StatusOf(err) == 401:
			a.sessionRejected(err)
			done(false, "")
		case api.IsOffline(err):
			match, ok := a.Cfg.CheckPinLocally(pin)
			switch {
			case !ok:
				done(false, "No connection")
			case match:
				done(true, "")
			default:
				done(false, "")
			}
		default:
			done(false, api.Message(err))
		}
	})
}

// Focused is called when the window gains focus: refresh what may have
// changed on other devices, at most every 30 seconds.
func (a *App) Focused() {
	if a.User == nil || time.Since(a.refreshedAt) < 30*time.Second {
		return
	}
	a.RefreshAll(true)
}

// ---- loading ----

func (a *App) RefreshAll(quiet bool) {
	if a.User == nil {
		return
	}
	a.refreshedAt = time.Now()
	Async(a, func() (api.User, error) { return a.API.Me() }, func(u api.User, err error) {
		if err != nil {
			a.Fail(err, true)
			return
		}
		turnedOn := u.Passcode && (a.User == nil || !a.User.Passcode)
		if a.User == nil {
			return
		}
		a.SetUser(u)
		if turnedOn {
			a.Locked = true
		}
	})
	a.RefreshToday(quiet)
	a.SyncDrafts(func() { a.RefreshDocs(true) })
}

func (a *App) RefreshToday(quiet bool) {
	tok := a.Token()
	Async(a, func() (api.Today, error) { return a.API.Today() }, func(t api.Today, err error) {
		if err != nil {
			a.Fail(err, quiet)
			return
		}
		if tok == a.Token() && a.User != nil {
			a.setToday(t)
		}
	})
}

func (a *App) RefreshDocs(quiet bool) {
	tok := a.Token()
	Async(a, func() (api.DocTree, error) { return a.API.Docs() }, func(t api.DocTree, err error) {
		if err != nil {
			a.Fail(err, quiet)
			return
		}
		if tok == a.Token() && a.User != nil {
			a.setTree(t)
		}
	})
}

func (a *App) setToday(t api.Today) {
	a.Today = &t
	a.persistToday()
}

func (a *App) setTree(t api.DocTree) {
	a.Tree = &t
	a.persistTree()
}

func (a *App) persistToday() {
	if a.Today == nil {
		return
	}
	t := *a.Today
	c := a.cache
	a.disk <- func() { _ = c.Write("today.json", t) }
}

func (a *App) persistTree() {
	if a.Tree == nil {
		return
	}
	t := *a.Tree
	c := a.cache
	a.disk <- func() { _ = c.Write("docs.json", t) }
}
