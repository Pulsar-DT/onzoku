package integrations

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/pulsar-dt/onzoku/internal/db"
	"github.com/pulsar-dt/onzoku/internal/subsonic"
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
	imgNone := "none"
	saved, err := mgr.SaveConfig(ctx, userID, DiscordPresenceUpdateRequest{
		Enabled:          &enabled,
		Token:            &secretToken,
		ShowSessionParty: &showParty,
		ImagePriority:    &imgNone,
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

func TestDiscordDiscardPendingIfNotPlayingPreservesPlayingState(t *testing.T) {
	c := &discordUserClient{
		notifyCh: make(chan struct{}, 1),
	}

	// Empty pending -> returns false.
	if c.discardPendingIfNotPlaying() {
		t.Fatalf("expected false when no pending state")
	}

	// Enqueue Playing: false -> discard succeeds and clears hasPending.
	c.enqueue(DiscordPlaybackState{Playing: false})
	if !c.discardPendingIfNotPlaying() {
		t.Fatalf("expected true when pending state has Playing=false")
	}
	if _, _, ok := c.peekPending(); ok {
		t.Fatalf("expected pending state to be cleared after discard")
	}

	// Simulate TOCTOU: peeked Playing: false, then Playing: true arrives before discard.
	c.enqueue(DiscordPlaybackState{Playing: false})
	st, _, ok := c.peekPending()
	if !ok || st.Playing {
		t.Fatalf("expected peeked Playing=false, got ok=%v st=%+v", ok, st)
	}
	c.enqueue(DiscordPlaybackState{Playing: true, TrackTitle: "New Track", Artist: "Artist"})

	if c.discardPendingIfNotPlaying() {
		t.Fatalf("expected false when Playing=true arrived concurrently")
	}
	got, _, ok := c.popPending()
	if !ok || !got.Playing || got.TrackTitle != "New Track" {
		t.Fatalf("expected Playing=true state to remain pending, got ok=%v st=%+v", ok, got)
	}
}

func TestDiscordPresenceOptionsAndExternalAssetsCover(t *testing.T) {
	if err := subsonic.InitMasterKey(""); err != nil {
		t.Fatalf("InitMasterKey: %v", err)
	}
	store := openIntegrationsTestStore(t)
	ctx := context.Background()

	userID := "user-discord-opts"
	if err := store.Users.CreateUser(ctx, &db.UserModel{
		ID:        userID,
		UserName:  "discord-opts",
		Name:      "Discord Opts",
		Password:  "enc",
		CreatedAt: time.Now(),
		UpdatedAt: time.Now(),
	}); err != nil {
		t.Fatalf("CreateUser: %v", err)
	}

	// Verify backward-compatible defaults when loading legacy stored JSON without new fields.
	encTok, err := subsonic.EncryptPassword("legacy-token-123")
	if err != nil {
		t.Fatalf("EncryptPassword: %v", err)
	}
	legacyJSON := `{"enabled":true,"encryptedToken":"` + encTok + `","showSessionParty":false}`
	if err := store.Users.SetUserProp(ctx, userID, DiscordPresencePropKey, legacyJSON); err != nil {
		t.Fatalf("SetUserProp legacy: %v", err)
	}

	gw := newMockDiscordGateway(t, 5000)

	var externalAssetsCalls atomic.Int32
	var lastAuthHeader atomic.Value
	var lastExternalURL atomic.Value
	mockDiscordAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/external-assets") {
			externalAssetsCalls.Add(1)
			lastAuthHeader.Store(r.Header.Get("Authorization"))
			var req struct {
				URLs []string `json:"urls"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			if len(req.URLs) > 0 {
				lastExternalURL.Store(req.URLs[0])
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode([]map[string]string{
				{
					"url":                 req.URLs[0],
					"external_asset_path": "external/abc123/https/cdn.example.com/cover.jpg",
				},
			})
			return
		}
		http.NotFound(w, r)
	}))
	defer mockDiscordAPI.Close()

	mockCAA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/release-group/mbid-rg-1" {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"images": []map[string]any{
					{
						"front": true,
						"image": "https://coverartarchive.org/release/r1/front.jpg",
						"thumbnails": map[string]string{
							"500": "https://coverartarchive.org/release/r1/front-500.jpg",
						},
					},
				},
			})
			return
		}
		http.NotFound(w, r)
	}))
	defer mockCAA.Close()

	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	mgr := NewDiscordPresenceManager(store.Users, log)
	mgr.SetGatewayURL(gw.wsURL())
	mgr.SetDiscordAPIBase(mockDiscordAPI.URL)
	mgr.SetCoverArtBases(mockCAA.URL, mockCAA.URL)
	mgr.SetMinUpdateInterval(15 * time.Millisecond)
	defer mgr.Close()

	legacyCfg, err := mgr.GetConfig(ctx, userID)
	if err != nil {
		t.Fatalf("GetConfig legacy: %v", err)
	}
	if !legacyCfg.ShowWhenPaused || legacyCfg.DisplayType != 0 || legacyCfg.ActivityType != 2 ||
		!legacyCfg.ShowTimestamps || legacyCfg.ImagePriority != "server" || legacyCfg.ClientID != DefaultDiscordClientID {
		t.Fatalf("unexpected legacy defaults: %+v", legacyCfg)
	}

	// Update all options: custom clientId, displayType=2, activityType=0, showTimestamps=false, showWhenPaused=true, imagePriority="musicbrainz".
	showPaused := true
	dispType := 2
	actType := 0
	showTS := false
	imgPrio := "musicbrainz"
	customClientID := "123456789012345678"
	updated, err := mgr.SaveConfig(ctx, userID, DiscordPresenceUpdateRequest{
		ShowWhenPaused: &showPaused,
		DisplayType:    &dispType,
		ActivityType:   &actType,
		ShowTimestamps: &showTS,
		ImagePriority:  &imgPrio,
		ClientID:       &customClientID,
	})
	if err != nil {
		t.Fatalf("SaveConfig options: %v", err)
	}
	if !updated.ShowWhenPaused || updated.DisplayType != 2 || updated.ActivityType != 0 ||
		updated.ShowTimestamps || updated.ImagePriority != "musicbrainz" || updated.ClientID != customClientID {
		t.Fatalf("unexpected updated config: %+v", updated)
	}

	// Send playing state -> should resolve CAA cover (musicbrainz priority), proxy via external-assets, omit timestamps, use custom fields.
	mgr.UpdatePlayback(userID, DiscordPlaybackState{
		TrackTitle:     "Starlight",
		Artist:         "Muse",
		Album:          "Black Holes",
		AlbumMBID:      "mbid-rg-1",
		PublicCoverURL: "https://music.example.com/cover.jpg",
		DurationMs:     240_000,
		PositionMs:     10_000,
		Playing:        true,
	})

	_ = gw.waitForOp(t, discordOpIdentify, 3*time.Second)
	f1 := gw.waitForOp(t, discordOpPresenceUpdate, 3*time.Second)
	var p1 struct {
		Activities []struct {
			ApplicationID     string            `json:"application_id"`
			Name              string            `json:"name"`
			Type              int               `json:"type"`
			StatusDisplayType int               `json:"status_display_type"`
			Details           string            `json:"details"`
			State             string            `json:"state"`
			Timestamps        map[string]int64  `json:"timestamps"`
			Assets            map[string]string `json:"assets"`
		} `json:"activities"`
	}
	if err := json.Unmarshal(f1.D, &p1); err != nil || len(p1.Activities) != 1 {
		t.Fatalf("decode p1: err=%v raw=%s", err, f1.D)
	}
	act := p1.Activities[0]
	if act.ApplicationID != customClientID || act.Type != 0 || act.StatusDisplayType != 2 {
		t.Fatalf("unexpected act metadata: %+v", act)
	}
	if len(act.Timestamps) != 0 {
		t.Fatalf("expected timestamps omitted when showTimestamps=false, got %+v", act.Timestamps)
	}
	wantAsset := "mp:external/abc123/https/cdn.example.com/cover.jpg"
	if act.Assets["large_image"] != wantAsset {
		t.Fatalf("large_image = %q, want %q", act.Assets["large_image"], wantAsset)
	}
	if gotAuth, _ := lastAuthHeader.Load().(string); gotAuth != "legacy-token-123" {
		t.Fatalf("external-assets Authorization = %q, want legacy-token-123", gotAuth)
	}
	if gotURL, _ := lastExternalURL.Load().(string); gotURL != "https://coverartarchive.org/release/r1/front-500.jpg" {
		t.Fatalf("external-assets URL = %q, want CAA 500px URL", gotURL)
	}

	// Send paused state with ShowWhenPaused=true -> should keep activity with small_image="paused" and hit external-assets cache (no new call).
	mgr.UpdatePlayback(userID, DiscordPlaybackState{
		TrackTitle:     "Starlight",
		Artist:         "Muse",
		Album:          "Black Holes",
		AlbumMBID:      "mbid-rg-1",
		PublicCoverURL: "https://music.example.com/cover.jpg",
		DurationMs:     240_000,
		PositionMs:     15_000,
		Playing:        false,
	})
	f2 := gw.waitForOp(t, discordOpPresenceUpdate, 3*time.Second)
	var p2 struct {
		Activities []struct {
			Timestamps map[string]int64  `json:"timestamps"`
			Assets     map[string]string `json:"assets"`
		} `json:"activities"`
	}
	if err := json.Unmarshal(f2.D, &p2); err != nil || len(p2.Activities) != 1 {
		t.Fatalf("decode p2: err=%v raw=%s", err, f2.D)
	}
	if p2.Activities[0].Assets["small_image"] != "paused" || p2.Activities[0].Assets["small_text"] != "Paused" {
		t.Fatalf("expected paused small asset, got %+v", p2.Activities[0].Assets)
	}
	if externalAssetsCalls.Load() != 1 {
		t.Fatalf("expected external-assets to be cached (1 call), got %d", externalAssetsCalls.Load())
	}

	// Now set ShowWhenPaused=false and send paused state -> should emit empty activities: [].
	showPaused = false
	if _, err := mgr.SaveConfig(ctx, userID, DiscordPresenceUpdateRequest{ShowWhenPaused: &showPaused}); err != nil {
		t.Fatalf("SaveConfig showWhenPaused=false: %v", err)
	}
	mgr.UpdatePlayback(userID, DiscordPlaybackState{
		TrackTitle: "Starlight",
		Artist:     "Muse",
		Playing:    false,
	})
	f3 := gw.waitForOp(t, discordOpPresenceUpdate, 3*time.Second)
	var p3 struct {
		Activities []any `json:"activities"`
	}
	if err := json.Unmarshal(f3.D, &p3); err != nil {
		t.Fatalf("decode p3: %v", err)
	}
	if len(p3.Activities) != 0 {
		t.Fatalf("expected empty activities when showWhenPaused=false, got %+v", p3.Activities)
	}
}

func TestDiscordRemoteAuthV2QRFlow(t *testing.T) {
	if err := subsonic.InitMasterKey(""); err != nil {
		t.Fatalf("InitMasterKey: %v", err)
	}
	store := openIntegrationsTestStore(t)
	ctx := context.Background()

	userID := "user-discord-qr"
	if err := store.Users.CreateUser(ctx, &db.UserModel{
		ID:        userID,
		UserName:  "discord-qr",
		Name:      "Discord QR",
		Password:  "enc",
		CreatedAt: time.Now(),
		UpdatedAt: time.Now(),
	}); err != nil {
		t.Fatalf("CreateUser: %v", err)
	}

	const expectedToken = "qr-obtained-discord-token-98765"
	const expectedTicket = "remote-auth-ticket-xyz"
	const expectedFingerprint = "fp-1234567890"

	var pubKeyMu sync.Mutex
	var clientPubKey *rsa.PublicKey
	proceedTicket := make(chan struct{})
	proceedLogin := make(chan struct{})

	upgrader := websocket.Upgrader{CheckOrigin: func(r *http.Request) bool { return true }}
	mockAuthWS := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Origin") != "https://discord.com" {
			http.Error(w, "bad origin", http.StatusForbidden)
			return
		}
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()

		// 1. Send hello.
		_ = conn.WriteJSON(map[string]any{
			"op":                 "hello",
			"heartbeat_interval": 30000,
		})

		// 2. Read init.
		_, raw, err := conn.ReadMessage()
		if err != nil {
			return
		}
		var initMsg struct {
			Op               string `json:"op"`
			EncodedPublicKey string `json:"encoded_public_key"`
		}
		if err := json.Unmarshal(raw, &initMsg); err != nil || initMsg.Op != "init" {
			return
		}
		pubDER, err := base64.StdEncoding.DecodeString(initMsg.EncodedPublicKey)
		if err != nil {
			return
		}
		pubAny, err := x509.ParsePKIXPublicKey(pubDER)
		if err != nil {
			return
		}
		pub := pubAny.(*rsa.PublicKey)
		pubKeyMu.Lock()
		clientPubKey = pub
		pubKeyMu.Unlock()

		// 3. Send nonce_proof challenge.
		nonce := []byte("super-random-nonce-bytes-32-long")
		encNonce, err := rsa.EncryptOAEP(sha256.New(), rand.Reader, pub, nonce, nil)
		if err != nil {
			return
		}
		_ = conn.WriteJSON(map[string]any{
			"op":              "nonce_proof",
			"encrypted_nonce": base64.StdEncoding.EncodeToString(encNonce),
		})

		// 4. Verify client's nonce_proof response.
		_, raw, err = conn.ReadMessage()
		if err != nil {
			return
		}
		var proofMsg struct {
			Op    string `json:"op"`
			Proof string `json:"proof"`
		}
		if err := json.Unmarshal(raw, &proofMsg); err != nil || proofMsg.Op != "nonce_proof" {
			return
		}
		sum := sha256.Sum256(nonce)
		wantProof := base64.RawURLEncoding.EncodeToString(sum[:])
		if proofMsg.Proof != wantProof {
			return
		}

		// 5. Send pending_remote_init.
		_ = conn.WriteJSON(map[string]any{
			"op":          "pending_remote_init",
			"fingerprint": expectedFingerprint,
		})

		// 6. Wait for test to trigger scan -> send pending_ticket.
		<-proceedTicket
		encUser, _ := rsa.EncryptOAEP(sha256.New(), rand.Reader, pub, []byte("123456:0:avatarhash:alice_music"), nil)
		_ = conn.WriteJSON(map[string]any{
			"op":                     "pending_ticket",
			"encrypted_user_payload": base64.StdEncoding.EncodeToString(encUser),
		})

		// 7. Wait for test to trigger confirm -> send pending_login.
		<-proceedLogin
		_ = conn.WriteJSON(map[string]any{
			"op":     "pending_login",
			"ticket": expectedTicket,
		})

		// Keep reading until client closes.
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	}))
	defer mockAuthWS.Close()

	mockLoginHTTP := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Ticket string `json:"ticket"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Ticket != expectedTicket {
			http.Error(w, "bad ticket", http.StatusBadRequest)
			return
		}
		pubKeyMu.Lock()
		pub := clientPubKey
		pubKeyMu.Unlock()
		encTok, err := rsa.EncryptOAEP(sha256.New(), rand.Reader, pub, []byte(expectedToken), nil)
		if err != nil {
			http.Error(w, "encrypt failed", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{
			"encrypted_token": base64.StdEncoding.EncodeToString(encTok),
		})
	}))
	defer mockLoginHTTP.Close()

	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	mgr := NewDiscordPresenceManager(store.Users, log)
	mgr.SetRemoteAuthGatewayURL("ws" + strings.TrimPrefix(mockAuthWS.URL, "http"))
	mgr.SetRemoteAuthLoginURL(mockLoginHTTP.URL)
	defer mgr.Close()

	snap, err := mgr.StartQRSession(ctx, userID)
	if err != nil {
		t.Fatalf("StartQRSession: %v", err)
	}
	if snap.Status != DiscordQRStatusPending || snap.QRURL != "https://discord.com/ra/"+expectedFingerprint {
		t.Fatalf("unexpected initial QR snapshot: %+v", snap)
	}

	// Ownership check: another user must not see this session.
	if _, ok := mgr.GetQRSessionStatus("other-user", snap.SessionID); ok {
		t.Fatalf("expected GetQRSessionStatus to reject another user")
	}

	// Trigger scan -> wait for status="scanned" and username="alice_music".
	close(proceedTicket)
	deadline := time.Now().Add(3 * time.Second)
	for {
		cur, ok := mgr.GetQRSessionStatus(userID, snap.SessionID)
		if ok && cur.Status == DiscordQRStatusScanned {
			if cur.Username != "alice_music" {
				t.Fatalf("scanned username = %q, want alice_music", cur.Username)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for scanned status, last=%+v", cur)
		}
		time.Sleep(15 * time.Millisecond)
	}

	// Trigger login -> wait for status="completed" and verify token saved encrypted & enabled=true.
	close(proceedLogin)
	deadline = time.Now().Add(3 * time.Second)
	for {
		cur, ok := mgr.GetQRSessionStatus(userID, snap.SessionID)
		if ok && cur.Status == DiscordQRStatusCompleted {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for completed status, last=%+v", cur)
		}
		time.Sleep(15 * time.Millisecond)
	}

	cfg, err := mgr.GetConfig(ctx, userID)
	if err != nil {
		t.Fatalf("GetConfig after QR: %v", err)
	}
	if !cfg.Enabled || !cfg.HasToken {
		t.Fatalf("expected enabled=true, hasToken=true after QR login, got %+v", cfg)
	}
	rawProp, _ := store.Users.GetUserProp(ctx, userID, DiscordPresencePropKey)
	if strings.Contains(rawProp, expectedToken) {
		t.Fatalf("QR token was stored in plaintext!")
	}
}

// R3-O3: Cancelling a QR session while completeQRLogin is in-flight must abort the HTTP exchange,
// never persist the token, and never clobber DiscordQRStatusCancelled.
func TestDiscordQRCancelDuringLoginDoesNotSaveTokenOrClobberStatus(t *testing.T) {
	if err := subsonic.InitMasterKey(""); err != nil {
		t.Fatalf("InitMasterKey: %v", err)
	}
	store := openIntegrationsTestStore(t)
	ctx := context.Background()

	userID := "user-discord-qr-cancel"
	if err := store.Users.CreateUser(ctx, &db.UserModel{
		ID:        userID,
		UserName:  "discord-qr-cancel",
		Name:      "Discord QR Cancel",
		Password:  "enc",
		CreatedAt: time.Now(),
		UpdatedAt: time.Now(),
	}); err != nil {
		t.Fatalf("CreateUser: %v", err)
	}

	var pubKeyMu sync.Mutex
	var clientPubKey *rsa.PublicKey
	proceedLogin := make(chan struct{})
	loginStarted := make(chan struct{})
	loginCtxCancelled := make(chan struct{}, 1)
	releaseLogin := make(chan struct{})

	upgrader := websocket.Upgrader{CheckOrigin: func(r *http.Request) bool { return true }}
	mockAuthWS := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()

		_ = conn.WriteJSON(map[string]any{"op": "hello", "heartbeat_interval": 30000})
		_, raw, err := conn.ReadMessage()
		if err != nil {
			return
		}
		var initMsg struct {
			EncodedPublicKey string `json:"encoded_public_key"`
		}
		if err := json.Unmarshal(raw, &initMsg); err != nil {
			return
		}
		pubDER, _ := base64.StdEncoding.DecodeString(initMsg.EncodedPublicKey)
		pubAny, _ := x509.ParsePKIXPublicKey(pubDER)
		pub := pubAny.(*rsa.PublicKey)
		pubKeyMu.Lock()
		clientPubKey = pub
		pubKeyMu.Unlock()

		nonce := []byte("cancel-test-nonce-bytes-32-long!")
		encNonce, _ := rsa.EncryptOAEP(sha256.New(), rand.Reader, pub, nonce, nil)
		_ = conn.WriteJSON(map[string]any{
			"op":              "nonce_proof",
			"encrypted_nonce": base64.StdEncoding.EncodeToString(encNonce),
		})
		if _, _, err := conn.ReadMessage(); err != nil {
			return
		}
		_ = conn.WriteJSON(map[string]any{
			"op":          "pending_remote_init",
			"fingerprint": "fp-cancel-test",
		})
		<-proceedLogin
		_ = conn.WriteJSON(map[string]any{
			"op":     "pending_login",
			"ticket": "ticket-cancel-race",
		})
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	}))
	defer mockAuthWS.Close()

	mockLoginHTTP := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		close(loginStarted)
		select {
		case <-r.Context().Done():
			select {
			case loginCtxCancelled <- struct{}{}:
			default:
			}
		case <-releaseLogin:
		}
		pubKeyMu.Lock()
		pub := clientPubKey
		pubKeyMu.Unlock()
		encTok, _ := rsa.EncryptOAEP(sha256.New(), rand.Reader, pub, []byte("should-never-be-saved"), nil)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{
			"encrypted_token": base64.StdEncoding.EncodeToString(encTok),
		})
	}))
	defer mockLoginHTTP.Close()

	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	mgr := NewDiscordPresenceManager(store.Users, log)
	mgr.SetRemoteAuthGatewayURL("ws" + strings.TrimPrefix(mockAuthWS.URL, "http"))
	mgr.SetRemoteAuthLoginURL(mockLoginHTTP.URL)
	defer mgr.Close()

	snap, err := mgr.StartQRSession(ctx, userID)
	if err != nil {
		t.Fatalf("StartQRSession: %v", err)
	}

	close(proceedLogin)
	select {
	case <-loginStarted:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for login HTTP request to start")
	}

	// Cancel while completeQRLogin is in-flight.
	cancelledSnap, ok := mgr.CancelQRSession(userID, snap.SessionID)
	if !ok || cancelledSnap.Status != DiscordQRStatusCancelled {
		t.Fatalf("CancelQRSession = (%+v, %v), want status=cancelled", cancelledSnap, ok)
	}

	// Verify the in-flight HTTP request context was cancelled promptly.
	select {
	case <-loginCtxCancelled:
	case <-time.After(3 * time.Second):
		close(releaseLogin)
		t.Fatalf("expected completeQRLogin HTTP request context to be cancelled on CancelQRSession")
	}

	// Wait briefly for runQRSession to finish handling the error from completeQRLogin.
	time.Sleep(100 * time.Millisecond)

	cur, ok := mgr.GetQRSessionStatus(userID, snap.SessionID)
	if !ok {
		t.Fatalf("GetQRSessionStatus returned ok=false")
	}
	if cur.Status != DiscordQRStatusCancelled {
		t.Fatalf("QR session status clobbered after cancel: got %q (err=%q), want %q", cur.Status, cur.Error, DiscordQRStatusCancelled)
	}

	cfg, err := mgr.GetConfig(ctx, userID)
	if err != nil {
		t.Fatalf("GetConfig: %v", err)
	}
	if cfg.HasToken || cfg.Enabled {
		t.Fatalf("expected cancelled QR login not to save token, got %+v", cfg)
	}
}

