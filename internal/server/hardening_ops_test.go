package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pulsar-dt/onzoku/internal/config"
	"github.com/pulsar-dt/onzoku/internal/db"
	"github.com/pulsar-dt/onzoku/internal/integrations"
	"github.com/pulsar-dt/onzoku/internal/logging"
	"github.com/pulsar-dt/onzoku/internal/subsonic"
)

func TestTrustedProxyAuthClientIP(t *testing.T) {
	srv := &Server{
		config: &config.Config{
			TrustedProxies: []string{"127.0.0.1", "10.0.0.0/8"},
		},
	}

	// Direct connection from untrusted remote address: ignore spoofed headers.
	reqUntrusted := httptest.NewRequest(http.MethodGet, "/rest/ping.view", nil)
	reqUntrusted.RemoteAddr = "198.51.100.77:54321"
	reqUntrusted.Header.Set("X-Forwarded-For", "203.0.113.9")
	reqUntrusted.Header.Set("X-Real-IP", "203.0.113.10")
	if got := srv.authClientIP(reqUntrusted); got != "198.51.100.77" {
		t.Fatalf("untrusted RemoteAddr got %q, want 198.51.100.77", got)
	}

	// Empty TrustedProxies fails closed (ignores headers).
	noProxySrv := &Server{config: &config.Config{}}
	reqLoopback := httptest.NewRequest(http.MethodGet, "/rest/ping.view", nil)
	reqLoopback.RemoteAddr = "127.0.0.1:44444"
	reqLoopback.Header.Set("X-Forwarded-For", "203.0.113.9")
	if got := noProxySrv.authClientIP(reqLoopback); got != "127.0.0.1" {
		t.Fatalf("default empty TrustedProxies got %q, want 127.0.0.1", got)
	}

	// Trusted proxy chain: walks right-to-left, ignoring attacker-prepended spoofed hop.
	reqProxy := httptest.NewRequest(http.MethodGet, "/rest/ping.view", nil)
	reqProxy.RemoteAddr = "10.1.2.3:8080"
	reqProxy.Header.Set("X-Forwarded-For", "1.1.1.1, 203.0.113.42, 10.0.0.5")
	if got := srv.authClientIP(reqProxy); got != "203.0.113.42" {
		t.Fatalf("trusted chain got %q, want 203.0.113.42", got)
	}

	// X-Real-IP fallback when X-Forwarded-For is absent.
	reqRealIP := httptest.NewRequest(http.MethodGet, "/rest/ping.view", nil)
	reqRealIP.RemoteAddr = "127.0.0.1:9000"
	reqRealIP.Header.Set("X-Real-IP", "203.0.113.88")
	if got := srv.authClientIP(reqRealIP); got != "203.0.113.88" {
		t.Fatalf("X-Real-IP fallback got %q, want 203.0.113.88", got)
	}

	// Malformed X-Real-IP falls back safely to remote IP.
	reqBadReal := httptest.NewRequest(http.MethodGet, "/rest/ping.view", nil)
	reqBadReal.RemoteAddr = "127.0.0.1:9000"
	reqBadReal.Header.Set("X-Real-IP", "not-an-ip")
	if got := srv.authClientIP(reqBadReal); got != "127.0.0.1" {
		t.Fatalf("malformed X-Real-IP got %q, want 127.0.0.1", got)
	}
}

func seedTestTrackForUser(t *testing.T, srv *Server, libID int, artistID, albumID, trackID string) {
	t.Helper()
	ctx := context.Background()
	if err := srv.store.Scanner.UpsertArtist(ctx, artistID, "Artist", "Artist"); err != nil {
		t.Fatal(err)
	}
	if err := srv.store.Scanner.CreateAlbum(ctx, albumID, libID, "Album", "Artist"); err != nil {
		t.Fatal(err)
	}
	if err := srv.store.Tracks.CreateTrack(ctx, &db.TrackModel{
		ID:        trackID,
		LibraryID: sql.NullInt64{Int64: int64(libID), Valid: true},
		FolderID:  "/lib",
		Path:      "/lib/" + trackID + ".flac",
		Title:     "Song " + trackID,
		Artist:    "Artist",
		ArtistID:  sql.NullString{String: artistID, Valid: true},
		Album:     "Album",
		AlbumID:   sql.NullString{String: albumID, Valid: true},
		Suffix:    "flac",
		Duration:  180,
		Lyrics:    []byte("[]"),
	}); err != nil {
		t.Fatal(err)
	}
}

