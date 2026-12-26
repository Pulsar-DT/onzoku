package server

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pulsar-dt/onzoku/internal/subsonic"
)

func fetchCoverArtWithHeaders(t *testing.T, srv *Server, method, apiKey, id, size string, headers map[string]string) *httptest.ResponseRecorder {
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
	req, err := http.NewRequest(method, "http://localhost/rest/getCoverArt.view?"+q.Encode(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	srv.Router().ServeHTTP(w, req)
	return w
}

func TestCoverArtETagAndIfNoneMatch304(t *testing.T) {
	srv := newTestServer(t)
	_, apiKey, libID := seedPlaylistUser(t, srv, "etaguser", false)

	artDir := t.TempDir()
	artPath := filepath.Join(artDir, "cover.jpg")
	red := color.RGBA{R: 220, G: 40, B: 40, A: 255}
	blue := color.RGBA{R: 40, G: 60, B: 220, A: 255}
	if err := os.WriteFile(artPath, makeSolidJPEG(t, 400, 400, red), 0o644); err != nil {
		t.Fatal(err)
	}
	albumID, trackID := seedAlbumWithCover(t, srv, libID, "ETagAlbum", artPath)

	// 1. First GET returns 200 OK with ETag, Cache-Control, and X-Cache: MISS.
	w1 := fetchCoverArtWithHeaders(t, srv, http.MethodGet, apiKey, "al-"+albumID, "200", nil)
	if w1.Code != http.StatusOK {
		t.Fatalf("first GET status = %d, want 200", w1.Code)
	}
	etag1 := w1.Header().Get("ETag")
	if etag1 == "" {
		t.Fatalf("expected non-empty ETag header")
	}
	if got := w1.Header().Get("Cache-Control"); got != coverCacheControl {
		t.Errorf("Cache-Control = %q, want %q", got, coverCacheControl)
	}
	if got := w1.Header().Get("X-Cache"); got != "MISS" {
		t.Errorf("first GET X-Cache = %q, want MISS", got)
	}

	// 2. Exact, weak, multi-tag, and wildcard If-None-Match return 304 Not Modified with empty body.
	for _, tc := range []struct {
		name   string
		method string
		inm    string
	}{
		{"exact", http.MethodGet, etag1},
		{"weak", http.MethodGet, "W/" + etag1},
		{"multi", http.MethodGet, `"deadbeef", ` + etag1 + `, "cafebabe"`},
		{"wildcard", http.MethodGet, "*"},
		{"head", http.MethodHead, etag1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := fetchCoverArtWithHeaders(t, srv, tc.method, apiKey, "al-"+albumID, "200", map[string]string{
				"If-None-Match": tc.inm,
			})
			if w.Code != http.StatusNotModified {
				t.Fatalf("status = %d, want 304", w.Code)
			}
			if w.Body.Len() != 0 {
				t.Errorf("304 body length = %d, want 0", w.Body.Len())
			}
			if got := w.Header().Get("ETag"); got != etag1 {
				t.Errorf("304 ETag = %q, want %q", got, etag1)
			}
			if got := w.Header().Get("Cache-Control"); got != coverCacheControl {
				t.Errorf("304 Cache-Control = %q, want %q", got, coverCacheControl)
			}
		})
	}

	// 3. Non-matching If-None-Match returns 200 OK with X-Cache: HIT.
	wMismatch := fetchCoverArtWithHeaders(t, srv, http.MethodGet, apiKey, "al-"+albumID, "200", map[string]string{
		"If-None-Match": `"nonmatching"`,
	})
	if wMismatch.Code != http.StatusOK || wMismatch.Body.Len() == 0 {
		t.Fatalf("mismatch status=%d len=%d, want 200 with body", wMismatch.Code, wMismatch.Body.Len())
	}
	if got := wMismatch.Header().Get("X-Cache"); got != "HIT" {
		t.Errorf("mismatch X-Cache = %q, want HIT", got)
	}

	// 4. Updating the artwork file on disk changes fingerprint and ETag; stale If-None-Match gets 200.
	newData := makeSolidJPEG(t, 420, 420, blue)
	if err := os.WriteFile(artPath, newData, 0o644); err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(2 * time.Second)
	if err := os.Chtimes(artPath, future, future); err != nil {
		t.Fatal(err)
	}

	wUpdated := fetchCoverArtWithHeaders(t, srv, http.MethodGet, apiKey, "al-"+albumID, "200", map[string]string{
		"If-None-Match": etag1,
	})
	if wUpdated.Code != http.StatusOK {
		t.Fatalf("post-update status = %d, want 200", wUpdated.Code)
	}
	etag2 := wUpdated.Header().Get("ETag")
	if etag2 == "" || etag2 == etag1 {
		t.Fatalf("post-update ETag = %q, want distinct from %q", etag2, etag1)
	}
	img, _, err := image.Decode(bytes.NewReader(wUpdated.Body.Bytes()))
	if err != nil {
		t.Fatalf("decode updated cover: %v", err)
	}
	assertPixelNear(t, img, 100, 100, blue)

	// 5. Playlist cover art also emits ETag and returns 304 on matching If-None-Match.
	plResp := callREST(t, srv, http.MethodGet, "createPlaylist.view?"+testQS+"&apiKey="+apiKey+"&name=ETagPL&songId="+trackID)
	if plResp.Status != "ok" || plResp.Playlist == nil {
		t.Fatalf("createPlaylist failed: %+v", plResp)
	}
	wPL := fetchCoverArtWithHeaders(t, srv, http.MethodGet, apiKey, "pl-"+plResp.Playlist.ID, "128", nil)
	if wPL.Code != http.StatusOK {
		t.Fatalf("playlist cover status = %d, want 200", wPL.Code)
	}
	plETag := wPL.Header().Get("ETag")
	if plETag == "" {
		t.Fatalf("playlist cover missing ETag")
	}
	wPL304 := fetchCoverArtWithHeaders(t, srv, http.MethodGet, apiKey, "pl-"+plResp.Playlist.ID, "128", map[string]string{
		"If-None-Match": plETag,
	})
	if wPL304.Code != http.StatusNotModified || wPL304.Body.Len() != 0 {
		t.Fatalf("playlist cover 304 got status=%d len=%d", wPL304.Code, wPL304.Body.Len())
	}

	// 6. getAvatar emits ETag and honors If-None-Match -> 304.
	avatarDir := filepath.Join(srv.config.DataDir, "avatars")
	if err := os.MkdirAll(avatarDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(avatarDir, "etaguser.png"), makeSolidPNG(t, 64, 64, red), 0o644); err != nil {
		t.Fatal(err)
	}
	avReq := httptest.NewRequest(http.MethodGet, "http://localhost/rest/getAvatar.view?"+testQS+"&apiKey="+apiKey+"&username=etaguser", nil)
	avW := httptest.NewRecorder()
	srv.Router().ServeHTTP(avW, avReq)
	if avW.Code != http.StatusOK {
		t.Fatalf("getAvatar status = %d, want 200", avW.Code)
	}
	avETag := avW.Header().Get("ETag")
	if avETag == "" {
		t.Fatalf("getAvatar missing ETag")
	}
	avReq304 := httptest.NewRequest(http.MethodGet, "http://localhost/rest/getAvatar.view?"+testQS+"&apiKey="+apiKey+"&username=etaguser", nil)
	avReq304.Header.Set("If-None-Match", avETag)
	avW304 := httptest.NewRecorder()
	srv.Router().ServeHTTP(avW304, avReq304)
	if avW304.Code != http.StatusNotModified || avW304.Body.Len() != 0 {
		t.Fatalf("getAvatar 304 got status=%d len=%d", avW304.Code, avW304.Body.Len())
	}
}

func TestCoverArtZeroDBCacheFastPathAndIsolation(t *testing.T) {
	srv := newTestServer(t)
	ownerID, ownerKey, libID := seedPlaylistUser(t, srv, "fastowner", false)
	_, intruderKey, _ := seedPlaylistUser(t, srv, "fastintruder", false)

	artDir := t.TempDir()
	artPath := filepath.Join(artDir, "fast.jpg")
	if err := os.WriteFile(artPath, makeSolidJPEG(t, 256, 256, color.RGBA{R: 20, G: 190, B: 90, A: 255}), 0o644); err != nil {
		t.Fatal(err)
	}
	albumID, _ := seedAlbumWithCover(t, srv, libID, "FastAlbum", artPath)

	// 1. Warm the cache (populates both s.cache.Metadata coverMeta and s.cache.Images).
	wWarm := fetchCoverArtWithHeaders(t, srv, http.MethodGet, ownerKey, "al-"+albumID, "128", nil)
	if wWarm.Code != http.StatusOK || wWarm.Header().Get("X-Cache") != "MISS" {
		t.Fatalf("warm status=%d x-cache=%q, want 200 MISS", wWarm.Code, wWarm.Header().Get("X-Cache"))
	}
	etag := wWarm.Header().Get("ETag")

	// 2. Unauthorized user without library access must NEVER get a fast-path hit.
	wIntruder := fetchCoverArtWithHeaders(t, srv, http.MethodGet, intruderKey, "al-"+albumID, "128", nil)
	if wIntruder.Header().Get("X-Cache") == "HIT" {
		t.Fatalf("unauthorized user got X-Cache: HIT")
	}
	respIntruder := decodeSubsonic(t, wIntruder.Body.Bytes())
	if respIntruder.Status != "failed" || respIntruder.Error == nil || respIntruder.Error.Code != subsonic.ErrDataNotFound {
		t.Fatalf("unauthorized user got %+v, want ErrDataNotFound", respIntruder)
	}

	// 3. Delete the album row directly in SQLite (bypassing cache invalidation).
	// A zero-DB fast-path hit still serves 200 HIT and 304 without touching the DB.
	if _, err := srv.store.DB().ExecContext(context.Background(), `DELETE FROM album WHERE id = ?`, albumID); err != nil {
		t.Fatal(err)
	}
	wFast := fetchCoverArtWithHeaders(t, srv, http.MethodGet, ownerKey, "al-"+albumID, "128", nil)
	if wFast.Code != http.StatusOK || wFast.Header().Get("X-Cache") != "HIT" {
		t.Fatalf("zero-DB fast-path status=%d x-cache=%q, want 200 HIT", wFast.Code, wFast.Header().Get("X-Cache"))
	}
	wFast304 := fetchCoverArtWithHeaders(t, srv, http.MethodGet, ownerKey, "al-"+albumID, "128", map[string]string{
		"If-None-Match": etag,
	})
	if wFast304.Code != http.StatusNotModified {
		t.Fatalf("zero-DB fast-path 304 status=%d, want 304", wFast304.Code)
	}

	// 4. Revoking library access bumps LibAccessGen and immediately bypasses the stale fast-path entry.
	if err := srv.store.Users.SetUserLibraryAccess(context.Background(), ownerID, nil); err != nil {
		t.Fatal(err)
	}
	wRevoked := fetchCoverArtWithHeaders(t, srv, http.MethodGet, ownerKey, "al-"+albumID, "128", nil)
	respRevoked := decodeSubsonic(t, wRevoked.Body.Bytes())
	if respRevoked.Status != "failed" || respRevoked.Error == nil || respRevoked.Error.Code != subsonic.ErrDataNotFound {
		t.Fatalf("after revoke got %+v, want ErrDataNotFound", respRevoked)
	}
}

func TestCoverResizeBoundedConcurrency(t *testing.T) {
	semCap := cap(getCoverResizeSem())
	if semCap < 2 || semCap > 4 {
		t.Fatalf("coverResizeSem cap = %d, want in [2, 4]", semCap)
	}

	src := makeSolidJPEG(t, 600, 600, color.RGBA{R: 120, G: 80, B: 200, A: 255})

	var inFlight atomic.Int32
	var maxInFlight atomic.Int32

	prevHook := coverResizeTestHook
	coverResizeTestHook = func() {
		cur := inFlight.Add(1)
		defer inFlight.Add(-1)
		for {
			prev := maxInFlight.Load()
			if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
				break
			}
		}
		time.Sleep(15 * time.Millisecond)
	}
	defer func() {
		coverResizeTestHook = prevHook
	}()

	workers := semCap * 4
	var wg sync.WaitGroup
	errs := make(chan error, workers)

	for i := 0; i < workers; i++ {
		wg.Add(1)
		size := 150 // <= 300px (BiLinear)
		if i%2 == 1 {
			size = 400 // > 300px (CatmullRom)
		}
		go func(target int) {
			defer wg.Done()
			out := resizeCoverImage(src, target)
			img, _, err := image.Decode(bytes.NewReader(out))
			if err != nil {
				errs <- err
				return
			}
			if img.Bounds().Dx() != target || img.Bounds().Dy() != target {
				errs <- os.ErrInvalid
			}
		}(size)
	}
	wg.Wait()
	close(errs)

	for err := range errs {
		t.Fatalf("concurrent resizeCoverImage failed: %v", err)
	}
	peak := int(maxInFlight.Load())
	if peak > semCap {
		t.Fatalf("max concurrent cover resizes = %d, exceeds semaphore cap %d", peak, semCap)
	}
	if peak < 2 {
		t.Errorf("expected parallel cover resizes (>= 2), got peak %d", peak)
	}
}
