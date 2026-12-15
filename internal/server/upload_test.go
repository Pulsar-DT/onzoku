package server

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/pulsar-dt/onzoku/internal/subsonic"
	"github.com/pulsar-dt/onzoku/internal/tagger"
	"github.com/pulsar-dt/onzoku/internal/types"
)

func readFixture(t *testing.T, rel string) []byte {
	t.Helper()
	p := filepath.Join("..", "..", "test", "data", "fixtures", rel)
	data, err := os.ReadFile(p)
	if err != nil {
		t.Skipf("fixture not present at %s (run test/data/fixtures/generate.sh)", p)
	}
	return data
}

func postUpload(t *testing.T, srv *Server, apiKey, sid, filename string, data []byte) *types.SubsonicResponse {
	t.Helper()
	return postUploadWithParams(t, srv, apiKey, map[string]string{"sid": sid}, []uploadPart{{filename: filename, data: data}})
}

type uploadPart struct {
	filename string
	data     []byte
}

func postUploadWithParams(t *testing.T, srv *Server, apiKey string, extra map[string]string, parts []uploadPart) *types.SubsonicResponse {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for _, p := range parts {
		fw, err := mw.CreateFormFile("file", p.filename)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fw.Write(p.data); err != nil {
			t.Fatal(err)
		}
	}
	_ = mw.Close()

	q := testQS + "&apiKey=" + url.QueryEscape(apiKey)
	for k, v := range extra {
		if v != "" {
			q += "&" + url.QueryEscape(k) + "=" + url.QueryEscape(v)
		}
	}
	req, err := http.NewRequest(http.MethodPost, "http://localhost/rest/upload.view?"+q, &buf)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	w := httptest.NewRecorder()
	srv.Router().ServeHTTP(w, req)
	env := decodeSubsonic(t, w.Body.Bytes())
	return env
}

func grantUploadRole(t *testing.T, srv *Server, userID string) {
	t.Helper()
	ctx := context.Background()
	u, err := srv.store.Users.GetUser(ctx, userID)
	if err != nil {
		t.Fatalf("get user %s: %v", userID, err)
	}
	u.RoleUpload = true
	if err := srv.store.Users.UpdateUser(ctx, u); err != nil {
		t.Fatalf("grant upload role %s: %v", userID, err)
	}
}

func TestUploadReuploadDoesNotDouble(t *testing.T) {
	srv := newTestServer(t)
	user1ID, key1, _ := seedLibraryUser(t, srv, "uone", true)
	user2ID, key2, _ := seedLibraryUser(t, srv, "utwo", false)
	grantUploadRole(t, srv, user1ID)
	grantUploadRole(t, srv, user2ID)

	dataA := readFixture(t, filepath.Join("album1", "track-a.flac"))

	up1 := postUpload(t, srv, key1, "", "01 Track A.flac", dataA)
	if up1.Status != "ok" || up1.Upload == nil || len(up1.Upload.Uploads) != 1 {
		t.Fatalf("first upload = %+v", up1)
	}
	origID := up1.Upload.Uploads[0].ID

	_ = callREST(t, srv, http.MethodGet, "star?"+testQS+"&apiKey="+key1+"&id="+origID)
	_ = callREST(t, srv, http.MethodGet, "scrobble?"+testQS+"&apiKey="+key1+"&id="+origID)

	up2 := postUpload(t, srv, key1, "", "01 Track A (feat. Guest).flac", dataA)
	if up2.Status != "ok" || up2.Upload == nil || len(up2.Upload.Uploads) != 1 {
		t.Fatalf("re-upload = %+v", up2)
	}
	if up2.Upload.Uploads[0].ID != origID {
		t.Fatalf("track ID changed on re-upload: got %q, want %q", up2.Upload.Uploads[0].ID, origID)
	}

	sr := callREST(t, srv, http.MethodGet, "search3?"+testQS+"&apiKey="+key1+"&query=Track")
	if sr.SearchResult3 == nil || len(sr.SearchResult3.Song) != 1 {
		t.Fatalf("songs after re-upload = %+v, want exactly 1", sr.SearchResult3)
	}
	if sr.SearchResult3.Song[0].Starred == "" {
		t.Fatalf("expected star to survive re-upload")
	}

	upOther := postUpload(t, srv, key2, "", "01 Track A.flac", dataA)
	if upOther.Status != "ok" || upOther.Upload == nil || len(upOther.Upload.Uploads) != 1 {
		t.Fatalf("user2 upload = %+v", upOther)
	}
	if upOther.Upload.Uploads[0].ID == origID {
		t.Fatalf("user2 collided with user1 track ID %q", origID)
	}
	tracks1, err := srv.store.Tracks.GetVisibleTracks(context.Background(), user1ID)
	if err != nil || len(tracks1) != 1 {
		t.Fatalf("user1 visible tracks = %d, err=%v", len(tracks1), err)
	}
}

