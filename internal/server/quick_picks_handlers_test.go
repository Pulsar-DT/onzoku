package server

import (
	"context"
	"database/sql"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/pulsar-dt/onzoku/internal/db"
)

func TestQuickPicksRefreshUpdatesCache(t *testing.T) {
	srv := newTestServer(t)
	userID, apiKey, libID := seedLibraryUser(t, srv, "refreshcacheuser", false)
	seedRichLibrary(t, srv, userID, libID, "rc", 48)

	origNow := quickPicksNow
	t.Cleanup(func() { quickPicksNow = origNow })
	quickPicksNow = func() time.Time { return time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC) }

	// 1. Initial non-refresh request populates the daily cache.
	initial := decodeQuickPicksJSON(t, callQuickPicks(t, srv, testQS+"&apiKey="+apiKey).Body.Bytes())
	if initial.Status != "ok" || initial.QuickPicks == nil || len(initial.QuickPicks.Picks) == 0 {
		t.Fatalf("initial quick picks invalid: %+v", initial)
	}

	// 2. Refresh until picks differ from initial (should happen immediately with 48 tracks).
	var refreshed quickPicksSubsonicResponse
	varied := false
	for i := 0; i < 5; i++ {
		refreshed = decodeQuickPicksJSON(t, callQuickPicks(t, srv, testQS+"&apiKey="+apiKey+"&refresh=true").Body.Bytes())
		if refreshed.Status != "ok" || refreshed.QuickPicks == nil || len(refreshed.QuickPicks.Picks) == 0 {
			t.Fatalf("refresh %d invalid: %+v", i, refreshed)
		}
		if !reflect.DeepEqual(initial.QuickPicks, refreshed.QuickPicks) {
			varied = true
			break
		}
	}
	if !varied {
		t.Fatalf("expected refresh=true to produce different picks from initial")
	}

	// 3. Subsequent non-refresh request must return the refreshed picks from cache,
	// not snap back to the stale initial daily picks.
	afterRefresh := decodeQuickPicksJSON(t, callQuickPicks(t, srv, testQS+"&apiKey="+apiKey).Body.Bytes())
	if !reflect.DeepEqual(refreshed.QuickPicks, afterRefresh.QuickPicks) {
		t.Fatalf("subsequent non-refresh read did not return refreshed picks:\nwant=%+v\ngot=%+v", refreshed.QuickPicks, afterRefresh.QuickPicks)
	}

	// 4. Custom seed request must NOT overwrite the cached refreshed picks.
	_ = decodeQuickPicksJSON(t, callQuickPicks(t, srv, testQS+"&apiKey="+apiKey+"&seed=one-off-seed").Body.Bytes())
	afterCustomSeed := decodeQuickPicksJSON(t, callQuickPicks(t, srv, testQS+"&apiKey="+apiKey).Body.Bytes())
	if !reflect.DeepEqual(refreshed.QuickPicks, afterCustomSeed.QuickPicks) {
		t.Fatalf("custom seed overwrote cached quick picks")
	}
}

func TestQuickPicksSampleDiverseTracksAlbumAndArtistCaps(t *testing.T) {
	var pool []*db.TrackModel

	// 2 huge albums (20 tracks each, 1 artist each)
	for a := 0; a < 2; a++ {
		for i := 0; i < 20; i++ {
			pool = append(pool, &db.TrackModel{
				ID:       fmt.Sprintf("huge-%d-%02d", a, i),
				Title:    fmt.Sprintf("Huge Track %d-%02d", a, i),
				Artist:   fmt.Sprintf("Huge Artist %d", a),
				ArtistID: sql.NullString{String: fmt.Sprintf("ar-huge-%d", a), Valid: true},
				Album:    fmt.Sprintf("Huge Album %d", a),
				AlbumID:  sql.NullString{String: fmt.Sprintf("al-huge-%d", a), Valid: true},
			})
		}
	}

	// 10 other albums (2 tracks each, distinct artists)
	for a := 0; a < 10; a++ {
		for i := 0; i < 2; i++ {
			pool = append(pool, &db.TrackModel{
				ID:       fmt.Sprintf("other-%d-%02d", a, i),
				Title:    fmt.Sprintf("Other Track %d-%02d", a, i),
				Artist:   fmt.Sprintf("Other Artist %d", a),
				ArtistID: sql.NullString{String: fmt.Sprintf("ar-other-%d", a), Valid: true},
				Album:    fmt.Sprintf("Other Album %d", a),
				AlbumID:  sql.NullString{String: fmt.Sprintf("al-other-%d", a), Valid: true},
			})
		}
	}

	rng := newSeededRNG("caps-test-seed")
	got := sampleDiverseTracks(pool, 20, rng)
	if len(got) != 20 {
		t.Fatalf("got %d tracks, want 20", len(got))
	}

	albumCounts := make(map[string]int)
	artistCounts := make(map[string]int)
	otherCount := 0
	for _, tr := range got {
		albumCounts[tr.AlbumID.String]++
		artistCounts[tr.ArtistID.String]++
		if strings.HasPrefix(tr.ID, "other-") {
			otherCount++
		}
	}

	for al, cnt := range albumCounts {
		if cnt > quickPicksMaxPerAlbum {
			t.Fatalf("album %s has %d tracks, exceeds maxPerAlbum=%d", al, cnt, quickPicksMaxPerAlbum)
		}
	}
	for ar, cnt := range artistCounts {
		if cnt > quickPicksMaxPerArtist {
			t.Fatalf("artist %s has %d tracks, exceeds maxPerArtist=%d", ar, cnt, quickPicksMaxPerArtist)
		}
	}
	if otherCount < 16 {
		t.Fatalf("expected at least 16 tracks from the 10 other albums, got %d", otherCount)
	}

	// Pass 2 relaxation: when pool only has 1 album with 10 unique tracks, still fills limit=8.
	smallPool := make([]*db.TrackModel, 0, 10)
	for i := 0; i < 10; i++ {
		smallPool = append(smallPool, &db.TrackModel{
			ID:       fmt.Sprintf("single-al-%02d", i),
			Title:    fmt.Sprintf("Unique Song %02d", i),
			Artist:   "Solo Artist",
			ArtistID: sql.NullString{String: "ar-solo", Valid: true},
			Album:    "Solo Album",
			AlbumID:  sql.NullString{String: "al-solo", Valid: true},
		})
	}
	relaxed := sampleDiverseTracks(smallPool, 8, newSeededRNG("relax-seed"))
	if len(relaxed) != 8 {
		t.Fatalf("pass 2 relaxation got %d tracks, want 8", len(relaxed))
	}
}

