package db

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"
)

func TestValidateSmartPlaylistLimits(t *testing.T) {
	// 1. Nesting depth > maxSmartRuleDepth (8) rejected.
	deep := SmartPlaylistRules{Match: "all"}
	cur := &deep
	for i := 0; i < maxSmartRuleDepth+1; i++ {
		cur.Groups = []SmartPlaylistRules{{Match: "all"}}
		cur = &cur.Groups[0]
	}
	if _, _, err := ValidateSmartPlaylist(&deep, "recently_added", 50); err == nil || !strings.Contains(err.Error(), "depth") {
		t.Fatalf("expected depth error, got %v", err)
	}

	// 2. Total group count > maxSmartRuleGroups (32) rejected.
	manyGroups := SmartPlaylistRules{Match: "all", Groups: make([]SmartPlaylistRules, maxSmartRuleGroups)}
	for i := range manyGroups.Groups {
		manyGroups.Groups[i] = SmartPlaylistRules{Match: "all"}
	}
	// Root + 32 children = 33 groups > 32.
	if _, _, err := ValidateSmartPlaylist(&manyGroups, "recently_added", 50); err == nil || !strings.Contains(err.Error(), "group count") {
		t.Fatalf("expected group count error, got %v", err)
	}

	// 3. Total condition count > maxSmartRuleConditions (64) rejected (even across groups).
	cond := SmartPlaylistCondition{Field: "title", Op: "contains", Value: "a"}
	manyConds := SmartPlaylistRules{
		Match:      "all",
		Conditions: make([]SmartPlaylistCondition, 33),
		Groups: []SmartPlaylistRules{
			{Match: "any", Conditions: make([]SmartPlaylistCondition, 32)},
		},
	}
	for i := range manyConds.Conditions {
		manyConds.Conditions[i] = cond
	}
	for i := range manyConds.Groups[0].Conditions {
		manyConds.Groups[0].Conditions[i] = cond
	}
	if _, _, err := ValidateSmartPlaylist(&manyConds, "recently_added", 50); err == nil || !strings.Contains(err.Error(), "condition count") {
		t.Fatalf("expected condition count error, got %v", err)
	}

	// 4. Exactly at limits (32 groups, 64 conditions) succeeds.
	atLimit := SmartPlaylistRules{
		Match:      "all",
		Conditions: make([]SmartPlaylistCondition, 32),
		Groups:     make([]SmartPlaylistRules, 31),
	}
	for i := range atLimit.Conditions {
		atLimit.Conditions[i] = cond
	}
	for i := range atLimit.Groups {
		atLimit.Groups[i] = SmartPlaylistRules{Match: "all"}
	}
	atLimit.Groups[0].Conditions = make([]SmartPlaylistCondition, 32)
	for i := range atLimit.Groups[0].Conditions {
		atLimit.Groups[0].Conditions[i] = cond
	}
	if _, _, err := ValidateSmartPlaylist(&atLimit, "recently_added", 50); err != nil {
		t.Fatalf("expected rules at limit to pass, got %v", err)
	}
}

