package server

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/rapidfuge/onzoku/internal/db"
	"github.com/rapidfuge/onzoku/internal/subsonic"
	"github.com/rapidfuge/onzoku/internal/types"
)

const (
	federatedTrackPrefix     = "fed:"
	federatedLookaheadCount  = 3 // currentIndex, currentIndex+1, currentIndex+2
	federatedRequestTimeout  = 15 * time.Second
	federatedLeaveTimeout    = 2 * time.Second
	federatedDefaultCacheMB  = 500
	federatedMaxResponseSize = 4 << 20   // 4 MiB for JSON responses
	federatedMaxTrackBytes   = 512 << 20 // 512 MiB per-track download cap
)

func formatFederatedTrackID(localSessionID, remoteTrackID string) string {
	return federatedTrackPrefix + localSessionID + ":" + remoteTrackID
}

func parseFederatedTrackID(id string) (localSessionID, remoteTrackID string, ok bool) {
	if !strings.HasPrefix(id, federatedTrackPrefix) {
		return "", "", false
	}
	rest := strings.TrimPrefix(id, federatedTrackPrefix)
	sid, tid, found := strings.Cut(rest, ":")
	if !found || sid == "" || tid == "" {
		return "", "", false
	}
	return sid, tid, true
}

func isFederatedForwardedCommand(cmd string) bool {
	switch strings.TrimSpace(cmd) {
	case "play", "pause", "toggle", "seek", "next", "previous", "jump",
		"removeAt", "move", "setShuffle", "setRepeat",
		"enqueue", "setQueue", "clearQueue":
		return true
	default:
		return false
	}
}

func isLocalhostName(host string) bool {
	h := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	return h == "localhost" || strings.HasSuffix(h, ".localhost")
}

// validateFederatedURL checks that rawURL is a valid http/https URL without userinfo
// and satisfies the SSRF host policy.
func validateFederatedURL(rawURL string, allowPrivate bool) (string, error) {
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return "", fmt.Errorf("%w: remoteServer is required", errSessionBadRequest)
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return "", fmt.Errorf("%w: invalid remoteServer URL: %v", errSessionBadRequest, err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", fmt.Errorf("%w: remoteServer must use http or https", errSessionBadRequest)
	}
	if u.User != nil {
		return "", fmt.Errorf("%w: remoteServer must not include userinfo", errSessionBadRequest)
	}
	host := u.Hostname()
	if host == "" {
		return "", fmt.Errorf("%w: remoteServer host is required", errSessionBadRequest)
	}
	if !allowPrivate {
		if isLocalhostName(host) {
			return "", fmt.Errorf("%w: ssrf: blocked private/local host %q", errSessionForbidden, host)
		}
		if ip := net.ParseIP(host); ip != nil && isPrivateOrBlockedIP(ip) {
			return "", fmt.Errorf("%w: ssrf: blocked private/local IP %s", errSessionForbidden, ip)
		}
	}
	u.RawQuery = ""
	u.Fragment = ""
	u.Path = strings.TrimRight(u.Path, "/")
	return strings.TrimRight(u.String(), "/"), nil
}

// newFederatedHTTPClient creates an HTTP client with SSRF-safe DialContext and CheckRedirect.
func newFederatedHTTPClient(allowPrivate bool) *http.Client {
	dialer := &net.Dialer{
		Timeout:   15 * time.Second,
		KeepAlive: 30 * time.Second,
	}
	dialContext := func(ctx context.Context, network, addr string) (net.Conn, error) {
		if allowPrivate {
			return dialer.DialContext(ctx, network, addr)
		}
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, fmt.Errorf("ssrf: invalid address %q: %w", addr, err)
		}
		if isLocalhostName(host) {
			return nil, fmt.Errorf("ssrf: blocked private/local host %q", host)
		}
		if ip := net.ParseIP(host); ip != nil {
			if isPrivateOrBlockedIP(ip) {
				return nil, fmt.Errorf("ssrf: blocked private/local IP %s", ip)
			}
			return dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
		}
		ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
		if err != nil {
			return nil, err
		}
		if len(ips) == 0 {
			return nil, fmt.Errorf("ssrf: host %q resolved to no addresses", host)
		}
		for _, ipAddr := range ips {
			if isPrivateOrBlockedIP(ipAddr.IP) {
				return nil, fmt.Errorf("ssrf: host %q resolved to blocked IP %s", host, ipAddr.IP)
			}
		}
		var lastErr error
		for _, ipAddr := range ips {
			conn, derr := dialer.DialContext(ctx, network, net.JoinHostPort(ipAddr.IP.String(), port))
			if derr == nil {
				return conn, nil
			}
			lastErr = derr
		}
		return nil, lastErr
	}

	checkRedirect := func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return errors.New("stopped after 10 redirects")
		}
		if req.URL.Scheme != "http" && req.URL.Scheme != "https" {
			return fmt.Errorf("ssrf: disallowed redirect scheme %q", req.URL.Scheme)
		}
		if req.URL.User != nil {
			return errors.New("ssrf: disallowed redirect userinfo")
		}
		host := req.URL.Hostname()
		if host == "" {
			return errors.New("ssrf: empty redirect host")
		}
		if !allowPrivate {
			if isLocalhostName(host) {
				return fmt.Errorf("ssrf: blocked redirect to local host %q", host)
			}
			if ip := net.ParseIP(host); ip != nil && isPrivateOrBlockedIP(ip) {
				return fmt.Errorf("ssrf: blocked redirect to private IP %s", ip)
			}
		}
		return nil
	}

	return &http.Client{
		CheckRedirect: checkRedirect,
		Transport: &http.Transport{
			Proxy:                 http.ProxyFromEnvironment,
			DialContext:           dialContext,
			ResponseHeaderTimeout: 15 * time.Second,
			MaxIdleConns:          32,
			IdleConnTimeout:       90 * time.Second,
			TLSHandshakeTimeout:   10 * time.Second,
			ExpectContinueTimeout: 1 * time.Second,
		},
	}
}