func TestQuickPicksSampleCrossReleaseDeduplication(t *testing.T) {
	pool := []*db.TrackModel{
		{
			ID:       "tr-album-1",
			Title:    "Midnight City",
			Artist:   "M83",
			ArtistID: sql.NullString{String: "ar-m83", Valid: true},
			Album:    "Hurry Up, We're Dreaming",
			AlbumID:  sql.NullString{String: "al-m83-lp", Valid: true},
		},
		{
			ID:       "tr-single-1",
			Title:    "Midnight City (Single Version)",
			Artist:   "M83",
			ArtistID: sql.NullString{String: "ar-m83", Valid: true},
			Album:    "Midnight City - Single",
			AlbumID:  sql.NullString{String: "al-m83-single", Valid: true},
		},
		{
			ID:       "tr-remaster-1",
			Title:    "Midnight City - 2021 Remaster",
			Artist:   "M83 feat. Guest",
			ArtistID: sql.NullString{String: "ar-m83", Valid: true},
			Album:    "Greatest Hits",
			AlbumID:  sql.NullString{String: "al-m83-gh", Valid: true},
		},
		{
			ID:                     "tr-mbid-1",
			Title:                  "Wait",
			Artist:                 "M83",
			ArtistID:               sql.NullString{String: "ar-m83", Valid: true},
			Album:                  "Hurry Up, We're Dreaming",
			AlbumID:                sql.NullString{String: "al-m83-lp", Valid: true},
			MusicBrainzRecordingID: "mbid-222",
		},
		{
			ID:                     "tr-mbid-2",
			Title:                  "Wait (Alternative Tag)",
			Artist:                 "M83",
			ArtistID:               sql.NullString{String: "ar-m83", Valid: true},
			Album:                  "Compilation",
			AlbumID:                sql.NullString{String: "al-comp", Valid: true},
			MusicBrainzRecordingID: "MBID-222",
		},
		{
			ID:       "tr-distinct",
			Title:    "Outro",
			Artist:   "M83",
			ArtistID: sql.NullString{String: "ar-m83", Valid: true},
			Album:    "Hurry Up, We're Dreaming",
			AlbumID:  sql.NullString{String: "al-m83-lp", Valid: true},
		},
	}

	// Test both sampleDiverseTracks and sampleTopQuartilePlusRandom with limit larger than pool
	// so pass 2 also runs and must still never emit duplicates.
	gotDiverse := sampleDiverseTracks(pool, 10, newSeededRNG("dedup-diverse"))
	if len(gotDiverse) != 3 {
		t.Fatalf("sampleDiverseTracks returned %d tracks (%+v), want 3 unique recordings", len(gotDiverse), gotDiverse)
	}

	gotTop := sampleTopQuartilePlusRandom(pool, 10, newSeededRNG("dedup-top"))
	if len(gotTop) != 3 {
		t.Fatalf("sampleTopQuartilePlusRandom returned %d tracks (%+v), want 3 unique recordings", len(gotTop), gotTop)
	}
}

