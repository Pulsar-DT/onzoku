package scanner

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/rapidfuge/onzoku/internal/db"
	dbsqlite "github.com/rapidfuge/onzoku/internal/db/sqlite"
)

func copyTestFile(t *testing.T, src, dst string) {
	t.Helper()
	in, err := os.Open(src)
	if err != nil {
		t.Skipf("fixture missing: %v", err)
	}
	defer func() { _ = in.Close() }()
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		t.Fatal(err)
	}
	out, err := os.Create(dst)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		t.Fatal(err)
	}
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestSidecarLRCPaths(t *testing.T) {
	got := sidecarLRCPaths("/music/01 - Song.flac")
	want := []string{"/music/01 - Song.lrc", "/music/01 - Song.flac.lrc"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("sidecarLRCPaths = %v, want %v", got, want)
	}
	gotNoExt := sidecarLRCPaths("/music/track")
	wantNoExt := []string{"/music/track.lrc"}
	if !reflect.DeepEqual(gotNoExt, wantNoExt) {
		t.Fatalf("sidecarLRCPaths(no ext) = %v, want %v", gotNoExt, wantNoExt)
	}
}

func TestScanSidecarLRCStemAndLegacy(t *testing.T) {
	fix := fixturesDir(t)
	ctx := context.Background()
	data := t.TempDir()
	libDir := filepath.Join(data, "lib")
	albumDir := filepath.Join(libDir, "Album One")

	stemTrack := filepath.Join(albumDir, "track-stem.flac")
	stemLRC := filepath.Join(albumDir, "track-stem.lrc")
	legacyTrack := filepath.Join(albumDir, "track-legacy.flac")
	legacyLRC := filepath.Join(albumDir, "track-legacy.flac.lrc")

	copyTestFile(t, filepath.Join(fix, "album1", "track-a.flac"), stemTrack)
	copyTestFile(t, filepath.Join(fix, "album1", "track-a.flac"), legacyTrack)

	const stemLyrics = "[00:01.00]Stem lyrics line"
	const legacyLyrics = "[00:02.00]Legacy lyrics line"
	if err := os.WriteFile(stemLRC, []byte(stemLyrics), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(legacyLRC, []byte(legacyLyrics), 0o644); err != nil {
		t.Fatal(err)
	}

	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	dbh, err := dbsqlite.Open(filepath.Join(data, "scan.db"))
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

	eng := New(store, []string{libDir}, 1, 100, data, log)
	if _, err := eng.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	eng.Wait()

	getEntries := func(trackPath string) []lyricEntry {
		t.Helper()
		raw, err := store.Scanner.GetLyrics(ctx, trackID(trackPath))
		if err != nil {
			t.Fatalf("GetLyrics(%s): %v", trackPath, err)
		}
		return lyricsOf(raw)
	}

	stemEntries := getEntries(stemTrack)
	if len(stemEntries) == 0 || !strings.Contains(stemEntries[0].Text, stemLyrics) || stemEntries[0].Source != lyricSource(stemLRC) {
		t.Fatalf("stem track lyrics = %+v, want text %q from %q", stemEntries, stemLyrics, lyricSource(stemLRC))
	}

	legacyEntries := getEntries(legacyTrack)
	if len(legacyEntries) == 0 || !strings.Contains(legacyEntries[0].Text, legacyLyrics) || legacyEntries[0].Source != lyricSource(legacyLRC) {
		t.Fatalf("legacy track lyrics = %+v, want text %q from %q", legacyEntries, legacyLyrics, lyricSource(legacyLRC))
	}

	// Edit stem .lrc and rescan incrementally: updated text must be picked up.
	const updatedStemLyrics = "[00:03.00]Updated stem lyrics"
	if err := os.WriteFile(stemLRC, []byte(updatedStemLyrics), 0o644); err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(2 * time.Second)
	if err := os.Chtimes(stemLRC, future, future); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.Start(ctx); err != nil {
		t.Fatalf("rescan after edit: %v", err)
	}
	eng.Wait()

	stemEntries = getEntries(stemTrack)
	if len(stemEntries) == 0 || !strings.Contains(stemEntries[0].Text, updatedStemLyrics) {
		t.Fatalf("stem track lyrics after edit = %+v, want %q", stemEntries, updatedStemLyrics)
	}

	// Delete stem .lrc and rescan: sidecar entry must be removed.
	if err := os.Remove(stemLRC); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.Start(ctx); err != nil {
		t.Fatalf("rescan after delete: %v", err)
	}
	eng.Wait()

	stemEntries = getEntries(stemTrack)
	for _, en := range stemEntries {
		if en.Source == lyricSource(stemLRC) {
			t.Fatalf("stem sidecar entry still present after deletion: %+v", stemEntries)
		}
	}
}
