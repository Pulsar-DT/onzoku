package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pulsar-dt/onzoku/internal/db"
	"github.com/pulsar-dt/onzoku/internal/subsonic"
	"github.com/pulsar-dt/onzoku/internal/types"
)

func callSubsonicEndpoint(t *testing.T, srv *Server, method, pathWithQuery, remoteAddr string) types.SubsonicResponse {
	t.Helper()
	req := httptest.NewRequest(method, "http://localhost"+pathWithQuery, nil)
	if remoteAddr != "" {
		req.RemoteAddr = remoteAddr
	}
	rec := httptest.NewRecorder()
	srv.Router().ServeHTTP(rec, req)
	var env types.Response
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("%s %s: response not JSON (%d): %v — %q", method, pathWithQuery, rec.Code, err, rec.Body.String())
	}
	return env.SubsonicResponse
}

func TestAPIKeyScopesCreateAndList(t *testing.T) {
	srv := newTestServer(t)
	defer srv.Shutdown()

	// 1. Admin creates a scoped key using comma-separated + alias scopes.
	resp := callSubsonicEndpoint(t, srv, http.MethodGet,
		"/rest/onzoku/apiKey?"+base+"&u=admin&p=password&action=create&name=player&scopes=stream,read,playlist", "")
	if resp.Status != "ok" || resp.OnzokuAPIKeys == nil || len(resp.OnzokuAPIKeys.APIKey) != 1 {
		t.Fatalf("create scoped key failed: %+v", resp)
	}
	created := resp.OnzokuAPIKeys.APIKey[0]
	if created.Key == "" {
		t.Fatalf("expected plaintext key on create")
	}
	if created.KeyPrefix != created.Key[:8] {
		t.Errorf("keyPrefix = %q, want %q", created.KeyPrefix, created.Key[:8])
	}
	wantScopes := []string{ScopeStream, ScopeBrowse, ScopePlaylists}
	if !slices.Equal(created.Scopes, wantScopes) {
		t.Errorf("created.Scopes = %v, want %v", created.Scopes, wantScopes)
	}

	// 2. Creating a key without scopes defaults to ["*"] (backward compatibility).
	respDef := callSubsonicEndpoint(t, srv, http.MethodGet,
		"/rest/onzoku/apiKey?"+base+"&u=admin&p=password&action=create&name=legacy", "")
	if respDef.Status != "ok" || respDef.OnzokuAPIKeys == nil || len(respDef.OnzokuAPIKeys.APIKey) != 1 {
		t.Fatalf("create default key failed: %+v", respDef)
	}
	if !slices.Equal(respDef.OnzokuAPIKeys.APIKey[0].Scopes, []string{ScopeAll}) {
		t.Errorf("default scopes = %v, want [*]", respDef.OnzokuAPIKeys.APIKey[0].Scopes)
	}

	// 3. Invalid scope is rejected.
	respBad := callSubsonicEndpoint(t, srv, http.MethodGet,
		"/rest/onzoku/apiKey?"+base+"&u=admin&p=password&action=create&name=bad&scopes=stream,bogus", "")
	if respBad.Status != "failed" || respBad.Error == nil || respBad.Error.Code != subsonic.ErrMissingParameter {
		t.Errorf("invalid scope: got %+v, want ErrMissingParameter", respBad)
	}

	// 4. Non-admin cannot explicitly mint an admin-scoped key.
	respNonAdmin := callSubsonicEndpoint(t, srv, http.MethodGet,
		"/rest/onzoku/apiKey?"+base+"&u=alice&p=wonderland&action=create&name=escalate&scopes=admin", "")
	if respNonAdmin.Status != "failed" || respNonAdmin.Error == nil || respNonAdmin.Error.Code != subsonic.ErrForbidden {
		t.Errorf("non-admin requesting admin scope: got %+v, want ErrForbidden", respNonAdmin)
	}

	// 5. Listing keys returns scopes and keyPrefix.
	listResp := callSubsonicEndpoint(t, srv, http.MethodGet,
		"/rest/onzoku/apiKey?"+base+"&u=admin&p=password&action=list&user=admin", "")
	if listResp.Status != "ok" || listResp.OnzokuAPIKeys == nil {
		t.Fatalf("list keys failed: %+v", listResp)
	}
	foundPlayer := false
	for _, k := range listResp.OnzokuAPIKeys.APIKey {
		if k.ID == created.ID {
			foundPlayer = true
			if k.Key != "" {
				t.Errorf("list must not return plaintext key, got %q", k.Key)
			}
			if k.KeyPrefix != created.KeyPrefix {
				t.Errorf("list keyPrefix = %q, want %q", k.KeyPrefix, created.KeyPrefix)
			}
			if !slices.Equal(k.Scopes, wantScopes) {
				t.Errorf("list scopes = %v, want %v", k.Scopes, wantScopes)
			}
		}
	}
	if !foundPlayer {
		t.Fatalf("created key %s not found in list", created.ID)
	}
}

