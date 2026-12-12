package mcp

import (
	"log"
	"net/http"
	"runtime/debug"
	"sync"
	"time"
)

const maxLimiterKeys = 10000

// windowLimiter is a bounded per-key fixed-window rate limiter.
type windowLimiter struct {
	mu        sync.Mutex
	limit     int
	window    time.Duration
	now       func() time.Time
	buckets   map[string]*windowBucket
	lastPrune time.Time
}

type windowBucket struct {
	count int
	reset time.Time
}

func newWindowLimiter(limit int, window time.Duration, now func() time.Time) *windowLimiter {
	return &windowLimiter{
		limit:   limit,
		window:  window,
		now:     now,
		buckets: make(map[string]*windowBucket),
	}
}

func (l *windowLimiter) allow(key string) (ok bool, retryAfter time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	if len(l.buckets) > maxLimiterKeys || now.Sub(l.lastPrune) > 5*time.Minute {
		for k, b := range l.buckets {
			if !now.Before(b.reset) {
				delete(l.buckets, k)
			}
		}
		if len(l.buckets) > maxLimiterKeys {
			clear(l.buckets)
		}
		l.lastPrune = now
	}
	b := l.buckets[key]
	if b == nil || !now.Before(b.reset) {
		l.buckets[key] = &windowBucket{count: 1, reset: now.Add(l.window)}
		return true, 0
	}
	if b.count >= l.limit {
		return false, b.reset.Sub(now)
	}
	b.count++
	return true, 0
}

// recoverJSON isolates the core web server from any unexpected panic inside
// MCP or OAuth handlers.
func recoverJSON(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				log.Printf("mcp panic on %s %s: %v\n%s", r.Method, r.URL.Path, rec, debug.Stack())
				writeJSON(w, http.StatusInternalServerError, map[string]string{
					"error":             "server_error",
					"error_description": "Internal server error.",
				})
			}
		}()
		next.ServeHTTP(w, r)
	})
}
