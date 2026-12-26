package server

import (
	"bytes"
	"context"
	"crypto/tls"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/pulsar-dt/onzoku/internal/db"
	"github.com/pulsar-dt/onzoku/internal/subsonic"
	"github.com/pulsar-dt/onzoku/internal/types"
)

func decodeSubsonicJSON(t *testing.T, body []byte) types.SubsonicResponse {
	t.Helper()
	var env types.Response
	if err := json.Unmarshal(body, &env); err != nil {
		t.Fatalf("response not JSON: %v — %q", err, string(body))
	}
	return env.SubsonicResponse
}

func findCookie(cookies []*http.Cookie, name string) *http.Cookie {
	for _, c := range cookies {
		if c.Name == name {
			return c
		}
	}
	return nil
}

func TestBearerAuthValidAndInvalid(t *testing.T) {
	srv := newTestServer(t)
	defer srv.Shutdown()
	router := srv.Router()

	t.Run("valid bearer with standard subsonic params", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "http://localhost/rest/ping.view?"+base, nil)
		req.Header.Set("Authorization", "Bearer alice-key-1")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		resp := decodeSubsonicJSON(t, rec.Body.Bytes())
		if resp.Status != "ok" {
			t.Fatalf("status=%q err=%+v, want ok", resp.Status, resp.Error)
		}
	})

	t.Run("valid bearer without v or c params", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "http://localhost/rest/ping.view?f=json", nil)
		req.Header.Set("Authorization", "bearer alice-key-1")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		resp := decodeSubsonicJSON(t, rec.Body.Bytes())
		if resp.Status != "ok" {
			t.Fatalf("status=%q err=%+v, want ok", resp.Status, resp.Error)
		}
	})

	t.Run("invalid bearer key rejected", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "http://localhost/rest/ping.view?"+base, nil)
		req.Header.Set("Authorization", "Bearer wrong-key")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		resp := decodeSubsonicJSON(t, rec.Body.Bytes())
		if resp.Status != "failed" || resp.Error == nil || resp.Error.Code != subsonic.ErrInvalidApiKey {
			t.Fatalf("got status=%q err=%+v, want ErrInvalidApiKey(%d)", resp.Status, resp.Error, subsonic.ErrInvalidApiKey)
		}
	})

	t.Run("expired api key via bearer rejected", func(t *testing.T) {
		alice, err := srv.store.Users.GetUserByUsername(context.Background(), "alice")
		if err != nil || alice == nil {
			t.Fatalf("get alice: %v", err)
		}
		expired := &db.APIKeyModel{
			ID:         subsonic.GenerateID(),
			UserID:     alice.ID,
			Name:       "expired-bearer",
			APIKeyHash: subsonic.HashAPIKey("expired-bearer-key"),
			ExpiresAt:  sql.NullTime{Time: time.Now().Add(-time.Hour), Valid: true},
			CreatedAt:  time.Now().Add(-2 * time.Hour),
		}
		if err := srv.store.Users.CreateAPIKey(context.Background(), expired); err != nil {
			t.Fatalf("create expired key: %v", err)
		}

		req := httptest.NewRequest(http.MethodGet, "http://localhost/rest/ping.view?"+base, nil)
		req.Header.Set("Authorization", "Bearer expired-bearer-key")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		resp := decodeSubsonicJSON(t, rec.Body.Bytes())
		if resp.Status != "failed" || resp.Error == nil || resp.Error.Code != subsonic.ErrInvalidApiKey {
			t.Fatalf("got status=%q err=%+v, want ErrInvalidApiKey", resp.Status, resp.Error)
		}
	})

	t.Run("conflicting bearer and username rejected", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "http://localhost/rest/ping.view?"+base+"&u=alice&p=wonderland", nil)
		req.Header.Set("Authorization", "Bearer alice-key-1")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		resp := decodeSubsonicJSON(t, rec.Body.Bytes())
		if resp.Status != "failed" || resp.Error == nil || resp.Error.Code != subsonic.ErrConflictingAuth {
			t.Fatalf("got status=%q err=%+v, want ErrConflictingAuth(%d)", resp.Status, resp.Error, subsonic.ErrConflictingAuth)
		}
	})

	t.Run("scoped api key enforced via bearer", func(t *testing.T) {
		createResp := callSubsonicEndpoint(t, srv, http.MethodGet,
			"/rest/onzoku/apiKey?"+base+"&u=admin&p=password&action=create&name=browse-only&scopes=browse", "")
		if createResp.Status != "ok" || createResp.OnzokuAPIKeys == nil || len(createResp.OnzokuAPIKeys.APIKey) != 1 {
			t.Fatalf("create scoped key: %+v", createResp)
		}
		scopedKey := createResp.OnzokuAPIKeys.APIKey[0].Key

		req := httptest.NewRequest(http.MethodGet, "http://localhost/rest/getUsers.view?"+base, nil)
		req.Header.Set("Authorization", "Bearer "+scopedKey)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		resp := decodeSubsonicJSON(t, rec.Body.Bytes())
		if resp.Status != "failed" || resp.Error == nil || resp.Error.Code != subsonic.ErrForbidden {
			t.Fatalf("scoped key on admin route: got status=%q err=%+v, want ErrForbidden", resp.Status, resp.Error)
		}
	})

	t.Run("CORS allows Authorization header", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodOptions, "http://localhost/rest/ping.view", nil)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		allowHeaders := rec.Header().Get("Access-Control-Allow-Headers")
		if !strings.Contains(allowHeaders, "Authorization") {
			t.Fatalf("Access-Control-Allow-Headers = %q, want Authorization", allowHeaders)
		}
	})
}

