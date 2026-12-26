package server

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/pulsar-dt/onzoku/internal/db"
	"github.com/pulsar-dt/onzoku/internal/integrations"
	"github.com/pulsar-dt/onzoku/internal/types"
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
		"imagePriority":    "none",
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

func TestSharedSessionShowInDiscordRPCToggleAndSync(t *testing.T) {
	srv := newTestServer(t)
	defer srv.Shutdown()

	op3Ch := make(chan map[string]any, 16)
	upgrader := websocket.Upgrader{CheckOrigin: func(r *http.Request) bool { return true }}
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		_ = conn.WriteJSON(map[string]any{"op": 10, "d": map[string]any{"heartbeat_interval": 10000}})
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
	srv.discordPresence.SetMinUpdateInterval(15 * time.Millisecond)

	ctx := context.Background()
	admin, err := srv.store.Users.GetUserByUsername(ctx, "admin")
	if err != nil || admin == nil {
		t.Fatalf("GetUserByUsername admin: %v", err)
	}
	libID, err := srv.store.Core.CreateLibrary(ctx, "Music", t.TempDir())
	if err != nil {
		t.Fatalf("CreateLibrary: %v", err)
	}
	_ = srv.store.Users.GrantLibraryAccess(ctx, admin.ID, libID)
	if err := srv.store.Tracks.CreateTrack(ctx, &db.TrackModel{
		ID:        "sess-rpc-track-1",
		Title:     "Time",
		Artist:    "Pink Floyd",
		Album:     "Dark Side of the Moon",
		Duration:  413,
		Path:      "/music/time.flac",
		Suffix:    "flac",
		LibraryID: sql.NullInt64{Int64: int64(libID), Valid: true},
		Lyrics:    []byte("[]"),
	}); err != nil {
		t.Fatalf("CreateTrack: %v", err)
	}

	// Enable Discord presence for admin.
	enabled := true
	showParty := true
	tok := "discord-sess-token"
	imgNone := "none"
	if _, err := srv.discordPresence.SaveConfig(ctx, admin.ID, integrations.DiscordPresenceUpdateRequest{
		Enabled:          &enabled,
		Token:            &tok,
		ShowSessionParty: &showParty,
		ImagePriority:    &imgNone,
	}); err != nil {
		t.Fatalf("SaveConfig: %v", err)
	}

	// Create session with default showInDiscordRpc (should be false) and allowOthers=true.
	allowOthers := true
	playing := true
	sess, _, err := srv.sharedSessions.Create("admin", CreateSessionRequest{
		Name:        "Party Room",
		DeviceID:    "dev-host",
		Queue:       []string{"sess-rpc-track-1"},
		Playing:     &playing,
		AllowOthers: &allowOthers,
	})
	if err != nil {
		t.Fatalf("Create session: %v", err)
	}
	if sess.ShowInDiscordRPC {
		t.Fatalf("expected showInDiscordRpc default false, got true")
	}

	// Second user joins the session.
	sess, _, err = srv.sharedSessions.Join("bob", JoinSessionRequest{
		SessionID: sess.ID,
		DeviceID:  "dev-bob",
	})
	if err != nil {
		t.Fatalf("Join bob: %v", err)
	}

	// Non-owner cannot toggle setDiscordRpc.
	trVal := true
	if _, _, err := srv.sharedSessions.ExecuteCommand("bob", SessionCommandRequest{
		SessionID:        sess.ID,
		Command:          "setDiscordRpc",
		ShowInDiscordRPC: &trVal,
	}); err != errSessionForbidden {
		t.Fatalf("expected errSessionForbidden for non-owner setDiscordRpc, got %v", err)
	}

	// With showInDiscordRpc=false, syncDiscordPresenceForSession must NOT include party.
	srv.syncDiscordPresenceForSession(ctx, sess)
	select {
	case msg := <-op3Ch:
		b, _ := json.Marshal(msg)
		if strings.Contains(string(b), `"party"`) {
			t.Fatalf("expected no party when showInDiscordRpc=false, got: %s", b)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for OP 3 with showInDiscordRpc=false")
	}

	// Owner toggles setDiscordRpc=true -> revision bumps and sync emits party.
	prevRev := sess.Revision
	sess, _, err = srv.sharedSessions.ExecuteCommand("admin", SessionCommandRequest{
		SessionID:        sess.ID,
		Command:          "setDiscordRpc",
		ShowInDiscordRPC: &trVal,
	})
	if err != nil {
		t.Fatalf("owner setDiscordRpc: %v", err)
	}
	if !sess.ShowInDiscordRPC || sess.Revision != prevRev+1 {
		t.Fatalf("unexpected session after setDiscordRpc: show=%v rev=%d (prev=%d)", sess.ShowInDiscordRPC, sess.Revision, prevRev)
	}

	srv.syncDiscordPresenceForSession(ctx, sess)
	select {
	case msg := <-op3Ch:
		b, _ := json.Marshal(msg)
		if !strings.Contains(string(b), `"party"`) || !strings.Contains(string(b), sess.ID) {
			t.Fatalf("expected party with sessionId when showInDiscordRpc=true, got: %s", b)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for OP 3 with showInDiscordRpc=true")
	}
}

func TestDiscordPresenceQREndpoints(t *testing.T) {
	srv := newTestServer(t)
	defer srv.Shutdown()

	_, bobKey, _ := seedLibraryUser(t, srv, "qrbob", false)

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
		_ = json.Unmarshal(raw, &initMsg)
		pubDER, _ := base64.StdEncoding.DecodeString(initMsg.EncodedPublicKey)
		pubAny, _ := x509.ParsePKIXPublicKey(pubDER)
		pub := pubAny.(*rsa.PublicKey)

		nonce := []byte("http-qr-test-nonce")
		encNonce, _ := rsa.EncryptOAEP(sha256.New(), rand.Reader, pub, nonce, nil)
		_ = conn.WriteJSON(map[string]any{
			"op":              "nonce_proof",
			"encrypted_nonce": base64.StdEncoding.EncodeToString(encNonce),
		})
		_, _, err = conn.ReadMessage()
		if err != nil {
			return
		}
		_ = conn.WriteJSON(map[string]any{
			"op":          "pending_remote_init",
			"fingerprint": "http-fp-999",
		})
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	}))
	defer mockAuthWS.Close()

	srv.discordPresence.SetRemoteAuthGatewayURL("ws" + strings.TrimPrefix(mockAuthWS.URL, "http"))

	router := srv.Router()
	call := func(method, path, authQS string, body any) *httptest.ResponseRecorder {
		t.Helper()
		var buf bytes.Buffer
		if body != nil {
			_ = json.NewEncoder(&buf).Encode(body)
		}
		sep := "?"
		if strings.Contains(path, "?") {
			sep = "&"
		}
		req := httptest.NewRequest(method, "http://localhost"+path+sep+authQS+"&v=1.16.1&c=test&f=json", &buf)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		return w
	}

	adminAuth := "u=admin&p=password"
	bobAuth := "apiKey=" + bobKey

	// 1. POST /rest/onzoku/discordPresence/qr/start
	startRec := call(http.MethodPost, "/rest/onzoku/discordPresence/qr/start", adminAuth, nil)
	if startRec.Code != http.StatusOK {
		t.Fatalf("qr/start status=%d body=%s", startRec.Code, startRec.Body.String())
	}
	var startResp types.Response
	if err := json.Unmarshal(startRec.Body.Bytes(), &startResp); err != nil {
		t.Fatalf("decode qr/start: %v", err)
	}
	qr := startResp.SubsonicResponse.DiscordQR
	if startResp.SubsonicResponse.Status != "ok" || qr == nil || qr.SessionID == "" || qr.QRURL != "https://discord.com/ra/http-fp-999" {
		t.Fatalf("unexpected qr/start response: %+v", startResp.SubsonicResponse)
	}

	// 2. GET /rest/onzoku/discordPresence/qr/status as owner -> ok.
	statusRec := call(http.MethodGet, "/rest/onzoku/discordPresence/qr/status?sessionId="+qr.SessionID, adminAuth, nil)
	var statusResp types.Response
	if err := json.Unmarshal(statusRec.Body.Bytes(), &statusResp); err != nil {
		t.Fatalf("decode qr/status: %v", err)
	}
	if statusResp.SubsonicResponse.Status != "ok" || statusResp.SubsonicResponse.DiscordQR == nil || statusResp.SubsonicResponse.DiscordQR.Status != "pending" {
		t.Fatalf("unexpected qr/status response: %+v", statusResp.SubsonicResponse)
	}

	// 3. GET /rest/onzoku/discordPresence/qr/status as different user -> not found.
	bobRec := call(http.MethodGet, "/rest/onzoku/discordPresence/qr/status?sessionId="+qr.SessionID, bobAuth, nil)
	var bobResp types.Response
	_ = json.Unmarshal(bobRec.Body.Bytes(), &bobResp)
	if bobResp.SubsonicResponse.Status != "failed" || bobResp.SubsonicResponse.Error == nil {
		t.Fatalf("expected failed status for other user's QR session, got: %+v", bobResp.SubsonicResponse)
	}

	// 4. POST /rest/onzoku/discordPresence/qr/cancel as owner -> cancelled.
	cancelRec := call(http.MethodPost, "/rest/onzoku/discordPresence/qr/cancel", adminAuth, map[string]string{
		"sessionId": qr.SessionID,
	})
	var cancelResp types.Response
	if err := json.Unmarshal(cancelRec.Body.Bytes(), &cancelResp); err != nil {
		t.Fatalf("decode qr/cancel: %v", err)
	}
	if cancelResp.SubsonicResponse.Status != "ok" || cancelResp.SubsonicResponse.DiscordQR == nil || cancelResp.SubsonicResponse.DiscordQR.Status != "cancelled" {
		t.Fatalf("unexpected qr/cancel response: %+v", cancelResp.SubsonicResponse)
	}
}

