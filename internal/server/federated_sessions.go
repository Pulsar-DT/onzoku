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
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pulsar-dt/onzoku/internal/db"
	"github.com/pulsar-dt/onzoku/internal/subsonic"
	"github.com/pulsar-dt/onzoku/internal/types"
)

const (
	federatedTrackPrefix         = "fed:"
	federatedLookaheadCount      = 3  // currentIndex, currentIndex+1, currentIndex+2
	federatedQueueLookaheadCount = 12 // wider window for lightweight metadata + cover art prefetch
	federatedRequestTimeout             = 15 * time.Second
	federatedTrackDownloadTimeout       = 5 * time.Minute
	federatedLeaveTimeout               = 2 * time.Second
	federatedDefaultCacheMB             = 500
	federatedMaxResponseSize            = 4 << 20   // 4 MiB for JSON responses
	federatedMaxCoverBytes              = 16 << 20  // 16 MiB per-cover download cap
	federatedMaxTrackBytes              = 512 << 20 // 512 MiB per-track download cap
	federatedMaxMetaEntries             = 2048
	federatedMaxPeerSources             = 2048
	federatedMinCoverSize               = 32
	defaultFederatedAntiEntropyInterval = 30 * time.Second
)

func formatFederatedTrackID(localSessionID, remoteTrackID string) string {
	return federatedTrackPrefix + localSessionID + ":" + remoteTrackID
}

func peerTrackKey(serverURL, peerSessionID, peerTrackID string) string {
	sum := sha256.Sum256([]byte(serverURL + "\x00" + peerSessionID + "\x00" + peerTrackID))
	return "peer-" + hex.EncodeToString(sum[:8])
}

func isSafeFederatedPart(s string) bool {
	return s != "" && !strings.ContainsAny(s, "/\\\x00") && !strings.Contains(s, "..")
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
	if strings.ContainsAny(sid, "/\\\x00") || strings.Contains(sid, "..") ||
		strings.ContainsAny(tid, "/\\\x00") || strings.Contains(tid, "..") {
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
		if ipAddr, err := netip.ParseAddr(host); err == nil && isPrivateOrBlockedAddr(ipAddr) {
			return "", fmt.Errorf("%w: ssrf: blocked private/local IP %s", errSessionForbidden, ipAddr)
		}
	}
	u.RawQuery = ""
	u.Fragment = ""
	u.Path = strings.TrimRight(u.Path, "/")
	return strings.TrimRight(u.String(), "/"), nil
}

func effectiveURLPort(u *url.URL) string {
	if u == nil {
		return ""
	}
	if p := u.Port(); p != "" {
		return p
	}
	switch strings.ToLower(u.Scheme) {
	case "https":
		return "443"
	case "http":
		return "80"
	default:
		return ""
	}
}

func sameOriginURL(a, b *url.URL) bool {
	if a == nil || b == nil {
		return false
	}
	return strings.EqualFold(a.Scheme, b.Scheme) &&
		strings.EqualFold(a.Hostname(), b.Hostname()) &&
		effectiveURLPort(a) == effectiveURLPort(b)
}

func pruneFederatedStringMapLocked[V any](m map[string]V, maxEntries int, queue []string) {
	if len(m) <= maxEntries {
		return
	}
	keep := make(map[string]struct{}, len(queue))
	for _, tid := range queue {
		keep[tid] = struct{}{}
	}
	for k := range m {
		if len(m) <= maxEntries {
			return
		}
		if _, ok := keep[k]; !ok {
			delete(m, k)
		}
	}
	for k := range m {
		if len(m) <= maxEntries {
			return
		}
		delete(m, k)
	}
}