type prefetchedFile struct {
	path        string
	size        int64
	contentType string
	suffix      string
	fetchedAt   time.Time
	lastAccess  time.Time
}

type inflightFetch struct {
	done chan struct{}
	file prefetchedFile
	err  error
}

type federatedSession struct {
	localSessionID  string
	remoteServer    string
	remoteSessionID string
	remoteJoinCode  string
	remoteDeviceID  string
	guestToken      string
	tempDir         string

	ctx        context.Context
	cancel     context.CancelFunc
	prefetchWG sync.WaitGroup

	mu         sync.Mutex
	closed     bool
	tracks     map[string]*types.Child
	files      map[string]*prefetchedFile
	inflight   map[string]*inflightFetch
	queue      []string
	currentIdx int
}

// FederatedSessionManager manages server-to-server federated listening sessions,
// upstream SSE mirroring, command forwarding, and temp-file lookahead prefetching.
type FederatedSessionManager struct {
	hub           *SharedSessionHub
	dataDir       string
	enabled       bool
	allowPrivate  bool
	maxCacheBytes int64
	httpClient    *http.Client
	log           *slog.Logger

	mu           sync.Mutex
	shuttingDown bool
	sessions     map[string]*federatedSession // localSessionID -> session
	byRemote     map[string]string            // remoteServer+"\x00"+remoteSessionID -> localSessionID
	byCode       map[string]string            // remoteServer+"\x00"+joinCode -> localSessionID

	wg sync.WaitGroup
}

// NewFederatedSessionManager constructs a FederatedSessionManager.
func NewFederatedSessionManager(hub *SharedSessionHub, dataDir string, enabled, allowPrivate bool, cacheMB int, log *slog.Logger) *FederatedSessionManager {
	if cacheMB < 1 {
		cacheMB = federatedDefaultCacheMB
	}
	if log == nil {
		log = slog.Default()
	}
	return &FederatedSessionManager{
		hub:           hub,
		dataDir:       dataDir,
		enabled:       enabled,
		allowPrivate:  allowPrivate,
		maxCacheBytes: int64(cacheMB) * 1024 * 1024,
		httpClient:    newFederatedHTTPClient(allowPrivate),
		log:           log,
		sessions:      make(map[string]*federatedSession),
		byRemote:      make(map[string]string),
		byCode:        make(map[string]string),
	}
}

func (m *FederatedSessionManager) baseTempDir() string {
	return filepath.Join(m.dataDir, "tmp", "federated_sessions")
}

// Init sweeps any stale federated session temp files left behind by a previous crash.
func (m *FederatedSessionManager) Init() error {
	base := m.baseTempDir()
	if err := os.RemoveAll(base); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("sweeping stale federated sessions dir %s: %w", base, err)
	}
	return nil
}

// Enabled reports whether federated sessions are currently enabled.
func (m *FederatedSessionManager) Enabled() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.enabled
}

// Reconfigure updates federation runtime settings live without restarting the server.
func (m *FederatedSessionManager) Reconfigure(enabled, allowPrivate bool, cacheMB int) {
	if cacheMB < 1 {
		cacheMB = federatedDefaultCacheMB
	}
	newMax := int64(cacheMB) * 1024 * 1024
	m.mu.Lock()
	allowChanged := m.allowPrivate != allowPrivate
	m.enabled = enabled
	m.allowPrivate = allowPrivate
	m.maxCacheBytes = newMax
	if allowChanged {
		m.httpClient = newFederatedHTTPClient(allowPrivate)
	}
	m.mu.Unlock()
	m.evictCacheIfNeeded("", "")
}

func (m *FederatedSessionManager) getHTTPClient() *http.Client {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.httpClient
}

