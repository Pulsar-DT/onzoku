package server

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/binary"
	"hash/crc32"
	"image"
	"image/color"
	"image/png"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rapidfuge/onzoku/internal/db"
	"github.com/rapidfuge/onzoku/internal/podcast"
	"github.com/rapidfuge/onzoku/internal/subsonic"
	"github.com/rapidfuge/onzoku/internal/types"
)

func TestP1MaxBytesReaderRejectsOversizedMultipartBeforeAuth(t *testing.T) {
	srv := newTestServer(t)

	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, err := mw.CreateFormField("blob")
	if err != nil {
		t.Fatal(err)
	}
	// Exceed the 1 MiB limit for standard /rest/* endpoints.
	if _, err := fw.Write(bytes.Repeat([]byte("A"), (1<<20)+65536)); err != nil {
		t.Fatal(err)
	}
	_ = mw.Close()

	// Intentionally omit auth credentials to prove MaxBytesReader triggers before auth.
	req := httptest.NewRequest(http.MethodPost, "http://localhost/rest/ping.view?f=json&v=1.16.1&c=test", &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	rec := httptest.NewRecorder()
	srv.Router().ServeHTTP(rec, req)

	env := decodeSubsonic(t, rec.Body.Bytes())
	if env.Status != "failed" || env.Error == nil {
		t.Fatalf("expected failed subsonic response, got %+v", env)
	}
	if env.Error.Code != subsonic.ErrGeneric {
		t.Fatalf("error code = %d, want %d (ErrGeneric from MaxBytesReader before auth)", env.Error.Code, subsonic.ErrGeneric)
	}
	if !strings.Contains(strings.ToLower(env.Error.Message), "too large") {
		t.Fatalf("error message = %q, want body-too-large message", env.Error.Message)
	}
}

func TestP1StatusWriterUnwrap(t *testing.T) {
	rec := httptest.NewRecorder()
	sw := &statusWriter{ResponseWriter: rec}

	if got := sw.Unwrap(); got != rec {
		t.Fatalf("statusWriter.Unwrap() = %v, want %v", got, rec)
	}

	rc := http.NewResponseController(sw)
	if err := rc.Flush(); err != nil {
		t.Fatalf("ResponseController.Flush via statusWriter.Unwrap failed: %v", err)
	}
	if !rec.Flushed {
		t.Fatal("expected underlying ResponseRecorder to be flushed")
	}
}

func TestP1ProxyRadioStreamBlocksXSSAndSetsCSP(t *testing.T) {
	prev := allowPrivateURLs
	allowPrivateURLs = true
	t.Cleanup(func() { allowPrivateURLs = prev })

	srv := newTestServer(t)
	ctx := context.Background()

	cases := []struct {
		name        string
		upstreamCT  string
		wantCT      string
		upstreamPay string
	}{
		{
			name:        "text/html downgraded to octet-stream",
			upstreamCT:  "text/html; charset=utf-8",
			wantCT:      "application/octet-stream",
			upstreamPay: "<script>alert(1)</script>",
		},
		{
			name:        "audio/mpeg preserved",
			upstreamCT:  "audio/mpeg; charset=binary",
			wantCT:      "audio/mpeg",
			upstreamPay: "ID3-fake-audio",
		},
		{
			name:        "application/ogg preserved",
			upstreamCT:  "application/ogg",
			wantCT:      "application/ogg",
			upstreamPay: "OggS-fake",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", tc.upstreamCT)
				_, _ = w.Write([]byte(tc.upstreamPay))
			}))
			defer up.Close()

			stationID := subsonic.GenerateID()
			if err := srv.store.Extras.CreateRadio(ctx, stationID, tc.name, up.URL, "", ""); err != nil {
				t.Fatalf("CreateRadio: %v", err)
			}

			req := httptest.NewRequest(http.MethodGet, "http://localhost/rest/stream.view?"+testQS+"&apiKey=alice-key-1&id="+stationID, nil)
			rec := httptest.NewRecorder()
			srv.Router().ServeHTTP(rec, req)

			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200 (body=%q)", rec.Code, rec.Body.String())
			}
			if got := rec.Header().Get("Content-Type"); got != tc.wantCT {
				t.Errorf("Content-Type = %q, want %q", got, tc.wantCT)
			}
			if got := rec.Header().Get("Content-Security-Policy"); got != "sandbox" {
				t.Errorf("Content-Security-Policy = %q, want %q", got, "sandbox")
			}
			if rec.Body.String() != tc.upstreamPay {
				t.Errorf("body = %q, want %q", rec.Body.String(), tc.upstreamPay)
			}
		})
	}
}

