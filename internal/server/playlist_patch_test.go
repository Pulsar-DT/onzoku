package server

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/pulsar-dt/onzoku/internal/db"
	"github.com/pulsar-dt/onzoku/internal/subsonic"
)

func seedPatchTrack(t *testing.T, srv *Server, libID int, id string) {
	t.Helper()
	ctx := context.Background()
	artistID := "ar-patch-" + id
	albumID := "al-patch-" + id
	if err := srv.store.Scanner.UpsertArtist(ctx, artistID, "Artist "+id, "Artist "+id); err != nil {
		t.Fatal(err)
	}
	if err := srv.store.Scanner.CreateAlbum(ctx, albumID, libID, "Album "+id, "Album "+id); err != nil {
		t.Fatal(err)
	}
	if err := srv.store.Tracks.CreateTrack(ctx, &db.TrackModel{
		ID:                 id,
		LibraryID:          sql.NullInt64{Int64: int64(libID), Valid: true},
		FolderID:           "/patch",
		Path:               "/patch/" + id + ".flac",
		Title:              "Track " + id,
		Artist:             "Artist " + id,
		ArtistID:           sql.NullString{String: artistID, Valid: true},
		Album:              "Album " + id,
		AlbumID:            sql.NullString{String: albumID, Valid: true},
		AlbumArtist:        "Artist " + id,
		SortTitle:          "Track " + id,
		SortName:           "Track " + id,
		DisplayArtist:      "Artist " + id,
		DisplayAlbumArtist: "Artist " + id,
		Suffix:             "flac",
		Duration:           180,
		Size:               1024,
		Lyrics:             []byte("[]"),
	}); err != nil {
		t.Fatal(err)
	}
}

func seedPatchPlaylist(t *testing.T, srv *Server, ownerID, name string, public bool, trackIDs []string) string {
	t.Helper()
	plID := "pl-" + subsonic.GenerateID()
	err := srv.store.Playlists.CreatePlaylist(context.Background(), &db.PlaylistModel{
		ID:      plID,
		OwnerID: ownerID,
		Name:    name,
		Public:  public,
	}, trackIDs)
	if err != nil {
		t.Fatalf("create playlist: %v", err)
	}
	return plID
}

func callPlaylistPatch(t *testing.T, srv *Server, apiKey string, body any, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal body: %v", err)
	}
	req, err := http.NewRequest(http.MethodPost, "http://localhost/rest/onzoku/playlists/patch?"+testQS+"&apiKey="+apiKey, bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	srv.authenticated(subsonic.PermPlaylist, srv.onzokuPlaylistPatchHandler).ServeHTTP(w, req)
	return w
}

func ptrStr(s string) *string { return &s }
func ptrInt(i int) *int       { return &i }

