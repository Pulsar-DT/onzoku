package server

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pulsar-dt/onzoku/internal/db"
	"github.com/pulsar-dt/onzoku/internal/subsonic"
)

func boolPtr(v bool) *bool    { return &v }
func int64Ptr(v int64) *int64 { return &v }

func TestSharedSessionsLifecycleAndAuth(t *testing.T) {
	srv := newTestServer(t)
	defer srv.Shutdown()

	router := srv.Router()

	call := func(method, path, auth string, body any) *httptest.ResponseRecorder {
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
		req := httptest.NewRequest(method, "http://localhost"+path+sep+auth+"&v=1.16.1&c=test&f=json", &buf)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		return w
	}

	adminAuth := "u=admin&p=password"
	aliceAuth := "u=alice&p=wonderland"

	// 0. OpenSubsonic extension advertisement includes sharedSessions v1.
	extResp := call(http.MethodGet, "/rest/getOpenSubsonicExtensions.view", adminAuth, nil)
	if extResp.Code != http.StatusOK {
		t.Fatalf("extensions status = %d", extResp.Code)
	}
	if !strings.Contains(extResp.Body.String(), `"name":"sharedSessions"`) {
		t.Fatalf("expected sharedSessions extension in %s", extResp.Body.String())
	}

	// 1. Admin creates a session on desktop device.
	createRec := call(http.MethodPost, "/rest/onzoku/sessions/create", adminAuth, map[string]any{
		"name":           "Living Room",
		"deviceId":       "dev-desktop",
		"deviceName":     "Admin Desktop",
		"platform":       "linux",
		"activeOutputId": "dac-1",
		"audioOutputs": []map[string]any{
			{"id": "dac-1", "name": "USB DAC", "isDefault": true},
			{"id": "hp-1", "name": "Headphones", "isDefault": false},
		},
		"queue":        []string{"t1", "t2", "t3"},
		"currentIndex": 0,
		"playing":      true,
		"positionMs":   1200,
		"volume":       0.8,
	})
	if createRec.Code != http.StatusOK {
		t.Fatalf("create status = %d body=%s", createRec.Code, createRec.Body.String())
	}
	var createRes struct {
		Session     SharedSession `json:"session"`
		ServerNowMs int64         `json:"serverNowMs"`
	}
	if err := json.Unmarshal(createRec.Body.Bytes(), &createRes); err != nil {
		t.Fatalf("decode create: %v", err)
	}
	sess := createRes.Session
	if sess.ID == "" || len(sess.JoinCode) != 6 || sess.JoinCode != strings.ToUpper(sess.JoinCode) {
		t.Fatalf("unexpected session id/joinCode: %+v", sess)
	}
	if sess.OwnerUsername != "admin" || sess.AllowOthers {
		t.Fatalf("unexpected owner/allowOthers: %+v", sess)
	}
	if len(sess.Devices) != 1 || !sess.Devices[0].IsOutputActive || sess.Devices[0].Volume != 0.8 {
		t.Fatalf("unexpected creator device: %+v", sess.Devices)
	}

	// 2. List isolation: admin sees 1 session, alice sees 0.
	adminList := call(http.MethodGet, "/rest/onzoku/sessions", adminAuth, nil)
	var listRes struct {
		Sessions    []SharedSession `json:"sessions"`
		ServerNowMs int64           `json:"serverNowMs"`
	}
	if err := json.Unmarshal(adminList.Body.Bytes(), &listRes); err != nil {
		t.Fatalf("decode admin list: %v", err)
	}
	if len(listRes.Sessions) != 1 || listRes.Sessions[0].ID != sess.ID {
		t.Fatalf("admin expected 1 session, got %+v", listRes.Sessions)
	}

	aliceList := call(http.MethodGet, "/rest/onzoku/sessions", aliceAuth, nil)
	listRes.Sessions = nil
	if err := json.Unmarshal(aliceList.Body.Bytes(), &listRes); err != nil {
		t.Fatalf("decode alice list: %v", err)
	}
	if len(listRes.Sessions) != 0 {
		t.Fatalf("alice expected 0 sessions, got %+v", listRes.Sessions)
	}

	// 3. Owner joins with a second device by sessionId (remote-control mode: isOutputActive=false).
	joinRec := call(http.MethodPost, "/rest/onzoku/sessions/join", adminAuth, map[string]any{
		"sessionId":  sess.ID,
		"deviceId":   "dev-phone",
		"deviceName": "Admin Phone",
		"platform":   "ios",
	})
	if joinRec.Code != http.StatusOK {
		t.Fatalf("owner second device join status=%d body=%s", joinRec.Code, joinRec.Body.String())
	}
	var joinRes struct {
		Session SharedSession `json:"session"`
	}
	_ = json.Unmarshal(joinRec.Body.Bytes(), &joinRes)
	if len(joinRes.Session.Devices) != 2 {
		t.Fatalf("expected 2 devices, got %d", len(joinRes.Session.Devices))
	}
	if joinRes.Session.Devices[1].IsOutputActive {
		t.Fatalf("expected joined device to default to isOutputActive=false")
	}

	// 4. Alice tries to join by joinCode while allowOthers=false -> rejected (403 / ErrForbidden).
	aliceReject := call(http.MethodPost, "/rest/onzoku/sessions/join", aliceAuth, map[string]any{
		"joinCode":   strings.ToLower(sess.JoinCode),
		"deviceId":   "dev-alice",
		"deviceName": "Alice Laptop",
		"platform":   "macos",
	})
	if aliceReject.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for alice join when allowOthers=false, got %d body=%s", aliceReject.Code, aliceReject.Body.String())
	}
	var errRes struct {
		OK   bool `json:"ok"`
		Code int  `json:"code"`
	}
	_ = json.Unmarshal(aliceReject.Body.Bytes(), &errRes)
	if errRes.Code != subsonic.ErrForbidden {
		t.Fatalf("expected ErrForbidden (%d), got %d", subsonic.ErrForbidden, errRes.Code)
	}

	// 5. Admin enables shareability; alice joins by lowercase joinCode.
	shareRec := call(http.MethodPost, "/rest/onzoku/sessions/command", adminAuth, map[string]any{
		"sessionId":   sess.ID,
		"command":     "setShareable",
		"allowOthers": true,
	})
	if shareRec.Code != http.StatusOK {
		t.Fatalf("setShareable status=%d body=%s", shareRec.Code, shareRec.Body.String())
	}

	aliceJoin := call(http.MethodPost, "/rest/onzoku/sessions/join", aliceAuth, map[string]any{
		"joinCode":   strings.ToLower(sess.JoinCode),
		"deviceId":   "dev-alice",
		"deviceName": "Alice Laptop",
		"platform":   "macos",
	})
	if aliceJoin.Code != http.StatusOK {
		t.Fatalf("alice join status=%d body=%s", aliceJoin.Code, aliceJoin.Body.String())
	}

	// Alice now sees the session in her list.
	aliceList2 := call(http.MethodGet, "/rest/onzoku/sessions", aliceAuth, nil)
	listRes.Sessions = nil
	_ = json.Unmarshal(aliceList2.Body.Bytes(), &listRes)
	if len(listRes.Sessions) != 1 || listRes.Sessions[0].ID != sess.ID {
		t.Fatalf("alice expected 1 joined session, got %+v", listRes.Sessions)
	}

	// 6. Non-owner (alice) cannot call setShareable -> 403 / ErrForbidden.
	aliceShare := call(http.MethodPost, "/rest/onzoku/sessions/command", aliceAuth, map[string]any{
		"sessionId":   sess.ID,
		"command":     "setShareable",
		"allowOthers": false,
	})
	if aliceShare.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-owner setShareable, got %d body=%s", aliceShare.Code, aliceShare.Body.String())
	}
	errRes.Code = 0
	_ = json.Unmarshal(aliceShare.Body.Bytes(), &errRes)
	if errRes.Code != subsonic.ErrForbidden {
		t.Fatalf("expected ErrForbidden (%d), got %d", subsonic.ErrForbidden, errRes.Code)
	}

	// 7. Shared queue editing by both users.
	ctx := context.Background()
	libID, err := srv.store.Scanner.UpsertLibrary(ctx, "SessionLib", t.TempDir())
	if err != nil {
		t.Fatalf("upsert library: %v", err)
	}
	for _, uname := range []string{"admin", "alice"} {
		if u, uerr := srv.store.Users.GetUserByUsername(ctx, uname); uerr == nil && u != nil {
			if gerr := srv.store.Users.GrantLibraryAccess(ctx, u.ID, libID); gerr != nil {
				t.Fatalf("grant %s library access: %v", uname, gerr)
			}
		}
	}
	for _, tid := range []string{"t4", "t5"} {
		if err := srv.store.Tracks.CreateTrack(ctx, &db.TrackModel{
			ID:        tid,
			LibraryID: sql.NullInt64{Int64: int64(libID), Valid: true},
			Path:      "/music/" + tid + ".mp3",
			Title:     "Track " + tid,
			Artist:    "Artist",
			Album:     "Album",
			Suffix:    "mp3",
			Lyrics:    []byte("[]"),
		}); err != nil {
			t.Fatalf("create track %s: %v", tid, err)
		}
	}
	// Alice enqueues "t4" next (after currentIndex=0 -> [t1, t4, t2, t3])
	enqNext := call(http.MethodPost, "/rest/onzoku/sessions/command", aliceAuth, map[string]any{
		"sessionId": sess.ID,
		"command":   "enqueue",
		"trackIds":  []string{"t4"},
		"mode":      "next",
	})
	if enqNext.Code != http.StatusOK {
		t.Fatalf("enqueue next status=%d body=%s", enqNext.Code, enqNext.Body.String())
	}
	// Admin enqueues "t5" at end -> [t1, t4, t2, t3, t5]
	enqEnd := call(http.MethodPost, "/rest/onzoku/sessions/command", adminAuth, map[string]any{
		"sessionId": sess.ID,
		"command":   "enqueue",
		"trackIds":  []string{"t5"},
		"mode":      "end",
	})
	if enqEnd.Code != http.StatusOK {
		t.Fatalf("enqueue end status=%d body=%s", enqEnd.Code, enqEnd.Body.String())
	}
	// Alice jumps to index 1 ("t4"), then moves index 1 to index 3 -> currentIndex follows to 3.
	_ = call(http.MethodPost, "/rest/onzoku/sessions/command", aliceAuth, map[string]any{
		"sessionId": sess.ID,
		"command":   "jump",
		"index":     1,
	})
	moveRec := call(http.MethodPost, "/rest/onzoku/sessions/command", aliceAuth, map[string]any{
		"sessionId": sess.ID,
		"command":   "move",
		"fromIndex": 1,
		"toIndex":   3,
	})
	var cmdRes struct {
		Session SharedSession `json:"session"`
	}
	_ = json.Unmarshal(moveRec.Body.Bytes(), &cmdRes)
	wantQueue := []string{"t1", "t2", "t3", "t4", "t5"}
	if strings.Join(cmdRes.Session.Queue, ",") != strings.Join(wantQueue, ",") || cmdRes.Session.CurrentIndex != 3 {
		t.Fatalf("after move: queue=%v currentIndex=%d", cmdRes.Session.Queue, cmdRes.Session.CurrentIndex)
	}

	// Admin removes index 0 ("t1") -> currentIndex shifts to 2 ("t4").
	remRec := call(http.MethodPost, "/rest/onzoku/sessions/command", adminAuth, map[string]any{
		"sessionId": sess.ID,
		"command":   "removeAt",
		"index":     0,
	})
	_ = json.Unmarshal(remRec.Body.Bytes(), &cmdRes)
	if len(cmdRes.Session.Queue) != 4 || cmdRes.Session.CurrentIndex != 2 || cmdRes.Session.Queue[2] != "t4" {
		t.Fatalf("after removeAt: queue=%v currentIndex=%d", cmdRes.Session.Queue, cmdRes.Session.CurrentIndex)
	}

	// 8. Exclusive output switching (handoff to dev-phone + audioOutputId update).
	handoffRec := call(http.MethodPost, "/rest/onzoku/sessions/command", adminAuth, map[string]any{
		"sessionId":      sess.ID,
		"command":        "setOutput",
		"targetDeviceId": "dev-phone",
		"exclusive":      true,
		"audioOutputId":  "airpods",
	})
	if handoffRec.Code != http.StatusOK {
		t.Fatalf("exclusive handoff status=%d body=%s", handoffRec.Code, handoffRec.Body.String())
	}
	_ = json.Unmarshal(handoffRec.Body.Bytes(), &cmdRes)
	for _, d := range cmdRes.Session.Devices {
		if d.DeviceID == "dev-phone" {
			if !d.IsOutputActive || d.ActiveOutputID != "airpods" {
				t.Fatalf("dev-phone expected active+airpods, got %+v", d)
			}
		} else if d.IsOutputActive {
			t.Fatalf("device %s should be inactive after exclusive handoff", d.DeviceID)
		}
	}

	// 9. Multi-output Listen-Along toggle: alice enables output on dev-alice (exclusive=false, active=true).
	listenAlongRec := call(http.MethodPost, "/rest/onzoku/sessions/command", aliceAuth, map[string]any{
		"sessionId":      sess.ID,
		"command":        "setOutput",
		"targetDeviceId": "dev-alice",
		"exclusive":      false,
		"active":         true,
	})
	if listenAlongRec.Code != http.StatusOK {
		t.Fatalf("listen-along status=%d body=%s", listenAlongRec.Code, listenAlongRec.Body.String())
	}
	_ = json.Unmarshal(listenAlongRec.Body.Bytes(), &cmdRes)
	activeCount := 0
	for _, d := range cmdRes.Session.Devices {
		if d.IsOutputActive {
			activeCount++
		}
	}
	if activeCount != 2 {
		t.Fatalf("expected 2 active outputs in Listen-Along mode, got %d (%+v)", activeCount, cmdRes.Session.Devices)
	}

	// Device volume clamping.
	volRec := call(http.MethodPost, "/rest/onzoku/sessions/command", aliceAuth, map[string]any{
		"sessionId":      sess.ID,
		"command":        "setDeviceVolume",
		"targetDeviceId": "dev-alice",
		"volume":         1.7,
	})
	_ = json.Unmarshal(volRec.Body.Bytes(), &cmdRes)
	for _, d := range cmdRes.Session.Devices {
		if d.DeviceID == "dev-alice" && d.Volume != 1.0 {
			t.Fatalf("expected clamped volume 1.0, got %v", d.Volume)
		}
	}

	// 10. Leave: alice cannot kick admin's device; alice leaves her own device; admin leaves remaining devices -> session deleted.
	badLeave := call(http.MethodPost, "/rest/onzoku/sessions/leave", aliceAuth, map[string]any{
		"sessionId": sess.ID,
		"deviceId":  "dev-desktop",
	})
	if badLeave.Code != http.StatusForbidden {
		t.Fatalf("expected 403 when alice tries to remove admin device, got %d", badLeave.Code)
	}

	for _, tc := range []struct {
		auth        string
		deviceID    string
		wantDeleted bool
	}{
		{aliceAuth, "dev-alice", false},
		{adminAuth, "dev-phone", false},
		{adminAuth, "dev-desktop", true},
	} {
		rec := call(http.MethodPost, "/rest/onzoku/sessions/leave", tc.auth, map[string]any{
			"sessionId": sess.ID,
			"deviceId":  tc.deviceID,
		})
		if rec.Code != http.StatusOK {
			t.Fatalf("leave %s status=%d body=%s", tc.deviceID, rec.Code, rec.Body.String())
		}
		var lr struct {
			OK      bool `json:"ok"`
			Deleted bool `json:"deleted"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &lr)
		if !lr.OK || lr.Deleted != tc.wantDeleted {
			t.Fatalf("leave %s: got %+v, want deleted=%v", tc.deviceID, lr, tc.wantDeleted)
		}
	}
}

func TestSharedSessionLivePositionAndStaleReaping(t *testing.T) {
	hub := NewSharedSessionHub()
	now := time.Unix(1_700_000_000, 0).UTC()
	hub.now = func() time.Time { return now }

	sess, _, err := hub.Create("admin", CreateSessionRequest{
		DeviceID:   "d1",
		DeviceName: "Desk",
		Queue:      []string{"track-a", "track-b"},
		Playing:    boolPtr(true),
		PositionMs: int64Ptr(10_000),
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}

	// Advance clock by 5.5 seconds while playing.
	now = now.Add(5500 * time.Millisecond)
	if got := sess.LivePositionMs(now.UnixMilli()); got != 15_500 {
		t.Fatalf("LivePositionMs = %d, want 15500", got)
	}

	// Pause snapshots computed position (15500ms).
	paused, _, err := hub.ExecuteCommand("admin", SessionCommandRequest{
		SessionID: sess.ID,
		Command:   "pause",
	})
	if err != nil {
		t.Fatalf("pause: %v", err)
	}
	if paused.Playing || paused.PositionMs != 15_500 {
		t.Fatalf("after pause: playing=%v pos=%d, want false/15500", paused.Playing, paused.PositionMs)
	}

	// Advance clock by 10s while paused -> position stays 15500ms.
	now = now.Add(10 * time.Second)
	if got := paused.LivePositionMs(now.UnixMilli()); got != 15_500 {
		t.Fatalf("paused LivePositionMs = %d, want 15500", got)
	}

	// Join second device d2, subscribe SSE on d2, advance 95s -> d1 is reaped, d2 survives.
	if _, _, err := hub.Join("admin", JoinSessionRequest{
		SessionID:  sess.ID,
		DeviceID:   "d2",
		DeviceName: "Phone",
	}); err != nil {
		t.Fatalf("join d2: %v", err)
	}
	_, _, unsub, _, err := hub.Subscribe(sess.ID, "admin", "d2")
	if err != nil {
		t.Fatalf("subscribe d2: %v", err)
	}

	now = now.Add(95 * time.Second)
	hub.Reap()

	list, _ := hub.ListForUser("admin")
	if len(list) != 1 || len(list[0].Devices) != 1 || list[0].Devices[0].DeviceID != "d2" {
		t.Fatalf("expected only d2 to survive reaping, got %+v", list)
	}

	// Unsubscribe d2 and advance 95s -> d2 reaped and empty session deleted.
	unsub()
	now = now.Add(95 * time.Second)
	hub.Reap()

	list, _ = hub.ListForUser("admin")
	if len(list) != 0 {
		t.Fatalf("expected empty session to be deleted after reaping, got %+v", list)
	}
}

func TestSharedSessionSSEDelivery(t *testing.T) {
	srv := newTestServer(t)
	defer srv.Shutdown()

	ts := httptest.NewServer(srv.Router())
	defer ts.Close()

	auth := "u=admin&p=password&v=1.16.1&c=test&f=json"

	// Create session via HTTP.
	createBody, _ := json.Marshal(map[string]any{
		"deviceId":   "dev-1",
		"deviceName": "Desktop",
		"queue":      []string{"t1", "t2"},
		"playing":    false,
	})
	resp, err := http.Post(ts.URL+"/rest/onzoku/sessions/create?"+auth, "application/json", bytes.NewReader(createBody))
	if err != nil {
		t.Fatalf("create post: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	var created struct {
		Session SharedSession `json:"session"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&created); err != nil {
		t.Fatalf("decode create: %v", err)
	}

	// Unauthorized user (alice) cannot subscribe to admin's private session.
	unauthResp, err := http.Get(ts.URL + "/rest/onzoku/sessions/events?sessionId=" + created.Session.ID + "&u=alice&p=wonderland&v=1.16.1&c=test&f=json")
	if err != nil {
		t.Fatalf("unauth sse get: %v", err)
	}
	_ = unauthResp.Body.Close()
	if unauthResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for unauthorized SSE subscribe, got %d", unauthResp.StatusCode)
	}

	// Connect SSE stream as admin.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	sseReq, err := http.NewRequestWithContext(ctx, http.MethodGet,
		ts.URL+"/rest/onzoku/sessions/events?sessionId="+created.Session.ID+"&deviceId=dev-1&"+auth, nil)
	if err != nil {
		t.Fatalf("new sse req: %v", err)
	}
	sseResp, err := http.DefaultClient.Do(sseReq)
	if err != nil {
		t.Fatalf("sse connect: %v", err)
	}
	defer func() { _ = sseResp.Body.Close() }()
	if sseResp.StatusCode != http.StatusOK {
		t.Fatalf("sse status = %d", sseResp.StatusCode)
	}
	if ct := sseResp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Fatalf("unexpected Content-Type: %q", ct)
	}

	reader := bufio.NewReader(sseResp.Body)
	readEvent := func() (string, string) {
		t.Helper()
		var eventName, dataLine string
		for {
			line, err := reader.ReadString('\n')
			if err != nil && err != io.EOF {
				t.Fatalf("read sse line: %v", err)
			}
			line = strings.TrimRight(line, "\r\n")
			if line == "" {
				if eventName != "" || dataLine != "" {
					return eventName, dataLine
				}
				if err == io.EOF {
					t.Fatalf("unexpected EOF before SSE event")
				}
				continue
			}
			if strings.HasPrefix(line, "event: ") {
				eventName = strings.TrimPrefix(line, "event: ")
			} else if strings.HasPrefix(line, "data: ") {
				dataLine = strings.TrimPrefix(line, "data: ")
			}
		}
	}

	// 1. Immediate snapshot event.
	ev, data := readEvent()
	if ev != "snapshot" {
		t.Fatalf("first SSE event = %q, want snapshot", ev)
	}
	var snapPayload struct {
		Session     SharedSession `json:"session"`
		ServerNowMs int64         `json:"serverNowMs"`
	}
	if err := json.Unmarshal([]byte(data), &snapPayload); err != nil {
		t.Fatalf("decode snapshot: %v", err)
	}
	if snapPayload.Session.ID != created.Session.ID || snapPayload.Session.Playing || snapPayload.ServerNowMs == 0 {
		t.Fatalf("unexpected snapshot payload: %+v", snapPayload)
	}

	// 2. Issue a play command and verify SSE receives a state event.
	playBody, _ := json.Marshal(map[string]any{
		"sessionId": created.Session.ID,
		"command":   "play",
	})
	playResp, err := http.Post(ts.URL+"/rest/onzoku/sessions/command?"+auth, "application/json", bytes.NewReader(playBody))
	if err != nil {
		t.Fatalf("play command: %v", err)
	}
	_ = playResp.Body.Close()

	ev, data = readEvent()
	if ev != "state" {
		t.Fatalf("second SSE event = %q, want state", ev)
	}
	var statePayload struct {
		Session SharedSession `json:"session"`
	}
	if err := json.Unmarshal([]byte(data), &statePayload); err != nil {
		t.Fatalf("decode state: %v", err)
	}
	if !statePayload.Session.Playing || statePayload.Session.Revision <= snapPayload.Session.Revision {
		t.Fatalf("unexpected state update: %+v", statePayload.Session)
	}
}