func pruneFederatedLyricsMapLocked(m map[federatedLyricsKey][]types.StructuredLyrics, maxEntries int, queue []string) {
	if len(m) <= maxEntries {
		return
	}
	keep := make(map[string]struct{}, len(queue))
	for _, tid := range queue {
		keep[tid] = struct{}{}
	}
	for k := range m {
		if len(m) <= maxEntries {
			return
		}
		if _, ok := keep[k.trackID]; !ok {
			delete(m, k)
		}
	}
	for k := range m {
		if len(m) <= maxEntries {
			return
		}
		delete(m, k)
	}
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
		if ipAddr, err := netip.ParseAddr(host); err == nil {
			if isPrivateOrBlockedAddr(ipAddr) {
				return nil, fmt.Errorf("ssrf: blocked private/local IP %s", ipAddr)
			}
			return dialer.DialContext(ctx, network, net.JoinHostPort(ipAddr.String(), port))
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
			if ipAddr, err := netip.ParseAddr(host); err == nil && isPrivateOrBlockedAddr(ipAddr) {
				return fmt.Errorf("ssrf: blocked redirect to private IP %s", ipAddr)
			}
		}
		if len(via) > 0 && via[0] != nil && !sameOriginURL(via[0].URL, req.URL) {
			req.Header.Del("X-Onzoku-Session-Token")
			req.Header.Del("Authorization")
		}
		return nil
	}

	var proxyFunc func(*http.Request) (*url.URL, error)
	if allowPrivate {
		proxyFunc = http.ProxyFromEnvironment
	}

	return &http.Client{
		CheckRedirect: checkRedirect,
		Transport: &http.Transport{
			Proxy:                 proxyFunc,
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

type cachedCover struct {
	path        string
	contentType string
	size        int64
	lastAccess  time.Time
}

type inflightCoverFetch struct {
	done        chan struct{}
	data        []byte
	contentType string
	err         error
}

type inflightLyricsFetch struct {
	done   chan struct{}
	lyrics []types.StructuredLyrics
	err    error
}

type federatedLyricsKey struct {
	trackID  string
	enhanced bool
}

type contributedTrack struct {
	TrackID  string
	Username string
	PeerKey  string
}

type federatedSession struct {
	localSessionID  string
	isHostedPeer    bool
	remoteServer    string
	remoteSessionID string
	remoteJoinCode  string
	remoteDeviceID  string
	guestToken      string
	sourceToken     string
	tempDir         string

	ctx        context.Context
	cancel     context.CancelFunc
	prefetchWG sync.WaitGroup

	mu                sync.Mutex
	closed            bool
	lastRemoteRev     int64
	tracks            map[string]*types.Child
	remoteCoverIDs    map[string]string
	covers            map[string]*cachedCover
	coverInflight     map[string]*inflightCoverFetch
	lyrics            map[federatedLyricsKey][]types.StructuredLyrics
	lyricsInflight    map[federatedLyricsKey]*inflightLyricsFetch
	metaPrefetched    map[string]bool
	files             map[string]*prefetchedFile
	inflight          map[string]*inflightFetch
	queue             []string
	currentIdx        int
	contributedTracks map[string]contributedTrack
	contributedByKey  map[string]contributedTrack
	peerSources       map[string]SessionTrackSource
}

func (fs *federatedSession) lookupLocalContributedLocked(remoteTrackID string) (contributedTrack, bool) {
	if fs.isHostedPeer || len(fs.contributedByKey) == 0 {
		return contributedTrack{}, false
	}
	if _, innerKey, ok := parseFederatedTrackID(remoteTrackID); ok {
		if ct, found := fs.contributedByKey[innerKey]; found {
			return ct, true
		}
	}
	if ct, found := fs.contributedByKey[remoteTrackID]; found {
		return ct, true
	}
	return contributedTrack{}, false
}

func (fs *federatedSession) resolveRemoteEndpoint(remoteTrackID, kind string, extra url.Values) (string, string, error) {
	if fs.isHostedPeer {
		fs.mu.Lock()
		src, ok := fs.peerSources[remoteTrackID]
		fs.mu.Unlock()
		if !ok {
			return "", "", errSessionNotFound
		}
		q := url.Values{}
		for k, vs := range extra {
			for _, v := range vs {
				q.Add(k, v)
			}
		}
		q.Set("sessionId", src.SessionID)
		q.Set("id", src.TrackID)
		return src.ServerURL + "/rest/onzoku/sessions/peer/" + kind + "?" + q.Encode(), src.Token, nil
	}

	q := url.Values{}
	for k, vs := range extra {
		for _, v := range vs {
			q.Add(k, v)
		}
	}
	q.Set("sessionId", fs.remoteSessionID)
	q.Set("code", fs.remoteJoinCode)
	q.Set("id", remoteTrackID)
	return fs.remoteServer + "/rest/onzoku/sessions/guest/" + kind + "?" + q.Encode(), "", nil
}

// FederatedSessionManager manages server-to-server federated listening sessions,
// upstream SSE mirroring, command forwarding, and temp-file lookahead prefetching.
type FederatedSessionManager struct {
	hub           *SharedSessionHub
	dataDir       string
	enabled       bool
	allowPrivate  bool
	maxCacheBytes       int64
	antiEntropyInterval time.Duration
	httpClient          *http.Client
	log                 *slog.Logger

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
		maxCacheBytes:       int64(cacheMB) * 1024 * 1024,
		antiEntropyInterval: defaultFederatedAntiEntropyInterval,
		httpClient:          newFederatedHTTPClient(allowPrivate),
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

// SetAntiEntropyInterval overrides the periodic full-sync reconciliation interval (primarily for tests).
func (m *FederatedSessionManager) SetAntiEntropyInterval(d time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if d > 0 {
		m.antiEntropyInterval = d
	}
}

func (m *FederatedSessionManager) getAntiEntropyInterval() time.Duration {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.antiEntropyInterval <= 0 {
		return defaultFederatedAntiEntropyInterval
	}
	return m.antiEntropyInterval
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
		snap, nowMs, jerr := m.hub.JoinExistingFederated(existingLocalID, localUser, deviceReq)
		if jerr == nil {
			return snap, nowMs, nil
		}
		if errors.Is(jerr, errSessionForbidden) {
			return SharedSession{}, nowMs, jerr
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

	sourceToken, tokErr := generateGuestToken()
	if tokErr != nil {
		m.mu.Unlock()
		go m.bestEffortRemoteLeave(remoteBase, remoteResp.Session.ID, remoteDeviceID, code, remoteResp.GuestToken)
		return SharedSession{}, 0, fmt.Errorf("generating peer track token: %w", tokErr)
	}

	sessCtx, sessCancel := context.WithCancel(context.Background())
	queueCopy := make([]string, len(remoteResp.Session.Queue))
	copy(queueCopy, remoteResp.Session.Queue)

	fs := &federatedSession{
		localSessionID:    localSessionID,
		remoteServer:      remoteBase,
		remoteSessionID:   remoteResp.Session.ID,
		remoteJoinCode:    code,
		remoteDeviceID:    remoteDeviceID,
		guestToken:        remoteResp.GuestToken,
		sourceToken:       sourceToken,
		tempDir:           tempDir,
		ctx:               sessCtx,
		cancel:            sessCancel,
		tracks:            make(map[string]*types.Child),
		remoteCoverIDs:    make(map[string]string),
		covers:            make(map[string]*cachedCover),
		coverInflight:     make(map[string]*inflightCoverFetch),
		lyrics:            make(map[federatedLyricsKey][]types.StructuredLyrics),
		lyricsInflight:    make(map[federatedLyricsKey]*inflightLyricsFetch),
		metaPrefetched:    make(map[string]bool),
		files:             make(map[string]*prefetchedFile),
		inflight:          make(map[string]*inflightFetch),
		queue:             queueCopy,
		currentIdx:        remoteResp.Session.CurrentIndex,
		lastRemoteRev:     remoteResp.Session.Revision,
		contributedTracks: make(map[string]contributedTrack),
		contributedByKey:  make(map[string]contributedTrack),
	}

	m.sessions[localSessionID] = fs
	m.byRemote[remoteKey] = localSessionID
	m.byCode[codeKey] = localSessionID
	m.wg.Add(2)
	m.mu.Unlock()

	localSnap, nowMs := m.hub.RegisterFederatedSession(localSessionID, remoteBase, remoteResp.Session, remoteResp.ServerNowMs, localUser, deviceReq)
	fs.mu.Lock()
	closed := fs.closed
	fs.mu.Unlock()
	if closed {
		m.hub.CloseFederatedSession(localSessionID)
		go m.runUpstreamSSE(fs)
		go m.runAntiEntropy(fs)
		return SharedSession{}, nowMs, fmt.Errorf("%w: federated session manager is shutting down", errSessionNotFound)
	}

	// Open ONE upstream SSE stream and run periodic anti-entropy reconciliation for this federated session.
	go m.runUpstreamSSE(fs)
	go m.runAntiEntropy(fs)

	// Start lookahead prefetch for currentIndex, currentIndex+1, currentIndex+2.
	m.prefetchLookahead(fs)

	return localSnap, nowMs, nil
}

// ForwardCommand forwards a playback or queue mutation command to the remote host.
func (m *FederatedSessionManager) ForwardCommand(ctx context.Context, localSessionID string, cmdReq SessionCommandRequest) (SharedSession, int64, error) {
	return m.ForwardCommandForUser(ctx, localSessionID, "", "", nil, cmdReq)
}

// ForwardCommandForUser forwards a playback or queue mutation command to the remote host.
// When a guest adds tracks from their own local server (non-federated track IDs that exist locally),
// it registers them in the peer's contributed-tracks allowlist and attaches TrackSources so the host
// (and other guests) route metadata/stream/cover/lyrics requests back to this peer server.
func (m *FederatedSessionManager) ForwardCommandForUser(
	ctx context.Context,
	localSessionID string,
	localUsername string,
	localPublicURL string,
	isLocalTrack func(ctx context.Context, trackID string) bool,
	cmdReq SessionCommandRequest,
) (SharedSession, int64, error) {
	fs := m.getSession(localSessionID)
	if fs == nil || fs.isHostedPeer {
		return SharedSession{}, 0, errSessionNotFound
	}

	m.mu.Lock()
	allowPrivate := m.allowPrivate
	m.mu.Unlock()

	forwarded := cmdReq
	forwarded.SessionID = fs.remoteSessionID
	forwarded.DeviceID = fs.remoteDeviceID
	var trackSources map[string]SessionTrackSource
	if len(cmdReq.TrackIDs) > 0 {
		mapped := make([]string, len(cmdReq.TrackIDs))
		isQueueCmd := strings.TrimSpace(cmdReq.Command) == "enqueue" || strings.TrimSpace(cmdReq.Command) == "setQueue"
		var cleanPubURL string
		for i, tid := range cmdReq.TrackIDs {
			if sid, rtid, ok := parseFederatedTrackID(tid); ok && sid == localSessionID {
				mapped[i] = rtid
				continue
			}
			if isQueueCmd && isLocalTrack != nil && localUsername != "" && isLocalTrack(ctx, tid) {
				if cleanPubURL == "" {
					if strings.TrimSpace(localPublicURL) == "" {
						return SharedSession{}, 0, fmt.Errorf("%w: server publicUrl must be configured to add local tracks to a federated session", errSessionBadRequest)
					}
					u, uerr := validateFederatedURL(localPublicURL, allowPrivate)
					if uerr != nil {
						return SharedSession{}, 0, fmt.Errorf("%w: invalid server publicUrl for federated track sharing: %v", errSessionBadRequest, uerr)
					}
					cleanPubURL = u
				}
				pk := peerTrackKey(cleanPubURL, localSessionID, tid)
				fs.mu.Lock()
				if fs.contributedTracks == nil {
					fs.contributedTracks = make(map[string]contributedTrack)
				}
				if fs.contributedByKey == nil {
					fs.contributedByKey = make(map[string]contributedTrack)
				}
				ct := contributedTrack{
					TrackID:  tid,
					Username: localUsername,
					PeerKey:  pk,
				}
				fs.contributedTracks[tid] = ct
				fs.contributedByKey[pk] = ct
				tok := fs.sourceToken
				fs.mu.Unlock()

				if trackSources == nil {
					trackSources = make(map[string]SessionTrackSource)
				}
				trackSources[tid] = SessionTrackSource{
					ServerURL: cleanPubURL,
					SessionID: localSessionID,
					Token:     tok,
					TrackID:   tid,
				}
			}
			mapped[i] = tid
		}
		forwarded.TrackIDs = mapped
	}

	payload := GuestCommandRequest{
		SessionCommandRequest: forwarded,
		Code:                  fs.remoteJoinCode,
		GuestToken:            fs.guestToken,
		TrackSources:          trackSources,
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
	if remoteResp.Session.Revision > 0 && remoteResp.Session.Revision < fs.lastRemoteRev {
		fs.mu.Unlock()
		localSnap, nowMs, ok := m.hub.GetSession(localSessionID)
		if !ok {
			return SharedSession{}, nowMs, errSessionNotFound
		}
		return localSnap, nowMs, nil
	}
	if remoteResp.Session.Revision > fs.lastRemoteRev {
		fs.lastRemoteRev = remoteResp.Session.Revision
	}
	fs.queue = append(fs.queue[:0], remoteResp.Session.Queue...)
	fs.currentIdx = remoteResp.Session.CurrentIndex
	fs.mu.Unlock()

	localSnap, nowMs, ok := m.hub.UpdateFederatedState(localSessionID, remoteResp.Session, remoteResp.ServerNowMs)
	if !ok {
		return SharedSession{}, nowMs, errSessionNotFound
	}
	m.prefetchLookahead(fs)
	return localSnap, nowMs, nil
}

// RegisterHostedPeerTrack registers a guest-contributed track on a hosted session
// and returns the canonical namespaced track ID (`fed:<hostSessionID>:<peerKey>`).
func (m *FederatedSessionManager) RegisterHostedPeerTrack(hostSessionID string, src SessionTrackSource) (string, error) {
	hostSessionID = strings.TrimSpace(hostSessionID)
	src.SessionID = strings.TrimSpace(src.SessionID)
	src.Token = strings.TrimSpace(src.Token)
	src.TrackID = strings.TrimSpace(src.TrackID)
	if !isSafeFederatedPart(hostSessionID) || !isSafeFederatedPart(src.SessionID) || !isSafeFederatedPart(src.TrackID) || src.Token == "" {
		return "", fmt.Errorf("%w: invalid track source fields", errSessionBadRequest)
	}

	m.mu.Lock()
	allowPrivate := m.allowPrivate
	shuttingDown := m.shuttingDown
	m.mu.Unlock()
	if shuttingDown {
		return "", fmt.Errorf("%w: federated session manager is shutting down", errSessionNotFound)
	}

	cleanURL, err := validateFederatedURL(src.ServerURL, allowPrivate)
	if err != nil {
		return "", err
	}
	src.ServerURL = cleanURL
	pk := peerTrackKey(cleanURL, src.SessionID, src.TrackID)

	m.mu.Lock()
	if m.shuttingDown {
		m.mu.Unlock()
		return "", fmt.Errorf("%w: federated session manager is shutting down", errSessionNotFound)
	}
	fs, exists := m.sessions[hostSessionID]
	if !exists {
		tempDir := filepath.Join(m.baseTempDir(), hostSessionID)
		if mkErr := os.MkdirAll(tempDir, 0o755); mkErr != nil {
			m.mu.Unlock()
			return "", fmt.Errorf("creating hosted peer temp dir: %w", mkErr)
		}
		sessCtx, sessCancel := context.WithCancel(context.Background())
		fs = &federatedSession{
			localSessionID: hostSessionID,
			isHostedPeer:   true,
			tempDir:        tempDir,
			ctx:            sessCtx,
			cancel:         sessCancel,
			tracks:         make(map[string]*types.Child),
			remoteCoverIDs: make(map[string]string),
			covers:         make(map[string]*cachedCover),
			coverInflight:  make(map[string]*inflightCoverFetch),
			lyrics:         make(map[federatedLyricsKey][]types.StructuredLyrics),
			lyricsInflight: make(map[federatedLyricsKey]*inflightLyricsFetch),
			files:          make(map[string]*prefetchedFile),
			inflight:       make(map[string]*inflightFetch),
			peerSources:    make(map[string]SessionTrackSource),
		}
		m.sessions[hostSessionID] = fs
	}
	m.mu.Unlock()

	fs.mu.Lock()
	if fs.closed {
		fs.mu.Unlock()
		return "", errSessionNotFound
	}
	if fs.peerSources == nil {
		fs.peerSources = make(map[string]SessionTrackSource)
	}
	fs.peerSources[pk] = src
	pruneFederatedStringMapLocked(fs.peerSources, federatedMaxPeerSources, fs.queue)
	fs.mu.Unlock()

	return formatFederatedTrackID(hostSessionID, pk), nil
}

// ValidatePeerTrackAccess verifies that a remote host server is authorized to fetch
// a track that a user on this peer server contributed to localSessionID.
// Returns the contributing local username on success.
func (m *FederatedSessionManager) ValidatePeerTrackAccess(localSessionID, token, trackID string) (string, error) {
	localSessionID = strings.TrimSpace(localSessionID)
	token = strings.TrimSpace(token)
	trackID = strings.TrimSpace(trackID)
	if localSessionID == "" || token == "" || trackID == "" {
		return "", fmt.Errorf("%w: sessionId, token, and id are required", errSessionBadRequest)
	}
	fs := m.getSession(localSessionID)
	if fs == nil || fs.isHostedPeer {
		return "", errSessionNotFound
	}
	if !constantTimeEqual(fs.sourceToken, token) {
		return "", errSessionForbidden
	}
	fs.mu.Lock()
	defer fs.mu.Unlock()
	if fs.closed {
		return "", errSessionNotFound
	}
	ct, ok := fs.contributedTracks[trackID]
	if !ok {
		return "", errSessionForbidden
	}
	return ct.Username, nil
}

// LookupLocalContributedTrack checks if remoteTrackID on a federated peer session refers to
// a track contributed by this server itself, allowing local resolution without a network hop.
func (m *FederatedSessionManager) LookupLocalContributedTrack(localSessionID, remoteTrackID string) (trackID, username string, ok bool) {
	fs := m.getSession(localSessionID)
	if fs == nil || fs.isHostedPeer {
		return "", "", false
	}
	fs.mu.Lock()
	defer fs.mu.Unlock()
	if fs.closed {
		return "", "", false
	}
	ct, found := fs.lookupLocalContributedLocked(remoteTrackID)
	if !found {
		return "", "", false
	}
	return ct.TrackID, ct.Username, true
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

// EnsureCoverArt fetches (or returns cached) cover art bytes for a federated track,
// deduplicating across tracks sharing the same remote cover ID and coalescing concurrent requests.
func (m *FederatedSessionManager) EnsureCoverArt(ctx context.Context, localSessionID, remoteTrackID string, size int) ([]byte, string, error) {
	fs := m.getSession(localSessionID)
	if fs == nil {
		return nil, "", errSessionNotFound
	}
	return m.ensureCoverArtForSession(ctx, fs, remoteTrackID, size)
}

// ResolveLyrics fetches (or returns cached) structured lyrics for a federated track.
func (m *FederatedSessionManager) ResolveLyrics(ctx context.Context, localSessionID, remoteTrackID string, enhanced bool) ([]types.StructuredLyrics, error) {
	fs := m.getSession(localSessionID)
	if fs == nil {
		return nil, errSessionNotFound
	}
	return m.fetchTrackLyrics(ctx, fs, remoteTrackID, enhanced)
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
	if !fs.isHostedPeer {
		remoteKey := fs.remoteServer + "\x00" + fs.remoteSessionID
		if m.byRemote[remoteKey] == localSessionID {
			delete(m.byRemote, remoteKey)
		}
		codeKey := fs.remoteServer + "\x00" + fs.remoteJoinCode
		if m.byCode[codeKey] == localSessionID {
			delete(m.byCode, codeKey)
		}
	}
	m.mu.Unlock()

	fs.mu.Lock()
	fs.closed = true
	fs.mu.Unlock()

	fs.cancel()
	if !fs.isHostedPeer {
		m.hub.CloseFederatedSession(localSessionID)
		m.bestEffortRemoteLeave(fs.remoteServer, fs.remoteSessionID, fs.remoteDeviceID, fs.remoteJoinCode, fs.guestToken)
	}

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

	reqURL := fs.remoteServer + "/rest/onzoku/sessions/guest/events?" + q.Encode()
	req, err := http.NewRequestWithContext(fs.ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return false, err
	}
	req.Header.Set("Accept", "text/event-stream")
	if fs.guestToken != "" {
		req.Header.Set("X-Onzoku-Session-Token", fs.guestToken)
	}

	resp, err := m.getHTTPClient().Do(req)
	if err != nil {
		return false, err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return false, mapHTTPStatusToSessionError(resp.StatusCode, "upstream SSE")
	}

	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 0, 64*1024), federatedMaxResponseSize)
	var eventName string
	var dataLines []string
	var dataBytes int

	dispatch := func() bool {
		if eventName == "" && len(dataLines) == 0 {
			return false
		}
		ev := eventName
		data := strings.Join(dataLines, "\n")
		eventName = ""
		dataLines = dataLines[:0]
		dataBytes = 0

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
			if payload.Session.Revision > 0 && payload.Session.Revision < fs.lastRemoteRev {
				fs.mu.Unlock()
				return false
			}
			if payload.Session.Revision > fs.lastRemoteRev {
				fs.lastRemoteRev = payload.Session.Revision
			}
			fs.queue = append(fs.queue[:0], payload.Session.Queue...)
			fs.currentIdx = payload.Session.CurrentIndex
			fs.mu.Unlock()

			m.hub.UpdateFederatedState(fs.localSessionID, payload.Session, payload.ServerNowMs)
			m.prefetchLookahead(fs)
		case "closed":
			return true
		}
		return false
	}

	for scanner.Scan() {
		line := strings.TrimRight(scanner.Text(), "\r")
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
			part := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
			dataBytes += len(part)
			if dataBytes > federatedMaxResponseSize {
				return false, fmt.Errorf("upstream SSE event exceeds maximum size (%d bytes)", federatedMaxResponseSize)
			}
			dataLines = append(dataLines, part)
		}
	}
	if serr := scanner.Err(); serr != nil {
		return false, serr
	}
	if dispatch() {
		return true, nil
	}
	return false, io.EOF
}

func (m *FederatedSessionManager) runAntiEntropy(fs *federatedSession) {
	defer m.wg.Done()

	interval := m.getAntiEntropyInterval()
	if interval <= 0 {
		return
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-fs.ctx.Done():
			return
		case <-ticker.C:
			if err := m.reconcileRemoteState(fs); err != nil && fs.ctx.Err() == nil {
				if errors.Is(err, errSessionNotFound) || errors.Is(err, errSessionForbidden) {
					m.log.Info("federation: anti-entropy rejected by remote, closing session", "sessionId", fs.localSessionID, "err", err)
					m.CleanupSession(fs.localSessionID)
					return
				}
				m.log.Debug("federation: anti-entropy sync failed", "sessionId", fs.localSessionID, "err", err)
			}
		}
	}
}

func (m *FederatedSessionManager) reconcileRemoteState(fs *federatedSession) error {
	q := url.Values{}
	q.Set("sessionId", fs.remoteSessionID)
	q.Set("deviceId", fs.remoteDeviceID)
	q.Set("code", fs.remoteJoinCode)

	reqURL := fs.remoteServer + "/rest/onzoku/sessions/guest/state?" + q.Encode()
	reqCtx, cancel := context.WithTimeout(fs.ctx, federatedRequestTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, reqURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	if fs.guestToken != "" {
		req.Header.Set("X-Onzoku-Session-Token", fs.guestToken)
	}

	resp, err := m.getHTTPClient().Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, federatedMaxResponseSize))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return mapHTTPStatusToSessionError(resp.StatusCode, "guest state")
	}

	var payload struct {
		Session     SharedSession `json:"session"`
		ServerNowMs int64         `json:"serverNowMs"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return fmt.Errorf("decoding remote guest state: %w", err)
	}
	if payload.Session.ID == "" {
		return fmt.Errorf("remote guest state returned empty session id")
	}

	fs.mu.Lock()
	if fs.closed {
		fs.mu.Unlock()
		return nil
	}
	if payload.Session.Revision > 0 && payload.Session.Revision <= fs.lastRemoteRev {
		fs.mu.Unlock()
		return nil
	}
	if payload.Session.Revision > fs.lastRemoteRev {
		fs.lastRemoteRev = payload.Session.Revision
	}
	fs.queue = append(fs.queue[:0], payload.Session.Queue...)
	fs.currentIdx = payload.Session.CurrentIndex
	fs.mu.Unlock()

	m.hub.UpdateFederatedState(fs.localSessionID, payload.Session, payload.ServerNowMs)
	m.prefetchLookahead(fs)
	return nil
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
	var audioTargets []string
	for offset := 0; offset < federatedLookaheadCount; offset++ {
		idx := fs.currentIdx + offset
		if idx >= 0 && idx < len(fs.queue) {
			tid := fs.queue[idx]
			if _, isLocal := fs.lookupLocalContributedLocked(tid); !isLocal {
				audioTargets = append(audioTargets, tid)
			}
		}
	}

	// Build a wider window (up to federatedQueueLookaheadCount tracks around currentIdx)
	// for lightweight metadata + cover art prefetch so queue views have thumbnails ready.
	var metaTargets []string
	if len(fs.queue) > 0 {
		start := fs.currentIdx - 2
		if start < 0 {
			start = 0
		}
		end := start + federatedQueueLookaheadCount
		if end > len(fs.queue) {
			end = len(fs.queue)
		}
		if fs.metaPrefetched == nil {
			fs.metaPrefetched = make(map[string]bool)
		}
		seen := make(map[string]bool, end-start)
		for i := start; i < end; i++ {
			tid := fs.queue[i]
			if seen[tid] || fs.metaPrefetched[tid] {
				continue
			}
			if _, isLocal := fs.lookupLocalContributedLocked(tid); isLocal {
				continue
			}
			seen[tid] = true
			fs.metaPrefetched[tid] = true
			metaTargets = append(metaTargets, tid)
		}
		pruneFederatedStringMapLocked(fs.metaPrefetched, federatedMaxMetaEntries, fs.queue)
	}
	fs.mu.Unlock()

	for _, remoteTrackID := range audioTargets {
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

	if len(metaTargets) > 0 && m.tryStartSessionTask(fs) {
		go func() {
			defer m.wg.Done()
			defer fs.prefetchWG.Done()
			for _, tid := range metaTargets {
				if fs.ctx.Err() != nil {
					return
				}
				meta, err := m.fetchTrackMetadata(fs.ctx, fs, tid)
				if err != nil {
					if fs.ctx.Err() == nil {
						m.log.Debug("federation: prefetch queue metadata failed", "sessionId", fs.localSessionID, "trackId", tid, "err", err)
					}
					continue
				}
				if meta != nil && meta.CoverArt != "" {
					if _, _, cerr := m.ensureCoverArtForSession(fs.ctx, fs, tid, 0); cerr != nil && fs.ctx.Err() == nil && !errors.Is(cerr, errSessionNotFound) {
						m.log.Debug("federation: prefetch cover art failed", "sessionId", fs.localSessionID, "trackId", tid, "err", cerr)
					}
				}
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

	reqURL, token, err := fs.resolveRemoteEndpoint(remoteTrackID, "track", nil)
	if err != nil {
		return nil, err
	}

	var resp struct {
		Track       types.Child `json:"track"`
		ServerNowMs int64       `json:"serverNowMs"`
	}
	reqCtx, cancel := context.WithTimeout(ctx, federatedRequestTimeout)
	defer cancel()
	if err := m.doJSONRequestWithToken(reqCtx, http.MethodGet, reqURL, token, nil, &resp); err != nil {
		return nil, err
	}

	origCoverArt := strings.TrimSpace(resp.Track.CoverArt)
	child := resp.Track
	child.ID = formatFederatedTrackID(fs.localSessionID, remoteTrackID)
	if origCoverArt != "" {
		child.CoverArt = formatFederatedTrackID(fs.localSessionID, remoteTrackID)
	}

	fs.mu.Lock()
	stored := child
	if fs.tracks == nil {
		fs.tracks = make(map[string]*types.Child)
	}
	fs.tracks[remoteTrackID] = &stored
	pruneFederatedStringMapLocked(fs.tracks, federatedMaxMetaEntries, fs.queue)
	if origCoverArt != "" {
		if fs.remoteCoverIDs == nil {
			fs.remoteCoverIDs = make(map[string]string)
		}
		fs.remoteCoverIDs[remoteTrackID] = origCoverArt
		pruneFederatedStringMapLocked(fs.remoteCoverIDs, federatedMaxMetaEntries, fs.queue)
	}
	fs.mu.Unlock()

	return &child, nil
}

func clampFederatedCoverSize(size int) int {
	if size <= 0 {
		return 0
	}
	if size < federatedMinCoverSize {
		return federatedMinCoverSize
	}
	if size > maxCoverSize {
		return maxCoverSize
	}
	return size
}

func (m *FederatedSessionManager) ensureCoverArtForSession(ctx context.Context, fs *federatedSession, remoteTrackID string, size int) ([]byte, string, error) {
	size = clampFederatedCoverSize(size)

	fs.mu.Lock()
	if fs.closed {
		fs.mu.Unlock()
		return nil, "", errSessionNotFound
	}
	coverID := fs.remoteCoverIDs[remoteTrackID]
	if coverID == "" {
		coverID = remoteTrackID
	}
	cacheKey := fmt.Sprintf("%s:%d", coverID, size)
	var cachedPath, cachedCT string
	if cc, ok := fs.covers[cacheKey]; ok {
		cc.lastAccess = time.Now()
		cachedPath = cc.path
		cachedCT = cc.contentType
	}
	fs.mu.Unlock()

	if cachedPath != "" {
		if data, err := os.ReadFile(cachedPath); err == nil && len(data) > 0 {
			return data, cachedCT, nil
		}
		fs.mu.Lock()
		if cur, ok := fs.covers[cacheKey]; ok && cur.path == cachedPath {
			delete(fs.covers, cacheKey)
		}
		fs.mu.Unlock()
	}

	fs.mu.Lock()
	if fs.closed {
		fs.mu.Unlock()
		return nil, "", errSessionNotFound
	}
	if cc, ok := fs.covers[cacheKey]; ok {
		p, ct := cc.path, cc.contentType
		fs.mu.Unlock()
		if data, err := os.ReadFile(p); err == nil && len(data) > 0 {
			return data, ct, nil
		}
		fs.mu.Lock()
		if fs.closed {
			fs.mu.Unlock()
			return nil, "", errSessionNotFound
		}
	}
	if fs.coverInflight == nil {
		fs.coverInflight = make(map[string]*inflightCoverFetch)
	}
	if inf, ok := fs.coverInflight[cacheKey]; ok {
		fs.mu.Unlock()
		select {
		case <-inf.done:
			if inf.err != nil {
				return nil, "", inf.err
			}
			return inf.data, inf.contentType, nil
		case <-ctx.Done():
			return nil, "", ctx.Err()
		}
	}

	var fullSizePath string
	if size > 0 {
		if fc, ok := fs.covers[fmt.Sprintf("%s:0", coverID)]; ok {
			fullSizePath = fc.path
		}
	}

	inf := &inflightCoverFetch{done: make(chan struct{})}
	fs.coverInflight[cacheKey] = inf
	fs.mu.Unlock()

	if !m.tryStartSessionTask(fs) {
		fs.mu.Lock()
		inf.err = errSessionNotFound
		delete(fs.coverInflight, cacheKey)
		close(inf.done)
		fs.mu.Unlock()
		return nil, "", errSessionNotFound
	}

	go func() {
		defer m.wg.Done()
		defer fs.prefetchWG.Done()

		var (
			data []byte
			ct   string
			err  error
		)
		if fullSizePath != "" {
			if fullData, rerr := os.ReadFile(fullSizePath); rerr == nil && len(fullData) > 0 {
				data = resizeCoverImage(fullData, size)
				ct = safeCoverContentType(data)
			}
		}
		if len(data) == 0 {
			data, ct, err = m.downloadCoverArt(fs.ctx, fs, remoteTrackID, size)
		}

		var savedPath string
		if err == nil && len(data) > 0 {
			if p, werr := writeFederatedCoverCache(fs.tempDir, cacheKey, data); werr == nil {
				savedPath = p
			} else {
				m.log.Debug("federation: cache cover art write failed", "sessionId", fs.localSessionID, "err", werr)
			}
		}

		fs.mu.Lock()
		inf.data = data
		inf.contentType = ct
		inf.err = err
		storedCover := false
		if err == nil && len(data) > 0 && savedPath != "" && !fs.closed {
			if fs.covers == nil {
				fs.covers = make(map[string]*cachedCover)
			}
			fs.covers[cacheKey] = &cachedCover{
				path:        savedPath,
				contentType: ct,
				size:        int64(len(data)),
				lastAccess:  time.Now(),
			}
			storedCover = true
		}
		delete(fs.coverInflight, cacheKey)
		close(inf.done)
		fs.mu.Unlock()

		if storedCover {
			m.evictCacheWithKeep(fs.localSessionID, "", cacheKey)
		}
	}()

	select {
	case <-inf.done:
		if inf.err != nil {
			return nil, "", inf.err
		}
		return inf.data, inf.contentType, nil
	case <-ctx.Done():
		return nil, "", ctx.Err()
	}
}

func writeFederatedCoverCache(tempDir, cacheKey string, data []byte) (string, error) {
	coversDir := filepath.Join(tempDir, "covers")
	if err := os.MkdirAll(coversDir, 0o755); err != nil {
		return "", err
	}
	tmpFile, err := os.CreateTemp(coversDir, "cover-*.part")
	if err != nil {
		return "", err
	}
	tmpPath := tmpFile.Name()
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = os.Remove(tmpPath)
		}
	}()
	if _, err := tmpFile.Write(data); err != nil {
		_ = tmpFile.Close()
		return "", err
	}
	if err := tmpFile.Close(); err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(cacheKey))
	finalPath := filepath.Join(coversDir, hex.EncodeToString(sum[:])+".img")
	if err := os.Rename(tmpPath, finalPath); err != nil {
		return "", err
	}
	cleanupTmp = false
	return finalPath, nil
}

func (m *FederatedSessionManager) downloadCoverArt(ctx context.Context, fs *federatedSession, remoteTrackID string, size int) ([]byte, string, error) {
	extra := url.Values{}
	if size > 0 {
		extra.Set("size", strconv.Itoa(size))
	}
	reqURL, token, err := fs.resolveRemoteEndpoint(remoteTrackID, "coverArt", extra)
	if err != nil {
		return nil, "", err
	}

	reqCtx, cancel := context.WithTimeout(ctx, federatedRequestTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, reqURL, nil)
	if err != nil {
		return nil, "", err
	}
	if token != "" {
		req.Header.Set("X-Onzoku-Session-Token", token)
	}

	resp, err := m.getHTTPClient().Do(req)
	if err != nil {
		return nil, "", err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return nil, "", mapHTTPStatusToSessionError(resp.StatusCode, "remote cover art")
	}
	if resp.ContentLength > federatedMaxCoverBytes {
		return nil, "", fmt.Errorf("remote cover art exceeds maximum allowed size (%d > %d bytes)", resp.ContentLength, federatedMaxCoverBytes)
	}

	data, err := io.ReadAll(io.LimitReader(resp.Body, federatedMaxCoverBytes+1))
	if err != nil {
		return nil, "", err
	}
	if int64(len(data)) > federatedMaxCoverBytes {
		return nil, "", fmt.Errorf("remote cover art exceeds maximum allowed size (%d bytes)", federatedMaxCoverBytes)
	}
	if len(data) == 0 {
		return nil, "", errSessionNotFound
	}
	return data, safeCoverContentType(data), nil
}

func (m *FederatedSessionManager) fetchTrackLyrics(ctx context.Context, fs *federatedSession, remoteTrackID string, enhanced bool) ([]types.StructuredLyrics, error) {
	cacheKey := federatedLyricsKey{trackID: remoteTrackID, enhanced: enhanced}
	fs.mu.Lock()
	if fs.closed {
		fs.mu.Unlock()
		return nil, errSessionNotFound
	}
	if cached, ok := fs.lyrics[cacheKey]; ok {
		cp := make([]types.StructuredLyrics, len(cached))
		copy(cp, cached)
		fs.mu.Unlock()
		return cp, nil
	}
	if fs.lyricsInflight == nil {
		fs.lyricsInflight = make(map[federatedLyricsKey]*inflightLyricsFetch)
	}
	if inf, ok := fs.lyricsInflight[cacheKey]; ok {
		fs.mu.Unlock()
		select {
		case <-inf.done:
			if inf.err != nil {
				return nil, inf.err
			}
			cp := make([]types.StructuredLyrics, len(inf.lyrics))
			copy(cp, inf.lyrics)
			return cp, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	inf := &inflightLyricsFetch{done: make(chan struct{})}
	fs.lyricsInflight[cacheKey] = inf
	fs.mu.Unlock()

	if !m.tryStartSessionTask(fs) {
		fs.mu.Lock()
		inf.err = errSessionNotFound
		delete(fs.lyricsInflight, cacheKey)
		close(inf.done)
		fs.mu.Unlock()
		return nil, errSessionNotFound
	}

	go func() {
		defer m.wg.Done()
		defer fs.prefetchWG.Done()

		extra := url.Values{}
		if enhanced {
			extra.Set("enhanced", "true")
		}
		reqURL, token, err := fs.resolveRemoteEndpoint(remoteTrackID, "lyrics", extra)

		var resp struct {
			StructuredLyrics []types.StructuredLyrics `json:"structuredLyrics"`
			ServerNowMs      int64                    `json:"serverNowMs"`
		}
		if err == nil {
			reqCtx, cancel := context.WithTimeout(fs.ctx, federatedRequestTimeout)
			err = m.doJSONRequestWithToken(reqCtx, http.MethodGet, reqURL, token, nil, &resp)
			cancel()
		}

		fs.mu.Lock()
		inf.err = err
		if err == nil {
			if resp.StructuredLyrics == nil {
				resp.StructuredLyrics = []types.StructuredLyrics{}
			}
			inf.lyrics = resp.StructuredLyrics
			if !fs.closed {
				if fs.lyrics == nil {
					fs.lyrics = make(map[federatedLyricsKey][]types.StructuredLyrics)
				}
				fs.lyrics[cacheKey] = resp.StructuredLyrics
				pruneFederatedLyricsMapLocked(fs.lyrics, federatedMaxMetaEntries, fs.queue)
			}
		}
		delete(fs.lyricsInflight, cacheKey)
		close(inf.done)
		fs.mu.Unlock()
	}()

	select {
	case <-inf.done:
		if inf.err != nil {
			return nil, inf.err
		}
		cp := make([]types.StructuredLyrics, len(inf.lyrics))
		copy(cp, inf.lyrics)
		return cp, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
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
	dlCtx, cancel := context.WithTimeout(ctx, federatedTrackDownloadTimeout)
	defer cancel()

	// Best-effort fetch metadata first so we know the file suffix for Content-Type/transcoding.
	var metaSuffix string
	if meta, err := m.fetchTrackMetadata(dlCtx, fs, remoteTrackID); err == nil && meta != nil {
		metaSuffix = sanitizeSuffix(meta.Suffix)
	}

	reqURL, token, err := fs.resolveRemoteEndpoint(remoteTrackID, "stream", nil)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(dlCtx, http.MethodGet, reqURL, nil)
	if err != nil {
		return nil, err
	}
	if token != "" {
		req.Header.Set("X-Onzoku-Session-Token", token)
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
	isCover       bool
	remoteTrackID string
	coverKey      string
	path          string
	size          int64
	alreadyPlayed bool
	inLookahead   bool
	lastAccess    time.Time
}

func (m *FederatedSessionManager) evictCacheIfNeeded(keepSessionID, keepTrackID string) {
	m.evictCacheWithKeep(keepSessionID, keepTrackID, "")
}

func (m *FederatedSessionManager) evictCacheWithKeep(keepSessionID, keepTrackID, keepCoverKey string) {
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
			if fs.localSessionID == keepSessionID && keepTrackID != "" && tid == keepTrackID {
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
		for ck, cc := range fs.covers {
			total += cc.size
			if fs.localSessionID == keepSessionID && keepCoverKey != "" && ck == keepCoverKey {
				continue
			}
			candidates = append(candidates, evictionCandidate{
				fs:            fs,
				isCover:       true,
				coverKey:      ck,
				path:          cc.path,
				size:          cc.size,
				alreadyPlayed: true,
				inLookahead:   false,
				lastAccess:    cc.lastAccess,
			})
		}
		fs.mu.Unlock()
	}

	if total <= maxCacheBytes {
		return
	}

	// Evict already-played tracks and cached covers first, then non-lookahead tracks, then oldest lastAccess.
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
		if c.isCover {
			if cur, ok := c.fs.covers[c.coverKey]; ok && cur.path == c.path {
				delete(c.fs.covers, c.coverKey)
				_ = os.Remove(c.path)
				total -= c.size
			}
		} else {
			if cur, ok := c.fs.files[c.remoteTrackID]; ok && cur.path == c.path {
				delete(c.fs.files, c.remoteTrackID)
				_ = os.Remove(c.path)
				total -= c.size
			}
		}
		c.fs.mu.Unlock()
	}
}

func (m *FederatedSessionManager) doJSONRequest(ctx context.Context, method, targetURL string, body any, out any) error {
	return m.doJSONRequestWithToken(ctx, method, targetURL, "", body, out)
}

func (m *FederatedSessionManager) doJSONRequestWithToken(ctx context.Context, method, targetURL, token string, body any, out any) error {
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
	if token != "" {
		req.Header.Set("X-Onzoku-Session-Token", token)
	}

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
