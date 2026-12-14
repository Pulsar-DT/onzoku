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

	"github.com/rapidfuge/onzoku/internal/db"
	"github.com/rapidfuge/onzoku/internal/subsonic"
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