// JoinRemote joins a remote Onzoku server's shared session as a federated peer,
// mirrors it locally in SharedSessionHub, opens ONE upstream SSE stream, and starts lookahead prefetch.
func (m *FederatedSessionManager) JoinRemote(ctx context.Context, remoteServerURL, joinCode, localUser string, deviceReq JoinSessionRequest) (SharedSession, int64, error) {
	m.mu.Lock()
	enabled := m.enabled
	allowPrivate := m.allowPrivate
	m.mu.Unlock()
	if !enabled {
		return SharedSession{}, 0, fmt.Errorf("%w: federated sessions are disabled", errSessionForbidden)
	}
	remoteBase, err := validateFederatedURL(remoteServerURL, allowPrivate)
	if err != nil {
		return SharedSession{}, 0, err
	}
	code := strings.ToUpper(strings.TrimSpace(joinCode))
	if code == "" {
		return SharedSession{}, 0, fmt.Errorf("%w: joinCode is required", errSessionBadRequest)
	}
	deviceID := strings.TrimSpace(deviceReq.DeviceID)
	if deviceID == "" {
		return SharedSession{}, 0, fmt.Errorf("%w: deviceId is required", errSessionBadRequest)
	}

	// Reuse existing local mirrored session if this server is already connected to the same remote session.
	codeKey := remoteBase + "\x00" + code
	m.mu.Lock()
	existingLocalID := m.byCode[codeKey]
	m.mu.Unlock()
	if existingLocalID != "" {
		if snap, nowMs, jerr := m.hub.JoinExistingFederated(existingLocalID, localUser, deviceReq); jerr == nil {
			return snap, nowMs, nil
		}
	}

	localSessionID := subsonic.GenerateID()
	remoteDeviceID := "fed-" + localSessionID
	remoteDeviceName := "Onzoku Peer (" + localUser + ")"

	joinPayload := GuestJoinRequest{
		Code:       code,
		DeviceID:   remoteDeviceID,
		DeviceName: remoteDeviceName,
		Platform:   "onzoku-federation",
	}

	var remoteResp struct {
		Session     SharedSession `json:"session"`
		GuestToken  string        `json:"guestToken"`
		ServerNowMs int64         `json:"serverNowMs"`
	}
	reqCtx, cancel := context.WithTimeout(ctx, federatedRequestTimeout)
	defer cancel()
	if err := m.doJSONRequest(reqCtx, http.MethodPost, remoteBase+"/rest/onzoku/sessions/guest/join", joinPayload, &remoteResp); err != nil {
		return SharedSession{}, 0, err
	}
	if remoteResp.Session.ID == "" {
		return SharedSession{}, 0, fmt.Errorf("remote server returned empty session id")
	}

	remoteKey := remoteBase + "\x00" + remoteResp.Session.ID

	// Double-check for concurrent join to the same remote session.
	m.mu.Lock()
	if m.shuttingDown {
		m.mu.Unlock()
		go m.bestEffortRemoteLeave(remoteBase, remoteResp.Session.ID, remoteDeviceID, code, remoteResp.GuestToken)
		return SharedSession{}, 0, fmt.Errorf("%w: federated session manager is shutting down", errSessionNotFound)
	}
	if dupLocalID, exists := m.byRemote[remoteKey]; exists {
		m.mu.Unlock()
		go m.bestEffortRemoteLeave(remoteBase, remoteResp.Session.ID, remoteDeviceID, code, remoteResp.GuestToken)
		return m.hub.JoinExistingFederated(dupLocalID, localUser, deviceReq)
	}

	tempDir := filepath.Join(m.baseTempDir(), localSessionID)
	if err := os.MkdirAll(tempDir, 0o755); err != nil {
		m.mu.Unlock()
		go m.bestEffortRemoteLeave(remoteBase, remoteResp.Session.ID, remoteDeviceID, code, remoteResp.GuestToken)
		return SharedSession{}, 0, fmt.Errorf("creating federated temp dir: %w", err)
	}

	sessCtx, sessCancel := context.WithCancel(context.Background())
	queueCopy := make([]string, len(remoteResp.Session.Queue))
	copy(queueCopy, remoteResp.Session.Queue)

	fs := &federatedSession{
		localSessionID:  localSessionID,
		remoteServer:    remoteBase,
		remoteSessionID: remoteResp.Session.ID,
		remoteJoinCode:  code,
		remoteDeviceID:  remoteDeviceID,
		guestToken:      remoteResp.GuestToken,
		tempDir:         tempDir,
		ctx:             sessCtx,
		cancel:          sessCancel,
		tracks:          make(map[string]*types.Child),
		files:           make(map[string]*prefetchedFile),
		inflight:        make(map[string]*inflightFetch),
		queue:           queueCopy,
		currentIdx:      remoteResp.Session.CurrentIndex,
	}

	m.sessions[localSessionID] = fs
	m.byRemote[remoteKey] = localSessionID
	m.byCode[codeKey] = localSessionID
	m.wg.Add(1)
	m.mu.Unlock()

	localSnap, nowMs := m.hub.RegisterFederatedSession(localSessionID, remoteBase, remoteResp.Session, localUser, deviceReq)

	// Open ONE upstream SSE stream for this federated session.
	go m.runUpstreamSSE(fs)

	// Start lookahead prefetch for currentIndex, currentIndex+1, currentIndex+2.
	m.prefetchLookahead(fs)

	return localSnap, nowMs, nil
}

