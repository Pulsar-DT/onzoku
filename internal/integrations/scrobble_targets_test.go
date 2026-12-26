package integrations

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pulsar-dt/onzoku/internal/db"
)

func TestValidateScrobbleTargetURL(t *testing.T) {
	validCases := []struct {
		in   string
		want string
	}{
		{"https://api.listenbrainz.org/", "https://api.listenbrainz.org"},
		{"https://maloja.example.com/apis/listenbrainz/", "https://maloja.example.com/apis/listenbrainz"},
		{"https://koito.example.com/apis/listenbrainz", "https://koito.example.com/apis/listenbrainz"},
		{"http://scrobble.example.org:8080/lb/", "http://scrobble.example.org:8080/lb"},
	}
	for _, tc := range validCases {
		got, err := ValidateScrobbleTargetURL(tc.in, false)
		if err != nil {
			t.Errorf("ValidateScrobbleTargetURL(%q, false) unexpected err: %v", tc.in, err)
			continue
		}
		if got != tc.want {
			t.Errorf("ValidateScrobbleTargetURL(%q, false) = %q, want %q", tc.in, got, tc.want)
		}
	}

	blockedCases := []string{
		"",
		"ftp://api.listenbrainz.org",
		"javascript:alert(1)",
		"https://user:pass@api.listenbrainz.org",
		"https://api.listenbrainz.org/1?foo=bar",
		"https://api.listenbrainz.org/#frag",
		"http://localhost:42010/apis/listenbrainz",
		"http://maloja.localhost/apis/listenbrainz",
		"http://maloja.local/apis/listenbrainz",
		"http://maloja.internal/apis/listenbrainz",
		"http://127.0.0.1:42010/apis/listenbrainz",
		"http://[::1]:42010/apis/listenbrainz",
		"http://10.0.0.5:42010/apis/listenbrainz",
		"http://192.168.1.50:42010/apis/listenbrainz",
		"http://172.16.0.10:42010/apis/listenbrainz",
		"http://169.254.169.254/latest/meta-data",
		"http://100.64.0.1/apis/listenbrainz",
	}
	for _, raw := range blockedCases {
		if _, err := ValidateScrobbleTargetURL(raw, false); err == nil {
			t.Errorf("ValidateScrobbleTargetURL(%q, false) succeeded, want error", raw)
		}
	}

	// Private URLs should be allowed when allowPrivate=true.
	if got, err := ValidateScrobbleTargetURL("http://127.0.0.1:42010/apis/listenbrainz/", true); err != nil || got != "http://127.0.0.1:42010/apis/listenbrainz" {
		t.Fatalf("ValidateScrobbleTargetURL with allowPrivate=true = (%q, %v)", got, err)
	}
}

func TestScrobbleTargetHTTPClientSSRFEnforcement(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"valid": true, "user_name": "alice"})
	}))
	defer srv.Close()

	client := NewScrobbleTargetHTTPClient(5*time.Second, false)
	if tr, ok := client.Transport.(*http.Transport); !ok || tr.Proxy != nil {
		t.Fatalf("expected SSRF-hardened client to disable Proxy, got %#v", client.Transport)
	}
	if _, err := client.Get(srv.URL + "/1/validate-token"); err == nil {
		t.Fatal("expected SSRF-hardened client to block loopback httptest server")
	}

	// TestScrobbleTarget must also block loopback when allowPrivate=false.
	if _, err := TestScrobbleTarget(context.Background(), srv.URL, "secret-token", false); !errors.Is(err, ErrScrobbleTargetSSRFBlocked) {
		t.Fatalf("TestScrobbleTarget loopback err = %v, want ErrScrobbleTargetSSRFBlocked", err)
	}

	// With allowPrivate=true, TestScrobbleTarget succeeds against loopback.
	res, err := TestScrobbleTarget(context.Background(), srv.URL, "Token secret-token", true)
	if err != nil {
		t.Fatalf("TestScrobbleTarget(allowPrivate=true) err = %v", err)
	}
	if res.Username != "alice" {
		t.Fatalf("TestScrobbleTarget username = %q, want alice", res.Username)
	}
}

