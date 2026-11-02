package server

import (
	"context"
	"crypto/md5"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ctag07/Lyra/internal/config"
	"github.com/ctag07/Lyra/internal/db"
	"github.com/ctag07/Lyra/internal/logging"
	"github.com/ctag07/Lyra/internal/subsonic"
)

func TestMain(m *testing.M) {
	if err := subsonic.InitMasterKey(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(m.Run())
}

// newTestServer boots a real server against a throwaway data dir and
// seeds a user "alice" (password "wonderland") with an API key.
func newTestServer(t *testing.T) *Server {
	t.Helper()
	dir := t.TempDir()
	conf, err := config.Load(config.LoadOptions{DataDir: dir})
	if err != nil {
		t.Fatalf("config: %v", err)
	}
	logger, err := logging.New("debug", conf.LogFile(), 100)
	if err != nil {
		t.Fatalf("logging: %v", err)
	}
	t.Cleanup(func() { _ = logger.Close() })

	srv, err := NewServer(conf, logger)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	if err := srv.Init(); err != nil {
		t.Fatalf("Init: %v", err)
	}

	pass, err := subsonic.EncryptPassword("wonderland")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	alice := &db.UserModel{
		ID:                  subsonic.GenerateID(),
		UserName:            "alice",
		Name:                "alice",
		Email:               "alice@example.com",
		Password:            pass,
		LastLoginAt:         sql.NullTime{Time: now, Valid: true},
		LastAccessAt:        sql.NullTime{Time: now, Valid: true},
		RoleStream:          true,
		RoleDownload:        true,
		RolePlaylist:        true,
		RoleCoverArt:        true,
		RoleComment:         true,
		RoleShare:           true,
		AvatarLastChanged:   sql.NullTime{Time: now, Valid: true},
		CreatedAt:           now,
		UpdatedAt:           now,
	}
	if err := srv.store.Users.CreateUser(context.Background(), alice); err != nil {
		t.Fatal(err)
	}
	key := &db.APIKeyModel{
		ID:         subsonic.GenerateID(),
		UserID:     alice.ID,
		Name:       "test",
		APIKeyHash: subsonic.HashAPIKey("alice-key-1"),
		CreatedAt:  now,
	}
	if err := srv.store.Users.CreateAPIKey(context.Background(), key); err != nil {
		t.Fatal(err)
	}
	// Close the DB before TempDir cleanup; the auth middleware spawns
	// a background last-login update that would otherwise recreate
	// files in the removed directory.
	t.Cleanup(func() { _ = srv.store.Close() })
	return srv
}

// doRequest runs the router against one query string and returns the
// parsed envelope (status + error code).
func doRequest(t *testing.T, srv *Server, query string) (status string, code int, raw string) {
	t.Helper()
	r, err := http.NewRequest(http.MethodGet, "http://localhost/rest/ping.view?"+query, nil)
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	srv.Router().ServeHTTP(w, r)
	var env map[string]struct {
		Status string `json:"status"`
		Error  struct {
			Code int `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
		t.Fatalf("response not JSON: %v — %q", err, w.Body.String())
	}
	e := env["subsonic-response"]
	return e.Status, e.Error.Code, w.Body.String()
}

const base = "v=1.16.1&c=lyra-test&f=json"

func TestAuthPassword(t *testing.T) {
	srv := newTestServer(t)

	status, code, _ := doRequest(t, srv, base+"&u=alice&p=wonderland")
	if status != "ok" {
		t.Fatalf("valid password: status=%q code=%d, want ok", status, code)
	}

	status, code, _ = doRequest(t, srv, base+"&u=alice&p=wrong")
	if status != "failed" || code != subsonic.ErrWrongCredentials {
		t.Errorf("wrong password: status=%q code=%d, want failed/40", status, code)
	}

	status, code, _ = doRequest(t, srv, base+"&u=nobody&p=wonderland")
	if status != "failed" || code != subsonic.ErrWrongCredentials {
		t.Errorf("unknown user: status=%q code=%d, want failed/40", status, code)
	}
}

func TestAuthEncodedPassword(t *testing.T) {
	srv := newTestServer(t)
	enc := "enc:" + hex.EncodeToString([]byte("wonderland"))
	status, code, _ := doRequest(t, srv, base+"&u=alice&p="+enc)
	if status != "ok" {
		t.Fatalf("enc: password: status=%q code=%d, want ok", status, code)
	}
}

func TestAuthTokenSalt(t *testing.T) {
	srv := newTestServer(t)
	salt := "salty"
	h := md5.New()
	h.Write([]byte("wonderland"))
	h.Write([]byte(salt))
	token := hex.EncodeToString(h.Sum(nil))

	status, code, _ := doRequest(t, srv, base+"&u=alice&t="+token+"&s="+salt)
	if status != "ok" {
		t.Fatalf("token+salt: status=%q code=%d, want ok", status, code)
	}

	status, code, _ = doRequest(t, srv, base+"&u=alice&t="+strings.Repeat("0", 32)+"&s="+salt)
	if status != "failed" || code != subsonic.ErrWrongCredentials {
		t.Errorf("bad token: status=%q code=%d, want failed/40", status, code)
	}
}

func TestAuthAPIKey(t *testing.T) {
	srv := newTestServer(t)

	status, code, _ := doRequest(t, srv, base+"&apiKey=alice-key-1")
	if status != "ok" {
		t.Fatalf("api key: status=%q code=%d, want ok", status, code)
	}

	status, code, _ = doRequest(t, srv, base+"&apiKey=no-such-key")
	if status != "failed" || code != subsonic.ErrInvalidApiKey {
		t.Errorf("unknown api key: status=%q code=%d, want failed/44", status, code)
	}

	status, code, _ = doRequest(t, srv, base+"&u=alice&p=wonderland&apiKey=alice-key-1")
	if status != "failed" || code != subsonic.ErrConflictingAuth {
		t.Errorf("conflicting auth: status=%q code=%d, want failed/43", status, code)
	}
}

func TestAuthExpiredAPIKey(t *testing.T) {
	srv := newTestServer(t)
	now := time.Now()
	pass, err := subsonic.EncryptPassword("carolpass")
	if err != nil {
		t.Fatal(err)
	}
	carol := &db.UserModel{
		ID:                subsonic.GenerateID(),
		UserName:          "carol",
		Name:              "carol",
		Email:             "carol@example.com",
		Password:          pass,
		LastLoginAt:       sql.NullTime{Time: now, Valid: true},
		LastAccessAt:      sql.NullTime{Time: now, Valid: true},
		RoleStream:        true,
		AvatarLastChanged: sql.NullTime{Time: now, Valid: true},
		CreatedAt:         now,
		UpdatedAt:         now,
	}
	if err := srv.store.Users.CreateUser(context.Background(), carol); err != nil {
		t.Fatal(err)
	}
	expired := &db.APIKeyModel{
		ID:         subsonic.GenerateID(),
		UserID:     carol.ID,
		Name:       "old",
		APIKeyHash: subsonic.HashAPIKey("expired-key-1"),
		CreatedAt:  now.Add(-48 * time.Hour),
		ExpiresAt:  sql.NullTime{Time: now.Add(-time.Hour), Valid: true},
	}
	if err := srv.store.Users.CreateAPIKey(context.Background(), expired); err != nil {
		t.Fatal(err)
	}

	status, code, _ := doRequest(t, srv, base+"&apiKey=expired-key-1")
	if status != "failed" || code != subsonic.ErrInvalidApiKey {
		t.Errorf("expired api key: status=%q code=%d, want failed/44", status, code)
	}
}

func TestAuthNoCredentials(t *testing.T) {
	srv := newTestServer(t)
	status, code, _ := doRequest(t, srv, base)
	if status != "failed" || code != subsonic.ErrMissingParameter {
		t.Errorf("no creds: status=%q code=%d, want failed/10", status, code)
	}
}

func TestAuthPermissionDenied(t *testing.T) {
	srv := newTestServer(t)
	// bob: full roles except stream → stream.view must reject with 50.
	pass, err := subsonic.EncryptPassword("bobpass")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	bob := &db.UserModel{
		ID:                subsonic.GenerateID(),
		UserName:          "bob",
		Name:              "bob",
		Email:             "bob@example.com",
		Password:          pass,
		LastLoginAt:       sql.NullTime{Time: now, Valid: true},
		LastAccessAt:      sql.NullTime{Time: now, Valid: true},
		RoleStream:        false,
		RoleDownload:      true,
		RolePlaylist:      true,
		RoleCoverArt:      true,
		RoleComment:       true,
		RoleShare:         true,
		AvatarLastChanged: sql.NullTime{Time: now, Valid: true},
		CreatedAt:         now,
		UpdatedAt:         now,
	}
	if err := srv.store.Users.CreateUser(context.Background(), bob); err != nil {
		t.Fatal(err)
	}

	status, code, _ := doRequest(t, srv, "v=1.16.1&c=lyra-test&f=json&u=bob&p=bobpass")
	// ping needs PermNone, so bob still passes there.
	if status != "ok" {
		t.Fatalf("ping as bob: status=%q code=%d, want ok", status, code)
	}

	r, err := http.NewRequest(http.MethodGet, "http://localhost/rest/stream.view?v=1.16.1&c=lyra-test&f=json&u=bob&p=bobpass&id=1", nil)
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	srv.Router().ServeHTTP(w, r)
	var env map[string]struct {
		Status string `json:"status"`
		Error  struct {
			Code int `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
		t.Fatalf("not JSON: %v — %q", err, w.Body.String())
	}
	e := env["subsonic-response"]
	if e.Status != "failed" || e.Error.Code != subsonic.ErrUnauthorized {
		t.Errorf("stream as bob: status=%q code=%d, want failed/50", e.Status, e.Error.Code)
	}
}
