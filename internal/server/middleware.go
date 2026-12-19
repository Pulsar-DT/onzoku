package server

import (
	"context"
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
	"time"

	"github.com/pulsar-dt/onzoku/internal/db"
	"github.com/pulsar-dt/onzoku/internal/subsonic"
	"github.com/pulsar-dt/onzoku/internal/types"
)

type cachedAPIKeyAuth struct {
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

type authFailKey struct {
	srv *Server
	ip  string
}

type authFailEntry struct {
	failures    int
	windowStart time.Time
}

type authRateLimiter struct {
	mu      sync.Mutex
	entries map[authFailKey]authFailEntry
}

var authLimiter = &authRateLimiter{
	entries: make(map[authFailKey]authFailEntry),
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

func (l *authRateLimiter) recordFailure(key authFailKey, now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.entries) > 1024 {
		for k, e := range l.entries {
			if now.Sub(e.windowStart) >= authFailWindow {
				delete(l.entries, k)
			}
		}
	}
	e, ok := l.entries[key]
	if !ok || now.Sub(e.windowStart) >= authFailWindow {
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
	w.Header().Set("Access-Control-Allow-Origin", "*")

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

func (s *Server) authenticated(requiredRole subsonic.Permission, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()

		failKey := authFailKey{srv: s, ip: s.authClientIP(r)}
		if !authLimiter.allow(failKey, time.Now()) {
			s.respondTooManyRequests(w, r)
			return
		}

		maxBody := int64(1 << 20)
		if r.URL.Path == "/rest/upload" || r.URL.Path == "/rest/upload.view" {
			uploadMB := s.config.UploadMaxUnpackedMB
			if uploadMB < s.config.UploadMaxMB {
				uploadMB = s.config.UploadMaxMB
			}
			if uploadMB <= 0 {
				uploadMB = 100
			}
			maxBody = int64(uploadMB+2) << 20
		}
		if r.Body != nil {
			r.Body = http.MaxBytesReader(w, r.Body, maxBody)
		}

		params, err := subsonic.ParseParams(r)
		if err != nil {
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

		var user *db.UserModel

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
				entry := &cachedAPIKeyAuth{user: user}
				if apiKey.ExpiresAt.Valid {
					exp := apiKey.ExpiresAt.Time
					entry.expiresAt = &exp
				}
				s.cache.Auth.Set(cacheKey, entry)
			}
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

		if params.ApiKey == "" && !subsonic.ValidateCredentials(user.Password, params) {
			authLimiter.recordFailure(failKey, time.Now())
			s.respondError(w, r, subsonic.NewError(subsonic.ErrWrongCredentials))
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

func cors(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		if p := r.URL.Path; p == "/share" || strings.HasPrefix(p, "/share/") {
			h.Set("X-Frame-Options", "SAMEORIGIN")
			h.Set("Referrer-Policy", "no-referrer")
		}
		h.Set("Access-Control-Allow-Origin", "*")
		h.Set("Access-Control-Allow-Methods", "GET, HEAD, POST, PUT, DELETE, OPTIONS")
		h.Set("Access-Control-Allow-Headers", "Range, Content-Type, X-Onzoku-Session-Token")
		h.Set("Access-Control-Expose-Headers", "Accept-Ranges, Content-Range, Content-Length")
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
		s.log.Debug("request",
			"method", r.Method,
			"path", accessLogPath(r.URL.Path),
			"query", accessLogQuery(r),
			"user", accessLogUser(r),
			"status", status,
			"ms", time.Since(start).Milliseconds(),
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
	return "-"
}
