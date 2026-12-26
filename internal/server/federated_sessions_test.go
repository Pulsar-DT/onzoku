package server

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pulsar-dt/onzoku/internal/db"
	"github.com/pulsar-dt/onzoku/internal/subsonic"
	"github.com/pulsar-dt/onzoku/internal/types"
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
	hostSrv.lyricProv = nil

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

func makeTestPNG(t *testing.T, w, h int, c color.RGBA) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

func TestFederatedCoverArtLyricsAndRemoteDeviceCount(t *testing.T) {
	ctx := context.Background()

	// 1. Start Host server with a track that has cover art, synced lyrics, and full metadata.
	t.Setenv("ONZOKU_FEDERATION", "false")
	hostSrv := newTestServer(t)
	defer hostSrv.Shutdown()
	hostSrv.lyricProv = nil

	audioDir := t.TempDir()
	track1Path := filepath.Join(audioDir, "track1.mp3")
	track2Path := filepath.Join(audioDir, "track2.mp3")
	if err := os.WriteFile(track1Path, []byte("ID3-AUDIO-1"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(track2Path, []byte("ID3-AUDIO-2"), 0o644); err != nil {
		t.Fatal(err)
	}
	coverBytes := makeTestPNG(t, 128, 128, color.RGBA{R: 40, G: 120, B: 220, A: 255})
	coverPath := filepath.Join(audioDir, "cover1.png")
	if err := os.WriteFile(coverPath, coverBytes, 0o644); err != nil {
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

	lrcJSON, _ := json.Marshal([]storedLyricEntry{
		{Text: "[00:01.00]Hello federated world\n[00:05.50]Second synced line", Source: "embedded"},
	})
	track1ID := subsonic.GenerateID()
	track2ID := subsonic.GenerateID()
	for _, tr := range []*db.TrackModel{
		{
			ID:           track1ID,
			LibraryID:    sql.NullInt64{Int64: int64(libID), Valid: true},
			FolderID:     audioDir,
			Path:         track1Path,
			EmbedArtPath: coverPath,
			Title:        "Starlight Echo",
			Artist:       "Host Band",
			Album:        "Host LP",
			TrackNumber:  3,
			DiscNumber:   1,
			Year:         2025,
			BitRate:      320,
			Suffix:       "mp3",
			Size:         11,
			Duration:     204,
			Lyrics:       lrcJSON,
		},
		{
			ID:        track2ID,
			LibraryID: sql.NullInt64{Int64: int64(libID), Valid: true},
			FolderID:  audioDir,
			Path:      track2Path,
			Title:     "Instrumental Track",
			Artist:    "Host Band",
			Album:     "Host LP",
			Suffix:    "mp3",
			Size:      11,
			Duration:  120,
			Lyrics:    []byte("[]"),
		},
	} {
		if err := hostSrv.store.Tracks.CreateTrack(ctx, tr); err != nil {
			t.Fatalf("CreateTrack %s: %v", tr.ID, err)
		}
	}

	hostHTTP := httptest.NewServer(hostSrv.Router())
	defer hostHTTP.Close()

	// 2. Start Peer server with Federation + AllowPrivate enabled.
	t.Setenv("ONZOKU_FEDERATION", "true")
	t.Setenv("ONZOKU_FEDERATION_ALLOW_PRIVATE", "true")
	t.Setenv("ONZOKU_FEDERATION_CACHE_MB", "50")
	peerSrv := newTestServer(t)
	defer peerSrv.Shutdown()

	peerHTTP := httptest.NewServer(peerSrv.Router())
	defer peerHTTP.Close()

	httpDo := func(baseURL, method, path, auth string, body any) (*http.Response, []byte) {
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
	wantForbiddenCode := `"code":` + strconv.Itoa(subsonic.ErrForbidden)

	// 3. Host creates session.
	createResp, createRaw := httpDo(hostHTTP.URL, http.MethodPost, "/rest/onzoku/sessions/create", adminAuth, map[string]any{
		"name":         "Cover & Lyrics Session",
		"deviceId":     "host-dev-1",
		"deviceName":   "Host Desktop",
		"platform":     "linux",
		"queue":        []string{track1ID, track2ID},
		"currentIndex": 0,
		"playing":      true,
		"allowOthers":  true,
		"guestAccess":  GuestAccessControl,
	})
	if createResp.StatusCode != http.StatusOK {
		t.Fatalf("host create status=%d body=%s", createResp.StatusCode, createRaw)
	}
	var hostCreated struct {
		Session SharedSession `json:"session"`
	}
	if err := json.Unmarshal(createRaw, &hostCreated); err != nil {
		t.Fatalf("decode host create: %v", err)
	}

	// 4. Alice on Peer joins via CODE@<hostHTTP.URL>.
	joinResp, joinRaw := httpDo(peerHTTP.URL, http.MethodPost, "/rest/onzoku/sessions/join", aliceAuth, map[string]any{
		"code":       hostCreated.Session.JoinCode + "@" + hostHTTP.URL,
		"deviceId":   "alice-dev",
		"deviceName": "Alice Phone",
		"platform":   "ios",
	})
	if joinResp.StatusCode != http.StatusOK {
		t.Fatalf("peer join status=%d body=%s", joinResp.StatusCode, joinRaw)
	}
	var peerJoined struct {
		Session SharedSession `json:"session"`
	}
	if err := json.Unmarshal(joinRaw, &peerJoined); err != nil {
		t.Fatalf("decode peer join: %v", err)
	}
	localSess := peerJoined.Session
	// Host has host-dev-1 + peer's federated guest device -> remoteDeviceCount == 2.
	if localSess.RemoteDeviceCount != 2 {
		t.Fatalf("initial remoteDeviceCount = %d, want 2", localSess.RemoteDeviceCount)
	}

	// Join a second device on the host -> peer session snapshot should update remoteDeviceCount to 3.
	hostJoinResp, hostJoinRaw := httpDo(hostHTTP.URL, http.MethodPost, "/rest/onzoku/sessions/join", adminAuth, map[string]any{
		"sessionId":  hostCreated.Session.ID,
		"deviceId":   "host-dev-2",
		"deviceName": "Host Speaker",
		"platform":   "linux",
	})
	if hostJoinResp.StatusCode != http.StatusOK {
		t.Fatalf("host second device join status=%d body=%s", hostJoinResp.StatusCode, hostJoinRaw)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		peerSessions, _ := peerSrv.sharedSessions.ListForUser("alice")
		if len(peerSessions) == 1 && peerSessions[0].RemoteDeviceCount == 3 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for peer remoteDeviceCount=3, got %+v", peerSessions)
		}
		time.Sleep(25 * time.Millisecond)
	}

	fedTrack1 := formatFederatedTrackID(localSess.ID, track1ID)
	fedTrack2 := formatFederatedTrackID(localSess.ID, track2ID)

	// 5. Verify getSong returns complete metadata and rewritten coverArt=fed:<sid>:<trackId>.
	songResp, songRaw := httpDo(peerHTTP.URL, http.MethodGet, "/rest/getSong.view?id="+fedTrack1, aliceAuth, nil)
	if songResp.StatusCode != http.StatusOK {
		t.Fatalf("getSong status=%d body=%s", songResp.StatusCode, songRaw)
	}
	var songEnvelope struct {
		SubsonicResponse struct {
			Song types.Child `json:"song"`
		} `json:"subsonic-response"`
	}
	if err := json.Unmarshal(songRaw, &songEnvelope); err != nil {
		t.Fatalf("decode getSong: %v", err)
	}
	song := songEnvelope.SubsonicResponse.Song
	if song.CoverArt != fedTrack1 {
		t.Fatalf("song.CoverArt = %q, want %q", song.CoverArt, fedTrack1)
	}
	if song.Title != "Starlight Echo" || song.Artist != "Host Band" || song.Album != "Host LP" ||
		song.Duration != 204 || song.BitRate != 320 || song.Track != 3 || song.Year != 2025 || song.DiscNumber != 1 || song.Suffix != "mp3" {
		t.Fatalf("incomplete song metadata: %+v", song)
	}

	// 6. Verify federated cover art via getCoverArt.view?id=fed:...
	coverResp, coverRaw := httpDo(peerHTTP.URL, http.MethodGet, "/rest/getCoverArt.view?id="+fedTrack1, aliceAuth, nil)
	if coverResp.StatusCode != http.StatusOK {
		t.Fatalf("peer getCoverArt status=%d body=%s", coverResp.StatusCode, coverRaw)
	}
	if ct := coverResp.Header.Get("Content-Type"); ct != "image/png" {
		t.Fatalf("peer getCoverArt Content-Type = %q, want image/png", ct)
	}
	if !bytes.Equal(coverRaw, coverBytes) {
		t.Fatalf("peer getCoverArt bytes mismatch (got %d bytes, want %d bytes)", len(coverRaw), len(coverBytes))
	}

	// Verify resized cover art (?size=64).
	resizedResp, resizedRaw := httpDo(peerHTTP.URL, http.MethodGet, "/rest/getCoverArt.view?id="+fedTrack1+"&size=64", aliceAuth, nil)
	if resizedResp.StatusCode != http.StatusOK {
		t.Fatalf("peer getCoverArt size=64 status=%d body=%s", resizedResp.StatusCode, resizedRaw)
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(resizedRaw))
	if err != nil {
		t.Fatalf("decode resized cover: %v", err)
	}
	if cfg.Width != 64 || cfg.Height != 64 {
		t.Fatalf("resized cover dims = %dx%d, want 64x64", cfg.Width, cfg.Height)
	}

	// Verify cover art cached on disk under sessTempDir/covers/.
	sessTempDir := filepath.Join(peerSrv.config.DataDir, "tmp", "federated_sessions", localSess.ID)
	coversDir := filepath.Join(sessTempDir, "covers")
	coverEntries, err := os.ReadDir(coversDir)
	if err != nil || len(coverEntries) == 0 {
		t.Fatalf("expected cached cover art files in %s, err=%v count=%d", coversDir, err, len(coverEntries))
	}

	// Non-member rejected for getCoverArt.
	nonMemberCoverResp, nonMemberCoverRaw := httpDo(peerHTTP.URL, http.MethodGet, "/rest/getCoverArt.view?id="+fedTrack1, adminAuth, nil)
	if !strings.Contains(string(nonMemberCoverRaw), wantForbiddenCode) {
		t.Fatalf("expected ErrForbidden for non-member getCoverArt, status=%d body=%s", nonMemberCoverResp.StatusCode, nonMemberCoverRaw)
	}

	// 7. Verify federated synced lyrics via getLyricsBySongId.view?id=fed:...
	lyricsResp, lyricsRaw := httpDo(peerHTTP.URL, http.MethodGet, "/rest/getLyricsBySongId.view?id="+fedTrack1, aliceAuth, nil)
	if lyricsResp.StatusCode != http.StatusOK {
		t.Fatalf("peer getLyricsBySongId status=%d body=%s", lyricsResp.StatusCode, lyricsRaw)
	}
	var lyricsEnvelope struct {
		SubsonicResponse struct {
			LyricsList *types.LyricsList `json:"lyricsList"`
		} `json:"subsonic-response"`
	}
	if err := json.Unmarshal(lyricsRaw, &lyricsEnvelope); err != nil {
		t.Fatalf("decode lyrics: %v", err)
	}
	if lyricsEnvelope.SubsonicResponse.LyricsList == nil || len(lyricsEnvelope.SubsonicResponse.LyricsList.StructuredLyrics) != 1 {
		t.Fatalf("expected 1 structuredLyrics entry, got %s", lyricsRaw)
	}
	sl := lyricsEnvelope.SubsonicResponse.LyricsList.StructuredLyrics[0]
	if !sl.Synced || len(sl.Line) != 2 || sl.Line[0].Value != "Hello federated world" || sl.Line[1].Value != "Second synced line" {
		t.Fatalf("unexpected federated structured lyrics: %+v", sl)
	}

	// Track with no lyrics returns empty structuredLyrics cleanly.
	noLyricsResp, noLyricsRaw := httpDo(peerHTTP.URL, http.MethodGet, "/rest/getLyricsBySongId.view?id="+fedTrack2, aliceAuth, nil)
	if noLyricsResp.StatusCode != http.StatusOK {
		t.Fatalf("peer getLyricsBySongId (empty) status=%d body=%s", noLyricsResp.StatusCode, noLyricsRaw)
	}
	var emptyLyricsEnvelope struct {
		SubsonicResponse struct {
			LyricsList *types.LyricsList `json:"lyricsList"`
		} `json:"subsonic-response"`
	}
	if err := json.Unmarshal(noLyricsRaw, &emptyLyricsEnvelope); err != nil {
		t.Fatalf("decode empty lyrics: %v", err)
	}
	if emptyLyricsEnvelope.SubsonicResponse.LyricsList == nil || len(emptyLyricsEnvelope.SubsonicResponse.LyricsList.StructuredLyrics) != 0 {
		t.Fatalf("expected 0 structuredLyrics for instrumental track, got %s", noLyricsRaw)
	}

	// Non-member rejected for getLyricsBySongId.
	nonMemberLyricsResp, nonMemberLyricsRaw := httpDo(peerHTTP.URL, http.MethodGet, "/rest/getLyricsBySongId.view?id="+fedTrack1, adminAuth, nil)
	if !strings.Contains(string(nonMemberLyricsRaw), wantForbiddenCode) {
		t.Fatalf("expected ErrForbidden for non-member getLyricsBySongId, status=%d body=%s", nonMemberLyricsResp.StatusCode, nonMemberLyricsRaw)
	}

	// 8. Leave session -> temp dir including covers/ must be removed.
	leaveResp, leaveRaw := httpDo(peerHTTP.URL, http.MethodPost, "/rest/onzoku/sessions/leave", aliceAuth, map[string]any{
		"sessionId": localSess.ID,
		"deviceId":  "alice-dev",
	})
	if leaveResp.StatusCode != http.StatusOK {
		t.Fatalf("peer leave status=%d body=%s", leaveResp.StatusCode, leaveRaw)
	}
	if _, err := os.Stat(sessTempDir); !os.IsNotExist(err) {
		t.Fatalf("expected temp dir %s (including covers/) removed after leave, stat err=%v", sessTempDir, err)
	}
}

func TestFederatedCoverArtDedupAndCoalescing(t *testing.T) {
	coverBytes := makeTestPNG(t, 64, 64, color.RGBA{R: 10, G: 200, B: 90, A: 255})
	var coverFetches atomic.Int32

	remoteHTTP := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rest/onzoku/sessions/guest/track":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"track": map[string]any{
					"id":       r.URL.Query().Get("id"),
					"title":    "Album Track",
					"coverArt": "al-shared-album",
					"suffix":   "mp3",
				},
			})
		case "/rest/onzoku/sessions/guest/coverArt":
			coverFetches.Add(1)
			time.Sleep(25 * time.Millisecond)
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(coverBytes)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer remoteHTTP.Close()

	hub := NewSharedSessionHub()
	mgr := NewFederatedSessionManager(hub, t.TempDir(), true, true, 10, nil)
	defer mgr.Shutdown()

	sessCtx, sessCancel := context.WithCancel(context.Background())
	defer sessCancel()
	tempDir := filepath.Join(mgr.baseTempDir(), "dedup-sess")
	fs := &federatedSession{
		localSessionID:  "dedup-sess",
		remoteServer:    strings.TrimRight(remoteHTTP.URL, "/"),
		remoteSessionID: "remote-dedup",
		remoteJoinCode:  "DEDUP1",
		tempDir:         tempDir,
		ctx:             sessCtx,
		cancel:          sessCancel,
		tracks:          make(map[string]*types.Child),
		remoteCoverIDs:  make(map[string]string),
		covers:          make(map[string]*cachedCover),
		coverInflight:   make(map[string]*inflightCoverFetch),
		lyrics:          make(map[federatedLyricsKey][]types.StructuredLyrics),
		lyricsInflight:  make(map[federatedLyricsKey]*inflightLyricsFetch),
		files:           make(map[string]*prefetchedFile),
		inflight:        make(map[string]*inflightFetch),
	}
	mgr.mu.Lock()
	mgr.sessions["dedup-sess"] = fs
	mgr.mu.Unlock()

	// Resolve metadata for two different tracks that share the same remote coverArt ID.
	if _, err := mgr.ResolveTrack(context.Background(), "dedup-sess", "t1"); err != nil {
		t.Fatalf("ResolveTrack t1: %v", err)
	}
	if _, err := mgr.ResolveTrack(context.Background(), "dedup-sess", "t2"); err != nil {
		t.Fatalf("ResolveTrack t2: %v", err)
	}

	// Issue 6 concurrent EnsureCoverArt calls across t1 and t2.
	var wg sync.WaitGroup
	errs := make(chan error, 6)
	for i := 0; i < 6; i++ {
		tid := "t1"
		if i%2 == 1 {
			tid = "t2"
		}
		wg.Add(1)
		go func(trackID string) {
			defer wg.Done()
			data, ct, err := mgr.EnsureCoverArt(context.Background(), "dedup-sess", trackID, 0)
			if err != nil {
				errs <- err
				return
			}
			if ct != "image/png" || !bytes.Equal(data, coverBytes) {
				errs <- errors.New("unexpected cover art response")
			}
		}(tid)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent EnsureCoverArt error: %v", err)
	}
	if got := coverFetches.Load(); got != 1 {
		t.Fatalf("upstream coverArt fetches = %d, want 1 (dedup + coalescing)", got)
	}
}

