package db

import (
	"context"
	"database/sql"
	"io"
	"log/slog"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	dbsqlite "github.com/pulsar-dt/onzoku/internal/db/sqlite"
)

func openTestDB(t *testing.T, name string) (*sql.DB, *Store) {
	t.Helper()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	dbh, err := dbsqlite.Open(filepath.Join(t.TempDir(), name+".db"))
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = dbh.Close() })
	if err := dbsqlite.Apply(dbh, log); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	store, err := NewStore(dbh)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	return dbh, store
}

func TestSearchByTypeForUserSQLFilteringAndOffset(t *testing.T) {
	ctx := context.Background()
	dbh, store := openTestDB(t, "search_user")

	libA, err := store.Scanner.UpsertLibrary(ctx, "LibA", "/srv/music-a")
	if err != nil {
		t.Fatal(err)
	}
	libB, err := store.Scanner.UpsertLibrary(ctx, "LibB", "/srv/music-b")
	if err != nil {
		t.Fatal(err)
	}

	if err := store.Users.CreateUser(ctx, &UserModel{ID: "u-a", UserName: "alice", Password: "pw"}); err != nil {
		t.Fatal(err)
	}
	if err := store.Users.GrantLibraryAccess(ctx, "u-a", libA); err != nil {
		t.Fatal(err)
	}
	if err := store.Users.CreateUser(ctx, &UserModel{ID: "u-both", UserName: "bob", Password: "pw"}); err != nil {
		t.Fatal(err)
	}
	if err := store.Users.GrantLibraryAccess(ctx, "u-both", libA); err != nil {
		t.Fatal(err)
	}
	if err := store.Users.GrantLibraryAccess(ctx, "u-both", libB); err != nil {
		t.Fatal(err)
	}

	seed := func(id string, lib int, title, artist string) {
		t.Helper()
		_, err := dbh.ExecContext(ctx, `
			INSERT INTO media_file (
				id, library_id, folder_id, path, title, artist, album, album_artist, genre, year,
				track_number, disc_number, suffix, size, duration, bit_rate, sample_rate, channels, bit_depth, lyrics
			) VALUES (?, ?, ?, ?, ?, ?, 'SharedAlbum', ?, 'Electronic', 2024, 1, 1, 'flac', 1000, 180, 900, 44100, 2, 16, '[]')`,
			id, lib, "fld-1", "/srv/music/"+id+".flac", title, artist, artist,
		)
		if err != nil {
			t.Fatalf("insert track %s: %v", id, err)
		}
	}

	// LibB tracks come first alphabetically by title/artist, LibA tracks follow.
	// Without SQL-level filtering before LIMIT, a limit=2 query for u-a would get short/empty pages.
	seed("b-1", libB, "Alpha Resonance", "Zeta")
	seed("b-2", libB, "Beta Resonance", "Zeta")
	seed("b-3", libB, "Gamma Resonance", "Zeta")
	seed("a-1", libA, "Delta Resonance", "Zeta")
	seed("a-2", libA, "Epsilon Resonance", "Zeta")
	seed("a-3", libA, "あいうえお 特別響鳴", "Kikuo")

	// 1. FTS tier: u-a gets full page of 2 from libA, then 1 at offset 2.
	page1, err := store.Search.SearchByTypeForUser(ctx, "Resonance", "track", "u-a", 0, 2, 0)
	if err != nil {
		t.Fatalf("SearchByTypeForUser FTS page1: %v", err)
	}
	if len(page1) != 2 || page1[0] != "a-1" || page1[1] != "a-2" {
		t.Fatalf("FTS page1 = %v, want [a-1 a-2]", page1)
	}
	page2, err := store.Search.SearchByTypeForUser(ctx, "Resonance", "track", "u-a", 0, 2, 2)
	if err != nil {
		t.Fatalf("SearchByTypeForUser FTS page2: %v", err)
	}
	if len(page2) != 0 {
		t.Fatalf("FTS page2 = %v, want empty", page2)
	}

	// 2. musicFolderId restriction for user with access to both libraries.
	libBOnly, err := store.Search.SearchByTypeForUser(ctx, "Resonance", "track", "u-both", libB, 10, 0)
	if err != nil {
		t.Fatalf("SearchByTypeForUser libBOnly: %v", err)
	}
	if len(libBOnly) != 3 {
		t.Fatalf("libBOnly count = %d (%v), want 3", len(libBOnly), libBOnly)
	}

	// 3. Substring LIKE tier (mid-word CJK substring): only a-3 is visible to u-a.
	subRes, err := store.Search.SearchByTypeForUser(ctx, "別響", "track", "u-a", 0, 10, 0)
	if err != nil {
		t.Fatalf("SearchByTypeForUser substring: %v", err)
	}
	if len(subRes) != 1 || subRes[0] != "a-3" {
		t.Fatalf("substring = %v, want [a-3]", subRes)
	}

	// 4. Fuzzy tier (typo "Resonace"): u-a gets full page of 2 from libA, never libB.
	fuzzyRes, err := store.Search.SearchByTypeForUser(ctx, "Resonace", "track", "u-a", 0, 2, 0)
	if err != nil {
		t.Fatalf("SearchByTypeForUser fuzzy: %v", err)
	}
	if len(fuzzyRes) != 2 {
		t.Fatalf("fuzzy u-a = %v, want 2 tracks from libA", fuzzyRes)
	}
	for _, id := range fuzzyRes {
		if id != "a-1" && id != "a-2" {
			t.Fatalf("fuzzy leaked unauthorized track %q", id)
		}
	}

	// 5. High offset > 10000 is not silently clamped.
	pastEnd, err := store.Search.SearchByTypeForUser(ctx, "Resonance", "track", "u-both", 0, 10, 15000)
	if err != nil {
		t.Fatalf("SearchByTypeForUser high offset: %v", err)
	}
	if len(pastEnd) != 0 {
		t.Fatalf("expected empty slice at offset=15000, got %v", pastEnd)
	}
}