// ForwardCommand forwards a playback or queue mutation command to the remote host.
func (m *FederatedSessionManager) ForwardCommand(ctx context.Context, localSessionID string, cmdReq SessionCommandRequest) (SharedSession, int64, error) {
	fs := m.getSession(localSessionID)
	if fs == nil {
		return SharedSession{}, 0, errSessionNotFound
	}

	forwarded := cmdReq
	forwarded.SessionID = fs.remoteSessionID
	forwarded.DeviceID = fs.remoteDeviceID
	if len(cmdReq.TrackIDs) > 0 {
		mapped := make([]string, len(cmdReq.TrackIDs))
		for i, tid := range cmdReq.TrackIDs {
			if sid, rtid, ok := parseFederatedTrackID(tid); ok && sid == localSessionID {
				mapped[i] = rtid
			} else {
				mapped[i] = tid
			}
		}
		forwarded.TrackIDs = mapped
	}

	payload := GuestCommandRequest{
		SessionCommandRequest: forwarded,
		Code:                  fs.remoteJoinCode,
		GuestToken:            fs.guestToken,
	}

	var remoteResp struct {
		Session     SharedSession `json:"session"`
		ServerNowMs int64         `json:"serverNowMs"`
	}
	reqCtx, cancel := context.WithTimeout(ctx, federatedRequestTimeout)
	defer cancel()
	if err := m.doJSONRequest(reqCtx, http.MethodPost, fs.remoteServer+"/rest/onzoku/sessions/guest/command", payload, &remoteResp); err != nil {
		return SharedSession{}, 0, err
	}

	fs.mu.Lock()
	fs.queue = append(fs.queue[:0], remoteResp.Session.Queue...)
	fs.currentIdx = remoteResp.Session.CurrentIndex
	fs.mu.Unlock()

	localSnap, nowMs, ok := m.hub.UpdateFederatedState(localSessionID, remoteResp.Session)
	if !ok {
		return SharedSession{}, nowMs, errSessionNotFound
	}
	m.prefetchLookahead(fs)
	return localSnap, nowMs, nil
}

// ResolveTrack returns cached (or on-demand fetched) track metadata with a namespaced federated ID.
func (m *FederatedSessionManager) ResolveTrack(ctx context.Context, localSessionID, remoteTrackID string) (*types.Child, error) {
	fs := m.getSession(localSessionID)
	if fs == nil {
		return nil, errSessionNotFound
	}
	return m.fetchTrackMetadata(ctx, fs, remoteTrackID)
}

// EnsureTrackFile returns the local temp file path for a federated track,
// waiting for an in-flight prefetch or downloading on demand if needed.
func (m *FederatedSessionManager) EnsureTrackFile(ctx context.Context, localSessionID, remoteTrackID string) (string, error) {
	fs := m.getSession(localSessionID)
	if fs == nil {
		return "", errSessionNotFound
	}
	pf, err := m.ensureTrackFileForSession(ctx, fs, remoteTrackID)
	if err != nil {
		return "", err
	}
	return pf.path, nil
}

// CleanupSession cancels the upstream SSE stream, notifies the remote host best-effort,
// closes the local mirrored session, and deletes the session's temp directory.
func (m *FederatedSessionManager) CleanupSession(localSessionID string) {
	m.mu.Lock()
	fs, ok := m.sessions[localSessionID]
	if !ok {
		m.mu.Unlock()
		return
	}
	delete(m.sessions, localSessionID)
	remoteKey := fs.remoteServer + "\x00" + fs.remoteSessionID
	if m.byRemote[remoteKey] == localSessionID {
		delete(m.byRemote, remoteKey)
	}
	codeKey := fs.remoteServer + "\x00" + fs.remoteJoinCode
	if m.byCode[codeKey] == localSessionID {
		delete(m.byCode, codeKey)
	}
	m.mu.Unlock()

	fs.mu.Lock()
	fs.closed = true
	fs.mu.Unlock()

	fs.cancel()
	m.hub.CloseFederatedSession(localSessionID)
	m.bestEffortRemoteLeave(fs.remoteServer, fs.remoteSessionID, fs.remoteDeviceID, fs.remoteJoinCode, fs.guestToken)

	// Wait for any in-flight prefetch goroutines for this session to stop writing before removing tempDir.
	fs.prefetchWG.Wait()
	if err := os.RemoveAll(fs.tempDir); err != nil && !os.IsNotExist(err) {
		m.log.Warn("federation: cleanup temp dir failed", "sessionId", localSessionID, "dir", fs.tempDir, "err", err)
	}
}

