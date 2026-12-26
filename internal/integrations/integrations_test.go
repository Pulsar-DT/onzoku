package integrations

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pulsar-dt/onzoku/internal/db"
	"github.com/pulsar-dt/onzoku/internal/db/sqlite"
)

func openIntegrationsTestStore(t *testing.T) *db.Store {
	t.Helper()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	raw, err := sqlite.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	if err := sqlite.Apply(raw, log); err != nil {
		_ = raw.Close()
		t.Fatalf("sqlite.Apply: %v", err)
	}
	store, err := db.NewStore(raw)
	if err != nil {
		_ = raw.Close()
		t.Fatalf("db.NewStore: %v", err)
	}
	t.Cleanup(func() { _ = raw.Close() })
	ctx := context.Background()
	if err := store.Users.CreateUser(ctx, &db.UserModel{ID: "u1", UserName: "alice", Password: "x"}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Scanner.UpsertLibrary(ctx, "Music", "/music"); err != nil {
		t.Fatal(err)
	}
	if err := store.Scanner.UpsertFolder(ctx, "/music", 1, "/music", "Music"); err != nil {
		t.Fatal(err)
	}
	return store
}

func TestMusicBrainzLookupAndWikipediaBio(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/ws/2/artist/" && strings.Contains(r.URL.RawQuery, "Radiohead"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"artists": []map[string]any{{"id": "mbid-rh", "name": "Radiohead", "score": 100}},
			})
		case r.URL.Path == "/ws/2/artist/mbid-rh":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":             "mbid-rh",
				"name":           "Radiohead",
				"disambiguation": "UK rock band",
				"relations": []map[string]any{
					{"type": "wikipedia", "url": map[string]any{"resource": "https://en.wikipedia.org/wiki/Radiohead"}},
				},
			})
		case r.URL.Path == "/wiki/page/summary/Radiohead":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"extract":       "Radiohead are an English rock band.",
				"originalimage": map[string]any{"source": "https://img.local/rh.jpg"},
			})
		case r.URL.Path == "/ws/2/release/mbid-okc":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":            "mbid-okc",
				"title":         "OK Computer",
				"annotation":    "1997 studio album",
				"release-group": map[string]any{"id": "rg-okc"},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	mb := NewMusicBrainzClient(srv.URL + "/ws/2")
	mb.WikipediaBase = srv.URL + "/wiki"

	ar, err := mb.LookupArtist(context.Background(), "Radiohead", "")
	if err != nil {
		t.Fatalf("LookupArtist: %v", err)
	}
	if ar.MBID != "mbid-rh" || ar.Bio != "Radiohead are an English rock band." || ar.ImageURL != "https://img.local/rh.jpg" {
		t.Fatalf("unexpected artist: %+v", ar)
	}

	rel, err := mb.LookupRelease(context.Background(), "Radiohead", "OK Computer", "mbid-okc", "")
	if err != nil {
		t.Fatalf("LookupRelease: %v", err)
	}
	if rel.ReleaseMBID != "mbid-okc" || rel.ReleaseGroupMBID != "rg-okc" || rel.Notes != "1997 studio album" {
		t.Fatalf("unexpected release: %+v", rel)
	}
}