func TestSharedSessionGuestAccessTiersAndEndpoints(t *testing.T) {
	srv := newTestServer(t)
	defer srv.Shutdown()

	ctx := context.Background()
	adminUser, err := srv.store.Users.GetUserByUsername(ctx, "admin")
	if err != nil || adminUser == nil {
		t.Fatalf("lookup admin user: %v", err)
	}

	// Seed a library and real audio files: one in the session queue, one outside.
	audioDir := t.TempDir()
	libID, err := srv.store.Scanner.UpsertLibrary(ctx, "GuestTestLib", audioDir)
	if err != nil {
		t.Fatalf("create library: %v", err)
	}
	for _, uname := range []string{"admin", "alice"} {
		if u, uerr := srv.store.Users.GetUserByUsername(ctx, uname); uerr == nil && u != nil {
			if gerr := srv.store.Users.GrantLibraryAccess(ctx, u.ID, libID); gerr != nil {
				t.Fatalf("grant %s library access: %v", uname, gerr)
			}
		}
	}
	if err := srv.store.Users.GrantLibraryAccess(ctx, adminUser.ID, libID); err != nil {
		t.Fatalf("grant library access: %v", err)
	}

	inQueuePath := filepath.Join(audioDir, "queued.mp3")
	inQueueBytes := []byte("ID3-QUEUED-AUDIO-PAYLOAD-0123456789")
	if err := os.WriteFile(inQueuePath, inQueueBytes, 0o600); err != nil {
		t.Fatalf("write queued file: %v", err)
	}
	outsidePath := filepath.Join(audioDir, "secret.mp3")
	if err := os.WriteFile(outsidePath, []byte("ID3-SECRET-AUDIO-PAYLOAD"), 0o600); err != nil {
		t.Fatalf("write secret file: %v", err)
	}

	inQueueID := "track-in-queue"
	outsideID := "track-outside-queue"
	extraID := "track-extra"
	aliceTrackID := "t-alice"
	for _, tr := range []*db.TrackModel{
		{
			ID:        inQueueID,
			LibraryID: sql.NullInt64{Int64: int64(libID), Valid: true},
			FolderID:  audioDir,
			Path:      inQueuePath,
			Title:     "Queued Song",
			Artist:    "Host Artist",
			Album:     "Host Album",
			Suffix:    "mp3",
			Size:      int64(len(inQueueBytes)),
			Duration:  180,
			Lyrics:    []byte("[]"),
		},
		{
			ID:        outsideID,
			LibraryID: sql.NullInt64{Int64: int64(libID), Valid: true},
			FolderID:  audioDir,
			Path:      outsidePath,
			Title:     "Private Song",
			Artist:    "Secret Artist",
			Album:     "Secret Album",
			Suffix:    "mp3",
			Size:      24,
			Duration:  200,
			Lyrics:    []byte("[]"),
		},
		{
			ID:        extraID,
			LibraryID: sql.NullInt64{Int64: int64(libID), Valid: true},
			FolderID:  audioDir,
			Path:      inQueuePath,
			Title:     "Extra Song",
			Artist:    "Host Artist",
			Album:     "Host Album",
			Suffix:    "mp3",
			Size:      int64(len(inQueueBytes)),
			Duration:  150,
			Lyrics:    []byte("[]"),
		},
		{
			ID:        aliceTrackID,
			LibraryID: sql.NullInt64{Int64: int64(libID), Valid: true},
			FolderID:  audioDir,
			Path:      inQueuePath,
			Title:     "Alice Song",
			Artist:    "Alice Artist",
			Album:     "Alice Album",
			Suffix:    "mp3",
			Size:      int64(len(inQueueBytes)),
			Duration:  140,
			Lyrics:    []byte("[]"),
		},
	} {
		if err := srv.store.Tracks.CreateTrack(ctx, tr); err != nil {
			t.Fatalf("create track %s: %v", tr.ID, err)
		}
	}

	router := srv.Router()
	authCall := func(method, path, auth string, body any) *httptest.ResponseRecorder {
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
		req := httptest.NewRequest(method, "http://localhost"+path+sep+auth+"&v=1.16.1&c=test&f=json", &buf)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		return w
	}
	guestCall := func(method, path string, body any, headers map[string]string) *httptest.ResponseRecorder {
		t.Helper()
		var buf bytes.Buffer
		if body != nil {
			if err := json.NewEncoder(&buf).Encode(body); err != nil {
				t.Fatalf("encode body: %v", err)
			}
		}
		req := httptest.NewRequest(method, "http://localhost"+path, &buf)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		return w
	}
	assertForbidden := func(t *testing.T, label string, rec *httptest.ResponseRecorder) {
		t.Helper()
		if rec.Code != http.StatusForbidden {
			t.Fatalf("%s: status = %d, want 403 (body=%s)", label, rec.Code, rec.Body.String())
		}
		var errBody struct {
			OK   bool `json:"ok"`
			Code int  `json:"code"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &errBody); err != nil {
			t.Fatalf("%s: decode error json: %v (body=%s)", label, err, rec.Body.String())
		}
		if errBody.Code != subsonic.ErrForbidden {
			t.Fatalf("%s: code = %d, want ErrForbidden (%d)", label, errBody.Code, subsonic.ErrForbidden)
		}
	}

	adminAuth := "u=admin&p=password"
	aliceAuth := "u=alice&p=wonderland"

	// 1. Admin creates session -> default guestAccess must be "listen".
	createRec := authCall(http.MethodPost, "/rest/onzoku/sessions/create", adminAuth, map[string]any{
		"name":       "Party",
		"deviceId":   "host-dev",
		"deviceName": "Host Desktop",
		"queue":      []string{inQueueID, extraID},
		"playing":    false,
	})
	if createRec.Code != http.StatusOK {
		t.Fatalf("create status=%d body=%s", createRec.Code, createRec.Body.String())
	}
	var created struct {
		Session SharedSession `json:"session"`
	}
	_ = json.Unmarshal(createRec.Body.Bytes(), &created)
	sess := created.Session
	if sess.GuestAccess != GuestAccessListen {
		t.Fatalf("default guestAccess = %q, want %q", sess.GuestAccess, GuestAccessListen)
	}

	// 2. Guest cannot join while allowOthers == false.
	rejectJoin := guestCall(http.MethodPost, "/rest/onzoku/sessions/guest/join", map[string]any{
		"code":       sess.JoinCode,
		"deviceId":   "guest-1",
		"deviceName": "Bob Phone",
		"platform":   "web",
	}, nil)
	assertForbidden(t, "guest join when allowOthers=false", rejectJoin)

	// 3. Admin enables allowOthers without guestAccess -> stays "listen".
	shareRec := authCall(http.MethodPost, "/rest/onzoku/sessions/command", adminAuth, map[string]any{
		"sessionId":   sess.ID,
		"command":     "setShareable",
		"allowOthers": true,
	})
	if shareRec.Code != http.StatusOK {
		t.Fatalf("setShareable status=%d body=%s", shareRec.Code, shareRec.Body.String())
	}
	var shareRes struct {
		Session SharedSession `json:"session"`
	}
	_ = json.Unmarshal(shareRec.Body.Bytes(), &shareRes)
	if !shareRes.Session.AllowOthers || shareRes.Session.GuestAccess != GuestAccessListen {
		t.Fatalf("after setShareable: allowOthers=%v guestAccess=%q", shareRes.Session.AllowOthers, shareRes.Session.GuestAccess)
	}

	// 4. Guest joins via lowercase code -> username "guest:Bob Phone", isGuest=true, guestToken returned.
	joinRec := guestCall(http.MethodPost, "/rest/onzoku/sessions/guest/join", map[string]any{
		"code":       strings.ToLower(sess.JoinCode),
		"deviceId":   "guest-1",
		"deviceName": "Bob Phone",
		"platform":   "web",
	}, nil)
	if joinRec.Code != http.StatusOK {
		t.Fatalf("guest join status=%d body=%s", joinRec.Code, joinRec.Body.String())
	}
	var guestJoinRes struct {
		Session     SharedSession `json:"session"`
		GuestToken  string        `json:"guestToken"`
		ServerNowMs int64         `json:"serverNowMs"`
	}
	if err := json.Unmarshal(joinRec.Body.Bytes(), &guestJoinRes); err != nil {
		t.Fatalf("decode guest join: %v", err)
	}
	if guestJoinRes.GuestToken == "" || guestJoinRes.ServerNowMs == 0 {
		t.Fatalf("expected non-empty guestToken and serverNowMs, got %+v", guestJoinRes)
	}
	var foundGuest *SessionDevice
	for i := range guestJoinRes.Session.Devices {
		if guestJoinRes.Session.Devices[i].DeviceID == "guest-1" {
			foundGuest = &guestJoinRes.Session.Devices[i]
		}
	}
	if foundGuest == nil || !foundGuest.IsGuest || foundGuest.Username != "guest:Bob Phone" {
		t.Fatalf("unexpected guest device: %+v", foundGuest)
	}

	// 5. Same-server authenticated user (alice) still has full control even under guestAccess="listen".
	aliceJoin := authCall(http.MethodPost, "/rest/onzoku/sessions/join", aliceAuth, map[string]any{
		"joinCode":   sess.JoinCode,
		"deviceId":   "alice-dev",
		"deviceName": "Alice Laptop",
	})
	if aliceJoin.Code != http.StatusOK {
		t.Fatalf("alice join status=%d body=%s", aliceJoin.Code, aliceJoin.Body.String())
	}
	aliceEnq := authCall(http.MethodPost, "/rest/onzoku/sessions/command", aliceAuth, map[string]any{
		"sessionId": sess.ID,
		"command":   "enqueue",
		"trackIds":  []string{"t-alice"},
		"mode":      "end",
	})
	if aliceEnq.Code != http.StatusOK {
		t.Fatalf("authenticated alice enqueue should succeed under listen tier, got %d body=%s", aliceEnq.Code, aliceEnq.Body.String())
	}

	guestTok := guestJoinRes.GuestToken

	// 6. Under "listen" tier: guest can heartbeat, setOutput (self, exclusive=false), setDeviceVolume (self),
	//    but is blocked from play, pause, toggle, move, enqueue, setQueue, clearQueue, exclusive setOutput, other-device volume.
	for _, allowed := range []struct {
		name string
		body map[string]any
	}{
		{"heartbeat", map[string]any{"sessionId": sess.ID, "deviceId": "guest-1", "code": sess.JoinCode, "guestToken": guestTok, "command": "heartbeat"}},
		{"self setOutput non-exclusive", map[string]any{"sessionId": sess.ID, "deviceId": "guest-1", "code": sess.JoinCode, "guestToken": guestTok, "command": "setOutput", "targetDeviceId": "guest-1", "exclusive": false, "active": true}},
		{"self setDeviceVolume", map[string]any{"sessionId": sess.ID, "deviceId": "guest-1", "code": sess.JoinCode, "guestToken": guestTok, "command": "setDeviceVolume", "targetDeviceId": "guest-1", "volume": 0.5}},
	} {
		rec := guestCall(http.MethodPost, "/rest/onzoku/sessions/guest/command", allowed.body, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("listen tier %s: status=%d body=%s", allowed.name, rec.Code, rec.Body.String())
		}
	}

	for _, blocked := range []struct {
		name string
		body map[string]any
	}{
		{"play", map[string]any{"sessionId": sess.ID, "deviceId": "guest-1", "code": sess.JoinCode, "guestToken": guestTok, "command": "play"}},
		{"pause", map[string]any{"sessionId": sess.ID, "deviceId": "guest-1", "code": sess.JoinCode, "guestToken": guestTok, "command": "pause"}},
		{"enqueue", map[string]any{"sessionId": sess.ID, "deviceId": "guest-1", "code": sess.JoinCode, "guestToken": guestTok, "command": "enqueue", "trackIds": []string{"t-guest"}}},
		{"exclusive setOutput", map[string]any{"sessionId": sess.ID, "deviceId": "guest-1", "code": sess.JoinCode, "guestToken": guestTok, "command": "setOutput", "targetDeviceId": "guest-1", "exclusive": true}},
		{"other device setOutput", map[string]any{"sessionId": sess.ID, "deviceId": "guest-1", "code": sess.JoinCode, "guestToken": guestTok, "command": "setOutput", "targetDeviceId": "host-dev", "exclusive": false, "active": false}},
		{"other device volume", map[string]any{"sessionId": sess.ID, "deviceId": "guest-1", "code": sess.JoinCode, "guestToken": guestTok, "command": "setDeviceVolume", "targetDeviceId": "host-dev", "volume": 0.1}},
		{"setShareable", map[string]any{"sessionId": sess.ID, "deviceId": "guest-1", "code": sess.JoinCode, "guestToken": guestTok, "command": "setShareable", "allowOthers": false}},
	} {
		rec := guestCall(http.MethodPost, "/rest/onzoku/sessions/guest/command", blocked.body, nil)
		assertForbidden(t, "listen tier "+blocked.name, rec)
	}

	// 7. Upgrade guestAccess to "control": allows play/pause/move/removeAt, still blocks enqueue/setQueue/clearQueue.
	ctrlRec := authCall(http.MethodPost, "/rest/onzoku/sessions/command", adminAuth, map[string]any{
		"sessionId":   sess.ID,
		"command":     "setShareable",
		"allowOthers": true,
		"guestAccess": GuestAccessControl,
	})
	if ctrlRec.Code != http.StatusOK {
		t.Fatalf("setShareable control status=%d body=%s", ctrlRec.Code, ctrlRec.Body.String())
	}

	for _, allowed := range []struct {
		name string
		body map[string]any
	}{
		{"play", map[string]any{"sessionId": sess.ID, "deviceId": "guest-1", "code": sess.JoinCode, "guestToken": guestTok, "command": "play"}},
		{"pause", map[string]any{"sessionId": sess.ID, "deviceId": "guest-1", "code": sess.JoinCode, "guestToken": guestTok, "command": "pause"}},
		{"move", map[string]any{"sessionId": sess.ID, "deviceId": "guest-1", "code": sess.JoinCode, "guestToken": guestTok, "command": "move", "fromIndex": 0, "toIndex": 1}},
		{"removeAt", map[string]any{"sessionId": sess.ID, "deviceId": "guest-1", "code": sess.JoinCode, "guestToken": guestTok, "command": "removeAt", "index": 2}},
	} {
		rec := guestCall(http.MethodPost, "/rest/onzoku/sessions/guest/command", allowed.body, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("control tier %s: status=%d body=%s", allowed.name, rec.Code, rec.Body.String())
		}
	}
	for _, blocked := range []struct {
		name string
		body map[string]any
	}{
		{"enqueue", map[string]any{"sessionId": sess.ID, "deviceId": "guest-1", "code": sess.JoinCode, "guestToken": guestTok, "command": "enqueue", "trackIds": []string{"t-guest"}}},
		{"setQueue", map[string]any{"sessionId": sess.ID, "deviceId": "guest-1", "code": sess.JoinCode, "guestToken": guestTok, "command": "setQueue", "trackIds": []string{inQueueID}}},
		{"clearQueue", map[string]any{"sessionId": sess.ID, "deviceId": "guest-1", "code": sess.JoinCode, "guestToken": guestTok, "command": "clearQueue"}},
	} {
		rec := guestCall(http.MethodPost, "/rest/onzoku/sessions/guest/command", blocked.body, nil)
		assertForbidden(t, "control tier "+blocked.name, rec)
	}

	// 8. Upgrade guestAccess to "queue": allows enqueue of tracks already in queue,
	//    but rejects injecting arbitrary host track IDs not in queue or trackSources.
	queueTierRec := authCall(http.MethodPost, "/rest/onzoku/sessions/command", adminAuth, map[string]any{
		"sessionId":   sess.ID,
		"command":     "setShareable",
		"allowOthers": true,
		"guestAccess": GuestAccessQueue,
	})
	if queueTierRec.Code != http.StatusOK {
		t.Fatalf("setShareable queue status=%d body=%s", queueTierRec.Code, queueTierRec.Body.String())
	}
	guestInject := guestCall(http.MethodPost, "/rest/onzoku/sessions/guest/command", map[string]any{
		"sessionId":  sess.ID,
		"deviceId":   "guest-1",
		"code":       sess.JoinCode,
		"guestToken": guestTok,
		"command":    "enqueue",
		"trackIds":   []string{outsideID},
		"mode":       "end",
	}, nil)
	assertForbidden(t, "queue tier guest inject outside track", guestInject)

	guestEnq := guestCall(http.MethodPost, "/rest/onzoku/sessions/guest/command", map[string]any{
		"sessionId":  sess.ID,
		"deviceId":   "guest-1",
		"code":       sess.JoinCode,
		"guestToken": guestTok,
		"command":    "enqueue",
		"trackIds":   []string{inQueueID},
		"mode":       "end",
	}, nil)
	if guestEnq.Code != http.StatusOK {
		t.Fatalf("queue tier enqueue status=%d body=%s", guestEnq.Code, guestEnq.Body.String())
	}

	// 9. Guest track metadata & stream strictly allow ONLY tracks in session.Queue (and support Range requests).
	trackOK := guestCall(http.MethodGet, "/rest/onzoku/sessions/guest/track?sessionId="+sess.ID+"&code="+sess.JoinCode+"&id="+inQueueID, nil, nil)
	if trackOK.Code != http.StatusOK {
		t.Fatalf("guest track in queue status=%d body=%s", trackOK.Code, trackOK.Body.String())
	}
	if !strings.Contains(trackOK.Body.String(), `"Queued Song"`) {
		t.Fatalf("expected Queued Song in track response, got %s", trackOK.Body.String())
	}

	trackDenied := guestCall(http.MethodGet, "/rest/onzoku/sessions/guest/track?sessionId="+sess.ID+"&code="+sess.JoinCode+"&id="+outsideID, nil, nil)
	assertForbidden(t, "guest track outside queue", trackDenied)

	streamOK := guestCall(http.MethodGet, "/rest/onzoku/sessions/guest/stream?sessionId="+sess.ID+"&code="+sess.JoinCode+"&id="+inQueueID, nil, map[string]string{
		"Range": "bytes=0-9",
	})
	if streamOK.Code != http.StatusPartialContent {
		t.Fatalf("guest stream range status=%d, want 206 (body=%s)", streamOK.Code, streamOK.Body.String())
	}
	if got := streamOK.Body.String(); got != string(inQueueBytes[:10]) {
		t.Fatalf("guest stream range body=%q, want %q", got, string(inQueueBytes[:10]))
	}

	streamDenied := guestCall(http.MethodGet, "/rest/onzoku/sessions/guest/stream?sessionId="+sess.ID+"&code="+sess.JoinCode+"&id="+outsideID, nil, nil)
	assertForbidden(t, "guest stream outside queue", streamDenied)

	streamWrongCode := guestCall(http.MethodGet, "/rest/onzoku/sessions/guest/stream?sessionId="+sess.ID+"&code=WRONG1&id="+inQueueID, nil, nil)
	assertForbidden(t, "guest stream wrong code", streamWrongCode)

	// 10. Guest SSE receives snapshot, state update, and closes when host revokes allowOthers.
	ts := httptest.NewServer(router)
	defer ts.Close()

	sseCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	sseReq, err := http.NewRequestWithContext(sseCtx, http.MethodGet,
		ts.URL+"/rest/onzoku/sessions/guest/events?sessionId="+sess.ID+"&deviceId=guest-1&code="+sess.JoinCode+"&guestToken="+guestTok, nil)
	if err != nil {
		t.Fatalf("new guest sse req: %v", err)
	}
	sseResp, err := http.DefaultClient.Do(sseReq)
	if err != nil {
		t.Fatalf("guest sse connect: %v", err)
	}
	defer func() { _ = sseResp.Body.Close() }()
	if sseResp.StatusCode != http.StatusOK {
		t.Fatalf("guest sse status=%d", sseResp.StatusCode)
	}

	reader := bufio.NewReader(sseResp.Body)
	readSSE := func() (string, string) {
		t.Helper()
		var ev, data string
		for {
			line, err := reader.ReadString('\n')
			if err != nil && err != io.EOF {
				t.Fatalf("read guest sse: %v", err)
			}
			line = strings.TrimRight(line, "\r\n")
			if line == "" {
				if ev != "" || data != "" {
					return ev, data
				}
				if err == io.EOF {
					t.Fatalf("unexpected EOF before SSE event")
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
		t.Fatalf("guest first SSE event = %q, want snapshot", ev)
	}

	// Host triggers play -> guest receives state.
	_ = authCall(http.MethodPost, "/rest/onzoku/sessions/command", adminAuth, map[string]any{
		"sessionId": sess.ID,
		"command":   "play",
	})
	ev, _ = readSSE()
	if ev != "state" {
		t.Fatalf("guest second SSE event = %q, want state", ev)
	}

	// Host revokes allowOthers -> guest SSE stream closes with "closed" event.
	_ = authCall(http.MethodPost, "/rest/onzoku/sessions/command", adminAuth, map[string]any{
		"sessionId":   sess.ID,
		"command":     "setShareable",
		"allowOthers": false,
	})
	ev, _ = readSSE()
	if ev != "closed" {
		t.Fatalf("guest SSE event after allowOthers=false = %q, want closed", ev)
	}

	// Re-enable allowOthers and verify guest leave removes guest device cleanly.
	_ = authCall(http.MethodPost, "/rest/onzoku/sessions/command", adminAuth, map[string]any{
		"sessionId":   sess.ID,
		"command":     "setShareable",
		"allowOthers": true,
	})
	leaveRec := guestCall(http.MethodPost, "/rest/onzoku/sessions/guest/leave", map[string]any{
		"sessionId":  sess.ID,
		"deviceId":   "guest-1",
		"code":       sess.JoinCode,
		"guestToken": guestJoinRes.GuestToken,
	}, nil)
	if leaveRec.Code != http.StatusOK {
		t.Fatalf("guest leave status=%d body=%s", leaveRec.Code, leaveRec.Body.String())
	}
	var leaveRes struct {
		OK      bool           `json:"ok"`
		Deleted bool           `json:"deleted"`
		Session *SharedSession `json:"session"`
	}
	_ = json.Unmarshal(leaveRec.Body.Bytes(), &leaveRes)
	if !leaveRes.OK || leaveRes.Deleted || leaveRes.Session == nil {
		t.Fatalf("unexpected guest leave response: %+v", leaveRes)
	}
	for _, d := range leaveRes.Session.Devices {
		if d.DeviceID == "guest-1" {
			t.Fatalf("guest-1 should have been removed after leave")
		}
	}
}

func intPtr(v int) *int { return &v }

func TestSharedSessionPositionTransitions(t *testing.T) {
	hub := NewSharedSessionHub()
	defer hub.Close()

	now := time.UnixMilli(1_700_000_000_000)
	hub.now = func() time.Time { return now }

	sess, _, err := hub.Create("alice", CreateSessionRequest{
		DeviceID:     "dev-1",
		Queue:        []string{"t1", "t2", "t3", "t4"},
		CurrentIndex: intPtr(1),
		Playing:      boolPtr(true),
		PositionMs:   int64Ptr(10_000),
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	// Advance 5s and toggle shuffle: position should advance to 15_000 and PositionUpdatedAt == now.
	now = now.Add(5 * time.Second)
	snap, _, err := hub.ExecuteCommand("alice", SessionCommandRequest{
		SessionID: sess.ID,
		Command:   "setShuffle",
		Shuffle:   boolPtr(true),
	})
	if err != nil {
		t.Fatalf("setShuffle: %v", err)
	}
	if snap.PositionMs != 15_000 || snap.PositionUpdatedAt != now.UnixMilli() {
		t.Fatalf("after setShuffle: pos=%d updatedAt=%d, want 15000/%d", snap.PositionMs, snap.PositionUpdatedAt, now.UnixMilli())
	}

	// Advance 3s and enqueue: position should advance to 18_000.
	now = now.Add(3 * time.Second)
	snap, _, err = hub.ExecuteCommand("alice", SessionCommandRequest{
		SessionID: sess.ID,
		Command:   "enqueue",
		TrackIDs:  []string{"t5"},
		Mode:      "end",
	})
	if err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	if snap.PositionMs != 18_000 || snap.PositionUpdatedAt != now.UnixMilli() {
		t.Fatalf("after enqueue: pos=%d updatedAt=%d, want 18000/%d", snap.PositionMs, snap.PositionUpdatedAt, now.UnixMilli())
	}

	// Advance 2s and setRepeat: position should advance to 20_000.
	now = now.Add(2 * time.Second)
	snap, _, err = hub.ExecuteCommand("alice", SessionCommandRequest{
		SessionID:  sess.ID,
		Command:    "setRepeat",
		RepeatMode: "all",
	})
	if err != nil {
		t.Fatalf("setRepeat: %v", err)
	}
	if snap.PositionMs != 20_000 || snap.PositionUpdatedAt != now.UnixMilli() {
		t.Fatalf("after setRepeat: pos=%d updatedAt=%d, want 20000/%d", snap.PositionMs, snap.PositionUpdatedAt, now.UnixMilli())
	}

	// Advance 4s and move track 3 -> 0 (current track stays playing, shifts index 1 -> 2): position -> 24_000.
	now = now.Add(4 * time.Second)
	snap, _, err = hub.ExecuteCommand("alice", SessionCommandRequest{
		SessionID: sess.ID,
		Command:   "move",
		FromIndex: intPtr(3),
		ToIndex:   intPtr(0),
	})
	if err != nil {
		t.Fatalf("move: %v", err)
	}
	if snap.PositionMs != 24_000 || snap.PositionUpdatedAt != now.UnixMilli() || snap.CurrentIndex != 2 {
		t.Fatalf("after move: pos=%d updatedAt=%d idx=%d, want 24000/%d/2", snap.PositionMs, snap.PositionUpdatedAt, snap.CurrentIndex, now.UnixMilli())
	}

	// Advance 1s and removeAt index 0 (before current): position -> 25_000, currentIndex -> 1.
	now = now.Add(1 * time.Second)
	snap, _, err = hub.ExecuteCommand("alice", SessionCommandRequest{
		SessionID: sess.ID,
		Command:   "removeAt",
		Index:     intPtr(0),
	})
	if err != nil {
		t.Fatalf("removeAt: %v", err)
	}
	if snap.PositionMs != 25_000 || snap.PositionUpdatedAt != now.UnixMilli() || snap.CurrentIndex != 1 {
		t.Fatalf("after removeAt: pos=%d updatedAt=%d idx=%d, want 25000/%d/1", snap.PositionMs, snap.PositionUpdatedAt, snap.CurrentIndex, now.UnixMilli())
	}

	// Advance 5s and pause: freezes at 30_000.
	now = now.Add(5 * time.Second)
	snap, _, err = hub.ExecuteCommand("alice", SessionCommandRequest{
		SessionID: sess.ID,
		Command:   "pause",
	})
	if err != nil {
		t.Fatalf("pause: %v", err)
	}
	if snap.Playing || snap.PositionMs != 30_000 || snap.PositionUpdatedAt != now.UnixMilli() {
		t.Fatalf("after pause: playing=%v pos=%d updatedAt=%d", snap.Playing, snap.PositionMs, snap.PositionUpdatedAt)
	}

	// Advance 10s while paused and change volume: position and updatedAt stay untouched.
	pausedAt := snap.PositionUpdatedAt
	now = now.Add(10 * time.Second)
	vol := 0.5
	snap, _, err = hub.ExecuteCommand("alice", SessionCommandRequest{
		SessionID:      sess.ID,
		Command:        "setDeviceVolume",
		TargetDeviceID: "dev-1",
		Volume:         &vol,
	})
	if err != nil {
		t.Fatalf("setDeviceVolume: %v", err)
	}
	if snap.PositionMs != 30_000 || snap.PositionUpdatedAt != pausedAt {
		t.Fatalf("after setDeviceVolume while paused: pos=%d updatedAt=%d, want 30000/%d", snap.PositionMs, snap.PositionUpdatedAt, pausedAt)
	}

	// Next track resets position to 0.
	now = now.Add(2 * time.Second)
	snap, _, err = hub.ExecuteCommand("alice", SessionCommandRequest{
		SessionID: sess.ID,
		Command:   "next",
	})
	if err != nil {
		t.Fatalf("next: %v", err)
	}
	if snap.PositionMs != 0 || snap.PositionUpdatedAt != now.UnixMilli() {
		t.Fatalf("after next: pos=%d updatedAt=%d, want 0/%d", snap.PositionMs, snap.PositionUpdatedAt, now.UnixMilli())
	}
}

func TestSharedSessionTortureBurstSync(t *testing.T) {
	hub := NewSharedSessionHub()
	defer hub.Close()

	initialQueue := make([]string, 12)
	for i := range initialQueue {
		initialQueue[i] = fmt.Sprintf("track-%02d", i)
	}
	sess, _, err := hub.Create("alice", CreateSessionRequest{
		Name:         "Torture Room",
		DeviceID:     "dev-0",
		Queue:        initialQueue,
		CurrentIndex: intPtr(0),
		Playing:      boolPtr(true),
		PositionMs:   int64Ptr(1000),
		AllowOthers:  boolPtr(true),
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	// Attach 3 live SSE subscribers; make one intentionally slightly slower to exercise channel-full latest-wins draining.
	const numSubs = 3
	type subState struct {
		mu     sync.Mutex
		latest SharedSession
	}
	states := make([]*subState, numSubs)
	unsubs := make([]func(), numSubs)
	var subWG sync.WaitGroup

	for i := 0; i < numSubs; i++ {
		devID := fmt.Sprintf("sub-dev-%d", i)
		if _, _, err := hub.Join("alice", JoinSessionRequest{
			SessionID: sess.ID,
			DeviceID:  devID,
		}); err != nil {
			t.Fatalf("Join %s: %v", devID, err)
		}
		initSnap, ch, unsub, _, err := hub.Subscribe(sess.ID, "alice", devID)
		if err != nil {
			t.Fatalf("Subscribe %s: %v", devID, err)
		}
		unsubs[i] = unsub
		st := &subState{latest: initSnap}
		states[i] = st
		slow := (i == 2)

		subWG.Add(1)
		go func(ch <-chan SharedSession, st *subState, slow bool) {
			defer subWG.Done()
			for snap := range ch {
				if slow {
					time.Sleep(200 * time.Microsecond)
				}
				st.mu.Lock()
				st.latest = snap
				st.mu.Unlock()
			}
		}(ch, st, slow)
	}
	defer func() {
		for _, u := range unsubs {
			u()
		}
	}()

	// 8 goroutines firing 30 mixed commands each = 240 concurrent commands.
	const numWorkers = 8
	const cmdsPerWorker = 30
	var wg sync.WaitGroup
	repeatModes := []string{"off", "one", "all"}

	for w := 0; w < numWorkers; w++ {
		wg.Add(1)
		go func(workerID int) {
			defer wg.Done()
			for c := 0; c < cmdsPerWorker; c++ {
				op := (workerID*7 + c) % 11
				var req SessionCommandRequest
				req.SessionID = sess.ID
				switch op {
				case 0:
					req.Command = "play"
				case 1:
					req.Command = "pause"
				case 2:
					req.Command = "toggle"
				case 3:
					req.Command = "seek"
					req.PositionMs = int64Ptr(int64((workerID*100 + c) * 50))
				case 4:
					req.Command = "next"
				case 5:
					req.Command = "previous"
				case 6:
					req.Command = "setShuffle"
					req.Shuffle = boolPtr((c % 2) == 0)
				case 7:
					req.Command = "setRepeat"
					req.RepeatMode = repeatModes[c%len(repeatModes)]
				case 8:
					req.Command = "enqueue"
					req.TrackIDs = []string{fmt.Sprintf("w%d-t%d", workerID, c)}
					if c%2 == 0 {
						req.Mode = "next"
					} else {
						req.Mode = "end"
					}
				case 9:
					req.Command = "move"
					req.FromIndex = intPtr(0)
					req.ToIndex = intPtr(2)
				case 10:
					req.Command = "removeAt"
					req.Index = intPtr(3)
				}
				// Concurrent move/removeAt may occasionally hit out-of-range if queue shrinks; that's fine.
				_, _, _ = hub.ExecuteCommand("alice", req)
			}
		}(w)
	}
	wg.Wait()

	finalSnap, _, ok := hub.GetSession(sess.ID)
	if !ok {
		t.Fatalf("session disappeared after burst")
	}
	if finalSnap.Revision < 100 {
		t.Fatalf("expected high revision after 240 cmds, got %d", finalSnap.Revision)
	}

	// Wait for all 3 subscribers to converge to the exact final revision.
	deadline := time.Now().Add(5 * time.Second)
	for {
		allConverged := true
		for i := 0; i < numSubs; i++ {
			states[i].mu.Lock()
			rev := states[i].latest.Revision
			states[i].mu.Unlock()
			if rev != finalSnap.Revision {
				allConverged = false
				break
			}
		}
		if allConverged {
			break
		}
		if time.Now().After(deadline) {
			for i := 0; i < numSubs; i++ {
				states[i].mu.Lock()
				t.Errorf("subscriber %d stuck at rev %d, want %d", i, states[i].latest.Revision, finalSnap.Revision)
				states[i].mu.Unlock()
			}
			t.FailNow()
		}
		time.Sleep(5 * time.Millisecond)
	}

	// Verify exact field-for-field convergence across ALL 3 subscribers.
	for i := 0; i < numSubs; i++ {
		states[i].mu.Lock()
		got := states[i].latest
		states[i].mu.Unlock()

		if got.Revision != finalSnap.Revision {
			t.Errorf("sub %d Revision = %d, want %d", i, got.Revision, finalSnap.Revision)
		}
		if !reflect.DeepEqual(got.Queue, finalSnap.Queue) {
			t.Errorf("sub %d Queue mismatch: len %d vs %d", i, len(got.Queue), len(finalSnap.Queue))
		}
		if got.CurrentIndex != finalSnap.CurrentIndex {
			t.Errorf("sub %d CurrentIndex = %d, want %d", i, got.CurrentIndex, finalSnap.CurrentIndex)
		}
		if got.Playing != finalSnap.Playing {
			t.Errorf("sub %d Playing = %v, want %v", i, got.Playing, finalSnap.Playing)
		}
		if got.Shuffle != finalSnap.Shuffle {
			t.Errorf("sub %d Shuffle = %v, want %v", i, got.Shuffle, finalSnap.Shuffle)
		}
		if got.RepeatMode != finalSnap.RepeatMode {
			t.Errorf("sub %d RepeatMode = %q, want %q", i, got.RepeatMode, finalSnap.RepeatMode)
		}
		if got.PositionMs != finalSnap.PositionMs {
			t.Errorf("sub %d PositionMs = %d, want %d", i, got.PositionMs, finalSnap.PositionMs)
		}
	}

	hub.Close()
	subWG.Wait()
}

func TestFederatedSessionStaleRevisionIgnored(t *testing.T) {
	hub := NewSharedSessionHub()
	defer hub.Close()

	mgr := NewFederatedSessionManager(hub, t.TempDir(), true, true, 16, nil)
	defer mgr.Shutdown()

	// Create a local mirrored federated session at remote revision 5.
	localID := "fed-local-1"
	remoteInit := SharedSession{
		ID:           "remote-1",
		Name:         "Host Room",
		JoinCode:     "ABC123",
		AllowOthers:  true,
		GuestAccess:  GuestAccessControl,
		Revision:     5,
		Queue:        []string{"r1", "r2"},
		CurrentIndex: 1,
		Playing:      true,
		PositionMs:   5000,
	}
	hub.RegisterFederatedSession(localID, "http://127.0.0.1:9999", remoteInit, 0, "bob", JoinSessionRequest{
		DeviceID: "bob-dev",
	})

	// Mock remote server that returns a STALE revision 3 on command response.
	staleSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"session": SharedSession{
				ID:           "remote-1",
				Revision:     3, // stale!
				Queue:        []string{"r1"},
				CurrentIndex: 0,
				Playing:      false,
				PositionMs:   0,
			},
			"serverNowMs": time.Now().UnixMilli(),
		})
	}))
	defer staleSrv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	fs := &federatedSession{
		localSessionID:  localID,
		remoteServer:    staleSrv.URL,
		remoteSessionID: "remote-1",
		remoteJoinCode:  "ABC123",
		remoteDeviceID:  "fed-dev",
		guestToken:      "tok",
		tempDir:         t.TempDir(),
		ctx:             ctx,
		cancel:          cancel,
		lastRemoteRev:   5,
		queue:           []string{"r1", "r2"},
		currentIdx:      1,
	}
	mgr.mu.Lock()
	mgr.sessions[localID] = fs
	mgr.mu.Unlock()

	snap, _, err := mgr.ForwardCommand(context.Background(), localID, SessionCommandRequest{
		SessionID: localID,
		Command:   "pause",
	})
	if err != nil {
		t.Fatalf("ForwardCommand: %v", err)
	}
	// Stale rev 3 must be ignored: state must remain at rev 5 values (Playing=true, CurrentIndex=1, PositionMs=5000).
	if !snap.Playing || snap.CurrentIndex != 1 || snap.PositionMs != 5000 || len(snap.Queue) != 2 {
		t.Fatalf("stale remote rev regressed local state: %+v", snap)
	}
}

func TestSharedSessionScheduledStartAtMs(t *testing.T) {
	hub := NewSharedSessionHub()
	defer hub.Close()

	now := time.UnixMilli(1_700_000_000_000)
	hub.now = func() time.Time { return now }

	// 1. Solo device: StartAtMs stays 0 on play, seek, next.
	sess, _, err := hub.Create("alice", CreateSessionRequest{
		DeviceID:   "dev-1",
		Queue:      []string{"t1", "t2", "t3"},
		Playing:    boolPtr(false),
		PositionMs: int64Ptr(1000),
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	for _, cmd := range []SessionCommandRequest{
		{SessionID: sess.ID, Command: "play"},
		{SessionID: sess.ID, Command: "seek", PositionMs: int64Ptr(5000)},
		{SessionID: sess.ID, Command: "next"},
	} {
		snap, _, err := hub.ExecuteCommand("alice", cmd)
		if err != nil {
			t.Fatalf("solo %s: %v", cmd.Command, err)
		}
		if snap.StartAtMs != 0 {
			t.Fatalf("solo %s: StartAtMs = %d, want 0", cmd.Command, snap.StartAtMs)
		}
	}

	// Pause before adding second device.
	if _, _, err := hub.ExecuteCommand("alice", SessionCommandRequest{
		SessionID: sess.ID,
		Command:   "pause",
	}); err != nil {
		t.Fatalf("pause: %v", err)
	}

	// 2. Multi-device local session without RTT: fallback lead is 250ms when both devices have active outputs.
	if _, _, err := hub.Join("alice", JoinSessionRequest{
		SessionID: sess.ID,
		DeviceID:  "dev-2",
	}); err != nil {
		t.Fatalf("join dev-2: %v", err)
	}
	if _, _, err := hub.ExecuteCommand("alice", SessionCommandRequest{
		SessionID:      sess.ID,
		Command:        "setOutput",
		TargetDeviceID: "dev-2",
		Exclusive:      false,
		Active:         true,
	}); err != nil {
		t.Fatalf("activate dev-2 output: %v", err)
	}

	// play -> StartAtMs == now + 250.
	snap, _, err := hub.ExecuteCommand("alice", SessionCommandRequest{
		SessionID: sess.ID,
		Command:   "play",
	})
	if err != nil {
		t.Fatalf("multi play: %v", err)
	}
	wantStart := now.UnixMilli() + 250
	if snap.StartAtMs != wantStart || snap.PositionUpdatedAt != now.UnixMilli() {
		t.Fatalf("multi play: StartAtMs=%d updatedAt=%d, want %d/%d", snap.StartAtMs, snap.PositionUpdatedAt, wantStart, now.UnixMilli())
	}
	startPos := snap.PositionMs

	// Non-transport command (setShuffle) during pre-roll (+100ms) preserves StartAtMs and does not advance PositionMs.
	now = now.Add(100 * time.Millisecond)
	if got := snap.LivePositionMs(now.UnixMilli()); got != startPos {
		t.Fatalf("LivePositionMs during pre-roll = %d, want %d", got, startPos)
	}
	snap, _, err = hub.ExecuteCommand("alice", SessionCommandRequest{
		SessionID: sess.ID,
		Command:   "setShuffle",
		Shuffle:   boolPtr(true),
	})
	if err != nil {
		t.Fatalf("setShuffle during pre-roll: %v", err)
	}
	if snap.StartAtMs != wantStart || snap.PositionMs != startPos {
		t.Fatalf("setShuffle during pre-roll: StartAtMs=%d pos=%d, want %d/%d", snap.StartAtMs, snap.PositionMs, wantStart, startPos)
	}

	// Advance past StartAtMs (+300ms from pre-roll -> 150ms after wantStart).
	now = time.UnixMilli(wantStart + 150)
	if got := snap.LivePositionMs(now.UnixMilli()); got != startPos+150 {
		t.Fatalf("LivePositionMs after start = %d, want %d", got, startPos+150)
	}
	snap, _, err = hub.ExecuteCommand("alice", SessionCommandRequest{
		SessionID:  sess.ID,
		Command:    "setRepeat",
		RepeatMode: "all",
	})
	if err != nil {
		t.Fatalf("setRepeat after start: %v", err)
	}
	if snap.StartAtMs != 0 || snap.PositionMs != startPos+150 {
		t.Fatalf("setRepeat after start: StartAtMs=%d pos=%d, want 0/%d", snap.StartAtMs, snap.PositionMs, startPos+150)
	}

	// seek while playing -> StartAtMs == now + 250.
	now = now.Add(500 * time.Millisecond)
	snap, _, err = hub.ExecuteCommand("alice", SessionCommandRequest{
		SessionID:  sess.ID,
		Command:    "seek",
		PositionMs: int64Ptr(12_000),
	})
	if err != nil {
		t.Fatalf("multi seek: %v", err)
	}
	if snap.StartAtMs != now.UnixMilli()+250 || snap.PositionMs != 12_000 {
		t.Fatalf("multi seek: StartAtMs=%d pos=%d, want %d/12000", snap.StartAtMs, snap.PositionMs, now.UnixMilli()+250)
	}

	// next while playing -> StartAtMs == now + 250.
	now = now.Add(500 * time.Millisecond)
	snap, _, err = hub.ExecuteCommand("alice", SessionCommandRequest{
		SessionID: sess.ID,
		Command:   "next",
	})
	if err != nil {
		t.Fatalf("multi next: %v", err)
	}
	if snap.StartAtMs != now.UnixMilli()+250 || snap.PositionMs != 0 {
		t.Fatalf("multi next: StartAtMs=%d pos=%d, want %d/0", snap.StartAtMs, snap.PositionMs, now.UnixMilli()+250)
	}

	// pause clears StartAtMs.
	snap, _, err = hub.ExecuteCommand("alice", SessionCommandRequest{
		SessionID: sess.ID,
		Command:   "pause",
	})
	if err != nil {
		t.Fatalf("multi pause: %v", err)
	}
	if snap.Playing || snap.StartAtMs != 0 {
		t.Fatalf("multi pause: playing=%v StartAtMs=%d, want false/0", snap.Playing, snap.StartAtMs)
	}
}

func TestSharedSessionAdaptiveRttLeadTime(t *testing.T) {
	hub := NewSharedSessionHub()
	defer hub.Close()

	now := time.UnixMilli(1_700_000_000_000)
	hub.now = func() time.Time { return now }

	sess, _, err := hub.Create("alice", CreateSessionRequest{
		DeviceID: "dev-1",
		Queue:    []string{"t1", "t2"},
		Playing:  boolPtr(false),
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	// Join dev-2 with LAN rttMs = 10 and activate its output -> lead = max(100, 10+80) = 100ms.
	if _, _, err := hub.Join("alice", JoinSessionRequest{
		SessionID: sess.ID,
		DeviceID:  "dev-2",
		RttMs:     10,
	}); err != nil {
		t.Fatalf("Join dev-2: %v", err)
	}
	if _, _, err := hub.ExecuteCommand("alice", SessionCommandRequest{
		SessionID:      sess.ID,
		Command:        "setOutput",
		TargetDeviceID: "dev-2",
		Exclusive:      false,
		Active:         true,
	}); err != nil {
		t.Fatalf("activate dev-2 output: %v", err)
	}
	snap, _, err := hub.ExecuteCommand("alice", SessionCommandRequest{
		SessionID: sess.ID,
		Command:   "play",
	})
	if err != nil {
		t.Fatalf("play LAN: %v", err)
	}
	if got := snap.StartAtMs - now.UnixMilli(); got != 100 {
		t.Fatalf("LAN rtt=10 lead = %dms, want 100ms", got)
	}

	// Heartbeat updates dev-2 to WAN rttMs = 240 -> lead = 240 + 80 = 320ms.
	now = now.Add(1 * time.Second)
	if _, _, err := hub.ExecuteCommand("alice", SessionCommandRequest{
		SessionID: sess.ID,
		Command:   "heartbeat",
		DeviceID:  "dev-2",
		RttMs:     240,
	}); err != nil {
		t.Fatalf("heartbeat WAN: %v", err)
	}
	snap, _, err = hub.ExecuteCommand("alice", SessionCommandRequest{
		SessionID:  sess.ID,
		Command:    "seek",
		PositionMs: int64Ptr(4000),
	})
	if err != nil {
		t.Fatalf("seek WAN: %v", err)
	}
	if got := snap.StartAtMs - now.UnixMilli(); got != 320 {
		t.Fatalf("WAN rtt=240 lead = %dms, want 320ms", got)
	}

	// Extreme rttMs = 2000 -> clamped to 1200ms.
	now = now.Add(1 * time.Second)
	if _, _, err := hub.ExecuteCommand("alice", SessionCommandRequest{
		SessionID: sess.ID,
		Command:   "heartbeat",
		DeviceID:  "dev-2",
		RttMs:     2000,
	}); err != nil {
		t.Fatalf("heartbeat extreme: %v", err)
	}
	snap, _, err = hub.ExecuteCommand("alice", SessionCommandRequest{
		SessionID:  sess.ID,
		Command:    "seek",
		PositionMs: int64Ptr(8000),
	})
	if err != nil {
		t.Fatalf("seek extreme: %v", err)
	}
	if got := snap.StartAtMs - now.UnixMilli(); got != 1200 {
		t.Fatalf("extreme rtt=2000 lead = %dms, want 1200ms", got)
	}
}

func TestFederatedSessionStartAtMsLeadAndMirror(t *testing.T) {
	hub := NewSharedSessionHub()
	defer hub.Close()

	now := time.UnixMilli(1_700_000_000_000)
	hub.now = func() time.Time { return now }

	// 1. Federated fallback lead (no RTT reported) is 400ms; with RTT is maxRtt+80+100 clamped to [150, 1500].
	fedSess := &SharedSession{
		IsFederated:       true,
		RemoteDeviceCount: 2,
		Devices:           []SessionDevice{{DeviceID: "d1"}},
	}
	if got := syncLeadMsLocked(fedSess); got != 400 {
		t.Fatalf("federated fallback lead = %d, want 400", got)
	}
	fedSess.Devices[0].RttMs = 10
	if got := syncLeadMsLocked(fedSess); got != 190 {
		t.Fatalf("federated rtt=10 lead = %d, want 190", got)
	}
	fedSess.Devices[0].RttMs = 2000
	if got := syncLeadMsLocked(fedSess); got != 1500 {
		t.Fatalf("federated rtt=2000 lead = %d, want 1500", got)
	}

	// 2. RegisterFederatedSession and UpdateFederatedState mirror StartAtMs accurately.
	localID := "fed-startat-1"
	initStartAt := now.UnixMilli() + 400
	regSnap, _ := hub.RegisterFederatedSession(localID, "http://127.0.0.1:9999", SharedSession{
		ID:                "remote-1",
		Name:              "Fed Room",
		JoinCode:          "XYZ987",
		AllowOthers:       true,
		Queue:             []string{"r1", "r2"},
		Playing:           true,
		PositionMs:        2000,
		PositionUpdatedAt: now.UnixMilli(),
		StartAtMs:         initStartAt,
		Devices:           []SessionDevice{{DeviceID: "host-1"}},
	}, 0, "bob", JoinSessionRequest{DeviceID: "bob-dev"})
	if regSnap.StartAtMs != initStartAt {
		t.Fatalf("RegisterFederatedSession StartAtMs = %d, want %d", regSnap.StartAtMs, initStartAt)
	}

	nextStartAt := now.UnixMilli() + 1400
	updSnap, _, ok := hub.UpdateFederatedState(localID, SharedSession{
		ID:                "remote-1",
		Queue:             []string{"r1", "r2"},
		CurrentIndex:      1,
		Playing:           true,
		PositionMs:        0,
		PositionUpdatedAt: now.UnixMilli() + 1000,
		StartAtMs:         nextStartAt,
		Devices:           []SessionDevice{{DeviceID: "host-1"}, {DeviceID: "fed-peer"}},
	}, 0)
	if !ok {
		t.Fatalf("UpdateFederatedState returned ok=false")
	}
	if updSnap.StartAtMs != nextStartAt {
		t.Fatalf("UpdateFederatedState StartAtMs = %d, want %d", updSnap.StartAtMs, nextStartAt)
	}
}

func TestSharedSessionEchoAttributionAtomicShuffleAndSingleOutputLead(t *testing.T) {
	hub := NewSharedSessionHub()
	defer hub.Close()

	now := time.UnixMilli(1_700_000_000_000)
	hub.now = func() time.Time { return now }

	sess, _, err := hub.Create("alice", CreateSessionRequest{
		DeviceID:     "dev-desktop",
		Queue:        []string{"t1", "t2", "t3", "t4"},
		CurrentIndex: intPtr(1),
		Playing:      boolPtr(false),
		PositionMs:   int64Ptr(5000),
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	// Join a second device as remote controller (IsOutputActive == false).
	if _, _, err := hub.Join("alice", JoinSessionRequest{
		SessionID: sess.ID,
		DeviceID:  "dev-phone",
		RttMs:     120,
	}); err != nil {
		t.Fatalf("Join dev-phone: %v", err)
	}

	// 1. Single active output with remote controller: syncLeadMsLocked returns 0 and play has StartAtMs == 0.
	singleOutSess := &SharedSession{
		Devices: []SessionDevice{
			{DeviceID: "dev-desktop", IsOutputActive: true, RttMs: 50},
			{DeviceID: "dev-phone", IsOutputActive: false, RttMs: 120},
		},
	}
	if lead := syncLeadMsLocked(singleOutSess); lead != 0 {
		t.Fatalf("syncLeadMsLocked with 1 active output = %d, want 0", lead)
	}

	snap, _, err := hub.ExecuteCommand("alice", SessionCommandRequest{
		SessionID: sess.ID,
		DeviceID:  "  dev-phone  ",
		Command:   "play",
	})
	if err != nil {
		t.Fatalf("play: %v", err)
	}
	if snap.StartAtMs != 0 {
		t.Fatalf("play with 1 active output: StartAtMs = %d, want 0", snap.StartAtMs)
	}
	// 2. LastCommandDeviceID is populated and trimmed on every command.
	if snap.LastCommandDeviceID != "dev-phone" {
		t.Fatalf("LastCommandDeviceID = %q, want %q", snap.LastCommandDeviceID, "dev-phone")
	}

	// Enable output on dev-phone so multi-output pre-roll would normally trigger.
	snap, _, err = hub.ExecuteCommand("alice", SessionCommandRequest{
		SessionID:      sess.ID,
		DeviceID:       "dev-desktop",
		Command:        "setOutput",
		TargetDeviceID: "dev-phone",
		Exclusive:      false,
		Active:         true,
	})
	if err != nil {
		t.Fatalf("setOutput dev-phone: %v", err)
	}
	if snap.LastCommandDeviceID != "dev-desktop" {
		t.Fatalf("LastCommandDeviceID after setOutput = %q, want %q", snap.LastCommandDeviceID, "dev-desktop")
	}

	// 3. Atomic setShuffle with TrackIDs + CurrentIndex + PositionMs updates in 1 revision with StartAtMs == 0.
	revBefore := snap.Revision
	now = now.Add(2 * time.Second)
	snap, _, err = hub.ExecuteCommand("alice", SessionCommandRequest{
		SessionID:    sess.ID,
		DeviceID:     "dev-desktop",
		Command:      "setShuffle",
		Shuffle:      boolPtr(true),
		TrackIDs:     []string{"t2", "", "  ", "t4", "t1", "t3"},
		CurrentIndex: intPtr(0),
		PositionMs:   int64Ptr(7200),
	})
	if err != nil {
		t.Fatalf("atomic setShuffle: %v", err)
	}
	if snap.Revision != revBefore+1 {
		t.Fatalf("atomic setShuffle revision = %d, want %d", snap.Revision, revBefore+1)
	}
	if !snap.Shuffle {
		t.Fatalf("atomic setShuffle: Shuffle = false, want true")
	}
	wantQueue := []string{"t2", "t4", "t1", "t3"}
	if !reflect.DeepEqual(snap.Queue, wantQueue) {
		t.Fatalf("atomic setShuffle: Queue = %v, want %v", snap.Queue, wantQueue)
	}
	if snap.CurrentIndex != 0 || snap.PositionMs != 7200 {
		t.Fatalf("atomic setShuffle: CurrentIndex=%d PositionMs=%d, want 0/7200", snap.CurrentIndex, snap.PositionMs)
	}
	if snap.StartAtMs != 0 {
		t.Fatalf("atomic setShuffle: StartAtMs = %d, want 0", snap.StartAtMs)
	}
	if snap.LastCommandDeviceID != "dev-desktop" {
		t.Fatalf("atomic setShuffle: LastCommandDeviceID = %q, want %q", snap.LastCommandDeviceID, "dev-desktop")
	}

	// 4. setQueue reordering around the unchanged playing track ("t2") with Shuffle=false skips pre-roll (StartAtMs == 0).
	now = now.Add(1 * time.Second)
	snap, _, err = hub.ExecuteCommand("alice", SessionCommandRequest{
		SessionID:    sess.ID,
		DeviceID:     "dev-phone",
		Command:      "setQueue",
		TrackIDs:     []string{"t1", "t2", "t3", "t4"},
		CurrentIndex: intPtr(1),
		Shuffle:      boolPtr(false),
	})
	if err != nil {
		t.Fatalf("setQueue reorder: %v", err)
	}
	if snap.Shuffle {
		t.Fatalf("setQueue reorder: Shuffle = true, want false")
	}
	if snap.StartAtMs != 0 {
		t.Fatalf("setQueue reorder around active track: StartAtMs = %d, want 0", snap.StartAtMs)
	}
	if snap.PositionMs != 8200 {
		t.Fatalf("setQueue reorder around active track: PositionMs = %d, want 8200", snap.PositionMs)
	}
	if snap.LastCommandDeviceID != "dev-phone" {
		t.Fatalf("setQueue reorder: LastCommandDeviceID = %q, want %q", snap.LastCommandDeviceID, "dev-phone")
	}
}

func TestSharedSessionLastCommandDeviceIDClearedAndHeartbeatNoOp(t *testing.T) {
	hub := NewSharedSessionHub()
	defer hub.Close()

	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	hub.now = func() time.Time { return now }

	sess, _, err := hub.Create("alice", CreateSessionRequest{
		DeviceID:    "dev-1",
		AllowOthers: boolPtr(true),
		GuestAccess: GuestAccessControl,
		Queue:       []string{"t1", "t2"},
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	// Execute a mutating command -> LastCommandDeviceID is set.
	snap, _, err := hub.ExecuteCommand("alice", SessionCommandRequest{
		SessionID: sess.ID,
		DeviceID:  "dev-1",
		Command:   "play",
	})
	if err != nil {
		t.Fatalf("play: %v", err)
	}
	if snap.LastCommandDeviceID != "dev-1" {
		t.Fatalf("after play LastCommandDeviceID = %q, want dev-1", snap.LastCommandDeviceID)
	}

	// Join another device -> clears LastCommandDeviceID.
	snap, _, err = hub.Join("alice", JoinSessionRequest{
		SessionID: sess.ID,
		DeviceID:  "dev-2",
	})
	if err != nil {
		t.Fatalf("Join: %v", err)
	}
	if snap.LastCommandDeviceID != "" {
		t.Fatalf("after Join LastCommandDeviceID = %q, want empty", snap.LastCommandDeviceID)
	}

	// Set LastCommandDeviceID via pause from dev-1, then run a no-op heartbeat from dev-2.
	snap, _, err = hub.ExecuteCommand("alice", SessionCommandRequest{
		SessionID: sess.ID,
		DeviceID:  "dev-1",
		Command:   "pause",
	})
	if err != nil {
		t.Fatalf("pause: %v", err)
	}
	if snap.LastCommandDeviceID != "dev-1" {
		t.Fatalf("after pause LastCommandDeviceID = %q, want dev-1", snap.LastCommandDeviceID)
	}
	snap, _, err = hub.ExecuteCommand("alice", SessionCommandRequest{
		SessionID: sess.ID,
		DeviceID:  "dev-2",
		Command:   "heartbeat",
	})
	if err != nil {
		t.Fatalf("heartbeat: %v", err)
	}
	if snap.LastCommandDeviceID != "dev-1" {
		t.Fatalf("no-op heartbeat overwrote LastCommandDeviceID = %q, want dev-1", snap.LastCommandDeviceID)
	}

	// JoinGuest -> clears LastCommandDeviceID.
	guestSnap, guestTok, _, err := hub.JoinGuest(GuestJoinRequest{
		Code:     sess.JoinCode,
		DeviceID: "guest-1",
	})
	if err != nil {
		t.Fatalf("JoinGuest: %v", err)
	}
	if guestSnap.LastCommandDeviceID != "" {
		t.Fatalf("after JoinGuest LastCommandDeviceID = %q, want empty", guestSnap.LastCommandDeviceID)
	}

	// Set LastCommandDeviceID again, then LeaveGuest -> clears LastCommandDeviceID.
	_, _, err = hub.ExecuteCommand("alice", SessionCommandRequest{
		SessionID: sess.ID,
		DeviceID:  "dev-1",
		Command:   "play",
	})
	if err != nil {
		t.Fatalf("play 2: %v", err)
	}
	afterGuestLeave, _, _, err := hub.LeaveGuest(GuestLeaveRequest{
		SessionID:  sess.ID,
		DeviceID:   "guest-1",
		Code:       sess.JoinCode,
		GuestToken: guestTok,
	})
	if err != nil || afterGuestLeave == nil {
		t.Fatalf("LeaveGuest: %v", err)
	}
	if afterGuestLeave.LastCommandDeviceID != "" {
		t.Fatalf("after LeaveGuest LastCommandDeviceID = %q, want empty", afterGuestLeave.LastCommandDeviceID)
	}

	// Set LastCommandDeviceID again, then Leave -> clears LastCommandDeviceID.
	_, _, err = hub.ExecuteCommand("alice", SessionCommandRequest{
		SessionID: sess.ID,
		DeviceID:  "dev-1",
		Command:   "pause",
	})
	if err != nil {
		t.Fatalf("pause 2: %v", err)
	}
	afterLeave, _, _, err := hub.Leave("alice", LeaveSessionRequest{
		SessionID: sess.ID,
		DeviceID:  "dev-2",
	})
	if err != nil || afterLeave == nil {
		t.Fatalf("Leave: %v", err)
	}
	if afterLeave.LastCommandDeviceID != "" {
		t.Fatalf("after Leave LastCommandDeviceID = %q, want empty", afterLeave.LastCommandDeviceID)
	}

	// Reap stale device -> clears LastCommandDeviceID.
	_, _, err = hub.Join("alice", JoinSessionRequest{SessionID: sess.ID, DeviceID: "dev-stale"})
	if err != nil {
		t.Fatalf("Join dev-stale: %v", err)
	}
	_, _, err = hub.ExecuteCommand("alice", SessionCommandRequest{SessionID: sess.ID, DeviceID: "dev-1", Command: "play"})
	if err != nil {
		t.Fatalf("play 3: %v", err)
	}
	_, _, unsub, _, err := hub.Subscribe(sess.ID, "alice", "dev-1")
	if err != nil {
		t.Fatalf("Subscribe dev-1: %v", err)
	}
	defer unsub()
	now = now.Add(5 * time.Minute)
	hub.mu.Lock()
	hub.reapLocked(now.UnixMilli())
	reapedSnap := hub.sessions[sess.ID].session.clone()
	hub.mu.Unlock()
	if reapedSnap.LastCommandDeviceID != "" {
		t.Fatalf("after reapLocked LastCommandDeviceID = %q, want empty", reapedSnap.LastCommandDeviceID)
	}

	// Federated JoinExistingFederated and UpdateFederatedState clear LastCommandDeviceID.
	fedID := "fed-clear-cmd"
	hub.RegisterFederatedSession(fedID, "http://127.0.0.1:9999", SharedSession{
		ID:          "remote-1",
		AllowOthers: true,
		Queue:       []string{"r1"},
	}, 0, "bob", JoinSessionRequest{DeviceID: "bob-1"})
	vol5 := 0.5
	_, _, err = hub.ExecuteCommand("bob", SessionCommandRequest{
		SessionID:      fedID,
		DeviceID:       "bob-1",
		TargetDeviceID: "bob-1",
		Command:        "setDeviceVolume",
		Volume:         &vol5,
	})
	if err != nil {
		t.Fatalf("fed setDeviceVolume: %v", err)
	}
	fedJoinSnap, _, err := hub.JoinExistingFederated(fedID, "carol", JoinSessionRequest{DeviceID: "carol-1"})
	if err != nil {
		t.Fatalf("JoinExistingFederated: %v", err)
	}
	if fedJoinSnap.LastCommandDeviceID != "" {
		t.Fatalf("after JoinExistingFederated LastCommandDeviceID = %q, want empty", fedJoinSnap.LastCommandDeviceID)
	}
	vol7 := 0.7
	_, _, err = hub.ExecuteCommand("bob", SessionCommandRequest{
		SessionID:      fedID,
		DeviceID:       "bob-1",
		TargetDeviceID: "bob-1",
		Command:        "setDeviceVolume",
		Volume:         &vol7,
	})
	if err != nil {
		t.Fatalf("fed setDeviceVolume 2: %v", err)
	}
	fedUpdSnap, _, ok := hub.UpdateFederatedState(fedID, SharedSession{
		ID:          "remote-1",
		AllowOthers: true,
		Queue:       []string{"r1"},
	}, 0)
	if !ok {
		t.Fatalf("UpdateFederatedState returned false")
	}
	if fedUpdSnap.LastCommandDeviceID != "" {
		t.Fatalf("after UpdateFederatedState LastCommandDeviceID = %q, want empty", fedUpdSnap.LastCommandDeviceID)
	}
}

func TestFederatedClockSkewTranslation(t *testing.T) {
	hub := NewSharedSessionHub()
	defer hub.Close()

	localNow := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	hub.now = func() time.Time { return localNow }
	localMs := localNow.UnixMilli()

	// Remote clock is 30 seconds ahead of local clock.
	const skewMs int64 = 30_000
	remoteNowMs := localMs + skewMs

	regSnap, _ := hub.RegisterFederatedSession("fed-skew-1", "http://127.0.0.1:9999", SharedSession{
		ID:                "remote-skew",
		AllowOthers:       true,
		Queue:             []string{"r1"},
		Playing:           true,
		PositionMs:        5000,
		PositionUpdatedAt: remoteNowMs - 1000,
		StartAtMs:         remoteNowMs + 400,
	}, remoteNowMs, "bob", JoinSessionRequest{DeviceID: "bob-1"})

	if regSnap.PositionUpdatedAt != localMs-1000 {
		t.Fatalf("RegisterFederatedSession PositionUpdatedAt = %d, want %d", regSnap.PositionUpdatedAt, localMs-1000)
	}
	if regSnap.StartAtMs != localMs+400 {
		t.Fatalf("RegisterFederatedSession StartAtMs = %d, want %d", regSnap.StartAtMs, localMs+400)
	}

	// UpdateFederatedState translates PositionUpdatedAt and preserves StartAtMs == 0.
	updSnap, _, ok := hub.UpdateFederatedState("fed-skew-1", SharedSession{
		ID:                "remote-skew",
		AllowOthers:       true,
		Queue:             []string{"r1"},
		Playing:           true,
		PositionMs:        6000,
		PositionUpdatedAt: remoteNowMs - 200,
		StartAtMs:         0,
	}, remoteNowMs)
	if !ok {
		t.Fatalf("UpdateFederatedState ok=false")
	}
	if updSnap.PositionUpdatedAt != localMs-200 {
		t.Fatalf("UpdateFederatedState PositionUpdatedAt = %d, want %d", updSnap.PositionUpdatedAt, localMs-200)
	}
	if updSnap.StartAtMs != 0 {
		t.Fatalf("UpdateFederatedState StartAtMs = %d, want 0", updSnap.StartAtMs)
	}
}

func TestGuestStreamParseFormQueryParams(t *testing.T) {
	srv := newTestServer(t)
	defer srv.Shutdown()
	ctx := context.Background()

	owner, err := srv.store.Users.GetUserByUsername(ctx, "admin")
	if err != nil || owner == nil {
		t.Fatalf("GetUserByUsername: %v", err)
	}
	audioDir := t.TempDir()
	libID, err := srv.store.Scanner.UpsertLibrary(ctx, "GuestStreamLib", audioDir)
	if err != nil {
		t.Fatalf("UpsertLibrary: %v", err)
	}
	if err := srv.store.Users.GrantLibraryAccess(ctx, owner.ID, libID); err != nil {
		t.Fatalf("GrantLibraryAccess: %v", err)
	}
	audioPath := filepath.Join(audioDir, "guest-track.mp3")
	audioBytes := []byte("ID3\x03\x00\x00\x00\x00\x00\x00fake-mp3-data")
	if err := os.WriteFile(audioPath, audioBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	track := &db.TrackModel{
		ID:        "guest-stream-track-1",
		LibraryID: sql.NullInt64{Int64: int64(libID), Valid: true},
		FolderID:  audioDir,
		Title:     "Guest Song",
		Artist:    "Artist",
		Album:     "Album",
		Path:      audioPath,
		Size:      int64(len(audioBytes)),
		Suffix:    "mp3",
		BitRate:   128,
		Duration:  10,
		Lyrics:    []byte("[]"),
	}
	if err := srv.store.Scanner.UpsertTrack(ctx, track); err != nil {
		t.Fatalf("UpsertTrack: %v", err)
	}

	sess, _, err := srv.sharedSessions.Create("admin", CreateSessionRequest{
		DeviceID:    "host-1",
		AllowOthers: boolPtr(true),
		GuestAccess: GuestAccessListen,
		Queue:       []string{track.ID},
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	reqURL := "/rest/onzoku/sessions/guest/stream?sessionId=" + sess.ID + "&code=" + sess.JoinCode + "&id=" + track.ID + "&format=raw&maxBitRate=128&c=web"
	req := httptest.NewRequest(http.MethodGet, reqURL, nil)
	rec := httptest.NewRecorder()
	srv.onzokuSessionsGuestStreamHandler(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("guest stream status = %d, want 200 (body=%s)", rec.Code, rec.Body.String())
	}
	if req.Form.Get("format") != "raw" || req.Form.Get("maxBitRate") != "128" || req.Form.Get("c") != "web" {
		t.Fatalf("expected r.ParseForm() to populate query params, got r.Form=%v", req.Form)
	}
}

func TestSharedSessionMetadataCommandsDoNotMutatePositionClock(t *testing.T) {
	hub := NewSharedSessionHub()
	now := time.Unix(1_700_000_000, 0).UTC()
	hub.now = func() time.Time { return now }

	sess, _, err := hub.Create("admin", CreateSessionRequest{
		DeviceID:   "d1",
		DeviceName: "Desk",
		Queue:      []string{"track-a"},
		Playing:    boolPtr(true),
		PositionMs: int64Ptr(12_000),
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}

	origPosMs := sess.PositionMs
	origPosUpdatedAt := sess.PositionUpdatedAt

	// Advance clock while playing, then toggle setDiscordRpc.
	now = now.Add(5 * time.Second)
	updated, _, err := hub.ExecuteCommand("admin", SessionCommandRequest{
		SessionID:        sess.ID,
		Command:          "setDiscordRpc",
		ShowInDiscordRPC: boolPtr(true),
	})
	if err != nil {
		t.Fatalf("setDiscordRpc: %v", err)
	}
	if !updated.ShowInDiscordRPC {
		t.Fatalf("expected ShowInDiscordRPC=true")
	}
	if updated.PositionMs != origPosMs || updated.PositionUpdatedAt != origPosUpdatedAt {
		t.Fatalf("setDiscordRpc mutated clock: got pos=%d updatedAt=%d, want pos=%d updatedAt=%d",
			updated.PositionMs, updated.PositionUpdatedAt, origPosMs, origPosUpdatedAt)
	}

	// Advance clock further, then toggle setShareable.
	now = now.Add(4 * time.Second)
	updated, _, err = hub.ExecuteCommand("admin", SessionCommandRequest{
		SessionID:   sess.ID,
		Command:     "setShareable",
		AllowOthers: boolPtr(true),
	})
	if err != nil {
		t.Fatalf("setShareable: %v", err)
	}
	if !updated.AllowOthers {
		t.Fatalf("expected AllowOthers=true")
	}
	if updated.PositionMs != origPosMs || updated.PositionUpdatedAt != origPosUpdatedAt {
		t.Fatalf("setShareable mutated clock: got pos=%d updatedAt=%d, want pos=%d updatedAt=%d",
			updated.PositionMs, updated.PositionUpdatedAt, origPosMs, origPosUpdatedAt)
	}

	// Advance clock further, then change setDeviceVolume.
	now = now.Add(3 * time.Second)
	vol := 0.5
	updated, _, err = hub.ExecuteCommand("admin", SessionCommandRequest{
		SessionID:      sess.ID,
		Command:        "setDeviceVolume",
		TargetDeviceID: "d1",
		Volume:         &vol,
	})
	if err != nil {
		t.Fatalf("setDeviceVolume: %v", err)
	}
	if updated.PositionMs != origPosMs || updated.PositionUpdatedAt != origPosUpdatedAt {
		t.Fatalf("setDeviceVolume mutated clock: got pos=%d updatedAt=%d, want pos=%d updatedAt=%d",
			updated.PositionMs, updated.PositionUpdatedAt, origPosMs, origPosUpdatedAt)
	}
}

func TestSharedSessionHubRenameAndRemoveUser(t *testing.T) {
	hub := NewSharedSessionHub()
	defer hub.Close()

	// Alice owns sessA; Bob joins sessA.
	sessA, _, err := hub.Create("alice", CreateSessionRequest{
		Name:        "Alice Room",
		DeviceID:    "alice-dev",
		AllowOthers: boolPtr(true),
		Queue:       []string{"t1"},
	})
	if err != nil {
		t.Fatalf("Create sessA: %v", err)
	}
	if _, _, err := hub.Join("bob", JoinSessionRequest{
		SessionID: sessA.ID,
		DeviceID:  "bob-dev",
	}); err != nil {
		t.Fatalf("Join bob to sessA: %v", err)
	}

	// Bob owns sessB; Alice joins sessB.
	sessB, _, err := hub.Create("bob", CreateSessionRequest{
		Name:        "Bob Room",
		DeviceID:    "bob-host",
		AllowOthers: boolPtr(true),
		Queue:       []string{"t2"},
	})
	if err != nil {
		t.Fatalf("Create sessB: %v", err)
	}
	if _, _, err := hub.Join("alice", JoinSessionRequest{
		SessionID: sessB.ID,
		DeviceID:  "alice-guest-dev",
	}); err != nil {
		t.Fatalf("Join alice to sessB: %v", err)
	}

	// Subscribe to both sessions to verify broadcasts & channel closures.
	_, chA, unsubA, _, err := hub.Subscribe(sessA.ID, "bob", "bob-dev")
	if err != nil {
		t.Fatalf("Subscribe sessA: %v", err)
	}
	defer unsubA()
	_, chB, unsubB, _, err := hub.Subscribe(sessB.ID, "bob", "bob-host")
	if err != nil {
		t.Fatalf("Subscribe sessB: %v", err)
	}
	defer unsubB()

	// Rename alice -> alicia.
	hub.RenameUser("alice", "alicia")

	select {
	case snapA := <-chA:
		if snapA.OwnerUsername != "alicia" {
			t.Fatalf("sessA OwnerUsername = %q, want alicia", snapA.OwnerUsername)
		}
		foundAlicia := false
		for _, d := range snapA.Devices {
			if d.DeviceID == "alice-dev" && d.Username == "alicia" {
				foundAlicia = true
			}
		}
		if !foundAlicia {
			t.Fatalf("sessA devices not updated for alicia: %+v", snapA.Devices)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for sessA rename broadcast")
	}

	select {
	case snapB := <-chB:
		if snapB.OwnerUsername != "bob" {
			t.Fatalf("sessB OwnerUsername = %q, want bob", snapB.OwnerUsername)
		}
		foundAlicia := false
		for _, d := range snapB.Devices {
			if d.DeviceID == "alice-guest-dev" && d.Username == "alicia" {
				foundAlicia = true
			}
		}
		if !foundAlicia {
			t.Fatalf("sessB devices not updated for alicia: %+v", snapB.Devices)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for sessB rename broadcast")
	}

	if oldList, _ := hub.ListForUser("alice"); len(oldList) != 0 {
		t.Fatalf("expected 0 sessions for old username alice, got %d", len(oldList))
	}
	if newList, _ := hub.ListForUser("alicia"); len(newList) != 2 {
		t.Fatalf("expected 2 sessions for new username alicia, got %d", len(newList))
	}

	// Remove alicia -> sessA (owned by alicia) is deleted & chA closed; alicia's device removed from sessB.
	hub.RemoveUser("alicia")

	select {
	case _, ok := <-chA:
		if ok {
			t.Fatal("expected chA to be closed when owner alicia is removed")
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for chA close")
	}

	select {
	case snapB, ok := <-chB:
		if !ok {
			t.Fatal("expected sessB to remain open after removing non-owner alicia")
		}
		if len(snapB.Devices) != 1 || snapB.Devices[0].Username != "bob" {
			t.Fatalf("expected only bob device left in sessB, got %+v", snapB.Devices)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for sessB update broadcast after alicia removal")
	}

	if list, _ := hub.ListForUser("alicia"); len(list) != 0 {
		t.Fatalf("expected 0 sessions for removed user alicia, got %d", len(list))
	}
	if bobList, _ := hub.ListForUser("bob"); len(bobList) != 1 || bobList[0].ID != sessB.ID {
		t.Fatalf("expected only sessB for bob, got %+v", bobList)
	}
}

func TestSharedSessionSeekRevisionTracking(t *testing.T) {
	hub := NewSharedSessionHub()
	defer hub.Close()

	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	hub.now = func() time.Time { return now }

	sess, _, err := hub.Create("alice", CreateSessionRequest{
		DeviceID:    "dev-1",
		AllowOthers: boolPtr(true),
		Queue:       []string{"t1", "t2"},
		Playing:     boolPtr(true),
		PositionMs:  int64Ptr(10_000),
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if sess.SeekRevision != 0 {
		t.Fatalf("initial SeekRevision = %d, want 0", sess.SeekRevision)
	}

	// Routine operations (Join, heartbeat, enqueue, setRepeat, setShuffle, pause, play)
	// must NOT increment SeekRevision.
	now = now.Add(2 * time.Second)
	snap, _, err := hub.Join("bob", JoinSessionRequest{
		SessionID: sess.ID,
		DeviceID:  "dev-2",
	})
	if err != nil {
		t.Fatalf("Join: %v", err)
	}
	if snap.SeekRevision != 0 {
		t.Fatalf("after Join SeekRevision = %d, want 0", snap.SeekRevision)
	}

	now = now.Add(2 * time.Second)
	snap, _, err = hub.ExecuteCommand("alice", SessionCommandRequest{
		SessionID: sess.ID,
		DeviceID:  "dev-1",
		Command:   "enqueue",
		TrackIDs:  []string{"t3"},
		Mode:      "end",
	})
	if err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	if snap.SeekRevision != 0 {
		t.Fatalf("after enqueue SeekRevision = %d, want 0", snap.SeekRevision)
	}

	snap, _, err = hub.ExecuteCommand("alice", SessionCommandRequest{
		SessionID:  sess.ID,
		DeviceID:   "dev-1",
		Command:    "setRepeat",
		RepeatMode: "all",
	})
	if err != nil {
		t.Fatalf("setRepeat: %v", err)
	}
	if snap.SeekRevision != 0 {
		t.Fatalf("after setRepeat SeekRevision = %d, want 0", snap.SeekRevision)
	}

	snap, _, err = hub.ExecuteCommand("alice", SessionCommandRequest{
		SessionID: sess.ID,
		DeviceID:  "dev-1",
		Command:   "heartbeat",
		DeviceName: "Alice Desk",
	})
	if err != nil {
		t.Fatalf("heartbeat: %v", err)
	}
	if snap.SeekRevision != 0 {
		t.Fatalf("after heartbeat SeekRevision = %d, want 0", snap.SeekRevision)
	}

	// Explicit seek DOES increment SeekRevision.
	snap, _, err = hub.ExecuteCommand("alice", SessionCommandRequest{
		SessionID:  sess.ID,
		DeviceID:   "dev-1",
		Command:    "seek",
		PositionMs: int64Ptr(45_000),
	})
	if err != nil {
		t.Fatalf("seek 1: %v", err)
	}
	if snap.SeekRevision != 1 {
		t.Fatalf("after seek 1 SeekRevision = %d, want 1", snap.SeekRevision)
	}

	// Subsequent seek increments SeekRevision monotonically.
	snap, _, err = hub.ExecuteCommand("alice", SessionCommandRequest{
		SessionID:  sess.ID,
		DeviceID:   "dev-1",
		Command:    "seek",
		PositionMs: int64Ptr(90_000),
	})
	if err != nil {
		t.Fatalf("seek 2: %v", err)
	}
	if snap.SeekRevision != 2 {
		t.Fatalf("after seek 2 SeekRevision = %d, want 2", snap.SeekRevision)
	}

	// Federated mirror preserves and propagates SeekRevision.
	fedReg, _ := hub.RegisterFederatedSession("fed-seek-1", "http://127.0.0.1:9999", snap, now.UnixMilli(), "carol", JoinSessionRequest{
		DeviceID: "carol-1",
	})
	if fedReg.SeekRevision != 2 {
		t.Fatalf("RegisterFederatedSession SeekRevision = %d, want 2", fedReg.SeekRevision)
	}
	snap.Revision++
	snap.SeekRevision = 3
	fedUpd, _, ok := hub.UpdateFederatedState("fed-seek-1", snap, now.UnixMilli())
	if !ok {
		t.Fatalf("UpdateFederatedState returned false")
	}
	if fedUpd.SeekRevision != 3 {
		t.Fatalf("UpdateFederatedState SeekRevision = %d, want 3", fedUpd.SeekRevision)
	}

	// Same-track jump restarts at 0:00 and increments SeekRevision so playing peers resync.
	sameIdx := snap.CurrentIndex
	snap, _, err = hub.ExecuteCommand("alice", SessionCommandRequest{
		SessionID: sess.ID,
		DeviceID:  "dev-1",
		Command:   "jump",
		Index:     &sameIdx,
	})
	if err != nil {
		t.Fatalf("same-track jump: %v", err)
	}
	if snap.SeekRevision != 3 || snap.PositionMs != 0 {
		t.Fatalf("after same-track jump: SeekRevision=%d PositionMs=%d, want 3/0", snap.SeekRevision, snap.PositionMs)
	}

	// 1-track queue with repeatMode=all: next and previous both restart the track and bump SeekRevision.
	singleSess, _, err := hub.Create("bob", CreateSessionRequest{
		DeviceID:   "dev-bob",
		Queue:      []string{"solo-1"},
		Playing:    boolPtr(true),
		PositionMs: int64Ptr(30_000),
		RepeatMode: "all",
	})
	if err != nil {
		t.Fatalf("Create single-track session: %v", err)
	}
	snap, _, err = hub.ExecuteCommand("bob", SessionCommandRequest{
		SessionID: singleSess.ID,
		DeviceID:  "dev-bob",
		Command:   "next",
	})
	if err != nil {
		t.Fatalf("single-track repeat-all next: %v", err)
	}
	if snap.SeekRevision != 1 || snap.PositionMs != 0 || snap.CurrentIndex != 0 {
		t.Fatalf("after single-track next: rev=%d pos=%d idx=%d, want 1/0/0", snap.SeekRevision, snap.PositionMs, snap.CurrentIndex)
	}
	snap, _, err = hub.ExecuteCommand("bob", SessionCommandRequest{
		SessionID: singleSess.ID,
		DeviceID:  "dev-bob",
		Command:   "previous",
	})
	if err != nil {
		t.Fatalf("single-track repeat-all previous: %v", err)
	}
	if snap.SeekRevision != 2 || snap.PositionMs != 0 || snap.CurrentIndex != 0 {
		t.Fatalf("after single-track previous: rev=%d pos=%d idx=%d, want 2/0/0", snap.SeekRevision, snap.PositionMs, snap.CurrentIndex)
	}
}

func TestSharedSessionCreateInPlaceSetsLastCommandDeviceID(t *testing.T) {
	hub := NewSharedSessionHub()
	defer hub.Close()

	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	hub.now = func() time.Time { return now }

	sess, _, err := hub.Create("alice", CreateSessionRequest{
		DeviceID:    "dev-a",
		AllowOthers: boolPtr(true),
		Queue:       []string{"t1", "t2"},
		Playing:     boolPtr(true),
		PositionMs:  int64Ptr(10_000),
	})
	if err != nil {
		t.Fatalf("Create initial: %v", err)
	}

	if _, _, err := hub.Join("alice", JoinSessionRequest{
		SessionID: sess.ID,
		DeviceID:  "dev-b",
	}); err != nil {
		t.Fatalf("Join dev-b: %v", err)
	}

	// Device B issues a command so LastCommandDeviceID becomes "dev-b".
	snap, _, err := hub.ExecuteCommand("alice", SessionCommandRequest{
		SessionID: sess.ID,
		DeviceID:  "dev-b",
		Command:   "pause",
	})
	if err != nil {
		t.Fatalf("pause from dev-b: %v", err)
	}
	if snap.LastCommandDeviceID != "dev-b" {
		t.Fatalf("after pause LastCommandDeviceID = %q, want %q", snap.LastCommandDeviceID, "dev-b")
	}

	// Device A updates the session in place via Create. LastCommandDeviceID must
	// switch to "dev-a" so Device B does not skip the update as its own echo.
	updated, _, err := hub.Create("alice", CreateSessionRequest{
		DeviceID:   "dev-a",
		Queue:      []string{"t3", "t4"},
		Playing:    boolPtr(true),
		PositionMs: int64Ptr(0),
	})
	if err != nil {
		t.Fatalf("Create in-place update: %v", err)
	}
	if updated.ID != sess.ID {
		t.Fatalf("expected in-place update of %q, got %q", sess.ID, updated.ID)
	}
	if updated.LastCommandDeviceID != "dev-a" {
		t.Fatalf("after in-place Create LastCommandDeviceID = %q, want %q", updated.LastCommandDeviceID, "dev-a")
	}
}

func TestHostedSessionDeletionInvokesOnSessionDeleted(t *testing.T) {
	hub := NewSharedSessionHub()
	defer hub.Close()

	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	hub.now = func() time.Time { return now }

	var mu sync.Mutex
	deleted := make(map[string]int)
	deletedCh := make(chan string, 10)
	hub.SetOnSessionDeleted(func(sessionID string) {
		mu.Lock()
		deleted[sessionID]++
		mu.Unlock()
		deletedCh <- sessionID
	})

	// 1. Leave (last device)
	sLeave, _, err := hub.Create("alice", CreateSessionRequest{DeviceID: "d1"})
	if err != nil {
		t.Fatal(err)
	}
	if _, closed, _, err := hub.Leave("alice", LeaveSessionRequest{SessionID: sLeave.ID, DeviceID: "d1"}); err != nil || !closed {
		t.Fatalf("Leave: closed=%v err=%v", closed, err)
	}

	// 2. LeaveGuest (last device)
	sGuest, _, err := hub.Create("alice", CreateSessionRequest{DeviceID: "d1", AllowOthers: boolPtr(true)})
	if err != nil {
		t.Fatal(err)
	}
	_, guestTok, _, err := hub.JoinGuest(GuestJoinRequest{
		Code:     sGuest.JoinCode,
		DeviceID: "g1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, closed, _, err := hub.Leave("alice", LeaveSessionRequest{SessionID: sGuest.ID, DeviceID: "d1"}); err != nil || closed {
		t.Fatalf("Leave owner before guest: closed=%v err=%v", closed, err)
	}
	if _, closed, _, err := hub.LeaveGuest(GuestLeaveRequest{
		SessionID:  sGuest.ID,
		Code:       sGuest.JoinCode,
		DeviceID:   "g1",
		GuestToken: guestTok,
	}); err != nil || !closed {
		t.Fatalf("LeaveGuest: closed=%v err=%v", closed, err)
	}

	// 3. RemoveUser (owner path)
	sOwner, _, err := hub.Create("bob", CreateSessionRequest{DeviceID: "d1"})
	if err != nil {
		t.Fatal(err)
	}
	hub.RemoveUser("bob")

	// 4. RemoveUser (last-device path where owner already left)
	sLastDev, _, err := hub.Create("alice", CreateSessionRequest{DeviceID: "d1", AllowOthers: boolPtr(true)})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := hub.Join("charlie", JoinSessionRequest{SessionID: sLastDev.ID, DeviceID: "c1"}); err != nil {
		t.Fatal(err)
	}
	if _, closed, _, err := hub.Leave("alice", LeaveSessionRequest{SessionID: sLastDev.ID, DeviceID: "d1"}); err != nil || closed {
		t.Fatalf("Leave alice: closed=%v err=%v", closed, err)
	}
	hub.RemoveUser("charlie")

	// 5. reapLocked (stale timeout)
	sReap, _, err := hub.Create("dave", CreateSessionRequest{DeviceID: "d1"})
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Duration(hub.staleTimeoutMs+1000) * time.Millisecond)
	hub.ListForUser("dave")

	// Wait for all 5 deletion callbacks (reapLocked invokes in a goroutine).
	wantIDs := []string{sLeave.ID, sGuest.ID, sOwner.ID, sLastDev.ID, sReap.ID}
	deadline := time.After(2 * time.Second)
	for {
		mu.Lock()
		n := len(deleted)
		mu.Unlock()
		if n >= len(wantIDs) {
			break
		}
		select {
		case <-deletedCh:
		case <-deadline:
			mu.Lock()
			t.Fatalf("timed out waiting for onSessionDeleted callbacks; got=%v want=%v", deleted, wantIDs)
			mu.Unlock()
		}
	}
	mu.Lock()
	defer mu.Unlock()
	for _, id := range wantIDs {
		if deleted[id] != 1 {
			t.Fatalf("expected onSessionDeleted(%q) once, got %d", id, deleted[id])
		}
	}
}

func assertSubClosed(t *testing.T, ch <-chan SharedSession, label string) {
	t.Helper()
	select {
	case _, ok := <-ch:
		if ok {
			t.Fatalf("%s: expected channel to be closed, received event instead", label)
		}
	case <-time.After(time.Second):
		t.Fatalf("%s: timed out waiting for channel to close", label)
	}
}

func assertSubReceives(t *testing.T, ch <-chan SharedSession, label string) SharedSession {
	t.Helper()
	select {
	case snap, ok := <-ch:
		if !ok {
			t.Fatalf("%s: expected event, but channel was closed", label)
		}
		return snap
	case <-time.After(time.Second):
		t.Fatalf("%s: timed out waiting for event", label)
		return SharedSession{}
	}
}

func TestSharedSessionRemoveUserClosesAllSubscriberForms(t *testing.T) {
	hub := NewSharedSessionHub()
	defer hub.Close()

	sess, _, err := hub.Create("alice", CreateSessionRequest{
		Name:        "Room",
		DeviceID:    "alice-dev",
		AllowOthers: boolPtr(true),
		Queue:       []string{"t1"},
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if _, _, err := hub.Join("bob", JoinSessionRequest{
		SessionID: sess.ID,
		DeviceID:  "bob-dev",
	}); err != nil {
		t.Fatalf("Join bob: %v", err)
	}

	_, chAlice, unsubAlice, _, err := hub.Subscribe(sess.ID, "alice", "alice-dev")
	if err != nil {
		t.Fatalf("Subscribe alice: %v", err)
	}
	defer unsubAlice()

	_, chBobOwned, unsubBobOwned, _, err := hub.Subscribe(sess.ID, "bob", "bob-dev")
	if err != nil {
		t.Fatalf("Subscribe bob owned: %v", err)
	}
	defer unsubBobOwned()

	_, chBobEmpty, unsubBobEmpty, _, err := hub.Subscribe(sess.ID, "bob", "")
	if err != nil {
		t.Fatalf("Subscribe bob empty deviceID: %v", err)
	}
	defer unsubBobEmpty()

	_, chBobSpoofed, unsubBobSpoofed, _, err := hub.Subscribe(sess.ID, "bob", "alice-dev")
	if err != nil {
		t.Fatalf("Subscribe bob spoofed deviceID: %v", err)
	}
	defer unsubBobSpoofed()

	hub.RemoveUser("bob")

	assertSubClosed(t, chBobOwned, "bob owned-device sub")
	assertSubClosed(t, chBobEmpty, "bob empty-device sub")
	assertSubClosed(t, chBobSpoofed, "bob spoofed-device sub")

	snap := assertSubReceives(t, chAlice, "alice sub after RemoveUser(bob)")
	if len(snap.Devices) != 1 || snap.Devices[0].DeviceID != "alice-dev" {
		t.Fatalf("unexpected devices after RemoveUser(bob): %+v", snap.Devices)
	}
}

func TestSharedSessionLeaveAndLeaveGuestCloseSubscribers(t *testing.T) {
	t.Run("Leave closes device sub and revokes non-owner user subs on last device", func(t *testing.T) {
		hub := NewSharedSessionHub()
		defer hub.Close()

		sess, _, err := hub.Create("alice", CreateSessionRequest{
			Name:        "Room",
			DeviceID:    "alice-dev",
			AllowOthers: boolPtr(true),
			Queue:       []string{"t1"},
		})
		if err != nil {
			t.Fatalf("Create: %v", err)
		}
		if _, _, err := hub.Join("bob", JoinSessionRequest{SessionID: sess.ID, DeviceID: "bob-1"}); err != nil {
			t.Fatalf("Join bob-1: %v", err)
		}
		if _, _, err := hub.Join("bob", JoinSessionRequest{SessionID: sess.ID, DeviceID: "bob-2"}); err != nil {
			t.Fatalf("Join bob-2: %v", err)
		}

		_, chAliceDev, unsubAliceDev, _, err := hub.Subscribe(sess.ID, "alice", "alice-dev")
		if err != nil {
			t.Fatalf("Subscribe alice-dev: %v", err)
		}
		defer unsubAliceDev()
		_, chAliceEmpty, unsubAliceEmpty, _, err := hub.Subscribe(sess.ID, "alice", "")
		if err != nil {
			t.Fatalf("Subscribe alice empty: %v", err)
		}
		defer unsubAliceEmpty()

		_, chBob1, unsubBob1, _, err := hub.Subscribe(sess.ID, "bob", "bob-1")
		if err != nil {
			t.Fatalf("Subscribe bob-1: %v", err)
		}
		defer unsubBob1()
		_, chBob2, unsubBob2, _, err := hub.Subscribe(sess.ID, "bob", "bob-2")
		if err != nil {
			t.Fatalf("Subscribe bob-2: %v", err)
		}
		defer unsubBob2()
		_, chBobEmpty, unsubBobEmpty, _, err := hub.Subscribe(sess.ID, "bob", "")
		if err != nil {
			t.Fatalf("Subscribe bob empty: %v", err)
		}
		defer unsubBobEmpty()

		// Bob leaves bob-1 while bob-2 remains: only bob-1 sub is closed.
		if _, closed, _, err := hub.Leave("bob", LeaveSessionRequest{SessionID: sess.ID, DeviceID: "bob-1"}); err != nil || closed {
			t.Fatalf("Leave bob-1: closed=%v err=%v", closed, err)
		}
		assertSubClosed(t, chBob1, "bob-1 after Leave")
		assertSubReceives(t, chBob2, "bob-2 after bob-1 Leave")
		assertSubReceives(t, chBobEmpty, "bob empty after bob-1 Leave")
		assertSubReceives(t, chAliceDev, "alice-dev after bob-1 Leave")
		assertSubReceives(t, chAliceEmpty, "alice empty after bob-1 Leave")

		// Alice kicks bob-2 (bob's last remaining device): both bob-2 and bob empty subs close.
		if _, closed, _, err := hub.Leave("alice", LeaveSessionRequest{SessionID: sess.ID, DeviceID: "bob-2"}); err != nil || closed {
			t.Fatalf("Leave bob-2: closed=%v err=%v", closed, err)
		}
		assertSubClosed(t, chBob2, "bob-2 after kick")
		assertSubClosed(t, chBobEmpty, "bob empty after last device kicked")
		assertSubReceives(t, chAliceDev, "alice-dev after bob-2 kick")
		assertSubReceives(t, chAliceEmpty, "alice empty after bob-2 kick")

		// Charlie joins; owner alice leaves alice-dev. alice-dev sub closes, but owner's empty sub stays open.
		if _, _, err := hub.Join("charlie", JoinSessionRequest{SessionID: sess.ID, DeviceID: "charlie-1"}); err != nil {
			t.Fatalf("Join charlie-1: %v", err)
		}
		assertSubReceives(t, chAliceDev, "alice-dev after charlie join")
		assertSubReceives(t, chAliceEmpty, "alice empty after charlie join")

		if _, closed, _, err := hub.Leave("alice", LeaveSessionRequest{SessionID: sess.ID, DeviceID: "alice-dev"}); err != nil || closed {
			t.Fatalf("Leave alice-dev: closed=%v err=%v", closed, err)
		}
		assertSubClosed(t, chAliceDev, "alice-dev after owner device Leave")
		assertSubReceives(t, chAliceEmpty, "owner alice empty sub stays open")
	})

	t.Run("LeaveGuest and owner kick close guest SSE subscribers", func(t *testing.T) {
		hub := NewSharedSessionHub()
		defer hub.Close()

		sess, _, err := hub.Create("alice", CreateSessionRequest{
			Name:        "Guest Room",
			DeviceID:    "alice-dev",
			AllowOthers: boolPtr(true),
			GuestAccess: GuestAccessListen,
			Queue:       []string{"t1"},
		})
		if err != nil {
			t.Fatalf("Create: %v", err)
		}

		_, tok1, _, err := hub.JoinGuest(GuestJoinRequest{
			Code:       sess.JoinCode,
			DeviceID:   "guest-1",
			DeviceName: "Guest One",
		})
		if err != nil {
			t.Fatalf("JoinGuest guest-1: %v", err)
		}
		_, tok2, _, err := hub.JoinGuest(GuestJoinRequest{
			Code:       sess.JoinCode,
			DeviceID:   "guest-2",
			DeviceName: "Guest Two",
		})
		if err != nil {
			t.Fatalf("JoinGuest guest-2: %v", err)
		}

		_, chAlice, unsubAlice, _, err := hub.Subscribe(sess.ID, "alice", "alice-dev")
		if err != nil {
			t.Fatalf("Subscribe alice: %v", err)
		}
		defer unsubAlice()
		_, chGuest1, unsubGuest1, _, err := hub.SubscribeGuest(sess.ID, "guest-1", sess.JoinCode, tok1)
		if err != nil {
			t.Fatalf("SubscribeGuest guest-1: %v", err)
		}
		defer unsubGuest1()
		_, chGuest2, unsubGuest2, _, err := hub.SubscribeGuest(sess.ID, "guest-2", sess.JoinCode, tok2)
		if err != nil {
			t.Fatalf("SubscribeGuest guest-2: %v", err)
		}
		defer unsubGuest2()

		// guest-1 leaves via LeaveGuest -> guest-1 sub closed, guest-2 and alice receive update.
		if _, closed, _, err := hub.LeaveGuest(GuestLeaveRequest{
			SessionID:  sess.ID,
			Code:       sess.JoinCode,
			DeviceID:   "guest-1",
			GuestToken: tok1,
		}); err != nil || closed {
			t.Fatalf("LeaveGuest guest-1: closed=%v err=%v", closed, err)
		}
		assertSubClosed(t, chGuest1, "guest-1 after LeaveGuest")
		assertSubReceives(t, chGuest2, "guest-2 after guest-1 LeaveGuest")
		assertSubReceives(t, chAlice, "alice after guest-1 LeaveGuest")

		// Owner kicks guest-2 via Leave -> guest-2 sub closed, alice receives update.
		if _, closed, _, err := hub.Leave("alice", LeaveSessionRequest{
			SessionID: sess.ID,
			DeviceID:  "guest-2",
		}); err != nil || closed {
			t.Fatalf("Leave guest-2: closed=%v err=%v", closed, err)
		}
		assertSubClosed(t, chGuest2, "guest-2 after owner kick")
		assertSubReceives(t, chAlice, "alice after guest-2 kick")
	})
}

func TestSharedSessionGuestUsernameSpoofingBlocked(t *testing.T) {
	hub := NewSharedSessionHub()
	defer hub.Close()

	var nowMu sync.Mutex
	now := time.UnixMilli(1000)
	hub.mu.Lock()
	hub.now = func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return now
	}
	hub.mu.Unlock()

	sess, _, err := hub.Create("alice", CreateSessionRequest{
		Name:        "Party",
		DeviceID:    "alice-dev",
		AllowOthers: boolPtr(true),
		GuestAccess: GuestAccessListen,
		Queue:       []string{"t1"},
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	guestSnap, _, _, err := hub.JoinGuest(GuestJoinRequest{
		Code:       sess.JoinCode,
		DeviceID:   "guest-dev",
		DeviceName: "Eve",
	})
	if err != nil {
		t.Fatalf("JoinGuest: %v", err)
	}

	var guestUsername string
	var guestLastSeen int64
	for _, d := range guestSnap.Devices {
		if d.DeviceID == "guest-dev" {
			if !d.IsGuest {
				t.Fatalf("expected guest-dev to have IsGuest=true")
			}
			guestUsername = d.Username
			guestLastSeen = d.LastSeenMs
		}
	}
	if guestUsername == "" {
		t.Fatalf("expected non-empty guest username")
	}

	// hasUser / hasMember must not treat a local user with the guest's username as a member.
	if guestSnap.hasUser(guestUsername) {
		t.Fatalf("hasUser(%q) = true, want false for guest device", guestUsername)
	}
	if guestSnap.hasMember(guestUsername) {
		t.Fatalf("hasMember(%q) = true, want false for guest device", guestUsername)
	}

	// Subscribe as local user matching guest username must be forbidden.
	if _, _, _, _, err := hub.Subscribe(sess.ID, guestUsername, ""); err != errSessionForbidden {
		t.Fatalf("Subscribe(%q) err = %v, want errSessionForbidden", guestUsername, err)
	}

	// Join updating guest-dev in place must be forbidden for non-owner local user.
	if _, _, err := hub.Join(guestUsername, JoinSessionRequest{
		SessionID:  sess.ID,
		DeviceID:   "guest-dev",
		DeviceName: "Hijacked",
	}); err != errSessionForbidden {
		t.Fatalf("Join(%q, guest-dev) err = %v, want errSessionForbidden", guestUsername, err)
	}

	// Leave kicking guest-dev must be forbidden for non-owner local user.
	if _, _, _, err := hub.Leave(guestUsername, LeaveSessionRequest{
		SessionID: sess.ID,
		DeviceID:  "guest-dev",
	}); err != errSessionForbidden {
		t.Fatalf("Leave(%q, guest-dev) err = %v, want errSessionForbidden", guestUsername, err)
	}

	// TouchDevice must not refresh guest-dev's LastSeenMs.
	nowMu.Lock()
	now = time.UnixMilli(5000)
	nowMu.Unlock()
	hub.TouchDevice(sess.ID, guestUsername, "guest-dev")
	hub.mu.Lock()
	got := hub.sessions[sess.ID].session.clone()
	hub.mu.Unlock()
	for _, d := range got.Devices {
		if d.DeviceID == "guest-dev" && d.LastSeenMs != guestLastSeen {
			t.Fatalf("TouchDevice modified guest LastSeenMs: got %d, want %d", d.LastSeenMs, guestLastSeen)
		}
	}
}

func TestSharedSessionCreateUpdateInPlaceClosesGuestSubscribers(t *testing.T) {
	hub := NewSharedSessionHub()
	defer hub.Close()

	sess, _, err := hub.Create("alice", CreateSessionRequest{
		Name:        "Living Room",
		DeviceID:    "alice-dev",
		AllowOthers: boolPtr(true),
		GuestAccess: GuestAccessListen,
		Queue:       []string{"t1"},
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	_, tok, _, err := hub.JoinGuest(GuestJoinRequest{
		Code:       sess.JoinCode,
		DeviceID:   "guest-1",
		DeviceName: "Guest One",
	})
	if err != nil {
		t.Fatalf("JoinGuest: %v", err)
	}

	_, chAlice, unsubAlice, _, err := hub.Subscribe(sess.ID, "alice", "alice-dev")
	if err != nil {
		t.Fatalf("Subscribe alice: %v", err)
	}
	defer unsubAlice()

	_, chGuest, unsubGuest, _, err := hub.SubscribeGuest(sess.ID, "guest-1", sess.JoinCode, tok)
	if err != nil {
		t.Fatalf("SubscribeGuest: %v", err)
	}
	defer unsubGuest()

	updated, _, err := hub.Create("alice", CreateSessionRequest{
		DeviceID:    "alice-dev",
		AllowOthers: boolPtr(false),
	})
	if err != nil {
		t.Fatalf("Create update-in-place: %v", err)
	}
	if updated.ID != sess.ID || updated.AllowOthers {
		t.Fatalf("unexpected updated session: id=%s allowOthers=%v", updated.ID, updated.AllowOthers)
	}

	assertSubClosed(t, chGuest, "guest sub after Create update-in-place with AllowOthers=false")
	snap := assertSubReceives(t, chAlice, "alice sub after Create update-in-place")
	if snap.AllowOthers {
		t.Fatalf("expected AllowOthers=false in alice snapshot")
	}
}

func TestSharedSessionReapClosesOrphanedSubscribers(t *testing.T) {
	hub := NewSharedSessionHub()
	defer hub.Close()

	var nowMu sync.Mutex
	now := time.UnixMilli(10_000)
	hub.mu.Lock()
	hub.now = func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return now
	}
	hub.staleTimeoutMs = 1_000
	hub.mu.Unlock()

	sess, _, err := hub.Create("alice", CreateSessionRequest{
		Name:        "Room",
		DeviceID:    "alice-dev",
		AllowOthers: boolPtr(true),
		Queue:       []string{"t1"},
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if _, _, err := hub.Join("bob", JoinSessionRequest{
		SessionID: sess.ID,
		DeviceID:  "bob-dev",
	}); err != nil {
		t.Fatalf("Join bob: %v", err)
	}

	// Alice's device-bound sub keeps alice-dev alive across reap.
	_, chAlice, unsubAlice, _, err := hub.Subscribe(sess.ID, "alice", "alice-dev")
	if err != nil {
		t.Fatalf("Subscribe alice: %v", err)
	}
	defer unsubAlice()

	// Bob's unbound sub (deviceID == "") does not pin bob-dev in activeSubs.
	_, chBobEmpty, unsubBobEmpty, _, err := hub.Subscribe(sess.ID, "bob", "")
	if err != nil {
		t.Fatalf("Subscribe bob empty: %v", err)
	}
	defer unsubBobEmpty()

	// Also register a subscriber whose non-empty deviceID is not present in Devices.
	orphanSub := &sessionSubscriber{
		username: "alice",
		deviceID: "ghost-dev",
		ch:       make(chan SharedSession, 16),
	}
	hub.mu.Lock()
	hub.sessions[sess.ID].subscribers[orphanSub] = struct{}{}
	hub.mu.Unlock()

	nowMu.Lock()
	now = now.Add(2 * time.Second)
	nowMs := now.UnixMilli()
	nowMu.Unlock()
	hub.mu.Lock()
	hub.reapLocked(nowMs)
	hub.mu.Unlock()

	assertSubClosed(t, chBobEmpty, "bob unbound sub after bob-dev reaped")
	assertSubClosed(t, orphanSub.ch, "subscriber with missing deviceID after reap")
	snap := assertSubReceives(t, chAlice, "alice sub after bob-dev reaped")
	if len(snap.Devices) != 1 || snap.Devices[0].DeviceID != "alice-dev" {
		t.Fatalf("unexpected devices after reap: %+v", snap.Devices)
	}
}

func TestSharedSessionRenameAndRemoveUserUpdateTrackOwners(t *testing.T) {
	hub := NewSharedSessionHub()
	defer hub.Close()

	sess, _, err := hub.Create("alice", CreateSessionRequest{
		Name:        "Room",
		DeviceID:    "alice-dev",
		AllowOthers: boolPtr(true),
		Queue:       []string{"t-alice"},
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if _, _, err := hub.Join("bob", JoinSessionRequest{
		SessionID: sess.ID,
		DeviceID:  "bob-dev",
	}); err != nil {
		t.Fatalf("Join bob: %v", err)
	}
	if _, _, err := hub.ExecuteCommand("bob", SessionCommandRequest{
		SessionID: sess.ID,
		DeviceID:  "bob-dev",
		Command:   "enqueue",
		TrackIDs:  []string{"t-bob"},
	}); err != nil {
		t.Fatalf("Command enqueue: %v", err)
	}
	hub.RecordTrackOwners(sess.ID, map[string]string{"t-bob": "bob"})

	if owner, ok := hub.FindSessionTrackOwner("alice", "t-bob"); !ok || owner != "bob" {
		t.Fatalf("FindSessionTrackOwner before rename = (%q, %v), want (bob, true)", owner, ok)
	}

	hub.RenameUser("bob", "robert")

	if owner, ok := hub.FindSessionTrackOwner("alice", "t-bob"); !ok || owner != "robert" {
		t.Fatalf("FindSessionTrackOwner after rename = (%q, %v), want (robert, true)", owner, ok)
	}
	if owner, _, err := hub.ValidateGuestTrackAccess(sess.ID, sess.JoinCode, "t-bob"); err != nil || owner != "robert" {
		t.Fatalf("ValidateGuestTrackAccess after rename = (%q, %v), want (robert, nil)", owner, err)
	}

	hub.RemoveUser("robert")

	if owner, ok := hub.FindSessionTrackOwner("alice", "t-bob"); ok || owner != "" {
		t.Fatalf("FindSessionTrackOwner after remove = (%q, %v), want (\"\", false)", owner, ok)
	}
	if owner, _, err := hub.ValidateGuestTrackAccess(sess.ID, sess.JoinCode, "t-bob"); err != errSessionForbidden || owner != "" {
		t.Fatalf("ValidateGuestTrackAccess after remove = (%q, %v), want (\"\", errSessionForbidden)", owner, err)
	}
	if owner, _, err := hub.ValidateGuestTrackAccess(sess.ID, sess.JoinCode, "t-alice"); err != nil || owner != "alice" {
		t.Fatalf("ValidateGuestTrackAccess for owner track = (%q, %v), want (alice, nil)", owner, err)
	}
}

func TestSharedSessionValidateGuestTrackAccessOwnership(t *testing.T) {
	hub := NewSharedSessionHub()
	defer hub.Close()

	sess, _, err := hub.Create("alice", CreateSessionRequest{
		Name:        "Room",
		DeviceID:    "alice-dev",
		AllowOthers: boolPtr(true),
		Queue:       []string{"t-alice"},
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	sameFedID := formatFederatedTrackID(sess.ID, "remote-1")
	otherFedID := formatFederatedTrackID("other-session", "remote-2")

	hub.mu.Lock()
	entry := hub.sessions[sess.ID]
	entry.session.Queue = append(entry.session.Queue, sameFedID, otherFedID, "t-unowned")
	hub.mu.Unlock()

	if owner, _, err := hub.ValidateGuestTrackAccess(sess.ID, sess.JoinCode, "t-alice"); err != nil || owner != "alice" {
		t.Fatalf("t-alice: got (%q, %v), want (alice, nil)", owner, err)
	}
	if owner, _, err := hub.ValidateGuestTrackAccess(sess.ID, sess.JoinCode, sameFedID); err != nil || owner != "" {
		t.Fatalf("same-session federated track: got (%q, %v), want (\"\", nil)", owner, err)
	}
	if owner, _, err := hub.ValidateGuestTrackAccess(sess.ID, sess.JoinCode, otherFedID); err != errSessionForbidden || owner != "" {
		t.Fatalf("other-session federated track: got (%q, %v), want (\"\", errSessionForbidden)", owner, err)
	}
	if owner, _, err := hub.ValidateGuestTrackAccess(sess.ID, sess.JoinCode, "t-unowned"); err != errSessionForbidden || owner != "" {
		t.Fatalf("unowned track with non-nil trackOwners: got (%q, %v), want (\"\", errSessionForbidden)", owner, err)
	}

	// Legacy fallback only when trackOwners == nil.
	hub.mu.Lock()
	entry.trackOwners = nil
	hub.mu.Unlock()

	if owner, _, err := hub.ValidateGuestTrackAccess(sess.ID, sess.JoinCode, "t-unowned"); err != nil || owner != "alice" {
		t.Fatalf("unowned track with nil trackOwners: got (%q, %v), want (alice, nil)", owner, err)
	}
}

func TestSharedSessionFederatedGuestDenial(t *testing.T) {
	hub := NewSharedSessionHub()
	defer hub.Close()

	remoteSnap := SharedSession{
		ID:            "remote-sess",
		Name:          "Remote Room",
		OwnerUsername: "remote-owner",
		JoinCode:      "FED123",
		AllowOthers:   true,
		GuestAccess:   GuestAccessControl,
		Queue:         []string{"r1"},
	}
	fedSess, _ := hub.RegisterFederatedSession("fed-local-1", "https://remote.example", remoteSnap, 0, "alice", JoinSessionRequest{
		DeviceID:   "alice-dev",
		DeviceName: "Alice",
	})

	// Seed a guest device/token directly to confirm guest endpoints still reject federated sessions.
	hub.mu.Lock()
	entry := hub.sessions[fedSess.ID]
	entry.session.Devices = append(entry.session.Devices, SessionDevice{
		DeviceID: "guest-dev",
		Name:     "Guest",
		Username: "guest:Guest",
		IsGuest:  true,
	})
	entry.guestTokens["guest-dev"] = "secret-guest-token"
	hub.mu.Unlock()

	if _, _, err := hub.ExecuteGuestCommand(GuestCommandRequest{
		SessionCommandRequest: SessionCommandRequest{
			SessionID: fedSess.ID,
			DeviceID:  "guest-dev",
			Command:   "play",
		},
		Code:       fedSess.JoinCode,
		GuestToken: "secret-guest-token",
	}); err != errSessionForbidden {
		t.Fatalf("ExecuteGuestCommand on federated session err = %v, want errSessionForbidden", err)
	}

	if _, _, _, _, err := hub.SubscribeGuest(fedSess.ID, "guest-dev", fedSess.JoinCode, "secret-guest-token"); err != errSessionForbidden {
		t.Fatalf("SubscribeGuest on federated session err = %v, want errSessionForbidden", err)
	}

	if _, _, _, err := hub.LeaveGuest(GuestLeaveRequest{
		SessionID:  fedSess.ID,
		DeviceID:   "guest-dev",
		Code:       fedSess.JoinCode,
		GuestToken: "secret-guest-token",
	}); err != errSessionForbidden {
		t.Fatalf("LeaveGuest on federated session err = %v, want errSessionForbidden", err)
	}

	if _, _, err := hub.ValidateGuestTrackAccess(fedSess.ID, fedSess.JoinCode, fedSess.Queue[0]); err != errSessionForbidden {
		t.Fatalf("ValidateGuestTrackAccess on federated session err = %v, want errSessionForbidden", err)
	}

	if _, _, err := hub.GetGuestState(fedSess.ID, "guest-dev", fedSess.JoinCode, "secret-guest-token"); err != errSessionForbidden {
		t.Fatalf("GetGuestState (with deviceId+code) on federated session err = %v, want errSessionForbidden", err)
	}

	if _, _, err := hub.GetGuestState(fedSess.ID, "", "", "secret-guest-token"); err != errSessionForbidden {
		t.Fatalf("GetGuestState (token-only) on federated session err = %v, want errSessionForbidden", err)
	}
}

func TestSharedSessionTrackOwnersPrunedOnQueueRemoval(t *testing.T) {
	hub := NewSharedSessionHub()
	defer hub.Close()

	sess, _, err := hub.Create("alice", CreateSessionRequest{
		Name:        "Room",
		DeviceID:    "alice-dev",
		AllowOthers: boolPtr(true),
		Queue:       []string{"t1"},
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if _, _, err := hub.ExecuteCommand("alice", SessionCommandRequest{
		SessionID: sess.ID,
		DeviceID:  "alice-dev",
		Command:   "enqueue",
		TrackIDs:  []string{"t2", "t3"},
	}); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	hub.RecordTrackOwners(sess.ID, map[string]string{"t2": "bob", "t3": "carol"})

	checkOwners := func(step string, want map[string]string) {
		t.Helper()
		hub.mu.Lock()
		defer hub.mu.Unlock()
		got := hub.sessions[sess.ID].trackOwners
		if got == nil {
			t.Fatalf("%s: trackOwners became nil", step)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: trackOwners = %v, want %v", step, got, want)
		}
	}

	// removeAt removes t2 (index 1).
	idx1 := 1
	if _, _, err := hub.ExecuteCommand("alice", SessionCommandRequest{
		SessionID: sess.ID,
		DeviceID:  "alice-dev",
		Command:   "removeAt",
		Index:     &idx1,
	}); err != nil {
		t.Fatalf("removeAt: %v", err)
	}
	checkOwners("after removeAt", map[string]string{"t1": "alice", "t3": "carol"})

	// setShuffle with subset of existing queue prunes omitted track t3.
	if _, _, err := hub.ExecuteCommand("alice", SessionCommandRequest{
		SessionID: sess.ID,
		DeviceID:  "alice-dev",
		Command:   "setShuffle",
		Shuffle:   boolPtr(true),
		TrackIDs:  []string{"t1"},
	}); err != nil {
		t.Fatalf("setShuffle: %v", err)
	}
	checkOwners("after setShuffle", map[string]string{"t1": "alice"})

	// setQueue replaces queue with t4 (pruning t1).
	if _, _, err := hub.ExecuteCommand("alice", SessionCommandRequest{
		SessionID: sess.ID,
		DeviceID:  "alice-dev",
		Command:   "setQueue",
		TrackIDs:  []string{"t4"},
	}); err != nil {
		t.Fatalf("setQueue: %v", err)
	}
	hub.RecordTrackOwners(sess.ID, map[string]string{"t4": "alice"})
	checkOwners("after setQueue", map[string]string{"t4": "alice"})

	// clearQueue prunes all remaining owners while keeping map non-nil.
	if _, _, err := hub.ExecuteCommand("alice", SessionCommandRequest{
		SessionID: sess.ID,
		DeviceID:  "alice-dev",
		Command:   "clearQueue",
	}); err != nil {
		t.Fatalf("clearQueue: %v", err)
	}
	checkOwners("after clearQueue", map[string]string{})
}

func TestSharedSessionCreatePreservesContributorsAndNormalizesQueue(t *testing.T) {
	hub := NewSharedSessionHub()
	defer hub.Close()

	// Initial Create normalizes whitespace/empty track IDs.
	sess, _, err := hub.Create("alice", CreateSessionRequest{
		Name:        "Room",
		DeviceID:    "alice-dev",
		AllowOthers: boolPtr(true),
		Queue:       []string{" t1 ", "", "   ", "t2"},
	})
	if err != nil {
		t.Fatalf("Create initial: %v", err)
	}
	if !reflect.DeepEqual(sess.Queue, []string{"t1", "t2"}) {
		t.Fatalf("initial queue = %v, want [t1 t2]", sess.Queue)
	}

	// Bob joins and contributes t-bob.
	if _, _, err := hub.Join("bob", JoinSessionRequest{
		SessionID: sess.ID,
		DeviceID:  "bob-dev",
	}); err != nil {
		t.Fatalf("Join bob: %v", err)
	}
	if _, _, err := hub.ExecuteCommand("bob", SessionCommandRequest{
		SessionID: sess.ID,
		DeviceID:  "bob-dev",
		Command:   "enqueue",
		TrackIDs:  []string{"t-bob"},
	}); err != nil {
		t.Fatalf("enqueue t-bob: %v", err)
	}
	hub.RecordTrackOwners(sess.ID, map[string]string{"t-bob": "bob"})

	// Alice updates the existing session in place via Create: keeps t-bob, drops t2, adds t3, includes blanks.
	updated, _, err := hub.Create("alice", CreateSessionRequest{
		Name:     "Room",
		DeviceID: "alice-dev",
		Queue:    []string{"", " t1 ", "t-bob", "  ", " t3"},
	})
	if err != nil {
		t.Fatalf("Create update: %v", err)
	}
	if updated.ID != sess.ID {
		t.Fatalf("Create update created new session %q, want %q", updated.ID, sess.ID)
	}
	if !reflect.DeepEqual(updated.Queue, []string{"t1", "t-bob", "t3"}) {
		t.Fatalf("updated queue = %v, want [t1 t-bob t3]", updated.Queue)
	}

	hub.mu.Lock()
	gotOwners := hub.sessions[sess.ID].trackOwners
	hub.mu.Unlock()

	wantOwners := map[string]string{
		"t1":    "alice",
		"t-bob": "bob",
		"t3":    "alice",
	}
	if !reflect.DeepEqual(gotOwners, wantOwners) {
		t.Fatalf("trackOwners after Create update = %v, want %v", gotOwners, wantOwners)
	}
}
