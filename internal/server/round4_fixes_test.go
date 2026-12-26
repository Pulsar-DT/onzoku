package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"math"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pulsar-dt/onzoku/internal/db"
	"github.com/pulsar-dt/onzoku/internal/types"
)

func TestReportPlaybackRejectsNaNAndInf(t *testing.T) {
	srv := newTestServer(t)
	_, apiKey, _ := seedLibraryUser(t, srv, "nanuser", false)

	for _, bad := range []string{"NaN", "nan", "Inf", "+Inf", "-Inf", "0", "-1", "0.05", "0.099", "1e-300", "8.1"} {
		w := callRestEndpoint(t, srv, "/rest/reportPlayback.view",
			"mediaId=t1&mediaType=song&state=playing&positionMs=0&playbackRate="+url.QueryEscape(bad), apiKey)
		if w.Code != http.StatusOK {
			t.Fatalf("rate=%s: unexpected HTTP %d", bad, w.Code)
		}
		var env struct {
			SR struct {
				Status string `json:"status"`
				Error  *struct {
					Code int `json:"code"`
				} `json:"error"`
			} `json:"subsonic-response"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
			t.Fatalf("rate=%s: decode: %v", bad, err)
		}
		if env.SR.Status != "failed" || env.SR.Error == nil {
			t.Fatalf("rate=%s: expected subsonic error, got %s", bad, w.Body.String())
		}
	}

	// Direct PlaybackManager / playbackSession defense-in-depth against NaN/Inf.
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	for _, badRate := range []float64{math.NaN(), math.Inf(1), math.Inf(-1), 0, -2} {
		sess := &playbackSession{
			state:      playbackStatePlaying,
			posMS:      10_000,
			rate:       badRate,
			lastAt:     now,
			durationMS: 180_000,
		}
		if got := sess.positionAt(now.Add(10 * time.Second)); got != 10_000 {
			t.Fatalf("positionAt(rate=%v) = %d, want 10000", badRate, got)
		}
		wantExp := now.Add(playbackGCWindow)
		if got := sess.expireAt(); !got.Equal(wantExp) {
			t.Fatalf("expireAt(rate=%v) = %v, want %v", badRate, got, wantExp)
		}
		sess.accumulatePlayed(now.Add(10 * time.Second))
		if sess.playedMS != 10_000 {
			t.Fatalf("accumulatePlayed(rate=%v) playedMS = %d, want 10000 (fallback 1.0)", badRate, sess.playedMS)
		}
	}
}

func TestMetadataCacheAndQueueInvalidatedOnLibAccessRevocation(t *testing.T) {
	srv := newTestServer(t)
	ctx := context.Background()

	bobID, bobKey, libA := seedLibraryUser(t, srv, "cachebob", false)
	libB, err := srv.store.Scanner.UpsertLibrary(ctx, "Revocable Lib B", "/revocable-b")
	if err != nil {
		t.Fatalf("UpsertLibrary B: %v", err)
	}
	if err := srv.store.Users.GrantLibraryAccess(ctx, bobID, libB); err != nil {
		t.Fatalf("GrantLibraryAccess: %v", err)
	}

	now := time.Now().UTC()
	if err := srv.store.Scanner.UpsertArtist(ctx, "art-b", "Secret Artist B", "Secret Artist B"); err != nil {
		t.Fatalf("UpsertArtist: %v", err)
	}
	if err := srv.store.Scanner.CreateAlbum(ctx, "alb-b", libB, "Secret Album B", "Secret Album B"); err != nil {
		t.Fatalf("CreateAlbum: %v", err)
	}
	if _, err := srv.store.DB().ExecContext(ctx, `UPDATE album SET album_artist_id = ? WHERE id = ?`, "art-b", "alb-b"); err != nil {
		t.Fatalf("link album artist: %v", err)
	}
	if err := srv.store.Tracks.CreateTrack(ctx, &db.TrackModel{
		ID:          "tr-a",
		LibraryID:   sql.NullInt64{Int64: int64(libA), Valid: true},
		FolderID:    "/a",
		Path:        "/a/tr-a.flac",
		Title:       "Public Track A",
		Artist:      "Public Artist",
		Album:       "Public Album",
		AlbumArtist: "Public Artist",
		Suffix:      "flac",
		Size:        1024,
		Duration:    120,
		CreatedAt:   sql.NullTime{Time: now, Valid: true},
		BirthTime:   sql.NullTime{Time: now, Valid: true},
		Lyrics:      []byte("[]"),
	}); err != nil {
		t.Fatalf("CreateTrack tr-a: %v", err)
	}
	if err := srv.store.Tracks.CreateTrack(ctx, &db.TrackModel{
		ID:          "tr-b",
		LibraryID:   sql.NullInt64{Int64: int64(libB), Valid: true},
		FolderID:    "/b",
		Path:        "/b/tr-b.flac",
		Title:       "Secret Track B",
		Artist:      "Secret Artist B",
		ArtistID:    sql.NullString{String: "art-b", Valid: true},
		Album:       "Secret Album B",
		AlbumID:     sql.NullString{String: "alb-b", Valid: true},
		AlbumArtist: "Secret Artist B",
		Suffix:      "flac",
		Size:        1024,
		Duration:    180,
		CreatedAt:   sql.NullTime{Time: now, Valid: true},
		BirthTime:   sql.NullTime{Time: now, Valid: true},
		Lyrics:      []byte("[]"),
	}); err != nil {
		t.Fatalf("CreateTrack tr-b: %v", err)
	}

	// Warm metadata caches for song, album, artist.
	for _, tc := range []struct{ ep, q string }{
		{"/rest/getSong.view", "id=tr-b"},
		{"/rest/getAlbum.view", "id=alb-b"},
		{"/rest/getArtist.view", "id=art-b"},
	} {
		w := callRestEndpoint(t, srv, tc.ep, tc.q, bobKey)
		if !strings.Contains(w.Body.String(), `"status":"ok"`) {
			t.Fatalf("warm %s: expected ok, got %s", tc.ep, w.Body.String())
		}
	}

	// Save play queue containing both tr-a and tr-b so it is cached in memory.
	w := callRestEndpoint(t, srv, "/rest/savePlayQueue.view", "id=tr-a&id=tr-b&current=tr-b", bobKey)
	if !strings.Contains(w.Body.String(), `"status":"ok"`) {
		t.Fatalf("savePlayQueue: %s", w.Body.String())
	}

	// Revoke libB directly at the store layer (bypasses HTTP handler ClearMetadata,
	// proving LibAccessGen-keyed cache and QueueManager.libGen alone protect against stale reads).
	if err := srv.store.Users.SetUserLibraryAccess(ctx, bobID, []int{libA}); err != nil {
		t.Fatalf("SetUserLibraryAccess: %v", err)
	}

	// Metadata endpoints must now return data not found (code 70), not stale cached objects.
	for _, tc := range []struct{ ep, q string }{
		{"/rest/getSong.view", "id=tr-b"},
		{"/rest/getAlbum.view", "id=alb-b"},
		{"/rest/getArtist.view", "id=art-b"},
	} {
		w := callRestEndpoint(t, srv, tc.ep, tc.q, bobKey)
		if !strings.Contains(w.Body.String(), `"status":"failed"`) {
			t.Fatalf("post-revoke %s: expected failed (not cached), got %s", tc.ep, w.Body.String())
		}
	}

	// QueueManager must re-hydrate and drop tr-b, keeping only tr-a.
	w = callRestEndpoint(t, srv, "/rest/getPlayQueue.view", "", bobKey)
	var pqResp struct {
		SR struct {
			Status    string           `json:"status"`
			PlayQueue *types.PlayQueue `json:"playQueue"`
		} `json:"subsonic-response"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &pqResp); err != nil {
		t.Fatalf("decode getPlayQueue: %v", err)
	}
	if pqResp.SR.PlayQueue == nil || len(pqResp.SR.PlayQueue.Entry) != 1 || pqResp.SR.PlayQueue.Entry[0].ID != "tr-a" {
		t.Fatalf("post-revoke playQueue = %+v, want only [tr-a]", pqResp.SR.PlayQueue)
	}
}

func TestSavePlayQueueLimitAndDBErrorPreservesQueue(t *testing.T) {
	srv := newTestServer(t)
	ctx := context.Background()
	userID, apiKey, libID := seedLibraryUser(t, srv, "quser", false)

	now := time.Now().UTC()
	if err := srv.store.Tracks.CreateTrack(ctx, &db.TrackModel{
		ID:          "q-tr-1",
		LibraryID:   sql.NullInt64{Int64: int64(libID), Valid: true},
		FolderID:    "/q",
		Path:        "/q/1.flac",
		Title:       "Queue Track 1",
		Artist:      "Artist",
		Album:       "Album",
		AlbumArtist: "Artist",
		Suffix:      "flac",
		Size:        1024,
		Duration:    120,
		CreatedAt:   sql.NullTime{Time: now, Valid: true},
		BirthTime:   sql.NullTime{Time: now, Valid: true},
		Lyrics:      []byte("[]"),
	}); err != nil {
		t.Fatalf("CreateTrack: %v", err)
	}

	// Seed a valid queue first.
	w := callRestEndpoint(t, srv, "/rest/savePlayQueue.view", "id=q-tr-1&current=q-tr-1", apiKey)
	if !strings.Contains(w.Body.String(), `"status":"ok"`) {
		t.Fatalf("initial savePlayQueue: %s", w.Body.String())
	}

	// Build a query with maxPlayQueueEntries+1 IDs.
	var b strings.Builder
	for i := 0; i < maxPlayQueueEntries+1; i++ {
		if i > 0 {
			b.WriteByte('&')
		}
		b.WriteString("id=q-tr-1")
	}
	tooMany := b.String()

	w = callRestEndpoint(t, srv, "/rest/savePlayQueue.view", tooMany, apiKey)
	if !strings.Contains(w.Body.String(), `"status":"failed"`) {
		t.Fatalf("savePlayQueue >5000 IDs: expected failed, got %s", w.Body.String())
	}
	w = callRestEndpoint(t, srv, "/rest/savePlayQueueByIndex.view", tooMany+"&currentIndex=0", apiKey)
	if !strings.Contains(w.Body.String(), `"status":"failed"`) {
		t.Fatalf("savePlayQueueByIndex >5000 IDs: expected failed, got %s", w.Body.String())
	}

	// Existing queue must still be intact.
	q, ok, err := srv.queue.Get(userID)
	if err != nil || !ok || len(q.Entry) != 1 || q.Entry[0].ID != "q-tr-1" {
		t.Fatalf("queue after rejected oversized saves = %+v (ok=%v err=%v), want [q-tr-1]", q, ok, err)
	}

	// Simulate DB error during hydrateTracksByIDs by closing the read DB pool;
	// savePlayQueue / savePlayQueueByIndex must fail and NOT wipe the in-memory queue.
	if err := srv.store.ReadDB().Close(); err != nil {
		t.Fatalf("close ReadDB: %v", err)
	}
	w = callRestEndpoint(t, srv, "/rest/savePlayQueue.view", "id=uncached-id&current=uncached-id", apiKey)
	if !strings.Contains(w.Body.String(), `"status":"failed"`) {
		t.Fatalf("savePlayQueue on DB error: expected failed, got %s", w.Body.String())
	}
	w = callRestEndpoint(t, srv, "/rest/savePlayQueueByIndex.view", "id=uncached-id&currentIndex=0", apiKey)
	if !strings.Contains(w.Body.String(), `"status":"failed"`) {
		t.Fatalf("savePlayQueueByIndex on DB error: expected failed, got %s", w.Body.String())
	}

	q, ok, err = srv.queue.Get(userID)
	if err != nil || !ok || len(q.Entry) != 1 || q.Entry[0].ID != "q-tr-1" {
		t.Fatalf("queue wiped on DB error: %+v (ok=%v err=%v), want [q-tr-1]", q, ok, err)
	}
}

func TestReportPlaybackValidatesMediaExistenceAndAccess(t *testing.T) {
	srv := newTestServer(t)
	ctx := context.Background()

	userID, apiKey, libA := seedLibraryUser(t, srv, "pbuser", false)
	libB, err := srv.store.Scanner.UpsertLibrary(ctx, "Private Lib", "/private-lib")
	if err != nil {
		t.Fatalf("UpsertLibrary: %v", err)
	}

	now := time.Now().UTC()
	for _, tr := range []*db.TrackModel{
		{
			ID: "tr-public", LibraryID: sql.NullInt64{Int64: int64(libA), Valid: true},
			FolderID: "/a", Path: "/a/public.flac", Title: "Public", Artist: "A", Album: "A", AlbumArtist: "A",
			Suffix: "flac", Size: 1000, Duration: 120, CreatedAt: sql.NullTime{Time: now, Valid: true}, BirthTime: sql.NullTime{Time: now, Valid: true}, Lyrics: []byte("[]"),
		},
		{
			ID: "tr-secret", LibraryID: sql.NullInt64{Int64: int64(libB), Valid: true},
			FolderID: "/b", Path: "/b/secret.flac", Title: "Secret", Artist: "B", Album: "B", AlbumArtist: "B",
			Suffix: "flac", Size: 1000, Duration: 120, CreatedAt: sql.NullTime{Time: now, Valid: true}, BirthTime: sql.NullTime{Time: now, Valid: true}, Lyrics: []byte("[]"),
		},
	} {
		if err := srv.store.Tracks.CreateTrack(ctx, tr); err != nil {
			t.Fatalf("CreateTrack(%s): %v", tr.ID, err)
		}
	}

	if err := srv.store.Extras.CreateChannel(ctx, &db.PodcastChannelModel{
		ID: "ch-1", URL: "https://example.com/feed.xml", Title: "Pod", Status: "completed",
	}); err != nil {
		t.Fatalf("CreateChannel: %v", err)
	}
	if err := srv.store.Extras.UpsertEpisode(ctx, &db.PodcastEpisodeModel{
		ID: "ep-valid", ChannelID: "ch-1", Title: "Ep 1", Status: "completed", Duration: 300,
	}); err != nil {
		t.Fatalf("UpsertEpisode: %v", err)
	}

	decodeCode := func(t *testing.T, body []byte) (string, int) {
		t.Helper()
		var env struct {
			SR struct {
				Status string `json:"status"`
				Error  *struct {
					Code int `json:"code"`
				} `json:"error"`
			} `json:"subsonic-response"`
		}
		if err := json.Unmarshal(body, &env); err != nil {
			t.Fatalf("decode: %v", err)
		}
		code := 0
		if env.SR.Error != nil {
			code = env.SR.Error.Code
		}
		return env.SR.Status, code
	}

	// Nonexistent song, unauthorized song, and nonexistent podcast must all return ErrDataNotFound (70)
	// and must not insert anything into PlaybackManager.
	for _, tc := range []struct {
		name      string
		mediaID   string
		mediaType string
	}{
		{"missing_song", "no-such-track", "song"},
		{"unauthorized_song", "tr-secret", "song"},
		{"missing_podcast", "no-such-episode", "podcast"},
	} {
		w := callRestEndpoint(t, srv, "/rest/reportPlayback.view",
			"mediaId="+tc.mediaID+"&mediaType="+tc.mediaType+"&state=playing&positionMs=1000", apiKey)
		status, code := decodeCode(t, w.Body.Bytes())
		if status != "failed" || code != 70 {
			t.Fatalf("%s: status=%q code=%d, want failed/70 (body=%s)", tc.name, status, code, w.Body.String())
		}
	}
	if snap := srv.playback.Snapshot(); len(snap) != 0 {
		t.Fatalf("expected empty playback snapshot after rejected reports, got %d entries", len(snap))
	}

	// Valid song at minimum allowed rate (0.1) succeeds.
	w := callRestEndpoint(t, srv, "/rest/reportPlayback.view",
		"mediaId=tr-public&mediaType=song&state=playing&positionMs=1000&playbackRate=0.1", apiKey)
	if status, code := decodeCode(t, w.Body.Bytes()); status != "ok" || code != 0 {
		t.Fatalf("valid song: status=%q code=%d, want ok/0", status, code)
	}

	// Valid podcast episode succeeds.
	w = callRestEndpoint(t, srv, "/rest/reportPlayback.view",
		"mediaId=ep-valid&mediaType=podcast&state=playing&positionMs=5000", apiKey)
	if status, code := decodeCode(t, w.Body.Bytes()); status != "ok" || code != 0 {
		t.Fatalf("valid podcast: status=%q code=%d, want ok/0", status, code)
	}

	snap := srv.playback.Snapshot()
	if len(snap) != 2 {
		t.Fatalf("snapshot len = %d, want 2", len(snap))
	}
	if s := snap[playbackKey(userID, "ep-valid")]; s == nil || s.durationMS != 300_000 {
		t.Fatalf("podcast session = %+v, want durationMS=300000", s)
	}
}

func TestPlaybackSessionExpireAtCapAndPerUserEviction(t *testing.T) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

	// Tiny rates and huge remaining durations must cap added remaining at 24h without overflow.
	wantMax := now.Add(playbackMaxRemaining + playbackGCWindow)
	for _, tc := range []struct {
		rate       float64
		durationMS int64
	}{
		{1e-300, 180_000},
		{1e-20, 180_000},
		{1e-6, 180_000},
		{1.0, 100 * 3600 * 1000}, // 100h track
	} {
		sess := &playbackSession{
			state:      playbackStatePlaying,
			posMS:      0,
			rate:       tc.rate,
			lastAt:     now,
			durationMS: tc.durationMS,
		}
		if got := sess.expireAt(); !got.Equal(wantMax) {
			t.Fatalf("expireAt(rate=%g, dur=%d) = %v, want %v", tc.rate, tc.durationMS, got, wantMax)
		}
	}

	// Normal remaining duration is preserved accurately.
	normal := &playbackSession{
		state:      playbackStatePlaying,
		posMS:      60_000,
		rate:       1.0,
		lastAt:     now,
		durationMS: 180_000,
	}
	if got, want := normal.expireAt(), now.Add(120*time.Second+playbackGCWindow); !got.Equal(want) {
		t.Fatalf("normal expireAt = %v, want %v", got, want)
	}

	// Per-user session cap evicts the oldest (lastAt) session for that user only.
	pm := NewPlaybackManager()
	pm.now = func() time.Time { return now }

	// Seed 2 sessions for another user u2 first.
	pm.Report("u2", "other-1", "song", playbackStatePlaying, 0, 1.0, false, false, 180_000)
	now = now.Add(time.Second)
	pm.Report("u2", "other-2", "song", playbackStateStarting, 0, 1.0, false, false, 180_000)

	// Insert maxPlaybackSessionsPerUser + 5 distinct sessions for u1 (mixing starting and playing).
	total := maxPlaybackSessionsPerUser + 5
	for i := 0; i < total; i++ {
		now = now.Add(time.Second)
		state := playbackStatePlaying
		if i%2 == 0 {
			state = playbackStateStarting
		}
		pm.Report("u1", "m-"+string(rune('A'+i/26))+string(rune('a'+i%26)), "song", state, 0, 1.0, false, false, 180_000)
	}

	snap := pm.Snapshot()
	u1Count, u2Count := 0, 0
	for _, s := range snap {
		switch s.userID {
		case "u1":
			u1Count++
		case "u2":
			u2Count++
		}
	}
	if u1Count != maxPlaybackSessionsPerUser {
		t.Fatalf("u1 session count = %d, want %d", u1Count, maxPlaybackSessionsPerUser)
	}
	if u2Count != 2 {
		t.Fatalf("u2 session count = %d, want 2 (must not be evicted by u1)", u2Count)
	}
	// The 5 oldest u1 sessions (i=0..4) must have been evicted; the newest (i=total-1) must remain.
	for i := 0; i < 5; i++ {
		id := "m-" + string(rune('A'+i/26)) + string(rune('a'+i%26))
		if _, ok := snap[playbackKey("u1", id)]; ok {
			t.Fatalf("expected oldest session %s to be evicted", id)
		}
	}
	newestID := "m-" + string(rune('A'+(total-1)/26)) + string(rune('a'+(total-1)%26))
	if _, ok := snap[playbackKey("u1", newestID)]; !ok {
		t.Fatalf("expected newest session %s to be retained", newestID)
	}

	// Updating an existing key (via starting or playing) must not evict any other session.
	now = now.Add(time.Second)
	pm.Report("u1", newestID, "song", playbackStateStarting, 0, 1.0, false, false, 180_000)
	pm.Report("u1", newestID, "song", playbackStatePlaying, 1000, 1.0, false, false, 180_000)
	snap = pm.Snapshot()
	u1Count = 0
	for _, s := range snap {
		if s.userID == "u1" {
			u1Count++
		}
	}
	if u1Count != maxPlaybackSessionsPerUser {
		t.Fatalf("u1 session count after updating existing key = %d, want %d", u1Count, maxPlaybackSessionsPerUser)
	}
}

