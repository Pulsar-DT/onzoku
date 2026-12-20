package server

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pulsar-dt/onzoku/internal/db"
	"github.com/pulsar-dt/onzoku/internal/subsonic"
)

type fakeSonicServerRunner struct {
	mu           sync.Mutex
	blockAnalyze chan struct{}
	analyzeStart chan struct{}
	startOnce    sync.Once
}

func (f *fakeSonicServerRunner) Run(ctx context.Context, cmd string, args []string, _ []byte) ([]byte, []byte, error) {
	// python3 -m venv <venvPath>
	if len(args) >= 3 && args[0] == "-m" && args[1] == "venv" {
		binDir := filepath.Join(args[2], "bin")
		if err := os.MkdirAll(binDir, 0o755); err != nil {
			return nil, nil, err
		}
		for _, name := range []string{"python", "pip"} {
			if err := os.WriteFile(filepath.Join(binDir, name), []byte("#!/bin/sh\n"), 0o755); err != nil {
				return nil, nil, err
			}
		}
		return []byte("venv created\n"), nil, nil
	}
	// pip install --no-cache-dir numpy scipy
	if strings.HasSuffix(cmd, "pip") {
		return []byte("Successfully installed numpy scipy\n"), nil, nil
	}
	// probeSonicDeps: python -c "import numpy, scipy; print('ok')"
	if len(args) >= 2 && args[0] == "-c" {
		return []byte("ok\n"), nil, nil
	}
	// analyzer.py invocation
	f.mu.Lock()
	blockCh := f.blockAnalyze
	startCh := f.analyzeStart
	f.mu.Unlock()
	if startCh != nil {
		f.startOnce.Do(func() { close(startCh) })
	}
	if blockCh != nil {
		select {
		case <-blockCh:
		case <-ctx.Done():
			return nil, nil, ctx.Err()
		}
	}
	return []byte(`{"embedding":[1,0,0,0],"mood":"energetic","energy":0.8,"brightness":0.6,"bpm":120}`), nil, nil
}

func callSonicAdmin(t *testing.T, srv *Server, method, endpoint, apiKey string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var reader *bytes.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal body: %v", err)
		}
		reader = bytes.NewReader(raw)
	} else {
		reader = bytes.NewReader(nil)
	}
	sep := "?"
	if strings.Contains(endpoint, "?") {
		sep = "&"
	}
	url := "http://localhost/rest/onzoku/sonic/" + endpoint + sep + testQS + "&apiKey=" + apiKey
	req, err := http.NewRequest(method, url, reader)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	srv.Router().ServeHTTP(w, req)
	return w
}

func callRestEndpoint(t *testing.T, srv *Server, path, query, apiKey string) *httptest.ResponseRecorder {
	t.Helper()
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	url := "http://localhost" + path + sep + testQS + "&apiKey=" + apiKey
	if query != "" {
		url += "&" + query
	}
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	w := httptest.NewRecorder()
	srv.Router().ServeHTTP(w, req)
	return w
}

func TestSonicAdminPermissions(t *testing.T) {
	srv := newTestServer(t)
	_, _, adminLibID := seedLibraryUser(t, srv, "sonicadminperm", true)
	_, regularKey, _ := seedLibraryUser(t, srv, "sonicreg", false)

	cases := []struct {
		method   string
		endpoint string
		body     any
	}{
		{http.MethodPost, "install", nil},
		{http.MethodPost, "uninstall", nil},
		{http.MethodPost, "config", map[string]bool{"enabled": true, "autoAnalyze": true}},
		{http.MethodPost, "stop", nil},
		{http.MethodGet, "status?libraryId=" + strconv.Itoa(adminLibID), nil},
		{http.MethodPost, "analyze?libraryId=" + strconv.Itoa(adminLibID), map[string]bool{"force": false}},
	}

	for _, tc := range cases {
		w := callSonicAdmin(t, srv, tc.method, tc.endpoint, regularKey, tc.body)
		env := decodeSubsonic(t, w.Body.Bytes())
		if env.Status != "failed" || env.Error == nil || env.Error.Code != subsonic.ErrForbidden {
			t.Fatalf("non-admin %s /sonic/%s = %+v, want ErrForbidden (%d)", tc.method, tc.endpoint, env, subsonic.ErrForbidden)
		}
	}
}

