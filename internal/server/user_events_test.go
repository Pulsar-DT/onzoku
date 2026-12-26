package server

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/pulsar-dt/onzoku/internal/subsonic"
)

func TestUserEventsHubFanOut(t *testing.T) {
	hub := NewUserEventsHub()
	defer hub.Close()

	_, ch1, unsub1 := hub.Subscribe("user-1", 0)
	defer unsub1()
	_, ch2, unsub2 := hub.Subscribe("user-1", 0)
	defer unsub2()

	if got := hub.SubscriberCount("user-1"); got != 2 {
		t.Fatalf("expected 2 subscribers, got %d", got)
	}

	ev1 := hub.Publish("user-1", UserEventStarChanged, map[string]any{"id": "t1", "starred": true})
	ev2 := hub.Publish("user-1", UserEventPlaylistUpdated, map[string]any{"playlistId": "pl-1"})

	if ev1.ID == 0 || ev2.ID <= ev1.ID {
		t.Fatalf("expected strictly monotonic IDs, got ev1=%d ev2=%d", ev1.ID, ev2.ID)
	}
	if ev1.Timestamp == 0 || ev2.Timestamp == 0 {
		t.Fatalf("expected non-zero timestamps")
	}

	for name, ch := range map[string]<-chan UserEvent{"sub1": ch1, "sub2": ch2} {
		got1 := <-ch
		got2 := <-ch
		if got1.ID != ev1.ID || got1.Type != UserEventStarChanged {
			t.Fatalf("%s: unexpected first event: %+v", name, got1)
		}
		if got2.ID != ev2.ID || got2.Type != UserEventPlaylistUpdated {
			t.Fatalf("%s: unexpected second event: %+v", name, got2)
		}
	}
}