// Shutdown cleans up all active federated sessions and waits for background goroutines to exit.
func (m *FederatedSessionManager) Shutdown() {
	m.mu.Lock()
	m.shuttingDown = true
	ids := make([]string, 0, len(m.sessions))
	for id := range m.sessions {
		ids = append(ids, id)
	}
	m.mu.Unlock()

	for _, id := range ids {
		m.CleanupSession(id)
	}
	m.wg.Wait()
	_ = os.RemoveAll(m.baseTempDir())
}

// tryStartSessionTask atomically checks that neither the manager nor the session is shutting down
// before incrementing both WaitGroups, preventing Add/Wait races and post-cleanup temp dir writes.
func (m *FederatedSessionManager) tryStartSessionTask(fs *federatedSession) bool {
	m.mu.Lock()
	if m.shuttingDown {
		m.mu.Unlock()
		return false
	}
	fs.mu.Lock()
	if fs.closed {
		fs.mu.Unlock()
		m.mu.Unlock()
		return false
	}
	m.wg.Add(1)
	fs.prefetchWG.Add(1)
	fs.mu.Unlock()
	m.mu.Unlock()
	return true
}

func (m *FederatedSessionManager) getSession(localSessionID string) *federatedSession {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.sessions[localSessionID]
}

func (m *FederatedSessionManager) bestEffortRemoteLeave(remoteBase, remoteSessionID, remoteDeviceID, code, guestToken string) {
	ctx, cancel := context.WithTimeout(context.Background(), federatedLeaveTimeout)
	defer cancel()
	payload := GuestLeaveRequest{
		SessionID:  remoteSessionID,
		DeviceID:   remoteDeviceID,
		Code:       code,
		GuestToken: guestToken,
	}
	_ = m.doJSONRequest(ctx, http.MethodPost, remoteBase+"/rest/onzoku/sessions/guest/leave", payload, nil)
}

func (m *FederatedSessionManager) runUpstreamSSE(fs *federatedSession) {
	defer m.wg.Done()

	backoff := time.Second
	for {
		if fs.ctx.Err() != nil {
			return
		}
		closedByHost, err := m.consumeUpstreamSSE(fs)
		if closedByHost {
			m.CleanupSession(fs.localSessionID)
			return
		}
		if fs.ctx.Err() != nil {
			return
		}
		if errors.Is(err, errSessionForbidden) || errors.Is(err, errSessionNotFound) {
			m.log.Info("federation: upstream SSE rejected, closing session", "sessionId", fs.localSessionID, "err", err)
			m.CleanupSession(fs.localSessionID)
			return
		}
		if err != nil {
			m.log.Debug("federation: upstream SSE disconnected, reconnecting", "sessionId", fs.localSessionID, "err", err)
		}
		select {
		case <-fs.ctx.Done():
			return
		case <-time.After(backoff):
		}
		if backoff < 5*time.Second {
			backoff *= 2
		}
	}
}

func (m *FederatedSessionManager) consumeUpstreamSSE(fs *federatedSession) (closedByHost bool, err error) {
	q := url.Values{}
	q.Set("sessionId", fs.remoteSessionID)
	q.Set("deviceId", fs.remoteDeviceID)
	q.Set("code", fs.remoteJoinCode)
	q.Set("guestToken", fs.guestToken)

	reqURL := fs.remoteServer + "/rest/onzoku/sessions/guest/events?" + q.Encode()
	req, err := http.NewRequestWithContext(fs.ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return false, err
	}
	req.Header.Set("Accept", "text/event-stream")

	resp, err := m.getHTTPClient().Do(req)
	if err != nil {
		return false, err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return false, mapHTTPStatusToSessionError(resp.StatusCode, "upstream SSE")
	}

	reader := bufio.NewReader(resp.Body)
	var eventName string
	var dataLines []string

	dispatch := func() bool {
		if eventName == "" && len(dataLines) == 0 {
			return false
		}
		ev := eventName
		data := strings.Join(dataLines, "\n")
		eventName = ""
		dataLines = dataLines[:0]

		switch ev {
		case "snapshot", "state":
			var payload struct {
				Session     SharedSession `json:"session"`
				ServerNowMs int64         `json:"serverNowMs"`
			}
			if uerr := json.Unmarshal([]byte(data), &payload); uerr != nil {
				m.log.Debug("federation: decode SSE state", "sessionId", fs.localSessionID, "err", uerr)
				return false
			}
			fs.mu.Lock()
			fs.queue = append(fs.queue[:0], payload.Session.Queue...)
			fs.currentIdx = payload.Session.CurrentIndex
			fs.mu.Unlock()

			m.hub.UpdateFederatedState(fs.localSessionID, payload.Session)
			m.prefetchLookahead(fs)
		case "closed":
			return true
		}
		return false
	}

	for {
		line, rerr := reader.ReadString('\n')
		if rerr != nil {
			if rerr == io.EOF {
				if dispatch() {
					return true, nil
				}
				return false, io.EOF
			}
			return false, rerr
		}
		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			if dispatch() {
				return true, nil
			}
			continue
		}
		if strings.HasPrefix(line, ":") {
			continue
		}
		if strings.HasPrefix(line, "event:") {
			eventName = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		} else if strings.HasPrefix(line, "data:") {
			dataLines = append(dataLines, strings.TrimSpace(strings.TrimPrefix(line, "data:")))
		}
	}
}

