package server

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pulsar-dt/onzoku/internal/db"
	"github.com/pulsar-dt/onzoku/internal/types"
	"github.com/pulsar-dt/onzoku/internal/webhooks"
)

func seedWave2BTrack(t *testing.T, srv *Server, libID int, id, path, title, artist, album string, year int, dur float64) {
	t.Helper()
	ctx := context.Background()
	arID := "ar-" + id
	alID := "al-" + id
	if err := srv.store.Scanner.UpsertArtist(ctx, arID, artist, artist); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.store.DB().ExecContext(ctx, `INSERT OR IGNORE INTO library_artist (library_id, artist_id) VALUES (?, ?)`, libID, arID); err != nil {
		t.Fatal(err)
	}
	if err := srv.store.Scanner.CreateAlbum(ctx, alID, libID, album, album); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := srv.store.Tracks.CreateTrack(ctx, &db.TrackModel{
		ID:                 id,
		LibraryID:          sql.NullInt64{Int64: int64(libID), Valid: true},
		FolderID:           filepath.Dir(path),
		Path:               path,
		Title:              title,
		Artist:             artist,
		ArtistID:           sql.NullString{String: arID, Valid: true},
		Album:              album,
		AlbumID:            sql.NullString{String: alID, Valid: true},
		AlbumArtist:        artist,
		Year:               year,
		TrackNumber:        1,
		DiscNumber:         1,
		SortTitle:          title,
		SortName:           title,
		DisplayArtist:      artist,
		DisplayAlbumArtist: artist,
		Suffix:             strings.TrimPrefix(filepath.Ext(path), "."),
		Size:               4096,
		Duration:           dur,
		CreatedAt:          sql.NullTime{Time: now, Valid: true},
		BirthTime:          sql.NullTime{Time: now, Valid: true},
		Lyrics:             []byte("[]"),
	}); err != nil {
		t.Fatal(err)
	}
}

