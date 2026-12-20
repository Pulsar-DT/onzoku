package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pulsar-dt/onzoku/internal/subsonic"
)

func TestDevicePairFullLifecycleAndOneTimeDelivery(t *testing.T) {
	srv := newTestServer(t)
	defer srv.Shutdown()
	srv.config.PublicURL = "https://music.example.com"
	router := srv.Router()

	// 1. Start pairing with default device name (no body).
	startReq := httptest.NewRequest(http.MethodPost, "https://music.example.com/rest/onzoku/devicePair/start", nil)
	startRec := httptest.NewRecorder()
	router.ServeHTTP(startRec, startReq)
	if startRec.Code != http.StatusOK {
		t.Fatalf("start status = %d, body = %s", startRec.Code, startRec.Body.String())
	}

	var startResp struct {
		Code       string `json:"code"`
		PollToken  string `json:"pollToken"`
		ExpiresAt  int64  `json:"expiresAt"`
		ApproveURL string `json:"approveUrl"`
	}
	if err := json.Unmarshal(startRec.Body.Bytes(), &startResp); err != nil {
		t.Fatalf("decode start response: %v", err)
	}
	if len(startResp.Code) != 7 || startResp.Code[3] != '-' {
		t.Fatalf("code = %q, want ABC-DEF format", startResp.Code)
	}
	normCode := strings.ReplaceAll(startResp.Code, "-", "")
	for _, r := range normCode {
		if !strings.ContainsRune(devicePairAlphabet, r) {
			t.Fatalf("code %q contains rune %q outside alphabet", startResp.Code, r)
		}
	}
	if len(startResp.PollToken) != 64 {
		t.Fatalf("pollToken len = %d, want 64 hex chars", len(startResp.PollToken))
	}
	if startResp.ExpiresAt <= time.Now().UnixMilli() {
		t.Fatalf("expiresAt = %d, want future timestamp", startResp.ExpiresAt)
	}
	wantApproveURL := "https://music.example.com/pair/" + startResp.Code
	if startResp.ApproveURL != wantApproveURL {
		t.Fatalf("approveUrl = %q, want %q", startResp.ApproveURL, wantApproveURL)
	}

	// 2. Poll before approval -> pending.
	pollPendingReq := httptest.NewRequest(http.MethodGet, "https://music.example.com/rest/onzoku/devicePair/poll?pollToken="+url.QueryEscape(startResp.PollToken), nil)
	pollPendingRec := httptest.NewRecorder()
	router.ServeHTTP(pollPendingRec, pollPendingReq)
	if pollPendingRec.Code != http.StatusOK {
		t.Fatalf("poll pending status = %d, body = %s", pollPendingRec.Code, pollPendingRec.Body.String())
	}
	var pollPendingResp struct {
		Status    string `json:"status"`
		ExpiresAt int64  `json:"expiresAt"`
	}
	if err := json.Unmarshal(pollPendingRec.Body.Bytes(), &pollPendingResp); err != nil {
		t.Fatalf("decode pending poll: %v", err)
	}
	if pollPendingResp.Status != "pending" || pollPendingResp.ExpiresAt != startResp.ExpiresAt {
		t.Fatalf("pending poll = %+v, want status=pending expiresAt=%d", pollPendingResp, startResp.ExpiresAt)
	}

	// 3. Approve without auth -> rejected.
	unauthApproveBody, _ := json.Marshal(map[string]any{"code": startResp.Code})
	unauthApproveReq := httptest.NewRequest(http.MethodPost, "https://music.example.com/rest/onzoku/devicePair/approve", bytes.NewReader(unauthApproveBody))
	unauthApproveReq.Header.Set("Content-Type", "application/json")
	unauthApproveRec := httptest.NewRecorder()
	router.ServeHTTP(unauthApproveRec, unauthApproveReq)
	if unauthApproveRec.Code == http.StatusOK && !strings.Contains(unauthApproveRec.Body.String(), `"failed"`) {
		t.Fatalf("unauthenticated approve unexpectedly succeeded: %d %s", unauthApproveRec.Code, unauthApproveRec.Body.String())
	}

	// 4. Approve as regular non-admin user (alice) using lowercase unhyphenated code with spaces and custom deviceName.
	spacedLowerCode := strings.ToLower(normCode[:3] + " " + normCode[3:])
	approveBody, _ := json.Marshal(map[string]any{
		"code":       spacedLowerCode,
		"deviceName": "Living Room TV",
	})
	approveReq := httptest.NewRequest(
		http.MethodPost,
		"https://music.example.com/rest/onzoku/devicePair/approve?u=alice&p=wonderland&v=1.16.1&c=kikite-mobile&f=json",
		bytes.NewReader(approveBody),
	)
	approveReq.Header.Set("Content-Type", "application/json")
	approveRec := httptest.NewRecorder()
	router.ServeHTTP(approveRec, approveReq)
	if approveRec.Code != http.StatusOK {
		t.Fatalf("approve status = %d, body = %s", approveRec.Code, approveRec.Body.String())
	}
	var approveResp struct {
		OK       bool   `json:"ok"`
		Label    string `json:"label"`
		Username string `json:"username"`
	}
	if err := json.Unmarshal(approveRec.Body.Bytes(), &approveResp); err != nil {
		t.Fatalf("decode approve response: %v", err)
	}
	if !approveResp.OK || approveResp.Label != "Living Room TV" || approveResp.Username != "alice" {
		t.Fatalf("approveResp = %+v, want ok=true label='Living Room TV' username='alice'", approveResp)
	}

	// 5. Re-approve same code -> 409 Conflict.
	dupApproveReq := httptest.NewRequest(
		http.MethodPost,
		"https://music.example.com/rest/onzoku/devicePair/approve?u=alice&p=wonderland&v=1.16.1&c=kikite-mobile&f=json",
		bytes.NewReader(approveBody),
	)
	dupApproveReq.Header.Set("Content-Type", "application/json")
	dupApproveRec := httptest.NewRecorder()
	router.ServeHTTP(dupApproveRec, dupApproveReq)
	if dupApproveRec.Code != http.StatusConflict {
		t.Fatalf("duplicate approve status = %d, want 409; body = %s", dupApproveRec.Code, dupApproveRec.Body.String())
	}

	// 6. Poll after approval -> returns apiKey once and consumes entry.
	pollApprovedReq := httptest.NewRequest(http.MethodGet, "https://music.example.com/rest/onzoku/devicePair/poll?pollToken="+url.QueryEscape(startResp.PollToken), nil)
	pollApprovedRec := httptest.NewRecorder()
	router.ServeHTTP(pollApprovedRec, pollApprovedReq)
	if pollApprovedRec.Code != http.StatusOK {
		t.Fatalf("poll approved status = %d, body = %s", pollApprovedRec.Code, pollApprovedRec.Body.String())
	}
	var pollApprovedResp struct {
		Status     string `json:"status"`
		Username   string `json:"username"`
		APIKey     string `json:"apiKey"`
		Label      string `json:"label"`
		ServerName string `json:"serverName"`
	}
	if err := json.Unmarshal(pollApprovedRec.Body.Bytes(), &pollApprovedResp); err != nil {
		t.Fatalf("decode approved poll: %v", err)
	}
	if pollApprovedResp.Status != "approved" ||
		pollApprovedResp.Username != "alice" ||
		pollApprovedResp.APIKey == "" ||
		pollApprovedResp.Label != "Living Room TV" ||
		pollApprovedResp.ServerName != "Onzoku" {
		t.Fatalf("approved poll = %+v", pollApprovedResp)
	}

	// 7. Second poll with same pollToken -> expired (one-time delivery).
	pollSecondReq := httptest.NewRequest(http.MethodGet, "https://music.example.com/rest/onzoku/devicePair/poll?pollToken="+url.QueryEscape(startResp.PollToken), nil)
	pollSecondRec := httptest.NewRecorder()
	router.ServeHTTP(pollSecondRec, pollSecondReq)
	if pollSecondRec.Code != http.StatusOK {
		t.Fatalf("second poll status = %d, body = %s", pollSecondRec.Code, pollSecondRec.Body.String())
	}
	var pollSecondResp struct {
		Status string `json:"status"`
	}
	_ = json.Unmarshal(pollSecondRec.Body.Bytes(), &pollSecondResp)
	if pollSecondResp.Status != "expired" {
		t.Fatalf("second poll status = %q, want expired (one-time consumption)", pollSecondResp.Status)
	}

	// 8. Returned apiKey authenticates against /rest/ping.view and /rest/getUser.view as alice.
	pingStatus, pingCode, pingRaw := doRequest(t, srv, base+"&apiKey="+url.QueryEscape(pollApprovedResp.APIKey))
	if pingStatus != "ok" {
		t.Fatalf("ping with paired apiKey failed: status=%q code=%d raw=%s", pingStatus, pingCode, pingRaw)
	}

	getUserReq := httptest.NewRequest(
		http.MethodGet,
		"https://music.example.com/rest/onzoku/user/account?"+base+"&apiKey="+url.QueryEscape(pollApprovedResp.APIKey),
		nil,
	)
	getUserRec := httptest.NewRecorder()
	router.ServeHTTP(getUserRec, getUserReq)
	if getUserRec.Code != http.StatusOK || !strings.Contains(getUserRec.Body.String(), `"alice"`) {
		t.Fatalf("user/account with paired apiKey = %d %s", getUserRec.Code, getUserRec.Body.String())
	}

	// Verify persisted API key exists in DB for alice with label "Living Room TV".
	aliceUser, err := srv.store.Users.GetUserByUsername(context.Background(), "alice")
	if err != nil || aliceUser == nil {
		t.Fatalf("load alice user: %v", err)
	}
	keys, err := srv.store.Users.GetAPIKeysByUserID(context.Background(), aliceUser.ID)
	if err != nil {
		t.Fatalf("list alice keys: %v", err)
	}
	found := false
	wantHash := subsonic.HashAPIKey(pollApprovedResp.APIKey)
	for _, k := range keys {
		if k.APIKeyHash == wantHash && k.Name == "Living Room TV" {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("paired API key not persisted in DB with expected hash and label")
	}
}

func TestDevicePairStartDefaultsFormAndHostFallback(t *testing.T) {
	srv := newTestServer(t)
	defer srv.Shutdown()
	srv.config.PublicURL = ""
	router := srv.Router()

	// Start with form body and request host fallback behind a trusted proxy.
	srv.config.TrustedProxies = []string{"192.0.2.1"}
	form := url.Values{}
	form.Set("deviceName", "Bedroom Shield")
	req := httptest.NewRequest(http.MethodPost, "http://onzoku.local:4533/rest/onzoku/devicePair/start", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("X-Forwarded-Proto", "https")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("start status = %d, body = %s", rec.Code, rec.Body.String())
	}

	var startResp struct {
		Code       string `json:"code"`
		PollToken  string `json:"pollToken"`
		ApproveURL string `json:"approveUrl"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &startResp); err != nil {
		t.Fatalf("decode start: %v", err)
	}
	if want := "https://onzoku.local:4533/pair/" + startResp.Code; startResp.ApproveURL != want {
		t.Fatalf("approveUrl = %q, want %q", startResp.ApproveURL, want)
	}

	// Approve via query/form params without deviceName -> inherits start's "Bedroom Shield".
	approveForm := url.Values{}
	approveForm.Set("code", startResp.Code)
	approveReq := httptest.NewRequest(
		http.MethodPost,
		"http://onzoku.local:4533/rest/onzoku/devicePair/approve?u=admin&p=password&v=1.16.1&c=test&f=json",
		strings.NewReader(approveForm.Encode()),
	)
	approveReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	approveRec := httptest.NewRecorder()
	router.ServeHTTP(approveRec, approveReq)
	if approveRec.Code != http.StatusOK {
		t.Fatalf("approve form status = %d, body = %s", approveRec.Code, approveRec.Body.String())
	}
	var approveResp struct {
		OK       bool   `json:"ok"`
		Label    string `json:"label"`
		Username string `json:"username"`
	}
	_ = json.Unmarshal(approveRec.Body.Bytes(), &approveResp)
	if !approveResp.OK || approveResp.Label != "Bedroom Shield" || approveResp.Username != "admin" {
		t.Fatalf("approveResp = %+v", approveResp)
	}
}

func TestDevicePairDefaultDeviceNameFallback(t *testing.T) {
	srv := newTestServer(t)
	defer srv.Shutdown()
	router := srv.Router()

	startReq := httptest.NewRequest(http.MethodPost, "http://localhost/rest/onzoku/devicePair/start", bytes.NewReader([]byte(`{}`)))
	startReq.Header.Set("Content-Type", "application/json")
	startRec := httptest.NewRecorder()
	router.ServeHTTP(startRec, startReq)
	if startRec.Code != http.StatusOK {
		t.Fatalf("start status = %d", startRec.Code)
	}
	var startResp struct {
		Code      string `json:"code"`
		PollToken string `json:"pollToken"`
	}
	_ = json.Unmarshal(startRec.Body.Bytes(), &startResp)

	approveReq := httptest.NewRequest(
		http.MethodPost,
		"http://localhost/rest/onzoku/devicePair/approve?u=alice&p=wonderland&v=1.16.1&c=test&f=json&code="+url.QueryEscape(startResp.Code),
		nil,
	)
	approveRec := httptest.NewRecorder()
	router.ServeHTTP(approveRec, approveReq)
	if approveRec.Code != http.StatusOK {
		t.Fatalf("approve status = %d, body = %s", approveRec.Code, approveRec.Body.String())
	}
	var approveResp struct {
		Label string `json:"label"`
	}
	_ = json.Unmarshal(approveRec.Body.Bytes(), &approveResp)
	if approveResp.Label != "Kikite TV" {
		t.Fatalf("label = %q, want %q", approveResp.Label, "Kikite TV")
	}
}

func TestDevicePairExpiredAndInvalidCases(t *testing.T) {
	srv := newTestServer(t)
	defer srv.Shutdown()
	router := srv.Router()

	var mu sync.Mutex
	fakeNow := time.Date(2026, 12, 19, 1, 0, 0, 0, time.UTC)
	srv.devicePair.nowFunc = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return fakeNow
	}

	// Missing / unknown pollToken -> expired.
	for _, path := range []string{
		"/rest/onzoku/devicePair/poll",
		"/rest/onzoku/devicePair/poll?pollToken=nonexistent",
	} {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://localhost"+path, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s status = %d", path, rec.Code)
		}
		var body struct {
			Status string `json:"status"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &body)
		if body.Status != "expired" {
			t.Fatalf("GET %s status field = %q, want expired", path, body.Status)
		}
	}

	// Unknown code on approve -> 404.
	unknownBody, _ := json.Marshal(map[string]any{"code": "XYZ-789"})
	unknownReq := httptest.NewRequest(
		http.MethodPost,
		"http://localhost/rest/onzoku/devicePair/approve?u=alice&p=wonderland&v=1.16.1&c=test&f=json",
		bytes.NewReader(unknownBody),
	)
	unknownReq.Header.Set("Content-Type", "application/json")
	unknownRec := httptest.NewRecorder()
	router.ServeHTTP(unknownRec, unknownReq)
	if unknownRec.Code != http.StatusNotFound {
		t.Fatalf("unknown code approve status = %d, want 404", unknownRec.Code)
	}

	// Start a pairing, then advance clock past 10m TTL.
	startRec := httptest.NewRecorder()
	router.ServeHTTP(startRec, httptest.NewRequest(http.MethodPost, "http://localhost/rest/onzoku/devicePair/start", nil))
	if startRec.Code != http.StatusOK {
		t.Fatalf("start status = %d", startRec.Code)
	}
	var startResp struct {
		Code      string `json:"code"`
		PollToken string `json:"pollToken"`
	}
	_ = json.Unmarshal(startRec.Body.Bytes(), &startResp)

	mu.Lock()
	fakeNow = fakeNow.Add(10*time.Minute + time.Second)
	mu.Unlock()

	// Poll expired entry -> expired.
	pollRec := httptest.NewRecorder()
	router.ServeHTTP(pollRec, httptest.NewRequest(http.MethodGet, "http://localhost/rest/onzoku/devicePair/poll?pollToken="+url.QueryEscape(startResp.PollToken), nil))
	var pollResp struct {
		Status string `json:"status"`
	}
	_ = json.Unmarshal(pollRec.Body.Bytes(), &pollResp)
	if pollResp.Status != "expired" {
		t.Fatalf("expired poll status = %q, want expired", pollResp.Status)
	}

	// Approve expired entry -> 404.
	expBody, _ := json.Marshal(map[string]any{"code": startResp.Code})
	expReq := httptest.NewRequest(
		http.MethodPost,
		"http://localhost/rest/onzoku/devicePair/approve?u=alice&p=wonderland&v=1.16.1&c=test&f=json",
		bytes.NewReader(expBody),
	)
	expReq.Header.Set("Content-Type", "application/json")
	expRec := httptest.NewRecorder()
	router.ServeHTTP(expRec, expReq)
	if expRec.Code != http.StatusNotFound {
		t.Fatalf("expired code approve status = %d, want 404", expRec.Code)
	}
}

