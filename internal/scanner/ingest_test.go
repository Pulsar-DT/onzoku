package scanner

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/rapidfuge/onzoku/internal/db"
	dbsqlite "github.com/rapidfuge/onzoku/internal/db/sqlite"
)

func TestIngestOne(t *testing.T) {
	fix := fixturesDir(t)
	ctx := context.Background()
	data := t.TempDir()

	tree := filepath.Join(data, "lib", "Album One")
	if err := os.MkdirAll(tree, 0o755); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(tree, "track-a.flac")
	src, err := os.Open(filepath.Join(fix, "album1", "track-a.flac"))
	if err != nil {
		t.Skipf("fixture missing: %v", err)
	}
	defer func() { _ = src.Close() }()
	out, err := os.Create(dst)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(out, src); err != nil {
		t.Fatal(err)
	}
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}

	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	dbh, err := dbsqlite.Open(filepath.Join(data, "ingest.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbh.Close() })
	if err := dbsqlite.Apply(dbh, log); err != nil {
		t.Fatal(err)
	}
	s, err := db.NewStore(dbh)
	if err != nil {
		t.Fatal(err)
	}
	eng := New(s, nil, 1, 1000, data, log)

	libID, err := s.Scanner.UpsertLibrary(ctx, "Lib", filepath.Join(data, "lib"))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Users.CreateUser(ctx, &db.UserModel{ID: "u1", UserName: "u1", Password: "pw"}); err != nil {
		t.Fatal(err)
	}
	if err := s.Users.GrantLibraryAccess(ctx, "u1", libID); err != nil {
		t.Fatal(err)
	}
	if err := s.Users.CreateUser(ctx, &db.UserModel{ID: "u2", UserName: "u2", Password: "pw"}); err != nil {
		t.Fatal(err)
	}

	pf, err := eng.IngestOne(ctx, dst, libID)
	if err != nil {
		t.Fatalf("IngestOne: %v", err)
	}
	if pf.Track.Title != "Track A" {
		t.Errorf("parsed title = %q, want Track A", pf.Track.Title)
	}

	tr, err := s.Tracks.GetTrack(ctx, "u1", pf.Track.ID)
	if err != nil {
		t.Fatal(err)
	}
	if tr == nil {
		t.Fatal("track row not visible to u1")
	}
	if tr.Artist != "Test Artist" {
		t.Errorf("artist = %q, want Test Artist", tr.Artist)
	}
	tr2, err := s.Tracks.GetTrack(ctx, "u2", pf.Track.ID)
	if err != nil {
		t.Fatal(err)
	}
	if tr2 != nil {
		t.Error("track visible to u2 (no library access)")
	}

	var name string
	err = s.DB().QueryRow(`SELECT name FROM folder WHERE id = ?`, tree).Scan(&name)
	if err != nil {
		t.Fatalf("folder row: %v", err)
	}
	if name != "Album One" {
		t.Errorf("folder name = %q, want Album One", name)
	}

	var songCount int
	var albumDur float64
	var size int64
	var minYear, maxYear int
	var genre, genresJSON, moodsJSON, coverSource, coverPath string
	var smallURL, mediumURL, largeURL, albumArtist string
	err = s.DB().QueryRow(`SELECT song_count, duration, size, min_year, max_year, genre, genres_json, moods_json, cover_source, embed_art_path, small_image_url, medium_image_url, large_image_url, album_artist FROM album WHERE id = ?`, pf.Album.ID).
		Scan(&songCount, &albumDur, &size, &minYear, &maxYear, &genre, &genresJSON, &moodsJSON, &coverSource, &coverPath, &smallURL, &mediumURL, &largeURL, &albumArtist)
	if err != nil {
		t.Fatalf("album row: %v", err)
	}
	if songCount != 1 {
		t.Errorf("song_count = %d, want 1", songCount)
	}
	if albumDur <= 0 || size <= 0 {
		t.Errorf("album duration = %v, size = %d; want both > 0", albumDur, size)
	}
	if minYear != 2020 || maxYear != 2020 {
		t.Errorf("years = %d-%d, want 2020-2020", minYear, maxYear)
	}
	if genre != "Ambient" {
		t.Errorf("genre = %q, want Ambient", genre)
	}
	if !strings.Contains(genresJSON, "Ambient") {
		t.Errorf("genres_json = %s, want Ambient", genresJSON)
	}
	if !strings.Contains(moodsJSON, "chill") || !strings.Contains(moodsJSON, "relaxed") {
		t.Errorf("moods_json = %s, want chill+relaxed", moodsJSON)
	}
	if albumArtist != "Test Artist" {
		t.Errorf("album_artist = %q, want Test Artist", albumArtist)
	}
	if coverSource == "" || coverPath == "" {
		t.Fatalf("cover_source = %q, cover_path = %q; want resolved", coverSource, coverPath)
	}
	for _, p := range []string{coverPath, smallURL, mediumURL, largeURL} {
		if p == "" {
			t.Error("cover path empty")
			continue
		}
		if !fileExists(p) {
			t.Errorf("cover file missing: %s", p)
		}
	}
	var artistCover string
	if err := s.DB().QueryRow(`SELECT large_image_url FROM artist WHERE name = 'Test Artist'`).Scan(&artistCover); err != nil {
		t.Fatalf("artist row: %v", err)
	}
	if artistCover == "" || !fileExists(artistCover) {
		t.Errorf("artist cover = %q; want a materialized file", artistCover)
	}
	var nFiles int
	if err := s.DB().QueryRow(`SELECT num_audio_files FROM folder WHERE id = ?`, tree).Scan(&nFiles); err != nil {
		t.Fatalf("folder count: %v", err)
	}
	if nFiles != 1 {
		t.Errorf("num_audio_files = %d, want 1", nFiles)
	}
	var totSongs, totAlbums, totArtists int
	if err := s.DB().QueryRow(`SELECT total_songs, total_albums, total_artists FROM library WHERE id = ?`, libID).Scan(&totSongs, &totAlbums, &totArtists); err != nil {
		t.Fatalf("library totals: %v", err)
	}
	if totSongs != 1 || totAlbums != 1 || totArtists != 1 {
		t.Errorf("library totals = %d/%d/%d, want 1/1/1", totSongs, totAlbums, totArtists)
	}

	pf2, err := eng.IngestOne(ctx, dst, libID)
	if err != nil {
		t.Fatalf("re-IngestOne: %v", err)
	}
	if pf2.Track.ID != pf.Track.ID {
		t.Errorf("re-ingest id = %q, want %q (stable)", pf2.Track.ID, pf.Track.ID)
	}

	txt := filepath.Join(tree, "notes.txt")
	if err := os.WriteFile(txt, []byte("hi"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.IngestOne(ctx, txt, libID); err == nil {
		t.Error("IngestOne on a .txt file: want error")
	}
}

func TestMatchTrackCandidateAndCAAReleaseGroupFallback(t *testing.T) {
	cands := []db.TrackMatchCandidate{
		{
			ID: "old-id-1", Path: "/lib/Album/01 Song.flac", FolderID: "/lib/Album",
			Album: "Album", DiscNumber: 1, TrackNumber: 1,
			ISRC: db.JSONSlice[string]{"USXYZ2600001"}, MBZRecordingID: "rec-1",
		},
	}
	pf := &ParsedFile{
		Path: "/lib/Album/01 Song (feat. Guest).flac",
		Track: &db.TrackModel{
			FolderID: "/lib/Album", Album: "Album", DiscNumber: 1, TrackNumber: 1,
			ISRCJSON: db.JSONSlice[string]{"usxyz2600001"},
		},
	}
	if m := MatchTrackCandidate(pf, cands); m == nil || m.ID != "old-id-1" {
		t.Fatalf("ISRC match = %+v, want old-id-1", m)
	}

	png := []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00\x00\x00\x01\x00\x00\x00\x01\x08\x02\x00\x00\x00\x90wS\xde\x00\x00\x00\x0cIDATx\x9cc`\x00\x00\x00\x02\x00\x01H\xaf\xa4q\x00\x00\x00\x00IEND\xaeB`\x82")
	caaSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/release-group/rg-1/front" {
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(png)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer caaSrv.Close()

	data := t.TempDir()
	root := filepath.Join(data, "lib")
	_ = os.MkdirAll(root, 0o755)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	dbh, err := dbsqlite.Open(filepath.Join(data, "caa.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbh.Close() })
	if err := dbsqlite.Apply(dbh, log); err != nil {
		t.Fatal(err)
	}
	s, err := db.NewStore(dbh)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	libID, _ := s.Scanner.UpsertLibrary(ctx, "CAA", root)
	_ = s.Scanner.CreateAlbum(ctx, "al-caa", libID, "Album", "Album")
	_, _ = s.DB().ExecContext(ctx, `UPDATE album SET mbz_album_id = 'rel-missing', mbz_release_group_id = 'rg-1' WHERE id = 'al-caa'`)

	eng := New(s, []string{root}, 1, 10, data, log)
	eng.SetCAABase(caaSrv.URL + "/release/")
	if err := eng.caaFetchAlbum(ctx, caaSrv.Client(), db.CAACandidate{
		AlbumID: "al-caa", MbzAlbumID: "rel-missing", MbzReleaseGroupID: "rg-1",
	}); err != nil {
		t.Fatalf("caaFetchAlbum rg fallback: %v", err)
	}
	info, err := s.Scanner.AlbumCoverInfo(ctx, "al-caa")
	if err != nil || info.CoverSource != "caa" || !fileExists(info.SmallURL) {
		t.Fatalf("AlbumCoverInfo = %+v, err=%v", info, err)
	}
}

func TestConcurrentFirstScan(t *testing.T) {
	fix := fixturesDir(t)
	iters := 15
	if v := os.Getenv("ONZOKU_SCAN_ITERS"); v != "" {
		_, _ = fmt.Sscanf(v, "%d", &iters)
	}
	for i := 0; i < iters; i++ {
		tmp := t.TempDir()
		lib1 := filepath.Join(tmp, "lib1")
		lib2 := filepath.Join(tmp, "lib2")
		reproCopy(t, filepath.Join(fix, "album1"), filepath.Join(lib1, "album1"))
		reproCopy(t, filepath.Join(fix, "album2"), filepath.Join(lib1, "album2"))
		reproCopy(t, filepath.Join(fix, "compilation"), filepath.Join(lib2, "compilation"))

		dbh, err := dbsqlite.Open(filepath.Join(tmp, "onzoku.db"))
		if err != nil {
			t.Fatalf("iter %d: open: %v", i, err)
		}
		log := slog.New(slog.NewTextHandler(io.Discard, nil))
		if err := dbsqlite.Apply(dbh, log); err != nil {
			_ = dbh.Close()
			t.Fatalf("iter %d: migrate: %v", i, err)
		}
		store, err := db.NewStore(dbh)
		if err != nil {
			_ = dbh.Close()
			t.Fatalf("iter %d: store: %v", i, err)
		}
		e := New(store, []string{lib1, lib2}, 12, 1000, filepath.Join(tmp, "data"), log)
		if _, err := e.Start(context.Background()); err != nil {
			_ = dbh.Close()
			t.Fatalf("iter %d: start: %v", i, err)
		}
		e.Wait()
		n, err := store.Scanner.CountMediaFiles(context.Background())
		if err != nil {
			_ = dbh.Close()
			t.Fatalf("iter %d: count: %v", i, err)
		}
		if n != 15 {
			t.Errorf("iter %d: media_file = %d, want 15", i, n)
		}
		_ = dbh.Close()
	}
}

func reproCopy(t *testing.T, src, dst string) {
	t.Helper()
	if err := os.MkdirAll(dst, 0o755); err != nil {
		t.Fatal(err)
	}
	err := filepath.WalkDir(src, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		return os.WriteFile(target, b, 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestReleaseTypeHeuristicAndResolution(t *testing.T) {
	cases := []struct {
		tracks int
		want   string
	}{
		{7, "album"}, {10, "album"}, {3, "single"}, {1, "single"}, {4, "ep"}, {5, "ep"}, {6, "ep"},
	}
	for _, tc := range cases {
		if got := heuristicReleaseType(tc.tracks); got != tc.want {
			t.Errorf("heuristicReleaseType(%d) = %q, want %q", tc.tracks, got, tc.want)
		}
	}

	if got, src, err := rtResolveAlbum(context.Background(), db.ReleaseTypeCandidate{
		AlbumID: "a1", ReleaseTypesJSON: `[" Single ", "Album"]`, SongCount: 10, Duration: 3600,
	}); got != "Single" || src != rtSourceTag || err != nil {
		t.Errorf("tag wins = (%q, %q, %v)", got, src, err)
	}
	if got, src, err := rtResolveAlbum(context.Background(), db.ReleaseTypeCandidate{
		AlbumID: "a2", ReleaseTypesJSON: "[]", SongCount: 2, Duration: 600, MbzReleaseGroupID: "abc123",
	}); got != "single" || src != rtSourceHeuristic || err != nil {
		t.Errorf("ignores rgid = (%q, %q, %v)", got, src, err)
	}
	if got, src, err := rtResolveAlbum(context.Background(), db.ReleaseTypeCandidate{
		AlbumID: "a3", ReleaseTypesJSON: `[" ", ""]`, SongCount: 8, Duration: 2400,
	}); got != "album" || src != rtSourceHeuristic || err != nil {
		t.Errorf("empty tag fallback = (%q, %q, %v)", got, src, err)
	}
}

func TestAudioMuseMoodMapAndEnrichment(t *testing.T) {
	for _, tc := range []struct {
		label, want string
	}{
		{"Hip-Hop", "energetic"}, {"electronic", "energetic"}, {"indie", "mellow"},
		{"pop", "happy"}, {"ambient", "chill"}, {"80s", "nostalgic"},
		{"metal", "aggressive"}, {"Jazz", "chill"}, {"", ""}, {"grindcore", ""},
	} {
		if got := AudioMuseMood(tc.label); got != tc.want {
			t.Errorf("AudioMuseMood(%q) = %q, want %q", tc.label, got, tc.want)
		}
	}

	fix := fixturesDir(t)
	ctx := context.Background()
	data := t.TempDir()
	tree := filepath.Join(data, "lib", "Album One")
	if err := os.MkdirAll(tree, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"track-a.flac", "track-b.ogg"} {
		b, err := os.ReadFile(filepath.Join(fix, "album1", name))
		if err != nil {
			t.Skipf("fixture missing: %v", err)
		}
		if err := os.WriteFile(filepath.Join(tree, name), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	dbh, err := dbsqlite.Open(filepath.Join(data, "enrich.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbh.Close() })
	if err := dbsqlite.Apply(dbh, log); err != nil {
		t.Fatal(err)
	}
	s, err := db.NewStore(dbh)
	if err != nil {
		t.Fatal(err)
	}
	eng := New(s, nil, 1, 1000, data, log)
	libID, _ := s.Scanner.UpsertLibrary(ctx, "Lib", filepath.Join(data, "lib"))
	pfa, err := eng.IngestOne(ctx, filepath.Join(tree, "track-a.flac"), libID)
	if err != nil {
		t.Fatalf("IngestOne a: %v", err)
	}
	pfb, err := eng.IngestOne(ctx, filepath.Join(tree, "track-b.ogg"), libID)
	if err != nil {
		t.Fatalf("IngestOne b: %v", err)
	}

	mu := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"items": []map[string]any{
				{"item_id": "x", "title": "Track A", "artist": "Test Artist", "mood_vector": "metal"},
				{"item_id": "y", "title": "Track B", "artist": "Test Artist", "mood_vector": "grindcore"},
			},
			"count": 2,
		})
	}))
	defer mu.Close()
	eng.SetAudioMuse(mu.URL, "")
	eng.StartAudioMuseMoods()

	trackMoods := func(id string) db.JSONSlice[string] {
		var m db.JSONSlice[string]
		if err := s.DB().QueryRow(`SELECT moods_json FROM media_file WHERE id = ?`, id).Scan(&m); err != nil {
			t.Fatalf("moods query: %v", err)
		}
		return m
	}

	deadline := time.Now().Add(10 * time.Second)
	for !reflect.DeepEqual(trackMoods(pfa.Track.ID), db.JSONSlice[string]{"aggressive"}) {
		if time.Now().After(deadline) {
			t.Fatalf("enrichment did not land; Track A moods = %v", trackMoods(pfa.Track.ID))
		}
		time.Sleep(50 * time.Millisecond)
	}
	if got := trackMoods(pfb.Track.ID); !reflect.DeepEqual(got, db.JSONSlice[string]{"energetic"}) {
		t.Fatalf("Track B moods after pass = %v, want [energetic]", got)
	}
	var albumMoods db.JSONSlice[string]
	if err := s.DB().QueryRow(`SELECT moods_json FROM album WHERE name = 'Album One'`).Scan(&albumMoods); err != nil {
		t.Fatalf("album moods query: %v", err)
	}
	gotSet := map[string]bool{}
	for _, x := range albumMoods {
		gotSet[x] = true
	}
	if !gotSet["aggressive"] || !gotSet["energetic"] {
		t.Fatalf("album moods = %v, want aggressive + energetic", albumMoods)
	}
}