// R3-O1: StartQRSession racing with Close must not panic on WaitGroup Add/Wait or leak goroutines.
func TestDiscordQRStartRacingWithClose(t *testing.T) {
	store := openIntegrationsTestStore(t)
	dialEntered := make(chan struct{})
	releaseDial := make(chan struct{})

	upgrader := websocket.Upgrader{CheckOrigin: func(r *http.Request) bool { return true }}
	mockWS := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(dialEntered)
		<-releaseDial
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	}))
	defer mockWS.Close()

	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	mgr := NewDiscordPresenceManager(store.Users, log)
	mgr.SetRemoteAuthGatewayURL("ws" + strings.TrimPrefix(mockWS.URL, "http"))

	startErrCh := make(chan error, 1)
	go func() {
		_, err := mgr.StartQRSession(context.Background(), "user-close-race")
		startErrCh <- err
	}()

	select {
	case <-dialEntered:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for dial to reach mock WS")
	}

	// Close the manager while DialContext is in-flight, then allow DialContext to succeed.
	mgr.Close()
	close(releaseDial)

	select {
	case err := <-startErrCh:
		if err == nil {
			t.Fatalf("expected StartQRSession to fail after Close(), got nil")
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("StartQRSession hung after Close()")
	}
}

func TestFormatDiscordArtist(t *testing.T) {
	tests := []struct {
		name          string
		displayArtist string
		artists       []string
		fallback      string
		want          string
	}{
		{
			name:          "prefers displayArtist over artists and fallback",
			displayArtist: "  Lady Gaga & Bruno Mars  ",
			artists:       []string{"Lady Gaga", "Bruno Mars"},
			fallback:      "Lady Gaga",
			want:          "Lady Gaga & Bruno Mars",
		},
		{
			name:          "single artist in list",
			displayArtist: "",
			artists:       []string{"Radiohead"},
			fallback:      "Fallback",
			want:          "Radiohead",
		},
		{
			name:          "two artists joined with ampersand",
			displayArtist: "",
			artists:       []string{"Lady Gaga", "Bruno Mars"},
			fallback:      "Lady Gaga",
			want:          "Lady Gaga & Bruno Mars",
		},
		{
			name:          "three artists joined with comma and ampersand",
			displayArtist: "",
			artists:       []string{"Artist A", "Artist B", "Artist C"},
			fallback:      "Artist A",
			want:          "Artist A, Artist B & Artist C",
		},
		{
			name:          "filters blank and duplicate artist names",
			displayArtist: "   ",
			artists:       []string{"", "  ", "Daft Punk", "daft punk", "Pharrell Williams", "Nile Rodgers"},
			fallback:      "Daft Punk",
			want:          "Daft Punk, Pharrell Williams & Nile Rodgers",
		},
		{
			name:          "falls back to primary artist when display and list empty",
			displayArtist: "",
			artists:       []string{"", "   "},
			fallback:      "  Queen  ",
			want:          "Queen",
		},
		{
			name:          "all empty returns empty",
			displayArtist: "",
			artists:       nil,
			fallback:      "",
			want:          "",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := FormatDiscordArtist(tc.displayArtist, tc.artists, tc.fallback)
			if got != tc.want {
				t.Fatalf("FormatDiscordArtist(%q, %v, %q) = %q, want %q", tc.displayArtist, tc.artists, tc.fallback, got, tc.want)
			}
			st := DiscordPlaybackState{
				DisplayArtist: tc.displayArtist,
				Artists:       tc.artists,
				Artist:        tc.fallback,
			}
			if st.FormattedArtist() != tc.want {
				t.Fatalf("FormattedArtist() = %q, want %q", st.FormattedArtist(), tc.want)
			}
		})
	}
}

