package server

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/rapidfuge/onzoku/internal/db"
	"github.com/rapidfuge/onzoku/internal/integrations"
)

func TestDiscordPresenceHTTPAndPlaybackHooks(t *testing.T) {
	srv := newTestServer(t)
	defer srv.Shutdown()

	// Start a local mock Discord Gateway WebSocket server.
	op3Ch := make(chan map[string]any, 16)
	upgrader := websocket.Upgrader{CheckOrigin: func(r *http.Request) bool { return true }}
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		_ = conn.WriteJSON(map[string]any{
			"op": 10,
			"d":  map[string]any{"heartbeat_interval": 10000},
		})
		for {
			_, raw, err := conn.ReadMessage()
			if err != nil {
				return
			}
			var msg map[string]any
			if json.Unmarshal(raw, &msg) == nil {
				if op, ok := msg["op"].(float64); ok && int(op) == 3 {
					select {
					case op3Ch <- msg:
					default:
					}
				}
			}
		}
	}))
	defer gw.Close()

	srv.discordPresence.SetGatewayURL("ws" + strings.TrimPrefix(gw.URL, "http"))
	srv.discordPresence.SetMinUpdateInterval(20 * time.Millisecond)

	// Insert a test track for admin.
	ctx := context.Background()
	admin, err := srv.store.Users.GetUserByUsername(ctx, "admin")
	if err != nil || admin == nil {
		t.Fatalf("GetUserByUsername admin: %v", err)
	}
	libID, err := srv.store.Core.CreateLibrary(ctx, "Music", t.TempDir())
	if err != nil {
		t.Fatalf("CreateLibrary: %v", err)
	}
	if err := srv.store.Users.GrantLibraryAccess(ctx, admin.ID, libID); err != nil {
		t.Fatalf("GrantLibraryAccess: %v", err)
	}
	if err := srv.store.Tracks.CreateTrack(ctx, &db.TrackModel{
		ID:        "disc-track-1",
		Title:     "Midnight City",
		Artist:    "M83",
		Album:     "Hurry Up, We're Dreaming",
		Duration:  243,
		Path:      "/music/midnight.flac",
		Suffix:    "flac",
		LibraryID: sql.NullInt64{Int64: int64(libID), Valid: true},
		Lyrics:    []byte("[]"),
	}); err != nil {
		t.Fatalf("CreateTrack: %v", err)
	}

	router := srv.Router()
	call := func(method, path string, body any) *httptest.ResponseRecorder {
		t.Helper()
		var buf bytes.Buffer
		if body != nil {
			_ = json.NewEncoder(&buf).Encode(body)
		}
		sep := "?"
		if strings.Contains(path, "?") {
			sep = "&"
		}
		req := httptest.NewRequest(method, "http://localhost"+path+sep+"u=admin&p=password&v=1.16.1&c=test&f=json", &buf)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		return w
	}

	// 1. GET initial state -> disabled, hasToken=false.
	getRec := call(http.MethodGet, "/rest/onzoku/user/discord-presence", nil)
	if getRec.Code != http.StatusOK {
		t.Fatalf("GET status=%d body=%s", getRec.Code, getRec.Body.String())
	}
	var cfg integrations.DiscordPresenceConfig
	if err := json.Unmarshal(getRec.Body.Bytes(), &cfg); err != nil {
		t.Fatalf("decode GET: %v", err)
	}
	if cfg.Enabled || cfg.HasToken || cfg.Status != "disabled" {
		t.Fatalf("unexpected initial cfg: %+v", cfg)
	}

	// 2. PUT config with token -> stored encrypted, response has hasToken=true and never leaks raw token.
	secretToken := "discord-user-token-secret-xyz"
	putRec := call(http.MethodPut, "/rest/onzoku/user/discord-presence", map[string]any{
		"enabled":          true,
		"token":            secretToken,
		"showSessionParty": true,
	})
	if putRec.Code != http.StatusOK {
		t.Fatalf("PUT status=%d body=%s", putRec.Code, putRec.Body.String())
	}
	if strings.Contains(putRec.Body.String(), secretToken) {
		t.Fatalf("PUT response leaked raw token: %s", putRec.Body.String())
	}
	if err := json.Unmarshal(putRec.Body.Bytes(), &cfg); err != nil {
		t.Fatalf("decode PUT: %v", err)
	}
	if !cfg.Enabled || !cfg.HasToken || !cfg.ShowSessionParty {
		t.Fatalf("unexpected PUT cfg: %+v", cfg)
	}

	// Verify DB prop is encrypted.
	rawProp, err := srv.store.Users.GetUserProp(ctx, admin.ID, integrations.DiscordPresencePropKey)
	if err != nil || rawProp == "" || strings.Contains(rawProp, secretToken) {
		t.Fatalf("user_props stored plaintext or empty: %q (err=%v)", rawProp, err)
	}

	// 3. Trigger playback via scrobble?submission=false (Now Playing) -> verify OP 3 Presence Update arrives.
	scrobRec := call(http.MethodGet, "/rest/scrobble.view?id=disc-track-1&submission=false", nil)
	if scrobRec.Code != http.StatusOK {
		t.Fatalf("scrobble status=%d body=%s", scrobRec.Code, scrobRec.Body.String())
	}

	select {
	case msg := <-op3Ch:
		b, _ := json.Marshal(msg)
		if !strings.Contains(string(b), "Midnight City") || !strings.Contains(string(b), "M83") {
			t.Fatalf("unexpected OP 3 payload from scrobble: %s", b)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for OP 3 from scrobble")
	}

	// 4. DELETE config -> clears prop and returns disabled.
	delRec := call(http.MethodDelete, "/rest/onzoku/user/discord-presence", nil)
	if delRec.Code != http.StatusOK {
		t.Fatalf("DELETE status=%d body=%s", delRec.Code, delRec.Body.String())
	}
	if err := json.Unmarshal(delRec.Body.Bytes(), &cfg); err != nil {
		t.Fatalf("decode DELETE: %v", err)
	}
	if cfg.Enabled || cfg.HasToken || cfg.Status != "disabled" {
		t.Fatalf("unexpected DELETE cfg: %+v", cfg)
	}
}
