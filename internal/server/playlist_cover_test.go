package server

import (
	"bytes"
	"context"
	"database/sql"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/rapidfuge/onzoku/internal/db"
	"github.com/rapidfuge/onzoku/internal/subsonic"
)

func seedPlaylistUser(t *testing.T, srv *Server, name string, admin bool) (userID, apiKey string, libID int) {
	t.Helper()
	ctx := context.Background()
	now := time.Now()
	pass, err := subsonic.EncryptPassword(name + "-pass")
	if err != nil {
		t.Fatal(err)
	}
	u := &db.UserModel{
		ID:           subsonic.GenerateID(),
		UserName:     name,
		Name:         name,
		Password:     pass,
		RoleStream:   true,
		RoleDownload: true,
		RolePlaylist: true,
		RoleCoverArt: true,
		RoleAdmin:    admin,
		CreatedAt:    now,
		UpdatedAt:    now,
	}
	if err := srv.store.Users.CreateUser(ctx, u); err != nil {
		t.Fatal(err)
	}
	apiKey = name + "-pl-key"
	if err := srv.store.Users.CreateAPIKey(ctx, &db.APIKeyModel{
		ID:         subsonic.GenerateID(),
		UserID:     u.ID,
		Name:       name,
		APIKeyHash: subsonic.HashAPIKey(apiKey),
		CreatedAt:  now,
	}); err != nil {
		t.Fatal(err)
	}
	libPath := t.TempDir()
	libID, err = srv.store.Scanner.UpsertLibrary(ctx, name+"-pl-lib", libPath)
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

func makeSolidJPEG(t *testing.T, w, h int, c color.RGBA) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 95}); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func makeSolidPNG(t *testing.T, w, h int, c color.RGBA) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func seedAlbumWithCover(t *testing.T, srv *Server, libID int, name string, artPath string) (albumID, trackID string) {
	t.Helper()
	ctx := context.Background()
	now := time.Now()
	artistID := subsonic.GenerateID()
	if err := srv.store.Scanner.UpsertArtist(ctx, artistID, "Artist "+name, "Artist "+name); err != nil {
		t.Fatal(err)
	}
	albumID = subsonic.GenerateID()
	if err := srv.store.Scanner.CreateAlbum(ctx, albumID, libID, name, name); err != nil {
		t.Fatal(err)
	}
	if artPath != "" {
		if err := srv.store.Scanner.SetAlbumCover(ctx, albumID, "", "", "", artPath, "local"); err != nil {
			t.Fatal(err)
		}
	}
	trackID = "t-" + subsonic.GenerateID()
	tm := &db.TrackModel{
		ID:                 trackID,
		LibraryID:          sql.NullInt64{Int64: int64(libID), Valid: true},
		FolderID:           "/lib/" + name,
		Path:               "/lib/" + name + "/" + trackID + ".flac",
		EmbedArtPath:       artPath,
		Title:              "Track " + name,
		Artist:             "Artist " + name,
		ArtistID:           sql.NullString{String: artistID, Valid: true},
		Album:              name,
		AlbumID:            sql.NullString{String: albumID, Valid: true},
		AlbumArtist:        "Artist " + name,
		Genre:              "Pop",
		Year:               2025,
		TrackNumber:        1,
		DiscNumber:         1,
		SortTitle:          "Track " + name,
		SortName:           "Track " + name,
		DisplayArtist:      "Artist " + name,
		DisplayAlbumArtist: "Artist " + name,
		Suffix:             "flac",
		Size:               1000,
		Duration:           120,
		BitRate:            900,
		SampleRate:         44100,
		Channels:           2,
		BitDepth:           16,
		BirthTime:          sql.NullTime{Time: now, Valid: true},
		Lyrics:             []byte("[]"),
	}
	if err := srv.store.Tracks.CreateTrack(ctx, tm); err != nil {
		t.Fatal(err)
	}
	return albumID, trackID
}

func assertPixelNear(t *testing.T, img image.Image, x, y int, want color.RGBA) {
	t.Helper()
	r, g, b, _ := img.At(x, y).RGBA()
	gr, gg, gb := int(r>>8), int(g>>8), int(b>>8)
	diff := func(a, b int) int {
		if a > b {
			return a - b
		}
		return b - a
	}
	const tol = 25
	if diff(gr, int(want.R)) > tol || diff(gg, int(want.G)) > tol || diff(gb, int(want.B)) > tol {
		t.Errorf("pixel(%d,%d) = RGB(%d,%d,%d), want near RGB(%d,%d,%d)", x, y, gr, gg, gb, want.R, want.G, want.B)
	}
}

