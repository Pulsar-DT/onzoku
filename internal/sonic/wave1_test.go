package sonic

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pulsar-dt/onzoku/internal/db"
	"github.com/pulsar-dt/onzoku/internal/db/sqlite"
)

func TestCorpusCacheLibAccessGenInvalidation(t *testing.T) {
	ctx := context.Background()
	conn, err := sqlite.Open(":memory:")
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	if err := sqlite.Apply(conn, slog.Default()); err != nil {
		t.Fatalf("sqlite.Apply: %v", err)
	}
	store, err := db.NewStore(conn)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	defer func() { _ = store.Close() }()

	if err := store.Users.CreateUser(ctx, &db.UserModel{
		ID: "u1", UserName: "alice", Name: "Alice", Password: "pw",
	}); err != nil {
		t.Fatal(err)
	}
	libA, err := store.Scanner.UpsertLibrary(ctx, "LibA", "/music/a")
	if err != nil {
		t.Fatal(err)
	}
	libB, err := store.Scanner.UpsertLibrary(ctx, "LibB", "/music/b")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Users.GrantLibraryAccess(ctx, "u1", libA); err != nil {
		t.Fatal(err)
	}

	seedTrack := func(id string, lib int, vec []float32) {
		if err := store.Tracks.CreateTrack(ctx, &db.TrackModel{
			ID:        id,
			LibraryID: sql.NullInt64{Int64: int64(lib), Valid: true},
			Path:      fmt.Sprintf("/music/%d/%s.flac", lib, id),
			Title:     id,
			Artist:    "Artist",
			Suffix:    "flac",
			Lyrics:    []byte("[]"),
		}); err != nil {
			t.Fatal(err)
		}
		if err := store.Sonic.Upsert(ctx, &db.SonicEmbedding{
			MediaFileID: id,
			Embedding:   vec,
			BPM:         120,
			Energy:      0.5,
			Brightness:  0.5,
		}); err != nil {
			t.Fatal(err)
		}
	}

	seedTrack("a-1", libA, []float32{1, 0, 0, 0})
	seedTrack("a-2", libA, []float32{0.5, 0.5, 0, 0})
	seedTrack("b-1", libB, []float32{1, 0, 0, 0}) // exact match in libB

	cache := NewCorpusCache()
	cache.SetLibAccessGen(store.Users.LibAccessGen)

	// Warm cache while u1 only has access to libA: b-1 must NOT appear.
	hits1, ok, err := cache.SimilarForTrack(ctx, store.Sonic, "u1", "a-1", 5, true)
	if err != nil || !ok {
		t.Fatalf("SimilarForTrack 1 = (%v, %v, %v)", hits1, ok, err)
	}
	for _, h := range hits1 {
		if h.MediaFileID == "b-1" {
			t.Fatalf("b-1 leaked before library access was granted")
		}
	}

	// Grant libB -> LibAccessGen bumps -> cache reloads automatically without explicit InvalidateUser.
	if err := store.Users.GrantLibraryAccess(ctx, "u1", libB); err != nil {
		t.Fatal(err)
	}
	hits2, ok, err := cache.SimilarForTrack(ctx, store.Sonic, "u1", "a-1", 5, true)
	if err != nil || !ok {
		t.Fatalf("SimilarForTrack 2 = (%v, %v, %v)", hits2, ok, err)
	}
	foundB := false
	for _, h := range hits2 {
		if h.MediaFileID == "b-1" {
			foundB = true
		}
	}
	if !foundB {
		t.Fatalf("expected b-1 after GrantLibraryAccess, got %+v", hits2)
	}

	// Revoke libB -> b-1 disappears immediately on next lookup.
	if err := store.Users.SetUserLibraryAccess(ctx, "u1", []int{libA}); err != nil {
		t.Fatal(err)
	}
	hits3, ok, err := cache.SimilarForTrack(ctx, store.Sonic, "u1", "a-1", 5, true)
	if err != nil || !ok {
		t.Fatalf("SimilarForTrack 3 = (%v, %v, %v)", hits3, ok, err)
	}
	for _, h := range hits3 {
		if h.MediaFileID == "b-1" {
			t.Fatalf("b-1 still present after library access was revoked")
		}
	}
}

