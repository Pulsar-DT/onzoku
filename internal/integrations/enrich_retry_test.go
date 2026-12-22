package integrations

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestRateLimiterBackoffAndCancel(t *testing.T) {
	rl := NewRateLimiter(0)
	rl.Backoff(40 * time.Millisecond)

	start := time.Now()
	if err := rl.Acquire(context.Background()); err != nil {
		t.Fatalf("Acquire after Backoff: %v", err)
	}
	if elapsed := time.Since(start); elapsed < 25*time.Millisecond {
		t.Fatalf("Acquire returned too quickly after Backoff: %v", elapsed)
	}

	rl.Backoff(5 * time.Second)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := rl.Acquire(ctx); err == nil {
		t.Fatal("expected context deadline error during Backoff")
	}
}

func TestParseRetryAfter(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)

	if d, ok := parseRetryAfter("3", now); !ok || d != 3*time.Second {
		t.Fatalf("delta seconds = %v, %v; want 3s, true", d, ok)
	}
	if d, ok := parseRetryAfter("99999", now); !ok || d != mbMaxRetryAfter {
		t.Fatalf("clamped delta = %v, %v; want %v, true", d, ok, mbMaxRetryAfter)
	}
	future := now.Add(7 * time.Second).UTC().Format(http.TimeFormat)
	if d, ok := parseRetryAfter(future, now); !ok || d != 7*time.Second {
		t.Fatalf("http-date = %v, %v; want 7s, true", d, ok)
	}
	if _, ok := parseRetryAfter("0", now); ok {
		t.Fatal("expected 0 to return ok=false")
	}
	if _, ok := parseRetryAfter("invalid", now); ok {
		t.Fatal("expected invalid header to return ok=false")
	}
}

func TestMusicBrainzClientRetriesOn503And429(t *testing.T) {
	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := attempts.Add(1)
		switch n {
		case 1:
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":"Your requests are exceeding the allowable rate limit."}`))
			return
		case 2:
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":"rate limited"}`))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":            "mbid-ok",
			"title":         "Recovered Album",
			"annotation":    "Retry worked",
			"release-group": map[string]any{"id": "rg-ok"},
		})
	}))
	defer srv.Close()

	mb := NewMusicBrainzClient(srv.URL + "/ws/2")
	mb.Limiter = NewRateLimiter(0)
	mb.RetryBaseDelay = 5 * time.Millisecond
	mb.MaxRetries = 4

	start := time.Now()
	rel, err := mb.LookupRelease(context.Background(), "Artist", "Recovered Album", "mbid-ok", "")
	if err != nil {
		t.Fatalf("LookupRelease after retries: %v", err)
	}
	if rel.ReleaseMBID != "mbid-ok" || rel.Notes != "Retry worked" {
		t.Fatalf("unexpected release: %+v", rel)
	}
	if got := attempts.Load(); got != 3 {
		t.Fatalf("attempts = %d, want 3", got)
	}
	if elapsed := time.Since(start); elapsed < 900*time.Millisecond {
		t.Fatalf("expected Retry-After: 1 to pause ~1s, elapsed=%v", elapsed)
	}
}

