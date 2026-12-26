package server

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/pulsar-dt/onzoku/internal/db"
	"github.com/pulsar-dt/onzoku/internal/subsonic"
	"github.com/pulsar-dt/onzoku/internal/transcode"
	"github.com/pulsar-dt/onzoku/internal/types"
)

func TestRound1Audit_SharedSessionQueueInjectionAndFindOwner(t *testing.T) {
	srv := newTestServer(t)
	defer srv.Shutdown()

	ctx := context.Background()
	privLibDir := t.TempDir()
	pubLibDir := t.TempDir()
	privLibID, err := srv.store.Scanner.UpsertLibrary(ctx, "PrivateLib", privLibDir)
	if err != nil {
		t.Fatalf("upsert private lib: %v", err)
	}
	pubLibID, err := srv.store.Scanner.UpsertLibrary(ctx, "PublicLib", pubLibDir)
	if err != nil {
		t.Fatalf("upsert public lib: %v", err)
	}

	alice, err := srv.store.Users.GetUserByUsername(ctx, "alice")
	if err != nil || alice == nil {
		t.Fatalf("get alice: %v", err)
	}
	// Restrict alice to only pubLibID (grant pubLibID, revoke privLibID if needed).
	if err := srv.store.Users.GrantLibraryAccess(ctx, alice.ID, pubLibID); err != nil {
		t.Fatalf("grant alice pub lib: %v", err)
	}
	admin, err := srv.store.Users.GetUserByUsername(ctx, "admin")
	if err != nil || admin == nil {
		t.Fatalf("get admin: %v", err)
	}
	if err := srv.store.Users.RevokeLibraryAccessForAllExcept(ctx, privLibID, admin.ID); err != nil {
		t.Fatalf("revoke priv lib: %v", err)
	}

	secretID := "secret-admin-track"
	pubID := "shared-public-track"
	for _, tr := range []*db.TrackModel{
		{
			ID:        secretID,
			LibraryID: sql.NullInt64{Int64: int64(privLibID), Valid: true},
			Path:      filepath.Join(privLibDir, "secret.mp3"),
			Title:     "Secret Track",
			Artist:    "Admin",
			Album:     "Private",
			Suffix:    "mp3",
			Lyrics:    []byte("[]"),
		},
		{
			ID:        pubID,
			LibraryID: sql.NullInt64{Int64: int64(pubLibID), Valid: true},
			Path:      filepath.Join(pubLibDir, "public.mp3"),
			Title:     "Public Track",
			Artist:    "Everyone",
			Album:     "Public",
			Suffix:    "mp3",
			Lyrics:    []byte("[]"),
		},
	} {
		if err := srv.store.Tracks.CreateTrack(ctx, tr); err != nil {
			t.Fatalf("create track %s: %v", tr.ID, err)
		}
	}

	router := srv.Router()
	postJSON := func(path, auth string, body any) *httptest.ResponseRecorder {
		t.Helper()
		var buf bytes.Buffer
		_ = json.NewEncoder(&buf).Encode(body)
		url := "http://localhost" + path
		if auth != "" {
			url += "?" + auth + "&v=1.16.1&c=test&f=json"
		}
		req := httptest.NewRequest(http.MethodPost, url, &buf)
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		return w
	}

	adminAuth := "u=admin&p=password"
	aliceAuth := "u=alice&p=wonderland"

	createRec := postJSON("/rest/onzoku/sessions/create", adminAuth, map[string]any{
		"name":        "Room",
		"deviceId":    "admin-dev",
		"deviceName":  "Admin",
		"queue":       []string{pubID},
		"allowOthers": true,
		"guestAccess": GuestAccessQueue,
	})
	if createRec.Code != http.StatusOK {
		t.Fatalf("create: %d %s", createRec.Code, createRec.Body.String())
	}
	var created struct {
		Session SharedSession `json:"session"`
	}
	_ = json.Unmarshal(createRec.Body.Bytes(), &created)
	sess := created.Session

	// Enable shareable + queue access.
	_ = postJSON("/rest/onzoku/sessions/command", adminAuth, map[string]any{
		"sessionId":   sess.ID,
		"command":     "setShareable",
		"allowOthers": true,
		"guestAccess": GuestAccessQueue,
	})

	// Alice joins.
	joinRec := postJSON("/rest/onzoku/sessions/join", aliceAuth, map[string]any{
		"joinCode":   sess.JoinCode,
		"deviceId":   "alice-dev",
		"deviceName": "Alice",
	})
	if joinRec.Code != http.StatusOK {
		t.Fatalf("alice join: %d %s", joinRec.Code, joinRec.Body.String())
	}

	// Alice cannot inject admin's private track via enqueue or setQueue.
	for _, cmd := range []string{"enqueue", "setQueue"} {
		rec := postJSON("/rest/onzoku/sessions/command", aliceAuth, map[string]any{
			"sessionId": sess.ID,
			"command":   cmd,
			"trackIds":  []string{secretID},
		})
		if rec.Code != http.StatusForbidden {
			t.Fatalf("alice %s secret track: got %d, want 403 (body=%s)", cmd, rec.Code, rec.Body.String())
		}
	}

	// Alice CAN re-queue or setQueue with a track already in the session queue.
	recOK := postJSON("/rest/onzoku/sessions/command", aliceAuth, map[string]any{
		"sessionId": sess.ID,
		"command":   "setQueue",
		"trackIds":  []string{pubID},
	})
	if recOK.Code != http.StatusOK {
		t.Fatalf("alice setQueue existing track: got %d, want 200 (body=%s)", recOK.Code, recOK.Body.String())
	}

	// FindSessionTrackOwner must NOT fall back to OwnerUsername for an unrecorded track
	// when trackOwners map is present.
	srv.sharedSessions.mu.Lock()
	entry := srv.sharedSessions.sessions[sess.ID]
	entry.session.Queue = append(entry.session.Queue, secretID)
	srv.sharedSessions.mu.Unlock()

	if owner, ok := srv.sharedSessions.FindSessionTrackOwner("alice", secretID); ok || owner != "" {
		t.Fatalf("FindSessionTrackOwner for unrecorded track = (%q, %v), want (\"\", false)", owner, ok)
	}
	if owner, ok := srv.sharedSessions.FindSessionTrackOwner("alice", pubID); !ok || owner != "admin" {
		t.Fatalf("FindSessionTrackOwner for recorded track = (%q, %v), want (\"admin\", true)", owner, ok)
	}
}

