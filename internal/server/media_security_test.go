package server

import (
	"bytes"
	"context"
	"database/sql"
	"html"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rapidfuge/onzoku/internal/db"
	"github.com/rapidfuge/onzoku/internal/subsonic"
)

func makeTestJPEG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{R: 180, G: 80, B: 40, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func makeTestAlphaPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.NRGBA{R: 40, G: 120, B: 200, A: 128})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestAvatarPathTraversal(t *testing.T) {
	srv := newTestServer(t)

	avatarsDir := filepath.Join(srv.config.DataDir, "avatars")
	if err := os.MkdirAll(avatarsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	avatarBytes := makeTestAlphaPNG(t, 16, 16)
	if err := os.WriteFile(filepath.Join(avatarsDir, "alice.png"), avatarBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	secretBytes := []byte("top-secret-outside-avatars")
	if err := os.WriteFile(filepath.Join(srv.config.DataDir, "secret.png"), secretBytes, 0o644); err != nil {
		t.Fatal(err)
	}

	// Valid avatar succeeds.
	req, err := http.NewRequest(http.MethodGet, "http://localhost/rest/getAvatar.view?"+testQS+"&apiKey=alice-key-1&username=alice", nil)
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	srv.Router().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("valid avatar status = %d, want 200", w.Code)
	}
	if !bytes.Equal(w.Body.Bytes(), avatarBytes) {
		t.Fatalf("valid avatar body mismatch")
	}

	// Missing avatar returns 404.
	req, _ = http.NewRequest(http.MethodGet, "http://localhost/rest/getAvatar.view?"+testQS+"&apiKey=alice-key-1&username=nonexistent", nil)
	w = httptest.NewRecorder()
	srv.Router().ServeHTTP(w, req)
	if w.Code != http.StatusNotFound {
		t.Fatalf("missing avatar status = %d, want 404", w.Code)
	}

	// Traversal & malformed usernames are rejected with 400 and never leak secret.png.
	badUsernames := []string{
		"../secret",
		"..\\secret",
		"sub/alice",
		"sub\\alice",
		"..",
		".",
		"alice..bob",
		"alice\x00bob",
	}
	for _, u := range badUsernames {
		q := url.Values{}
		q.Set("v", "1.16.1")
		q.Set("c", "test")
		q.Set("f", "json")
		q.Set("apiKey", "alice-key-1")
		q.Set("username", u)
		req, err := http.NewRequest(http.MethodGet, "http://localhost/rest/getAvatar.view?"+q.Encode(), nil)
		if err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		srv.Router().ServeHTTP(w, req)
		if w.Code != http.StatusBadRequest {
			t.Errorf("username %q: status = %d, want 400", u, w.Code)
		}
		if bytes.Contains(w.Body.Bytes(), secretBytes) {
			t.Errorf("username %q leaked secret file", u)
		}
	}
}

func TestFileExistsNonNotExistError(t *testing.T) {
	srv := newTestServer(t)
	dir := t.TempDir()
	filePath := filepath.Join(dir, "sample.txt")
	if err := os.WriteFile(filePath, []byte("ok"), 0o644); err != nil {
		t.Fatal(err)
	}

	if !srv.fileExists(filePath) {
		t.Errorf("expected fileExists(%q) = true", filePath)
	}
	if srv.fileExists(dir) {
		t.Errorf("expected fileExists(%q) = false for directory", dir)
	}
	if srv.fileExists(filepath.Join(dir, "missing.txt")) {
		t.Errorf("expected fileExists = false for missing file")
	}
	// Non-NotExist errors (EINVAL from null byte, ENOTDIR from file-as-dir) must return false without panicking.
	if srv.fileExists(filePath + "\x00bad") {
		t.Errorf("expected fileExists = false for path with null byte")
	}
	if srv.fileExists(filepath.Join(filePath, "child")) {
		t.Errorf("expected fileExists = false for ENOTDIR path")
	}
}

func TestCoverArtResizing(t *testing.T) {
	// Unit test size clamping.
	if n, k := parseCoverSize("4"); n != minCoverSize || k != "16" {
		t.Fatalf("parseCoverSize(4) = (%d, %q), want (16, 16)", n, k)
	}
	if n, k := parseCoverSize("9999"); n != maxCoverSize || k != "2048" {
		t.Fatalf("parseCoverSize(9999) = (%d, %q), want (2048, 2048)", n, k)
	}
	if n, k := parseCoverSize("0"); n != 0 || k != "" {
		t.Fatalf("parseCoverSize(0) = (%d, %q), want (0, '')", n, k)
	}

	srv := newTestServer(t)
	_, apiKey, libID := seedLibraryUser(t, srv, "resizer", false)
	artDir := t.TempDir()

	// 1. Opaque 400x200 JPEG -> ?size=128 should resize to 128x64 JPEG.
	jpegPath := filepath.Join(artDir, "wide.jpg")
	if err := os.WriteFile(jpegPath, makeTestJPEG(t, 400, 200), 0o644); err != nil {
		t.Fatal(err)
	}
	tid1 := "t-" + subsonic.GenerateID()
	if err := srv.store.Tracks.CreateTrack(context.Background(), &db.TrackModel{
		ID: tid1, LibraryID: sql.NullInt64{Int64: int64(libID), Valid: true},
		FolderID: "/lib", Path: "/lib/" + tid1 + ".flac", Title: "Wide",
		EmbedArtPath: jpegPath, Lyrics: []byte("[]"),
	}); err != nil {
		t.Fatal(err)
	}

	req, _ := http.NewRequest(http.MethodGet, "http://localhost/rest/getCoverArt.view?"+testQS+"&apiKey="+apiKey+"&id=mf-"+tid1+"&size=128", nil)
	w := httptest.NewRecorder()
	srv.Router().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("jpeg resize status = %d", w.Code)
	}
	if got := w.Header().Get("X-Cache"); got != "MISS" {
		t.Errorf("first request X-Cache = %q, want MISS", got)
	}
	img, format, err := image.Decode(bytes.NewReader(w.Body.Bytes()))
	if err != nil {
		t.Fatalf("decode resized jpeg: %v", err)
	}
	if format != "jpeg" {
		t.Errorf("resized format = %q, want jpeg", format)
	}
	if b := img.Bounds(); b.Dx() != 128 || b.Dy() != 64 {
		t.Errorf("resized dims = %dx%d, want 128x64", b.Dx(), b.Dy())
	}

	// Second request hits cache.
	req2, _ := http.NewRequest(http.MethodGet, "http://localhost/rest/getCoverArt.view?"+testQS+"&apiKey="+apiKey+"&id=mf-"+tid1+"&size=128", nil)
	w2 := httptest.NewRecorder()
	srv.Router().ServeHTTP(w2, req2)
	if got := w2.Header().Get("X-Cache"); got != "HIT" {
		t.Errorf("second request X-Cache = %q, want HIT", got)
	}
	if !bytes.Equal(w.Body.Bytes(), w2.Body.Bytes()) {
		t.Errorf("cached bytes differ from first response")
	}

	// 2. Transparent 300x600 PNG -> ?size=128 should resize to 64x128 PNG.
	pngPath := filepath.Join(artDir, "alpha.png")
	if err := os.WriteFile(pngPath, makeTestAlphaPNG(t, 300, 600), 0o644); err != nil {
		t.Fatal(err)
	}
	tid2 := "t-" + subsonic.GenerateID()
	if err := srv.store.Tracks.CreateTrack(context.Background(), &db.TrackModel{
		ID: tid2, LibraryID: sql.NullInt64{Int64: int64(libID), Valid: true},
		FolderID: "/lib", Path: "/lib/" + tid2 + ".flac", Title: "Alpha",
		EmbedArtPath: pngPath, Lyrics: []byte("[]"),
	}); err != nil {
		t.Fatal(err)
	}

	req3, _ := http.NewRequest(http.MethodGet, "http://localhost/rest/getCoverArt.view?"+testQS+"&apiKey="+apiKey+"&id=mf-"+tid2+"&size=128", nil)
	w3 := httptest.NewRecorder()
	srv.Router().ServeHTTP(w3, req3)
	if w3.Code != http.StatusOK {
		t.Fatalf("png resize status = %d", w3.Code)
	}
	img3, format3, err := image.Decode(bytes.NewReader(w3.Body.Bytes()))
	if err != nil {
		t.Fatalf("decode resized png: %v", err)
	}
	if format3 != "png" {
		t.Errorf("resized alpha format = %q, want png", format3)
	}
	if b := img3.Bounds(); b.Dx() != 64 || b.Dy() != 128 {
		t.Errorf("resized alpha dims = %dx%d, want 64x128", b.Dx(), b.Dy())
	}

	// 3. Unsupported format (SVG) falls back gracefully to original bytes.
	svgBytes := []byte(`<svg xmlns="http://www.w3.org/2000/svg" width="10" height="10"></svg>`)
	svgPath := filepath.Join(artDir, "cover.svg")
	if err := os.WriteFile(svgPath, svgBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	tid3 := "t-" + subsonic.GenerateID()
	if err := srv.store.Tracks.CreateTrack(context.Background(), &db.TrackModel{
		ID: tid3, LibraryID: sql.NullInt64{Int64: int64(libID), Valid: true},
		FolderID: "/lib", Path: "/lib/" + tid3 + ".flac", Title: "SVG",
		EmbedArtPath: svgPath, Lyrics: []byte("[]"),
	}); err != nil {
		t.Fatal(err)
	}
	req4, _ := http.NewRequest(http.MethodGet, "http://localhost/rest/getCoverArt.view?"+testQS+"&apiKey="+apiKey+"&id=mf-"+tid3+"&size=128", nil)
	w4 := httptest.NewRecorder()
	srv.Router().ServeHTTP(w4, req4)
	if w4.Code != http.StatusOK || !bytes.Equal(w4.Body.Bytes(), svgBytes) {
		t.Fatalf("unsupported format fallback failed: status=%d body=%q", w4.Code, w4.Body.String())
	}
}

func TestCoverArtCachePrivateLibraryIsolation(t *testing.T) {
	srv := newTestServer(t)
	_, ownerKey, ownerLibID := seedLibraryUser(t, srv, "owner", false)
	_, intruderKey, _ := seedLibraryUser(t, srv, "intruder", false)

	artBytes := makeTestJPEG(t, 200, 200)
	artPath := filepath.Join(t.TempDir(), "private.jpg")
	if err := os.WriteFile(artPath, artBytes, 0o644); err != nil {
		t.Fatal(err)
	}

	tid := "t-" + subsonic.GenerateID()
	if err := srv.store.Tracks.CreateTrack(context.Background(), &db.TrackModel{
		ID: tid, LibraryID: sql.NullInt64{Int64: int64(ownerLibID), Valid: true},
		FolderID: "/priv", Path: "/priv/" + tid + ".flac", Title: "Private Track",
		EmbedArtPath: artPath, Lyrics: []byte("[]"),
	}); err != nil {
		t.Fatal(err)
	}

	// Owner fetches cover art, warming s.cache.Images.
	reqOwner, _ := http.NewRequest(http.MethodGet, "http://localhost/rest/getCoverArt.view?"+testQS+"&apiKey="+ownerKey+"&id=mf-"+tid, nil)
	wOwner := httptest.NewRecorder()
	srv.Router().ServeHTTP(wOwner, reqOwner)
	if wOwner.Code != http.StatusOK || !bytes.Equal(wOwner.Body.Bytes(), artBytes) {
		t.Fatalf("owner cover fetch failed: status=%d", wOwner.Code)
	}

	// Intruder requests the exact same cover art ID: must be denied (ErrDataNotFound), NOT a cache hit.
	reqIntruder, _ := http.NewRequest(http.MethodGet, "http://localhost/rest/getCoverArt.view?"+testQS+"&apiKey="+intruderKey+"&id=mf-"+tid, nil)
	wIntruder := httptest.NewRecorder()
	srv.Router().ServeHTTP(wIntruder, reqIntruder)
	if got := wIntruder.Header().Get("X-Cache"); got == "HIT" {
		t.Fatalf("unauthorized user received X-Cache: HIT for private cover art")
	}
	resp := decodeSubsonic(t, wIntruder.Body.Bytes())
	if resp.Status != "failed" || resp.Error == nil || resp.Error.Code != subsonic.ErrDataNotFound {
		t.Fatalf("intruder response = %+v, want ErrDataNotFound (%d)", resp, subsonic.ErrDataNotFound)
	}
}

func TestSharePagePropagatesPassToStreamURLs(t *testing.T) {
	srv := newTestServer(t)
	ctx := context.Background()
	ownerID, _, libID := seedLibraryUser(t, srv, "shareowner", false)

	tid := "t-" + subsonic.GenerateID()
	if err := srv.store.Tracks.CreateTrack(ctx, &db.TrackModel{
		ID: tid, LibraryID: sql.NullInt64{Int64: int64(libID), Valid: true},
		FolderID: "/lib", Path: "/lib/" + tid + ".flac", Title: "Secret Song",
		Duration: 120000, EmbedArtPath: "/tmp/fake.jpg", Lyrics: []byte("[]"),
	}); err != nil {
		t.Fatal(err)
	}

	pass := "s3cr&t+pw"
	future := time.Now().Add(24 * time.Hour)
	shareID := subsonic.GenerateID()
	if err := srv.store.Interactions.CreateShare(ctx, ownerID, shareID, "Protected", HashSharePassword(pass), &future, []string{tid}); err != nil {
		t.Fatal(err)
	}

	req, _ := http.NewRequest(http.MethodGet, "http://localhost/share/"+shareID+"?pass="+url.QueryEscape(pass), nil)
	req.RemoteAddr = "198.51.100.10:1234"
	w := httptest.NewRecorder()
	srv.Router().ServeHTTP(w, req)
	if w.Code != http.StatusSeeOther {
		t.Fatalf("share page status = %d, want 303", w.Code)
	}
	if loc := w.Header().Get("Location"); loc != "/share/"+shareID {
		t.Fatalf("redirect Location = %q, want %q", loc, "/share/"+shareID)
	}
	cookies := w.Result().Cookies()
	if len(cookies) == 0 {
		t.Fatalf("expected unlock cookie on 303 redirect")
	}

	// Follow redirect with the HttpOnly cookie: stream URLs must be rendered without ?pass=.
	reqUnlocked, _ := http.NewRequest(http.MethodGet, "http://localhost/share/"+shareID, nil)
	reqUnlocked.RemoteAddr = "198.51.100.10:1234"
	for _, ck := range cookies {
		reqUnlocked.AddCookie(ck)
	}
	wUnlocked := httptest.NewRecorder()
	srv.Router().ServeHTTP(wUnlocked, reqUnlocked)
	if wUnlocked.Code != http.StatusOK {
		t.Fatalf("unlocked share page status = %d, want 200", wUnlocked.Code)
	}
	body := html.UnescapeString(wUnlocked.Body.String())
	wantStream := "/rest/shareStream.view?shareId=" + shareID + "&id=" + tid
	if !strings.Contains(body, wantStream) {
		t.Fatalf("share page HTML missing stream URL:\nwant substring: %s\ngot:\n%s", wantStream, body)
	}
	if strings.Contains(body, url.QueryEscape(pass)) || strings.Contains(body, pass) {
		t.Fatalf("unlocked share page HTML leaked plaintext password")
	}

	// Without password, track stream URLs must not be rendered.
	reqNoPass, _ := http.NewRequest(http.MethodGet, "http://localhost/share/"+shareID, nil)
	reqNoPass.RemoteAddr = "198.51.100.10:1234"
	wNoPass := httptest.NewRecorder()
	srv.Router().ServeHTTP(wNoPass, reqNoPass)
	if strings.Contains(wNoPass.Body.String(), "shareStream.view") {
		t.Errorf("unauthenticated share page leaked stream URL")
	}
}

func TestSharePasswordRateLimiting(t *testing.T) {
	// 1. Unit test rate limiter directly.
	rl := newSharePassRateLimiter(3, 5*time.Minute)
	t0 := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	k1 := "203.0.113.1|sh1"
	k2 := "203.0.113.2|sh1"

	for i := 0; i < 3; i++ {
		if !rl.allow(k1, t0) {
			t.Fatalf("attempt %d should be allowed", i)
		}
		rl.recordFailure(k1, t0)
	}
	if rl.allow(k1, t0.Add(time.Minute)) {
		t.Fatalf("expected k1 to be rate-limited after 3 failures")
	}
	if !rl.allow(k2, t0.Add(time.Minute)) {
		t.Fatalf("expected different IP k2 to remain allowed")
	}
	// After window expires, k1 is allowed again and cleaned up.
	if !rl.allow(k1, t0.Add(6*time.Minute)) {
		t.Fatalf("expected k1 to be allowed after window expiry")
	}
	rl.recordFailure(k2, t0.Add(6*time.Minute))
	rl.reset(k2)
	if !rl.allow(k2, t0.Add(6*time.Minute)) {
		t.Fatalf("expected k2 to be allowed after reset")
	}

	// 2. HTTP test against /rest/getShare.view.
	srv := newTestServer(t)
	ctx := context.Background()
	alice, err := srv.store.Users.GetUserByUsername(ctx, "alice")
	if err != nil || alice == nil {
		t.Fatalf("alice missing: %v", err)
	}
	future := time.Now().Add(24 * time.Hour)
	shareID := subsonic.GenerateID()
	if err := srv.store.Interactions.CreateShare(ctx, alice.ID, shareID, "", HashSharePassword("correct-pw"), &future, nil); err != nil {
		t.Fatal(err)
	}

	attackerAddr := "198.51.100.42:5555"
	for i := 0; i < sharePassMaxFailures; i++ {
		req, _ := http.NewRequest(http.MethodGet, "http://localhost/rest/getShare.view?f=json&shareId="+shareID+"&pass=wrong", nil)
		req.RemoteAddr = attackerAddr
		w := httptest.NewRecorder()
		srv.Router().ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("attempt %d: HTTP status = %d, want 200 (subsonic error)", i, w.Code)
		}
		resp := decodeSubsonic(t, w.Body.Bytes())
		if resp.Status != "failed" || resp.Error == nil || resp.Error.Code != subsonic.ErrMissingParameter {
			t.Fatalf("attempt %d: unexpected response %+v", i, resp)
		}
	}

	// Next attempt from same IP must return 429 Too Many Requests.
	reqBlocked, _ := http.NewRequest(http.MethodGet, "http://localhost/rest/getShare.view?f=json&shareId="+shareID+"&pass=correct-pw", nil)
	reqBlocked.RemoteAddr = attackerAddr
	wBlocked := httptest.NewRecorder()
	srv.Router().ServeHTTP(wBlocked, reqBlocked)
	if wBlocked.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 after max failures, got %d", wBlocked.Code)
	}
	if wBlocked.Header().Get("Retry-After") == "" {
		t.Errorf("expected Retry-After header on 429 response")
	}

	// Different IP is unaffected and succeeds with correct password.
	reqOther, _ := http.NewRequest(http.MethodGet, "http://localhost/rest/getShare.view?f=json&shareId="+shareID+"&pass=correct-pw", nil)
	reqOther.RemoteAddr = "198.51.100.99:7777"
	wOther := httptest.NewRecorder()
	srv.Router().ServeHTTP(wOther, reqOther)
	if wOther.Code != http.StatusOK {
		t.Fatalf("other IP status = %d, want 200", wOther.Code)
	}
	if resp := decodeSubsonic(t, wOther.Body.Bytes()); resp.Status != "ok" {
		t.Fatalf("other IP response = %+v, want ok", resp)
	}
}

