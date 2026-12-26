package server

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/pulsar-dt/onzoku/internal/db"
	"github.com/pulsar-dt/onzoku/internal/subsonic"
)

func TestSmartPlaylistCRUDAndEvaluation(t *testing.T) {
	srv := newTestServer(t)
	defer srv.Shutdown()

	ctx := context.Background()
	adminUser, err := srv.store.Users.GetUserByUsername(ctx, "admin")
	if err != nil || adminUser == nil {
		t.Fatalf("get admin: %v", err)
	}
	aliceUser, err := srv.store.Users.GetUserByUsername(ctx, "alice")
	if err != nil || aliceUser == nil {
		t.Fatalf("get alice: %v", err)
	}
	aliceUser.RolePlaylist = true
	if err := srv.store.Users.UpdateUser(ctx, aliceUser); err != nil {
		t.Fatalf("update alice role: %v", err)
	}
	srv.clearAuthCache()

	libID, err := srv.store.Scanner.UpsertLibrary(ctx, "SmartLib", "/music/smart")
	if err != nil {
		t.Fatalf("upsert library: %v", err)
	}
	if err := srv.store.Users.GrantLibraryAccess(ctx, adminUser.ID, libID); err != nil {
		t.Fatalf("grant admin access: %v", err)
	}
	if err := srv.store.Users.GrantLibraryAccess(ctx, aliceUser.ID, libID); err != nil {
		t.Fatalf("grant alice access: %v", err)
	}

	now := time.Now().UTC()
	seedTracks := []*db.TrackModel{
		{
			ID: "sp-t1", LibraryID: sql.NullInt64{Int64: int64(libID), Valid: true},
			Path: "/music/smart/t1.flac", Title: "HiRes Rock Starred", Artist: "Band A",
			Album: "Alpha", Genre: "Rock", Year: 2024, BitRate: 1100, Suffix: "flac",
			Duration: 210, CreatedAt: sql.NullTime{Time: now.AddDate(0, 0, -2), Valid: true}, Lyrics: []byte("[]"),
		},
		{
			ID: "sp-t2", LibraryID: sql.NullInt64{Int64: int64(libID), Valid: true},
			Path: "/music/smart/t2.mp3", Title: "LoFi Rock Unplayed", Artist: "Band B",
			Album: "Beta", Genre: "Rock", Year: 2019, BitRate: 128, Suffix: "mp3",
			Duration: 180, CreatedAt: sql.NullTime{Time: now.AddDate(0, 0, -5), Valid: true}, Lyrics: []byte("[]"),
		},
		{
			ID: "sp-t3", LibraryID: sql.NullInt64{Int64: int64(libID), Valid: true},
			Path: "/music/smart/t3.flac", Title: "HiRes Jazz NeverPlayed", Artist: "Jazz Cat",
			Album: "Gamma", Genre: "Jazz", Year: 2022, BitRate: 950, Suffix: "flac",
			Duration: 240, CreatedAt: sql.NullTime{Time: now.AddDate(0, 0, -1), Valid: true}, Lyrics: []byte("[]"),
		},
	}
	for _, tr := range seedTracks {
		if err := srv.store.Tracks.CreateTrack(ctx, tr); err != nil {
			t.Fatalf("create track %s: %v", tr.ID, err)
		}
	}

	// Star and play sp-t1 for admin; sp-t2 and sp-t3 remain neverPlayed.
	if err := srv.store.Interactions.SetTrackStats(ctx, adminUser.ID, "sp-t1", &db.TrackStatsModel{
		PlayCount: 5,
		PlayDate:  db.NullTimePtr(now),
		Rating:    5,
		Starred:   true,
		StarredAt: db.NullTimePtr(now),
	}); err != nil {
		t.Fatalf("set track stats: %v", err)
	}

	callSmart := func(method, auth, query string, body any) *httptest.ResponseRecorder {
		t.Helper()
		var buf bytes.Buffer
		if body != nil {
			if err := json.NewEncoder(&buf).Encode(body); err != nil {
				t.Fatalf("encode body: %v", err)
			}
		}
		h := srv.authenticated(subsonic.PermPlaylist, srv.onzokuSmartPlaylistHandler)
		url := "http://localhost/rest/onzoku/smartPlaylist?" + auth + "&v=1.16.1&c=test"
		if query != "" {
			url += "&" + query
		}
		req := httptest.NewRequest(method, url, &buf)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w
	}

	adminAuth := "u=admin&p=password"
	aliceAuth := "u=alice&p=wonderland"

	// 1. Create a smart playlist: Rock + bitrate >= 320 + starred = true
	createResp := callSmart(http.MethodPost, adminAuth, "", map[string]any{
		"name":    "Hi-Res Starred Rock",
		"comment": "Auto playlist",
		"public":  false,
		"sortBy":  "title",
		"maxItems": 50,
		"rules": map[string]any{
			"match": "all",
			"conditions": []map[string]any{
				{"field": "genre", "op": "is", "value": "rock"},
				{"field": "bitrate", "op": "gte", "value": 320},
				{"field": "starred", "op": "is", "value": true},
			},
		},
	})
	if createResp.Code != http.StatusCreated {
		t.Fatalf("create status = %d, body = %s", createResp.Code, createResp.Body.String())
	}
	var createdPayload struct {
		SmartPlaylist db.SmartPlaylistModel `json:"smartPlaylist"`
	}
	if err := json.Unmarshal(createResp.Body.Bytes(), &createdPayload); err != nil {
		t.Fatalf("decode create: %v", err)
	}
	spID := createdPayload.SmartPlaylist.ID
	if spID == "" || createdPayload.SmartPlaylist.Name != "Hi-Res Starred Rock" {
		t.Fatalf("unexpected created smart playlist: %+v", createdPayload.SmartPlaylist)
	}

	// 2. Verify visibility in Subsonic getPlaylists and getPlaylist with "smart:" prefix
	getPlaylistsW := httptest.NewRecorder()
	srv.authenticated(subsonic.PermPlaylist, srv.getPlaylistsHandler).ServeHTTP(
		getPlaylistsW,
		httptest.NewRequest(http.MethodGet, "http://localhost/rest/getPlaylists.view?"+adminAuth+"&v=1.16.1&c=test&f=json", nil),
	)
	if getPlaylistsW.Code != http.StatusOK {
		t.Fatalf("getPlaylists status = %d", getPlaylistsW.Code)
	}
	if !strings.Contains(getPlaylistsW.Body.String(), db.SmartPlaylistIDPrefix+spID) {
		t.Fatalf("getPlaylists did not include smart playlist %s: %s", spID, getPlaylistsW.Body.String())
	}

	getPlW := httptest.NewRecorder()
	srv.authenticated(subsonic.PermPlaylist, srv.getPlaylistHandler).ServeHTTP(
		getPlW,
		httptest.NewRequest(http.MethodGet, "http://localhost/rest/getPlaylist.view?"+adminAuth+"&v=1.16.1&c=test&f=json&id="+db.SmartPlaylistIDPrefix+spID, nil),
	)
	if getPlW.Code != http.StatusOK {
		t.Fatalf("getPlaylist status = %d, body = %s", getPlW.Code, getPlW.Body.String())
	}
	var subResp struct {
		SubsonicResponse struct {
			Status   string `json:"status"`
			Playlist struct {
				ID        string `json:"id"`
				SongCount int    `json:"songCount"`
				Entry     []struct {
					ID string `json:"id"`
				} `json:"entry"`
			} `json:"playlist"`
		} `json:"subsonic-response"`
	}
	if err := json.Unmarshal(getPlW.Body.Bytes(), &subResp); err != nil {
		t.Fatalf("decode getPlaylist: %v", err)
	}
	if subResp.SubsonicResponse.Playlist.SongCount != 1 || len(subResp.SubsonicResponse.Playlist.Entry) != 1 || subResp.SubsonicResponse.Playlist.Entry[0].ID != "sp-t1" {
		t.Fatalf("expected only sp-t1 in smart playlist, got %+v", subResp.SubsonicResponse.Playlist)
	}

	// 3. Non-owner (alice) cannot update or delete admin's private smart playlist
	aliceUpd := callSmart(http.MethodPost, aliceAuth, "", map[string]any{
		"id":   spID,
		"name": "Hijacked",
		"rules": map[string]any{
			"match":      "all",
			"conditions": []map[string]any{},
		},
	})
	if aliceUpd.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-owner update, got %d", aliceUpd.Code)
	}
	aliceDel := callSmart(http.MethodDelete, aliceAuth, "id="+spID, nil)
	if aliceDel.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-owner delete, got %d", aliceDel.Code)
	}

	// 4. Update smart playlist to evaluate neverPlayed + bitrate >= 500 (should match only sp-t3)
	updResp := callSmart(http.MethodPost, adminAuth, "", map[string]any{
		"id":       spID,
		"name":     "Unplayed Hi-Res",
		"public":   true,
		"sortBy":   "year_desc",
		"maxItems": 25,
		"rules": map[string]any{
			"match": "all",
			"conditions": []map[string]any{
				{"field": "neverPlayed", "op": "is", "value": true},
				{"field": "bitrate", "op": "gte", "value": 500},
			},
		},
	})
	if updResp.Code != http.StatusOK {
		t.Fatalf("update status = %d, body = %s", updResp.Code, updResp.Body.String())
	}

	getPlW2 := httptest.NewRecorder()
	srv.authenticated(subsonic.PermPlaylist, srv.getPlaylistHandler).ServeHTTP(
		getPlW2,
		httptest.NewRequest(http.MethodGet, "http://localhost/rest/getPlaylist.view?"+adminAuth+"&v=1.16.1&c=test&f=json&id="+db.SmartPlaylistIDPrefix+spID, nil),
	)
	if err := json.Unmarshal(getPlW2.Body.Bytes(), &subResp); err != nil {
		t.Fatalf("decode getPlaylist2: %v", err)
	}
	if len(subResp.SubsonicResponse.Playlist.Entry) != 1 || subResp.SubsonicResponse.Playlist.Entry[0].ID != "sp-t3" {
		t.Fatalf("expected only sp-t3 after update, got %+v", subResp.SubsonicResponse.Playlist)
	}

	// 5. GET list returns the smart playlist
	listW := callSmart(http.MethodGet, adminAuth, "", nil)
	if listW.Code != http.StatusOK {
		t.Fatalf("list status = %d, body = %s", listW.Code, listW.Body.String())
	}
	var listPayload struct {
		SmartPlaylists []db.SmartPlaylistModel `json:"smartPlaylists"`
	}
	if err := json.Unmarshal(listW.Body.Bytes(), &listPayload); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	if len(listPayload.SmartPlaylists) != 1 || listPayload.SmartPlaylists[0].Name != "Unplayed Hi-Res" {
		t.Fatalf("unexpected list payload: %+v", listPayload.SmartPlaylists)
	}

	// 6. Delete smart playlist
	delW := callSmart(http.MethodDelete, adminAuth, "id="+spID, nil)
	if delW.Code != http.StatusOK {
		t.Fatalf("delete status = %d, body = %s", delW.Code, delW.Body.String())
	}
	getAfterDel := callSmart(http.MethodGet, adminAuth, "id="+spID, nil)
	if getAfterDel.Code != http.StatusNotFound {
		t.Fatalf("expected 404 after delete, got %d", getAfterDel.Code)
	}
}