func TestRound1Audit_SharedPlaylistCoverArtAccess(t *testing.T) {
	srv := newTestServer(t)
	defer srv.Shutdown()

	ctx := context.Background()
	admin, _ := srv.store.Users.GetUserByUsername(ctx, "admin")
	alice, _ := srv.store.Users.GetUserByUsername(ctx, "alice")
	// Create bob via Subsonic createUser so password auth works over HTTP.
	router := srv.Router()
	createBobReq := httptest.NewRequest(http.MethodGet, "http://localhost/rest/createUser.view?username=bob&password=bobpassword&email=bob@example.com&u=admin&p=password&v=1.16.1&c=test&f=json", nil)
	createBobRec := httptest.NewRecorder()
	router.ServeHTTP(createBobRec, createBobReq)
	if createBobRec.Code != http.StatusOK {
		t.Fatalf("create bob via API: status=%d body=%s", createBobRec.Code, createBobRec.Body.String())
	}
	bob, err := srv.store.Users.GetUserByUsername(ctx, "bob")
	if err != nil || bob == nil {
		t.Fatalf("lookup bob: %v", err)
	}

	pl := &db.PlaylistModel{
		ID:      "shared-pl-1",
		Name:    "Shared Private Playlist",
		OwnerID: admin.ID,
		Public:  false,
	}
	if err := srv.store.Playlists.CreatePlaylist(ctx, pl, nil); err != nil {
		t.Fatalf("create playlist: %v", err)
	}
	if err := srv.store.Playlists.SetAllowedUsers(ctx, pl.ID, []string{alice.ID}); err != nil {
		t.Fatalf("set allowed users: %v", err)
	}

	// Place a custom PNG cover for this playlist.
	coverDir := filepath.Join(srv.config.DataDir, "covers", "playlists")
	if err := os.MkdirAll(coverDir, 0o755); err != nil {
		t.Fatalf("mkdir covers: %v", err)
	}
	pngBytes := []byte{
		0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A,
		0x00, 0x00, 0x00, 0x0D, 0x49, 0x48, 0x44, 0x52,
		0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
		0x08, 0x02, 0x00, 0x00, 0x00, 0x90, 0x77, 0x53,
		0xDE, 0x00, 0x00, 0x00, 0x0C, 0x49, 0x44, 0x41,
		0x54, 0x08, 0xD7, 0x63, 0xF8, 0xCF, 0xC0, 0x00,
		0x00, 0x03, 0x01, 0x01, 0x00, 0x18, 0xDD, 0x8D,
		0xB0, 0x00, 0x00, 0x00, 0x00, 0x49, 0x45, 0x4E,
		0x44, 0xAE, 0x42, 0x60, 0x82,
	}
	coverPath := filepath.Join(coverDir, "pl-"+pl.ID+".png")
	if err := os.WriteFile(coverPath, pngBytes, 0o644); err != nil {
		t.Fatalf("write cover: %v", err)
	}

	// resolveCoverPath allows alice (IsAllowedUser) and denies bob.
	if got := srv.resolveCoverPath(ctx, alice.ID, "pl-"+pl.ID, ""); got != coverPath {
		t.Fatalf("resolveCoverPath(alice) = %q, want %q", got, coverPath)
	}
	if got := srv.resolveCoverPath(ctx, bob.ID, "pl-"+pl.ID, ""); got != "" {
		t.Fatalf("resolveCoverPath(bob) = %q, want empty", got)
	}

	// servePlaylistCover via HTTP allows alice and denies bob.
	aliceReq := httptest.NewRequest(http.MethodGet, "http://localhost/rest/getCoverArt.view?id=pl-"+pl.ID+"&u=alice&p=wonderland&v=1.16.1&c=test&f=json", nil)
	aliceRec := httptest.NewRecorder()
	router.ServeHTTP(aliceRec, aliceReq)
	if aliceRec.Code != http.StatusOK || !bytes.Equal(aliceRec.Body.Bytes(), pngBytes) {
		t.Fatalf("alice getCoverArt: status=%d len=%d", aliceRec.Code, aliceRec.Body.Len())
	}

	bobReq := httptest.NewRequest(http.MethodGet, "http://localhost/rest/getCoverArt.view?id=pl-"+pl.ID+"&u=bob&p=bobpassword&v=1.16.1&c=test&f=json", nil)
	bobRec := httptest.NewRecorder()
	router.ServeHTTP(bobRec, bobReq)
	if !bytes.Contains(bobRec.Body.Bytes(), []byte(`"code":50`)) {
		t.Fatalf("bob getCoverArt expected ErrUnauthorized (50), got status=%d body=%s", bobRec.Code, bobRec.Body.String())
	}
}

