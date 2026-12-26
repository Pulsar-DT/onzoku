package integrations

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func makeTestArtPNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	img.Set(0, 0, color.RGBA{R: 0x11, G: 0x22, B: 0x33, A: 0xff})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("png.Encode: %v", err)
	}
	return buf.Bytes()
}

func TestDownloadArtFileSSRFProtection(t *testing.T) {
	pngBytes := makeTestArtPNG(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(pngBytes)
	}))
	defer srv.Close()

	// Default SSRF-hardened client must block loopback / private / link-local / non-http URLs.
	client := newSSRFProtectedImageClient(imageHTTPTimeout)
	tr, ok := client.Transport.(*http.Transport)
	if !ok || tr.Proxy != nil {
		t.Fatalf("expected SSRF-hardened image client to disable Proxy, got %#v", client.Transport)
	}

	dir := t.TempDir()
	for _, blocked := range []string{
		srv.URL + "/art.png",
		"http://localhost:8080/art.png",
		"http://169.254.169.254/latest/meta-data/",
		"file:///etc/passwd",
		"http://user:pass@example.com/art.png",
	} {
		if _, err := downloadArtFile(context.Background(), client, dir, "ar-blocked", blocked); err == nil {
			t.Fatalf("expected downloadArtFile to block %q, but it succeeded", blocked)
		}
	}

	// Explicitly injected test client (e.g. httptest.Server.Client()) still works.
	saved, err := downloadArtFile(context.Background(), srv.Client(), dir, "ar-ok", srv.URL+"/art.png")
	if err != nil {
		t.Fatalf("downloadArtFile with injected test client failed: %v", err)
	}
	got, err := os.ReadFile(saved)
	if err != nil || !bytes.Equal(got, pngBytes) {
		t.Fatalf("saved art mismatch: err=%v len=%d", err, len(got))
	}
}

func TestSSRFImageClientBlocksRedirectToLoopback(t *testing.T) {
	client := newSSRFProtectedImageClient(imageHTTPTimeout)
	origReq, _ := http.NewRequest(http.MethodGet, "https://example.com/art.png", nil)
	redirReq, _ := http.NewRequest(http.MethodGet, "http://127.0.0.1:4533/secret", nil)
	if err := client.CheckRedirect(redirReq, []*http.Request{origReq}); err == nil || !strings.Contains(err.Error(), "ssrf") {
		t.Fatalf("expected ssrf error on redirect to loopback, got %v", err)
	}
}