func TestAPIKeyScopeEnforcement(t *testing.T) {
	srv := newTestServer(t)
	defer srv.Shutdown()

	// Create a stream+browse-only key owned by admin (so user roles allow everything;
	// only the API key scopes restrict access).
	createResp := callSubsonicEndpoint(t, srv, http.MethodGet,
		"/rest/onzoku/apiKey?"+base+"&u=admin&p=password&action=create&name=readonly&scopes=stream,browse", "")
	if createResp.Status != "ok" {
		t.Fatalf("create key: %+v", createResp)
	}
	limitedKey := createResp.OnzokuAPIKeys.APIKey[0].Key

	// Allowed: ping, tokenInfo, browse, playlist read, stream (reaches handler -> 70 missing track, not 50 forbidden).
	for _, ep := range []string{
		"/rest/ping.view?" + base + "&apiKey=" + limitedKey,
		"/rest/tokenInfo.view?" + base + "&apiKey=" + limitedKey,
		"/rest/getArtists.view?" + base + "&apiKey=" + limitedKey,
		"/rest/getPlaylists.view?" + base + "&apiKey=" + limitedKey,
	} {
		r := callSubsonicEndpoint(t, srv, http.MethodGet, ep, "")
		if r.Status != "ok" {
			t.Errorf("%s with stream+browse key: status=%q err=%+v, want ok", ep, r.Status, r.Error)
		}
	}

	// Stream endpoint should pass scope check (returns DataNotFound=70 for unknown id, NOT Forbidden=50).
	streamResp := callSubsonicEndpoint(t, srv, http.MethodGet,
		"/rest/stream.view?"+base+"&apiKey="+limitedKey+"&id=nonexistent", "")
	if streamResp.Error != nil && streamResp.Error.Code == subsonic.ErrForbidden {
		t.Errorf("stream.view with stream+browse key was forbidden: %+v", streamResp.Error)
	}

	// Denied: mutating playlists, scrobble, star, upload, admin endpoints, API key management.
	denied := []struct {
		name   string
		method string
		path   string
	}{
		{"createPlaylist", http.MethodGet, "/rest/createPlaylist.view?" + base + "&apiKey=" + limitedKey + "&name=Blocked"},
		{"deletePlaylist", http.MethodGet, "/rest/deletePlaylist.view?" + base + "&apiKey=" + limitedKey + "&id=1"},
		{"scrobble", http.MethodGet, "/rest/scrobble.view?" + base + "&apiKey=" + limitedKey + "&id=1"},
		{"star", http.MethodGet, "/rest/star.view?" + base + "&apiKey=" + limitedKey + "&id=1"},
		{"getUsers", http.MethodGet, "/rest/getUsers.view?" + base + "&apiKey=" + limitedKey},
		{"onzokuServer", http.MethodGet, "/rest/onzoku/server?" + base + "&apiKey=" + limitedKey},
		{"onzokuAPIKeyList", http.MethodGet, "/rest/onzoku/apiKey?" + base + "&apiKey=" + limitedKey + "&action=list"},
		{"upload", http.MethodPost, "/rest/upload.view?" + base + "&apiKey=" + limitedKey},
	}
	for _, tc := range denied {
		// Run twice to ensure cached auth entry also enforces scopes.
		for attempt := 1; attempt <= 2; attempt++ {
			r := callSubsonicEndpoint(t, srv, tc.method, tc.path, "")
			if r.Status != "failed" || r.Error == nil || r.Error.Code != subsonic.ErrForbidden {
				t.Errorf("%s (attempt %d) with stream+browse key: got status=%q err=%+v, want failed/50",
					tc.name, attempt, r.Status, r.Error)
			}
		}
	}

	// Playlists-scoped key can create playlists, but still cannot call admin endpoints.
	plKeyResp := callSubsonicEndpoint(t, srv, http.MethodGet,
		"/rest/onzoku/apiKey?"+base+"&u=admin&p=password&action=create&name=pl&scopes=playlists", "")
	plKey := plKeyResp.OnzokuAPIKeys.APIKey[0].Key

	plCreate := callSubsonicEndpoint(t, srv, http.MethodGet,
		"/rest/createPlaylist.view?"+base+"&apiKey="+plKey+"&name=ScopedPlaylist", "")
	if plCreate.Status != "ok" {
		t.Errorf("createPlaylist with playlists key: %+v, want ok", plCreate)
	}
	plAdmin := callSubsonicEndpoint(t, srv, http.MethodGet,
		"/rest/getUsers.view?"+base+"&apiKey="+plKey, "")
	if plAdmin.Status != "failed" || plAdmin.Error == nil || plAdmin.Error.Code != subsonic.ErrForbidden {
		t.Errorf("getUsers with playlists key: %+v, want failed/50", plAdmin)
	}

	// Legacy / unscoped ("*" or empty) key for admin works on everything (backward compatibility).
	adminUser, err := srv.store.Users.GetUserByUsername(context.Background(), "admin")
	if err != nil || adminUser == nil {
		t.Fatalf("get admin user: %v", err)
	}
	legacyPlain := "legacy-unscoped-admin-key"
	if err := srv.store.Users.CreateAPIKey(context.Background(), &db.APIKeyModel{
		ID:         subsonic.GenerateID(),
		UserID:     adminUser.ID,
		Name:       "legacy",
		APIKeyHash: subsonic.HashAPIKey(legacyPlain),
		Scopes:     "", // empty defaults to "*"
		CreatedAt:  time.Now(),
	}); err != nil {
		t.Fatalf("create legacy key: %v", err)
	}
	for _, ep := range []string{
		"/rest/getArtists.view?" + base + "&apiKey=" + legacyPlain,
		"/rest/createPlaylist.view?" + base + "&apiKey=" + legacyPlain + "&name=LegacyPL",
		"/rest/getUsers.view?" + base + "&apiKey=" + legacyPlain,
	} {
		r := callSubsonicEndpoint(t, srv, http.MethodGet, ep, "")
		if r.Status != "ok" {
			t.Errorf("%s with legacy unscoped key: status=%q err=%+v, want ok", ep, r.Status, r.Error)
		}
	}
}

