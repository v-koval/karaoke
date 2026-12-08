package auth

import (
	"crypto/sha256"
	"strings"
	"sync"
	"time"
)

// RatePolicy configures one independent rolling-window limit.
type RatePolicy struct {
	Limit  int
	Window time.Duration
}

// RateLimits contains every authentication and administration policy. The
// identity module consumes the non-login policies when it is introduced.
type RateLimits struct {
	Login             RatePolicy
	LoginIP           RatePolicy
	Challenge         RatePolicy
	RegistrationIP    RatePolicy
	RegistrationEmail RatePolicy
	Password          RatePolicy
	Admin             RatePolicy
}

// RateLimitKey hashes NUL-delimited dimensions so distinct tuples cannot
// collide by concatenation and raw client/email values are not retained.
func RateLimitKey(parts ...string) string {
	h := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return string(h[:])
}

// RateLimiter reserves attempts in a rolling window. Reservations remain
// consumed until their window expires or Reset follows complete success.
type RateLimiter struct {
	mu      sync.Mutex
	max     int
	window  time.Duration
	maxKeys int
	now     func() time.Time
	fails   map[string][]time.Time
	sweepAt time.Time
}

func NewRateLimiter(limit int, window time.Duration, maxKeys int, now func() time.Time) *RateLimiter {
	return &RateLimiter{max: limit, window: window, maxKeys: maxKeys, now: now, fails: map[string][]time.Time{}}
}

func (l *RateLimiter) prune(key string, now time.Time) []time.Time {
	ts := l.fails[key]
	cut := now.Add(-l.window)
	i := 0
	for i < len(ts) && !ts[i].After(cut) {
		i++
	}
	ts = ts[i:]
	if len(ts) == 0 {
		delete(l.fails, key)
		return nil
	}
	l.fails[key] = ts
	return ts
}

func (l *RateLimiter) sweep(now time.Time) {
	for k := range l.fails {
		l.prune(k, now)
	}
	l.sweepAt = now.Add(l.window)
}

// Reserve atomically claims one attempt for key. It returns false when the key
// already holds max attempts (finished or in flight) in the rolling window.
// Every reservation counts as a failure until Reset is called on success.
func (l *RateLimiter) Reserve(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	if !now.Before(l.sweepAt) {
		l.sweep(now)
	}
	ts := l.prune(key, now)
	if len(ts) >= l.max {
		return false
	}
	if len(ts) == 0 && len(l.fails) >= l.maxKeys {
		l.sweep(now)
		for k := range l.fails { // still full: evict an arbitrary entry
			if len(l.fails) < l.maxKeys {
				break
			}
			delete(l.fails, k)
		}
	}
	l.fails[key] = append(ts, now)
	return true
}

func (l *RateLimiter) Reset(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.fails, key)
}

// Release refunds a single reservation for key (the caller's own attempt that
// succeeded) and keeps every other reservation, so earlier failures still
// count until their window expires. It is a no-op for an unknown key.
func (l *RateLimiter) Release(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	ts := l.fails[key]
	switch len(ts) {
	case 0:
	case 1:
		delete(l.fails, key)
	default:
		l.fails[key] = ts[:len(ts)-1]
	}
}

// RetryAfter returns the rounded-up lifetime of the oldest active reservation
// when the key has reached its limit, or zero while the key can be reserved.
func (l *RateLimiter) RetryAfter(key string) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	if !now.Before(l.sweepAt) {
		l.sweep(now)
	}
	ts := l.prune(key, now)
	if len(ts) == 0 || len(ts) < l.max {
		return 0
	}
	retry := ts[0].Add(l.window).Sub(now)
	if retry <= 0 {
		return 0
	}
	seconds := (retry-1)/time.Second + 1
	const maxDuration = time.Duration(1<<63 - 1)
	if seconds > maxDuration/time.Second {
		return maxDuration
	}
	return seconds * time.Second
}

func (l *RateLimiter) size() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.fails)
}

// Keep the original package-internal constructor as an alias for focused
// regression tests of the pre-existing limiter semantics.
type limiter = RateLimiter

func newLimiter(max int, window time.Duration, maxKeys int, now func() time.Time) *RateLimiter {
	return NewRateLimiter(max, window, maxKeys, now)
}
