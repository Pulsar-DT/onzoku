package server

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rapidfuge/onzoku/internal/db"
	"github.com/rapidfuge/onzoku/internal/subsonic"
	"github.com/rapidfuge/onzoku/internal/types"
)

func TestFederatedSSRFGuard(t *testing.T) {
	blockedURLs := []string{
		"http://127.0.0.1",
		"http://127.0.0.1:4100",
		"http://169.254.169.254",
		"http://169.254.169.254/latest/meta-data",
		"http://10.0.0.1",
		"http://10.0.0.1:8080",
		"http://localhost:4100",
		"http://user:pass@example.com",
		"file:///etc/passwd",
	}
	for _, raw := range blockedURLs {
		if _, err := validateFederatedURL(raw, false); err == nil {
			t.Errorf("validateFederatedURL(%q, allowPrivate=false) = nil, want error", raw)
		}
	}

	// Verify HTTP client dialer blocks loopback, metadata, and RFC1918 when allowPrivate=false.
	client := newFederatedHTTPClient(false)
	for _, target := range []string{
		"http://127.0.0.1:1/test",
		"http://169.254.169.254/latest/meta-data/",
		"http://10.0.0.1/test",
	} {
		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, target, nil)
		if err != nil {
			t.Fatalf("new req %s: %v", target, err)
		}
		resp, err := client.Do(req)
		if resp != nil {
			_ = resp.Body.Close()
		}
		if err == nil {
			t.Fatalf("expected SSRF error for %s, got nil", target)
		}
		if !strings.Contains(err.Error(), "ssrf:") {
			t.Fatalf("expected ssrf error for %s, got: %v", target, err)
		}
	}

	// Verify CheckRedirect blocks redirect to loopback/private IP when allowPrivate=false.
	redirReq, _ := http.NewRequest(http.MethodGet, "http://127.0.0.1:4100/rest/ping", nil)
	if err := client.CheckRedirect(redirReq, []*http.Request{redirReq}); err == nil || !strings.Contains(err.Error(), "ssrf:") {
		t.Fatalf("expected ssrf redirect block, got: %v", err)
	}

	// Verify JoinRemote on a server with Federation=true, AllowPrivate=false rejects private IPs.
	t.Setenv("ONZOKU_FEDERATION", "true")
	t.Setenv("ONZOKU_FEDERATION_ALLOW_PRIVATE", "false")
	srv := newTestServer(t)
	defer srv.Shutdown()

	for _, target := range []string{"http://127.0.0.1:4100", "http://169.254.169.254", "http://10.0.0.1"} {
		_, _, err := srv.federatedSessions.JoinRemote(context.Background(), target, "ABCDEF", "alice", JoinSessionRequest{
			DeviceID: "dev-1",
		})
		if err == nil {
			t.Fatalf("JoinRemote(%q) succeeded with allowPrivate=false, want error", target)
		}
		if !errors.Is(err, errSessionForbidden) {
			t.Fatalf("JoinRemote(%q) err = %v, want errSessionForbidden", target, err)
		}
	}
}

