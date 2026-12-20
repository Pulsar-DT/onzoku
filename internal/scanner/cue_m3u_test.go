package scanner

import (
	"context"
	"io"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/pulsar-dt/onzoku/internal/db"
	dbsqlite "github.com/pulsar-dt/onzoku/internal/db/sqlite"
)

func TestClassifyWave2BExtensions(t *testing.T) {
	if !IsAudioExt("m4b") || Classify("m4b") != "audio" {
		t.Fatalf("expected m4b to be classified as audio")
	}
	if Classify("m3u") != "playlist" || Classify("m3u8") != "playlist" {
		t.Fatalf("expected m3u/m3u8 to be classified as playlist")
	}
	if Classify("cue") != "cue" {
		t.Fatalf("expected cue to be classified as cue")
	}
}

func TestParseCueSheet(t *testing.T) {
	const cue = `REM GENRE Electronic
REM DATE 1998
PERFORMER "Boards of Canada"
TITLE "Music Has the Right to Children"
FILE "album.flac" WAVE
  TRACK 01 AUDIO
    TITLE "Wildlife Analysis"
    INDEX 01 00:00:00
  TRACK 02 AUDIO
    TITLE "An Eagle in Your Mind"
    PERFORMER "BoC Guest"
    INDEX 01 01:17:37
  TRACK 03 AUDIO
    TITLE "The Color of the Fire"
    INDEX 01 07:42:74
`
	sheet, err := ParseCueSheet(cue)
	if err != nil {
		t.Fatalf("ParseCueSheet: %v", err)
	}
	if sheet.Genre != "Electronic" || sheet.Date != "1998" || sheet.Performer != "Boards of Canada" || sheet.Title != "Music Has the Right to Children" {
		t.Fatalf("unexpected sheet header: %+v", sheet)
	}
	if len(sheet.Files) != 1 || sheet.Files[0].Filename != "album.flac" {
		t.Fatalf("unexpected files: %+v", sheet.Files)
	}
	tracks := sheet.Files[0].Tracks
	if len(tracks) != 3 {
		t.Fatalf("len(tracks) = %d, want 3", len(tracks))
	}
	// Track 1: 00:00:00 -> 0ms, ends at track 2 start (77*1000 + (37*1000+37)/75 = 77493ms)
	if tracks[0].StartMs != 0 || tracks[0].EndMs != 77493 || tracks[0].Performer != "Boards of Canada" {
		t.Fatalf("unexpected track 0: %+v", tracks[0])
	}
	// Track 2: custom performer
	if tracks[1].StartMs != 77493 || tracks[1].Performer != "BoC Guest" {
		t.Fatalf("unexpected track 1: %+v", tracks[1])
	}
	// Track 3: 07:42:74 -> (7*60+42)*1000 + (74*1000+37)/75 = 462987ms
	if tracks[2].StartMs != 462987 || tracks[2].EndMs != 0 {
		t.Fatalf("unexpected track 2: %+v", tracks[2])
	}

	chapters := sheet.Files[0].ToChapters("tr-1", 600000)
	if len(chapters) != 3 || chapters[2].EndMs != 600000 || chapters[0].Source != "cue" {
		t.Fatalf("unexpected chapters: %+v", chapters)
	}
}

func TestParseFFprobeChaptersJSON(t *testing.T) {
	raw := []byte(`{
		"chapters": [
			{"id": 0, "start_time": "0.000000", "end_time": "125.500000", "tags": {"title": "Prologue"}},
			{"id": 1, "start_time": "125.500000", "end_time": "310.250000", "tags": {"TITLE": "Chapter 1"}}
		]
	}`)
	ch, err := ParseFFprobeChaptersJSON(raw)
	if err != nil {
		t.Fatalf("ParseFFprobeChaptersJSON: %v", err)
	}
	if len(ch) != 2 {
		t.Fatalf("len = %d, want 2", len(ch))
	}
	if ch[0].Title != "Prologue" || ch[0].StartMs != 0 || ch[0].EndMs != 125500 || ch[0].Source != "embedded" {
		t.Fatalf("unexpected ch[0]: %+v", ch[0])
	}
	if ch[1].Title != "Chapter 1" || ch[1].StartMs != 125500 || ch[1].EndMs != 310250 {
		t.Fatalf("unexpected ch[1]: %+v", ch[1])
	}
}