func TestBookmarkCreateAccessAndValidation(t *testing.T) {
	srv := newTestServer(t)
	ctx := context.Background()

	userID, apiKey, libA := seedLibraryUser(t, srv, "bmuser", false)
	libB, err := srv.store.Scanner.UpsertLibrary(ctx, "Private BM Lib", "/private-bm")
	if err != nil {
		t.Fatalf("UpsertLibrary: %v", err)
	}

	now := time.Now().UTC()
	for _, tr := range []*db.TrackModel{
		{
			ID: "bm-pub", LibraryID: sql.NullInt64{Int64: int64(libA), Valid: true},
			FolderID: "/a", Path: "/a/bm-pub.flac", Title: "Public BM", Artist: "A", Album: "A", AlbumArtist: "A",
			Suffix: "flac", Size: 1000, Duration: 120, CreatedAt: sql.NullTime{Time: now, Valid: true}, BirthTime: sql.NullTime{Time: now, Valid: true}, Lyrics: []byte("[]"),
		},
		{
			ID: "bm-sec", LibraryID: sql.NullInt64{Int64: int64(libB), Valid: true},
			FolderID: "/b", Path: "/b/bm-sec.flac", Title: "Secret BM", Artist: "B", Album: "B", AlbumArtist: "B",
			Suffix: "flac", Size: 1000, Duration: 120, CreatedAt: sql.NullTime{Time: now, Valid: true}, BirthTime: sql.NullTime{Time: now, Valid: true}, Lyrics: []byte("[]"),
		},
	} {
		if err := srv.store.Tracks.CreateTrack(ctx, tr); err != nil {
			t.Fatalf("CreateTrack(%s): %v", tr.ID, err)
		}
	}

	decode := func(t *testing.T, body []byte) (string, int) {
		t.Helper()
		var env struct {
			SR struct {
				Status string `json:"status"`
				Error  *struct {
					Code int `json:"code"`
				} `json:"error"`
			} `json:"subsonic-response"`
		}
		if err := json.Unmarshal(body, &env); err != nil {
			t.Fatalf("decode: %v", err)
		}
		code := 0
		if env.SR.Error != nil {
			code = env.SR.Error.Code
		}
		return env.SR.Status, code
	}

	// Negative position -> ErrMissingParameter (10).
	w := callRestEndpoint(t, srv, "/rest/createBookmark.view", "id=bm-pub&position=-5", apiKey)
	if status, code := decode(t, w.Body.Bytes()); status != "failed" || code != 10 {
		t.Fatalf("negative position: status=%q code=%d, want failed/10", status, code)
	}

	// Unauthorized track -> ErrDataNotFound (70).
	w = callRestEndpoint(t, srv, "/rest/createBookmark.view", "id=bm-sec&position=1000&comment=nope", apiKey)
	if status, code := decode(t, w.Body.Bytes()); status != "failed" || code != 70 {
		t.Fatalf("unauthorized track: status=%q code=%d, want failed/70", status, code)
	}

	// Nonexistent track -> ErrDataNotFound (70).
	w = callRestEndpoint(t, srv, "/rest/createBookmark.view", "id=no-such-track&position=1000", apiKey)
	if status, code := decode(t, w.Body.Bytes()); status != "failed" || code != 70 {
		t.Fatalf("missing track: status=%q code=%d, want failed/70", status, code)
	}

	// No bookmarks should have been persisted for rejected calls.
	bms, err := srv.store.Interactions.GetBookmarks(ctx, userID)
	if err != nil {
		t.Fatalf("GetBookmarks: %v", err)
	}
	if len(bms) != 0 {
		t.Fatalf("expected 0 bookmarks after rejected calls, got %d", len(bms))
	}

	// Authorized track succeeds.
	w = callRestEndpoint(t, srv, "/rest/createBookmark.view", "id=bm-pub&position=2500&comment=good", apiKey)
	if status, code := decode(t, w.Body.Bytes()); status != "ok" || code != 0 {
		t.Fatalf("authorized track: status=%q code=%d, want ok/0", status, code)
	}
	bms, err = srv.store.Interactions.GetBookmarks(ctx, userID)
	if err != nil || len(bms) != 1 || bms[0].MediaFileID != "bm-pub" {
		t.Fatalf("expected 1 bookmark for bm-pub, got %+v (err=%v)", bms, err)
	}
}

