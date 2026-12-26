package db

import (
	"context"
	"database/sql"
	"testing"
	"time"
)

func TestRound2Audit_AlbumDiscSubtitles(t *testing.T) {
	ctx := context.Background()
	store, writeDB, _ := openSplitTestStore(t)

	libID, err := store.Scanner.UpsertLibrary(ctx, "Main", "/music")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Scanner.UpsertArtist(ctx, "ar1", "Artist", "Artist"); err != nil {
		t.Fatal(err)
	}
	if err := store.Scanner.CreateAlbum(ctx, "al1", libID, "Double Album", "Artist"); err != nil {
		t.Fatal(err)
	}

	tracks := []struct {
		id       string
		disc     int
		subtitle string
	}{
		{"t1", 1, "Side A"},
		{"t2", 1, "Side A"},
		{"t3", 1, "Alt A"},
		{"t4", 2, "Side B"},
	}
	for _, tc := range tracks {
		if _, err := writeDB.ExecContext(ctx,
			`INSERT INTO media_file (id, library_id, path, title, artist, artist_id, album, album_id, disc_number, disc_subtitle)
			 VALUES (?, ?, ?, ?, 'Artist', 'ar1', 'Double Album', 'al1', ?, ?)`,
			tc.id, libID, "/music/"+tc.id+".flac", tc.id, tc.disc, tc.subtitle,
		); err != nil {
			t.Fatalf("insert %s: %v", tc.id, err)
		}
	}

	allRows, err := store.Scanner.AlbumDiscSubtitles(ctx)
	if err != nil {
		t.Fatalf("AlbumDiscSubtitles: %v", err)
	}
	if len(allRows) != 3 {
		t.Fatalf("AlbumDiscSubtitles len = %d, want 3 (%+v)", len(allRows), allRows)
	}
	if allRows[0] != (AlbumDiscValue{AlbumID: "al1", DiscNumber: 1, Value: "Side A"}) {
		t.Fatalf("first mode = %+v, want Side A for disc 1", allRows[0])
	}
	if allRows[2] != (AlbumDiscValue{AlbumID: "al1", DiscNumber: 2, Value: "Side B"}) {
		t.Fatalf("disc 2 mode = %+v, want Side B for disc 2", allRows[2])
	}

	oneRows, err := store.Scanner.AlbumDiscSubtitlesForAlbum(ctx, "al1")
	if err != nil {
		t.Fatalf("AlbumDiscSubtitlesForAlbum: %v", err)
	}
	if len(oneRows) != 3 || oneRows[0].Value != "Side A" || oneRows[2].Value != "Side B" {
		t.Fatalf("AlbumDiscSubtitlesForAlbum unexpected: %+v", oneRows)
	}
}

func TestRound2Audit_MediaEmbedArtPathsIncludesDiscArt(t *testing.T) {
	ctx := context.Background()
	store, writeDB, _ := openSplitTestStore(t)

	libID, err := store.Scanner.UpsertLibrary(ctx, "Main", "/music")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Scanner.UpsertArtist(ctx, "ar1", "Artist", "Artist"); err != nil {
		t.Fatal(err)
	}
	if err := store.Scanner.CreateAlbum(ctx, "al1", libID, "Album", "Artist"); err != nil {
		t.Fatal(err)
	}
	if _, err := writeDB.ExecContext(ctx,
		`INSERT INTO media_file (id, library_id, path, title, artist, artist_id, album, album_id, embed_art_path, disc_art_path)
		 VALUES ('t1', ?, '/music/t1.flac', 'T1', 'Artist', 'ar1', 'Album', 'al1', '/data/art/t1.jpg', '/data/art/t1-disc.jpg')`,
		libID,
	); err != nil {
		t.Fatal(err)
	}

	paths, err := store.Scanner.MediaEmbedArtPaths(ctx)
	if err != nil {
		t.Fatalf("MediaEmbedArtPaths: %v", err)
	}
	if !paths["/data/art/t1.jpg"] {
		t.Fatalf("missing embed_art_path in %+v", paths)
	}
	if !paths["/data/art/t1-disc.jpg"] {
		t.Fatalf("missing disc_art_path in %+v", paths)
	}
}

func TestRound2Audit_ScannerRepoCopyGetFileMtime(t *testing.T) {
	ctx := context.Background()
	store, _, _ := openSplitTestStore(t)

	const path = "/music/song.flac"
	const wantMtime = int64(1700000123)
	if err := store.Scanner.UpsertScanFile(ctx, ScanFileRow{
		Path:  path,
		Type:  "audio",
		Mtime: wantMtime,
		Size:  4096,
	}); err != nil {
		t.Fatal(err)
	}

	var got int64
	if err := store.ExecTx(ctx, func(ts *Store) error {
		var err error
		got, err = ts.Scanner.GetFileMtime(ctx, path)
		return err
	}); err != nil {
		t.Fatalf("ExecTx GetFileMtime: %v", err)
	}
	if got != wantMtime {
		t.Fatalf("GetFileMtime = %d, want %d", got, wantMtime)
	}
}

