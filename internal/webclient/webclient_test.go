package webclient

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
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
	body := rec.Body.String()
	if !strings.Contains(body, "serverLock: true") || !strings.Contains(body, `"Studio Onzoku"`) {
		t.Fatalf("unexpected settings.js body: %q", body)
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/sqlite3.wasm", nil))
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "application/wasm" {
		t.Fatalf("wasm status=%d ct=%q", rec.Code, rec.Header().Get("Content-Type"))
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