func TestPlayQueueCurrentRevocationAndDesync(t *testing.T) {
	srv := newTestServer(t)
	ctx := context.Background()

	userID, apiKey, libA := seedLibraryUser(t, srv, "pqrevuser", false)
	libB, err := srv.store.Scanner.UpsertLibrary(ctx, "Revocable PQ Lib", "/rev-pq")
	if err != nil {
		t.Fatalf("UpsertLibrary B: %v", err)
	}
	if err := srv.store.Users.GrantLibraryAccess(ctx, userID, libB); err != nil {
		t.Fatalf("GrantLibraryAccess: %v", err)
	}

	now := time.Now().UTC()
	for _, tr := range []*db.TrackModel{
		{
			ID: "pq-a", LibraryID: sql.NullInt64{Int64: int64(libA), Valid: true},
			FolderID: "/a", Path: "/a/pq-a.flac", Title: "PQ A", Artist: "A", Album: "A", AlbumArtist: "A",
			Suffix: "flac", Size: 1000, Duration: 120, CreatedAt: sql.NullTime{Time: now, Valid: true}, BirthTime: sql.NullTime{Time: now, Valid: true}, Lyrics: []byte("[]"),
		},
		{
			ID: "pq-b", LibraryID: sql.NullInt64{Int64: int64(libB), Valid: true},
			FolderID: "/b", Path: "/b/pq-b.flac", Title: "PQ B", Artist: "B", Album: "B", AlbumArtist: "B",
			Suffix: "flac", Size: 1000, Duration: 120, CreatedAt: sql.NullTime{Time: now, Valid: true}, BirthTime: sql.NullTime{Time: now, Valid: true}, Lyrics: []byte("[]"),
		},
	} {
		if err := srv.store.Tracks.CreateTrack(ctx, tr); err != nil {
			t.Fatalf("CreateTrack(%s): %v", tr.ID, err)
		}
	}

	// 1. savePlayQueue with an arbitrary/unauthorized currentID must not persist it.
	w := callRestEndpoint(t, srv, "/rest/savePlayQueue.view", "id=pq-a&current=unauth-id", apiKey)
	if !strings.Contains(w.Body.String(), `"status":"ok"`) {
		t.Fatalf("savePlayQueue unauthorized current: %s", w.Body.String())
	}
	q, ok, err := srv.queue.Get(userID)
	if err != nil || !ok || q.Current != "" || q.CurrentIndex != 0 {
		t.Fatalf("expected cleared current for unauth-id, got ok=%v current=%q idx=%d err=%v", ok, q.Current, q.CurrentIndex, err)
	}

	// 2. savePlayQueue with valid current=pq-b computes CurrentIndex=1.
	w = callRestEndpoint(t, srv, "/rest/savePlayQueue.view", "id=pq-a&id=pq-b&current=pq-b", apiKey)
	if !strings.Contains(w.Body.String(), `"status":"ok"`) {
		t.Fatalf("savePlayQueue valid: %s", w.Body.String())
	}
	q, ok, err = srv.queue.Get(userID)
	if err != nil || !ok || q.Current != "pq-b" || q.CurrentIndex != 1 {
		t.Fatalf("expected current=pq-b idx=1, got ok=%v current=%q idx=%d err=%v", ok, q.Current, q.CurrentIndex, err)
	}

	// 3. Revoke libB: getPlayQueue must drop pq-b AND must not leak pq-b in Current.
	if err := srv.store.Users.SetUserLibraryAccess(ctx, userID, []int{libA}); err != nil {
		t.Fatalf("SetUserLibraryAccess: %v", err)
	}
	q, ok, err = srv.queue.Get(userID)
	if err != nil || !ok || len(q.Entry) != 1 || q.Entry[0].ID != "pq-a" || q.Current != "pq-a" || q.CurrentIndex != 0 {
		t.Fatalf("post-revoke queue = %+v (ok=%v err=%v), want Entry=[pq-a] Current=pq-a CurrentIndex=0", q, ok, err)
	}

	// 4. Desynced DB row (CurrentIndex=0 pointing at pq-a while CurrentID=pq-b is revoked):
	// cold QueueManager.Get must detect mismatch and fall back to pq-a instead of leaking pq-b.
	if err := srv.store.Interactions.UpsertPlayQueue(ctx, &db.PlayQueueModel{
		UserID:       userID,
		CurrentID:    "pq-b",
		CurrentIndex: 0,
		EntryIDsJSON: `["pq-a","pq-b"]`,
		ChangedAt:    now,
	}); err != nil {
		t.Fatalf("UpsertPlayQueue desync: %v", err)
	}
	coldQM := NewQueueManager()
	coldQM.SetStore(srv.store)
	q, ok, err = coldQM.Get(userID)
	if err != nil || !ok || len(q.Entry) != 1 || q.Current != "pq-a" || q.CurrentIndex != 0 {
		t.Fatalf("desynced DB row = %+v (ok=%v err=%v), want Current=pq-a CurrentIndex=0", q, ok, err)
	}

	// 5. All entries revoked (only pq-b in DB row): cold QueueManager.Get must clear Current.
	if err := srv.store.Interactions.UpsertPlayQueue(ctx, &db.PlayQueueModel{
		UserID:       userID,
		CurrentID:    "pq-b",
		CurrentIndex: 0,
		EntryIDsJSON: `["pq-b"]`,
		ChangedAt:    now,
	}); err != nil {
		t.Fatalf("UpsertPlayQueue all-revoked: %v", err)
	}
	coldQM2 := NewQueueManager()
	coldQM2.SetStore(srv.store)
	q, ok, err = coldQM2.Get(userID)
	if err != nil || !ok || len(q.Entry) != 0 || q.Current != "" || q.CurrentIndex != 0 {
		t.Fatalf("all-revoked DB row = %+v (ok=%v err=%v), want Entry=[] Current=\"\" CurrentIndex=0", q, ok, err)
	}
}

