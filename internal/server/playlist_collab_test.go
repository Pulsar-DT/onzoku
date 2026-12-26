package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/pulsar-dt/onzoku/internal/db"
	"github.com/pulsar-dt/onzoku/internal/types"
)

func TestPlaylistCollaborativeRoles(t *testing.T) {
	srv := newTestServer(t)
	t.Cleanup(srv.Shutdown)
	ctx := context.Background()

	ownerID, ownerKey, sharedLib := seedLibraryUser(t, srv, "collab-owner", false)
	editorID, editorKey, _ := seedLibraryUser(t, srv, "collab-editor", false)
	viewerID, viewerKey, _ := seedLibraryUser(t, srv, "collab-viewer", false)
	_, strangerKey, _ := seedLibraryUser(t, srv, "collab-stranger", false)

	for _, uid := range []string{editorID, viewerID} {
		if err := srv.store.Users.GrantLibraryAccess(ctx, uid, sharedLib); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := srv.store.DB().ExecContext(ctx, `UPDATE user SET role_playlist = 1 WHERE id IN (?, ?, ?)`, ownerID, editorID, viewerID); err != nil {
		t.Fatal(err)
	}

	seedWave2BTrack(t, srv, sharedLib, "collab-tr-1", "/music/c1.flac", "Track One", "Artist", "Album", 2024, 180)
	seedWave2BTrack(t, srv, sharedLib, "collab-tr-2", "/music/c2.flac", "Track Two", "Artist", "Album", 2024, 200)
	seedWave2BTrack(t, srv, sharedLib, "collab-tr-3", "/music/c3.flac", "Track Three", "Artist", "Album", 2024, 220)

	pl := &db.PlaylistModel{
		ID:      "pl-collab-srv-1",
		OwnerID: ownerID,
		Name:    "Collab Mix",
		Comment: "Initial comment",
		Public:  false,
	}
	if err := srv.store.Playlists.CreatePlaylist(ctx, pl, []string{"collab-tr-1"}); err != nil {
		t.Fatal(err)
	}

	// 1. Owner grants editor and viewer roles via POST /rest/onzokuPlaylistAccess.view
	reqSet := httptest.NewRequest(http.MethodPost, "/rest/onzokuPlaylistAccess.view?apiKey="+ownerKey+"&v=1.16.1&c=test",
		strings.NewReader(`{"playlistId":"`+pl.ID+`","collaborators":[{"username":"collab-editor","role":"editor"},{"username":"collab-viewer","role":"viewer"}]}`))
	reqSet.Header.Set("Content-Type", "application/json")
	recSet := httptest.NewRecorder()
	srv.Router().ServeHTTP(recSet, reqSet)
	if recSet.Code != http.StatusOK {
		t.Fatalf("set collaborators failed: %d %s", recSet.Code, recSet.Body.String())
	}

	var setBody struct {
		PlaylistID    string                    `json:"playlistId"`
		AllowedUser   []string                  `json:"allowedUser"`
		Collaborators []db.PlaylistCollaborator `json:"collaborators"`
		Role          string                    `json:"role"`
	}
	if err := json.Unmarshal(recSet.Body.Bytes(), &setBody); err != nil {
		t.Fatalf("decode set response: %v", err)
	}
	if setBody.Role != "owner" || len(setBody.Collaborators) != 2 {
		t.Fatalf("unexpected set response: %+v", setBody)
	}
	if setBody.Collaborators[0].Username != "collab-editor" || setBody.Collaborators[0].Role != "editor" ||
		setBody.Collaborators[1].Username != "collab-viewer" || setBody.Collaborators[1].Role != "viewer" {
		t.Fatalf("unexpected collaborators roles: %+v", setBody.Collaborators)
	}

	// 2. Invalid role is rejected with 400
	reqBadRole := httptest.NewRequest(http.MethodPost, "/rest/onzokuPlaylistAccess.view?apiKey="+ownerKey+"&v=1.16.1&c=test",
		strings.NewReader(`{"playlistId":"`+pl.ID+`","add":["collab-stranger"],"role":"superuser"}`))
	reqBadRole.Header.Set("Content-Type", "application/json")
	recBadRole := httptest.NewRecorder()
	srv.Router().ServeHTTP(recBadRole, reqBadRole)
	if recBadRole.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid role, got %d %s", recBadRole.Code, recBadRole.Body.String())
	}

	// 3. GET /rest/onzokuPlaylistAccess.view reports caller's effective role
	recGetEditor := httptest.NewRecorder()
	srv.Router().ServeHTTP(recGetEditor, httptest.NewRequest(http.MethodGet, "/rest/onzokuPlaylistAccess.view?apiKey="+editorKey+"&v=1.16.1&c=test&playlistId="+pl.ID, nil))
	if recGetEditor.Code != http.StatusOK || !strings.Contains(recGetEditor.Body.String(), `"role":"editor"`) {
		t.Fatalf("expected editor role in GET access, got %d %s", recGetEditor.Code, recGetEditor.Body.String())
	}

	recGetViewer := httptest.NewRecorder()
	srv.Router().ServeHTTP(recGetViewer, httptest.NewRequest(http.MethodGet, "/rest/onzokuPlaylistAccess.view?apiKey="+viewerKey+"&v=1.16.1&c=test&playlistId="+pl.ID, nil))
	if recGetViewer.Code != http.StatusOK || !strings.Contains(recGetViewer.Body.String(), `"role":"viewer"`) {
		t.Fatalf("expected viewer role in GET access, got %d %s", recGetViewer.Code, recGetViewer.Body.String())
	}

	// 4. Editor CAN add tracks via updatePlaylist.view
	recEdAdd := httptest.NewRecorder()
	srv.Router().ServeHTTP(recEdAdd, httptest.NewRequest(http.MethodGet,
		"/rest/updatePlaylist.view?apiKey="+editorKey+"&v=1.16.1&c=test&f=json&playlistId="+pl.ID+"&songIdToAdd=collab-tr-2&songIdToAdd=collab-tr-3", nil))
	if !strings.Contains(recEdAdd.Body.String(), `"status":"ok"`) {
		t.Fatalf("expected editor add tracks to succeed, got %s", recEdAdd.Body.String())
	}

	// 5. Editor CAN reorder tracks via createPlaylist.view?playlistId=...
	recEdReorder := httptest.NewRecorder()
	srv.Router().ServeHTTP(recEdReorder, httptest.NewRequest(http.MethodGet,
		"/rest/createPlaylist.view?apiKey="+editorKey+"&v=1.16.1&c=test&f=json&playlistId="+pl.ID+"&songId=collab-tr-3&songId=collab-tr-1&songId=collab-tr-2", nil))
	if !strings.Contains(recEdReorder.Body.String(), `"status":"ok"`) {
		t.Fatalf("expected editor reorder to succeed, got %s", recEdReorder.Body.String())
	}
	var reorderResp types.Response
	if err := json.Unmarshal(recEdReorder.Body.Bytes(), &reorderResp); err != nil {
		t.Fatal(err)
	}
	if reorderResp.SubsonicResponse.Playlist == nil || len(reorderResp.SubsonicResponse.Playlist.Entry) != 3 ||
		reorderResp.SubsonicResponse.Playlist.Entry[0].ID != "collab-tr-3" ||
		reorderResp.SubsonicResponse.Playlist.Entry[1].ID != "collab-tr-1" ||
		reorderResp.SubsonicResponse.Playlist.Entry[2].ID != "collab-tr-2" {
		t.Fatalf("unexpected reordered tracks: %+v", reorderResp.SubsonicResponse.Playlist)
	}

	// 6. Editor CAN remove tracks via updatePlaylist.view?songIndexToRemove=1
	recEdRem := httptest.NewRecorder()
	srv.Router().ServeHTTP(recEdRem, httptest.NewRequest(http.MethodGet,
		"/rest/updatePlaylist.view?apiKey="+editorKey+"&v=1.16.1&c=test&f=json&playlistId="+pl.ID+"&songIndexToRemove=1", nil))
	if !strings.Contains(recEdRem.Body.String(), `"status":"ok"`) {
		t.Fatalf("expected editor remove track to succeed, got %s", recEdRem.Body.String())
	}
	tracksAfter, err := srv.store.Playlists.GetPlaylistTracks(ctx, ownerID, pl.ID)
	if err != nil || len(tracksAfter) != 2 || tracksAfter[0].ID != "collab-tr-3" || tracksAfter[1].ID != "collab-tr-2" {
		t.Fatalf("unexpected tracks after editor removal: %+v (err=%v)", tracksAfter, err)
	}

	// 7. Editor CANNOT change metadata, public flag, access, or delete the playlist
	editorBlocked := []struct {
		name   string
		method string
		url    string
		body   string
	}{
		{"rename via updatePlaylist", http.MethodGet, "/rest/updatePlaylist.view?apiKey=" + editorKey + "&v=1.16.1&c=test&f=json&playlistId=" + pl.ID + "&name=Hijacked", ""},
		{"change comment", http.MethodGet, "/rest/updatePlaylist.view?apiKey=" + editorKey + "&v=1.16.1&c=test&f=json&playlistId=" + pl.ID + "&comment=Hijacked", ""},
		{"make public", http.MethodGet, "/rest/updatePlaylist.view?apiKey=" + editorKey + "&v=1.16.1&c=test&f=json&playlistId=" + pl.ID + "&public=true", ""},
		{"add allowed user via updatePlaylist", http.MethodGet, "/rest/updatePlaylist.view?apiKey=" + editorKey + "&v=1.16.1&c=test&f=json&playlistId=" + pl.ID + "&allowedUserToAdd=collab-stranger", ""},
		{"rename via createPlaylist", http.MethodGet, "/rest/createPlaylist.view?apiKey=" + editorKey + "&v=1.16.1&c=test&f=json&playlistId=" + pl.ID + "&name=Hijacked&songId=collab-tr-3", ""},
		{"delete playlist", http.MethodGet, "/rest/deletePlaylist.view?apiKey=" + editorKey + "&v=1.16.1&c=test&f=json&id=" + pl.ID, ""},
	}
	for _, tc := range editorBlocked {
		rec := httptest.NewRecorder()
		srv.Router().ServeHTTP(rec, httptest.NewRequest(tc.method, tc.url, nil))
		if !strings.Contains(rec.Body.String(), `"code":50`) {
			t.Errorf("editor %s: expected unauthorized (code 50), got %s", tc.name, rec.Body.String())
		}
	}

	// Editor CANNOT manage access via onzokuPlaylistAccess
	reqEdAcc := httptest.NewRequest(http.MethodPost, "/rest/onzokuPlaylistAccess.view?apiKey="+editorKey+"&v=1.16.1&c=test",
		strings.NewReader(`{"playlistId":"`+pl.ID+`","add":["collab-stranger"],"role":"editor"}`))
	reqEdAcc.Header.Set("Content-Type", "application/json")
	recEdAcc := httptest.NewRecorder()
	srv.Router().ServeHTTP(recEdAcc, reqEdAcc)
	if recEdAcc.Code != http.StatusForbidden {
		t.Fatalf("expected 403 when editor manages access, got %d %s", recEdAcc.Code, recEdAcc.Body.String())
	}

	// 8. Viewer CANNOT add, remove, reorder, or delete
	viewerBlocked := []struct {
		name string
		url  string
	}{
		{"add track", "/rest/updatePlaylist.view?apiKey=" + viewerKey + "&v=1.16.1&c=test&f=json&playlistId=" + pl.ID + "&songIdToAdd=collab-tr-1"},
		{"remove track", "/rest/updatePlaylist.view?apiKey=" + viewerKey + "&v=1.16.1&c=test&f=json&playlistId=" + pl.ID + "&songIndexToRemove=0"},
		{"reorder", "/rest/createPlaylist.view?apiKey=" + viewerKey + "&v=1.16.1&c=test&f=json&playlistId=" + pl.ID + "&songId=collab-tr-2"},
		{"delete", "/rest/deletePlaylist.view?apiKey=" + viewerKey + "&v=1.16.1&c=test&f=json&id=" + pl.ID},
	}
	for _, tc := range viewerBlocked {
		rec := httptest.NewRecorder()
		srv.Router().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, tc.url, nil))
		if !strings.Contains(rec.Body.String(), `"code":50`) {
			t.Errorf("viewer %s: expected unauthorized (code 50), got %s", tc.name, rec.Body.String())
		}
	}

	// 9. Stranger cannot even read
	recStr := httptest.NewRecorder()
	srv.Router().ServeHTTP(recStr, httptest.NewRequest(http.MethodGet, "/rest/getPlaylist.view?apiKey="+strangerKey+"&v=1.16.1&c=test&f=json&id="+pl.ID, nil))
	if !strings.Contains(recStr.Body.String(), `"code":50`) {
		t.Fatalf("expected stranger unauthorized, got %s", recStr.Body.String())
	}

	// 10. Owner CAN delete the playlist
	recDel := httptest.NewRecorder()
	srv.Router().ServeHTTP(recDel, httptest.NewRequest(http.MethodGet, "/rest/deletePlaylist.view?apiKey="+ownerKey+"&v=1.16.1&c=test&f=json&id="+pl.ID, nil))
	if !strings.Contains(recDel.Body.String(), `"status":"ok"`) {
		t.Fatalf("expected owner delete to succeed, got %s", recDel.Body.String())
	}
}