func TestP1SSRFBlocksLoopbackAndPrivateIPs(t *testing.T) {
	prev := allowPrivateURLs
	allowPrivateURLs = false
	t.Cleanup(func() { allowPrivateURLs = prev })

	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "audio/mpeg")
		_, _ = w.Write([]byte("should-not-reach"))
	}))
	defer up.Close()

	srv := newTestServer(t)
	ctx := context.Background()

	// Radio stream proxy must reject loopback URL.
	stationID := subsonic.GenerateID()
	if err := srv.store.Extras.CreateRadio(ctx, stationID, "ssrf-radio", up.URL, "", ""); err != nil {
		t.Fatalf("CreateRadio: %v", err)
	}
	req := httptest.NewRequest(http.MethodGet, "http://localhost/rest/stream.view?"+testQS+"&apiKey=alice-key-1&id="+stationID, nil)
	rec := httptest.NewRecorder()
	srv.Router().ServeHTTP(rec, req)
	env := decodeSubsonic(t, rec.Body.Bytes())
	if env.Status != "failed" {
		t.Fatalf("expected SSRF radio stream to fail, got %+v", env)
	}

	// Radio cover fetch must reject loopback URL.
	if _, err := srv.fetchRadioCover(ctx, "ir-ssrf", up.URL); err == nil {
		t.Fatal("expected fetchRadioCover to reject loopback URL")
	}

	// Podcast Fetch must reject loopback URL by default.
	if _, err := podcast.Fetch(ctx, up.URL); err == nil {
		t.Fatal("expected podcast.Fetch to reject loopback URL")
	}

	// Verify radioHTTPClient ResponseHeaderTimeout is 15s.
	tr, ok := getRadioHTTPClient().Transport.(*http.Transport)
	if !ok || tr.ResponseHeaderTimeout != 15*time.Second {
		t.Fatalf("radioHTTPClient ResponseHeaderTimeout = %v, want 15s", tr.ResponseHeaderTimeout)
	}
}

