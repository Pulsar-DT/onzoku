package server

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pulsar-dt/onzoku/internal/db"
	"github.com/pulsar-dt/onzoku/internal/subsonic"
	"github.com/pulsar-dt/onzoku/internal/types"
)

type cachedAPIKeyAuth struct {
	keyID     string
	scopes    []string
	user      *db.UserModel
	expiresAt *time.Time
}

type cachedUserLibs struct {
	gen uint64
	ids []int
}

func (s *Server) evictAuthKey(keyHash string) {
	if s.cache == nil || keyHash == "" {
		return
	}
	s.cache.Auth.Delete("auth:key:" + keyHash)
}

func (s *Server) clearAuthCache() {
	if s.cache == nil {
		return
	}
	s.cache.ClearAuth()
}

func (s *Server) getUserLibraryAccessCached(ctx context.Context, userID string) ([]int, error) {
	gen := s.store.Users.LibAccessGen()
	libsKey := "auth:libs:" + userID
	if s.cache != nil {
		if val, ok := s.cache.Auth.Get(libsKey); ok {
			if entry, ok := val.(*cachedUserLibs); ok && entry != nil && entry.gen == gen {
				out := make([]int, len(entry.ids))
				copy(out, entry.ids)
				return out, nil
			}
		}
	}
	folderIDs, err := s.store.Users.GetUserLibraryAccess(ctx, userID)
	if err != nil {
		return nil, err
	}
	if s.cache != nil {
		cached := make([]int, len(folderIDs))
		copy(cached, folderIDs)
		s.cache.Auth.Set(libsKey, &cachedUserLibs{gen: gen, ids: cached})
	}
	return folderIDs, nil
}

const lastLoginDebounce = 60 * time.Second

type lastLoginKey struct {
	srv    *Server
	userID string
}

var (
	lastLoginMu    sync.Mutex
	lastLoginTimes = make(map[lastLoginKey]time.Time)

	authFailLimit  = 30
	authFailWindow = 60 * time.Second
)

const (
	authRateLimiterMaxEntries      = 16384
	authRateLimiterCleanupInterval = 5 * time.Second
)

type authFailKey struct {
	srv *Server
	ip  string
}

type authFailEntry struct {
	failures    int
	windowStart time.Time
}

type authRateLimiter struct {
	mu          sync.Mutex
	entries     map[authFailKey]authFailEntry
	lastCleanup time.Time
	maxEntries  int
}

var authLimiter = &authRateLimiter{
	entries:    make(map[authFailKey]authFailEntry),
	maxEntries: authRateLimiterMaxEntries,
}

func (s *Server) trustedProxyPrefixes() []netip.Prefix {
	if s == nil {
		return nil
	}
	if len(s.trustedProxies) > 0 {
		return s.trustedProxies
	}
	if s.config != nil && len(s.config.TrustedProxies) > 0 {
		if parsed, err := s.config.ParseTrustedProxies(); err == nil {
			return parsed
		}
	}
	return nil
}

func (s *Server) authClientIP(r *http.Request) string {
	return clientIPFromRequest(r, s.trustedProxyPrefixes())
}

func (s *Server) isTrustedProxyRequest(r *http.Request) bool {
	if r == nil || r.RemoteAddr == "" {
		return false
	}
	trusted := s.trustedProxyPrefixes()
	if len(trusted) == 0 {
		return false
	}
	remoteHost := r.RemoteAddr
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		remoteHost = host
	}
	remoteAddr, err := netip.ParseAddr(strings.TrimSpace(remoteHost))
	if err != nil {
		return false
	}
	return isTrustedProxyAddr(remoteAddr.Unmap(), trusted)
}

func (s *Server) requestIsHTTPS(r *http.Request) bool {
	if r == nil {
		return false
	}
	if r.TLS != nil {
		return true
	}
	if !s.isTrustedProxyRequest(r) {
		return false
	}
	proto := strings.TrimSpace(strings.Split(r.Header.Get("X-Forwarded-Proto"), ",")[0])
	return strings.EqualFold(proto, "https")
}