func TestFederatedSessionsDisabled(t *testing.T) {
	// Default: ONZOKU_FEDERATION is false.
	srv := newTestServer(t)
	defer srv.Shutdown()
	router := srv.Router()

	// 1. Extensions must NOT advertise federatedSessions when disabled.
	extReq := httptest.NewRequest(http.MethodGet, "http://localhost/rest/getOpenSubsonicExtensions.view?u=alice&p=wonderland&v=1.16.1&c=test&f=json", nil)
	extRec := httptest.NewRecorder()
	router.ServeHTTP(extRec, extReq)
	if extRec.Code != http.StatusOK {
		t.Fatalf("extensions status = %d", extRec.Code)
	}
	if strings.Contains(extRec.Body.String(), "federatedSessions") {
		t.Fatalf("federatedSessions should not be advertised when disabled: %s", extRec.Body.String())
	}

	// 2. Join with remoteServer returns 403 / ErrForbidden.
	body, _ := json.Marshal(map[string]any{
		"code":         "ABC123@https://remote.example.com",
		"deviceId":     "dev-alice",
		"deviceName":   "Alice Laptop",
		"platform":     "linux",
	})
	joinReq := httptest.NewRequest(http.MethodPost, "http://localhost/rest/onzoku/sessions/join?u=alice&p=wonderland&v=1.16.1&c=test&f=json", bytes.NewReader(body))
	joinReq.Header.Set("Content-Type", "application/json")
	joinRec := httptest.NewRecorder()
	router.ServeHTTP(joinRec, joinReq)

	if joinRec.Code != http.StatusForbidden {
		t.Fatalf("disabled federation join status = %d, want 403 (body=%s)", joinRec.Code, joinRec.Body.String())
	}
	var errRes struct {
		OK   bool `json:"ok"`
		Code int  `json:"code"`
	}
	if err := json.Unmarshal(joinRec.Body.Bytes(), &errRes); err != nil {
		t.Fatalf("decode error json: %v", err)
	}
	if errRes.Code != subsonic.ErrForbidden {
		t.Fatalf("disabled federation code = %d, want ErrForbidden (%d)", errRes.Code, subsonic.ErrForbidden)
	}

	// 3. Enabled server advertises federatedSessions v1 and onzoku capability.
	t.Setenv("ONZOKU_FEDERATION", "true")
	enabledSrv := newTestServer(t)
	defer enabledSrv.Shutdown()

	extRec2 := httptest.NewRecorder()
	enabledSrv.Router().ServeHTTP(extRec2, extReq)
	if extRec2.Code != http.StatusOK {
		t.Fatalf("enabled extensions status = %d", extRec2.Code)
	}
	if !strings.Contains(extRec2.Body.String(), `"name":"federatedSessions"`) {
		t.Fatalf("expected federatedSessions extension when enabled: %s", extRec2.Body.String())
	}
}

func TestFederatedInitSweepsStaleTempDir(t *testing.T) {
	dir := t.TempDir()
	staleDir := filepath.Join(dir, "tmp", "federated_sessions", "crashed-session")
	if err := os.MkdirAll(staleDir, 0o755); err != nil {
		t.Fatal(err)
	}
	staleFile := filepath.Join(staleDir, "leftover.mp3")
	if err := os.WriteFile(staleFile, []byte("stale audio"), 0o644); err != nil {
		t.Fatal(err)
	}

	mgr := NewFederatedSessionManager(NewSharedSessionHub(), dir, true, true, 500, nil)
	if err := mgr.Init(); err != nil {
		t.Fatalf("Init: %v", err)
	}
	if _, err := os.Stat(staleFile); !os.IsNotExist(err) {
		t.Fatalf("expected stale file to be swept on Init, stat err=%v", err)
	}
}

