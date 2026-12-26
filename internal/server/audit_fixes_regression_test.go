package server

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"encoding/xml"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/pulsar-dt/onzoku/internal/db"
	"github.com/pulsar-dt/onzoku/internal/subsonic"
	"github.com/pulsar-dt/onzoku/internal/transcode"
	"github.com/pulsar-dt/onzoku/internal/types"
)

func TestUserManagementEmptyPasswordAndExplicitFolders(t *testing.T) {
	srv := newTestServer(t)
	defer srv.Shutdown()

	ctx := context.Background()
	lib1, err := srv.store.Scanner.UpsertLibrary(ctx, "Lib1", "/music/lib1")
	if err != nil {
		t.Fatal(err)
	}
	lib2, err := srv.store.Scanner.UpsertLibrary(ctx, "Lib2", "/music/lib2")
	if err != nil {
		t.Fatal(err)
	}

	// 1. createUser with invalid musicFolderId must fail BEFORE creating the user.
	resBad := callREST(t, srv, http.MethodGet, "createUser.view?u=admin&p=password&v=1.16.1&c=test&f=json&username=badfolderuser&password=secret&email=b@example.com&musicFolderId=notanint")
	if resBad.Status != "failed" || resBad.Error == nil || resBad.Error.Code != subsonic.ErrMissingParameter {
		t.Fatalf("createUser invalid musicFolderId = %+v, want ErrMissingParameter", resBad)
	}
	if u, _ := srv.store.Users.GetUserByUsername(ctx, "badfolderuser"); u != nil {
		t.Fatalf("user badfolderuser should not have been created on invalid musicFolderId")
	}

	// 2. createUser with explicit musicFolderId grants ONLY that library, not all libraries.
	resGood := callREST(t, srv, http.MethodGet, "createUser.view?u=admin&p=password&v=1.16.1&c=test&f=json&username=scopeduser&password=secret&email=s@example.com&musicFolderId="+strconv.Itoa(lib2))
	if resGood.Status != "ok" {
		t.Fatalf("createUser explicit folder = %+v, want ok", resGood)
	}
	scoped, err := srv.store.Users.GetUserByUsername(ctx, "scopeduser")
	if err != nil || scoped == nil {
		t.Fatalf("get scopeduser: %v", err)
	}
	folders, err := srv.store.Users.GetUserLibraryAccess(ctx, scoped.ID)
	if err != nil {
		t.Fatalf("GetUserLibraries: %v", err)
	}
	if len(folders) != 1 || folders[0] != lib2 {
		t.Fatalf("scopeduser libraries = %v, want [%d] (not lib1=%d)", folders, lib2, lib1)
	}

	// 3. updateUser with empty password or empty enc: password must fail with ErrMissingParameter.
	for _, rawPass := range []string{"", "enc:"} {
		q := url.Values{
			"u":        {"admin"},
			"p":        {"password"},
			"v":        {"1.16.1"},
			"c":        {"test"},
			"f":        {"json"},
			"username": {"scopeduser"},
			"password": {rawPass},
		}
		resUpd := callREST(t, srv, http.MethodGet, "updateUser.view?"+q.Encode())
		if resUpd.Status != "failed" || resUpd.Error == nil || resUpd.Error.Code != subsonic.ErrMissingParameter {
			t.Fatalf("updateUser password=%q = %+v, want ErrMissingParameter", rawPass, resUpd)
		}
	}

	// 4. Invite user with explicit musicFolderIds grants ONLY those folders.
	invBody, _ := json.Marshal(map[string]any{
		"username":       "invitedscoped",
		"email":          "inv@example.com",
		"musicFolderIds": []int{lib2},
	})
	req := httptest.NewRequest(http.MethodPost, "http://localhost/rest/onzoku/admin/users/invite?u=admin&p=password&v=1.16.1&c=test", bytes.NewReader(invBody))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	srv.Router().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("invite status = %d, body = %s", w.Code, w.Body.String())
	}
	invUser, err := srv.store.Users.GetUserByUsername(ctx, "invitedscoped")
	if err != nil || invUser == nil {
		t.Fatalf("get invitedscoped: %v", err)
	}
	invFolders, err := srv.store.Users.GetUserLibraryAccess(ctx, invUser.ID)
	if err != nil {
		t.Fatalf("GetUserLibraries invitedscoped: %v", err)
	}
	if len(invFolders) != 1 || invFolders[0] != lib2 {
		t.Fatalf("invitedscoped libraries = %v, want [%d]", invFolders, lib2)
	}
}

