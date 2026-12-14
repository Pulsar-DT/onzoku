package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"mime"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pulsar-dt/onzoku/internal/db"
	"github.com/pulsar-dt/onzoku/internal/subsonic"
)

func TestAPIKeyCacheExpiry(t *testing.T) {
	srv := newTestServer(t)
	alice, err := srv.store.Users.GetUserByUsername(context.Background(), "alice")
	if err != nil || alice == nil {
		t.Fatalf("get alice: %v", err)
	}

	rawKey := "short-lived-key-1"
	exp := time.Now().Add(80 * time.Millisecond)
	key := &db.APIKeyModel{
		ID:         subsonic.GenerateID(),
		UserID:     alice.ID,
		Name:       "ephemeral",
		APIKeyHash: subsonic.HashAPIKey(rawKey),
		CreatedAt:  time.Now(),
		ExpiresAt:  sql.NullTime{Time: exp, Valid: true},
	}
	if err := srv.store.Users.CreateAPIKey(context.Background(), key); err != nil {
		t.Fatal(err)
	}

	// First request succeeds and populates s.cache.Auth.
	status, code, _ := doRequest(t, srv, base+"&apiKey="+rawKey)
	if status != "ok" {
		t.Fatalf("before expiry: status=%q code=%d, want ok", status, code)
	}

	// Wait past expiration so the cached entry must be rejected and evicted.
	time.Sleep(120 * time.Millisecond)

	status, code, _ = doRequest(t, srv, base+"&apiKey="+rawKey)
	if status != "failed" || code != subsonic.ErrInvalidApiKey {
		t.Fatalf("after expiry: status=%q code=%d, want failed/%d", status, code, subsonic.ErrInvalidApiKey)
	}
	if _, ok := srv.cache.Auth.Get("auth:key:" + key.APIKeyHash); ok {
		t.Error("expected expired API key to be evicted from auth cache")
	}
}

func TestAPIKeyEvictAndClearAuthCache(t *testing.T) {
	srv := newTestServer(t)

	// Populate auth cache via API key and password auth.
	status, code, _ := doRequest(t, srv, base+"&apiKey=alice-key-1")
	if status != "ok" {
		t.Fatalf("api key: status=%q code=%d, want ok", status, code)
	}
	status, code, _ = doRequest(t, srv, base+"&u=alice&p=wonderland")
	if status != "ok" {
		t.Fatalf("password: status=%q code=%d, want ok", status, code)
	}

	keyHash := subsonic.HashAPIKey("alice-key-1")
	if _, ok := srv.cache.Auth.Get("auth:key:" + keyHash); !ok {
		t.Fatal("expected api key entry in auth cache")
	}
	if _, ok := srv.cache.Auth.Get("auth:user:alice"); !ok {
		t.Fatal("expected user entry in auth cache")
	}

	srv.evictAuthKey(keyHash)
	if _, ok := srv.cache.Auth.Get("auth:key:" + keyHash); ok {
		t.Error("expected evictAuthKey to remove api key entry")
	}
	if _, ok := srv.cache.Auth.Get("auth:user:alice"); !ok {
		t.Error("expected evictAuthKey to leave user entry intact")
	}

	srv.clearAuthCache()
	if _, ok := srv.cache.Auth.Get("auth:user:alice"); ok {
		t.Error("expected clearAuthCache to purge all auth cache entries")
	}
}

func TestIsRedactedQueryParam(t *testing.T) {
	redacted := []string{
		"p", "t", "s", "apiKey", "apiToken", "password", "pass", "token",
		"secret", "auth", "key", "guestToken", "guesttoken", "code", "CODE",
		"transcodeParams", "transcodeparams",
	}
	for _, k := range redacted {
		if !isRedactedQueryParam(k) {
			t.Errorf("isRedactedQueryParam(%q) = false, want true", k)
		}
	}
	allowed := []string{"u", "v", "c", "f", "id", "mediaId", "mediaType", "format", "maxBitRate"}
	for _, k := range allowed {
		if isRedactedQueryParam(k) {
			t.Errorf("isRedactedQueryParam(%q) = true, want false", k)
		}
	}
}

func TestAPIKeyOrphanedUserNoPanic(t *testing.T) {
	srv := newTestServer(t)

	// Temporarily disable SQLite FK enforcement so we can insert an orphaned API key
	// whose UserID points to no existing user.
	if _, err := srv.store.DB().ExecContext(context.Background(), "PRAGMA foreign_keys = OFF"); err != nil {
		t.Fatalf("disable foreign_keys: %v", err)
	}
	defer func() {
		_, _ = srv.store.DB().ExecContext(context.Background(), "PRAGMA foreign_keys = ON")
	}()

	rawKey := "orphan-key-1"
	key := &db.APIKeyModel{
		ID:         subsonic.GenerateID(),
		UserID:     "nonexistent-user-id",
		Name:       "orphan",
		APIKeyHash: subsonic.HashAPIKey(rawKey),
		CreatedAt:  time.Now(),
	}
	if err := srv.store.Users.CreateAPIKey(context.Background(), key); err != nil {
		t.Fatalf("create orphaned key: %v", err)
	}

	status, code, _ := doRequest(t, srv, base+"&apiKey="+rawKey)
	if status != "failed" || code != subsonic.ErrUnauthorized {
		t.Fatalf("orphaned api key: status=%q code=%d, want failed/%d", status, code, subsonic.ErrUnauthorized)
	}
}