func TestFederatedAntiEntropyReconciliation(t *testing.T) {
	ctx := context.Background()

	// 1. Start a real host server and create a shareable session with 2 tracks.
	t.Setenv("ONZOKU_FEDERATION", "false")
	hostSrv := newTestServer(t)
	defer hostSrv.Shutdown()

	startIdx := 0
	playingTrue := true
	allowOthersTrue := true
	hostSess, _, err := hostSrv.sharedSessions.Create("admin", CreateSessionRequest{
		Name:         "Anti-Entropy Room",
		DeviceID:     "host-dev-1",
		DeviceName:   "Host Desktop",
		Platform:     "linux",
		Queue:        []string{"track-a", "track-b"},
		CurrentIndex: &startIdx,
		Playing:      &playingTrue,
		AllowOthers:  &allowOthersTrue,
		GuestAccess:  GuestAccessControl,
	})
	if err != nil {
		t.Fatalf("host Create: %v", err)
	}

	// Verify GET /rest/onzoku/sessions/guest/state auth directly (header + query token + rejection).
	_, guestTok, _, err := hostSrv.sharedSessions.JoinGuest(GuestJoinRequest{
		Code:       hostSess.JoinCode,
		DeviceID:   "probe-guest",
		DeviceName: "Probe Guest",
		Platform:   "test",
	})
	if err != nil {
		t.Fatalf("JoinGuest probe: %v", err)
	}
	hostRouter := hostSrv.Router()
	{
		// Valid via X-Onzoku-Session-Token header + id.
		req := httptest.NewRequest(http.MethodGet, "http://localhost/rest/onzoku/sessions/guest/state?id="+hostSess.ID, nil)
		req.Header.Set("X-Onzoku-Session-Token", guestTok)
		rec := httptest.NewRecorder()
		hostRouter.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("guest/state header auth status = %d, want 200 (body=%s)", rec.Code, rec.Body.String())
		}
		// Valid via query token + id.
		req2 := httptest.NewRequest(http.MethodGet, "http://localhost/rest/onzoku/sessions/guest/state?id="+hostSess.ID+"&token="+guestTok, nil)
		rec2 := httptest.NewRecorder()
		hostRouter.ServeHTTP(rec2, req2)
		if rec2.Code != http.StatusOK {
			t.Fatalf("guest/state query token auth status = %d, want 200 (body=%s)", rec2.Code, rec2.Body.String())
		}
		// Invalid token rejected with 403.
		req3 := httptest.NewRequest(http.MethodGet, "http://localhost/rest/onzoku/sessions/guest/state?id="+hostSess.ID+"&token=wrong-token", nil)
		rec3 := httptest.NewRecorder()
		hostRouter.ServeHTTP(rec3, req3)
		if rec3.Code != http.StatusForbidden {
			t.Fatalf("guest/state wrong token status = %d, want 403 (body=%s)", rec3.Code, rec3.Body.String())
		}
	}

	// 2. Wrap host router so /guest/events holds the SSE connection open WITHOUT forwarding
	//    subsequent state updates (simulating dropped SSE frames), while /guest/state is live.
	var statePolls atomic.Int32
	proxyHost := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rest/onzoku/sessions/guest/events":
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			if fl, ok := w.(http.Flusher); ok {
				fl.Flush()
			}
			<-r.Context().Done()
			return
		case "/rest/onzoku/sessions/guest/state":
			statePolls.Add(1)
			hostRouter.ServeHTTP(w, r)
		default:
			hostRouter.ServeHTTP(w, r)
		}
	}))
	defer proxyHost.Close()

	// 3. Create peer FederatedSessionManager with a fast anti-entropy interval.
	peerHub := NewSharedSessionHub()
	mgr := NewFederatedSessionManager(peerHub, t.TempDir(), true, true, 10, nil)
	mgr.SetAntiEntropyInterval(40 * time.Millisecond)
	defer mgr.Shutdown()

	localSnap, _, err := mgr.JoinRemote(ctx, proxyHost.URL, hostSess.JoinCode, "alice", JoinSessionRequest{
		DeviceID:   "alice-dev",
		DeviceName: "Alice Laptop",
		Platform:   "linux",
	})
	if err != nil {
		t.Fatalf("JoinRemote: %v", err)
	}
	if localSnap.CurrentIndex != 0 || !localSnap.Playing {
		t.Fatalf("unexpected initial local mirror: idx=%d playing=%v", localSnap.CurrentIndex, localSnap.Playing)
	}

	// 4. Mutate host state (jump to track index 1 and pause) — SSE will NOT deliver these.
	jumpIdx := 1
	if _, _, err := hostSrv.sharedSessions.ExecuteCommand("admin", SessionCommandRequest{
		SessionID: hostSess.ID,
		Command:   "jump",
		Index:     &jumpIdx,
	}); err != nil {
		t.Fatalf("host jump: %v", err)
	}
	if _, _, err := hostSrv.sharedSessions.ExecuteCommand("admin", SessionCommandRequest{
		SessionID: hostSess.ID,
		Command:   "pause",
	}); err != nil {
		t.Fatalf("host pause: %v", err)
	}

	// 5. Wait for anti-entropy ticker to reconcile the guest mirror to the host's latest state.
	deadline := time.Now().Add(3 * time.Second)
	for {
		snap, _, ok := peerHub.GetSession(localSnap.ID)
		if ok && snap.CurrentIndex == 1 && !snap.Playing {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for anti-entropy reconciliation (got idx=%d playing=%v, polls=%d)",
				snap.CurrentIndex, snap.Playing, statePolls.Load())
		}
		time.Sleep(20 * time.Millisecond)
	}
	if statePolls.Load() == 0 {
		t.Fatalf("expected at least 1 anti-entropy state poll")
	}
}

