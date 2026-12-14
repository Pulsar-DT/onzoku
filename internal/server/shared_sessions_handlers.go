package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/pulsar-dt/onzoku/internal/db"
	"github.com/pulsar-dt/onzoku/internal/subsonic"
	"github.com/pulsar-dt/onzoku/internal/types"
)

var sharedSessionSSEPingInterval = 20 * time.Second

const (
	guestAuthMaxFailures = 20
	guestAuthWindow      = 5 * time.Minute
)

func (s *Server) guestLimiter() *sharePassRateLimiter {
	if s.guestAuthLimiter != nil {
		return s.guestAuthLimiter
	}
	return sharePassLimiter
}

func (s *Server) checkGuestRateLimit(w http.ResponseWriter, r *http.Request) (string, bool) {
	ip := authClientIP(r)
	if !s.guestLimiter().allow(ip, time.Now()) {
		w.Header().Set("Retry-After", strconv.Itoa(int(guestAuthWindow.Seconds())))
		writeOnzokuJSON(w, http.StatusTooManyRequests, map[string]any{
			"ok":    false,
			"code":  subsonic.ErrGeneric,
			"error": "too many failed guest authentication attempts",
		})
		return "", false
	}
	return ip, true
}

func (s *Server) recordGuestAuthResult(ip string, err error) {
	lim := s.guestLimiter()
	if err == nil {
		lim.reset(ip)
		return
	}
	if errors.Is(err, errSessionNotFound) || errors.Is(err, errSessionForbidden) || errors.Is(err, errDeviceNotFound) {
		lim.recordFailure(ip, time.Now())
	}
}

func writeSessionError(w http.ResponseWriter, err error) {
	status := http.StatusInternalServerError
	code := subsonic.ErrGeneric
	switch {
	case errors.Is(err, errSessionBadRequest):
		status = http.StatusBadRequest
		code = subsonic.ErrMissingParameter
	case errors.Is(err, errSessionForbidden):
		status = http.StatusForbidden
		code = subsonic.ErrForbidden
	case errors.Is(err, errSessionNotFound), errors.Is(err, errDeviceNotFound):
		status = http.StatusNotFound
		code = subsonic.ErrDataNotFound
	}
	writeOnzokuJSON(w, status, map[string]any{
		"ok":    false,
		"code":  code,
		"error": err.Error(),
	})
}

func (s *Server) decorateSessionPublicURL(sess SharedSession) SharedSession {
	if pub := s.effectivePublicURL(); isPubliclyReachableURL(pub) {
		sess.PublicURL = pub
	} else {
		sess.PublicURL = ""
	}
	return sess
}

func (s *Server) onzokuSessionsListHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeOnzokuError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	user := subsonic.UserFromContext(r.Context())
	if user == nil {
		writeOnzokuError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	sessions, serverNowMs := s.sharedSessions.ListForUser(user.Username)
	for i := range sessions {
		sessions[i] = s.decorateSessionPublicURL(sessions[i])
	}
	writeOnzokuJSON(w, http.StatusOK, map[string]any{
		"sessions":    sessions,
		"serverNowMs": serverNowMs,
	})
}

func (s *Server) onzokuSessionsCreateHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeOnzokuError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	user := subsonic.UserFromContext(r.Context())
	if user == nil {
		writeOnzokuError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	var req CreateSessionRequest
	if err := decodeJSONBody(r, &req); err != nil {
		writeSessionBodyError(w, err)
		return
	}
	sess, serverNowMs, err := s.sharedSessions.Create(user.Username, req)
	if err != nil {
		writeSessionError(w, err)
		return
	}
	writeOnzokuJSON(w, http.StatusOK, map[string]any{
		"session":     s.decorateSessionPublicURL(sess),
		"serverNowMs": serverNowMs,
	})
}

func (s *Server) onzokuSessionsJoinHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeOnzokuError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	user := subsonic.UserFromContext(r.Context())
	if user == nil {
		writeOnzokuError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	var req JoinSessionRequest
	if err := decodeJSONBody(r, &req); err != nil {
		writeSessionBodyError(w, err)
		return
	}

	code := strings.TrimSpace(req.Code)
	if code == "" {
		code = strings.TrimSpace(req.JoinCode)
	}
	remoteServer := strings.TrimSpace(req.RemoteServer)
	if remoteServer == "" && strings.Contains(code, "@") {
		c, host, ok := strings.Cut(code, "@")
		if ok {
			code = strings.TrimSpace(c)
			remoteServer = strings.TrimSpace(host)
		}
	}

	if remoteServer != "" {
		if s.federatedSessions == nil {
			writeSessionError(w, errSessionForbidden)
			return
		}
		sess, serverNowMs, err := s.federatedSessions.JoinRemote(r.Context(), remoteServer, code, user.Username, req)
		if err != nil {
			writeSessionError(w, err)
			return
		}
		writeOnzokuJSON(w, http.StatusOK, map[string]any{
			"session":     s.decorateSessionPublicURL(sess),
			"serverNowMs": serverNowMs,
		})
		return
	}

	if req.JoinCode == "" && code != "" {
		req.JoinCode = code
	}
	sess, serverNowMs, err := s.sharedSessions.Join(user.Username, req)
	if err != nil {
		writeSessionError(w, err)
		return
	}
	writeOnzokuJSON(w, http.StatusOK, map[string]any{
		"session":     s.decorateSessionPublicURL(sess),
		"serverNowMs": serverNowMs,
	})
}

func (s *Server) onzokuSessionsLeaveHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeOnzokuError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	user := subsonic.UserFromContext(r.Context())
	if user == nil {
		writeOnzokuError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	var req LeaveSessionRequest
	if err := decodeJSONBody(r, &req); err != nil {
		writeSessionBodyError(w, err)
		return
	}
	sess, deleted, serverNowMs, err := s.sharedSessions.Leave(user.Username, req)
	if err != nil {
		writeSessionError(w, err)
		return
	}
	resp := map[string]any{
		"ok":          true,
		"deleted":     deleted,
		"serverNowMs": serverNowMs,
	}
	if sess != nil {
		dec := s.decorateSessionPublicURL(*sess)
		resp["session"] = &dec
	}
	writeOnzokuJSON(w, http.StatusOK, resp)
}

func (s *Server) onzokuSessionsCommandHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeOnzokuError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	user := subsonic.UserFromContext(r.Context())
	if user == nil {
		writeOnzokuError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	var req SessionCommandRequest
	if err := decodeJSONBody(r, &req); err != nil {
		writeSessionBodyError(w, err)
		return
	}
	if s.sharedSessions.IsFederatedSession(req.SessionID) {
		if !s.sharedSessions.IsUserInSession(req.SessionID, user.Username) {
			writeSessionError(w, errSessionForbidden)
			return
		}
		if strings.TrimSpace(req.Command) == "setShareable" || strings.TrimSpace(req.Command) == "setDiscordRpc" {
			writeSessionError(w, errSessionForbidden)
			return
		}
		if isFederatedForwardedCommand(req.Command) {
			if s.federatedSessions == nil {
				writeSessionError(w, errSessionForbidden)
				return
			}
			sess, serverNowMs, err := s.federatedSessions.ForwardCommand(r.Context(), req.SessionID, req)
			if err != nil {
				writeSessionError(w, err)
				return
			}
			writeOnzokuJSON(w, http.StatusOK, map[string]any{
				"session":     s.decorateSessionPublicURL(sess),
				"serverNowMs": serverNowMs,
			})
			return
		}
	}
	sess, serverNowMs, err := s.sharedSessions.ExecuteCommand(user.Username, req)
	if err != nil {
		writeSessionError(w, err)
		return
	}
	writeOnzokuJSON(w, http.StatusOK, map[string]any{
		"session":     s.decorateSessionPublicURL(sess),
		"serverNowMs": serverNowMs,
	})
}

