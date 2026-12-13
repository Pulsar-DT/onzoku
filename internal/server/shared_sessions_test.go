package server

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/rapidfuge/onzoku/internal/subsonic"
)

func boolPtr(v bool) *bool       { return &v }
func intPtr(v int) *int          { return &v }
func int64Ptr(v int64) *int64    { return &v }
func float64Ptr(v float64) *float64 { return &v }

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
	defer resp.Body.Close()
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
	defer sseResp.Body.Close()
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
