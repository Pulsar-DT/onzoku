package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSessionPageHandlerHandoffAndPrivacy(t *testing.T) {
	srv := newTestServer(t)
	defer srv.Shutdown()
	srv.config.PublicURL = "https://music.example.com"
	router := srv.Router()

	// Create a real active shared session with sensitive host/session metadata.
	createBody, err := json.Marshal(map[string]any{
		"name":       "TopSecretListeningRoom",
		"deviceId":   "dev-host",
		"deviceName": "HostPrivateMacBook",
		"platform":   "macos",
		"queue":      []string{"t1"},
		"playing":    true,
	})
	if err != nil {
		t.Fatalf("marshal create request: %v", err)
	}
	createReq := httptest.NewRequest(
		http.MethodPost,
		"http://localhost/rest/onzoku/sessions/create?u=admin&p=password&v=1.16.1&c=test&f=json",
		bytes.NewReader(createBody),
	)
	createReq.Header.Set("Content-Type", "application/json")
	createRec := httptest.NewRecorder()
	router.ServeHTTP(createRec, createReq)
	if createRec.Code != http.StatusOK {
		t.Fatalf("create session status = %d body = %s", createRec.Code, createRec.Body.String())
	}
	var created struct {
		Session SharedSession `json:"session"`
	}
	if err := json.Unmarshal(createRec.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode create response: %v", err)
	}
	realCode := created.Session.JoinCode
	if realCode == "" {
		t.Fatalf("expected non-empty join code")
	}

	// Test both a known code ("abcd12" -> normalized "ABCD12") and the real active session's join code.
	for _, tc := range []struct {
		pathCode string
		wantCode string
	}{
		{pathCode: "abcd12", wantCode: "ABCD12"},
		{pathCode: realCode, wantCode: strings.ToUpper(realCode)},
	} {
		req := httptest.NewRequest(http.MethodGet, "https://music.example.com/session/"+tc.pathCode, nil)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("GET /session/%s status = %d, want 200", tc.pathCode, rec.Code)
		}
		if got := rec.Header().Get("Referrer-Policy"); got != "no-referrer" {
			t.Errorf("Referrer-Policy = %q, want no-referrer", got)
		}
		if got := rec.Header().Get("Cache-Control"); got != "no-store" {
			t.Errorf("Cache-Control = %q, want no-store", got)
		}
		if got := rec.Header().Get("X-Frame-Options"); got != "SAMEORIGIN" {
			t.Errorf("X-Frame-Options = %q, want SAMEORIGIN", got)
		}
		if got := rec.Header().Get("X-Robots-Tag"); got != "noindex, nofollow" {
			t.Errorf("X-Robots-Tag = %q, want noindex, nofollow", got)
		}
		if got := rec.Header().Get("Content-Security-Policy"); got != uiContentSecurityPolicy {
			t.Errorf("Content-Security-Policy = %q, want %q", got, uiContentSecurityPolicy)
		}

		body := rec.Body.String()
		wantDeepLink := "kikite://session/" + tc.wantCode + "?server=" + url.QueryEscape("https://music.example.com")
		wantMeta := `<meta http-equiv="refresh" content="0;url=` + wantDeepLink + `">`
		wantHref := `href="` + wantDeepLink + `"`

		if strings.Contains(body, "ZgotmplZ") {
			t.Fatalf("rendered HTML contains unsafe template sentinel: %s", body)
		}
		if !strings.Contains(body, "<title>Join Listen-Along · Kikite</title>") {
			t.Errorf("expected title in body, got:\n%s", body)
		}
		if !strings.Contains(body, wantMeta) {
			t.Errorf("expected meta refresh %q in body, got:\n%s", wantMeta, body)
		}
		if !strings.Contains(body, wantHref) {
			t.Errorf("expected primary link %q in body, got:\n%s", wantHref, body)
		}
		if !strings.Contains(body, "Open in Kikite") {
			t.Errorf("expected 'Open in Kikite' button in body")
		}
		if !strings.Contains(body, tc.wantCode) || !strings.Contains(body, "https://music.example.com") {
			t.Errorf("expected manual code and server readout in body")
		}

		// Privacy: must NEVER leak host username, session name, device name, or track title.
		for _, secret := range []string{"TopSecretListeningRoom", "HostPrivateMacBook", "admin", "Song One", "t1"} {
			if strings.Contains(body, secret) {
				t.Errorf("session handoff page leaked sensitive string %q", secret)
			}
		}
	}
}