func TestRound1Audit_BuildSongTagUpdatesCommentAndTotals(t *testing.T) {
	strPtr := func(s string) *string { return &s }
	intPtr := func(i int) *int { return &i }

	existing := map[string][]string{
		"TRACKNUMBER": {"3/12"},
		"TRACKTOTAL":  {"12"},
		"TOTALTRACKS": {"12"},
		"DISCNUMBER":  {"1/2"},
		"DISCTOTAL":   {"2"},
		"TOTALDISCS":  {"2"},
		"COMMENT":     {"old"},
		"DESCRIPTION": {"old"},
	}

	// Setting comment writes both COMMENT and DESCRIPTION.
	u1 := buildSongTagUpdates(songTagUpdateRequest{
		Comment: strPtr("new note"),
	}, existing)
	if got := u1["COMMENT"]; len(got) != 1 || got[0] != "new note" {
		t.Fatalf("COMMENT = %v, want [new note]", got)
	}
	if got := u1["DESCRIPTION"]; len(got) != 1 || got[0] != "new note" {
		t.Fatalf("DESCRIPTION = %v, want [new note]", got)
	}

	// Clearing comment clears both COMMENT and DESCRIPTION.
	u2 := buildSongTagUpdates(songTagUpdateRequest{
		Comment: strPtr(""),
	}, existing)
	if got, ok := u2["COMMENT"]; !ok || len(got) != 0 {
		t.Fatalf("clear COMMENT = %v (ok=%v), want empty slice", got, ok)
	}
	if got, ok := u2["DESCRIPTION"]; !ok || len(got) != 0 {
		t.Fatalf("clear DESCRIPTION = %v (ok=%v), want empty slice", got, ok)
	}

	// Setting trackTotal <= 0 while track > 0 clears TRACKTOTAL and TOTALTRACKS.
	u3 := buildSongTagUpdates(songTagUpdateRequest{
		Track:      intPtr(3),
		TrackTotal: intPtr(0),
		Disc:       intPtr(1),
		DiscTotal:  intPtr(0),
	}, existing)
	if got := u3["TRACKNUMBER"]; len(got) != 1 || got[0] != "3" {
		t.Fatalf("TRACKNUMBER = %v, want [3]", got)
	}
	for _, k := range []string{"TRACKTOTAL", "TOTALTRACKS", "DISCTOTAL", "TOTALDISCS"} {
		if got, ok := u3[k]; !ok || len(got) != 0 {
			t.Fatalf("expected %s to be cleared, got %v (ok=%v)", k, got, ok)
		}
	}
}