func writeSSEEvent(w http.ResponseWriter, rc *http.ResponseController, event string, payload any) error {
	b, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, b); err != nil {
		return err
	}
	if err := rc.Flush(); err != nil && !errors.Is(err, http.ErrNotSupported) {
		return err
	}
	return nil
}

func (s *Server) streamSessionSSE(w http.ResponseWriter, r *http.Request, sessionID string, snap SharedSession, ch <-chan SharedSession, serverNowMs int64, touch func() int64) {
	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(time.Time{})

	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	h.Set("Connection", "keep-alive")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	if err := writeSSEEvent(w, rc, "snapshot", map[string]any{
		"session":     s.decorateSessionPublicURL(snap),
		"serverNowMs": serverNowMs,
	}); err != nil {
		return
	}

	ticker := time.NewTicker(sharedSessionSSEPingInterval)
	defer ticker.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case state, ok := <-ch:
			if !ok {
				_ = writeSSEEvent(w, rc, "closed", map[string]any{
					"sessionId":   sessionID,
					"serverNowMs": s.sharedSessions.nowMs(),
				})
				return
			}
			if err := writeSSEEvent(w, rc, "state", map[string]any{
				"session":     s.decorateSessionPublicURL(state),
				"serverNowMs": s.sharedSessions.nowMs(),
			}); err != nil {
				return
			}
		case <-ticker.C:
			nowMs := touch()
			if err := writeSSEEvent(w, rc, "ping", map[string]any{
				"serverNowMs": nowMs,
			}); err != nil {
				return
			}
		}
	}
}

func (s *Server) onzokuSessionsEventsHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeOnzokuError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	user := subsonic.UserFromContext(r.Context())
	if user == nil {
		writeOnzokuError(w, http.StatusUnauthorized, "unauthorized")
		return
	}

	sessionID := strings.TrimSpace(r.URL.Query().Get("sessionId"))
	if sessionID == "" {
		sessionID = strings.TrimSpace(r.Form.Get("sessionId"))
	}
	deviceID := strings.TrimSpace(r.URL.Query().Get("deviceId"))
	if deviceID == "" {
		deviceID = strings.TrimSpace(r.Form.Get("deviceId"))
	}

	snap, ch, unsub, serverNowMs, err := s.sharedSessions.Subscribe(sessionID, user.Username, deviceID)
	if err != nil {
		writeSessionError(w, err)
		return
	}
	defer unsub()

	s.streamSessionSSE(w, r, sessionID, snap, ch, serverNowMs, func() int64 {
		return s.sharedSessions.TouchDevice(sessionID, user.Username, deviceID)
	})
}

func writeSessionBodyError(w http.ResponseWriter, err error) {
	var maxBytesErr *http.MaxBytesError
	if errors.Is(err, errRequestBodyTooLarge) || errors.As(err, &maxBytesErr) {
		writeOnzokuJSON(w, http.StatusRequestEntityTooLarge, map[string]any{
			"ok":    false,
			"code":  subsonic.ErrGeneric,
			"error": "request body too large",
		})
		return
	}
	writeSessionError(w, fmt.Errorf("%w: invalid JSON body", errSessionBadRequest))
}

func (s *Server) onzokuSessionsGuestJoinHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeOnzokuError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	ip, ok := s.checkGuestRateLimit(w, r)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)
	var req GuestJoinRequest
	if err := decodeJSONBody(r, &req); err != nil {
		writeSessionBodyError(w, err)
		return
	}
	if strings.TrimSpace(req.GuestToken) == "" {
		req.GuestToken = strings.TrimSpace(r.Header.Get("X-Onzoku-Session-Token"))
	}
	sess, guestToken, serverNowMs, err := s.sharedSessions.JoinGuest(req)
	s.recordGuestAuthResult(ip, err)
	if err != nil {
		writeSessionError(w, err)
		return
	}
	writeOnzokuJSON(w, http.StatusOK, map[string]any{
		"session":     s.decorateSessionPublicURL(sess),
		"guestToken":  guestToken,
		"serverNowMs": serverNowMs,
	})
}