func TestParseM3UFileSeparatorsAndFileURI(t *testing.T) {
	dir := t.TempDir()
	sub := filepath.Join(dir, "Sub Folder")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	track3 := filepath.Join(sub, "My Song #3.flac")
	fileURI := "file://" + (&url.URL{Path: filepath.ToSlash(track3)}).EscapedPath()

	m3uPath := filepath.Join(dir, "favorites.m3u8")
	content := "\uFEFF#EXTM3U\n#PLAYLIST:Road Trip Mix\n#EXTINF:180,Artist - One\nSub Folder\\track1.flac\n./Sub Folder/track2.flac\n" + fileURI + "\nhttps://stream.example.com/live\n"
	if err := os.WriteFile(m3uPath, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}

	parsed, err := ParseM3UFile(m3uPath)
	if err != nil {
		t.Fatalf("ParseM3UFile: %v", err)
	}
	if parsed.Title != "Road Trip Mix" {
		t.Fatalf("Title = %q, want %q", parsed.Title, "Road Trip Mix")
	}
	if len(parsed.Entries) != 3 {
		t.Fatalf("len(Entries) = %d, want 3 (%v)", len(parsed.Entries), parsed.Entries)
	}
	want := []string{
		filepath.Join(sub, "track1.flac"),
		filepath.Join(sub, "track2.flac"),
		track3,
	}
	for i := range want {
		if parsed.Entries[i] != want[i] {
			t.Errorf("entry[%d] = %q, want %q", i, parsed.Entries[i], want[i])
		}
	}
}