func TestSmartPlaylistInPlaylistRespectsAllowedUsers(t *testing.T) {
	ctx := context.Background()
	dbh, store := openTestDB(t, "smart_pl_allowed")

	libID, err := store.Scanner.UpsertLibrary(ctx, "SharedLib", "/srv/shared")
	if err != nil {
		t.Fatal(err)
	}
	for _, u := range []struct{ id, name string }{
		{"u-owner", "owner"},
		{"u-allowed", "allowed"},
		{"u-other", "other"},
	} {
		if err := store.Users.CreateUser(ctx, &UserModel{ID: u.id, UserName: u.name, Password: "pw"}); err != nil {
			t.Fatal(err)
		}
		if err := store.Users.GrantLibraryAccess(ctx, u.id, libID); err != nil {
			t.Fatal(err)
		}
	}

	for _, id := range []string{"t-in", "t-out"} {
		if _, err := dbh.ExecContext(ctx, `
			INSERT INTO media_file (
				id, library_id, folder_id, path, title, artist, album, album_artist, genre, year,
				track_number, disc_number, suffix, size, duration, bit_rate, sample_rate, channels, bit_depth, lyrics
			) VALUES (?, ?, 'fld-1', ?, ?, 'Artist', 'Album', 'Artist', 'Rock', 2024, 1, 1, 'flac', 1000, 180, 900, 44100, 2, 16, '[]')`,
			id, libID, "/srv/shared/"+id+".flac", "Track "+id,
		); err != nil {
			t.Fatalf("insert track %s: %v", id, err)
		}
	}

	now := time.Now().UTC()
	pl := &PlaylistModel{
		ID:        "pl-private",
		Name:      "Private Shared",
		OwnerID:   "u-owner",
		OwnerName: "owner",
		Public:    false,
		CreatedAt: sql.NullTime{Time: now, Valid: true},
		UpdatedAt: sql.NullTime{Time: now, Valid: true},
	}
	if err := store.Playlists.CreatePlaylist(ctx, pl, []string{"t-in"}); err != nil {
		t.Fatalf("CreatePlaylist: %v", err)
	}
	if err := store.Playlists.SetAllowedUsers(ctx, pl.ID, []string{"u-allowed"}); err != nil {
		t.Fatalf("SetAllowedUsers: %v", err)
	}

	spIn := &SmartPlaylistModel{
		ID:       "sp-in",
		UserID:   "u-allowed",
		Name:     "In Shared Private",
		SortBy:   "title",
		MaxItems: 50,
		Rules: SmartPlaylistRules{
			Match:      "all",
			Conditions: []SmartPlaylistCondition{{Field: "inPlaylist", Op: "is", Value: RuleValue(pl.ID)}},
		},
	}

	// Allowed user sees t-in.
	gotAllowed, err := store.SmartPlaylists.Evaluate(ctx, "u-allowed", spIn, now)
	if err != nil {
		t.Fatalf("Evaluate u-allowed: %v", err)
	}
	if len(gotAllowed) != 1 || gotAllowed[0].ID != "t-in" {
		t.Fatalf("u-allowed inPlaylist = %d tracks, want [t-in]", len(gotAllowed))
	}

	// Unrelated user must NOT see t-in via private playlist.
	gotOther, err := store.SmartPlaylists.Evaluate(ctx, "u-other", spIn, now)
	if err != nil {
		t.Fatalf("Evaluate u-other: %v", err)
	}
	if len(gotOther) != 0 {
		t.Fatalf("u-other inPlaylist = %d tracks, want 0", len(gotOther))
	}

	// notInPlaylist for allowed user should exclude t-in and return only t-out.
	spNotIn := &SmartPlaylistModel{
		ID:       "sp-notin",
		UserID:   "u-allowed",
		Name:     "Not In Shared Private",
		SortBy:   "title",
		MaxItems: 50,
		Rules: SmartPlaylistRules{
			Match:      "all",
			Conditions: []SmartPlaylistCondition{{Field: "notInPlaylist", Op: "is", Value: RuleValue(pl.ID)}},
		},
	}
	gotNotIn, err := store.SmartPlaylists.Evaluate(ctx, "u-allowed", spNotIn, now)
	if err != nil {
		t.Fatalf("Evaluate notInPlaylist u-allowed: %v", err)
	}
	if len(gotNotIn) != 1 || gotNotIn[0].ID != "t-out" {
		t.Fatalf("u-allowed notInPlaylist = %d tracks, want [t-out]", len(gotNotIn))
	}
}