func TestDevicePairCapPruningAndRateLimiting(t *testing.T) {
	srv := newTestServer(t)
	defer srv.Shutdown()
	router := srv.Router()

	var mu sync.Mutex
	fakeNow := time.Date(2026, 12, 19, 2, 0, 0, 0, time.UTC)
	srv.devicePair.nowFunc = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return fakeNow
	}

	// Fill up to devicePairMaxEntries using distinct client IPs.
	for i := 0; i < devicePairMaxEntries; i++ {
		req := httptest.NewRequest(http.MethodPost, "http://localhost/rest/onzoku/devicePair/start", nil)
		req.RemoteAddr = fmt.Sprintf("198.51.%d.%d:1234", i/250, (i%250)+1)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("start #%d status = %d, body = %s", i, rec.Code, rec.Body.String())
		}
	}

	// 513th entry while none expired -> rejected (429).
	overReq := httptest.NewRequest(http.MethodPost, "http://localhost/rest/onzoku/devicePair/start", nil)
	overReq.RemoteAddr = "203.0.113.10:1234"
	overRec := httptest.NewRecorder()
	router.ServeHTTP(overRec, overReq)
	if overRec.Code != http.StatusTooManyRequests {
		t.Fatalf("over-capacity start status = %d, want 429", overRec.Code)
	}

	// Advance past TTL -> automatic pruning frees capacity.
	mu.Lock()
	fakeNow = fakeNow.Add(11 * time.Minute)
	mu.Unlock()

	afterExpiryReq := httptest.NewRequest(http.MethodPost, "http://localhost/rest/onzoku/devicePair/start", nil)
	afterExpiryReq.RemoteAddr = "203.0.113.11:1234"
	afterExpiryRec := httptest.NewRecorder()
	router.ServeHTTP(afterExpiryRec, afterExpiryReq)
	if afterExpiryRec.Code != http.StatusOK {
		t.Fatalf("after-expiry start status = %d, want 200; body = %s", afterExpiryRec.Code, afterExpiryRec.Body.String())
	}

	// IP rate limit on start.
	spamIP := "203.0.113.99:4321"
	for i := 0; i < devicePairStartMaxRequests; i++ {
		req := httptest.NewRequest(http.MethodPost, "http://localhost/rest/onzoku/devicePair/start", nil)
		req.RemoteAddr = spamIP
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("start before limit #%d status = %d, want 200", i, rec.Code)
		}
	}
	blockedStart := httptest.NewRequest(http.MethodPost, "http://localhost/rest/onzoku/devicePair/start", nil)
	blockedStart.RemoteAddr = spamIP
	blockedStartRec := httptest.NewRecorder()
	router.ServeHTTP(blockedStartRec, blockedStart)
	if blockedStartRec.Code != http.StatusTooManyRequests {
		t.Fatalf("rate-limited start status = %d, want 429", blockedStartRec.Code)
	}

	// IP rate limit on poll.
	pollSpamIP := "203.0.113.100:4321"
	for i := 0; i < devicePairPollMaxRequests; i++ {
		req := httptest.NewRequest(http.MethodGet, "http://localhost/rest/onzoku/devicePair/poll?pollToken=abc", nil)
		req.RemoteAddr = pollSpamIP
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("poll before limit #%d status = %d, want 200", i, rec.Code)
		}
	}
	blockedPoll := httptest.NewRequest(http.MethodGet, "http://localhost/rest/onzoku/devicePair/poll?pollToken=abc", nil)
	blockedPoll.RemoteAddr = pollSpamIP
	blockedPollRec := httptest.NewRecorder()
	router.ServeHTTP(blockedPollRec, blockedPoll)
	if blockedPollRec.Code != http.StatusTooManyRequests {
		t.Fatalf("rate-limited poll status = %d, want 429", blockedPollRec.Code)
	}
}