func (s *Server) applyCORSOrigin(w http.ResponseWriter, r *http.Request) {
	if w == nil {
		return
	}
	h := w.Header()
	var allowed []string
	if s != nil && s.config != nil {
		allowed = s.config.CORSAllowedOrigins
	}
	if len(allowed) == 0 {
		h.Set("Access-Control-Allow-Origin", "*")
		return
	}
	for _, entry := range allowed {
		if strings.TrimSpace(entry) == "*" {
			h.Set("Access-Control-Allow-Origin", "*")
			return
		}
	}
	// Restrictive allow-list configured: responses vary by Origin.
	hasVaryOrigin := false
	for _, v := range h.Values("Vary") {
		for _, part := range strings.Split(v, ",") {
			if strings.EqualFold(strings.TrimSpace(part), "Origin") {
				hasVaryOrigin = true
				break
			}
		}
	}
	if !hasVaryOrigin {
		h.Add("Vary", "Origin")
	}
	if r == nil {
		return
	}
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" {
		return
	}
	normOrigin := strings.TrimRight(origin, "/")
	for _, entry := range allowed {
		trimmed := strings.TrimRight(strings.TrimSpace(entry), "/")
		if trimmed != "" && strings.EqualFold(trimmed, normOrigin) {
			h.Set("Access-Control-Allow-Origin", origin)
			h.Set("Access-Control-Allow-Credentials", "true")
			return
		}
	}
}

func clientIPFromRequest(r *http.Request, trusted []netip.Prefix) string {
	if r == nil || r.RemoteAddr == "" {
		return ""
	}
	remoteHost := r.RemoteAddr
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		remoteHost = host
	}
	remoteAddr, err := netip.ParseAddr(strings.TrimSpace(remoteHost))
	if err != nil {
		return remoteHost
	}
	remoteAddr = remoteAddr.Unmap()
	if len(trusted) == 0 || !isTrustedProxyAddr(remoteAddr, trusted) {
		return remoteAddr.String()
	}

	if xffVals := r.Header.Values("X-Forwarded-For"); len(xffVals) > 0 {
		var hops []string
		for _, val := range xffVals {
			for _, part := range strings.Split(val, ",") {
				if trimmed := strings.TrimSpace(part); trimmed != "" {
					hops = append(hops, trimmed)
				}
			}
		}
		var fallbackTrusted netip.Addr
		validWalk := len(hops) > 0
		for i := len(hops) - 1; i >= 0; i-- {
			hopAddr, err := netip.ParseAddr(hops[i])
			if err != nil {
				validWalk = false
				break
			}
			hopAddr = hopAddr.Unmap()
			if !isTrustedProxyAddr(hopAddr, trusted) {
				return hopAddr.String()
			}
			fallbackTrusted = hopAddr
		}
		if validWalk && fallbackTrusted.IsValid() {
			return fallbackTrusted.String()
		}
	}

	if realIP := strings.TrimSpace(r.Header.Get("X-Real-IP")); realIP != "" {
		if realAddr, err := netip.ParseAddr(realIP); err == nil {
			return realAddr.Unmap().String()
		}
	}

	return remoteAddr.String()
}

func isTrustedProxyAddr(addr netip.Addr, trusted []netip.Prefix) bool {
	if !addr.IsValid() {
		return false
	}
	addr = addr.Unmap()
	for _, p := range trusted {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}

func (l *authRateLimiter) allow(key authFailKey, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if authFailLimit <= 0 {
		return true
	}
	e, ok := l.entries[key]
	if !ok {
		return true
	}
	if now.Sub(e.windowStart) >= authFailWindow {
		delete(l.entries, key)
		return true
	}
	return e.failures < authFailLimit
}

func (l *authRateLimiter) cleanupExpiredLocked(now time.Time) {
	for k, e := range l.entries {
		if now.Sub(e.windowStart) >= authFailWindow {
			delete(l.entries, k)
		}
	}
	l.lastCleanup = now
}

func (l *authRateLimiter) evictSomeLocked() {
	const targetEvict = 64
	evicted := 0
	for k := range l.entries {
		delete(l.entries, k)
		evicted++
		if evicted >= targetEvict {
			return
		}
	}
}

func (l *authRateLimiter) recordFailure(key authFailKey, now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.entries) > 1024 && (l.lastCleanup.IsZero() || now.Sub(l.lastCleanup) >= authRateLimiterCleanupInterval) {
		l.cleanupExpiredLocked(now)
	}
	e, ok := l.entries[key]
	if !ok || now.Sub(e.windowStart) >= authFailWindow {
		limit := l.maxEntries
		if limit <= 0 {
			limit = authRateLimiterMaxEntries
		}
		if !ok && len(l.entries) >= limit {
			if l.lastCleanup.IsZero() || now.Sub(l.lastCleanup) >= authRateLimiterCleanupInterval {
				l.cleanupExpiredLocked(now)
			}
			if len(l.entries) >= limit {
				l.evictSomeLocked()
			}
		}
		l.entries[key] = authFailEntry{failures: 1, windowStart: now}
		return
	}
	e.failures++
	l.entries[key] = e
}