func TestSmartPlaylistMoodMatchesTagsAndSonic(t *testing.T) {
	ctx := context.Background()
	dbh, store := openTestDB(t, "smart_pl_moods")

	libID, err := store.Scanner.UpsertLibrary(ctx, "MoodLib", "/srv/moods")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Users.CreateUser(ctx, &UserModel{ID: "u1", UserName: "u1", Password: "pw"}); err != nil {
		t.Fatal(err)
	}
	if err := store.Users.GrantLibraryAccess(ctx, "u1", libID); err != nil {
		t.Fatal(err)
	}

	insertTrack := func(id, moodsJSON string) {
		t.Helper()
		if _, err := dbh.ExecContext(ctx, `
			INSERT INTO media_file (
				id, library_id, folder_id, path, title, artist, album, album_artist, genre, year,
				moods_json, track_number, disc_number, suffix, size, duration, bit_rate, sample_rate, channels, bit_depth, lyrics
			) VALUES (?, ?, 'fld', ?, ?, 'Artist', 'Album', 'Artist', 'Electronic', 2024, ?, 1, 1, 'flac', 1000, 180, 900, 44100, 2, 16, '[]')`,
			id, libID, "/srv/moods/"+id+".flac", "Track "+id, moodsJSON,
		); err != nil {
			t.Fatalf("insert track %s: %v", id, err)
		}
	}

	// t-tag: only moods_json, no sonic_embedding row
	insertTrack("t-tag", `["Chill","Late Night"]`)
	// t-sonic: empty moods_json, only sonic_embedding.mood
	insertTrack("t-sonic", `[]`)
	// t-both: has both moods_json and sonic_embedding.mood
	insertTrack("t-both", `["Superchill","Dreamy"]`)
	// t-none: neither
	insertTrack("t-none", `[]`)

	if _, err := dbh.ExecContext(ctx, `
		INSERT INTO sonic_embedding (media_file_id, embedding, dims, mood, energy, brightness, bpm) VALUES
		('t-sonic', X'00', 1, 'chill', 0.3, 0.4, 95),
		('t-both', X'00', 1, 'energetic', 0.8, 0.7, 130)
	`); err != nil {
		t.Fatalf("insert sonic_embedding: %v", err)
	}

	now := time.Now().UTC()
	evalIDs := func(op, val string) []string {
		t.Helper()
		sp := &SmartPlaylistModel{
			SortBy:   "title",
			MaxItems: 50,
			Rules: SmartPlaylistRules{
				Match:      "all",
				Conditions: []SmartPlaylistCondition{{Field: "mood", Op: op, Value: RuleValue(val)}},
			},
		}
		if _, _, err := ValidateSmartPlaylist(&sp.Rules, sp.SortBy, sp.MaxItems); err != nil {
			t.Fatalf("validate mood %s %q: %v", op, val, err)
		}
		tracks, err := store.SmartPlaylists.Evaluate(ctx, "u1", sp, now)
		if err != nil {
			t.Fatalf("eval mood %s %q: %v", op, val, err)
		}
		ids := make([]string, len(tracks))
		for i, tr := range tracks {
			ids[i] = tr.ID
		}
		return ids
	}

	assertIDs := func(name string, got, want []string) {
		t.Helper()
		if len(got) != len(want) {
			t.Fatalf("%s: got %v, want %v", name, got, want)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("%s[%d]: got %q, want %q (all=%v)", name, i, got[i], want[i], got)
			}
		}
	}

	// Exact match "chill" matches t-sonic (se.mood) and t-tag (moods_json), NOT t-both ("Superchill").
	assertIDs("is chill", evalIDs("is", "chill"), []string{"t-sonic", "t-tag"})
	// isNot chill excludes t-sonic and t-tag, keeps t-both and t-none.
	assertIDs("isNot chill", evalIDs("isNot", "chill"), []string{"t-both", "t-none"})
	// contains "chill" matches t-both ("Superchill"), t-sonic, t-tag.
	assertIDs("contains chill", evalIDs("contains", "chill"), []string{"t-both", "t-sonic", "t-tag"})
	// notContains "chill" matches only t-none.
	assertIDs("notContains chill", evalIDs("notContains", "chill"), []string{"t-none"})
	// startsWith "late" matches t-tag ("Late Night").
	assertIDs("startsWith late", evalIDs("startsWith", "late"), []string{"t-tag"})
	// endsWith "night" matches t-tag ("Late Night").
	assertIDs("endsWith night", evalIDs("endsWith", "night"), []string{"t-tag"})
	// is "" matches only tracks with no mood in either source (t-none).
	assertIDs("is empty", evalIDs("is", ""), []string{"t-none"})
	// isNot "" matches tracks with at least one mood.
	assertIDs("isNot empty", evalIDs("isNot", ""), []string{"t-both", "t-sonic", "t-tag"})
}

