package sonic

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pulsar-dt/onzoku/internal/db"
	dbsqlite "github.com/pulsar-dt/onzoku/internal/db/sqlite"
)

func TestCosineSimilarity(t *testing.T) {
	if got := CosineSimilarity([]float32{1, 0, 0}, []float32{1, 0, 0}); math.Abs(got-1.0) > 1e-6 {
		t.Fatalf("identical = %v, want 1", got)
	}
	if got := CosineSimilarity([]float32{1, 0}, []float32{0, 1}); math.Abs(got) > 1e-6 {
		t.Fatalf("orthogonal = %v, want 0", got)
	}
	if got := CosineSimilarity([]float32{1, 0}, []float32{-1, 0}); math.Abs(got+1.0) > 1e-6 {
		t.Fatalf("opposite = %v, want -1", got)
	}
	if got := CosineSimilarity(nil, []float32{1}); got != 0 {
		t.Fatalf("empty = %v, want 0", got)
	}
	if got := CosineSimilarity([]float32{1, 2}, []float32{1}); got != 0 {
		t.Fatalf("mismatched = %v, want 0", got)
	}
	if got := CosineSimilarity([]float32{0, 0}, []float32{1, 0}); got != 0 {
		t.Fatalf("zero vector = %v, want 0", got)
	}
}

func TestFindSimilar(t *testing.T) {
	anchor := []float32{1, 0, 0}
	candidates := []db.SonicEmbedding{
		{MediaFileID: "orth", Embedding: []float32{0, 1, 0}, Mood: "chill"},
		{MediaFileID: "close", Embedding: []float32{0.9, 0.4359, 0}, Mood: "energetic", Energy: 0.8},
		{MediaFileID: "opp", Embedding: []float32{-1, 0, 0}, Mood: "dark"},
		{MediaFileID: "exact", Embedding: []float32{1, 0, 0}, Mood: "intense"},
		{MediaFileID: "bad-dim", Embedding: []float32{1, 0}},
	}

	hits := FindSimilar(anchor, candidates, 3)
	if len(hits) != 3 {
		t.Fatalf("len(hits) = %d, want 3", len(hits))
	}
	if hits[0].MediaFileID != "exact" || hits[1].MediaFileID != "close" || hits[2].MediaFileID != "orth" {
		t.Fatalf("unexpected order: %+v", hits)
	}
	if math.Abs(hits[0].Score-1.0) > 1e-6 {
		t.Fatalf("top score = %v, want 1.0", hits[0].Score)
	}

	if got := FindSimilar(anchor, candidates, 0); got != nil {
		t.Fatalf("count=0 should return nil, got %+v", got)
	}
}

func TestFindPath(t *testing.T) {
	start := []float32{1, 0}
	end := []float32{0, 1}
	candidates := []db.SonicEmbedding{
		{MediaFileID: "p0", Embedding: []float32{1.0, 0.0}},
		{MediaFileID: "p25", Embedding: []float32{0.9239, 0.3827}},
		{MediaFileID: "p50", Embedding: []float32{0.7071, 0.7071}},
		{MediaFileID: "p75", Embedding: []float32{0.3827, 0.9239}},
		{MediaFileID: "p100", Embedding: []float32{0.0, 1.0}},
	}

	path := FindPath(start, end, candidates, 5)
	if len(path) != 5 {
		t.Fatalf("len(path) = %d, want 5", len(path))
	}
	want := []string{"p0", "p25", "p50", "p75", "p100"}
	for i, w := range want {
		if path[i].MediaFileID != w {
			t.Fatalf("step %d = %s, want %s (full path: %+v)", i, path[i].MediaFileID, w, path)
		}
	}

	// Single step picks midpoint.
	mid := FindPath(start, end, candidates, 1)
	if len(mid) != 1 || mid[0].MediaFileID != "p50" {
		t.Fatalf("single step = %+v, want p50", mid)
	}

	// Count larger than candidates stops cleanly without duplicates.
	all := FindPath(start, end, candidates, 10)
	if len(all) != 5 {
		t.Fatalf("len(all) = %d, want 5", len(all))
	}
	seen := map[string]bool{}
	for _, h := range all {
		if seen[h.MediaFileID] {
			t.Fatalf("duplicate track %s in path", h.MediaFileID)
		}
		seen[h.MediaFileID] = true
	}
}

type fakeRunner struct {
	mu    sync.Mutex
	calls [][]string
	fn    func(ctx context.Context, cmd string, args []string, stdin []byte) ([]byte, []byte, error)
}

func (f *fakeRunner) Run(ctx context.Context, cmd string, args []string, stdin []byte) ([]byte, []byte, error) {
	f.mu.Lock()
	call := append([]string{cmd}, args...)
	f.calls = append(f.calls, call)
	fn := f.fn
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, cmd, args, stdin)
	}
	return nil, nil, nil
}