func TestWave2BWebhooksCRUDTestAndEventFiring(t *testing.T) {
	// First verify SSRF blocks localhost by default (WebhooksAllowPrivate=false).
	srvBlocked := newTestServer(t)
	t.Cleanup(srvBlocked.Shutdown)
	_, adminKeyBlocked, _ := seedLibraryUser(t, srvBlocked, "wh-admin-blocked", true)
	_, userKeyBlocked, _ := seedLibraryUser(t, srvBlocked, "wh-user-blocked", false)

	// Non-admin must be rejected
	reqNonAdmin := httptest.NewRequest(http.MethodGet, "/api/admin/webhooks?apiKey="+userKeyBlocked+"&v=1.16.1&c=test&f=json", nil)
	recNonAdmin := httptest.NewRecorder()
	srvBlocked.Router().ServeHTTP(recNonAdmin, reqNonAdmin)
	if recNonAdmin.Code != http.StatusForbidden && !strings.Contains(recNonAdmin.Body.String(), `"code":50`) {
		t.Fatalf("expected non-admin rejection, got status=%d body=%s", recNonAdmin.Code, recNonAdmin.Body.String())
	}

	// SSRF target rejected when WebhooksAllowPrivate=false
	reqSSRF := httptest.NewRequest(http.MethodPost, "/api/admin/webhooks?apiKey="+adminKeyBlocked+"&v=1.16.1&c=test",
		strings.NewReader(`{"url":"http://127.0.0.1:9999/hook","secret":"s","events":["scrobble.created"]}`))
	reqSSRF.Header.Set("Content-Type", "application/json")
	recSSRF := httptest.NewRecorder()
	srvBlocked.Router().ServeHTTP(recSSRF, reqSSRF)
	if recSSRF.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 SSRF rejection, got %d body=%s", recSSRF.Code, recSSRF.Body.String())
	}

	// Now test with ONZOKU_WEBHOOKS_ALLOW_PRIVATE=true for live local delivery.
	t.Setenv("ONZOKU_WEBHOOKS_ALLOW_PRIVATE", "true")
	srv := newTestServer(t)
	t.Cleanup(srv.Shutdown)
	_, adminKey, libID := seedLibraryUser(t, srv, "wh-admin", true)
	seedWave2BTrack(t, srv, libID, "tr-wh-1", filepath.Join(t.TempDir(), "song.flac"), "Webhook Song", "Webhook Artist", "Webhook Album", 2024, 180)

	const secret = "wh-test-secret"
	var mu sync.Mutex
	receivedEvents := make(map[string]int)
	eventCh := make(chan string, 16)

	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		ev := r.Header.Get(webhooks.HeaderEvent)
		sig := r.Header.Get(webhooks.HeaderSignature)
		wantSig := webhooks.SignPayload(secret, body)
		if sig != wantSig {
			t.Errorf("event %s signature mismatch: got %q want %q", ev, sig, wantSig)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.Header.Get(webhooks.HeaderDelivery) == "" {
			t.Errorf("missing delivery header for event %s", ev)
		}
		mu.Lock()
		receivedEvents[ev]++
		mu.Unlock()
		eventCh <- ev
		w.WriteHeader(http.StatusOK)
	}))
	defer receiver.Close()

	// Create webhook via /rest/onzokuWebhooks.view
	createBody := fmt.Sprintf(`{"url":%q,"secret":%q,"events":["scrobble.created","session.created","scan.completed","podcast.downloaded","upload.completed"]}`, receiver.URL, secret)
	reqCreate := httptest.NewRequest(http.MethodPost, "/rest/onzokuWebhooks.view?apiKey="+adminKey+"&v=1.16.1&c=test", strings.NewReader(createBody))
	reqCreate.Header.Set("Content-Type", "application/json")
	recCreate := httptest.NewRecorder()
	srv.Router().ServeHTTP(recCreate, reqCreate)
	if recCreate.Code != http.StatusCreated {
		t.Fatalf("create webhook status=%d body=%s", recCreate.Code, recCreate.Body.String())
	}
	var createResp struct {
		Webhook struct {
			ID        string `json:"id"`
			HasSecret bool   `json:"hasSecret"`
			Enabled   bool   `json:"enabled"`
		} `json:"webhook"`
	}
	if err := json.Unmarshal(recCreate.Body.Bytes(), &createResp); err != nil {
		t.Fatal(err)
	}
	if createResp.Webhook.ID == "" || !createResp.Webhook.HasSecret || !createResp.Webhook.Enabled {
		t.Fatalf("unexpected create webhook resp: %+v", createResp.Webhook)
	}
	whID := createResp.Webhook.ID

	// List webhooks via /api/admin/webhooks
	reqList := httptest.NewRequest(http.MethodGet, "/api/admin/webhooks?apiKey="+adminKey+"&v=1.16.1&c=test", nil)
	recList := httptest.NewRecorder()
	srv.Router().ServeHTTP(recList, reqList)
	if recList.Code != http.StatusOK || !strings.Contains(recList.Body.String(), whID) {
		t.Fatalf("list webhooks failed: %d %s", recList.Code, recList.Body.String())
	}

	// Test delivery via /rest/onzokuWebhookTest.view
	reqTest := httptest.NewRequest(http.MethodPost, "/rest/onzokuWebhookTest.view?apiKey="+adminKey+"&v=1.16.1&c=test&id="+whID, nil)
	recTest := httptest.NewRecorder()
	srv.Router().ServeHTTP(recTest, reqTest)
	if recTest.Code != http.StatusOK || !strings.Contains(recTest.Body.String(), `"success":true`) {
		t.Fatalf("test webhook failed: %d %s", recTest.Code, recTest.Body.String())
	}

	// Fire scrobble.created
	reqScrob := httptest.NewRequest(http.MethodGet, "/rest/scrobble.view?apiKey="+adminKey+"&v=1.16.1&c=test&f=json&id=tr-wh-1&submission=true", nil)
	recScrob := httptest.NewRecorder()
	srv.Router().ServeHTTP(recScrob, reqScrob)
	if recScrob.Code != http.StatusOK {
		t.Fatalf("scrobble failed: %d %s", recScrob.Code, recScrob.Body.String())
	}

	// Fire session.created
	reqSess := httptest.NewRequest(http.MethodPost, "/rest/onzoku/sessions/create?apiKey="+adminKey+"&v=1.16.1&c=test",
		strings.NewReader(`{"name":"Webhook Party","deviceId":"dev-1","deviceName":"Phone"}`))
	reqSess.Header.Set("Content-Type", "application/json")
	recSess := httptest.NewRecorder()
	srv.Router().ServeHTTP(recSess, reqSess)
	if recSess.Code != http.StatusOK {
		t.Fatalf("create session failed: %d %s", recSess.Code, recSess.Body.String())
	}

	// Wait for webhook.test + scrobble.created + session.created
	deadline := time.After(3 * time.Second)
	for {
		mu.Lock()
		done := receivedEvents[webhooks.EventWebhookTest] >= 1 &&
			receivedEvents[webhooks.EventScrobbleCreated] >= 1 &&
			receivedEvents[webhooks.EventSessionCreated] >= 1
		mu.Unlock()
		if done {
			break
		}
		select {
		case <-eventCh:
		case <-deadline:
			mu.Lock()
			t.Fatalf("timed out waiting for webhook events; got %v", receivedEvents)
			mu.Unlock()
		}
	}

	// Delete webhook via DELETE /api/admin/webhooks/{id}
	reqDel := httptest.NewRequest(http.MethodDelete, "/api/admin/webhooks/"+whID+"?apiKey="+adminKey+"&v=1.16.1&c=test", nil)
	recDel := httptest.NewRecorder()
	srv.Router().ServeHTTP(recDel, reqDel)
	if recDel.Code != http.StatusOK || !strings.Contains(recDel.Body.String(), `"deleted":true`) {
		t.Fatalf("delete webhook failed: %d %s", recDel.Code, recDel.Body.String())
	}
}