func TestQuickPicksSampleTopQuartilePlusRandomCaps(t *testing.T) {
	ordered := make([]*db.TrackModel, 0, 30)
	// Top 10 most-played tracks all from one album.
	for i := 0; i < 10; i++ {
		ordered = append(ordered, &db.TrackModel{
			ID:       fmt.Sprintf("top-al0-%02d", i),
			Title:    fmt.Sprintf("Top Song %02d", i),
			Artist:   "Dominant Artist",
			ArtistID: sql.NullString{String: "ar-dom", Valid: true},
			Album:    "Dominant Album",
			AlbumID:  sql.NullString{String: "al-dom", Valid: true},
		})
	}
	// Next 20 tracks across 10 other albums/artists.
	for i := 0; i < 20; i++ {
		ordered = append(ordered, &db.TrackModel{
			ID:       fmt.Sprintf("rest-%02d", i),
			Title:    fmt.Sprintf("Rest Song %02d", i),
			Artist:   fmt.Sprintf("Artist %02d", i%10),
			ArtistID: sql.NullString{String: fmt.Sprintf("ar-%02d", i%10), Valid: true},
			Album:    fmt.Sprintf("Album %02d", i%10),
			AlbumID:  sql.NullString{String: fmt.Sprintf("al-%02d", i%10), Valid: true},
		})
	}

	got := sampleTopQuartilePlusRandom(ordered, 12, newSeededRNG("top-q-caps"))
	if len(got) != 12 {
		t.Fatalf("got %d tracks, want 12", len(got))
	}

	domAlbum := 0
	for _, tr := range got {
		if tr.AlbumID.String == "al-dom" {
			domAlbum++
		}
	}
	if domAlbum > quickPicksMaxPerAlbum {
		t.Fatalf("dominant album had %d tracks, want <= %d", domAlbum, quickPicksMaxPerAlbum)
	}
	if domAlbum == 0 {
		t.Fatalf("expected top-played dominant album to still have at least 1 track")
	}
}

func TestQuickPicksUnplayedTracksByYearAndMoodsNoAlphabeticalBias(t *testing.T) {
	srv := newTestServer(t)
	userID, _, libID := seedLibraryUser(t, srv, "alphabias", false)
	ctx := context.Background()
	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)

	if err := srv.store.Scanner.UpsertArtist(ctx, "ar-alpha", "Alpha Artist", "Alpha Artist"); err != nil {
		t.Fatal(err)
	}
	if err := srv.store.Scanner.CreateAlbum(ctx, "al-alpha", libID, "Alpha Album", "Alpha Album"); err != nil {
		t.Fatal(err)
	}

	// Insert 80 "A..." tracks and 40 "Z..." tracks (all unplayed, year 2020, mood "chill").
	for i := 0; i < 120; i++ {
		prefix := "A"
		if i >= 80 {
			prefix = "Z"
		}
		title := fmt.Sprintf("%s Track %03d", prefix, i)
		id := fmt.Sprintf("ab-tr-%03d", i)
		tm := &db.TrackModel{
			ID:                 id,
			LibraryID:          sql.NullInt64{Int64: int64(libID), Valid: true},
			FolderID:           "/ab/album",
			Path:               fmt.Sprintf("/ab/album/%s.flac", id),
			Title:              title,
			Artist:             "Alpha Artist",
			ArtistID:           sql.NullString{String: "ar-alpha", Valid: true},
			Album:              "Alpha Album",
			AlbumID:            sql.NullString{String: "al-alpha", Valid: true},
			AlbumArtist:        "Alpha Artist",
			Genre:              "Indie",
			Year:               2020,
			MoodsJSON:          db.JSONSlice[string]{"chill"},
			TrackNumber:        i + 1,
			DiscNumber:         1,
			SortTitle:          title,
			SortName:           title,
			DisplayArtist:      "Alpha Artist",
			DisplayAlbumArtist: "Alpha Artist",
			Suffix:             "flac",
			Size:               1024,
			Duration:           180,
			CreatedAt:          sql.NullTime{Time: now, Valid: true},
			BirthTime:          sql.NullTime{Time: now, Valid: true},
			Lyrics:             []byte("[]"),
		}
		if err := srv.store.Tracks.CreateTrack(ctx, tm); err != nil {
			t.Fatal(err)
		}
	}

	hasZ := func(tracks []*db.TrackModel) bool {
		for _, tr := range tracks {
			if strings.HasPrefix(tr.Title, "Z ") {
				return true
			}
		}
		return false
	}

	unplayed, err := srv.store.Tracks.GetUnplayedTracks(ctx, userID, 40)
	if err != nil {
		t.Fatalf("GetUnplayedTracks: %v", err)
	}
	if !hasZ(unplayed) {
		t.Fatalf("GetUnplayedTracks returned only A-prefix tracks out of 40 sampled from 80 A + 40 Z")
	}

	byYear, err := srv.store.Tracks.GetTracksByYearRange(ctx, userID, 2020, 2029, 40)
	if err != nil {
		t.Fatalf("GetTracksByYearRange: %v", err)
	}
	if !hasZ(byYear) {
		t.Fatalf("GetTracksByYearRange returned only A-prefix tracks out of 40 sampled from 80 A + 40 Z")
	}

	withMoods, err := srv.store.Tracks.GetTracksWithMoods(ctx, userID, 40)
	if err != nil {
		t.Fatalf("GetTracksWithMoods: %v", err)
	}
	if !hasZ(withMoods) {
		t.Fatalf("GetTracksWithMoods returned only A-prefix tracks out of 40 sampled from 80 A + 40 Z")
	}
}
