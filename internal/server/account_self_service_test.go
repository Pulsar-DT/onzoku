package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/pulsar-dt/onzoku/internal/db"
	"github.com/pulsar-dt/onzoku/internal/subsonic"
)

func TestSeededAdminDefaultEmailIsEmpty(t *testing.T) {
	srv := newTestServer(t)
	defer srv.Shutdown()

	ctx := context.Background()
	admin, err := srv.store.Users.GetUserByUsername(ctx, "admin")
	if err != nil || admin == nil {
		t.Fatalf("GetUserByUsername(admin): user=%v err=%v", admin, err)
	}
	if admin.Email != "" {
		t.Fatalf("seeded admin Email = %q, want empty string", admin.Email)
	}

	router := srv.Router()
	req := httptest.NewRequest(http.MethodGet, "http://localhost/rest/onzoku/user/account?u=admin&p=password&v=1.16.1&c=test&f=json", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /rest/onzoku/user/account status = %d, body = %s", rec.Code, rec.Body.String())
	}

	var resp struct {
		Status  string               `json:"status"`
		Account onzokuAccountPayload `json:"account"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal response: %v (body=%s)", err, rec.Body.String())
	}
	if resp.Status != "ok" || resp.Account.Username != "admin" || resp.Account.Email != "" || !resp.Account.AdminRole || !resp.Account.SettingsRole {
		t.Fatalf("unexpected admin account response: %+v", resp)
	}
}

func TestOnzokuUserAccountSelfServiceNonAdmin(t *testing.T) {
	srv := newTestServer(t)
	defer srv.Shutdown()
	ctx := context.Background()

	encPass, err := subsonic.EncryptPassword("initialpass")
	if err != nil {
		t.Fatalf("EncryptPassword: %v", err)
	}
	bob := &db.UserModel{
		ID:           subsonic.GenerateID(),
		UserName:     "bob",
		Name:         "bob",
		Email:        "bob@example.com",
		Password:     encPass,
		RoleAdmin:    false,
		RoleSettings: false,
		RoleStream:   true,
		MaxBitRate:   192,
	}
	if err := srv.store.Users.CreateUser(ctx, bob); err != nil {
		t.Fatalf("CreateUser(bob): %v", err)
	}

	router := srv.Router()

	type accountResp struct {
		Status  string               `json:"status"`
		Account onzokuAccountPayload `json:"account"`
		Error   string               `json:"error"`
	}

	callAccount := func(method, path, auth string, body any) (*httptest.ResponseRecorder, accountResp) {
		t.Helper()
		var raw []byte
		if body != nil {
			raw, _ = json.Marshal(body)
		}
		req := httptest.NewRequest(method, "http://localhost"+path+"?"+auth+"&v=1.16.1&c=test&f=json", bytes.NewReader(raw))
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		var out accountResp
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec, out
	}

	bobAuth := "u=bob&p=initialpass"

	// 1. Non-admin (adminRole=false, settingsRole=false) can GET their own account (both /account and /account.view).
	for _, p := range []string{"/rest/onzoku/user/account", "/rest/onzoku/user/account.view"} {
		rec, resp := callAccount(http.MethodGet, p, bobAuth, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s status = %d, body = %s", p, rec.Code, rec.Body.String())
		}
		if resp.Status != "ok" || resp.Account.Username != "bob" || resp.Account.Email != "bob@example.com" || resp.Account.AdminRole || resp.Account.SettingsRole {
			t.Fatalf("GET %s resp = %+v", p, resp)
		}
	}

	// 2. Duplicate username rejected with 409 Conflict.
	rec, _ := callAccount(http.MethodPut, "/rest/onzoku/user/account", bobAuth, map[string]any{
		"newUsername": "admin",
	})
	if rec.Code != http.StatusConflict {
		t.Fatalf("duplicate username status = %d, want 409 (body=%s)", rec.Code, rec.Body.String())
	}

	// 3. Invalid username and invalid email rejected with 400 Bad Request.
	rec, _ = callAccount(http.MethodPut, "/rest/onzoku/user/account", bobAuth, map[string]any{
		"newUsername": "bad name",
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid username status = %d, want 400 (body=%s)", rec.Code, rec.Body.String())
	}
	rec, _ = callAccount(http.MethodPut, "/rest/onzoku/user/account", bobAuth, map[string]any{
		"email": "not-an-email",
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid email status = %d, want 400 (body=%s)", rec.Code, rec.Body.String())
	}

	// 4. Clear email to empty string.
	rec, resp := callAccount(http.MethodPut, "/rest/onzoku/user/account", bobAuth, map[string]any{
		"email": "",
	})
	if rec.Code != http.StatusOK || resp.Status != "ok" || resp.Account.Email != "" {
		t.Fatalf("clear email: code=%d resp=%+v body=%s", rec.Code, resp, rec.Body.String())
	}

	// 5. Rename, set new email, change password (including enc:-prefixed plain string), and attempt privilege escalation (must be ignored).
	rec, resp = callAccount(http.MethodPut, "/rest/onzoku/user/account", bobAuth, map[string]any{
		"newUsername":  "bobby",
		"email":        "bobby@example.org",
		"password":     "enc:literalPass!",
		"adminRole":    true,
		"settingsRole": true,
		"maxBitRate":   0,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("self-service PUT status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if resp.Status != "ok" || resp.Account.Username != "bobby" || resp.Account.Email != "bobby@example.org" || resp.Account.AdminRole || resp.Account.SettingsRole {
		t.Fatalf("self-service PUT resp = %+v", resp)
	}

	// Verify DB state: Name updated, roles and MaxBitRate untouched.
	updated, err := srv.store.Users.GetUser(ctx, bob.ID)
	if err != nil || updated == nil {
		t.Fatalf("GetUser(bob.ID): user=%v err=%v", updated, err)
	}
	if updated.UserName != "bobby" || updated.Name != "bobby" || updated.Email != "bobby@example.org" {
		t.Fatalf("updated DB fields = %+v", updated)
	}
	if updated.RoleAdmin || updated.RoleSettings || updated.MaxBitRate != 192 {
		t.Fatalf("roles or MaxBitRate mutated: admin=%v settings=%v maxBitRate=%d", updated.RoleAdmin, updated.RoleSettings, updated.MaxBitRate)
	}

	// Verify auth cache was cleared: old credentials fail, new credentials succeed.
	if st, code, raw := doRequest(t, srv, "u=bob&p=initialpass&v=1.16.1&c=test&f=json"); st != "failed" || code != subsonic.ErrWrongCredentials {
		t.Fatalf("old credentials should fail: status=%s code=%d raw=%s", st, code, raw)
	}
	if st, code, raw := doRequest(t, srv, "u=bobby&p=initialpass&v=1.16.1&c=test&f=json"); st != "failed" || code != subsonic.ErrWrongCredentials {
		t.Fatalf("old password with new username should fail: status=%s code=%d raw=%s", st, code, raw)
	}
	// Note: Subsonic query param p= decodes "enc:" prefix as hex, so use token+salt or update to normal password to test query auth;
	// verify decrypted stored password directly first!
	plain, err := subsonic.DecryptPassword(updated.Password)
	if err != nil || plain != "enc:literalPass!" {
		t.Fatalf("stored password decrypt = %q (err=%v), want %q", plain, err, "enc:literalPass!")
	}

	// Also update to a regular password and verify Subsonic ping auth works with the new username + password.
	// Authenticate using Subsonic token+salt for "enc:literalPass!"? Or test normal password change directly.
	// Let's test normal password change with token+salt auth so we exercise end-to-end auth with "enc:literalPass!" too!
	rec, resp = callAccount(http.MethodPut, "/rest/onzoku/user/account", "u=bobby&p=enc:656e633a6c69746572616c5061737321", map[string]any{
		"password": "newpassword123",
	})
	if rec.Code != http.StatusOK || resp.Status != "ok" {
		t.Fatalf("second password update failed: code=%d body=%s", rec.Code, rec.Body.String())
	}
	if st, _, raw := doRequest(t, srv, "u=bobby&p=newpassword123&v=1.16.1&c=test&f=json"); st != "ok" {
		t.Fatalf("ping with new username & password failed: %s", raw)
	}
}
