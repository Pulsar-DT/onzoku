package server

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"go.senan.xyz/taglib"

	"github.com/pulsar-dt/onzoku/internal/scanner"
	"github.com/pulsar-dt/onzoku/internal/subsonic"
	"github.com/pulsar-dt/onzoku/internal/tagger"
)

func copyFixtureFLAC(t *testing.T, dstPath string, tags map[string][]string) {
	t.Helper()
	srcPath := filepath.Join("..", "..", "test", "data", "fixtures", "album1", "track-a.flac")
	src, err := os.Open(srcPath)
	if err != nil {
		t.Fatalf("open fixture flac %s: %v", srcPath, err)
	}
	defer func() { _ = src.Close() }()

	if err := os.MkdirAll(filepath.Dir(dstPath), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(dstPath), err)
	}
	dst, err := os.Create(dstPath)
	if err != nil {
		t.Fatalf("create %s: %v", dstPath, err)
	}
	if _, err := io.Copy(dst, src); err != nil {
		_ = dst.Close()
		t.Fatalf("copy fixture: %v", err)
	}
	if err := dst.Close(); err != nil {
		t.Fatalf("close fixture copy: %v", err)
	}
	if len(tags) > 0 {
		if err := taglib.WriteTags(dstPath, tags, taglib.Clear); err != nil {
			t.Fatalf("write initial tags to %s: %v", dstPath, err)
		}
	}
}

func callOnzokuJSON(t *testing.T, srv *Server, method, path, apiKey string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var reader *bytes.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal body: %v", err)
		}
		reader = bytes.NewReader(raw)
	} else {
		reader = bytes.NewReader(nil)
	}
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	url := "http://localhost" + path + sep + testQS + "&apiKey=" + apiKey
	req, err := http.NewRequest(method, url, reader)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	srv.Router().ServeHTTP(w, req)
	return w
}

func tagStrPtr(s string) *string { return &s }
func tagIntPtr(i int) *int       { return &i }
func tagBoolPtr(b bool) *bool    { return &b }

func TestTagEditPermissionsNonAdminRejected(t *testing.T) {
	srv := newTestServer(t)
	_, regularKey, _ := seedLibraryUser(t, srv, "nonadmin", false)

	endpoints := []struct {
		method string
		path   string
		body   any
	}{
		{http.MethodGet, "/rest/onzoku/tags/song?id=1", nil},
		{http.MethodPost, "/rest/onzoku/tags/song", map[string]any{"id": "1", "title": "Hack"}},
		{http.MethodGet, "/rest/onzoku/tags/album?id=1", nil},
		{http.MethodPost, "/rest/onzoku/tags/album", map[string]any{"id": "1", "genre": "Hack"}},
		{http.MethodGet, "/rest/onzoku/tags/artist?id=1", nil},
		{http.MethodPost, "/rest/onzoku/tags/artist", map[string]any{"id": "1", "newName": "Hack"}},
		{http.MethodPost, "/rest/onzoku/tagger/enqueue-library", map[string]any{"songIds": []string{"1"}}},
	}

	for _, ep := range endpoints {
		w := callOnzokuJSON(t, srv, ep.method, ep.path, regularKey, ep.body)
		env := decodeSubsonic(t, w.Body.Bytes())
		if env.Status != "failed" || env.Error == nil || env.Error.Code != subsonic.ErrForbidden {
			t.Fatalf("non-admin %s %s = %+v, want Subsonic ErrForbidden (%d)", ep.method, ep.path, env, subsonic.ErrForbidden)
		}
	}
}

