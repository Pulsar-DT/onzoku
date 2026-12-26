package server

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/pulsar-dt/onzoku/internal/admin"
	"github.com/pulsar-dt/onzoku/internal/db"
	"github.com/pulsar-dt/onzoku/internal/subsonic"
)

const (
	devicePairAlphabet    = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"
	devicePairCodeLen     = 6
	devicePairTTL         = 10 * time.Minute
	devicePairMaxEntries  = 512
	devicePairDefaultName = "Kikite TV"
	devicePairMaxNameLen  = 128

	maxDevicePairBodyBytes = 4 << 10 // 4 KiB

	devicePairStartMaxRequests = 20
	devicePairStartWindow      = 1 * time.Minute
	devicePairPollMaxRequests  = 120
	devicePairPollWindow       = 1 * time.Minute
)

var (
	errDevicePairCapacity        = errors.New("too many active pairing sessions")
	errDevicePairNotFound        = errors.New("pairing code not found or expired")
	errDevicePairAlreadyApproved = errors.New("pairing code already approved")

	pairPageCodeRe = regexp.MustCompile(`^[A-Za-z0-9]{6}$`)
)

type devicePairEntry struct {
	normCode   string
	code       string
	pollToken  string
	deviceName string
	createdAt  time.Time
	expiresAt  time.Time

	approving bool
	approved  bool
	username  string
	apiKey    string
	label     string
}

type devicePairPollResult struct {
	status    string
	expiresAt int64
	username  string
	apiKey    string
	label     string
}

type devicePairManager struct {
	mu           sync.Mutex
	entries      map[string]*devicePairEntry // keyed by pollToken
	byCode       map[string]string           // normalized 6-char code -> pollToken
	startLimiter *sharePassRateLimiter
	pollLimiter  *sharePassRateLimiter
	nowFunc      func() time.Time
}

func newDevicePairManager() *devicePairManager {
	return &devicePairManager{
		entries:      make(map[string]*devicePairEntry),
		byCode:       make(map[string]string),
		startLimiter: newSharePassRateLimiter(devicePairStartMaxRequests, devicePairStartWindow),
		pollLimiter:  newSharePassRateLimiter(devicePairPollMaxRequests, devicePairPollWindow),
		nowFunc:      time.Now,
	}
}

func (m *devicePairManager) now() time.Time {
	if m.nowFunc != nil {
		return m.nowFunc()
	}
	return time.Now()
}

func (m *devicePairManager) allowStart(ip string) bool {
	now := m.now()
	if !m.startLimiter.allow(ip, now) {
		return false
	}
	m.startLimiter.recordFailure(ip, now)
	return true
}

func (m *devicePairManager) allowPoll(ip string) bool {
	now := m.now()
	if !m.pollLimiter.allow(ip, now) {
		return false
	}
	m.pollLimiter.recordFailure(ip, now)
	return true
}

func (m *devicePairManager) pruneLocked(now time.Time) {
	for tok, e := range m.entries {
		if !now.Before(e.expiresAt) {
			e.apiKey = ""
			delete(m.byCode, e.normCode)
			delete(m.entries, tok)
		}
	}
}

func normalizeDevicePairCode(raw string) string {
	var b strings.Builder
	b.Grow(len(raw))
	for _, r := range raw {
		if r == '-' || unicode.IsSpace(r) {
			continue
		}
		b.WriteRune(unicode.ToUpper(r))
	}
	return b.String()
}

func formatDevicePairCode(norm string) string {
	if len(norm) == 6 {
		return norm[:3] + "-" + norm[3:]
	}
	return norm
}

func sanitizeDevicePairName(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return devicePairDefaultName
	}
	// Strip control characters.
	cleaned := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, trimmed)
	cleaned = strings.TrimSpace(cleaned)
	if cleaned == "" {
		return devicePairDefaultName
	}
	runes := []rune(cleaned)
	if len(runes) > devicePairMaxNameLen {
		cleaned = strings.TrimSpace(string(runes[:devicePairMaxNameLen]))
	}
	if cleaned == "" {
		return devicePairDefaultName
	}
	return cleaned
}

