package auth

import (
	"sync"
	"time"
)

// Limiter counts failed attempts per key (for logins: email plus IP address)
// and blocks a key after Max failures until its window has passed.
//
// It lives in memory, so each server process counts on its own and a restart
// forgets everything. That is enough to stop someone guessing passwords
// quickly from one place; a shop with many servers would move it to Redis
// or Postgres.
type Limiter struct {
	Max    int
	Window time.Duration

	mu    sync.Mutex
	fails map[string]window
	now   func() time.Time // replaced in tests
}

type window struct {
	count int
	ends  time.Time
}

func NewLimiter(max int, per time.Duration) *Limiter {
	return &Limiter{Max: max, Window: per, fails: map[string]window{}, now: time.Now}
}

// Blocked reports whether key has used up its attempts, and if so how long
// until it may try again.
func (l *Limiter) Blocked(key string) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	w, ok := l.fails[key]
	if !ok {
		return false, 0
	}
	now := l.now()
	if !now.Before(w.ends) {
		delete(l.fails, key)
		return false, 0
	}
	if w.count >= l.Max {
		return true, w.ends.Sub(now)
	}
	return false, 0
}

// Fail records one failed attempt for key.
func (l *Limiter) Fail(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	w, ok := l.fails[key]
	if !ok || !now.Before(w.ends) {
		w = window{ends: now.Add(l.Window)}
	}
	w.count++
	l.fails[key] = w

	// Keep the map from growing without end when many keys fail once.
	if len(l.fails) > 10_000 {
		for k, v := range l.fails {
			if !now.Before(v.ends) {
				delete(l.fails, k)
			}
		}
	}
}

// Reset forgets key's failures, for example after a successful login.
func (l *Limiter) Reset(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.fails, key)
}