func TestUserEventsHubPerUserIsolation(t *testing.T) {
	hub := NewUserEventsHub()
	defer hub.Close()

	_, chA, unsubA := hub.Subscribe("user-a", 0)
	defer unsubA()
	_, chB, unsubB := hub.Subscribe("user-b", 0)
	defer unsubB()

	evA := hub.Publish("user-a", UserEventPreferencesUpdated, map[string]any{"theme": "dark"})
	evB := hub.Publish("user-b", UserEventRatingChanged, map[string]any{"id": "t9", "rating": 5})

	select {
	case got := <-chA:
		if got.ID != evA.ID || got.Type != UserEventPreferencesUpdated {
			t.Fatalf("user-a received unexpected event: %+v", got)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for user-a event")
	}

	select {
	case got := <-chA:
		t.Fatalf("user-a leaked event from user-b: %+v", got)
	default:
	}

	select {
	case got := <-chB:
		if got.ID != evB.ID || got.Type != UserEventRatingChanged {
			t.Fatalf("user-b received unexpected event: %+v", got)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for user-b event")
	}

	// Replay must also remain isolated per user.
	replayB, _, unsubB2 := hub.Subscribe("user-b", 1)
	defer unsubB2()
	for _, ev := range replayB {
		if ev.UserID != "user-b" {
			t.Fatalf("user-b replay leaked event for %q: %+v", ev.UserID, ev)
		}
	}

	// Broadcast reaches all subscribed users.
	bc := hub.Broadcast(UserEventScanCompleted, map[string]any{"added": 3})
	for name, ch := range map[string]<-chan UserEvent{"user-a": chA, "user-b": chB} {
		select {
		case got := <-ch:
			if got.ID != bc.ID || got.Type != UserEventScanCompleted {
				t.Fatalf("%s: unexpected broadcast event: %+v", name, got)
			}
		case <-time.After(time.Second):
			t.Fatalf("%s: timed out waiting for broadcast event", name)
		}
	}
}

func TestUserEventsHubLastEventIDReplay(t *testing.T) {
	hub := NewUserEventsHubWithOptions(8, 3)
	defer hub.Close()

	e1 := hub.Publish("u1", UserEventStarChanged, map[string]any{"n": 1})
	e2 := hub.Publish("u1", UserEventRatingChanged, map[string]any{"n": 2})
	e3 := hub.Publish("u1", UserEventPlaylistUpdated, map[string]any{"n": 3})

	// Replay after e1 should return [e2, e3].
	replay, ch, unsub := hub.Subscribe("u1", e1.ID)
	defer unsub()
	if len(replay) != 2 || replay[0].ID != e2.ID || replay[1].ID != e3.ID {
		t.Fatalf("expected replay [e2, e3], got %+v", replay)
	}

	// Subsequent live publish arrives on ch without duplicating replay.
	e4 := hub.Publish("u1", UserEventPlaylistDeleted, map[string]any{"n": 4})
	got4 := <-ch
	if got4.ID != e4.ID {
		t.Fatalf("expected live e4 (%d), got %d", e4.ID, got4.ID)
	}

	// Ring buffer capacity is 3, so history now holds [e2, e3, e4]; e1 was evicted.
	// Replaying since e1 should return [e2, e3, e4].
	replay2, _, unsub2 := hub.Subscribe("u1", e1.ID)
	defer unsub2()
	if len(replay2) != 3 || replay2[0].ID != e2.ID || replay2[1].ID != e3.ID || replay2[2].ID != e4.ID {
		t.Fatalf("expected ring-bounded replay [e2, e3, e4], got %+v", replay2)
	}

	// Replaying with lastEventID == latest returns nothing.
	replay3, _, unsub3 := hub.Subscribe("u1", e4.ID)
	defer unsub3()
	if len(replay3) != 0 {
		t.Fatalf("expected empty replay at latest ID, got %+v", replay3)
	}
}

func TestUserEventsHubSlowClientNonBlocking(t *testing.T) {
	hub := NewUserEventsHubWithOptions(2, 16)
	defer hub.Close()

	_, slowCh, unsubSlow := hub.Subscribe("u1", 0)
	defer unsubSlow()
	_, fastCh, unsubFast := hub.Subscribe("u1", 0)
	defer unsubFast()

	const total = 50
	var lastID uint64
	for i := 0; i < total; i++ {
		ev := hub.Publish("u1", UserEventPlayQueueUpdated, map[string]any{"seq": i})
		lastID = ev.ID
		// Fast subscriber drains each event promptly while slow subscriber never reads.
		select {
		case got := <-fastCh:
			if got.ID != ev.ID {
				t.Fatalf("fast subscriber got ID %d, want %d", got.ID, ev.ID)
			}
		case <-time.After(time.Second):
			t.Fatalf("fast subscriber timed out on event %d", i)
		}
	}

	// Slow client must not have blocked Publish, and its bounded channel should
	// hold the 2 newest events (drop-oldest).
	var slowIDs []uint64
	for {
		select {
		case ev := <-slowCh:
			slowIDs = append(slowIDs, ev.ID)
		default:
			goto drained
		}
	}
drained:
	if len(slowIDs) != 2 {
		t.Fatalf("expected 2 buffered events for slow client, got %d (%v)", len(slowIDs), slowIDs)
	}
	if slowIDs[0] != lastID-1 || slowIDs[1] != lastID {
		t.Fatalf("expected drop-oldest to retain [%d, %d], got %v", lastID-1, lastID, slowIDs)
	}
}

func TestUserEventsHubCloseAndUnsubscribe(t *testing.T) {
	hub := NewUserEventsHub()

	_, ch1, unsub1 := hub.Subscribe("u1", 0)
	_, ch2, unsub2 := hub.Subscribe("u1", 0)
	defer unsub2()

	// Unsubscribe is idempotent and closes only ch1.
	unsub1()
	unsub1()
	if _, ok := <-ch1; ok {
		t.Fatal("expected ch1 to be closed after unsub1")
	}
	if got := hub.SubscriberCount("u1"); got != 1 {
		t.Fatalf("expected 1 subscriber remaining, got %d", got)
	}

	// Close is idempotent and closes remaining subscribers.
	hub.Close()
	hub.Close()
	if _, ok := <-ch2; ok {
		t.Fatal("expected ch2 to be closed after hub.Close()")
	}

	// Publish and Subscribe after Close are safe no-ops.
	if ev := hub.Publish("u1", UserEventStarChanged, nil); ev.ID != 0 {
		t.Fatalf("expected zero event after Close, got %+v", ev)
	}
	_, ch3, unsub3 := hub.Subscribe("u1", 0)
	unsub3()
	if _, ok := <-ch3; ok {
		t.Fatal("expected closed channel when subscribing to closed hub")
	}
}

type parsedSSEFrame struct {
	ID      uint64
	Event   string
	Data    string
	Comment string
}

func readSSEFrame(t *testing.T, r *bufio.Reader) parsedSSEFrame {
	t.Helper()
	var frame parsedSSEFrame
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			t.Fatalf("read SSE line: %v", err)
		}
		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			if frame.Event != "" || frame.Data != "" || frame.Comment != "" || frame.ID != 0 {
				return frame
			}
			continue
		}
		switch {
		case strings.HasPrefix(line, ":"):
			frame.Comment = strings.TrimSpace(strings.TrimPrefix(line, ":"))
		case strings.HasPrefix(line, "id:"):
			idStr := strings.TrimSpace(strings.TrimPrefix(line, "id:"))
			id, err := strconv.ParseUint(idStr, 10, 64)
			if err != nil {
				t.Fatalf("invalid SSE id %q: %v", idStr, err)
			}
			frame.ID = id
		case strings.HasPrefix(line, "event:"):
			frame.Event = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		case strings.HasPrefix(line, "data:"):
			frame.Data = strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		}
	}
}