func openTestStore(t *testing.T) *db.Store {
	t.Helper()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	dbh, err := dbsqlite.Open(filepath.Join(t.TempDir(), "sonic_mgr.db"))
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = dbh.Close() })
	if err := dbsqlite.Apply(dbh, log); err != nil {
		t.Fatalf("migrate sqlite: %v", err)
	}
	store, err := db.NewStore(dbh)
	if err != nil {
		t.Fatalf("new store: %v", err)
	}
	return store
}

func seedTestTracks(t *testing.T, ctx context.Context, store *db.Store) {
	t.Helper()
	libID, err := store.Scanner.UpsertLibrary(ctx, "TestLib", "/music")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Users.CreateUser(ctx, &db.UserModel{ID: "u1", UserName: "u1", Password: "pw"}); err != nil {
		t.Fatal(err)
	}
	if err := store.Users.GrantLibraryAccess(ctx, "u1", libID); err != nil {
		t.Fatal(err)
	}
	if err := store.Scanner.UpsertFolder(ctx, "f1", libID, "", "music"); err != nil {
		t.Fatal(err)
	}
	if err := store.Scanner.CreateAlbum(ctx, "al1", libID, "Album One", "Album One"); err != nil {
		t.Fatal(err)
	}

	t1 := &db.TrackModel{
		ID: "t1", LibraryID: sql.NullInt64{Int64: int64(libID), Valid: true},
		FolderID: "f1", Path: "/music/t1.flac", Title: "Song One", Artist: "Artist A",
		AlbumID: sql.NullString{String: "al1", Valid: true}, Duration: 200, Suffix: "flac", Lyrics: []byte("[]"),
	}
	t2 := &db.TrackModel{
		ID: "t2", LibraryID: sql.NullInt64{Int64: int64(libID), Valid: true},
		FolderID: "f1", Path: "/music/t2.flac", Title: "Song Two", Artist: "Artist A",
		AlbumID: sql.NullString{String: "al1", Valid: true}, Duration: 180, Suffix: "flac", Lyrics: []byte("[]"),
		MoodsJSON: db.JSONSlice[string]{"existing-mood"},
	}
	if err := store.Scanner.UpsertTrack(ctx, t1); err != nil {
		t.Fatal(err)
	}
	if err := store.Scanner.UpsertTrack(ctx, t2); err != nil {
		t.Fatal(err)
	}
}

func fakeLookPath(available map[string]string) func(string) (string, error) {
	return func(name string) (string, error) {
		if p, ok := available[name]; ok {
			return p, nil
		}
		return "", errors.New("not found: " + name)
	}
}

func TestManagerConfigPersistence(t *testing.T) {
	dataDir := t.TempDir()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	m1 := NewManager(dataDir, nil, logger)
	if m1.Config().Enabled || m1.Config().AutoAnalyze {
		t.Fatalf("default config should be false/false, got %+v", m1.Config())
	}

	updated, err := m1.UpdateConfig(Config{Enabled: true, AutoAnalyze: true})
	if err != nil {
		t.Fatalf("UpdateConfig: %v", err)
	}
	if !updated.Enabled || !updated.AutoAnalyze {
		t.Fatalf("updated = %+v", updated)
	}

	// Reload from disk with a fresh Manager.
	m2 := NewManager(dataDir, nil, logger)
	if !m2.Config().Enabled || !m2.Config().AutoAnalyze {
		t.Fatalf("reloaded config = %+v, want true/true", m2.Config())
	}
}

