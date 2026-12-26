package server

import (
	"bytes"
	"context"
	"database/sql"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pulsar-dt/onzoku/internal/db"
	"github.com/pulsar-dt/onzoku/internal/subsonic"
)

type countingReader struct {
	reads atomic.Int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	c.reads.Add(1)
	for i := range p {
		p[i] = 'A'
	}
	return len(p), nil
}

func TestUploadUnauthenticatedDoesNotReadBodyAndRateLimits(t *testing.T) {
	srv := newTestServer(t)

	// 1. Unauthenticated multipart upload MUST NOT read request body.
	cr := &countingReader{}
	req := httptest.NewRequest(http.MethodPost, "http://localhost/rest/upload.view?f=json", io.NopCloser(cr))
	req.Header.Set("Content-Type", "multipart/form-data; boundary=----onzokuboundary")
	req.RemoteAddr = "198.51.100.42:12345"

	w := httptest.NewRecorder()
	srv.Router().ServeHTTP(w, req)

	if cr.reads.Load() != 0 {
		t.Fatalf("unauthenticated /rest/upload.view read %d chunks from body, want 0", cr.reads.Load())
	}
	env := decodeSubsonic(t, w.Body.Bytes())
	if env.Status != "failed" || env.Error == nil || env.Error.Code != subsonic.ErrMissingParameter {
		t.Fatalf("expected ErrMissingParameter, got %+v", env)
	}

	// 2. Repeated unauthenticated /rest/upload.view requests MUST be rate-limited.
	var got429 bool
	for i := 0; i < authFailLimit+5; i++ {
		r2 := httptest.NewRequest(http.MethodPost, "http://localhost/rest/upload.view?f=json", io.NopCloser(&countingReader{}))
		r2.Header.Set("Content-Type", "multipart/form-data; boundary=----onzokuboundary")
		r2.RemoteAddr = "198.51.100.42:12345"
		rec := httptest.NewRecorder()
		srv.Router().ServeHTTP(rec, r2)
		if rec.Code == http.StatusTooManyRequests {
			got429 = true
			break
		}
	}
	if !got429 {
		t.Fatal("expected HTTP 429 Too Many Requests after repeated unauthenticated /rest/upload.view attempts")
	}
}

func TestBackupUsesPrivateTempDirAndCleansUp(t *testing.T) {
	customTmp := t.TempDir()
	t.Setenv("TMPDIR", customTmp)

	srv := newTestServer(t)
	_, adminKey, _ := seedLibraryUser(t, srv, "backup-admin", true)

	req := httptest.NewRequest(http.MethodPost, "http://localhost/api/admin/backup?"+testQS+"&apiKey="+adminKey, nil)
	w := httptest.NewRecorder()
	srv.Router().ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("backup status = %d, want 200; body=%s", w.Code, w.Body.String())
	}
	if ct := w.Header().Get("Content-Type"); ct != "application/x-sqlite3" {
		t.Fatalf("Content-Type = %q, want application/x-sqlite3", ct)
	}
	if !bytes.HasPrefix(w.Body.Bytes(), []byte("SQLite format 3\x00")) {
		t.Fatalf("backup response does not start with SQLite magic header")
	}

	entries, err := os.ReadDir(customTmp)
	if err != nil {
		t.Fatalf("readdir customTmp: %v", err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "onzoku-backup-") {
			t.Fatalf("leftover backup temp entry in TMPDIR: %s", e.Name())
		}
	}
}