func TestSonicAdminEndpoints(t *testing.T) {
	srv := newTestServer(t)
	_, adminKey, libID := seedLibraryUser(t, srv, "sonicadmin", true)

	runner := &fakeSonicServerRunner{}
	srv.sonic.SetRunner(runner)
	srv.sonic.SetLookPath(func(name string) (string, error) {
		return "/usr/bin/" + name, nil
	})
	srv.sonic.SetThrottle(0)

	// Seed a track so analysis has something to process.
	ctx := context.Background()
	if err := srv.store.Scanner.UpsertArtist(ctx, "sa-ar-1", "Sonic Artist", "Sonic Artist"); err != nil {
		t.Fatal(err)
	}
	if err := srv.store.Scanner.CreateAlbum(ctx, "sa-al-1", libID, "Sonic Album", "Sonic Album"); err != nil {
		t.Fatal(err)
	}
	if err := srv.store.Tracks.CreateTrack(ctx, &db.TrackModel{
		ID:                 "sa-tr-1",
		LibraryID:          sql.NullInt64{Int64: int64(libID), Valid: true},
		FolderID:           "/sonic",
		Path:               "/sonic/track1.flac",
		Title:              "Track One",
		Artist:             "Sonic Artist",
		ArtistID:           sql.NullString{String: "sa-ar-1", Valid: true},
		Album:              "Sonic Album",
		AlbumID:            sql.NullString{String: "sa-al-1", Valid: true},
		AlbumArtist:        "Sonic Artist",
		SortTitle:          "Track One",
		SortName:           "Track One",
		DisplayArtist:      "Sonic Artist",
		DisplayAlbumArtist: "Sonic Artist",
		Suffix:             "flac",
		Duration:           180,
		Lyrics:             []byte("[]"),
	}); err != nil {
		t.Fatal(err)
	}

	// 1. GET /rest/onzoku/sonic/status + verify exact JSON keys.
	w := callSonicAdmin(t, srv, http.MethodGet, "status", adminKey, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("GET status code = %d, body = %s", w.Code, w.Body.String())
	}
	var rawEnv struct {
		SubsonicResponse struct {
			Status      string         `json:"status"`
			SonicStatus map[string]any `json:"sonicStatus"`
		} `json:"subsonic-response"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &rawEnv); err != nil {
		t.Fatalf("decode raw status: %v", err)
	}
	if rawEnv.SubsonicResponse.Status != "ok" || rawEnv.SubsonicResponse.SonicStatus == nil {
		t.Fatalf("unexpected status response: %s", w.Body.String())
	}
	for _, key := range []string{"installed", "installing", "pythonAvailable", "ffmpegAvailable", "enabled", "autoAnalyze", "workers", "maxWorkers", "running", "analyzed", "total"} {
		if _, ok := rawEnv.SubsonicResponse.SonicStatus[key]; !ok {
			t.Errorf("missing expected JSON key %q in sonicStatus: %v", key, rawEnv.SubsonicResponse.SonicStatus)
		}
	}

	// 2. POST /rest/onzoku/sonic/config
	w = callSonicAdmin(t, srv, http.MethodPost, "config", adminKey, map[string]any{
		"enabled":     true,
		"autoAnalyze": true,
		"workers":     2,
	})
	env := decodeSubsonic(t, w.Body.Bytes())
	if env.Status != "ok" || env.SonicStatus == nil {
		t.Fatalf("POST config failed: %+v", env)
	}
	if !env.SonicStatus.Enabled || !env.SonicStatus.AutoAnalyze {
		t.Fatalf("expected enabled=true autoAnalyze=true, got %+v", env.SonicStatus)
	}
	if env.SonicStatus.MaxWorkers < 1 {
		t.Fatalf("expected maxWorkers >= 1, got %+v", env.SonicStatus)
	}
	wantWorkers := 2
	if env.SonicStatus.MaxWorkers < wantWorkers {
		wantWorkers = env.SonicStatus.MaxWorkers
	}
	if env.SonicStatus.Workers != wantWorkers {
		t.Fatalf("expected workers=%d, got %+v", wantWorkers, env.SonicStatus)
	}
	if !srv.sonic.AutoAnalyzeEnabled() {
		t.Fatalf("expected srv.sonic.AutoAnalyzeEnabled() == true")
	}

	// Oversized workers value is clamped to maxWorkers.
	w = callSonicAdmin(t, srv, http.MethodPost, "config", adminKey, map[string]any{
		"workers": 9999,
	})
	env = decodeSubsonic(t, w.Body.Bytes())
	if env.Status != "ok" || env.SonicStatus == nil || env.SonicStatus.Workers != env.SonicStatus.MaxWorkers {
		t.Fatalf("expected workers clamped to maxWorkers, got %+v", env.SonicStatus)
	}

	// 3. POST /rest/onzoku/sonic/install
	w = callSonicAdmin(t, srv, http.MethodPost, "install", adminKey, nil)
	env = decodeSubsonic(t, w.Body.Bytes())
	if env.Status != "ok" || env.SonicStatus == nil {
		t.Fatalf("POST install failed: %+v", env)
	}
	srv.sonic.Wait()

	w = callSonicAdmin(t, srv, http.MethodGet, "status", adminKey, nil)
	env = decodeSubsonic(t, w.Body.Bytes())
	if env.Status != "ok" || env.SonicStatus == nil || !env.SonicStatus.Installed {
		t.Fatalf("expected installed=true after install, got %+v", env.SonicStatus)
	}

	// 4. POST /rest/onzoku/sonic/analyze (with JSON body force=true)
	w = callSonicAdmin(t, srv, http.MethodPost, "analyze", adminKey, map[string]bool{"force": true})
	env = decodeSubsonic(t, w.Body.Bytes())
	if env.Status != "ok" || env.SonicStatus == nil {
		t.Fatalf("POST analyze failed: %+v", env)
	}
	srv.sonic.Wait()

	w = callSonicAdmin(t, srv, http.MethodGet, "status", adminKey, nil)
	env = decodeSubsonic(t, w.Body.Bytes())
	if env.SonicStatus == nil || env.SonicStatus.Analyzed != 1 || env.SonicStatus.Total != 1 {
		t.Fatalf("expected analyzed=1 total=1 after analyze, got %+v", env.SonicStatus)
	}

	// 5. POST /rest/onzoku/sonic/analyze?force=true + POST /rest/onzoku/sonic/stop
	runner.mu.Lock()
	runner.blockAnalyze = make(chan struct{})
	runner.analyzeStart = make(chan struct{})
	runner.startOnce = sync.Once{}
	runner.mu.Unlock()

	w = callSonicAdmin(t, srv, http.MethodPost, "analyze?force=true", adminKey, nil)
	env = decodeSubsonic(t, w.Body.Bytes())
	if env.Status != "ok" || env.SonicStatus == nil {
		t.Fatalf("POST analyze?force=true failed: %+v", env)
	}

	select {
	case <-runner.analyzeStart:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for analysis to start")
	}

	w = callSonicAdmin(t, srv, http.MethodPost, "stop", adminKey, nil)
	env = decodeSubsonic(t, w.Body.Bytes())
	if env.Status != "ok" || env.SonicStatus == nil {
		t.Fatalf("POST stop failed: %+v", env)
	}
	srv.sonic.Wait()

	// 6. POST /rest/onzoku/sonic/uninstall
	w = callSonicAdmin(t, srv, http.MethodPost, "uninstall", adminKey, nil)
	env = decodeSubsonic(t, w.Body.Bytes())
	if env.Status != "ok" || env.SonicStatus == nil {
		t.Fatalf("POST uninstall failed: %+v", env)
	}
	if env.SonicStatus.Installed {
		t.Fatalf("expected installed=false after uninstall, got %+v", env.SonicStatus)
	}
}

func TestLocalSonicSimilarityPathAndQuickPicks(t *testing.T) {
	srv := newTestServer(t)
	userID, apiKey, libID := seedLibraryUser(t, srv, "sonicuser", false)
	ctx := context.Background()

	// Seed 5 tracks with distinct artists/genres for Sonic Analyzer tests.
	type seedSpec struct {
		id    string
		title string
		genre string
		vec   []float32
	}
	specs := []seedSpec{
		{id: "loc-t0", title: "Start Track", genre: "Ambient", vec: []float32{1.0, 0.0, 0.0, 0.0}},
		{id: "loc-t1", title: "Near Start", genre: "Rock", vec: []float32{0.95, 0.31225, 0.0, 0.0}},
		{id: "loc-t2", title: "Midpoint", genre: "Jazz", vec: []float32{0.70711, 0.70711, 0.0, 0.0}},
		{id: "loc-t3", title: "Near End", genre: "Classical", vec: []float32{0.31225, 0.95, 0.0, 0.0}},
		{id: "loc-t4", title: "End Track", genre: "Metal", vec: []float32{0.0, 1.0, 0.0, 0.0}},
	}

	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	for i, sp := range specs {
		arID := fmt.Sprintf("loc-ar-%d", i)
		alID := fmt.Sprintf("loc-al-%d", i)
		arName := fmt.Sprintf("Local Artist %d", i)
		alName := fmt.Sprintf("Local Album %d", i)
		if err := srv.store.Scanner.UpsertArtist(ctx, arID, arName, arName); err != nil {
			t.Fatal(err)
		}
		if err := srv.store.Scanner.CreateAlbum(ctx, alID, libID, alName, alName); err != nil {
			t.Fatal(err)
		}
		if err := srv.store.Tracks.CreateTrack(ctx, &db.TrackModel{
			ID:                 sp.id,
			LibraryID:          sql.NullInt64{Int64: int64(libID), Valid: true},
			FolderID:           "/local",
			Path:               fmt.Sprintf("/local/%s.flac", sp.id),
			Title:              sp.title,
			Artist:             arName,
			ArtistID:           sql.NullString{String: arID, Valid: true},
			Album:              alName,
			AlbumID:            sql.NullString{String: alID, Valid: true},
			AlbumArtist:        arName,
			Genre:              sp.genre,
			Year:               2020 + i,
			TrackNumber:        i + 1,
			DiscNumber:         1,
			SortTitle:          sp.title,
			SortName:           sp.title,
			DisplayArtist:      arName,
			DisplayAlbumArtist: arName,
			Suffix:             "flac",
			Size:               1024,
			Duration:           200,
			CreatedAt:          sql.NullTime{Time: now, Valid: true},
			BirthTime:          sql.NullTime{Time: now, Valid: true},
			Lyrics:             []byte("[]"),
		}); err != nil {
			t.Fatal(err)
		}
		if err := srv.store.Sonic.Upsert(ctx, &db.SonicEmbedding{
			MediaFileID: sp.id,
			Embedding:   sp.vec,
			Mood:        "chill",
			Energy:      0.5,
			Brightness:  0.5,
			BPM:         100,
			AnalyzedAt:  now,
		}); err != nil {
			t.Fatal(err)
		}
	}

	// Star loc-t0 so Quick Picks prefers it as a sonic anchor.
	if err := srv.store.Interactions.SetTrackStats(ctx, userID, "loc-t0", &db.TrackStatsModel{
		PlayCount: 10,
		PlayDate:  sql.NullTime{Time: now, Valid: true},
		Starred:   true,
		StarredAt: sql.NullTime{Time: now, Valid: true},
	}); err != nil {
		t.Fatal(err)
	}

	// 1. getSonicSimilarTracks (Sonic Analyzer)
	w := callRestEndpoint(t, srv, "/rest/getSonicSimilarTracks.view", "id=loc-t0&count=10", apiKey)
	if w.Code != http.StatusOK {
		t.Fatalf("getSonicSimilarTracks code = %d, body = %s", w.Code, w.Body.String())
	}
	env := decodeSubsonic(t, w.Body.Bytes())
	if env.Status != "ok" {
		t.Fatalf("getSonicSimilarTracks failed: %+v", env)
	}
	wantOrder := []string{"loc-t1", "loc-t2", "loc-t3", "loc-t4"}
	if len(env.SonicMatch) != len(wantOrder) {
		t.Fatalf("getSonicSimilarTracks len = %d, want %d: %+v", len(env.SonicMatch), len(wantOrder), env.SonicMatch)
	}
	for i, wantID := range wantOrder {
		if env.SonicMatch[i].Entry.ID != wantID {
			t.Fatalf("getSonicSimilarTracks[%d] = %s, want %s", i, env.SonicMatch[i].Entry.ID, wantID)
		}
		if i > 0 && env.SonicMatch[i].Similarity > env.SonicMatch[i-1].Similarity {
			t.Fatalf("similarities not descending at %d: %f > %f", i, env.SonicMatch[i].Similarity, env.SonicMatch[i-1].Similarity)
		}
	}

	// 2. findSonicPath (Sonic Analyzer)
	w = callRestEndpoint(t, srv, "/rest/findSonicPath.view", "startSongId=loc-t0&endSongId=loc-t4&count=5", apiKey)
	if w.Code != http.StatusOK {
		t.Fatalf("findSonicPath code = %d, body = %s", w.Code, w.Body.String())
	}
	env = decodeSubsonic(t, w.Body.Bytes())
	if env.Status != "ok" {
		t.Fatalf("findSonicPath failed: %+v", env)
	}
	wantPath := []string{"loc-t0", "loc-t1", "loc-t2", "loc-t3", "loc-t4"}
	if len(env.SonicMatch) != len(wantPath) {
		t.Fatalf("findSonicPath len = %d, want %d: %+v", len(env.SonicMatch), len(wantPath), env.SonicMatch)
	}
	for i, wantID := range wantPath {
		if env.SonicMatch[i].Entry.ID != wantID {
			t.Fatalf("findSonicPath[%d] = %s, want %s", i, env.SonicMatch[i].Entry.ID, wantID)
		}
	}

	// 3. getSimilarSongs2 prioritizes local sonic neighbors when embeddings exist,
	// while still falling back to same-genre tracks once positive sonic neighbors are exhausted.
	if err := srv.store.Scanner.UpsertArtist(ctx, "loc-ar-5", "Local Artist 5", "Local Artist 5"); err != nil {
		t.Fatal(err)
	}
	if err := srv.store.Scanner.CreateAlbum(ctx, "loc-al-5", libID, "Local Album 5", "Local Album 5"); err != nil {
		t.Fatal(err)
	}
	if err := srv.store.Tracks.CreateTrack(ctx, &db.TrackModel{
		ID:                 "loc-t5",
		LibraryID:          sql.NullInt64{Int64: int64(libID), Valid: true},
		FolderID:           "/local",
		Path:               "/local/loc-t5.flac",
		Title:              "Same Genre Orthogonal",
		Artist:             "Local Artist 5",
		ArtistID:           sql.NullString{String: "loc-ar-5", Valid: true},
		Album:              "Local Album 5",
		AlbumID:            sql.NullString{String: "loc-al-5", Valid: true},
		AlbumArtist:        "Local Artist 5",
		Genre:              "Ambient",
		Year:               2020,
		TrackNumber:        6,
		DiscNumber:         1,
		SortTitle:          "Same Genre Orthogonal",
		SortName:           "Same Genre Orthogonal",
		DisplayArtist:      "Local Artist 5",
		DisplayAlbumArtist: "Local Artist 5",
		Suffix:             "flac",
		Size:               1024,
		Duration:           200,
		CreatedAt:          sql.NullTime{Time: now, Valid: true},
		BirthTime:          sql.NullTime{Time: now, Valid: true},
		Lyrics:             []byte("[]"),
	}); err != nil {
		t.Fatal(err)
	}
	// Leave loc-t5 unanalyzed (no sonic embedding) so it exercises same-genre fallback
	// blending after positive sonic neighbors are exhausted.
	w = callRestEndpoint(t, srv, "/rest/getSimilarSongs2.view", "id=loc-t0&count=3", apiKey)
	if w.Code != http.StatusOK {
		t.Fatalf("getSimilarSongs2 code = %d, body = %s", w.Code, w.Body.String())
	}
	env = decodeSubsonic(t, w.Body.Bytes())
	if env.Status != "ok" || env.SimilarSongs2 == nil {
		t.Fatalf("getSimilarSongs2 failed: %+v", env)
	}
	if len(env.SimilarSongs2.Song) != 3 {
		t.Fatalf("getSimilarSongs2 len = %d, want 3", len(env.SimilarSongs2.Song))
	}
	if env.SimilarSongs2.Song[0].ID != "loc-t1" {
		t.Fatalf("getSimilarSongs2[0] = %s, want loc-t1 (strongest sonic neighbor)", env.SimilarSongs2.Song[0].ID)
	}
	// With count=5, same-genre fallback loc-t5 must be blended after the sonic neighbors.
	w = callRestEndpoint(t, srv, "/rest/getSimilarSongs2.view", "id=loc-t0&count=5", apiKey)
	if w.Code != http.StatusOK {
		t.Fatalf("getSimilarSongs2(5) code = %d, body = %s", w.Code, w.Body.String())
	}
	env = decodeSubsonic(t, w.Body.Bytes())
	if env.Status != "ok" || env.SimilarSongs2 == nil || len(env.SimilarSongs2.Song) != 5 {
		t.Fatalf("getSimilarSongs2(5) failed: %+v", env)
	}
	if env.SimilarSongs2.Song[0].ID != "loc-t1" {
		t.Fatalf("getSimilarSongs2(5)[0] = %s, want loc-t1", env.SimilarSongs2.Song[0].ID)
	}
	foundFallback := false
	for _, sng := range env.SimilarSongs2.Song {
		if sng.ID == "loc-t5" {
			foundFallback = true
			break
		}
	}
	if !foundFallback {
		t.Fatalf("getSimilarSongs2(5) did not include same-genre fallback loc-t5: %+v", env.SimilarSongs2.Song)
	}

	// 4. getQuickPicks (generates sonic mix from Sonic Analyzer embeddings)
	w = callQuickPicks(t, srv, testQS+"&apiKey="+apiKey+"&count=6&tracksPerPick=5&refresh=true")
	if w.Code != http.StatusOK {
		t.Fatalf("getQuickPicks code = %d, body = %s", w.Code, w.Body.String())
	}
	qp := decodeQuickPicksJSON(t, w.Body.Bytes())
	if qp.Status != "ok" || qp.QuickPicks == nil {
		t.Fatalf("getQuickPicks failed: %+v", qp)
	}
	var sonicPick *quickPickCard
	for i := range qp.QuickPicks.Picks {
		if qp.QuickPicks.Picks[i].Kind == "sonic" {
			sonicPick = &qp.QuickPicks.Picks[i]
			break
		}
	}
	if sonicPick == nil {
		t.Fatalf("expected at least one kind=sonic quick pick card, got %+v", qp.QuickPicks.Picks)
	}
	if len(sonicPick.Songs) < 2 {
		t.Fatalf("expected sonic quick pick to have >= 2 songs, got %d", len(sonicPick.Songs))
	}
}

func TestSonicStatusLibraryStats(t *testing.T) {
	srv := newTestServer(t)
	_, adminKey, libID := seedLibraryUser(t, srv, "sonicstatsadmin", true)
	ctx := context.Background()

	if err := srv.store.Scanner.UpsertArtist(ctx, "st-ar-1", "Stats Artist", "Stats Artist"); err != nil {
		t.Fatal(err)
	}
	if err := srv.store.Scanner.CreateAlbum(ctx, "st-al-1", libID, "Stats Album", "Stats Album"); err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	tracks := []struct {
		id         string
		analyzed   bool
		mood       string
		energy     float64
		brightness float64
		bpm        float64
	}{
		{id: "st-tr-1", analyzed: true, mood: "energetic", energy: 0.9, brightness: 0.8, bpm: 140},
		{id: "st-tr-2", analyzed: true, mood: "energetic", energy: 0.7, brightness: 0.6, bpm: 120},
		{id: "st-tr-3", analyzed: true, mood: "chill", energy: 0.2, brightness: 0.4, bpm: 80},
		{id: "st-tr-4", analyzed: false},
	}

	for _, tr := range tracks {
		if err := srv.store.Tracks.CreateTrack(ctx, &db.TrackModel{
			ID:                 tr.id,
			LibraryID:          sql.NullInt64{Int64: int64(libID), Valid: true},
			FolderID:           "/stats",
			Path:               "/stats/" + tr.id + ".flac",
			Title:              tr.id,
			Artist:             "Stats Artist",
			ArtistID:           sql.NullString{String: "st-ar-1", Valid: true},
			Album:              "Stats Album",
			AlbumID:            sql.NullString{String: "st-al-1", Valid: true},
			AlbumArtist:        "Stats Artist",
			SortTitle:          tr.id,
			SortName:           tr.id,
			DisplayArtist:      "Stats Artist",
			DisplayAlbumArtist: "Stats Artist",
			Suffix:             "flac",
			Duration:           180,
			Lyrics:             []byte("[]"),
		}); err != nil {
			t.Fatal(err)
		}
		if tr.analyzed {
			if err := srv.store.Sonic.Upsert(ctx, &db.SonicEmbedding{
				MediaFileID: tr.id,
				Embedding:   []float32{1, 0, 0, 0},
				Mood:        tr.mood,
				Energy:      tr.energy,
				Brightness:  tr.brightness,
				BPM:         tr.bpm,
				AnalyzedAt:  now,
			}); err != nil {
				t.Fatal(err)
			}
		}
	}

	w := callSonicAdmin(t, srv, http.MethodGet, "status", adminKey, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("GET status code = %d, body = %s", w.Code, w.Body.String())
	}

	env := decodeSubsonic(t, w.Body.Bytes())
	if env.Status != "ok" || env.SonicStatus == nil || env.SonicStatus.Stats == nil {
		t.Fatalf("expected sonicStatus.stats in response, got: %s", w.Body.String())
	}
	st := env.SonicStatus.Stats
	if st.AnalyzedCount != 3 || st.TotalCount != 4 {
		t.Fatalf("stats counts = (%d, %d), want (3, 4)", st.AnalyzedCount, st.TotalCount)
	}
	if st.MinBPM != 80 || st.MaxBPM != 140 {
		t.Fatalf("BPM range = [%v, %v], want [80, 140]", st.MinBPM, st.MaxBPM)
	}
	// avgBPM = (140+120+80)/3 = 113.333..., avgEnergy = (0.9+0.7+0.2)/3 = 0.6, avgBrightness = (0.8+0.6+0.4)/3 = 0.6
	if diff := st.AvgBPM - (340.0 / 3.0); diff < -1e-6 || diff > 1e-6 {
		t.Fatalf("AvgBPM = %v, want %v", st.AvgBPM, 340.0/3.0)
	}
	if diff := st.AvgEnergy - 0.6; diff < -1e-6 || diff > 1e-6 {
		t.Fatalf("AvgEnergy = %v, want 0.6", st.AvgEnergy)
	}
	if diff := st.AvgBrightness - 0.6; diff < -1e-6 || diff > 1e-6 {
		t.Fatalf("AvgBrightness = %v, want 0.6", st.AvgBrightness)
	}
	if len(st.MoodCounts) != 2 || st.MoodCounts[0].Mood != "energetic" || st.MoodCounts[0].Count != 2 || st.MoodCounts[1].Mood != "chill" || st.MoodCounts[1].Count != 1 {
		t.Fatalf("MoodCounts = %+v, want [{energetic 2} {chill 1}]", st.MoodCounts)
	}

	// Verify exact JSON shape of stats object.
	var raw struct {
		SubsonicResponse struct {
			SonicStatus struct {
				Stats map[string]any `json:"stats"`
			} `json:"sonicStatus"`
		} `json:"subsonic-response"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &raw); err != nil {
		t.Fatalf("unmarshal raw JSON: %v", err)
	}
	for _, key := range []string{"analyzedCount", "totalCount", "avgBpm", "avgEnergy", "avgBrightness", "minBpm", "maxBpm", "moodCounts"} {
		if _, ok := raw.SubsonicResponse.SonicStatus.Stats[key]; !ok {
			t.Errorf("missing expected JSON key %q in sonicStatus.stats: %v", key, raw.SubsonicResponse.SonicStatus.Stats)
		}
	}
}