func TestManagerInstallUninstallAndAnalysis(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	store := openTestStore(t)
	seedTestTracks(t, ctx, store)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	m := NewManager(dataDir, store, logger)
	m.SetThrottle(0)
	m.SetLookPath(fakeLookPath(map[string]string{
		"python3": "/usr/bin/python3",
		"ffmpeg":  "/usr/bin/ffmpeg",
	}))

	analyzedPaths := make(map[string]int)
	var mu sync.Mutex

	runner := &fakeRunner{
		fn: func(ctx context.Context, cmd string, args []string, stdin []byte) ([]byte, []byte, error) {
			switch {
			case cmd == "/usr/bin/python3" && len(args) >= 3 && args[0] == "-m" && args[1] == "venv":
				venvDir := args[2]
				binDir := filepath.Join(venvDir, "bin")
				if err := os.MkdirAll(binDir, 0o755); err != nil {
					return nil, nil, err
				}
				if err := os.WriteFile(filepath.Join(binDir, "python"), []byte("#!/bin/sh\n"), 0o755); err != nil {
					return nil, nil, err
				}
				if err := os.WriteFile(filepath.Join(binDir, "pip"), []byte("#!/bin/sh\n"), 0o755); err != nil {
					return nil, nil, err
				}
				return []byte("venv created\n"), nil, nil

			case strings.HasSuffix(cmd, "/bin/pip"):
				return []byte("Successfully installed numpy scipy\n"), nil, nil

			case strings.HasSuffix(cmd, "/bin/python") && len(args) >= 2 && args[0] == "-c":
				return []byte("ok\n"), nil, nil

			case strings.HasSuffix(cmd, "/bin/python") && len(args) >= 2 && strings.HasSuffix(args[0], analyzerFileName):
				trackPath := args[1]
				mu.Lock()
				analyzedPaths[trackPath]++
				mu.Unlock()

				res := AnalysisResult{
					Embedding:  []float32{0.6, 0.8, 0.0, 0.0},
					Mood:       "energetic",
					Energy:     0.82,
					Brightness: 0.65,
					BPM:        126.0,
				}
				if strings.Contains(trackPath, "t2") {
					res.Embedding = []float32{0.0, 0.0, 0.6, 0.8}
					res.Mood = "ambient"
					res.Energy = 0.18
					res.Brightness = 0.25
					res.BPM = 74.0
				}
				b, _ := json.Marshal(res)
				return b, nil, nil
			}
			return nil, []byte("unexpected command"), errors.New("unexpected command")
		},
	}
	m.SetRunner(runner)

	// Status before install.
	st := m.Status(ctx)
	if st.Installed || st.Installing || !st.PythonAvailable || !st.FFmpegAvailable || st.Analyzed != 0 || st.Total != 2 {
		t.Fatalf("pre-install status = %+v", st)
	}

	// Install.
	if err := m.Install(ctx); err != nil {
		t.Fatalf("Install: %v", err)
	}
	m.Wait()

	st = m.Status(ctx)
	if !st.Installed || st.Installing || st.LastError != "" {
		t.Fatalf("post-install status = %+v", st)
	}
	if !strings.Contains(st.InstallLog, "installed successfully") {
		t.Fatalf("unexpected install log: %q", st.InstallLog)
	}

	// Run analysis (force=false).
	if err := m.StartAnalysis(ctx, false); err != nil {
		t.Fatalf("StartAnalysis: %v", err)
	}
	m.Wait()

	st = m.Status(ctx)
	if st.Running || st.Analyzed != 2 || st.Total != 2 || st.LastError != "" {
		t.Fatalf("post-analysis status = %+v", st)
	}

	// Verify embeddings in DB.
	emb1, err := store.Sonic.Get(ctx, "t1")
	if err != nil || emb1 == nil || emb1.Mood != "energetic" || len(emb1.Embedding) != 4 {
		t.Fatalf("emb1 = (%+v, %v)", emb1, err)
	}
	emb2, err := store.Sonic.Get(ctx, "t2")
	if err != nil || emb2 == nil || emb2.Mood != "ambient" {
		t.Fatalf("emb2 = (%+v, %v)", emb2, err)
	}

	// Verify track moods: t1 had no mood so it gets "energetic"; t2 already had "existing-mood" so it is preserved.
	tr1, err := store.Tracks.GetTrack(ctx, "u1", "t1")
	if err != nil || len(tr1.MoodsJSON) != 1 || tr1.MoodsJSON[0] != "energetic" {
		t.Fatalf("tr1 moods = %+v, err=%v", tr1.MoodsJSON, err)
	}
	tr2, err := store.Tracks.GetTrack(ctx, "u1", "t2")
	if err != nil || len(tr2.MoodsJSON) != 1 || tr2.MoodsJSON[0] != "existing-mood" {
		t.Fatalf("tr2 moods = %+v, err=%v", tr2.MoodsJSON, err)
	}

	// Verify album moods synced to include both tracks' moods.
	alb, err := store.Albums.GetAlbum(ctx, "u1", "al1")
	if err != nil {
		t.Fatalf("GetAlbum: %v", err)
	}
	if len(alb.MoodsJSON) != 2 {
		t.Fatalf("album moods = %+v, want 2 moods", alb.MoodsJSON)
	}

	// Running StartAnalysis(ctx, false) again should analyze 0 tracks.
	if err := m.StartAnalysis(ctx, false); err != nil {
		t.Fatalf("StartAnalysis(false) second time: %v", err)
	}
	m.Wait()
	mu.Lock()
	if analyzedPaths["/music/t1.flac"] != 1 || analyzedPaths["/music/t2.flac"] != 1 {
		t.Fatalf("expected 1 run each, got %+v", analyzedPaths)
	}
	mu.Unlock()

	// Running StartAnalysis(ctx, true) re-analyzes both tracks.
	if err := m.StartAnalysis(ctx, true); err != nil {
		t.Fatalf("StartAnalysis(true): %v", err)
	}
	m.Wait()
	mu.Lock()
	if analyzedPaths["/music/t1.flac"] != 2 || analyzedPaths["/music/t2.flac"] != 2 {
		t.Fatalf("expected 2 runs each after force, got %+v", analyzedPaths)
	}
	mu.Unlock()

	// Uninstall removes venv and resets installed status.
	if err := m.Uninstall(); err != nil {
		t.Fatalf("Uninstall: %v", err)
	}
	st = m.Status(ctx)
	if st.Installed {
		t.Fatalf("expected Installed=false after Uninstall, got %+v", st)
	}
	if _, err := os.Stat(m.VenvPath()); !os.IsNotExist(err) {
		t.Fatalf("expected venv dir removed, stat err = %v", err)
	}
}

