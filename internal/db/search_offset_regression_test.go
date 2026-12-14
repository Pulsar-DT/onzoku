package db_test

import (
	"context"
	"io"
	"log/slog"
	"math"
	"path/filepath"
	"testing"

	"github.com/rapidfuge/onzoku/internal/db"
	dbsqlite "github.com/rapidfuge/onzoku/internal/db/sqlite"
)

func TestSearchOffsetNoDuplicatesAcrossTiers(t *testing.T) {
	dbh, err := dbsqlite.Open(filepath.Join(t.TempDir(), "search.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbh.Close() })
	if err := dbsqlite.Apply(dbh, slog.New(slog.NewTextHandler(io.Discard, nil))); err != nil {
		t.Fatal(err)
	}
	s, err := db.NewStore(dbh)
	if err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	// Seed 4 tracks:
	// - t1, t2 match FTS5 prefix "alpha"
	// - t3 matches LIKE substring "alpha" (embedded mid-word so FTS5 prefix misses it)
	// - t4 matches fuzzy "alhpa" (1-edit transposition of "alpha")
	entries := []struct {
		id      string
		content string
	}{
		{"t1", "alpha first song"},
		{"t2", "alpha second song"},
		{"t3", "zzzalpha song"},
		{"t4", "alhpa fourth song"},
	}
	for _, e := range entries {
		if _, err := s.DB().ExecContext(ctx,
			`INSERT INTO search_index (item_id, item_type, text_content) VALUES (?, 'track', ?)`,
			e.id, e.content,
		); err != nil {
			t.Fatalf("insert search_index %s: %v", e.id, err)
		}
	}

	page0, err := s.Search.SearchByType(ctx, "alpha", "track", 2, 0)
	if err != nil {
		t.Fatalf("page0 SearchByType: %v", err)
	}
	page1, err := s.Search.SearchByType(ctx, "alpha", "track", 2, 2)
	if err != nil {
		t.Fatalf("page1 SearchByType: %v", err)
	}
	if len(page0) != 2 {
		t.Fatalf("page0 = %v, want 2 items", page0)
	}
	if len(page1) != 2 {
		t.Fatalf("page1 = %v, want 2 items", page1)
	}

	seen := map[string]bool{}
	for _, id := range append(append([]string{}, page0...), page1...) {
		if seen[id] {
			t.Fatalf("duplicate ID %q across pages: page0=%v page1=%v", id, page0, page1)
		}
		seen[id] = true
	}
	if len(seen) != 4 {
		t.Fatalf("expected 4 unique IDs across pages, got %d (page0=%v page1=%v)", len(seen), page0, page1)
	}

	// Same check for untyped Search.
	sPage0, err := s.Search.Search(ctx, "alpha", 2, 0)
	if err != nil {
		t.Fatalf("page0 Search: %v", err)
	}
	sPage1, err := s.Search.Search(ctx, "alpha", 2, 2)
	if err != nil {
		t.Fatalf("page1 Search: %v", err)
	}
	seenAll := map[string]bool{}
	for _, r := range append(append([]db.SearchResultModel{}, sPage0...), sPage1...) {
		k := r.ItemType + ":" + r.ItemID
		if seenAll[k] {
			t.Fatalf("duplicate Search result %q across pages: page0=%v page1=%v", k, sPage0, sPage1)
		}
		seenAll[k] = true
	}
	if len(seenAll) != 4 {
		t.Fatalf("expected 4 unique Search results across pages, got %d", len(seenAll))
	}
}

func TestSearchHugeOffsetNoOverflowOrOOM(t *testing.T) {
	dbh, err := dbsqlite.Open(filepath.Join(t.TempDir(), "search_overflow.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbh.Close() })
	if err := dbsqlite.Apply(dbh, slog.New(slog.NewTextHandler(io.Discard, nil))); err != nil {
		t.Fatal(err)
	}
	s, err := db.NewStore(dbh)
	if err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	if _, err := s.DB().ExecContext(ctx,
		`INSERT INTO search_index (item_id, item_type, text_content) VALUES ('t1', 'track', 'alpha song')`,
	); err != nil {
		t.Fatal(err)
	}

	// Huge offsets including math.MaxInt must not panic or OOM.
	for _, off := range []int{50000, 1_000_000_000, math.MaxInt - 5, math.MaxInt} {
		res, err := s.Search.Search(ctx, "alpha", 20, off)
		if err != nil {
			t.Fatalf("Search(offset=%d): %v", off, err)
		}
		if len(res) != 0 {
			t.Fatalf("Search(offset=%d) = %v, want empty", off, res)
		}
		ids, err := s.Search.SearchByType(ctx, "alpha", "track", 20, off)
		if err != nil {
			t.Fatalf("SearchByType(offset=%d): %v", off, err)
		}
		if len(ids) != 0 {
			t.Fatalf("SearchByType(offset=%d) = %v, want empty", off, ids)
		}
	}
}