func TestFederatedSessionsTwoServerEndToEnd(t *testing.T) {
	ctx := context.Background()

	// 1. Start Host Onzoku server with 2 real audio files.
	t.Setenv("ONZOKU_FEDERATION", "false")
	hostSrv := newTestServer(t)
	defer hostSrv.Shutdown()

	audioDir := t.TempDir()
	track1Bytes := []byte("ID3-TRACK-ONE-AUDIO-PAYLOAD-0123456789abcdefghijklmnopqrstuvwxyz")
	track2Bytes := []byte("ID3-TRACK-TWO-AUDIO-PAYLOAD-ZYXWVUTSRQPONMLKJIHGFEDCBA9876543210")
	track1Path := filepath.Join(audioDir, "song1.mp3")
	track2Path := filepath.Join(audioDir, "song2.mp3")
	if err := os.WriteFile(track1Path, track1Bytes, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(track2Path, track2Bytes, 0o644); err != nil {
		t.Fatal(err)
	}

	libID, err := hostSrv.store.Scanner.UpsertLibrary(ctx, "Host Music", audioDir)
	if err != nil {
		t.Fatalf("UpsertLibrary: %v", err)
	}
	hostAdmin, err := hostSrv.store.Users.GetUserByUsername(ctx, "admin")
	if err != nil || hostAdmin == nil {
		t.Fatalf("host admin lookup: %v", err)
	}
	if err := hostSrv.store.Users.GrantLibraryAccess(ctx, hostAdmin.ID, libID); err != nil {
		t.Fatalf("GrantLibraryAccess: %v", err)
	}

	track1ID := subsonic.GenerateID()
	track2ID := subsonic.GenerateID()
	for _, tr := range []*db.TrackModel{
		{
			ID:        track1ID,
			LibraryID: sql.NullInt64{Int64: int64(libID), Valid: true},
			FolderID:  audioDir,
			Path:      track1Path,
			Title:     "Federated Track One",
			Artist:    "Host Artist",
			Album:     "Host Album",
			Suffix:    "mp3",
			Size:      int64(len(track1Bytes)),
			Duration:  185,
			Lyrics:    []byte("[]"),
		},
		{
			ID:        track2ID,
			LibraryID: sql.NullInt64{Int64: int64(libID), Valid: true},
			FolderID:  audioDir,
			Path:      track2Path,
			Title:     "Federated Track Two",
			Artist:    "Host Artist",
			Album:     "Host Album",
			Suffix:    "mp3",
			Size:      int64(len(track2Bytes)),
			Duration:  210,
			Lyrics:    []byte("[]"),
		},
	} {
		if err := hostSrv.store.Tracks.CreateTrack(ctx, tr); err != nil {
			t.Fatalf("CreateTrack %s: %v", tr.ID, err)
		}
	}

	hostHTTP := httptest.NewServer(hostSrv.Router())
	defer hostHTTP.Close()

	// 2. Start Peer Onzoku server with Federation + AllowPrivate enabled.
	t.Setenv("ONZOKU_FEDERATION", "true")
	t.Setenv("ONZOKU_FEDERATION_ALLOW_PRIVATE", "true")
	t.Setenv("ONZOKU_FEDERATION_CACHE_MB", "50")
	peerSrv := newTestServer(t)
	defer peerSrv.Shutdown()

	peerHTTP := httptest.NewServer(peerSrv.Router())
	defer peerHTTP.Close()

	httpDoJSON := func(baseURL, method, path, auth string, body any, headers map[string]string) (*http.Response, []byte) {
		t.Helper()
		var buf bytes.Buffer
		if body != nil {
			if err := json.NewEncoder(&buf).Encode(body); err != nil {
				t.Fatalf("encode body: %v", err)
			}
		}
		sep := "?"
		if strings.Contains(path, "?") {
			sep = "&"
		}
		req, err := http.NewRequestWithContext(ctx, method, baseURL+path+sep+auth+"&v=1.16.1&c=kikite&f=json", &buf)
		if err != nil {
			t.Fatalf("new req: %v", err)
		}
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("http %s %s: %v", method, path, err)
		}
		raw, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil {
			t.Fatalf("read body: %v", err)
		}
		return resp, raw
	}

	adminAuth := "u=admin&p=password"
	aliceAuth := "u=alice&p=wonderland"

	// 3. Host admin creates a shareable session with guestAccess="control" and 2 tracks.
	createResp, createRaw := httpDoJSON(hostHTTP.URL, http.MethodPost, "/rest/onzoku/sessions/create", adminAuth, map[string]any{
		"name":         "Host Vinyl Night",
		"deviceId":     "host-dev-1",
		"deviceName":   "Host Desktop",
		"platform":     "linux",
		"queue":        []string{track1ID, track2ID},
		"currentIndex": 0,
		"playing":      true,
		"allowOthers":  true,
		"guestAccess":  GuestAccessControl,
	}, nil)
	if createResp.StatusCode != http.StatusOK {
		t.Fatalf("host create status=%d body=%s", createResp.StatusCode, createRaw)
	}
	var hostCreated struct {
		Session SharedSession `json:"session"`
	}
	if err := json.Unmarshal(createRaw, &hostCreated); err != nil {
		t.Fatalf("decode host create: %v", err)
	}
	hostSess := hostCreated.Session

	// 4. Alice on Peer joins via CODE@<hostHTTP.URL>.
	joinResp, joinRaw := httpDoJSON(peerHTTP.URL, http.MethodPost, "/rest/onzoku/sessions/join", aliceAuth, map[string]any{
		"code":       hostSess.JoinCode + "@" + hostHTTP.URL,
		"deviceId":   "alice-phone",
		"deviceName": "Alice Phone",
		"platform":   "ios",
	}, nil)
	if joinResp.StatusCode != http.StatusOK {
		t.Fatalf("peer join status=%d body=%s", joinResp.StatusCode, joinRaw)
	}
	var peerJoined struct {
		Session     SharedSession `json:"session"`
		ServerNowMs int64         `json:"serverNowMs"`
	}
	if err := json.Unmarshal(joinRaw, &peerJoined); err != nil {
		t.Fatalf("decode peer join: %v", err)
	}
	localSess := peerJoined.Session
	if !localSess.IsFederated || localSess.RemoteServer != hostHTTP.URL {
		t.Fatalf("expected federated session pointing to %s, got %+v", hostHTTP.URL, localSess)
	}
	wantFedTrack1 := formatFederatedTrackID(localSess.ID, track1ID)
	wantFedTrack2 := formatFederatedTrackID(localSess.ID, track2ID)
	if len(localSess.Queue) != 2 || localSess.Queue[0] != wantFedTrack1 || localSess.Queue[1] != wantFedTrack2 {
		t.Fatalf("unexpected namespaced queue: got %v, want [%s %s]", localSess.Queue, wantFedTrack1, wantFedTrack2)
	}

	// 5. Verify peer prefetches both audio files into peer's temp dir.
	sessTempDir := filepath.Join(peerSrv.config.DataDir, "tmp", "federated_sessions", localSess.ID)
	deadline := time.Now().Add(5 * time.Second)
	for {
		entries, _ := os.ReadDir(sessTempDir)
		mp3Count := 0
		for _, e := range entries {
			if strings.HasSuffix(e.Name(), ".mp3") {
				mp3Count++
			}
		}
		if mp3Count >= 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for 2 prefetched mp3 files in %s (found %d)", sessTempDir, mp3Count)
		}
		time.Sleep(25 * time.Millisecond)
	}

	// 6. Verify peer serves getSong for fed:<sid>:<trackId> to alice, and rejects non-member admin.
	songResp, songRaw := httpDoJSON(peerHTTP.URL, http.MethodGet, "/rest/getSong.view?id="+wantFedTrack1, aliceAuth, nil, nil)
	if songResp.StatusCode != http.StatusOK {
		t.Fatalf("peer getSong status=%d body=%s", songResp.StatusCode, songRaw)
	}
	if !strings.Contains(string(songRaw), `"Federated Track One"`) || !strings.Contains(string(songRaw), wantFedTrack1) {
		t.Fatalf("unexpected peer getSong response: %s", songRaw)
	}

	wantForbiddenCode := `"code":` + strconv.Itoa(subsonic.ErrForbidden)
	nonMemberSongResp, nonMemberSongRaw := httpDoJSON(peerHTTP.URL, http.MethodGet, "/rest/getSong.view?id="+wantFedTrack1, adminAuth, nil, nil)
	if !strings.Contains(string(nonMemberSongRaw), wantForbiddenCode) {
		t.Fatalf("expected ErrForbidden (%d) for non-member getSong, status=%d body=%s", subsonic.ErrForbidden, nonMemberSongResp.StatusCode, nonMemberSongRaw)
	}

	// 7. Verify peer serves stream with HTTP Range locally from prefetched temp file.
	streamResp, streamRaw := httpDoJSON(peerHTTP.URL, http.MethodGet, "/rest/stream.view?id="+wantFedTrack1, aliceAuth, nil, map[string]string{
		"Range": "bytes=0-15",
	})
	if streamResp.StatusCode != http.StatusPartialContent {
		t.Fatalf("peer stream range status=%d, want 206 (body=%s)", streamResp.StatusCode, streamRaw)
	}
	if string(streamRaw) != string(track1Bytes[:16]) {
		t.Fatalf("peer stream range body=%q, want %q", string(streamRaw), string(track1Bytes[:16]))
	}

	// Non-member cannot stream federated track.
	nonMemberStreamResp, nonMemberStreamRaw := httpDoJSON(peerHTTP.URL, http.MethodGet, "/rest/stream.view?id="+wantFedTrack1, adminAuth, nil, nil)
	if !strings.Contains(string(nonMemberStreamRaw), wantForbiddenCode) {
		t.Fatalf("expected ErrForbidden (%d) for non-member stream, status=%d body=%s", subsonic.ErrForbidden, nonMemberStreamResp.StatusCode, nonMemberStreamRaw)
	}

	// 8. Verify peer mirrors upstream SSE state changes to local SSE subscribers.
	sseCtx, sseCancel := context.WithTimeout(ctx, 5*time.Second)
	defer sseCancel()
	sseReq, err := http.NewRequestWithContext(sseCtx, http.MethodGet,
		peerHTTP.URL+"/rest/onzoku/sessions/events?sessionId="+localSess.ID+"&deviceId=alice-phone&"+aliceAuth+"&v=1.16.1&c=kikite&f=json", nil)
	if err != nil {
		t.Fatalf("new peer sse req: %v", err)
	}
	sseResp, err := http.DefaultClient.Do(sseReq)
	if err != nil {
		t.Fatalf("peer sse connect: %v", err)
	}
	defer func() { _ = sseResp.Body.Close() }()
	if sseResp.StatusCode != http.StatusOK {
		t.Fatalf("peer sse status=%d", sseResp.StatusCode)
	}
	sseReader := bufio.NewReader(sseResp.Body)
	readSSE := func() (string, string) {
		t.Helper()
		var ev, data string
		for {
			line, rerr := sseReader.ReadString('\n')
			if rerr != nil {
				t.Fatalf("read peer sse: %v", rerr)
			}
			line = strings.TrimRight(line, "\r\n")
			if line == "" {
				if ev != "" || data != "" {
					return ev, data
				}
				continue
			}
			if strings.HasPrefix(line, "event: ") {
				ev = strings.TrimPrefix(line, "event: ")
			} else if strings.HasPrefix(line, "data: ") {
				data = strings.TrimPrefix(line, "data: ")
			}
		}
	}

	ev, _ := readSSE()
	if ev != "snapshot" {
		t.Fatalf("peer first SSE event = %q, want snapshot", ev)
	}

	// Host jumps to track index 1 -> peer SSE must receive mirrored state with currentIndex=1.
	jumpResp, jumpRaw := httpDoJSON(hostHTTP.URL, http.MethodPost, "/rest/onzoku/sessions/command", adminAuth, map[string]any{
		"sessionId": hostSess.ID,
		"command":   "jump",
		"index":     1,
	}, nil)
	if jumpResp.StatusCode != http.StatusOK {
		t.Fatalf("host jump status=%d body=%s", jumpResp.StatusCode, jumpRaw)
	}

	var mirroredState struct {
		Session SharedSession `json:"session"`
	}
	for {
		ev, data := readSSE()
		if ev != "state" {
			continue
		}
		if err := json.Unmarshal([]byte(data), &mirroredState); err != nil {
			t.Fatalf("decode mirrored state: %v", err)
		}
		if mirroredState.Session.CurrentIndex == 1 {
			break
		}
	}
	sseCancel()

	// 9. Alice sends pause & play on peer -> forwarded to hostSrv.
	pauseResp, pauseRaw := httpDoJSON(peerHTTP.URL, http.MethodPost, "/rest/onzoku/sessions/command", aliceAuth, map[string]any{
		"sessionId": localSess.ID,
		"command":   "pause",
	}, nil)
	if pauseResp.StatusCode != http.StatusOK {
		t.Fatalf("peer pause status=%d body=%s", pauseResp.StatusCode, pauseRaw)
	}
	hostSessions, _ := hostSrv.sharedSessions.ListForUser("admin")
	if len(hostSessions) != 1 || hostSessions[0].Playing {
		t.Fatalf("expected host session playing=false after peer pause, got %+v", hostSessions)
	}

	playResp, playRaw := httpDoJSON(peerHTTP.URL, http.MethodPost, "/rest/onzoku/sessions/command", aliceAuth, map[string]any{
		"sessionId": localSess.ID,
		"command":   "play",
	}, nil)
	if playResp.StatusCode != http.StatusOK {
		t.Fatalf("peer play status=%d body=%s", playResp.StatusCode, playRaw)
	}
	hostSessions, _ = hostSrv.sharedSessions.ListForUser("admin")
	if len(hostSessions) != 1 || !hostSessions[0].Playing {
		t.Fatalf("expected host session playing=true after peer play, got %+v", hostSessions)
	}

	// 10. Alice leaves on peer -> local session deleted AND temp directory removed.
	leaveResp, leaveRaw := httpDoJSON(peerHTTP.URL, http.MethodPost, "/rest/onzoku/sessions/leave", aliceAuth, map[string]any{
		"sessionId": localSess.ID,
		"deviceId":  "alice-phone",
	}, nil)
	if leaveResp.StatusCode != http.StatusOK {
		t.Fatalf("peer leave status=%d body=%s", leaveResp.StatusCode, leaveRaw)
	}
	var leaveRes struct {
		OK      bool `json:"ok"`
		Deleted bool `json:"deleted"`
	}
	_ = json.Unmarshal(leaveRaw, &leaveRes)
	if !leaveRes.OK || !leaveRes.Deleted {
		t.Fatalf("expected leave ok=true deleted=true, got %+v", leaveRes)
	}
	if _, err := os.Stat(sessTempDir); !os.IsNotExist(err) {
		t.Fatalf("expected temp dir %s to be deleted after leave, stat err=%v", sessTempDir, err)
	}
}

