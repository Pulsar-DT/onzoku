package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/pulsar-dt/onzoku/internal/db"
)

// O1: Stale out-of-order federated state snapshots must not overwrite newer state,
// must not broadcast or trigger onSessionUpdated, and must still return ok=true.
func TestFederatedStateOutOfOrderRevisionIgnored(t *testing.T) {
	hub := NewSharedSessionHub()

	var notifyCount int
	hub.SetOnSessionUpdated(func(SharedSession) {
		notifyCount++
	})

	remoteInit := SharedSession{
		ID:            "remote-1",
		Name:          "Party",
		OwnerUsername: "remote-owner",
		AllowOthers:   true,
		GuestAccess:   GuestAccessControl,
		Queue:         []string{"t1", "t2"},
		CurrentIndex:  0,
		Playing:       true,
		Revision:      5,
	}
	hub.RegisterFederatedSession("fed-1", "https://remote.example", remoteInit, 0, "alice", JoinSessionRequest{
		DeviceID:   "dev-alice",
		DeviceName: "Alice Phone",
	})

	_, subCh, unsub, _, err := hub.Subscribe("fed-1", "alice", "dev-alice")
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	defer unsub()

	// Advance to revision 7.
	remote7 := remoteInit
	remote7.CurrentIndex = 1
	remote7.Playing = true
	remote7.Revision = 7
	snap7, _, ok := hub.UpdateFederatedState("fed-1", remote7, 0)
	if !ok {
		t.Fatalf("UpdateFederatedState rev 7 returned ok=false")
	}
	if snap7.CurrentIndex != 1 {
		t.Fatalf("expected CurrentIndex=1 after rev 7, got %d", snap7.CurrentIndex)
	}
	if notifyCount != 2 {
		t.Fatalf("expected notifyCount=2 after RegisterFederatedSession + rev 7, got %d", notifyCount)
	}
	select {
	case <-subCh:
	default:
		t.Fatalf("expected subscriber broadcast for rev 7")
	}

	// Now deliver stale revision 6: must be a no-op with ok=true.
	remote6 := remoteInit
	remote6.CurrentIndex = 0
	remote6.Playing = false
	remote6.Revision = 6
	snapStale, _, ok := hub.UpdateFederatedState("fed-1", remote6, 0)
	if !ok {
		t.Fatalf("stale UpdateFederatedState returned ok=false, want true")
	}
	if snapStale.CurrentIndex != 1 || !snapStale.Playing {
		t.Fatalf("stale rev 6 overwrote state: CurrentIndex=%d Playing=%v", snapStale.CurrentIndex, snapStale.Playing)
	}
	if notifyCount != 2 {
		t.Fatalf("stale rev 6 triggered onSessionUpdated (count=%d)", notifyCount)
	}
	select {
	case msg := <-subCh:
		t.Fatalf("stale rev 6 unexpectedly broadcast to subscriber: %+v", msg)
	default:
	}
}

