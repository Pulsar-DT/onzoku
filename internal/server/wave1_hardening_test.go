package server

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pulsar-dt/onzoku/internal/db"
	"github.com/pulsar-dt/onzoku/internal/podcast"
	"github.com/pulsar-dt/onzoku/internal/subsonic"
)

func TestMetadataCacheInvalidationOnStarRateScrobble(t *testing.T) {
	srv := newTestServer(t)
	defer srv.Shutdown()
	ctx := context.Background()

	userID, apiKey, libID := seedLibraryUser(t, srv, "cacheuser", false)

	artistID := "ar-cache-1"
	albumID := "al-cache-1"
	trackID := "tr-cache-1"

	if err := srv.store.Scanner.UpsertArtist(ctx, artistID, "Cache Artist", "Cache Artist"); err != nil {
		t.Fatal(err)
	}
	if err := srv.store.Scanner.CreateAlbum(ctx, albumID, libID, "Cache Album", "Cache Album"); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.store.DB().ExecContext(ctx,
		`UPDATE album SET album_artist_id = ?, album_artist = ?, song_count = 1 WHERE id = ?`,
		artistID, "Cache Artist", albumID,
	); err != nil {
		t.Fatal(err)
	}
	if err := srv.store.Tracks.CreateTrack(ctx, &db.TrackModel{
		ID:        trackID,
		LibraryID: sql.NullInt64{Int64: int64(libID), Valid: true},
		Path:      filepath.Join(t.TempDir(), "track1.flac"),
		Title:     "Cache Song",
		Album:     "Cache Album",
		AlbumID:   sql.NullString{String: albumID, Valid: true},
		Artist:    "Cache Artist",
		ArtistID:  sql.NullString{String: artistID, Valid: true},
		Suffix:    "flac",
		Duration:  200,
		Lyrics:    []byte("[]"),
	}); err != nil {
		t.Fatal(err)
	}

	qs := testQS + "&apiKey=" + apiKey

	// Warm track, album, and artist metadata caches.
	if resp := callREST(t, srv, http.MethodGet, "getSong.view?"+qs+"&id="+trackID); resp.Status != "ok" || resp.Song == nil || resp.Song.Starred != "" {
		t.Fatalf("initial getSong = %+v", resp)
	}
	if resp := callREST(t, srv, http.MethodGet, "getAlbum.view?"+qs+"&id="+albumID); resp.Status != "ok" || resp.Album == nil || len(resp.Album.Song) != 1 || resp.Album.Song[0].Starred != "" {
		t.Fatalf("initial getAlbum = %+v", resp)
	}
	if resp := callREST(t, srv, http.MethodGet, "getArtist.view?"+qs+"&id="+artistID); resp.Status != "ok" || resp.Artist == nil || len(resp.Artist.Album) != 1 {
		t.Fatalf("initial getArtist = %+v", resp)
	}

	// 1. Star track -> cached getAlbum & getSong must immediately reflect starred!
	if resp := callREST(t, srv, http.MethodGet, "star.view?"+qs+"&id="+trackID); resp.Status != "ok" {
		t.Fatalf("star track = %+v", resp)
	}
	if resp := callREST(t, srv, http.MethodGet, "getAlbum.view?"+qs+"&id="+albumID); resp.Album == nil || resp.Album.Song[0].Starred == "" {
		t.Fatalf("getAlbum after star track remained stale: %+v", resp.Album)
	}
	if resp := callREST(t, srv, http.MethodGet, "getSong.view?"+qs+"&id="+trackID); resp.Song == nil || resp.Song.Starred == "" {
		t.Fatalf("getSong after star track remained stale: %+v", resp.Song)
	}

	// 2. Unstar track -> cached getAlbum immediately reflects unstarred!
	if resp := callREST(t, srv, http.MethodGet, "unstar.view?"+qs+"&id="+trackID); resp.Status != "ok" {
		t.Fatalf("unstar track = %+v", resp)
	}
	if resp := callREST(t, srv, http.MethodGet, "getAlbum.view?"+qs+"&id="+albumID); resp.Album == nil || resp.Album.Song[0].Starred != "" {
		t.Fatalf("getAlbum after unstar track remained stale: %+v", resp.Album)
	}

	// 3. Rate track -> cached getAlbum immediately reflects new userRating!
	if resp := callREST(t, srv, http.MethodGet, "setRating.view?"+qs+"&id="+trackID+"&rating=5"); resp.Status != "ok" {
		t.Fatalf("setRating track = %+v", resp)
	}
	if resp := callREST(t, srv, http.MethodGet, "getAlbum.view?"+qs+"&id="+albumID); resp.Album == nil || resp.Album.Song[0].UserRating != 5 {
		t.Fatalf("getAlbum after setRating track = %+v, want song userRating=5", resp.Album)
	}

	// 4. Scrobble track -> cached getAlbum & getSong immediately reflect incremented playCount!
	if resp := callREST(t, srv, http.MethodGet, "scrobble.view?"+qs+"&id="+trackID); resp.Status != "ok" {
		t.Fatalf("scrobble track = %+v", resp)
	}
	if resp := callREST(t, srv, http.MethodGet, "getAlbum.view?"+qs+"&id="+albumID); resp.Album == nil || resp.Album.Song[0].PlayCount != 1 {
		t.Fatalf("getAlbum after scrobble remained stale: %+v", resp.Album)
	}

	// 5. Star and rate album -> cached getArtist immediately reflects album starred & userRating!
	_ = callREST(t, srv, http.MethodGet, "getArtist.view?"+qs+"&id="+artistID) // re-warm artist cache
	if resp := callREST(t, srv, http.MethodGet, "star.view?"+qs+"&albumId="+albumID); resp.Status != "ok" {
		t.Fatalf("star album = %+v", resp)
	}
	if resp := callREST(t, srv, http.MethodGet, "getArtist.view?"+qs+"&id="+artistID); resp.Artist == nil || resp.Artist.Album[0].Starred == "" {
		t.Fatalf("getArtist after star album remained stale: %+v", resp.Artist)
	}
	if resp := callREST(t, srv, http.MethodGet, "setRating.view?"+qs+"&id="+albumID+"&rating=4"); resp.Status != "ok" {
		t.Fatalf("setRating album = %+v", resp)
	}
	if resp := callREST(t, srv, http.MethodGet, "getArtist.view?"+qs+"&id="+artistID); resp.Artist == nil || resp.Artist.Album[0].UserRating != 4 {
		t.Fatalf("getArtist after setRating album remained stale: %+v", resp.Artist)
	}

	// 6. Star and rate artist -> cached getArtist immediately reflects artist starred & userRating!
	if resp := callREST(t, srv, http.MethodGet, "star.view?"+qs+"&artistId="+artistID); resp.Status != "ok" {
		t.Fatalf("star artist = %+v", resp)
	}
	if resp := callREST(t, srv, http.MethodGet, "getArtist.view?"+qs+"&id="+artistID); resp.Artist == nil || resp.Artist.Starred == "" {
		t.Fatalf("getArtist after star artist remained stale: %+v", resp.Artist)
	}
	if resp := callREST(t, srv, http.MethodGet, "setRating.view?"+qs+"&id="+artistID+"&rating=3"); resp.Status != "ok" {
		t.Fatalf("setRating artist = %+v", resp)
	}
	if resp := callREST(t, srv, http.MethodGet, "getArtist.view?"+qs+"&id="+artistID); resp.Artist == nil || resp.Artist.UserRating != 3 {
		t.Fatalf("getArtist after setRating artist remained stale: %+v", resp.Artist)
	}
	_ = userID
}