func TestFederatedLyricsEnhancedCachingAndQuery(t *testing.T) {
	var regularHits, enhancedHits atomic.Int32
	remoteHTTP := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/rest/onzoku/sessions/guest/lyrics" {
			http.NotFound(w, r)
			return
		}
		isEnhanced := r.URL.Query().Get("enhanced") == "true"
		w.Header().Set("Content-Type", "application/json")
		if isEnhanced {
			enhancedHits.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"structuredLyrics": []types.StructuredLyrics{{
					Lang:   "en",
					Synced: true,
					Timing: "word",
					Line:   []types.Line{{Value: "Enhanced line"}},
				}},
			})
			return
		}
		regularHits.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"structuredLyrics": []types.StructuredLyrics{{
				Lang:   "en",
				Synced: true,
				Line:   []types.Line{{Value: "Regular line"}},
			}},
		})
	}))
	defer remoteHTTP.Close()

	hub := NewSharedSessionHub()
	mgr := NewFederatedSessionManager(hub, t.TempDir(), true, true, 10, nil)
	defer mgr.Shutdown()

	sessCtx, sessCancel := context.WithCancel(context.Background())
	defer sessCancel()
	fs := &federatedSession{
		localSessionID:  "lyr-sess",
		remoteServer:    strings.TrimRight(remoteHTTP.URL, "/"),
		remoteSessionID: "remote-lyr",
		remoteJoinCode:  "LYR123",
		tempDir:         t.TempDir(),
		ctx:             sessCtx,
		cancel:          sessCancel,
		tracks:          make(map[string]*types.Child),
		remoteCoverIDs:  make(map[string]string),
		covers:          make(map[string]*cachedCover),
		coverInflight:   make(map[string]*inflightCoverFetch),
		lyrics:          make(map[federatedLyricsKey][]types.StructuredLyrics),
		lyricsInflight:  make(map[federatedLyricsKey]*inflightLyricsFetch),
		files:           make(map[string]*prefetchedFile),
		inflight:        make(map[string]*inflightFetch),
	}
	mgr.mu.Lock()
	mgr.sessions["lyr-sess"] = fs
	mgr.mu.Unlock()

	ctx := context.Background()
	reg, err := mgr.ResolveLyrics(ctx, "lyr-sess", "t1", false)
	if err != nil || len(reg) != 1 || reg[0].Timing != "" {
		t.Fatalf("ResolveLyrics(false) = %+v, err=%v", reg, err)
	}
	enh, err := mgr.ResolveLyrics(ctx, "lyr-sess", "t1", true)
	if err != nil || len(enh) != 1 || enh[0].Timing != "word" {
		t.Fatalf("ResolveLyrics(true) = %+v, err=%v", enh, err)
	}
	// Repeat both calls to confirm independent caching.
	_, _ = mgr.ResolveLyrics(ctx, "lyr-sess", "t1", false)
	_, _ = mgr.ResolveLyrics(ctx, "lyr-sess", "t1", true)
	if regularHits.Load() != 1 || enhancedHits.Load() != 1 {
		t.Fatalf("expected 1 regular hit and 1 enhanced hit, got regular=%d enhanced=%d", regularHits.Load(), enhancedHits.Load())
	}
}