func TestCorpusCacheSingleflightDeduplicatesConcurrentMisses(t *testing.T) {
	ctx := context.Background()
	store, userID := setupSonicCacheStore(t)
	cache := NewCorpusCache()
	cache.SetLibAccessGen(store.Users.LibAccessGen)

	const callers = 16
	start := make(chan struct{})
	var wg sync.WaitGroup
	errs := make(chan error, callers)

	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, ok, err := cache.SimilarForTrack(ctx, store.Sonic, userID, "tr-00", 5, true)
			if err != nil {
				errs <- err
				return
			}
			if !ok {
				errs <- fmt.Errorf("expected ok=true")
			}
		}()
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent SimilarForTrack failed: %v", err)
	}

	_, misses, scopes := cache.Stats()
	if misses != 1 {
		t.Fatalf("expected singleflight to collapse %d concurrent cold misses into 1, got misses=%d", callers, misses)
	}
	if scopes != 1 {
		t.Fatalf("scopes = %d, want 1", scopes)
	}
}

type batchTestWorkerProc struct {
	analyzed *atomic.Int32
	onEach   func()
}

func (p *batchTestWorkerProc) Analyze(_ context.Context, _ string, _ float64) (*AnalysisResult, error) {
	n := p.analyzed.Add(1)
	if p.onEach != nil {
		p.onEach()
	}
	return &AnalysisResult{
		Embedding:  []float32{float32(n), 0.5, 0.25, 0.1},
		Mood:       "calm",
		Energy:     0.4,
		Brightness: 0.5,
		BPM:        110,
	}, nil
}

func (p *batchTestWorkerProc) Close() error { return nil }

type batchTestStarter struct {
	analyzed *atomic.Int32
	onEach   func()
}

func (s *batchTestStarter) StartWorker(_ context.Context, _, _ string, _ []string) (WorkerProcess, error) {
	return &batchTestWorkerProc{analyzed: s.analyzed, onEach: s.onEach}, nil
}

func TestManagerBatchAnalysisDebouncesCorpusInvalidation(t *testing.T) {
	ctx := context.Background()
	conn, err := sqlite.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	if err := sqlite.Apply(conn, slog.Default()); err != nil {
		t.Fatal(err)
	}
	store, err := db.NewStore(conn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()

	libID, err := store.Scanner.UpsertLibrary(ctx, "Lib", "/music")
	if err != nil {
		t.Fatal(err)
	}
	const trackCount = 6
	for i := 0; i < trackCount; i++ {
		if err := store.Tracks.CreateTrack(ctx, &db.TrackModel{
			ID:        fmt.Sprintf("btr-%02d", i),
			LibraryID: sql.NullInt64{Int64: int64(libID), Valid: true},
			Path:      fmt.Sprintf("/music/btr-%02d.flac", i),
			Title:     fmt.Sprintf("Track %d", i),
			Artist:    "Artist",
			Suffix:    "flac",
			Duration:  180,
			Lyrics:    []byte("[]"),
		}); err != nil {
			t.Fatal(err)
		}
	}

	dataDir := t.TempDir()
	// Create dummy venv python so IsInstalled() returns true.
	venvBin := filepath.Join(dataDir, venvDirName, "bin")
	if err := os.MkdirAll(venvBin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(venvBin, "python"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	m := NewManager(dataDir, store, nil)
	defer m.Close()
	m.SetLookPath(func(name string) (string, error) { return "/usr/bin/" + name, nil })
	m.mu.Lock()
	m.installed = true
	m.installChecked = true
	m.invalidateInterval = 10 * time.Second // ensure periodic ticker doesn't fire during fast batch
	m.config.Workers = 1
	m.mu.Unlock()

	var analyzed atomic.Int32
	genBefore := store.Sonic.EmbGen()
	var midBatchGen atomic.Uint64
	m.SetWorkerStarter(&batchTestStarter{
		analyzed: &analyzed,
		onEach: func() {
			if analyzed.Load() == 3 {
				midBatchGen.Store(store.Sonic.EmbGen())
			}
		},
	})

	if err := m.StartAnalysis(ctx, false); err != nil {
		t.Fatalf("StartAnalysis: %v", err)
	}

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if !m.Status(ctx).Running && analyzed.Load() == trackCount {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	// Allow final defer cleanup to settle.
	time.Sleep(30 * time.Millisecond)

	if got := analyzed.Load(); got != trackCount {
		t.Fatalf("analyzed = %d, want %d", got, trackCount)
	}
	// Mid-batch EmbGen must not have been bumped on every track.
	if mid := midBatchGen.Load(); mid != genBefore {
		t.Fatalf("expected EmbGen to stay debounced mid-batch (before=%d, mid=%d)", genBefore, mid)
	}
	// Final flush at end of batch must bump EmbGen exactly once.
	if after := store.Sonic.EmbGen(); after != genBefore+1 {
		t.Fatalf("expected exactly 1 debounced EmbGen bump after batch, got before=%d after=%d", genBefore, after)
	}
}