func (s *Server) onzokuSessionsGuestEventsHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeOnzokuError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	ip, ok := s.checkGuestRateLimit(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	sessionID := strings.TrimSpace(q.Get("sessionId"))
	deviceID := strings.TrimSpace(q.Get("deviceId"))
	code := strings.TrimSpace(q.Get("code"))
	guestToken := strings.TrimSpace(r.Header.Get("X-Onzoku-Session-Token"))
	if guestToken == "" {
		guestToken = strings.TrimSpace(q.Get("guestToken"))
	}

	snap, ch, unsub, serverNowMs, err := s.sharedSessions.SubscribeGuest(sessionID, deviceID, code, guestToken)
	s.recordGuestAuthResult(ip, err)
	if err != nil {
		writeSessionError(w, err)
		return
	}
	defer unsub()

	s.streamSessionSSE(w, r, sessionID, snap, ch, serverNowMs, func() int64 {
		return s.sharedSessions.TouchGuestDevice(sessionID, deviceID, code)
	})
}

func (s *Server) onzokuSessionsGuestStateHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeOnzokuError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	ip, ok := s.checkGuestRateLimit(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	sessionID := strings.TrimSpace(q.Get("sessionId"))
	if sessionID == "" {
		sessionID = strings.TrimSpace(q.Get("id"))
	}
	deviceID := strings.TrimSpace(q.Get("deviceId"))
	code := strings.TrimSpace(q.Get("code"))
	guestToken := strings.TrimSpace(r.Header.Get("X-Onzoku-Session-Token"))
	if guestToken == "" {
		guestToken = strings.TrimSpace(q.Get("guestToken"))
	}
	if guestToken == "" {
		guestToken = strings.TrimSpace(q.Get("token"))
	}

	snap, serverNowMs, err := s.sharedSessions.GetGuestState(sessionID, deviceID, code, guestToken)
	s.recordGuestAuthResult(ip, err)
	if err != nil {
		writeSessionError(w, err)
		return
	}
	writeOnzokuJSON(w, http.StatusOK, map[string]any{
		"session":     s.decorateSessionPublicURL(snap),
		"serverNowMs": serverNowMs,
	})
}

func (s *Server) onzokuSessionsGuestCommandHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeOnzokuError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	ip, ok := s.checkGuestRateLimit(w, r)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)
	var req GuestCommandRequest
	if err := decodeJSONBody(r, &req); err != nil {
		writeSessionBodyError(w, err)
		return
	}
	if strings.TrimSpace(req.GuestToken) == "" {
		req.GuestToken = strings.TrimSpace(r.Header.Get("X-Onzoku-Session-Token"))
	}
	sess, serverNowMs, err := s.sharedSessions.ExecuteGuestCommand(req)
	s.recordGuestAuthResult(ip, err)
	if err != nil {
		writeSessionError(w, err)
		return
	}
	writeOnzokuJSON(w, http.StatusOK, map[string]any{
		"session":     s.decorateSessionPublicURL(sess),
		"serverNowMs": serverNowMs,
	})
}

func (s *Server) onzokuSessionsGuestLeaveHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeOnzokuError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	ip, ok := s.checkGuestRateLimit(w, r)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)
	var req GuestLeaveRequest
	if err := decodeJSONBody(r, &req); err != nil {
		writeSessionBodyError(w, err)
		return
	}
	if strings.TrimSpace(req.GuestToken) == "" {
		req.GuestToken = strings.TrimSpace(r.Header.Get("X-Onzoku-Session-Token"))
	}
	sess, deleted, serverNowMs, err := s.sharedSessions.LeaveGuest(req)
	s.recordGuestAuthResult(ip, err)
	if err != nil {
		writeSessionError(w, err)
		return
	}
	resp := map[string]any{
		"ok":          true,
		"deleted":     deleted,
		"serverNowMs": serverNowMs,
	}
	if sess != nil {
		dec := s.decorateSessionPublicURL(*sess)
		resp["session"] = &dec
	}
	writeOnzokuJSON(w, http.StatusOK, resp)
}