func TestFederatedAllowOthersSSEHeaderTokenAndNoDeadlock(t *testing.T) {
	var (
		joinCalls       atomic.Int32
		sseHeaderToken  atomic.Value
		sseQueryToken   atomic.Value
		sseConnected    = make(chan struct{}, 1)
	)
	remoteHTTP := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rest/onzoku/sessions/guest/join":
			joinCalls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"guestToken":  "secret-guest-tok",
				"serverNowMs": time.Now().UnixMilli(),
				"session": SharedSession{
					ID:          "remote-sec",
					JoinCode:    "SEC123",
					AllowOthers: true,
					GuestAccess: GuestAccessControl,
					Revision:    1,
					Queue:       []string{"t1"},
					Playing:     true,
				},
			})
		case "/rest/onzoku/sessions/guest/events":
			sseHeaderToken.Store(r.Header.Get("X-Onzoku-Session-Token"))
			sseQueryToken.Store(r.URL.Query().Get("guestToken"))
			select {
			case sseConnected <- struct{}{}:
			default:
			}
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			if fl, ok := w.(http.Flusher); ok {
				fl.Flush()
			}
			<-r.Context().Done()
		case "/rest/onzoku/sessions/guest/track":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"track": types.Child{ID: "t1", Title: "Song 1", Artist: "Artist 1"},
			})
		case "/rest/onzoku/sessions/guest/command":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"serverNowMs": time.Now().UnixMilli(),
				"session": SharedSession{
					ID:          "remote-sec",
					JoinCode:    "SEC123",
					AllowOthers: false,
					GuestAccess: GuestAccessControl,
					Revision:    2,
					Queue:       []string{"t1"},
					Playing:     true,
				},
			})
		case "/rest/onzoku/sessions/guest/leave":
			w.WriteHeader(http.StatusOK)
		default:
			http.NotFound(w, r)
		}
	}))
	defer remoteHTTP.Close()

	peerHub := NewSharedSessionHub()
	mgr := NewFederatedSessionManager(peerHub, t.TempDir(), true, true, 10, nil)
	defer mgr.Shutdown()

	// Callback that re-enters mgr.ResolveTrack (acquiring fs.mu) synchronously on UpdateFederatedState.
	// Before Fix 8, holding fs.mu across UpdateFederatedState caused a self-deadlock here.
	callbackDone := make(chan struct{}, 4)
	peerHub.SetOnSessionUpdated(func(snap SharedSession) {
		if len(snap.Queue) > 0 {
			if sid, rtid, ok := parseFederatedTrackID(snap.Queue[0]); ok {
				_, _ = mgr.ResolveTrack(context.Background(), sid, rtid)
			}
		}
		select {
		case callbackDone <- struct{}{}:
		default:
		}
	})

	ctx := context.Background()
	localSnap, _, err := mgr.JoinRemote(ctx, remoteHTTP.URL, "SEC123", "alice", JoinSessionRequest{
		DeviceID: "alice-dev",
	})
	if err != nil {
		t.Fatalf("JoinRemote alice: %v", err)
	}

	select {
	case <-sseConnected:
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for upstream SSE connection")
	}
	if got, _ := sseHeaderToken.Load().(string); got != "secret-guest-tok" {
		t.Fatalf("upstream SSE X-Onzoku-Session-Token = %q, want %q", got, "secret-guest-tok")
	}
	if got, _ := sseQueryToken.Load().(string); got != "" {
		t.Fatalf("upstream SSE should not send guestToken in URL query, got %q", got)
	}

	// ForwardCommand returns AllowOthers=false and triggers UpdateFederatedState + onSessionUpdated callback.
	// Must complete without deadlocking on fs.mu.
	doneCmd := make(chan error, 1)
	go func() {
		_, _, ferr := mgr.ForwardCommand(ctx, localSnap.ID, SessionCommandRequest{
			SessionID: localSnap.ID,
			DeviceID:  "alice-dev",
			Command:   "play",
		})
		doneCmd <- ferr
	}()
	select {
	case ferr := <-doneCmd:
		if ferr != nil {
			t.Fatalf("ForwardCommand: %v", ferr)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("ForwardCommand deadlocked (fs.mu held across UpdateFederatedState)")
	}

	// Second local user attempting JoinRemote while AllowOthers=false must get errSessionForbidden directly
	// without calling remote /guest/join again.
	joinsBefore := joinCalls.Load()
	_, _, err = mgr.JoinRemote(ctx, remoteHTTP.URL, "SEC123", "bob", JoinSessionRequest{
		DeviceID: "bob-dev",
	})
	if !errors.Is(err, errSessionForbidden) {
		t.Fatalf("JoinRemote with AllowOthers=false err = %v, want errSessionForbidden", err)
	}
	if joinCalls.Load() != joinsBefore {
		t.Fatalf("JoinRemote should not hit remote server when local JoinExistingFederated returns errSessionForbidden")
	}
}

