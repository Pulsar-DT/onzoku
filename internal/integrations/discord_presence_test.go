package integrations

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/rapidfuge/onzoku/internal/db"
	"github.com/rapidfuge/onzoku/internal/subsonic"
)

type mockDiscordFrame struct {
	Op int             `json:"op"`
	D  json.RawMessage `json:"d"`
}

type mockDiscordGateway struct {
	server *httptest.Server

	mu         sync.Mutex
	frames     []mockDiscordFrame
	frameCh    chan mockDiscordFrame
	connCount  int
	closedConn chan struct{}
}

func newMockDiscordGateway(t *testing.T, heartbeatIntervalMs int64) *mockDiscordGateway {
	t.Helper()
	gw := &mockDiscordGateway{
		frameCh:    make(chan mockDiscordFrame, 128),
		closedConn: make(chan struct{}, 16),
	}
	upgrader := websocket.Upgrader{
		CheckOrigin: func(r *http.Request) bool { return true },
	}
	gw.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer func() {
			_ = conn.Close()
			select {
			case gw.closedConn <- struct{}{}:
			default:
			}
		}()

		gw.mu.Lock()
		gw.connCount++
		gw.mu.Unlock()

		// Send OP 10 Hello immediately.
		hello := map[string]any{
			"op": discordOpHello,
			"d": map[string]any{
				"heartbeat_interval": heartbeatIntervalMs,
			},
		}
		if err := conn.WriteJSON(hello); err != nil {
			return
		}

		for {
			_, raw, err := conn.ReadMessage()
			if err != nil {
				return
			}
			var f mockDiscordFrame
			if err := json.Unmarshal(raw, &f); err != nil {
				continue
			}
			gw.mu.Lock()
			gw.frames = append(gw.frames, f)
			gw.mu.Unlock()
			select {
			case gw.frameCh <- f:
			default:
			}
			if f.Op == discordOpHeartbeat {
				_ = conn.WriteJSON(map[string]any{"op": discordOpHeartbeatACK})
			}
		}
	}))
	t.Cleanup(gw.server.Close)
	return gw
}

func (g *mockDiscordGateway) wsURL() string {
	return "ws" + strings.TrimPrefix(g.server.URL, "http")
}

func (g *mockDiscordGateway) waitForOp(t *testing.T, op int, timeout time.Duration) mockDiscordFrame {
	t.Helper()
	deadline := time.After(timeout)
	for {
		select {
		case f := <-g.frameCh:
			if f.Op == op {
				return f
			}
		case <-deadline:
			t.Fatalf("timed out waiting for gateway op %d", op)
		}
	}
}

func (g *mockDiscordGateway) countOp(op int) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	n := 0
	for _, f := range g.frames {
		if f.Op == op {
			n++
		}
	}
	return n
}