func TestSongTagsGetAndPostMultiArtist(t *testing.T) {
	srv := newTestServer(t)
	adminID, adminKey, libID := seedLibraryUser(t, srv, "tagadmin", true)

	lib, err := srv.store.Core.GetLibrary(context.Background(), libID)
	if err != nil || lib == nil {
		t.Fatalf("get library: %v", err)
	}

	trackPath := filepath.Join(lib.Path, "Originals", "01-song.flac")
	copyFixtureFLAC(t, trackPath, map[string][]string{
		"TITLE":               {"Original Title"},
		"ARTIST":              {"Solo Artist"},
		"ALBUM":               {"Original Album"},
		"ALBUMARTIST":         {"Solo Artist"},
		"GENRE":               {"Electronic"},
		"DATE":                {"2020"},
		"TRACKNUMBER":         {"1/10"},
		"DISCNUMBER":          {"1/2"},
		"COMMENT":             {"Initial comment"},
		"LABEL":               {"Indie Label"},
		"MUSICBRAINZ_TRACKID": {"rec-123"},
		"MUSICBRAINZ_ALBUMID": {"rel-456"},
	})

	pf, err := srv.scanner.IngestOne(context.Background(), trackPath, libID)
	if err != nil {
		t.Fatalf("ingest track: %v", err)
	}
	songID := pf.Track.ID

	// 1. GET /rest/onzoku/tags/song?id=...
	w := callOnzokuJSON(t, srv, http.MethodGet, "/rest/onzoku/tags/song?id="+songID, adminKey, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("GET song tags code = %d, body = %s", w.Code, w.Body.String())
	}
	var getResp struct {
		Song songTagsResponse `json:"song"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &getResp); err != nil {
		t.Fatalf("decode GET song tags: %v", err)
	}
	if getResp.Song.ID != songID || getResp.Song.Title != "Original Title" || getResp.Song.Artist != "Solo Artist" {
		t.Fatalf("unexpected GET song tags: %+v", getResp.Song)
	}
	if getResp.Song.Track != 1 || getResp.Song.TrackTotal != 10 || getResp.Song.Disc != 1 || getResp.Song.DiscTotal != 2 {
		t.Fatalf("unexpected track/disc numbers: %+v", getResp.Song)
	}
	if getResp.Song.Label != "Indie Label" || getResp.Song.Comment != "Initial comment" {
		t.Fatalf("unexpected label/comment: %+v", getResp.Song)
	}
	if getResp.Song.MBRecordingID != "rec-123" || getResp.Song.MBReleaseID != "rel-456" {
		t.Fatalf("unexpected mbids: %+v", getResp.Song)
	}

	// 2. POST /rest/onzoku/tags/song with multi-artist + partial fields (omitting album, comment, disc)
	w = callOnzokuJSON(t, srv, http.MethodPost, "/rest/onzoku/tags/song", adminKey, songTagUpdateRequest{
		ID:          songID,
		Title:       tagStrPtr("Updated Title"),
		Artist:      tagStrPtr("Artist A; Artist B; Artist A"),
		AlbumArtist: tagStrPtr("Artist A; Artist B"),
		Year:        tagIntPtr(2025),
		Track:       tagIntPtr(3),
		Label:       tagStrPtr("New Label"),
	})
	if w.Code != http.StatusOK {
		t.Fatalf("POST song tags code = %d, body = %s", w.Code, w.Body.String())
	}
	var postResp struct {
		Updated int              `json:"updated"`
		Song    songTagsResponse `json:"song"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &postResp); err != nil {
		t.Fatalf("decode POST song tags: %v", err)
	}
	if postResp.Updated != 1 {
		t.Fatalf("updated = %d, want 1", postResp.Updated)
	}
	if postResp.Song.Title != "Updated Title" || postResp.Song.Artist != "Artist A; Artist B" {
		t.Fatalf("unexpected updated song: %+v", postResp.Song)
	}
	if !reflect.DeepEqual(postResp.Song.Artists, []string{"Artist A", "Artist B"}) {
		t.Fatalf("artists = %v, want [Artist A Artist B]", postResp.Song.Artists)
	}
	if !reflect.DeepEqual(postResp.Song.AlbumArtists, []string{"Artist A", "Artist B"}) {
		t.Fatalf("albumArtists = %v, want [Artist A Artist B]", postResp.Song.AlbumArtists)
	}
	// Omitted fields must be preserved!
	if postResp.Song.Album != "Original Album" || postResp.Song.Comment != "Initial comment" || postResp.Song.Genre != "Electronic" {
		t.Fatalf("omitted fields were overwritten: %+v", postResp.Song)
	}
	// Track updated to 3 while preserving trackTotal 10
	if postResp.Song.Track != 3 || postResp.Song.TrackTotal != 10 {
		t.Fatalf("track/trackTotal = %d/%d, want 3/10", postResp.Song.Track, postResp.Song.TrackTotal)
	}

	// 3. Verify tags on disk directly via taglib.ReadTags
	diskTags, err := taglib.ReadTags(trackPath)
	if err != nil {
		t.Fatalf("taglib.ReadTags: %v", err)
	}
	if !reflect.DeepEqual(diskTags["ARTIST"], []string{"Artist A; Artist B"}) {
		t.Fatalf("disk ARTIST = %v, want [Artist A; Artist B]", diskTags["ARTIST"])
	}
	if !reflect.DeepEqual(diskTags["ARTISTS"], []string{"Artist A", "Artist B"}) {
		t.Fatalf("disk ARTISTS = %v, want [Artist A Artist B]", diskTags["ARTISTS"])
	}
	if !reflect.DeepEqual(diskTags["ALBUMARTIST"], []string{"Artist A; Artist B"}) {
		t.Fatalf("disk ALBUMARTIST = %v, want [Artist A; Artist B]", diskTags["ALBUMARTIST"])
	}
	if !reflect.DeepEqual(diskTags["ALBUMARTISTS"], []string{"Artist A", "Artist B"}) {
		t.Fatalf("disk ALBUMARTISTS = %v, want [Artist A Artist B]", diskTags["ALBUMARTISTS"])
	}
	if !reflect.DeepEqual(diskTags["LABEL"], []string{"New Label"}) || !reflect.DeepEqual(diskTags["ORGANIZATION"], []string{"New Label"}) {
		t.Fatalf("disk LABEL=%v ORGANIZATION=%v", diskTags["LABEL"], diskTags["ORGANIZATION"])
	}

	// 4. Verify DB was immediately re-ingested!
	dbTrack, err := srv.store.Tracks.GetTrack(context.Background(), adminID, songID)
	if err != nil || dbTrack == nil {
		t.Fatalf("get db track: %v", err)
	}
	if dbTrack.Title != "Updated Title" || dbTrack.Year != 2025 || dbTrack.TrackNumber != 3 || dbTrack.Label != "New Label" {
		t.Fatalf("DB track not refreshed immediately: %+v", dbTrack)
	}
	if len(dbTrack.ArtistsJSON) != 2 || dbTrack.ArtistsJSON[0].Name != "Artist A" || dbTrack.ArtistsJSON[1].Name != "Artist B" {
		t.Fatalf("DB track ArtistsJSON = %+v, want Artist A & Artist B", dbTrack.ArtistsJSON)
	}
}

