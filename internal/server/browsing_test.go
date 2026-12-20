package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/pulsar-dt/onzoku/internal/config"
	"github.com/pulsar-dt/onzoku/internal/db"
	"github.com/pulsar-dt/onzoku/internal/integrations"
	"github.com/pulsar-dt/onzoku/internal/logging"
	"github.com/pulsar-dt/onzoku/internal/subsonic"
	"github.com/pulsar-dt/onzoku/internal/types"
)

const testQS = "v=1.16.1&c=test&f=json"

func decodeSubsonic(t *testing.T, body []byte) *types.SubsonicResponse {
	t.Helper()
	var env struct {
		Subsonic *types.SubsonicResponse `json:"subsonic-response"`
	}
	if err := json.Unmarshal(body, &env); err != nil || env.Subsonic == nil {
		t.Fatalf("invalid Subsonic JSON (%v): %q", err, string(body))
	}
	return env.Subsonic
}

func callREST(t *testing.T, srv *Server, method, pathAndQuery string) *types.SubsonicResponse {
	t.Helper()
	req, err := http.NewRequest(method, "http://localhost/rest/"+strings.TrimPrefix(pathAndQuery, "/rest/"), nil)
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	srv.Router().ServeHTTP(w, req)
	return decodeSubsonic(t, w.Body.Bytes())
}