func TestRound1Audit_SweepStaleTmpIncludesHLS(t *testing.T) {
	dir := t.TempDir()
	hlsRoot := filepath.Join(dir, "hls")
	staleTmp := filepath.Join(hlsRoot, ".tmp-stale-123")
	freshTmp := filepath.Join(hlsRoot, ".tmp-fresh-456")
	doneDir := filepath.Join(hlsRoot, "0123456789abcdef-0123456789abcdef")

	for _, d := range []string{staleTmp, freshTmp, doneDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}
	payload := bytes.Repeat([]byte("A"), 2048)
	if err := os.WriteFile(filepath.Join(doneDir, "seg_00000.ts"), payload, 0o644); err != nil {
		t.Fatalf("write seg: %v", err)
	}
	oldTime := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(staleTmp, oldTime, oldTime); err != nil {
		t.Fatalf("chtimes staleTmp: %v", err)
	}

	tc := newTranscoder("ffmpeg", dir, 100, 1, nil)
	if _, err := os.Stat(staleTmp); !os.IsNotExist(err) {
		t.Fatalf("expected stale HLS tmp dir to be removed, stat err=%v", err)
	}
	if _, err := os.Stat(freshTmp); err != nil {
		t.Fatalf("expected fresh HLS tmp dir to remain, stat err=%v", err)
	}
	if got := tc.approxBytes.Load(); got != int64(len(payload)) {
		t.Fatalf("approxBytes = %d, want %d", got, len(payload))
	}
}

func TestRound1Audit_TranscodeDecisionAliasesAndLosslessFlacFallback(t *testing.T) {
	srv := newTestServer(t)
	defer srv.Shutdown()

	// Ensure a lossless flac profile exists and ffmpeg is considered ready.
	ctx := context.Background()
	if err := srv.store.Transcode.CreateProfile(ctx, &db.TranscodeProfile{
		ID:      "flac-lossless",
		Format:  "flac",
		BitRate: 0,
		Enabled: true,
	}); err != nil {
		t.Fatalf("create flac profile: %v", err)
	}
	srv.transcoder.ffmpegOnce.Do(func() {})
	srv.transcoder.ffmpegFound = true

	// 1. Container alias normalization: m4a track matches client direct-play container "m4a" (and "mp4").
	m4aTrack := &db.TrackModel{
		ID:       "tr-m4a",
		Suffix:   "m4a",
		BitRate:  256,
		Channels: 2,
	}
	infoAlias := &types.ClientInfo{
		DirectPlayProfiles: []types.DirectPlayProfile{
			{
				Protocols:   []string{"http"},
				Containers:  []string{"m4a"},
				AudioCodecs: []string{"aac"},
			},
		},
	}
	req := httptest.NewRequest(http.MethodPost, "/rest/getTranscodeDecision.view?mediaId=tr-m4a&mediaType=song", nil)
	req = req.WithContext(subsonic.NewContext(req.Context(), &types.User{ID: "u1", Username: "u1"}, nil))
	_ = req.ParseForm()
	dec := srv.decideTranscode(req, m4aTrack, infoAlias)
	if !dec.CanDirectPlay {
		t.Fatalf("expected CanDirectPlay=true for m4a container alias, got false")
	}

	// 2. Lossless flac fallback when userMaxBitRate == 0 and client only accepts flac transcoding.
	wavTrack := &db.TrackModel{
		ID:       "tr-wav",
		Suffix:   "wav",
		BitDepth: 16,
		BitRate:  1411,
		Channels: 2,
	}
	infoFlacOnly := &types.ClientInfo{
		TranscodingProfiles: []types.TranscodingProfile{
			{Protocol: "http", Container: "flac", AudioCodec: "flac"},
		},
	}
	decFlac := srv.decideTranscode(req, wavTrack, infoFlacOnly)
	if !decFlac.CanTranscode || decFlac.TranscodeStream == nil || decFlac.TranscodeStream.Codec != "flac" {
		t.Fatalf("expected lossless flac transcode fallback, got %+v", decFlac)
	}

	// 3. When userMaxBitRate > 0, lossless flac fallback must NOT be picked.
	reqCapped := httptest.NewRequest(http.MethodPost, "/rest/getTranscodeDecision.view?mediaId=tr-wav&mediaType=song", nil)
	reqCapped = reqCapped.WithContext(subsonic.NewContext(reqCapped.Context(), &types.User{ID: "u2", Username: "u2", MaxBitRate: 128}, nil))
	_ = reqCapped.ParseForm()
	decCapped := srv.decideTranscode(reqCapped, wavTrack, infoFlacOnly)
	if decCapped.CanTranscode {
		t.Fatalf("expected CanTranscode=false for flac-only client when userMaxBitRate > 0, got %+v", decCapped)
	}

	// Verify CodecForTrack is used (sanity check on ALAC 16-bit m4a).
	if got := transcode.CodecForTrack("m4a", 16); got != "alac" {
		t.Fatalf("CodecForTrack(m4a, 16) = %q, want alac", got)
	}
}