func TestDiscordPresenceEncryptedStorageAndGatewayFlow(t *testing.T) {
	if err := subsonic.InitMasterKey(""); err != nil {
		t.Fatalf("InitMasterKey: %v", err)
	}
	store := openIntegrationsTestStore(t)
	ctx := context.Background()

	userID := "user-discord-1"
	if err := store.Users.CreateUser(ctx, &db.UserModel{
		ID:        userID,
		UserName:  "discord-alice",
		Name:      "Discord Alice",
		Password:  "enc",
		CreatedAt: time.Now(),
		UpdatedAt: time.Now(),
	}); err != nil {
		t.Fatalf("CreateUser: %v", err)
	}

	gw := newMockDiscordGateway(t, 5000)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	mgr := NewDiscordPresenceManager(store.Users, log)
	mgr.SetGatewayURL(gw.wsURL())
	mgr.SetMinUpdateInterval(120 * time.Millisecond)
	mgr.SetIdleTimeout(250 * time.Millisecond)
	defer mgr.Close()

	// Initial config before saving should be disabled.
	initCfg, err := mgr.GetConfig(ctx, userID)
	if err != nil {
		t.Fatalf("initial GetConfig: %v", err)
	}
	if initCfg.Status != discordStatusDisabled || initCfg.ConnectedSince != 0 || initCfg.LastError != "" {
		t.Fatalf("unexpected initial config: %+v", initCfg)
	}

	secretToken := "mfa.super-secret-discord-token-12345"
	enabled := true
	showParty := true
	saved, err := mgr.SaveConfig(ctx, userID, DiscordPresenceUpdateRequest{
		Enabled:          &enabled,
		Token:            &secretToken,
		ShowSessionParty: &showParty,
	})
	if err != nil {
		t.Fatalf("SaveConfig: %v", err)
	}
	if !saved.Enabled || !saved.HasToken || !saved.ShowSessionParty || saved.Status != discordStatusIdle {
		t.Fatalf("unexpected saved config: %+v", saved)
	}

	// Verify raw user_props value is encrypted (plaintext token must NOT appear).
	rawProp, err := store.Users.GetUserProp(ctx, userID, DiscordPresencePropKey)
	if err != nil {
		t.Fatalf("GetUserProp: %v", err)
	}
	if rawProp == "" || strings.Contains(rawProp, secretToken) {
		t.Fatalf("token was stored in plaintext or empty in user_props: %q", rawProp)
	}

	// Verify GetConfig returns hasToken=true and serialized JSON never leaks the token.
	gotCfg, err := mgr.GetConfig(ctx, userID)
	if err != nil {
		t.Fatalf("GetConfig: %v", err)
	}
	cfgJSON, _ := json.Marshal(gotCfg)
	if !gotCfg.HasToken || strings.Contains(string(cfgJSON), secretToken) {
		t.Fatalf("GetConfig leaked token or missing hasToken: %s", cfgJSON)
	}

	// 1. First playback update -> connects on-demand, sends OP 2 Identify, then OP 3 Presence Update.
	mgr.UpdatePlayback(userID, DiscordPlaybackState{
		TrackTitle: "Bohemian Rhapsody",
		Artist:     "Queen",
		Album:      "A Night at the Opera",
		DurationMs: 354_000,
		PositionMs: 12_000,
		Playing:    true,
		PartyID:    "sess-42",
		PartySize:  3,
	})

	idFrame := gw.waitForOp(t, discordOpIdentify, 3*time.Second)
	var idData struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(idFrame.D, &idData); err != nil || idData.Token != secretToken {
		t.Fatalf("OP 2 Identify token = %q, want %q (err=%v)", idData.Token, secretToken, err)
	}

	presFrame := gw.waitForOp(t, discordOpPresenceUpdate, 3*time.Second)

	// Verify live connected status and ConnectedSince > 0.
	connCfg, err := mgr.GetConfig(ctx, userID)
	if err != nil {
		t.Fatalf("connected GetConfig: %v", err)
	}
	if connCfg.Status != discordStatusConnected || connCfg.ConnectedSince <= 0 || connCfg.LastError != "" {
		t.Fatalf("unexpected connected config: %+v", connCfg)
	}
	var presData struct {
		Activities []struct {
			Name       string            `json:"name"`
			Type       int               `json:"type"`
			Details    string            `json:"details"`
			State      string            `json:"state"`
			Timestamps map[string]int64  `json:"timestamps"`
			Assets     map[string]string `json:"assets"`
			Party      *struct {
				ID   string `json:"id"`
				Size []int  `json:"size"`
			} `json:"party"`
		} `json:"activities"`
	}
	if err := json.Unmarshal(presFrame.D, &presData); err != nil {
		t.Fatalf("decode OP 3: %v", err)
	}
	if len(presData.Activities) != 1 {
		t.Fatalf("expected 1 activity, got %d", len(presData.Activities))
	}
	act := presData.Activities[0]
	if act.Name != "Kikite" || act.Type != 2 || act.Details != "Bohemian Rhapsody" || act.State != "Queen" {
		t.Fatalf("unexpected activity: %+v", act)
	}
	if act.Assets["large_text"] != "A Night at the Opera" {
		t.Fatalf("unexpected assets: %+v", act.Assets)
	}
	if act.Timestamps["start"] <= 0 || act.Timestamps["end"] <= act.Timestamps["start"] {
		t.Fatalf("unexpected timestamps: %+v", act.Timestamps)
	}
	if act.Party == nil || act.Party.ID != "sess-42" || len(act.Party.Size) != 2 || act.Party.Size[0] != 3 {
		t.Fatalf("unexpected party: %+v", act.Party)
	}

	// 2. Burst 15 rapid updates within the 120ms coalesce window -> must coalesce and send latest ("Track-14").
	op3Before := gw.countOp(discordOpPresenceUpdate)
	for i := 0; i < 15; i++ {
		mgr.UpdatePlayback(userID, DiscordPlaybackState{
			TrackTitle: "Track-" + string(rune('A'+i)),
			Artist:     "Burst Artist",
			DurationMs: 180_000,
			PositionMs: int64(i * 1000),
			Playing:    true,
		})
	}
	coalescedFrame := gw.waitForOp(t, discordOpPresenceUpdate, 3*time.Second)
	var burstPres struct {
		Activities []struct {
			Details string `json:"details"`
		} `json:"activities"`
	}
	if err := json.Unmarshal(coalescedFrame.D, &burstPres); err != nil || len(burstPres.Activities) != 1 {
		t.Fatalf("unexpected burst OP 3: %s", string(coalescedFrame.D))
	}
	wantLast := "Track-" + string(rune('A'+14))
	if burstPres.Activities[0].Details != wantLast {
		t.Fatalf("coalesced track = %q, want %q", burstPres.Activities[0].Details, wantLast)
	}
	op3After := gw.countOp(discordOpPresenceUpdate)
	if op3After-op3Before > 2 {
		t.Fatalf("expected burst coalescing (<=2 OP 3 frames), got %d", op3After-op3Before)
	}

	// 3. Pause clears activities (activities: []) and schedules idle disconnect.
	mgr.UpdatePlayback(userID, DiscordPlaybackState{Playing: false})
	clearFrame := gw.waitForOp(t, discordOpPresenceUpdate, 3*time.Second)
	var clearPres struct {
		Activities []any `json:"activities"`
	}
	if err := json.Unmarshal(clearFrame.D, &clearPres); err != nil {
		t.Fatalf("decode pause OP 3: %v", err)
	}
	if len(clearPres.Activities) != 0 {
		t.Fatalf("expected empty activities on pause, got %v", clearPres.Activities)
	}

	// Wait for idle disconnect timer (250ms) to close the WebSocket cleanly.
	select {
	case <-gw.closedConn:
	case <-time.After(3 * time.Second):
		t.Fatalf("expected idle disconnect after pause")
	}

	// Verify status returns to idle and ConnectedSince resets to 0.
	deadline := time.Now().Add(2 * time.Second)
	for {
		idleCfg, err := mgr.GetConfig(ctx, userID)
		if err != nil {
			t.Fatalf("idle GetConfig: %v", err)
		}
		if idleCfg.Status == discordStatusIdle && idleCfg.ConnectedSince == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for idle status after disconnect, got: %+v", idleCfg)
		}
		time.Sleep(15 * time.Millisecond)
	}

	// 4. Close() shuts down cleanly.
	mgr.Close()
}

