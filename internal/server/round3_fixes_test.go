package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"testing"
	"time"

	"github.com/rapidfuge/onzoku/internal/db"
	"github.com/rapidfuge/onzoku/internal/subsonic"
	"github.com/rapidfuge/onzoku/internal/types"
)

// R3-O2: Federated sessions must mirror ShowInDiscordRPC on both RegisterFederatedSession
// and UpdateFederatedState, fire onSessionUpdated immediately on registration, and allow
// onSessionUpdated to resolve federated tracks without deadlocking.
func TestFederatedSessionMirrorsShowInDiscordRPCAndNotifiesOnRegister(t *testing.T) {
	hub := NewSharedSessionHub()

	var mu sync.Mutex
	var updates []SharedSession
	hub.SetOnSessionUpdated(func(snap SharedSession) {
		mu.Lock()
		updates = append(updates, snap)
		mu.Unlock()
	})

	remoteInit := SharedSession{
		ID:               "remote-rpc-1",
		Name:             "RPC Party",
		OwnerUsername:    "remote-host",
		AllowOthers:      true,
		GuestAccess:      GuestAccessListen,
		ShowInDiscordRPC: true,
		Queue:            []string{"rt1"},
		CurrentIndex:     0,
		Playing:          true,
		Revision:         1,
	}

	regSnap, _ := hub.RegisterFederatedSession("fed-rpc-1", "https://remote.example", remoteInit, 0, "alice", JoinSessionRequest{
		DeviceID:   "alice-dev",
		DeviceName: "Alice Phone",
	})
	if !regSnap.ShowInDiscordRPC {
		t.Fatalf("RegisterFederatedSession ShowInDiscordRPC = false, want true")
	}

	mu.Lock()
	if len(updates) != 1 || !updates[0].ShowInDiscordRPC {
		t.Fatalf("expected 1 onSessionUpdated callback with ShowInDiscordRPC=true on register, got %+v", updates)
	}
	mu.Unlock()

	// UpdateFederatedState with ShowInDiscordRPC=false must mirror the toggle.
	remoteOff := remoteInit
	remoteOff.ShowInDiscordRPC = false
	remoteOff.Revision = 2
	updSnap, _, ok := hub.UpdateFederatedState("fed-rpc-1", remoteOff, 0)
	if !ok {
		t.Fatalf("UpdateFederatedState returned ok=false")
	}
	if updSnap.ShowInDiscordRPC {
		t.Fatalf("UpdateFederatedState ShowInDiscordRPC = true, want false")
	}
	mu.Lock()
	if len(updates) != 2 || updates[1].ShowInDiscordRPC {
		t.Fatalf("expected 2nd onSessionUpdated callback with ShowInDiscordRPC=false, got %+v", updates)
	}
	mu.Unlock()

	// Verify FederatedSessionManager.JoinRemote registers fs and unlocks m.mu before
	// RegisterFederatedSession fires onSessionUpdated so ResolveTrack works immediately.
	remoteHTTP := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rest/onzoku/sessions/guest/join":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"session": SharedSession{
					ID:               "remote-rpc-2",
					Name:             "Live RPC",
					OwnerUsername:    "host",
					JoinCode:         "RPC123",
					AllowOthers:      true,
					GuestAccess:      GuestAccessListen,
					ShowInDiscordRPC: true,
					Queue:            []string{"remote-track-42"},
					CurrentIndex:     0,
					Playing:          true,
					Revision:         1,
				},
				"guestToken":  "tok-rpc",
				"serverNowMs": time.Now().UnixMilli(),
			})
		case "/rest/onzoku/sessions/guest/track":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"track": types.Child{
					ID:     "remote-track-42",
					Title:  "Federated Song",
					Artist: "Federated Artist",
				},
			})
		case "/rest/onzoku/sessions/guest/events":
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			if fl, ok := w.(http.Flusher); ok {
				fl.Flush()
			}
			<-r.Context().Done()
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer remoteHTTP.Close()

	peerHub := NewSharedSessionHub()
	mgr := NewFederatedSessionManager(peerHub, t.TempDir(), true, true, 10, nil)
	defer mgr.Shutdown()

	resolvedCh := make(chan *types.Child, 1)
	peerHub.SetOnSessionUpdated(func(snap SharedSession) {
		if !snap.ShowInDiscordRPC || len(snap.Queue) == 0 {
			return
		}
		if sid, rtid, ok := parseFederatedTrackID(snap.Queue[0]); ok {
			if tr, err := mgr.ResolveTrack(context.Background(), sid, rtid); err == nil && tr != nil {
				select {
				case resolvedCh <- tr:
				default:
				}
			}
		}
	})

	snap, _, err := mgr.JoinRemote(context.Background(), remoteHTTP.URL, "RPC123", "bob", JoinSessionRequest{
		DeviceID: "bob-dev",
	})
	if err != nil {
		t.Fatalf("JoinRemote: %v", err)
	}
	if !snap.ShowInDiscordRPC {
		t.Fatalf("JoinRemote snap.ShowInDiscordRPC = false, want true")
	}

	select {
	case tr := <-resolvedCh:
		if tr.Title != "Federated Song" {
			t.Fatalf("resolved track title = %q, want %q", tr.Title, "Federated Song")
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for onSessionUpdated on JoinRemote to resolve federated track")
	}
}