func seedLibraryUser(t *testing.T, srv *Server, name string, admin bool) (userID, apiKey string, libID int) {
	t.Helper()
	ctx := context.Background()
	now := time.Now()
	pass, err := subsonic.EncryptPassword(name + "-pass")
	if err != nil {
		t.Fatal(err)
	}
	u := &db.UserModel{
		ID: subsonic.GenerateID(), UserName: name, Name: name,
		Password: pass, RoleStream: true, RoleDownload: true, RoleShare: true, RoleJukebox: true, RoleAdmin: admin,
		CreatedAt: now, UpdatedAt: now,
	}
	if err := srv.store.Users.CreateUser(ctx, u); err != nil {
		t.Fatal(err)
	}
	apiKey = name + "-key"
	if err := srv.store.Users.CreateAPIKey(ctx, &db.APIKeyModel{
		ID: subsonic.GenerateID(), UserID: u.ID, Name: name,
		APIKeyHash: subsonic.HashAPIKey(apiKey), CreatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	libPath := t.TempDir()
	libID, err = srv.store.Scanner.UpsertLibrary(ctx, name+"-lib", libPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.store.Scanner.UpsertFolder(ctx, libPath, libID, "", filepath.Base(libPath)); err != nil {
		t.Fatal(err)
	}
	if err := srv.store.Users.GrantLibraryAccess(ctx, u.ID, libID); err != nil {
		t.Fatal(err)
	}
	return u.ID, apiKey, libID
}

func seedSingleTrack(t *testing.T, srv *Server, libID int) (trackID, albumID, artistID string) {
	t.Helper()
	ctx := context.Background()
	now := time.Now()
	artistID = subsonic.GenerateID()
	if err := srv.store.Scanner.UpsertArtist(ctx, artistID, "Test Artist", "Test Artist"); err != nil {
		t.Fatal(err)
	}
	albumID = subsonic.GenerateID()
	if err := srv.store.Scanner.CreateAlbum(ctx, albumID, libID, "Album One", "Album One"); err != nil {
		t.Fatal(err)
	}
	trackID = "t-" + subsonic.GenerateID()
	tm := &db.TrackModel{
		ID: trackID, LibraryID: sql.NullInt64{Int64: int64(libID), Valid: true},
		FolderID: "/lib/album1", Path: "/lib/album1/" + trackID + ".flac",
		Title: "Zebrafruit", Artist: "Test Artist",
		ArtistID: sql.NullString{String: artistID, Valid: true},
		Album:    "Album One", AlbumID: sql.NullString{String: albumID, Valid: true},
		AlbumArtist: "Test Artist", Genre: "Pop", Year: 2024, TrackNumber: 1, DiscNumber: 1,
		SortTitle: "Zebrafruit", SortName: "Zebrafruit",
		DisplayArtist: "Test Artist", DisplayAlbumArtist: "Test Artist",
		Suffix: "flac", Size: 1000, Duration: 2.0, BitRate: 900,
		SampleRate: 44100, Channels: 1, BitDepth: 16,
		BirthTime: sql.NullTime{Time: now, Valid: true}, Lyrics: []byte("[]"),
	}
	if err := srv.store.Tracks.CreateTrack(ctx, tm); err != nil {
		t.Fatal(err)
	}
	if err := srv.store.Scanner.SetTrackArtists(ctx, tm.ID, []db.ArtistRole{{ArtistID: artistID}}); err != nil {
		t.Fatal(err)
	}
	return trackID, albumID, artistID
}

func TestAlbumAndArtistInfoEmitFetchablePublicCoverURL(t *testing.T) {
	srv := newTestServer(t)
	_, apiKey, libID := seedLibraryUser(t, srv, "carol", true)
	_, albumID, artistID := seedSingleTrack(t, srv, libID)

	artFile := filepath.Join(t.TempDir(), "cover.png")
	pngBytes := []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00\x00\x00\x01\x00\x00\x00\x01\x08\x02\x00\x00\x00\x90wS\xde")
	if err := os.WriteFile(artFile, pngBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := srv.store.Scanner.SetAlbumCover(ctx, albumID, artFile, "", artFile, artFile, "local"); err != nil {
		t.Fatal(err)
	}
	if err := srv.store.Artists.SetArtistExternalInfo(ctx, artistID, "Bio", "https://musicbrainz.org/artist/x", "mbid", nil, artFile); err != nil {
		t.Fatal(err)
	}

	env := callREST(t, srv, http.MethodGet, "getAlbumInfo2?"+testQS+"&apiKey="+apiKey+"&id="+albumID)
	if env.Status != "ok" || env.AlbumInfo == nil {
		t.Fatalf("getAlbumInfo2 = %+v", env)
	}
	if !strings.Contains(env.AlbumInfo.SmallImageURL, "/rest/publicCover.view?") || !strings.Contains(env.AlbumInfo.SmallImageURL, "token=") {
		t.Fatalf("smallImageUrl = %q, want unauthenticated publicCover URL", env.AlbumInfo.SmallImageURL)
	}
	if !strings.Contains(env.AlbumInfo.MediumImageURL, "/rest/publicCover.view?") || !strings.Contains(env.AlbumInfo.MediumImageURL, "size=220") {
		t.Errorf("mediumImageUrl = %q, want unauthenticated publicCover URL with size=220", env.AlbumInfo.MediumImageURL)
	}
	if env.AlbumInfo.LastFmURL != "" {
		t.Errorf("lastFmUrl = %q, want omitted", env.AlbumInfo.LastFmURL)
	}

	u, err := url.Parse(env.AlbumInfo.LargeImageURL)
	if err != nil {
		t.Fatal(err)
	}
	req, _ := http.NewRequest(http.MethodGet, u.RequestURI(), nil)
	w := httptest.NewRecorder()
	srv.Router().ServeHTTP(w, req)
	if w.Code != http.StatusOK || !strings.HasPrefix(w.Header().Get("Content-Type"), "image/") {
		t.Fatalf("publicCover fetch = HTTP %d (%q), body=%q", w.Code, w.Header().Get("Content-Type"), w.Body.String())
	}

	arEnv := callREST(t, srv, http.MethodGet, "getArtistInfo2?"+testQS+"&apiKey="+apiKey+"&id=ar-"+artistID)
	if arEnv.Status != "ok" || arEnv.ArtistInfo2 == nil || !strings.Contains(arEnv.ArtistInfo2.LargeImageURL, "/rest/publicCover.view?") {
		t.Fatalf("getArtistInfo2 = %+v", arEnv)
	}
}

func TestGetAlbumInfo2LocalCoverArt(t *testing.T) {
	srv := newTestServer(t)
	_, apiKey, libID := seedLibraryUser(t, srv, "localcover", true)
	_, albumID, _ := seedSingleTrack(t, srv, libID)

	artFile := filepath.Join(t.TempDir(), "local.png")
	pngBytes := []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00\x00\x00\x01\x00\x00\x00\x01\x08\x02\x00\x00\x00\x90wS\xde")
	if err := os.WriteFile(artFile, pngBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	// Only set canonical embed_art_path, leaving small/medium/large_image_url empty.
	if err := srv.store.Scanner.SetAlbumCover(context.Background(), albumID, "", "", "", artFile, "local"); err != nil {
		t.Fatal(err)
	}

	env := callREST(t, srv, http.MethodGet, "getAlbumInfo2?"+testQS+"&apiKey="+apiKey+"&id="+albumID)
	if env.Status != "ok" || env.AlbumInfo == nil {
		t.Fatalf("getAlbumInfo2 = %+v", env)
	}
	for name, rawURL := range map[string]string{
		"smallImageUrl":  env.AlbumInfo.SmallImageURL,
		"mediumImageUrl": env.AlbumInfo.MediumImageURL,
		"largeImageUrl":  env.AlbumInfo.LargeImageURL,
	} {
		if !strings.Contains(rawURL, "/rest/publicCover.view?") || !strings.Contains(rawURL, "token=") {
			t.Fatalf("%s = %q, want publicCover URL with token", name, rawURL)
		}
		u, err := url.Parse(rawURL)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		req, _ := http.NewRequest(http.MethodGet, u.RequestURI(), nil)
		w := httptest.NewRecorder()
		srv.Router().ServeHTTP(w, req)
		if w.Code != http.StatusOK || !strings.HasPrefix(w.Header().Get("Content-Type"), "image/") {
			t.Fatalf("fetch %s = HTTP %d (%q)", name, w.Code, w.Header().Get("Content-Type"))
		}
	}
}

func TestTopSongsListenBrainzChain(t *testing.T) {
	srv := newTestServer(t)
	u, apiKey, _ := seedLibraryUser(t, srv, "frank", true)
	grantUploadRole(t, srv, u)
	for _, f := range []string{"track-a.flac", "track-b.ogg"} {
		data := readFixture(t, filepath.Join("album1", f))
		env := postUpload(t, srv, apiKey, "", f, data)
		if env.Status != "ok" {
			t.Fatalf("upload %s: %+v", f, env)
		}
	}

	topTitles := func() []string {
		env := callREST(t, srv, http.MethodGet, "getTopSongs.view?"+testQS+"&apiKey="+apiKey+"&artist="+url.QueryEscape("Test Artist"))
		if env.Error != nil {
			t.Fatalf("getTopSongs: %+v", env.Error)
		}
		var titles []string
		if env.TopSongs != nil {
			for _, s := range env.TopSongs.Song {
				titles = append(titles, s.Title)
			}
		}
		return titles
	}

	if got := topTitles(); !reflect.DeepEqual(got, []string{"Track A", "Track B"}) {
		t.Fatalf("fallback top songs = %v, want [Track A Track B]", got)
	}

	ctx := context.Background()
	ar, err := srv.store.Artists.GetArtistByName(ctx, "", "Test Artist")
	if err != nil || ar == nil {
		users, _ := srv.store.Users.GetAllUsers(ctx)
		ar, _ = srv.store.Artists.GetArtistByName(ctx, users[len(users)-1].ID, "Test Artist")
	}
	_ = srv.store.Scanner.SetArtistMBIDIfEmpty(ctx, ar.ID, "mb-ar-test")

	lbSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/1/popularity/top-recordings-for-artist/mb-ar-test" {
			_ = json.NewEncoder(w).Encode([]integrations.LBTopRecording{
				{RecordingName: "Track B", TotalListenCount: 999},
				{RecordingName: "Not Local", TotalListenCount: 500},
			})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer lbSrv.Close()
	srv.listenBz = integrations.NewListenBrainzClient(lbSrv.URL)

	if got := topTitles(); !reflect.DeepEqual(got, []string{"Track B"}) {
		t.Fatalf("LB top songs = %v, want [Track B]", got)
	}
}

func TestTopSongsIncludesUnplayedAndLargeCount(t *testing.T) {
	srv := newTestServer(t)
	u, apiKey, _ := seedLibraryUser(t, srv, "topsongs", true)
	grantUploadRole(t, srv, u)
	for _, f := range []string{"track-a.flac", "track-b.ogg"} {
		data := readFixture(t, filepath.Join("album1", f))
		env := postUpload(t, srv, apiKey, "", f, data)
		if env.Status != "ok" {
			t.Fatalf("upload %s: %+v", f, env)
		}
	}

	ctx := context.Background()
	ar, err := srv.store.Artists.GetArtistByName(ctx, u, "Test Artist")
	if err != nil || ar == nil {
		t.Fatalf("artist lookup: %v %v", ar, err)
	}
	tracks, err := srv.store.Tracks.GetArtistTracksAlbumOrder(ctx, u, ar.ID, 10)
	if err != nil || len(tracks) != 2 {
		t.Fatalf("tracks = %d, err = %v", len(tracks), err)
	}
	// Record a play only on the second track ("Track B").
	scrob := callREST(t, srv, http.MethodGet, "scrobble.view?"+testQS+"&apiKey="+apiKey+"&id="+url.QueryEscape(tracks[1].ID)+"&submission=true")
	if scrob.Status != "ok" {
		t.Fatalf("scrobble: %+v", scrob)
	}

	env := callREST(t, srv, http.MethodGet, "getTopSongs.view?"+testQS+"&apiKey="+apiKey+"&artist="+url.QueryEscape("Test Artist")+"&count=1000")
	if env.Error != nil {
		t.Fatalf("getTopSongs: %+v", env.Error)
	}
	var titles []string
	if env.TopSongs != nil {
		for _, s := range env.TopSongs.Song {
			titles = append(titles, s.Title)
		}
	}
	if !reflect.DeepEqual(titles, []string{"Track B", "Track A"}) {
		t.Fatalf("top songs with partial play history = %v, want [Track B Track A]", titles)
	}
}

func TestBrowsingValidationAndCoreEndpoints(t *testing.T) {
	srv := newTestServer(t)
	_, apiKey, libID := seedLibraryUser(t, srv, "browse", true)
	trackID, _, artistID := seedSingleTrack(t, srv, libID)

	ext := callREST(t, srv, http.MethodGet, "getOpenSubsonicExtensions?"+testQS)
	if ext.Status != "ok" || len(ext.Extensions) == 0 {
		t.Fatalf("getOpenSubsonicExtensions = %+v", ext)
	}

	sr := callREST(t, srv, http.MethodGet, "search3?"+testQS+"&apiKey="+apiKey+"&query=Zebrafruit")
	if sr.SearchResult3 == nil || len(sr.SearchResult3.Song) != 1 || sr.SearchResult3.Song[0].Parent != "/lib/album1" {
		t.Fatalf("search3 = %+v", sr.SearchResult3)
	}

	_ = callREST(t, srv, http.MethodGet, "star?"+testQS+"&apiKey="+apiKey+"&artistId="+artistID+"&id="+trackID)
	st := callREST(t, srv, http.MethodGet, "getStarred2?"+testQS+"&apiKey="+apiKey)
	if st.Starred2 == nil || len(st.Starred2.Artist) != 1 || len(st.Starred2.Song) != 1 {
		t.Fatalf("getStarred2 = %+v", st.Starred2)
	}

	if err := validateAlbumListType("byYear", "2026", "0", ""); err != nil {
		t.Fatalf("toYear=0 rejected: %v", err)
	}
	if err := validateAlbumListType("byYear", "2026", "", ""); err == nil {
		t.Fatalf("missing toYear accepted")
	}

	_ = callREST(t, srv, http.MethodGet, "savePlayQueue?"+testQS+"&apiKey="+apiKey+"&id="+trackID+"&current="+trackID+"&position=4200")
	srv.queue = NewQueueManager()
	srv.queue.SetStore(srv.store)
	pq := callREST(t, srv, http.MethodGet, "getPlayQueue?"+testQS+"&apiKey="+apiKey)
	if pq.PlayQueue == nil || len(pq.PlayQueue.Entry) != 1 || pq.PlayQueue.Current != trackID || pq.PlayQueue.Position != 4200 {
		t.Fatalf("getPlayQueue after restart = %+v", pq.PlayQueue)
	}
	form := url.Values{"mediaId": {trackID}, "mediaType": {"song"}, "positionMs": {"500"}, "state": {"playing"}}
	req, _ := http.NewRequest(http.MethodPost, "http://localhost/rest/reportPlayback.view?"+testQS+"&apiKey="+apiKey, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	srv.Router().ServeHTTP(w, req)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"ok"`) {
		t.Fatalf("reportPlayback = %d %q", w.Code, w.Body.String())
	}
	np := callREST(t, srv, http.MethodGet, "getNowPlaying?"+testQS+"&apiKey="+apiKey)
	if np.NowPlaying == nil || len(np.NowPlaying.Entry) != 1 {
		t.Fatalf("getNowPlaying = %+v", np.NowPlaying)
	}

	jb := callREST(t, srv, http.MethodGet, "jukeboxControl?"+testQS+"&apiKey="+apiKey+"&action=set&id="+trackID)
	if jb.Status != "ok" || jb.JukeboxStatus == nil {
		t.Fatalf("jukeboxControl set = %+v", jb)
	}
	jbGet := callREST(t, srv, http.MethodGet, "jukeboxControl?"+testQS+"&apiKey="+apiKey+"&action=get")
	if jbGet.Status != "ok" || jbGet.JukeboxPlaylist == nil || len(jbGet.JukeboxPlaylist.Entry) != 1 {
		t.Fatalf("jukeboxControl get = %+v", jbGet)
	}
	bad := callREST(t, srv, http.MethodGet, "getCoverArt?"+testQS+"&apiKey="+apiKey)
	if bad.Status != "failed" || bad.Error == nil || bad.Error.Code != 10 {
		t.Fatalf("missing id = %+v, want error 10", bad)
	}
}

func TestGetAlbumInvalidatedAfterScan(t *testing.T) {
	fixDir := filepath.Join("..", "..", "test", "data", "fixtures", "album1")
	trackASrc := filepath.Join(fixDir, "track-a.flac")
	trackBSrc := filepath.Join(fixDir, "track-b.ogg")
	if _, err := os.Stat(trackASrc); err != nil {
		t.Skipf("fixtures missing: %v", err)
	}

	copyFile := func(src, dst string) {
		t.Helper()
		b, err := os.ReadFile(src)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dst, b, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	t.Setenv("ONZOKU_DB", config.DBSQLite)
	dataDir := t.TempDir()
	libDir := filepath.Join(dataDir, "music")
	copyFile(trackASrc, filepath.Join(libDir, "Album One", "track-a.flac"))

	conf, err := config.Load(config.LoadOptions{DataDir: dataDir})
	if err != nil {
		t.Fatalf("config: %v", err)
	}
	conf.Libraries = []string{libDir}
	logger, err := logging.New("debug", conf.LogFile(), 100)
	if err != nil {
		t.Fatalf("logging: %v", err)
	}
	t.Cleanup(func() { _ = logger.Close() })

	srv, err := NewServer(conf, logger)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	if err := srv.Init(); err != nil {
		t.Fatalf("Init: %v", err)
	}
	t.Cleanup(srv.Shutdown)
	srv.scanner.Wait()

	// Create API key for default admin user.
	ctx := context.Background()
	users, err := srv.store.Users.GetAllUsers(ctx)
	if err != nil || len(users) == 0 {
		t.Fatalf("users: %v (len=%d)", err, len(users))
	}
	apiKey := "scan-cache-key"
	if err := srv.store.Users.CreateAPIKey(ctx, &db.APIKeyModel{
		ID: subsonic.GenerateID(), UserID: users[0].ID, Name: "test",
		APIKeyHash: subsonic.HashAPIKey(apiKey), CreatedAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}

	// Fetch album list and populate metadata cache via getAlbum.view.
	listResp := callREST(t, srv, http.MethodGet, "getAlbumList2.view?"+testQS+"&apiKey="+apiKey+"&type=alphabeticalByName")
	if listResp.Status != "ok" || listResp.AlbumList2 == nil || len(listResp.AlbumList2.Album) != 1 {
		t.Fatalf("getAlbumList2 = %+v", listResp)
	}
	albumID := listResp.AlbumList2.Album[0].ID

	first := callREST(t, srv, http.MethodGet, "getAlbum.view?"+testQS+"&apiKey="+apiKey+"&id="+albumID)
	if first.Status != "ok" || first.Album == nil {
		t.Fatalf("first getAlbum = %+v", first)
	}
	if first.Album.SongCount != 1 || len(first.Album.Song) != 1 {
		t.Fatalf("first getAlbum songCount=%d songs=%d, want 1", first.Album.SongCount, len(first.Album.Song))
	}

	// Add a second track to the same album and run an incremental scan.
	copyFile(trackBSrc, filepath.Join(libDir, "Album One", "track-b.ogg"))
	if _, err := srv.scanner.Start(ctx); err != nil {
		t.Fatalf("rescan Start: %v", err)
	}
	srv.scanner.Wait()

	// getAlbum.view must reflect the new track instead of serving the cached 1-track response.
	second := callREST(t, srv, http.MethodGet, "getAlbum.view?"+testQS+"&apiKey="+apiKey+"&id="+albumID)
	if second.Status != "ok" || second.Album == nil {
		t.Fatalf("second getAlbum = %+v", second)
	}
	if second.Album.SongCount != 2 || len(second.Album.Song) != 2 {
		t.Fatalf("second getAlbum songCount=%d songs=%d, want 2 (stale metadata cache)", second.Album.SongCount, len(second.Album.Song))
	}
}

func TestArtistImageURLAlwaysAbsolute(t *testing.T) {
	srv := newTestServer(t)
	userID, apiKey, libID := seedLibraryUser(t, srv, "artistimg", true)
	trackID, _, artistID := seedSingleTrack(t, srv, libID)
	ctx := context.Background()

	// Seed a second artist with an external HTTPS image URL and a third with a relative /rest/... path.
	extArtistID := "artist-ext-url"
	extURL := "https://assets.fanart.tv/fanart/music/ext/artistthumb/ext.jpg"
	relArtistID := "artist-rel-url"
	relPath := "/rest/publicCover.view?id=ar-" + relArtistID + "&token=reltok"
	for _, a := range []*db.ArtistModel{
		{ID: extArtistID, Name: "External Artist", OrderArtistName: "external artist", SortArtistName: "external artist", FullText: "external artist", LargeImageURL: extURL},
		{ID: relArtistID, Name: "Relative Artist", OrderArtistName: "relative artist", SortArtistName: "relative artist", FullText: "relative artist", LargeImageURL: relPath},
	} {
		if err := srv.store.Artists.CreateArtist(ctx, a); err != nil {
			t.Fatalf("create artist %s: %v", a.ID, err)
		}
	}
	// Link all three artists to the library track so library-scoped artist queries return them.
	if err := srv.store.Scanner.SetTrackArtists(ctx, trackID, []db.ArtistRole{
		{ArtistID: artistID},
		{ArtistID: extArtistID},
		{ArtistID: relArtistID},
	}); err != nil {
		t.Fatalf("link artists: %v", err)
	}

	// Give the first artist a local art file and list the external artist as similar.
	artFile := filepath.Join(t.TempDir(), "artist.png")
	pngBytes := []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00\x00\x00\x01\x00\x00\x00\x01\x08\x02\x00\x00\x00\x90wS\xde")
	if err := os.WriteFile(artFile, pngBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := srv.store.Artists.SetArtistExternalInfo(ctx, artistID, "Bio", "https://musicbrainz.org/artist/local", "mbid-local", db.JSONSlice[string]{"External Artist", "Relative Artist"}, artFile); err != nil {
		t.Fatal(err)
	}

	// Star all three artists so getStarred / getStarred2 return them.
	for _, aid := range []string{artistID, extArtistID, relArtistID} {
		if err := srv.store.Interactions.SetArtistStarred(ctx, userID, aid, true); err != nil {
			t.Fatalf("star %s: %v", aid, err)
		}
	}

	assertFullLocalPublicCover := func(t *testing.T, label, got string) {
		t.Helper()
		if !strings.HasPrefix(got, "http://") && !strings.HasPrefix(got, "https://") {
			t.Fatalf("%s = %q, want full http(s):// URL", label, got)
		}
		if !strings.Contains(got, "/rest/publicCover.view?") || !strings.Contains(got, "token=") {
			t.Fatalf("%s = %q, want publicCover URL with token", label, got)
		}
	}

	// 1. getArtists
	artistsEnv := callREST(t, srv, http.MethodGet, "getArtists.view?"+testQS+"&apiKey="+apiKey)
	if artistsEnv.Status != "ok" || artistsEnv.Artists == nil {
		t.Fatalf("getArtists = %+v", artistsEnv)
	}
	byID := make(map[string]string)
	for _, idx := range artistsEnv.Artists.Index {
		for _, a := range idx.Artist {
			byID[a.ID] = a.ArtistImageURL
		}
	}
	assertFullLocalPublicCover(t, "getArtists[local]", byID[artistID])
	if byID[extArtistID] != extURL {
		t.Fatalf("getArtists[external] = %q, want %q", byID[extArtistID], extURL)
	}
	if !strings.HasPrefix(byID[relArtistID], "http://") && !strings.HasPrefix(byID[relArtistID], "https://") {
		t.Fatalf("getArtists[relative] = %q, want full http(s):// URL", byID[relArtistID])
	}
	if !strings.HasSuffix(byID[relArtistID], relPath) {
		t.Fatalf("getArtists[relative] = %q, want suffix %q", byID[relArtistID], relPath)
	}

	// 2. getArtist (cache miss + cache hit under forwarded HTTPS proxy host)
	arEnv := callREST(t, srv, http.MethodGet, "getArtist.view?"+testQS+"&apiKey="+apiKey+"&id="+artistID)
	if arEnv.Status != "ok" || arEnv.Artist == nil {
		t.Fatalf("getArtist = %+v", arEnv)
	}
	assertFullLocalPublicCover(t, "getArtist[local]", arEnv.Artist.ArtistImageURL)

	srv.config.TrustedProxies = []string{"192.0.2.1"}
	proxyReq := httptest.NewRequest(http.MethodGet, "/rest/getArtist.view?"+testQS+"&apiKey="+apiKey+"&id="+artistID, nil)
	proxyReq.Header.Set("X-Forwarded-Proto", "https")
	proxyReq.Header.Set("X-Forwarded-Host", "music.example.com")
	proxyRec := httptest.NewRecorder()
	srv.Router().ServeHTTP(proxyRec, proxyReq)
	var proxyWrap struct {
		SubsonicResponse struct {
			Status string `json:"status"`
			Artist *struct {
				ArtistImageURL string `json:"artistImageUrl"`
			} `json:"artist"`
		} `json:"subsonic-response"`
	}
	if err := json.Unmarshal(proxyRec.Body.Bytes(), &proxyWrap); err != nil {
		t.Fatalf("decode proxied getArtist: %v (body=%s)", err, proxyRec.Body.String())
	}
	if proxyWrap.SubsonicResponse.Artist == nil || !strings.HasPrefix(proxyWrap.SubsonicResponse.Artist.ArtistImageURL, "https://music.example.com/rest/publicCover.view?") {
		t.Fatalf("proxied cached getArtist artistImageUrl = %+v, want https://music.example.com/rest/publicCover.view?...", proxyWrap.SubsonicResponse.Artist)
	}

	extArEnv := callREST(t, srv, http.MethodGet, "getArtist.view?"+testQS+"&apiKey="+apiKey+"&id="+extArtistID)
	if extArEnv.Status != "ok" || extArEnv.Artist == nil || extArEnv.Artist.ArtistImageURL != extURL {
		t.Fatalf("getArtist[external] = %+v, want %q", extArEnv.Artist, extURL)
	}

	// 3. getArtistInfo & getArtistInfo2 (including similarArtist)
	info1 := callREST(t, srv, http.MethodGet, "getArtistInfo.view?"+testQS+"&apiKey="+apiKey+"&id="+artistID)
	if info1.Status != "ok" || info1.ArtistInfo == nil {
		t.Fatalf("getArtistInfo = %+v", info1)
	}
	assertFullLocalPublicCover(t, "getArtistInfo[local]", info1.ArtistInfo.LargeImageURL)

	info1Ext := callREST(t, srv, http.MethodGet, "getArtistInfo.view?"+testQS+"&apiKey="+apiKey+"&id="+extArtistID)
	if info1Ext.Status != "ok" || info1Ext.ArtistInfo == nil || info1Ext.ArtistInfo.LargeImageURL != extURL {
		t.Fatalf("getArtistInfo[external] = %+v, want %q", info1Ext.ArtistInfo, extURL)
	}

	info2 := callREST(t, srv, http.MethodGet, "getArtistInfo2.view?"+testQS+"&apiKey="+apiKey+"&id="+artistID)
	if info2.Status != "ok" || info2.ArtistInfo2 == nil {
		t.Fatalf("getArtistInfo2 = %+v", info2)
	}
	assertFullLocalPublicCover(t, "getArtistInfo2[local]", info2.ArtistInfo2.LargeImageURL)
	if len(info2.ArtistInfo2.SimilarArtist) != 2 {
		t.Fatalf("getArtistInfo2 similarArtist len = %d, want 2", len(info2.ArtistInfo2.SimilarArtist))
	}
	for _, sa := range info2.ArtistInfo2.SimilarArtist {
		if sa.ID == extArtistID && sa.ArtistImageURL != extURL {
			t.Fatalf("similarArtist[external] = %q, want %q", sa.ArtistImageURL, extURL)
		}
		if sa.ID == relArtistID && (!strings.HasPrefix(sa.ArtistImageURL, "http://") && !strings.HasPrefix(sa.ArtistImageURL, "https://")) {
			t.Fatalf("similarArtist[relative] = %q, want full http(s):// URL", sa.ArtistImageURL)
		}
	}

	// 4. search2 & search3 (both FTS query and empty-query listing)
	s2 := callREST(t, srv, http.MethodGet, "search2.view?"+testQS+"&apiKey="+apiKey+"&query=Artist")
	if s2.Status != "ok" || s2.SearchResult2 == nil || len(s2.SearchResult2.Artist) == 0 {
		t.Fatalf("search2 = %+v", s2)
	}
	for _, a := range s2.SearchResult2.Artist {
		if a.ID == artistID {
			assertFullLocalPublicCover(t, "search2[local]", a.ArtistImageURL)
		} else if a.ID == extArtistID && a.ArtistImageURL != extURL {
			t.Fatalf("search2[external] = %q, want %q", a.ArtistImageURL, extURL)
		} else if a.ID == relArtistID && !strings.HasPrefix(a.ArtistImageURL, "http://") && !strings.HasPrefix(a.ArtistImageURL, "https://") {
			t.Fatalf("search2[relative] = %q, want full http(s):// URL", a.ArtistImageURL)
		}
	}

	s3 := callREST(t, srv, http.MethodGet, "search3.view?"+testQS+"&apiKey="+apiKey+"&query=Artist")
	if s3.Status != "ok" || s3.SearchResult3 == nil || len(s3.SearchResult3.Artist) == 0 {
		t.Fatalf("search3 = %+v", s3)
	}
	for _, a := range s3.SearchResult3.Artist {
		if a.ID == artistID {
			assertFullLocalPublicCover(t, "search3[local]", a.ArtistImageURL)
		} else if a.ID == extArtistID && a.ArtistImageURL != extURL {
			t.Fatalf("search3[external] = %q, want %q", a.ArtistImageURL, extURL)
		} else if a.ID == relArtistID && !strings.HasPrefix(a.ArtistImageURL, "http://") && !strings.HasPrefix(a.ArtistImageURL, "https://") {
			t.Fatalf("search3[relative] = %q, want full http(s):// URL", a.ArtistImageURL)
		}
	}

	s3Empty := callREST(t, srv, http.MethodGet, "search3.view?"+testQS+"&apiKey="+apiKey+"&query=")
	if s3Empty.Status != "ok" || s3Empty.SearchResult3 == nil || len(s3Empty.SearchResult3.Artist) == 0 {
		t.Fatalf("search3(empty) = %+v", s3Empty)
	}
	for _, a := range s3Empty.SearchResult3.Artist {
		if a.ArtistImageURL != "" && !strings.HasPrefix(a.ArtistImageURL, "http://") && !strings.HasPrefix(a.ArtistImageURL, "https://") {
			t.Fatalf("search3(empty)[%s] = %q, want full http(s):// URL", a.ID, a.ArtistImageURL)
		}
	}

	// 5. getStarred & getStarred2
	st1 := callREST(t, srv, http.MethodGet, "getStarred.view?"+testQS+"&apiKey="+apiKey)
	if st1.Status != "ok" || st1.Starred == nil || len(st1.Starred.Artist) != 3 {
		t.Fatalf("getStarred = %+v", st1)
	}
	for _, a := range st1.Starred.Artist {
		if a.ID == artistID {
			assertFullLocalPublicCover(t, "getStarred[local]", a.ArtistImageURL)
		} else if a.ID == extArtistID && a.ArtistImageURL != extURL {
			t.Fatalf("getStarred[external] = %q, want %q", a.ArtistImageURL, extURL)
		} else if a.ID == relArtistID && !strings.HasPrefix(a.ArtistImageURL, "http://") && !strings.HasPrefix(a.ArtistImageURL, "https://") {
			t.Fatalf("getStarred[relative] = %q, want full http(s):// URL", a.ArtistImageURL)
		}
	}

	st2 := callREST(t, srv, http.MethodGet, "getStarred2.view?"+testQS+"&apiKey="+apiKey)
	if st2.Status != "ok" || st2.Starred2 == nil || len(st2.Starred2.Artist) != 3 {
		t.Fatalf("getStarred2 = %+v", st2)
	}
	for _, a := range st2.Starred2.Artist {
		if a.ID == artistID {
			assertFullLocalPublicCover(t, "getStarred2[local]", a.ArtistImageURL)
		} else if a.ID == extArtistID && a.ArtistImageURL != extURL {
			t.Fatalf("getStarred2[external] = %q, want %q", a.ArtistImageURL, extURL)
		} else if a.ID == relArtistID && !strings.HasPrefix(a.ArtistImageURL, "http://") && !strings.HasPrefix(a.ArtistImageURL, "https://") {
			t.Fatalf("getStarred2[relative] = %q, want full http(s):// URL", a.ArtistImageURL)
		}
	}
}