func TestAlbumTagsGetAndPostBatchEdit(t *testing.T) {
	srv := newTestServer(t)
	adminID, adminKey, libID := seedLibraryUser(t, srv, "albumadmin", true)

	lib, err := srv.store.Core.GetLibrary(context.Background(), libID)
	if err != nil || lib == nil {
		t.Fatalf("get library: %v", err)
	}

	t1Path := filepath.Join(lib.Path, "MyAlbum", "01.flac")
	t2Path := filepath.Join(lib.Path, "MyAlbum", "02.flac")
	copyFixtureFLAC(t, t1Path, map[string][]string{
		"TITLE":       {"First Song"},
		"ARTIST":      {"Band X"},
		"ALBUM":       {"Debut"},
		"ALBUMARTIST": {"Band X"},
		"GENRE":       {"Rock"},
		"DATE":        {"2021"},
		"TRACKNUMBER": {"1/2"},
		"DISCNUMBER":  {"1/1"},
		"LABEL":       {"Old Records"},
	})
	copyFixtureFLAC(t, t2Path, map[string][]string{
		"TITLE":       {"Second Song"},
		"ARTIST":      {"Band X; Guest Y"},
		"ALBUM":       {"Debut"},
		"ALBUMARTIST": {"Band X"},
		"GENRE":       {"Rock"},
		"DATE":        {"2021"},
		"TRACKNUMBER": {"2/2"},
		"DISCNUMBER":  {"1/1"},
		"LABEL":       {"Old Records"},
	})

	pf1, err := srv.scanner.IngestOne(context.Background(), t1Path, libID)
	if err != nil {
		t.Fatalf("ingest t1: %v", err)
	}
	pf2, err := srv.scanner.IngestOne(context.Background(), t2Path, libID)
	if err != nil {
		t.Fatalf("ingest t2: %v", err)
	}
	albumID := pf1.Album.ID

	// 1. GET /rest/onzoku/tags/album?id=...
	w := callOnzokuJSON(t, srv, http.MethodGet, "/rest/onzoku/tags/album?id="+albumID, adminKey, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("GET album tags code = %d, body = %s", w.Code, w.Body.String())
	}
	var getResp struct {
		Album albumTagsResponse `json:"album"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &getResp); err != nil {
		t.Fatalf("decode GET album tags: %v", err)
	}
	if getResp.Album.Name != "Debut" || getResp.Album.Genre != "Rock" || getResp.Album.Year != 2021 || getResp.Album.Label != "Old Records" || getResp.Album.TrackCount != 2 {
		t.Fatalf("unexpected GET album tags: %+v", getResp.Album)
	}
	if len(getResp.Album.Tracks) != 2 {
		t.Fatalf("tracks len = %d, want 2", len(getResp.Album.Tracks))
	}

	// 2. POST /rest/onzoku/tags/album: update ONLY genre, year, label, discTotal (leave titles & artists untouched)
	w = callOnzokuJSON(t, srv, http.MethodPost, "/rest/onzoku/tags/album", adminKey, albumTagUpdateRequest{
		ID:        albumID,
		Genre:     tagStrPtr("Indie Rock"),
		Year:      tagIntPtr(2024),
		Label:     tagStrPtr("Fresh Label"),
		DiscTotal: tagIntPtr(2),
	})
	if w.Code != http.StatusOK {
		t.Fatalf("POST album tags code = %d, body = %s", w.Code, w.Body.String())
	}
	var postResp struct {
		Updated int      `json:"updated"`
		Failed  int      `json:"failed"`
		Errors  []string `json:"errors"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &postResp); err != nil {
		t.Fatalf("decode POST album tags: %v", err)
	}
	if postResp.Updated != 2 || postResp.Failed != 0 || len(postResp.Errors) != 0 {
		t.Fatalf("unexpected POST album resp: %+v", postResp)
	}

	// Verify untouched track titles and artists are preserved on disk and in DB!
	for _, tc := range []struct {
		id, path, wantTitle, wantArtist string
	}{
		{pf1.Track.ID, t1Path, "First Song", "Band X"},
		{pf2.Track.ID, t2Path, "Second Song", "Band X; Guest Y"},
	} {
		tags, err := taglib.ReadTags(tc.path)
		if err != nil {
			t.Fatalf("read tags %s: %v", tc.path, err)
		}
		if firstTagVal(tags, "TITLE") != tc.wantTitle {
			t.Fatalf("%s TITLE = %q, want %q", tc.path, firstTagVal(tags, "TITLE"), tc.wantTitle)
		}
		if firstTagVal(tags, "ARTIST") != tc.wantArtist {
			t.Fatalf("%s ARTIST = %q, want %q", tc.path, firstTagVal(tags, "ARTIST"), tc.wantArtist)
		}
		if firstTagVal(tags, "GENRE") != "Indie Rock" || firstTagVal(tags, "DATE") != "2024" || firstTagVal(tags, "LABEL") != "Fresh Label" {
			t.Fatalf("%s updated tags mismatch: %+v", tc.path, tags)
		}
		if firstTagVal(tags, "DISCNUMBER") != "1/2" {
			t.Fatalf("%s DISCNUMBER = %q, want 1/2", tc.path, firstTagVal(tags, "DISCNUMBER"))
		}

		dbT, err := srv.store.Tracks.GetTrack(context.Background(), adminID, tc.id)
		if err != nil || dbT == nil {
			t.Fatalf("get db track %s: %v", tc.id, err)
		}
		if dbT.Title != tc.wantTitle || dbT.Genre != "Indie Rock" || dbT.Year != 2024 || dbT.Label != "Fresh Label" {
			t.Fatalf("DB track mismatch: %+v", dbT)
		}
	}
}