func TestSelectDiverseSonicMixEnforcesAlbumAndArtistVariety(t *testing.T) {
	// 5 tracks from the same album/artist slightly closer, plus 5 diverse tracks nearly as close.
	cands := []sonicCandidate{
		{t: &db.TrackModel{ID: "same-1", Artist: "Same Artist", Album: "Same Album"}, distance: 0.05, vec: []float32{0.99, 0.14, 0, 0}},
		{t: &db.TrackModel{ID: "same-2", Artist: "Same Artist", Album: "Same Album"}, distance: 0.06, vec: []float32{0.99, 0.13, 0, 0}},
		{t: &db.TrackModel{ID: "same-3", Artist: "Same Artist", Album: "Same Album"}, distance: 0.07, vec: []float32{0.98, 0.15, 0, 0}},
		{t: &db.TrackModel{ID: "same-4", Artist: "Same Artist", Album: "Same Album"}, distance: 0.08, vec: []float32{0.98, 0.16, 0, 0}},
		{t: &db.TrackModel{ID: "div-1", Artist: "Artist B", Album: "Album B"}, distance: 0.10, vec: []float32{0.90, 0.43, 0, 0}},
		{t: &db.TrackModel{ID: "div-2", Artist: "Artist C", Album: "Album C"}, distance: 0.11, vec: []float32{0.85, 0.0, 0.52, 0}},
		{t: &db.TrackModel{ID: "div-3", Artist: "Artist D", Album: "Album D"}, distance: 0.12, vec: []float32{0.82, 0.0, 0.0, 0.57}},
		{t: &db.TrackModel{ID: "div-4", Artist: "Artist E", Album: "Album E"}, distance: 0.13, vec: []float32{0.80, 0.35, 0.35, 0.33}},
	}

	got := selectDiverseSonicMix(cands, "name:same artist", 5, nil)
	if len(got) != 5 {
		t.Fatalf("len(got) = %d, want 5", len(got))
	}
	sameCount := 0
	for _, c := range got {
		if c.t.Artist == "Same Artist" {
			sameCount++
		}
	}
	if sameCount > 1 {
		t.Fatalf("expected at most 1 track from anchor's own artist/album in top 5, got %d (%+v)", sameCount, got)
	}
}
