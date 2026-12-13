package sonic

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rapidfuge/onzoku/internal/db"
	dbsqlite "github.com/rapidfuge/onzoku/internal/db/sqlite"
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