func TestArchiveUploadAndIntegrationsSurface(t *testing.T) {
	srv := newTestServer(t)
	seedLibraryUser(t, srv, "bob", true)

	if r := callREST(t, srv, http.MethodGet, "onzoku/integrations?"+testQS+"&apiKey=alice-key-1"); r.Status != "ok" {
		t.Fatalf("alice integrations = %+v", r)
	}
	if r := callREST(t, srv, http.MethodGet, "onzoku/integrations?"+testQS+"&apiKey=alice-key-1&user=bob"); r.Status != "failed" || r.Error.Code != subsonic.ErrForbidden {
		t.Fatalf("alice user=bob = %+v, want 60", r)
	}
	// Non-admin with no accessible libraries cannot trigger a MusicBrainz enrichment pass.
	if r := callREST(t, srv, http.MethodGet, "onzoku/integrations/musicBrainz/artistInfo?"+testQS+"&apiKey=alice-key-1"); r.Status != "failed" || r.Error.Code != subsonic.ErrForbidden {
		t.Fatalf("alice musicBrainz/artistInfo = %+v, want 60", r)
	}

	adminID, adminKey, libID := seedLibraryUser(t, srv, "adminup", true)
	grantUploadRole(t, srv, adminID)
	dataA := readFixture(t, filepath.Join("album1", "track-a.flac"))
	var zbuf bytes.Buffer
	zw := zip.NewWriter(&zbuf)
	w, err := zw.Create("album1/track-a.flac")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = w.Write(dataA)
	_ = zw.Close()

	res := postUpload(t, srv, adminKey, strconv.Itoa(libID), "release.zip", zbuf.Bytes())
	if res.Status != "ok" || res.Upload == nil || len(res.Upload.Uploads) != 1 {
		t.Fatalf("zip upload = %+v", res)
	}
	origID := res.Upload.Uploads[0].ID

	// Re-uploading the same archive must replace in place without filename drift (" (1)").
	res2 := postUpload(t, srv, adminKey, strconv.Itoa(libID), "release.zip", zbuf.Bytes())
	if res2.Status != "ok" || res2.Upload == nil || len(res2.Upload.Uploads) != 1 {
		t.Fatalf("zip re-upload = %+v", res2)
	}
	if res2.Upload.Uploads[0].ID != origID {
		t.Fatalf("archive re-upload track ID changed: got %q, want %q", res2.Upload.Uploads[0].ID, origID)
	}
	lib, err := srv.store.Core.GetLibrary(context.Background(), libID)
	if err != nil || lib == nil {
		t.Fatalf("get library: %v", err)
	}
	albumDir := filepath.Join(lib.Path, srv.config.UploadFolder, "album1")
	entries, err := os.ReadDir(albumDir)
	if err != nil {
		t.Fatalf("readdir %q: %v", albumDir, err)
	}
	if len(entries) != 1 || entries[0].Name() != "track-a.flac" {
		t.Fatalf("expected clean track-a.flac without drift, got %v", entries)
	}
}

func TestUploadRequiresUploadRole(t *testing.T) {
	srv := newTestServer(t)
	_, key, _ := seedLibraryUser(t, srv, "noupload", false)

	res := postUpload(t, srv, key, "", "track.flac", []byte("not-a-real-flac"))
	if res.Status != "failed" || res.Error == nil || res.Error.Code != subsonic.ErrUnauthorized {
		t.Fatalf("upload without UploadRole = %+v, want failed/%d", res, subsonic.ErrUnauthorized)
	}
}