func TestProxyAuthCSRFProtection(t *testing.T) {
	srv := newTestServer(t)
	_, adminKey, _ := seedLibraryUser(t, srv, "csrf-admin", true)

	srv.config.TrustedProxies = []string{"10.0.0.0/8"}
	parsed, err := srv.config.ParseTrustedProxies()
	if err != nil {
		t.Fatal(err)
	}
	srv.trustedProxies = parsed
	srv.config.ProxyAuthEnabled = true
	srv.config.ProxyAuthHeader = "Remote-User"
	srv.config.ProxyAuthAutoCreate = false

	sendProxy := func(method, target string, headers map[string]string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, target, nil)
		req.RemoteAddr = "10.1.2.3:54321"
		req.Header.Set("Remote-User", "csrf-admin")
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		srv.Router().ServeHTTP(w, req)
		return w
	}

	// Cross-site state-changing requests under ProxyAuth MUST be blocked with 403.
	blockedCases := []struct {
		name    string
		method  string
		url     string
		headers map[string]string
	}{
		{
			name:    "POST webhook with Sec-Fetch-Site cross-site",
			method:  http.MethodPost,
			url:     "http://localhost/rest/onzokuWebhooks?f=json",
			headers: map[string]string{"Sec-Fetch-Site": "cross-site"},
		},
		{
			name:    "GET library action=add with evil Origin",
			method:  http.MethodGet,
			url:     "http://localhost/rest/onzoku/library?action=add&f=json",
			headers: map[string]string{"Origin": "https://evil.example"},
		},
		{
			name:    "GET apiKey action=create with Sec-Fetch-Site cross-site",
			method:  http.MethodGet,
			url:     "http://localhost/rest/onzoku/apiKey?action=create&f=json",
			headers: map[string]string{"Sec-Fetch-Site": "cross-site"},
		},
		{
			name:    "GET deleteUser with evil Origin",
			method:  http.MethodGet,
			url:     "http://localhost/rest/deleteUser.view?f=json&username=nobody",
			headers: map[string]string{"Origin": "https://evil.example"},
		},
		{
			name:    "POST backup with null Origin",
			method:  http.MethodPost,
			url:     "http://localhost/rest/onzokuAdminBackup?f=json",
			headers: map[string]string{"Origin": "null"},
		},
		{
			name:    "GET scan action=trigger with mismatched Referer",
			method:  http.MethodGet,
			url:     "http://localhost/rest/onzoku/scan?action=trigger&f=json",
			headers: map[string]string{"Referer": "https://evil.example/attack.html"},
		},
	}

	for _, tc := range blockedCases {
		t.Run(tc.name, func(t *testing.T) {
			w := sendProxy(tc.method, tc.url, tc.headers)
			if w.Code != http.StatusForbidden {
				t.Fatalf("status = %d, want 403; body=%s", w.Code, w.Body.String())
			}
			env := decodeSubsonic(t, w.Body.Bytes())
			if env.Status != "failed" || env.Error == nil || env.Error.Code != subsonic.ErrForbidden {
				t.Fatalf("expected ErrForbidden, got %+v", env)
			}
		})
	}

	// Same-origin proxy-auth state-changing request MUST be allowed.
	wSameOrigin := sendProxy(http.MethodGet, "http://localhost/rest/onzoku/apiKey?action=create&name=ok&f=json", map[string]string{
		"Sec-Fetch-Site": "same-origin",
		"Origin":         "http://localhost",
	})
	if wSameOrigin.Code == http.StatusForbidden {
		t.Fatalf("same-origin proxy-auth request unexpectedly forbidden: %s", wSameOrigin.Body.String())
	}
	if env := decodeSubsonic(t, wSameOrigin.Body.Bytes()); env.Status != "ok" {
		t.Fatalf("same-origin proxy-auth create apiKey failed: %+v", env)
	}

	// Read-only proxy-auth requests with Sec-Fetch-Site: cross-site MUST still work.
	wReadOnly := sendProxy(http.MethodGet, "http://localhost/rest/ping.view?f=json", map[string]string{
		"Sec-Fetch-Site": "cross-site",
	})
	if wReadOnly.Code != http.StatusOK {
		t.Fatalf("read-only ping status = %d, want 200", wReadOnly.Code)
	}
	if env := decodeSubsonic(t, wReadOnly.Body.Bytes()); env.Status != "ok" {
		t.Fatalf("read-only ping failed: %+v", env)
	}

	// Explicit apiKey clients (e.g. Kikite / Subsonic clients) MUST NOT be blocked by proxy CSRF rules.
	reqAPI := httptest.NewRequest(http.MethodGet, "http://localhost/rest/onzoku/apiKey?"+testQS+"&apiKey="+adminKey+"&action=create&name=cli", nil)
	reqAPI.Header.Set("Sec-Fetch-Site", "cross-site")
	reqAPI.Header.Set("Origin", "https://app.example")
	wAPI := httptest.NewRecorder()
	srv.Router().ServeHTTP(wAPI, reqAPI)
	if wAPI.Code == http.StatusForbidden {
		t.Fatalf("explicit apiKey request unexpectedly blocked by proxy CSRF: %s", wAPI.Body.String())
	}
	if env := decodeSubsonic(t, wAPI.Body.Bytes()); env.Status != "ok" {
		t.Fatalf("explicit apiKey create apiKey failed: %+v", env)
	}
}