func TestSearchCountZeroLibraryAccessAndFiltering(t *testing.T) {
	srv := newTestServer(t)
	defer srv.Shutdown()

	ctx := context.Background()
	alice, _ := srv.store.Users.GetUserByUsername(ctx, "alice")
	lib1, _ := srv.store.Scanner.UpsertLibrary(ctx, "L1", "/music/l1")
	lib2, _ := srv.store.Scanner.UpsertLibrary(ctx, "L2", "/music/l2")
	_ = srv.store.Users.GrantLibraryAccess(ctx, alice.ID, lib1)
	srv.clearAuthCache()

	// Seed artist/album/track in lib1 and lib2.
	_ = srv.store.Scanner.UpsertArtist(ctx, "ar1", "Starlight One", "Starlight One")
	_ = srv.store.Scanner.UpsertArtist(ctx, "ar2", "Starlight Two", "Starlight Two")
	_, _ = srv.store.DB().ExecContext(ctx, `INSERT INTO library_artist (library_id, artist_id) VALUES (?, ?), (?, ?)`, lib1, "ar1", lib2, "ar2")
	_ = srv.store.Scanner.CreateAlbum(ctx, "al1", lib1, "Starlight Album 1", "Starlight Album 1")
	_ = srv.store.Scanner.CreateAlbum(ctx, "al2", lib2, "Starlight Album 2", "Starlight Album 2")
	_ = srv.store.Tracks.CreateTrack(ctx, &db.TrackModel{
		ID: "tr1", LibraryID: sql.NullInt64{Int64: int64(lib1), Valid: true},
		ArtistID: sql.NullString{String: "ar1", Valid: true},
		AlbumID:  sql.NullString{String: "al1", Valid: true},
		Path: "/music/l1/1.mp3", Title: "Starlight Song 1", Artist: "Starlight One", Album: "Starlight Album 1",
		Genre: "Synth", Suffix: "mp3", Lyrics: []byte("[]"),
	})
	_ = srv.store.Tracks.CreateTrack(ctx, &db.TrackModel{
		ID: "tr2", LibraryID: sql.NullInt64{Int64: int64(lib2), Valid: true},
		ArtistID: sql.NullString{String: "ar2", Valid: true},
		AlbumID:  sql.NullString{String: "al2", Valid: true},
		Path: "/music/l2/2.mp3", Title: "Starlight Song 2", Artist: "Starlight Two", Album: "Starlight Album 2",
		Genre: "Synth", Suffix: "mp3", Lyrics: []byte("[]"),
	})
	_, _ = srv.store.DB().ExecContext(ctx, `DELETE FROM search_index`)
	for _, row := range [][3]string{
		{"ar1", "artist", "Starlight One"},
		{"ar2", "artist", "Starlight Two"},
		{"al1", "album", "Starlight Album 1"},
		{"al2", "album", "Starlight Album 2"},
		{"tr1", "track", "Starlight Song 1"},
		{"tr2", "track", "Starlight Song 2"},
	} {
		_, _ = srv.store.DB().ExecContext(ctx, `INSERT INTO search_index (item_id, item_type, text_content) VALUES (?, ?, ?)`, row[0], row[1], row[2])
	}

	// 1. songCount=0 / artistCount=0 / albumCount=0 returns 0 items for those types.
	resZero := callREST(t, srv, http.MethodGet, "search3.view?u=alice&p=wonderland&v=1.16.1&c=test&f=json&query=Starlight&artistCount=0&albumCount=0&songCount=10")
	if resZero.Status != "ok" || resZero.SearchResult3 == nil {
		t.Fatalf("search3 zero counts = %+v", resZero)
	}
	if len(resZero.SearchResult3.Artist) != 0 || len(resZero.SearchResult3.Album) != 0 || len(resZero.SearchResult3.Song) != 1 {
		t.Fatalf("expected 0 artists, 0 albums, 1 song; got artists=%d albums=%d songs=%d",
			len(resZero.SearchResult3.Artist), len(resZero.SearchResult3.Album), len(resZero.SearchResult3.Song))
	}

	// 2. Unauthorized musicFolderId returns empty results (does NOT fall back to all accessible libraries).
	resUnauth := callREST(t, srv, http.MethodGet, "search3.view?u=alice&p=wonderland&v=1.16.1&c=test&f=json&query=Starlight&musicFolderId="+strconv.Itoa(lib2))
	if resUnauth.Status != "ok" || resUnauth.SearchResult3 == nil {
		t.Fatalf("search3 unauth lib = %+v", resUnauth)
	}
	if len(resUnauth.SearchResult3.Artist) != 0 || len(resUnauth.SearchResult3.Album) != 0 || len(resUnauth.SearchResult3.Song) != 0 {
		t.Fatalf("expected empty search3 for unauthorized lib2, got %+v", resUnauth.SearchResult3)
	}

	// 3. Admin with access to both libs filtering by lib1 only gets lib1 artists/albums/songs.
	admin, _ := srv.store.Users.GetUserByUsername(ctx, "admin")
	_ = srv.store.Users.GrantLibraryAccess(ctx, admin.ID, lib1)
	_ = srv.store.Users.GrantLibraryAccess(ctx, admin.ID, lib2)
	srv.clearAuthCache()

	resScoped := callREST(t, srv, http.MethodGet, "search3.view?u=admin&p=password&v=1.16.1&c=test&f=json&query=Starlight&musicFolderId="+strconv.Itoa(lib1))
	if resScoped.Status != "ok" || resScoped.SearchResult3 == nil {
		t.Fatalf("search3 scoped lib1 = %+v", resScoped)
	}
	if len(resScoped.SearchResult3.Artist) != 1 || resScoped.SearchResult3.Artist[0].ID != "ar1" {
		t.Fatalf("expected only ar1, got %+v", resScoped.SearchResult3.Artist)
	}
	if len(resScoped.SearchResult3.Album) != 1 || resScoped.SearchResult3.Album[0].ID != "al1" {
		t.Fatalf("expected only al1, got %+v", resScoped.SearchResult3.Album)
	}
	if len(resScoped.SearchResult3.Song) != 1 || resScoped.SearchResult3.Song[0].ID != "tr1" {
		t.Fatalf("expected only tr1, got %+v", resScoped.SearchResult3.Song)
	}

	// 4. Negative offset clamping + musicFolderId in getAlbumList2, getSongsByGenre, getStarred2.
	resGenre := callREST(t, srv, http.MethodGet, "getSongsByGenre.view?u=admin&p=password&v=1.16.1&c=test&f=json&genre=Synth&offset=-5&musicFolderId="+strconv.Itoa(lib1))
	if resGenre.Status != "ok" || resGenre.SongsByGenre == nil || len(resGenre.SongsByGenre.Song) != 1 || resGenre.SongsByGenre.Song[0].ID != "tr1" {
		t.Fatalf("getSongsByGenre scoped = %+v", resGenre)
	}
	resGenreUnauth := callREST(t, srv, http.MethodGet, "getSongsByGenre.view?u=alice&p=wonderland&v=1.16.1&c=test&f=json&genre=Synth&musicFolderId="+strconv.Itoa(lib2))
	if resGenreUnauth.Status != "ok" || resGenreUnauth.SongsByGenre == nil || len(resGenreUnauth.SongsByGenre.Song) != 0 {
		t.Fatalf("getSongsByGenre unauth = %+v", resGenreUnauth)
	}

	// 5. Starred songs filtered by musicFolderId; and alice cannot star/rate/scrobble tr2 in inaccessible lib2.
	_ = callREST(t, srv, http.MethodGet, "star.view?u=admin&p=password&v=1.16.1&c=test&f=json&id=tr1&id=tr2")
	resStarred := callREST(t, srv, http.MethodGet, "getStarred2.view?u=admin&p=password&v=1.16.1&c=test&f=json&musicFolderId="+strconv.Itoa(lib1))
	if resStarred.Status != "ok" || resStarred.Starred2 == nil || len(resStarred.Starred2.Song) != 1 || resStarred.Starred2.Song[0].ID != "tr1" {
		t.Fatalf("getStarred2 lib1 = %+v", resStarred.Starred2)
	}

	for _, ep := range []string{
		"star.view?u=alice&p=wonderland&v=1.16.1&c=test&f=json&id=tr2",
		"unstar.view?u=alice&p=wonderland&v=1.16.1&c=test&f=json&id=tr2",
		"setRating.view?u=alice&p=wonderland&v=1.16.1&c=test&f=json&id=tr2&rating=5",
		"scrobble.view?u=alice&p=wonderland&v=1.16.1&c=test&f=json&id=tr2",
		"scrobble.view?u=alice&p=wonderland&v=1.16.1&c=test&f=json&id=tr2&submission=false",
	} {
		r := callREST(t, srv, http.MethodGet, ep)
		if r.Status != "failed" || r.Error == nil || r.Error.Code != subsonic.ErrDataNotFound {
			t.Fatalf("%s = %+v, want ErrDataNotFound", ep, r)
		}
	}
}