// O2: A local user whose username happens to match a federated session's remote
// OwnerUsername must NOT be granted local owner privileges.
func TestFederatedRemoteOwnerNotTreatedAsLocalOwner(t *testing.T) {
	hub := NewSharedSessionHub()

	remoteSnap := SharedSession{
		ID:            "remote-2",
		Name:          "Remote Party",
		OwnerUsername: "admin", // collides with local user "admin"
		AllowOthers:   false,
		GuestAccess:   GuestAccessListen,
		Queue:         []string{"t1"},
		Revision:      1,
	}
	hub.RegisterFederatedSession("fed-2", "https://remote.example", remoteSnap, 0, "bob", JoinSessionRequest{
		DeviceID:   "dev-bob",
		DeviceName: "Bob Phone",
	})

	// 1. Join by local "admin" when AllowOthers=false must be forbidden.
	if _, _, err := hub.Join("admin", JoinSessionRequest{
		SessionID:  "fed-2",
		DeviceID:   "dev-admin",
		DeviceName: "Admin Phone",
	}); !errors.Is(err, errSessionForbidden) {
		t.Fatalf("Join as colliding local admin with AllowOthers=false: err=%v, want errSessionForbidden", err)
	}

	// Allow others so we can test device hijack / setShareable / heartbeat / Create.
	remoteAllow := remoteSnap
	remoteAllow.AllowOthers = true
	remoteAllow.Revision = 2
	hub.UpdateFederatedState("fed-2", remoteAllow, 0)

	// 2. Join with Bob's deviceID as local "admin" must be forbidden.
	if _, _, err := hub.Join("admin", JoinSessionRequest{
		SessionID:  "fed-2",
		DeviceID:   "dev-bob",
		DeviceName: "Hijack",
	}); !errors.Is(err, errSessionForbidden) {
		t.Fatalf("Join hijacking bob's device as colliding local admin: err=%v, want errSessionForbidden", err)
	}

	// Join legitimately with admin's own device so admin is a member.
	if _, _, err := hub.Join("admin", JoinSessionRequest{
		SessionID:  "fed-2",
		DeviceID:   "dev-admin",
		DeviceName: "Admin Phone",
	}); err != nil {
		t.Fatalf("legitimate Join by admin failed: %v", err)
	}

	// 3. setShareable as colliding local "admin" must be forbidden.
	allow := false
	if _, _, err := hub.ExecuteCommand("admin", SessionCommandRequest{
		SessionID:   "fed-2",
		DeviceID:    "dev-admin",
		Command:     "setShareable",
		AllowOthers: &allow,
	}); !errors.Is(err, errSessionForbidden) {
		t.Fatalf("setShareable on federated session as colliding local admin: err=%v, want errSessionForbidden", err)
	}

	// 4. heartbeat targeting Bob's device as colliding local "admin" must be forbidden.
	if _, _, err := hub.ExecuteCommand("admin", SessionCommandRequest{
		SessionID: "fed-2",
		DeviceID:  "dev-bob",
		Command:   "heartbeat",
	}); !errors.Is(err, errSessionForbidden) {
		t.Fatalf("heartbeat on bob's device as colliding local admin: err=%v, want errSessionForbidden", err)
	}

	// 5. Create by local "admin" using dev-admin must create a new local session,
	// not mutate the federated session in place.
	created, _, err := hub.Create("admin", CreateSessionRequest{
		Name:     "Local Admin Session",
		DeviceID: "dev-admin",
	})
	if err != nil {
		t.Fatalf("Create as local admin: %v", err)
	}
	if created.ID == "fed-2" || created.IsFederated {
		t.Fatalf("Create mutated federated session instead of creating local session: %+v", created)
	}
}

// parseSearchOffset allows offsets past 10k so full-library sync never stalls,
// while clamping negative or unparseable offsets to 0.
func TestParseSearchOffsetUnclamped(t *testing.T) {
	if got := parseSearchOffset("50"); got != 50 {
		t.Fatalf("parseSearchOffset(50) = %d, want 50", got)
	}
	if got := parseSearchOffset("-10"); got != 0 {
		t.Fatalf("parseSearchOffset(-10) = %d, want 0", got)
	}
	if got := parseSearchOffset("25000"); got != 25000 {
		t.Fatalf("parseSearchOffset(25000) = %d, want 25000", got)
	}
}

// O6: createUser and changePassword must reject "enc:" (empty decoded password).
func TestEmptyHexEncodedPasswordRejected(t *testing.T) {
	srv := newTestServer(t)
	_, adminKey, _ := seedLibraryUser(t, srv, "pwadmin", true)
	ctx := context.Background()
	u, err := srv.store.Users.GetUserByUsername(ctx, "pwadmin")
	if err != nil || u == nil {
		t.Fatalf("GetUserByUsername: %v", err)
	}
	u.RoleSettings = true
	if err := srv.store.Users.UpdateUser(ctx, u); err != nil {
		t.Fatalf("UpdateUser RoleSettings: %v", err)
	}
	srv.clearAuthCache()

	// 1. createUser with password=enc: must return ErrMissingParameter (code 10).
	w := callRestEndpoint(t, srv, "/rest/createUser.view", "username=newguy&password=enc:&email=a@b.com", adminKey)
	env := decodeSubsonic(t, w.Body.Bytes())
	if env.Status != "failed" || env.Error == nil || env.Error.Code != 10 {
		t.Fatalf("createUser with password=enc: expected error code 10, got %+v", env)
	}

	// Create valid user first.
	w = callRestEndpoint(t, srv, "/rest/createUser.view", "username=newguy&password=validpass&email=a@b.com", adminKey)
	env = decodeSubsonic(t, w.Body.Bytes())
	if env.Status != "ok" {
		t.Fatalf("createUser valid failed: %+v", env)
	}

	// 2. changePassword with password=enc: must return ErrMissingParameter (code 10).
	w = callRestEndpoint(t, srv, "/rest/changePassword.view", "username=newguy&password=enc:", adminKey)
	env = decodeSubsonic(t, w.Body.Bytes())
	if env.Status != "failed" || env.Error == nil || env.Error.Code != 10 {
		t.Fatalf("changePassword with password=enc: expected error code 10, got %+v", env)
	}
}