func (s *Server) onzokuSessionsGuestStreamHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeOnzokuError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	ip, ok := s.checkGuestRateLimit(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	q := r.URL.Query()
	sessionID := strings.TrimSpace(q.Get("sessionId"))
	code := strings.TrimSpace(q.Get("code"))
	trackID := strings.TrimSpace(q.Get("id"))

	ownerUsername, _, err := s.sharedSessions.ValidateGuestTrackAccess(sessionID, code, trackID)
	s.recordGuestAuthResult(ip, err)
	if err != nil {
		writeSessionError(w, err)
		return
	}

	ownerModel, err := s.store.Users.GetUserByUsername(ctx, ownerUsername)
	if err != nil || ownerModel == nil {
		writeSessionError(w, errSessionNotFound)
		return
	}
	track, err := s.store.Tracks.GetTrack(ctx, ownerModel.ID, trackID)
	if err != nil || track == nil {
		writeSessionError(w, errSessionNotFound)
		return
	}

	if err := r.ParseForm(); err != nil {
		writeOnzokuError(w, http.StatusBadRequest, "invalid query parameters")
		return
	}
	owner := &types.User{ID: ownerModel.ID, StreamRole: true}
	s.serveMedia(w, r, ctx, owner, track, false)
}

func (s *Server) onzokuSessionsGuestTrackHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeOnzokuError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	ip, ok := s.checkGuestRateLimit(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	q := r.URL.Query()
	sessionID := strings.TrimSpace(q.Get("sessionId"))
	code := strings.TrimSpace(q.Get("code"))
	trackID := strings.TrimSpace(q.Get("id"))

	ownerUsername, serverNowMs, err := s.sharedSessions.ValidateGuestTrackAccess(sessionID, code, trackID)
	s.recordGuestAuthResult(ip, err)
	if err != nil {
		writeSessionError(w, err)
		return
	}

	ownerModel, err := s.store.Users.GetUserByUsername(ctx, ownerUsername)
	if err != nil || ownerModel == nil {
		writeSessionError(w, errSessionNotFound)
		return
	}
	track, err := s.store.Tracks.GetTrack(ctx, ownerModel.ID, trackID)
	if err != nil || track == nil {
		writeSessionError(w, errSessionNotFound)
		return
	}

	writeOnzokuJSON(w, http.StatusOK, map[string]any{
		"track":       track.ToAPI(),
		"serverNowMs": serverNowMs,
	})
}

const guestCoverCacheControl = "public, max-age=3600"

func parseGuestCoverSize(raw string) (int, string) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, ""
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n <= 0 {
		return 0, ""
	}
	if n < federatedMinCoverSize {
		n = federatedMinCoverSize
	} else if n > maxCoverSize {
		n = maxCoverSize
	}
	return n, strconv.Itoa(n)
}

func (s *Server) resolveTrackCoverPath(r *http.Request, userID string, track *db.TrackModel, sizeKey string) string {
	ctx := r.Context()
	if track == nil {
		return ""
	}
	if track.EmbedArtPath != "" && s.fileExists(track.EmbedArtPath) {
		return track.EmbedArtPath
	}
	if track.AlbumID.Valid && track.AlbumID.String != "" {
		aid := track.AlbumID.String
		if track.DiscNumber > 0 {
			if p, _ := s.store.Tracks.GetDiscArtPath(ctx, aid, track.DiscNumber); p != "" && s.fileExists(p) {
				return p
			}
		}
		if album, _ := s.store.Albums.GetAlbum(ctx, userID, aid); album != nil {
			if p := s.existingAlbumCoverPath(album, sizeKey); p != "" {
				return p
			}
		}
	}
	return ""
}