func (s *Server) respondTooManyRequests(w http.ResponseWriter, r *http.Request) {
	retryAfter := int(authFailWindow.Seconds())
	if retryAfter < 1 {
		retryAfter = 1
	}
	w.Header().Set("Retry-After", strconv.Itoa(retryAfter))
	s.applyCORSOrigin(w, r)

	subResp := *subsonic.NewResponse(subsonic.NewError(subsonic.ErrUnauthorized))
	errResp := types.Response{
		SubsonicResponse: subResp,
	}
	params := subsonic.ParamsFromContext(r.Context())
	format := "xml"
	if params != nil && params.Format != "" {
		format = params.Format
	} else if f := r.URL.Query().Get("f"); f == "json" || f == "jsonp" {
		format = f
	}
	switch format {
	case "json":
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusTooManyRequests)
		_ = json.NewEncoder(w).Encode(&errResp)
	case "jsonp":
		callback := r.Form.Get("callback")
		if callback == "" {
			callback = r.URL.Query().Get("callback")
		}
		if callback == "" {
			callback = "callback"
		}
		if !validJSONPCallback.MatchString(callback) {
			badResp := types.Response{
				SubsonicResponse: *subsonic.NewResponse(&types.Error{
					Code:    subsonic.ErrGeneric,
					Message: "Invalid callback parameter",
					HelpURL: subsonic.HelpURL,
				}),
			}
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(&badResp)
			return
		}
		w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
		w.WriteHeader(http.StatusTooManyRequests)
		jsonBytes, _ := json.Marshal(errResp)
		_, _ = fmt.Fprintf(w, "%s(%s);", callback, jsonBytes)
	default:
		w.Header().Set("Content-Type", "text/xml; charset=utf-8")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(xml.Header))
		_ = xml.NewEncoder(w).EncodeElement(&subResp, xml.StartElement{Name: xml.Name{Local: "subsonic-response"}})
	}
}

func (s *Server) maybeUpdateLastLogin(userID string) {
	if s.bgCtx != nil && s.bgCtx.Err() != nil {
		return
	}
	now := time.Now()
	key := lastLoginKey{srv: s, userID: userID}

	lastLoginMu.Lock()
	if prev, ok := lastLoginTimes[key]; ok && now.Sub(prev) < lastLoginDebounce {
		lastLoginMu.Unlock()
		return
	}
	if len(lastLoginTimes) > 256 {
		for k, ts := range lastLoginTimes {
			if now.Sub(ts) >= lastLoginDebounce {
				delete(lastLoginTimes, k)
			}
		}
	}
	lastLoginTimes[key] = now
	lastLoginMu.Unlock()

	if s.bgCtx != nil && s.bgCtx.Err() != nil {
		return
	}
	parentCtx := s.bgCtx
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	s.bgWG.Add(1)
	go func(uid string) {
		defer s.bgWG.Done()
		bgCtx, cancel := context.WithTimeout(parentCtx, 2*time.Second)
		defer cancel()
		_ = s.store.Users.UpdateUserLastLogin(bgCtx, uid)
	}(userID)
}