func TestDiscordPresenceAuthFailedClose4004(t *testing.T) {
	if err := subsonic.InitMasterKey(""); err != nil {
		t.Fatalf("InitMasterKey: %v", err)
	}
	store := openIntegrationsTestStore(t)
	ctx := context.Background()

	userID := "user-discord-authfail"
	if err := store.Users.CreateUser(ctx, &db.UserModel{
		ID:        userID,
		UserName:  "discord-bob",
		Name:      "Discord Bob",
		Password:  "enc",
		CreatedAt: time.Now(),
		UpdatedAt: time.Now(),
	}); err != nil {
		t.Fatalf("CreateUser: %v", err)
	}

	const goodToken = "valid-token-after-fix"
	var (
		mu        sync.Mutex
		connCount int
	)
	upgrader := websocket.Upgrader{
		CheckOrigin: func(r *http.Request) bool { return true },
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()

		mu.Lock()
		connCount++
		mu.Unlock()

		if err := conn.WriteJSON(map[string]any{
			"op": discordOpHello,
			"d":  map[string]any{"heartbeat_interval": 5000},
		}); err != nil {
			return
		}

		for {
			_, raw, err := conn.ReadMessage()
			if err != nil {
				return
			}
			var f mockDiscordFrame
			if json.Unmarshal(raw, &f) != nil {
				continue
			}
			if f.Op == discordOpIdentify {
				var idData struct {
					Token string `json:"token"`
				}
				_ = json.Unmarshal(f.D, &idData)
				if idData.Token != goodToken {
					_ = conn.WriteControl(
						websocket.CloseMessage,
						websocket.FormatCloseMessage(discordCloseAuthFailed, "Authentication failed."),
						time.Now().Add(2*time.Second),
					)
					return
				}
			}
		}
	}))
	defer srv.Close()

	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	mgr := NewDiscordPresenceManager(store.Users, log)
	mgr.SetGatewayURL("ws" + strings.TrimPrefix(srv.URL, "http"))
	mgr.SetMinUpdateInterval(10 * time.Millisecond)
	defer mgr.Close()

	// 1. Save bad token -> status starts as idle.
	enabled := true
	badToken := "bad-token"
	cfg, err := mgr.SaveConfig(ctx, userID, DiscordPresenceUpdateRequest{
		Enabled: &enabled,
		Token:   &badToken,
	})
	if err != nil {
		t.Fatalf("SaveConfig bad token: %v", err)
	}
	if cfg.Status != discordStatusIdle {
		t.Fatalf("expected idle status before playback, got %+v", cfg)
	}

	// 2. Trigger playback -> gateway closes with 4004 -> status becomes auth_failed.
	mgr.UpdatePlayback(userID, DiscordPlaybackState{
		TrackTitle: "Track 1",
		Artist:     "Artist 1",
		Playing:    true,
	})

	deadline := time.Now().Add(3 * time.Second)
	for {
		cfg, err = mgr.GetConfig(ctx, userID)
		if err != nil {
			t.Fatalf("GetConfig: %v", err)
		}
		if cfg.Status == discordStatusAuthFailed {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for auth_failed, got %+v", cfg)
		}
		time.Sleep(15 * time.Millisecond)
	}
	if cfg.LastError != discordAuthFailedMsg || cfg.ConnectedSince != 0 {
		t.Fatalf("unexpected auth_failed config: %+v", cfg)
	}

	// 3. Subsequent playback updates must NOT retry until config is updated.
	for i := 0; i < 3; i++ {
		mgr.UpdatePlayback(userID, DiscordPlaybackState{
			TrackTitle: "Track Retry",
			Artist:     "Artist Retry",
			Playing:    true,
		})
		time.Sleep(25 * time.Millisecond)
	}
	mu.Lock()
	attempts := connCount
	mu.Unlock()
	if attempts != 1 {
		t.Fatalf("expected 1 connection attempt after 4004 (no retries), got %d", attempts)
	}

	// 4. Updating the token resets status to idle and allows connecting again.
	newTok := goodToken
	cfg, err = mgr.SaveConfig(ctx, userID, DiscordPresenceUpdateRequest{
		Token: &newTok,
	})
	if err != nil {
		t.Fatalf("SaveConfig good token: %v", err)
	}
	if cfg.Status != discordStatusIdle || cfg.LastError != "" {
		t.Fatalf("expected idle with cleared error after token update, got %+v", cfg)
	}

	mgr.UpdatePlayback(userID, DiscordPlaybackState{
		TrackTitle: "Track Fixed",
		Artist:     "Artist Fixed",
		Playing:    true,
	})

	deadline = time.Now().Add(3 * time.Second)
	for {
		cfg, err = mgr.GetConfig(ctx, userID)
		if err != nil {
			t.Fatalf("GetConfig after fix: %v", err)
		}
		if cfg.Status == discordStatusConnected {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for connected after token fix, got %+v", cfg)
		}
		time.Sleep(15 * time.Millisecond)
	}
	if cfg.ConnectedSince <= 0 || cfg.LastError != "" {
		t.Fatalf("unexpected connected config after fix: %+v", cfg)
	}
}
