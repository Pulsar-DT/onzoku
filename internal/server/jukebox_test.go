package server

import (
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestMPVBackendPrivateSocketDirAndCleanup(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix permissions check")
	}
	// Use /bin/sh as a stand-in binary that exists in PATH so newMPVBackend succeeds without mpv installed.
	b, err := newMPVBackend("sh", t.TempDir(), nil)
	if err != nil {
		t.Fatalf("newMPVBackend: %v", err)
	}
	if b.ownedSockDir == "" {
		t.Fatalf("expected ownedSockDir to be set")
	}
	if filepath.Dir(b.socketPath) != b.ownedSockDir {
		t.Fatalf("socketPath %q not inside ownedSockDir %q", b.socketPath, b.ownedSockDir)
	}
	info, err := os.Stat(b.ownedSockDir)
	if err != nil {
		t.Fatalf("stat ownedSockDir: %v", err)
	}
	if perm := info.Mode().Perm(); perm&0o077 != 0 {
		t.Fatalf("ownedSockDir permissions = %o, want private 0700", perm)
	}

	if err := b.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, err := os.Stat(b.ownedSockDir); !os.IsNotExist(err) {
		t.Fatalf("expected ownedSockDir %q to be removed after Close, stat err=%v", b.ownedSockDir, err)
	}
}

func TestJukeboxSetGainRejectsNonFinite(t *testing.T) {
	srv := newTestServer(t)
	defer srv.Shutdown()
	router := srv.Router()

	for _, bad := range []string{"NaN", "nan", "Inf", "+Inf", "-Inf", "-0.1", "1.5"} {
		req := httptest.NewRequest(http.MethodGet, "http://localhost/rest/jukeboxControl.view?action=setGain&gain="+bad+"&u=admin&p=password&v=1.16.1&c=test&f=json", nil)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("gain=%q: status=%d body=%s", bad, w.Code, w.Body.String())
		}
		if !strings.Contains(w.Body.String(), `"status":"failed"`) {
			t.Fatalf("gain=%q: expected failed subsonic response, got %s", bad, w.Body.String())
		}
	}

	// Defense-in-depth on jukeboxState.setGain directly.
	srv.jukebox.setGain(math.NaN())
	srv.jukebox.setGain(math.Inf(1))
	srv.jukebox.setGain(math.Inf(-1))

	// Status must still marshal cleanly as valid JSON.
	st := srv.jukebox.status()
	if _, err := json.Marshal(st); err != nil {
		t.Fatalf("json.Marshal(jukebox status) failed: %v", err)
	}
	req := httptest.NewRequest(http.MethodGet, "http://localhost/rest/jukeboxControl.view?action=status&u=admin&p=password&v=1.16.1&c=test&f=json", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"status":"ok"`) {
		t.Fatalf("jukebox status after rejected NaN failed: code=%d body=%s", w.Code, w.Body.String())
	}
}