func TestDiscordPresenceMultiArtistTrackState(t *testing.T) {
	srv := newTestServer(t)
	defer srv.Shutdown()

	op3Ch := make(chan map[string]any, 16)
	upgrader := websocket.Upgrader{CheckOrigin: func(r *http.Request) bool { return true }}
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		_ = conn.WriteJSON(map[string]any{"op": 10, "d": map[string]any{"heartbeat_interval": 10000}})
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
	srv.discordPresence.SetMinUpdateInterval(10 * time.Millisecond)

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

	// Track 1: has DisplayArtist + ArtistsJSON.
	if err := srv.store.Tracks.CreateTrack(ctx, &db.TrackModel{
		ID:            "multi-artist-track-1",
		Title:         "Die With A Smile",
		Artist:        "Lady Gaga",
		DisplayArtist: "Lady Gaga & Bruno Mars",
		ArtistsJSON: db.JSONSlice[types.ArtistID3]{
			{ID: "ar-1", Name: "Lady Gaga"},
			{ID: "ar-2", Name: "Bruno Mars"},
		},
		Album:     "Mayhem",
		Duration:  251,
		Path:      "/music/dwas.flac",
		Suffix:    "flac",
		LibraryID: sql.NullInt64{Int64: int64(libID), Valid: true},
		Lyrics:    []byte("[]"),
	}); err != nil {
		t.Fatalf("CreateTrack 1: %v", err)
	}

	// Track 2: empty DisplayArtist, populated ArtistsJSON (3 artists).
	if err := srv.store.Tracks.CreateTrack(ctx, &db.TrackModel{
		ID:     "multi-artist-track-2",
		Title:  "Get Lucky",
		Artist: "Daft Punk",
		ArtistsJSON: db.JSONSlice[types.ArtistID3]{
			{ID: "ar-3", Name: "Daft Punk"},
			{ID: "ar-4", Name: "Pharrell Williams"},
			{ID: "ar-5", Name: "Nile Rodgers"},
		},
		Album:     "Random Access Memories",
		Duration:  369,
		Path:      "/music/get-lucky.flac",
		Suffix:    "flac",
		LibraryID: sql.NullInt64{Int64: int64(libID), Valid: true},
		Lyrics:    []byte("[]"),
	}); err != nil {
		t.Fatalf("CreateTrack 2: %v", err)
	}

	enabled := true
	tok := "discord-multi-server-token"
	imgNone := "none"
	if _, err := srv.discordPresence.SaveConfig(ctx, admin.ID, integrations.DiscordPresenceUpdateRequest{
		Enabled:       &enabled,
		Token:         &tok,
		ImagePriority: &imgNone,
	}); err != nil {
		t.Fatalf("SaveConfig: %v", err)
	}

	waitForState := func(wantDetails, wantState string) {
		t.Helper()
		select {
		case msg := <-op3Ch:
			b, _ := json.Marshal(msg)
			var frame struct {
				D struct {
					Activities []struct {
						Details string `json:"details"`
						State   string `json:"state"`
					} `json:"activities"`
				} `json:"d"`
			}
			if err := json.Unmarshal(b, &frame); err != nil || len(frame.D.Activities) != 1 {
				t.Fatalf("unexpected OP 3 frame: %s", b)
			}
			act := frame.D.Activities[0]
			if act.Details != wantDetails || act.State != wantState {
				t.Fatalf("OP 3 activity = (%q, %q), want (%q, %q)", act.Details, act.State, wantDetails, wantState)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("timed out waiting for OP 3 (%q / %q)", wantDetails, wantState)
		}
	}

	srv.notifyDiscordTrackPlayback(ctx, admin.ID, "multi-artist-track-1", 0, true)
	waitForState("Die With A Smile", "Lady Gaga & Bruno Mars")

	srv.notifyDiscordTrackPlayback(ctx, admin.ID, "multi-artist-track-2", 0, true)
	waitForState("Get Lucky", "Daft Punk, Pharrell Williams & Nile Rodgers")
}

func TestSharedSessionSoloHostDiscordRPCJoinButton(t *testing.T) {
	srv := newTestServer(t)
	defer srv.Shutdown()

	op3Ch := make(chan map[string]any, 16)
	upgrader := websocket.Upgrader{CheckOrigin: func(r *http.Request) bool { return true }}
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		_ = conn.WriteJSON(map[string]any{"op": 10, "d": map[string]any{"heartbeat_interval": 10000}})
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
	srv.discordPresence.SetMinUpdateInterval(10 * time.Millisecond)
	srv.config.PublicURL = "https://music.example.com/"

	ctx := context.Background()
	admin, err := srv.store.Users.GetUserByUsername(ctx, "admin")
	if err != nil || admin == nil {
		t.Fatalf("GetUserByUsername admin: %v", err)
	}
	libID, err := srv.store.Core.CreateLibrary(ctx, "Music", t.TempDir())
	if err != nil {
		t.Fatalf("CreateLibrary: %v", err)
	}
	_ = srv.store.Users.GrantLibraryAccess(ctx, admin.ID, libID)
	if err := srv.store.Tracks.CreateTrack(ctx, &db.TrackModel{
		ID:        "solo-btn-track-1",
		Title:     "Starlight",
		Artist:    "Muse",
		Album:     "Black Holes",
		Duration:  240,
		Path:      "/music/starlight.flac",
		Suffix:    "flac",
		LibraryID: sql.NullInt64{Int64: int64(libID), Valid: true},
		Lyrics:    []byte("[]"),
	}); err != nil {
		t.Fatalf("CreateTrack: %v", err)
	}

	enabled := true
	showParty := true
	tok := "discord-solo-sess-token"
	imgNone := "none"
	if _, err := srv.discordPresence.SaveConfig(ctx, admin.ID, integrations.DiscordPresenceUpdateRequest{
		Enabled:          &enabled,
		Token:            &tok,
		ShowSessionParty: &showParty,
		ImagePriority:    &imgNone,
	}); err != nil {
		t.Fatalf("SaveConfig: %v", err)
	}

	// Create solo shareable session (only 1 device: admin) and enable ShowInDiscordRPC.
	allowOthers := true
	playing := true
	sess, _, err := srv.sharedSessions.Create("admin", CreateSessionRequest{
		Name:        "Solo Host Room",
		DeviceID:    "dev-solo-host",
		Queue:       []string{"solo-btn-track-1"},
		Playing:     &playing,
		AllowOthers: &allowOthers,
	})
	if err != nil {
		t.Fatalf("Create session: %v", err)
	}
	trVal := true
	sess, _, err = srv.sharedSessions.ExecuteCommand("admin", SessionCommandRequest{
		SessionID:        sess.ID,
		Command:          "setDiscordRpc",
		ShowInDiscordRPC: &trVal,
	})
	if err != nil {
		t.Fatalf("setDiscordRpc: %v", err)
	}

	type op3Act struct {
		Party *struct {
			ID   string `json:"id"`
			Size []int  `json:"size"`
		} `json:"party"`
		Buttons  []string `json:"buttons"`
		Metadata *struct {
			ButtonURLs []string `json:"button_urls"`
		} `json:"metadata"`
	}
	waitOP3 := func(desc string, match func(op3Act) bool) op3Act {
		t.Helper()
		deadline := time.After(3 * time.Second)
		var last op3Act
		for {
			select {
			case msg := <-op3Ch:
				b, _ := json.Marshal(msg)
				var frame struct {
					D struct {
						Activities []op3Act `json:"activities"`
					} `json:"d"`
				}
				if err := json.Unmarshal(b, &frame); err != nil || len(frame.D.Activities) != 1 {
					t.Fatalf("unexpected OP 3 frame: %s", b)
				}
				last = frame.D.Activities[0]
				if match(last) {
					return last
				}
			case <-deadline:
				t.Fatalf("timed out waiting for OP 3 (%s); last got %+v", desc, last)
				return last
			}
		}
	}

	// 1. Public HTTPS URL -> solo host emits party [1, 2], Join Listen-Along button, and button_urls.
	// Serialize through onSharedSessionUpdated so we never race with the async Create/setDiscordRpc sync.
	srv.onSharedSessionUpdated(sess)
	wantURL := "https://music.example.com/session/" + sess.JoinCode
	waitOP3("solo party [1, 2] with Join Listen-Along button", func(act op3Act) bool {
		return act.Party != nil &&
			act.Party.ID == sess.ID &&
			len(act.Party.Size) == 2 &&
			act.Party.Size[0] == 1 &&
			act.Party.Size[1] == 2 &&
			len(act.Buttons) == 1 &&
			act.Buttons[0] == "Join Listen-Along" &&
			act.Metadata != nil &&
			len(act.Metadata.ButtonURLs) == 1 &&
			act.Metadata.ButtonURLs[0] == wantURL
	})

	// 2. Non-HTTPS / LAN PublicURL -> buttons and metadata omitted.
	srv.settingsMu.Lock()
	srv.config.PublicURL = "http://192.168.1.50:4533"
	srv.settingsMu.Unlock()
	srv.onSharedSessionUpdated(sess)
	waitOP3("party/buttons/metadata omitted for LAN HTTP PublicURL", func(act op3Act) bool {
		return act.Party == nil && len(act.Buttons) == 0 && act.Metadata == nil
	})
}

func makeDiscordTestPNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 4, 4))
	for y := 0; y < 4; y++ {
		for x := 0; x < 4; x++ {
			img.Set(x, y, color.RGBA{R: 0x33, G: 0x66, B: 0x99, A: 0xff})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("png.Encode: %v", err)
	}
	return buf.Bytes()
}

