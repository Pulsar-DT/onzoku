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

var defaultMusicBrainzLimiter = NewRateLimiter(1.0)

// SharedMusicBrainzLimiter returns the process-wide default MusicBrainz rate limiter (1 req/s).
func SharedMusicBrainzLimiter() *RateLimiter {
	return defaultMusicBrainzLimiter
}

// Acquire waits for the next request slot, or ctx to be cancelled.
// It never consumes a rate-limit slot if ctx is already cancelled or cancels while waiting.
func (r *RateLimiter) Acquire(ctx context.Context) error {
	if r == nil {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	for {
		r.mu.Lock()
		now := time.Now()
		if !r.next.After(now) {
			if r.interval > 0 {
				r.next = now.Add(r.interval)
			}
			r.mu.Unlock()
			return nil
		}
		wait := r.next.Sub(now)
		r.mu.Unlock()

		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
		if err := ctx.Err(); err != nil {
			return err
		}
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