func TestPlaylistPatchAddRemoveMove(t *testing.T) {
	srv := newTestServer(t)
	ownerID, ownerKey, libID := seedPlaylistUser(t, srv, "patchOwner", false)

	for _, id := range []string{"t1", "t2", "t3", "t4", "t5"} {
		seedPatchTrack(t, srv, libID, id)
	}
	plID := seedPatchPlaylist(t, srv, ownerID, "Patch List", false, []string{"t1", "t2", "t3"})

	// 1. Add t4 after t1, add t5 at index 0, remove t2, move t3 after t5.
	// Start:            [t1, t2, t3]
	// add t4 after t1:  [t1, t4, t2, t3]
	// add t5 at idx 0:  [t5, t1, t4, t2, t3]
	// remove t2:        [t5, t1, t4, t3]
	// move t3 after t5: [t5, t3, t1, t4]
	w := callPlaylistPatch(t, srv, ownerKey, playlistPatchRequest{
		PlaylistID: plID,
		Ops: []playlistPatchOp{
			{Op: "add", TrackID: "t4", AfterTrackID: ptrStr("t1")},
			{Op: "add", TrackID: "t5", Index: ptrInt(0)},
			{Op: "remove", TrackID: "t2"},
			{Op: "move", TrackID: "t3", AfterTrackID: ptrStr("t5")},
		},
	}, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}

	var resp playlistPatchResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	want := []string{"t5", "t3", "t1", "t4"}
	if resp.Status != "ok" || resp.TrackCount != len(want) || !slices.Equal(resp.TrackIDs, want) {
		t.Fatalf("unexpected response: %+v, want trackIds=%v", resp, want)
	}
	if resp.Revision == "" {
		t.Fatalf("expected non-empty revision")
	}
	if etag := w.Header().Get("ETag"); etag != `"`+resp.Revision+`"` {
		t.Fatalf("expected ETag %q, got %q", `"`+resp.Revision+`"`, etag)
	}

	// Verify DB state matches.
	tracks, err := srv.store.Playlists.GetPlaylistTracks(context.Background(), ownerID, plID)
	if err != nil {
		t.Fatalf("get playlist tracks: %v", err)
	}
	gotDB := make([]string, len(tracks))
	for i, tr := range tracks {
		gotDB[i] = tr.ID
	}
	if !slices.Equal(gotDB, want) {
		t.Fatalf("DB tracks = %v, want %v", gotDB, want)
	}

	// 2. Move t4 to index 0 (and move t5 to start via empty afterTrackId) using expectedRevision.
	// Start:                 [t5, t3, t1, t4]
	// move t4 to index 0:    [t4, t5, t3, t1]
	// move t1 after "":      [t1, t4, t5, t3]
	w2 := callPlaylistPatch(t, srv, ownerKey, playlistPatchRequest{
		PlaylistID:       plID,
		ExpectedRevision: resp.Revision,
		Ops: []playlistPatchOp{
			{Op: "move", TrackID: "t4", Index: ptrInt(0)},
			{Op: "move", TrackID: "t1", AfterTrackID: ptrStr("")},
		},
	}, nil)
	if w2.Code != http.StatusOK {
		t.Fatalf("expected 200 on matching revision, got %d: %s", w2.Code, w2.Body.String())
	}
	var resp2 playlistPatchResponse
	if err := json.Unmarshal(w2.Body.Bytes(), &resp2); err != nil {
		t.Fatalf("decode resp2: %v", err)
	}
	want2 := []string{"t1", "t4", "t5", "t3"}
	if !slices.Equal(resp2.TrackIDs, want2) {
		t.Fatalf("resp2 trackIds = %v, want %v", resp2.TrackIDs, want2)
	}
	if resp2.Revision == resp.Revision {
		t.Fatalf("expected revision to advance after mutation, still %q", resp2.Revision)
	}
}

