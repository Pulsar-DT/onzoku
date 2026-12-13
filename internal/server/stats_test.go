package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/rapidfuge/onzoku/internal/db"
	"github.com/rapidfuge/onzoku/internal/subsonic"
)

func TestListeningStatsAcrossTimeRanges(t *testing.T) {
	srv := newTestServer(t)
	defer srv.Shutdown()

	ctx := context.Background()
	adminUser, err := srv.store.Users.GetUserByUsername(ctx, "admin")
	if err != nil || adminUser == nil {
		t.Fatalf("get admin: %v", err)
	}

	libID, err := srv.store.Scanner.UpsertLibrary(ctx, "StatsLib", "/music/stats")
	if err != nil {
		t.Fatalf("upsert library: %v", err)
	}
	if err := srv.store.Users.GrantLibraryAccess(ctx, adminUser.ID, libID); err != nil {
		t.Fatalf("grant access: %v", err)
	}

	if err := srv.store.Scanner.UpsertArtist(ctx, "ar-1", "Artist One", "Artist One"); err != nil {
		t.Fatal(err)
	}
	if err := srv.store.Scanner.UpsertArtist(ctx, "ar-2", "Artist Two", "Artist Two"); err != nil {
		t.Fatal(err)
	}
	if err := srv.store.Scanner.CreateAlbum(ctx, "al-1", libID, "Album One", "Album One"); err != nil {
		t.Fatal(err)
	}
	if err := srv.store.Scanner.CreateAlbum(ctx, "al-2", libID, "Album Two", "Album Two"); err != nil {
		t.Fatal(err)
	}

	tracks := []*db.TrackModel{
		{
			ID: "tr-1", LibraryID: sql.NullInt64{Int64: int64(libID), Valid: true},
			Path: "/music/stats/1.flac", Title: "Recent Hit", Artist: "Artist One",
			ArtistID: sql.NullString{String: "ar-1", Valid: true}, Album: "Album One",
			AlbumID: sql.NullString{String: "al-1", Valid: true}, Genre: "Rock",
			Duration: 200, Suffix: "flac", BitRate: 1000, Year: 2024, Lyrics: []byte("[]"),
		},
		{
			ID: "tr-2", LibraryID: sql.NullInt64{Int64: int64(libID), Valid: true},
			Path: "/music/stats/2.flac", Title: "Mid Song", Artist: "Artist Two",
			ArtistID: sql.NullString{String: "ar-2", Valid: true}, Album: "Album Two",
			AlbumID: sql.NullString{String: "al-2", Valid: true}, Genre: "Jazz",
			Duration: 300, Suffix: "flac", BitRate: 1000, Year: 2023, Lyrics: []byte("[]"),
		},
		{
			ID: "tr-3", LibraryID: sql.NullInt64{Int64: int64(libID), Valid: true},
			Path: "/music/stats/3.flac", Title: "Old Classic", Artist: "Artist Two",
			ArtistID: sql.NullString{String: "ar-2", Valid: true}, Album: "Album Two",
			AlbumID: sql.NullString{String: "al-2", Valid: true}, Genre: "Electronic",
			Duration: 250, Suffix: "flac", BitRate: 1000, Year: 2020, Lyrics: []byte("[]"),
		},
	}
	for _, tr := range tracks {
		if err := srv.store.Tracks.CreateTrack(ctx, tr); err != nil {
			t.Fatalf("create track %s: %v", tr.ID, err)
		}
	}

	fixedNow := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	origNow := statsNow
	statsNow = func() time.Time { return fixedNow }
	defer func() { statsNow = origNow }()

	insertScrobble := func(trackID string, when time.Time) {
		t.Helper()
		if _, err := srv.store.DB().ExecContext(ctx,
			`INSERT INTO scrobbles (user_id, media_file_id, submission_time) VALUES (?, ?, ?)`,
			adminUser.ID, trackID, when.UnixMilli(),
		); err != nil {
			t.Fatalf("insert scrobble: %v", err)
		}
	}

	// Within 7d: 3 plays of tr-1 (600s)
	insertScrobble("tr-1", fixedNow.AddDate(0, 0, -1))
	insertScrobble("tr-1", fixedNow.AddDate(0, 0, -2))
	insertScrobble("tr-1", fixedNow.AddDate(0, 0, -3))

	// Within 30d (outside 7d): 2 plays of tr-2 (600s)
	insertScrobble("tr-2", fixedNow.AddDate(0, 0, -15))
	insertScrobble("tr-2", fixedNow.AddDate(0, 0, -20))

	// Outside 30d (within 1y): 4 plays of tr-3 (1000s)
	insertScrobble("tr-3", fixedNow.AddDate(0, 0, -60))
	insertScrobble("tr-3", fixedNow.AddDate(0, 0, -61))
	insertScrobble("tr-3", fixedNow.AddDate(0, 0, -62))
	insertScrobble("tr-3", fixedNow.AddDate(0, 0, -63))

	callStats := func(query string) *httptest.ResponseRecorder {
		h := srv.authenticated(subsonic.PermNone, srv.onzokuStatsHandler)
		req := httptest.NewRequest(http.MethodGet, "http://localhost/rest/onzoku/stats?u=admin&p=password&v=1.16.1&c=test&"+query, nil)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w
	}

	// 1. 7d range
	w7 := callStats("range=7d")
	if w7.Code != http.StatusOK {
		t.Fatalf("7d status = %d, body = %s", w7.Code, w7.Body.String())
	}
	var s7 db.ListeningStats
	if err := json.Unmarshal(w7.Body.Bytes(), &s7); err != nil {
		t.Fatalf("decode 7d: %v", err)
	}
	if s7.Range != "7d" || s7.TotalPlays != 3 || s7.TotalDurationSec != 600 || s7.UniqueTracks != 1 || s7.UniqueArtists != 1 || s7.UniqueAlbums != 1 {
		t.Fatalf("unexpected 7d summary: %+v", s7)
	}
	if len(s7.TopArtists) != 1 || s7.TopArtists[0].ID != "ar-1" || s7.TopArtists[0].CoverArt != "ar-ar-1" {
		t.Fatalf("unexpected 7d topArtists: %+v", s7.TopArtists)
	}
	if len(s7.TopTracks) != 1 || s7.TopTracks[0].ID != "tr-1" || s7.TopTracks[0].CoverArt != "mf-tr-1" {
		t.Fatalf("unexpected 7d topTracks: %+v", s7.TopTracks)
	}

	// 2. Default (30d) range
	w30 := callStats("")
	if w30.Code != http.StatusOK {
		t.Fatalf("30d status = %d, body = %s", w30.Code, w30.Body.String())
	}
	var s30 db.ListeningStats
	if err := json.Unmarshal(w30.Body.Bytes(), &s30); err != nil {
		t.Fatalf("decode 30d: %v", err)
	}
	if s30.Range != "30d" || s30.TotalPlays != 5 || s30.TotalDurationSec != 1200 || s30.UniqueTracks != 2 || s30.UniqueArtists != 2 || s30.UniqueAlbums != 2 {
		t.Fatalf("unexpected 30d summary: %+v", s30)
	}
	if len(s30.TopGenres) != 2 || s30.TopGenres[0].Genre != "Rock" || s30.TopGenres[0].PlayCount != 3 {
		t.Fatalf("unexpected 30d topGenres: %+v", s30.TopGenres)
	}

	// 3. All time with limit=1
	wAll := callStats("range=all&limit=1")
	if wAll.Code != http.StatusOK {
		t.Fatalf("all status = %d, body = %s", wAll.Code, wAll.Body.String())
	}
	var sAll db.ListeningStats
	if err := json.Unmarshal(wAll.Body.Bytes(), &sAll); err != nil {
		t.Fatalf("decode all: %v", err)
	}
	if sAll.Range != "all" || sAll.TotalPlays != 9 || sAll.TotalDurationSec != 2200 || sAll.UniqueTracks != 3 {
		t.Fatalf("unexpected all summary: %+v", sAll)
	}
	if len(sAll.TopArtists) != 1 || sAll.TopArtists[0].ID != "ar-2" || sAll.TopArtists[0].PlayCount != 6 {
		t.Fatalf("expected ar-2 with 6 plays as #1 artist, got %+v", sAll.TopArtists)
	}
	if len(sAll.TopTracks) != 1 || sAll.TopTracks[0].ID != "tr-3" || sAll.TopTracks[0].PlayCount != 4 {
		t.Fatalf("expected tr-3 with 4 plays as #1 track, got %+v", sAll.TopTracks)
	}
	if len(sAll.TopAlbums) != 1 || sAll.TopAlbums[0].ID != "al-2" || sAll.TopAlbums[0].CoverArt != "al-al-2" {
		t.Fatalf("expected al-2 as #1 album, got %+v", sAll.TopAlbums)
	}

	// 4. Invalid range returns 400
	wBad := callStats("range=invalid")
	if wBad.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid range, got %d", wBad.Code)
	}
}
