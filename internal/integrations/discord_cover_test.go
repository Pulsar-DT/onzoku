package integrations

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestResolveMusicBrainzCoverURLDoesNotCacheTransientErrors(t *testing.T) {
	store := openIntegrationsTestStore(t)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	mgr := NewDiscordPresenceManager(store.Users, log)
	mgr.SetMusicBrainzLimiter(NewRateLimiter(0))
	defer mgr.Close()

	var mbzCalls atomic.Int32
	var mbzStatus atomic.Int32
	mbzStatus.Store(http.StatusTooManyRequests)

	var caaCalls atomic.Int32
	var caaStatus atomic.Int32
	caaStatus.Store(http.StatusServiceUnavailable)

	mockSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/release-group/":
			mbzCalls.Add(1)
			st := int(mbzStatus.Load())
			if st != http.StatusOK {
				http.Error(w, "transient", st)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"release-groups": []map[string]string{
					{"id": "rg-transient-1"},
				},
			})
		case "/release-group/rg-transient-1":
			caaCalls.Add(1)
			st := int(caaStatus.Load())
			if st != http.StatusOK {
				http.Error(w, "transient", st)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"images": []map[string]any{
					{
						"front": true,
						"image": "https://coverartarchive.org/release/r1/front.jpg",
						"thumbnails": map[string]string{
							"500": "https://coverartarchive.org/release/r1/front-500.jpg",
						},
					},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer mockSrv.Close()
	mgr.SetCoverArtBases(mockSrv.URL, mockSrv.URL)

	ctx := context.Background()
	st := DiscordPlaybackState{
		Artist: "M83",
		Album:  "Hurry Up, We're Dreaming",
	}

	// 1. MBZ returns 429 -> empty result must NOT be cached.
	if got := mgr.resolveMusicBrainzCoverURL(ctx, st); got != "" {
		t.Fatalf("expected empty URL on 429, got %q", got)
	}
	if mbzCalls.Load() != 1 {
		t.Fatalf("expected 1 MBZ call, got %d", mbzCalls.Load())
	}

	// 2. MBZ succeeds, CAA returns 503 -> empty result must NOT be cached.
	mbzStatus.Store(http.StatusOK)
	if got := mgr.resolveMusicBrainzCoverURL(ctx, st); got != "" {
		t.Fatalf("expected empty URL on CAA 503, got %q", got)
	}
	if mbzCalls.Load() != 2 || caaCalls.Load() != 1 {
		t.Fatalf("expected MBZ=2 CAA=1, got MBZ=%d CAA=%d", mbzCalls.Load(), caaCalls.Load())
	}

	// 3. CAA recovers with 200 -> resolves cover URL and caches it.
	caaStatus.Store(http.StatusOK)
	want := "https://coverartarchive.org/release/r1/front-500.jpg"
	if got := mgr.resolveMusicBrainzCoverURL(ctx, st); got != want {
		t.Fatalf("expected %q after recovery, got %q", want, got)
	}
	if got := mgr.resolveMusicBrainzCoverURL(ctx, st); got != want {
		t.Fatalf("expected cached %q, got %q", want, got)
	}
	if mbzCalls.Load() != 3 || caaCalls.Load() != 2 {
		t.Fatalf("expected cached hit without extra HTTP calls (MBZ=3 CAA=2), got MBZ=%d CAA=%d", mbzCalls.Load(), caaCalls.Load())
	}

	// 4. Definitive 404 / no-match IS cached so subsequent calls do not re-query.
	var missCalls atomic.Int32
	missSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		missCalls.Add(1)
		http.NotFound(w, r)
	}))
	defer missSrv.Close()
	mgr.SetCoverArtBases(missSrv.URL, missSrv.URL)

	missState := DiscordPlaybackState{
		AlbumMBID: "mbid-definitely-missing",
	}
	if got := mgr.resolveMusicBrainzCoverURL(ctx, missState); got != "" {
		t.Fatalf("expected empty URL on 404, got %q", got)
	}
	firstCount := missCalls.Load()
	if firstCount == 0 {
		t.Fatalf("expected at least 1 CAA lookup on 404")
	}
	if got := mgr.resolveMusicBrainzCoverURL(ctx, missState); got != "" {
		t.Fatalf("expected cached empty URL on second 404 lookup, got %q", got)
	}
	if missCalls.Load() != firstCount {
		t.Fatalf("expected definitive 404 to be cached (calls=%d, want %d)", missCalls.Load(), firstCount)
	}
}

func TestRateLimiterDoesNotConsumeSlotOnCancel(t *testing.T) {
	// 20 req/s => 50ms interval.
	rl := NewRateLimiter(20)

	// 1. Pre-cancelled context must not consume the initial immediate slot.
	preCanceled, cancelPre := context.WithCancel(context.Background())
	cancelPre()
	if err := rl.Acquire(preCanceled); err == nil {
		t.Fatal("expected error for pre-cancelled context")
	}

	start := time.Now()
	if err := rl.Acquire(context.Background()); err != nil {
		t.Fatalf("first valid Acquire failed: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 25*time.Millisecond {
		t.Fatalf("first valid Acquire was delayed by pre-cancelled caller: %v", elapsed)
	}

	// 2. Multiple callers cancelling while waiting must not push r.next further out.
	for i := 0; i < 5; i++ {
		waitCtx, cancelWait := context.WithTimeout(context.Background(), 5*time.Millisecond)
		err := rl.Acquire(waitCtx)
		cancelWait()
		if err == nil {
			t.Fatalf("expected cancel error on iteration %d", i)
		}
	}

	afterCancels := time.Now()
	if err := rl.Acquire(context.Background()); err != nil {
		t.Fatalf("Acquire after cancelled waiters failed: %v", err)
	}
	if elapsed := time.Since(afterCancels); elapsed > 120*time.Millisecond {
		t.Fatalf("cancelled waiters consumed future slots; next Acquire took %v", elapsed)
	}
}

func TestDiscordCoverUsesSharedMusicBrainzLimiter(t *testing.T) {
	store := openIntegrationsTestStore(t)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	mgr := NewDiscordPresenceManager(store.Users, log)
	defer mgr.Close()

	// Share a 20 req/s (50ms) limiter.
	shared := NewRateLimiter(20)
	mgr.SetMusicBrainzLimiter(shared)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"release-groups": []any{}})
	}))
	defer srv.Close()
	mgr.SetCoverArtBases(srv.URL, srv.URL)

	// Consume a slot on the shared limiter as if MusicBrainzClient just made a call.
	if err := shared.Acquire(context.Background()); err != nil {
		t.Fatalf("shared Acquire: %v", err)
	}
	start := time.Now()
	_, _ = mgr.lookupMBZReleaseGroup(context.Background(), "Artist", "Album")
	if elapsed := time.Since(start); elapsed < 35*time.Millisecond {
		t.Fatalf("expected lookupMBZReleaseGroup to wait on shared limiter, elapsed=%v", elapsed)
	}
}
