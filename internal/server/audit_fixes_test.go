package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pulsar-dt/onzoku/internal/db"
	"github.com/pulsar-dt/onzoku/internal/subsonic"
	"github.com/pulsar-dt/onzoku/internal/types"
)

func TestGuestAuthTokenRequiredNoHijackAndRateLimit(t *testing.T) {
	s := newTestServer(t)

	router := s.Router()
	allow := true
	sess, _, err := s.sharedSessions.Create("admin", CreateSessionRequest{
		DeviceID:    "host-1",
		DeviceName:  "Host",
		AllowOthers: &allow,
		GuestAccess: GuestAccessControl,
		Queue:       []string{"t1"},
	})
	if err != nil {
		t.Fatalf("Create session: %v", err)
	}

	doJSON := func(method, path string, body any, remoteAddr string) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(body)
		req := httptest.NewRequest(method, path, bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		if remoteAddr != "" {
			req.RemoteAddr = remoteAddr
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}

	// Join as guest-1 -> receives guestToken.
	rec := doJSON(http.MethodPost, "/rest/onzoku/sessions/guest/join", map[string]any{
		"code":       sess.JoinCode,
		"deviceId":   "guest-1",
		"deviceName": "Guest One",
	}, "198.51.100.10:1234")
	if rec.Code != http.StatusOK {
		t.Fatalf("initial guest join status=%d body=%s", rec.Code, rec.Body.String())
	}
	var joinRes struct {
		GuestToken string `json:"guestToken"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &joinRes)
	if joinRes.GuestToken == "" {
		t.Fatal("expected non-empty guestToken")
	}

	// Empty guestToken must be rejected on command.
	rec = doJSON(http.MethodPost, "/rest/onzoku/sessions/guest/command", map[string]any{
		"sessionId": sess.ID,
		"deviceId":  "guest-1",
		"code":      sess.JoinCode,
		"command":   "play",
	}, "198.51.100.10:1234")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("empty guestToken command status=%d, want 403", rec.Code)
	}

	// Hijack attempt: re-joining existing guest deviceID without matching guestToken must be rejected.
	rec = doJSON(http.MethodPost, "/rest/onzoku/sessions/guest/join", map[string]any{
		"code":       sess.JoinCode,
		"deviceId":   "guest-1",
		"deviceName": "Attacker",
	}, "198.51.100.11:1234")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("hijack join without token status=%d, want 403", rec.Code)
	}

	// Re-joining existing guest deviceID WITH matching guestToken succeeds.
	rec = doJSON(http.MethodPost, "/rest/onzoku/sessions/guest/join", map[string]any{
		"code":       sess.JoinCode,
		"deviceId":   "guest-1",
		"deviceName": "Guest One Updated",
		"guestToken": joinRes.GuestToken,
	}, "198.51.100.10:1234")
	if rec.Code != http.StatusOK {
		t.Fatalf("rejoin with valid token status=%d body=%s", rec.Code, rec.Body.String())
	}

	// Brute-force wrong codes from one IP triggers 429 Too Many Requests.
	attackerIP := "203.0.113.55:9999"
	for i := 0; i < guestAuthMaxFailures; i++ {
		r := doJSON(http.MethodPost, "/rest/onzoku/sessions/guest/join", map[string]any{
			"code":     "ZZZZZZ",
			"deviceId": "brute",
		}, attackerIP)
		if r.Code != http.StatusNotFound {
			t.Fatalf("attempt %d status=%d, want 404", i, r.Code)
		}
	}
	blocked := doJSON(http.MethodPost, "/rest/onzoku/sessions/guest/join", map[string]any{
		"code":     sess.JoinCode,
		"deviceId": "brute",
	}, attackerIP)
	if blocked.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 after %d failures, got %d", guestAuthMaxFailures, blocked.Code)
	}
}

func TestUserMaxBitRateEnforced(t *testing.T) {
	s := newTestServer(t)

	track := &db.TrackModel{
		ID:      "tr-hi",
		Suffix:  "mp3",
		BitRate: 320,
	}
	user := &types.User{
		ID:         "u-cap",
		Username:   "capped",
		MaxBitRate: 128,
	}

	// 1. resolveDecision clamps client.MaxBitRate to user.MaxBitRate even when client requests 320 or 0.
	req := httptest.NewRequest(http.MethodGet, "/rest/stream.view?id=tr-hi&maxBitRate=320", nil)
	_ = req.ParseForm()
	dec, sErr := s.resolveDecision(context.Background(), user, req, track)
	if sErr != nil {
		t.Fatalf("resolveDecision err: %+v", sErr)
	}
	if dec.Raw || dec.Profile == nil || dec.Profile.BitRate > 128 {
		t.Fatalf("expected transcode <= 128 kbps, got raw=%v profile=%+v", dec.Raw, dec.Profile)
	}

	// 2. decideTranscode with ClientInfo enforces user.MaxBitRate on CanDirectPlay.
	req2 := httptest.NewRequest(http.MethodPost, "/rest/getTranscodeDecision.view?mediaId=tr-hi&mediaType=song", nil)
	_ = req2.ParseForm()
	req2 = req2.WithContext(subsonic.NewContext(req2.Context(), user, nil))
	info := &types.ClientInfo{
		MaxAudioBitrate:            1_000_000,
		MaxTranscodingAudioBitrate: 320_000,
		DirectPlayProfiles: []types.DirectPlayProfile{
			{Protocols: []string{"http"}, Containers: []string{"mp3"}, AudioCodecs: []string{"mp3"}},
		},
	}
	td := s.decideTranscode(req2, track, info)
	if td.CanDirectPlay {
		t.Fatalf("expected CanDirectPlay=false when track 320 kbps > user.MaxBitRate 128 kbps")
	}
}

func TestQueueManagerCopyAndPlayQueueIndexRemap(t *testing.T) {
	qm := NewQueueManager()
	if err := qm.Save("u1", &types.PlayQueue{
		Current: "t2",
		Entry:   []types.Child{{ID: "t1"}, {ID: "t2"}},
	}); err != nil {
		t.Fatalf("Save: %v", err)
	}

	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			q, ok, err := qm.Get("u1")
			if err != nil || !ok {
				return
			}
			q.CurrentIndex = 1
		}()
	}
	wg.Wait()

	q, ok, err := qm.Get("u1")
	if err != nil || !ok || q.CurrentIndex != 0 {
		t.Fatalf("expected stored CurrentIndex=0 to remain unmutated, got ok=%v idx=%d err=%v", ok, q.CurrentIndex, err)
	}
}

func TestSmartPlaylistUpdateAndDeleteHandlers(t *testing.T) {
	s := newTestServer(t)

	ctx := context.Background()
	adminUser, err := s.store.Users.GetUserByUsername(ctx, "admin")
	if err != nil || adminUser == nil {
		t.Fatalf("get admin: %v", err)
	}
	sp := &db.SmartPlaylistModel{
		ID:        "sp-test-1",
		UserID:    adminUser.ID,
		Name:      "Favorites",
		RulesJSON: `{"all":[]}`,
		Public:    true,
		CreatedAt: time.Now(),
		UpdatedAt: time.Now(),
	}
	if err := s.store.SmartPlaylists.Create(ctx, sp); err != nil {
		t.Fatalf("create smart playlist: %v", err)
	}

	router := s.Router()
	auth := "u=admin&p=password&v=1.16.1&c=test&f=json"

	// updatePlaylist on sp- must return explicit Subsonic error, not 200 OK.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/rest/updatePlaylist.view?"+auth+"&playlistId="+db.SmartPlaylistIDPrefix+sp.ID+"&name=Renamed", nil)
	router.ServeHTTP(rec, req)
	if !strings.Contains(rec.Body.String(), `"status":"failed"`) {
		t.Fatalf("expected Subsonic failed status for updatePlaylist on smart playlist, got: %s", rec.Body.String())
	}

	// deletePlaylist on sp- by owner deletes it.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/rest/deletePlaylist.view?"+auth+"&id="+db.SmartPlaylistIDPrefix+sp.ID, nil)
	router.ServeHTTP(rec, req)
	if !strings.Contains(rec.Body.String(), `"status":"ok"`) {
		t.Fatalf("expected ok status for deletePlaylist on smart playlist, got: %s", rec.Body.String())
	}
	got, _ := s.store.SmartPlaylists.Get(ctx, sp.ID)
	if got != nil {
		t.Fatalf("expected smart playlist to be deleted, still found: %+v", got)
	}
}

func TestSharePageOpenInKikiteLink(t *testing.T) {
	s := newTestServer(t)

	ctx := context.Background()
	adminUser, _ := s.store.Users.GetUserByUsername(ctx, "admin")
	shareID := "sh-kikite-1"
	if err := s.store.Interactions.CreateShare(ctx, adminUser.ID, shareID, "Roadtrip", "", nil, nil); err != nil {
		t.Fatalf("CreateShare: %v", err)
	}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/share/"+url.PathEscape(shareID), nil)
	s.Router().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("share page status=%d body=%s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, `href="kikite://share/sh-kikite-1"`) {
		t.Fatalf("expected kikite://share link in share page HTML, got:\n%s", body)
	}
	if strings.Contains(body, "ZgotmplZ") {
		t.Fatalf("found ZgotmplZ sanitization error in share page HTML:\n%s", body)
	}
}
