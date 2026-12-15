package server

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/pulsar-dt/onzoku/internal/db"
	"github.com/pulsar-dt/onzoku/internal/integrations"
	"github.com/pulsar-dt/onzoku/internal/subsonic"
)

// TestPermissionSplitLyricsLibraryScoped verifies that non-admin users can use
// lyricsTrace, lyrics/raw, lyrics/save, and lyrics/refetch on tracks in their
// accessible libraries, and are rejected on tracks in inaccessible libraries.
func TestPermissionSplitLyricsLibraryScoped(t *testing.T) {
	base, _, _ := startProviderMock(t)
	srv := newTestServer(t)
	srv.lyricProv = newTestLyricsProvider(base, t.TempDir())

	_, adminKey, libB := seedLibraryUser(t, srv, "lyradmin", true)
	_, userKey, libA := seedLibraryUser(t, srv, "lyruser", false)

	ctx := context.Background()
	seedTrack := func(libID int, artist, title string) (string, string) {
		dir := t.TempDir()
		audioPath := filepath.Join(dir, title+".flac")
		if err := os.WriteFile(audioPath, []byte("fake-audio"), 0o644); err != nil {
			t.Fatal(err)
		}
		artistID := subsonic.GenerateID()
		if err := srv.store.Scanner.UpsertArtist(ctx, artistID, artist, artist); err != nil {
			t.Fatal(err)
		}
		albumID := subsonic.GenerateID()
		if err := srv.store.Scanner.CreateAlbum(ctx, albumID, libID, "Album "+title, "Album "+title); err != nil {
			t.Fatal(err)
		}
		trackID := "t-" + subsonic.GenerateID()
		tm := &db.TrackModel{
			ID: trackID, LibraryID: sql.NullInt64{Int64: int64(libID), Valid: true},
			FolderID: dir, Path: audioPath,
			Title: title, Artist: artist,
			ArtistID: sql.NullString{String: artistID, Valid: true},
			Album:    "Album " + title, AlbumID: sql.NullString{String: albumID, Valid: true},
			AlbumArtist: artist, Genre: "Pop", Year: 2024, TrackNumber: 1, DiscNumber: 1,
			SortTitle: title, SortName: title,
			DisplayArtist: artist, DisplayAlbumArtist: artist,
			Suffix: "flac", Size: 1000, Duration: 2.0, BitRate: 900,
			SampleRate: 44100, Channels: 1, BitDepth: 16,
			BirthTime: sql.NullTime{Time: time.Now(), Valid: true}, Lyrics: []byte("[]"),
		}
		if err := srv.store.Tracks.CreateTrack(ctx, tm); err != nil {
			t.Fatal(err)
		}
		return trackID, dir
	}

	trackA, _ := seedTrack(libA, "Test Artist", "Track E")
	trackB, _ := seedTrack(libB, "Other Artist", "Track Other")

	authQ := func(key string) string {
		return "apiKey=" + key + "&v=1.16.1&c=test&f=json"
	}
	doReq := func(method, path string, body io.Reader, contentType string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "http://localhost"+path, body)
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
		}
		w := httptest.NewRecorder()
		srv.Router().ServeHTTP(w, req)
		return w
	}

	// Non-admin ALLOWED on accessible library (libA) for trace, raw, save, refetch.
	if r := callREST(t, srv, http.MethodGet, "onzoku/lyricsTrace?"+testQS+"&apiKey="+userKey+"&id="+trackA); r.Status != "ok" || r.OnzokuLyricsTrace == nil || r.OnzokuLyricsTrace.ID != trackA {
		t.Fatalf("non-admin lyricsTrace on accessible trackA = %+v, want ok", r)
	}
	if w := doReq(http.MethodGet, "/rest/onzoku/lyrics/raw?id="+trackA+"&"+authQ(userKey), nil, ""); w.Code != http.StatusOK {
		t.Fatalf("non-admin lyrics/raw on trackA = %d %s, want 200", w.Code, w.Body.String())
	}
	saveBody, _ := json.Marshal(map[string]string{
		"id":  trackA,
		"lrc": "[00:01.00]Hello from user library\n",
	})
	if w := doReq(http.MethodPost, "/rest/onzoku/lyrics/save?"+authQ(userKey), bytes.NewReader(saveBody), "application/json"); w.Code != http.StatusOK {
		t.Fatalf("non-admin lyrics/save on trackA = %d %s, want 200", w.Code, w.Body.String())
	}
	refetchBody, _ := json.Marshal(map[string]string{"id": trackA})
	if w := doReq(http.MethodPost, "/rest/onzoku/lyrics/refetch?"+authQ(userKey), bytes.NewReader(refetchBody), "application/json"); w.Code != http.StatusOK {
		t.Fatalf("non-admin lyrics/refetch on trackA = %d %s, want 200", w.Code, w.Body.String())
	}

	// Non-admin REJECTED on inaccessible library (libB) for trace, raw, save, refetch.
	if r := callREST(t, srv, http.MethodGet, "onzoku/lyricsTrace?"+testQS+"&apiKey="+userKey+"&id="+trackB); r.Status != "failed" || r.Error == nil || (r.Error.Code != subsonic.ErrDataNotFound && r.Error.Code != subsonic.ErrForbidden) {
		t.Fatalf("non-admin lyricsTrace on inaccessible trackB = %+v, want ErrDataNotFound or ErrForbidden", r)
	}
	if w := doReq(http.MethodGet, "/rest/onzoku/lyrics/raw?id="+trackB+"&"+authQ(userKey), nil, ""); w.Code != http.StatusNotFound && w.Code != http.StatusForbidden {
		t.Fatalf("non-admin lyrics/raw on trackB = %d %s, want 404 or 403", w.Code, w.Body.String())
	}
	saveBodyB, _ := json.Marshal(map[string]string{
		"id":  trackB,
		"lrc": "[00:01.00]Unauthorized\n",
	})
	if w := doReq(http.MethodPost, "/rest/onzoku/lyrics/save?"+authQ(userKey), bytes.NewReader(saveBodyB), "application/json"); w.Code != http.StatusNotFound && w.Code != http.StatusForbidden {
		t.Fatalf("non-admin lyrics/save on trackB = %d %s, want 404 or 403", w.Code, w.Body.String())
	}
	refetchBodyB, _ := json.Marshal(map[string]string{"id": trackB})
	if w := doReq(http.MethodPost, "/rest/onzoku/lyrics/refetch?"+authQ(userKey), bytes.NewReader(refetchBodyB), "application/json"); w.Code != http.StatusNotFound && w.Code != http.StatusForbidden {
		t.Fatalf("non-admin lyrics/refetch on trackB = %d %s, want 404 or 403", w.Code, w.Body.String())
	}

	// Admin ALLOWED on trackB.
	if r := callREST(t, srv, http.MethodGet, "onzoku/lyricsTrace?"+testQS+"&apiKey="+adminKey+"&id="+trackB); r.Status != "ok" {
		t.Fatalf("admin lyricsTrace on trackB = %+v, want ok", r)
	}
}