func TestFederatedGuestEnqueueOwnTrackRouting(t *testing.T) {
	ctx := context.Background()

	// 1. Start Host Server H (with FederationAllowPrivate so it can fetch from local test peer server).
	t.Setenv("ONZOKU_FEDERATION", "true")
	t.Setenv("ONZOKU_FEDERATION_ALLOW_PRIVATE", "true")
	t.Setenv("ONZOKU_FEDERATION_CACHE_MB", "50")
	hostSrv := newTestServer(t)
	defer hostSrv.Shutdown()
	hostSrv.lyricProv = nil

	hostAudioDir := t.TempDir()
	hostTrackBytes := []byte("ID3-HOST-TRACK-PAYLOAD-1111111111111111111111111")
	hostTrackPath := filepath.Join(hostAudioDir, "host.mp3")
	if err := os.WriteFile(hostTrackPath, hostTrackBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	hostLibID, err := hostSrv.store.Scanner.UpsertLibrary(ctx, "Host Music", hostAudioDir)
	if err != nil {
		t.Fatalf("host UpsertLibrary: %v", err)
	}
	hostAdmin, _ := hostSrv.store.Users.GetUserByUsername(ctx, "admin")
	if err := hostSrv.store.Users.GrantLibraryAccess(ctx, hostAdmin.ID, hostLibID); err != nil {
		t.Fatalf("host GrantLibraryAccess: %v", err)
	}
	hostTrackID := subsonic.GenerateID()
	if err := hostSrv.store.Tracks.CreateTrack(ctx, &db.TrackModel{
		ID:        hostTrackID,
		LibraryID: sql.NullInt64{Int64: int64(hostLibID), Valid: true},
		FolderID:  hostAudioDir,
		Path:      hostTrackPath,
		Title:     "Host Opening Track",
		Artist:    "Host Band",
		Album:     "Host LP",
		Suffix:    "mp3",
		Size:      int64(len(hostTrackBytes)),
		Duration:  180,
		Lyrics:    []byte("[]"),
	}); err != nil {
		t.Fatalf("host CreateTrack: %v", err)
	}
	hostHTTP := httptest.NewServer(hostSrv.Router())
	defer hostHTTP.Close()

	// 2. Start Peer Server P1 (owns guestTrackID + unsharedTrackID) with its publicUrl configured.
	peer1Srv := newTestServer(t)
	defer peer1Srv.Shutdown()
	peer1Srv.lyricProv = nil

	peer1AudioDir := t.TempDir()
	peer1TrackBytes := []byte("ID3-PEER1-GUEST-TRACK-PAYLOAD-9999999999999999999999")
	peer1TrackPath := filepath.Join(peer1AudioDir, "guest.mp3")
	if err := os.WriteFile(peer1TrackPath, peer1TrackBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	peer1CoverPath := filepath.Join(peer1AudioDir, "cover.png")
	var pngBuf bytes.Buffer
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	img.Set(0, 0, color.RGBA{R: 0x33, G: 0x66, B: 0x99, A: 0xff})
	if err := png.Encode(&pngBuf, img); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(peer1CoverPath, pngBuf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	peer1LibID, err := peer1Srv.store.Scanner.UpsertLibrary(ctx, "Peer1 Music", peer1AudioDir)
	if err != nil {
		t.Fatalf("peer1 UpsertLibrary: %v", err)
	}
	peer1Alice, _ := peer1Srv.store.Users.GetUserByUsername(ctx, "alice")
	if err := peer1Srv.store.Users.GrantLibraryAccess(ctx, peer1Alice.ID, peer1LibID); err != nil {
		t.Fatalf("peer1 GrantLibraryAccess: %v", err)
	}
	guestTrackID := subsonic.GenerateID()
	unsharedTrackID := subsonic.GenerateID()
	for _, tr := range []*db.TrackModel{
		{
			ID:           guestTrackID,
			LibraryID:    sql.NullInt64{Int64: int64(peer1LibID), Valid: true},
			FolderID:     peer1AudioDir,
			Path:         peer1TrackPath,
			Title:        "Guest Contributed Track",
			Artist:       "Peer1 Artist",
			Album:        "Peer1 Album",
			Suffix:       "mp3",
			Size:         int64(len(peer1TrackBytes)),
			Duration:     205,
			EmbedArtPath: peer1CoverPath,
			Lyrics:       []byte("[]"),
		},
		{
			ID:        unsharedTrackID,
			LibraryID: sql.NullInt64{Int64: int64(peer1LibID), Valid: true},
			FolderID:  peer1AudioDir,
			Path:      peer1TrackPath,
			Title:     "Private Unshared Track",
			Artist:    "Peer1 Artist",
			Album:     "Peer1 Album",
			Suffix:    "mp3",
			Size:      int64(len(peer1TrackBytes)),
			Duration:  150,
			Lyrics:    []byte("[]"),
		},
	} {
		if err := peer1Srv.store.Tracks.CreateTrack(ctx, tr); err != nil {
			t.Fatalf("peer1 CreateTrack: %v", err)
		}
	}
	peer1HTTP := httptest.NewServer(peer1Srv.Router())
	defer peer1HTTP.Close()
	peer1Srv.config.PublicURL = peer1HTTP.URL

	// 3. Start Peer Server P2 (a second federated guest server that does NOT own guestTrackID).
	peer2Srv := newTestServer(t)
	defer peer2Srv.Shutdown()
	peer2Srv.lyricProv = nil
	peer2HTTP := httptest.NewServer(peer2Srv.Router())
	defer peer2HTTP.Close()

	httpDo := func(baseURL, method, path, auth string, body any) (*http.Response, []byte) {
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

	// 4. Host creates a shareable session with guestAccess="queue".
	cResp, cRaw := httpDo(hostHTTP.URL, http.MethodPost, "/rest/onzoku/sessions/create", adminAuth, map[string]any{
		"name":        "Federated DJ Room",
		"deviceId":    "host-dev",
		"deviceName":  "Host Desktop",
		"platform":    "linux",
		"queue":       []string{hostTrackID},
		"allowOthers": true,
		"guestAccess": GuestAccessQueue,
	})
	if cResp.StatusCode != http.StatusOK {
		t.Fatalf("host create status=%d body=%s", cResp.StatusCode, cRaw)
	}
	var hostCreated struct {
		Session SharedSession `json:"session"`
	}
	if err := json.Unmarshal(cRaw, &hostCreated); err != nil {
		t.Fatalf("decode host create: %v", err)
	}
	hostSess := hostCreated.Session

	// 5. Peer P1 (alice) and Peer P2 (alice) join the host session.
	j1Resp, j1Raw := httpDo(peer1HTTP.URL, http.MethodPost, "/rest/onzoku/sessions/join", aliceAuth, map[string]any{
		"code":       hostSess.JoinCode + "@" + hostHTTP.URL,
		"deviceId":   "p1-dev",
		"deviceName": "Peer1 Phone",
	})
	if j1Resp.StatusCode != http.StatusOK {
		t.Fatalf("peer1 join status=%d body=%s", j1Resp.StatusCode, j1Raw)
	}
	var p1Joined struct {
		Session SharedSession `json:"session"`
	}
	_ = json.Unmarshal(j1Raw, &p1Joined)

	j2Resp, j2Raw := httpDo(peer2HTTP.URL, http.MethodPost, "/rest/onzoku/sessions/join", aliceAuth, map[string]any{
		"code":       hostSess.JoinCode + "@" + hostHTTP.URL,
		"deviceId":   "p2-dev",
		"deviceName": "Peer2 Laptop",
	})
	if j2Resp.StatusCode != http.StatusOK {
		t.Fatalf("peer2 join status=%d body=%s", j2Resp.StatusCode, j2Raw)
	}
	var p2Joined struct {
		Session SharedSession `json:"session"`
	}
	_ = json.Unmarshal(j2Raw, &p2Joined)

	// 6. Alice on Peer P1 enqueues her own local track (guestTrackID).
	enqResp, enqRaw := httpDo(peer1HTTP.URL, http.MethodPost, "/rest/onzoku/sessions/command", aliceAuth, map[string]any{
		"sessionId": p1Joined.Session.ID,
		"deviceId":  "p1-dev",
		"command":   "enqueue",
		"mode":      "end",
		"trackIds":  []string{guestTrackID},
	})
	if enqResp.StatusCode != http.StatusOK {
		t.Fatalf("peer1 enqueue status=%d body=%s", enqResp.StatusCode, enqRaw)
	}
	var p1After struct {
		Session SharedSession `json:"session"`
	}
	_ = json.Unmarshal(enqRaw, &p1After)
	if len(p1After.Session.Queue) != 2 {
		t.Fatalf("expected 2 tracks in peer1 queue after enqueue, got %v", p1After.Session.Queue)
	}
	p1ContributedFedID := p1After.Session.Queue[1]

	// 7. Verify Host Server H has the canonical fed:<hostSessID>:peer-... track in its queue
	//    and Host's admin resolves full metadata, stream, and cover art routed to Peer P1!
	hostSnap, _, ok := hostSrv.sharedSessions.GetSession(hostSess.ID)
	if !ok || len(hostSnap.Queue) != 2 {
		t.Fatalf("host session queue = %v, want 2 tracks", hostSnap.Queue)
	}
	hostPeerTrackID := hostSnap.Queue[1]
	if sid, pk, isFed := parseFederatedTrackID(hostPeerTrackID); !isFed || sid != hostSess.ID || !strings.HasPrefix(pk, "peer-") {
		t.Fatalf("expected canonical hosted peer track ID fed:%s:peer-..., got %q", hostSess.ID, hostPeerTrackID)
	}

	hostSongResp, hostSongRaw := httpDo(hostHTTP.URL, http.MethodGet, "/rest/getSong.view?id="+url.QueryEscape(hostPeerTrackID), adminAuth, nil)
	if hostSongResp.StatusCode != http.StatusOK || !strings.Contains(string(hostSongRaw), `"title":"Guest Contributed Track"`) {
		t.Fatalf("host getSong for peer1 track status=%d body=%s", hostSongResp.StatusCode, hostSongRaw)
	}
	hostStreamResp, hostStreamRaw := httpDo(hostHTTP.URL, http.MethodGet, "/rest/stream.view?id="+url.QueryEscape(hostPeerTrackID), adminAuth, nil)
	if hostStreamResp.StatusCode != http.StatusOK || !bytes.Equal(hostStreamRaw, peer1TrackBytes) {
		t.Fatalf("host stream for peer1 track status=%d len=%d want=%d", hostStreamResp.StatusCode, len(hostStreamRaw), len(peer1TrackBytes))
	}
	hostCoverResp, hostCoverRaw := httpDo(hostHTTP.URL, http.MethodGet, "/rest/getCoverArt.view?id="+url.QueryEscape(hostPeerTrackID), adminAuth, nil)
	if hostCoverResp.StatusCode != http.StatusOK || len(hostCoverRaw) == 0 {
		t.Fatalf("host coverArt for peer1 track status=%d len=%d", hostCoverResp.StatusCode, len(hostCoverRaw))
	}

	// 8. Verify Peer P1 (alice) resolves her own contributed track locally (short-circuit) with full metadata & audio.
	p1SongResp, p1SongRaw := httpDo(peer1HTTP.URL, http.MethodGet, "/rest/getSong.view?id="+url.QueryEscape(p1ContributedFedID), aliceAuth, nil)
	if p1SongResp.StatusCode != http.StatusOK || !strings.Contains(string(p1SongRaw), `"title":"Guest Contributed Track"`) {
		t.Fatalf("peer1 local getSong status=%d body=%s", p1SongResp.StatusCode, p1SongRaw)
	}
	p1StreamResp, p1StreamRaw := httpDo(peer1HTTP.URL, http.MethodGet, "/rest/stream.view?id="+url.QueryEscape(p1ContributedFedID), aliceAuth, nil)
	if p1StreamResp.StatusCode != http.StatusOK || !bytes.Equal(p1StreamRaw, peer1TrackBytes) {
		t.Fatalf("peer1 local stream status=%d len=%d want=%d", p1StreamResp.StatusCode, len(p1StreamRaw), len(peer1TrackBytes))
	}

	// 9. Verify Peer P2 (second federated guest) resolves Peer P1's track via Host -> Peer P1!
	p2ContributedFedID := formatFederatedTrackID(p2Joined.Session.ID, hostPeerTrackID)
	p2SongResp, p2SongRaw := httpDo(peer2HTTP.URL, http.MethodGet, "/rest/getSong.view?id="+url.QueryEscape(p2ContributedFedID), aliceAuth, nil)
	if p2SongResp.StatusCode != http.StatusOK || !strings.Contains(string(p2SongRaw), `"title":"Guest Contributed Track"`) {
		t.Fatalf("peer2 getSong for peer1 track status=%d body=%s", p2SongResp.StatusCode, p2SongRaw)
	}
	p2StreamResp, p2StreamRaw := httpDo(peer2HTTP.URL, http.MethodGet, "/rest/stream.view?id="+url.QueryEscape(p2ContributedFedID), aliceAuth, nil)
	if p2StreamResp.StatusCode != http.StatusOK || !bytes.Equal(p2StreamRaw, peer1TrackBytes) {
		t.Fatalf("peer2 stream for peer1 track status=%d len=%d want=%d", p2StreamResp.StatusCode, len(p2StreamRaw), len(peer1TrackBytes))
	}

	// 10. Security: Peer P1 must reject requests for unshared tracks or wrong tokens.
	unauthReq, _ := http.NewRequestWithContext(ctx, http.MethodGet, peer1HTTP.URL+"/rest/onzoku/sessions/peer/track?sessionId="+p1Joined.Session.ID+"&id="+guestTrackID, nil)
	unauthReq.Header.Set("X-Onzoku-Session-Token", "wrong-token")
	unauthResp, _ := http.DefaultClient.Do(unauthReq)
	_ = unauthResp.Body.Close()
	if unauthResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for wrong peer token, got %d", unauthResp.StatusCode)
	}

	fs := peer1Srv.federatedSessions.getSession(p1Joined.Session.ID)
	unsharedReq, _ := http.NewRequestWithContext(ctx, http.MethodGet, peer1HTTP.URL+"/rest/onzoku/sessions/peer/track?sessionId="+p1Joined.Session.ID+"&id="+unsharedTrackID, nil)
	unsharedReq.Header.Set("X-Onzoku-Session-Token", fs.sourceToken)
	unsharedResp, _ := http.DefaultClient.Do(unsharedReq)
	_ = unsharedResp.Body.Close()
	if unsharedResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for unshared track on peer, got %d", unsharedResp.StatusCode)
	}
}

func TestSameServerGuestEnqueueCrossLibraryTrack(t *testing.T) {
	ctx := context.Background()
	srv := newTestServer(t)
	defer srv.Shutdown()
	srv.lyricProv = nil

	// Create two separate libraries: lib1 (admin only) and lib2 (alice only).
	dir1 := t.TempDir()
	dir2 := t.TempDir()
	hostBytes := []byte("ID3-ADMIN-PRIVATE-LIB-TRACK-111111111111")
	aliceBytes := []byte("ID3-ALICE-PRIVATE-LIB-TRACK-222222222222")
	hostPath := filepath.Join(dir1, "admin.mp3")
	alicePath := filepath.Join(dir2, "alice.mp3")
	if err := os.WriteFile(hostPath, hostBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(alicePath, aliceBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	lib1, err := srv.store.Scanner.UpsertLibrary(ctx, "Admin Lib", dir1)
	if err != nil {
		t.Fatal(err)
	}
	lib2, err := srv.store.Scanner.UpsertLibrary(ctx, "Alice Lib", dir2)
	if err != nil {
		t.Fatal(err)
	}
	adminUser, _ := srv.store.Users.GetUserByUsername(ctx, "admin")
	aliceUser, _ := srv.store.Users.GetUserByUsername(ctx, "alice")
	if err := srv.store.Users.GrantLibraryAccess(ctx, adminUser.ID, lib1); err != nil {
		t.Fatal(err)
	}
	if err := srv.store.Users.GrantLibraryAccess(ctx, aliceUser.ID, lib2); err != nil {
		t.Fatal(err)
	}

	hostTrackID := subsonic.GenerateID()
	aliceTrackID := subsonic.GenerateID()
	if err := srv.store.Tracks.CreateTrack(ctx, &db.TrackModel{
		ID:        hostTrackID,
		LibraryID: sql.NullInt64{Int64: int64(lib1), Valid: true},
		FolderID:  dir1,
		Path:      hostPath,
		Title:     "Admin Private Track",
		Artist:    "Admin Artist",
		Suffix:    "mp3",
		Size:      int64(len(hostBytes)),
		Duration:  120,
		Lyrics:    []byte("[]"),
	}); err != nil {
		t.Fatal(err)
	}
	if err := srv.store.Tracks.CreateTrack(ctx, &db.TrackModel{
		ID:        aliceTrackID,
		LibraryID: sql.NullInt64{Int64: int64(lib2), Valid: true},
		FolderID:  dir2,
		Path:      alicePath,
		Title:     "Alice Private Track",
		Artist:    "Alice Artist",
		Suffix:    "mp3",
		Size:      int64(len(aliceBytes)),
		Duration:  140,
		Lyrics:    []byte("[]"),
	}); err != nil {
		t.Fatal(err)
	}

	ts := httptest.NewServer(srv.Router())
	defer ts.Close()

	httpDo := func(method, path, auth string, body any) (*http.Response, []byte) {
		t.Helper()
		var buf bytes.Buffer
		if body != nil {
			_ = json.NewEncoder(&buf).Encode(body)
		}
		sep := "?"
		if strings.Contains(path, "?") {
			sep = "&"
		}
		req, _ := http.NewRequestWithContext(ctx, method, ts.URL+path+sep+auth+"&v=1.16.1&c=kikite&f=json", &buf)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("http %s %s: %v", method, path, err)
		}
		raw, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		return resp, raw
	}

	adminAuth := "u=admin&p=password"
	aliceAuth := "u=alice&p=wonderland"

	// 1. Admin creates session with hostTrackID and guestAccess="queue".
	cResp, cRaw := httpDo(http.MethodPost, "/rest/onzoku/sessions/create", adminAuth, map[string]any{
		"name":        "Same Server Room",
		"deviceId":    "admin-dev",
		"queue":       []string{hostTrackID},
		"allowOthers": true,
		"guestAccess": GuestAccessQueue,
	})
	if cResp.StatusCode != http.StatusOK {
		t.Fatalf("create status=%d body=%s", cResp.StatusCode, cRaw)
	}
	var created struct {
		Session SharedSession `json:"session"`
	}
	_ = json.Unmarshal(cRaw, &created)
	sess := created.Session

	// 2. Alice joins and enqueues aliceTrackID (from Alice's private library).
	jResp, jRaw := httpDo(http.MethodPost, "/rest/onzoku/sessions/join", aliceAuth, map[string]any{
		"joinCode": sess.JoinCode,
		"deviceId": "alice-dev",
	})
	if jResp.StatusCode != http.StatusOK {
		t.Fatalf("alice join status=%d body=%s", jResp.StatusCode, jRaw)
	}
	eResp, eRaw := httpDo(http.MethodPost, "/rest/onzoku/sessions/command", aliceAuth, map[string]any{
		"sessionId": sess.ID,
		"deviceId":  "alice-dev",
		"command":   "enqueue",
		"mode":      "end",
		"trackIds":  []string{aliceTrackID},
	})
	if eResp.StatusCode != http.StatusOK {
		t.Fatalf("alice enqueue status=%d body=%s", eResp.StatusCode, eRaw)
	}

	// 3. Admin (host) resolves Alice's track metadata and stream via session fallback.
	sResp, sRaw := httpDo(http.MethodGet, "/rest/getSong.view?id="+aliceTrackID, adminAuth, nil)
	if sResp.StatusCode != http.StatusOK || !strings.Contains(string(sRaw), `"title":"Alice Private Track"`) {
		t.Fatalf("admin getSong for alice track status=%d body=%s", sResp.StatusCode, sRaw)
	}
	stResp, stRaw := httpDo(http.MethodGet, "/rest/stream.view?id="+aliceTrackID, adminAuth, nil)
	if stResp.StatusCode != http.StatusOK || !bytes.Equal(stRaw, aliceBytes) {
		t.Fatalf("admin stream for alice track status=%d len=%d", stResp.StatusCode, len(stRaw))
	}

	// 4. Alice (guest) resolves Admin's track metadata and stream via session fallback.
	aResp, aRaw := httpDo(http.MethodGet, "/rest/getSong.view?id="+hostTrackID, aliceAuth, nil)
	if aResp.StatusCode != http.StatusOK || !strings.Contains(string(aRaw), `"title":"Admin Private Track"`) {
		t.Fatalf("alice getSong for admin track status=%d body=%s", aResp.StatusCode, aRaw)
	}

	// 5. Unauthenticated guest endpoint also resolves Alice's contributed track.
	gResp, err := http.Get(ts.URL + "/rest/onzoku/sessions/guest/track?sessionId=" + sess.ID + "&code=" + sess.JoinCode + "&id=" + aliceTrackID)
	if err != nil {
		t.Fatalf("guest track req: %v", err)
	}
	gRaw, _ := io.ReadAll(gResp.Body)
	_ = gResp.Body.Close()
	if gResp.StatusCode != http.StatusOK || !strings.Contains(string(gRaw), `"title":"Alice Private Track"`) {
		t.Fatalf("guest/track for alice track status=%d body=%s", gResp.StatusCode, gRaw)
	}

	// 6. Once both leave and session is deleted, Admin can no longer resolve Alice's private track.
	_, _ = httpDo(http.MethodPost, "/rest/onzoku/sessions/leave", aliceAuth, map[string]any{"sessionId": sess.ID, "deviceId": "alice-dev"})
	_, _ = httpDo(http.MethodPost, "/rest/onzoku/sessions/leave", adminAuth, map[string]any{"sessionId": sess.ID, "deviceId": "admin-dev"})
	afterResp, afterRaw := httpDo(http.MethodGet, "/rest/getSong.view?id="+aliceTrackID, adminAuth, nil)
	if !strings.Contains(string(afterRaw), `"status":"failed"`) {
		t.Fatalf("expected failed getSong after session ended, status=%d body=%s", afterResp.StatusCode, afterRaw)
	}
}

func TestFederatedHTTPClientNoProxyAndStripsTokenOnCrossOriginRedirect(t *testing.T) {
	pubClient := newFederatedHTTPClient(false)
	tr, ok := pubClient.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("expected *http.Transport, got %T", pubClient.Transport)
	}
	if tr.Proxy != nil {
		t.Fatalf("expected Proxy == nil when allowPrivate=false")
	}

	origReq, _ := http.NewRequest(http.MethodGet, "https://host-a.example.com/rest/onzoku/sessions/guest/track", nil)
	origReq.Header.Set("X-Onzoku-Session-Token", "secret-session-tok")
	origReq.Header.Set("Authorization", "Bearer secret-auth")

	// Same-origin redirect preserves headers.
	sameReq, _ := http.NewRequest(http.MethodGet, "https://host-a.example.com/other", nil)
	sameReq.Header = origReq.Header.Clone()
	if err := pubClient.CheckRedirect(sameReq, []*http.Request{origReq}); err != nil {
		t.Fatalf("same-origin redirect failed: %v", err)
	}
	if sameReq.Header.Get("X-Onzoku-Session-Token") != "secret-session-tok" {
		t.Fatalf("expected same-origin redirect to preserve X-Onzoku-Session-Token")
	}

	// Cross-origin redirect strips X-Onzoku-Session-Token and Authorization.
	crossReq, _ := http.NewRequest(http.MethodGet, "https://host-b.example.com/leak", nil)
	crossReq.Header = origReq.Header.Clone()
	if err := pubClient.CheckRedirect(crossReq, []*http.Request{origReq}); err != nil {
		t.Fatalf("cross-origin redirect failed: %v", err)
	}
	if crossReq.Header.Get("X-Onzoku-Session-Token") != "" || crossReq.Header.Get("Authorization") != "" {
		t.Fatalf("expected cross-origin redirect to strip auth headers, got token=%q auth=%q",
			crossReq.Header.Get("X-Onzoku-Session-Token"), crossReq.Header.Get("Authorization"))
	}
}

func TestFederatedCoverCacheEviction(t *testing.T) {
	mgr := NewFederatedSessionManager(NewSharedSessionHub(), t.TempDir(), true, true, 1, nil)
	defer mgr.Shutdown()
	mgr.mu.Lock()
	mgr.maxCacheBytes = 100
	mgr.mu.Unlock()

	tmpDir := t.TempDir()
	c1 := filepath.Join(tmpDir, "c1.img")
	c2 := filepath.Join(tmpDir, "c2.img")
	_ = os.WriteFile(c1, make([]byte, 80), 0o644)
	_ = os.WriteFile(c2, make([]byte, 80), 0o644)

	sessCtx, sessCancel := context.WithCancel(context.Background())
	fs := &federatedSession{
		localSessionID: "sess-cover-evict",
		tempDir:        tmpDir,
		ctx:            sessCtx,
		cancel:         sessCancel,
		covers: map[string]*cachedCover{
			"old:0": {path: c1, size: 80, lastAccess: time.Now().Add(-time.Minute)},
			"new:0": {path: c2, size: 80, lastAccess: time.Now()},
		},
		files: make(map[string]*prefetchedFile),
	}
	mgr.mu.Lock()
	mgr.sessions[fs.localSessionID] = fs
	mgr.mu.Unlock()

	mgr.evictCacheWithKeep(fs.localSessionID, "", "new:0")

	fs.mu.Lock()
	_, oldExists := fs.covers["old:0"]
	_, newExists := fs.covers["new:0"]
	fs.mu.Unlock()
	if oldExists {
		t.Fatalf("expected old cover to be evicted")
	}
	if !newExists {
		t.Fatalf("expected kept cover to remain")
	}
	if _, err := os.Stat(c1); !os.IsNotExist(err) {
		t.Fatalf("expected evicted cover file to be removed from disk, stat err=%v", err)
	}
}