func TestPlaylistPatchOptimisticConcurrencyConflict(t *testing.T) {
	srv := newTestServer(t)
	ownerID, ownerKey, libID := seedPlaylistUser(t, srv, "conflictOwner", false)

	for _, id := range []string{"t1", "t2", "t3", "t4"} {
		seedPatchTrack(t, srv, libID, id)
	}
	plID := seedPatchPlaylist(t, srv, ownerID, "Conflict List", false, []string{"t1", "t2"})

	// Fetch initial revision via no-op patch.
	w0 := callPlaylistPatch(t, srv, ownerKey, playlistPatchRequest{
		PlaylistID: plID,
		Ops:        []playlistPatchOp{},
	}, nil)
	if w0.Code != http.StatusOK {
		t.Fatalf("initial no-op failed: %d %s", w0.Code, w0.Body.String())
	}
	var initResp playlistPatchResponse
	_ = json.Unmarshal(w0.Body.Bytes(), &initResp)

	// Device A adds t3 with expectedRevision = initResp.Revision -> succeeds.
	wA := callPlaylistPatch(t, srv, ownerKey, playlistPatchRequest{
		PlaylistID:       plID,
		ExpectedRevision: initResp.Revision,
		Ops:              []playlistPatchOp{{Op: "add", TrackID: "t3"}},
	}, nil)
	if wA.Code != http.StatusOK {
		t.Fatalf("device A patch failed: %d %s", wA.Code, wA.Body.String())
	}
	var respA playlistPatchResponse
	_ = json.Unmarshal(wA.Body.Bytes(), &respA)

	// Device B tries to remove t1 using stale expectedRevision -> 409 Conflict with currentRevision & currentTrackIds.
	wB := callPlaylistPatch(t, srv, ownerKey, playlistPatchRequest{
		PlaylistID:       plID,
		ExpectedRevision: initResp.Revision,
		Ops:              []playlistPatchOp{{Op: "remove", TrackID: "t1"}},
	}, nil)
	if wB.Code != http.StatusConflict {
		t.Fatalf("expected 409 Conflict, got %d: %s", wB.Code, wB.Body.String())
	}
	var conflict playlistPatchConflictResponse
	if err := json.Unmarshal(wB.Body.Bytes(), &conflict); err != nil {
		t.Fatalf("decode conflict: %v", err)
	}
	if conflict.Error != "conflict" {
		t.Fatalf("expected error='conflict', got %q", conflict.Error)
	}
	if conflict.CurrentRevision != respA.Revision {
		t.Fatalf("expected currentRevision=%q, got %q", respA.Revision, conflict.CurrentRevision)
	}
	if !slices.Equal(conflict.CurrentTrackIDs, []string{"t1", "t2", "t3"}) {
		t.Fatalf("expected currentTrackIds=[t1 t2 t3], got %v", conflict.CurrentTrackIDs)
	}

	// Device B also gets 409 when using stale If-Match header or stale expectedUpdatedAt.
	wIfMatch := callPlaylistPatch(t, srv, ownerKey, playlistPatchRequest{
		PlaylistID: plID,
		Ops:        []playlistPatchOp{{Op: "add", TrackID: "t4"}},
	}, map[string]string{"If-Match": `"` + initResp.Revision + `"`})
	if wIfMatch.Code != http.StatusConflict {
		t.Fatalf("expected 409 for stale If-Match, got %d: %s", wIfMatch.Code, wIfMatch.Body.String())
	}

	staleTime := time.Now().Add(-10 * time.Minute).UTC().Format(time.RFC3339)
	wStaleTS := callPlaylistPatch(t, srv, ownerKey, playlistPatchRequest{
		PlaylistID:        plID,
		ExpectedUpdatedAt: staleTime,
		Ops:               []playlistPatchOp{{Op: "add", TrackID: "t4"}},
	}, nil)
	if wStaleTS.Code != http.StatusConflict {
		t.Fatalf("expected 409 for stale expectedUpdatedAt, got %d: %s", wStaleTS.Code, wStaleTS.Body.String())
	}

	// Device B rebases onto conflict.CurrentRevision and succeeds without clobbering t3.
	wRebase := callPlaylistPatch(t, srv, ownerKey, playlistPatchRequest{
		PlaylistID:       plID,
		ExpectedRevision: conflict.CurrentRevision,
		Ops:              []playlistPatchOp{{Op: "remove", TrackID: "t1"}, {Op: "add", TrackID: "t4"}},
	}, nil)
	if wRebase.Code != http.StatusOK {
		t.Fatalf("rebased patch failed: %d %s", wRebase.Code, wRebase.Body.String())
	}
	var respRebase playlistPatchResponse
	_ = json.Unmarshal(wRebase.Body.Bytes(), &respRebase)
	if !slices.Equal(respRebase.TrackIDs, []string{"t2", "t3", "t4"}) {
		t.Fatalf("rebased trackIds = %v, want [t2 t3 t4]", respRebase.TrackIDs)
	}
}