func TestAPIKeyLastUsedTelemetryThrottled(t *testing.T) {
	srv := newTestServer(t)
	defer srv.Shutdown()

	origDebounce := apiKeyLastUsedDebounce
	t.Cleanup(func() { apiKeyLastUsedDebounce = origDebounce })
	apiKeyLastUsedDebounce = 5 * time.Minute

	createResp := callSubsonicEndpoint(t, srv, http.MethodGet,
		"/rest/onzoku/apiKey?"+base+"&u=admin&p=password&action=create&name=telemetry&scopes=browse", "")
	if createResp.Status != "ok" {
		t.Fatalf("create key: %+v", createResp)
	}
	keyID := createResp.OnzokuAPIKeys.APIKey[0].ID
	keyPlain := createResp.OnzokuAPIKeys.APIKey[0].Key

	// 1. First request records last_used_at and last_used_ip.
	r1 := callSubsonicEndpoint(t, srv, http.MethodGet,
		"/rest/ping.view?"+base+"&apiKey="+keyPlain, "203.0.113.10:44321")
	if r1.Status != "ok" {
		t.Fatalf("first ping failed: %+v", r1)
	}
	srv.bgWG.Wait()

	k1, err := srv.store.Users.GetAPIKeyByID(context.Background(), keyID)
	if err != nil || k1 == nil {
		t.Fatalf("GetAPIKeyByID: %v", err)
	}
	if !k1.LastUsedAt.Valid {
		t.Fatalf("expected LastUsedAt to be recorded on first request")
	}
	if k1.LastUsedIP != "203.0.113.10" {
		t.Errorf("LastUsedIP = %q, want 203.0.113.10", k1.LastUsedIP)
	}
	firstUsedAt := k1.LastUsedAt.Time

	// Verify list endpoint exposes lastUsedAt and lastUsedIp.
	listResp := callSubsonicEndpoint(t, srv, http.MethodGet,
		"/rest/onzoku/apiKey?"+base+"&u=admin&p=password&action=list&user=admin", "")
	found := false
	for _, item := range listResp.OnzokuAPIKeys.APIKey {
		if item.ID == keyID {
			found = true
			if item.LastUsedAt == "" || item.LastUsedIP != "203.0.113.10" {
				t.Errorf("list telemetry = (%q, %q), want non-empty & 203.0.113.10", item.LastUsedAt, item.LastUsedIP)
			}
		}
	}
	if !found {
		t.Fatalf("key %s missing from list", keyID)
	}

	// 2. Second request immediately from a different IP is throttled (no DB write).
	r2 := callSubsonicEndpoint(t, srv, http.MethodGet,
		"/rest/ping.view?"+base+"&apiKey="+keyPlain, "198.51.100.77:55555")
	if r2.Status != "ok" {
		t.Fatalf("second ping failed: %+v", r2)
	}
	srv.bgWG.Wait()

	k2, err := srv.store.Users.GetAPIKeyByID(context.Background(), keyID)
	if err != nil || k2 == nil {
		t.Fatalf("GetAPIKeyByID (2): %v", err)
	}
	if k2.LastUsedIP != "203.0.113.10" {
		t.Errorf("throttled request overwrote LastUsedIP: got %q, want 203.0.113.10", k2.LastUsedIP)
	}
	if !k2.LastUsedAt.Time.Equal(firstUsedAt) {
		t.Errorf("throttled request overwrote LastUsedAt: got %v, want %v", k2.LastUsedAt.Time, firstUsedAt)
	}

	// 3. Once debounce window elapses, next request updates DB with the new IP.
	apiKeyLastUsedDebounce = time.Nanosecond
	time.Sleep(2 * time.Millisecond)

	r3 := callSubsonicEndpoint(t, srv, http.MethodGet,
		"/rest/ping.view?"+base+"&apiKey="+keyPlain, "198.51.100.77:55555")
	if r3.Status != "ok" {
		t.Fatalf("third ping failed: %+v", r3)
	}
	srv.bgWG.Wait()

	k3, err := srv.store.Users.GetAPIKeyByID(context.Background(), keyID)
	if err != nil || k3 == nil {
		t.Fatalf("GetAPIKeyByID (3): %v", err)
	}
	if k3.LastUsedIP != "198.51.100.77" {
		t.Errorf("post-debounce LastUsedIP = %q, want 198.51.100.77", k3.LastUsedIP)
	}
	if !k3.LastUsedAt.Time.After(firstUsedAt) {
		t.Errorf("post-debounce LastUsedAt = %v, want after %v", k3.LastUsedAt.Time, firstUsedAt)
	}
}