func (s *Server) onzokuSessionsGuestCoverArtHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeOnzokuError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	ip, ok := s.checkGuestRateLimit(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	q := r.URL.Query()
	sessionID := strings.TrimSpace(q.Get("sessionId"))
	code := strings.TrimSpace(q.Get("code"))
	trackID := strings.TrimSpace(q.Get("id"))
	reqSize, sizeKey := parseGuestCoverSize(q.Get("size"))

	ownerUsername, _, err := s.sharedSessions.ValidateGuestTrackAccess(sessionID, code, trackID)
	s.recordGuestAuthResult(ip, err)
	if err != nil {
		writeSessionError(w, err)
		return
	}

	ownerModel, err := s.store.Users.GetUserByUsername(ctx, ownerUsername)
	if err != nil || ownerModel == nil {
		writeSessionError(w, errSessionNotFound)
		return
	}
	track, err := s.store.Tracks.GetTrack(ctx, ownerModel.ID, trackID)
	if err != nil || track == nil {
		writeSessionError(w, errSessionNotFound)
		return
	}

	path := s.resolveTrackCoverPath(r, ownerModel.ID, track, sizeKey)
	if path == "" {
		writeSessionError(w, errSessionNotFound)
		return
	}

	cacheKey := fmt.Sprintf("guest-art:%s:%s", path, sizeKey)
	imgData, ok := s.cache.Images.Get(cacheKey)
	if !ok {
		flightKey := fmt.Sprintf("%p:%s", s, cacheKey)
		v, ferr, _ := coverArtFlight.Do(flightKey, func() (any, error) {
			if cached, hit := s.cache.Images.Get(cacheKey); hit {
				return cached, nil
			}
			data, readErr := os.ReadFile(path)
			if readErr != nil {
				return nil, readErr
			}
			if reqSize > 0 {
				data = resizeCoverImage(data, reqSize)
			}
			s.cache.Images.Set(cacheKey, data)
			return data, nil
		})
		if ferr != nil {
			if os.IsNotExist(ferr) {
				writeSessionError(w, errSessionNotFound)
				return
			}
			writeOnzokuError(w, http.StatusInternalServerError, "failed to read cover art")
			return
		}
		imgData, _ = v.([]byte)
	}
	if len(imgData) == 0 {
		writeSessionError(w, errSessionNotFound)
		return
	}

	w.Header().Set("Content-Type", safeCoverContentType(imgData))
	w.Header().Set("Content-Security-Policy", "sandbox")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", guestCoverCacheControl)
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(imgData)
	}
}

func (s *Server) onzokuSessionsGuestLyricsHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeOnzokuError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	ip, ok := s.checkGuestRateLimit(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	q := r.URL.Query()
	sessionID := strings.TrimSpace(q.Get("sessionId"))
	code := strings.TrimSpace(q.Get("code"))
	trackID := strings.TrimSpace(q.Get("id"))

	ownerUsername, serverNowMs, err := s.sharedSessions.ValidateGuestTrackAccess(sessionID, code, trackID)
	s.recordGuestAuthResult(ip, err)
	if err != nil {
		writeSessionError(w, err)
		return
	}

	ownerModel, err := s.store.Users.GetUserByUsername(ctx, ownerUsername)
	if err != nil || ownerModel == nil {
		writeSessionError(w, errSessionNotFound)
		return
	}
	track, err := s.store.Tracks.GetTrack(ctx, ownerModel.ID, trackID)
	if err != nil || track == nil {
		writeSessionError(w, errSessionNotFound)
		return
	}

	enhanced := strings.EqualFold(strings.TrimSpace(q.Get("enhanced")), "true")
	structured := make([]types.StructuredLyrics, 0)
	if text, file, ttml, src := s.resolveLyrics(ctx, track.Artist, track.Title, track.Album, track, enhanced, false); text != "" {
		structured = append(structured, *buildStructuredLyrics(track, text, file, ttml, enhanced, src))
	}

	writeOnzokuJSON(w, http.StatusOK, map[string]any{
		"structuredLyrics": structured,
		"serverNowMs":      serverNowMs,
	})
}