func (s *Server) authenticateProxyUser(ctx context.Context, r *http.Request) (*db.UserModel, *types.Error) {
	if s.config == nil || !s.config.ProxyAuthEnabled || !s.isTrustedProxyRequest(r) {
		return nil, subsonic.NewError(subsonic.ErrMissingParameter)
	}
	if strings.TrimSpace(r.Header.Get("Authorization")) != "" {
		return nil, subsonic.NewError(subsonic.ErrMissingParameter)
	}
	headerName := strings.TrimSpace(s.config.ProxyAuthHeader)
	if headerName == "" {
		headerName = "Remote-User"
	}
	username := strings.TrimSpace(r.Header.Get(headerName))
	if username == "" {
		return nil, subsonic.NewError(subsonic.ErrMissingParameter)
	}
	if !isValidUsername(username) {
		return nil, subsonic.NewError(subsonic.ErrWrongCredentials)
	}

	cacheKey := "auth:user:" + username
	if s.cache != nil {
		if val, ok := s.cache.Auth.Get(cacheKey); ok {
			if u, ok := val.(*db.UserModel); ok && u != nil {
				return u, nil
			}
		}
	}

	user, dbErr := s.store.Users.GetUserByUsername(ctx, username)
	if dbErr != nil {
		s.log.Warn("proxy auth: lookup user", "username", username, "err", dbErr)
		return nil, subsonic.NewError(subsonic.ErrGeneric)
	}
	if user != nil {
		if s.cache != nil {
			s.cache.Auth.Set(cacheKey, user)
		}
		return user, nil
	}

	if !s.config.ProxyAuthAutoCreate {
		return nil, subsonic.NewError(subsonic.ErrWrongCredentials)
	}

	var rnd [32]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		s.log.Warn("proxy auth: generate random password", "err", err)
		return nil, subsonic.NewError(subsonic.ErrGeneric)
	}
	encPass, err := subsonic.EncryptPassword(hex.EncodeToString(rnd[:]))
	if err != nil {
		s.log.Warn("proxy auth: encrypt random password", "err", err)
		return nil, subsonic.NewError(subsonic.ErrGeneric)
	}

	libs, libsErr := s.store.Core.GetAllLibraries(ctx)
	existing, usersErr := s.store.Users.GetAllUsers(ctx)

	now := time.Now()
	newUser := &db.UserModel{
		ID:           subsonic.GenerateID(),
		UserName:     username,
		Name:         username,
		Password:     encPass,
		RoleAdmin:    false,
		RoleSettings: true,
		RoleStream:   true,
		RoleDownload: true,
		RolePlaylist: true,
		RoleComment:  true,
		RoleShare:    true,
		CreatedAt:    now,
		UpdatedAt:    now,
	}
	if err := s.store.Users.CreateUser(ctx, newUser); err != nil {
		// Handle concurrent first-request auto-create race cleanly.
		if raced, rerr := s.store.Users.GetUserByUsername(ctx, username); rerr == nil && raced != nil {
			if s.cache != nil {
				s.cache.Auth.Set(cacheKey, raced)
			}
			return raced, nil
		}
		s.log.Warn("proxy auth: auto-create user", "username", username, "err", err)
		return nil, subsonic.NewError(subsonic.ErrGeneric)
	}

	if libsErr == nil && usersErr == nil {
		for _, l := range libs {
			if l.UserID != "" {
				n, err := s.store.Users.CountLibraryAccess(ctx, l.ID)
				if err != nil || n != len(existing) {
					continue
				}
			}
			if err := s.store.Users.GrantLibraryAccess(ctx, newUser.ID, l.ID); err != nil {
				s.log.Warn("proxy auth: grant library", "user", newUser.ID, "lib", l.ID, "err", err)
			}
		}
	}
	if s.cache != nil {
		s.cache.Auth.Set(cacheKey, newUser)
	}
	s.log.Info("proxy auth: auto-created user", "username", username)
	return newUser, nil
}

func (s *Server) respondForbiddenCSRF(w http.ResponseWriter, r *http.Request) {
	s.applyCORSOrigin(w, r)

	subResp := *subsonic.NewResponse(&types.Error{
		Code:    subsonic.ErrForbidden,
		Message: "Cross-site state-changing request forbidden",
		HelpURL: subsonic.HelpURL,
	})
	errResp := types.Response{
		SubsonicResponse: subResp,
	}
	params := subsonic.ParamsFromContext(r.Context())
	format := "xml"
	if params != nil && params.Format != "" {
		format = params.Format
	} else if f := r.URL.Query().Get("f"); f == "json" || f == "jsonp" {
		format = f
	}
	switch format {
	case "json":
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusForbidden)
		_ = json.NewEncoder(w).Encode(&errResp)
	case "jsonp":
		callback := r.Form.Get("callback")
		if callback == "" {
			callback = r.URL.Query().Get("callback")
		}
		if callback == "" {
			callback = "callback"
		}
		if !validJSONPCallback.MatchString(callback) {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(http.StatusForbidden)
			_ = json.NewEncoder(w).Encode(&errResp)
			return
		}
		w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
		w.WriteHeader(http.StatusForbidden)
		jsonBytes, _ := json.Marshal(errResp)
		_, _ = fmt.Fprintf(w, "%s(%s);", callback, jsonBytes)
	default:
		w.Header().Set("Content-Type", "text/xml; charset=utf-8")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(xml.Header))
		_ = xml.NewEncoder(w).EncodeElement(&subResp, xml.StartElement{Name: xml.Name{Local: "subsonic-response"}})
	}
}

func isMutatingActionParam(action string) bool {
	switch strings.ToLower(strings.TrimSpace(action)) {
	case "create", "update", "delete", "test", "revoke", "add", "remove",
		"trigger", "force", "pause", "forcerescan", "share", "unshare",
		"start", "stop", "skip", "set", "clear", "shuffle", "setgain",
		"enable", "disable", "reset", "save", "import", "apply", "attach",
		"install", "uninstall", "analyze", "approve", "cancel", "link",
		"unlink", "sync", "refetch":
		return true
	}
	return false
}