// O8: getPlayQueueByIndex must serialize currentIndex: 0 in both JSON and XML
// when index 0 is active, and omit currentIndex when no current track is set.
func TestGetPlayQueueByIndexSerializesZeroIndex(t *testing.T) {
	srv := newTestServer(t)
	_, apiKey, libID := seedLibraryUser(t, srv, "pqzero", false)
	ctx := context.Background()

	now := time.Now().UTC()
	if err := srv.store.Scanner.UpsertArtist(ctx, "pq-ar", "PQ Artist", "PQ Artist"); err != nil {
		t.Fatal(err)
	}
	if err := srv.store.Scanner.CreateAlbum(ctx, "pq-al", libID, "PQ Album", "PQ Album"); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"pq-t0", "pq-t1"} {
		if err := srv.store.Tracks.CreateTrack(ctx, &db.TrackModel{
			ID:                 id,
			LibraryID:          sql.NullInt64{Int64: int64(libID), Valid: true},
			FolderID:           "/pq",
			Path:               "/pq/" + id + ".flac",
			Title:              "Track " + id,
			Artist:             "PQ Artist",
			ArtistID:           sql.NullString{String: "pq-ar", Valid: true},
			Album:              "PQ Album",
			AlbumID:            sql.NullString{String: "pq-al", Valid: true},
			AlbumArtist:        "PQ Artist",
			Suffix:             "flac",
			Size:               1024,
			Duration:           180,
			CreatedAt:          sql.NullTime{Time: now, Valid: true},
			BirthTime:          sql.NullTime{Time: now, Valid: true},
			Lyrics:             []byte("[]"),
		}); err != nil {
			t.Fatal(err)
		}
	}

	// Save queue with currentIndex=0.
	w := callRestEndpoint(t, srv, "/rest/savePlayQueueByIndex.view", "id=pq-t0&id=pq-t1&currentIndex=0&position=1234", apiKey)
	if w.Code != http.StatusOK {
		t.Fatalf("savePlayQueueByIndex code = %d, body = %s", w.Code, w.Body.String())
	}

	// Check JSON response contains "currentIndex":0 and does NOT contain "current":.
	w = callRestEndpoint(t, srv, "/rest/getPlayQueueByIndex.view", "", apiKey)
	if w.Code != http.StatusOK {
		t.Fatalf("getPlayQueueByIndex JSON code = %d, body = %s", w.Code, w.Body.String())
	}
	var raw map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &raw); err != nil {
		t.Fatalf("unmarshal JSON: %v", err)
	}
	sr := raw["subsonic-response"].(map[string]any)
	pq, ok := sr["playQueueByIndex"].(map[string]any)
	if !ok {
		t.Fatalf("missing playQueueByIndex in JSON: %s", w.Body.String())
	}
	ci, hasCI := pq["currentIndex"]
	if !hasCI {
		t.Fatalf("expected currentIndex key in JSON when index=0, got: %s", w.Body.String())
	}
	if ci != float64(0) {
		t.Fatalf("expected currentIndex=0, got %v", ci)
	}
	if _, hasCurrent := pq["current"]; hasCurrent {
		t.Fatalf("unexpected current field in playQueueByIndex JSON: %s", w.Body.String())
	}

	// Check XML response contains currentIndex="0".
	req := httptest.NewRequest(http.MethodGet, "/rest/getPlayQueueByIndex.view?v=1.16.1&c=test&f=xml&apiKey="+apiKey, nil)
	rec := httptest.NewRecorder()
	srv.Router().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("getPlayQueueByIndex XML code = %d, body = %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `currentIndex="0"`) {
		t.Fatalf("expected currentIndex=\"0\" in XML, got: %s", rec.Body.String())
	}

	// Save queue via savePlayQueue without a current track -> currentIndex should be omitted.
	w = callRestEndpoint(t, srv, "/rest/savePlayQueue.view", "id=pq-t0&id=pq-t1", apiKey)
	if w.Code != http.StatusOK {
		t.Fatalf("savePlayQueue code = %d, body = %s", w.Code, w.Body.String())
	}
	w = callRestEndpoint(t, srv, "/rest/getPlayQueueByIndex.view", "", apiKey)
	if w.Code != http.StatusOK {
		t.Fatalf("getPlayQueueByIndex (no current) code = %d, body = %s", w.Code, w.Body.String())
	}
	raw = nil
	if err := json.Unmarshal(w.Body.Bytes(), &raw); err != nil {
		t.Fatalf("unmarshal JSON: %v", err)
	}
	pq = raw["subsonic-response"].(map[string]any)["playQueueByIndex"].(map[string]any)
	if _, hasCI := pq["currentIndex"]; hasCI {
		t.Fatalf("expected currentIndex to be omitted when no current track is set, got: %s", w.Body.String())
	}
}