func TestReverseProxySpoofingBlockedAndCORSConfig(t *testing.T) {
	srv := newTestServer(t)
	defer srv.Shutdown()
	srv.config.PublicURL = ""
	srv.config.TrustedProxies = []string{"10.0.0.0/8"}

	// 1. Untrusted peer cannot spoof X-Forwarded-Host, X-Forwarded-Proto, or X-Forwarded-For.
	untrusted := httptest.NewRequest(http.MethodGet, "http://internal.local:4100/rest/ping.view?u=admin&p=password&"+testQS, nil)
	untrusted.RemoteAddr = "203.0.113.55:4444"
	untrusted.Header.Set("X-Forwarded-Host", "evil.example.com")
	untrusted.Header.Set("X-Forwarded-Proto", "https")
	untrusted.Header.Set("X-Forwarded-For", "198.51.100.1")

	if got := srv.requestPublicBase(untrusted); got != "http://internal.local:4100" {
		t.Fatalf("untrusted requestPublicBase = %q, want http://internal.local:4100", got)
	}
	srv.observeRequestPublicBase(untrusted)
	if obs := srv.discordPublicBaseURL(); obs != "" {
		t.Fatalf("untrusted request poisoned observedPublicURL: %q", obs)
	}
	if key := srv.sharePassRateKey(untrusted, "sh1"); key != "203.0.113.55|sh1" {
		t.Fatalf("untrusted sharePassRateKey = %q, want 203.0.113.55|sh1", key)
	}

	// 2. Trusted proxy peer honors X-Forwarded-Host, X-Forwarded-Proto, and X-Forwarded-For.
	trusted := httptest.NewRequest(http.MethodGet, "http://internal.local:4100/rest/ping.view?u=admin&p=password&"+testQS, nil)
	trusted.RemoteAddr = "10.1.2.3:8080"
	trusted.Header.Set("X-Forwarded-Host", "music.example.com")
	trusted.Header.Set("X-Forwarded-Proto", "https")
	trusted.Header.Set("X-Forwarded-For", "198.51.100.99")

	if got := srv.requestPublicBase(trusted); got != "https://music.example.com" {
		t.Fatalf("trusted requestPublicBase = %q, want https://music.example.com", got)
	}
	srv.observeRequestPublicBase(trusted)
	if obs := srv.discordPublicBaseURL(); obs != "https://music.example.com" {
		t.Fatalf("trusted observedPublicURL = %q, want https://music.example.com", obs)
	}
	if key := srv.sharePassRateKey(trusted, "sh1"); key != "198.51.100.99|sh1" {
		t.Fatalf("trusted sharePassRateKey = %q, want 198.51.100.99|sh1", key)
	}

	// 3. Configurable CORS: default empty -> '*'.
	router := srv.Router()
	reqDefault := httptest.NewRequest(http.MethodGet, "/rest/ping.view?u=admin&p=password&"+testQS, nil)
	reqDefault.Header.Set("Origin", "https://any.example.com")
	recDefault := httptest.NewRecorder()
	router.ServeHTTP(recDefault, reqDefault)
	if got := recDefault.Header().Get("Access-Control-Allow-Origin"); got != "*" {
		t.Fatalf("default CORS header = %q, want '*'", got)
	}

	// 4. Configurable CORS allowlist: echoes matching origin + Vary: Origin; omits header for non-matching.
	srv.config.CORSAllowedOrigins = []string{"https://app.example.com", "https://player.example.com"}

	reqAllowed := httptest.NewRequest(http.MethodGet, "/rest/ping.view?u=admin&p=password&"+testQS, nil)
	reqAllowed.Header.Set("Origin", "https://app.example.com")
	recAllowed := httptest.NewRecorder()
	router.ServeHTTP(recAllowed, reqAllowed)
	if got := recAllowed.Header().Get("Access-Control-Allow-Origin"); got != "https://app.example.com" {
		t.Fatalf("allowed origin CORS header = %q, want https://app.example.com", got)
	}
	if vary := recAllowed.Header().Get("Vary"); !strings.Contains(vary, "Origin") {
		t.Fatalf("allowed origin Vary = %q, want Origin", vary)
	}

	reqDisallowed := httptest.NewRequest(http.MethodGet, "/rest/ping.view?u=admin&p=password&"+testQS, nil)
	reqDisallowed.Header.Set("Origin", "https://evil.example.com")
	recDisallowed := httptest.NewRecorder()
	router.ServeHTTP(recDisallowed, reqDisallowed)
	if got := recDisallowed.Header().Get("Access-Control-Allow-Origin"); got != "" {
		t.Fatalf("disallowed origin CORS header = %q, want empty", got)
	}
	if vary := recDisallowed.Header().Get("Vary"); !strings.Contains(vary, "Origin") {
		t.Fatalf("disallowed origin Vary = %q, want Origin", vary)
	}
}