func TestListenBrainzClientAndOutbox(t *testing.T) {
	var mu sync.Mutex
	var paths []string
	var payloads []map[string]any

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.Path)
		mu.Unlock()
		switch r.URL.Path {
		case "/1/validate-token":
			if r.Header.Get("Authorization") == "Token tok-1" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"code":      200,
					"message":   "Token valid.",
					"valid":     true,
					"user_name": "alice_lb",
				})
			} else {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"code":    200,
					"message": "Token invalid.",
					"valid":   false,
				})
			}
		case "/1/submit-listens":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if _, ok := body["payload"]; !ok {
				w.WriteHeader(http.StatusBadRequest)
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 400, "error": "Invalid JSON document submitted."})
				return
			}
			mu.Lock()
			payloads = append(payloads, body)
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
		case "/1/feedback/recording-feedback":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			payloads = append(payloads, body)
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
		case "/1/popularity/top-recordings-for-artist/mb-ar":
			_ = json.NewEncoder(w).Encode([]LBTopRecording{
				{RecordingMBID: "mb-rec-1", RecordingName: "Track One", TotalListenCount: 500},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	lb := NewListenBrainzClient(srv.URL)
	user, err := lb.VerifyToken(context.Background(), "Token tok-1")
	if err != nil || user != "alice_lb" {
		t.Fatalf("VerifyToken = %q, %v", user, err)
	}
	if _, err := lb.VerifyToken(context.Background(), "bad-tok"); err == nil {
		t.Fatal("expected invalid token error")
	}
	if _, err := lb.VerifyToken(context.Background(), "   "); err == nil {
		t.Fatal("expected empty token error")
	}

	top, err := lb.TopRecordingsForArtist(context.Background(), "mb-ar")
	if err != nil || len(top) != 1 || top[0].RecordingMBID != "mb-rec-1" {
		t.Fatalf("TopRecordingsForArtist = %+v, %v", top, err)
	}

	s := openIntegrationsTestStore(t)
	ctx := context.Background()
	if err := s.Integrations.SetListenBrainzLink(ctx, &db.ListenBrainzLink{UserID: "u1", Token: "tok-1", Username: "alice_lb"}); err != nil {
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
		MusicBrainzRecordingID: "mb-rec-1", ISRCJSON: db.JSONSlice[string]{"US123"}, Lyrics: []byte("[]"),
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.Integrations.EnqueueOutbox(ctx, []db.OutboxRow{
		{UserID: "u1", TrackID: "t1", Service: db.OutboxServiceListenBrainz, Kind: db.OutboxKindNowPlaying, EventTime: time.Now()},
		{UserID: "u1", TrackID: "t1", Service: db.OutboxServiceListenBrainz, Kind: db.OutboxKindScrobble, EventTime: time.Now()},
		{UserID: "u1", TrackID: "t1", Service: db.OutboxServiceListenBrainz, Kind: db.OutboxKindLove, EventTime: time.Now()},
	}); err != nil {
		t.Fatal(err)
	}

	w := NewOutboxWorker(s.Integrations, lb, func(ctx context.Context, userID, trackID string) (TrackMeta, bool, error) {
		return TrackMeta{
			Track: "Song", Artist: "Artist", Album: "Album", Duration: 180,
			RecordingMBID: "mb-rec-1", ISRC: "US123",
		}, true, nil
	}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	w.tickOnceAt(ctx, time.Now().Add(time.Second))

	left, err := s.Integrations.ClaimOutbox(ctx, time.Now().Add(time.Hour), 10)
	if err != nil || len(left) != 0 {
		t.Fatalf("remaining outbox = %d, err=%v", len(left), err)
	}
	if len(payloads) != 3 {
		t.Fatalf("payloads = %d, want 3 (nowplaying, scrobble, feedback)", len(payloads))
	}
	if payloads[0]["listen_type"] != "playing_now" {
		t.Fatalf("first listen_type = %v, want playing_now", payloads[0]["listen_type"])
	}
	if payloads[2]["listen_type"] != "single" {
		t.Fatalf("third listen_type = %v, want single", payloads[2]["listen_type"])
	}
	if err := lb.SubmitListens(ctx, "tok-1", []Listen{
		{Artist: "A", Track: "1", ListenedAt: 100},
		{Artist: "A", Track: "2", ListenedAt: 200},
	}); err != nil {
		t.Fatalf("batch SubmitListens err = %v", err)
	}
	if payloads[3]["listen_type"] != "import" {
		t.Fatalf("batch listen_type = %v, want import", payloads[3]["listen_type"])
	}
}

func TestListenBrainzSyncAndEnrichmentEngines(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/1/feedback/user/alice_lb/get-feedback"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"total_count": 1,
				"feedback": []map[string]any{{
					"recording_mbid": "mb-rec-1",
					"track_metadata": map[string]any{"track_name": "Song", "artist_name": "Artist"},
				}},
			})
		case r.URL.Path == "/ws/2/artist/mb-ar-1":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": "mb-ar-1", "name": "Artist",
				"relations": []map[string]any{
					{"type": "wikipedia", "url": map[string]any{"resource": "https://en.wikipedia.org/wiki/Artist"}},
				},
			})
		case r.URL.Path == "/wiki/page/summary/Artist":
			_ = json.NewEncoder(w).Encode(map[string]any{"extract": "Real artist bio."})
		case r.URL.Path == "/ws/2/release/mb-rel-1":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": "mb-rel-1", "title": "Album", "annotation": "Release notes.",
				"release-group": map[string]any{"id": "rg-1"},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	s := openIntegrationsTestStore(t)
	ctx := context.Background()
	if err := s.Users.GrantLibraryAccess(ctx, "u1", 1); err != nil {
		t.Fatal(err)
	}
	if err := s.Scanner.UpsertArtist(ctx, "ar1", "Artist", "Artist"); err != nil {
		t.Fatal(err)
	}
	if err := s.Scanner.SetArtistMBIDIfEmpty(ctx, "ar1", "mb-ar-1"); err != nil {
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
	_, _ = s.DB().ExecContext(ctx, `UPDATE media_file SET library_id = 1, artist_id = 'ar1', album_id = 'al1' WHERE id = 't1'`)
	_, _ = s.DB().ExecContext(ctx, `UPDATE album SET mbz_album_id = 'mb-rel-1' WHERE id = 'al1'`)
	_ = s.Integrations.SetListenBrainzLink(ctx, &db.ListenBrainzLink{UserID: "u1", Token: "tok-1", Username: "alice_lb"})

	lb := NewListenBrainzClient(srv.URL)
	lb.LabsBaseURL = ""
	syncEng := NewListenBrainzSyncEngine(s.Integrations, s.Tracks, s.Interactions, lb, true, slog.New(slog.NewTextHandler(io.Discard, nil)))
	stats, err := syncEng.SyncUser(ctx, "u1")
	if err != nil || !stats.Complete || stats.Starred != 1 {
		t.Fatalf("SyncUser = %+v, err=%v", stats, err)
	}

	mb := NewMusicBrainzClient(srv.URL + "/ws/2")
	mb.WikipediaBase = srv.URL + "/wiki"
	arEng := NewArtistInfoEngine(s.Artists, s.Integrations, mb, lb, filepath.Join(t.TempDir(), "art"), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if n, err := arEng.runPass(ctx); err != nil || n != 1 {
		t.Fatalf("artist pass = %d, %v", n, err)
	}
	ar, _ := s.Artists.GetArtistByID(ctx, "ar1")
	if ar == nil || ar.Biography != "Real artist bio." {
		t.Fatalf("artist = %+v", ar)
	}

	enriched := false
	alEng := NewAlbumInfoEngine(s.Albums, s.Integrations, mb, slog.New(slog.NewTextHandler(io.Discard, nil)))
	alEng.OnAlbumEnriched = func() { enriched = true }
	if n, err := alEng.runPass(ctx); err != nil || n != 1 {
		t.Fatalf("album pass = %d, %v", n, err)
	}
	al, _ := s.Albums.GetAlbumRow(ctx, "al1")
	if al == nil || al.Description != "Release notes." || al.MusicBrainzReleaseGroupID != "rg-1" {
		t.Fatalf("album = %+v", al)
	}
	_ = enriched
}

func TestOutboxListenBrainz429BackoffAndAckWithoutCancel(t *testing.T) {
	s := openIntegrationsTestStore(t)
	ctx := context.Background()
	if err := s.Integrations.SetListenBrainzLink(ctx, &db.ListenBrainzLink{UserID: "u1", Token: "tok-1", Username: "alice"}); err != nil {
		t.Fatal(err)
	}
	if err := s.Scanner.UpsertTrack(ctx, &db.TrackModel{
		ID: "t1", FolderID: "/music", Path: "/music/t1.flac", Title: "Song", Artist: "Artist", Album: "Album", Lyrics: []byte("[]"),
	}); err != nil {
		t.Fatal(err)
	}

	// 1. 429 with X-RateLimit-Reset-In aborts the batch without hammering subsequent items.
	var calls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.Header().Set("X-RateLimit-Reset-In", "30")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"code":429,"error":"rate limit exceeded"}`))
	}))
	defer srv.Close()

	baseNow := time.Now().UTC()
	if err := s.Integrations.EnqueueOutbox(ctx, []db.OutboxRow{
		{UserID: "u1", TrackID: "t1", Service: db.OutboxServiceListenBrainz, Kind: db.OutboxKindNowPlaying, EventTime: baseNow},
		{UserID: "u1", TrackID: "t1", Service: db.OutboxServiceListenBrainz, Kind: db.OutboxKindNowPlaying, EventTime: baseNow},
		{UserID: "u1", TrackID: "t1", Service: db.OutboxServiceListenBrainz, Kind: db.OutboxKindNowPlaying, EventTime: baseNow},
	}); err != nil {
		t.Fatal(err)
	}

	lb := NewListenBrainzClient(srv.URL)
	w := NewOutboxWorker(s.Integrations, lb, func(_ context.Context, _, _ string) (TrackMeta, bool, error) {
		return TrackMeta{Track: "Song", Artist: "Artist", Duration: 180}, true, nil
	}, slog.New(slog.NewTextHandler(io.Discard, nil)))

	w.tickOnceAt(ctx, baseNow.Add(time.Second))
	if calls != 1 {
		t.Fatalf("expected 429 to abort batch after 1 call, got %d", calls)
	}
	// A tick during the 30s backoff window should not send any ListenBrainz requests.
	w.tickOnceAt(ctx, baseNow.Add(10*time.Second))
	if calls != 1 {
		t.Fatalf("expected backoff to suppress calls during reset window, got %d", calls)
	}

	// 2. After a successful submit, OutboxDone succeeds even if ctx is cancelled right as the HTTP response returns.
	s2 := openIntegrationsTestStore(t)
	if err := s2.Integrations.SetListenBrainzLink(ctx, &db.ListenBrainzLink{UserID: "u1", Token: "tok-1", Username: "alice"}); err != nil {
		t.Fatal(err)
	}
	if err := s2.Scanner.UpsertTrack(ctx, &db.TrackModel{
		ID: "t1", FolderID: "/music", Path: "/music/t1.flac", Title: "Song", Artist: "Artist", Album: "Album", Lyrics: []byte("[]"),
	}); err != nil {
		t.Fatal(err)
	}
	if err := s2.Integrations.EnqueueOutbox(ctx, []db.OutboxRow{
		{UserID: "u1", TrackID: "t1", Service: db.OutboxServiceListenBrainz, Kind: db.OutboxKindScrobble, EventTime: baseNow},
	}); err != nil {
		t.Fatal(err)
	}

	reqCtx, cancelReq := context.WithCancel(ctx)
	defer cancelReq()
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	}))
	defer srv2.Close()

	lb2 := NewListenBrainzClient(srv2.URL)
	baseRT := http.DefaultTransport
	lb2.HTTP = &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			resp, err := baseRT.RoundTrip(req)
			if err != nil {
				return nil, err
			}
			resp.Body = &cancelOnCloseBody{ReadCloser: resp.Body, onClose: cancelReq}
			return resp, nil
		}),
	}

	w2 := NewOutboxWorker(s2.Integrations, lb2, func(_ context.Context, _, _ string) (TrackMeta, bool, error) {
		return TrackMeta{Track: "Song", Artist: "Artist", Duration: 180}, true, nil
	}, slog.New(slog.NewTextHandler(io.Discard, nil)))

	w2.tickOnceAt(reqCtx, baseNow.Add(time.Second))
	if reqCtx.Err() == nil {
		t.Fatal("expected reqCtx to be cancelled before OutboxDone")
	}
	left, err := s2.Integrations.ClaimOutbox(ctx, baseNow.Add(time.Hour), 10)
	if err != nil {
		t.Fatalf("ClaimOutbox: %v", err)
	}
	if len(left) != 0 {
		t.Fatalf("expected submitted scrobble to be acked despite cancelled ctx, remaining=%d", len(left))
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

type cancelOnCloseBody struct {
	io.ReadCloser
	onClose func()
}

func (b *cancelOnCloseBody) Close() error {
	err := b.ReadCloser.Close()
	if b.onClose != nil {
		b.onClose()
	}
	return err
}