func TestPairPageHandlerHTMLAndValidation(t *testing.T) {
	srv := newTestServer(t)
	defer srv.Shutdown()
	srv.config.PublicURL = "https://music.example.com"
	router := srv.Router()

	for _, pathCode := range []string{"ABC-DEF", "abcdef"} {
		req := httptest.NewRequest(http.MethodGet, "https://music.example.com/pair/"+pathCode, nil)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("GET /pair/%s status = %d, want 200", pathCode, rec.Code)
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
		if strings.Contains(body, "ZgotmplZ") {
			t.Fatalf("HTML contains unsafe template sentinel: %s", body)
		}
		if !strings.Contains(body, "ABC-DEF") {
			t.Errorf("expected formatted code ABC-DEF in body:\n%s", body)
		}
		wantDeepLink := "kikite://pair/ABC-DEF?server=" + url.QueryEscape("https://music.example.com")
		if !strings.Contains(body, wantDeepLink) {
			t.Errorf("expected deep link %q in body:\n%s", wantDeepLink, body)
		}
		if !strings.Contains(body, "Settings → Server &amp; Account → Pair a TV / Device") {
			t.Errorf("expected Kikite instructions in body:\n%s", body)
		}
	}

	// Host fallback when PublicURL is empty behind a trusted proxy.
	srv.config.PublicURL = ""
	srv.config.TrustedProxies = []string{"192.0.2.1"}
	fallbackReq := httptest.NewRequest(http.MethodGet, "http://tv.local:4533/pair/XYZ-234", nil)
	fallbackReq.Header.Set("X-Forwarded-Proto", "https")
	fallbackRec := httptest.NewRecorder()
	router.ServeHTTP(fallbackRec, fallbackReq)
	if fallbackRec.Code != http.StatusOK {
		t.Fatalf("fallback status = %d, want 200", fallbackRec.Code)
	}
	wantFallbackLink := "kikite://pair/XYZ-234?server=" + url.QueryEscape("https://tv.local:4533")
	if !strings.Contains(fallbackRec.Body.String(), wantFallbackLink) {
		t.Fatalf("expected fallback deep link %q in body:\n%s", wantFallbackLink, fallbackRec.Body.String())
	}

	// Invalid paths -> 400.
	for _, bad := range []string{"/pair/", "/pair/ab", "/pair/!bad12", "/pair/ABCDEF/extra"} {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "https://music.example.com"+bad, nil))
		if rec.Code != http.StatusBadRequest {
			t.Errorf("GET %s status = %d, want 400", bad, rec.Code)
		}
	}

	// HEAD -> 200 empty; POST -> 405.
	headRec := httptest.NewRecorder()
	router.ServeHTTP(headRec, httptest.NewRequest(http.MethodHead, "https://music.example.com/pair/ABC-DEF", nil))
	if headRec.Code != http.StatusOK || headRec.Body.Len() != 0 {
		t.Fatalf("HEAD /pair/ABC-DEF status=%d len=%d, want 200 empty", headRec.Code, headRec.Body.Len())
	}
	postRec := httptest.NewRecorder()
	router.ServeHTTP(postRec, httptest.NewRequest(http.MethodPost, "https://music.example.com/pair/ABC-DEF", nil))
	if postRec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST /pair/ABC-DEF status=%d, want 405", postRec.Code)
	}

	// Access log redaction for pollToken and /pair/.
	pollLogReq := httptest.NewRequest(http.MethodGet, "http://localhost/rest/onzoku/devicePair/poll?pollToken=supersecretpoll", nil)
	if got := accessLogQuery(pollLogReq); strings.Contains(got, "supersecretpoll") || !strings.Contains(got, "pollToken=***") {
		t.Errorf("accessLogQuery leaked pollToken: %q", got)
	}
	if got := accessLogPath("/pair/ABC-DEF"); got != "/pair/***" {
		t.Errorf("accessLogPath(/pair/ABC-DEF) = %q, want /pair/***", got)
	}
}
