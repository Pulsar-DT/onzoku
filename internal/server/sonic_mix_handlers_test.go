package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/pulsar-dt/onzoku/internal/db"
	"github.com/pulsar-dt/onzoku/internal/subsonic"
)

func callSonicMix(t *testing.T, srv *Server, method, query, apiKey string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var reader *bytes.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal body: %v", err)
		}
		reader = bytes.NewReader(raw)
	} else {
		reader = bytes.NewReader(nil)
	}
	url := "http://localhost/rest/onzoku/sonic/mix?" + testQS + "&apiKey=" + apiKey
	if query != "" {
		url += "&" + query
	}
	req, err := http.NewRequest(method, url, reader)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	srv.authenticated(subsonic.PermNone, srv.sonicMixHandler).ServeHTTP(w, req)
	return w
}

func decodeSonicMixJSON(t *testing.T, body []byte) sonicMixJSONEnvelope {
	t.Helper()
	var env sonicMixJSONEnvelope
	if err := json.Unmarshal(body, &env); err != nil {
		t.Fatalf("decode sonicMix JSON: %v\nbody=%s", err, string(body))
	}
	return env
}

func TestSonicMixMultiSeedAndPlaylist(t *testing.T) {
	srv := newTestServer(t)
	userA, keyA, libA := seedLibraryUser(t, srv, "mixUserA", false)

	// Two orthogonal seeds + midpoint + single-seed neighbor + distant track.
	seedSonicRadioTrack(t, srv, libA, "s1", "ar-1", "Artist 1", 120, 0.6, 0.5, "chill", []float32{1, 0, 0, 0})
	seedSonicRadioTrack(t, srv, libA, "s2", "ar-2", "Artist 2", 120, 0.6, 0.5, "chill", []float32{0, 1, 0, 0})
	seedSonicRadioTrack(t, srv, libA, "mid", "ar-3", "Artist 3", 120, 0.6, 0.5, "chill", []float32{0.71, 0.71, 0, 0})
	seedSonicRadioTrack(t, srv, libA, "near-s1", "ar-4", "Artist 4", 120, 0.6, 0.5, "chill", []float32{0.98, 0.1, 0, 0})
	seedSonicRadioTrack(t, srv, libA, "near-s2", "ar-5", "Artist 5", 120, 0.6, 0.5, "chill", []float32{0.1, 0.98, 0, 0})
	seedSonicRadioTrack(t, srv, libA, "far", "ar-6", "Artist 6", 70, 0.2, 0.2, "ambient", []float32{0, 0, 1, 0})

	// 1. Repeated seedTrackId query params + excludeTrackId.
	w := callSonicMix(t, srv, http.MethodGet, "seedTrackId=s1&seedTrackId=s2&excludeTrackId=far&count=10", keyA, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("GET mix status=%d body=%s", w.Code, w.Body.String())
	}
	env := decodeSonicMixJSON(t, w.Body.Bytes())
	if env.SubsonicResponse.Status != "ok" || env.SubsonicResponse.Songs == nil {
		t.Fatalf("unexpected response: %+v", env)
	}
	if env.SubsonicResponse.SeedCount != 2 {
		t.Errorf("seedCount = %d, want 2", env.SubsonicResponse.SeedCount)
	}
	songs := env.SubsonicResponse.Songs.Song
	if len(songs) != 3 {
		t.Fatalf("expected 3 songs (s1, s2, far excluded), got %d: %+v", len(songs), songs)
	}
	if songs[0].ID != "mid" {
		t.Errorf("expected midpoint track first, got %q", songs[0].ID)
	}

	// 2. Comma-separated seedTrackId with negativeTrackId repulsion (repel dim 1 -> near-s1 beats near-s2).
	w = callSonicMix(t, srv, http.MethodGet, "seedTrackId=s1,s2&negativeTrackId=near-s2&negativeWeight=0.8&excludeTrackId=mid,far", keyA, nil)
	env = decodeSonicMixJSON(t, w.Body.Bytes())
	if env.SubsonicResponse.Songs == nil || len(env.SubsonicResponse.Songs.Song) != 1 || env.SubsonicResponse.Songs.Song[0].ID != "near-s1" {
		t.Fatalf("expected only near-s1 after negative+exclude, got %+v", env.SubsonicResponse.Songs)
	}

	// 3. Playlist-seeded mix (auto-loads playlist tracks as seeds).
	ctx := context.Background()
	pl := &db.PlaylistModel{
		ID:      "pl-mix-1",
		OwnerID: userA,
		Name:    "Evening Mix",
		Public:  false,
	}
	if err := srv.store.Playlists.CreatePlaylist(ctx, pl, []string{"s1", "s2"}); err != nil {
		t.Fatalf("create playlist: %v", err)
	}
	w = callSonicMix(t, srv, http.MethodGet, "playlistId=pl-mix-1&count=3", keyA, nil)
	env = decodeSonicMixJSON(t, w.Body.Bytes())
	if env.SubsonicResponse.Status != "ok" || env.SubsonicResponse.Songs == nil || len(env.SubsonicResponse.Songs.Song) == 0 {
		t.Fatalf("playlist mix failed: %+v", env)
	}
	if env.SubsonicResponse.Songs.Song[0].ID != "mid" {
		t.Errorf("playlist mix top song = %q, want mid", env.SubsonicResponse.Songs.Song[0].ID)
	}
	for _, s := range env.SubsonicResponse.Songs.Song {
		if s.ID == "s1" || s.ID == "s2" {
			t.Errorf("playlist seed track %q should be excluded from continuation mix", s.ID)
		}
	}

	// 4. POST JSON body with seedTrackIds.
	w = callSonicMix(t, srv, http.MethodPost, "", keyA, map[string]any{
		"seedTrackIds":    []string{"s1", "s2"},
		"excludeTrackIds": []string{"far"},
		"count":           2,
	})
	env = decodeSonicMixJSON(t, w.Body.Bytes())
	if env.SubsonicResponse.Songs == nil || len(env.SubsonicResponse.Songs.Song) != 2 || env.SubsonicResponse.Songs.Song[0].ID != "mid" {
		t.Fatalf("POST mix got %+v", env.SubsonicResponse.Songs)
	}
}