func TestUploadHonorsUploadFolder(t *testing.T) {
	dataA := readFixture(t, filepath.Join("album1", "track-a.flac"))

	t.Run("absolute UploadFolder", func(t *testing.T) {
		srv := newTestServer(t)
		customRoot := filepath.Join(t.TempDir(), "custom-uploads")
		srv.config.UploadFolder = customRoot

		userID, key, _ := seedLibraryUser(t, srv, "absuser", false)
		grantUploadRole(t, srv, userID)

		libsBefore, _ := srv.store.Core.GetAllLibraries(context.Background())

		res := postUpload(t, srv, key, "", "01 Track A.flac", dataA)
		if res.Status != "ok" || res.Upload == nil || len(res.Upload.Uploads) != 1 {
			t.Fatalf("upload = %+v", res)
		}
		if res.Upload.TaggerStatus != "disabled" {
			t.Fatalf("expected taggerStatus=disabled, got %q", res.Upload.TaggerStatus)
		}

		entries, err := os.ReadDir(customRoot)
		if err != nil || len(entries) == 0 {
			t.Fatalf("expected uploaded file directly in %q, err=%v entries=%d", customRoot, err, len(entries))
		}
		// Must not have created a per-user subfolder or shadow private library.
		if _, err := os.Stat(filepath.Join(customRoot, "absuser")); err == nil {
			t.Fatalf("upload unexpectedly created per-user subfolder %q", filepath.Join(customRoot, "absuser"))
		}
		libsAfter, _ := srv.store.Core.GetAllLibraries(context.Background())
		if len(libsAfter) != len(libsBefore) {
			t.Fatalf("upload created shadow library: before=%d after=%d", len(libsBefore), len(libsAfter))
		}
	})

	t.Run("relative UploadFolder lands inside library root", func(t *testing.T) {
		srv := newTestServer(t)
		srv.config.UploadFolder = "MyUploads"

		userID, key, libID := seedLibraryUser(t, srv, "reluser", false)
		grantUploadRole(t, srv, userID)

		lib, err := srv.store.Core.GetLibrary(context.Background(), libID)
		if err != nil || lib == nil {
			t.Fatalf("get library: %v", err)
		}
		libsBefore, _ := srv.store.Core.GetAllLibraries(context.Background())

		res := postUpload(t, srv, key, "", "01 Track A.flac", dataA)
		if res.Status != "ok" || res.Upload == nil || len(res.Upload.Uploads) != 1 {
			t.Fatalf("upload = %+v", res)
		}

		wantDir := filepath.Join(lib.Path, "MyUploads")
		entries, err := os.ReadDir(wantDir)
		if err != nil || len(entries) == 0 {
			t.Fatalf("expected uploaded file in %q, err=%v entries=%d", wantDir, err, len(entries))
		}
		libsAfter, _ := srv.store.Core.GetAllLibraries(context.Background())
		if len(libsAfter) != len(libsBefore) {
			t.Fatalf("upload created shadow library: before=%d after=%d", len(libsBefore), len(libsAfter))
		}
	})
}

func TestUploadRelativePathAndCompanions(t *testing.T) {
	srv := newTestServer(t)
	userID, key, libID := seedLibraryUser(t, srv, "relpathuser", false)
	grantUploadRole(t, srv, userID)

	lib, err := srv.store.Core.GetLibrary(context.Background(), libID)
	if err != nil || lib == nil {
		t.Fatalf("get library: %v", err)
	}
	dataA := readFixture(t, filepath.Join("album1", "track-a.flac"))

	// Upload audio with relativePath.
	resAudio := postUploadWithParams(t, srv, key, map[string]string{
		"relativePath": "Neon Drift/Midnight Echoes/01 - Track.flac",
	}, []uploadPart{{filename: "01 - Track.flac", data: dataA}})
	if resAudio.Status != "ok" || resAudio.Upload == nil || len(resAudio.Upload.Uploads) != 1 {
		t.Fatalf("audio relativePath upload = %+v", resAudio)
	}

	// Upload companion cover.jpg and .lrc with matching relativePath.
	resCover := postUploadWithParams(t, srv, key, map[string]string{
		"relativePath": "Neon Drift/Midnight Echoes/cover.jpg",
	}, []uploadPart{{filename: "cover.jpg", data: []byte("\xff\xd8\xff\xe0fakejpeg")}})
	if resCover.Status != "ok" {
		t.Fatalf("cover companion upload = %+v", resCover)
	}

	resLrc := postUploadWithParams(t, srv, key, map[string]string{
		"relativePath": "Neon Drift/Midnight Echoes/01 - Track.lrc",
	}, []uploadPart{{filename: "01 - Track.lrc", data: []byte("[00:01.00]Hello world\n")}})
	if resLrc.Status != "ok" {
		t.Fatalf("lrc companion upload = %+v", resLrc)
	}

	albumDir := filepath.Join(lib.Path, srv.config.UploadFolder, "Neon Drift", "Midnight Echoes")
	for _, want := range []string{"01 - Track.flac", "cover.jpg", "01 - Track.lrc"} {
		if _, err := os.Stat(filepath.Join(albumDir, want)); err != nil {
			t.Fatalf("expected %q in %q: %v", want, albumDir, err)
		}
	}

	// Traversal and absolute relativePath must be rejected with ErrMissingParameter.
	for _, bad := range []string{"../escape.flac", "a/../../escape.flac", "/etc/passwd.flac"} {
		resBad := postUploadWithParams(t, srv, key, map[string]string{
			"relativePath": bad,
		}, []uploadPart{{filename: "escape.flac", data: dataA}})
		if resBad.Status != "failed" || resBad.Error == nil || resBad.Error.Code != subsonic.ErrMissingParameter {
			t.Fatalf("bad relativePath %q = %+v, want ErrMissingParameter (%d)", bad, resBad, subsonic.ErrMissingParameter)
		}
	}
}