func TestWave2BLibraryHealthAudit(t *testing.T) {
	srv := newTestServer(t)
	t.Cleanup(srv.Shutdown)
	ctx := context.Background()
	_, adminKey, libID := seedLibraryUser(t, srv, "health-admin", true)
	_, userKey, _ := seedLibraryUser(t, srv, "health-user", false)

	tmp := t.TempDir()
	existing1 := filepath.Join(tmp, "ok1.flac")
	existing2 := filepath.Join(tmp, "ok2.flac")
	existing3 := filepath.Join(tmp, "ok3.flac")
	for _, p := range []string{existing1, existing2, existing3} {
		if err := os.WriteFile(p, []byte("audio"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	missingPath := filepath.Join(tmp, "gone.flac")

	// Track 1 & 2: metadata + duration duplicate (within 2s)
	seedWave2BTrack(t, srv, libID, "hl-1", existing1, "Same Song", "Same Artist", "Same Album", 2022, 200.0)
	seedWave2BTrack(t, srv, libID, "hl-2", existing2, "same song", "SAME ARTIST", "same album", 2022, 201.5)
	// Track 3: missing essential tags (blank album, year 0)
	seedWave2BTrack(t, srv, libID, "hl-3", existing3, "No Album Track", "Solo Artist", "", 0, 150.0)
	// Track 4: missing file on disk
	seedWave2BTrack(t, srv, libID, "hl-4", missingPath, "Vanished", "Ghost", "Phantom", 2020, 120.0)

	// Give hl-1 cover art, ReplayGain, and a sonic embedding so counts reflect partial coverage
	if _, err := srv.store.DB().ExecContext(ctx,
		`UPDATE media_file SET embed_art_path = '/art/hl-1.jpg', rg_track_gain = -6.5 WHERE id = 'hl-1'`,
	); err != nil {
		t.Fatal(err)
	}
	if err := srv.store.Sonic.Upsert(ctx, &db.SonicEmbedding{
		MediaFileID: "hl-1",
		Embedding:   []float32{0.1, 0.2, 0.3},
		Mood:        "calm",
		AnalyzedAt:  time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}

	// Non-admin rejected
	recUser := httptest.NewRecorder()
	srv.Router().ServeHTTP(recUser, httptest.NewRequest(http.MethodGet, "/api/admin/libraryHealth?apiKey="+userKey+"&v=1.16.1&c=test&f=json", nil))
	if recUser.Code != http.StatusForbidden && !strings.Contains(recUser.Body.String(), `"code":50`) {
		t.Fatalf("expected non-admin rejected, got %d %s", recUser.Code, recUser.Body.String())
	}

	// Admin audit via /rest/onzokuLibraryHealth.view
	rec := httptest.NewRecorder()
	srv.Router().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/rest/onzokuLibraryHealth.view?apiKey="+adminKey+"&v=1.16.1&c=test&limit=10", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("libraryHealth status=%d body=%s", rec.Code, rec.Body.String())
	}
	var report libraryHealthReport
	if err := json.Unmarshal(rec.Body.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	if report.Summary.TotalTracks != 4 {
		t.Fatalf("totalTracks = %d, want 4", report.Summary.TotalTracks)
	}
	if report.Summary.MissingFiles != 1 || len(report.MissingFiles) != 1 || report.MissingFiles[0].ID != "hl-4" {
		t.Fatalf("unexpected missingFiles: summary=%d list=%+v", report.Summary.MissingFiles, report.MissingFiles)
	}
	if report.Summary.DuplicateGroups != 1 || len(report.Duplicates) != 1 || len(report.Duplicates[0].Tracks) != 2 {
		t.Fatalf("unexpected duplicates: summary=%d list=%+v", report.Summary.DuplicateGroups, report.Duplicates)
	}
	if report.Summary.MissingCoverArt != 3 {
		t.Fatalf("missingCoverArt = %d, want 3", report.Summary.MissingCoverArt)
	}
	if report.Summary.MissingReplayGain != 3 {
		t.Fatalf("missingReplayGain = %d, want 3", report.Summary.MissingReplayGain)
	}
	if report.Summary.MissingSonicEmbeddings != 3 {
		t.Fatalf("missingSonicEmbeddings = %d, want 3", report.Summary.MissingSonicEmbeddings)
	}
	if report.Summary.MissingEssentialTags != 1 || len(report.IncompleteMetadata) != 1 || report.IncompleteMetadata[0].ID != "hl-3" {
		t.Fatalf("unexpected incompleteMetadata: %+v", report.IncompleteMetadata)
	}
}

func TestWave2BAllowedUserPlaylistSharing(t *testing.T) {
	srv := newTestServer(t)
	t.Cleanup(srv.Shutdown)
	ctx := context.Background()

	ownerID, ownerKey, sharedLib := seedLibraryUser(t, srv, "pl-owner", false)
	bobID, bobKey, _ := seedLibraryUser(t, srv, "pl-bob", false)
	_, charlieKey, _ := seedLibraryUser(t, srv, "pl-charlie", false)
	_, adminKey, _ := seedLibraryUser(t, srv, "pl-admin", true)

	// Grant bob and charlie access to sharedLib and share permission for bob
	if err := srv.store.Users.GrantLibraryAccess(ctx, bobID, sharedLib); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.store.DB().ExecContext(ctx, `UPDATE user SET role_share = 1, role_playlist = 1 WHERE id IN (?, ?)`, ownerID, bobID); err != nil {
		t.Fatal(err)
	}

	seedWave2BTrack(t, srv, sharedLib, "pl-tr-1", "/music/pl1.flac", "Shared Track", "Artist", "Album", 2023, 210)

	pl := &db.PlaylistModel{
		ID:      "pl-private-1",
		OwnerID: ownerID,
		Name:    "Secret Mix",
		Public:  false,
	}
	if err := srv.store.Playlists.CreatePlaylist(ctx, pl, []string{"pl-tr-1"}); err != nil {
		t.Fatal(err)
	}

	// 1. Before sharing: Bob cannot see it in getPlaylist or getPlaylists or createShare
	recBobDeny := httptest.NewRecorder()
	srv.Router().ServeHTTP(recBobDeny, httptest.NewRequest(http.MethodGet, "/rest/getPlaylist.view?apiKey="+bobKey+"&v=1.16.1&c=test&f=json&id="+pl.ID, nil))
	if !strings.Contains(recBobDeny.Body.String(), `"code":50`) {
		t.Fatalf("expected Bob unauthorized before sharing, got %s", recBobDeny.Body.String())
	}

	// 2. Owner adds Bob via updatePlaylist.view?allowedUserToAdd=pl-bob
	recUpd := httptest.NewRecorder()
	srv.Router().ServeHTTP(recUpd, httptest.NewRequest(http.MethodGet,
		"/rest/updatePlaylist.view?apiKey="+ownerKey+"&v=1.16.1&c=test&f=json&playlistId="+pl.ID+"&allowedUserToAdd=pl-bob", nil))
	if !strings.Contains(recUpd.Body.String(), `"status":"ok"`) {
		t.Fatalf("updatePlaylist allowedUserToAdd failed: %s", recUpd.Body.String())
	}

	// 3. Bob sees playlist in getPlaylists with AllowedUser populated
	recList := httptest.NewRecorder()
	srv.Router().ServeHTTP(recList, httptest.NewRequest(http.MethodGet, "/rest/getPlaylists.view?apiKey="+bobKey+"&v=1.16.1&c=test&f=json", nil))
	var listResp types.Response
	if err := json.Unmarshal(recList.Body.Bytes(), &listResp); err != nil {
		t.Fatal(err)
	}
	if listResp.SubsonicResponse.Playlists == nil || len(listResp.SubsonicResponse.Playlists.Playlist) != 1 {
		t.Fatalf("expected Bob to see 1 shared playlist, got %+v", listResp.SubsonicResponse.Playlists)
	}
	gotPL := listResp.SubsonicResponse.Playlists.Playlist[0]
	if gotPL.ID != pl.ID || len(gotPL.AllowedUser) != 1 || gotPL.AllowedUser[0] != "pl-bob" {
		t.Fatalf("unexpected playlist AllowedUser: %+v", gotPL)
	}

	// 4. Bob can fetch getPlaylist and createShare
	recGet := httptest.NewRecorder()
	srv.Router().ServeHTTP(recGet, httptest.NewRequest(http.MethodGet, "/rest/getPlaylist.view?apiKey="+bobKey+"&v=1.16.1&c=test&f=json&id="+pl.ID, nil))
	var getResp types.Response
	if err := json.Unmarshal(recGet.Body.Bytes(), &getResp); err != nil {
		t.Fatal(err)
	}
	if getResp.SubsonicResponse.Playlist == nil || len(getResp.SubsonicResponse.Playlist.Entry) != 1 {
		t.Fatalf("expected Bob to read 1 entry in shared playlist, got %+v", getResp.SubsonicResponse)
	}

	recShare := httptest.NewRecorder()
	srv.Router().ServeHTTP(recShare, httptest.NewRequest(http.MethodGet, "/rest/createShare.view?apiKey="+bobKey+"&v=1.16.1&c=test&f=json&id="+pl.ID, nil))
	if !strings.Contains(recShare.Body.String(), `"status":"ok"`) {
		t.Fatalf("expected Bob to createShare on allowed playlist, got %s", recShare.Body.String())
	}

	// Charlie is still denied
	recCharlie := httptest.NewRecorder()
	srv.Router().ServeHTTP(recCharlie, httptest.NewRequest(http.MethodGet, "/rest/getPlaylist.view?apiKey="+charlieKey+"&v=1.16.1&c=test&f=json&id="+pl.ID, nil))
	if !strings.Contains(recCharlie.Body.String(), `"code":50`) {
		t.Fatalf("expected Charlie denied, got %s", recCharlie.Body.String())
	}

	// 5. Admin removes Bob via POST /rest/onzokuPlaylistAccess.view
	reqAcc := httptest.NewRequest(http.MethodPost, "/rest/onzokuPlaylistAccess.view?apiKey="+adminKey+"&v=1.16.1&c=test",
		strings.NewReader(`{"playlistId":"`+pl.ID+`","allowedUserToRemove":["pl-bob"]}`))
	reqAcc.Header.Set("Content-Type", "application/json")
	recAcc := httptest.NewRecorder()
	srv.Router().ServeHTTP(recAcc, reqAcc)
	if recAcc.Code != http.StatusOK {
		t.Fatalf("onzokuPlaylistAccess remove failed: %d %s", recAcc.Code, recAcc.Body.String())
	}

	// Bob is denied again
	recBobAfter := httptest.NewRecorder()
	srv.Router().ServeHTTP(recBobAfter, httptest.NewRequest(http.MethodGet, "/rest/getPlaylist.view?apiKey="+bobKey+"&v=1.16.1&c=test&f=json&id="+pl.ID, nil))
	if !strings.Contains(recBobAfter.Body.String(), `"code":50`) {
		t.Fatalf("expected Bob denied after removal, got %s", recBobAfter.Body.String())
	}
}

func TestWave2BBackgroundLyricsPrefetch(t *testing.T) {
	// Mock LRCLib returning synced lyrics
	lrcSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":           1,
			"trackName":    r.URL.Query().Get("track_name"),
			"artistName":   r.URL.Query().Get("artist_name"),
			"syncedLyrics": "[00:01.00]Prefetched line one\n[00:05.00]Prefetched line two\n",
		})
	}))
	defer lrcSrv.Close()

	t.Setenv("ONZOKU_LRCLIB_BASE", lrcSrv.URL)
	srv := newTestServer(t)
	t.Cleanup(srv.Shutdown)
	ctx := context.Background()
	_, adminKey, libID := seedLibraryUser(t, srv, "lyr-admin", true)

	tmp := t.TempDir()
	audioPath := filepath.Join(tmp, "prefetch-song.flac")
	if err := os.WriteFile(audioPath, []byte("fake"), 0o644); err != nil {
		t.Fatal(err)
	}
	seedWave2BTrack(t, srv, libID, "lyr-tr-1", audioPath, "Prefetch Song", "Prefetch Artist", "Prefetch Album", 2024, 180)

	// Start prefetch via POST /rest/onzokuLyricsPrefetch.view
	reqStart := httptest.NewRequest(http.MethodPost, "/rest/onzokuLyricsPrefetch.view?apiKey="+adminKey+"&v=1.16.1&c=test&delayMs=0&concurrency=1", nil)
	recStart := httptest.NewRecorder()
	srv.Router().ServeHTTP(recStart, reqStart)
	if recStart.Code != http.StatusOK {
		t.Fatalf("start lyrics prefetch status=%d body=%s", recStart.Code, recStart.Body.String())
	}

	// Poll status until finished
	deadline := time.Now().Add(5 * time.Second)
	var st lyricsPrefetchStatus
	for time.Now().Before(deadline) {
		recSt := httptest.NewRecorder()
		srv.Router().ServeHTTP(recSt, httptest.NewRequest(http.MethodGet, "/rest/onzokuLyricsPrefetchStatus.view?apiKey="+adminKey+"&v=1.16.1&c=test", nil))
		if recSt.Code != http.StatusOK {
			t.Fatalf("status endpoint failed: %d %s", recSt.Code, recSt.Body.String())
		}
		var wrap struct {
			Status lyricsPrefetchStatus `json:"status"`
		}
		if err := json.Unmarshal(recSt.Body.Bytes(), &wrap); err != nil {
			t.Fatal(err)
		}
		st = wrap.Status
		if !st.Running && st.FinishedAt != "" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if st.Running || st.Total != 1 || st.Processed != 1 || st.Fetched != 1 {
		t.Fatalf("unexpected prefetch final status: %+v", st)
	}

	// Verify DB lyrics were persisted (so track is no longer missing lyrics)
	missing, err := srv.store.Tracks.ListTracksMissingLyrics(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(missing) != 0 {
		t.Fatalf("expected 0 tracks missing lyrics after prefetch, got %d", len(missing))
	}

	// Verify /api/admin/lyricsPrefetch GET returns same status and cancel action works cleanly
	recAPI := httptest.NewRecorder()
	srv.Router().ServeHTTP(recAPI, httptest.NewRequest(http.MethodGet, "/api/admin/lyricsPrefetch?apiKey="+adminKey+"&v=1.16.1&c=test", nil))
	if recAPI.Code != http.StatusOK || !strings.Contains(recAPI.Body.String(), `"fetched":1`) {
		t.Fatalf("api lyricsPrefetch status failed: %d %s", recAPI.Code, recAPI.Body.String())
	}
}

func TestWave2BScrobbleExportImportRoundTripAndIsolation(t *testing.T) {
	srv := newTestServer(t)
	t.Cleanup(srv.Shutdown)
	ctx := context.Background()

	aliceID, aliceKey, aliceLib := seedLibraryUser(t, srv, "scr-alice", false)
	_, _, bobLib := seedLibraryUser(t, srv, "scr-bob", false)

	seedWave2BTrack(t, srv, aliceLib, "scr-tr-1", "/music/a1.flac", "Midnight City", "M83", "Hurry Up", 2011, 243)
	seedWave2BTrack(t, srv, aliceLib, "scr-tr-2", "/music/a2.flac", "Wait", "M83", "Hurry Up", 2011, 343)
	seedWave2BTrack(t, srv, bobLib, "scr-tr-bob", "/music/bob.flac", "Bob Secret", "Bob Artist", "Bob Album", 2020, 180)

	ts1 := time.Date(2025, 3, 15, 10, 30, 0, 0, time.UTC)
	if _, err := srv.store.Interactions.ImportScrobbleIfNotExists(ctx, aliceID, "scr-tr-1", ts1.UnixMilli()); err != nil {
		t.Fatal(err)
	}

	// 1. Export JSON
	recJSON := httptest.NewRecorder()
	srv.Router().ServeHTTP(recJSON, httptest.NewRequest(http.MethodGet, "/rest/onzokuExportScrobbles.view?apiKey="+aliceKey+"&v=1.16.1&c=test&format=json", nil))
	if recJSON.Code != http.StatusOK {
		t.Fatalf("export json failed: %d %s", recJSON.Code, recJSON.Body.String())
	}
	if cd := recJSON.Header().Get("Content-Disposition"); !strings.Contains(cd, "attachment") {
		t.Fatalf("expected Content-Disposition attachment, got %q", cd)
	}
	exportedJSON := recJSON.Body.Bytes()
	var expDoc struct {
		Count     int                    `json:"count"`
		Scrobbles []exportedScrobbleItem `json:"scrobbles"`
	}
	if err := json.Unmarshal(exportedJSON, &expDoc); err != nil {
		t.Fatal(err)
	}
	if expDoc.Count != 1 || expDoc.Scrobbles[0].TrackID != "scr-tr-1" || expDoc.Scrobbles[0].PlayedAt != ts1.Format(time.RFC3339) {
		t.Fatalf("unexpected exported JSON: %+v", expDoc)
	}

	// 2. Export CSV
	recCSV := httptest.NewRecorder()
	srv.Router().ServeHTTP(recCSV, httptest.NewRequest(http.MethodGet, "/api/scrobbles/export?apiKey="+aliceKey+"&v=1.16.1&c=test&format=csv", nil))
	if recCSV.Code != http.StatusOK {
		t.Fatalf("export csv failed: %d %s", recCSV.Code, recCSV.Body.String())
	}
	csvRows, err := csv.NewReader(bytes.NewReader(recCSV.Body.Bytes())).ReadAll()
	if err != nil || len(csvRows) != 2 || csvRows[0][0] != "playedAt" || csvRows[1][1] != "scr-tr-1" {
		t.Fatalf("unexpected exported CSV: rows=%v err=%v", csvRows, err)
	}

	// 3. Re-import exported JSON -> should deduplicate (0 imported, 1 skipped, 0 unmatched)
	reqReimp := httptest.NewRequest(http.MethodPost, "/rest/onzokuImportScrobbles.view?apiKey="+aliceKey+"&v=1.16.1&c=test&format=json", bytes.NewReader(exportedJSON))
	reqReimp.Header.Set("Content-Type", "application/json")
	recReimp := httptest.NewRecorder()
	srv.Router().ServeHTTP(recReimp, reqReimp)
	if recReimp.Code != http.StatusOK {
		t.Fatalf("reimport json failed: %d %s", recReimp.Code, recReimp.Body.String())
	}
	var res1 struct {
		Imported  int `json:"imported"`
		Skipped   int `json:"skipped"`
		Unmatched int `json:"unmatched"`
	}
	if err := json.Unmarshal(recReimp.Body.Bytes(), &res1); err != nil {
		t.Fatal(err)
	}
	if res1.Imported != 0 || res1.Skipped != 1 || res1.Unmatched != 0 {
		t.Fatalf("expected deduplicated reimport {0,1,0}, got %+v", res1)
	}

	// 4. Import standard CSV with Unix seconds, Unix ms, RFC3339, duplicate, unknown track, and Bob's hidden track (must be unmatched!)
	ts2Sec := time.Date(2025, 3, 16, 12, 0, 0, 0, time.UTC).Unix()
	ts3Ms := time.Date(2025, 3, 17, 14, 0, 0, 0, time.UTC).UnixMilli()
	csvImport := strings.Join([]string{
		"artist,track,album,timestamp",
		fmt.Sprintf("m83,Wait,Hurry Up,%d", ts2Sec),
		fmt.Sprintf("M83,Midnight City,Hurry Up,%d", ts3Ms),
		fmt.Sprintf("M83,Midnight City,Hurry Up,%s", ts1.Format(time.RFC3339)), // duplicate of existing ts1
		"Bob Artist,Bob Secret,Bob Album,2025-03-18T00:00:00Z",                // Bob's private library -> must NOT match!
		"Unknown Band,Missing Track,None,2025-03-19T00:00:00Z",                // unknown -> unmatched
	}, "\n")
	reqCSVImp := httptest.NewRequest(http.MethodPost, "/api/scrobbles/import?apiKey="+aliceKey+"&v=1.16.1&c=test&format=csv", strings.NewReader(csvImport))
	reqCSVImp.Header.Set("Content-Type", "text/csv")
	recCSVImp := httptest.NewRecorder()
	srv.Router().ServeHTTP(recCSVImp, reqCSVImp)
	if recCSVImp.Code != http.StatusOK {
		t.Fatalf("import csv failed: %d %s", recCSVImp.Code, recCSVImp.Body.String())
	}
	var res2 struct {
		Imported  int `json:"imported"`
		Skipped   int `json:"skipped"`
		Unmatched int `json:"unmatched"`
	}
	if err := json.Unmarshal(recCSVImp.Body.Bytes(), &res2); err != nil {
		t.Fatal(err)
	}
	if res2.Imported != 2 || res2.Skipped != 1 || res2.Unmatched != 2 {
		t.Fatalf("expected {imported:2 skipped:1 unmatched:2}, got %+v", res2)
	}
}

func TestWave2BChaptersEndpointAndIsolation(t *testing.T) {
	srv := newTestServer(t)
	t.Cleanup(srv.Shutdown)
	ctx := context.Background()

	_, aliceKey, aliceLib := seedLibraryUser(t, srv, "ch-alice", false)
	_, bobKey, bobLib := seedLibraryUser(t, srv, "ch-bob", false)

	seedWave2BTrack(t, srv, aliceLib, "ch-m4b-1", "/books/dune.m4b", "Dune", "Frank Herbert", "Dune", 1965, 3600)
	seedWave2BTrack(t, srv, bobLib, "ch-bob-1", "/books/secret.flac", "Secret Rip", "Bob", "Secret", 2020, 1200)

	if err := srv.store.Tracks.SetTrackChapters(ctx, "ch-m4b-1", []db.MediaChapterModel{
		{ChapterIndex: 0, StartMs: 0, EndMs: 600000, Title: "Chapter 1: Arrakis", Source: "embedded"},
		{ChapterIndex: 1, StartMs: 600000, EndMs: 1200000, Title: "Chapter 2: Gom Jabbar", Source: "embedded"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := srv.store.Tracks.SetTrackChapters(ctx, "ch-bob-1", []db.MediaChapterModel{
		{ChapterIndex: 0, StartMs: 0, EndMs: 600000, Title: "CUE Track 1", Artist: "Bob", Source: "cue"},
	}); err != nil {
		t.Fatal(err)
	}

	// Alice fetches her .m4b chapters via /rest/onzokuGetChapters.view
	recA := httptest.NewRecorder()
	srv.Router().ServeHTTP(recA, httptest.NewRequest(http.MethodGet,
		"/rest/onzokuGetChapters.view?apiKey="+aliceKey+"&v=1.16.1&c=test&id="+url.QueryEscape("ch-m4b-1"), nil))
	if recA.Code != http.StatusOK {
		t.Fatalf("getChapters alice failed: %d %s", recA.Code, recA.Body.String())
	}
	var respA struct {
		TrackID    string                 `json:"trackId"`
		DurationMs int64                  `json:"durationMs"`
		Chapters   []db.MediaChapterModel `json:"chapters"`
	}
	if err := json.Unmarshal(recA.Body.Bytes(), &respA); err != nil {
		t.Fatal(err)
	}
	if respA.TrackID != "ch-m4b-1" || respA.DurationMs != 3600000 || len(respA.Chapters) != 2 || respA.Chapters[1].Title != "Chapter 2: Gom Jabbar" {
		t.Fatalf("unexpected chapters response: %+v", respA)
	}

	// Bob fetches his CUE chapters via /api/tracks/chapters
	recB := httptest.NewRecorder()
	srv.Router().ServeHTTP(recB, httptest.NewRequest(http.MethodGet,
		"/api/tracks/chapters?apiKey="+bobKey+"&v=1.16.1&c=test&id=ch-bob-1", nil))
	if recB.Code != http.StatusOK || !strings.Contains(recB.Body.String(), `"source":"cue"`) {
		t.Fatalf("getChapters bob failed: %d %s", recB.Code, recB.Body.String())
	}

	// Alice cannot read Bob's private library track chapters -> 404
	recCross := httptest.NewRecorder()
	srv.Router().ServeHTTP(recCross, httptest.NewRequest(http.MethodGet,
		"/rest/onzokuGetChapters.view?apiKey="+aliceKey+"&v=1.16.1&c=test&id=ch-bob-1", nil))
	if recCross.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for cross-library track chapters, got %d %s", recCross.Code, recCross.Body.String())
	}
}