func isStateChangingRequest(r *http.Request) bool {
	if r == nil {
		return false
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead && r.Method != http.MethodOptions {
		return true
	}
	action := r.URL.Query().Get("action")
	if action == "" && r.Form != nil {
		action = r.Form.Get("action")
	}
	if isMutatingActionParam(action) {
		return true
	}
	p := strings.ToLower(strings.TrimSuffix(r.URL.Path, ".view"))
	switch {
	case strings.HasPrefix(p, "/rest/create"),
		strings.HasPrefix(p, "/rest/update"),
		strings.HasPrefix(p, "/rest/delete"),
		strings.HasPrefix(p, "/rest/onzokuset"),
		strings.HasPrefix(p, "/rest/onzokudelete"):
		return true
	}
	switch p {
	case "/rest/star", "/rest/unstar", "/rest/setrating", "/rest/scrobble",
		"/rest/reportplayback", "/rest/saveplayqueue", "/rest/saveplayqueuebyindex",
		"/rest/startscan", "/rest/changepassword", "/rest/addchatmessage",
		"/rest/refreshpodcasts", "/rest/downloadpodcastepisode",
		"/rest/setlyricproviders", "/rest/upload",
		"/rest/onzokuwebhooktest", "/rest/onzokuimportscrobbles",
		"/rest/onzokuadminbackup", "/rest/onzokutranscodeclear",
		"/rest/onzoku/transcodeclear", "/rest/onzokulyricsprefetch",
		"/rest/onzokuexplicittagger", "/rest/onzoku/explicit/tagger":
		return true
	}
	for _, suffix := range []string{
		"/save", "/refetch", "/install", "/uninstall", "/apply", "/skip",
		"/delete", "/reidentify", "/attach", "/enqueue-library", "/analyze",
		"/stop", "/create", "/join", "/leave", "/command", "/link", "/unlink",
		"/sync", "/approve", "/invite", "/reset-link", "/qr/start", "/qr/cancel",
		"/import.m3u8",
	} {
		if strings.HasSuffix(p, suffix) {
			return true
		}
	}
	return false
}

func (s *Server) requestEffectiveHost(r *http.Request) string {
	if s.isTrustedProxyRequest(r) {
		if xfh := strings.TrimSpace(strings.Split(r.Header.Get("X-Forwarded-Host"), ",")[0]); xfh != "" {
			return xfh
		}
	}
	return strings.TrimSpace(r.Host)
}

func (s *Server) isCrossSiteProxyRequest(r *http.Request) bool {
	if r == nil {
		return false
	}
	if sfs := strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site"))); sfs != "" {
		switch sfs {
		case "same-origin", "same-site", "none":
		default:
			return true
		}
	}
	effectiveHost := s.requestEffectiveHost(r)
	if origin := strings.TrimSpace(r.Header.Get("Origin")); origin != "" {
		if strings.EqualFold(origin, "null") {
			return true
		}
		u, err := url.Parse(origin)
		if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
			return true
		}
		if effectiveHost == "" || !strings.EqualFold(u.Host, effectiveHost) {
			return true
		}
		if s.requestIsHTTPS(r) && !strings.EqualFold(u.Scheme, "https") {
			return true
		}
		return false
	}
	if referer := strings.TrimSpace(r.Header.Get("Referer")); referer != "" {
		u, err := url.Parse(referer)
		if err != nil || u.Host == "" {
			return true
		}
		if effectiveHost == "" || !strings.EqualFold(u.Host, effectiveHost) {
			return true
		}
	}
	return false
}