func (m *devicePairManager) generateUniqueCodeLocked() (string, error) {
	maxIdx := big.NewInt(int64(len(devicePairAlphabet)))
	for attempt := 0; attempt < 32; attempt++ {
		buf := make([]byte, devicePairCodeLen)
		for i := range buf {
			n, err := rand.Int(rand.Reader, maxIdx)
			if err != nil {
				return "", err
			}
			buf[i] = devicePairAlphabet[n.Int64()]
		}
		code := string(buf)
		if _, exists := m.byCode[code]; !exists {
			return code, nil
		}
	}
	return "", fmt.Errorf("failed to generate unique pairing code")
}

func (m *devicePairManager) generatePollTokenLocked() (string, error) {
	var raw [32]byte
	for attempt := 0; attempt < 8; attempt++ {
		if _, err := rand.Read(raw[:]); err != nil {
			return "", err
		}
		tok := hex.EncodeToString(raw[:])
		if _, exists := m.entries[tok]; !exists {
			return tok, nil
		}
	}
	return "", fmt.Errorf("failed to generate unique poll token")
}

func (m *devicePairManager) start(deviceName string) (code string, pollToken string, expiresAtMs int64, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	now := m.now()
	m.pruneLocked(now)
	if len(m.entries) >= devicePairMaxEntries {
		return "", "", 0, errDevicePairCapacity
	}

	normCode, err := m.generateUniqueCodeLocked()
	if err != nil {
		return "", "", 0, err
	}
	tok, err := m.generatePollTokenLocked()
	if err != nil {
		return "", "", 0, err
	}

	formatted := formatDevicePairCode(normCode)
	exp := now.Add(devicePairTTL)
	entry := &devicePairEntry{
		normCode:   normCode,
		code:       formatted,
		pollToken:  tok,
		deviceName: sanitizeDevicePairName(deviceName),
		createdAt:  now,
		expiresAt:  exp,
	}
	m.entries[tok] = entry
	m.byCode[normCode] = tok
	return formatted, tok, exp.UnixMilli(), nil
}

func (m *devicePairManager) poll(pollToken string) devicePairPollResult {
	m.mu.Lock()
	defer m.mu.Unlock()

	now := m.now()
	m.pruneLocked(now)

	entry, ok := m.entries[pollToken]
	if !ok || !now.Before(entry.expiresAt) {
		if ok {
			entry.apiKey = ""
			delete(m.byCode, entry.normCode)
			delete(m.entries, pollToken)
		}
		return devicePairPollResult{status: "expired"}
	}
	if !entry.approved {
		return devicePairPollResult{
			status:    "pending",
			expiresAt: entry.expiresAt.UnixMilli(),
		}
	}

	res := devicePairPollResult{
		status:   "approved",
		username: entry.username,
		apiKey:   entry.apiKey,
		label:    entry.label,
	}
	// One-time delivery: clear secret and delete entry immediately.
	entry.apiKey = ""
	delete(m.byCode, entry.normCode)
	delete(m.entries, pollToken)
	return res
}

func (m *devicePairManager) beginApprove(normCode string) (pollToken string, defaultDeviceName string, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	now := m.now()
	m.pruneLocked(now)

	tok, ok := m.byCode[normCode]
	if !ok {
		return "", "", errDevicePairNotFound
	}
	entry, ok := m.entries[tok]
	if !ok || !now.Before(entry.expiresAt) {
		if ok {
			entry.apiKey = ""
			delete(m.entries, tok)
		}
		delete(m.byCode, normCode)
		return "", "", errDevicePairNotFound
	}
	if entry.approved || entry.approving {
		return "", "", errDevicePairAlreadyApproved
	}
	entry.approving = true
	return tok, entry.deviceName, nil
}

func (m *devicePairManager) abortApprove(pollToken string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if entry, ok := m.entries[pollToken]; ok && !entry.approved {
		entry.approving = false
	}
}

func (m *devicePairManager) completeApprove(pollToken, username, apiKey, label string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	now := m.now()
	entry, ok := m.entries[pollToken]
	if !ok || !now.Before(entry.expiresAt) {
		if ok {
			entry.apiKey = ""
			delete(m.byCode, entry.normCode)
			delete(m.entries, pollToken)
		}
		return errDevicePairNotFound
	}
	if entry.approved {
		return errDevicePairAlreadyApproved
	}
	entry.approving = false
	entry.approved = true
	entry.username = username
	entry.apiKey = apiKey
	entry.label = label
	return nil
}

func (s *Server) devicePairMgr() *devicePairManager {
	if s != nil && s.devicePair != nil {
		return s.devicePair
	}
	return nil
}

type devicePairStartRequest struct {
	DeviceName string `json:"deviceName"`
}

