package webclient

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
)

func TestHandlerServesSettingsDiskAssetsAndSPAFallback(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte("<html>SPA</html>"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "sqlite3.wasm"), []byte("wasm-bytes"), 0o644); err != nil {
		t.Fatal(err)
	}

	h := Handler(dir, "Studio Onzoku")

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/settings.js", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("settings.js status = %d", rec.Code)
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("settings.js Cache-Control = %q, want no-store", got)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "serverLock: true") || !strings.Contains(body, `"Studio Onzoku"`) {
		t.Fatalf("unexpected settings.js body: %q", body)
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/sqlite3.wasm", nil))
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "application/wasm" {
		t.Fatalf("wasm status=%d ct=%q", rec.Code, rec.Header().Get("Content-Type"))
	}
	if got := rec.Header().Get("Content-Length"); got != strconv.Itoa(len("wasm-bytes")) {
		t.Fatalf("wasm Content-Length = %q, want %d", got, len("wasm-bytes"))
	}
	if got := rec.Header().Get("Accept-Ranges"); got != "bytes" {
		t.Fatalf("wasm Accept-Ranges = %q, want bytes", got)
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/album/al-123", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "SPA") {
		t.Fatalf("SPA fallback failed: status=%d body=%q", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/rest/missing", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("/rest/missing status = %d, want 404", rec.Code)
	}
}

func TestCacheControlHeadersByAssetType(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{
		"index.html":                "no-cache",
		"flutter_bootstrap.js":      "no-cache",
		"flutter_service_worker.js": "no-cache",
		"version.json":              "no-cache",
		"manifest.json":             "no-cache",
		"main.dart.js":              "public, max-age=86400",
		"drift_worker.js":           "public, max-age=86400",
		"worker.mjs":                "public, max-age=86400",
		"sqlite3.wasm":              "public, max-age=86400",
		"app.a1b2c3d4.js":           "public, max-age=31536000, immutable",
		"chunk-0123456789abcdef.mjs": "public, max-age=31536000, immutable",
		"style_deadbeef.css":        "public, max-age=31536000, immutable",
	}
	for name := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("content-"+name), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	h := Handler(dir, "Onzoku")
	for name, wantCC := range files {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/"+name, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("/%s status = %d, want 200", name, rec.Code)
		}
		if got := rec.Header().Get("Cache-Control"); got != wantCC {
			t.Errorf("/%s Cache-Control = %q, want %q", name, got, wantCC)
		}
		if etag := rec.Header().Get("ETag"); etag == "" || !strings.HasPrefix(etag, `"`) || !strings.HasSuffix(etag, `"`) {
			t.Errorf("/%s invalid ETag = %q", name, etag)
		}
		if vary := rec.Header().Get("Vary"); vary != "Accept-Encoding" {
			t.Errorf("/%s Vary = %q, want Accept-Encoding", name, vary)
		}
	}
}