func (m *FederatedSessionManager) prefetchLookahead(fs *federatedSession) {
	if fs.ctx.Err() != nil {
		return
	}
	fs.mu.Lock()
	if fs.closed {
		fs.mu.Unlock()
		return
	}
	var targets []string
	for offset := 0; offset < federatedLookaheadCount; offset++ {
		idx := fs.currentIdx + offset
		if idx >= 0 && idx < len(fs.queue) {
			targets = append(targets, fs.queue[idx])
		}
	}
	fs.mu.Unlock()

	for _, remoteTrackID := range targets {
		tid := remoteTrackID
		fs.mu.Lock()
		if fs.closed {
			fs.mu.Unlock()
			return
		}
		_, haveFile := fs.files[tid]
		_, inFlight := fs.inflight[tid]
		fs.mu.Unlock()
		if haveFile || inFlight {
			continue
		}

		if !m.tryStartSessionTask(fs) {
			return
		}
		go func() {
			defer m.wg.Done()
			defer fs.prefetchWG.Done()
			if fs.ctx.Err() != nil {
				return
			}
			if _, err := m.fetchTrackMetadata(fs.ctx, fs, tid); err != nil && fs.ctx.Err() == nil {
				m.log.Debug("federation: prefetch metadata failed", "sessionId", fs.localSessionID, "trackId", tid, "err", err)
			}
			if _, err := m.ensureTrackFileForSession(fs.ctx, fs, tid); err != nil && fs.ctx.Err() == nil {
				m.log.Debug("federation: prefetch stream failed", "sessionId", fs.localSessionID, "trackId", tid, "err", err)
			}
		}()
	}
}

func (m *FederatedSessionManager) fetchTrackMetadata(ctx context.Context, fs *federatedSession, remoteTrackID string) (*types.Child, error) {
	fs.mu.Lock()
	if cached, ok := fs.tracks[remoteTrackID]; ok {
		cp := *cached
		fs.mu.Unlock()
		return &cp, nil
	}
	fs.mu.Unlock()

	q := url.Values{}
	q.Set("sessionId", fs.remoteSessionID)
	q.Set("code", fs.remoteJoinCode)
	q.Set("id", remoteTrackID)

	var resp struct {
		Track       types.Child `json:"track"`
		ServerNowMs int64       `json:"serverNowMs"`
	}
	reqCtx, cancel := context.WithTimeout(ctx, federatedRequestTimeout)
	defer cancel()
	if err := m.doJSONRequest(reqCtx, http.MethodGet, fs.remoteServer+"/rest/onzoku/sessions/guest/track?"+q.Encode(), nil, &resp); err != nil {
		return nil, err
	}

	child := resp.Track
	child.ID = formatFederatedTrackID(fs.localSessionID, remoteTrackID)

	fs.mu.Lock()
	stored := child
	fs.tracks[remoteTrackID] = &stored
	fs.mu.Unlock()

	return &child, nil
}