func TestShareVisitsPruning(t *testing.T) {
	srv := &Server{}
	t0 := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

	if !srv.noteShareVisitAt("s1", t0) {
		t.Fatalf("first visit for s1 should return true")
	}
	if srv.noteShareVisitAt("s1", t0.Add(10*time.Second)) {
		t.Fatalf("second visit for s1 within TTL should return false")
	}
	if !srv.noteShareVisitAt("s2", t0.Add(30*time.Second)) {
		t.Fatalf("first visit for s2 should return true")
	}

	// At t0+65s, s1 is expired (>60s) and should be pruned; s2 (35s old) remains.
	if !srv.noteShareVisitAt("s3", t0.Add(65*time.Second)) {
		t.Fatalf("first visit for s3 should return true")
	}
	srv.shareVisitMu.Lock()
	_, hasS1 := srv.shareVisits["s1"]
	_, hasS2 := srv.shareVisits["s2"]
	_, hasS3 := srv.shareVisits["s3"]
	srv.shareVisitMu.Unlock()

	if hasS1 {
		t.Errorf("expected expired s1 to be pruned from shareVisits")
	}
	if !hasS2 || !hasS3 {
		t.Errorf("expected active s2 and s3 to remain in shareVisits (s2=%v, s3=%v)", hasS2, hasS3)
	}

	// At t0+120s, s2 is also expired and pruned.
	if !srv.noteShareVisitAt("s4", t0.Add(120*time.Second)) {
		t.Fatalf("first visit for s4 should return true")
	}
	srv.shareVisitMu.Lock()
	_, hasS2After := srv.shareVisits["s2"]
	srv.shareVisitMu.Unlock()
	if hasS2After {
		t.Errorf("expected expired s2 to be pruned from shareVisits")
	}
}

func TestRadioHTTPClientShared(t *testing.T) {
	c1 := getRadioHTTPClient()
	c2 := getRadioHTTPClient()
	if c1 == nil || c1 != c2 {
		t.Fatalf("expected getRadioHTTPClient to return a single shared *http.Client")
	}
	if c1.Transport == nil {
		t.Fatalf("expected shared radio client to have non-nil Transport")
	}
}