func fakePNGHeader(width, height uint32) []byte {
	var buf bytes.Buffer
	// PNG signature
	buf.Write([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'})
	// IHDR chunk length (13)
	_ = binary.Write(&buf, binary.BigEndian, uint32(13))
	var ihdr bytes.Buffer
	ihdr.WriteString("IHDR")
	_ = binary.Write(&ihdr, binary.BigEndian, width)
	_ = binary.Write(&ihdr, binary.BigEndian, height)
	ihdr.Write([]byte{8, 2, 0, 0, 0}) // 8-bit RGB
	buf.Write(ihdr.Bytes())
	_ = binary.Write(&buf, binary.BigEndian, crc32.ChecksumIEEE(ihdr.Bytes()))
	return buf.Bytes()
}

func TestP1CoverDecodeConfigBoundsAndCacheControl(t *testing.T) {
	// Huge dimensions (9000x9000) must be rejected by DecodeConfig bounds check.
	bomb := fakePNGHeader(9000, 9000)
	if isSafeCoverDimensions(bomb) {
		t.Fatal("expected 9000x9000 image to fail isSafeCoverDimensions")
	}
	// Exceeds 64M pixels even if each side <= 8192 (8192*8192 = 67,108,864 > 64,000,000).
	tooManyPixels := fakePNGHeader(8192, 8192)
	if isSafeCoverDimensions(tooManyPixels) {
		t.Fatal("expected 8192x8192 (>64M pixels) image to fail isSafeCoverDimensions")
	}

	// Small valid PNG must pass.
	img := image.NewRGBA(image.Rect(0, 0, 32, 32))
	img.Set(0, 0, color.RGBA{R: 255, A: 255})
	var pngBuf bytes.Buffer
	if err := png.Encode(&pngBuf, img); err != nil {
		t.Fatal(err)
	}
	if !isSafeCoverDimensions(pngBuf.Bytes()) {
		t.Fatal("expected 32x32 PNG to pass isSafeCoverDimensions")
	}

	// Verify getCoverArt sets Cache-Control: public, max-age=86400.
	srv := newTestServer(t)
	ctx := context.Background()
	coverPath := filepath.Join(t.TempDir(), "radio.png")
	if err := os.WriteFile(coverPath, pngBuf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	rid := subsonic.GenerateID()
	if err := srv.store.Extras.CreateRadio(ctx, rid, "cover-radio", "https://example.com/stream", "", coverPath); err != nil {
		t.Fatalf("CreateRadio: %v", err)
	}
	req := httptest.NewRequest(http.MethodGet, "http://localhost/rest/getCoverArt.view?"+testQS+"&apiKey=alice-key-1&id=ir-"+rid, nil)
	rec := httptest.NewRecorder()
	srv.Router().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("getCoverArt status = %d, want 200", rec.Code)
	}
	if got := rec.Header().Get("Cache-Control"); got != "public, max-age=86400" {
		t.Fatalf("Cache-Control = %q, want %q", got, "public, max-age=86400")
	}
}

func TestP1UploadAcceptsTarGz(t *testing.T) {
	srv := newTestServer(t)
	adminID, adminKey, _ := seedLibraryUser(t, srv, "targzup", true)
	grantUploadRole(t, srv, adminID)

	dataA := readFixture(t, filepath.Join("album1", "track-a.flac"))

	var gzBuf bytes.Buffer
	gw := gzip.NewWriter(&gzBuf)
	tw := tar.NewWriter(gw)
	if err := tw.WriteHeader(&tar.Header{
		Name: "album1/track-a.flac",
		Mode: 0o644,
		Size: int64(len(dataA)),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(dataA); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gw.Close(); err != nil {
		t.Fatal(err)
	}

	res := postUpload(t, srv, adminKey, "", "release.tar.gz", gzBuf.Bytes())
	if res.Status != "ok" || res.Upload == nil || len(res.Upload.Uploads) != 1 {
		t.Fatalf("tar.gz upload = %+v, want ok with 1 upload", res)
	}
}

func TestP1ArchiveExtractDoesNotOverwriteExistingFile(t *testing.T) {
	srv := newTestServer(t)
	destDir := t.TempDir()

	// Pre-populate an existing file at album1/track-a.flac.
	existingPath := filepath.Join(destDir, "album1", "track-a.flac")
	if err := os.MkdirAll(filepath.Dir(existingPath), 0o755); err != nil {
		t.Fatal(err)
	}
	const originalContent = "original-precious-file"
	if err := os.WriteFile(existingPath, []byte(originalContent), 0o644); err != nil {
		t.Fatal(err)
	}

	// Build a zip containing the same relative path with different content.
	zipPath := filepath.Join(t.TempDir(), "dup.zip")
	var zbuf bytes.Buffer
	zw := zip.NewWriter(&zbuf)
	w, err := zw.Create("album1/track-a.flac")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = w.Write([]byte("new-uploaded-content"))
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(zipPath, zbuf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}

	audio, _, err := srv.extractArchive(zipPath, destDir, 10<<20, 50<<20)
	if err != nil {
		t.Fatalf("extractArchive: %v", err)
	}
	if len(audio) != 1 {
		t.Fatalf("extracted audio count = %d, want 1", len(audio))
	}
	if audio[0] == existingPath {
		t.Fatalf("extractArchive returned existing path %q instead of unique path", existingPath)
	}

	gotOrig, err := os.ReadFile(existingPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(gotOrig) != originalContent {
		t.Fatalf("existing file was overwritten: got %q, want %q", string(gotOrig), originalContent)
	}
	gotNew, err := os.ReadFile(audio[0])
	if err != nil {
		t.Fatal(err)
	}
	if string(gotNew) != "new-uploaded-content" {
		t.Fatalf("extracted file content = %q, want %q", string(gotNew), "new-uploaded-content")
	}
}

func TestP1ArchiveGzipBombRejected(t *testing.T) {
	srv := newTestServer(t)

	// Build a .tar.gz whose uncompressed tar stream is ~512 KiB, then extract with maxTotal = 64 KiB.
	var gzBuf bytes.Buffer
	gw := gzip.NewWriter(&gzBuf)
	tw := tar.NewWriter(gw)
	payload := bytes.Repeat([]byte{0}, 512<<10)
	if err := tw.WriteHeader(&tar.Header{
		Name: "bomb.flac",
		Mode: 0o644,
		Size: int64(len(payload)),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(payload); err != nil {
		t.Fatal(err)
	}
	_ = tw.Close()
	_ = gw.Close()

	archPath := filepath.Join(t.TempDir(), "bomb.tar.gz")
	if err := os.WriteFile(archPath, gzBuf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}

	_, _, err := srv.extractArchive(archPath, t.TempDir(), 1<<20, 64<<10)
	if err == nil {
		t.Fatal("expected gzip bomb to fail extraction")
	}
	if !strings.Contains(err.Error(), "ONZOKU_UPLOAD_MAX_UNPACKED_MB") {
		t.Fatalf("err = %v, want ONZOKU_UPLOAD_MAX_UNPACKED_MB error", err)
	}
}

func TestP1NonAdminCannotUploadToSharedLibrarySubfolder(t *testing.T) {
	srv := newTestServer(t)
	ctx := context.Background()

	sharedRoot := t.TempDir()
	sharedSub := filepath.Join(sharedRoot, "Artist", "Album")
	if err := os.MkdirAll(sharedSub, 0o755); err != nil {
		t.Fatal(err)
	}
	libID, err := srv.store.Scanner.UpsertLibrary(ctx, "SharedMusic", sharedRoot)
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.store.Scanner.UpsertFolder(ctx, sharedSub, libID, sharedRoot, "Album"); err != nil {
		t.Fatal(err)
	}

	userID, _, _ := seedLibraryUser(t, srv, "regularup", false)
	grantUploadRole(t, srv, userID)
	if err := srv.store.Users.GrantLibraryAccess(ctx, userID, libID); err != nil {
		t.Fatal(err)
	}
	uModel, err := srv.store.Users.GetUser(ctx, userID)
	if err != nil {
		t.Fatal(err)
	}
	folders, err := srv.store.Users.GetUserLibraryAccess(ctx, userID)
	if err != nil {
		t.Fatal(err)
	}
	userAPI := uModel.ToAPI(folders, true)

	// Non-admin targeting a shared library's subfolder must be denied.
	if _, _, err := srv.resolveUploadFolder(ctx, &userAPI, sharedSub); err == nil {
		t.Fatalf("expected non-admin upload to shared subfolder %q to be rejected", sharedSub)
	}

	// Non-admin targeting shared library ID gets redirected into their own per-user subfolder.
	gotPath, gotLib, err := srv.resolveUploadFolder(ctx, &userAPI, strconv.Itoa(libID))
	if err != nil {
		t.Fatalf("resolveUploadFolder(shared libID): %v", err)
	}
	wantSub := filepath.Join(sharedRoot, srv.config.UploadFolder, userAPI.Username)
	if gotLib != libID || gotPath != wantSub {
		t.Fatalf("got (%q, %d), want (%q, %d)", gotPath, gotLib, wantSub, libID)
	}

	// Verify non-admin cannot target another user's owned library.
	otherUserID, _, _ := seedLibraryUser(t, srv, "otherowner", false)
	otherLibPath := t.TempDir()
	otherLibID, err := srv.store.Scanner.UpsertLibraryOwned(ctx, "otherowner's uploads", otherLibPath, otherUserID)
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.store.Users.GrantLibraryAccess(ctx, userID, otherLibID); err != nil {
		t.Fatal(err)
	}
	folders, _ = srv.store.Users.GetUserLibraryAccess(ctx, userID)
	userAPI = uModel.ToAPI(folders, true)
	if _, _, err := srv.resolveUploadFolder(ctx, &userAPI, strconv.Itoa(otherLibID)); err == nil {
		t.Fatal("expected non-admin upload to another user's library to be rejected")
	}
	_ = db.LibraryModel{}
	_ = types.User{}
}
