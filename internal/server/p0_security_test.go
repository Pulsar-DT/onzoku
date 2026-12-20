package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"html"
	"image"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pulsar-dt/onzoku/internal/db"
	"github.com/pulsar-dt/onzoku/internal/subsonic"
)

func TestP0PublicCoverSecurityAndResize(t *testing.T) {
	srv := newTestServer(t)
	ctx := context.Background()
	ownerID, _, libID := seedLibraryUser(t, srv, "pubcoverowner", false)

	artDir := t.TempDir()
	artPath := filepath.Join(artDir, "cover.jpg")
	if err := os.WriteFile(artPath, makeTestJPEG(t, 400, 200), 0o644); err != nil {
		t.Fatal(err)
	}

	tid := "t-" + subsonic.GenerateID()
	if err := srv.store.Tracks.CreateTrack(ctx, &db.TrackModel{
		ID: tid, LibraryID: sql.NullInt64{Int64: int64(libID), Valid: true},
		FolderID: "/lib", Path: "/lib/" + tid + ".flac", Title: "Cover Song",
		EmbedArtPath: artPath, Lyrics: []byte("[]"),
	}); err != nil {
		t.Fatal(err)
	}

	future := time.Now().Add(24 * time.Hour)
	shareID := subsonic.GenerateID()
	if err := srv.store.Interactions.CreateShare(ctx, ownerID, shareID, "Public", "", &future, []string{tid}); err != nil {
		t.Fatal(err)
	}

	// 1. Traversal payloads in id must be rejected with 400.
	badIDs := []string{
		"../../etc/passwd",
		"mf-" + tid + "/../../evil",
		"mf-" + tid + "\\..\\evil",
		"mf-" + tid + "..",
		"mf-" + tid + "\x00bad",
	}
	for _, bad := range badIDs {
		q := url.Values{}
		q.Set("share", shareID)
		q.Set("id", bad)
		q.Set("size", "128")
		req := httptest.NewRequest(http.MethodGet, "http://localhost/rest/publicCover.view?"+q.Encode(), nil)
		w := httptest.NewRecorder()
		srv.Router().ServeHTTP(w, req)
		if w.Code != http.StatusBadRequest {
			t.Errorf("traversal id %q: status = %d, want 400", bad, w.Code)
		}
	}

	// 2. Valid resize works via pure-Go resizeCoverImage and writes hashed cache file.
	coverID := "mf-" + tid
	req := httptest.NewRequest(http.MethodGet, "http://localhost/rest/publicCover.view?share="+shareID+"&id="+coverID+"&size=128", nil)
	w := httptest.NewRecorder()
	srv.Router().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("valid public cover resize status = %d, want 200 (body=%q)", w.Code, w.Body.String())
	}
	img, _, err := image.Decode(bytes.NewReader(w.Body.Bytes()))
	if err != nil {
		t.Fatalf("decode resized public cover: %v", err)
	}
	if b := img.Bounds(); b.Dx() != 128 || b.Dy() != 64 {
		t.Errorf("resized dims = %dx%d, want 128x64", b.Dx(), b.Dy())
	}

	// Verify unbounded disk cache under cache/public_covers is NOT created (served via bounded LRU cache).
	sum := sha256.Sum256([]byte(coverID + ":128"))
	oldCacheFile := filepath.Join(srv.config.DataDir, "cache", "public_covers", hex.EncodeToString(sum[:])+".img")
	if _, err := os.Stat(oldCacheFile); !os.IsNotExist(err) {
		t.Errorf("expected no unbounded disk cache file at %s, got err=%v", oldCacheFile, err)
	}

	// 3. Oversized size=50000 is clamped to maxCoverSize (2048).
	reqBig := httptest.NewRequest(http.MethodGet, "http://localhost/rest/publicCover.view?share="+shareID+"&id="+coverID+"&size=50000", nil)
	wBig := httptest.NewRecorder()
	srv.Router().ServeHTTP(wBig, reqBig)
	if wBig.Code != http.StatusOK {
		t.Fatalf("clamped public cover status = %d, want 200", wBig.Code)
	}
	imgBig, _, err := image.Decode(bytes.NewReader(wBig.Body.Bytes()))
	if err != nil {
		t.Fatalf("decode clamped public cover: %v", err)
	}
	if b := imgBig.Bounds(); b.Dx() != maxCoverSize || b.Dy() != maxCoverSize/2 {
		t.Errorf("clamped dims = %dx%d, want %dx%d", b.Dx(), b.Dy(), maxCoverSize, maxCoverSize/2)
	}
}

func TestP0AccessLogQueryRedactsTokensAndSalt(t *testing.T) {
	r := httptest.NewRequest(
		http.MethodGet,
		"/rest/onzoku/integrations?u=alice&token=lb-secret&apiToken=am-secret&s=mysalt&secret=s1&auth=a1&key=k1&v=1.16.1",
		nil,
	)
	got := accessLogQuery(r)

	for _, leaked := range []string{"lb-secret", "am-secret", "mysalt", "s1", "a1", "k1"} {
		if strings.Contains(got, leaked) {
			t.Errorf("accessLogQuery leaked %q in %q", leaked, got)
		}
	}
	for _, want := range []string{"token=***", "apiToken=***", "s=***", "secret=***", "auth=***", "key=***", "u=alice", "v=1.16.1"} {
		if !strings.Contains(got, want) {
			t.Errorf("accessLogQuery = %q, missing %q", got, want)
		}
	}
}