func TestQueueManagerDBErrorAndLibGenTOCTOU(t *testing.T) {
	srv := newTestServer(t)
	ctx := context.Background()

	userID, _, libA := seedLibraryUser(t, srv, "qmerruser", false)
	libB, err := srv.store.Scanner.UpsertLibrary(ctx, "TOCTOU Lib B", "/toctou-b")
	if err != nil {
		t.Fatalf("UpsertLibrary B: %v", err)
	}
	if err := srv.store.Users.GrantLibraryAccess(ctx, userID, libB); err != nil {
		t.Fatalf("GrantLibraryAccess: %v", err)
	}

	now := time.Now().UTC()
	for _, tr := range []*db.TrackModel{
		{
			ID: "qe-a", LibraryID: sql.NullInt64{Int64: int64(libA), Valid: true},
			FolderID: "/a", Path: "/a/qe-a.flac", Title: "QE A", Artist: "A", Album: "A", AlbumArtist: "A",
			Suffix: "flac", Size: 1000, Duration: 120, CreatedAt: sql.NullTime{Time: now, Valid: true}, BirthTime: sql.NullTime{Time: now, Valid: true}, Lyrics: []byte("[]"),
		},
		{
			ID: "qe-b", LibraryID: sql.NullInt64{Int64: int64(libB), Valid: true},
			FolderID: "/b", Path: "/b/qe-b.flac", Title: "QE B", Artist: "B", Album: "B", AlbumArtist: "B",
			Suffix: "flac", Size: 1000, Duration: 120, CreatedAt: sql.NullTime{Time: now, Valid: true}, BirthTime: sql.NullTime{Time: now, Valid: true}, Lyrics: []byte("[]"),
		},
	} {
		if err := srv.store.Tracks.CreateTrack(ctx, tr); err != nil {
			t.Fatalf("CreateTrack(%s): %v", tr.ID, err)
		}
	}

	// 1. TOCTOU: capture libGen before hydration, then revoke libB before SaveWithLibGen.
	// QueueManager.Get must detect the stale libGen and re-hydrate without qe-b.
	preRevokeGen := srv.libAccessGen()
	entries, err := srv.hydrateTracksByIDs(ctx, userID, []string{"qe-a", "qe-b"})
	if err != nil || len(entries) != 2 {
		t.Fatalf("hydrateTracksByIDs: len=%d err=%v", len(entries), err)
	}
	if err := srv.store.Users.SetUserLibraryAccess(ctx, userID, []int{libA}); err != nil {
		t.Fatalf("SetUserLibraryAccess: %v", err)
	}
	if err := srv.queue.SaveWithLibGen(userID, &types.PlayQueue{
		Current:      "qe-b",
		CurrentIndex: 1,
		Changed:      now.Format(time.RFC3339),
		Entry:        entries,
	}, preRevokeGen); err != nil {
		t.Fatalf("SaveWithLibGen: %v", err)
	}

	q, ok, err := srv.queue.Get(userID)
	if err != nil || !ok || len(q.Entry) != 1 || q.Entry[0].ID != "qe-a" || q.Current != "qe-a" {
		t.Fatalf("post-TOCTOU queue = %+v (ok=%v err=%v), want Entry=[qe-a] Current=qe-a", q, ok, err)
	}

	// 2. DB error on GetPlayQueue/GetTracksByIDs during cold Get must return (nil, false, err) and NOT poison the cache.
	coldQM := NewQueueManager()
	coldQM.SetStore(srv.store)
	if err := srv.store.ReadDB().Close(); err != nil {
		t.Fatalf("close ReadDB: %v", err)
	}
	if q, ok, err := coldQM.Get(userID); err == nil || ok || q != nil {
		t.Fatalf("cold Get with closed ReadDB = (%+v, %v, %v), want (nil, false, non-nil err)", q, ok, err)
	}
	coldQM.mu.RLock()
	_, cached := coldQM.queues[userID]
	coldQM.mu.RUnlock()
	if cached {
		t.Fatalf("expected failed cold Get not to poison QueueManager cache")
	}
}

