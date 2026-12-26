package db_test

import (
	"context"
	"database/sql"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"github.com/pulsar-dt/onzoku/internal/db"
	"github.com/pulsar-dt/onzoku/internal/db/sqlite"
)

func TestTrackListQueriesOmitLyricsAndGetTrackLyricsReturnsIt(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "lyrics_omit.db")

	writeDB, readDB, err := sqlite.OpenPools(dbPath)
	if err != nil {
		t.Fatalf("OpenPools: %v", err)
	}
	if err := sqlite.Apply(writeDB, slog.Default()); err != nil {
		t.Fatalf("Apply migrations: %v", err)
	}
	store, err := db.NewStoreWithReadPool(writeDB, readDB)
	if err != nil {
		t.Fatalf("NewStoreWithReadPool: %v", err)
	}
	defer func() { _ = store.Close() }()

	if err := store.Users.CreateUser(ctx, &db.UserModel{
		ID:       "u-allowed",
		UserName: "allowed",
		Name:     "Allowed User",
		Password: "pw",
	}); err != nil {
		t.Fatalf("CreateUser allowed: %v", err)
	}
	if err := store.Users.CreateUser(ctx, &db.UserModel{
		ID:       "u-denied",
		UserName: "denied",
		Name:     "Denied User",
		Password: "pw",
	}); err != nil {
		t.Fatalf("CreateUser denied: %v", err)
	}

	libID, err := store.Scanner.UpsertLibrary(ctx, "Lib1", filepath.Join(t.TempDir(), "lib1"))
	if err != nil {
		t.Fatalf("UpsertLibrary: %v", err)
	}
	if err := store.Users.SetUserLibraryAccess(ctx, "u-allowed", []int{libID}); err != nil {
		t.Fatalf("SetUserLibraryAccess: %v", err)
	}
	if err := store.Scanner.UpsertArtist(ctx, "art-1", "Lyric Artist", "Lyric Artist"); err != nil {
		t.Fatalf("UpsertArtist: %v", err)
	}
	if err := store.Scanner.CreateAlbum(ctx, "alb-1", libID, "Lyric Album", "Lyric Album"); err != nil {
		t.Fatalf("CreateAlbum: %v", err)
	}

	wantLyrics := `[{"source":"embedded","text":"[00:01.00] First line\n[00:05.00] Second line"}]`
	now := sql.NullTime{Time: time.Now().UTC(), Valid: true}
	tr := &db.TrackModel{
		ID:        "tr-lyrics-1",
		LibraryID: sql.NullInt64{Int64: int64(libID), Valid: true},
		FolderID:  "folder-1",
		Path:      "/lib1/album1/track1.flac",
		Size:      12345,
		Suffix:    "flac",
		Duration:  180,
		Title:     "Lyric Song",
		Album:     "Lyric Album",
		AlbumID:   sql.NullString{String: "alb-1", Valid: true},
		Artist:    "Lyric Artist",
		ArtistID:  sql.NullString{String: "art-1", Valid: true},
		Genre:     "Rock",
		Lyrics:    []byte(wantLyrics),
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := store.Tracks.CreateTrack(ctx, tr); err != nil {
		t.Fatalf("CreateTrack: %v", err)
	}

	pl := &db.PlaylistModel{
		ID:        "pl-1",
		Name:      "Test Playlist",
		OwnerID:   "u-allowed",
		Public:    true,
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := store.Playlists.CreatePlaylist(ctx, pl, []string{tr.ID}); err != nil {
		t.Fatalf("CreatePlaylist: %v", err)
	}

	assertEmptyLyrics := func(label string, got *db.TrackModel) {
		t.Helper()
		if got == nil {
			t.Fatalf("%s: got nil track", label)
		}
		if len(got.Lyrics) != 0 {
			t.Fatalf("%s: expected omitted Lyrics (len 0), got %q", label, string(got.Lyrics))
		}
	}

	gotTrack, err := store.Tracks.GetTrack(ctx, "u-allowed", tr.ID)
	if err != nil {
		t.Fatalf("GetTrack: %v", err)
	}
	assertEmptyLyrics("GetTrack", gotTrack)

	albumTracks, err := store.Tracks.GetTracksByAlbum(ctx, "u-allowed", "alb-1")
	if err != nil || len(albumTracks) != 1 {
		t.Fatalf("GetTracksByAlbum: err=%v len=%d", err, len(albumTracks))
	}
	assertEmptyLyrics("GetTracksByAlbum", albumTracks[0])

	byIDs, err := store.Tracks.GetTracksByIDs(ctx, "u-allowed", []string{tr.ID})
	if err != nil || len(byIDs) != 1 {
		t.Fatalf("GetTracksByIDs: err=%v len=%d", err, len(byIDs))
	}
	assertEmptyLyrics("GetTracksByIDs", byIDs[tr.ID])

	byArtistTitle, err := store.Tracks.GetTracksByArtistTitle(ctx, "u-allowed", "Lyric Artist", "Lyric Song")
	if err != nil || len(byArtistTitle) != 1 {
		t.Fatalf("GetTracksByArtistTitle: err=%v len=%d", err, len(byArtistTitle))
	}
	assertEmptyLyrics("GetTracksByArtistTitle", byArtistTitle[0])

	plTracks, err := store.Playlists.GetPlaylistTracks(ctx, "u-allowed", "pl-1")
	if err != nil || len(plTracks) != 1 {
		t.Fatalf("GetPlaylistTracks: err=%v len=%d", err, len(plTracks))
	}
	assertEmptyLyrics("GetPlaylistTracks", plTracks[0])

	// Targeted GetTrackLyrics returns the stored blob for an authorized user.
	raw, err := store.Tracks.GetTrackLyrics(ctx, "u-allowed", tr.ID)
	if err != nil {
		t.Fatalf("GetTrackLyrics allowed: %v", err)
	}
	if string(raw) != wantLyrics {
		t.Fatalf("GetTrackLyrics allowed = %q, want %q", string(raw), wantLyrics)
	}

	// Unauthorized user (no access to libID) gets nil, nil.
	deniedRaw, err := store.Tracks.GetTrackLyrics(ctx, "u-denied", tr.ID)
	if err != nil {
		t.Fatalf("GetTrackLyrics denied: %v", err)
	}
	if len(deniedRaw) != 0 {
		t.Fatalf("GetTrackLyrics denied = %q, want empty", string(deniedRaw))
	}

	// Missing track returns nil, nil.
	missingRaw, err := store.Tracks.GetTrackLyrics(ctx, "u-allowed", "no-such-track")
	if err != nil {
		t.Fatalf("GetTrackLyrics missing: %v", err)
	}
	if len(missingRaw) != 0 {
		t.Fatalf("GetTrackLyrics missing = %q, want empty", string(missingRaw))
	}
}