func TestP0CSPAndReferrerPolicyHeaders(t *testing.T) {
	srv := newTestServer(t)
	wantCSP := "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; media-src 'self'; object-src 'none'; base-uri 'none'; frame-ancestors 'self'"

	for _, path := range []string{"/share/nonexistent"} {
		req := httptest.NewRequest(http.MethodGet, "http://localhost"+path, nil)
		w := httptest.NewRecorder()
		srv.Router().ServeHTTP(w, req)

		if got := w.Header().Get("Content-Security-Policy"); got != wantCSP {
			t.Errorf("%s: Content-Security-Policy = %q, want %q", path, got, wantCSP)
		}
		if got := w.Header().Get("Referrer-Policy"); got != "no-referrer" {
			t.Errorf("%s: Referrer-Policy = %q, want no-referrer", path, got)
		}
	}
}

func TestP0SharePageInitialVisitPostCookieAndRelativeURLs(t *testing.T) {
	srv := newTestServer(t)
	srv.config.MasterKey = "test-master-key-for-share-cookies"
	ctx := context.Background()
	ownerID, _, libID := seedLibraryUser(t, srv, "sharecookieowner", false)

	artPath := filepath.Join(t.TempDir(), "art.jpg")
	if err := os.WriteFile(artPath, makeTestJPEG(t, 100, 100), 0o644); err != nil {
		t.Fatal(err)
	}
	trackPath := filepath.Join(t.TempDir(), "song.mp3")
	if err := os.WriteFile(trackPath, []byte("fake-audio"), 0o644); err != nil {
		t.Fatal(err)
	}

	tid := "t-" + subsonic.GenerateID()
	if err := srv.store.Tracks.CreateTrack(ctx, &db.TrackModel{
		ID: tid, LibraryID: sql.NullInt64{Int64: int64(libID), Valid: true},
		FolderID: "/lib", Path: trackPath, Title: "Cookie Song",
		Duration: 185, EmbedArtPath: artPath, Lyrics: []byte("[]"),
	}); err != nil {
		t.Fatal(err)
	}

	pass := "correct-horse-battery"
	future := time.Now().Add(24 * time.Hour)
	shareID := subsonic.GenerateID()
	if err := srv.store.Interactions.CreateShare(ctx, ownerID, shareID, "Protected", HashSharePassword(pass), &future, []string{tid}); err != nil {
		t.Fatal(err)
	}

	// 1. Initial GET visit must NOT show "Wrong password." and must show POST form.
	reqInit := httptest.NewRequest(http.MethodGet, "http://localhost/share/"+shareID, nil)
	reqInit.RemoteAddr = "198.51.100.20:1111"
	wInit := httptest.NewRecorder()
	srv.Router().ServeHTTP(wInit, reqInit)
	if wInit.Code != http.StatusOK {
		t.Fatalf("initial visit status = %d, want 200", wInit.Code)
	}
	initBody := wInit.Body.String()
	if strings.Contains(initBody, "Wrong password.") {
		t.Errorf("initial visit must not show 'Wrong password.'")
	}
	if !strings.Contains(initBody, `method="post"`) {
		t.Errorf("initial visit form should use method=\"post\"")
	}
	if strings.Contains(initBody, "shareStream.view") {
		t.Errorf("initial locked visit must not leak stream URL")
	}

	// 2. POST with wrong password shows "Wrong password." and does not set cookie.
	formBad := url.Values{"pass": {"wrong-pw"}}.Encode()
	reqBad := httptest.NewRequest(http.MethodPost, "http://localhost/share/"+shareID, strings.NewReader(formBad))
	reqBad.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqBad.RemoteAddr = "198.51.100.20:1111"
	wBad := httptest.NewRecorder()
	srv.Router().ServeHTTP(wBad, reqBad)
	if wBad.Code != http.StatusOK {
		t.Fatalf("wrong password POST status = %d, want 200", wBad.Code)
	}
	if !strings.Contains(wBad.Body.String(), "Wrong password.") {
		t.Errorf("wrong password POST should display 'Wrong password.'")
	}
	if len(wBad.Result().Cookies()) != 0 {
		t.Errorf("wrong password POST must not set cookies")
	}

	// 3. POST with correct password sets HttpOnly SameSite=Lax Path=/ cookie and redirects (303).
	formGood := url.Values{"pass": {pass}}.Encode()
	reqGood := httptest.NewRequest(http.MethodPost, "http://localhost/share/"+shareID, strings.NewReader(formGood))
	reqGood.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqGood.RemoteAddr = "198.51.100.20:1111"
	wGood := httptest.NewRecorder()
	srv.Router().ServeHTTP(wGood, reqGood)
	if wGood.Code != http.StatusSeeOther {
		t.Fatalf("valid password POST status = %d, want 303", wGood.Code)
	}
	var shareCookie *http.Cookie
	for _, c := range wGood.Result().Cookies() {
		if c.Name == "onzoku_share_"+shareID {
			shareCookie = c
			break
		}
	}
	if shareCookie == nil {
		t.Fatalf("expected onzoku_share_%s cookie to be set", shareID)
	}
	if !shareCookie.HttpOnly {
		t.Errorf("share cookie must be HttpOnly")
	}
	if shareCookie.SameSite != http.SameSiteLaxMode {
		t.Errorf("share cookie SameSite = %v, want Lax", shareCookie.SameSite)
	}
	if shareCookie.Path != "/" {
		t.Errorf("share cookie Path = %q, want /", shareCookie.Path)
	}

	// 4. Subsequent GET with cookie + spoofed X-Forwarded-Host renders unlocked with relative URLs and no password form.
	reqUnlocked := httptest.NewRequest(http.MethodGet, "http://localhost/share/"+shareID, nil)
	reqUnlocked.Header.Set("X-Forwarded-Host", "evil.example")
	reqUnlocked.AddCookie(shareCookie)
	wUnlocked := httptest.NewRecorder()
	srv.Router().ServeHTTP(wUnlocked, reqUnlocked)
	if wUnlocked.Code != http.StatusOK {
		t.Fatalf("unlocked GET status = %d, want 200", wUnlocked.Code)
	}
	unlockedBody := html.UnescapeString(wUnlocked.Body.String())
	if strings.Contains(unlockedBody, "evil.example") {
		t.Errorf("spoofed X-Forwarded-Host leaked into share page HTML")
	}
	if strings.Contains(unlockedBody, "<form") {
		t.Errorf("unlocked share page should hide the password form")
	}
	wantStream := `src="/rest/shareStream.view?shareId=` + shareID + `&id=` + tid + `"`
	if !strings.Contains(unlockedBody, wantStream) {
		t.Errorf("unlocked share page missing relative stream URL %s\ngot:\n%s", wantStream, unlockedBody)
	}
	wantCover := `src="/rest/publicCover.view?share=` + shareID + `&id=mf-` + tid + `"`
	if !strings.Contains(unlockedBody, wantCover) {
		t.Errorf("unlocked share page missing relative cover URL %s\ngot:\n%s", wantCover, unlockedBody)
	}

	// 5. Cookie authenticates /rest/publicCover.view and /rest/getShare.view without ?pass=.
	reqCov := httptest.NewRequest(http.MethodGet, "http://localhost/rest/publicCover.view?share="+shareID+"&id=mf-"+tid, nil)
	reqCov.AddCookie(shareCookie)
	wCov := httptest.NewRecorder()
	srv.Router().ServeHTTP(wCov, reqCov)
	if wCov.Code != http.StatusOK {
		t.Fatalf("publicCover with share cookie status = %d, want 200", wCov.Code)
	}

	reqGetShare := httptest.NewRequest(http.MethodGet, "http://localhost/rest/getShare.view?f=json&shareId="+shareID, nil)
	reqGetShare.AddCookie(shareCookie)
	wGetShare := httptest.NewRecorder()
	srv.Router().ServeHTTP(wGetShare, reqGetShare)
	if wGetShare.Code != http.StatusOK {
		t.Fatalf("getShare with share cookie status = %d, want 200", wGetShare.Code)
	}
	if resp := decodeSubsonic(t, wGetShare.Body.Bytes()); resp.Status != "ok" {
		t.Fatalf("getShare with share cookie response = %+v, want ok", resp)
	}
}

func TestP0RequestPublicBaseHostValidation(t *testing.T) {
	srv := newTestServer(t)
	srv.config.PublicURL = ""
	srv.config.TrustedProxies = []string{"192.0.2.1"}

	for _, bad := range []string{
		"evil.com/path",
		"evil.com@good.com",
		"evil.com foo",
		"evil.com\r\nX-Injected: 1",
		"evil.com?x=1",
	} {
		req := httptest.NewRequest(http.MethodGet, "http://good.example:4100/rest/getShares.view", nil)
		req.Header.Set("X-Forwarded-Host", bad)
		got := srv.requestPublicBase(req)
		if got != "http://good.example:4100" {
			t.Errorf("bad X-Forwarded-Host %q: got %q, want fallback http://good.example:4100", bad, got)
		}
	}

	reqValid := httptest.NewRequest(http.MethodGet, "http://internal:4100/rest/getShares.view", nil)
	reqValid.Header.Set("X-Forwarded-Host", "music.example.com:8443")
	reqValid.Header.Set("X-Forwarded-Proto", "https")
	if got := srv.requestPublicBase(reqValid); got != "https://music.example.com:8443" {
		t.Errorf("valid X-Forwarded-Host: got %q, want https://music.example.com:8443", got)
	}
}