func TestPlaylistSharedSmartPlaylistAccess(t *testing.T) {
	srv := newTestServer(t)
	t.Cleanup(srv.Shutdown)
	ctx := context.Background()

	ownerID, ownerKey, sharedLib := seedLibraryUser(t, srv, "sp-owner", false)
	viewerID, viewerKey, _ := seedLibraryUser(t, srv, "sp-viewer", false)
	_, strangerKey, _ := seedLibraryUser(t, srv, "sp-stranger", false)

	if err := srv.store.Users.GrantLibraryAccess(ctx, viewerID, sharedLib); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.store.DB().ExecContext(ctx, `UPDATE user SET role_playlist = 1 WHERE id IN (?, ?)`, ownerID, viewerID); err != nil {
		t.Fatal(err)
	}
	seedWave2BTrack(t, srv, sharedLib, "sp-tr-1", "/music/sp1.flac", "Smart Track", "Artist", "Album", 2024, 190)

	sp := &db.SmartPlaylistModel{
		ID:       "sp-shared-1",
		UserID:   ownerID,
		Name:     "Private Smart",
		Public:   false,
		Rules:    db.SmartPlaylistRules{Match: "all", Conditions: []db.SmartPlaylistCondition{}},
		SortBy:   "recently_added",
		MaxItems: 50,
	}
	if err := srv.store.SmartPlaylists.Create(ctx, sp); err != nil {
		t.Fatal(err)
	}
	smartAPIID := db.SmartPlaylistIDPrefix + sp.ID

	// Before sharing: viewer cannot read
	recDeny := httptest.NewRecorder()
	srv.Router().ServeHTTP(recDeny, httptest.NewRequest(http.MethodGet, "/rest/getPlaylist.view?apiKey="+viewerKey+"&v=1.16.1&c=test&f=json&id="+smartAPIID, nil))
	if !strings.Contains(recDeny.Body.String(), `"code":50`) {
		t.Fatalf("expected viewer denied before sharing, got %s", recDeny.Body.String())
	}

	// Owner shares smart playlist with viewer
	reqShare := httptest.NewRequest(http.MethodPost, "/rest/onzokuPlaylistAccess.view?apiKey="+ownerKey+"&v=1.16.1&c=test",
		strings.NewReader(`{"playlistId":"`+smartAPIID+`","add":["sp-viewer"],"role":"viewer"}`))
	reqShare.Header.Set("Content-Type", "application/json")
	recShare := httptest.NewRecorder()
	srv.Router().ServeHTTP(recShare, reqShare)
	if recShare.Code != http.StatusOK {
		t.Fatalf("share smart playlist failed: %d %s", recShare.Code, recShare.Body.String())
	}

	// Viewer sees it in getPlaylists.view and can fetch getPlaylist.view
	recList := httptest.NewRecorder()
	srv.Router().ServeHTTP(recList, httptest.NewRequest(http.MethodGet, "/rest/getPlaylists.view?apiKey="+viewerKey+"&v=1.16.1&c=test&f=json", nil))
	if !strings.Contains(recList.Body.String(), smartAPIID) {
		t.Fatalf("expected shared smart playlist in getPlaylists, got %s", recList.Body.String())
	}

	recGet := httptest.NewRecorder()
	srv.Router().ServeHTTP(recGet, httptest.NewRequest(http.MethodGet, "/rest/getPlaylist.view?apiKey="+viewerKey+"&v=1.16.1&c=test&f=json&id="+smartAPIID, nil))
	if !strings.Contains(recGet.Body.String(), `"status":"ok"`) || !strings.Contains(recGet.Body.String(), "sp-tr-1") {
		t.Fatalf("expected viewer to read shared smart playlist, got %s", recGet.Body.String())
	}

	// Stranger is still denied
	recStr := httptest.NewRecorder()
	srv.Router().ServeHTTP(recStr, httptest.NewRequest(http.MethodGet, "/rest/getPlaylist.view?apiKey="+strangerKey+"&v=1.16.1&c=test&f=json&id="+smartAPIID, nil))
	if !strings.Contains(recStr.Body.String(), `"code":50`) {
		t.Fatalf("expected stranger denied, got %s", recStr.Body.String())
	}
}