func (m *FederatedSessionManager) ensureTrackFileForSession(ctx context.Context, fs *federatedSession, remoteTrackID string) (*prefetchedFile, error) {
	fs.mu.Lock()
	if fs.closed {
		fs.mu.Unlock()
		return nil, errSessionNotFound
	}
	if pf, ok := fs.files[remoteTrackID]; ok {
		if _, err := os.Stat(pf.path); err == nil {
			pf.lastAccess = time.Now()
			cp := *pf
			fs.mu.Unlock()
			return &cp, nil
		}
		delete(fs.files, remoteTrackID)
	}
	if inf, ok := fs.inflight[remoteTrackID]; ok {
		fs.mu.Unlock()
		select {
		case <-inf.done:
			if inf.err != nil {
				return nil, inf.err
			}
			cp := inf.file
			return &cp, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}

	inf := &inflightFetch{done: make(chan struct{})}
	fs.inflight[remoteTrackID] = inf
	fs.mu.Unlock()

	// Run the download under fs.ctx so client cancellation doesn't abort a shared prefetch,
	// while session cleanup cancels it immediately.
	if !m.tryStartSessionTask(fs) {
		fs.mu.Lock()
		inf.err = errSessionNotFound
		delete(fs.inflight, remoteTrackID)
		close(inf.done)
		fs.mu.Unlock()
		return nil, errSessionNotFound
	}
	go func() {
		defer m.wg.Done()
		defer fs.prefetchWG.Done()
		pf, err := m.downloadTrackFile(fs.ctx, fs, remoteTrackID)

		fs.mu.Lock()
		inf.err = err
		if err == nil && pf != nil {
			inf.file = *pf
			fs.files[remoteTrackID] = pf
		}
		delete(fs.inflight, remoteTrackID)
		close(inf.done)
		fs.mu.Unlock()

		if err == nil && pf != nil {
			m.evictCacheIfNeeded(fs.localSessionID, remoteTrackID)
		}
	}()

	select {
	case <-inf.done:
		if inf.err != nil {
			return nil, inf.err
		}
		cp := inf.file
		return &cp, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (m *FederatedSessionManager) maxTrackDownloadBytes() int64 {
	m.mu.Lock()
	limit := m.maxCacheBytes
	m.mu.Unlock()
	if limit <= 0 || limit > federatedMaxTrackBytes {
		return federatedMaxTrackBytes
	}
	return limit
}

func (m *FederatedSessionManager) downloadTrackFile(ctx context.Context, fs *federatedSession, remoteTrackID string) (*prefetchedFile, error) {
	// Best-effort fetch metadata first so we know the file suffix for Content-Type/transcoding.
	var metaSuffix string
	if meta, err := m.fetchTrackMetadata(ctx, fs, remoteTrackID); err == nil && meta != nil {
		metaSuffix = sanitizeSuffix(meta.Suffix)
	}

	q := url.Values{}
	q.Set("sessionId", fs.remoteSessionID)
	q.Set("code", fs.remoteJoinCode)
	q.Set("id", remoteTrackID)

	reqURL := fs.remoteServer + "/rest/onzoku/sessions/guest/stream?" + q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return nil, err
	}

	resp, err := m.getHTTPClient().Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return nil, mapHTTPStatusToSessionError(resp.StatusCode, "remote stream")
	}

	maxBytes := m.maxTrackDownloadBytes()
	if resp.ContentLength > maxBytes {
		return nil, fmt.Errorf("remote track exceeds maximum allowed size (%d > %d bytes)", resp.ContentLength, maxBytes)
	}

	contentType := resp.Header.Get("Content-Type")
	suffix := metaSuffix
	if suffix == "" {
		suffix = suffixFromContentType(contentType)
	}

	if err := os.MkdirAll(fs.tempDir, 0o755); err != nil {
		return nil, err
	}
	tmpFile, err := os.CreateTemp(fs.tempDir, "dl-*.part")
	if err != nil {
		return nil, err
	}
	tmpPath := tmpFile.Name()
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = os.Remove(tmpPath)
		}
	}()

	written, copyErr := io.Copy(tmpFile, io.LimitReader(resp.Body, maxBytes+1))
	closeErr := tmpFile.Close()
	if copyErr != nil {
		return nil, copyErr
	}
	if closeErr != nil {
		return nil, closeErr
	}
	if written > maxBytes {
		return nil, fmt.Errorf("remote track exceeds maximum allowed size (%d bytes)", maxBytes)
	}

	sum := sha256.Sum256([]byte(remoteTrackID))
	finalName := hex.EncodeToString(sum[:])
	if suffix != "" {
		finalName += "." + suffix
	}
	finalPath := filepath.Join(fs.tempDir, finalName)
	if err := os.Rename(tmpPath, finalPath); err != nil {
		return nil, err
	}
	cleanupTmp = false

	now := time.Now()
	return &prefetchedFile{
		path:        finalPath,
		size:        written,
		contentType: contentType,
		suffix:      suffix,
		fetchedAt:   now,
		lastAccess:  now,
	}, nil
}

type evictionCandidate struct {
	fs            *federatedSession
	remoteTrackID string
	path          string
	size          int64
	alreadyPlayed bool
	inLookahead   bool
	lastAccess    time.Time
}

