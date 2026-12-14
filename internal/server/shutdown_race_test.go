package server

import (
	"context"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pulsar-dt/onzoku/internal/config"
	dbsqlite "github.com/pulsar-dt/onzoku/internal/db/sqlite"
	"github.com/pulsar-dt/onzoku/internal/logging"
)

func TestPlaybackManagerConcurrentReportAndSnapshot(t *testing.T) {
	pm := NewPlaybackManager()

	const (
		writers    = 8
		readers    = 8
		iterations = 500
	)

	var wg sync.WaitGroup
	states := []string{playbackStateStarting, playbackStatePlaying, playbackStatePaused, playbackStateStopped}

	for w := 0; w < writers; w++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < iterations; i++ {
				st := states[i%len(states)]
				sess := pm.Report("user-1", "track-1", "song", st, int64(i*100), 1.0+float64(i%3)*0.25, i%2 == 0, true, 180000)
				// Reading fields from the returned copy must not race with concurrent Report calls.
				_ = sess.noScrobble
				_ = sess.state
				_ = sess.positionAt(time.Now())
			}
		}(w)
	}

	for r := 0; r < readers; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < iterations; i++ {
				snap := pm.Snapshot()
				now := time.Now()
				for _, sess := range snap {
					_ = sess.state
					_ = sess.rate
					_ = sess.noScrobble
					_ = sess.positionAt(now)
				}
			}
		}()
	}

	wg.Wait()

	// Verify Snapshot returns isolated copies that are not mutated by subsequent Report calls.
	pm.Report("user-iso", "track-iso", "song", playbackStatePlaying, 1000, 1.0, false, true, 120000)
	snap := pm.Snapshot()
	got := snap[playbackKey("user-iso", "track-iso")]
	if got == nil {
		t.Fatal("expected session in snapshot")
	}
	pm.Report("user-iso", "track-iso", "song", playbackStatePaused, 5000, 1.5, true, true, 120000)
	if got.state != playbackStatePlaying || got.posMS != 1000 || got.noScrobble {
		t.Fatalf("snapshot copy was mutated by subsequent Report: %+v", got)
	}
}

func TestServerGracefulShutdownCancelsBackgroundEnrichersAndWaits(t *testing.T) {
	t.Setenv("ONZOKU_DB", config.DBSQLite)
	dir := t.TempDir()
	conf, err := config.Load(config.LoadOptions{DataDir: dir})
	if err != nil {
		t.Fatalf("config: %v", err)
	}
	logger, err := logging.New("debug", conf.LogFile(), 100)
	if err != nil {
		t.Fatalf("logging: %v", err)
	}
	t.Cleanup(func() { _ = logger.Close() })

	srv, err := NewServer(conf, logger)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	if err := srv.Init(); err != nil {
		t.Fatalf("Init: %v", err)
	}

	started := make(chan struct{})
	var cancelled atomic.Bool
	var finished atomic.Bool
	var postShutdownCalls atomic.Int32

	srv.scanner.SetListenBrainzSyncHook(func(ctx context.Context) {
		if finished.Load() {
			postShutdownCalls.Add(1)
			return
		}
		close(started)
		<-ctx.Done()
		cancelled.Store(true)
		time.Sleep(20 * time.Millisecond)
		finished.Store(true)
	})

	srv.scanner.StartListenBrainzSync()

	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for background enricher hook to start")
	}

	srv.Shutdown()

	if srv.bgCtx.Err() == nil {
		t.Fatal("expected bgCtx to be cancelled after Shutdown")
	}
	if !cancelled.Load() {
		t.Fatal("expected background enricher context to be cancelled during Shutdown")
	}
	if !finished.Load() {
		t.Fatal("expected Shutdown to wait for background enricher to finish before returning")
	}

	// Shutdown must be idempotent.
	srv.Shutdown()

	// Starting enrichers after shutdown must be a no-op.
	srv.scanner.StartListenBrainzSync()
	srv.scanner.WaitBackground()
	if postShutdownCalls.Load() != 0 {
		t.Fatalf("expected no enricher runs after shutdown, got %d", postShutdownCalls.Load())
	}
}

func TestSQLiteMaxOpenConns(t *testing.T) {
	db, err := dbsqlite.Open(filepath.Join(t.TempDir(), "pool.db"))
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	defer func() { _ = db.Close() }()

	if got := db.Stats().MaxOpenConnections; got != 1 {
		t.Fatalf("sqlite MaxOpenConnections = %d, want 1", got)
	}
}