type devicePairApproveRequest struct {
	Code       string `json:"code"`
	DeviceName string `json:"deviceName"`
}

func isFormContentType(r *http.Request) bool {
	ct := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type")))
	return strings.HasPrefix(ct, "application/x-www-form-urlencoded") || strings.HasPrefix(ct, "multipart/form-data")
}

func decodeOptionalJSONBody(r *http.Request, dst any, maxBytes int64) (hasJSON bool, err error) {
	if r.Body == nil {
		return false, nil
	}
	lr := &io.LimitedReader{R: r.Body, N: maxBytes + 1}
	raw, err := io.ReadAll(lr)
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			return false, errRequestBodyTooLarge
		}
		return false, err
	}
	if int64(len(raw)) > maxBytes {
		return false, errRequestBodyTooLarge
	}
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return false, nil
	}
	if err := json.Unmarshal([]byte(trimmed), dst); err != nil {
		return true, err
	}
	return true, nil
}

func (s *Server) onzokuDevicePairStartHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodPost {
		writeOnzokuError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	mgr := s.devicePairMgr()
	if mgr == nil {
		writeOnzokuError(w, http.StatusServiceUnavailable, "device pairing not initialized")
		return
	}

	ip := s.authClientIP(r)
	if !mgr.allowStart(ip) {
		w.Header().Set("Retry-After", strconv.Itoa(int(devicePairStartWindow.Seconds())))
		writeOnzokuError(w, http.StatusTooManyRequests, "too many device pairing requests")
		return
	}

	var deviceName string
	if r.Body != nil {
		r.Body = http.MaxBytesReader(w, r.Body, maxDevicePairBodyBytes)
	}
	if isFormContentType(r) {
		if err := r.ParseForm(); err != nil {
			var maxErr *http.MaxBytesError
			if errors.As(err, &maxErr) {
				writeOnzokuError(w, http.StatusRequestEntityTooLarge, "request body too large")
				return
			}
			writeOnzokuError(w, http.StatusBadRequest, "invalid form body")
			return
		}
		deviceName = r.FormValue("deviceName")
	} else {
		var req devicePairStartRequest
		_, err := decodeOptionalJSONBody(r, &req, maxDevicePairBodyBytes)
		if err != nil {
			if errors.Is(err, errRequestBodyTooLarge) {
				writeOnzokuError(w, http.StatusRequestEntityTooLarge, "request body too large")
				return
			}
			writeOnzokuError(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		deviceName = req.DeviceName
	}
	if strings.TrimSpace(deviceName) == "" {
		deviceName = r.URL.Query().Get("deviceName")
	}

	code, pollToken, expiresAtMs, err := mgr.start(deviceName)
	if err != nil {
		if errors.Is(err, errDevicePairCapacity) {
			writeOnzokuError(w, http.StatusTooManyRequests, err.Error())
			return
		}
		writeOnzokuError(w, http.StatusInternalServerError, "failed to create pairing session")
		return
	}

	base := strings.TrimRight(s.requestPublicBase(r), "/")
	approveURL := base + "/pair/" + code

	writeOnzokuJSON(w, http.StatusOK, map[string]any{
		"code":       code,
		"pollToken":  pollToken,
		"expiresAt":  expiresAtMs,
		"approveUrl": approveURL,
	})
}

func (s *Server) onzokuDevicePairPollHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodGet {
		writeOnzokuError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	mgr := s.devicePairMgr()
	if mgr == nil {
		writeOnzokuError(w, http.StatusServiceUnavailable, "device pairing not initialized")
		return
	}

	ip := s.authClientIP(r)
	if !mgr.allowPoll(ip) {
		w.Header().Set("Retry-After", strconv.Itoa(int(devicePairPollWindow.Seconds())))
		writeOnzokuError(w, http.StatusTooManyRequests, "too many device pairing poll requests")
		return
	}

	pollToken := strings.TrimSpace(r.URL.Query().Get("pollToken"))
	if pollToken == "" {
		writeOnzokuJSON(w, http.StatusOK, map[string]any{
			"status": "expired",
		})
		return
	}

	res := mgr.poll(pollToken)
	switch res.status {
	case "pending":
		writeOnzokuJSON(w, http.StatusOK, map[string]any{
			"status":    "pending",
			"expiresAt": res.expiresAt,
		})
	case "approved":
		writeOnzokuJSON(w, http.StatusOK, map[string]any{
			"status":     "approved",
			"username":   res.username,
			"apiKey":     res.apiKey,
			"label":      res.label,
			"serverName": "Onzoku",
		})
	default:
		writeOnzokuJSON(w, http.StatusOK, map[string]any{
			"status": "expired",
		})
	}
}

func (s *Server) onzokuDevicePairApproveHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodPost {
		writeOnzokuError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)
	if user == nil {
		writeOnzokuError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	mgr := s.devicePairMgr()
	if mgr == nil {
		writeOnzokuError(w, http.StatusServiceUnavailable, "device pairing not initialized")
		return
	}

	var req devicePairApproveRequest
	if !isFormContentType(r) && r.Body != nil {
		_, err := decodeOptionalJSONBody(r, &req, maxDevicePairBodyBytes)
		if err != nil {
			if errors.Is(err, errRequestBodyTooLarge) {
				writeOnzokuError(w, http.StatusRequestEntityTooLarge, "request body too large")
				return
			}
			writeOnzokuError(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
	}
	if strings.TrimSpace(req.Code) == "" {
		req.Code = r.Form.Get("code")
	}
	if strings.TrimSpace(req.DeviceName) == "" {
		req.DeviceName = r.Form.Get("deviceName")
	}

	normCode := normalizeDevicePairCode(req.Code)
	if normCode == "" {
		writeOnzokuError(w, http.StatusBadRequest, "pairing code is required")
		return
	}

	pollToken, defaultDeviceName, err := mgr.beginApprove(normCode)
	if err != nil {
		switch {
		case errors.Is(err, errDevicePairNotFound):
			writeOnzokuError(w, http.StatusNotFound, err.Error())
		case errors.Is(err, errDevicePairAlreadyApproved):
			writeOnzokuError(w, http.StatusConflict, err.Error())
		default:
			writeOnzokuError(w, http.StatusInternalServerError, "failed to look up pairing code")
		}
		return
	}

	label := defaultDeviceName
	if strings.TrimSpace(req.DeviceName) != "" {
		label = sanitizeDevicePairName(req.DeviceName)
	}
	if label == "" {
		label = devicePairDefaultName
	}

	plain, err := admin.GenerateKey()
	if err != nil {
		mgr.abortApprove(pollToken)
		writeOnzokuError(w, http.StatusInternalServerError, "failed to generate api key")
		return
	}

	key := &db.APIKeyModel{
		ID:         subsonic.GenerateID(),
		UserID:     user.ID,
		Name:       label,
		APIKeyHash: subsonic.HashAPIKey(plain),
		KeyPrefix:  apiKeyDisplayPrefix(plain),
		Scopes:     DefaultDevicePairScopes,
		CreatedAt:  time.Now(),
	}
	if err := s.store.Users.CreateAPIKey(ctx, key); err != nil {
		mgr.abortApprove(pollToken)
		writeOnzokuError(w, http.StatusInternalServerError, "failed to create api key")
		return
	}

	if err := mgr.completeApprove(pollToken, user.Username, plain, label); err != nil {
		_, _ = s.store.Users.DeleteAPIKey(ctx, key.ID)
		switch {
		case errors.Is(err, errDevicePairNotFound):
			writeOnzokuError(w, http.StatusNotFound, err.Error())
		case errors.Is(err, errDevicePairAlreadyApproved):
			writeOnzokuError(w, http.StatusConflict, err.Error())
		default:
			writeOnzokuError(w, http.StatusInternalServerError, "failed to complete pairing")
		}
		return
	}

	writeOnzokuJSON(w, http.StatusOK, map[string]any{
		"ok":       true,
		"label":    label,
		"username": user.Username,
	})
}

var pairPageTmpl = template.Must(template.New("pair_landing").Parse(`<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>Pair a TV / Device · Kikite</title>
<style>
  :root { color-scheme: dark light; }
  body { font-family: system-ui, -apple-system, sans-serif; margin: 3rem auto; max-width: 34rem; padding: 0 1.25rem; background: #0f0f11; color: #eceef2; }
  h1 { font-size: 1.4rem; margin-bottom: .5rem; }
  p { color: #9ca3af; line-height: 1.5; }
  .code-box { background: #16181d; border: 1px solid #262a34; border-radius: 10px; padding: 1.25rem; margin: 1.25rem 0; text-align: center; }
  .code-label { font-size: .75rem; text-transform: uppercase; letter-spacing: .08em; color: #9ca3af; display: block; margin-bottom: .4rem; }
  .code-value { font-family: ui-monospace, SFMono-Regular, Menlo, Monaco, Consolas, monospace; font-size: 2rem; font-weight: 700; letter-spacing: .16em; color: #eceef2; }
  .actions { display: flex; flex-wrap: wrap; gap: .75rem; margin: 1.25rem 0 1.5rem; }
  .open-app { display: inline-block; padding: .65rem 1.25rem; border-radius: 6px; background: #3b82f6; color: #fff; text-decoration: none; font-weight: 500; }
  .open-app:hover { background: #2563eb; }
  .details { background: #16181d; border: 1px solid #262a34; border-radius: 8px; padding: .9rem 1rem; margin-top: 1rem; }
  .detail-row { display: flex; flex-direction: column; gap: .2rem; margin-bottom: .7rem; }
  .detail-row:last-child { margin-bottom: 0; }
  .detail-label { font-size: .75rem; text-transform: uppercase; letter-spacing: .06em; color: #9ca3af; }
  .detail-value { font-family: ui-monospace, SFMono-Regular, Menlo, Monaco, Consolas, monospace; font-size: .92rem; color: #eceef2; word-break: break-all; }
</style>
</head>
<body>
<h1>Pair a TV / Device</h1>
<p>Open Kikite on your phone or computer to approve this device pairing request and sign your TV in without typing your password.</p>
<div class="code-box">
  <span class="code-label">Pairing Code</span>
  <code class="code-value">{{.Code}}</code>
</div>
<div class="actions">
  <a class="open-app" href="{{.DeepLink}}">Approve in Kikite</a>
</div>
<div class="details">
  <div class="detail-row">
    <span class="detail-label">Manual Approval</span>
    <span>Open Kikite and go to <strong>Settings → Server &amp; Account → Pair a TV / Device</strong>, then enter <code>{{.Code}}</code>.</span>
  </div>
{{- if .ServerURL}}
  <div class="detail-row">
    <span class="detail-label">Server</span>
    <code class="detail-value">{{.ServerURL}}</code>
  </div>
{{- end}}
</div>
</body>
</html>`))

const pairInvalidCodeHTML = `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>Invalid Pairing Link · Kikite</title>
<style>
  :root { color-scheme: dark light; }
  body { font-family: system-ui, -apple-system, sans-serif; margin: 3rem auto; max-width: 34rem; padding: 0 1.25rem; background: #0f0f11; color: #eceef2; }
  h1 { font-size: 1.4rem; margin-bottom: .5rem; }
  p { color: #9ca3af; line-height: 1.5; }
</style>
</head>
<body>
<h1>Invalid Pairing Link</h1>
<p>This pairing link does not contain a valid 6-character pairing code.</p>
</body>
</html>`

type pairPageData struct {
	Code      string
	ServerURL string
	DeepLink  template.URL
}

func (s *Server) pairPageHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Frame-Options", "SAMEORIGIN")
	w.Header().Set("X-Robots-Tag", "noindex, nofollow")

	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}

	rawCode := strings.TrimPrefix(r.URL.Path, "/pair/")
	if strings.Contains(rawCode, "/") {
		w.Header().Set("Content-Security-Policy", uiContentSecurityPolicy)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusBadRequest)
		if r.Method != http.MethodHead {
			_, _ = w.Write([]byte(pairInvalidCodeHTML))
		}
		return
	}

	normCode := normalizeDevicePairCode(rawCode)
	if !pairPageCodeRe.MatchString(normCode) {
		w.Header().Set("Content-Security-Policy", uiContentSecurityPolicy)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusBadRequest)
		if r.Method != http.MethodHead {
			_, _ = w.Write([]byte(pairInvalidCodeHTML))
		}
		return
	}

	w.Header().Set("Content-Security-Policy", uiContentSecurityPolicy)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if r.Method == http.MethodHead {
		return
	}

	displayCode := formatDevicePairCode(normCode)
	serverURL := strings.TrimRight(s.requestPublicBase(r), "/")
	deepLink := "kikite://pair/" + displayCode
	if serverURL != "" {
		deepLink += "?server=" + url.QueryEscape(serverURL)
	}

	_ = pairPageTmpl.Execute(w, pairPageData{
		Code:      displayCode,
		ServerURL: serverURL,
		DeepLink:  template.URL(deepLink),
	})
}