func TestQueueColdHydrationRemapsCurrentIndex(t *testing.T) {
	srv := newTestServer(t)
	defer srv.Shutdown()

	ctx := context.Background()
	admin, _ := srv.store.Users.GetUserByUsername(ctx, "admin")
	lib1, _ := srv.store.Scanner.UpsertLibrary(ctx, "QLib", "/music/q")
	_ = srv.store.Users.GrantLibraryAccess(ctx, admin.ID, lib1)

	_ = srv.store.Tracks.CreateTrack(ctx, &db.TrackModel{
		ID: "qt2", LibraryID: sql.NullInt64{Int64: int64(lib1), Valid: true},
		Path: "/music/q/2.mp3", Title: "Second", Suffix: "mp3", Lyrics: []byte("[]"),
	})
	_ = srv.store.Tracks.CreateTrack(ctx, &db.TrackModel{
		ID: "qt3", LibraryID: sql.NullInt64{Int64: int64(lib1), Valid: true},
		Path: "/music/q/3.mp3", Title: "Third", Suffix: "mp3", Lyrics: []byte("[]"),
	})

	// Persist queue referencing ["qt1-deleted", "qt2", "qt3"] with CurrentIndex=1 ("qt2").
	if err := srv.store.Interactions.UpsertPlayQueue(ctx, &db.PlayQueueModel{
		UserID:       admin.ID,
		CurrentID:    "qt2",
		CurrentIndex: 1,
		PositionMs:   1234,
		EntryIDsJSON: `["qt1-deleted","qt2","qt3"]`,
		ChangedAt:    time.Now().UTC(),
		ChangedBy:    "test",
	}); err != nil {
		t.Fatalf("UpsertPlayQueue: %v", err)
	}

	qm := NewQueueManager()
	qm.SetStore(srv.store)
	got, ok, err := qm.Get(admin.ID)
	if err != nil || !ok || got == nil {
		t.Fatalf("expected cold queue hydration to succeed, got ok=%v err=%v", ok, err)
	}
	if len(got.Entry) != 2 || got.Entry[0].ID != "qt2" {
		t.Fatalf("entries = %+v, want [qt2, qt3]", got.Entry)
	}
	if got.CurrentIndex != 0 || got.Current != "qt2" {
		t.Fatalf("remapped CurrentIndex=%d Current=%q, want 0 / qt2", got.CurrentIndex, got.Current)
	}
}