func TestFederatedJoinRemoteDuplicateErrorDoesNotPanic(t *testing.T) {
	remoteHTTP := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rest/onzoku/sessions/guest/join":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"session": SharedSession{
					ID:           "remote-sess-dup",
					JoinCode:     "DUP123",
					Queue:        []string{"t1"},
					CurrentIndex: 0,
				},
				"guestToken":  "guest-tok-1",
				"serverNowMs": time.Now().UnixMilli(),
			})
		case "/rest/onzoku/sessions/guest/leave":
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer remoteHTTP.Close()

	hub := NewSharedSessionHub()
	mgr := NewFederatedSessionManager(hub, t.TempDir(), true, true, 10, nil)
	defer mgr.Shutdown()

	// Seed byRemote with a local ID that does not exist in hub so JoinExistingFederated returns an error.
	remoteKey := strings.TrimRight(remoteHTTP.URL, "/") + "\x00remote-sess-dup"
	mgr.mu.Lock()
	mgr.byRemote[remoteKey] = "stale-local-id"
	mgr.mu.Unlock()

	_, _, err := mgr.JoinRemote(context.Background(), remoteHTTP.URL, "DUP123", "alice", JoinSessionRequest{
		DeviceID: "dev-alice",
	})
	if !errors.Is(err, errSessionNotFound) {
		t.Fatalf("JoinRemote duplicate error = %v, want errSessionNotFound", err)
	}
	mgr.mu.Lock()
	sessCount := len(mgr.sessions)
	mgr.mu.Unlock()
	if sessCount != 0 {
		t.Fatalf("expected 0 sessions registered after failed duplicate join, got %d", sessCount)
	}
}

