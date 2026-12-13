package scanner

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/jpeg"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/rapidfuge/onzoku/internal/db"
	dbsqlite "github.com/rapidfuge/onzoku/internal/db/sqlite"
)

func makeSolidJPEG(t *testing.T, w, h int, c color.RGBA) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatalf("jpeg encode: %v", err)
	}
	return buf.Bytes()
}

func newCoverTestEngine(t *testing.T, libDir, dataDir string) (*Engine, *db.Store) {
	t.Helper()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	dbh, err := dbsqlite.Open(filepath.Join(dataDir, "scan.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbh.Close() })
	if err := dbsqlite.Apply(dbh, log); err != nil {
		t.Fatal(err)
	}
	store, err := db.NewStore(dbh)
	if err != nil {
		t.Fatal(err)
	}
	return New(store, []string{libDir}, 1, 100, dataDir, log), store
}

func TestIncrementalCoverAddModifyDelete(t *testing.T) {
	fix := fixturesDir(t)
	ctx := context.Background()
	data := t.TempDir()
	libDir := filepath.Join(data, "lib")
	albumDir := filepath.Join(libDir, "Album One")

	trackPath := filepath.Join(albumDir, "track-b.ogg")
	copyTestFile(t, filepath.Join(fix, "album1", "track-b.ogg"), trackPath)

	eng, store := newCoverTestEngine(t, libDir, data)
	if _, err := eng.Start(ctx); err != nil {
		t.Fatalf("initial Start: %v", err)
	}
	eng.Wait()

	albums, err := store.Scanner.AlbumsForFolder(ctx, albumDir)
	if err != nil || len(albums) != 1 {
		t.Fatalf("AlbumsForFolder = %v, err=%v", albums, err)
	}
	albumID := albums[0]

	info, err := store.Scanner.AlbumCoverInfo(ctx, albumID)
	if err != nil || info == nil {
		t.Fatalf("AlbumCoverInfo = %+v, err=%v", info, err)
	}
	if info.CoverSource != "" {
		t.Fatalf("initial CoverSource = %q, want empty", info.CoverSource)
	}

	// 1. Add cover.jpg alone (no audio changes) -> incremental scan picks it up.
	coverPath := filepath.Join(albumDir, "cover.jpg")
	redBytes := makeSolidJPEG(t, 64, 64, color.RGBA{R: 220, G: 20, B: 20, A: 255})
	if err := os.WriteFile(coverPath, redBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.Start(ctx); err != nil {
		t.Fatalf("Start after cover add: %v", err)
	}
	eng.Wait()

	info, err = store.Scanner.AlbumCoverInfo(ctx, albumID)
	if err != nil || info == nil {
		t.Fatalf("AlbumCoverInfo after add = %+v, err=%v", info, err)
	}
	if info.CoverSource != "folder" {
		t.Fatalf("CoverSource after add = %q, want folder", info.CoverSource)
	}
	for _, p := range []string{info.EmbedArtPath, info.SmallURL, info.MediumURL, info.LargeURL} {
		if !fileExists(p) {
			t.Fatalf("expected cover file to exist: %q", p)
		}
	}
	gotRed, err := os.ReadFile(info.EmbedArtPath)
	if err != nil || !bytes.Equal(gotRed, redBytes) {
		t.Fatalf("canonical cover bytes mismatch after add (err=%v)", err)
	}

	// 2. Modify cover.jpg alone -> incremental scan updates canonical + tiers.
	blueBytes := makeSolidJPEG(t, 80, 80, color.RGBA{R: 20, G: 40, B: 220, A: 255})
	if err := os.WriteFile(coverPath, blueBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(2 * time.Second)
	if err := os.Chtimes(coverPath, future, future); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.Start(ctx); err != nil {
		t.Fatalf("Start after cover modify: %v", err)
	}
	eng.Wait()

	info, err = store.Scanner.AlbumCoverInfo(ctx, albumID)
	if err != nil || info == nil {
		t.Fatalf("AlbumCoverInfo after modify = %+v, err=%v", info, err)
	}
	if info.CoverSource != "folder" {
		t.Fatalf("CoverSource after modify = %q, want folder", info.CoverSource)
	}
	gotBlue, err := os.ReadFile(info.EmbedArtPath)
	if err != nil || !bytes.Equal(gotBlue, blueBytes) {
		t.Fatalf("canonical cover bytes not updated after modify (err=%v)", err)
	}

	// 3. Delete cover.jpg alone -> incremental scan clears album cover.
	if err := os.Remove(coverPath); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.Start(ctx); err != nil {
		t.Fatalf("Start after cover delete: %v", err)
	}
	eng.Wait()

	info, err = store.Scanner.AlbumCoverInfo(ctx, albumID)
	if err != nil || info == nil {
		t.Fatalf("AlbumCoverInfo after delete = %+v, err=%v", info, err)
	}
	if info.CoverSource != "" || info.EmbedArtPath != "" {
		t.Fatalf("expected cleared cover after delete, got %+v", info)
	}
}

func TestUntouchedAlbumCoverNotReencodedOnIncrementalAndForcedScan(t *testing.T) {
	fix := fixturesDir(t)
	ctx := context.Background()
	data := t.TempDir()
	libDir := filepath.Join(data, "lib")
	albumADir := filepath.Join(libDir, "Album One")
	albumBDir := filepath.Join(libDir, "Album Two")

	copyTestFile(t, filepath.Join(fix, "album1", "track-b.ogg"), filepath.Join(albumADir, "track-b.ogg"))
	copyTestFile(t, filepath.Join(fix, "album2", "track-b.ogg"), filepath.Join(albumBDir, "track-b.ogg"))

	coverA := filepath.Join(albumADir, "cover.jpg")
	coverB := filepath.Join(albumBDir, "cover.jpg")
	redBytes := makeSolidJPEG(t, 64, 64, color.RGBA{R: 200, G: 30, B: 30, A: 255})
	greenBytes := makeSolidJPEG(t, 64, 64, color.RGBA{R: 30, G: 200, B: 30, A: 255})
	if err := os.WriteFile(coverA, redBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(coverB, greenBytes, 0o644); err != nil {
		t.Fatal(err)
	}

	eng, store := newCoverTestEngine(t, libDir, data)
	if _, err := eng.Start(ctx); err != nil {
		t.Fatalf("initial Start: %v", err)
	}
	eng.Wait()

	albumsA, err := store.Scanner.AlbumsForFolder(ctx, albumADir)
	if err != nil || len(albumsA) != 1 {
		t.Fatalf("AlbumsForFolder(A) = %v, err=%v", albumsA, err)
	}
	albumsB, err := store.Scanner.AlbumsForFolder(ctx, albumBDir)
	if err != nil || len(albumsB) != 1 {
		t.Fatalf("AlbumsForFolder(B) = %v, err=%v", albumsB, err)
	}
	albumAID, albumBID := albumsA[0], albumsB[0]

	infoA, err := store.Scanner.AlbumCoverInfo(ctx, albumAID)
	if err != nil || infoA == nil || infoA.CoverSource != "folder" {
		t.Fatalf("AlbumCoverInfo(A) = %+v, err=%v", infoA, err)
	}

	// Backdate Album A's canonical and tier files by 1 hour so any re-encode is detected.
	oldTime := time.Now().Add(-1 * time.Hour).Truncate(time.Second)
	tierPathsA := []string{infoA.EmbedArtPath, infoA.SmallURL, infoA.MediumURL, infoA.LargeURL}
	for _, p := range tierPathsA {
		if err := os.Chtimes(p, oldTime, oldTime); err != nil {
			t.Fatalf("chtimes %s: %v", p, err)
		}
	}

	// Modify Album B's cover.jpg and run an incremental scan.
	blueBytes := makeSolidJPEG(t, 96, 96, color.RGBA{R: 30, G: 30, B: 220, A: 255})
	if err := os.WriteFile(coverB, blueBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(2 * time.Second)
	if err := os.Chtimes(coverB, future, future); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.Start(ctx); err != nil {
		t.Fatalf("incremental Start: %v", err)
	}
	eng.Wait()

	// Album B must have updated.
	infoB, err := store.Scanner.AlbumCoverInfo(ctx, albumBID)
	if err != nil || infoB == nil || infoB.CoverSource != "folder" {
		t.Fatalf("AlbumCoverInfo(B) = %+v, err=%v", infoB, err)
	}
	gotB, err := os.ReadFile(infoB.EmbedArtPath)
	if err != nil || !bytes.Equal(gotB, blueBytes) {
		t.Fatalf("Album B cover not updated on incremental scan (err=%v)", err)
	}

	// Album A's canonical and tier files must NOT have been re-written, and DB metadata stays intact.
	infoAAfter, err := store.Scanner.AlbumCoverInfo(ctx, albumAID)
	if err != nil || infoAAfter == nil || infoAAfter.EmbedArtPath != infoA.EmbedArtPath || infoAAfter.CoverSource != "folder" {
		t.Fatalf("Album A cover info altered: %+v vs %+v", infoAAfter, infoA)
	}
	for _, p := range tierPathsA {
		fi, err := os.Stat(p)
		if err != nil {
			t.Fatalf("stat %s: %v", p, err)
		}
		if !fi.ModTime().Equal(oldTime) {
			t.Fatalf("untouched album tier %s was re-encoded on incremental scan (mtime=%v, want=%v)", p, fi.ModTime(), oldTime)
		}
	}

	// Even when resolveAlbumCover is invoked directly (e.g. forced scan), unchanged cover must short-circuit.
	if err := eng.resolveAlbumCover(ctx, albumAID); err != nil {
		t.Fatalf("resolveAlbumCover(A): %v", err)
	}
	for _, p := range tierPathsA {
		fi, err := os.Stat(p)
		if err != nil {
			t.Fatalf("stat %s after resolve: %v", p, err)
		}
		if !fi.ModTime().Equal(oldTime) {
			t.Fatalf("unchanged album tier %s was re-encoded by resolveAlbumCover (mtime=%v, want=%v)", p, fi.ModTime(), oldTime)
		}
	}
}