func TestQueueManagerDBWriteAndReadErrorPropagation(t *testing.T) {
	srv := newTestServer(t)
	ctx := context.Background()

	userID, apiKey, libA := seedLibraryUser(t, srv, "qmdbpropuser", false)
	now := time.Now().UTC()
	for _, tr := range []*db.TrackModel{
		{
			ID: "qp-1", LibraryID: sql.NullInt64{Int64: int64(libA), Valid: true},
			FolderID: "/a", Path: "/a/qp-1.flac", Title: "QP 1", Artist: "A", Album: "A", AlbumArtist: "A",
			Suffix: "flac", Size: 1000, Duration: 120, CreatedAt: sql.NullTime{Time: now, Valid: true}, BirthTime: sql.NullTime{Time: now, Valid: true}, Lyrics: []byte("[]"),
		},
		{
			ID: "qp-2", LibraryID: sql.NullInt64{Int64: int64(libA), Valid: true},
			FolderID: "/a", Path: "/a/qp-2.flac", Title: "QP 2", Artist: "A", Album: "A", AlbumArtist: "A",
			Suffix: "flac", Size: 1000, Duration: 120, CreatedAt: sql.NullTime{Time: now, Valid: true}, BirthTime: sql.NullTime{Time: now, Valid: true}, Lyrics: []byte("[]"),
		},
	} {
		if err := srv.store.Tracks.CreateTrack(ctx, tr); err != nil {
			t.Fatalf("CreateTrack(%s): %v", tr.ID, err)
		}
	}

	// No queue yet -> Get returns (nil, false, nil).
	if q, ok, err := srv.queue.Get(userID); err != nil || ok || q != nil {
		t.Fatalf("empty Get = (%+v, %v, %v), want (nil, false, nil)", q, ok, err)
	}

	// Seed an initial valid queue.
	w := callRestEndpoint(t, srv, "/rest/savePlayQueue.view", "id=qp-1&current=qp-1", apiKey)
	if !strings.Contains(w.Body.String(), `"status":"ok"`) {
		t.Fatalf("initial savePlayQueue: %s", w.Body.String())
	}

	// Drop play_queue table so DB reads/writes on play_queue fail while auth & track queries keep working.
	if _, err := srv.store.DB().ExecContext(ctx, `DROP TABLE play_queue`); err != nil {
		t.Fatalf("DROP TABLE play_queue: %v", err)
	}

	// 1. SaveWithLibGen DB write failure returns error and leaves memory unchanged.
	if err := srv.queue.SaveWithLibGen(userID, &types.PlayQueue{
		Current:      "qp-2",
		CurrentIndex: 0,
		Changed:      now.Format(time.RFC3339),
		Entry:        []types.Child{{ID: "qp-2"}},
	}, srv.libAccessGen()); err == nil {
		t.Fatal("expected SaveWithLibGen to return error on DB write failure")
	}
	q, ok, err := srv.queue.Get(userID)
	if err != nil || !ok || len(q.Entry) != 1 || q.Entry[0].ID != "qp-1" {
		t.Fatalf("memory state mutated after failed SaveWithLibGen: (%+v, %v, %v), want [qp-1]", q, ok, err)
	}

	// 2. Clear DB delete failure returns error and leaves memory unchanged.
	if err := srv.queue.Clear(userID); err == nil {
		t.Fatal("expected Clear to return error on DB delete failure")
	}
	q, ok, err = srv.queue.Get(userID)
	if err != nil || !ok || len(q.Entry) != 1 || q.Entry[0].ID != "qp-1" {
		t.Fatalf("memory state mutated after failed Clear: (%+v, %v, %v), want [qp-1]", q, ok, err)
	}

	// 3. HTTP save/clear handlers propagate DB write errors as ErrGeneric (status: failed).
	for _, tc := range []struct {
		endpoint string
		query    string
	}{
		{"/rest/savePlayQueue.view", "id=qp-2&current=qp-2"},
		{"/rest/savePlayQueue.view", ""},
		{"/rest/savePlayQueueByIndex.view", "id=qp-2&currentIndex=0"},
		{"/rest/savePlayQueueByIndex.view", ""},
	} {
		w := callRestEndpoint(t, srv, tc.endpoint, tc.query, apiKey)
		if !strings.Contains(w.Body.String(), `"status":"failed"`) {
			t.Fatalf("%s (%q) on DB write error: expected failed, got %s", tc.endpoint, tc.query, w.Body.String())
		}
	}

	// 4. Cold Get returns DB read error (not (nil, false, nil)) and HTTP get handlers return failed.
	coldQM := NewQueueManager()
	coldQM.SetStore(srv.store)
	if q, ok, err := coldQM.Get(userID); err == nil || ok || q != nil {
		t.Fatalf("cold Get on DB read error = (%+v, %v, %v), want (nil, false, non-nil err)", q, ok, err)
	}
	srv.queue = coldQM
	for _, endpoint := range []string{"/rest/getPlayQueue.view", "/rest/getPlayQueueByIndex.view"} {
		w := callRestEndpoint(t, srv, endpoint, "", apiKey)
		if !strings.Contains(w.Body.String(), `"status":"failed"`) {
			t.Fatalf("%s on DB read error: expected failed, got %s", endpoint, w.Body.String())
		}
	}
}