func (s *Server) authenticated(requiredRole subsonic.Permission, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()

		failKey := authFailKey{srv: s, ip: s.authClientIP(r)}
		if !authLimiter.allow(failKey, time.Now()) {
			s.respondTooManyRequests(w, r)
			return
		}

		isUploadPath := r.URL.Path == "/rest/upload" || r.URL.Path == "/rest/upload.view"
		isMultipartUpload := isUploadPath && strings.HasPrefix(strings.ToLower(r.Header.Get("Content-Type")), "multipart/form-data")

		if !isMultipartUpload && r.Body != nil {
			maxBody := int64(1 << 20)
			switch r.URL.Path {
			case "/rest/onzokuSetCoverArt", "/rest/onzokuSetCoverArt.view", "/api/coverArt":
				maxBody = 12 << 20
			case "/rest/onzokuSetAvatar", "/rest/onzokuSetAvatar.view", "/api/avatar":
				maxBody = 7 << 20
			}
			r.Body = http.MaxBytesReader(w, r.Body, maxBody)
		}

		allowProxyAuth := s.config != nil && s.config.ProxyAuthEnabled && s.isTrustedProxyRequest(r)
		bearerToken, hasBearerAuth := extractBearerToken(r)
		sessionCookieVal := ""
		if c, cerr := r.Cookie(sessionCookieName); cerr == nil && strings.TrimSpace(c.Value) != "" {
			sessionCookieVal = strings.TrimSpace(c.Value)
		}
		hasSessionCookie := sessionCookieVal != ""

		params, err := subsonic.ParseParamsWithOptions(r, allowProxyAuth || hasBearerAuth || hasSessionCookie)
		if err != nil {
			if isUploadPath {
				authLimiter.recordFailure(failKey, time.Now())
			}
			s.respond(w, r, subsonic.NewResponse(err))
			return
		}
		defer func() {
			if r.MultipartForm != nil {
				_ = r.MultipartForm.RemoveAll()
			}
		}()
		ctx = subsonic.NewContext(ctx, nil, params)
		r = r.WithContext(ctx)

		if hasBearerAuth {
			if params.Username != "" {
				s.respondError(w, r, subsonic.NewError(subsonic.ErrConflictingAuth))
				return
			}
			if params.ApiKey != "" && params.ApiKey != bearerToken {
				s.respondError(w, r, subsonic.NewError(subsonic.ErrConflictingAuth))
				return
			}
			if params.ApiKey == "" {
				params.ApiKey = bearerToken
			}
		}

		var user *db.UserModel
		var apiKeyID string
		var apiKeyScopes []string
		proxyAuthenticated := false
		cookieAuthenticated := false

		if params.ApiKey != "" {
			hashed := subsonic.HashAPIKey(params.ApiKey)
			cacheKey := "auth:key:" + hashed

			if val, ok := s.cache.Auth.Get(cacheKey); ok {
				if entry, ok := val.(*cachedAPIKeyAuth); ok && entry != nil && entry.user != nil {
					if entry.expiresAt != nil && time.Now().After(*entry.expiresAt) {
						s.cache.Auth.Delete(cacheKey)
						authLimiter.recordFailure(failKey, time.Now())
						s.respondError(w, r, subsonic.NewError(subsonic.ErrInvalidApiKey))
						return
					}
					user = entry.user
					apiKeyID = entry.keyID
					apiKeyScopes = entry.scopes
				}
			}

			if user == nil {
				apiKey, dbErr := s.store.Users.GetAPIKeyByHash(ctx, hashed)
				if dbErr != nil || apiKey == nil {
					authLimiter.recordFailure(failKey, time.Now())
					s.respondError(w, r, subsonic.NewError(subsonic.ErrInvalidApiKey))
					return
				}
				if apiKey.ExpiresAt.Valid && time.Now().After(apiKey.ExpiresAt.Time) {
					authLimiter.recordFailure(failKey, time.Now())
					s.respondError(w, r, subsonic.NewError(subsonic.ErrInvalidApiKey))
					return
				}
				u, dbErr := s.store.Users.GetUser(ctx, apiKey.UserID)
				if dbErr != nil || u == nil {
					authLimiter.recordFailure(failKey, time.Now())
					s.respondError(w, r, subsonic.NewError(subsonic.ErrUnauthorized))
					return
				}
				user = u
				apiKeyID = apiKey.ID
				apiKeyScopes = parseStoredAPIKeyScopes(apiKey.Scopes)
				entry := &cachedAPIKeyAuth{
					keyID:  apiKeyID,
					scopes: apiKeyScopes,
					user:   user,
				}
				if apiKey.ExpiresAt.Valid {
					exp := apiKey.ExpiresAt.Time
					entry.expiresAt = &exp
				}
				s.cache.Auth.Set(cacheKey, entry)
			}
		} else if params.Username == "" && hasSessionCookie {
			payload, verr := verifySessionCookie(sessionCookieVal, sessionCookieNow())
			if verr != nil {
				authLimiter.recordFailure(failKey, time.Now())
				s.respondError(w, r, subsonic.NewError(subsonic.ErrUnauthorized))
				return
			}
			cacheKey := "auth:uid:" + payload.UserID
			if s.cache != nil {
				if val, ok := s.cache.Auth.Get(cacheKey); ok {
					if u, ok := val.(*db.UserModel); ok && u != nil {
						user = u
					}
				}
			}
			if user == nil {
				u, dbErr := s.store.Users.GetUser(ctx, payload.UserID)
				if dbErr != nil || u == nil {
					authLimiter.recordFailure(failKey, time.Now())
					s.respondError(w, r, subsonic.NewError(subsonic.ErrUnauthorized))
					return
				}
				user = u
				if s.cache != nil {
					s.cache.Auth.Set(cacheKey, user)
				}
			}
			params.Username = user.UserName
			cookieAuthenticated = true
		} else if params.Username == "" {
			u, perr := s.authenticateProxyUser(ctx, r)
			if perr != nil {
				if isUploadPath || perr.Code != subsonic.ErrMissingParameter {
					authLimiter.recordFailure(failKey, time.Now())
				}
				s.respondError(w, r, perr)
				return
			}
			user = u
			params.Username = user.UserName
			proxyAuthenticated = true
		} else {
			cacheKey := "auth:user:" + params.Username

			if val, ok := s.cache.Auth.Get(cacheKey); ok {
				if u, ok := val.(*db.UserModel); ok && u != nil {
					user = u
				}
			}

			if user == nil {
				u, dbErr := s.store.Users.GetUserByUsername(ctx, params.Username)
				if dbErr != nil || u == nil {
					authLimiter.recordFailure(failKey, time.Now())
					s.respondError(w, r, subsonic.NewError(subsonic.ErrWrongCredentials))
					return
				}
				user = u
				s.cache.Auth.Set(cacheKey, user)
			}
		}

		if user == nil {
			authLimiter.recordFailure(failKey, time.Now())
			s.respondError(w, r, subsonic.NewError(subsonic.ErrUnauthorized))
			return
		}

		if params.ApiKey == "" && !proxyAuthenticated && !cookieAuthenticated && !subsonic.ValidateCredentials(user.Password, params) {
			authLimiter.recordFailure(failKey, time.Now())
			s.respondError(w, r, subsonic.NewError(subsonic.ErrWrongCredentials))
			return
		}

		if (proxyAuthenticated || cookieAuthenticated) && isStateChangingRequest(r) && s.isCrossSiteProxyRequest(r) {
			s.respondForbiddenCSRF(w, r)
			return
		}

		folderIDs, dbErr := s.getUserLibraryAccessCached(ctx, user.ID)
		if dbErr != nil {
			s.log.Warn("auth: get user library access", "user", user.ID, "err", dbErr)
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
		userAPI := user.ToAPI(folderIDs, true)

		if !subsonic.HasPermission(&userAPI, requiredRole) {
			code := subsonic.ErrUnauthorized
			if requiredRole == subsonic.PermAdmin {
				code = subsonic.ErrForbidden
			}
			s.respondError(w, r, subsonic.NewError(code))
			return
		}

		if params.ApiKey != "" {
			allowedScopes := requiredScopesForRequest(r, requiredRole)
			if !apiKeyHasAnyScope(apiKeyScopes, allowedScopes) {
				s.respondError(w, r, &types.Error{
					Code:    subsonic.ErrForbidden,
					Message: "API key lacks required scope",
					HelpURL: subsonic.HelpURL,
				})
				return
			}
			s.maybeUpdateAPIKeyLastUsed(apiKeyID, s.authClientIP(r))
		}

		if isMultipartUpload && r.Body != nil {
			uploadMB := 0
			if s.config != nil {
				uploadMB = s.config.UploadMaxUnpackedMB
				if uploadMB < s.config.UploadMaxMB {
					uploadMB = s.config.UploadMaxMB
				}
			}
			if uploadMB <= 0 {
				uploadMB = 100
			}
			r.Body = http.MaxBytesReader(w, r.Body, int64(uploadMB+2)<<20)
		}

		s.maybeUpdateLastLogin(user.ID)

		ctx = subsonic.NewContext(ctx, &userAPI, params)
		next(w, r.WithContext(ctx))
	}
}

