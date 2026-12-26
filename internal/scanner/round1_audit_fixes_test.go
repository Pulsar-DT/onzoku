package scanner

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/pulsar-dt/onzoku/internal/db"
	dbsqlite "github.com/pulsar-dt/onzoku/internal/db/sqlite"
	"go.senan.xyz/taglib"
)

func openAuditTestStore(t *testing.T) *db.Store {
	t.Helper()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	dbh, err := dbsqlite.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbh.Close() })
	if err := dbsqlite.Apply(dbh, log); err != nil {
		t.Fatal(err)
	}
	s, err := db.NewStore(dbh)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func copyAuditFixture(t *testing.T, dstDir, dstName string) string {
	t.Helper()
	fix := fixturesDir(t)
	srcPath := filepath.Join(fix, "album1", "track-a.flac")
	raw, err := os.ReadFile(srcPath)
	if err != nil {
		t.Skipf("fixture missing: %v", err)
	}
	dst := filepath.Join(dstDir, dstName)
	if err := os.WriteFile(dst, raw, 0o644); err != nil {
		t.Fatalf("write fixture copy: %v", err)
	}
	return dst
}

func TestRound1Audit_ParseCommentPrefersCommentOverDescription(t *testing.T) {
	dir := t.TempDir()
	p := copyAuditFixture(t, dir, "sample.flac")

	// Write DESCRIPTION only -> falls back to DESCRIPTION.
	if err := taglib.WriteTags(p, map[string][]string{
		"COMMENT":     {},
		"DESCRIPTION": {"from description"},
	}, 0); err != nil {
		t.Fatalf("write description tag: %v", err)
	}
	pf, err := parseFile(p)
	if err != nil {
		t.Fatalf("parseFile (description): %v", err)
	}
	if pf.Track.Comment != "from description" {
		t.Fatalf("Comment = %q, want %q", pf.Track.Comment, "from description")
	}

	// Write both COMMENT and DESCRIPTION -> prefers COMMENT.
	if err := taglib.WriteTags(p, map[string][]string{
		"COMMENT":     {"from comment"},
		"DESCRIPTION": {"from description"},
	}, 0); err != nil {
		t.Fatalf("write comment tag: %v", err)
	}
	pf, err = parseFile(p)
	if err != nil {
		t.Fatalf("parseFile (comment): %v", err)
	}
	if pf.Track.Comment != "from comment" {
		t.Fatalf("Comment = %q, want %q", pf.Track.Comment, "from comment")
	}
}

func TestRound1Audit_ForceDoesNotWipeManifestWhileScanning(t *testing.T) {
	libDir := t.TempDir()
	dataDir := t.TempDir()
	store := openAuditTestStore(t)

	ctx := context.Background()
	absLib, err := filepath.Abs(libDir)
	if err != nil {
		t.Fatalf("abs: %v", err)
	}
	libID, err := store.Scanner.UpsertLibrary(ctx, "TestLib", absLib)
	if err != nil {
		t.Fatalf("upsert library: %v", err)
	}
	filePath := filepath.Join(absLib, "song.flac")
	if err := store.Scanner.UpsertScanFile(ctx, db.ScanFileRow{
		Path:  filePath,
		Type:  "audio",
		Mtime: 12345,
		Size:  100,
	}); err != nil {
		t.Fatalf("upsert scan file: %v", err)
	}
	// Mark library as currently scanning.
	if _, err := store.Scanner.InsertScanRow(ctx, time.Now(), libID); err != nil {
		t.Fatalf("insert scan row: %v", err)
	}

	eng := New(store, []string{absLib}, 1, 1000, dataDir, slog.New(slog.NewTextHandler(io.Discard, nil)))
	started, resumed, err := eng.Force(ctx, libID)
	if err != nil {
		t.Fatalf("Force: %v", err)
	}
	if len(started) != 0 || len(resumed) != 0 {
		t.Fatalf("expected Force during active scan to start/resume nothing, got started=%v resumed=%v", started, resumed)
	}
	mtime, err := store.Scanner.GetFileMtime(ctx, filePath)
	if err != nil || mtime != 12345 {
		t.Fatalf("expected manifest row to be preserved during active scan, got mtime=%d err=%v", mtime, err)
	}
}

func TestRound1Audit_IngestOneWithIDFinalizesOldAlbum(t *testing.T) {
	libDir := t.TempDir()
	dataDir := t.TempDir()
	store := openAuditTestStore(t)
	ctx := context.Background()

	libID, err := store.Scanner.UpsertLibrary(ctx, "TestLib", libDir)
	if err != nil {
		t.Fatalf("upsert library: %v", err)
	}
	eng := New(store, []string{libDir}, 1, 1000, dataDir, slog.New(slog.NewTextHandler(io.Discard, nil)))

	f1 := copyAuditFixture(t, libDir, "sample1.flac")
	f2 := copyAuditFixture(t, libDir, "sample2.flac")
	for i, p := range []string{f1, f2} {
		if err := taglib.WriteTags(p, map[string][]string{
			"TITLE":       {"Track " + string(rune('1'+i))},
			"ARTIST":      {"Same Artist"},
			"ALBUMARTIST": {"Same Artist"},
			"ALBUM":       {"Original Album"},
		}, 0); err != nil {
			t.Fatalf("write tags %s: %v", p, err)
		}
	}

	pf1, err := eng.IngestOne(ctx, f1, libID)
	if err != nil {
		t.Fatalf("IngestOne f1: %v", err)
	}
	pf2, err := eng.IngestOne(ctx, f2, libID)
	if err != nil {
		t.Fatalf("IngestOne f2: %v", err)
	}
	oldAlbumID := pf1.Album.ID
	if pf2.Album.ID != oldAlbumID {
		t.Fatalf("expected both tracks in same album, got %q vs %q", oldAlbumID, pf2.Album.ID)
	}

	// Move f2 to a different album and re-ingest preserving its track ID.
	if err := taglib.WriteTags(f2, map[string][]string{
		"ALBUM": {"Moved Album"},
	}, 0); err != nil {
		t.Fatalf("retag f2: %v", err)
	}
	pf2Moved, err := eng.IngestOneWithID(ctx, f2, libID, pf2.Track.ID)
	if err != nil {
		t.Fatalf("IngestOneWithID f2: %v", err)
	}
	if pf2Moved.Album.ID == oldAlbumID {
		t.Fatalf("expected new album ID after album tag edit")
	}

	var oldSongCount int
	if err := store.DB().QueryRowContext(ctx, `SELECT song_count FROM album WHERE id = ?`, oldAlbumID).Scan(&oldSongCount); err != nil {
		t.Fatalf("query old album song_count: %v", err)
	}
	if oldSongCount != 1 {
		t.Fatalf("old album song_count = %d, want 1", oldSongCount)
	}
}
