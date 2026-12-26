package scanner

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestRound2Audit_CleanupOrphansPreservesDiscArt(t *testing.T) {
	ctx := context.Background()
	store := openAuditTestStore(t)
	dataDir := t.TempDir()
	artDir := filepath.Join(dataDir, artDirName)
	if err := os.MkdirAll(artDir, 0o755); err != nil {
		t.Fatal(err)
	}

	embedPath := filepath.Join(artDir, "t1.jpg")
	discPath := filepath.Join(artDir, "t1-disc.jpg")
	orphanPath := filepath.Join(artDir, "orphan.jpg")
	for _, p := range []string{embedPath, discPath, orphanPath} {
		if err := os.WriteFile(p, []byte("img"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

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
	if _, err := store.DB().ExecContext(ctx,
		`INSERT INTO media_file (id, library_id, path, title, artist, artist_id, album, album_id, embed_art_path, disc_art_path)
		 VALUES ('t1', ?, '/music/t1.flac', 'T1', 'Artist', 'ar1', 'Album', 'al1', ?, ?)`,
		libID, embedPath, discPath,
	); err != nil {
		t.Fatal(err)
	}

	eng := New(store, nil, 1, 100, dataDir, slog.New(slog.NewTextHandler(io.Discard, nil)))

	// While an ingest is in-flight, cleanupOrphans must skip cleanup completely.
	eng.ingestInFlight.Add(1)
	eng.cleanupOrphans(ctx)
	eng.ingestInFlight.Add(-1)
	if !fileExists(orphanPath) {
		t.Fatal("expected cleanupOrphans to skip deletion while ingestInFlight > 0")
	}

	// Once idle, cleanupOrphans deletes the orphan but preserves both embed and disc art.
	eng.cleanupOrphans(ctx)
	if !fileExists(embedPath) {
		t.Fatal("embed art was unexpectedly deleted")
	}
	if !fileExists(discPath) {
		t.Fatal("disc art was unexpectedly deleted")
	}
	if fileExists(orphanPath) {
		t.Fatal("orphan art was not deleted")
	}
}

func TestRound2Audit_PausedScanResumeResetsStatus(t *testing.T) {
	ctx := context.Background()
	store := openAuditTestStore(t)
	libDir := t.TempDir()
	dataDir := t.TempDir()
	absLib, err := filepath.Abs(libDir)
	if err != nil {
		t.Fatal(err)
	}

	libID, err := store.Scanner.UpsertLibrary(ctx, "TestLib", absLib)
	if err != nil {
		t.Fatal(err)
	}
	scanID, err := store.Scanner.InsertScanRow(ctx, time.Now(), libID)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Scanner.PauseScan(ctx, scanID); err != nil {
		t.Fatal(err)
	}

	eng := New(store, []string{absLib}, 1, 100, dataDir, slog.New(slog.NewTextHandler(io.Discard, nil)))
	started, resumed, err := eng.Trigger(ctx, libID)
	if err != nil {
		t.Fatalf("Trigger: %v", err)
	}
	if len(started) != 0 || len(resumed) != 1 || resumed[0] != scanID {
		t.Fatalf("Trigger = started:%v resumed:%v, want resumed:[%d]", started, resumed, scanID)
	}

	// Status must no longer be 'paused' immediately after Trigger returns.
	rec, err := store.Scanner.GetScanRow(ctx, scanID)
	if err != nil {
		t.Fatal(err)
	}
	if rec.Status == "paused" {
		t.Fatalf("scan status remained 'paused' after resume")
	}

	eng.Wait()
	rec, err = store.Scanner.GetScanRow(ctx, scanID)
	if err != nil {
		t.Fatal(err)
	}
	if rec.Status != "complete" {
		t.Fatalf("final scan status = %q, want complete", rec.Status)
	}
}

func TestRound2Audit_SymlinkedLibraryRootWalksFiles(t *testing.T) {
	ctx := context.Background()
	store := openAuditTestStore(t)
	base := t.TempDir()
	realDir := filepath.Join(base, "real-music")
	albumDir := filepath.Join(realDir, "album1")
	if err := os.MkdirAll(albumDir, 0o755); err != nil {
		t.Fatal(err)
	}
	copyAuditFixture(t, albumDir, "track-a.flac")

	linkDir := filepath.Join(base, "music-link")
	if err := os.Symlink(realDir, linkDir); err != nil {
		t.Fatalf("Symlink: %v", err)
	}

	dataDir := t.TempDir()
	eng := New(store, []string{linkDir}, 1, 100, dataDir, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if _, err := eng.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	eng.Wait()

	wantPath := filepath.Join(linkDir, "album1", "track-a.flac")
	tracks, err := store.Scanner.ListMediaFiles(ctx)
	if err != nil {
		t.Fatalf("ListMediaFiles: %v", err)
	}
	if _, ok := tracks[wantPath]; !ok {
		t.Fatalf("expected symlink-rooted track %q in media_file, got %+v", wantPath, tracks)
	}

	scanFiles, err := store.Scanner.ListScanFiles(ctx)
	if err != nil {
		t.Fatalf("ListScanFiles: %v", err)
	}
	found := false
	for _, sf := range scanFiles {
		if sf.Path == wantPath {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected %q in scan_file, got %+v", wantPath, scanFiles)
	}

	// Second scan must keep the row (not wipe it).
	if _, err := eng.Start(ctx); err != nil {
		t.Fatalf("second Start: %v", err)
	}
	eng.Wait()
	tracks, err = store.Scanner.ListMediaFiles(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := tracks[wantPath]; !ok {
		t.Fatalf("track %q disappeared after second scan", wantPath)
	}
}

func TestRound2Audit_IngestOneRootFolderParentEmpty(t *testing.T) {
	ctx := context.Background()
	store := openAuditTestStore(t)
	libDir := t.TempDir()
	absLib, err := filepath.Abs(libDir)
	if err != nil {
		t.Fatal(err)
	}
	trackPath := copyAuditFixture(t, absLib, "root-track.flac")

	libID, err := store.Scanner.UpsertLibrary(ctx, "RootLib", absLib)
	if err != nil {
		t.Fatal(err)
	}

	dataDir := t.TempDir()
	eng := New(store, []string{absLib}, 1, 100, dataDir, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if _, err := eng.IngestOne(ctx, trackPath, libID); err != nil {
		t.Fatalf("IngestOne: %v", err)
	}

	var parentID string
	if err := store.DB().QueryRowContext(ctx, `SELECT parent_id FROM folder WHERE id = ?`, absLib).Scan(&parentID); err != nil {
		t.Fatalf("query folder parent_id: %v", err)
	}
	if parentID != "" {
		t.Fatalf("root folder parent_id = %q, want empty string", parentID)
	}
}