func TestAPIKeyDevicePairDefaultNonAdminScopes(t *testing.T) {
	srv := newTestServer(t)
	defer srv.Shutdown()
	router := srv.Router()

	// Start pairing session.
	startReq := httptest.NewRequest(http.MethodPost, "http://localhost/rest/onzoku/devicePair/start",
		strings.NewReader(`{"deviceName":"Lounge TV"}`))
	startReq.Header.Set("Content-Type", "application/json")
	startRec := httptest.NewRecorder()
	router.ServeHTTP(startRec, startReq)
	if startRec.Code != http.StatusOK {
		t.Fatalf("start pairing: %d %s", startRec.Code, startRec.Body.String())
	}
	var startResp struct {
		Code      string `json:"code"`
		PollToken string `json:"pollToken"`
	}
	_ = json.Unmarshal(startRec.Body.Bytes(), &startResp)

	// Approve as admin.
	approveReq := httptest.NewRequest(http.MethodPost,
		"http://localhost/rest/onzoku/devicePair/approve?"+base+"&u=admin&p=password",
		strings.NewReader(`{"code":"`+startResp.Code+`"}`))
	approveReq.Header.Set("Content-Type", "application/json")
	approveRec := httptest.NewRecorder()
	router.ServeHTTP(approveRec, approveReq)
	if approveRec.Code != http.StatusOK {
		t.Fatalf("approve pairing: %d %s", approveRec.Code, approveRec.Body.String())
	}

	// Poll to obtain paired API key.
	pollReq := httptest.NewRequest(http.MethodGet,
		"http://localhost/rest/onzoku/devicePair/poll?pollToken="+url.QueryEscape(startResp.PollToken), nil)
	pollRec := httptest.NewRecorder()
	router.ServeHTTP(pollRec, pollReq)
	var pollResp struct {
		APIKey string `json:"apiKey"`
	}
	_ = json.Unmarshal(pollRec.Body.Bytes(), &pollResp)
	if pollResp.APIKey == "" {
		t.Fatalf("expected paired apiKey, got %s", pollRec.Body.String())
	}

	// Paired key can browse, but even though admin approved it, it CANNOT call admin endpoints.
	browseResp := callSubsonicEndpoint(t, srv, http.MethodGet,
		"/rest/getArtists.view?"+base+"&apiKey="+url.QueryEscape(pollResp.APIKey), "")
	if browseResp.Status != "ok" {
		t.Errorf("paired TV key browse failed: %+v", browseResp)
	}
	adminResp := callSubsonicEndpoint(t, srv, http.MethodGet,
		"/rest/getUsers.view?"+base+"&apiKey="+url.QueryEscape(pollResp.APIKey), "")
	if adminResp.Status != "failed" || adminResp.Error == nil || adminResp.Error.Code != subsonic.ErrForbidden {
		t.Errorf("paired TV key should be denied admin endpoint, got %+v", adminResp)
	}
}
