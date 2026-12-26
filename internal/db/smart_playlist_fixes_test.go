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
