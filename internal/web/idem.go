package web

import (
	"bytes"
	"net/http"
	"strconv"
	"sync"
	"time"

	"goaler/internal/vault"
)

// Idempotency-Key support for the API's create endpoints. The app retries a
// create when the response is lost (flaky mobile networks); with the same key
// it gets the first response back instead of a duplicate goal or note.
// Kept in memory: a restart only loses the de-duplication window.
//
// Responses contain decrypted content (goal titles, note text), so the cache
// only ever holds them sealed with the user's DEK, bound to the cache key.
// Plaintext lives no longer than the request, and a replay needs a request
// that unlocked the same DEK.

const (
	idemTTL        = 24 * time.Hour
	idemMaxEntries = 20000
	idemMaxKey     = 128
)

type idemEntry struct {
	done   chan struct{}
	status int
	ctype  string
	sealed string // response body, vault envelope under the user's DEK
	at     time.Time
}

type idemCache struct {
	mu      sync.Mutex
	entries map[string]*idemEntry
}

func newIdemCache() *idemCache { return &idemCache{entries: map[string]*idemEntry{}} }

func (c *idemCache) pruneLocked(now time.Time) {
	for k, e := range c.entries {
		select {
		case <-e.done:
			if now.Sub(e.at) > idemTTL || len(c.entries) > idemMaxEntries {
				delete(c.entries, k)
			}
		default:
		}
	}
}

type recorder struct {
	http.ResponseWriter
	status int
	buf    bytes.Buffer
}

// Unwrap lets http.ResponseController reach the connection.
func (r *recorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

func (r *recorder) WriteHeader(s int) {
	if r.status == 0 {
		r.status = s
	}
	r.ResponseWriter.WriteHeader(s)
}

func (r *recorder) Write(p []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	r.buf.Write(p)
	return r.ResponseWriter.Write(p)
}

// idempotent wraps an authed handler. Requests without the header run as is.
func (h *handler) idempotent(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		key := r.Header.Get("Idempotency-Key")
		if key == "" {
			next(w, r)
			return
		}
		if len(key) > idemMaxKey {
			apiError(w, http.StatusBadRequest, "bad_request", "Idempotency-Key is too long.")
			return
		}
		k := strconv.FormatInt(currentUser(r).ID, 10) + " " + r.Method + " " + r.URL.Path + " " + key
		aad := "goaler:v1:idem:" + k
		c := h.idem
		now := time.Now()
		c.mu.Lock()
		if len(c.entries) >= idemMaxEntries {
			c.pruneLocked(now)
		}
		e, seen := c.entries[k]
		if seen {
			select {
			case <-e.done:
				if now.Sub(e.at) > idemTTL {
					seen = false
				}
			default:
			}
		}
		if !seen {
			e = &idemEntry{done: make(chan struct{})}
			c.entries[k] = e
		}
		c.mu.Unlock()

		if seen {
			select {
			case <-e.done:
			case <-r.Context().Done():
				return
			}
			if e.status == 0 {
				apiError(w, http.StatusConflict, "in_progress", "Try again.")
				return
			}
			body, err := vault.Open(currentDEK(r), e.sealed, aad)
			if err != nil {
				apiError(w, http.StatusConflict, "in_progress", "Try again.")
				return
			}
			defer vault.Zero(body)
			w.Header().Set("Content-Type", e.ctype)
			w.Header().Set("Idempotent-Replayed", "true")
			w.WriteHeader(e.status)
			_, _ = w.Write(body)
			return
		}

		rec := &recorder{ResponseWriter: w}
		defer func() {
			// Runs inside apiAuth, so the request's DEK is still live here.
			var sealed string
			var err error
			final := rec.status < 500 && rec.status != 0 && rec.status != http.StatusTooManyRequests
			if final {
				sealed, err = vault.Seal(currentDEK(r), rec.buf.Bytes(), aad)
			}
			clear(rec.buf.Bytes())
			c.mu.Lock()
			if !final || err != nil {
				// Not a final answer: let a retry run again.
				delete(c.entries, k)
			} else {
				e.status, e.ctype, e.sealed, e.at = rec.status, w.Header().Get("Content-Type"), sealed, time.Now()
			}
			close(e.done)
			c.mu.Unlock()
		}()
		next(rec, r)
	}
}
