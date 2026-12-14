package server

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/pulsar-dt/onzoku/internal/db"
	"github.com/pulsar-dt/onzoku/internal/subsonic"
)

func TestPlaybackManagerScrobbleThreshold(t *testing.T) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	pm := NewPlaybackManager()
	pm.now = func() time.Time { return now }

	const userID = "u-1"
	const track3m = "t-3m"
	const dur3m = int64(180_000) // 3m -> threshold 90s

	// 1. Short skip (< 90s) must NOT scrobble.
	pm.Report(userID, track3m, "song", playbackStateStarting, 0, 1.0, false, false, dur3m)
	pm.Report(userID, track3m, "song", playbackStatePlaying, 0, 1.0, false, false, dur3m)
	now = now.Add(10 * time.Second)
	sess := pm.Report(userID, track3m, "song", playbackStateStopped, 10_000, 1.0, false, false, dur3m)
	if sess.shouldScrobble() {
		t.Fatalf("short skip should not scrobble: playedMS=%d", sess.playedMS)
	}

	// 2. Seeking forward near the end does NOT satisfy threshold.
	pm.Report(userID, track3m, "song", playbackStateStarting, 0, 1.0, false, false, dur3m)
	pm.Report(userID, track3m, "song", playbackStatePlaying, 0, 1.0, false, false, dur3m)
	now = now.Add(5 * time.Second)
	pm.Report(userID, track3m, "song", playbackStatePlaying, 170_000, 1.0, false, false, dur3m)
	now = now.Add(5 * time.Second)
	sess = pm.Report(userID, track3m, "song", playbackStateStopped, 175_000, 1.0, false, false, dur3m)
	if sess.playedMS != 10_000 || sess.shouldScrobble() {
		t.Fatalf("seek should not fake played time: playedMS=%d shouldScrobble=%v", sess.playedMS, sess.shouldScrobble())
	}

	// 3. Accumulated across pause/resume >= 90s DOES scrobble (paused time excluded).
	pm.Report(userID, track3m, "song", playbackStateStarting, 0, 1.0, false, false, dur3m)
	pm.Report(userID, track3m, "song", playbackStatePlaying, 0, 1.0, false, false, dur3m)
	now = now.Add(50 * time.Second)
	pm.Report(userID, track3m, "song", playbackStatePaused, 50_000, 1.0, false, false, dur3m)
	now = now.Add(120 * time.Second) // paused for 2m: must not count
	pm.Report(userID, track3m, "song", playbackStatePlaying, 50_000, 1.0, false, false, dur3m)
	now = now.Add(45 * time.Second)
	sess = pm.Report(userID, track3m, "song", playbackStateStopped, 95_000, 1.0, false, false, dur3m)
	if sess.playedMS != 95_000 || !sess.shouldScrobble() {
		t.Fatalf("expected scrobble after 95s played, got playedMS=%d shouldScrobble=%v", sess.playedMS, sess.shouldScrobble())
	}

	// 4. Duplicate stopped event must NOT scrobble again.
	now = now.Add(2 * time.Second)
	dup := pm.Report(userID, track3m, "song", playbackStateStopped, 95_000, 1.0, false, false, dur3m)
	if dup.shouldScrobble() {
		t.Fatalf("duplicate stop should not re-scrobble: playedMS=%d", dup.playedMS)
	}

	// 5. ignoreScrobble=true suppresses scrobble even when played >= threshold.
	pm.Report(userID, track3m, "song", playbackStateStarting, 0, 1.0, true, true, dur3m)
	pm.Report(userID, track3m, "song", playbackStatePlaying, 0, 1.0, false, false, dur3m)
	now = now.Add(100 * time.Second)
	sess = pm.Report(userID, track3m, "song", playbackStateStopped, 100_000, 1.0, false, false, dur3m)
	if sess.shouldScrobble() {
		t.Fatalf("ignoreScrobble=true should suppress scrobble")
	}

	// 6. Long track (10m = 600s) caps threshold at 240s (4m).
	const track10m = "t-10m"
	const dur10m = int64(600_000)
	pm.Report(userID, track10m, "song", playbackStateStarting, 0, 1.0, false, false, dur10m)
	pm.Report(userID, track10m, "song", playbackStatePlaying, 0, 1.0, false, false, dur10m)
	now = now.Add(239 * time.Second)
	sess = pm.Report(userID, track10m, "song", playbackStateStopped, 239_000, 1.0, false, false, dur10m)
	if sess.shouldScrobble() {
		t.Fatalf("239s on 10m track should not scrobble")
	}
	pm.Report(userID, track10m, "song", playbackStateStarting, 0, 1.0, false, false, dur10m)
	pm.Report(userID, track10m, "song", playbackStatePlaying, 0, 1.0, false, false, dur10m)
	now = now.Add(240 * time.Second)
	sess = pm.Report(userID, track10m, "song", playbackStateStopped, 240_000, 1.0, false, false, dur10m)
	if !sess.shouldScrobble() {
		t.Fatalf("240s on 10m track should scrobble")
	}

	// 7. Unknown duration (<= 0) uses 30s fallback threshold.
	const trackUnknown = "t-unk"
	pm.Report(userID, trackUnknown, "song", playbackStateStarting, 0, 1.0, false, false, 0)
	pm.Report(userID, trackUnknown, "song", playbackStatePlaying, 0, 1.0, false, false, 0)
	now = now.Add(29 * time.Second)
	sess = pm.Report(userID, trackUnknown, "song", playbackStateStopped, 29_000, 1.0, false, false, 0)
	if sess.shouldScrobble() {
		t.Fatalf("29s with unknown duration should not scrobble")
	}
	pm.Report(userID, trackUnknown, "song", playbackStateStarting, 0, 1.0, false, false, 0)
	pm.Report(userID, trackUnknown, "song", playbackStatePlaying, 0, 1.0, false, false, 0)
	now = now.Add(30 * time.Second)
	sess = pm.Report(userID, trackUnknown, "song", playbackStateStopped, 30_000, 1.0, false, false, 0)
	if !sess.shouldScrobble() {
		t.Fatalf("30s with unknown duration should scrobble")
	}
}