func TestRelativeTrackPathAndToAPICompat(t *testing.T) {
	if got := RelativeTrackPath("/srv/music/", "/srv/music/Artist/Album/01 Track.flac"); got != "Artist/Album/01 Track.flac" {
		t.Fatalf("RelativeTrackPath = %q, want Artist/Album/01 Track.flac", got)
	}
	if got := RelativeTrackPath("/srv/music", "/other/host/secret/02 Track.mp3"); got != "02 Track.mp3" {
		t.Fatalf("non-contained RelativeTrackPath = %q, want base name only (no host dir leak)", got)
	}

	cases := []struct {
		suffix string
		wantCT string
	}{
		{"mp3", "audio/mpeg"},
		{"m4a", "audio/mp4"},
		{"mp4", "audio/mp4"},
		{"flac", "audio/flac"},
		{"ogg", "audio/ogg"},
		{"opus", "audio/ogg"},
		{"wav", "audio/wav"},
	}
	for _, tc := range cases {
		tm := &TrackModel{
			ID:          "t-1",
			FolderID:    "/srv/music/Artist/Album",
			LibraryPath: "/srv/music",
			Path:        "/srv/music/Artist/Album/song." + tc.suffix,
			Suffix:      tc.suffix,
		}
		child := tm.ToAPI()
		if child.Parent != tm.FolderID {
			t.Fatalf("ToAPI().Parent = %q, want FolderID %q", child.Parent, tm.FolderID)
		}
		if child.Path != "Artist/Album/song."+tc.suffix {
			t.Fatalf("ToAPI().Path = %q, want relative path", child.Path)
		}
		if child.ContentType != tc.wantCT {
			t.Fatalf("ContentType(%q) = %q, want %q", tc.suffix, child.ContentType, tc.wantCT)
		}
	}
}