func TestPlaylistCreateUpdateHydrationAndClearComment(t *testing.T) {
	srv := newTestServer(t)
	defer srv.Shutdown()

	ctx := context.Background()
	admin, _ := srv.store.Users.GetUserByUsername(ctx, "admin")
	lib1, _ := srv.store.Scanner.UpsertLibrary(ctx, "PLib", "/music/pl")
	_ = srv.store.Users.GrantLibraryAccess(ctx, admin.ID, lib1)
	_ = srv.store.Tracks.CreateTrack(ctx, &db.TrackModel{
		ID: "pt1", LibraryID: sql.NullInt64{Int64: int64(lib1), Valid: true},
		Path: "/music/pl/1.mp3", Title: "P1", Suffix: "mp3", Lyrics: []byte("[]"),
	})

	created := callREST(t, srv, http.MethodGet, "createPlaylist.view?u=admin&p=password&v=1.16.1&c=test&f=json&name=MyList&songId=pt1")
	if created.Status != "ok" || created.Playlist == nil {
		t.Fatalf("createPlaylist = %+v", created)
	}
	plID := created.Playlist.ID

	// Replacing tracks via createPlaylist?playlistId=... must return hydrated resp.Playlist.
	replaced := callREST(t, srv, http.MethodGet, "createPlaylist.view?u=admin&p=password&v=1.16.1&c=test&f=json&playlistId="+plID+"&name=Renamed&songId=pt1")
	if replaced.Status != "ok" || replaced.Playlist == nil || replaced.Playlist.Name != "Renamed" || len(replaced.Playlist.Entry) != 1 {
		t.Fatalf("createPlaylist(playlistId) = %+v, want hydrated playlist", replaced)
	}

	// Set then clear comment via updatePlaylist?comment=.
	_ = callREST(t, srv, http.MethodGet, "updatePlaylist.view?u=admin&p=password&v=1.16.1&c=test&f=json&playlistId="+plID+"&comment=hello")
	_ = callREST(t, srv, http.MethodGet, "updatePlaylist.view?u=admin&p=password&v=1.16.1&c=test&f=json&playlistId="+plID+"&comment=")
	got := callREST(t, srv, http.MethodGet, "getPlaylist.view?u=admin&p=password&v=1.16.1&c=test&f=json&id="+plID)
	if got.Status != "ok" || got.Playlist == nil || got.Playlist.Comment != "" {
		t.Fatalf("expected cleared comment, got %+v", got.Playlist)
	}
}