type statusWriter struct {
	http.ResponseWriter
	status int
}

const uiContentSecurityPolicy = "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; media-src 'self'; object-src 'none'; base-uri 'none'; frame-ancestors 'self'"

func (s *Server) cors(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		if p := r.URL.Path; p == "/share" || strings.HasPrefix(p, "/share/") {
			h.Set("X-Frame-Options", "SAMEORIGIN")
			h.Set("Referrer-Policy", "no-referrer")
		}
		s.applyCORSOrigin(w, r)
		h.Set("Access-Control-Allow-Methods", "GET, HEAD, POST, PUT, DELETE, OPTIONS")
		h.Set("Access-Control-Allow-Headers", "Authorization, Range, Content-Type, X-Onzoku-Session-Token, X-Request-Id, traceparent")
		h.Set("Access-Control-Expose-Headers", "Accept-Ranges, Content-Range, Content-Length, X-Request-Id")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (w *statusWriter) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

func (w *statusWriter) Flush() {
	if flusher, ok := w.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

type httpMetrics struct {
	requestsTotal    atomic.Int64
	requests2xx      atomic.Int64
	requests3xx      atomic.Int64
	requests4xx      atomic.Int64
	requests5xx      atomic.Int64
	panicsTotal      atomic.Int64
	durationNanosSum atomic.Int64
	bucket10ms       atomic.Int64
	bucket50ms       atomic.Int64
	bucket250ms      atomic.Int64
	bucket1s         atomic.Int64
	bucket5s         atomic.Int64
}

func (m *httpMetrics) record(status int, dur time.Duration) {
	m.requestsTotal.Add(1)
	switch {
	case status >= 200 && status < 300:
		m.requests2xx.Add(1)
	case status >= 300 && status < 400:
		m.requests3xx.Add(1)
	case status >= 400 && status < 500:
		m.requests4xx.Add(1)
	case status >= 500:
		m.requests5xx.Add(1)
	}
	if dur < 0 {
		dur = 0
	}
	m.durationNanosSum.Add(dur.Nanoseconds())
	switch {
	case dur <= 10*time.Millisecond:
		m.bucket10ms.Add(1)
		fallthrough
	case dur <= 50*time.Millisecond:
		m.bucket50ms.Add(1)
		fallthrough
	case dur <= 250*time.Millisecond:
		m.bucket250ms.Add(1)
		fallthrough
	case dur <= time.Second:
		m.bucket1s.Add(1)
		fallthrough
	case dur <= 5*time.Second:
		m.bucket5s.Add(1)
	}
}

func (s *Server) accessLog(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.observeRequestPublicBase(r)
		if p := r.URL.Path; strings.HasPrefix(p, "/assets/") || strings.HasPrefix(p, "/canvaskit/") {
			next.ServeHTTP(w, r)
			return
		}
		start := time.Now()
		rec := &statusWriter{ResponseWriter: w}
		next.ServeHTTP(rec, r)
		status := rec.status
		if status == 0 {
			status = http.StatusOK
		}
		dur := time.Since(start)
		s.httpMetrics.record(status, dur)
		s.log.Debug("request",
			"reqId", RequestIDFromContext(r.Context()),
			"method", r.Method,
			"path", accessLogPath(r.URL.Path),
			"query", accessLogQuery(r),
			"user", accessLogUser(r),
			"status", status,
			"ms", dur.Milliseconds(),
		)
	})
}