func TestIgnoredArticlesTheBucketingAndSorting(t *testing.T) {
	srv := newTestServer(t)
	defer srv.Shutdown()
	ctx := context.Background()

	_, apiKey, libID := seedLibraryUser(t, srv, "idxuser", false)
	lib, err := srv.store.Core.GetLibrary(ctx, libID)
	if err != nil || lib == nil {
		t.Fatalf("GetLibrary: %v", err)
	}

	artistNames := []string{
		"Beck",
		"The Beatles",
		"Radiohead",
		"The Rolling Stones",
		"Thelonious Monk",
		"The",
	}
	for i, name := range artistNames {
		arID := "ar-idx-" + string(rune('a'+i))
		alID := "al-idx-" + string(rune('a'+i))
		trID := "tr-idx-" + string(rune('a'+i))
		folderID := filepath.Join(lib.Path, name)
		if err := srv.store.Scanner.UpsertFolder(ctx, folderID, libID, lib.Path, name); err != nil {
			t.Fatal(err)
		}
		if err := srv.store.Scanner.UpsertArtist(ctx, arID, name, name); err != nil {
			t.Fatal(err)
		}
		if err := srv.store.Scanner.CreateAlbum(ctx, alID, libID, name+" Album", name+" Album"); err != nil {
			t.Fatal(err)
		}
		if _, err := srv.store.DB().ExecContext(ctx,
			`UPDATE album SET album_artist_id = ?, album_artist = ?, song_count = 1 WHERE id = ?`,
			arID, name, alID,
		); err != nil {
			t.Fatal(err)
		}
		if err := srv.store.Tracks.CreateTrack(ctx, &db.TrackModel{
			ID:        trID,
			LibraryID: sql.NullInt64{Int64: int64(libID), Valid: true},
			FolderID:  folderID,
			Path:      filepath.Join(folderID, "01.flac"),
			Title:     "Song",
			Album:     name + " Album",
			AlbumID:   sql.NullString{String: alID, Valid: true},
			Artist:    name,
			ArtistID:  sql.NullString{String: arID, Valid: true},
			Suffix:    "flac",
			Lyrics:    []byte("[]"),
		}); err != nil {
			t.Fatal(err)
		}
	}
	// Seed root folder matching lib.Path so getIndexes traverses its children.
	if err := srv.store.Scanner.UpsertFolder(ctx, lib.Path, libID, "", filepath.Base(lib.Path)); err != nil {
		t.Fatal(err)
	}

	qs := testQS + "&apiKey=" + apiKey

	// Check getArtists (ID3).
	arResp := callREST(t, srv, http.MethodGet, "getArtists.view?"+qs)
	if arResp.Status != "ok" || arResp.Artists == nil {
		t.Fatalf("getArtists = %+v", arResp)
	}
	arBuckets := make(map[string][]string)
	for _, idx := range arResp.Artists.Index {
		for _, a := range idx.Artist {
			arBuckets[idx.Name] = append(arBuckets[idx.Name], a.Name)
		}
	}
	if want := []string{"The Beatles", "Beck"}; strings.Join(arBuckets["B"], "|") != strings.Join(want, "|") {
		t.Fatalf("getArtists bucket B = %v, want %v", arBuckets["B"], want)
	}
	if want := []string{"Radiohead", "The Rolling Stones"}; strings.Join(arBuckets["R"], "|") != strings.Join(want, "|") {
		t.Fatalf("getArtists bucket R = %v, want %v", arBuckets["R"], want)
	}
	if want := []string{"The", "Thelonious Monk"}; strings.Join(arBuckets["T"], "|") != strings.Join(want, "|") {
		t.Fatalf("getArtists bucket T = %v, want %v", arBuckets["T"], want)
	}

	// Check getIndexes (folder-based).
	idxResp := callREST(t, srv, http.MethodGet, "getIndexes.view?"+qs)
	if idxResp.Status != "ok" || idxResp.Indexes == nil {
		t.Fatalf("getIndexes = %+v", idxResp)
	}
	idxBuckets := make(map[string][]string)
	for _, idx := range idxResp.Indexes.Index {
		for _, a := range idx.Artist {
			idxBuckets[idx.Name] = append(idxBuckets[idx.Name], a.Name)
		}
	}
	if want := []string{"The Beatles", "Beck"}; strings.Join(idxBuckets["B"], "|") != strings.Join(want, "|") {
		t.Fatalf("getIndexes bucket B = %v, want %v", idxBuckets["B"], want)
	}
	if want := []string{"Radiohead", "The Rolling Stones"}; strings.Join(idxBuckets["R"], "|") != strings.Join(want, "|") {
		t.Fatalf("getIndexes bucket R = %v, want %v", idxBuckets["R"], want)
	}
	if want := []string{"The", "Thelonious Monk"}; strings.Join(idxBuckets["T"], "|") != strings.Join(want, "|") {
		t.Fatalf("getIndexes bucket T = %v, want %v", idxBuckets["T"], want)
	}
}