func TestUserEventsSSEHTTPStreaming(t *testing.T) {
	srv := newTestServer(t)
	userAID, keyA, _ := seedLibraryUser(t, srv, "sseUserA", false)
	userBID, _, _ := seedLibraryUser(t, srv, "sseUserB", false)

	// Speed up keepalive for this test and restore afterwards.
	prevKeepalive := userEventsKeepaliveInterval
	userEventsKeepaliveInterval = 40 * time.Millisecond
	t.Cleanup(func() { userEventsKeepaliveInterval = prevKeepalive })

	mux := http.NewServeMux()
	mux.Handle("/rest/onzoku/events", srv.authenticated(subsonic.PermNone, srv.onzokuUserEventsHandler))
	ts := httptest.NewServer(mux)
	defer ts.Close()

	// 1. Method not allowed on POST.
	postResp, err := http.Post(ts.URL+"/rest/onzoku/events?"+testQS+"&apiKey="+keyA, "application/json", nil)
	if err != nil {
		t.Fatalf("POST request failed: %v", err)
	}
	_ = postResp.Body.Close()
	if postResp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405 on POST, got %d", postResp.StatusCode)
	}

	// 2. Open authenticated SSE stream for userA.
	ctx, cancel := context.WithCancel(context.Background())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+"/rest/onzoku/events?"+testQS+"&apiKey="+keyA, nil)
	if err != nil {
		t.Fatalf("new SSE request: %v", err)
	}
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatalf("SSE request failed: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Fatalf("expected Content-Type text/event-stream, got %q", ct)
	}
	if cc := resp.Header.Get("Cache-Control"); cc != "no-cache" {
		t.Fatalf("expected Cache-Control no-cache, got %q", cc)
	}
	if xab := resp.Header.Get("X-Accel-Buffering"); xab != "no" {
		t.Fatalf("expected X-Accel-Buffering no, got %q", xab)
	}

	reader := bufio.NewReader(resp.Body)

	// Expect initial ": connected" comment frame.
	initFrame := readSSEFrame(t, reader)
	if initFrame.Comment != "connected" {
		t.Fatalf("expected connected comment, got %+v", initFrame)
	}

	// Emit to userB (must not appear) and userA (must appear).
	srv.emitUserEvent(userBID, UserEventStarChanged, map[string]any{"id": "other"})
	srv.emitUserEvent(userAID, UserEventStarChanged, map[string]any{"id": "track-42", "starred": true})

	// Read frames until we see both the userA event and a keepalive comment.
	var firstEventID uint64
	var sawKeepalive bool
	deadline := time.Now().Add(2 * time.Second)
	for (firstEventID == 0 || !sawKeepalive) && time.Now().Before(deadline) {
		f := readSSEFrame(t, reader)
		if f.Comment == "keepalive" {
			sawKeepalive = true
			continue
		}
		if f.Event == UserEventStarChanged {
			var ev UserEvent
			if err := json.Unmarshal([]byte(f.Data), &ev); err != nil {
				t.Fatalf("unmarshal SSE data %q: %v", f.Data, err)
			}
			if ev.ID != f.ID || ev.Type != UserEventStarChanged {
				t.Fatalf("mismatched SSE event: frame=%+v parsed=%+v", f, ev)
			}
			payloadMap, _ := ev.Payload.(map[string]any)
			if payloadMap["id"] != "track-42" {
				t.Fatalf("unexpected payload (possible cross-user leak): %+v", ev.Payload)
			}
			firstEventID = f.ID
		}
	}
	if firstEventID == 0 {
		t.Fatal("did not receive star.changed SSE event for userA")
	}
	if !sawKeepalive {
		t.Fatal("did not receive : keepalive comment")
	}

	// Cancel client context and verify clean disconnect unsubscribes.
	cancel()
	_ = resp.Body.Close()

	waitUntil := time.Now().Add(2 * time.Second)
	for srv.userEvents().SubscriberCount(userAID) != 0 && time.Now().Before(waitUntil) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := srv.userEvents().SubscriberCount(userAID); got != 0 {
		t.Fatalf("expected 0 subscribers after client disconnect, got %d", got)
	}

	// 3. Emit while disconnected, then reconnect with Last-Event-ID and verify replay.
	srv.emitUserEvent(userAID, UserEventPlaylistUpdated, map[string]any{"playlistId": "pl-99"})

	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	req2, err := http.NewRequestWithContext(ctx2, http.MethodGet, ts.URL+"/rest/onzoku/events?"+testQS+"&apiKey="+keyA, nil)
	if err != nil {
		t.Fatalf("new reconnect request: %v", err)
	}
	req2.Header.Set("Last-Event-ID", strconv.FormatUint(firstEventID, 10))
	resp2, err := ts.Client().Do(req2)
	if err != nil {
		t.Fatalf("SSE reconnect failed: %v", err)
	}
	defer func() { _ = resp2.Body.Close() }()

	reader2 := bufio.NewReader(resp2.Body)
	if f := readSSEFrame(t, reader2); f.Comment != "connected" {
		t.Fatalf("expected connected comment on reconnect, got %+v", f)
	}
	replayed := readSSEFrame(t, reader2)
	if replayed.Event != UserEventPlaylistUpdated || replayed.ID <= firstEventID {
		t.Fatalf("expected replayed playlist.updated with ID > %d, got %+v", firstEventID, replayed)
	}
}