func TestArtistTagsGetAndPostRenamePreservesCoArtists(t *testing.T) {
	srv := newTestServer(t)
	adminID, adminKey, libID := seedLibraryUser(t, srv, "artistadmin", true)

	lib, err := srv.store.Core.GetLibrary(context.Background(), libID)
	if err != nil || lib == nil {
		t.Fatalf("get library: %v", err)
	}

	t1Path := filepath.Join(lib.Path, "Collab", "01.flac")
	t2Path := filepath.Join(lib.Path, "Collab", "02.flac")
	copyFixtureFLAC(t, t1Path, map[string][]string{
		"TITLE":       {"Collab Track"},
		"ARTIST":      {"Old Artist; Featured Artist"},
		"ARTISTS":     {"Old Artist", "Featured Artist"},
		"ALBUM":       {"Joint LP"},
		"ALBUMARTIST": {"Old Artist; Featured Artist"},
		"DATE":        {"2023"},
		"TRACKNUMBER": {"1/2"},
	})
	copyFixtureFLAC(t, t2Path, map[string][]string{
		"TITLE":       {"Solo Track"},
		"ARTIST":      {"Old Artist"},
		"ALBUM":       {"Joint LP"},
		"ALBUMARTIST": {"Old Artist; Featured Artist"},
		"DATE":        {"2023"},
		"TRACKNUMBER": {"2/2"},
	})

	if _, err := srv.scanner.IngestOne(context.Background(), t1Path, libID); err != nil {
		t.Fatalf("ingest t1: %v", err)
	}
	if _, err := srv.scanner.IngestOne(context.Background(), t2Path, libID); err != nil {
		t.Fatalf("ingest t2: %v", err)
	}

	oldArtistID := scanner.ArtistID("Old Artist")

	// 1. GET /rest/onzoku/tags/artist?id=...
	w := callOnzokuJSON(t, srv, http.MethodGet, "/rest/onzoku/tags/artist?id="+oldArtistID, adminKey, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("GET artist tags code = %d, body = %s", w.Code, w.Body.String())
	}
	var getResp struct {
		Artist artistTagsResponse `json:"artist"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &getResp); err != nil {
		t.Fatalf("decode GET artist tags: %v", err)
	}
	if getResp.Artist.ID != oldArtistID || getResp.Artist.Name != "Old Artist" || getResp.Artist.SongCount != 2 || getResp.Artist.AlbumCount != 1 {
		t.Fatalf("unexpected GET artist tags: %+v", getResp.Artist)
	}

	// 2. POST /rest/onzoku/tags/artist: rename "Old Artist" -> "New Artist"
	w = callOnzokuJSON(t, srv, http.MethodPost, "/rest/onzoku/tags/artist", adminKey, artistTagRenameRequest{
		ID:                 oldArtistID,
		NewName:            "New Artist",
		UpdateTrackArtists: tagBoolPtr(true),
		UpdateAlbumArtists: tagBoolPtr(true),
	})
	if w.Code != http.StatusOK {
		t.Fatalf("POST artist rename code = %d, body = %s", w.Code, w.Body.String())
	}
	var postResp struct {
		Updated int      `json:"updated"`
		Failed  int      `json:"failed"`
		Errors  []string `json:"errors"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &postResp); err != nil {
		t.Fatalf("decode POST artist rename: %v", err)
	}
	if postResp.Updated != 2 || postResp.Failed != 0 {
		t.Fatalf("unexpected artist rename resp: %+v", postResp)
	}

	// Verify co-artist preservation on disk!
	t1Tags, err := taglib.ReadTags(t1Path)
	if err != nil {
		t.Fatalf("read t1 tags: %v", err)
	}
	if firstTagVal(t1Tags, "ARTIST") != "New Artist; Featured Artist" {
		t.Fatalf("t1 ARTIST = %q, want %q", firstTagVal(t1Tags, "ARTIST"), "New Artist; Featured Artist")
	}
	if !reflect.DeepEqual(t1Tags["ARTISTS"], []string{"New Artist", "Featured Artist"}) {
		t.Fatalf("t1 ARTISTS = %v, want [New Artist Featured Artist]", t1Tags["ARTISTS"])
	}
	if firstTagVal(t1Tags, "ALBUMARTIST") != "New Artist; Featured Artist" {
		t.Fatalf("t1 ALBUMARTIST = %q, want %q", firstTagVal(t1Tags, "ALBUMARTIST"), "New Artist; Featured Artist")
	}

	t2Tags, err := taglib.ReadTags(t2Path)
	if err != nil {
		t.Fatalf("read t2 tags: %v", err)
	}
	if firstTagVal(t2Tags, "ARTIST") != "New Artist" {
		t.Fatalf("t2 ARTIST = %q, want %q", firstTagVal(t2Tags, "ARTIST"), "New Artist")
	}
	if firstTagVal(t2Tags, "ALBUMARTIST") != "New Artist; Featured Artist" {
		t.Fatalf("t2 ALBUMARTIST = %q, want %q", firstTagVal(t2Tags, "ALBUMARTIST"), "New Artist; Featured Artist")
	}

	// Verify DB now has "New Artist" and "Featured Artist" (and "Old Artist" was cleaned up)
	newArtist, err := srv.store.Artists.GetArtist(context.Background(), adminID, scanner.ArtistID("New Artist"))
	if err != nil || newArtist == nil || newArtist.Name != "New Artist" {
		t.Fatalf("expected New Artist in DB, got %+v (err=%v)", newArtist, err)
	}
	featArtist, err := srv.store.Artists.GetArtist(context.Background(), adminID, scanner.ArtistID("Featured Artist"))
	if err != nil || featArtist == nil || featArtist.Name != "Featured Artist" {
		t.Fatalf("expected Featured Artist preserved in DB, got %+v (err=%v)", featArtist, err)
	}
}