func TestPodcastDeleteCleansFilesAndMediaFileRowsAndAsyncRefresh(t *testing.T) {
	srv := newTestServer(t)
	defer srv.Shutdown()
	ctx := context.Background()

	podUserID, apiKey, libID := seedLibraryUser(t, srv, "podadmin", true)
	if _, err := srv.store.DB().ExecContext(ctx, `UPDATE user SET role_podcast = 1 WHERE id = ?`, podUserID); err != nil {
		t.Fatal(err)
	}
	chID := "pod-ch-1"
	ep1ID := "pod-ep-1"
	ep2ID := "pod-ep-2"
	mf1ID := "pod-mf-1"
	mf2ID := "pod-mf-2"

	chDir := filepath.Join(srv.config.DataDir, "podcasts", chID)
	if err := os.MkdirAll(chDir, 0o755); err != nil {
		t.Fatal(err)
	}
	ep1Path := filepath.Join(chDir, ep1ID+".mp3")
	ep2Path := filepath.Join(chDir, ep2ID+".webm")
	if err := os.WriteFile(ep1Path, []byte("fake mp3"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ep2Path, []byte("fake webm"), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := srv.store.Tracks.CreateTrack(ctx, &db.TrackModel{
		ID: mf1ID, LibraryID: sql.NullInt64{Int64: int64(libID), Valid: true},
		Path: ep1Path, Title: "Ep 1", Artist: "Pod", Suffix: "mp3", Lyrics: []byte("[]"),
	}); err != nil {
		t.Fatal(err)
	}
	if err := srv.store.Tracks.CreateTrack(ctx, &db.TrackModel{
		ID: mf2ID, LibraryID: sql.NullInt64{Int64: int64(libID), Valid: true},
		Path: ep2Path, Title: "Ep 2", Artist: "Pod", Suffix: "webm", Lyrics: []byte("[]"),
	}); err != nil {
		t.Fatal(err)
	}

	if err := srv.store.Extras.CreateChannel(ctx, &db.PodcastChannelModel{
		ID: chID, URL: "https://example.com/pod.xml", Title: "My Pod", Status: "completed",
	}); err != nil {
		t.Fatal(err)
	}
	if err := srv.store.Extras.UpsertEpisode(ctx, &db.PodcastEpisodeModel{
		ID: ep1ID, ChannelID: chID, Enclosure: "https://example.com/ep1.mp3",
		MediaFileID: sql.NullString{String: mf1ID, Valid: true}, StreamID: mf1ID,
		Title: "Ep 1", Status: "completed",
	}); err != nil {
		t.Fatal(err)
	}
	if err := srv.store.Extras.UpsertEpisode(ctx, &db.PodcastEpisodeModel{
		ID: ep2ID, ChannelID: chID, Enclosure: "https://example.com/ep2.webm",
		MediaFileID: sql.NullString{String: mf2ID, Valid: true}, StreamID: mf2ID,
		Title: "Ep 2", Status: "completed",
	}); err != nil {
		t.Fatal(err)
	}

	qs := testQS + "&apiKey=" + apiKey

	// 1. Delete single episode -> removes episode row, disk file, and media_file row while keeping channel + ep2.
	if resp := callREST(t, srv, http.MethodGet, "deletePodcastEpisode.view?"+qs+"&id="+ep1ID); resp.Status != "ok" {
		t.Fatalf("deletePodcastEpisode = %+v", resp)
	}
	if _, err := os.Stat(ep1Path); !os.IsNotExist(err) {
		t.Fatalf("expected ep1 file to be removed, stat err = %v", err)
	}
	if exists, _ := srv.store.Tracks.IsTrackID(ctx, mf1ID); exists {
		t.Fatalf("expected media_file %s to be deleted", mf1ID)
	}
	if _, err := os.Stat(ep2Path); err != nil {
		t.Fatalf("expected ep2 file to remain, stat err = %v", err)
	}

	// 2. Async refreshPodcasts returns immediately without blocking on slow feed fetch.
	blockFeed := make(chan struct{})
	srv.podcastWorker.SetFetchFunc(func(fctx context.Context, _ string) (*podcast.Feed, error) {
		select {
		case <-blockFeed:
		case <-fctx.Done():
			return nil, fctx.Err()
		}
		return &podcast.Feed{Title: "My Pod"}, nil
	})
	start := time.Now()
	if resp := callREST(t, srv, http.MethodGet, "refreshPodcasts.view?"+qs); resp.Status != "ok" {
		t.Fatalf("refreshPodcasts = %+v", resp)
	}
	if elapsed := time.Since(start); elapsed > 200*time.Millisecond {
		t.Fatalf("refreshPodcasts blocked for %v, want immediate async return", elapsed)
	}
	close(blockFeed)

	// 3. Delete channel -> removes channel, remaining episode, ep2 file, media_file row, and channel directory.
	if resp := callREST(t, srv, http.MethodGet, "deletePodcastChannel.view?"+qs+"&id="+chID); resp.Status != "ok" {
		t.Fatalf("deletePodcastChannel = %+v", resp)
	}
	if _, err := os.Stat(chDir); !os.IsNotExist(err) {
		t.Fatalf("expected podcast channel dir %s to be removed, stat err = %v", chDir, err)
	}
	if exists, _ := srv.store.Tracks.IsTrackID(ctx, mf2ID); exists {
		t.Fatalf("expected media_file %s to be deleted with channel", mf2ID)
	}
}

func TestMetricsExportsCacheHTTPDBStatsAndOutbox(t *testing.T) {
	srv := newTestServer(t)
	defer srv.Shutdown()
	ctx := context.Background()

	userID, apiKey, libID := seedLibraryUser(t, srv, "metricsuser", false)
	if err := srv.store.Tracks.CreateTrack(ctx, &db.TrackModel{
		ID: "tr-met-1", LibraryID: sql.NullInt64{Int64: int64(libID), Valid: true},
		Path: "/tmp/met1.mp3", Title: "Metric Song", Artist: "Metric Artist", Suffix: "mp3", Lyrics: []byte("[]"),
	}); err != nil {
		t.Fatal(err)
	}
	if err := srv.store.Integrations.EnqueueOutbox(ctx, []db.OutboxRow{{
		UserID: userID, TrackID: "tr-met-1",
		Service: db.OutboxServiceListenBrainz, Kind: db.OutboxKindScrobble, EventTime: time.Now(),
	}}); err != nil {
		t.Fatal(err)
	}

	router := srv.Router()
	// Hit a REST endpoint to populate HTTP & cache counters.
	pingReq := httptest.NewRequest(http.MethodGet, "/rest/ping.view?"+testQS+"&apiKey="+apiKey, nil)
	pingRec := httptest.NewRecorder()
	router.ServeHTTP(pingRec, pingReq)
	if pingRec.Code != http.StatusOK {
		t.Fatalf("ping status = %d", pingRec.Code)
	}

	mReq := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	mRec := httptest.NewRecorder()
	router.ServeHTTP(mRec, mReq)
	if mRec.Code != http.StatusOK {
		t.Fatalf("/metrics status = %d", mRec.Code)
	}
	body := mRec.Body.String()

	required := []string{
		`onzoku_cache_hits_total{cache="auth"}`,
		`onzoku_cache_misses_total{cache="metadata"}`,
		`onzoku_cache_evictions_total{cache="images"}`,
		`onzoku_cache_hit_ratio{cache="auth"}`,
		`onzoku_cache_size{cache="metadata"}`,
		`onzoku_http_requests_total `,
		`onzoku_http_requests_by_status_total{status_class="2xx"}`,
		`onzoku_http_request_duration_seconds_bucket{le="0.01"}`,
		`onzoku_http_request_duration_seconds_sum `,
		`onzoku_http_request_duration_seconds_count `,
		`onzoku_db_open_connections{pool="write"}`,
		`onzoku_db_open_connections{pool="read"}`,
		`onzoku_db_in_use_connections{pool="write"}`,
		`onzoku_db_idle_connections{pool="write"}`,
		`onzoku_db_wait_count_total{pool="write"}`,
		`onzoku_scrobble_outbox_pending 1`,
	}
	for _, needle := range required {
		if !strings.Contains(body, needle) {
			t.Errorf("/metrics missing expected metric %q\nfull output:\n%s", needle, body)
		}
	}
}

func TestAdminHotBackupEndpoint(t *testing.T) {
	srv := newTestServer(t)
	defer srv.Shutdown()
	router := srv.Router()

	_, nonAdminKey, _ := seedLibraryUser(t, srv, "regularuser", false)
	_, adminKey, _ := seedLibraryUser(t, srv, "backupadmin", true)

	// 1. Non-admin is forbidden (Subsonic error 50).
	reqForbidden := httptest.NewRequest(http.MethodPost, "/rest/onzokuAdminBackup.view?"+testQS+"&apiKey="+nonAdminKey, nil)
	recForbidden := httptest.NewRecorder()
	router.ServeHTTP(recForbidden, reqForbidden)
	var errEnv struct {
		Subsonic struct {
			Status string `json:"status"`
			Error  *struct {
				Code int `json:"code"`
			} `json:"error"`
		} `json:"subsonic-response"`
	}
	if err := json.Unmarshal(recForbidden.Body.Bytes(), &errEnv); err != nil {
		t.Fatalf("decode non-admin response: %v (body=%s)", err, recForbidden.Body.String())
	}
	if errEnv.Subsonic.Status != "failed" || errEnv.Subsonic.Error == nil || errEnv.Subsonic.Error.Code != subsonic.ErrForbidden {
		t.Fatalf("non-admin backup = %+v, want error code %d", errEnv, subsonic.ErrForbidden)
	}

	// 2. GET is rejected with 405 Method Not Allowed.
	reqGet := httptest.NewRequest(http.MethodGet, "/api/admin/backup?"+testQS+"&apiKey="+adminKey, nil)
	recGet := httptest.NewRecorder()
	router.ServeHTTP(recGet, reqGet)
	if recGet.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET /api/admin/backup status = %d, want 405", recGet.Code)
	}

	// 3. Admin POST to both /rest/onzokuAdminBackup.view and /api/admin/backup returns valid SQLite snapshot.
	for _, endpoint := range []string{
		"/rest/onzokuAdminBackup.view?" + testQS + "&apiKey=" + adminKey,
		"/api/admin/backup?" + testQS + "&apiKey=" + adminKey,
	} {
		req := httptest.NewRequest(http.MethodPost, endpoint, nil)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("POST %s status = %d, body = %s", endpoint, rec.Code, rec.Body.String())
		}
		if ct := rec.Header().Get("Content-Type"); ct != "application/x-sqlite3" {
			t.Fatalf("POST %s Content-Type = %q, want application/x-sqlite3", endpoint, ct)
		}
		if cd := rec.Header().Get("Content-Disposition"); !strings.Contains(cd, "attachment;") || !strings.Contains(cd, ".db") {
			t.Fatalf("POST %s Content-Disposition = %q, want attachment .db", endpoint, cd)
		}
		raw := rec.Body.Bytes()
		if !bytes.HasPrefix(raw, []byte("SQLite format 3\x00")) {
			t.Fatalf("POST %s body does not have SQLite header (len=%d)", endpoint, len(raw))
		}

		// Verify the downloaded snapshot is a valid readable SQLite database containing our users.
		snapPath := filepath.Join(t.TempDir(), "snap.db")
		if err := os.WriteFile(snapPath, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		snapDB, err := sql.Open("sqlite3", snapPath+"?mode=ro")
		if err != nil {
			t.Fatalf("open snapshot: %v", err)
		}
		var userCount int
		err = snapDB.QueryRow(`SELECT COUNT(*) FROM user WHERE user_name = 'backupadmin'`).Scan(&userCount)
		_ = snapDB.Close()
		if err != nil || userCount != 1 {
			t.Fatalf("snapshot user query = (count=%d, err=%v), want (1, nil)", userCount, err)
		}
	}
}