func TestAlbumInfoEngineProcessesLargeLibraryThroughRateLimits(t *testing.T) {
	const totalAlbums = 120

	var (
		mu          sync.Mutex
		reqCount    int
		album50Hits int
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		reqCount++
		cur := reqCount
		mbid := strings.TrimPrefix(r.URL.Path, "/ws/2/release/")
		if mbid == "mb-rel-050" {
			album50Hits++
			// Fail more than MaxRetries on round 0 so the pass-level retry sweep must recover it.
			if album50Hits <= 4 {
				mu.Unlock()
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte(`{"error":"temporary overload"}`))
				return
			}
		}
		mu.Unlock()

		// Inject periodic 503 rate limits throughout the pass.
		if cur%10 == 0 {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":"rate limit"}`))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":            mbid,
			"title":         "Album " + mbid,
			"annotation":    "Notes for " + mbid,
			"release-group": map[string]any{"id": "rg-" + mbid},
		})
	}))
	defer srv.Close()

	s := openIntegrationsTestStore(t)
	ctx := context.Background()
	for i := 0; i < totalAlbums; i++ {
		alID := fmt.Sprintf("al-%03d", i)
		mbID := fmt.Sprintf("mb-rel-%03d", i)
		name := fmt.Sprintf("Album %03d", i)
		if err := s.Scanner.CreateAlbum(ctx, alID, 1, name, name); err != nil {
			t.Fatal(err)
		}
		if _, err := s.DB().ExecContext(ctx, `UPDATE album SET mbz_album_id = ? WHERE id = ?`, mbID, alID); err != nil {
			t.Fatal(err)
		}
	}

	mb := NewMusicBrainzClient(srv.URL + "/ws/2")
	mb.Limiter = NewRateLimiter(0)
	mb.RetryBaseDelay = time.Millisecond
	mb.MaxRetries = 2

	var notifyCount atomic.Int32
	alEng := NewAlbumInfoEngine(s.Albums, s.Integrations, mb, slog.New(slog.NewTextHandler(io.Discard, nil)))
	alEng.cooldownBase = time.Millisecond
	alEng.OnAlbumEnriched = func() { notifyCount.Add(1) }

	n, err := alEng.runPass(ctx)
	if err != nil {
		t.Fatalf("runPass: %v", err)
	}
	if n != totalAlbums {
		t.Fatalf("processed = %d, want %d", n, totalAlbums)
	}
	st := alEng.Status(ctx)
	if st.Enriched != totalAlbums || st.Missing != 0 {
		t.Fatalf("status = %+v, want Enriched=%d Missing=0", st, totalAlbums)
	}
	if got := notifyCount.Load(); got < 2 {
		t.Fatalf("OnAlbumEnriched called %d times, want >= 2 (incremental notifications)", got)
	}
}

func TestArtistInfoEngineRetrySweepAndPersistentOutageCap(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/ws/2/artist/mb-ar-flaky" {
			// Fail 3 times (exceeding MaxRetries=1 on round 0), then succeed on round 1.
			if hits.Add(1) <= 2 {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":             "mb-ar-flaky",
				"name":           "Flaky Artist",
				"disambiguation": "Recovered on retry sweep",
			})
			return
		}
		// Persistent 503 for mb-ar-dead.
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()

	s := openIntegrationsTestStore(t)
	ctx := context.Background()
	if err := s.Scanner.UpsertArtist(ctx, "ar-flaky", "Flaky Artist", "Flaky Artist"); err != nil {
		t.Fatal(err)
	}
	if err := s.Scanner.SetArtistMBIDIfEmpty(ctx, "ar-flaky", "mb-ar-flaky"); err != nil {
		t.Fatal(err)
	}
	if err := s.Scanner.UpsertArtist(ctx, "ar-dead", "Dead Artist", "Dead Artist"); err != nil {
		t.Fatal(err)
	}
	if err := s.Scanner.SetArtistMBIDIfEmpty(ctx, "ar-dead", "mb-ar-dead"); err != nil {
		t.Fatal(err)
	}

	mb := NewMusicBrainzClient(srv.URL + "/ws/2")
	mb.Limiter = NewRateLimiter(0)
	mb.RetryBaseDelay = time.Millisecond
	mb.MaxRetries = 1

	arEng := NewArtistInfoEngine(s.Artists, s.Integrations, mb, nil, filepath.Join(t.TempDir(), "art"), slog.New(slog.NewTextHandler(io.Discard, nil)))
	arEng.cooldownBase = time.Millisecond

	n, err := arEng.runPass(ctx)
	if err != nil {
		t.Fatalf("runPass: %v", err)
	}
	if n != 1 {
		t.Fatalf("processed = %d, want 1 (flaky recovered, dead stopped cleanly)", n)
	}
	flaky, _ := s.Artists.GetArtistByID(ctx, "ar-flaky")
	if flaky == nil || flaky.Biography != "Recovered on retry sweep" {
		t.Fatalf("flaky artist = %+v", flaky)
	}
	if status, _ := s.Integrations.GetMBArtistInfo(ctx, "ar-dead"); status != "" {
		t.Fatalf("persistently failing artist should remain pending, got status=%q", status)
	}
}
