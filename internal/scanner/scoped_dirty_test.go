package scanner

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/pulsar-dt/onzoku/internal/db"
	dbsqlite "github.com/pulsar-dt/onzoku/internal/db/sqlite"
)

func copyFixtureFile(t *testing.T, src, dst string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(dst), err)
	}
	in, err := os.Open(src)
	if err != nil {
		t.Fatalf("open fixture %s: %v", src, err)
	}
	defer func() { _ = in.Close() }()
	out, err := os.Create(dst)
	if err != nil {
		t.Fatalf("create %s: %v", dst, err)
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		t.Fatalf("copy %s -> %s: %v", src, dst, err)
	}
	if err := out.Close(); err != nil {
		t.Fatalf("close %s: %v", dst, err)
	}
}

func newTestScannerEngine(t *testing.T, libRoot string) (*Engine, *db.Store, int) {
	t.Helper()
	ctx := context.Background()
	dataDir := t.TempDir()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))

	dbh, err := dbsqlite.Open(filepath.Join(dataDir, "scanner.db"))
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = dbh.Close() })
	if err := dbsqlite.Apply(dbh, log); err != nil {
		t.Fatalf("apply migrations: %v", err)
	}
	store, err := db.NewStore(dbh)
	if err != nil {
		t.Fatalf("new store: %v", err)
	}
	libID, err := store.Scanner.UpsertLibrary(ctx, "TestLib", libRoot)
	if err != nil {
		t.Fatalf("upsert library: %v", err)
	}
	if err := store.Users.CreateUser(ctx, &db.UserModel{ID: "u1", UserName: "admin", Password: "pw", RoleAdmin: true}); err != nil {
		t.Fatalf("create user: %v", err)
	}
	if err := store.Users.GrantLibraryAccess(ctx, "u1", libID); err != nil {
		t.Fatalf("grant access: %v", err)
	}
	eng := New(store, []string{libRoot}, 2, 50, dataDir, log)
	t.Cleanup(func() { eng.WaitBackground() })
	return eng, store, libID
}

type albumSnapshot struct {
	ID          string
	Name        string
	SongCount   int
	Duration    float64
	CoverSource string
	UpdatedAt   string
}

func loadAlbumSnapshots(t *testing.T, store *db.Store) map[string]albumSnapshot {
	t.Helper()
	rows, err := store.DB().QueryContext(context.Background(),
		`SELECT id, name, song_count, duration, cover_source, updated_at FROM album`)
	if err != nil {
		t.Fatalf("query albums: %v", err)
	}
	defer func() { _ = rows.Close() }()
	out := map[string]albumSnapshot{}
	for rows.Next() {
		var a albumSnapshot
		if err := rows.Scan(&a.ID, &a.Name, &a.SongCount, &a.Duration, &a.CoverSource, &a.UpdatedAt); err != nil {
			t.Fatalf("scan album: %v", err)
		}
		out[a.Name] = a
	}
	return out
}