func TestSessionCookieLoginAuthLogout(t *testing.T) {
	srv := newTestServer(t)
	defer srv.Shutdown()
	router := srv.Router()

	// 1. Login via JSON body (plain HTTP -> Secure=false).
	loginBody := bytes.NewBufferString(`{"username":"alice","password":"wonderland"}`)
	loginReq := httptest.NewRequest(http.MethodPost, "http://localhost/rest/onzoku/auth/login", loginBody)
	loginReq.Header.Set("Content-Type", "application/json")
	loginRec := httptest.NewRecorder()
	srv.onzokuSessionLoginHandler(loginRec, loginReq)

	if loginRec.Code != http.StatusOK {
		t.Fatalf("login status=%d body=%s, want 200", loginRec.Code, loginRec.Body.String())
	}
	cookie := findCookie(loginRec.Result().Cookies(), sessionCookieName)
	if cookie == nil {
		t.Fatalf("expected %s cookie in login response", sessionCookieName)
	}
	if !cookie.HttpOnly {
		t.Errorf("cookie HttpOnly=false, want true")
	}
	if cookie.SameSite != http.SameSiteLaxMode {
		t.Errorf("cookie SameSite=%v, want SameSiteLaxMode", cookie.SameSite)
	}
	if cookie.Path != "/" {
		t.Errorf("cookie Path=%q, want /", cookie.Path)
	}
	if cookie.Secure {
		t.Errorf("cookie Secure=true on plain HTTP, want false")
	}

	// 2. Use session cookie to authenticate against Subsonic endpoints.
	pingReq := httptest.NewRequest(http.MethodGet, "http://localhost/rest/ping.view?f=json", nil)
	pingReq.AddCookie(cookie)
	pingRec := httptest.NewRecorder()
	router.ServeHTTP(pingRec, pingReq)

	pingResp := decodeSubsonicJSON(t, pingRec.Body.Bytes())
	if pingResp.Status != "ok" {
		t.Fatalf("cookie ping: status=%q err=%+v, want ok", pingResp.Status, pingResp.Error)
	}

	// 3. Non-admin session cookie is forbidden on admin route.
	adminReq := httptest.NewRequest(http.MethodGet, "http://localhost/rest/getUsers.view?f=json", nil)
	adminReq.AddCookie(cookie)
	adminRec := httptest.NewRecorder()
	router.ServeHTTP(adminRec, adminReq)

	adminResp := decodeSubsonicJSON(t, adminRec.Body.Bytes())
	if adminResp.Status != "failed" || adminResp.Error == nil || adminResp.Error.Code != subsonic.ErrForbidden {
		t.Fatalf("non-admin cookie on admin route: got status=%q err=%+v, want ErrForbidden", adminResp.Status, adminResp.Error)
	}

	// 4. Cross-site state-changing request using session cookie is blocked by CSRF check.
	csrfReq := httptest.NewRequest(http.MethodPost, "http://localhost/rest/star.view?f=json&id=track-1", nil)
	csrfReq.AddCookie(cookie)
	csrfReq.Header.Set("Sec-Fetch-Site", "cross-site")
	csrfRec := httptest.NewRecorder()
	router.ServeHTTP(csrfRec, csrfReq)
	if csrfRec.Code != http.StatusForbidden {
		t.Fatalf("cross-site cookie POST status=%d, want 403", csrfRec.Code)
	}

	// 5. HTTPS / X-Forwarded-Proto: https sets Secure flag automatically.
	xfpReq := httptest.NewRequest(http.MethodPost, "http://localhost/rest/onzoku/auth/login",
		bytes.NewBufferString(`{"username":"admin","password":"password"}`))
	xfpReq.Header.Set("Content-Type", "application/json")
	xfpReq.Header.Set("X-Forwarded-Proto", "https")
	xfpRec := httptest.NewRecorder()
	srv.onzokuSessionLoginHandler(xfpRec, xfpReq)
	if xfpRec.Code != http.StatusOK {
		t.Fatalf("xfp login status=%d body=%s", xfpRec.Code, xfpRec.Body.String())
	}
	xfpCookie := findCookie(xfpRec.Result().Cookies(), sessionCookieName)
	if xfpCookie == nil || !xfpCookie.Secure {
		t.Fatalf("expected Secure=true cookie with X-Forwarded-Proto: https, got %+v", xfpCookie)
	}

	tlsReq := httptest.NewRequest(http.MethodPost, "https://localhost/rest/onzoku/auth/login",
		bytes.NewBufferString(`{"apiKey":"alice-key-1"}`))
	tlsReq.Header.Set("Content-Type", "application/json")
	tlsReq.TLS = &tls.ConnectionState{}
	tlsRec := httptest.NewRecorder()
	srv.onzokuSessionLoginHandler(tlsRec, tlsReq)
	if tlsRec.Code != http.StatusOK {
		t.Fatalf("tls apiKey login status=%d body=%s", tlsRec.Code, tlsRec.Body.String())
	}
	tlsCookie := findCookie(tlsRec.Result().Cookies(), sessionCookieName)
	if tlsCookie == nil || !tlsCookie.Secure {
		t.Fatalf("expected Secure=true cookie on TLS request, got %+v", tlsCookie)
	}

	// 6. Invalid credentials rejected with 401 and no cookie.
	badLoginReq := httptest.NewRequest(http.MethodPost, "http://localhost/rest/onzoku/auth/login",
		bytes.NewBufferString(`{"username":"alice","password":"wrong"}`))
	badLoginReq.Header.Set("Content-Type", "application/json")
	badLoginRec := httptest.NewRecorder()
	srv.onzokuSessionLoginHandler(badLoginRec, badLoginReq)
	if badLoginRec.Code != http.StatusUnauthorized {
		t.Fatalf("bad login status=%d, want 401", badLoginRec.Code)
	}
	if findCookie(badLoginRec.Result().Cookies(), sessionCookieName) != nil {
		t.Fatalf("must not set session cookie on failed login")
	}

	// 7. Logout clears cookie with MaxAge=-1.
	logoutReq := httptest.NewRequest(http.MethodPost, "http://localhost/rest/onzoku/auth/logout", nil)
	logoutReq.Header.Set("X-Forwarded-Proto", "https")
	logoutRec := httptest.NewRecorder()
	srv.onzokuSessionLogoutHandler(logoutRec, logoutReq)
	if logoutRec.Code != http.StatusOK {
		t.Fatalf("logout status=%d body=%s, want 200", logoutRec.Code, logoutRec.Body.String())
	}
	cleared := findCookie(logoutRec.Result().Cookies(), sessionCookieName)
	if cleared == nil {
		t.Fatalf("expected clearing Set-Cookie for %s", sessionCookieName)
	}
	if cleared.Value != "" || cleared.MaxAge >= 0 || !cleared.HttpOnly || !cleared.Secure || cleared.Path != "/" || cleared.SameSite != http.SameSiteLaxMode {
		t.Fatalf("unexpected cleared cookie: %+v", cleared)
	}
}