func TestManagerStopAnalysis(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	store := openTestStore(t)
	seedTestTracks(t, ctx, store)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	m := NewManager(dataDir, store, logger)
	m.SetLookPath(fakeLookPath(map[string]string{
		"python3": "/usr/bin/python3",
		"ffmpeg":  "/usr/bin/ffmpeg",
	}))

	// Pre-create fake venv python.
	binDir := filepath.Join(m.VenvPath(), "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(binDir, "python"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	started := make(chan struct{})
	var closeOnce sync.Once
	m.SetRunner(&fakeRunner{
		fn: func(ctx context.Context, cmd string, args []string, stdin []byte) ([]byte, []byte, error) {
			if len(args) >= 1 && args[0] == "-c" {
				return []byte("ok\n"), nil, nil
			}
			closeOnce.Do(func() { close(started) })
			<-ctx.Done()
			return nil, nil, ctx.Err()
		},
	})

	if err := m.StartAnalysis(ctx, false); err != nil {
		t.Fatalf("StartAnalysis: %v", err)
	}
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for analysis to start")
	}

	m.StopAnalysis()
	m.Wait()

	if st := m.Status(ctx); st.Running {
		t.Fatalf("expected Running=false after StopAnalysis, got %+v", st)
	}
}

func TestManagerInstallFailure(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	m := NewManager(dataDir, nil, logger)
	m.SetLookPath(fakeLookPath(map[string]string{}))
	if err := m.Install(ctx); err == nil {
		t.Fatal("expected error when python3 is missing")
	}

	m.SetLookPath(fakeLookPath(map[string]string{"python3": "/usr/bin/python3"}))
	m.SetRunner(&fakeRunner{
		fn: func(ctx context.Context, cmd string, args []string, stdin []byte) ([]byte, []byte, error) {
			return nil, []byte("pip failed"), errors.New("exit status 1")
		},
	})
	if err := m.Install(ctx); err != nil {
		t.Fatalf("Install start: %v", err)
	}
	m.Wait()

	st := m.Status(ctx)
	if st.Installed || st.Installing || st.LastError == "" {
		t.Fatalf("expected failed install state, got %+v", st)
	}
}

func seedManyTestTracks(t *testing.T, ctx context.Context, store *db.Store, count int) {
	t.Helper()
	libID, err := store.Scanner.UpsertLibrary(ctx, "PoolLib", "/music")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Users.CreateUser(ctx, &db.UserModel{ID: "u1", UserName: "u1", Password: "pw"}); err != nil {
		t.Fatal(err)
	}
	if err := store.Users.GrantLibraryAccess(ctx, "u1", libID); err != nil {
		t.Fatal(err)
	}
	if err := store.Scanner.UpsertFolder(ctx, "f1", libID, "", "music"); err != nil {
		t.Fatal(err)
	}
	if err := store.Scanner.CreateAlbum(ctx, "al1", libID, "Pool Album", "Pool Album"); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < count; i++ {
		id := fmt.Sprintf("t%d", i)
		tr := &db.TrackModel{
			ID:        id,
			LibraryID: sql.NullInt64{Int64: int64(libID), Valid: true},
			FolderID:  "f1",
			Path:      fmt.Sprintf("/music/%s.flac", id),
			Title:     fmt.Sprintf("Track %d", i),
			Artist:    "Pool Artist",
			AlbumID:   sql.NullString{String: "al1", Valid: true},
			Duration:  float64(180 + i),
			Suffix:    "flac",
			Lyrics:    []byte("[]"),
		}
		if err := store.Scanner.UpsertTrack(ctx, tr); err != nil {
			t.Fatal(err)
		}
	}
}