// TestPermissionSplitSonicPerLibrary verifies per-library scoping on sonic/status
// and sonic/analyze, while keeping install/uninstall/config/stop admin-only.
func TestPermissionSplitSonicPerLibrary(t *testing.T) {
	srv := newTestServer(t)
	_, adminKey, libB := seedLibraryUser(t, srv, "sonicadm", true)
	_, userKey, libA := seedLibraryUser(t, srv, "sonicu", false)

	// Also create a non-admin user with zero accessible libraries.
	noLibUserID := subsonic.GenerateID()
	ctx := context.Background()
	if err := srv.store.Users.CreateUser(ctx, &db.UserModel{
		ID:       noLibUserID,
		UserName: "nolibuser",
		Name:     "No Lib",
		Password: "secret",
	}); err != nil {
		t.Fatal(err)
	}
	noLibKey := "nolibuser-key"
	if err := srv.store.Users.CreateAPIKey(ctx, &db.APIKeyModel{
		ID:         subsonic.GenerateID(),
		UserID:     noLibUserID,
		Name:       "test",
		APIKeyHash: subsonic.HashAPIKey(noLibKey),
		CreatedAt:  time.Now(),
	}); err != nil {
		t.Fatal(err)
	}

	runner := &fakeSonicServerRunner{}
	srv.sonic.SetRunner(runner)
	srv.sonic.SetLookPath(func(name string) (string, error) {
		return "/usr/bin/" + name, nil
	})
	srv.sonic.SetThrottle(0)

	// Install fake sonic venv as admin so analyze can run.
	w := callSonicAdmin(t, srv, http.MethodPost, "install", adminKey, nil)
	if env := decodeSubsonic(t, w.Body.Bytes()); env.Status != "ok" {
		t.Fatalf("admin install failed: %+v", env)
	}
	srv.sonic.Wait()

	// Seed tracks in libA (1 analyzed + 1 unanalyzed) and libB (1 analyzed + 1 unanalyzed).
	if err := srv.store.Scanner.UpsertArtist(ctx, "ps-ar-1", "Artist", "Artist"); err != nil {
		t.Fatal(err)
	}
	if err := srv.store.Scanner.CreateAlbum(ctx, "ps-al-a", libA, "Album A", "Album A"); err != nil {
		t.Fatal(err)
	}
	if err := srv.store.Scanner.CreateAlbum(ctx, "ps-al-b", libB, "Album B", "Album B"); err != nil {
		t.Fatal(err)
	}
	seedSonicTrack := func(id string, libID int, albumID, path string) {
		if err := srv.store.Tracks.CreateTrack(ctx, &db.TrackModel{
			ID:                 id,
			LibraryID:          sql.NullInt64{Int64: int64(libID), Valid: true},
			FolderID:           "/music",
			Path:               path,
			Title:              id,
			Artist:             "Artist",
			ArtistID:           sql.NullString{String: "ps-ar-1", Valid: true},
			Album:              albumID,
			AlbumID:            sql.NullString{String: albumID, Valid: true},
			AlbumArtist:        "Artist",
			SortTitle:          id,
			SortName:           id,
			DisplayArtist:      "Artist",
			DisplayAlbumArtist: "Artist",
			Suffix:             "flac",
			Duration:           180,
			Lyrics:             []byte("[]"),
		}); err != nil {
			t.Fatal(err)
		}
	}
	seedSonicTrack("ps-tr-a1", libA, "ps-al-a", "/liba/a1.flac")
	seedSonicTrack("ps-tr-a2", libA, "ps-al-a", "/liba/a2.flac")
	seedSonicTrack("ps-tr-b1", libB, "ps-al-b", "/libb/b1.flac")
	seedSonicTrack("ps-tr-b2", libB, "ps-al-b", "/libb/b2.flac")

	if err := srv.store.Sonic.Upsert(ctx, &db.SonicEmbedding{
		MediaFileID: "ps-tr-a1",
		Embedding:   []float32{1, 0, 0, 0},
		Mood:        "energetic",
		Energy:      0.9,
		Brightness:  0.8,
		BPM:         140,
		AnalyzedAt:  time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	if err := srv.store.Sonic.Upsert(ctx, &db.SonicEmbedding{
		MediaFileID: "ps-tr-b1",
		Embedding:   []float32{0, 1, 0, 0},
		Mood:        "chill",
		Energy:      0.2,
		Brightness:  0.3,
		BPM:         80,
		AnalyzedAt:  time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}

	// 1. Non-admin GET /sonic/status (no libraryId) returns stats scoped ONLY to libA.
	w = callSonicAdmin(t, srv, http.MethodGet, "status", userKey, nil)
	env := decodeSubsonic(t, w.Body.Bytes())
	if env.Status != "ok" || env.SonicStatus == nil || env.SonicStatus.Stats == nil {
		t.Fatalf("user status = %+v", env)
	}
	if env.SonicStatus.Analyzed != 1 || env.SonicStatus.Total != 2 {
		t.Fatalf("user status analyzed=%d total=%d, want 1/2", env.SonicStatus.Analyzed, env.SonicStatus.Total)
	}
	if env.SonicStatus.Stats.AvgBPM != 140 || len(env.SonicStatus.Stats.MoodCounts) != 1 || env.SonicStatus.Stats.MoodCounts[0].Mood != "energetic" {
		t.Fatalf("user status stats leaked other library: %+v", env.SonicStatus.Stats)
	}

	// 2. Non-admin GET /sonic/status?libraryId=libA succeeds; ?libraryId=libB is ErrForbidden.
	w = callSonicAdmin(t, srv, http.MethodGet, "status?libraryId="+strconv.Itoa(libA), userKey, nil)
	if env = decodeSubsonic(t, w.Body.Bytes()); env.Status != "ok" || env.SonicStatus == nil || env.SonicStatus.Total != 2 {
		t.Fatalf("user status?libraryId=libA = %+v", env)
	}
	w = callSonicAdmin(t, srv, http.MethodGet, "status?libraryId="+strconv.Itoa(libB), userKey, nil)
	if env = decodeSubsonic(t, w.Body.Bytes()); env.Status != "failed" || env.Error == nil || env.Error.Code != subsonic.ErrForbidden {
		t.Fatalf("user status?libraryId=libB = %+v, want ErrForbidden", env)
	}

	// 3. Admin GET /sonic/status (no libraryId) sees global stats (2 analyzed / 4 total).
	w = callSonicAdmin(t, srv, http.MethodGet, "status", adminKey, nil)
	env = decodeSubsonic(t, w.Body.Bytes())
	if env.Status != "ok" || env.SonicStatus == nil || env.SonicStatus.Analyzed != 2 || env.SonicStatus.Total != 4 {
		t.Fatalf("admin global status = %+v, want analyzed=2 total=4", env.SonicStatus)
	}
	// Admin GET /sonic/status?libraryId=libB sees only libB stats.
	w = callSonicAdmin(t, srv, http.MethodGet, "status?libraryId="+strconv.Itoa(libB), adminKey, nil)
	env = decodeSubsonic(t, w.Body.Bytes())
	if env.Status != "ok" || env.SonicStatus == nil || env.SonicStatus.Analyzed != 1 || env.SonicStatus.Total != 2 || env.SonicStatus.Stats.AvgBPM != 80 {
		t.Fatalf("admin libB status = %+v, want analyzed=1 total=2 avgBpm=80", env.SonicStatus)
	}

	// 4. Non-admin POST /sonic/analyze targeting inaccessible libB (query and JSON body) -> ErrForbidden.
	w = callSonicAdmin(t, srv, http.MethodPost, "analyze?libraryId="+strconv.Itoa(libB), userKey, nil)
	if env = decodeSubsonic(t, w.Body.Bytes()); env.Status != "failed" || env.Error == nil || env.Error.Code != subsonic.ErrForbidden {
		t.Fatalf("user analyze?libraryId=libB = %+v, want ErrForbidden", env)
	}
	w = callSonicAdmin(t, srv, http.MethodPost, "analyze", userKey, map[string]any{"libraryId": libB})
	if env = decodeSubsonic(t, w.Body.Bytes()); env.Status != "failed" || env.Error == nil || env.Error.Code != subsonic.ErrForbidden {
		t.Fatalf("user analyze JSON libraryId=libB = %+v, want ErrForbidden", env)
	}

	// 5. Non-admin with no accessible libraries POST /sonic/analyze (no libraryId) -> ErrForbidden.
	w = callSonicAdmin(t, srv, http.MethodPost, "analyze", noLibKey, nil)
	if env = decodeSubsonic(t, w.Body.Bytes()); env.Status != "failed" || env.Error == nil || env.Error.Code != subsonic.ErrForbidden {
		t.Fatalf("nolibuser analyze = %+v, want ErrForbidden", env)
	}

	// 6. Non-admin POST /sonic/analyze (no libraryId) analyzes ONLY libA's unanalyzed track (ps-tr-a2),
	//    leaving libB's unanalyzed track (ps-tr-b2) untouched.
	w = callSonicAdmin(t, srv, http.MethodPost, "analyze", userKey, nil)
	if env = decodeSubsonic(t, w.Body.Bytes()); env.Status != "ok" {
		t.Fatalf("user analyze = %+v, want ok", env)
	}
	srv.sonic.Wait()

	if emb, err := srv.store.Sonic.Get(ctx, "ps-tr-a2"); err != nil || emb == nil {
		t.Fatalf("expected ps-tr-a2 to be analyzed, got emb=%v err=%v", emb, err)
	}
	if emb, err := srv.store.Sonic.Get(ctx, "ps-tr-b2"); err != nil || emb != nil {
		t.Fatalf("expected ps-tr-b2 (inaccessible libB) NOT to be analyzed, got emb=%v err=%v", emb, err)
	}

	// 7. Admin POST /sonic/analyze (no libraryId) analyzes remaining global tracks (ps-tr-b2).
	w = callSonicAdmin(t, srv, http.MethodPost, "analyze", adminKey, nil)
	if env = decodeSubsonic(t, w.Body.Bytes()); env.Status != "ok" {
		t.Fatalf("admin analyze = %+v, want ok", env)
	}
	srv.sonic.Wait()

	if emb, err := srv.store.Sonic.Get(ctx, "ps-tr-b2"); err != nil || emb == nil {
		t.Fatalf("expected ps-tr-b2 to be analyzed by admin, got emb=%v err=%v", emb, err)
	}

	// 8. Admin-only sonic endpoints remain ErrForbidden for non-admin.
	for _, tc := range []struct {
		endpoint string
		body     any
	}{
		{"install", nil},
		{"uninstall", nil},
		{"config", map[string]bool{"enabled": true}},
		{"stop", nil},
	} {
		w = callSonicAdmin(t, srv, http.MethodPost, tc.endpoint, userKey, tc.body)
		if env = decodeSubsonic(t, w.Body.Bytes()); env.Status != "failed" || env.Error == nil || env.Error.Code != subsonic.ErrForbidden {
			t.Fatalf("non-admin /sonic/%s = %+v, want ErrForbidden", tc.endpoint, env)
		}
	}
}

// TestPermissionSplitListenBrainzAndMusicBrainz verifies non-admins can manage their own
// ListenBrainz link/unlink/sync/status, cannot act on another user, and can trigger
// MusicBrainz enrichment scoped to their accessible libraries (and not inaccessible ones).
func TestPermissionSplitListenBrainzAndMusicBrainz(t *testing.T) {
	lbSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/1/validate-token" && r.Header.Get("Authorization") == "Token lb-valid" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code":      200,
				"message":   "Token valid.",
				"valid":     true,
				"user_name": "lb_alice",
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code":  200,
			"valid": false,
		})
	}))
	defer lbSrv.Close()

	mbSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"artists":[],"release-groups":[],"releases":[]}`))
	}))
	defer mbSrv.Close()

	srv := newTestServer(t)
	srv.listenBz = integrations.NewListenBrainzClient(lbSrv.URL)
	srv.mb.BaseURL = mbSrv.URL
	srv.mb.WikipediaBase = mbSrv.URL
	srv.mb.WikidataBase = mbSrv.URL
	srv.mb.Limiter = nil

	_, adminKey, libAdmin := seedLibraryUser(t, srv, "intadmin", true)
	_, bobKey, libBob := seedLibraryUser(t, srv, "intbob", false)

	// Seed one artist + album + track in libAdmin and one in libBob.
	ctx := context.Background()
	seedMBItem := func(libID int, artistID, artistName, albumID, albumName, trackID string) {
		if err := srv.store.Scanner.UpsertArtist(ctx, artistID, artistName, artistName); err != nil {
			t.Fatal(err)
		}
		if err := srv.store.Scanner.CreateAlbum(ctx, albumID, libID, albumName, albumName); err != nil {
			t.Fatal(err)
		}
		if err := srv.store.Tracks.CreateTrack(ctx, &db.TrackModel{
			ID:                 trackID,
			LibraryID:          sql.NullInt64{Int64: int64(libID), Valid: true},
			FolderID:           "/music",
			Path:               "/music/" + trackID + ".flac",
			Title:              trackID,
			Artist:             artistName,
			ArtistID:           sql.NullString{String: artistID, Valid: true},
			Album:              albumName,
			AlbumID:            sql.NullString{String: albumID, Valid: true},
			AlbumArtist:        artistName,
			SortTitle:          trackID,
			SortName:           trackID,
			DisplayArtist:      artistName,
			DisplayAlbumArtist: artistName,
			Suffix:             "flac",
			Duration:           180,
			Lyrics:             []byte("[]"),
		}); err != nil {
			t.Fatal(err)
		}
	}
	seedMBItem(libAdmin, "mb-ar-admin", "Admin Artist", "mb-al-admin", "Admin Album", "mb-tr-admin")
	seedMBItem(libBob, "mb-ar-bob", "Bob Artist", "mb-al-bob", "Bob Album", "mb-tr-bob")

	// Non-admin (alice) can view own integrations, link, sync, unlink.
	if r := callREST(t, srv, http.MethodGet, "onzoku/integrations?"+testQS+"&apiKey=alice-key-1"); r.Status != "ok" {
		t.Fatalf("alice own integrations = %+v", r)
	}
	if r := callREST(t, srv, http.MethodPost, "onzoku/integrations/listenBrainz/link?"+testQS+"&apiKey=alice-key-1&token=lb-valid"); r.Status != "ok" || r.ListenBrainzLink == nil || r.ListenBrainzLink.Username != "lb_alice" {
		t.Fatalf("alice own lb link = %+v", r)
	}
	if r := callREST(t, srv, http.MethodPost, "onzoku/integrations/listenBrainz/sync?"+testQS+"&apiKey=alice-key-1"); r.Status != "ok" {
		t.Fatalf("alice own lb sync = %+v", r)
	}

	// Non-admin cannot view/link/sync/unlink another user (or probe nonexistent usernames).
	for _, ep := range []string{
		"onzoku/integrations?" + testQS + "&apiKey=" + bobKey + "&user=alice",
		"onzoku/integrations?" + testQS + "&apiKey=" + bobKey + "&user=doesnotexist",
		"onzoku/integrations/listenBrainz/link?" + testQS + "&apiKey=" + bobKey + "&user=alice&token=lb-valid",
		"onzoku/integrations/listenBrainz/sync?" + testQS + "&apiKey=" + bobKey + "&user=alice",
		"onzoku/integrations/listenBrainz/unlink?" + testQS + "&apiKey=" + bobKey + "&user=alice",
	} {
		if r := callREST(t, srv, http.MethodPost, ep); r.Status != "failed" || r.Error == nil || r.Error.Code != subsonic.ErrForbidden {
			t.Fatalf("bob cross-user %s = %+v, want ErrForbidden", ep, r)
		}
	}

	// Non-admin can unlink own ListenBrainz.
	if r := callREST(t, srv, http.MethodPost, "onzoku/integrations/listenBrainz/unlink?"+testQS+"&apiKey=alice-key-1"); r.Status != "ok" {
		t.Fatalf("alice own lb unlink = %+v", r)
	}

	// Integrations status counts are scoped by libraryId / user's accessible libraries.
	if r := callREST(t, srv, http.MethodGet, "onzoku/integrations?"+testQS+"&apiKey="+bobKey); r.Status != "ok" || r.Integrations == nil || r.Integrations.ArtistInfo == nil || r.Integrations.AlbumInfo == nil || r.Integrations.ArtistInfo.Total != 1 || r.Integrations.AlbumInfo.Total != 1 {
		t.Fatalf("bob integrations (default scope) = %+v, want artist/album total=1", r)
	}
	if r := callREST(t, srv, http.MethodGet, "onzoku/integrations?"+testQS+"&apiKey="+bobKey+"&libraryId="+strconv.Itoa(libBob)); r.Status != "ok" || r.Integrations == nil || r.Integrations.ArtistInfo.Total != 1 || r.Integrations.AlbumInfo.Total != 1 {
		t.Fatalf("bob integrations?libraryId=libBob = %+v, want artist/album total=1", r)
	}
	if r := callREST(t, srv, http.MethodGet, "onzoku/integrations?"+testQS+"&apiKey="+bobKey+"&libraryId="+strconv.Itoa(libAdmin)); r.Status != "failed" || r.Error == nil || r.Error.Code != subsonic.ErrForbidden {
		t.Fatalf("bob integrations?libraryId=libAdmin = %+v, want ErrForbidden", r)
	}
	if r := callREST(t, srv, http.MethodGet, "onzoku/integrations?"+testQS+"&apiKey="+adminKey); r.Status != "ok" || r.Integrations == nil || r.Integrations.ArtistInfo.Total != 2 || r.Integrations.AlbumInfo.Total != 2 {
		t.Fatalf("admin integrations (global) = %+v, want artist/album total=2", r)
	}
	if r := callREST(t, srv, http.MethodGet, "onzoku/integrations?"+testQS+"&apiKey="+adminKey+"&libraryId="+strconv.Itoa(libAdmin)); r.Status != "ok" || r.Integrations == nil || r.Integrations.ArtistInfo.Total != 1 || r.Integrations.AlbumInfo.Total != 1 {
		t.Fatalf("admin integrations?libraryId=libAdmin = %+v, want artist/album total=1", r)
	}

	// Non-admin with no accessible libraries (alice) gets ErrForbidden on MusicBrainz pass.
	for _, ep := range []string{
		"onzoku/integrations/musicBrainz/artistInfo?" + testQS + "&apiKey=alice-key-1",
		"onzoku/integrations/musicBrainz/albumInfo?" + testQS + "&apiKey=alice-key-1",
	} {
		if r := callREST(t, srv, http.MethodPost, ep); r.Status != "failed" || r.Error == nil || r.Error.Code != subsonic.ErrForbidden {
			t.Fatalf("alice (no libs) %s = %+v, want ErrForbidden", ep, r)
		}
	}

	// Non-admin (bob) gets ErrForbidden when targeting an inaccessible libraryId (query and JSON body).
	for _, ep := range []string{
		"onzoku/integrations/musicBrainz/artistInfo?" + testQS + "&apiKey=" + bobKey + "&libraryId=" + strconv.Itoa(libAdmin),
		"onzoku/integrations/musicBrainz/albumInfo?" + testQS + "&apiKey=" + bobKey + "&libraryId=" + strconv.Itoa(libAdmin),
	} {
		if r := callREST(t, srv, http.MethodPost, ep); r.Status != "failed" || r.Error == nil || r.Error.Code != subsonic.ErrForbidden {
			t.Fatalf("bob inaccessible libraryId %s = %+v, want ErrForbidden", ep, r)
		}
	}
	for _, ep := range []string{"artistInfo", "albumInfo"} {
		body, _ := json.Marshal(map[string]int{"libraryId": libAdmin})
		req := httptest.NewRequest(http.MethodPost, "http://localhost/rest/onzoku/integrations/musicBrainz/"+ep+"?"+testQS+"&apiKey="+bobKey, bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		srv.Router().ServeHTTP(w, req)
		env := decodeSubsonic(t, w.Body.Bytes())
		if env.Status != "failed" || env.Error == nil || env.Error.Code != subsonic.ErrForbidden {
			t.Fatalf("bob JSON libraryId=libAdmin /%s = %+v, want ErrForbidden", ep, env)
		}
	}

	// Non-admin (bob) CAN trigger MusicBrainz artistInfo and albumInfo enrichment scoped to libBob,
	// leaving libAdmin untouched.
	for _, ep := range []string{
		"onzoku/integrations/musicBrainz/artistInfo?" + testQS + "&apiKey=" + bobKey + "&libraryId=" + strconv.Itoa(libBob),
		"onzoku/integrations/musicBrainz/albumInfo?" + testQS + "&apiKey=" + bobKey + "&libraryId=" + strconv.Itoa(libBob),
	} {
		if r := callREST(t, srv, http.MethodPost, ep); r.Status != "ok" {
			t.Fatalf("bob musicBrainz %s = %+v, want ok", ep, r)
		}
	}
	srv.artistInfo.Wait()
	srv.albumInfo.Wait()

	if st, err := srv.store.Integrations.GetMBArtistInfo(ctx, "mb-ar-bob"); err != nil || st == "" {
		t.Fatalf("expected mb-ar-bob to be processed, got status=%q err=%v", st, err)
	}
	if st, err := srv.store.Integrations.GetMBAlbumInfo(ctx, "mb-al-bob"); err != nil || st == "" {
		t.Fatalf("expected mb-al-bob to be processed, got status=%q err=%v", st, err)
	}
	if st, err := srv.store.Integrations.GetMBArtistInfo(ctx, "mb-ar-admin"); err != nil || st != "" {
		t.Fatalf("expected mb-ar-admin (inaccessible libAdmin) NOT to be processed, got status=%q err=%v", st, err)
	}
	if st, err := srv.store.Integrations.GetMBAlbumInfo(ctx, "mb-al-admin"); err != nil || st != "" {
		t.Fatalf("expected mb-al-admin (inaccessible libAdmin) NOT to be processed, got status=%q err=%v", st, err)
	}

	// Admin CAN trigger global MusicBrainz enrichment, processing remaining libAdmin items.
	for _, ep := range []string{
		"onzoku/integrations/musicBrainz/artistInfo?" + testQS + "&apiKey=" + adminKey,
		"onzoku/integrations/musicBrainz/albumInfo?" + testQS + "&apiKey=" + adminKey,
	} {
		if r := callREST(t, srv, http.MethodPost, ep); r.Status != "ok" {
			t.Fatalf("admin musicBrainz %s = %+v, want ok", ep, r)
		}
	}
	srv.artistInfo.Wait()
	srv.albumInfo.Wait()

	if st, err := srv.store.Integrations.GetMBArtistInfo(ctx, "mb-ar-admin"); err != nil || st == "" {
		t.Fatalf("expected mb-ar-admin to be processed by admin, got status=%q err=%v", st, err)
	}
	if st, err := srv.store.Integrations.GetMBAlbumInfo(ctx, "mb-al-admin"); err != nil || st == "" {
		t.Fatalf("expected mb-al-admin to be processed by admin, got status=%q err=%v", st, err)
	}

	// Admin CAN act on another user's ListenBrainz.
	if r := callREST(t, srv, http.MethodPost, "onzoku/integrations/listenBrainz/link?"+testQS+"&apiKey="+adminKey+"&user=intbob&token=lb-valid"); r.Status != "ok" {
		t.Fatalf("admin link for intbob = %+v", r)
	}
	if r := callREST(t, srv, http.MethodPost, "onzoku/integrations/listenBrainz/unlink?"+testQS+"&apiKey="+adminKey+"&user=intbob"); r.Status != "ok" {
		t.Fatalf("admin unlink for intbob = %+v", r)
	}
}

// TestPermissionSplitPersonalAPIKeys verifies per-user API key management for non-admins
// and full access for admins.
func TestPermissionSplitPersonalAPIKeys(t *testing.T) {
	srv := newTestServer(t)
	_, adminKey, _ := seedLibraryUser(t, srv, "keyadmin", true)
	_, bobKey, _ := seedLibraryUser(t, srv, "keybob", false)

	// 1. Non-admin creates own API keys (defaulting to self and explicitly passing own username).
	c1 := callREST(t, srv, http.MethodPost, "onzoku/apiKey?"+testQS+"&apiKey="+bobKey+"&action=create&name=bob-key-1")
	if c1.Status != "ok" || c1.OnzokuAPIKeys == nil || len(c1.OnzokuAPIKeys.APIKey) != 1 || c1.OnzokuAPIKeys.APIKey[0].User != "keybob" {
		t.Fatalf("bob create own key = %+v", c1)
	}
	bobCreatedID1 := c1.OnzokuAPIKeys.APIKey[0].ID

	c2 := callREST(t, srv, http.MethodPost, "onzoku/apiKey?"+testQS+"&apiKey="+bobKey+"&action=create&name=bob-key-2&user=keybob")
	if c2.Status != "ok" || c2.OnzokuAPIKeys == nil || len(c2.OnzokuAPIKeys.APIKey) != 1 {
		t.Fatalf("bob create own key with user=keybob = %+v", c2)
	}
	bobCreatedID2 := c2.OnzokuAPIKeys.APIKey[0].ID

	// 2. Non-admin CANNOT create API key for another user.
	for _, param := range []string{"user=alice", "username=keyadmin"} {
		if r := callREST(t, srv, http.MethodPost, "onzoku/apiKey?"+testQS+"&apiKey="+bobKey+"&action=create&name=stolen&"+param); r.Status != "failed" || r.Error == nil || r.Error.Code != subsonic.ErrForbidden {
			t.Fatalf("bob create with %s = %+v, want ErrForbidden", param, r)
		}
	}

	// 3. Non-admin list returns ONLY own keys, and rejects filtering by another user.
	bobList := callREST(t, srv, http.MethodGet, "onzoku/apiKey?"+testQS+"&apiKey="+bobKey+"&action=list")
	if bobList.Status != "ok" || bobList.OnzokuAPIKeys == nil || len(bobList.OnzokuAPIKeys.APIKey) < 2 {
		t.Fatalf("bob list = %+v", bobList)
	}
	for _, k := range bobList.OnzokuAPIKeys.APIKey {
		if k.User != "keybob" {
			t.Fatalf("bob list leaked key belonging to %q: %+v", k.User, k)
		}
	}
	if r := callREST(t, srv, http.MethodGet, "onzoku/apiKey?"+testQS+"&apiKey="+bobKey+"&action=list&user=alice"); r.Status != "failed" || r.Error == nil || r.Error.Code != subsonic.ErrForbidden {
		t.Fatalf("bob list?user=alice = %+v, want ErrForbidden", r)
	}

	// 4. Admin creates a key for alice; bob CANNOT revoke/delete it.
	aliceCreated := callREST(t, srv, http.MethodPost, "onzoku/apiKey?"+testQS+"&apiKey="+adminKey+"&action=create&name=alice-extra&user=alice")
	if aliceCreated.Status != "ok" || aliceCreated.OnzokuAPIKeys == nil || len(aliceCreated.OnzokuAPIKeys.APIKey) != 1 {
		t.Fatalf("admin create for alice = %+v", aliceCreated)
	}
	aliceKeyID := aliceCreated.OnzokuAPIKeys.APIKey[0].ID

	for _, act := range []string{"revoke", "delete"} {
		if r := callREST(t, srv, http.MethodPost, "onzoku/apiKey?"+testQS+"&apiKey="+bobKey+"&action="+act+"&id="+url.QueryEscape(aliceKeyID)); r.Status != "failed" || r.Error == nil || r.Error.Code != subsonic.ErrForbidden {
			t.Fatalf("bob %s alice's key = %+v, want ErrForbidden", act, r)
		}
	}

	// 5. Non-admin CAN revoke and delete own keys.
	if r := callREST(t, srv, http.MethodPost, "onzoku/apiKey?"+testQS+"&apiKey="+bobKey+"&action=revoke&id="+url.QueryEscape(bobCreatedID1)); r.Status != "ok" {
		t.Fatalf("bob revoke own key = %+v", r)
	}
	if r := callREST(t, srv, http.MethodPost, "onzoku/apiKey?"+testQS+"&apiKey="+bobKey+"&action=delete&id="+url.QueryEscape(bobCreatedID2)); r.Status != "ok" {
		t.Fatalf("bob delete own key = %+v", r)
	}

	// 6. Admin list sees all users' keys, and admin list?user=alice filters to alice.
	adminAll := callREST(t, srv, http.MethodGet, "onzoku/apiKey?"+testQS+"&apiKey="+adminKey+"&action=list")
	if adminAll.Status != "ok" || adminAll.OnzokuAPIKeys == nil {
		t.Fatalf("admin list = %+v", adminAll)
	}
	usersSeen := map[string]bool{}
	for _, k := range adminAll.OnzokuAPIKeys.APIKey {
		usersSeen[k.User] = true
	}
	if !usersSeen["alice"] || !usersSeen["keybob"] || !usersSeen["keyadmin"] {
		t.Fatalf("admin list expected keys from alice, keybob, keyadmin; saw %v", usersSeen)
	}
	adminFiltered := callREST(t, srv, http.MethodGet, "onzoku/apiKey?"+testQS+"&apiKey="+adminKey+"&action=list&user=alice")
	if adminFiltered.Status != "ok" || adminFiltered.OnzokuAPIKeys == nil || len(adminFiltered.OnzokuAPIKeys.APIKey) == 0 {
		t.Fatalf("admin list?user=alice = %+v", adminFiltered)
	}
	for _, k := range adminFiltered.OnzokuAPIKeys.APIKey {
		if k.User != "alice" {
			t.Fatalf("admin list?user=alice returned key for %q", k.User)
		}
	}

	// 7. Admin CAN revoke alice's key.
	if r := callREST(t, srv, http.MethodPost, "onzoku/apiKey?"+testQS+"&apiKey="+adminKey+"&action=revoke&id="+url.QueryEscape(aliceKeyID)); r.Status != "ok" {
		t.Fatalf("admin revoke alice's key = %+v", r)
	}
}