func fetchCoverArt(t *testing.T, srv *Server, apiKey, id, size string) *httptest.ResponseRecorder {
	t.Helper()
	q := url.Values{}
	q.Set("v", "1.16.1")
	q.Set("c", "test")
	q.Set("f", "json")
	q.Set("apiKey", apiKey)
	q.Set("id", id)
	if size != "" {
		q.Set("size", size)
	}
	req, err := http.NewRequest(http.MethodGet, "http://localhost/rest/getCoverArt.view?"+q.Encode(), nil)
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	srv.Router().ServeHTTP(w, req)
	return w
}

func TestPlaylistCoverArtMetadata(t *testing.T) {
	srv := newTestServer(t)
	_, apiKey, libID := seedPlaylistUser(t, srv, "plmeta", false)

	artDir := t.TempDir()
	artPath := filepath.Join(artDir, "a1.jpg")
	if err := os.WriteFile(artPath, makeSolidJPEG(t, 200, 200, color.RGBA{R: 220, G: 40, B: 40, A: 255}), 0o644); err != nil {
		t.Fatal(err)
	}
	_, tid := seedAlbumWithCover(t, srv, libID, "MetaAlbum", artPath)

	// 1. Empty playlist has no coverArt.
	emptyResp := callREST(t, srv, http.MethodGet, "createPlaylist.view?"+testQS+"&apiKey="+apiKey+"&name=Empty")
	if emptyResp.Status != "ok" || emptyResp.Playlist == nil {
		t.Fatalf("createPlaylist empty failed: %+v", emptyResp)
	}
	emptyID := emptyResp.Playlist.ID
	if emptyResp.Playlist.CoverArt != "" {
		t.Errorf("empty playlist coverArt = %q, want empty", emptyResp.Playlist.CoverArt)
	}

	// 2. Non-empty playlist gets coverArt = "pl-<id>" in createPlaylist, getPlaylist, and getPlaylists.
	fullResp := callREST(t, srv, http.MethodGet, "createPlaylist.view?"+testQS+"&apiKey="+apiKey+"&name=HasTracks&songId="+tid)
	if fullResp.Status != "ok" || fullResp.Playlist == nil {
		t.Fatalf("createPlaylist non-empty failed: %+v", fullResp)
	}
	fullID := fullResp.Playlist.ID
	wantCover := "pl-" + fullID
	if fullResp.Playlist.CoverArt != wantCover {
		t.Errorf("createPlaylist coverArt = %q, want %q", fullResp.Playlist.CoverArt, wantCover)
	}

	getOne := callREST(t, srv, http.MethodGet, "getPlaylist.view?"+testQS+"&apiKey="+apiKey+"&id="+fullID)
	if getOne.Status != "ok" || getOne.Playlist == nil {
		t.Fatalf("getPlaylist failed: %+v", getOne)
	}
	if getOne.Playlist.CoverArt != wantCover {
		t.Errorf("getPlaylist coverArt = %q, want %q", getOne.Playlist.CoverArt, wantCover)
	}

	getAll := callREST(t, srv, http.MethodGet, "getPlaylists.view?"+testQS+"&apiKey="+apiKey)
	if getAll.Status != "ok" || getAll.Playlists == nil {
		t.Fatalf("getPlaylists failed: %+v", getAll)
	}
	foundEmpty, foundFull := false, false
	for _, pl := range getAll.Playlists.Playlist {
		switch pl.ID {
		case emptyID:
			foundEmpty = true
			if pl.CoverArt != "" {
				t.Errorf("getPlaylists empty coverArt = %q, want empty", pl.CoverArt)
			}
		case fullID:
			foundFull = true
			if pl.CoverArt != wantCover {
				t.Errorf("getPlaylists full coverArt = %q, want %q", pl.CoverArt, wantCover)
			}
		}
	}
	if !foundEmpty || !foundFull {
		t.Fatalf("expected both playlists in getPlaylists (empty=%v, full=%v)", foundEmpty, foundFull)
	}

	// 3. Adding a custom cover on disk makes even an empty playlist expose coverArt = "pl-<id>".
	customDir := filepath.Join(srv.config.DataDir, "covers", "playlists")
	if err := os.MkdirAll(customDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(customDir, "pl-"+emptyID+".jpg"), makeSolidJPEG(t, 100, 100, color.RGBA{R: 10, G: 200, B: 10, A: 255}), 0o644); err != nil {
		t.Fatal(err)
	}
	getEmpty := callREST(t, srv, http.MethodGet, "getPlaylist.view?"+testQS+"&apiKey="+apiKey+"&id="+emptyID)
	if getEmpty.Playlist == nil || getEmpty.Playlist.CoverArt != "pl-"+emptyID {
		t.Errorf("empty playlist with custom cover: coverArt = %q, want %q", getEmpty.Playlist.CoverArt, "pl-"+emptyID)
	}
}