func accessLogPath(path string) string {
	if strings.HasPrefix(path, "/invite/") && len(path) > len("/invite/") {
		return "/invite/***"
	}
	if strings.HasPrefix(path, "/pair/") && len(path) > len("/pair/") {
		return "/pair/***"
	}
	return path
}

func isRedactedQueryParam(k string) bool {
	switch strings.ToLower(k) {
	case "p", "t", "s", "apikey", "apitoken", "password", "pass", "token", "secret", "auth", "key", "guesttoken", "polltoken", "code", "transcodeparams":
		return true
	}
	return false
}

func accessLogQuery(r *http.Request) string {
	q := r.URL.Query()
	if len(q) == 0 {
		return "-"
	}
	parts := make([]string, 0, len(q))
	for k, vs := range q {
		if isRedactedQueryParam(k) {
			parts = append(parts, url.QueryEscape(k)+"=***")
			continue
		}
		for _, v := range vs {
			parts = append(parts, url.QueryEscape(k)+"="+url.QueryEscape(v))
		}
	}
	sort.Strings(parts)
	return strings.Join(parts, "&")
}

func accessLogUser(r *http.Request) string {
	u := r.URL.Query().Get("u")
	if u == "" {
		_ = r.ParseForm()
		u = r.Form.Get("u")
	}
	if u != "" {
		return u
	}
	if r.URL.Query().Get("apiKey") != "" {
		return "api-key"
	}
	if _, ok := extractBearerToken(r); ok {
		return "bearer"
	}
	if c, err := r.Cookie(sessionCookieName); err == nil && strings.TrimSpace(c.Value) != "" {
		return "session"
	}
	return "-"
}