func createFakeVenv(t *testing.T, m *Manager) {
	t.Helper()
	binDir := filepath.Join(m.VenvPath(), "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(binDir, "python"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
}

type fakeWorkerStarter struct {
	startFn func(ctx context.Context, pythonPath, analyzerPath string, env []string) (WorkerProcess, error)
}

func (f *fakeWorkerStarter) StartWorker(ctx context.Context, pythonPath, analyzerPath string, env []string) (WorkerProcess, error) {
	return f.startFn(ctx, pythonPath, analyzerPath, env)
}

type fakeWorkerProc struct {
	analyzeFn func(ctx context.Context, trackPath string, duration float64) (*AnalysisResult, error)
	closeFn   func() error
}

func (p *fakeWorkerProc) Analyze(ctx context.Context, trackPath string, duration float64) (*AnalysisResult, error) {
	return p.analyzeFn(ctx, trackPath, duration)
}

func (p *fakeWorkerProc) Close() error {
	if p.closeFn != nil {
		return p.closeFn()
	}
	return nil
}

func TestWorkersConfigValidationAndPersistence(t *testing.T) {
	dataDir := t.TempDir()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	defW := DefaultWorkers()
	maxW := MaxWorkers()
	if maxW != runtime.NumCPU() && runtime.NumCPU() >= 1 {
		t.Fatalf("MaxWorkers() = %d, want %d", maxW, runtime.NumCPU())
	}
	if defW < 1 || defW > 8 || defW > maxW {
		t.Fatalf("DefaultWorkers() = %d out of range [1, min(8, %d)]", defW, maxW)
	}
	if got := ClampWorkers(0); got != defW {
		t.Fatalf("ClampWorkers(0) = %d, want %d", got, defW)
	}
	if got := ClampWorkers(-3); got != defW {
		t.Fatalf("ClampWorkers(-3) = %d, want %d", got, defW)
	}
	if got := ClampWorkers(maxW + 50); got != maxW {
		t.Fatalf("ClampWorkers(%d) = %d, want %d", maxW+50, got, maxW)
	}
	if got := ClampWorkers(1); got != 1 {
		t.Fatalf("ClampWorkers(1) = %d, want 1", got)
	}

	// Legacy config file without "workers" field should fall back to DefaultWorkers().
	legacyJSON := []byte(`{"enabled": true, "autoAnalyze": true}`)
	if err := os.WriteFile(filepath.Join(dataDir, configFileName), legacyJSON, 0o600); err != nil {
		t.Fatal(err)
	}
	m1 := NewManager(dataDir, nil, logger)
	if m1.Config().Workers != defW {
		t.Fatalf("legacy config workers = %d, want %d", m1.Config().Workers, defW)
	}

	// UpdateConfig clamps > MaxWorkers() and persists.
	updated, err := m1.UpdateConfig(Config{Enabled: true, AutoAnalyze: false, Workers: maxW + 10})
	if err != nil {
		t.Fatalf("UpdateConfig: %v", err)
	}
	if updated.Workers != maxW {
		t.Fatalf("clamped workers = %d, want %d", updated.Workers, maxW)
	}

	// Reload from disk.
	m2 := NewManager(dataDir, nil, logger)
	if m2.Config().Workers != maxW {
		t.Fatalf("reloaded workers = %d, want %d", m2.Config().Workers, maxW)
	}

	// Status reports both workers and maxWorkers.
	st := m2.Status(context.Background())
	if st.Workers != maxW || st.MaxWorkers != maxW {
		t.Fatalf("status workers/maxWorkers = %d/%d, want %d/%d", st.Workers, st.MaxWorkers, maxW, maxW)
	}
}

func TestWorkerPoolParallelAndReuse(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	store := openTestStore(t)
	const numTracks = 12
	seedManyTestTracks(t, ctx, store, numTracks)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	m := NewManager(dataDir, store, logger)
	createFakeVenv(t, m)
	m.SetLookPath(fakeLookPath(map[string]string{
		"python3": "/usr/bin/python3",
		"ffmpeg":  "/usr/bin/ffmpeg",
	}))

	wantWorkers := 3
	if MaxWorkers() < wantWorkers {
		wantWorkers = MaxWorkers()
	}
	if _, err := m.UpdateConfig(Config{Enabled: true, Workers: wantWorkers}); err != nil {
		t.Fatalf("UpdateConfig: %v", err)
	}

	var (
		mu              sync.Mutex
		spawned         int
		closed          int
		inFlight        int
		peakInFlight    int
		perWorkerCounts []int
		seenEnv         []string
	)

	m.SetWorkerStarter(&fakeWorkerStarter{
		startFn: func(ctx context.Context, pythonPath, analyzerPath string, env []string) (WorkerProcess, error) {
			mu.Lock()
			idx := spawned
			spawned++
			perWorkerCounts = append(perWorkerCounts, 0)
			if len(seenEnv) == 0 {
				seenEnv = append([]string(nil), env...)
			}
			mu.Unlock()

			return &fakeWorkerProc{
				analyzeFn: func(ctx context.Context, trackPath string, duration float64) (*AnalysisResult, error) {
					mu.Lock()
					inFlight++
					if inFlight > peakInFlight {
						peakInFlight = inFlight
					}
					perWorkerCounts[idx]++
					mu.Unlock()

					time.Sleep(15 * time.Millisecond)

					mu.Lock()
					inFlight--
					mu.Unlock()

					return &AnalysisResult{
						Embedding:  []float32{0.5, 0.5, 0.5, 0.5},
						Mood:       "chill",
						Energy:     0.4,
						Brightness: 0.5,
						BPM:        110,
					}, nil
				},
				closeFn: func() error {
					mu.Lock()
					closed++
					mu.Unlock()
					return nil
				},
			}, nil
		},
	})

	if err := m.StartAnalysis(ctx, false); err != nil {
		t.Fatalf("StartAnalysis: %v", err)
	}
	m.Wait()

	st := m.Status(ctx)
	if st.Running || st.Analyzed != numTracks || st.Total != numTracks || st.LastError != "" {
		t.Fatalf("post-analysis status = %+v, want analyzed=%d lastError=''", st, numTracks)
	}

	mu.Lock()
	defer mu.Unlock()
	if spawned != wantWorkers {
		t.Fatalf("spawned workers = %d, want %d (persistent worker reuse)", spawned, wantWorkers)
	}
	if closed != spawned {
		t.Fatalf("closed workers = %d, want %d", closed, spawned)
	}
	if wantWorkers >= 2 && peakInFlight < 2 {
		t.Fatalf("peakInFlight = %d, want >= 2 for parallel execution", peakInFlight)
	}
	for i, c := range perWorkerCounts {
		if c < 2 {
			t.Errorf("worker %d only processed %d tracks, expected persistent reuse across multiple tracks", i, c)
		}
	}
	for _, wantVar := range []string{"OMP_NUM_THREADS=1", "OPENBLAS_NUM_THREADS=1", "MKL_NUM_THREADS=1"} {
		if !slices.Contains(seenEnv, wantVar) {
			t.Errorf("worker env %v missing %s", seenEnv, wantVar)
		}
	}
}

func TestWorkerPoolCrashRecovery(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	store := openTestStore(t)
	seedManyTestTracks(t, ctx, store, 6)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	m := NewManager(dataDir, store, logger)
	createFakeVenv(t, m)
	m.SetLookPath(fakeLookPath(map[string]string{
		"python3": "/usr/bin/python3",
		"ffmpeg":  "/usr/bin/ffmpeg",
	}))
	workers := 2
	if MaxWorkers() < workers {
		workers = MaxWorkers()
	}
	if _, err := m.UpdateConfig(Config{Enabled: true, Workers: workers}); err != nil {
		t.Fatal(err)
	}

	var (
		mu         sync.Mutex
		spawned    int
		closed     int
		t2Attempts int
		t4Attempts int
	)

	m.SetWorkerStarter(&fakeWorkerStarter{
		startFn: func(ctx context.Context, pythonPath, analyzerPath string, env []string) (WorkerProcess, error) {
			mu.Lock()
			spawned++
			mu.Unlock()
			return &fakeWorkerProc{
				analyzeFn: func(ctx context.Context, trackPath string, duration float64) (*AnalysisResult, error) {
					if strings.HasSuffix(trackPath, "/t2.flac") {
						mu.Lock()
						t2Attempts++
						attempt := t2Attempts
						mu.Unlock()
						if attempt == 1 {
							return nil, fmt.Errorf("%w: unexpected EOF", ErrWorkerCrashed)
						}
					}
					if strings.HasSuffix(trackPath, "/t4.flac") {
						mu.Lock()
						t4Attempts++
						mu.Unlock()
						// Poison track: always crashes worker; should be retried once then skipped without killing batch.
						return nil, fmt.Errorf("%w: segfault", ErrWorkerCrashed)
					}
					return &AnalysisResult{
						Embedding:  []float32{1, 0, 0, 0},
						Mood:       "energetic",
						Energy:     0.8,
						Brightness: 0.7,
						BPM:        128,
					}, nil
				},
				closeFn: func() error {
					mu.Lock()
					closed++
					mu.Unlock()
					return nil
				},
			}, nil
		},
	})

	if err := m.StartAnalysis(ctx, false); err != nil {
		t.Fatalf("StartAnalysis: %v", err)
	}
	m.Wait()

	st := m.Status(ctx)
	if st.Analyzed != 5 || st.Total != 6 {
		t.Fatalf("status after crash recovery = %+v, want analyzed=5 total=6", st)
	}
	if st.LastError == "" {
		t.Fatalf("expected LastError to record poison track t4 failure")
	}

	// t2 should have succeeded after respawn + retry.
	emb2, err := store.Sonic.Get(ctx, "t2")
	if err != nil || emb2 == nil {
		t.Fatalf("expected t2 to succeed on retry, got (%+v, %v)", emb2, err)
	}
	// t4 should not be stored.
	emb4, err := store.Sonic.Get(ctx, "t4")
	if err != nil || emb4 != nil {
		t.Fatalf("expected t4 to fail and remain unstored, got (%+v, %v)", emb4, err)
	}

	mu.Lock()
	defer mu.Unlock()
	if t2Attempts != 2 {
		t.Fatalf("t2Attempts = %d, want 2 (initial crash + 1 retry)", t2Attempts)
	}
	if t4Attempts != 2 {
		t.Fatalf("t4Attempts = %d, want 2 (initial crash + 1 retry, no infinite loop)", t4Attempts)
	}
	if closed != spawned {
		t.Fatalf("closed workers = %d, spawned = %d (leaked worker!)", closed, spawned)
	}
}

func TestWorkerPoolStopAnalysisCancellation(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	store := openTestStore(t)
	seedManyTestTracks(t, ctx, store, 8)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	m := NewManager(dataDir, store, logger)
	createFakeVenv(t, m)
	m.SetLookPath(fakeLookPath(map[string]string{
		"python3": "/usr/bin/python3",
		"ffmpeg":  "/usr/bin/ffmpeg",
	}))
	workers := 3
	if MaxWorkers() < workers {
		workers = MaxWorkers()
	}
	if _, err := m.UpdateConfig(Config{Enabled: true, Workers: workers}); err != nil {
		t.Fatal(err)
	}

	var spawned, closed, active atomic.Int32
	allStarted := make(chan struct{})
	var startedOnce sync.Once

	m.SetWorkerStarter(&fakeWorkerStarter{
		startFn: func(ctx context.Context, pythonPath, analyzerPath string, env []string) (WorkerProcess, error) {
			spawned.Add(1)
			return &fakeWorkerProc{
				analyzeFn: func(ctx context.Context, trackPath string, duration float64) (*AnalysisResult, error) {
					if int(active.Add(1)) >= workers {
						startedOnce.Do(func() { close(allStarted) })
					}
					<-ctx.Done()
					return nil, ctx.Err()
				},
				closeFn: func() error {
					closed.Add(1)
					return nil
				},
			}, nil
		},
	})

	if err := m.StartAnalysis(ctx, false); err != nil {
		t.Fatalf("StartAnalysis: %v", err)
	}

	select {
	case <-allStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for all workers to start")
	}

	m.StopAnalysis()
	m.Wait()

	if st := m.Status(ctx); st.Running {
		t.Fatalf("expected Running=false after StopAnalysis, got %+v", st)
	}
	if spawned.Load() != int32(workers) {
		t.Fatalf("spawned = %d, want %d", spawned.Load(), workers)
	}
	if closed.Load() != spawned.Load() {
		t.Fatalf("closed = %d, spawned = %d (leaked worker on cancel)", closed.Load(), spawned.Load())
	}
}

func TestExecWorkerProcessSubprocess(t *testing.T) {
	pyPath, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not available in PATH")
	}

	// Write a tiny mock Python --worker script that implements the exact JSON-lines protocol
	// without requiring numpy/scipy/ffmpeg, and checks env + PID persistence + crash handling.
	scriptPath := filepath.Join(t.TempDir(), "mock_worker.py")
	script := `import json, os, sys
assert "--worker" in sys.argv, f"missing --worker: {sys.argv}"
assert os.environ.get("OMP_NUM_THREADS") == "1"
assert os.environ.get("OPENBLAS_NUM_THREADS") == "1"
assert os.environ.get("MKL_NUM_THREADS") == "1"
pid = os.getpid()
while True:
    line = sys.stdin.readline()
    if not line:
        break
    line = line.strip()
    if not line:
        continue
    req = json.loads(line)
    p = req["path"]
    if p == "CRASH":
        sys.exit(1)
    if p == "BAD_TRACK":
        resp = {"ok": False, "error": "corrupt audio"}
    else:
        resp = {
            "ok": True,
            "result": {
                "embedding": [1.0, 0.0, 0.0, 0.0],
                "mood": f"pid-{pid}",
                "energy": 0.5,
                "brightness": 0.5,
                "bpm": float(req.get("duration", 120)),
            },
        }
    sys.stdout.write(json.dumps(resp) + "\n")
    sys.stdout.flush()
`
	if err := os.WriteFile(scriptPath, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	starter := execWorkerStarter{}
	proc, err := starter.StartWorker(ctx, pyPath, scriptPath, workerThreadEnv)
	if err != nil {
		t.Fatalf("StartWorker: %v", err)
	}

	// 1. Two consecutive requests reuse the exact same persistent OS process (same PID in mood).
	r1, err := proc.Analyze(ctx, "/music/a.flac", 120)
	if err != nil {
		t.Fatalf("Analyze 1: %v", err)
	}
	r2, err := proc.Analyze(ctx, "/music/b.flac", 140)
	if err != nil {
		t.Fatalf("Analyze 2: %v", err)
	}
	if r1.Mood != r2.Mood || !strings.HasPrefix(r1.Mood, "pid-") {
		t.Fatalf("expected persistent worker PID reuse, got mood1=%q mood2=%q", r1.Mood, r2.Mood)
	}
	if r2.BPM != 140 {
		t.Fatalf("r2.BPM = %v, want 140", r2.BPM)
	}

	// 2. Track-level error returns normal error (NOT ErrWorkerCrashed) and keeps worker alive.
	_, err = proc.Analyze(ctx, "BAD_TRACK", 100)
	if err == nil || errors.Is(err, ErrWorkerCrashed) || !strings.Contains(err.Error(), "corrupt audio") {
		t.Fatalf("BAD_TRACK err = %v, want non-crash 'corrupt audio'", err)
	}
	r3, err := proc.Analyze(ctx, "/music/c.flac", 150)
	if err != nil || r3.Mood != r1.Mood {
		t.Fatalf("expected worker still alive after track error, got (%+v, %v)", r3, err)
	}

	// 3. Sudden process exit returns ErrWorkerCrashed.
	_, err = proc.Analyze(ctx, "CRASH", 100)
	if !errors.Is(err, ErrWorkerCrashed) {
		t.Fatalf("CRASH err = %v, want ErrWorkerCrashed", err)
	}
	_ = proc.Close()
}

func TestManagerInstallCancelledOnClose(t *testing.T) {
	dataDir := t.TempDir()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	m := NewManager(dataDir, nil, logger)
	m.SetLookPath(fakeLookPath(map[string]string{
		"python3": "/usr/bin/python3",
		"ffmpeg":  "/usr/bin/ffmpeg",
	}))

	started := make(chan struct{})
	m.SetRunner(&fakeRunner{
		fn: func(ctx context.Context, cmd string, args []string, stdin []byte) ([]byte, []byte, error) {
			select {
			case <-started:
			default:
				close(started)
			}
			<-ctx.Done()
			return nil, nil, ctx.Err()
		},
	})

	if err := m.Install(context.Background()); err != nil {
		t.Fatalf("Install: %v", err)
	}

	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for install runner to start")
	}

	closed := make(chan struct{})
	go func() {
		m.Close()
		close(closed)
	}()

	select {
	case <-closed:
	case <-time.After(2 * time.Second):
		t.Fatal("Close() hung waiting for in-flight Install")
	}

	if st := m.Status(context.Background()); st.Installing {
		t.Fatalf("expected Installing=false after Close, got %+v", st)
	}
	if err := m.Install(context.Background()); err == nil {
		t.Fatal("expected Install after Close to return error")
	}
}