func TestPlaylistCoverCollageAndResize(t *testing.T) {
	srv := newTestServer(t)
	_, apiKey, libID := seedPlaylistUser(t, srv, "collage", false)

	artDir := t.TempDir()
	colors := []color.RGBA{
		{R: 220, G: 30, B: 30, A: 255},   // Red
		{R: 30, G: 200, B: 30, A: 255},   // Green
		{R: 30, G: 60, B: 220, A: 255},   // Blue
		{R: 230, G: 210, B: 30, A: 255},  // Yellow
		{R: 200, G: 40, B: 200, A: 255},  // Magenta (for update test)
	}
	trackIDs := make([]string, len(colors))
	for i, c := range colors {
		p := filepath.Join(artDir, "alb_"+string(rune('a'+i))+".jpg")
		if err := os.WriteFile(p, makeSolidJPEG(t, 300, 300, c), 0o644); err != nil {
			t.Fatal(err)
		}
		_, tid := seedAlbumWithCover(t, srv, libID, "Album"+string(rune('A'+i)), p)
		trackIDs[i] = tid
	}
	_, noCoverTrack := seedAlbumWithCover(t, srv, libID, "NoCoverAlbum", "")

	// 0 covers -> ErrDataNotFound.
	pl0 := callREST(t, srv, http.MethodGet, "createPlaylist.view?"+testQS+"&apiKey="+apiKey+"&name=Zero&songId="+noCoverTrack).Playlist.ID
	w0 := fetchCoverArt(t, srv, apiKey, "pl-"+pl0, "")
	resp0 := decodeSubsonic(t, w0.Body.Bytes())
	if resp0.Status != "failed" || resp0.Error == nil || resp0.Error.Code != subsonic.ErrDataNotFound {
		t.Fatalf("0-cover playlist: got %+v, want ErrDataNotFound", resp0)
	}

	// 1 unique album cover -> resized to 256x256 JPEG, cached on second fetch.
	pl1 := callREST(t, srv, http.MethodGet, "createPlaylist.view?"+testQS+"&apiKey="+apiKey+"&name=One&songId="+trackIDs[0]).Playlist.ID
	w1 := fetchCoverArt(t, srv, apiKey, "pl-"+pl1, "256")
	if w1.Code != http.StatusOK {
		t.Fatalf("1-cover status = %d", w1.Code)
	}
	if got := w1.Header().Get("X-Cache"); got != "MISS" {
		t.Errorf("1-cover first X-Cache = %q, want MISS", got)
	}
	img1, fmt1, err := image.Decode(bytes.NewReader(w1.Body.Bytes()))
	if err != nil {
		t.Fatalf("decode 1-cover: %v", err)
	}
	if fmt1 != "jpeg" || img1.Bounds().Dx() != 256 || img1.Bounds().Dy() != 256 {
		t.Errorf("1-cover = %s %dx%d, want jpeg 256x256", fmt1, img1.Bounds().Dx(), img1.Bounds().Dy())
	}
	assertPixelNear(t, img1, 128, 128, colors[0])

	w1Hit := fetchCoverArt(t, srv, apiKey, "pl-"+pl1, "256")
	if got := w1Hit.Header().Get("X-Cache"); got != "HIT" {
		t.Errorf("1-cover second X-Cache = %q, want HIT", got)
	}

	// 2 unique album covers -> 2x1 side-by-side collage at default 384x384 and resized 256x256.
	pl2 := callREST(t, srv, http.MethodGet, "createPlaylist.view?"+testQS+"&apiKey="+apiKey+"&name=Two&songId="+trackIDs[0]+"&songId="+trackIDs[1]).Playlist.ID
	w2 := fetchCoverArt(t, srv, apiKey, "pl-"+pl2, "")
	if w2.Code != http.StatusOK || w2.Header().Get("Content-Type") != "image/jpeg" {
		t.Fatalf("2-cover status=%d ct=%q", w2.Code, w2.Header().Get("Content-Type"))
	}
	img2, fmt2, err := image.Decode(bytes.NewReader(w2.Body.Bytes()))
	if err != nil {
		t.Fatalf("decode 2-cover: %v", err)
	}
	if fmt2 != "jpeg" || img2.Bounds().Dx() != defaultPlaylistCoverSize || img2.Bounds().Dy() != defaultPlaylistCoverSize {
		t.Errorf("2-cover default = %s %dx%d, want jpeg %dx%d", fmt2, img2.Bounds().Dx(), img2.Bounds().Dy(), defaultPlaylistCoverSize, defaultPlaylistCoverSize)
	}
	assertPixelNear(t, img2, 96, 192, colors[0])
	assertPixelNear(t, img2, 288, 192, colors[1])

	w2Small := fetchCoverArt(t, srv, apiKey, "pl-"+pl2, "256")
	img2s, _, err := image.Decode(bytes.NewReader(w2Small.Body.Bytes()))
	if err != nil || img2s.Bounds().Dx() != 256 || img2s.Bounds().Dy() != 256 {
		t.Fatalf("2-cover ?size=256 failed: err=%v dims=%v", err, img2s.Bounds())
	}

	// 3 unique album covers -> 2x2 collage with 4th tile repeating 1st cover.
	pl3 := callREST(t, srv, http.MethodGet, "createPlaylist.view?"+testQS+"&apiKey="+apiKey+"&name=Three&songId="+trackIDs[0]+"&songId="+trackIDs[1]+"&songId="+trackIDs[2]).Playlist.ID
	w3 := fetchCoverArt(t, srv, apiKey, "pl-"+pl3, "256")
	if w3.Code != http.StatusOK || w3.Header().Get("Content-Type") != "image/jpeg" {
		t.Fatalf("3-cover status=%d ct=%q", w3.Code, w3.Header().Get("Content-Type"))
	}
	img3, fmt3, err := image.Decode(bytes.NewReader(w3.Body.Bytes()))
	if err != nil {
		t.Fatalf("decode 3-cover: %v", err)
	}
	if fmt3 != "jpeg" || img3.Bounds().Dx() != 256 || img3.Bounds().Dy() != 256 {
		t.Errorf("3-cover = %s %dx%d, want jpeg 256x256", fmt3, img3.Bounds().Dx(), img3.Bounds().Dy())
	}
	assertPixelNear(t, img3, 64, 64, colors[0])   // top-left
	assertPixelNear(t, img3, 192, 64, colors[1])  // top-right
	assertPixelNear(t, img3, 64, 192, colors[2])  // bottom-left
	assertPixelNear(t, img3, 192, 192, colors[0]) // bottom-right repeated

	// 4 unique album covers -> 2x2 collage with all 4 distinct colors.
	pl4 := callREST(t, srv, http.MethodGet, "createPlaylist.view?"+testQS+"&apiKey="+apiKey+"&name=Four&songId="+trackIDs[0]+"&songId="+trackIDs[1]+"&songId="+trackIDs[2]+"&songId="+trackIDs[3]).Playlist.ID
	w4 := fetchCoverArt(t, srv, apiKey, "pl-"+pl4, "256")
	if w4.Code != http.StatusOK || w4.Header().Get("Content-Type") != "image/jpeg" {
		t.Fatalf("4-cover status=%d ct=%q", w4.Code, w4.Header().Get("Content-Type"))
	}
	img4, fmt4, err := image.Decode(bytes.NewReader(w4.Body.Bytes()))
	if err != nil {
		t.Fatalf("decode 4-cover: %v", err)
	}
	if fmt4 != "jpeg" || img4.Bounds().Dx() != 256 || img4.Bounds().Dy() != 256 {
		t.Errorf("4-cover = %s %dx%d, want jpeg 256x256", fmt4, img4.Bounds().Dx(), img4.Bounds().Dy())
	}
	assertPixelNear(t, img4, 64, 64, colors[0])
	assertPixelNear(t, img4, 192, 64, colors[1])
	assertPixelNear(t, img4, 64, 192, colors[2])
	assertPixelNear(t, img4, 192, 192, colors[3])

	// Second request hits cache.
	w4Hit := fetchCoverArt(t, srv, apiKey, "pl-"+pl4, "256")
	if got := w4Hit.Header().Get("X-Cache"); got != "HIT" {
		t.Errorf("4-cover second X-Cache = %q, want HIT", got)
	}

	// Updating playlist tracks invalidates cache and refreshes the collage.
	upd := callREST(t, srv, http.MethodGet, "updatePlaylist.view?"+testQS+"&apiKey="+apiKey+"&playlistId="+pl4+"&songIndexToRemove=3&songIdToAdd="+trackIDs[4])
	if upd.Status != "ok" {
		t.Fatalf("updatePlaylist failed: %+v", upd)
	}
	w4Updated := fetchCoverArt(t, srv, apiKey, "pl-"+pl4, "256")
	if got := w4Updated.Header().Get("X-Cache"); got != "MISS" {
		t.Errorf("post-update X-Cache = %q, want MISS", got)
	}
	img4u, _, err := image.Decode(bytes.NewReader(w4Updated.Body.Bytes()))
	if err != nil {
		t.Fatalf("decode updated 4-cover: %v", err)
	}
	assertPixelNear(t, img4u, 192, 192, colors[4])

	// Deleting playlist evicts cache and returns ErrDataNotFound.
	del := callREST(t, srv, http.MethodGet, "deletePlaylist.view?"+testQS+"&apiKey="+apiKey+"&id="+pl4)
	if del.Status != "ok" {
		t.Fatalf("deletePlaylist failed: %+v", del)
	}
	w4Del := fetchCoverArt(t, srv, apiKey, "pl-"+pl4, "256")
	respDel := decodeSubsonic(t, w4Del.Body.Bytes())
	if respDel.Status != "failed" || respDel.Error == nil || respDel.Error.Code != subsonic.ErrDataNotFound {
		t.Fatalf("deleted playlist cover: got %+v, want ErrDataNotFound", respDel)
	}
}