func TestPlayQueueByIndexFilteredRemap(t *testing.T) {
	srv := newTestServer(t)
	ctx := context.Background()

	userID, apiKey, libA := seedLibraryUser(t, srv, "pqidxuser", false)
	libB, err := srv.store.Scanner.UpsertLibrary(ctx, "Private PQIdx Lib", "/priv-pqidx")
	if err != nil {
		t.Fatalf("UpsertLibrary B: %v", err)
	}

	now := time.Now().UTC()
	for _, tr := range []*db.TrackModel{
		{
			ID: "pqi-1", LibraryID: sql.NullInt64{Int64: int64(libA), Valid: true},
			FolderID: "/a", Path: "/a/pqi-1.flac", Title: "PQI 1", Artist: "A", Album: "A", AlbumArtist: "A",
			Suffix: "flac", Size: 1000, Duration: 120, CreatedAt: sql.NullTime{Time: now, Valid: true}, BirthTime: sql.NullTime{Time: now, Valid: true}, Lyrics: []byte("[]"),
		},
		{
			ID: "pqi-2", LibraryID: sql.NullInt64{Int64: int64(libA), Valid: true},
			FolderID: "/a", Path: "/a/pqi-2.flac", Title: "PQI 2", Artist: "A", Album: "A", AlbumArtist: "A",
			Suffix: "flac", Size: 1000, Duration: 120, CreatedAt: sql.NullTime{Time: now, Valid: true}, BirthTime: sql.NullTime{Time: now, Valid: true}, Lyrics: []byte("[]"),
		},
		{
			ID: "pqi-3", LibraryID: sql.NullInt64{Int64: int64(libA), Valid: true},
			FolderID: "/a", Path: "/a/pqi-3.flac", Title: "PQI 3", Artist: "A", Album: "A", AlbumArtist: "A",
			Suffix: "flac", Size: 1000, Duration: 120, CreatedAt: sql.NullTime{Time: now, Valid: true}, BirthTime: sql.NullTime{Time: now, Valid: true}, Lyrics: []byte("[]"),
		},
		{
			ID: "pqi-secret", LibraryID: sql.NullInt64{Int64: int64(libB), Valid: true},
			FolderID: "/b", Path: "/b/pqi-secret.flac", Title: "PQI Secret", Artist: "B", Album: "B", AlbumArtist: "B",
			Suffix: "flac", Size: 1000, Duration: 120, CreatedAt: sql.NullTime{Time: now, Valid: true}, BirthTime: sql.NullTime{Time: now, Valid: true}, Lyrics: []byte("[]"),
		},
	} {
		if err := srv.store.Tracks.CreateTrack(ctx, tr); err != nil {
			t.Fatalf("CreateTrack(%s): %v", tr.ID, err)
		}
	}

	cases := []struct {
		name        string
		query       string
		wantIDs     []string
		wantIdx     int
		wantCurrent string
	}{
		{
			name:        "filtered first item remaps to next surviving track",
			query:       "id=pqi-secret&id=pqi-1&id=pqi-2&id=pqi-3&currentIndex=0",
			wantIDs:     []string{"pqi-1", "pqi-2", "pqi-3"},
			wantIdx:     0,
			wantCurrent: "pqi-1",
		},
		{
			name:        "filtered middle item remaps to next surviving track",
			query:       "id=pqi-1&id=pqi-secret&id=pqi-2&id=pqi-3&currentIndex=1",
			wantIDs:     []string{"pqi-1", "pqi-2", "pqi-3"},
			wantIdx:     1,
			wantCurrent: "pqi-2",
		},
		{
			name:        "filtered last item clamps to last surviving track",
			query:       "id=pqi-1&id=pqi-2&id=pqi-secret&currentIndex=2",
			wantIDs:     []string{"pqi-1", "pqi-2"},
			wantIdx:     1,
			wantCurrent: "pqi-2",
		},
		{
			name:        "all items filtered clears current",
			query:       "id=pqi-secret&id=no-such-track&currentIndex=0",
			wantIDs:     []string{},
			wantIdx:     0,
			wantCurrent: "",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := callRestEndpoint(t, srv, "/rest/savePlayQueueByIndex.view", tc.query, apiKey)
			if !strings.Contains(w.Body.String(), `"status":"ok"`) {
				t.Fatalf("savePlayQueueByIndex failed: %s", w.Body.String())
			}
			q, ok, err := srv.queue.Get(userID)
			if err != nil || !ok {
				t.Fatalf("expected saved queue to exist, got ok=%v err=%v", ok, err)
			}
			if len(q.Entry) != len(tc.wantIDs) {
				t.Fatalf("entry count = %d, want %d", len(q.Entry), len(tc.wantIDs))
			}
			for i, wantID := range tc.wantIDs {
				if q.Entry[i].ID != wantID {
					t.Fatalf("entry[%d].ID = %q, want %q", i, q.Entry[i].ID, wantID)
				}
			}
			if q.CurrentIndex != tc.wantIdx || q.Current != tc.wantCurrent {
				t.Fatalf("got CurrentIndex=%d Current=%q, want CurrentIndex=%d Current=%q",
					q.CurrentIndex, q.Current, tc.wantIdx, tc.wantCurrent)
			}
		})
	}
}