func TestSmartPlaylistRequiresPlaylistPermission(t *testing.T) {
	srv := newTestServer(t)
	defer srv.Shutdown()

	ctx := context.Background()
	encPass, err := subsonic.EncryptPassword("secret")
	if err != nil {
		t.Fatalf("encrypt password: %v", err)
	}
	noPlaylistUser := &db.UserModel{
		ID:           subsonic.GenerateID(),
		UserName:     "noplaylist",
		Name:         "noplaylist",
		Password:     encPass,
		RoleStream:   true,
		RolePlaylist: false,
	}
	if err := srv.store.Users.CreateUser(ctx, noPlaylistUser); err != nil {
		t.Fatalf("create user: %v", err)
	}

	req := httptest.NewRequest(http.MethodGet, "http://localhost/rest/onzoku/smartPlaylist?u=noplaylist&p=secret&v=1.16.1&c=test&f=json", nil)
	w := httptest.NewRecorder()
	srv.authenticated(subsonic.PermPlaylist, srv.onzokuSmartPlaylistHandler).ServeHTTP(w, req)

	var resp struct {
		SubsonicResponse struct {
			Status string `json:"status"`
			Error  struct {
				Code int `json:"code"`
			} `json:"error"`
		} `json:"subsonic-response"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v (body=%s)", err, w.Body.String())
	}
	if resp.SubsonicResponse.Status != "failed" || resp.SubsonicResponse.Error.Code != subsonic.ErrUnauthorized {
		t.Fatalf("expected unauthorized error (code 50), got status=%q code=%d", resp.SubsonicResponse.Status, resp.SubsonicResponse.Error.Code)
	}
}

func TestSmartPlaylistFreezeHandlerAndMaxPerArtistPreview(t *testing.T) {
	srv := newTestServer(t)
	defer srv.Shutdown()

	ctx := context.Background()
	adminUser, err := srv.store.Users.GetUserByUsername(ctx, "admin")
	if err != nil || adminUser == nil {
		t.Fatalf("get admin: %v", err)
	}
	aliceUser, err := srv.store.Users.GetUserByUsername(ctx, "alice")
	if err != nil || aliceUser == nil {
		t.Fatalf("get alice: %v", err)
	}
	aliceUser.RolePlaylist = true
	if err := srv.store.Users.UpdateUser(ctx, aliceUser); err != nil {
		t.Fatalf("update alice: %v", err)
	}
	srv.clearAuthCache()

	libID, err := srv.store.Scanner.UpsertLibrary(ctx, "FreezeLib", "/music/freeze")
	if err != nil {
		t.Fatalf("upsert library: %v", err)
	}
	for _, uid := range []string{adminUser.ID, aliceUser.ID} {
		if err := srv.store.Users.GrantLibraryAccess(ctx, uid, libID); err != nil {
			t.Fatalf("grant access: %v", err)
		}
	}

	now := time.Now().UTC()
	for _, tr := range []*db.TrackModel{
		{
			ID: "fr-1", LibraryID: sql.NullInt64{Int64: int64(libID), Valid: true},
			Path: "/music/freeze/1.flac", Title: "Song 1", Artist: "Artist X",
			Album: "A", Genre: "Synth", Year: 1994, BitRate: 1000, Suffix: "flac", Duration: 200,
			MoodsJSON: db.JSONSlice[string]{"Chill"}, CreatedAt: sql.NullTime{Time: now, Valid: true}, Lyrics: []byte("[]"),
		},
		{
			ID: "fr-2", LibraryID: sql.NullInt64{Int64: int64(libID), Valid: true},
			Path: "/music/freeze/2.flac", Title: "Song 2", Artist: "Artist X",
			Album: "A", Genre: "Synth", Year: 1995, BitRate: 1000, Suffix: "flac", Duration: 210,
			MoodsJSON: db.JSONSlice[string]{"Chill"}, CreatedAt: sql.NullTime{Time: now, Valid: true}, Lyrics: []byte("[]"),
		},
		{
			ID: "fr-3", LibraryID: sql.NullInt64{Int64: int64(libID), Valid: true},
			Path: "/music/freeze/3.flac", Title: "Song 3", Artist: "Artist Y",
			Album: "B", Genre: "Synth", Year: 1998, BitRate: 320, Suffix: "mp3", Duration: 190,
			MoodsJSON: db.JSONSlice[string]{"Chill"}, CreatedAt: sql.NullTime{Time: now, Valid: true}, Lyrics: []byte("[]"),
		},
		{
			ID: "fr-4", LibraryID: sql.NullInt64{Int64: int64(libID), Valid: true},
			Path: "/music/freeze/4.flac", Title: "Song 4", Artist: "Artist Z",
			Album: "C", Genre: "Synth", Year: 2010, BitRate: 320, Suffix: "mp3", Duration: 190,
			MoodsJSON: db.JSONSlice[string]{"Chill"}, CreatedAt: sql.NullTime{Time: now, Valid: true}, Lyrics: []byte("[]"),
		},
	} {
		if err := srv.store.Tracks.CreateTrack(ctx, tr); err != nil {
			t.Fatalf("create track %s: %v", tr.ID, err)
		}
	}

	adminAuth := "u=admin&p=password&v=1.16.1&c=test"
	aliceAuth := "u=alice&p=wonderland&v=1.16.1&c=test"

	// 1. Preview with between + mood (from moods_json) + maxPerArtist=1 + bitrate_desc.
	var previewBuf bytes.Buffer
	_ = json.NewEncoder(&previewBuf).Encode(map[string]any{
		"sortBy":       "bitrate_desc",
		"maxItems":     10,
		"maxPerArtist": 1,
		"rules": map[string]any{
			"match": "all",
			"conditions": []map[string]any{
				{"field": "year", "op": "between", "value": []int{1990, 1999}},
				{"field": "mood", "op": "is", "value": "chill"},
			},
		},
	})
	prevReq := httptest.NewRequest(http.MethodPost, "http://localhost/rest/onzoku/smartPlaylist/preview?"+adminAuth, &previewBuf)
	prevReq.Header.Set("Content-Type", "application/json")
	prevW := httptest.NewRecorder()
	srv.authenticated(subsonic.PermPlaylist, srv.onzokuSmartPlaylistPreviewHandler).ServeHTTP(prevW, prevReq)
	if prevW.Code != http.StatusOK {
		t.Fatalf("preview status = %d, body = %s", prevW.Code, prevW.Body.String())
	}
	var prevResp struct {
		TotalCount   int `json:"totalCount"`
		SampleTracks []struct {
			ID string `json:"id"`
		} `json:"sampleTracks"`
	}
	if err := json.Unmarshal(prevW.Body.Bytes(), &prevResp); err != nil {
		t.Fatalf("decode preview: %v", err)
	}
	if prevResp.TotalCount != 2 || len(prevResp.SampleTracks) != 2 || prevResp.SampleTracks[0].ID != "fr-1" || prevResp.SampleTracks[1].ID != "fr-3" {
		t.Fatalf("preview = %+v, want count=2 [fr-1, fr-3]", prevResp)
	}

	// 2. Create private smart playlist with maxPerArtist=1.
	var createBuf bytes.Buffer
	_ = json.NewEncoder(&createBuf).Encode(map[string]any{
		"name":         "90s Chill",
		"comment":      "Dynamic 90s",
		"public":       false,
		"sortBy":       "bitrate_desc",
		"maxItems":     10,
		"maxPerArtist": 1,
		"rules": map[string]any{
			"match": "all",
			"conditions": []map[string]any{
				{"field": "year", "op": "between", "value": []int{1990, 1999}},
				{"field": "mood", "op": "is", "value": "chill"},
			},
		},
	})
	createReq := httptest.NewRequest(http.MethodPost, "http://localhost/rest/onzoku/smartPlaylist?"+adminAuth, &createBuf)
	createReq.Header.Set("Content-Type", "application/json")
	createW := httptest.NewRecorder()
	srv.authenticated(subsonic.PermPlaylist, srv.onzokuSmartPlaylistHandler).ServeHTTP(createW, createReq)
	if createW.Code != http.StatusCreated {
		t.Fatalf("create status = %d, body = %s", createW.Code, createW.Body.String())
	}
	var created struct {
		SmartPlaylist db.SmartPlaylistModel `json:"smartPlaylist"`
	}
	if err := json.Unmarshal(createW.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode create: %v", err)
	}
	spID := created.SmartPlaylist.ID
	if created.SmartPlaylist.MaxPerArtist != 1 {
		t.Fatalf("created MaxPerArtist = %d, want 1", created.SmartPlaylist.MaxPerArtist)
	}

	// 3. Alice cannot freeze admin's private smart playlist (403).
	var aliceFreezeBuf bytes.Buffer
	_ = json.NewEncoder(&aliceFreezeBuf).Encode(map[string]any{"id": db.SmartPlaylistIDPrefix + spID})
	aliceReq := httptest.NewRequest(http.MethodPost, "http://localhost/rest/onzoku/smartPlaylist/freeze?"+aliceAuth, &aliceFreezeBuf)
	aliceReq.Header.Set("Content-Type", "application/json")
	aliceW := httptest.NewRecorder()
	srv.authenticated(subsonic.PermPlaylist, srv.onzokuSmartPlaylistFreezeHandler).ServeHTTP(aliceW, aliceReq)
	if aliceW.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for alice freezing private smart playlist, got %d", aliceW.Code)
	}

	// 4. Admin freezes smart playlist via dedicated freeze handler with custom name.
	var freezeBuf bytes.Buffer
	_ = json.NewEncoder(&freezeBuf).Encode(map[string]any{
		"id":   db.SmartPlaylistIDPrefix + spID,
		"name": "90s Chill Snapshot",
	})
	freezeReq := httptest.NewRequest(http.MethodPost, "http://localhost/rest/onzoku/smartPlaylist/freeze?"+adminAuth, &freezeBuf)
	freezeReq.Header.Set("Content-Type", "application/json")
	freezeW := httptest.NewRecorder()
	srv.authenticated(subsonic.PermPlaylist, srv.onzokuSmartPlaylistFreezeHandler).ServeHTTP(freezeW, freezeReq)
	if freezeW.Code != http.StatusCreated {
		t.Fatalf("freeze status = %d, body = %s", freezeW.Code, freezeW.Body.String())
	}
	var freezeResp struct {
		Playlist struct {
			ID        string `json:"id"`
			Name      string `json:"name"`
			Comment   string `json:"comment"`
			SongCount int    `json:"songCount"`
		} `json:"playlist"`
		SongCount int    `json:"songCount"`
		SourceID  string `json:"sourceId"`
	}
	if err := json.Unmarshal(freezeW.Body.Bytes(), &freezeResp); err != nil {
		t.Fatalf("decode freeze: %v", err)
	}
	if freezeResp.Playlist.ID == "" || strings.HasPrefix(freezeResp.Playlist.ID, db.SmartPlaylistIDPrefix) {
		t.Fatalf("expected static playlist ID, got %q", freezeResp.Playlist.ID)
	}
	if freezeResp.Playlist.Name != "90s Chill Snapshot" || freezeResp.Playlist.Comment != "Dynamic 90s" || freezeResp.SongCount != 2 || freezeResp.SourceID != spID {
		t.Fatalf("unexpected freeze response: %+v", freezeResp)
	}

	// Verify frozen static playlist tracks in DB.
	staticTracks, err := srv.store.Playlists.GetPlaylistTracks(ctx, adminUser.ID, freezeResp.Playlist.ID)
	if err != nil {
		t.Fatalf("GetPlaylistTracks: %v", err)
	}
	if len(staticTracks) != 2 || staticTracks[0].ID != "fr-1" || staticTracks[1].ID != "fr-3" {
		t.Fatalf("frozen static tracks = %+v, want [fr-1, fr-3]", staticTracks)
	}

	// 5. Also verify action=freeze on onzokuSmartPlaylistHandler works with query id.
	actionReq := httptest.NewRequest(http.MethodPost, "http://localhost/rest/onzoku/smartPlaylist?"+adminAuth+"&action=freeze&id="+spID, nil)
	actionW := httptest.NewRecorder()
	srv.authenticated(subsonic.PermPlaylist, srv.onzokuSmartPlaylistHandler).ServeHTTP(actionW, actionReq)
	if actionW.Code != http.StatusCreated {
		t.Fatalf("action=freeze status = %d, body = %s", actionW.Code, actionW.Body.String())
	}
}