func TestPlaylistPatchPermissions(t *testing.T) {
	srv := newTestServer(t)
	ownerID, _, libID := seedPlaylistUser(t, srv, "permOwner", false)
	collabID, collabKey, _ := seedPlaylistUser(t, srv, "permCollab", false)
	_, strangerKey, _ := seedPlaylistUser(t, srv, "permStranger", false)
	adminID, adminKey, _ := seedPlaylistUser(t, srv, "permAdmin", true)

	// Grant collab and admin access to owner's library so tracks are visible to them.
	ctx := context.Background()
	if err := srv.store.Users.GrantLibraryAccess(ctx, collabID, libID); err != nil {
		t.Fatal(err)
	}
	if err := srv.store.Users.GrantLibraryAccess(ctx, adminID, libID); err != nil {
		t.Fatal(err)
	}

	for _, id := range []string{"pt1", "pt2", "pt3"} {
		seedPatchTrack(t, srv, libID, id)
	}
	// Public playlist still cannot be edited by non-owner/non-collaborator.
	plID := seedPatchPlaylist(t, srv, ownerID, "Shared List", true, []string{"pt1"})

	// Stranger cannot patch even a public playlist -> 403.
	wStranger := callPlaylistPatch(t, srv, strangerKey, playlistPatchRequest{
		PlaylistID: plID,
		Ops:        []playlistPatchOp{{Op: "add", TrackID: "pt2"}},
	}, nil)
	if wStranger.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for stranger, got %d: %s", wStranger.Code, wStranger.Body.String())
	}

	// Collaborator before being added -> 403.
	wCollabBefore := callPlaylistPatch(t, srv, collabKey, playlistPatchRequest{
		PlaylistID: plID,
		Ops:        []playlistPatchOp{{Op: "add", TrackID: "pt2"}},
	}, nil)
	if wCollabBefore.Code != http.StatusForbidden {
		t.Fatalf("expected 403 before collaborator grant, got %d: %s", wCollabBefore.Code, wCollabBefore.Body.String())
	}

	// Collaborator with viewer role -> 403.
	if err := srv.store.Playlists.AddAllowedUserWithRole(ctx, plID, collabID, db.PlaylistRoleViewer); err != nil {
		t.Fatal(err)
	}
	wCollabViewer := callPlaylistPatch(t, srv, collabKey, playlistPatchRequest{
		PlaylistID: plID,
		Ops:        []playlistPatchOp{{Op: "add", TrackID: "pt2"}},
	}, nil)
	if wCollabViewer.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for viewer collaborator, got %d: %s", wCollabViewer.Code, wCollabViewer.Body.String())
	}

	// Promote collaborator to editor role -> 200.
	if err := srv.store.Playlists.AddAllowedUserWithRole(ctx, plID, collabID, db.PlaylistRoleEditor); err != nil {
		t.Fatal(err)
	}
	wCollabAfter := callPlaylistPatch(t, srv, collabKey, playlistPatchRequest{
		PlaylistID: plID,
		Ops:        []playlistPatchOp{{Op: "add", TrackID: "pt2"}},
	}, nil)
	if wCollabAfter.Code != http.StatusOK {
		t.Fatalf("expected 200 for editor collaborator, got %d: %s", wCollabAfter.Code, wCollabAfter.Body.String())
	}

	// Admin can always patch -> 200.
	wAdmin := callPlaylistPatch(t, srv, adminKey, playlistPatchRequest{
		PlaylistID: plID,
		Ops:        []playlistPatchOp{{Op: "add", TrackID: "pt3"}},
	}, nil)
	if wAdmin.Code != http.StatusOK {
		t.Fatalf("expected 200 for admin, got %d: %s", wAdmin.Code, wAdmin.Body.String())
	}
	var respAdmin playlistPatchResponse
	_ = json.Unmarshal(wAdmin.Body.Bytes(), &respAdmin)
	if !slices.Equal(respAdmin.TrackIDs, []string{"pt1", "pt2", "pt3"}) {
		t.Fatalf("expected [pt1 pt2 pt3], got %v", respAdmin.TrackIDs)
	}
}