func TestCORSAndShareCookieSecretAndCoverHeadAndTranscodeAndXML(t *testing.T) {
	srv := newTestServer(t)
	defer srv.Shutdown()

	// 1. CORS headers include DELETE and X-Onzoku-Session-Token; /share/ has no blanket CSP from cors().
	reqOpt := httptest.NewRequest(http.MethodOptions, "http://localhost/share/abc", nil)
	wOpt := httptest.NewRecorder()
	srv.Router().ServeHTTP(wOpt, reqOpt)
	if !strings.Contains(wOpt.Header().Get("Access-Control-Allow-Methods"), "DELETE") {
		t.Errorf("CORS methods = %q, want DELETE", wOpt.Header().Get("Access-Control-Allow-Methods"))
	}
	if !strings.Contains(wOpt.Header().Get("Access-Control-Allow-Headers"), "X-Onzoku-Session-Token") {
		t.Errorf("CORS headers = %q, want X-Onzoku-Session-Token", wOpt.Header().Get("Access-Control-Allow-Headers"))
	}
	if csp := wOpt.Header().Get("Content-Security-Policy"); csp != "" {
		t.Errorf("expected no blanket CSP on /share/ OPTIONS, got %q", csp)
	}

	// 2. shareCookieSecret derives from subsonic.MasterKey() when config.MasterKey is empty.
	srv.config.MasterKey = ""
	if len(subsonic.MasterKey()) > 0 {
		s1 := srv.shareCookieSecret()
		s2 := srv.shareCookieSecret()
		if len(s1) != 32 || !bytes.Equal(s1, s2) {
			t.Fatalf("shareCookieSecret not deterministic 32-byte key: len=%d", len(s1))
		}
	}

	// 3. Cover HEAD sets Content-Length and sends empty body; cache key fingerprints mtime+size.
	ctx := context.Background()
	admin, _ := srv.store.Users.GetUserByUsername(ctx, "admin")
	lib1, _ := srv.store.Scanner.UpsertLibrary(ctx, "CLib", "/music/c")
	_ = srv.store.Users.GrantLibraryAccess(ctx, admin.ID, lib1)
	imgPath := filepath.Join(srv.config.DataDir, "c1.png")
	var buf bytes.Buffer
	img := image.NewRGBA(image.Rect(0, 0, 16, 16))
	img.SetRGBA(0, 0, color.RGBA{R: 255, A: 255})
	_ = png.Encode(&buf, img)
	_ = os.WriteFile(imgPath, buf.Bytes(), 0o644)
	_ = srv.store.Tracks.CreateTrack(ctx, &db.TrackModel{
		ID: "ct1", LibraryID: sql.NullInt64{Int64: int64(lib1), Valid: true},
		Path: "/music/c/1.mp3", EmbedArtPath: imgPath, Title: "C1", Suffix: "mp3", Lyrics: []byte("[]"),
	})

	headReq := httptest.NewRequest(http.MethodHead, "http://localhost/rest/getCoverArt.view?u=admin&p=password&v=1.16.1&c=test&id=mf-ct1", nil)
	headW := httptest.NewRecorder()
	srv.Router().ServeHTTP(headW, headReq)
	if headW.Code != http.StatusOK || headW.Body.Len() != 0 {
		t.Fatalf("HEAD getCoverArt code=%d bodyLen=%d, want 200/0", headW.Code, headW.Body.Len())
	}
	if cl := headW.Header().Get("Content-Length"); cl != strconv.Itoa(buf.Len()) {
		t.Fatalf("HEAD getCoverArt Content-Length=%q, want %d", cl, buf.Len())
	}

	// 4. Transcode profile rejects bitrate <= 0 and > 1024 for lossy formats; CodecForSuffix lowercases.
	badBR := callREST(t, srv, http.MethodGet, "onzoku/transcodeProfile?u=admin&p=password&v=1.16.1&c=test&f=json&action=create&format=mp3&bitrate=0")
	if badBR.Status != "failed" || badBR.Error == nil || badBR.Error.Code != subsonic.ErrMissingParameter {
		t.Fatalf("create mp3 bitrate=0 = %+v, want ErrMissingParameter", badBR)
	}
	tooHighBR := callREST(t, srv, http.MethodGet, "onzoku/transcodeProfile?u=admin&p=password&v=1.16.1&c=test&f=json&action=create&format=mp3&bitrate=9999")
	if tooHighBR.Status != "failed" || tooHighBR.Error == nil || tooHighBR.Error.Code != subsonic.ErrMissingParameter {
		t.Fatalf("create mp3 bitrate=9999 = %+v, want ErrMissingParameter", tooHighBR)
	}
	if got := transcode.CodecForSuffix("FLAC"); got != "flac" {
		t.Fatalf("CodecForSuffix(FLAC) = %q, want flac", got)
	}
	if got := srcCodecFor("/music/TRACK.FLAC"); got != "flac" {
		t.Fatalf("srcCodecFor(TRACK.FLAC) = %q, want flac", got)
	}

	// 5. Content-Disposition RFC 6266/5987 helper.
	cd := formatAttachmentDisposition("日本語 track.flac")
	if !strings.Contains(cd, `filename="`) || !strings.Contains(cd, `filename*=UTF-8''`) {
		t.Fatalf("unexpected Content-Disposition: %q", cd)
	}

	// 6. XML namespace and OpenSubsonic extensions XML structure + ErrForbidden == 50.
	if errObj := subsonic.NewError(subsonic.ErrForbidden); errObj.Code != 50 {
		t.Fatalf("NewError(ErrForbidden).Code = %d, want 50", errObj.Code)
	}
	resp := subsonic.NewResponse(nil)
	resp.Extensions = []types.OpenSubsonicExtension{{Name: "formPost", Versions: []int{1}}}
	xmlBytes, err := xml.Marshal(resp)
	if err != nil {
		t.Fatalf("xml.Marshal: %v", err)
	}
	xmlStr := string(xmlBytes)
	if !strings.Contains(xmlStr, `xmlns="http://subsonic.org/restapi"`) {
		t.Fatalf("XML missing subsonic namespace: %s", xmlStr)
	}
	if !strings.Contains(xmlStr, `<openSubsonicExtensions name="formPost"><versions>1</versions>`) {
		t.Fatalf("XML openSubsonicExtensions mismatch: %s", xmlStr)
	}
}