func TestDiscordPresenceFederatedListenAlongPublicCoverAndFallbacks(t *testing.T) {
	t.Setenv("ONZOKU_FEDERATION", "true")
	t.Setenv("ONZOKU_FEDERATION_ALLOW_PRIVATE", "true")

	pngBytes := makeDiscordTestPNG(t)
	remoteTrackID := "remote-tr-1"
	remoteSessionID := "remote-sess-1"
	joinCode := "JOIN42"

	remoteHost := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rest/onzoku/sessions/guest/join":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"guestToken":  "gtok-1",
				"deviceId":    "remote-dev-1",
				"serverNowMs": time.Now().UTC().UnixMilli(),
				"session": map[string]any{
					"id":           remoteSessionID,
					"name":         "Remote Room",
					"joinCode":     joinCode,
					"allowOthers":  true,
					"playing":      true,
					"currentIndex": 0,
					"queue":        []string{remoteTrackID},
					"devices": []map[string]any{
						{"deviceId": "host-dev", "name": "Host", "isOutputActive": true},
					},
				},
			})
		case "/rest/onzoku/sessions/guest/events":
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			<-r.Context().Done()
		case "/rest/onzoku/sessions/guest/track":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"serverNowMs": time.Now().UTC().UnixMilli(),
				"track": types.Child{
					ID:       remoteTrackID,
					Title:    "Federated Anthem",
					Artist:   "Remote Artist",
					Album:    "Remote Album",
					AlbumID:  "remote-album-99",
					CoverArt: "al-remote-album-99",
					Duration: 210,
				},
			})
		case "/rest/onzoku/sessions/guest/coverArt":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(pngBytes)
		case "/rest/onzoku/sessions/guest/leave":
			w.WriteHeader(http.StatusOK)
		default:
			http.NotFound(w, r)
		}
	}))
	defer remoteHost.Close()

	srv := newTestServer(t)
	defer srv.Shutdown()
	srv.config.PublicURL = "" // Force reliance on reverse-proxy observed public base URL.

	// Mock Discord gateway + external-assets API.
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

	var proxiedCoverURL atomic.Value
	mockDiscordAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/external-assets") {
			var body struct {
				URLs []string `json:"urls"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			if len(body.URLs) > 0 {
				proxiedCoverURL.Store(body.URLs[0])
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode([]map[string]string{
				{
					"url":                 body.URLs[0],
					"external_asset_path": "external/fed123/https/music.example.com/publicCover.png",
				},
			})
			return
		}
		http.NotFound(w, r)
	}))
	defer mockDiscordAPI.Close()

	srv.discordPresence.SetGatewayURL("ws" + strings.TrimPrefix(gw.URL, "http"))
	srv.discordPresence.SetDiscordAPIBase(mockDiscordAPI.URL)
	srv.discordPresence.SetMinUpdateInterval(15 * time.Millisecond)

	ctx := context.Background()
	admin, err := srv.store.Users.GetUserByUsername(ctx, "admin")
	if err != nil || admin == nil {
		t.Fatalf("GetUserByUsername admin: %v", err)
	}

	router := srv.Router()

	// 1. Simulate an incoming reverse-proxied request from a trusted proxy so the server observes the public base URL.
	srv.config.TrustedProxies = []string{"192.0.2.1"}
	pingReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:4533/rest/ping.view?u=admin&p=password&v=1.16.1&c=test&f=json", nil)
	pingReq.Header.Set("X-Forwarded-Host", "music.example.com")
	pingReq.Header.Set("X-Forwarded-Proto", "https")
	pingRec := httptest.NewRecorder()
	router.ServeHTTP(pingRec, pingReq)
	if pingRec.Code != http.StatusOK {
		t.Fatalf("ping status=%d body=%s", pingRec.Code, pingRec.Body.String())
	}
	if got := srv.discordPublicBaseURL(); got != "https://music.example.com" {
		t.Fatalf("discordPublicBaseURL() = %q, want https://music.example.com", got)
	}

	// 2. Join remote federated session as admin.
	snap, _, err := srv.federatedSessions.JoinRemote(ctx, remoteHost.URL, joinCode, "admin", JoinSessionRequest{
		DeviceID: "local-dev-1",
	})
	if err != nil {
		t.Fatalf("JoinRemote: %v", err)
	}
	fedTrackID := formatFederatedTrackID(snap.ID, remoteTrackID)

	// 3. Verify buildDiscordFederatedTrackState populates PublicCoverURL using observed base URL.
	state, ok := srv.buildDiscordFederatedTrackState(ctx, admin.ID, fedTrackID, true, 5000)
	if !ok {
		t.Fatalf("buildDiscordFederatedTrackState returned ok=false")
	}
	if !strings.HasPrefix(state.PublicCoverURL, "https://music.example.com/rest/publicCover.view?") ||
		!strings.Contains(state.PublicCoverURL, "token=") ||
		!strings.Contains(state.PublicCoverURL, "size=512") {
		t.Fatalf("unexpected federated PublicCoverURL: %q", state.PublicCoverURL)
	}

	// 4. Verify /rest/publicCover.view serves the federated cover with the valid token and rejects bad tokens.
	parsedCover, err := url.Parse(state.PublicCoverURL)
	if err != nil {
		t.Fatalf("url.Parse(%q): %v", state.PublicCoverURL, err)
	}
	pubReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:4533"+parsedCover.RequestURI(), nil)
	pubRec := httptest.NewRecorder()
	router.ServeHTTP(pubRec, pubReq)
	if pubRec.Code != http.StatusOK {
		t.Fatalf("publicCover fed status=%d body=%q", pubRec.Code, pubRec.Body.String())
	}
	if ct := pubRec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "image/") || pubRec.Body.Len() == 0 {
		t.Fatalf("publicCover fed returned ct=%q len=%d, want non-empty image/*", ct, pubRec.Body.Len())
	}

	badTokReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:4533/rest/publicCover.view?id="+url.QueryEscape(fedTrackID)+"&token=bogus", nil)
	badTokRec := httptest.NewRecorder()
	router.ServeHTTP(badTokRec, badTokReq)
	if badTokRec.Code != http.StatusNotFound {
		t.Fatalf("publicCover fed with bad token status=%d, want 404", badTokRec.Code)
	}

	// 5. Verify /rest/getAlbumInfo2.view?id=fed:<sid>:<rtid> returns publicCover URLs.
	aiReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:4533/rest/getAlbumInfo2.view?id="+url.QueryEscape(fedTrackID)+"&u=admin&p=password&v=1.16.1&c=test&f=json", nil)
	aiReq.Header.Set("X-Forwarded-Host", "music.example.com")
	aiReq.Header.Set("X-Forwarded-Proto", "https")
	aiRec := httptest.NewRecorder()
	router.ServeHTTP(aiRec, aiReq)
	if aiRec.Code != http.StatusOK || !strings.Contains(aiRec.Body.String(), "/rest/publicCover.view?") {
		t.Fatalf("getAlbumInfo2 fed status=%d body=%s", aiRec.Code, aiRec.Body.String())
	}

	// 6. Verify notifyDiscordTrackPlayback handles fed:<sid>:<rtid> cleanly and proxies its PublicCoverURL.
	enabled := true
	tok := "discord-fed-token"
	imgServer := "server"
	if _, err := srv.discordPresence.SaveConfig(ctx, admin.ID, integrations.DiscordPresenceUpdateRequest{
		Enabled:       &enabled,
		Token:         &tok,
		ImagePriority: &imgServer,
	}); err != nil {
		t.Fatalf("SaveConfig: %v", err)
	}
	srv.notifyDiscordTrackPlayback(ctx, admin.ID, fedTrackID, 12000, true)

	select {
	case msg := <-op3Ch:
		b, _ := json.Marshal(msg)
		if !strings.Contains(string(b), "Federated Anthem") || !strings.Contains(string(b), "mp:external/fed123/") {
			t.Fatalf("expected federated track title and proxied cover asset in OP 3, got: %s", b)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for Discord OP 3 for federated track")
	}
	if got, _ := proxiedCoverURL.Load().(string); got != state.PublicCoverURL {
		t.Fatalf("external-assets received %q, want %q", got, state.PublicCoverURL)
	}

	// 7. Verify buildDiscordTrackState disc-specific art fallback (GetDiscArtPath).
	libID, err := srv.store.Core.CreateLibrary(ctx, "DiscArtLib", t.TempDir())
	if err != nil {
		t.Fatalf("CreateLibrary: %v", err)
	}
	if err := srv.store.Users.GrantLibraryAccess(ctx, admin.ID, libID); err != nil {
		t.Fatalf("GrantLibraryAccess: %v", err)
	}
	discArtFile := filepath.Join(t.TempDir(), "disc2.png")
	if err := os.WriteFile(discArtFile, pngBytes, 0o600); err != nil {
		t.Fatalf("WriteFile discArt: %v", err)
	}
	if err := srv.store.Scanner.CreateAlbum(ctx, "disc-album-1", libID, "Double Disc Album", "Double Disc Album"); err != nil {
		t.Fatalf("CreateAlbum: %v", err)
	}
	// Track 1 on disc 2 carries DiscArtPath; Track 2 on disc 2 has no EmbedArtPath or DiscArtPath of its own.
	if err := srv.store.Tracks.CreateTrack(ctx, &db.TrackModel{
		ID:          "disc-tr-1",
		Title:       "Disc 2 Opener",
		Artist:      "Artist",
		Album:       "Double Disc Album",
		AlbumID:     sql.NullString{String: "disc-album-1", Valid: true},
		DiscNumber:  2,
		DiscArtPath: discArtFile,
		Duration:    180,
		Path:        "/music/d2t1.flac",
		Suffix:      "flac",
		LibraryID:   sql.NullInt64{Int64: int64(libID), Valid: true},
		Lyrics:      []byte("[]"),
	}); err != nil {
		t.Fatalf("CreateTrack 1: %v", err)
	}
	if _, err := srv.store.DB().ExecContext(ctx, `UPDATE media_file SET disc_art_path = ? WHERE id = ?`, discArtFile, "disc-tr-1"); err != nil {
		t.Fatalf("UPDATE disc_art_path: %v", err)
	}
	tr2 := &db.TrackModel{
		ID:         "disc-tr-2",
		Title:      "Disc 2 Closer",
		Artist:     "Artist",
		Album:      "Double Disc Album",
		AlbumID:    sql.NullString{String: "disc-album-1", Valid: true},
		DiscNumber: 2,
		Duration:   200,
		Path:       "/music/d2t2.flac",
		Suffix:     "flac",
		LibraryID:  sql.NullInt64{Int64: int64(libID), Valid: true},
		Lyrics:     []byte("[]"),
	}
	if err := srv.store.Tracks.CreateTrack(ctx, tr2); err != nil {
		t.Fatalf("CreateTrack 2: %v", err)
	}
	discState := srv.buildDiscordTrackState(ctx, admin.ID, tr2, true, 0)
	if !strings.Contains(discState.PublicCoverURL, "id=al-disc-album-1-d2") {
		t.Fatalf("expected disc-specific cover ID al-disc-album-1-d2 in PublicCoverURL, got %q", discState.PublicCoverURL)
	}
}

func TestDiscordNotifyTrackPlaybackAsyncCoalescesPerUser(t *testing.T) {
	srv := newTestServer(t)
	defer srv.Shutdown()

	op3Ch := make(chan string, 32)
	upgrader := websocket.Upgrader{CheckOrigin: func(r *http.Request) bool { return true }}
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		_ = conn.WriteJSON(map[string]any{"op": 10, "d": map[string]any{"heartbeat_interval": 10000}})
		for {
			_, raw, err := conn.ReadMessage()
			if err != nil {
				return
			}
			var frame struct {
				Op int `json:"op"`
				D  struct {
					Activities []struct {
						Details string `json:"details"`
					} `json:"activities"`
				} `json:"d"`
			}
			if json.Unmarshal(raw, &frame) == nil && frame.Op == 3 && len(frame.D.Activities) == 1 {
				select {
				case op3Ch <- frame.D.Activities[0].Details:
				default:
				}
			}
		}
	}))
	defer gw.Close()

	srv.discordPresence.SetGatewayURL("ws" + strings.TrimPrefix(gw.URL, "http"))
	srv.discordPresence.SetMinUpdateInterval(15 * time.Millisecond)

	ctx := context.Background()
	admin, err := srv.store.Users.GetUserByUsername(ctx, "admin")
	if err != nil || admin == nil {
		t.Fatalf("GetUserByUsername admin: %v", err)
	}
	libID, err := srv.store.Core.CreateLibrary(ctx, "Music", t.TempDir())
	if err != nil {
		t.Fatalf("CreateLibrary: %v", err)
	}
	_ = srv.store.Users.GrantLibraryAccess(ctx, admin.ID, libID)

	tracks := []struct{ id, title string }{
		{"coal-tr-1", "Track One"},
		{"coal-tr-2", "Track Two"},
		{"coal-tr-3", "Track Three"},
		{"coal-tr-4", "Final Track"},
	}
	for _, tr := range tracks {
		if err := srv.store.Tracks.CreateTrack(ctx, &db.TrackModel{
			ID:        tr.id,
			Title:     tr.title,
			Artist:    "Artist",
			Album:     "Album",
			Duration:  180,
			Path:      "/music/" + tr.id + ".flac",
			Suffix:    "flac",
			LibraryID: sql.NullInt64{Int64: int64(libID), Valid: true},
			Lyrics:    []byte("[]"),
		}); err != nil {
			t.Fatalf("CreateTrack %s: %v", tr.id, err)
		}
	}

	enabled := true
	tok := "discord-coal-token"
	imgNone := "none"
	if _, err := srv.discordPresence.SaveConfig(ctx, admin.ID, integrations.DiscordPresenceUpdateRequest{
		Enabled:       &enabled,
		Token:         &tok,
		ImagePriority: &imgNone,
	}); err != nil {
		t.Fatalf("SaveConfig: %v", err)
	}

	// Burst rapid skips for the same user; final track must win and never be overwritten by an earlier track.
	for _, tr := range tracks {
		srv.notifyDiscordTrackPlaybackAsync(admin.ID, tr.id, 0, true)
	}

	deadline := time.After(3 * time.Second)
	var last string
	sawFinal := false
	for !sawFinal {
		select {
		case title := <-op3Ch:
			last = title
			if title == "Final Track" {
				sawFinal = true
			}
		case <-deadline:
			t.Fatalf("timed out waiting for Final Track, last=%q", last)
		}
	}

	// Ensure no stale earlier track arrives after Final Track.
	select {
	case stale := <-op3Ch:
		if stale != "Final Track" {
			t.Fatalf("received stale track %q after Final Track", stale)
		}
	case <-time.After(100 * time.Millisecond):
	}
}