func TestAtomicInteractionsAndConcurrentClobberPrevention(t *testing.T) {
	srv := newTestServer(t)
	ctx := context.Background()
	userID, apiKey, libID := seedLibraryUser(t, srv, "atomicuser", false)
	seedTestTrackForUser(t, srv, libID, "atom-ar1", "atom-al1", "atom-tr1")
	const trackID = "atom-tr1"
	const albumID = "atom-al1"

	// Scrobble, rate, star, unstar must preserve orthogonal fields.
	if resp := callREST(t, srv, http.MethodGet, "scrobble.view?"+testQS+"&apiKey="+apiKey+"&id="+trackID+"&submission=true"); resp.Status != "ok" {
		t.Fatalf("scrobble: %+v", resp)
	}
	if resp := callREST(t, srv, http.MethodGet, "setRating.view?"+testQS+"&apiKey="+apiKey+"&id="+trackID+"&rating=5"); resp.Status != "ok" {
		t.Fatalf("setRating: %+v", resp)
	}
	if resp := callREST(t, srv, http.MethodGet, "star.view?"+testQS+"&apiKey="+apiKey+"&id="+trackID); resp.Status != "ok" {
		t.Fatalf("star: %+v", resp)
	}

	ts, err := srv.store.Interactions.GetTrackStats(ctx, userID, trackID)
	if err != nil || ts == nil {
		t.Fatalf("GetTrackStats: %v", err)
	}
	if ts.PlayCount != 1 || ts.Rating != 5 || !ts.Starred {
		t.Fatalf("after sequential scrobble+rate+star got %+v, want PlayCount=1 Rating=5 Starred=true", ts)
	}

	// Unstar preserves play_count and rating.
	if resp := callREST(t, srv, http.MethodGet, "unstar.view?"+testQS+"&apiKey="+apiKey+"&id="+trackID); resp.Status != "ok" {
		t.Fatalf("unstar: %+v", resp)
	}
	ts, _ = srv.store.Interactions.GetTrackStats(ctx, userID, trackID)
	if ts.PlayCount != 1 || ts.Rating != 5 || ts.Starred {
		t.Fatalf("after unstar got %+v, want PlayCount=1 Rating=5 Starred=false", ts)
	}

	// Concurrent scrobble + star + setRating must never clobber fields.
	const workers = 6
	const loops = 5
	var wg sync.WaitGroup
	for g := 0; g < workers; g++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			for i := 0; i < loops; i++ {
				switch idx % 3 {
				case 0:
					_ = srv.store.Interactions.IncrementTrackPlayCount(ctx, userID, trackID, time.Now())
				case 1:
					_ = srv.store.Interactions.SetTrackStarred(ctx, userID, trackID, true)
				case 2:
					_ = srv.store.Interactions.SetTrackRating(ctx, userID, trackID, 4)
				}
			}
		}(g)
	}
	wg.Wait()

	ts, _ = srv.store.Interactions.GetTrackStats(ctx, userID, trackID)
	wantPlays := 1 + 2*loops
	if ts.PlayCount != wantPlays || ts.Rating != 4 || !ts.Starred {
		t.Fatalf("after concurrent updates got PlayCount=%d Rating=%d Starred=%v; want %d / 4 / true",
			ts.PlayCount, ts.Rating, ts.Starred, wantPlays)
	}

	// Album and artist star/rating isolation too.
	_ = callREST(t, srv, http.MethodGet, "setRating.view?"+testQS+"&apiKey="+apiKey+"&id="+albumID+"&rating=3")
	_ = callREST(t, srv, http.MethodGet, "star.view?"+testQS+"&apiKey="+apiKey+"&albumId="+albumID)
	alStats, _ := srv.store.Interactions.GetAlbumStats(ctx, userID, albumID)
	if alStats == nil || alStats.Rating != 3 || !alStats.Starred {
		t.Fatalf("album stats = %+v, want Rating=3 Starred=true", alStats)
	}
}

func TestScrobbleSubmissionFalseAppearsInGetNowPlaying(t *testing.T) {
	srv := newTestServer(t)
	_, apiKey, libID := seedLibraryUser(t, srv, "npuser", false)
	seedTestTrackForUser(t, srv, libID, "np-ar1", "np-al1", "np-tr1")

	// Send Subsonic standard now-playing ping without prior savePlayQueue.
	if resp := callREST(t, srv, http.MethodGet, "scrobble.view?"+testQS+"&apiKey="+apiKey+"&id=np-tr1&submission=false"); resp.Status != "ok" {
		t.Fatalf("scrobble submission=false failed: %+v", resp)
	}

	np := callREST(t, srv, http.MethodGet, "getNowPlaying.view?"+testQS+"&apiKey="+apiKey)
	if np.NowPlaying == nil || len(np.NowPlaying.Entry) != 1 || np.NowPlaying.Entry[0].ID != "np-tr1" {
		t.Fatalf("getNowPlaying after scrobble submission=false = %+v, want entry np-tr1", np.NowPlaying)
	}
	if np.NowPlaying.Entry[0].State != playbackStatePlaying {
		t.Fatalf("nowPlaying state = %q, want %q", np.NowPlaying.Entry[0].State, playbackStatePlaying)
	}
}