func TestFederatedDownloadTrackFileBounded(t *testing.T) {
	remoteHTTP := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rest/onzoku/sessions/guest/track":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"track": map[string]any{
					"id":     r.URL.Query().Get("id"),
					"title":  "Big Track",
					"suffix": "mp3",
				},
			})
		case "/rest/onzoku/sessions/guest/stream":
			id := r.URL.Query().Get("id")
			w.Header().Set("Content-Type", "audio/mpeg")
			if id == "oversized-chunked" {
				// Flush headers without Content-Length to exercise chunked LimitReader path.
				w.WriteHeader(http.StatusOK)
				if fl, ok := w.(http.Flusher); ok {
					fl.Flush()
				}
				_, _ = w.Write(bytes.Repeat([]byte("A"), 4096))
				return
			}
			_, _ = w.Write(bytes.Repeat([]byte("B"), 512))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer remoteHTTP.Close()

	hub := NewSharedSessionHub()
	mgr := NewFederatedSessionManager(hub, t.TempDir(), true, true, 1, nil)
	defer mgr.Shutdown()
	mgr.mu.Lock()
	mgr.maxCacheBytes = 1024 // 1 KiB cap for test
	mgr.mu.Unlock()

	sessCtx, sessCancel := context.WithCancel(context.Background())
	defer sessCancel()
	tempDir := filepath.Join(mgr.baseTempDir(), "local-1")
	fs := &federatedSession{
		localSessionID:  "local-1",
		remoteServer:    strings.TrimRight(remoteHTTP.URL, "/"),
		remoteSessionID: "remote-1",
		remoteJoinCode:  "CODE11",
		tempDir:         tempDir,
		ctx:             sessCtx,
		cancel:          sessCancel,
		tracks:          make(map[string]*types.Child),
		files:           make(map[string]*prefetchedFile),
		inflight:        make(map[string]*inflightFetch),
	}

	if _, err := mgr.downloadTrackFile(context.Background(), fs, "oversized-chunked"); err == nil || !strings.Contains(err.Error(), "exceeds maximum allowed size") {
		t.Fatalf("oversized download err = %v, want size limit error", err)
	}
	entries, err := os.ReadDir(tempDir)
	if err == nil && len(entries) != 0 {
		t.Fatalf("expected temp dir to have no leftover files after oversized download, found %d", len(entries))
	}

	pf, err := mgr.downloadTrackFile(context.Background(), fs, "small-ok")
	if err != nil {
		t.Fatalf("small download err = %v, want nil", err)
	}
	if pf.size != 512 {
		t.Fatalf("small download size = %d, want 512", pf.size)
	}
}