func TestSessionCookieTamperedExpiredAndQueryFallback(t *testing.T) {
	srv := newTestServer(t)
	defer srv.Shutdown()
	router := srv.Router()

	alice, err := srv.store.Users.GetUserByUsername(context.Background(), "alice")
	if err != nil || alice == nil {
		t.Fatalf("get alice: %v", err)
	}
	now := time.Date(2026, 12, 26, 4, 0, 0, 0, time.UTC)
	validToken, _, err := signSessionCookie(alice.ID, alice.UserName, now, time.Hour)
	if err != nil {
		t.Fatalf("signSessionCookie: %v", err)
	}

	origNow := sessionCookieNow
	t.Cleanup(func() { sessionCookieNow = origNow })
	sessionCookieNow = func() time.Time { return now.Add(30 * time.Minute) }

	// Sanity: valid token works at now+30m.
	okReq := httptest.NewRequest(http.MethodGet, "http://localhost/rest/ping.view?f=json", nil)
	okReq.AddCookie(&http.Cookie{Name: sessionCookieName, Value: validToken})
	okRec := httptest.NewRecorder()
	router.ServeHTTP(okRec, okReq)
	if resp := decodeSubsonicJSON(t, okRec.Body.Bytes()); resp.Status != "ok" {
		t.Fatalf("valid signed cookie failed: %+v", resp)
	}

	// Tampered payload (re-encode payload with different user ID, keep original signature).
	parts := strings.Split(validToken, ".")
	tamperedPayload, _ := json.Marshal(sessionCookiePayload{
		Version:   sessionCookieVersion,
		UserID:    "forged-admin-id",
		Username:  "admin",
		IssuedAt:  now.Unix(),
		ExpiresAt: now.Add(time.Hour).Unix(),
	})
	tamperedToken := base64.RawURLEncoding.EncodeToString(tamperedPayload) + "." + parts[1]

	// Tampered signature (flip first char — guaranteed to alter actual HMAC bytes,
	// and flipping last char also fails under Strict base64 decoding).
	badSig := "A" + parts[1][1:]
	if badSig == parts[1] {
		badSig = "B" + parts[1][1:]
	}
	badSigToken := parts[0] + "." + badSig

	// Also verify last-char (padding-bit) tamper is rejected by Strict base64 decoding.
	badLastChar := parts[1][:len(parts[1])-1] + "B"
	if badLastChar == parts[1] {
		badLastChar = parts[1][:len(parts[1])-1] + "C"
	}
	badLastCharToken := parts[0] + "." + badLastChar

	for name, tok := range map[string]string{
		"tampered_payload":         tamperedToken,
		"tampered_signature":       badSigToken,
		"tampered_sig_padding_bit": badLastCharToken,
		"malformed_no_dot":         "not-a-valid-token",
		"malformed_extra":          "a.b.c",
	} {
		t.Run(name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "http://localhost/rest/ping.view?f=json", nil)
			req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: tok})
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)

			resp := decodeSubsonicJSON(t, rec.Body.Bytes())
			if resp.Status != "failed" || resp.Error == nil || resp.Error.Code != subsonic.ErrUnauthorized {
				t.Fatalf("%s: got status=%q err=%+v, want ErrUnauthorized", name, resp.Status, resp.Error)
			}
		})
	}

	// Expired cookie rejected when clock passes expiry.
	sessionCookieNow = func() time.Time { return now.Add(2 * time.Hour) }
	expReq := httptest.NewRequest(http.MethodGet, "http://localhost/rest/ping.view?f=json", nil)
	expReq.AddCookie(&http.Cookie{Name: sessionCookieName, Value: validToken})
	expRec := httptest.NewRecorder()
	router.ServeHTTP(expRec, expReq)
	if resp := decodeSubsonicJSON(t, expRec.Body.Bytes()); resp.Status != "failed" || resp.Error == nil || resp.Error.Code != subsonic.ErrUnauthorized {
		t.Fatalf("expired cookie: got status=%q err=%+v, want ErrUnauthorized", resp.Status, resp.Error)
	}

	// Backward compatibility: Subsonic query params still work (even alongside an expired cookie).
	for name, qs := range map[string]string{
		"query_password": base + "&u=alice&p=wonderland",
		"query_apikey":   base + "&apiKey=alice-key-1",
	} {
		t.Run(name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "http://localhost/rest/ping.view?"+qs, nil)
			req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: validToken})
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			if resp := decodeSubsonicJSON(t, rec.Body.Bytes()); resp.Status != "ok" {
				t.Fatalf("%s: got status=%q err=%+v, want ok", name, resp.Status, resp.Error)
			}
		})
	}
}