func TestETagConditionalGet304AndHead(t *testing.T) {
	dir := t.TempDir()
	indexBody := "<html><body>Kikite</body></html>"
	jsBody := "console.log('app');"
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte(indexBody), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "main.dart.js"), []byte(jsBody), 0o644); err != nil {
		t.Fatal(err)
	}

	h := Handler(dir, "Onzoku")

	for _, tc := range []struct {
		url      string
		wantBody string
		wantCC   string
	}{
		{"/", indexBody, "no-cache"},
		{"/album/deep-link", indexBody, "no-cache"},
		{"/main.dart.js", jsBody, "public, max-age=86400"},
	} {
		// Initial GET
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, tc.url, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s status = %d, want 200", tc.url, rec.Code)
		}
		etag := rec.Header().Get("ETag")
		if etag == "" {
			t.Fatalf("GET %s missing ETag", tc.url)
		}
		if got := rec.Header().Get("Content-Length"); got != strconv.Itoa(len(tc.wantBody)) {
			t.Fatalf("GET %s Content-Length = %q, want %d", tc.url, got, len(tc.wantBody))
		}

		// Conditional GET with matching If-None-Match -> 304
		req304 := httptest.NewRequest(http.MethodGet, tc.url, nil)
		req304.Header.Set("If-None-Match", etag)
		rec304 := httptest.NewRecorder()
		h.ServeHTTP(rec304, req304)
		if rec304.Code != http.StatusNotModified {
			t.Fatalf("GET %s If-None-Match=%s status = %d, want 304", tc.url, etag, rec304.Code)
		}
		if rec304.Body.Len() != 0 {
			t.Fatalf("GET %s 304 body len = %d, want 0", tc.url, rec304.Body.Len())
		}
		if got := rec304.Header().Get("ETag"); got != etag {
			t.Fatalf("304 ETag = %q, want %q", got, etag)
		}
		if got := rec304.Header().Get("Cache-Control"); got != tc.wantCC {
			t.Fatalf("304 Cache-Control = %q, want %q", got, tc.wantCC)
		}
		if got := rec304.Header().Get("Vary"); got != "Accept-Encoding" {
			t.Fatalf("304 Vary = %q, want Accept-Encoding", got)
		}

		// Conditional GET with non-matching If-None-Match -> 200
		reqMiss := httptest.NewRequest(http.MethodGet, tc.url, nil)
		reqMiss.Header.Set("If-None-Match", `"stale-etag"`)
		recMiss := httptest.NewRecorder()
		h.ServeHTTP(recMiss, reqMiss)
		if recMiss.Code != http.StatusOK || recMiss.Body.String() != tc.wantBody {
			t.Fatalf("GET %s mismatched ETag status=%d body=%q", tc.url, recMiss.Code, recMiss.Body.String())
		}

		// HEAD request returns Content-Length and empty body
		recHead := httptest.NewRecorder()
		h.ServeHTTP(recHead, httptest.NewRequest(http.MethodHead, tc.url, nil))
		if recHead.Code != http.StatusOK {
			t.Fatalf("HEAD %s status = %d, want 200", tc.url, recHead.Code)
		}
		if recHead.Body.Len() != 0 {
			t.Fatalf("HEAD %s body len = %d, want 0", tc.url, recHead.Body.Len())
		}
		if got := recHead.Header().Get("Content-Length"); got != strconv.Itoa(len(tc.wantBody)) {
			t.Fatalf("HEAD %s Content-Length = %q, want %d", tc.url, got, len(tc.wantBody))
		}
	}
}