func TestPlaylistCustomCoverOverrideAndTraversal(t *testing.T) {
	srv := newTestServer(t)
	_, apiKey, libID := seedPlaylistUser(t, srv, "customcov", false)

	artDir := t.TempDir()
	red := color.RGBA{R: 220, G: 30, B: 30, A: 255}
	blue := color.RGBA{R: 30, G: 60, B: 220, A: 255}
	magenta := color.RGBA{R: 210, G: 30, B: 210, A: 255}

	p1 := filepath.Join(artDir, "a1.jpg")
	p2 := filepath.Join(artDir, "a2.jpg")
	if err := os.WriteFile(p1, makeSolidJPEG(t, 200, 200, red), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p2, makeSolidJPEG(t, 200, 200, blue), 0o644); err != nil {
		t.Fatal(err)
	}
	_, t1 := seedAlbumWithCover(t, srv, libID, "CustAlb1", p1)
	_, t2 := seedAlbumWithCover(t, srv, libID, "CustAlb2", p2)

	plID := callREST(t, srv, http.MethodGet, "createPlaylist.view?"+testQS+"&apiKey="+apiKey+"&name=Override&songId="+t1+"&songId="+t2).Playlist.ID

	// Warm collage cache first.
	wCollage := fetchCoverArt(t, srv, apiKey, "pl-"+plID, "200")
	if wCollage.Code != http.StatusOK {
		t.Fatalf("collage status = %d", wCollage.Code)
	}

	// Place custom PNG cover on disk.
	customDir := filepath.Join(srv.config.DataDir, "covers", "playlists")
	if err := os.MkdirAll(customDir, 0o755); err != nil {
		t.Fatal(err)
	}
	customPath := filepath.Join(customDir, "pl-"+plID+".png")
	if err := os.WriteFile(customPath, makeSolidPNG(t, 300, 300, magenta), 0o644); err != nil {
		t.Fatal(err)
	}

	wCustom := fetchCoverArt(t, srv, apiKey, "pl-"+plID, "200")
	if wCustom.Code != http.StatusOK {
		t.Fatalf("custom cover status = %d", wCustom.Code)
	}
	img, _, err := image.Decode(bytes.NewReader(wCustom.Body.Bytes()))
	if err != nil {
		t.Fatalf("decode custom cover: %v", err)
	}
	if img.Bounds().Dx() != 200 || img.Bounds().Dy() != 200 {
		t.Errorf("custom cover dims = %dx%d, want 200x200", img.Bounds().Dx(), img.Bounds().Dy())
	}
	assertPixelNear(t, img, 100, 100, magenta)

	// Path traversal in pl-<id> must be rejected and never leak files outside covers/playlists.
	secretBytes := []byte("secret-cover-outside")
	if err := os.WriteFile(filepath.Join(srv.config.DataDir, "covers", "pl-secret.jpg"), secretBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	for _, badID := range []string{"pl-../secret", "pl-..\\secret", "pl-sub/foo", "pl-..", "pl-.", "pl-"} {
		wBad := fetchCoverArt(t, srv, apiKey, badID, "")
		if bytes.Contains(wBad.Body.Bytes(), secretBytes) {
			t.Errorf("id %q leaked secret file", badID)
		}
		resp := decodeSubsonic(t, wBad.Body.Bytes())
		if resp.Status != "failed" || resp.Error == nil || resp.Error.Code != subsonic.ErrDataNotFound {
			t.Errorf("id %q: got %+v, want ErrDataNotFound", badID, resp)
		}
	}
}

func TestPlaylistCoverAuthorizationIsolation(t *testing.T) {
	srv := newTestServer(t)
	_, ownerKey, ownerLibID := seedPlaylistUser(t, srv, "plowner", false)
	otherID, otherKey, _ := seedPlaylistUser(t, srv, "plother", false)

	artDir := t.TempDir()
	artPath := filepath.Join(artDir, "priv.jpg")
	if err := os.WriteFile(artPath, makeSolidJPEG(t, 200, 200, color.RGBA{R: 50, G: 180, B: 120, A: 255}), 0o644); err != nil {
		t.Fatal(err)
	}
	_, tid := seedAlbumWithCover(t, srv, ownerLibID, "PrivAlb", artPath)

	// Owner creates a private playlist and fetches its cover (warms cache).
	plID := callREST(t, srv, http.MethodGet, "createPlaylist.view?"+testQS+"&apiKey="+ownerKey+"&name=SecretPL&songId="+tid).Playlist.ID
	wOwner := fetchCoverArt(t, srv, ownerKey, "pl-"+plID, "128")
	if wOwner.Code != http.StatusOK {
		t.Fatalf("owner cover status = %d", wOwner.Code)
	}
	if _, _, err := image.Decode(bytes.NewReader(wOwner.Body.Bytes())); err != nil {
		t.Fatalf("owner cover invalid image: %v", err)
	}

	// Another user cannot fetch the private playlist's cover, even after cache is warm.
	wOther := fetchCoverArt(t, srv, otherKey, "pl-"+plID, "128")
	if got := wOther.Header().Get("X-Cache"); got == "HIT" {
		t.Fatalf("unauthorized user received X-Cache: HIT for private playlist cover")
	}
	respOther := decodeSubsonic(t, wOther.Body.Bytes())
	if respOther.Status != "failed" || respOther.Error == nil || respOther.Error.Code != subsonic.ErrUnauthorized {
		t.Fatalf("other user private playlist response = %+v, want ErrUnauthorized (%d)", respOther, subsonic.ErrUnauthorized)
	}

	// Making the playlist public (and granting library access to the album) allows the other user to fetch it.
	if err := srv.store.Users.GrantLibraryAccess(context.Background(), otherID, ownerLibID); err != nil {
		t.Fatal(err)
	}
	pubResp := callREST(t, srv, http.MethodGet, "updatePlaylist.view?"+testQS+"&apiKey="+ownerKey+"&playlistId="+plID+"&public=true")
	if pubResp.Status != "ok" {
		t.Fatalf("make playlist public failed: %+v", pubResp)
	}
	wPub := fetchCoverArt(t, srv, otherKey, "pl-"+plID, "128")
	if wPub.Code != http.StatusOK {
		t.Fatalf("other user public playlist cover status = %d", wPub.Code)
	}
	img, _, err := image.Decode(bytes.NewReader(wPub.Body.Bytes()))
	if err != nil {
		t.Fatalf("other user public playlist cover decode: %v", err)
	}
	if img.Bounds().Dx() != 128 || img.Bounds().Dy() != 128 {
		t.Errorf("public playlist cover dims = %dx%d, want 128x128", img.Bounds().Dx(), img.Bounds().Dy())
	}
}