// R3-O4: Playlists must enforce per-user library isolation on both reads (GetPlaylistTracks)
// and writes (createPlaylist / updatePlaylist).
func TestPlaylistCrossLibraryIsolation(t *testing.T) {
	srv := newTestServer(t)
	ctx := context.Background()

	// Seed alice (has access to libA and libB) and bob (has access ONLY to libA).
	aliceID, aliceKey, libA := seedLibraryUser(t, srv, "plalice", false)
	libB, err := srv.store.Scanner.UpsertLibrary(ctx, "Private Lib B", "/private-b")
	if err != nil {
		t.Fatalf("UpsertLibrary B: %v", err)
	}
	if err := srv.store.Users.GrantLibraryAccess(ctx, aliceID, libB); err != nil {
		t.Fatalf("GrantLibraryAccess alice libB: %v", err)
	}

	bobID, bobKey, _ := seedLibraryUser(t, srv, "plbob", false)
	if err := srv.store.Users.SetUserLibraryAccess(ctx, bobID, []int{libA}); err != nil {
		t.Fatalf("SetUserLibraryAccess bob libA: %v", err)
	}
	for _, uname := range []string{"plalice", "plbob"} {
		u, err := srv.store.Users.GetUserByUsername(ctx, uname)
		if err != nil || u == nil {
			t.Fatalf("GetUserByUsername %s: %v", uname, err)
		}
		u.RolePlaylist = true
		if err := srv.store.Users.UpdateUser(ctx, u); err != nil {
			t.Fatalf("UpdateUser %s RolePlaylist: %v", uname, err)
		}
	}
	srv.clearAuthCache()

	now := time.Now().UTC()
	seedTrack := func(id string, libID int, title string) {
		t.Helper()
		if err := srv.store.Tracks.CreateTrack(ctx, &db.TrackModel{
			ID:          id,
			LibraryID:   sql.NullInt64{Int64: int64(libID), Valid: true},
			FolderID:    "/f",
			Path:        "/f/" + id + ".flac",
			Title:       title,
			Artist:      "Artist",
			Album:       "Album",
			AlbumArtist: "Artist",
			Suffix:      "flac",
			Size:        1024,
			Duration:    180,
			CreatedAt:   sql.NullTime{Time: now, Valid: true},
			BirthTime:   sql.NullTime{Time: now, Valid: true},
			Lyrics:      []byte("[]"),
		}); err != nil {
			t.Fatalf("CreateTrack %s: %v", id, err)
		}
	}
	seedTrack("tr-lib-a", libA, "Public Track A")
	seedTrack("tr-lib-b", libB, "Secret Track B")

	// 1. Alice creates a public playlist containing both tr-lib-a and tr-lib-b.
	w := callRestEndpoint(t, srv, "/rest/createPlaylist.view", "name=AlicePublic&songId=tr-lib-a&songId=tr-lib-b", aliceKey)
	if w.Code != http.StatusOK {
		t.Fatalf("alice createPlaylist status=%d body=%s", w.Code, w.Body.String())
	}
	var createResp struct {
		SR struct {
			Playlist struct {
				ID    string        `json:"id"`
				Entry []types.Child `json:"entry"`
			} `json:"playlist"`
		} `json:"subsonic-response"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &createResp); err != nil {
		t.Fatalf("decode alice createPlaylist: %v", err)
	}
	alicePlID := createResp.SR.Playlist.ID
	if len(createResp.SR.Playlist.Entry) != 2 {
		t.Fatalf("alice createPlaylist returned %d entries, want 2", len(createResp.SR.Playlist.Entry))
	}
	w = callRestEndpoint(t, srv, "/rest/updatePlaylist.view", "playlistId="+alicePlID+"&public=true", aliceKey)
	if w.Code != http.StatusOK {
		t.Fatalf("alice make public status=%d body=%s", w.Code, w.Body.String())
	}

	// Bob reads Alice's public playlist: must only see tr-lib-a, NEVER tr-lib-b.
	w = callRestEndpoint(t, srv, "/rest/getPlaylist.view", "id="+alicePlID, bobKey)
	if w.Code != http.StatusOK {
		t.Fatalf("bob getPlaylist status=%d body=%s", w.Code, w.Body.String())
	}
	var bobGet struct {
		SR struct {
			Playlist struct {
				Entry []types.Child `json:"entry"`
			} `json:"playlist"`
		} `json:"subsonic-response"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &bobGet); err != nil {
		t.Fatalf("decode bob getPlaylist: %v", err)
	}
	if len(bobGet.SR.Playlist.Entry) != 1 || bobGet.SR.Playlist.Entry[0].ID != "tr-lib-a" {
		t.Fatalf("bob saw unauthorized tracks in public playlist: %+v", bobGet.SR.Playlist.Entry)
	}

	// 2. Bob tries to create a playlist with tr-lib-a, tr-lib-b, tr-lib-a (testing order + duplicates + filtering).
	w = callRestEndpoint(t, srv, "/rest/createPlaylist.view", "name=BobList&songId=tr-lib-a&songId=tr-lib-b&songId=tr-lib-a", bobKey)
	if w.Code != http.StatusOK {
		t.Fatalf("bob createPlaylist status=%d body=%s", w.Code, w.Body.String())
	}
	var bobCreate struct {
		SR struct {
			Playlist struct {
				ID    string        `json:"id"`
				Entry []types.Child `json:"entry"`
			} `json:"playlist"`
		} `json:"subsonic-response"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &bobCreate); err != nil {
		t.Fatalf("decode bob createPlaylist: %v", err)
	}
	bobPlID := bobCreate.SR.Playlist.ID
	if len(bobCreate.SR.Playlist.Entry) != 2 || bobCreate.SR.Playlist.Entry[0].ID != "tr-lib-a" || bobCreate.SR.Playlist.Entry[1].ID != "tr-lib-a" {
		t.Fatalf("bob createPlaylist entries = %+v, want [tr-lib-a, tr-lib-a]", bobCreate.SR.Playlist.Entry)
	}
	// Verify DB really did NOT store tr-lib-b (even when queried by alice who has libB access).
	aliceCheck, err := srv.store.Playlists.GetPlaylistTracks(ctx, aliceID, bobPlID)
	if err != nil {
		t.Fatalf("alice GetPlaylistTracks on bobPl: %v", err)
	}
	if len(aliceCheck) != 2 || aliceCheck[0].ID != "tr-lib-a" || aliceCheck[1].ID != "tr-lib-a" {
		t.Fatalf("unauthorized track was persisted in bob's playlist: %+v", aliceCheck)
	}

	// 3. Bob tries updatePlaylist with songIdToAdd=tr-lib-b -> must not be stored.
	w = callRestEndpoint(t, srv, "/rest/updatePlaylist.view", "playlistId="+bobPlID+"&songIdToAdd=tr-lib-b", bobKey)
	if w.Code != http.StatusOK {
		t.Fatalf("bob updatePlaylist status=%d body=%s", w.Code, w.Body.String())
	}
	aliceCheck, err = srv.store.Playlists.GetPlaylistTracks(ctx, aliceID, bobPlID)
	if err != nil {
		t.Fatalf("alice GetPlaylistTracks after update: %v", err)
	}
	if len(aliceCheck) != 2 {
		t.Fatalf("unauthorized track was appended to bob's playlist: %+v", aliceCheck)
	}
}

// R3-O6: A user's MaxBitRate cap must not be bypassed by format=raw, format=flac,
// saved transcode preferences, or lossless tracks with BitRate==0.
func TestUserMaxBitRateNotBypassedByRawOrFlac(t *testing.T) {
	srv := newTestServer(t)
	ctx := context.Background()

	userID, _, _ := seedLibraryUser(t, srv, "cappeduser", false)
	cappedUser := &types.User{
		ID:         userID,
		Username:   "cappeduser",
		MaxBitRate: 128,
	}
	uncappedUser := &types.User{
		ID:         userID,
		Username:   "cappeduser",
		MaxBitRate: 0,
	}

	makeReq := func(rawQuery string) *http.Request {
		r := httptest.NewRequest(http.MethodGet, "/rest/stream.view?"+rawQuery, nil)
		vals, _ := url.ParseQuery(rawQuery)
		r.Form = vals
		return r
	}

	flac1000 := &db.TrackModel{ID: "t-flac", Suffix: "flac", BitRate: 1000}
	flacZero := &db.TrackModel{ID: "t-flac0", Suffix: "flac", BitRate: 0}
	wavZero := &db.TrackModel{ID: "t-wav0", Suffix: "wav", BitRate: 0}
	alacZero := &db.TrackModel{ID: "t-alac0", Suffix: "alac", BitRate: 0}

	cases := []struct {
		name  string
		query string
		track *db.TrackModel
	}{
		{"format=raw on flac", "format=raw", flac1000},
		{"format=RAW on flac", "format=RAW", flac1000},
		{"format=flac on flac", "format=flac", flac1000},
		{"format=FLAC on flac", "format=FLAC", flac1000},
		{"format=raw with higher maxBitRate", "format=raw&maxBitRate=320", flac1000},
		{"flac with BitRate==0", "", flacZero},
		{"wav with BitRate==0", "", wavZero},
		{"alac with BitRate==0", "", alacZero},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dec, apiErr := srv.resolveDecision(ctx, cappedUser, makeReq(tc.query), tc.track)
			if apiErr != nil {
				t.Fatalf("resolveDecision error: %+v", apiErr)
			}
			if dec.Raw {
				t.Fatalf("expected transcode enforcing MaxBitRate=128, got Raw=true (%s)", dec.Reason)
			}
			if dec.Profile == nil || dec.Profile.BitRate <= 0 || dec.Profile.BitRate > 128 {
				t.Fatalf("expected transcoded profile <= 128 kbps, got %+v", dec.Profile)
			}
		})
	}

	// Saved user preference format=raw or format=flac must also not bypass MaxBitRate.
	for _, prefFmt := range []string{"raw", "flac"} {
		if err := srv.store.Transcode.UpsertPref(ctx, &db.TranscodePref{
			UserID:  userID,
			Client:  "myclient",
			Format:  prefFmt,
			BitRate: 0,
		}); err != nil {
			t.Fatalf("UpsertPref %s: %v", prefFmt, err)
		}
		dec, apiErr := srv.resolveDecision(ctx, cappedUser, makeReq("c=myclient"), flac1000)
		if apiErr != nil {
			t.Fatalf("resolveDecision with pref=%s error: %+v", prefFmt, apiErr)
		}
		if dec.Raw || dec.Profile == nil || dec.Profile.BitRate > 128 {
			t.Fatalf("pref=%s bypassed MaxBitRate=128: dec=%+v", prefFmt, dec)
		}
	}

	// Uncapped user with format=raw still gets Raw=true.
	dec, apiErr := srv.resolveDecision(ctx, uncappedUser, makeReq("format=raw"), flac1000)
	if apiErr != nil || !dec.Raw {
		t.Fatalf("uncapped user format=raw: want Raw=true, got dec=%+v err=%+v", dec, apiErr)
	}
}

// R4: decideTranscode with ClientInfo must not allow direct play of a 0-bitrate
// lossless track (e.g., FLAC) when user.MaxBitRate > 0.
func TestDecideTranscodeClientInfoZeroBitRateFLACRespectsUserMaxBitRate(t *testing.T) {
	srv := newTestServer(t)

	track := &db.TrackModel{
		ID:      "t-flac-zero",
		Suffix:  "flac",
		BitRate: 0,
	}
	info := &types.ClientInfo{
		MaxAudioBitrate:            2_000_000,
		MaxTranscodingAudioBitrate: 320_000,
		DirectPlayProfiles: []types.DirectPlayProfile{
			{Protocols: []string{"http"}, Containers: []string{"flac"}, AudioCodecs: []string{"flac"}},
		},
	}

	cappedUser := &types.User{
		ID:         "u-flac-cap",
		Username:   "flaccap",
		MaxBitRate: 128,
	}
	req := httptest.NewRequest(http.MethodPost, "/rest/getTranscodeDecision.view?mediaId=t-flac-zero&mediaType=song", nil)
	_ = req.ParseForm()
	req = req.WithContext(subsonic.NewContext(req.Context(), cappedUser, nil))

	td := srv.decideTranscode(req, track, info)
	if td.CanDirectPlay {
		t.Fatalf("expected CanDirectPlay=false for 0-bitrate FLAC when user.MaxBitRate=128")
	}

	// Sanity check: uncapped user can still direct play the same 0-bitrate FLAC.
	uncappedUser := &types.User{
		ID:         "u-flac-uncap",
		Username:   "flacuncap",
		MaxBitRate: 0,
	}
	reqUncapped := httptest.NewRequest(http.MethodPost, "/rest/getTranscodeDecision.view?mediaId=t-flac-zero&mediaType=song", nil)
	_ = reqUncapped.ParseForm()
	reqUncapped = reqUncapped.WithContext(subsonic.NewContext(reqUncapped.Context(), uncappedUser, nil))

	tdUncapped := srv.decideTranscode(reqUncapped, track, info)
	if !tdUncapped.CanDirectPlay {
		t.Fatalf("expected CanDirectPlay=true for 0-bitrate FLAC when user.MaxBitRate=0")
	}
}