func TestSonicMixImplicitFeedbackAndRecency(t *testing.T) {
	srv := newTestServer(t)
	userA, keyA, libA := seedLibraryUser(t, srv, "mixFeedbackUser", false)

	// Identical acoustic embeddings so #X-18 feedback purely determines ordering & exclusion.
	seedSonicRadioTrack(t, srv, libA, "seed", "ar-0", "Seed Artist", 120, 0.5, 0.5, "chill", []float32{1, 0, 0, 0})
	seedSonicRadioTrack(t, srv, libA, "t-low", "ar-1", "Artist 1", 120, 0.5, 0.5, "chill", []float32{1, 0, 0, 0})
	seedSonicRadioTrack(t, srv, libA, "t-recent", "ar-2", "Artist 2", 120, 0.5, 0.5, "chill", []float32{1, 0, 0, 0})
	seedSonicRadioTrack(t, srv, libA, "t-plain", "ar-3", "Artist 3", 120, 0.5, 0.5, "chill", []float32{1, 0, 0, 0})
	seedSonicRadioTrack(t, srv, libA, "t-starred", "ar-4", "Artist 4", 120, 0.5, 0.5, "chill", []float32{1, 0, 0, 0})

	ctx := context.Background()
	if err := srv.store.Interactions.SetTrackRating(ctx, userA, "t-low", 1); err != nil {
		t.Fatal(err)
	}
	if err := srv.store.Interactions.IncrementTrackPlayCount(ctx, userA, "t-recent", time.Now().Add(-30*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := srv.store.Interactions.SetTrackStarred(ctx, userA, "t-starred", true); err != nil {
		t.Fatal(err)
	}
	if err := srv.store.Interactions.SetTrackRating(ctx, userA, "t-starred", 5); err != nil {
		t.Fatal(err)
	}

	// Default respectFeedback=true, recencyHours=24:
	// - t-low (1★) excluded
	// - t-starred (starred + 5★) ranked #1
	// - t-plain ranked #2
	// - t-recent (played 30m ago) demoted to #3
	w := callSonicMix(t, srv, http.MethodGet, "seedTrackId=seed&count=10", keyA, nil)
	env := decodeSonicMixJSON(t, w.Body.Bytes())
	if !env.SubsonicResponse.RespectFeedback {
		t.Errorf("expected respectFeedback=true by default")
	}
	songs := env.SubsonicResponse.Songs.Song
	if len(songs) != 3 {
		t.Fatalf("expected 3 songs (t-low excluded), got %d: %+v", len(songs), songs)
	}
	if songs[0].ID != "t-starred" || songs[1].ID != "t-plain" || songs[2].ID != "t-recent" {
		t.Errorf("unexpected feedback order: [%s, %s, %s], want [t-starred, t-plain, t-recent]",
			songs[0].ID, songs[1].ID, songs[2].ID)
	}

	// respectFeedback=false: t-low is included again (all 4 candidates returned).
	w = callSonicMix(t, srv, http.MethodGet, "seedTrackId=seed&respectFeedback=false&count=10", keyA, nil)
	env = decodeSonicMixJSON(t, w.Body.Bytes())
	if env.SubsonicResponse.RespectFeedback {
		t.Errorf("expected respectFeedback=false")
	}
	if len(env.SubsonicResponse.Songs.Song) != 4 {
		t.Fatalf("expected all 4 candidates when respectFeedback=false, got %d", len(env.SubsonicResponse.Songs.Song))
	}
}

func TestSonicMixLibraryScopingAndErrorsAndXML(t *testing.T) {
	srv := newTestServer(t)
	_, keyA, libA := seedLibraryUser(t, srv, "mixScopeA", false)
	userB, keyB, libB := seedLibraryUser(t, srv, "mixScopeB", false)

	seedSonicRadioTrack(t, srv, libA, "a-seed", "ar-a1", "Artist A1", 120, 0.5, 0.5, "chill", []float32{1, 0, 0, 0})
	seedSonicRadioTrack(t, srv, libA, "a-match", "ar-a2", "Artist A2", 120, 0.5, 0.5, "chill", []float32{0.99, 0.05, 0, 0})
	seedSonicRadioTrack(t, srv, libB, "b-secret", "ar-b1", "Artist B1", 120, 0.5, 0.5, "chill", []float32{1, 0, 0, 0})

	// 1. User A never receives Library B tracks.
	w := callSonicMix(t, srv, http.MethodGet, "seedTrackId=a-seed", keyA, nil)
	env := decodeSonicMixJSON(t, w.Body.Bytes())
	if env.SubsonicResponse.Songs == nil || len(env.SubsonicResponse.Songs.Song) != 1 || env.SubsonicResponse.Songs.Song[0].ID != "a-match" {
		t.Fatalf("user A expected only a-match, got %+v", env.SubsonicResponse.Songs)
	}

	// 2. User A requesting forbidden libraryId -> ErrForbidden.
	w = callSonicMix(t, srv, http.MethodGet, "seedTrackId=a-seed&libraryId="+strconv.Itoa(libB), keyA, nil)
	errEnv := decodeSubsonic(t, w.Body.Bytes())
	if errEnv.Status != "failed" || errEnv.Error == nil || errEnv.Error.Code != subsonic.ErrForbidden {
		t.Fatalf("forbidden libraryId expected ErrForbidden, got %+v", errEnv)
	}

	// 3. User A requesting inaccessible seedTrackId -> ErrDataNotFound.
	w = callSonicMix(t, srv, http.MethodGet, "seedTrackId=b-secret", keyA, nil)
	errEnv = decodeSubsonic(t, w.Body.Bytes())
	if errEnv.Status != "failed" || errEnv.Error == nil || errEnv.Error.Code != subsonic.ErrDataNotFound {
		t.Fatalf("inaccessible seedTrackId expected ErrDataNotFound, got %+v", errEnv)
	}

	// 4. User A requesting User B's private playlist -> ErrUnauthorized.
	ctx := context.Background()
	if err := srv.store.Playlists.CreatePlaylist(ctx, &db.PlaylistModel{
		ID:      "pl-b-priv",
		OwnerID: userB,
		Name:    "Private B",
		Public:  false,
	}, []string{"b-secret"}); err != nil {
		t.Fatal(err)
	}
	w = callSonicMix(t, srv, http.MethodGet, "playlistId=pl-b-priv", keyA, nil)
	errEnv = decodeSubsonic(t, w.Body.Bytes())
	if errEnv.Status != "failed" || errEnv.Error == nil || errEnv.Error.Code != subsonic.ErrUnauthorized {
		t.Fatalf("private playlist expected ErrUnauthorized, got %+v", errEnv)
	}

	// 5. Missing both seedTrackId and playlistId -> ErrMissingParameter.
	w = callSonicMix(t, srv, http.MethodGet, "", keyB, nil)
	errEnv = decodeSubsonic(t, w.Body.Bytes())
	if errEnv.Status != "failed" || errEnv.Error == nil || errEnv.Error.Code != subsonic.ErrMissingParameter {
		t.Fatalf("missing seeds expected ErrMissingParameter, got %+v", errEnv)
	}

	// 6. Invalid respectFeedback -> ErrGeneric.
	w = callSonicMix(t, srv, http.MethodGet, "seedTrackId=a-seed&respectFeedback=maybe", keyA, nil)
	errEnv = decodeSubsonic(t, w.Body.Bytes())
	if errEnv.Status != "failed" || errEnv.Error == nil || errEnv.Error.Code != subsonic.ErrGeneric {
		t.Fatalf("invalid respectFeedback expected ErrGeneric, got %+v", errEnv)
	}

	// 7. XML response format.
	req, err := http.NewRequest(http.MethodGet, "http://localhost/rest/onzoku/sonic/mix?v=1.16.1&c=test&f=xml&apiKey="+keyA+"&seedTrackId=a-seed", nil)
	if err != nil {
		t.Fatal(err)
	}
	w = httptest.NewRecorder()
	srv.authenticated(subsonic.PermNone, srv.sonicMixHandler).ServeHTTP(w, req)
	if ct := w.Header().Get("Content-Type"); !strings.Contains(ct, "text/xml") {
		t.Fatalf("expected text/xml content type, got %q", ct)
	}
	if !strings.Contains(w.Body.String(), "<songs>") || !strings.Contains(w.Body.String(), "a-match") {
		t.Fatalf("unexpected XML body: %s", w.Body.String())
	}
}