func TestRound2Audit_DeleteScanFilesByPrefixSeparator(t *testing.T) {
	ctx := context.Background()
	store, _, _ := openSplitTestStore(t)

	rows := []ScanFileRow{
		{Path: "/music/a.flac", Type: "audio", Mtime: 1, Size: 10},
		{Path: "/music/sub/b.flac", Type: "audio", Mtime: 1, Size: 10},
		{Path: "/music2/c.flac", Type: "audio", Mtime: 1, Size: 10},
	}
	for _, r := range rows {
		if err := store.Scanner.UpsertScanFile(ctx, r); err != nil {
			t.Fatal(err)
		}
	}

	deleted, err := store.Scanner.DeleteScanFilesByPrefix(ctx, "/music")
	if err != nil {
		t.Fatalf("DeleteScanFilesByPrefix: %v", err)
	}
	if deleted != 2 {
		t.Fatalf("deleted = %d, want 2", deleted)
	}

	remaining, err := store.Scanner.ListScanFiles(ctx)
	if err != nil {
		t.Fatalf("ListScanFiles: %v", err)
	}
	if len(remaining) != 1 || remaining[0].Path != "/music2/c.flac" {
		t.Fatalf("remaining = %+v, want only /music2/c.flac", remaining)
	}
}

func TestRound2Audit_ResumeScan(t *testing.T) {
	ctx := context.Background()
	store, _, _ := openSplitTestStore(t)

	libID, err := store.Scanner.UpsertLibrary(ctx, "Main", "/music")
	if err != nil {
		t.Fatal(err)
	}
	scanID, err := store.Scanner.InsertScanRow(ctx, time.Now(), libID)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Scanner.PauseScan(ctx, scanID); err != nil {
		t.Fatalf("PauseScan: %v", err)
	}
	rec, err := store.Scanner.GetScanRow(ctx, scanID)
	if err != nil || rec.Status != "paused" {
		t.Fatalf("after PauseScan: rec=%+v err=%v", rec, err)
	}

	if err := store.Scanner.ResumeScan(ctx, scanID); err != nil {
		t.Fatalf("ResumeScan: %v", err)
	}
	rec, err = store.Scanner.GetScanRow(ctx, scanID)
	if err != nil {
		t.Fatal(err)
	}
	if rec.Status != "scanning" || rec.Phase != "walk" {
		t.Fatalf("after ResumeScan: status=%q phase=%q, want scanning/walk", rec.Status, rec.Phase)
	}
}

func TestRound2Audit_LyricsNormalizedAndImportScrobbleTx(t *testing.T) {
	ctx := context.Background()
	store, _, _ := openSplitTestStore(t)

	libID, err := store.Scanner.UpsertLibrary(ctx, "Main", "/music")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Users.CreateUser(ctx, &UserModel{ID: "u1", UserName: "u1", Password: "pw"}); err != nil {
		t.Fatal(err)
	}
	if err := store.Users.GrantLibraryAccess(ctx, "u1", libID); err != nil {
		t.Fatal(err)
	}
	if err := store.Scanner.UpsertArtist(ctx, "ar1", "Artist", "Artist"); err != nil {
		t.Fatal(err)
	}
	if err := store.Scanner.CreateAlbum(ctx, "al1", libID, "Album", "Artist"); err != nil {
		t.Fatal(err)
	}

	track := &TrackModel{
		ID:        "t-lyrics",
		LibraryID: sql.NullInt64{Int64: int64(libID), Valid: true},
		Path:      "/music/t-lyrics.flac",
		Title:     "T",
		Artist:    "Artist",
		ArtistID:  sql.NullString{String: "ar1", Valid: true},
		Album:     "Album",
		AlbumID:   sql.NullString{String: "al1", Valid: true},
		Lyrics:    nil,
	}
	if err := store.Tracks.CreateTrack(ctx, track); err != nil {
		t.Fatalf("CreateTrack: %v", err)
	}
	gotLyrics, err := store.Scanner.GetLyrics(ctx, "t-lyrics")
	if err != nil {
		t.Fatalf("GetLyrics: %v", err)
	}
	if string(gotLyrics) != "[]" {
		t.Fatalf("CreateTrack lyrics = %q, want %q", string(gotLyrics), "[]")
	}

	if err := store.Scanner.SetLyrics(ctx, "t-lyrics", nil); err != nil {
		t.Fatalf("SetLyrics: %v", err)
	}
	gotLyrics, err = store.Scanner.GetLyrics(ctx, "t-lyrics")
	if err != nil {
		t.Fatalf("GetLyrics after SetLyrics: %v", err)
	}
	if string(gotLyrics) != "[]" {
		t.Fatalf("SetLyrics(nil) = %q, want %q", string(gotLyrics), "[]")
	}

	// ImportScrobbleIfNotExists inserts once and increments play count atomically.
	ts := time.Now().UnixMilli()
	inserted, err := store.Interactions.ImportScrobbleIfNotExists(ctx, "u1", "t-lyrics", ts)
	if err != nil || !inserted {
		t.Fatalf("first ImportScrobbleIfNotExists: inserted=%v err=%v", inserted, err)
	}
	inserted, err = store.Interactions.ImportScrobbleIfNotExists(ctx, "u1", "t-lyrics", ts)
	if err != nil || inserted {
		t.Fatalf("duplicate ImportScrobbleIfNotExists: inserted=%v err=%v", inserted, err)
	}
}