func TestSmartPlaylistRicherRulesNestedGroupsAndPreview(t *testing.T) {
	ctx := context.Background()
	dbh, store := openTestDB(t, "smart_rich")

	libA, err := store.Scanner.UpsertLibrary(ctx, "HiRes", "/music/hires")
	if err != nil {
		t.Fatal(err)
	}
	libB, err := store.Scanner.UpsertLibrary(ctx, "LoFi", "/music/lofi")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Users.CreateUser(ctx, &UserModel{ID: "u1", UserName: "u1", Password: "pw"}); err != nil {
		t.Fatal(err)
	}
	if err := store.Users.GrantLibraryAccess(ctx, "u1", libA); err != nil {
		t.Fatal(err)
	}
	if err := store.Users.GrantLibraryAccess(ctx, "u1", libB); err != nil {
		t.Fatal(err)
	}

	insertTrack := func(id string, lib int, suffix string, dur float64, sr, bd, bpm int, label, explicit, lyrics string) {
		t.Helper()
		_, err := dbh.ExecContext(ctx, `
			INSERT INTO media_file (
				id, library_id, folder_id, path, title, artist, album, album_artist, genre, year,
				label, explicit_status, bpm, track_number, disc_number, suffix, size, duration, bit_rate,
				sample_rate, channels, bit_depth, lyrics
			) VALUES (?, ?, 'fld', ?, ?, 'Various', 'Comp', 'Various', 'Techno', 2024, ?, ?, ?, 1, 1, ?, 1000, ?, 1000, ?, 2, ?, ?)`,
			id, lib, "/music/"+id+"."+suffix, "Track "+id, label, explicit, bpm, suffix, dur, sr, bd, lyrics,
		)
		if err != nil {
			t.Fatalf("insert track %s: %v", id, err)
		}
	}

	insertTrack("t-hi", libA, "flac", 240, 96000, 24, 0, "Warp Records", "explicit", `[{"text":"hello"}]`)
	insertTrack("t-mid", libA, "alac", 180, 44100, 16, 128, "Ninja Tune", "clean", `[]`)
	insertTrack("t-mp3", libB, "mp3", 150, 44100, 0, 130, "Sub Pop", "clean", `[{"text":"yo"}]`)

	// Insert sonic embeddings for t-hi (bpm 136, energy 0.85, brightness 0.65, mood euphoric)
	// and t-mid (se.bpm 0 -> falls back to t.bpm=128; energy 0.35, mood melancholic).
	_, err = dbh.ExecContext(ctx, `
		INSERT INTO sonic_embedding (media_file_id, embedding, dims, mood, energy, brightness, bpm) VALUES
		('t-hi', X'00', 1, 'euphoric', 0.85, 0.65, 136),
		('t-mid', X'00', 1, 'melancholic', 0.35, 0.30, 0),
		('t-mp3', X'00', 1, 'energetic', 0.78, 0.80, 132)
	`)
	if err != nil {
		t.Fatalf("insert sonic_embedding: %v", err)
	}

	// Regular playlist containing t-mid so we can test inPlaylist / notInPlaylist.
	if err := store.Playlists.CreatePlaylist(ctx, &PlaylistModel{
		ID: "pl-fav", OwnerID: "u1", Name: "Favs", Public: false,
	}, []string{"t-mid"}); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC()
	checkEval := func(name string, sp *SmartPlaylistModel, wantIDs ...string) {
		t.Helper()
		if _, _, err := ValidateSmartPlaylist(&sp.Rules, sp.SortBy, sp.MaxItems); err != nil {
			t.Fatalf("%s ValidateSmartPlaylist: %v", name, err)
		}
		got, err := store.SmartPlaylists.Evaluate(ctx, "u1", sp, now)
		if err != nil {
			t.Fatalf("%s Evaluate: %v", name, err)
		}
		if len(got) != len(wantIDs) {
			gotIDs := make([]string, len(got))
			for i, tr := range got {
				gotIDs[i] = tr.ID
			}
			t.Fatalf("%s got %v, want %v", name, gotIDs, wantIDs)
		}
		for i, want := range wantIDs {
			if got[i].ID != want {
				t.Fatalf("%s[%d] = %q, want %q", name, i, got[i].ID, want)
			}
		}
	}

	// 1. Sonic rules + lossless + hasLyrics + libraryId + label startsWith/notContains.
	checkEval("sonic+hiRes", &SmartPlaylistModel{
		Rules: SmartPlaylistRules{
			Match: "all",
			Conditions: []SmartPlaylistCondition{
				{Field: "bpm", Op: "gt", Value: "135"},
				{Field: "energy", Op: "gte", Value: "0.8"},
				{Field: "brightness", Op: "gte", Value: "0.6"},
				{Field: "mood", Op: "is", Value: "euphoric"},
				{Field: "sampleRate", Op: "gte", Value: "96000"},
				{Field: "bitDepth", Op: "gte", Value: "24"},
				{Field: "lossless", Op: "is", Value: "true"},
				{Field: "hasLyrics", Op: "is", Value: "true"},
				{Field: "libraryId", Op: "is", Value: RuleValue(strconv.Itoa(libA))},
				{Field: "label", Op: "startsWith", Value: "Warp"},
				{Field: "explicitStatus", Op: "is", Value: "explicit"},
			},
		},
		SortBy: "bpm_desc",
	}, "t-hi")

	// 2. Fallback BPM from t.bpm when se.bpm=0, plus notContains, endsWith, duration, inPlaylist/notInPlaylist.
	checkEval("inPlaylist", &SmartPlaylistModel{
		Rules: SmartPlaylistRules{
			Match: "all",
			Conditions: []SmartPlaylistCondition{
				{Field: "bpm", Op: "gte", Value: "125"},
				{Field: "bpm", Op: "lte", Value: "130"},
				{Field: "inPlaylist", Op: "is", Value: "pl-fav"},
				{Field: "label", Op: "endsWith", Value: "Tune"},
			},
		},
	}, "t-mid")

	checkEval("notInPlaylist+notContains", &SmartPlaylistModel{
		Rules: SmartPlaylistRules{
			Match: "all",
			Conditions: []SmartPlaylistCondition{
				{Field: "notInPlaylist", Op: "is", Value: "pl-fav"},
				{Field: "label", Op: "notContains", Value: "Warp"},
				{Field: "duration", Op: "lt", Value: "200"},
			},
		},
	}, "t-mp3")

	// 3. Nested AND / OR rule groups: (lossless == true AND (mood == euphoric OR energy < 0.4)).
	checkEval("nestedGroups", &SmartPlaylistModel{
		Rules: SmartPlaylistRules{
			Match: "all",
			Conditions: []SmartPlaylistCondition{
				{Field: "lossless", Op: "is", Value: "true"},
			},
			Groups: []SmartPlaylistRules{
				{
					Match: "any",
					Conditions: []SmartPlaylistCondition{
						{Field: "mood", Op: "is", Value: "euphoric"},
						{Field: "energy", Op: "lt", Value: "0.4"},
					},
				},
			},
		},
		SortBy: "duration_asc",
	}, "t-mid", "t-hi")

	// 4. Preview evaluates totalCount & sampleTracks without saving.
	totalCount, sample, err := store.SmartPlaylists.EvaluatePreview(ctx, "u1", &SmartPlaylistModel{
		Rules: SmartPlaylistRules{
			Match:      "all",
			Conditions: []SmartPlaylistCondition{{Field: "genre", Op: "is", Value: "Techno"}},
		},
		SortBy:   "duration_desc",
		MaxItems: 10,
	}, 2, now)
	if err != nil {
		t.Fatalf("EvaluatePreview: %v", err)
	}
	if totalCount != 3 || len(sample) != 2 || sample[0].ID != "t-hi" || sample[1].ID != "t-mid" {
		t.Fatalf("EvaluatePreview = count:%d sample:%+v, want count=3 sample=[t-hi, t-mid]", totalCount, sample)
	}
}