func TestScannerM3UAutoSyncAndCueIntegration(t *testing.T) {
	fix := fixturesDir(t)
	ctx := context.Background()
	data := t.TempDir()
	libDir := filepath.Join(data, "music")
	albumDir := filepath.Join(libDir, "Album One")

	trackA := filepath.Join(albumDir, "track-a.flac")
	trackB := filepath.Join(albumDir, "track-b.ogg")
	copyTestFile(t, filepath.Join(fix, "album1", "track-a.flac"), trackA)
	copyTestFile(t, filepath.Join(fix, "album1", "track-b.ogg"), trackB)

	// Add a CUE sheet referencing track-a.flac
	cuePath := filepath.Join(albumDir, "album.cue")
	cueContent := `PERFORMER "Test Artist"
TITLE "Album One"
FILE "track-a.flac" WAVE
  TRACK 01 AUDIO
    TITLE "Movement I"
    INDEX 01 00:00:00
  TRACK 02 AUDIO
    TITLE "Movement II"
    INDEX 01 00:00:38
`
	if err := os.WriteFile(cuePath, []byte(cueContent), 0o644); err != nil {
		t.Fatal(err)
	}

	// Add an M3U8 playlist referencing both tracks (using backslash and relative path)
	m3uPath := filepath.Join(libDir, "auto-sync.m3u8")
	m3uContent := "#EXTM3U\n#PLAYLIST:Synced Favorites\nAlbum One\\track-a.flac\nAlbum One/track-b.ogg\n"
	if err := os.WriteFile(m3uPath, []byte(m3uContent), 0o644); err != nil {
		t.Fatal(err)
	}

	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	dbh, err := dbsqlite.Open(filepath.Join(data, "scan.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = dbh.Close() }()
	if err := dbsqlite.Apply(dbh, log); err != nil {
		t.Fatal(err)
	}
	store, err := db.NewStore(dbh)
	if err != nil {
		t.Fatal(err)
	}

	// Seed an admin user so M3U auto-sync has an owner
	adminUser := &db.UserModel{
		ID:        "admin-1",
		UserName:  "admin",
		Password:  "hash",
		RoleAdmin: true,
		CreatedAt: time.Now(),
		UpdatedAt: time.Now(),
	}
	if err := store.Users.CreateUser(ctx, adminUser); err != nil {
		t.Fatal(err)
	}
	// Seed a user-created playlist (source_path IS NULL) that MUST never be touched by scanner
	userPL := &db.PlaylistModel{
		ID:      "user-pl-1",
		OwnerID: adminUser.ID,
		Name:    "Handcrafted Playlist",
		Public:  false,
	}
	if err := store.Playlists.CreatePlaylist(ctx, userPL, nil); err != nil {
		t.Fatal(err)
	}

	eng := New(store, []string{libDir}, 2, 10, data, log)
	eng.SetReplayGain(false, "")
	if _, err := eng.Start(ctx); err != nil {
		t.Fatal(err)
	}
	eng.Wait()

	// 1. Verify CUE sheet did NOT duplicate media_file rows and DID attach chapters to track-a.flac
	exactIdx, _, err := store.Tracks.GetTrackPathIndex(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(exactIdx) != 2 {
		t.Fatalf("expected 2 media_file rows (no duplicate from .cue), got %d", len(exactIdx))
	}
	trackAID := exactIdx[trackA]
	chapters, err := store.Tracks.GetTrackChapters(ctx, trackAID)
	if err != nil {
		t.Fatal(err)
	}
	if len(chapters) != 2 {
		t.Fatalf("expected 2 cue chapters on track-a.flac, got %d", len(chapters))
	}
	if chapters[0].Title != "Movement I" || chapters[0].Source != "cue" || chapters[1].Title != "Movement II" {
		t.Fatalf("unexpected cue chapters: %+v", chapters)
	}

	// 2. Verify M3U8 playlist was synced with both tracks
	syncedPL, err := store.Playlists.GetPlaylistBySourcePath(ctx, filepath.Clean(m3uPath))
	if err != nil || syncedPL == nil {
		t.Fatalf("expected synced playlist for %s, err=%v", m3uPath, err)
	}
	if syncedPL.Name != "Synced Favorites" || syncedPL.SongCount != 2 {
		t.Fatalf("synced playlist = %+v, want name='Synced Favorites' songCount=2", syncedPL)
	}

	// 3. Edit M3U8 (rename & keep only 1 track) and rescan -> playlist updates in place
	updatedM3U := "#EXTM3U\n#PLAYLIST:Synced Updated\nAlbum One/track-a.flac\n"
	if err := os.WriteFile(m3uPath, []byte(updatedM3U), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.Start(ctx); err != nil {
		t.Fatal(err)
	}
	eng.Wait()

	syncedPL2, err := store.Playlists.GetPlaylistBySourcePath(ctx, filepath.Clean(m3uPath))
	if err != nil || syncedPL2 == nil {
		t.Fatalf("expected updated synced playlist, err=%v", err)
	}
	if syncedPL2.ID != syncedPL.ID || syncedPL2.Name != "Synced Updated" || syncedPL2.SongCount != 1 {
		t.Fatalf("updated synced playlist = %+v, want id=%s name='Synced Updated' songCount=1", syncedPL2, syncedPL.ID)
	}

	// 4. Delete M3U8 and rescan -> synced playlist cleaned up, user-created playlist untouched!
	if err := os.Remove(m3uPath); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.Start(ctx); err != nil {
		t.Fatal(err)
	}
	eng.Wait()

	syncedPL3, err := store.Playlists.GetPlaylistBySourcePath(ctx, filepath.Clean(m3uPath))
	if err != nil {
		t.Fatal(err)
	}
	if syncedPL3 != nil {
		t.Fatalf("expected deleted M3U8 playlist to be cleaned up, still found %+v", syncedPL3)
	}
	stillUserPL, err := store.Playlists.GetPlaylist(ctx, userPL.ID)
	if err != nil || stillUserPL == nil || stillUserPL.Name != "Handcrafted Playlist" {
		t.Fatalf("user-created playlist must remain untouched, got %+v err=%v", stillUserPL, err)
	}
}
