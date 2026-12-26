package db

import (
	"context"
	"testing"
	"time"
)

func TestGetScrobblesPaginationOffset(t *testing.T) {
	ctx := context.Background()
	store, writeDB, _ := openSplitTestStore(t)

	libID, err := store.Scanner.UpsertLibrary(ctx, "Main", "/music")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Users.CreateUser(ctx, &UserModel{ID: "u1", UserName: "u1", Password: "pw"}); err != nil {
		t.Fatal(err)
	}
	if err := store.Scanner.UpsertArtist(ctx, "ar1", "Artist", "Artist"); err != nil {
		t.Fatal(err)
	}
	if err := store.Scanner.CreateAlbum(ctx, "al1", libID, "Album", "Artist"); err != nil {
		t.Fatal(err)
	}

	trackIDs := []string{"t1", "t2", "t3", "t4", "t5"}
	base := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	for i, tid := range trackIDs {
		if _, err := writeDB.ExecContext(ctx,
			`INSERT INTO media_file (id, library_id, path, title, artist, artist_id, album, album_id)
			 VALUES (?, ?, ?, ?, 'Artist', 'ar1', 'Album', 'al1')`,
			tid, libID, "/music/"+tid+".flac", tid,
		); err != nil {
			t.Fatalf("insert track %s: %v", tid, err)
		}
		when := base.Add(time.Duration(i) * time.Hour)
		if _, err := store.Integrations.RecordScrobble(ctx, "u1", tid, when, when); err != nil {
			t.Fatalf("record scrobble %s: %v", tid, err)
		}
	}

	page0, err := store.Integrations.GetScrobbles(ctx, "u1", time.Time{}, time.Time{}, "", 2, 0)
	if err != nil {
		t.Fatalf("page0: %v", err)
	}
	page1, err := store.Integrations.GetScrobbles(ctx, "u1", time.Time{}, time.Time{}, "", 2, 2)
	if err != nil {
		t.Fatalf("page1: %v", err)
	}
	page2, err := store.Integrations.GetScrobbles(ctx, "u1", time.Time{}, time.Time{}, "", 2, 4)
	if err != nil {
		t.Fatalf("page2: %v", err)
	}
	page3, err := store.Integrations.GetScrobbles(ctx, "u1", time.Time{}, time.Time{}, "", 2, 6)
	if err != nil {
		t.Fatalf("page3: %v", err)
	}

	if len(page0) != 2 || len(page1) != 2 || len(page2) != 1 || len(page3) != 0 {
		t.Fatalf("unexpected page sizes: got %d, %d, %d, %d; want 2, 2, 1, 0",
			len(page0), len(page1), len(page2), len(page3))
	}

	var got []string
	seen := make(map[string]bool)
	for _, page := range [][]Scrobble{page0, page1, page2} {
		for _, sc := range page {
			if seen[sc.MediaFileID] {
				t.Fatalf("duplicate scrobble %q across pages", sc.MediaFileID)
			}
			seen[sc.MediaFileID] = true
			got = append(got, sc.MediaFileID)
		}
	}
	if len(got) != len(trackIDs) {
		t.Fatalf("got %v, want %v", got, trackIDs)
	}
	for i := range trackIDs {
		if got[i] != trackIDs[i] {
			t.Fatalf("index %d: got %q, want %q (all=%v)", i, got[i], trackIDs[i], got)
		}
	}

	// Negative offset should be clamped to 0.
	negPage, err := store.Integrations.GetScrobbles(ctx, "u1", time.Time{}, time.Time{}, "", 2, -5)
	if err != nil {
		t.Fatalf("negative offset: %v", err)
	}
	if len(negPage) != 2 || negPage[0].MediaFileID != "t1" || negPage[1].MediaFileID != "t2" {
		t.Fatalf("negative offset page = %+v, want [t1, t2]", negPage)
	}
}
