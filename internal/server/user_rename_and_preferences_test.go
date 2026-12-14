package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/rapidfuge/onzoku/internal/config"
	"github.com/rapidfuge/onzoku/internal/logging"
	"github.com/rapidfuge/onzoku/internal/subsonic"
)

func TestUpdateUserRenameAdminAndRegularUser(t *testing.T) {
	srv := newTestServer(t)
	defer srv.Shutdown()

	// Warm auth cache for both admin and alice.
	if st, _, raw := doRequest(t, srv, "u=admin&p=password&v=1.16.1&c=test&f=json"); st != "ok" {
		t.Fatalf("initial admin ping failed: %s", raw)
	}
	if st, _, raw := doRequest(t, srv, "u=alice&p=wonderland&v=1.16.1&c=test&f=json"); st != "ok" {
		t.Fatalf("initial alice ping failed: %s", raw)
	}

	// Reject invalid newUsername values (whitespace, control chars, too long, path traversal).
	invalidNames := []string{
		"bad name",
		"bad\tname",
		"bad\nname",
		"a/b",
		`a\b`,
		"..",
		strings.Repeat("a", 65),
	}
	for _, bad := range invalidNames {
		q := "u=admin&p=password&" + testQS + "&username=alice&newUsername=" + url.QueryEscape(bad)
		res := callREST(t, srv, http.MethodGet, "updateUser.view?"+q)
		if res.Status != "failed" || res.Error == nil || res.Error.Code != subsonic.ErrMissingParameter {
			t.Fatalf("newUsername %q: got %+v, want failed with ErrMissingParameter (%d)", bad, res, subsonic.ErrMissingParameter)
		}
	}

	// Reject duplicate username (renaming admin to existing user alice).
	dupQ := "u=admin&p=password&" + testQS + "&username=admin&newUsername=alice"
	dupRes := callREST(t, srv, http.MethodGet, "updateUser.view?"+dupQ)
	if dupRes.Status != "failed" || dupRes.Error == nil || dupRes.Error.Code != subsonic.ErrMissingParameter {
		t.Fatalf("duplicate rename got %+v, want ErrMissingParameter (%d)", dupRes, subsonic.ErrMissingParameter)
	}
	if !strings.Contains(strings.ToLower(dupRes.Error.Message), "already exists") {
		t.Fatalf("duplicate rename message = %q, want 'username already exists'", dupRes.Error.Message)
	}

	// Rename admin -> superadmin.
	renameAdminQ := "u=admin&p=password&" + testQS + "&username=admin&newUsername=" + url.QueryEscape("  superadmin  ")
	res := callREST(t, srv, http.MethodGet, "updateUser.view?"+renameAdminQ)
	if res.Status != "ok" {
		t.Fatalf("rename admin failed: %+v", res)
	}

	ctx := context.Background()
	u, err := srv.store.Users.GetUserByUsername(ctx, "superadmin")
	if err != nil || u == nil {
		t.Fatalf("GetUserByUsername(superadmin): u=%v err=%v", u, err)
	}
	if u.Name != "superadmin" {
		t.Fatalf("renamed admin Name = %q, want superadmin", u.Name)
	}

	// Auth with old username must fail; auth with new username must succeed.
	if st, code, raw := doRequest(t, srv, "u=admin&p=password&v=1.16.1&c=test&f=json"); st != "failed" || code != subsonic.ErrWrongCredentials {
		t.Fatalf("auth with old admin username: status=%s code=%d raw=%s, want failed/40", st, code, raw)
	}
	if st, _, raw := doRequest(t, srv, "u=superadmin&p=password&v=1.16.1&c=test&f=json"); st != "ok" {
		t.Fatalf("auth with new superadmin username failed: %s", raw)
	}

	// Rename alice -> alicia using superadmin.
	renameAliceQ := "u=superadmin&p=password&" + testQS + "&username=alice&newUsername=alicia"
	res = callREST(t, srv, http.MethodGet, "updateUser.view?"+renameAliceQ)
	if res.Status != "ok" {
		t.Fatalf("rename alice failed: %+v", res)
	}
	if st, code, raw := doRequest(t, srv, "u=alice&p=wonderland&v=1.16.1&c=test&f=json"); st != "failed" || code != subsonic.ErrWrongCredentials {
		t.Fatalf("auth with old alice username: status=%s code=%d raw=%s, want failed/40", st, code, raw)
	}
	if st, _, raw := doRequest(t, srv, "u=alicia&p=wonderland&v=1.16.1&c=test&f=json"); st != "ok" {
		t.Fatalf("auth with new alicia username failed: %s", raw)
	}

	// Verify server restart against the same DB does NOT recreate a default "admin" user.
	dataDir := srv.config.DataDir
	srv.Shutdown()

	conf2, err := config.Load(config.LoadOptions{DataDir: dataDir})
	if err != nil {
		t.Fatalf("config reload: %v", err)
	}
	logger2, err := logging.New("debug", conf2.LogFile(), 100)
	if err != nil {
		t.Fatalf("logging reload: %v", err)
	}
	t.Cleanup(func() { _ = logger2.Close() })

	srv2, err := NewServer(conf2, logger2)
	if err != nil {
		t.Fatalf("NewServer reload: %v", err)
	}
	if err := srv2.Init(); err != nil {
		t.Fatalf("Init reload: %v", err)
	}
	defer srv2.Shutdown()

	users, err := srv2.store.Users.GetAllUsers(ctx)
	if err != nil {
		t.Fatalf("GetAllUsers after restart: %v", err)
	}
	if len(users) != 2 {
		t.Fatalf("user count after restart = %d, want 2", len(users))
	}
	if recreated, _ := srv2.store.Users.GetUserByUsername(ctx, "admin"); recreated != nil {
		t.Fatalf("restart recreated default admin user: %+v", recreated)
	}
}

