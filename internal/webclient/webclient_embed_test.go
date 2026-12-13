//go:build embed_web

package webclient

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestHandlerEmbeddedKikiteBundle(t *testing.T) {
	h := Handler("", "Onzoku")

	for _, tc := range []struct {
		path string
		ct   string
		sub  string
	}{
		{"/", "text/html", "flutter_bootstrap.js"},
		{"/settings.js", "text/javascript", "serverLock: true"},
		{"/sqlite3.wasm", "application/wasm", ""},
		{"/drift_worker.js", "text/javascript", ""},
		{"/album/demo", "text/html", "flutter_bootstrap.js"},
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, tc.path, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s status = %d, want 200", tc.path, rec.Code)
		}
		if !strings.Contains(rec.Header().Get("Content-Type"), tc.ct) {
			t.Fatalf("%s Content-Type = %q, want %q", tc.path, rec.Header().Get("Content-Type"), tc.ct)
		}
		if tc.sub != "" && !strings.Contains(rec.Body.String(), tc.sub) {
			t.Fatalf("%s body missing %q", tc.path, tc.sub)
		}
	}
}