func TestScrobbleTargetTokenEncryptionRoundTrip(t *testing.T) {
	plain := "my-maloja-api-token-12345"
	enc, err := EncryptScrobbleToken("Token " + plain)
	if err != nil {
		t.Fatalf("EncryptScrobbleToken: %v", err)
	}
	if !strings.HasPrefix(enc, scrobbleTokenEncPrefix) {
		t.Fatalf("expected prefix %q, got %q", scrobbleTokenEncPrefix, enc)
	}
	if strings.Contains(enc, plain) {
		t.Fatal("encrypted token must not contain plaintext")
	}
	dec, err := DecryptScrobbleToken(enc)
	if err != nil {
		t.Fatalf("DecryptScrobbleToken: %v", err)
	}
	if dec != plain {
		t.Fatalf("DecryptScrobbleToken = %q, want %q", dec, plain)
	}
	if _, err := EncryptScrobbleToken("   "); err == nil {
		t.Fatal("expected empty token error")
	}
	if _, err := DecryptScrobbleToken("enc:v1:not-valid-base64!!!"); err == nil {
		t.Fatal("expected corrupt token error")
	}
}

func TestVerifyTargetTokenAllowsEmptyUsername(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Token maloja-key" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		// Some Maloja/Koito instances return {"valid": true} without user_name.
		_ = json.NewEncoder(w).Encode(map[string]any{"valid": true})
	}))
	defer srv.Close()

	res, err := TestScrobbleTarget(context.Background(), srv.URL, "maloja-key", true)
	if err != nil {
		t.Fatalf("TestScrobbleTarget without user_name failed: %v", err)
	}
	if res.Username != "" {
		t.Fatalf("username = %q, want empty", res.Username)
	}
}

