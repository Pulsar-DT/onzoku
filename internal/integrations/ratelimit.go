package integrations

import (
	"context"
	"sync"
	"time"
)

// RateLimiter is a fixed-rate token bucket: the shared Last.fm API key is rate-limited to 1 request/second server-wide.
type RateLimiter struct {
	mu       sync.Mutex
	interval time.Duration
	next     time.Time
}

func NewRateLimiter(perSec float64) *RateLimiter {
	if perSec <= 0 {
		return &RateLimiter{interval: 0}
	}
	return &RateLimiter{interval: time.Duration(float64(time.Second) / perSec)}
}

// Acquire waits for the next request slot, or ctx to be cancelled.
func (r *RateLimiter) Acquire(ctx context.Context) error {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	now := time.Now()
	next := r.next
	if next.Before(now) {
		next = now
	}
	if r.interval > 0 {
		r.next = next.Add(r.interval)
	}
	wait := next.Sub(now)
	r.mu.Unlock()
	if wait <= 0 {
		return nil
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// Backoff pushes the next available request slot at least d from now so all
// callers sharing this limiter pause together during upstream rate limits.
func (r *RateLimiter) Backoff(d time.Duration) {
	if r == nil || d <= 0 {
		return
	}
	r.mu.Lock()
	until := time.Now().Add(d)
	if until.After(r.next) {
		r.next = until
	}
	r.mu.Unlock()
}