func TestSessionPageHandlerDerivesServerURLFromRequest(t *testing.T) {
	srv := newTestServer(t)
	defer srv.Shutdown()
	srv.config.PublicURL = ""
	srv.config.TrustedProxies = []string{"192.0.2.1"}
	router := srv.Router()

	req := httptest.NewRequest(http.MethodGet, "http://audio.local:4533/session/ABCD12", nil)
	req.Header.Set("X-Forwarded-Proto", "https, http")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	wantDeepLink := "kikite://session/ABCD12?server=" + url.QueryEscape("https://audio.local:4533")
	if !strings.Contains(rec.Body.String(), wantDeepLink) {
		t.Fatalf("expected derived deep link %q in body:\n%s", wantDeepLink, rec.Body.String())
	}
}

func TestSessionPageHandlerInvalidCodesAndMethods(t *testing.T) {
	srv := newTestServer(t)
	defer srv.Shutdown()
	router := srv.Router()

	invalidPaths := []string{
		"/session/",
		"/session/!bad",
		"/session/ab",
		"/session/ABCD12/extra",
		"/session/ABCDEFGHIJKLMNOPQ", // 17 chars (> 16)
		"/session/AB-123",
	}
	for _, p := range invalidPaths {
		req := httptest.NewRequest(http.MethodGet, "https://music.example.com"+p, nil)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != http.StatusBadRequest {
			t.Errorf("GET %s status = %d, want 400", p, rec.Code)
		}
		if got := rec.Header().Get("Referrer-Policy"); got != "no-referrer" {
			t.Errorf("GET %s Referrer-Policy = %q, want no-referrer", p, got)
		}
		if got := rec.Header().Get("X-Robots-Tag"); got != "noindex, nofollow" {
			t.Errorf("GET %s X-Robots-Tag = %q, want noindex, nofollow", p, got)
		}
	}

	// POST is not allowed.
	postRec := httptest.NewRecorder()
	router.ServeHTTP(postRec, httptest.NewRequest(http.MethodPost, "https://music.example.com/session/ABCD12", nil))
	if postRec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST /session/ABCD12 status = %d, want 405", postRec.Code)
	}

	// HEAD returns 200 with empty body.
	headRec := httptest.NewRecorder()
	router.ServeHTTP(headRec, httptest.NewRequest(http.MethodHead, "https://music.example.com/session/ABCD12", nil))
	if headRec.Code != http.StatusOK || headRec.Body.Len() != 0 {
		t.Fatalf("HEAD /session/ABCD12 status = %d bodyLen = %d, want 200 and empty", headRec.Code, headRec.Body.Len())
	}
}

func TestSessionPageHandlerWebFallbackWithBundledWebDir(t *testing.T) {
	srv := newTestServer(t)
	defer srv.Shutdown()

	webDir := t.TempDir()
	const spaHTML = "<!doctype html><html><body>Kikite Web SPA</body></html>"
	if err := os.WriteFile(filepath.Join(webDir, "index.html"), []byte(spaHTML), 0o644); err != nil {
		t.Fatalf("write index.html: %v", err)
	}
	srv.config.WebDir = webDir
	srv.config.PublicURL = "https://music.example.com"
	router := srv.Router()

	// Normal GET /session/ABCD12 STILL serves the URI handoff page (not the SPA)
	// and includes the "Open in Web App" secondary link.
	handoffRec := httptest.NewRecorder()
	router.ServeHTTP(handoffRec, httptest.NewRequest(http.MethodGet, "https://music.example.com/session/ABCD12", nil))
	if handoffRec.Code != http.StatusOK {
		t.Fatalf("GET /session/ABCD12 status = %d, want 200", handoffRec.Code)
	}
	handoffBody := handoffRec.Body.String()
	if strings.Contains(handoffBody, "Kikite Web SPA") {
		t.Fatalf("default GET /session/ABCD12 should serve handoff page, not Web SPA")
	}
	if !strings.Contains(handoffBody, `href="/session/ABCD12?web=1"`) || !strings.Contains(handoffBody, "Open in Web App") {
		t.Fatalf("expected 'Open in Web App' link in handoff page:\n%s", handoffBody)
	}

	// Explicit ?web=1 serves the Web SPA directly.
	spaRec := httptest.NewRecorder()
	router.ServeHTTP(spaRec, httptest.NewRequest(http.MethodGet, "https://music.example.com/session/ABCD12?web=1", nil))
	if spaRec.Code != http.StatusOK {
		t.Fatalf("GET /session/ABCD12?web=1 status = %d, want 200", spaRec.Code)
	}
	if spaRec.Body.String() != spaHTML {
		t.Fatalf("GET /session/ABCD12?web=1 body = %q, want %q", spaRec.Body.String(), spaHTML)
	}
	if got := spaRec.Header().Get("Referrer-Policy"); got != "no-referrer" {
		t.Errorf("SPA Referrer-Policy = %q, want no-referrer", got)
	}
	if got := spaRec.Header().Get("X-Robots-Tag"); got != "noindex, nofollow" {
		t.Errorf("SPA X-Robots-Tag = %q, want noindex, nofollow", got)
	}
}