func (m *FederatedSessionManager) evictCacheIfNeeded(keepSessionID, keepTrackID string) {
	m.mu.Lock()
	maxCacheBytes := m.maxCacheBytes
	sessions := make([]*federatedSession, 0, len(m.sessions))
	for _, fs := range m.sessions {
		sessions = append(sessions, fs)
	}
	m.mu.Unlock()

	var total int64
	var candidates []evictionCandidate

	for _, fs := range sessions {
		fs.mu.Lock()
		for tid, pf := range fs.files {
			total += pf.size
			if fs.localSessionID == keepSessionID && tid == keepTrackID {
				continue
			}
			alreadyPlayed := true
			inLookahead := false
			for i, qtid := range fs.queue {
				if qtid == tid {
					if i >= fs.currentIdx {
						alreadyPlayed = false
					}
					if i >= fs.currentIdx && i < fs.currentIdx+federatedLookaheadCount {
						inLookahead = true
					}
				}
			}
			candidates = append(candidates, evictionCandidate{
				fs:            fs,
				remoteTrackID: tid,
				path:          pf.path,
				size:          pf.size,
				alreadyPlayed: alreadyPlayed,
				inLookahead:   inLookahead,
				lastAccess:    pf.lastAccess,
			})
		}
		fs.mu.Unlock()
	}

	if total <= maxCacheBytes {
		return
	}

	// Evict already-played tracks first, then non-lookahead tracks, then oldest lastAccess.
	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].alreadyPlayed != candidates[j].alreadyPlayed {
			return candidates[i].alreadyPlayed
		}
		if candidates[i].inLookahead != candidates[j].inLookahead {
			return !candidates[i].inLookahead
		}
		return candidates[i].lastAccess.Before(candidates[j].lastAccess)
	})

	for _, c := range candidates {
		if total <= maxCacheBytes {
			break
		}
		c.fs.mu.Lock()
		if cur, ok := c.fs.files[c.remoteTrackID]; ok && cur.path == c.path {
			delete(c.fs.files, c.remoteTrackID)
			_ = os.Remove(c.path)
			total -= c.size
		}
		c.fs.mu.Unlock()
	}
}

func (m *FederatedSessionManager) doJSONRequest(ctx context.Context, method, targetURL string, body any, out any) error {
	var bodyReader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		bodyReader = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, targetURL, bodyReader)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json")

	resp, err := m.getHTTPClient().Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, federatedMaxResponseSize))
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var errBody struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(raw, &errBody)
		msg := strings.TrimSpace(errBody.Error)
		if msg == "" {
			msg = http.StatusText(resp.StatusCode)
		}
		return mapHTTPStatusToSessionError(resp.StatusCode, msg)
	}
	if out != nil && len(raw) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			return fmt.Errorf("decoding remote response: %w", err)
		}
	}
	return nil
}

func mapHTTPStatusToSessionError(status int, msg string) error {
	switch status {
	case http.StatusBadRequest:
		return fmt.Errorf("%w: %s", errSessionBadRequest, msg)
	case http.StatusForbidden, http.StatusUnauthorized:
		return fmt.Errorf("%w: %s", errSessionForbidden, msg)
	case http.StatusNotFound:
		return fmt.Errorf("%w: %s", errSessionNotFound, msg)
	default:
		return fmt.Errorf("remote server returned HTTP %d: %s", status, msg)
	}
}

func sanitizeSuffix(s string) string {
	s = strings.ToLower(strings.TrimPrefix(strings.TrimSpace(s), "."))
	if len(s) == 0 || len(s) > 10 {
		return ""
	}
	for _, r := range s {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') {
			return ""
		}
	}
	return s
}

func suffixFromContentType(ct string) string {
	mediaType, _, err := mime.ParseMediaType(ct)
	if err != nil {
		mediaType = strings.TrimSpace(strings.ToLower(ct))
	}
	switch mediaType {
	case "audio/mpeg", "audio/mp3":
		return "mp3"
	case "audio/flac", "audio/x-flac":
		return "flac"
	case "audio/ogg", "application/ogg":
		return "ogg"
	case "audio/opus":
		return "opus"
	case "audio/mp4", "audio/aac", "audio/x-m4a":
		return "m4a"
	case "audio/wav", "audio/x-wav", "audio/wave":
		return "wav"
	case "audio/webm":
		return "webm"
	default:
		return ""
	}
}

func buildFederatedTrackModel(fedID, localPath string, meta *types.Child) *db.TrackModel {
	tm := &db.TrackModel{
		ID:   fedID,
		Path: localPath,
	}
	if st, err := os.Stat(localPath); err == nil {
		tm.Size = st.Size()
	}
	if ext := strings.TrimPrefix(filepath.Ext(localPath), "."); ext != "" {
		tm.Suffix = ext
	}
	if meta != nil {
		if meta.Title != "" {
			tm.Title = meta.Title
		}
		if meta.Artist != "" {
			tm.Artist = meta.Artist
		}
		if meta.Album != "" {
			tm.Album = meta.Album
		}
		if meta.Suffix != "" {
			tm.Suffix = sanitizeSuffix(meta.Suffix)
		}
		if meta.BitRate > 0 {
			tm.BitRate = meta.BitRate
		}
		if meta.Duration > 0 {
			tm.Duration = float64(meta.Duration)
		}
		if tm.Size == 0 && meta.Size > 0 {
			tm.Size = meta.Size
		}
	}
	return tm
}