func TestOutboxWorkerMultiTargetFanOutAndIndependentRetry(t *testing.T) {
	var (
		mu             sync.Mutex
		legacyPayloads []map[string]any
		malojaPayloads []map[string]any
		koitoPayloads  []map[string]any
		koitoAttempts  atomic.Int32
		disabledHits   atomic.Int32
	)

	legacySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		legacyPayloads = append(legacyPayloads, body)
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "ok"})
	}))
	defer legacySrv.Close()

	// Target A (Maloja): mounted under subpath /apis/listenbrainz, does not support feedback (404).
	malojaSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Token maloja-secret" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.URL.Path == "/apis/listenbrainz/1/feedback/recording-feedback" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.URL.Path != "/apis/listenbrainz/1/submit-listens" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		malojaPayloads = append(malojaPayloads, body)
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "ok"})
	}))
	defer malojaSrv.Close()

	// Target B (Koito): fails first submit-listens with 503, succeeds on retry.
	koitoSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Token koito-secret" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.URL.Path == "/1/submit-listens" {
			if koitoAttempts.Add(1) == 1 {
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte("temporarily unavailable"))
				return
			}
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		koitoPayloads = append(koitoPayloads, body)
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "ok"})
	}))
	defer koitoSrv.Close()

	disabledSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		disabledHits.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "ok"})
	}))
	defer disabledSrv.Close()

	s := openIntegrationsTestStore(t)
	ctx := context.Background()
	targetsRepo, err := db.NewScrobbleTargetsRepo(s.DB())
	if err != nil {
		t.Fatal(err)
	}

	if err := s.Integrations.SetListenBrainzLink(ctx, &db.ListenBrainzLink{UserID: "u1", Token: "legacy-tok", Username: "alice"}); err != nil {
		t.Fatal(err)
	}
	encMaloja, err := EncryptScrobbleToken("maloja-secret")
	if err != nil {
		t.Fatal(err)
	}
	encKoito, err := EncryptScrobbleToken("koito-secret")
	if err != nil {
		t.Fatal(err)
	}
	encDisabled, err := EncryptScrobbleToken("disabled-secret")
	if err != nil {
		t.Fatal(err)
	}

	if err := targetsRepo.Create(ctx, &db.ScrobbleTarget{
		ID: "st-maloja", UserID: "u1", Name: "Maloja", BaseURL: malojaSrv.URL + "/apis/listenbrainz",
		Token: encMaloja, Enabled: true, ScrobbleEnabled: true, NowPlayingEnabled: true, LoveEnabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := targetsRepo.Create(ctx, &db.ScrobbleTarget{
		ID: "st-koito", UserID: "u1", Name: "Koito", BaseURL: koitoSrv.URL,
		Token: encKoito, Enabled: true, ScrobbleEnabled: true, NowPlayingEnabled: false, LoveEnabled: false,
	}); err != nil {
		t.Fatal(err)
	}
	if err := targetsRepo.Create(ctx, &db.ScrobbleTarget{
		ID: "st-disabled", UserID: "u1", Name: "Disabled", BaseURL: disabledSrv.URL,
		Token: encDisabled, Enabled: false, ScrobbleEnabled: true, NowPlayingEnabled: true, LoveEnabled: true,
	}); err != nil {
		t.Fatal(err)
	}

	if err := s.Scanner.UpsertArtist(ctx, "ar1", "Artist", "Artist"); err != nil {
		t.Fatal(err)
	}
	if err := s.Scanner.CreateAlbum(ctx, "al1", 1, "Album", "Album"); err != nil {
		t.Fatal(err)
	}
	if err := s.Scanner.UpsertTrack(ctx, &db.TrackModel{
		ID: "t1", FolderID: "/music", Path: "/music/t1.flac", Title: "Song", Artist: "Artist", Album: "Album",
		MusicBrainzRecordingID: "mb-rec-1", Lyrics: []byte("[]"),
	}); err != nil {
		t.Fatal(err)
	}

	baseNow := time.Now().UTC()
	if err := s.Integrations.EnqueueOutbox(ctx, []db.OutboxRow{
		{UserID: "u1", TrackID: "t1", Service: db.OutboxServiceListenBrainz, Kind: db.OutboxKindNowPlaying, EventTime: baseNow},
		{UserID: "u1", TrackID: "t1", Service: db.OutboxServiceListenBrainz, Kind: db.OutboxKindScrobble, EventTime: baseNow},
		{UserID: "u1", TrackID: "t1", Service: db.OutboxServiceListenBrainz, Kind: db.OutboxKindLove, EventTime: baseNow},
	}); err != nil {
		t.Fatal(err)
	}

	lb := NewListenBrainzClient(legacySrv.URL)
	w := NewOutboxWorker(s.Integrations, lb, func(ctx context.Context, userID, trackID string) (TrackMeta, bool, error) {
		return TrackMeta{
			Track: "Song", Artist: "Artist", Album: "Album", Duration: 180, RecordingMBID: "mb-rec-1",
		}, true, nil
	}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	w.SetScrobbleTargets(targetsRepo)
	w.SetAllowPrivateTargets(true)

	// Tick 1: Legacy LB succeeds (3 payloads), Maloja succeeds on nowplaying+scrobble and gracefully skips 404 feedback,
	// Koito fails scrobble (503) and enqueues independent retry row lbt:st-koito.
	w.tickOnceAt(ctx, baseNow.Add(time.Second))

	mu.Lock()
	if len(legacyPayloads) != 3 {
		t.Fatalf("after tick 1 legacyPayloads = %d, want 3", len(legacyPayloads))
	}
	if len(malojaPayloads) != 2 {
		t.Fatalf("after tick 1 malojaPayloads = %d, want 2 (nowplaying + scrobble)", len(malojaPayloads))
	}
	if len(koitoPayloads) != 0 {
		t.Fatalf("after tick 1 koitoPayloads = %d, want 0 (503 on first try)", len(koitoPayloads))
	}
	mu.Unlock()
	if disabledHits.Load() != 0 {
		t.Fatalf("disabled target received %d requests, want 0", disabledHits.Load())
	}

	// Verify only Koito's retry row remains in outbox.
	pending, err := s.Integrations.ClaimOutbox(ctx, baseNow.Add(2*time.Hour), 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 1 || pending[0].Service != db.OutboxServiceForTarget("st-koito") {
		t.Fatalf("pending after tick 1 = %+v, want 1 row for lbt:st-koito", pending)
	}

	// Tick 2 (after backoff): Koito retries and succeeds; Legacy LB and Maloja receive ZERO duplicate requests.
	w.tickOnceAt(ctx, baseNow.Add(OutboxBackoff[0]+2*time.Second))

	mu.Lock()
	if len(legacyPayloads) != 3 {
		t.Fatalf("after tick 2 legacyPayloads = %d, want 3 (no duplicates)", len(legacyPayloads))
	}
	if len(malojaPayloads) != 2 {
		t.Fatalf("after tick 2 malojaPayloads = %d, want 2 (no duplicates)", len(malojaPayloads))
	}
	if len(koitoPayloads) != 1 || koitoPayloads[0]["listen_type"] != "single" {
		t.Fatalf("after tick 2 koitoPayloads = %+v, want 1 single scrobble", koitoPayloads)
	}
	mu.Unlock()

	left, err := s.Integrations.ClaimOutbox(ctx, baseNow.Add(24*time.Hour), 10)
	if err != nil || len(left) != 0 {
		t.Fatalf("remaining outbox = %d, err=%v", len(left), err)
	}
}

func TestOutboxWorkerCustomTargetsWithoutLegacyLink(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "ok"})
	}))
	defer srv.Close()

	s := openIntegrationsTestStore(t)
	ctx := context.Background()
	targetsRepo, err := db.NewScrobbleTargetsRepo(s.DB())
	if err != nil {
		t.Fatal(err)
	}
	enc, err := EncryptScrobbleToken("only-custom-tok")
	if err != nil {
		t.Fatal(err)
	}
	if err := targetsRepo.Create(ctx, &db.ScrobbleTarget{
		ID: "st-only", UserID: "u1", Name: "Self-Hosted LB", BaseURL: srv.URL,
		Token: enc, Enabled: true, ScrobbleEnabled: true, NowPlayingEnabled: true, LoveEnabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.Scanner.UpsertArtist(ctx, "ar1", "Artist", "Artist"); err != nil {
		t.Fatal(err)
	}
	if err := s.Scanner.CreateAlbum(ctx, "al1", 1, "Album", "Album"); err != nil {
		t.Fatal(err)
	}
	if err := s.Scanner.UpsertTrack(ctx, &db.TrackModel{
		ID: "t1", FolderID: "/music", Path: "/music/t1.flac", Title: "Song", Artist: "Artist", Album: "Album", Lyrics: []byte("[]"),
	}); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC()
	if err := s.Integrations.EnqueueOutbox(ctx, []db.OutboxRow{
		{UserID: "u1", TrackID: "t1", Service: db.OutboxServiceListenBrainz, Kind: db.OutboxKindScrobble, EventTime: now},
	}); err != nil {
		t.Fatal(err)
	}

	w := NewOutboxWorker(s.Integrations, NewListenBrainzClient(srv.URL), func(ctx context.Context, userID, trackID string) (TrackMeta, bool, error) {
		return TrackMeta{Track: "Song", Artist: "Artist", Album: "Album", Duration: 120}, true, nil
	}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	w.SetScrobbleTargets(targetsRepo)
	w.SetAllowPrivateTargets(true)

	w.tickOnceAt(ctx, now.Add(time.Second))
	if hits.Load() != 1 {
		t.Fatalf("custom target hits = %d, want 1", hits.Load())
	}
	left, err := s.Integrations.ClaimOutbox(ctx, now.Add(time.Hour), 10)
	if err != nil || len(left) != 0 {
		t.Fatalf("remaining outbox = %d, err=%v", len(left), err)
	}
}