func TestManagerInstallAndStartAnalysisMutuallyExclusive(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	store := openTestStore(t)
	seedTestTracks(t, ctx, store)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	m := NewManager(dataDir, store, logger)
	createFakeVenv(t, m)
	m.SetLookPath(fakeLookPath(map[string]string{
		"python3": "/usr/bin/python3",
		"ffmpeg":  "/usr/bin/ffmpeg",
	}))

	// Case 1: Analysis running -> Install must be rejected.
	analyzeStarted := make(chan struct{})
	releaseAnalyze := make(chan struct{})
	var startOnce sync.Once
	m.SetWorkerStarter(&fakeWorkerStarter{
		startFn: func(ctx context.Context, pythonPath, analyzerPath string, env []string) (WorkerProcess, error) {
			return &fakeWorkerProc{
				analyzeFn: func(ctx context.Context, trackPath string, duration float64) (*AnalysisResult, error) {
					startOnce.Do(func() { close(analyzeStarted) })
					select {
					case <-releaseAnalyze:
					case <-ctx.Done():
						return nil, ctx.Err()
					}
					return &AnalysisResult{
						Embedding: []float32{1, 0, 0, 0},
						Mood:      "chill",
					}, nil
				},
			}, nil
		},
	})

	if err := m.StartAnalysis(ctx, false); err != nil {
		t.Fatalf("StartAnalysis: %v", err)
	}
	select {
	case <-analyzeStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for analysis worker to start")
	}

	if err := m.Install(ctx); err == nil || !strings.Contains(err.Error(), "analysis is running") {
		t.Fatalf("Install while analyzing err = %v, want 'analysis is running'", err)
	}
	close(releaseAnalyze)
	m.Wait()

	// Case 2: Install running -> StartAnalysis must be rejected.
	installStarted := make(chan struct{})
	releaseInstall := make(chan struct{})
	var installOnce sync.Once
	m.SetRunner(&fakeRunner{
		fn: func(ctx context.Context, cmd string, args []string, stdin []byte) ([]byte, []byte, error) {
			installOnce.Do(func() { close(installStarted) })
			select {
			case <-releaseInstall:
			case <-ctx.Done():
				return nil, nil, ctx.Err()
			}
			return nil, nil, errors.New("aborted for test")
		},
	})

	if err := m.Install(ctx); err != nil {
		t.Fatalf("Install: %v", err)
	}
	select {
	case <-installStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for install to start")
	}

	if err := m.StartAnalysis(ctx, true); err == nil || !strings.Contains(err.Error(), "installation is in progress") {
		t.Fatalf("StartAnalysis while installing err = %v, want 'installation is in progress'", err)
	}
	close(releaseInstall)
	m.Wait()
}