func TestPrecompressedSidecarNegotiationAndDistinctETags(t *testing.T) {
	dir := t.TempDir()
	rawWasm := []byte("uncompressed-wasm-payload-0123456789")
	brWasm := []byte("br-wasm")
	gzWasm := []byte("gz-wasm-bytes")
	rawIndex := []byte("<html>SPA</html>")
	brIndex := []byte("br-index")
	rawJS := []byte("console.log('only-gz');")
	gzJS := []byte("gz-js")

	for name, data := range map[string][]byte{
		"index.html":      rawIndex,
		"index.html.br":   brIndex,
		"sqlite3.wasm":    rawWasm,
		"sqlite3.wasm.br": brWasm,
		"sqlite3.wasm.gz": gzWasm,
		"onlygz.js":       rawJS,
		"onlygz.js.gz":    gzJS,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	h := Handler(dir, "Onzoku")

	// 1. Both br and gzip accepted -> prefers br
	reqBr := httptest.NewRequest(http.MethodGet, "/sqlite3.wasm", nil)
	reqBr.Header.Set("Accept-Encoding", "gzip, deflate, br")
	recBr := httptest.NewRecorder()
	h.ServeHTTP(recBr, reqBr)
	if recBr.Code != http.StatusOK {
		t.Fatalf("br status = %d, want 200", recBr.Code)
	}
	if got := recBr.Header().Get("Content-Encoding"); got != "br" {
		t.Fatalf("Content-Encoding = %q, want br", got)
	}
	if got := recBr.Header().Get("Content-Type"); got != "application/wasm" {
		t.Fatalf("Content-Type = %q, want application/wasm", got)
	}
	if got := recBr.Header().Get("Vary"); got != "Accept-Encoding" {
		t.Fatalf("Vary = %q, want Accept-Encoding", got)
	}
	if got := recBr.Header().Get("Content-Length"); got != strconv.Itoa(len(brWasm)) {
		t.Fatalf("Content-Length = %q, want %d", got, len(brWasm))
	}
	if recBr.Body.String() != string(brWasm) {
		t.Fatalf("body = %q, want %q", recBr.Body.String(), string(brWasm))
	}
	etagBr := recBr.Header().Get("ETag")
	if !strings.HasSuffix(etagBr, `-br"`) {
		t.Fatalf("br ETag = %q, want -br suffix", etagBr)
	}

	// 2. Only gzip accepted -> serves .gz
	reqGz := httptest.NewRequest(http.MethodGet, "/sqlite3.wasm", nil)
	reqGz.Header.Set("Accept-Encoding", "gzip, deflate")
	recGz := httptest.NewRecorder()
	h.ServeHTTP(recGz, reqGz)
	if recGz.Code != http.StatusOK {
		t.Fatalf("gz status = %d, want 200", recGz.Code)
	}
	if got := recGz.Header().Get("Content-Encoding"); got != "gzip" {
		t.Fatalf("Content-Encoding = %q, want gzip", got)
	}
	if got := recGz.Header().Get("Content-Type"); got != "application/wasm" {
		t.Fatalf("Content-Type = %q, want application/wasm", got)
	}
	if got := recGz.Header().Get("Content-Length"); got != strconv.Itoa(len(gzWasm)) {
		t.Fatalf("Content-Length = %q, want %d", got, len(gzWasm))
	}
	if recGz.Body.String() != string(gzWasm) {
		t.Fatalf("body = %q, want %q", recGz.Body.String(), string(gzWasm))
	}
	etagGz := recGz.Header().Get("ETag")
	if !strings.HasSuffix(etagGz, `-gz"`) {
		t.Fatalf("gz ETag = %q, want -gz suffix", etagGz)
	}

	// 3. No Accept-Encoding -> serves uncompressed
	recRaw := httptest.NewRecorder()
	h.ServeHTTP(recRaw, httptest.NewRequest(http.MethodGet, "/sqlite3.wasm", nil))
	if recRaw.Code != http.StatusOK {
		t.Fatalf("raw status = %d, want 200", recRaw.Code)
	}
	if got := recRaw.Header().Get("Content-Encoding"); got != "" {
		t.Fatalf("raw Content-Encoding = %q, want empty", got)
	}
	if got := recRaw.Header().Get("Vary"); got != "Accept-Encoding" {
		t.Fatalf("raw Vary = %q, want Accept-Encoding", got)
	}
	if recRaw.Body.String() != string(rawWasm) {
		t.Fatalf("raw body = %q, want %q", recRaw.Body.String(), string(rawWasm))
	}
	etagRaw := recRaw.Header().Get("ETag")
	if etagRaw == etagBr || etagRaw == etagGz || etagBr == etagGz {
		t.Fatalf("ETags must be distinct across encodings: raw=%q br=%q gz=%q", etagRaw, etagBr, etagGz)
	}

	// 4. Cross-encoding If-None-Match does NOT collide (br ETag on gzip request -> 200)
	reqCross := httptest.NewRequest(http.MethodGet, "/sqlite3.wasm", nil)
	reqCross.Header.Set("Accept-Encoding", "gzip")
	reqCross.Header.Set("If-None-Match", etagBr)
	recCross := httptest.NewRecorder()
	h.ServeHTTP(recCross, reqCross)
	if recCross.Code != http.StatusOK {
		t.Fatalf("cross-encoding If-None-Match status = %d, want 200", recCross.Code)
	}

	// Same-encoding If-None-Match -> 304
	reqSame := httptest.NewRequest(http.MethodGet, "/sqlite3.wasm", nil)
	reqSame.Header.Set("Accept-Encoding", "br")
	reqSame.Header.Set("If-None-Match", etagBr)
	recSame := httptest.NewRecorder()
	h.ServeHTTP(recSame, reqSame)
	if recSame.Code != http.StatusNotModified {
		t.Fatalf("same-encoding br If-None-Match status = %d, want 304", recSame.Code)
	}

	// 5. Quality values: br;q=0 disables brotli, gzip;q=0.9 > br;q=0.5 prefers gzip
	for _, ae := range []string{"br;q=0, gzip;q=1", "br;q=0.5, gzip;q=0.9"} {
		reqQ := httptest.NewRequest(http.MethodGet, "/sqlite3.wasm", nil)
		reqQ.Header.Set("Accept-Encoding", ae)
		recQ := httptest.NewRecorder()
		h.ServeHTTP(recQ, reqQ)
		if got := recQ.Header().Get("Content-Encoding"); got != "gzip" {
			t.Errorf("Accept-Encoding=%q Content-Encoding = %q, want gzip", ae, got)
		}
	}

	// 6. Client accepts only br, but only .gz exists -> serves uncompressed
	reqOnlyBr := httptest.NewRequest(http.MethodGet, "/onlygz.js", nil)
	reqOnlyBr.Header.Set("Accept-Encoding", "br")
	recOnlyBr := httptest.NewRecorder()
	h.ServeHTTP(recOnlyBr, reqOnlyBr)
	if recOnlyBr.Code != http.StatusOK || recOnlyBr.Header().Get("Content-Encoding") != "" {
		t.Fatalf("onlygz with br: status=%d ce=%q", recOnlyBr.Code, recOnlyBr.Header().Get("Content-Encoding"))
	}
	if recOnlyBr.Body.String() != string(rawJS) {
		t.Fatalf("onlygz body = %q, want %q", recOnlyBr.Body.String(), string(rawJS))
	}

	// 7. SPA fallback also uses precompressed index.html.br with text/html Content-Type
	reqSPA := httptest.NewRequest(http.MethodGet, "/playlist/pl-42", nil)
	reqSPA.Header.Set("Accept-Encoding", "br")
	recSPA := httptest.NewRecorder()
	h.ServeHTTP(recSPA, reqSPA)
	if recSPA.Code != http.StatusOK {
		t.Fatalf("SPA br status = %d, want 200", recSPA.Code)
	}
	if got := recSPA.Header().Get("Content-Encoding"); got != "br" {
		t.Fatalf("SPA Content-Encoding = %q, want br", got)
	}
	if got := recSPA.Header().Get("Content-Type"); got != "text/html; charset=utf-8" {
		t.Fatalf("SPA Content-Type = %q, want text/html; charset=utf-8", got)
	}
	if recSPA.Body.String() != string(brIndex) {
		t.Fatalf("SPA body = %q, want %q", recSPA.Body.String(), string(brIndex))
	}
}

func TestEmbeddedFSCachesETagAndServesPrecompressed(t *testing.T) {
	orig := embeddedFS
	embeddedFS = fstest.MapFS{
		"index.html":        &fstest.MapFile{Data: []byte("<html>embedded</html>")},
		"app.a1b2c3d4.js":   &fstest.MapFile{Data: []byte("console.log('raw');")},
		"app.a1b2c3d4.js.br": &fstest.MapFile{Data: []byte("br-embedded-js")},
	}
	t.Cleanup(func() {
		embeddedFS = orig
		embeddedETagCache.Range(func(k, _ any) bool {
			embeddedETagCache.Delete(k)
			return true
		})
	})

	h := Handler("", "Onzoku")

	req := httptest.NewRequest(http.MethodGet, "/app.a1b2c3d4.js", nil)
	req.Header.Set("Accept-Encoding", "br")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("embedded br status = %d, want 200", rec.Code)
	}
	if got := rec.Header().Get("Content-Encoding"); got != "br" {
		t.Fatalf("embedded Content-Encoding = %q, want br", got)
	}
	if got := rec.Header().Get("Cache-Control"); got != "public, max-age=31536000, immutable" {
		t.Fatalf("embedded Cache-Control = %q", got)
	}
	etag := rec.Header().Get("ETag")
	if !strings.HasSuffix(etag, `-br"`) {
		t.Fatalf("embedded ETag = %q, want -br suffix", etag)
	}
	if _, ok := embeddedETagCache.Load("app.a1b2c3d4.js.br"); !ok {
		t.Fatalf("expected embeddedETagCache to cache app.a1b2c3d4.js.br")
	}

	// Second request with If-None-Match hits cached ETag and returns 304
	req2 := httptest.NewRequest(http.MethodGet, "/app.a1b2c3d4.js", nil)
	req2.Header.Set("Accept-Encoding", "br")
	req2.Header.Set("If-None-Match", etag)
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusNotModified {
		t.Fatalf("embedded 304 status = %d, want 304", rec2.Code)
	}
}

func TestHandlerFallbackStatusWhenUnbundled(t *testing.T) {
	rec := httptest.NewRecorder()
	serveFallbackStatus(rec, httptest.NewRequest(http.MethodGet, "/", nil), "Onzoku")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "/rest/*") {
		t.Fatalf("fallback status=%d body=%q", rec.Code, rec.Body.String())
	}
}

func TestHasWebUI(t *testing.T) {
	emptyDir := t.TempDir()
	if HasWebUI(emptyDir) {
		t.Fatalf("HasWebUI(emptyDir) = true, want false")
	}
	if err := os.WriteFile(filepath.Join(emptyDir, "index.html"), []byte("<html>ok</html>"), 0o644); err != nil {
		t.Fatal(err)
	}
	if !HasWebUI(emptyDir) {
		t.Fatalf("HasWebUI(dirWithIndex) = false, want true")
	}
}