func TestUniqueUploadPathPropagatesNonENOENTError(t *testing.T) {
	dir := t.TempDir()
	// Create a regular file and pass it as the parent directory so os.Stat returns ENOTDIR.
	fileAsDir := filepath.Join(dir, "not-a-directory")
	if err := os.WriteFile(fileAsDir, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	done := make(chan error, 1)
	go func() {
		_, err := uniqueUploadPath(fileAsDir, "song.flac")
		done <- err
	}()

	select {
	case err := <-done:
		if err == nil {
			t.Fatal("expected non-nil error when parent is a regular file (ENOTDIR), got nil")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("uniqueUploadPath hung on non-ENOENT os.Stat error")
	}
}

func TestSharePasswordCoverArtCacheControl(t *testing.T) {
	srv := newTestServer(t)
	ctx := context.Background()
	userID, _, libID := seedLibraryUser(t, srv, "share-cover-user", true)

	coverDir := t.TempDir()
	coverPath := filepath.Join(coverDir, "cover.png")
	img := image.NewRGBA(image.Rect(0, 0, 4, 4))
	img.Set(0, 0, color.RGBA{R: 255, A: 255})
	var pngBuf bytes.Buffer
	if err := png.Encode(&pngBuf, img); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(coverPath, pngBuf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}

	now := time.Now()
	trackID := "tr-share-cover-1"
	trackPath := filepath.Join(coverDir, "01.flac")
	if err := os.WriteFile(trackPath, []byte("fake-audio"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := srv.store.Tracks.CreateTrack(ctx, &db.TrackModel{
		ID:           trackID,
		LibraryID:    sql.NullInt64{Int64: int64(libID), Valid: true},
		FolderID:     coverDir,
		Path:         trackPath,
		Title:        "Track 1",
		Duration:     120,
		EmbedArtPath: coverPath,
		Lyrics:       []byte("[]"),
	}); err != nil {
		t.Fatalf("create track: %v", err)
	}

	pwHash, err := hashSharePasswordBcrypt("secret123")
	if err != nil {
		t.Fatal(err)
	}

	future := now.Add(24 * time.Hour)
	if err := srv.store.Interactions.CreateShare(ctx, userID, "share-pw-1", "Protected", pwHash, &future, []string{trackID}); err != nil {
		t.Fatalf("create password share: %v", err)
	}
	if err := srv.store.Interactions.CreateShare(ctx, userID, "share-pub-1", "Public", "", &future, []string{trackID}); err != nil {
		t.Fatalf("create public share: %v", err)
	}

	// Password-protected share cover art MUST have Cache-Control: private, no-store (both miss and cache hit).
	for attempt := 1; attempt <= 2; attempt++ {
		req := httptest.NewRequest(http.MethodGet, "http://localhost/rest/publicCover.view?share=share-pw-1&id=mf-"+trackID+"&pass=secret123", nil)
		w := httptest.NewRecorder()
		srv.Router().ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("attempt %d: password share cover status = %d, want 200; body=%s", attempt, w.Code, w.Body.String())
		}
		if cc := w.Header().Get("Cache-Control"); cc != "private, no-store" {
			t.Fatalf("attempt %d: password share Cache-Control = %q, want %q", attempt, cc, "private, no-store")
		}
	}

	// Unprotected share cover art continues to use public caching.
	reqPub := httptest.NewRequest(http.MethodGet, "http://localhost/rest/publicCover.view?share=share-pub-1&id=mf-"+trackID, nil)
	wPub := httptest.NewRecorder()
	srv.Router().ServeHTTP(wPub, reqPub)
	if wPub.Code != http.StatusOK {
		t.Fatalf("public share cover status = %d, want 200", wPub.Code)
	}
	if cc := wPub.Header().Get("Cache-Control"); cc != "public, max-age=86400" {
		t.Fatalf("public share Cache-Control = %q, want %q", cc, "public, max-age=86400")
	}
}

func TestAuthRateLimiterAndSharePassRateLimiterCapsAndThrottle(t *testing.T) {
	now := time.Now()

	// 1. authRateLimiter hard cap + throttled cleanup.
	al := &authRateLimiter{
		entries:    make(map[authFailKey]authFailEntry),
		maxEntries: 256,
	}
	for i := 0; i < 600; i++ {
		al.recordFailure(authFailKey{ip: "192.0.2." + strconv.Itoa(i)}, now)
		if len(al.entries) > 256 {
			t.Fatalf("authRateLimiter exceeded cap: len=%d > 256", len(al.entries))
		}
	}
	// Verify cleanup is throttled within authRateLimiterCleanupInterval.
	al.lastCleanup = now
	prevCleanup := al.lastCleanup
	al.recordFailure(authFailKey{ip: "198.51.100.1"}, now.Add(time.Second))
	if !al.lastCleanup.Equal(prevCleanup) {
		t.Fatal("authRateLimiter ran cleanup within throttle interval")
	}

	// 2. sharePassRateLimiter hard cap + throttled cleanup.
	sl := newSharePassRateLimiter(sharePassMaxFailures, sharePassWindow)
	sl.maxEntries = 256
	for i := 0; i < 600; i++ {
		sl.recordFailure("192.0.2."+strconv.Itoa(i)+"|share1", now)
		if len(sl.entries) > 256 {
			t.Fatalf("sharePassRateLimiter exceeded cap: len=%d > 256", len(sl.entries))
		}
	}
	sl.lastCleanup = now
	prevShareCleanup := sl.lastCleanup
	sl.allow("198.51.100.1|share1", now.Add(time.Second))
	if !sl.lastCleanup.Equal(prevShareCleanup) {
		t.Fatal("sharePassRateLimiter ran cleanup within throttle interval")
	}
}