func TestUserPreferencesSync(t *testing.T) {
	srv := newTestServer(t)
	defer srv.Shutdown()
	router := srv.Router()

	type prefsResp struct {
		Status      string         `json:"status"`
		Preferences map[string]any `json:"preferences"`
		UpdatedAt   int64          `json:"updatedAt"`
		Error       string         `json:"error"`
	}

	callPrefs := func(method, auth string, rawBody []byte) (*httptest.ResponseRecorder, prefsResp) {
		t.Helper()
		req := httptest.NewRequest(method, "http://localhost/rest/onzoku/user/preferences?"+auth+"&v=1.16.1&c=test&f=json", bytes.NewReader(rawBody))
		if rawBody != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		var out prefsResp
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return w, out
	}

	aliceAuth := "u=alice&p=wonderland"
	adminAuth := "u=admin&p=password"

	// 1. Default empty preferences on first GET.
	w, resp := callPrefs(http.MethodGet, aliceAuth, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("initial GET status = %d, body = %s", w.Code, w.Body.String())
	}
	if resp.Status != "ok" || resp.UpdatedAt != 0 || resp.Preferences == nil || len(resp.Preferences) != 0 {
		t.Fatalf("initial GET = %+v, want status=ok updatedAt=0 empty map", resp)
	}

	// 2. PUT saves preferences and returns updatedAt > 0.
	putBody, _ := json.Marshal(map[string]any{
		"preferences": map[string]any{
			"theme":  "midnight",
			"volume": 0.75,
			"nested": map[string]any{"eq": true},
		},
	})
	w, resp = callPrefs(http.MethodPut, aliceAuth, putBody)
	if w.Code != http.StatusOK {
		t.Fatalf("PUT status = %d, body = %s", w.Code, w.Body.String())
	}
	if resp.Status != "ok" || resp.UpdatedAt <= 0 || resp.Preferences["theme"] != "midnight" {
		t.Fatalf("PUT resp = %+v", resp)
	}
	firstUpdatedAt := resp.UpdatedAt

	// 3. GET reads back saved preferences.
	w, resp = callPrefs(http.MethodGet, aliceAuth, nil)
	if w.Code != http.StatusOK || resp.UpdatedAt != firstUpdatedAt || resp.Preferences["theme"] != "midnight" || resp.Preferences["volume"] != 0.75 {
		t.Fatalf("GET after PUT = %d %+v", w.Code, resp)
	}

	// 4. PUT with merge=true shallow-merges keys.
	mergeBody, _ := json.Marshal(map[string]any{
		"merge": true,
		"preferences": map[string]any{
			"volume":   0.5,
			"language": "ja",
		},
	})
	w, resp = callPrefs(http.MethodPut, aliceAuth, mergeBody)
	if w.Code != http.StatusOK {
		t.Fatalf("merge PUT status = %d, body = %s", w.Code, w.Body.String())
	}
	if resp.Preferences["theme"] != "midnight" || resp.Preferences["volume"] != 0.5 || resp.Preferences["language"] != "ja" {
		t.Fatalf("merged preferences = %+v", resp.Preferences)
	}

	// 5. Isolation: admin still has empty preferences, and saving admin's does not affect alice.
	w, resp = callPrefs(http.MethodGet, adminAuth, nil)
	if w.Code != http.StatusOK || len(resp.Preferences) != 0 || resp.UpdatedAt != 0 {
		t.Fatalf("admin GET before save = %d %+v, want empty", w.Code, resp)
	}
	adminBody, _ := json.Marshal(map[string]any{
		"preferences": map[string]any{"theme": "light"},
	})
	w, resp = callPrefs(http.MethodPost, adminAuth, adminBody)
	if w.Code != http.StatusOK || resp.Preferences["theme"] != "light" {
		t.Fatalf("admin POST = %d %+v", w.Code, resp)
	}
	w, resp = callPrefs(http.MethodGet, aliceAuth, nil)
	if w.Code != http.StatusOK || resp.Preferences["theme"] != "midnight" {
		t.Fatalf("alice preferences affected by admin: %+v", resp)
	}

	// 6. Persistence across user rename (alice -> alice_new).
	renameQ := adminAuth + "&" + testQS + "&username=alice&newUsername=alice_new"
	renameRes := callREST(t, srv, http.MethodGet, "updateUser.view?"+renameQ)
	if renameRes.Status != "ok" {
		t.Fatalf("rename alice failed: %+v", renameRes)
	}
	w, resp = callPrefs(http.MethodGet, "u=alice_new&p=wonderland", nil)
	if w.Code != http.StatusOK || resp.Preferences["theme"] != "midnight" || resp.Preferences["language"] != "ja" {
		t.Fatalf("preferences lost after rename: code=%d resp=%+v", w.Code, resp)
	}

	// 7. Validation errors: missing/null preferences and non-object preferences.
	w, _ = callPrefs(http.MethodPut, adminAuth, []byte(`{"merge":true}`))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("missing preferences status = %d, want 400", w.Code)
	}
	w, _ = callPrefs(http.MethodPut, adminAuth, []byte(`{"preferences":["not","an","object"]}`))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("array preferences status = %d, want 400", w.Code)
	}

	// 8. Oversized payload (> 256 KiB) rejected with 413.
	oversized, _ := json.Marshal(map[string]any{
		"preferences": map[string]any{
			"blob": strings.Repeat("x", maxUserPreferencesBytes+1024),
		},
	})
	w, _ = callPrefs(http.MethodPut, adminAuth, oversized)
	if w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized payload status = %d, want 413 (body=%s)", w.Code, w.Body.String())
	}
}
