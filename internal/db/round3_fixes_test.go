package db

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"testing"

	dbsqlite "github.com/pulsar-dt/onzoku/internal/db/sqlite"
)

// R3-O5: GetAlbumList must handle listType case-insensitively (and trimmed) for both
// "starred" filtering and "byYear" descending range reversal.
func TestGetAlbumListCaseInsensitiveStarredAndByYear(t *testing.T) {
	ctx := context.Background()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	dbh, err := dbsqlite.Open(filepath.Join(t.TempDir(), "r3o5.db"))
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = dbh.Close() })
	if err := dbsqlite.Apply(dbh, log); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	s, err := NewStore(dbh)
	if err != nil {
		t.Fatalf("store: %v", err)
	}

	libID, err := s.Scanner.UpsertLibrary(ctx, "Main", "/music")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Users.CreateUser(ctx, &UserModel{ID: "u1", UserName: "u1", Password: "pw"}); err != nil {
		t.Fatal(err)
	}
	if err := s.Users.GrantLibraryAccess(ctx, "u1", libID); err != nil {
		t.Fatal(err)
	}

	if err := s.Scanner.CreateAlbum(ctx, "al-2000", libID, "Old Album", "Artist"); err != nil {
		t.Fatal(err)
	}
	if err := s.Scanner.CreateAlbum(ctx, "al-2020", libID, "New Album", "Artist"); err != nil {
		t.Fatal(err)
	}
	if _, err := dbh.ExecContext(ctx, `UPDATE album SET min_year = 2000, max_year = 2000, release_date = '2000-01-01' WHERE id = 'al-2000'`); err != nil {
		t.Fatal(err)
	}
	if _, err := dbh.ExecContext(ctx, `UPDATE album SET min_year = 2020, max_year = 2020, release_date = '2020-01-01' WHERE id = 'al-2020'`); err != nil {
		t.Fatal(err)
	}

	// Star only al-2000.
	if err := s.Interactions.SetAlbumStarred(ctx, "u1", "al-2000", true); err != nil {
		t.Fatalf("SetAlbumStarred: %v", err)
	}

	for _, lt := range []string{"starred", "STARRED", " Starred "} {
		got, err := s.Albums.GetAlbumList(ctx, "u1", lt, 10, 0, 0, 0, "", 0)
		if err != nil {
			t.Fatalf("GetAlbumList(%q): %v", lt, err)
		}
		if len(got) != 1 || got[0].ID != "al-2000" {
			t.Fatalf("GetAlbumList(%q) returned %d albums (%+v), want only [al-2000]", lt, len(got), got)
		}
	}

	// Reversed byYear range (fromYear > toYear) must work regardless of casing.
	for _, lt := range []string{"byYear", "byyear", "BYYEAR", " ByYear "} {
		got, err := s.Albums.GetAlbumList(ctx, "u1", lt, 10, 0, 2025, 1995, "", 0)
		if err != nil {
			t.Fatalf("GetAlbumList(%q, 2025..1995): %v", lt, err)
		}
		if len(got) != 2 || got[0].ID != "al-2020" || got[1].ID != "al-2000" {
			t.Fatalf("GetAlbumList(%q, 2025..1995) = %+v, want [al-2020, al-2000]", lt, got)
		}
	}
}