func TestOutboxStopNoGoroutineLeakWhenBgCtxCancelsFirst(t *testing.T) {
	t.Setenv("ONZOKU_DB", config.DBSQLite)
	conf, err := config.Load(config.LoadOptions{DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	logger, err := logging.New("error", conf.LogFile(), 100)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = logger.Close() })

	srv, err := NewServer(conf, logger)
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.Init(); err != nil {
		t.Fatal(err)
	}

	// Cancel bgCtx BEFORE stopIntegrations() runs; wait for outboxWait cleanly.
	srv.bgCancel()
	done := make(chan struct{})
	go func() {
		srv.outboxWait.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("outboxWait did not exit after bgCtx cancellation")
	}

	// Confirm outboxStop cleanup and full Shutdown remain clean and non-blocking.
	srv.Shutdown()
	_ = integrations.OutboxWorker{}
	_ = runtime.NumGoroutine()
}

func TestTranscoderEvictAsyncTrackedByBGWG(t *testing.T) {
	dir := t.TempDir()
	// Create 2MB dummy cache files exceeding 1B budget so evictAsync runs.
	f1 := filepath.Join(dir, "t-track1-hash1.mp3")
	if err := os.WriteFile(f1, make([]byte, 1024), 0o600); err != nil {
		t.Fatal(err)
	}

	var bgWG sync.WaitGroup
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	tc := newTranscoder("ffmpeg", dir, 0, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
	tc.budget = 100
	tc.bgCtx = ctx
	tc.bgWG = &bgWG

	tc.evictAsync()
	bgWG.Wait()

	if _, err := os.Stat(f1); !os.IsNotExist(err) {
		t.Fatalf("expected evictAsync to delete file before bgWG.Wait returned; err=%v", err)
	}
}

func TestOpsHandlersHealthReadyMetrics(t *testing.T) {
	srv := newTestServer(t)

	// 1. /healthz -> 200 {"status":"ok"}
	wHealth := httptest.NewRecorder()
	srv.healthzHandler(wHealth, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if wHealth.Code != http.StatusOK {
		t.Fatalf("healthz code = %d, want 200", wHealth.Code)
	}
	var payload map[string]string
	if err := json.Unmarshal(wHealth.Body.Bytes(), &payload); err != nil || payload["status"] != "ok" {
		t.Fatalf("healthz body = %s, err=%v", wHealth.Body.String(), err)
	}

	// 2. /readyz -> 200 {"status":"ok"} while DB open
	wReady := httptest.NewRecorder()
	srv.readyzHandler(wReady, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if wReady.Code != http.StatusOK {
		t.Fatalf("readyz code = %d, body=%s", wReady.Code, wReady.Body.String())
	}

	// 3. /metrics -> Prometheus text format with expected metric families
	if srv.transcoder != nil {
		srv.transcoder.cacheHits.Add(7)
		srv.transcoder.cacheMisses.Add(2)
	}
	wMetrics := httptest.NewRecorder()
	srv.metricsHandler(wMetrics, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if wMetrics.Code != http.StatusOK {
		t.Fatalf("metrics code = %d, want 200", wMetrics.Code)
	}
	if ct := wMetrics.Header().Get("Content-Type"); !strings.Contains(ct, "text/plain") {
		t.Fatalf("metrics Content-Type = %q", ct)
	}
	body := wMetrics.Body.String()
	for _, want := range []string{
		"onzoku_active_streams ",
		"onzoku_transcode_cache_hits_total 7",
		"onzoku_transcode_cache_misses_total 2",
		"onzoku_transcode_cache_bytes ",
		"onzoku_library_tracks ",
		"onzoku_library_albums ",
		"onzoku_library_artists ",
		"onzoku_scan_active ",
		"onzoku_sonic_running ",
		"onzoku_uptime_seconds ",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("metrics output missing %q:\n%s", want, body)
		}
	}

	// 4. /readyz after Shutdown -> 503 Service Unavailable
	srv.Shutdown()
	wDown := httptest.NewRecorder()
	srv.readyzHandler(wDown, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if wDown.Code != http.StatusServiceUnavailable {
		t.Fatalf("readyz after Shutdown code = %d, want 503", wDown.Code)
	}
	_ = db.ErrNoRows
	_ = subsonic.ErrGeneric
}