func TestSmartPlaylistBetweenOperatorMaxPerArtistAndExtraSorts(t *testing.T) {
	ctx := context.Background()
	dbh, store := openTestDB(t, "smart_pl_x22")

	libID, err := store.Scanner.UpsertLibrary(ctx, "X22Lib", "/srv/x22")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Users.CreateUser(ctx, &UserModel{ID: "u1", UserName: "u1", Password: "pw"}); err != nil {
		t.Fatal(err)
	}
	if err := store.Users.GrantLibraryAccess(ctx, "u1", libID); err != nil {
		t.Fatal(err)
	}

	type seedTrack struct {
		id, artist, artistID, album string
		year, bpm, bitrate          int
		duration                    float64
		energy, brightness          float64
		playCount, rating           int
	}
	seeds := []seedTrack{
		{"t1", "Alpha", "art-a", "A1", 1991, 122, 320, 190, 0.20, 0.90, 10, 5},
		{"t2", "Alpha", "art-a", "A2", 1995, 130, 1000, 240, 0.50, 0.60, 8, 4},
		{"t3", "Alpha", "art-a", "A3", 1999, 138, 192, 290, 0.90, 0.20, 6, 3},
		{"t4", "Beta", "art-b", "B1", 1988, 110, 256, 150, 0.40, 0.80, 1, 2},
		{"t5", "Beta", "art-b", "B2", 2005, 145, 1411, 350, 0.70, 0.50, 0, 5},
		{"t6", "Gamma", "art-c", "C1", 1996, 128, 640, 210, 0.60, 0.30, 2, 1},
	}
	for _, a := range []struct{ id, name string }{
		{"art-a", "Alpha"},
		{"art-b", "Beta"},
		{"art-c", "Gamma"},
	} {
		if _, err := dbh.ExecContext(ctx, `INSERT INTO artist (id, name) VALUES (?, ?)`, a.id, a.name); err != nil {
			t.Fatalf("insert artist %s: %v", a.id, err)
		}
	}

	now := time.Now().UTC()
	for i, s := range seeds {
		if _, err := dbh.ExecContext(ctx, `
			INSERT INTO media_file (
				id, library_id, folder_id, path, title, artist, artist_id, album, album_artist, genre, year,
				bpm, track_number, disc_number, suffix, size, duration, bit_rate, sample_rate, channels, bit_depth, lyrics, created_at
			) VALUES (?, ?, 'fld', ?, ?, ?, ?, ?, ?, 'Rock', ?, ?, 1, 1, 'flac', 1000, ?, ?, 44100, 2, 16, '[]', ?)`,
			s.id, libID, "/srv/x22/"+s.id+".flac", "Track "+s.id, s.artist, s.artistID, s.album, s.artist,
			s.year, s.bpm, s.duration, s.bitrate, now.Add(-time.Duration(i)*time.Hour),
		); err != nil {
			t.Fatalf("insert track %s: %v", s.id, err)
		}
		if _, err := dbh.ExecContext(ctx, `
			INSERT INTO sonic_embedding (media_file_id, embedding, dims, mood, energy, brightness, bpm)
			VALUES (?, X'00', 1, 'rock', ?, ?, ?)`,
			s.id, s.energy, s.brightness, s.bpm,
		); err != nil {
			t.Fatalf("insert sonic %s: %v", s.id, err)
		}
		if err := store.Interactions.SetTrackStats(ctx, "u1", s.id, &TrackStatsModel{
			PlayCount: s.playCount,
			Rating:    s.rating,
		}); err != nil {
			t.Fatalf("set stats %s: %v", s.id, err)
		}
	}

	evalIDs := func(sp *SmartPlaylistModel) []string {
		t.Helper()
		if _, _, err := ValidateSmartPlaylist(&sp.Rules, sp.SortBy, sp.MaxItems); err != nil {
			t.Fatalf("ValidateSmartPlaylist: %v", err)
		}
		tracks, err := store.SmartPlaylists.Evaluate(ctx, "u1", sp, now)
		if err != nil {
			t.Fatalf("Evaluate: %v", err)
		}
		ids := make([]string, len(tracks))
		for i, tr := range tracks {
			ids[i] = tr.ID
		}
		return ids
	}

	assertIDs := func(name string, got, want []string) {
		t.Helper()
		if len(got) != len(want) {
			t.Fatalf("%s: got %v, want %v", name, got, want)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("%s[%d]: got %q, want %q (all=%v)", name, i, got[i], want[i], got)
			}
		}
	}

	// 1. between operator on year, bpm, duration (JSON array, ".." and "," formats).
	assertIDs("year between [1990, 1999]", evalIDs(&SmartPlaylistModel{
		SortBy:   "year_asc",
		MaxItems: 50,
		Rules: SmartPlaylistRules{
			Match:      "all",
			Conditions: []SmartPlaylistCondition{{Field: "year", Op: "between", Value: "[1990, 1999]"}},
		},
	}), []string{"t1", "t2", "t6", "t3"})

	assertIDs("bpm between 120..140 & duration between 180,250", evalIDs(&SmartPlaylistModel{
		SortBy:   "bpm_asc",
		MaxItems: 50,
		Rules: SmartPlaylistRules{
			Match: "all",
			Conditions: []SmartPlaylistCondition{
				{Field: "bpm", Op: "between", Value: "120..140"},
				{Field: "duration", Op: "between", Value: "180,250"},
			},
		},
	}), []string{"t1", "t6", "t2"})

	// Invalid between range (min > max) is rejected.
	badRange := SmartPlaylistRules{
		Match:      "all",
		Conditions: []SmartPlaylistCondition{{Field: "year", Op: "between", Value: "[2000, 1990]"}},
	}
	if _, _, err := ValidateSmartPlaylist(&badRange, "title", 50); err == nil {
		t.Fatalf("expected error for inverted between range [2000, 1990]")
	}

	// 2. maxPerArtist cap: sorted by most_played, Alpha has t1(10), t2(8), t3(6), then Gamma t6(2), Beta t4(1), t5(0).
	// With maxPerArtist=1 and maxItems=3, must return [t1, t6, t4] (NOT [t1] after slicing top 3).
	spCapped := &SmartPlaylistModel{
		ID:           "sp-capped",
		UserID:       "u1",
		Name:         "Capped",
		SortBy:       "most_played",
		MaxItems:     3,
		MaxPerArtist: 1,
		Rules:        SmartPlaylistRules{Match: "all", Conditions: []SmartPlaylistCondition{}},
	}
	if err := store.SmartPlaylists.Create(ctx, spCapped); err != nil {
		t.Fatalf("Create sp-capped: %v", err)
	}
	loaded, err := store.SmartPlaylists.Get(ctx, "sp-capped")
	if err != nil || loaded == nil {
		t.Fatalf("Get sp-capped: %v", err)
	}
	if loaded.MaxPerArtist != 1 || loaded.Rules.MaxPerArtist != 1 {
		t.Fatalf("loaded MaxPerArtist = %d / %d, want 1", loaded.MaxPerArtist, loaded.Rules.MaxPerArtist)
	}
	assertIDs("maxPerArtist=1 Evaluate", evalIDs(loaded), []string{"t1", "t6", "t4"})

	summary, err := store.SmartPlaylists.EvaluateSummary(ctx, "u1", loaded, now)
	if err != nil {
		t.Fatalf("EvaluateSummary: %v", err)
	}
	if summary.SongCount != 3 || summary.FirstTrackID != "t1" {
		t.Fatalf("EvaluateSummary = %+v, want count=3 first=t1", summary)
	}

	totalCount, sample, err := store.SmartPlaylists.EvaluatePreview(ctx, "u1", loaded, 2, now)
	if err != nil {
		t.Fatalf("EvaluatePreview: %v", err)
	}
	if totalCount != 3 || len(sample) != 2 || sample[0].ID != "t1" || sample[1].ID != "t6" {
		t.Fatalf("EvaluatePreview = count:%d sample:%+v, want count=3 sample=[t1, t6]", totalCount, sample)
	}

	// 3. Extra sort options.
	assertIDs("least_played", evalIDs(&SmartPlaylistModel{SortBy: "least_played", MaxItems: 3}), []string{"t5", "t4", "t6"})
	assertIDs("rating_desc", evalIDs(&SmartPlaylistModel{SortBy: "rating_desc", MaxItems: 3}), []string{"t1", "t5", "t2"})
	assertIDs("rating_asc", evalIDs(&SmartPlaylistModel{SortBy: "rating_asc", MaxItems: 3}), []string{"t6", "t4", "t3"})
	assertIDs("energy_asc", evalIDs(&SmartPlaylistModel{SortBy: "energy_asc", MaxItems: 3}), []string{"t1", "t4", "t2"})
	assertIDs("brightness_desc", evalIDs(&SmartPlaylistModel{SortBy: "brightness_desc", MaxItems: 3}), []string{"t1", "t4", "t2"})
	assertIDs("brightness_asc", evalIDs(&SmartPlaylistModel{SortBy: "brightness_asc", MaxItems: 3}), []string{"t3", "t6", "t5"})
	assertIDs("bitrate_desc", evalIDs(&SmartPlaylistModel{SortBy: "bitrate_desc", MaxItems: 3}), []string{"t5", "t2", "t6"})
	assertIDs("bitrate_asc", evalIDs(&SmartPlaylistModel{SortBy: "bitrate_asc", MaxItems: 3}), []string{"t3", "t4", "t1"})
	assertIDs("album", evalIDs(&SmartPlaylistModel{SortBy: "album", MaxItems: 3}), []string{"t1", "t2", "t3"})
}