type capturingTaggerRunner struct {
	identifyResp []byte
	applyResp    []byte
	lastApplyIn  []byte
}

func (r *capturingTaggerRunner) Run(_ context.Context, _ string, args []string, stdin []byte) ([]byte, []byte, error) {
	if len(args) >= 2 {
		switch args[1] {
		case "identify":
			return r.identifyResp, nil, nil
		case "apply":
			r.lastApplyIn = append([]byte(nil), stdin...)
			return r.applyResp, nil, nil
		}
	}
	return []byte("2.0.0\n"), nil, nil
}

func TestTaggerEnqueueLibraryAndDeleteSafety(t *testing.T) {
	srv := newTestServer(t)
	_, adminKey, libID := seedLibraryUser(t, srv, "enqadmin", true)

	lib, err := srv.store.Core.GetLibrary(context.Background(), libID)
	if err != nil || lib == nil {
		t.Fatalf("get library: %v", err)
	}

	audioPath := filepath.Join(lib.Path, "SafeAlbum", "01.flac")
	copyFixtureFLAC(t, audioPath, map[string][]string{
		"TITLE":       {"Safe Track"},
		"ARTIST":      {"Safe Artist"},
		"ALBUM":       {"Safe Album"},
		"ALBUMARTIST": {"Safe Artist"},
	})

	pf, err := srv.scanner.IngestOne(context.Background(), audioPath, libID)
	if err != nil {
		t.Fatalf("ingest track: %v", err)
	}

	runner := &capturingTaggerRunner{
		identifyResp: []byte(`{
			"currentTags": [{"path": "` + filepath.ToSlash(audioPath) + `", "title": "Safe Track", "artist": "Safe Artist"}],
			"candidates": [{
				"id": "cand-lib-1",
				"dataSource": "MusicBrainz",
				"album": "Safe Album",
				"artist": "Safe Artist",
				"year": 2024,
				"trackCount": 1,
				"confidence": 99.0,
				"distance": 0.01,
				"tracks": [{
					"sourcePath": "` + filepath.ToSlash(audioPath) + `",
					"before": {"title": "Safe Track"},
					"after": {"title": "Safe Track (Remastered)", "artist": "Safe Artist", "album": "Safe Album", "year": 2024, "track": 1}
				}]
			}]
		}`),
		applyResp: []byte(`{"appliedPaths": ["` + filepath.ToSlash(audioPath) + `"], "moved": []}`),
	}
	srv.tagger.SetRunner(runner)

	// Enable OrganizeFiles in config to prove Apply() overrides it to false for IsLibraryItem!
	if _, err := srv.tagger.UpdateConfig(tagger.Config{
		Enabled:       true,
		OrganizeFiles: true,
		FetchArt:      false,
	}); err != nil {
		t.Fatalf("update tagger config: %v", err)
	}

	// 1. Enqueue by albumId
	w := callOnzokuJSON(t, srv, http.MethodPost, "/rest/onzoku/tagger/enqueue-library", adminKey, map[string]any{
		"albumId": pf.Album.ID,
	})
	if w.Code != http.StatusOK {
		t.Fatalf("POST enqueue-library code = %d, body = %s", w.Code, w.Body.String())
	}
	var enqResp struct {
		Queued []tagger.QueueItem `json:"queued"`
		Count  int                `json:"count"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &enqResp); err != nil {
		t.Fatalf("decode enqueue-library resp: %v", err)
	}
	if enqResp.Count != 1 || len(enqResp.Queued) != 1 {
		t.Fatalf("unexpected enqueue-library resp: %+v", enqResp)
	}
	qItem := enqResp.Queued[0]
	if !qItem.IsLibraryItem {
		t.Fatalf("expected queued item IsLibraryItem=true, got %+v", qItem)
	}

	// Wait for background identify goroutine to finish
	srv.tagger.Wait()

	// Library items must NOT auto-apply; they should land in pending_review
	afterID, ok := srv.tagger.GetQueueItem(qItem.ID)
	if !ok || afterID.Status != tagger.QueueStatusPendingReview {
		t.Fatalf("expected pending_review after identify, got %+v (ok=%v)", afterID, ok)
	}

	// 2. Verify Apply() forces organizeFiles=false for IsLibraryItem
	w = callTaggerJSON(t, srv, http.MethodPost, "apply", adminKey, tagger.ApplyRequest{
		QueueID:       qItem.ID,
		CandidateID:   "cand-lib-1",
		OrganizeFiles: tagBoolPtr(true),
	})
	if w.Code != http.StatusOK {
		t.Fatalf("POST apply code = %d, body = %s", w.Code, w.Body.String())
	}
	var applyPayload struct {
		OrganizeFiles bool `json:"organizeFiles"`
	}
	if err := json.Unmarshal(runner.lastApplyIn, &applyPayload); err != nil {
		t.Fatalf("decode apply stdin: %v", err)
	}
	if applyPayload.OrganizeFiles {
		t.Fatalf("expected organizeFiles=false for IsLibraryItem even when requested true")
	}

	// 3. Delete the queue item and verify the real audio file on disk STILL EXISTS!
	w = callTaggerJSON(t, srv, http.MethodPost, "delete", adminKey, map[string]string{
		"id": qItem.ID,
	})
	if w.Code != http.StatusOK {
		t.Fatalf("POST delete code = %d, body = %s", w.Code, w.Body.String())
	}
	if _, ok := srv.tagger.GetQueueItem(qItem.ID); ok {
		t.Fatalf("expected queue item to be removed from queue")
	}
	if _, err := os.Stat(audioPath); err != nil {
		t.Fatalf("CRITICAL: real audio file on disk was deleted or inaccessible after queue Delete(): %v", err)
	}

	// 4. Also verify enqueue by songIds and Skip() leaves audio file intact
	w = callOnzokuJSON(t, srv, http.MethodPost, "/rest/onzoku/tagger/enqueue-library", adminKey, map[string]any{
		"songIds": []string{pf.Track.ID},
	})
	if w.Code != http.StatusOK {
		t.Fatalf("POST enqueue-library songIds code = %d, body = %s", w.Code, w.Body.String())
	}
	var songEnq struct {
		Queued []tagger.QueueItem `json:"queued"`
		Count  int                `json:"count"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &songEnq); err != nil {
		t.Fatalf("decode song enqueue: %v", err)
	}
	if songEnq.Count != 1 || !songEnq.Queued[0].IsLibraryItem {
		t.Fatalf("unexpected song enqueue resp: %+v", songEnq)
	}
	srv.tagger.Wait()

	w = callTaggerJSON(t, srv, http.MethodPost, "skip", adminKey, map[string]string{
		"id": songEnq.Queued[0].ID,
	})
	if w.Code != http.StatusOK {
		t.Fatalf("POST skip code = %d, body = %s", w.Code, w.Body.String())
	}
	if _, err := os.Stat(audioPath); err != nil {
		t.Fatalf("CRITICAL: real audio file on disk missing after Skip(): %v", err)
	}
}