func TestStatusCanceledProbeDoesNotPoisonInstallChecked(t *testing.T) {
	dataDir := t.TempDir()
	m := NewManager(dataDir, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	m.SetLookPath(func(string) (string, error) { return "/usr/bin/fake", nil })

	// Create a fake venv python so venvExists is true.
	venvPy := m.VenvPython()
	if err := os.MkdirAll(filepath.Dir(venvPy), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(venvPy, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	var calls atomic.Int32
	m.SetRunner(&fakeRunner{
		fn: func(ctx context.Context, cmd string, args []string, stdin []byte) ([]byte, []byte, error) {
			calls.Add(1)
			if err := ctx.Err(); err != nil {
				return nil, nil, err
			}
			return []byte("ok\n"), nil, nil
		},
	})

	// First Status call with a canceled context must not poison installChecked.
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	st1 := m.Status(canceledCtx)
	if st1.Installed {
		t.Fatalf("expected Installed=false on canceled probe, got true")
	}

	// Subsequent Status call with healthy context must re-probe and report Installed=true.
	st2 := m.Status(context.Background())
	if !st2.Installed {
		t.Fatalf("expected Installed=true after healthy probe, got false (calls=%d)", calls.Load())
	}
	if calls.Load() < 2 {
		t.Fatalf("expected re-probe after canceled ctx, got calls=%d", calls.Load())
	}
}