func TestQueueManagerConcurrentGetClearSaveAndRevocation(t *testing.T) {
	srv := newTestServer(t)
	ctx := context.Background()

	userID, _, libA := seedLibraryUser(t, srv, "qmconcuser", false)
	libB, err := srv.store.Scanner.UpsertLibrary(ctx, "Conc Lib B", "/conc-b")
	if err != nil {
		t.Fatalf("UpsertLibrary B: %v", err)
	}
	if err := srv.store.Users.GrantLibraryAccess(ctx, userID, libB); err != nil {
		t.Fatalf("GrantLibraryAccess: %v", err)
	}

	now := time.Now().UTC()
	for _, tr := range []*db.TrackModel{
		{
			ID: "qc-a", LibraryID: sql.NullInt64{Int64: int64(libA), Valid: true},
			FolderID: "/a", Path: "/a/qc-a.flac", Title: "QC A", Artist: "A", Album: "A", AlbumArtist: "A",
			Suffix: "flac", Size: 1000, Duration: 120, CreatedAt: sql.NullTime{Time: now, Valid: true}, BirthTime: sql.NullTime{Time: now, Valid: true}, Lyrics: []byte("[]"),
		},
		{
			ID: "qc-b", LibraryID: sql.NullInt64{Int64: int64(libB), Valid: true},
			FolderID: "/b", Path: "/b/qc-b.flac", Title: "QC B", Artist: "B", Album: "B", AlbumArtist: "B",
			Suffix: "flac", Size: 1000, Duration: 120, CreatedAt: sql.NullTime{Time: now, Valid: true}, BirthTime: sql.NullTime{Time: now, Valid: true}, Lyrics: []byte("[]"),
		},
	} {
		if err := srv.store.Tracks.CreateTrack(ctx, tr); err != nil {
			t.Fatalf("CreateTrack(%s): %v", tr.ID, err)
		}
	}

	preRevokeGen := srv.libAccessGen()
	bothEntries, err := srv.hydrateTracksByIDs(ctx, userID, []string{"qc-a", "qc-b"})
	if err != nil || len(bothEntries) != 2 {
		t.Fatalf("hydrateTracksByIDs: len=%d err=%v", len(bothEntries), err)
	}

	var wg sync.WaitGroup
	const iters = 40

	// Concurrent Get callers.
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < iters; i++ {
				_, _, _ = srv.queue.Get(userID)
			}
		}()
	}

	// Concurrent SaveWithLibGen callers (both fresh and stale libGen).
	for g := 0; g < 2; g++ {
		stale := g == 1
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < iters; i++ {
				lg := srv.libAccessGen()
				if stale {
					lg = preRevokeGen
				}
				_ = srv.queue.SaveWithLibGen(userID, &types.PlayQueue{
					Current:      "qc-b",
					CurrentIndex: 1,
					Changed:      now.Format(time.RFC3339),
					Entry:        bothEntries,
				}, lg)
			}
		}()
	}

	// Concurrent Clear callers.
	for g := 0; g < 2; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < iters; i++ {
				_ = srv.queue.Clear(userID)
			}
		}()
	}

	// Concurrent library access revocations/grants.
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < iters/2; i++ {
			_ = srv.store.Users.SetUserLibraryAccess(ctx, userID, []int{libA})
			_ = srv.store.Users.SetUserLibraryAccess(ctx, userID, []int{libA, libB})
		}
	}()

	wg.Wait()

	// Final deterministic checks:
	// 1. Revoke libB and save with stale preRevokeGen -> Get must re-hydrate without qc-b.
	if err := srv.store.Users.SetUserLibraryAccess(ctx, userID, []int{libA}); err != nil {
		t.Fatalf("final SetUserLibraryAccess: %v", err)
	}
	if err := srv.queue.SaveWithLibGen(userID, &types.PlayQueue{
		Current:      "qc-b",
		CurrentIndex: 1,
		Changed:      now.Format(time.RFC3339),
		Entry:        bothEntries,
	}, preRevokeGen); err != nil {
		t.Fatalf("final SaveWithLibGen: %v", err)
	}

	q, ok, err := srv.queue.Get(userID)
	if err != nil || !ok || len(q.Entry) != 1 || q.Entry[0].ID != "qc-a" || q.Current != "qc-a" {
		t.Fatalf("post-revoke Get = (%+v, %v, %v), want Entry=[qc-a] Current=qc-a", q, ok, err)
	}

	// 2. Clear must delete both memory and DB so a subsequent Get does not resurrect old rows.
	if err := srv.queue.Clear(userID); err != nil {
		t.Fatalf("final Clear: %v", err)
	}
	if q, ok, err := srv.queue.Get(userID); err != nil || ok || q != nil {
		t.Fatalf("post-Clear Get = (%+v, %v, %v), want (nil, false, nil)", q, ok, err)
	}
}