type stubTaggerRunner struct {
	mu            sync.Mutex
	identifyFiles [][]string
	identifyDirs  []string
}

func (r *stubTaggerRunner) Run(_ context.Context, _ string, args []string, stdin []byte) ([]byte, []byte, error) {
	if len(args) >= 1 && args[0] == "-c" {
		return []byte("2.4.0\n"), nil, nil
	}
	if len(args) >= 2 && args[1] == "identify" {
		var in struct {
			Files     []string `json:"files"`
			TargetDir string   `json:"targetDir"`
		}
		_ = json.Unmarshal(stdin, &in)
		r.mu.Lock()
		r.identifyFiles = append(r.identifyFiles, append([]string(nil), in.Files...))
		r.identifyDirs = append(r.identifyDirs, in.TargetDir)
		r.mu.Unlock()
		out := map[string]any{
			"currentTags": []any{},
			"candidates":  []any{},
		}
		b, _ := json.Marshal(out)
		return b, nil, nil
	}
	return []byte(`{"appliedPaths":[],"moved":[]}`), nil, nil
}

func TestUploadBatchingWithBeetsTagger(t *testing.T) {
	srv := newTestServer(t)
	userID, key, libID := seedLibraryUser(t, srv, "beetsuser", false)
	grantUploadRole(t, srv, userID)

	lib, err := srv.store.Core.GetLibrary(context.Background(), libID)
	if err != nil || lib == nil {
		t.Fatalf("get library: %v", err)
	}

	// Enable beets tagger and create fake venv python + stub runner.
	cfg := tagger.DefaultConfig()
	cfg.Enabled = true
	cfg.ReviewAll = true
	if _, err := srv.tagger.UpdateConfig(cfg); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(srv.tagger.VenvPython()), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(srv.tagger.VenvPython(), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	runner := &stubTaggerRunner{}
	srv.tagger.SetRunner(runner)

	dataA := readFixture(t, filepath.Join("album1", "track-a.flac"))

	// First track in batch (batchComplete=false) -> staged, not ingested into DB yet.
	res1 := postUploadWithParams(t, srv, key, map[string]string{
		"batchId":       "album-batch-1",
		"batchComplete": "false",
		"relativePath":  "Neon Drift/Midnight/01.flac",
	}, []uploadPart{{filename: "01.flac", data: dataA}})
	if res1.Status != "ok" || res1.Upload == nil {
		t.Fatalf("batch part 1 = %+v", res1)
	}
	if res1.Upload.TaggerStatus != "batching" {
		t.Fatalf("expected taggerStatus=batching, got %q", res1.Upload.TaggerStatus)
	}
	if res1.Upload.TaggerQueueID != "" {
		t.Fatalf("expected empty taggerQueueId while batching, got %q", res1.Upload.TaggerQueueID)
	}

	// Must NOT have run raw IngestOneWithID into tracks table.
	tracks, err := srv.store.Tracks.GetVisibleTracks(context.Background(), userID)
	if err != nil {
		t.Fatal(err)
	}
	if len(tracks) != 0 {
		t.Fatalf("expected 0 raw-ingested tracks while Beets owns batch, got %d", len(tracks))
	}

	// Second track in batch (batchComplete=true) -> enqueues BOTH files to Beets with lib.Path!
	res2 := postUploadWithParams(t, srv, key, map[string]string{
		"batchId":       "album-batch-1",
		"batchComplete": "true",
		"relativePath":  "Neon Drift/Midnight/02.flac",
	}, []uploadPart{{filename: "02.flac", data: dataA}})
	if res2.Status != "ok" || res2.Upload == nil {
		t.Fatalf("batch part 2 = %+v", res2)
	}
	if res2.Upload.TaggerStatus != "queued" || res2.Upload.TaggerQueueID == "" {
		t.Fatalf("expected taggerStatus=queued with queueId, got status=%q id=%q", res2.Upload.TaggerStatus, res2.Upload.TaggerQueueID)
	}

	srv.tagger.Wait()

	runner.mu.Lock()
	defer runner.mu.Unlock()
	if len(runner.identifyFiles) != 1 || len(runner.identifyFiles[0]) != 2 {
		t.Fatalf("expected 1 album identify call with 2 files, got %v", runner.identifyFiles)
	}
	if runner.identifyDirs[0] != lib.Path {
		t.Fatalf("expected Beets targetDir=%q (library root), got %q", lib.Path, runner.identifyDirs[0])
	}
}

func TestUploadErrorCodesAndOverflowVsIO(t *testing.T) {
	srv := newTestServer(t)
	userID, key, _ := seedLibraryUser(t, srv, "erruser", false)
	grantUploadRole(t, srv, userID)
	_, _, otherLibID := seedLibraryUser(t, srv, "otherlibuser", false)

	dataA := readFixture(t, filepath.Join("album1", "track-a.flac"))

	// Missing library ID -> ErrDataNotFound (70).
	resNotFound := postUpload(t, srv, key, "999999", "01.flac", dataA)
	if resNotFound.Status != "failed" || resNotFound.Error == nil || resNotFound.Error.Code != subsonic.ErrDataNotFound {
		t.Fatalf("missing sid = %+v, want ErrDataNotFound (%d)", resNotFound, subsonic.ErrDataNotFound)
	}

	// Unauthorized library ID -> ErrUnauthorized (50).
	resUnauth := postUpload(t, srv, key, strconv.Itoa(otherLibID), "01.flac", dataA)
	if resUnauth.Status != "failed" || resUnauth.Error == nil || resUnauth.Error.Code != subsonic.ErrUnauthorized {
		t.Fatalf("unauthorized sid = %+v, want ErrUnauthorized (%d)", resUnauth, subsonic.ErrUnauthorized)
	}

	// Overflow -> ErrMissingParameter (10) with ONZOKU_UPLOAD_MAX_MB message.
	srv.config.UploadMaxMB = 1
	big := bytes.Repeat([]byte("a"), (1<<20)+128)
	resOverflow := postUpload(t, srv, key, "", "huge.flac", big)
	if resOverflow.Status != "failed" || resOverflow.Error == nil || resOverflow.Error.Code != subsonic.ErrMissingParameter {
		t.Fatalf("overflow = %+v, want ErrMissingParameter (%d)", resOverflow, subsonic.ErrMissingParameter)
	}
	if !strings.Contains(resOverflow.Error.Message, "ONZOKU_UPLOAD_MAX_MB") {
		t.Fatalf("overflow message = %q, want ONZOKU_UPLOAD_MAX_MB", resOverflow.Error.Message)
	}
}

func TestUploadMultipleFilesSingleRequest(t *testing.T) {
	srv := newTestServer(t)
	userID, key, _ := seedLibraryUser(t, srv, "multiuser", false)
	grantUploadRole(t, srv, userID)
	dataA := readFixture(t, filepath.Join("album1", "track-a.flac"))

	res := postUploadWithParams(t, srv, key, nil, []uploadPart{
		{filename: "01.flac", data: dataA},
		{filename: "cover.jpg", data: []byte("\xff\xd8\xff\xe0jpg")},
	})
	if res.Status != "ok" || res.Upload == nil || len(res.Upload.Uploads) != 1 {
		t.Fatalf("multi-part upload = %+v", res)
	}
}

func TestChromecastCORSAndAudioMIMETypes(t *testing.T) {
	srv := newTestServer(t)
	req := httptest.NewRequest(http.MethodOptions, "http://localhost/rest/stream.view", nil)
	w := httptest.NewRecorder()
	srv.Router().ServeHTTP(w, req)

	methods := w.Header().Get("Access-Control-Allow-Methods")
	if !strings.Contains(methods, "HEAD") {
		t.Fatalf("Access-Control-Allow-Methods = %q, want HEAD included", methods)
	}

	wantMIME := map[string]string{
		".flac": "audio/flac",
		".m4a":  "audio/mp4",
		".mp3":  "audio/mpeg",
		".ogg":  "audio/ogg",
		".opus": "audio/ogg",
		".aac":  "audio/aac",
		".wav":  "audio/wav",
		".aiff": "audio/aiff",
		".wv":   "audio/wavpack",
		".dsf":  "audio/dsf",
	}
	for ext, want := range wantMIME {
		got := mime.TypeByExtension(ext)
		if !strings.HasPrefix(got, want) {
			t.Errorf("mime.TypeByExtension(%q) = %q, want prefix %q", ext, got, want)
		}
	}
}