func TestPlaylistPatchIdempotentAndEdgeCases(t *testing.T) {
	srv := newTestServer(t)
	ownerID, ownerKey, libID := seedPlaylistUser(t, srv, "edgeOwner", false)
	_, _, otherLibID := seedPlaylistUser(t, srv, "otherLibUser", false)

	for _, id := range []string{"e1", "e2", "e3"} {
		seedPatchTrack(t, srv, libID, id)
	}
	seedPatchTrack(t, srv, otherLibID, "secret-track")

	plID := seedPatchPlaylist(t, srv, ownerID, "Edge List", false, []string{"e1", "e2"})

	// 1. Removing non-existent track, moving missing track, and moving track after itself are idempotent no-ops.
	w0 := callPlaylistPatch(t, srv, ownerKey, playlistPatchRequest{
		PlaylistID: plID,
		Ops:        []playlistPatchOp{},
	}, nil)
	var rev0 playlistPatchResponse
	_ = json.Unmarshal(w0.Body.Bytes(), &rev0)

	wNoop := callPlaylistPatch(t, srv, ownerKey, playlistPatchRequest{
		PlaylistID:       plID,
		ExpectedRevision: rev0.Revision,
		Ops: []playlistPatchOp{
			{Op: "remove", TrackID: "does-not-exist"},
			{Op: "move", TrackID: "does-not-exist", Index: ptrInt(0)},
			{Op: "move", TrackID: "e1", AfterTrackID: ptrStr("e1")},
		},
	}, nil)
	if wNoop.Code != http.StatusOK {
		t.Fatalf("expected 200 for idempotent no-ops, got %d: %s", wNoop.Code, wNoop.Body.String())
	}
	var noopResp playlistPatchResponse
	_ = json.Unmarshal(wNoop.Body.Bytes(), &noopResp)
	if noopResp.Revision != rev0.Revision {
		t.Fatalf("expected revision unchanged on no-op (%q vs %q)", noopResp.Revision, rev0.Revision)
	}
	if !slices.Equal(noopResp.TrackIDs, []string{"e1", "e2"}) {
		t.Fatalf("expected [e1 e2], got %v", noopResp.TrackIDs)
	}

	// 2. Adding with missing anchor appends safely; out-of-bounds index clamps safely.
	wClamp := callPlaylistPatch(t, srv, ownerKey, playlistPatchRequest{
		PlaylistID: plID,
		Ops: []playlistPatchOp{
			{Op: "add", TrackID: "e3", AfterTrackID: ptrStr("gone-anchor")},
			{Op: "move", TrackID: "e3", Index: ptrInt(-99)},
		},
	}, nil)
	if wClamp.Code != http.StatusOK {
		t.Fatalf("expected 200 for fallback anchor/clamp, got %d: %s", wClamp.Code, wClamp.Body.String())
	}
	var clampResp playlistPatchResponse
	_ = json.Unmarshal(wClamp.Body.Bytes(), &clampResp)
	if !slices.Equal(clampResp.TrackIDs, []string{"e3", "e1", "e2"}) {
		t.Fatalf("expected [e3 e1 e2], got %v", clampResp.TrackIDs)
	}

	// 3. Cannot add track from another user's private library -> 400 (atomic rollback).
	wSecret := callPlaylistPatch(t, srv, ownerKey, playlistPatchRequest{
		PlaylistID: plID,
		Ops: []playlistPatchOp{
			{Op: "remove", TrackID: "e3"},
			{Op: "add", TrackID: "secret-track"},
		},
	}, nil)
	if wSecret.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for inaccessible track, got %d: %s", wSecret.Code, wSecret.Body.String())
	}
	// Verify e3 was NOT removed (transaction rolled back).
	tracks, _ := srv.store.Playlists.GetPlaylistTracks(context.Background(), ownerID, plID)
	if len(tracks) != 3 || tracks[0].ID != "e3" {
		t.Fatalf("expected atomic rollback preserving [e3 e1 e2], got %d tracks", len(tracks))
	}

	// 4. Smart playlist rejected -> 400; unknown playlist -> 404; invalid op -> 400.
	wSmart := callPlaylistPatch(t, srv, ownerKey, playlistPatchRequest{
		PlaylistID: db.SmartPlaylistIDPrefix + "123",
		Ops:        []playlistPatchOp{},
	}, nil)
	if wSmart.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for smart playlist, got %d", wSmart.Code)
	}

	wMissing := callPlaylistPatch(t, srv, ownerKey, playlistPatchRequest{
		PlaylistID: "pl-missing",
		Ops:        []playlistPatchOp{},
	}, nil)
	if wMissing.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for missing playlist, got %d", wMissing.Code)
	}

	wBadOp := callPlaylistPatch(t, srv, ownerKey, playlistPatchRequest{
		PlaylistID: plID,
		Ops:        []playlistPatchOp{{Op: "explode", TrackID: "e1"}},
	}, nil)
	if wBadOp.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for unknown op, got %d", wBadOp.Code)
	}
}