func makeTestPNG(t *testing.T, r, g, b uint8) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 16, 16))
	c := color.RGBA{R: r, G: g, B: b, A: 255}
	for y := 0; y < 16; y++ {
		for x := 0; x < 16; x++ {
			img.Set(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

func TestNormalizeScopedDirs(t *testing.T) {
	root := filepath.Join(t.TempDir(), "music")
	a := filepath.Join(root, "ArtistA")
	a1 := filepath.Join(root, "ArtistA", "Album1")
	b1 := filepath.Join(root, "ArtistB", "Album1")
	outside := filepath.Join(filepath.Dir(root), "other")

	// Collapses nested descendants and filters out-of-root dirs.
	got, full := normalizeScopedDirs(root, []string{a1, a, b1, outside, a1}, 10)
	if full {
		t.Fatalf("expected scoped result, got full fallback")
	}
	want := []string{a, b1}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("normalizeScopedDirs = %v, want %v", got, want)
	}

	// Root itself triggers full fallback.
	got, full = normalizeScopedDirs(root, []string{a1, root}, 10)
	if !full || got != nil {
		t.Fatalf("expected full fallback for root, got (%v, %v)", got, full)
	}

	// Exceeding threshold triggers full fallback.
	got, full = normalizeScopedDirs(root, []string{a, b1, filepath.Join(root, "ArtistC")}, 2)
	if !full || got != nil {
		t.Fatalf("expected full fallback above threshold, got (%v, %v)", got, full)
	}

	// Only out-of-root dirs returns empty without full fallback.
	got, full = normalizeScopedDirs(root, []string{outside}, 10)
	if full || len(got) != 0 {
		t.Fatalf("expected empty non-fallback for outside dir, got (%v, %v)", got, full)
	}
}

func TestWatcherDirScopedAndOverflow(t *testing.T) {
	root := t.TempDir()
	dirA := filepath.Join(root, "ArtistA", "Album1")
	dirASub := filepath.Join(dirA, "Disc1")
	dirB := filepath.Join(root, "ArtistB", "Album2")
	dirC := filepath.Join(root, "ArtistC", "Album3")
	dirD := filepath.Join(root, "ArtistD", "Album4")
	for _, d := range []string{dirASub, dirB, dirC, dirD} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}

	type triggerEvt struct {
		libID int
		dirs  []string
	}
	ch := make(chan triggerEvt, 8)

	w := NewWatcher([]LibraryWatchTarget{{ID: 7, Path: root}}, 80*time.Millisecond, nil, nil)
	w.SetMaxDirtyDirs(3)
	w.SetOnTriggerDirs(func(libraryID int, dirs []string) {
		ch <- triggerEvt{libID: libraryID, dirs: dirs}
	})
	if err := w.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer w.Stop()

	// 1. Writes in dirA and nested dirASub should collapse to [dirA].
	if err := os.WriteFile(filepath.Join(dirA, "01.flac"), []byte("a"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dirASub, "02.flac"), []byte("b"), 0o644); err != nil {
		t.Fatal(err)
	}

	select {
	case ev := <-ch:
		if ev.libID != 7 {
			t.Fatalf("libID = %d, want 7", ev.libID)
		}
		want := []string{filepath.Clean(dirA)}
		if !reflect.DeepEqual(ev.dirs, want) {
			t.Fatalf("dirs = %v, want %v", ev.dirs, want)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for scoped trigger")
	}

	// 2. Writes across 4 distinct sibling dirs (> maxDirtyDirs=3) should overflow to nil (full scan).
	for i, d := range []string{dirA, dirB, dirC, dirD} {
		if err := os.WriteFile(filepath.Join(d, fmt.Sprintf("track-%d.flac", i)), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	select {
	case ev := <-ch:
		if ev.libID != 7 {
			t.Fatalf("libID = %d, want 7", ev.libID)
		}
		if ev.dirs != nil {
			t.Fatalf("expected nil dirs on overflow, got %v", ev.dirs)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for overflow trigger")
	}
}

func TestTriggerDirsOnlyWalksAffectedDirectoriesAndDirtyFinalize(t *testing.T) {
	fix := fixturesDir(t)
	ctx := context.Background()
	libRoot := filepath.Join(t.TempDir(), "music")

	dir1 := filepath.Join(libRoot, "album1")
	dir2 := filepath.Join(libRoot, "album2")
	dir3 := filepath.Join(libRoot, "compilation")

	copyFixtureFile(t, filepath.Join(fix, "album1", "track-a.flac"), filepath.Join(dir1, "track-a.flac"))
	copyFixtureFile(t, filepath.Join(fix, "album2", "track-a.flac"), filepath.Join(dir2, "track-a.flac"))
	copyFixtureFile(t, filepath.Join(fix, "album2", "track-b.ogg"), filepath.Join(dir2, "track-b.ogg"))
	copyFixtureFile(t, filepath.Join(fix, "compilation", "track-x.flac"), filepath.Join(dir3, "track-x.flac"))
	copyFixtureFile(t, filepath.Join(fix, "compilation", "track-y.ogg"), filepath.Join(dir3, "track-y.ogg"))

	eng, store, libID := newTestScannerEngine(t, libRoot)

	// Initial full scan.
	if _, _, err := eng.Trigger(ctx, libID); err != nil {
		t.Fatalf("initial Trigger: %v", err)
	}
	eng.Wait()
	// Wait for post-scan background enrichers (e.g. release-type heuristic) to settle
	// before taking the baseline snapshot.
	eng.WaitBackground()

	before := loadAlbumSnapshots(t, store)
	if len(before) != 3 {
		t.Fatalf("initial album count = %d, want 3 (%+v)", len(before), before)
	}
	if before["Album One"].SongCount != 1 || before["Album Two"].SongCount != 2 || before["Best Of"].SongCount != 2 {
		t.Fatalf("unexpected initial counts: %+v", before)
	}

	// Sleep briefly so any modified updated_at timestamp would differ.
	time.Sleep(15 * time.Millisecond)

	// Record walked directories and finalized albums during scoped scan.
	var (
		mu              sync.Mutex
		walkedDirs      []string
		finalizedAlbums []string
	)
	eng.onWalkDir = func(dir string) {
		mu.Lock()
		walkedDirs = append(walkedDirs, dir)
		mu.Unlock()
	}
	eng.onFinalizeAlbum = func(albumID string) {
		mu.Lock()
		finalizedAlbums = append(finalizedAlbums, albumID)
		mu.Unlock()
	}

	// 1. Add a second track into album1 and trigger a directory-scoped rescan of ONLY album1.
	copyFixtureFile(t, filepath.Join(fix, "album1", "track-b.ogg"), filepath.Join(dir1, "track-b.ogg"))
	if _, _, err := eng.TriggerDirs(ctx, libID, []string{dir1}); err != nil {
		t.Fatalf("TriggerDirs(dir1): %v", err)
	}
	eng.Wait()

	mu.Lock()
	gotWalked := append([]string(nil), walkedDirs...)
	gotFinalized := append([]string(nil), finalizedAlbums...)
	walkedDirs = nil
	finalizedAlbums = nil
	mu.Unlock()

	if !reflect.DeepEqual(gotWalked, []string{dir1}) {
		t.Fatalf("scoped scan walked %v, want only [%s]", gotWalked, dir1)
	}
	if !reflect.DeepEqual(gotFinalized, []string{before["Album One"].ID}) {
		t.Fatalf("scoped scan finalized %v, want only Album One (%s)", gotFinalized, before["Album One"].ID)
	}

	afterAdd := loadAlbumSnapshots(t, store)
	if afterAdd["Album One"].SongCount != 2 {
		t.Fatalf("Album One song_count = %d, want 2", afterAdd["Album One"].SongCount)
	}
	if afterAdd["Album One"].Duration <= before["Album One"].Duration {
		t.Fatalf("Album One duration did not increase: before=%v after=%v", before["Album One"].Duration, afterAdd["Album One"].Duration)
	}
	// Untouched albums must remain completely undisturbed.
	for _, untouched := range []string{"Album Two", "Best Of"} {
		if afterAdd[untouched] != before[untouched] {
			t.Fatalf("untouched album %q changed: before=%+v after=%+v", untouched, before[untouched], afterAdd[untouched])
		}
	}

	// 2. Delete one track from album2 and trigger scoped rescan of album2.
	if err := os.Remove(filepath.Join(dir2, "track-b.ogg")); err != nil {
		t.Fatalf("remove track-b.ogg: %v", err)
	}
	if _, _, err := eng.TriggerDirs(ctx, libID, []string{dir2}); err != nil {
		t.Fatalf("TriggerDirs(dir2): %v", err)
	}
	eng.Wait()

	mu.Lock()
	gotWalked = append([]string(nil), walkedDirs...)
	gotFinalized = append([]string(nil), finalizedAlbums...)
	walkedDirs = nil
	finalizedAlbums = nil
	mu.Unlock()

	if !reflect.DeepEqual(gotWalked, []string{dir2}) {
		t.Fatalf("delete scoped scan walked %v, want only [%s]", gotWalked, dir2)
	}
	if !reflect.DeepEqual(gotFinalized, []string{before["Album Two"].ID}) {
		t.Fatalf("delete scoped scan finalized %v, want only Album Two (%s)", gotFinalized, before["Album Two"].ID)
	}

	afterDel := loadAlbumSnapshots(t, store)
	if afterDel["Album Two"].SongCount != 1 {
		t.Fatalf("Album Two song_count = %d, want 1", afterDel["Album Two"].SongCount)
	}
	if afterDel["Album One"] != afterAdd["Album One"] {
		t.Fatalf("Album One disturbed during album2 delete: before=%+v after=%+v", afterAdd["Album One"], afterDel["Album One"])
	}
	if afterDel["Best Of"] != before["Best Of"] {
		t.Fatalf("Best Of disturbed during album2 delete: before=%+v after=%+v", before["Best Of"], afterDel["Best Of"])
	}

	// 3. Add cover.png to album2 and trigger scoped rescan of album2.
	if err := os.WriteFile(filepath.Join(dir2, "cover.png"), makeTestPNG(t, 200, 40, 40), 0o644); err != nil {
		t.Fatalf("write cover.png: %v", err)
	}
	if _, _, err := eng.TriggerDirs(ctx, libID, []string{dir2}); err != nil {
		t.Fatalf("TriggerDirs(dir2 cover): %v", err)
	}
	eng.Wait()

	mu.Lock()
	gotWalked = append([]string(nil), walkedDirs...)
	gotFinalized = append([]string(nil), finalizedAlbums...)
	walkedDirs = nil
	finalizedAlbums = nil
	mu.Unlock()

	if !reflect.DeepEqual(gotWalked, []string{dir2}) {
		t.Fatalf("cover scoped scan walked %v, want only [%s]", gotWalked, dir2)
	}
	if !reflect.DeepEqual(gotFinalized, []string{before["Album Two"].ID}) {
		t.Fatalf("cover scoped scan finalized %v, want only Album Two (%s)", gotFinalized, before["Album Two"].ID)
	}
	afterCover := loadAlbumSnapshots(t, store)
	if afterCover["Album Two"].CoverSource != "folder" {
		t.Fatalf("Album Two cover_source = %q, want folder", afterCover["Album Two"].CoverSource)
	}
	if afterCover["Album One"] != afterAdd["Album One"] {
		t.Fatalf("Album One disturbed during album2 cover update")
	}

	// 4. Delete entire compilation directory and trigger scoped rescan of dir3.
	if err := os.RemoveAll(dir3); err != nil {
		t.Fatalf("remove dir3: %v", err)
	}
	if _, _, err := eng.TriggerDirs(ctx, libID, []string{dir3}); err != nil {
		t.Fatalf("TriggerDirs(dir3 removed): %v", err)
	}
	eng.Wait()

	mu.Lock()
	gotWalked = append([]string(nil), walkedDirs...)
	gotFinalized = append([]string(nil), finalizedAlbums...)
	walkedDirs = nil
	finalizedAlbums = nil
	mu.Unlock()

	if len(gotWalked) != 0 {
		t.Fatalf("removed dir scoped scan walked %v, want empty", gotWalked)
	}
	if len(gotFinalized) != 0 {
		t.Fatalf("removed album scoped scan finalized %v, want empty (orphan deleted)", gotFinalized)
	}
	afterRemoveDir := loadAlbumSnapshots(t, store)
	if _, exists := afterRemoveDir["Best Of"]; exists {
		t.Fatalf("expected Best Of album to be deleted after removing %s", dir3)
	}
	if len(afterRemoveDir) != 2 {
		t.Fatalf("album count after removing dir3 = %d, want 2", len(afterRemoveDir))
	}
	// Verify removed folder row was cleaned up too.
	var folderExists int
	if err := store.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM folder WHERE id = ?`, dir3).Scan(&folderExists); err != nil {
		t.Fatalf("query folder: %v", err)
	}
	if folderExists != 0 {
		t.Fatalf("expected removed folder %s to be deleted from folder table", dir3)
	}

	// 5. Passing library root to TriggerDirs falls back to a full-library walk.
	if _, _, err := eng.TriggerDirs(ctx, libID, []string{libRoot}); err != nil {
		t.Fatalf("TriggerDirs(libRoot): %v", err)
	}
	eng.Wait()

	mu.Lock()
	gotWalked = append([]string(nil), walkedDirs...)
	mu.Unlock()
	sort.Strings(gotWalked)
	wantFull := []string{libRoot, dir1, dir2}
	sort.Strings(wantFull)
	if !reflect.DeepEqual(gotWalked, wantFull) {
		t.Fatalf("root fallback walked %v, want %v", gotWalked, wantFull)
	}
}

func TestTriggerDirsPreservesUntouchedSyncedM3UPlaylists(t *testing.T) {
	fix := fixturesDir(t)
	ctx := context.Background()
	libRoot := filepath.Join(t.TempDir(), "music")

	dir1 := filepath.Join(libRoot, "album1")
	dir2 := filepath.Join(libRoot, "album2")
	copyFixtureFile(t, filepath.Join(fix, "album1", "track-a.flac"), filepath.Join(dir1, "track-a.flac"))
	copyFixtureFile(t, filepath.Join(fix, "album2", "track-a.flac"), filepath.Join(dir2, "track-a.flac"))
	if err := os.WriteFile(filepath.Join(dir1, "one.m3u"), []byte("track-a.flac\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir2, "two.m3u"), []byte("track-a.flac\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	eng, store, libID := newTestScannerEngine(t, libRoot)

	if _, _, err := eng.Trigger(ctx, libID); err != nil {
		t.Fatalf("initial Trigger: %v", err)
	}
	eng.Wait()

	syncedBefore, err := store.Playlists.ListSyncedPlaylists(ctx)
	if err != nil {
		t.Fatalf("ListSyncedPlaylists: %v", err)
	}
	if len(syncedBefore) != 2 {
		t.Fatalf("synced playlists before = %d, want 2", len(syncedBefore))
	}

	// Trigger a scoped scan of dir1 only; dir2's synced playlist must be preserved.
	copyFixtureFile(t, filepath.Join(fix, "album1", "track-b.ogg"), filepath.Join(dir1, "track-b.ogg"))
	if _, _, err := eng.TriggerDirs(ctx, libID, []string{dir1}); err != nil {
		t.Fatalf("TriggerDirs(dir1): %v", err)
	}
	eng.Wait()

	syncedAfter, err := store.Playlists.ListSyncedPlaylists(ctx)
	if err != nil {
		t.Fatalf("ListSyncedPlaylists after: %v", err)
	}
	if len(syncedAfter) != 2 {
		t.Fatalf("synced playlists after scoped scan = %d, want 2", len(syncedAfter))
	}
}
