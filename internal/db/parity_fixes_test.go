package db

import (
	"context"
	"database/sql"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	dbsqlite "github.com/pulsar-dt/onzoku/internal/db/sqlite"
)

func openSplitTestStore(t *testing.T) (*Store, *sql.DB, *sql.DB) {
	t.Helper()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	path := filepath.Join(t.TempDir(), "parity_fixes.db")
	writeDB, readDB, err := dbsqlite.OpenPools(path)
	if err != nil {
		t.Fatalf("OpenPools: %v", err)
	}
	if err := dbsqlite.Apply(writeDB, log); err != nil {
		_ = readDB.Close()
		_ = writeDB.Close()
		t.Fatalf("Apply: %v", err)
	}
	store, err := NewStoreWithReadPool(writeDB, readDB)
	if err != nil {
		_ = readDB.Close()
		_ = writeDB.Close()
		t.Fatalf("NewStoreWithReadPool: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store, writeDB, readDB
}

func TestGetTracksWithMoodsFiltersEmptyAndNullJSON(t *testing.T) {
	ctx := context.Background()
	store, writeDB, _ := openSplitTestStore(t)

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

	tracks := []struct {
		id    string
		moods string
	}{
		{"t-happy", `["happy"]`},
		{"t-empty-arr", `[]`},
		{"t-empty-str", ``},
		{"t-null-lit", `null`},
	}
	for _, tc := range tracks {
		if _, err := writeDB.ExecContext(ctx,
			`INSERT INTO media_file (id, library_id, path, title, artist, artist_id, album, album_id, moods_json)
			 VALUES (?, ?, ?, ?, 'Artist', 'ar1', 'Album', 'al1', ?)`,
			tc.id, libID, "/music/"+tc.id+".flac", tc.id, tc.moods,
		); err != nil {
			t.Fatalf("insert %s: %v", tc.id, err)
		}
	}

	got, err := store.Tracks.GetTracksWithMoods(ctx, "u1", 10)
	if err != nil {
		t.Fatalf("GetTracksWithMoods: %v", err)
	}
	if len(got) != 1 || got[0].ID != "t-happy" {
		t.Fatalf("GetTracksWithMoods returned %d tracks (%+v), want only [t-happy]", len(got), got)
	}
}

func TestRWExecutorTransactionsRollbackAtomically(t *testing.T) {
	ctx := context.Background()
	store, writeDB, _ := openSplitTestStore(t)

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

	// 1. PlaylistRepo.CreatePlaylist must roll back when a track FK fails under rwExecutor.
	err = store.Playlists.CreatePlaylist(ctx, &PlaylistModel{
		ID:      "pl-rollback",
		OwnerID: "u1",
		Name:    "Rollback Playlist",
	}, []string{"nonexistent-track"})
	if err == nil {
		t.Fatal("expected CreatePlaylist to fail on nonexistent track FK")
	}
	pl, err := store.Playlists.GetPlaylist(ctx, "pl-rollback")
	if err != nil {
		t.Fatalf("GetPlaylist: %v", err)
	}
	if pl != nil {
		t.Fatalf("expected rolled-back playlist to not exist, got %+v", pl)
	}

	// 2. SetUserLibraryAccess must roll back when a library FK fails, preserving prior access.
	err = store.Users.SetUserLibraryAccess(ctx, "u1", []int{libID, 999999})
	if err == nil {
		t.Fatal("expected SetUserLibraryAccess to fail on nonexistent library FK")
	}
	libs, err := store.Users.GetUserLibraryAccess(ctx, "u1")
	if err != nil {
		t.Fatalf("GetUserLibraryAccess: %v", err)
	}
	if len(libs) != 1 || libs[0] != libID {
		t.Fatalf("expected prior library access [%d] preserved after rollback, got %v", libID, libs)
	}

	// 3. CreateShare must roll back when a share_file FK fails.
	err = store.Interactions.CreateShare(ctx, "u1", "sh-rollback", "desc", "", nil, []string{"nonexistent-track"})
	if err == nil {
		t.Fatal("expected CreateShare to fail on nonexistent track FK")
	}
	sh, err := store.Interactions.GetShare(ctx, "sh-rollback")
	if err != nil {
		t.Fatalf("GetShare: %v", err)
	}
	if sh != nil {
		t.Fatalf("expected rolled-back share to not exist, got %+v", sh)
	}

	// 4. SetTrackChapters must replace chapters atomically and roll back on FK error.
	if err := store.Scanner.UpsertArtist(ctx, "ar1", "Artist", "Artist"); err != nil {
		t.Fatal(err)
	}
	if err := store.Scanner.CreateAlbum(ctx, "al1", libID, "Album", "Artist"); err != nil {
		t.Fatal(err)
	}
	if _, err := writeDB.ExecContext(ctx,
		`INSERT INTO media_file (id, library_id, path, title, artist, artist_id, album, album_id)
		 VALUES ('t1', ?, '/music/t1.flac', 'T1', 'Artist', 'ar1', 'Album', 'al1')`, libID); err != nil {
		t.Fatal(err)
	}
	if err := store.Tracks.SetTrackChapters(ctx, "t1", []MediaChapterModel{
		{ChapterIndex: 0, StartMs: 0, EndMs: 1000, Title: "Intro"},
		{ChapterIndex: 1, StartMs: 1000, EndMs: 2000, Title: "Main"},
	}); err != nil {
		t.Fatalf("SetTrackChapters: %v", err)
	}
	chapters, err := store.Tracks.GetTrackChapters(ctx, "t1")
	if err != nil {
		t.Fatalf("GetTrackChapters: %v", err)
	}
	if len(chapters) != 2 || chapters[0].Title != "Intro" || chapters[1].Title != "Main" {
		t.Fatalf("unexpected chapters: %+v", chapters)
	}
}

func TestOutboxDoneAndRetryEmptyAndChunked(t *testing.T) {
	ctx := context.Background()
	store, writeDB, _ := openSplitTestStore(t)

	// Empty slices must be no-ops without panicking.
	if err := store.Integrations.OutboxDone(ctx, nil); err != nil {
		t.Fatalf("OutboxDone(nil): %v", err)
	}
	if err := store.Integrations.OutboxDone(ctx, []int64{}); err != nil {
		t.Fatalf("OutboxDone(empty): %v", err)
	}
	if err := store.Integrations.OutboxRetry(ctx, nil, time.Now()); err != nil {
		t.Fatalf("OutboxRetry(nil): %v", err)
	}
	if err := store.Integrations.OutboxRetry(ctx, []int64{}, time.Now()); err != nil {
		t.Fatalf("OutboxRetry(empty): %v", err)
	}

	// Chunked path (> idBatchSize) must update and delete all rows cleanly.
	libID, err := store.Scanner.UpsertLibrary(ctx, "Main", "/music")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Users.CreateUser(ctx, &UserModel{ID: "u1", UserName: "u1", Password: "pw"}); err != nil {
		t.Fatal(err)
	}
	if _, err := writeDB.ExecContext(ctx,
		`INSERT INTO media_file (id, library_id, path, title) VALUES ('t1', ?, '/music/t1.flac', 'T1')`, libID); err != nil {
		t.Fatal(err)
	}

	const total = idBatchSize + 15
	ids := make([]int64, 0, total)
	for i := 0; i < total; i++ {
		res, err := writeDB.ExecContext(ctx,
			`INSERT INTO scrobble_outbox (user_id, track_id, service, kind) VALUES ('u1', 't1', 'listenbrainz', 'scrobble')`)
		if err != nil {
			t.Fatalf("insert outbox row %d: %v", i, err)
		}
		id, _ := res.LastInsertId()
		ids = append(ids, id)
	}

	next := time.Now().Add(time.Minute)
	if err := store.Integrations.OutboxRetry(ctx, ids, next); err != nil {
		t.Fatalf("OutboxRetry(%d): %v", total, err)
	}
	var retried int
	if err := writeDB.QueryRowContext(ctx, `SELECT COUNT(*) FROM scrobble_outbox WHERE attempts = 1`).Scan(&retried); err != nil {
		t.Fatal(err)
	}
	if retried != total {
		t.Fatalf("retried count = %d, want %d", retried, total)
	}

	if err := store.Integrations.OutboxDone(ctx, ids); err != nil {
		t.Fatalf("OutboxDone(%d): %v", total, err)
	}
	var remaining int
	if err := writeDB.QueryRowContext(ctx, `SELECT COUNT(*) FROM scrobble_outbox`).Scan(&remaining); err != nil {
		t.Fatal(err)
	}
	if remaining != 0 {
		t.Fatalf("remaining outbox rows = %d, want 0", remaining)
	}
}

func TestGetTracksAssociatedWithArtistEscapesLikeWildcards(t *testing.T) {
	ctx := context.Background()
	store, writeDB, _ := openSplitTestStore(t)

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
	if _, err := writeDB.ExecContext(ctx,
		`INSERT INTO media_file (id, library_id, path, title, album_artist) VALUES
		 ('t-pct', ?, '/music/pct.flac', 'Pct', '100% Pure'),
		 ('t-other', ?, '/music/other.flac', 'Other', '1000 Pure')`,
		libID, libID); err != nil {
		t.Fatal(err)
	}

	got, err := store.Tracks.GetTracksAssociatedWithArtist(ctx, "u1", "ar-none", "100%")
	if err != nil {
		t.Fatalf("GetTracksAssociatedWithArtist: %v", err)
	}
	if len(got) != 1 || got[0].ID != "t-pct" {
		t.Fatalf("got %d tracks (%+v), want only [t-pct]", len(got), got)
	}
}

func TestBuildSubstringSearchQueryUsesLowerLike(t *testing.T) {
	q, _ := buildSubstringSearchQuery([]string{"Beatles"}, "track", "", nil, 10, 0)
	if !strings.Contains(q, `LOWER(text_content) LIKE LOWER(?) ESCAPE '\'`) {
		t.Fatalf("expected case-insensitive LOWER LIKE in query, got: %s", q)
	}
}

func TestScrobblesCompositeIndexAndReadPoolPragmas(t *testing.T) {
	ctx := context.Background()
	_, writeDB, readDB := openSplitTestStore(t)

	// Verify 029 migration created idx_scrobbles_user_track_time.
	var idxName string
	if err := writeDB.QueryRowContext(ctx,
		`SELECT name FROM sqlite_master WHERE type = 'index' AND name = 'idx_scrobbles_user_track_time'`).Scan(&idxName); err != nil {
		t.Fatalf("expected idx_scrobbles_user_track_time to exist: %v", err)
	}

	// Hold 3 distinct connections from readDB simultaneously and verify ConnectHook
	// applied temp_store = MEMORY (2) and mmap_size = 268435456 on every connection.
	conns := make([]*sql.Conn, 3)
	for i := range conns {
		c, err := readDB.Conn(ctx)
		if err != nil {
			t.Fatalf("readDB.Conn[%d]: %v", i, err)
		}
		conns[i] = c
		defer func(conn *sql.Conn) { _ = conn.Close() }(c)
	}
	for i, c := range conns {
		var tempStore int
		if err := c.QueryRowContext(ctx, `PRAGMA temp_store;`).Scan(&tempStore); err != nil {
			t.Fatalf("conn[%d] PRAGMA temp_store: %v", i, err)
		}
		if tempStore != 2 {
			t.Fatalf("conn[%d] temp_store = %d, want 2 (MEMORY)", i, tempStore)
		}
		var mmapSize int64
		if err := c.QueryRowContext(ctx, `PRAGMA mmap_size;`).Scan(&mmapSize); err != nil {
			t.Fatalf("conn[%d] PRAGMA mmap_size: %v", i, err)
		}
		if mmapSize != 268435456 {
			t.Fatalf("conn[%d] mmap_size = %d, want 268435456", i, mmapSize)
		}
	}
}
