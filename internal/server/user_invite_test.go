package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pulsar-dt/onzoku/internal/subsonic"
)

func TestUserInviteFullFlow(t *testing.T) {
	srv := newTestServer(t)
	defer srv.Shutdown()

	router := srv.Router()

	postJSON := func(target string, body any) *httptest.ResponseRecorder {
		t.Helper()
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal body: %v", err)
		}
		req := httptest.NewRequest(http.MethodPost, target, bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}

	// 1. Admin creates passwordless invite user.
	rec := postJSON("http://localhost/rest/onzoku/admin/users/invite?u=admin&p=password&v=1.16.1&c=test&f=json", map[string]any{
		"username":   "carol",
		"email":      "carol@example.com",
		"maxBitRate": 320,
		"roles": map[string]bool{
			"streamRole":   true,
			"playlistRole": true,
			"downloadRole": true,
		},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("invite create status = %d, body = %s", rec.Code, rec.Body.String())
	}

	var inviteResp struct {
		Status    string `json:"status"`
		Username  string `json:"username"`
		Token     string `json:"token"`
		ExpiresAt string `json:"expiresAt"`
		Path      string `json:"path"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &inviteResp); err != nil {
		t.Fatalf("unmarshal invite resp: %v", err)
	}
	if inviteResp.Status != "ok" || inviteResp.Username != "carol" || inviteResp.Token == "" || inviteResp.Path != "/invite/"+inviteResp.Token {
		t.Fatalf("unexpected invite response: %+v", inviteResp)
	}
	if _, err := time.Parse(time.RFC3339, inviteResp.ExpiresAt); err != nil {
		t.Fatalf("invalid expiresAt %q: %v", inviteResp.ExpiresAt, err)
	}

	// Duplicate username should return 409 Conflict.
	dupRec := postJSON("http://localhost/rest/onzoku/admin/users/invite.view?u=admin&p=password&v=1.16.1&c=test&f=json", map[string]any{
		"username": "carol",
	})
	if dupRec.Code != http.StatusConflict {
		t.Fatalf("duplicate invite status = %d, want 409 (body=%s)", dupRec.Code, dupRec.Body.String())
	}

	// 2. Blank password login MUST fail before claiming invite.
	pingBlank := httptest.NewRequest(http.MethodGet, "http://localhost/rest/ping.view?u=carol&p=&v=1.16.1&c=test&f=json", nil)
	pingBlankRec := httptest.NewRecorder()
	router.ServeHTTP(pingBlankRec, pingBlank)
	if strings.Contains(pingBlankRec.Body.String(), `"status":"ok"`) {
		t.Fatalf("blank password login unexpectedly succeeded: %s", pingBlankRec.Body.String())
	}

	// 3. GET /rest/onzoku/invite/info succeeds (both plain and .view).
	for _, path := range []string{"/rest/onzoku/invite/info", "/rest/onzoku/invite/info.view"} {
		infoReq := httptest.NewRequest(http.MethodGet, "http://localhost"+path+"?token="+url.QueryEscape(inviteResp.Token), nil)
		infoRec := httptest.NewRecorder()
		router.ServeHTTP(infoRec, infoReq)
		if infoRec.Code != http.StatusOK {
			t.Fatalf("GET %s status = %d, body = %s", path, infoRec.Code, infoRec.Body.String())
		}
		var infoResp struct {
			Status    string `json:"status"`
			Username  string `json:"username"`
			Kind      string `json:"kind"`
			ExpiresAt string `json:"expiresAt"`
		}
		if err := json.Unmarshal(infoRec.Body.Bytes(), &infoResp); err != nil {
			t.Fatalf("unmarshal info resp: %v", err)
		}
		if infoResp.Status != "ok" || infoResp.Username != "carol" || infoResp.Kind != "invite" || infoResp.ExpiresAt != inviteResp.ExpiresAt {
			t.Fatalf("unexpected info response: %+v", infoResp)
		}
	}

	// 4. POST /rest/onzoku/invite/accept sets password + renames user + updates email.
	acceptRec := postJSON("http://localhost/rest/onzoku/invite/accept", map[string]any{
		"token":       inviteResp.Token,
		"password":    "my-secret-pass",
		"newUsername": "carol_renamed",
		"email":       "carol.new@example.com",
	})
	if acceptRec.Code != http.StatusOK {
		t.Fatalf("invite accept status = %d, body = %s", acceptRec.Code, acceptRec.Body.String())
	}
	var acceptResp struct {
		Status   string `json:"status"`
		Username string `json:"username"`
	}
	if err := json.Unmarshal(acceptRec.Body.Bytes(), &acceptResp); err != nil {
		t.Fatalf("unmarshal accept resp: %v", err)
	}
	if acceptResp.Status != "ok" || acceptResp.Username != "carol_renamed" {
		t.Fatalf("unexpected accept resp: %+v", acceptResp)
	}

	// 5. Replay of same token fails with 404 on both /info and /accept.
	replayInfoReq := httptest.NewRequest(http.MethodGet, "http://localhost/rest/onzoku/invite/info?token="+url.QueryEscape(inviteResp.Token), nil)
	replayInfoRec := httptest.NewRecorder()
	router.ServeHTTP(replayInfoRec, replayInfoReq)
	if replayInfoRec.Code != http.StatusNotFound {
		t.Fatalf("replay info status = %d, want 404 (body=%s)", replayInfoRec.Code, replayInfoRec.Body.String())
	}

	replayAcceptRec := postJSON("http://localhost/rest/onzoku/invite/accept", map[string]any{
		"token":    inviteResp.Token,
		"password": "another-password",
	})
	if replayAcceptRec.Code != http.StatusNotFound {
		t.Fatalf("replay accept status = %d, want 404 (body=%s)", replayAcceptRec.Code, replayAcceptRec.Body.String())
	}

	// 6. New username + password authenticates cleanly, and roles/email/maxBitRate are preserved.
	pingOK := httptest.NewRequest(http.MethodGet, "http://localhost/rest/ping.view?u=carol_renamed&p=my-secret-pass&v=1.16.1&c=test&f=json", nil)
	pingOKRec := httptest.NewRecorder()
	router.ServeHTTP(pingOKRec, pingOK)
	if pingOKRec.Code != http.StatusOK || !strings.Contains(pingOKRec.Body.String(), `"status":"ok"`) {
		t.Fatalf("new credentials ping failed: status=%d body=%s", pingOKRec.Code, pingOKRec.Body.String())
	}

	u, err := srv.store.Users.GetUserByUsername(context.Background(), "carol_renamed")
	if err != nil || u == nil {
		t.Fatalf("GetUserByUsername(carol_renamed): user=%v err=%v", u, err)
	}
	if u.Email != "carol.new@example.com" || u.MaxBitRate != 320 || !u.RolePlaylist || !u.RoleDownload || u.RoleAdmin {
		t.Fatalf("unexpected user fields after accept: %+v", u)
	}

	// Non-admin cannot generate invite or reset link.
	nonAdminRec := postJSON("http://localhost/rest/onzoku/admin/users/invite?u=carol_renamed&p=my-secret-pass&v=1.16.1&c=test&f=json", map[string]any{
		"username": "dave",
	})
	if strings.Contains(nonAdminRec.Body.String(), `"status":"ok"`) {
		t.Fatalf("non-admin invite unexpectedly succeeded: %s", nonAdminRec.Body.String())
	}
}

func TestUserResetLinkFlow(t *testing.T) {
	srv := newTestServer(t)
	defer srv.Shutdown()

	router := srv.Router()

	postJSON := func(target string, body any) *httptest.ResponseRecorder {
		t.Helper()
		raw, _ := json.Marshal(body)
		req := httptest.NewRequest(http.MethodPost, target, bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}

	// Create an existing user with known password.
	createRec := postJSON("http://localhost/rest/onzoku/admin/users/invite?u=admin&p=password&v=1.16.1&c=test&f=json", map[string]any{
		"username": "bob",
	})
	if createRec.Code != http.StatusOK {
		t.Fatalf("create bob via invite failed: %d %s", createRec.Code, createRec.Body.String())
	}
	var firstInvite struct {
		Token string `json:"token"`
	}
	_ = json.Unmarshal(createRec.Body.Bytes(), &firstInvite)
	acceptFirst := postJSON("http://localhost/rest/onzoku/invite/accept", map[string]any{
		"token":    firstInvite.Token,
		"password": "oldpassword",
	})
	if acceptFirst.Code != http.StatusOK {
		t.Fatalf("accept first invite failed: %d %s", acceptFirst.Code, acceptFirst.Body.String())
	}

	// Admin generates first reset link, then overwrites with a second reset link.
	r1Rec := postJSON("http://localhost/rest/onzoku/admin/users/reset-link?u=admin&p=password&v=1.16.1&c=test&f=json", map[string]any{
		"username": "bob",
	})
	if r1Rec.Code != http.StatusOK {
		t.Fatalf("reset-link 1 status = %d, body = %s", r1Rec.Code, r1Rec.Body.String())
	}
	var r1 struct {
		Token string `json:"token"`
	}
	_ = json.Unmarshal(r1Rec.Body.Bytes(), &r1)

	r2Rec := postJSON("http://localhost/rest/onzoku/admin/users/reset-link.view?u=admin&p=password&v=1.16.1&c=test&f=json", map[string]any{
		"username":     "bob",
		"expiresHours": 24,
	})
	if r2Rec.Code != http.StatusOK {
		t.Fatalf("reset-link 2 status = %d, body = %s", r2Rec.Code, r2Rec.Body.String())
	}
	var r2 struct {
		Status   string `json:"status"`
		Username string `json:"username"`
		Token    string `json:"token"`
		Path     string `json:"path"`
	}
	_ = json.Unmarshal(r2Rec.Body.Bytes(), &r2)
	if r2.Status != "ok" || r2.Username != "bob" || r2.Token == "" || r2.Token == r1.Token || r2.Path != "/invite/"+r2.Token {
		t.Fatalf("unexpected reset-link 2 resp: %+v", r2)
	}

	// Old reset token must no longer be valid (overwritten).
	oldInfoReq := httptest.NewRequest(http.MethodGet, "http://localhost/rest/onzoku/invite/info?token="+url.QueryEscape(r1.Token), nil)
	oldInfoRec := httptest.NewRecorder()
	router.ServeHTTP(oldInfoRec, oldInfoReq)
	if oldInfoRec.Code != http.StatusNotFound {
		t.Fatalf("overwritten reset token status = %d, want 404", oldInfoRec.Code)
	}

	// New reset token info reports kind="reset".
	infoReq := httptest.NewRequest(http.MethodGet, "http://localhost/rest/onzoku/invite/info?token="+url.QueryEscape(r2.Token), nil)
	infoRec := httptest.NewRecorder()
	router.ServeHTTP(infoRec, infoReq)
	if infoRec.Code != http.StatusOK {
		t.Fatalf("reset info status = %d, body = %s", infoRec.Code, infoRec.Body.String())
	}
	var infoResp struct {
		Kind     string `json:"kind"`
		Username string `json:"username"`
	}
	_ = json.Unmarshal(infoRec.Body.Bytes(), &infoResp)
	if infoResp.Kind != "reset" || infoResp.Username != "bob" {
		t.Fatalf("unexpected reset info: %+v", infoResp)
	}

	// User resets password using the reset link.
	acceptRec := postJSON("http://localhost/rest/onzoku/invite/accept.view", map[string]any{
		"token":    r2.Token,
		"password": "brand-new-password",
	})
	if acceptRec.Code != http.StatusOK {
		t.Fatalf("reset accept status = %d, body = %s", acceptRec.Code, acceptRec.Body.String())
	}

	// Old password fails; new password succeeds.
	oldPing := httptest.NewRequest(http.MethodGet, "http://localhost/rest/ping.view?u=bob&p=oldpassword&v=1.16.1&c=test&f=json", nil)
	oldPingRec := httptest.NewRecorder()
	router.ServeHTTP(oldPingRec, oldPing)
	if strings.Contains(oldPingRec.Body.String(), `"status":"ok"`) {
		t.Fatalf("old password unexpectedly still works: %s", oldPingRec.Body.String())
	}

	newPing := httptest.NewRequest(http.MethodGet, "http://localhost/rest/ping.view?u=bob&p=brand-new-password&v=1.16.1&c=test&f=json", nil)
	newPingRec := httptest.NewRecorder()
	router.ServeHTTP(newPingRec, newPing)
	if newPingRec.Code != http.StatusOK || !strings.Contains(newPingRec.Body.String(), `"status":"ok"`) {
		t.Fatalf("new password ping failed: status=%d body=%s", newPingRec.Code, newPingRec.Body.String())
	}
}

func TestUserInviteExpiredTokenReturns410(t *testing.T) {
	srv := newTestServer(t)
	defer srv.Shutdown()

	ctx := context.Background()
	admin, err := srv.store.Users.GetUserByUsername(ctx, "admin")
	if err != nil || admin == nil {
		t.Fatalf("load admin: %v", err)
	}

	rawToken := "expired-test-token-1234567890"
	expiredRec := userInviteTokenRecord{
		Hash:      hashInviteToken(rawToken),
		ExpiresAt: time.Now().UTC().Add(-1 * time.Hour).Format(time.RFC3339),
		Kind:      inviteKindReset,
	}
	encoded, _ := json.Marshal(expiredRec)
	if err := srv.store.Users.SetUserProp(ctx, admin.ID, inviteTokenPropKey, string(encoded)); err != nil {
		t.Fatalf("SetUserProp: %v", err)
	}

	router := srv.Router()

	// GET /rest/onzoku/invite/info -> 410 Gone
	infoReq := httptest.NewRequest(http.MethodGet, "http://localhost/rest/onzoku/invite/info?token="+url.QueryEscape(rawToken), nil)
	infoRec := httptest.NewRecorder()
	router.ServeHTTP(infoRec, infoReq)
	if infoRec.Code != http.StatusGone {
		t.Fatalf("expired info status = %d, want 410 (body=%s)", infoRec.Code, infoRec.Body.String())
	}

	// POST /rest/onzoku/invite/accept -> 410 Gone
	body, _ := json.Marshal(map[string]any{
		"token":    rawToken,
		"password": "should-not-work",
	})
	acceptReq := httptest.NewRequest(http.MethodPost, "http://localhost/rest/onzoku/invite/accept", bytes.NewReader(body))
	acceptReq.Header.Set("Content-Type", "application/json")
	acceptRec := httptest.NewRecorder()
	router.ServeHTTP(acceptRec, acceptReq)
	if acceptRec.Code != http.StatusGone {
		t.Fatalf("expired accept status = %d, want 410 (body=%s)", acceptRec.Code, acceptRec.Body.String())
	}

	// Admin password must remain unchanged.
	adminAfter, _ := srv.store.Users.GetUserByUsername(ctx, "admin")
	if !subsonic.ValidateCredentials(adminAfter.Password, &subsonic.Params{Password: "password"}) {
		t.Fatalf("admin password was modified despite expired token")
	}
}

func TestInvitePageAndTokenRedaction(t *testing.T) {
	srv := newTestServer(t)
	defer srv.Shutdown()

	router := srv.Router()

	// 1. Without WebDir, /invite/{token} renders fallback page with kikite://invite link.
	req := httptest.NewRequest(http.MethodGet, "http://music.example.com/invite/tok123", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /invite/tok123 status = %d, want 200", rec.Code)
	}
	if rec.Header().Get("Referrer-Policy") != "no-referrer" {
		t.Fatalf("Referrer-Policy = %q, want no-referrer", rec.Header().Get("Referrer-Policy"))
	}
	if !strings.Contains(rec.Body.String(), "kikite://invite?") || !strings.Contains(rec.Body.String(), "token=tok123") {
		t.Fatalf("fallback page missing kikite://invite link: %s", rec.Body.String())
	}

	// 2. With WebDir containing index.html, /invite/{token} serves SPA index.html.
	webDir := t.TempDir()
	const spaHTML = "<!doctype html><html><body>Kikite SPA</body></html>"
	if err := os.WriteFile(filepath.Join(webDir, "index.html"), []byte(spaHTML), 0o600); err != nil {
		t.Fatalf("write index.html: %v", err)
	}
	srv.config.WebDir = webDir
	spaReq := httptest.NewRequest(http.MethodGet, "http://music.example.com/invite/tok123", nil)
	spaRec := httptest.NewRecorder()
	router.ServeHTTP(spaRec, spaReq)
	if spaRec.Code != http.StatusOK || spaRec.Body.String() != spaHTML {
		t.Fatalf("SPA /invite/tok123 status=%d body=%q", spaRec.Code, spaRec.Body.String())
	}

	// 3. Access log query redacts token parameter.
	logReq := httptest.NewRequest(http.MethodGet, "http://localhost/rest/onzoku/invite/info?token=supersecret123", nil)
	logged := accessLogQuery(logReq)
	if strings.Contains(logged, "supersecret123") || !strings.Contains(logged, "token=***") {
		t.Fatalf("accessLogQuery did not redact token: %q", logged)
	}
}

func TestAccessLogPathRedactsInviteToken(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"/invite/secretToken", "/invite/***"},
		{"/invite/abc-123_XYZ", "/invite/***"},
		{"/invite/", "/invite/"},
		{"/invite", "/invite"},
		{"/rest/onzoku/invite/info", "/rest/onzoku/invite/info"},
		{"/rest/ping.view", "/rest/ping.view"},
		{"/share/public123", "/share/public123"},
	}
	for _, tc := range cases {
		if got := accessLogPath(tc.in); got != tc.want {
			t.Errorf("accessLogPath(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestUserInviteAcceptConcurrentRedemption(t *testing.T) {
	srv := newTestServer(t)
	defer srv.Shutdown()

	router := srv.Router()

	createBody, _ := json.Marshal(map[string]any{
		"username": "concurrent_user",
	})
	createReq := httptest.NewRequest(http.MethodPost, "http://localhost/rest/onzoku/admin/users/invite?u=admin&p=password&v=1.16.1&c=test&f=json", bytes.NewReader(createBody))
	createReq.Header.Set("Content-Type", "application/json")
	createRec := httptest.NewRecorder()
	router.ServeHTTP(createRec, createReq)
	if createRec.Code != http.StatusOK {
		t.Fatalf("create invite status = %d, body = %s", createRec.Code, createRec.Body.String())
	}
	var inviteResp struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(createRec.Body.Bytes(), &inviteResp); err != nil || inviteResp.Token == "" {
		t.Fatalf("unmarshal invite resp: err=%v token=%q", err, inviteResp.Token)
	}

	start := make(chan struct{})
	codes := make([]int, 2)
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			body, _ := json.Marshal(map[string]any{
				"token":    inviteResp.Token,
				"password": "pass-" + string(rune('a'+idx)),
			})
			req := httptest.NewRequest(http.MethodPost, "http://localhost/rest/onzoku/invite/accept", bytes.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			<-start
			router.ServeHTTP(rec, req)
			codes[idx] = rec.Code
		}(i)
	}
	close(start)
	wg.Wait()

	okCount := 0
	notFoundCount := 0
	for _, code := range codes {
		switch code {
		case http.StatusOK:
			okCount++
		case http.StatusNotFound:
			notFoundCount++
		default:
			t.Fatalf("unexpected status code in concurrent accept: %v", codes)
		}
	}
	if okCount != 1 || notFoundCount != 1 {
		t.Fatalf("expected exactly one 200 and one 404, got %v", codes)
	}
}