func TestFederatedCleanupAndShutdownRaceSafe(t *testing.T) {
	remoteHTTP := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rest/onzoku/sessions/guest/track":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"track": map[string]any{"id": r.URL.Query().Get("id"), "suffix": "mp3"},
			})
		case "/rest/onzoku/sessions/guest/stream":
			w.Header().Set("Content-Type", "audio/mpeg")
			select {
			case <-r.Context().Done():
				return
			case <-time.After(10 * time.Millisecond):
				_, _ = w.Write([]byte("audio-data"))
			}
		case "/rest/onzoku/sessions/guest/leave":
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer remoteHTTP.Close()

	hub := NewSharedSessionHub()
	mgr := NewFederatedSessionManager(hub, t.TempDir(), true, true, 10, nil)

	sessCtx, sessCancel := context.WithCancel(context.Background())
	tempDir := filepath.Join(mgr.baseTempDir(), "race-sess")
	if err := os.MkdirAll(tempDir, 0o755); err != nil {
		t.Fatal(err)
	}
	fs := &federatedSession{
		localSessionID:  "race-sess",
		remoteServer:    strings.TrimRight(remoteHTTP.URL, "/"),
		remoteSessionID: "remote-race",
		remoteJoinCode:  "RACE11",
		tempDir:         tempDir,
		ctx:             sessCtx,
		cancel:          sessCancel,
		tracks:          make(map[string]*types.Child),
		files:           make(map[string]*prefetchedFile),
		inflight:        make(map[string]*inflightFetch),
		queue:           []string{"t1", "t2", "t3"},
		currentIdx:      0,
	}
	mgr.mu.Lock()
	mgr.sessions["race-sess"] = fs
	mgr.mu.Unlock()

	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 20; i++ {
			mgr.prefetchLookahead(fs)
			_, _ = mgr.ensureTrackFileForSession(context.Background(), fs, "t"+strconv.Itoa(i%3+1))
		}
	}()

	time.Sleep(5 * time.Millisecond)
	mgr.Shutdown()
	<-done

	if _, err := os.Stat(tempDir); !os.IsNotExist(err) {
		t.Fatalf("expected tempDir %s removed after Shutdown, stat err=%v", tempDir, err)
	}
}

func TestGuestSessionEndpointsRejectOversizedJSONBody(t *testing.T) {
	srv := newTestServer(t)
	defer srv.Shutdown()
	router := srv.Router()

	oversized := `{"code":"` + strings.Repeat("A", maxJSONBodyBytes+1024) + `"}`
	for _, path := range []string{
		"/rest/onzoku/sessions/guest/join",
		"/rest/onzoku/sessions/guest/command",
		"/rest/onzoku/sessions/guest/leave",
	} {
		req := httptest.NewRequest(http.MethodPost, "http://localhost"+path, strings.NewReader(oversized))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusRequestEntityTooLarge {
			t.Errorf("POST %s with oversized body: status = %d, want %d (body=%s)", path, rec.Code, http.StatusRequestEntityTooLarge, rec.Body.String())
		}
	}
}