func TestAccessLogQueryRedaction(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/rest/ping.view?u=alice&p=secret1&t=tok123&apiKey=keyval&password=pw1&pass=pw2&Password=pw3&v=1.16.1", nil)
	got := accessLogQuery(r)

	for _, leaked := range []string{"secret1", "tok123", "keyval", "pw1", "pw2", "pw3"} {
		if strings.Contains(got, leaked) {
			t.Errorf("accessLogQuery leaked secret %q in %q", leaked, got)
		}
	}
	for _, want := range []string{"p=***", "t=***", "apiKey=***", "password=***", "pass=***", "Password=***", "u=alice", "v=1.16.1"} {
		if !strings.Contains(got, want) {
			t.Errorf("accessLogQuery = %q, missing expected %q", got, want)
		}
	}
}

func TestJSONPCallbackValidation(t *testing.T) {
	srv := newTestServer(t)

	for _, cb := range []string{"callback", "myFunc_1", "$jQuery.fn.cb"} {
		r := httptest.NewRequest(http.MethodGet, "http://localhost/rest/ping.view?v=1.16.1&c=test&f=jsonp&u=alice&p=wonderland&callback="+cb, nil)
		w := httptest.NewRecorder()
		srv.Router().ServeHTTP(w, r)

		if w.Code != http.StatusOK {
			t.Errorf("valid callback %q: status=%d, want 200", cb, w.Code)
		}
		if ct := w.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/javascript") {
			t.Errorf("valid callback %q: Content-Type=%q, want application/javascript", cb, ct)
		}
		if !strings.HasPrefix(w.Body.String(), cb+"(") {
			t.Errorf("valid callback %q: body=%q, want prefix %q", cb, w.Body.String(), cb+"(")
		}
	}

	for _, bad := range []string{"alert(1)//", "foo;bar", "123invalid", "<script>alert(1)</script>", "a+b"} {
		r := httptest.NewRequest(http.MethodGet, "http://localhost/rest/ping.view?v=1.16.1&c=test&f=jsonp&u=alice&p=wonderland", nil)
		q := r.URL.Query()
		q.Set("callback", bad)
		r.URL.RawQuery = q.Encode()

		w := httptest.NewRecorder()
		srv.Router().ServeHTTP(w, r)

		if w.Code != http.StatusBadRequest {
			t.Errorf("invalid callback %q: status=%d, want 400", bad, w.Code)
		}
		if ct := w.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
			t.Errorf("invalid callback %q: Content-Type=%q, want application/json", bad, ct)
		}
		if strings.Contains(w.Body.String(), bad) {
			t.Errorf("invalid callback %q was echoed in response body: %q", bad, w.Body.String())
		}
		var env map[string]struct {
			Status string `json:"status"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil || env["subsonic-response"].Status != "failed" {
			t.Errorf("invalid callback %q: expected failed Subsonic JSON error, got %q", bad, w.Body.String())
		}
	}
}

func TestServeFileContentDisposition(t *testing.T) {
	srv := newTestServer(t)
	tmpFile := filepath.Join(t.TempDir(), "track.mp3")
	if err := os.WriteFile(tmpFile, []byte("audio-bytes"), 0o600); err != nil {
		t.Fatal(err)
	}

	cases := []string{
		"simple.mp3",
		`quoted "song"; evil=1.mp3`,
		"日本語トラック.mp3",
	}
	for _, filename := range cases {
		r := httptest.NewRequest(http.MethodGet, "/download", nil)
		w := httptest.NewRecorder()
		srv.serveFile(w, r, tmpFile, filename)

		cd := w.Header().Get("Content-Disposition")
		if cd == "" {
			t.Fatalf("filename %q: empty Content-Disposition", filename)
		}
		mediaType, params, err := mime.ParseMediaType(cd)
		if err != nil {
			t.Fatalf("filename %q: ParseMediaType(%q): %v", filename, cd, err)
		}
		if mediaType != "attachment" || params["filename"] != filename {
			t.Errorf("filename %q: got mediaType=%q params=%v", filename, mediaType, params)
		}
	}
}

func TestSecurityHeaders(t *testing.T) {
	srv := newTestServer(t)

	for _, tc := range []struct {
		path      string
		wantFrame bool
	}{
		{"/rest/ping.view?" + base + "&u=alice&p=wonderland", false},
		{"/share", true},
		{"/share/test-id", true},
	} {
		r := httptest.NewRequest(http.MethodGet, "http://localhost"+tc.path, nil)
		w := httptest.NewRecorder()
		srv.Router().ServeHTTP(w, r)

		if got := w.Header().Get("X-Content-Type-Options"); got != "nosniff" {
			t.Errorf("%s: X-Content-Type-Options=%q, want nosniff", tc.path, got)
		}
		gotFrame := w.Header().Get("X-Frame-Options")
		if tc.wantFrame && gotFrame != "SAMEORIGIN" {
			t.Errorf("%s: X-Frame-Options=%q, want SAMEORIGIN", tc.path, gotFrame)
		}
		if !tc.wantFrame && gotFrame != "" {
			t.Errorf("%s: X-Frame-Options=%q, want empty", tc.path, gotFrame)
		}
	}
}