func TestDiscordPresenceMultiArtistPayload(t *testing.T) {
	if err := subsonic.InitMasterKey(""); err != nil {
		t.Fatalf("InitMasterKey: %v", err)
	}
	store := openIntegrationsTestStore(t)
	ctx := context.Background()

	userID := "user-discord-multiartist"
	if err := store.Users.CreateUser(ctx, &db.UserModel{
		ID:        userID,
		UserName:  "discord-multi",
		Name:      "Discord Multi",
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
	mgr.SetMinUpdateInterval(10 * time.Millisecond)
	defer mgr.Close()

	enabled := true
	tok := "multi-artist-token"
	imgNone := "none"
	if _, err := mgr.SaveConfig(ctx, userID, DiscordPresenceUpdateRequest{
		Enabled:       &enabled,
		Token:         &tok,
		ImagePriority: &imgNone,
	}); err != nil {
		t.Fatalf("SaveConfig: %v", err)
	}

	// 1. DisplayArtist present -> used as state.
	mgr.UpdatePlayback(userID, DiscordPlaybackState{
		TrackTitle:    "Die With A Smile",
		Artist:        "Lady Gaga",
		DisplayArtist: "Lady Gaga & Bruno Mars",
		Artists:       []string{"Lady Gaga", "Bruno Mars"},
		Album:         "Mayhem",
		DurationMs:    251_000,
		Playing:       true,
	})

	_ = gw.waitForOp(t, discordOpIdentify, 3*time.Second)
	f1 := gw.waitForOp(t, discordOpPresenceUpdate, 3*time.Second)
	var p1 struct {
		Activities []struct {
			Details string `json:"details"`
			State   string `json:"state"`
		} `json:"activities"`
	}
	if err := json.Unmarshal(f1.D, &p1); err != nil || len(p1.Activities) != 1 {
		t.Fatalf("decode p1: err=%v raw=%s", err, f1.D)
	}
	if p1.Activities[0].State != "Lady Gaga & Bruno Mars" {
		t.Fatalf("p1 state = %q, want %q", p1.Activities[0].State, "Lady Gaga & Bruno Mars")
	}

	// 2. DisplayArtist empty, Artists slice populated -> joined as "A, B & C".
	mgr.UpdatePlayback(userID, DiscordPlaybackState{
		TrackTitle: "Get Lucky",
		Artist:     "Daft Punk",
		Artists:    []string{"Daft Punk", "Pharrell Williams", "Nile Rodgers"},
		Album:      "Random Access Memories",
		DurationMs: 369_000,
		Playing:    true,
	})

	f2 := gw.waitForOp(t, discordOpPresenceUpdate, 3*time.Second)
	var p2 struct {
		Activities []struct {
			Details string `json:"details"`
			State   string `json:"state"`
		} `json:"activities"`
	}
	if err := json.Unmarshal(f2.D, &p2); err != nil || len(p2.Activities) != 1 {
		t.Fatalf("decode p2: err=%v raw=%s", err, f2.D)
	}
	if p2.Activities[0].State != "Daft Punk, Pharrell Williams & Nile Rodgers" {
		t.Fatalf("p2 state = %q, want %q", p2.Activities[0].State, "Daft Punk, Pharrell Williams & Nile Rodgers")
	}
}

func TestDiscordPresenceSoloHostJoinButtonAndNonHTTPSOmission(t *testing.T) {
	if err := subsonic.InitMasterKey(""); err != nil {
		t.Fatalf("InitMasterKey: %v", err)
	}
	store := openIntegrationsTestStore(t)
	ctx := context.Background()

	userID := "user-discord-solo-btn"
	if err := store.Users.CreateUser(ctx, &db.UserModel{
		ID:        userID,
		UserName:  "solo-btn-user",
		Name:      "Solo Button User",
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
	mgr.SetMinUpdateInterval(10 * time.Millisecond)
	defer mgr.Close()

	enabled := true
	showParty := true
	tok := "discord-solo-btn-token"
	imgNone := "none"
	if _, err := mgr.SaveConfig(ctx, userID, DiscordPresenceUpdateRequest{
		Enabled:          &enabled,
		Token:            &tok,
		ShowSessionParty: &showParty,
		ImagePriority:    &imgNone,
	}); err != nil {
		t.Fatalf("SaveConfig: %v", err)
	}

	type op3Activity struct {
		Party *struct {
			ID   string `json:"id"`
			Size []int  `json:"size"`
		} `json:"party"`
		Buttons  []string `json:"buttons"`
		Metadata *struct {
			ButtonURLs []string `json:"button_urls"`
		} `json:"metadata"`
	}
	decodeAct := func(f mockDiscordFrame) op3Activity {
		t.Helper()
		var p struct {
			Activities []op3Activity `json:"activities"`
		}
		if err := json.Unmarshal(f.D, &p); err != nil || len(p.Activities) != 1 {
			t.Fatalf("decode OP 3: err=%v raw=%s", err, f.D)
		}
		return p.Activities[0]
	}

	// 1. Solo host with valid HTTPS invite URL emits party [1, 2], buttons, and metadata.button_urls.
	inviteURL := "https://music.example.com/session/K7M9P2"
	mgr.UpdatePlayback(userID, DiscordPlaybackState{
		TrackTitle: "Starlight",
		Artist:     "Muse",
		DurationMs: 240_000,
		Playing:    true,
		PartyID:    "sess-solo-1",
		PartySize:  1,
		InviteURL:  inviteURL,
	})
	_ = gw.waitForOp(t, discordOpIdentify, 3*time.Second)
	act1 := decodeAct(gw.waitForOp(t, discordOpPresenceUpdate, 3*time.Second))
	if act1.Party == nil || act1.Party.ID != "sess-solo-1" || len(act1.Party.Size) != 2 || act1.Party.Size[0] != 1 || act1.Party.Size[1] != 2 {
		t.Fatalf("expected solo party [1, 2], got %+v", act1.Party)
	}
	if len(act1.Buttons) != 1 || act1.Buttons[0] != "Join Listen-Along" {
		t.Fatalf("expected Join Listen-Along button, got %+v", act1.Buttons)
	}
	if act1.Metadata == nil || len(act1.Metadata.ButtonURLs) != 1 || act1.Metadata.ButtonURLs[0] != inviteURL {
		t.Fatalf("expected metadata.button_urls=[%q], got %+v", inviteURL, act1.Metadata)
	}

	// 2. Non-HTTPS invite URL is safely omitted (and solo party without valid invite is omitted).
	mgr.UpdatePlayback(userID, DiscordPlaybackState{
		TrackTitle: "Starlight",
		Artist:     "Muse",
		DurationMs: 240_000,
		Playing:    true,
		PartyID:    "sess-solo-http",
		PartySize:  1,
		InviteURL:  "http://192.168.1.50:4533/session/K7M9P2",
	})
	act2 := decodeAct(gw.waitForOp(t, discordOpPresenceUpdate, 3*time.Second))
	if act2.Party != nil {
		t.Fatalf("expected no party for solo host with non-HTTPS URL, got %+v", act2.Party)
	}
	if len(act2.Buttons) != 0 || act2.Metadata != nil {
		t.Fatalf("expected buttons & metadata omitted for non-HTTPS URL, got buttons=%+v metadata=%+v", act2.Buttons, act2.Metadata)
	}

	// 3. Overly long HTTPS URL (> 512 chars) is safely omitted, while multi-listener party still emits.
	longURL := "https://music.example.com/session/" + strings.Repeat("A", 500)
	mgr.UpdatePlayback(userID, DiscordPlaybackState{
		TrackTitle: "Starlight",
		Artist:     "Muse",
		DurationMs: 240_000,
		Playing:    true,
		PartyID:    "sess-multi-long",
		PartySize:  3,
		InviteURL:  longURL,
	})
	act3 := decodeAct(gw.waitForOp(t, discordOpPresenceUpdate, 3*time.Second))
	if act3.Party == nil || act3.Party.ID != "sess-multi-long" || len(act3.Party.Size) != 2 || act3.Party.Size[0] != 3 || act3.Party.Size[1] != 3 {
		t.Fatalf("expected multi party [3, 3], got %+v", act3.Party)
	}
	if len(act3.Buttons) != 0 || act3.Metadata != nil {
		t.Fatalf("expected buttons & metadata omitted for >512 URL, got buttons=%+v metadata=%+v", act3.Buttons, act3.Metadata)
	}

	// 4. Disabling ShowSessionParty suppresses party, buttons, and metadata even with valid invite + multi-listener party.
	hideParty := false
	if _, err := mgr.SaveConfig(ctx, userID, DiscordPresenceUpdateRequest{
		ShowSessionParty: &hideParty,
	}); err != nil {
		t.Fatalf("SaveConfig disable ShowSessionParty: %v", err)
	}
	mgr.UpdatePlayback(userID, DiscordPlaybackState{
		TrackTitle: "Hysteria",
		Artist:     "Muse",
		DurationMs: 227_000,
		Playing:    true,
		PartyID:    "sess-hidden",
		PartySize:  3,
		InviteURL:  inviteURL,
	})
	act4 := decodeAct(gw.waitForOp(t, discordOpPresenceUpdate, 3*time.Second))
	if act4.Party != nil || len(act4.Buttons) != 0 || act4.Metadata != nil {
		t.Fatalf("expected party, buttons, and metadata suppressed when ShowSessionParty=false, got party=%+v buttons=%+v metadata=%+v",
			act4.Party, act4.Buttons, act4.Metadata)
	}
}