func TestReportPlaybackHandlerScrobbleThreshold(t *testing.T) {
	srv := newTestServer(t)
	userID, apiKey, libID := seedLibraryUser(t, srv, "scrobbler", false)

	ctx := context.Background()
	now := time.Date(2026, 1, 1, 15, 0, 0, 0, time.UTC)
	srv.playback.now = func() time.Time { return now }

	// Seed a 180-second track (threshold = 90s).
	artistID := subsonic.GenerateID()
	if err := srv.store.Scanner.UpsertArtist(ctx, artistID, "Artist", "Artist"); err != nil {
		t.Fatal(err)
	}
	albumID := subsonic.GenerateID()
	if err := srv.store.Scanner.CreateAlbum(ctx, albumID, libID, "Album", "Album"); err != nil {
		t.Fatal(err)
	}
	trackID := "t-" + subsonic.GenerateID()
	tm := &db.TrackModel{
		ID: trackID, LibraryID: sql.NullInt64{Int64: int64(libID), Valid: true},
		FolderID: "/lib/album", Path: "/lib/album/" + trackID + ".flac",
		Title: "Three Minute Song", Artist: "Artist",
		ArtistID: sql.NullString{String: artistID, Valid: true},
		Album:    "Album", AlbumID: sql.NullString{String: albumID, Valid: true},
		AlbumArtist: "Artist", Genre: "Pop", Year: 2024, TrackNumber: 1, DiscNumber: 1,
		SortTitle: "Three Minute Song", SortName: "Three Minute Song",
		DisplayArtist: "Artist", DisplayAlbumArtist: "Artist",
		Suffix: "flac", Size: 5000, Duration: 180.0, BitRate: 900,
		SampleRate: 44100, Channels: 2, BitDepth: 16,
		BirthTime: sql.NullTime{Time: now, Valid: true}, Lyrics: []byte("[]"),
	}
	if err := srv.store.Tracks.CreateTrack(ctx, tm); err != nil {
		t.Fatal(err)
	}

	report := func(state string, posMS string, ignore string) {
		t.Helper()
		form := url.Values{
			"mediaId":    {trackID},
			"mediaType":  {"song"},
			"state":      {state},
			"positionMs": {posMS},
		}
		if ignore != "" {
			form.Set("ignoreScrobble", ignore)
		}
		req, _ := http.NewRequest(http.MethodPost, "http://localhost/rest/reportPlayback.view?"+testQS+"&apiKey="+apiKey, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		srv.Router().ServeHTTP(w, req)
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"ok"`) {
			t.Fatalf("reportPlayback(%s) = %d %q", state, w.Code, w.Body.String())
		}
	}

	playCount := func() int {
		t.Helper()
		stats, err := srv.store.Interactions.GetTrackStats(ctx, userID, trackID)
		if err != nil {
			t.Fatal(err)
		}
		if stats == nil {
			return 0
		}
		return stats.PlayCount
	}

	// Short skip (10s < 90s): no scrobble.
	report("starting", "0", "")
	report("playing", "0", "")
	now = now.Add(10 * time.Second)
	report("stopped", "10000", "")
	if got := playCount(); got != 0 {
		t.Fatalf("playCount after short skip = %d, want 0", got)
	}

	// Played >= 90s with ignoreScrobble=true: no scrobble.
	report("starting", "0", "true")
	report("playing", "0", "")
	now = now.Add(100 * time.Second)
	report("stopped", "100000", "")
	if got := playCount(); got != 0 {
		t.Fatalf("playCount with ignoreScrobble=true = %d, want 0", got)
	}

	// Played >= 90s across pause/resume: scrobbles once.
	report("starting", "0", "")
	report("playing", "0", "")
	now = now.Add(60 * time.Second)
	report("paused", "60000", "")
	now = now.Add(60 * time.Second)
	report("playing", "60000", "")
	now = now.Add(35 * time.Second)
	report("stopped", "95000", "")
	if got := playCount(); got != 1 {
		t.Fatalf("playCount after 95s played = %d, want 1", got)
	}

	// Explicit /rest/scrobble.view still works independently.
	resp := callREST(t, srv, http.MethodGet, "scrobble.view?"+testQS+"&apiKey="+apiKey+"&id="+trackID+"&submission=true")
	if resp.Status != "ok" {
		t.Fatalf("scrobble.view = %+v", resp)
	}
	if got := playCount(); got != 2 {
		t.Fatalf("playCount after /rest/scrobble = %d, want 2", got)
	}
}
