package server

import (
	"context"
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
	"github.com/pulsar-dt/onzoku/internal/webhooks"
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
	ip := s.authClientIP(r)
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
	if s.webhooks != nil {
		s.webhooks.Emit(webhooks.EventSessionCreated, map[string]any{
			"sessionId": sess.ID,
			"joinCode":  sess.JoinCode,
			"owner":     sess.OwnerUsername,
			"name":      sess.Name,
		})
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
			isLocalTrack := func(ctx context.Context, tid string) bool {
				t, err := s.store.Tracks.GetTrack(ctx, user.ID, tid)
				return err == nil && t != nil
			}
			sess, serverNowMs, err := s.federatedSessions.ForwardCommandForUser(
				r.Context(),
				req.SessionID,
				user.Username,
				s.effectivePublicURL(),
				isLocalTrack,
				req,
			)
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
	cmd := strings.TrimSpace(req.Command)
	var preVerifiedOwners map[string]string
	if (cmd == "enqueue" || cmd == "setQueue") && len(req.TrackIDs) > 0 {
		if existing, _, ok := s.sharedSessions.GetSession(req.SessionID); ok && existing.hasMember(user.Username) {
			inQueue := make(map[string]struct{}, len(existing.Queue))
			for _, qid := range existing.Queue {
				inQueue[qid] = struct{}{}
			}
			preVerifiedOwners = make(map[string]string, len(req.TrackIDs))
			for _, rawTID := range req.TrackIDs {
				tid := strings.TrimSpace(rawTID)
				if tid == "" {
					continue
				}
				if _, _, isFed := parseFederatedTrackID(tid); isFed {
					continue
				}
				if t, terr := s.store.Tracks.GetTrack(r.Context(), user.ID, tid); terr == nil && t != nil {
					preVerifiedOwners[tid] = user.Username
					continue
				}
				if _, already := inQueue[tid]; already {
					continue
				}
				writeSessionError(w, errSessionForbidden)
				return
			}
		}
	}
	sess, serverNowMs, err := s.sharedSessions.ExecuteCommand(user.Username, req)
	if err != nil {
		writeSessionError(w, err)
		return
	}
	if len(preVerifiedOwners) > 0 {
		s.sharedSessions.RecordTrackOwners(sess.ID, preVerifiedOwners)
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
	h.Set("Cache-Control", "no-cache, no-transform")
	h.Set("Content-Encoding", "identity")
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
	var hostSessionID string
	var rewrittenIDs map[string]struct{}
	if len(req.TrackSources) > 0 {
		var verr error
		hostSessionID, verr = s.sharedSessions.ValidateGuestQueueCommand(req)
		if verr != nil {
			s.recordGuestAuthResult(ip, verr)
			writeSessionError(w, verr)
			return
		}
		if s.federatedSessions == nil {
			writeSessionError(w, errSessionForbidden)
			return
		}
		rewritten := make(map[string]string, len(req.TrackSources))
		rewrittenIDs = make(map[string]struct{}, len(req.TrackSources))
		for origID, src := range req.TrackSources {
			canonicalID, rerr := s.federatedSessions.RegisterHostedPeerTrack(hostSessionID, src)
			if rerr != nil {
				writeSessionError(w, rerr)
				return
			}
			rewritten[origID] = canonicalID
			rewrittenIDs[canonicalID] = struct{}{}
		}
		if len(req.TrackIDs) > 0 {
			mapped := make([]string, len(req.TrackIDs))
			for i, tid := range req.TrackIDs {
				if cid, ok := rewritten[tid]; ok {
					mapped[i] = cid
				} else {
					mapped[i] = tid
				}
			}
			req.TrackIDs = mapped
		}
	}
	cmd := strings.TrimSpace(req.Command)
	if (cmd == "enqueue" || cmd == "setQueue") && len(req.TrackIDs) > 0 {
		if hostSessionID == "" {
			var verr error
			hostSessionID, verr = s.sharedSessions.ValidateGuestQueueCommand(req)
			if verr != nil {
				s.recordGuestAuthResult(ip, verr)
				writeSessionError(w, verr)
				return
			}
		}
		existing, _, ok := s.sharedSessions.GetSession(hostSessionID)
		if !ok {
			s.recordGuestAuthResult(ip, errSessionNotFound)
			writeSessionError(w, errSessionNotFound)
			return
		}
		inQueue := make(map[string]struct{}, len(existing.Queue))
		for _, qid := range existing.Queue {
			inQueue[qid] = struct{}{}
		}
		for _, rawTID := range req.TrackIDs {
			tid := strings.TrimSpace(rawTID)
			if tid == "" {
				continue
			}
			if _, ok := rewrittenIDs[tid]; ok {
				continue
			}
			if _, ok := inQueue[tid]; ok {
				continue
			}
			writeSessionError(w, errSessionForbidden)
			return
		}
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
	s.activeStreams.Add(1)
	defer s.activeStreams.Add(-1)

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

	if err := r.ParseForm(); err != nil {
		writeOnzokuError(w, http.StatusBadRequest, "invalid query parameters")
		return
	}

	if sid, peerKey, ok := parseFederatedTrackID(trackID); ok && sid == sessionID {
		if s.federatedSessions == nil {
			writeSessionError(w, errSessionNotFound)
			return
		}
		localPath, ferr := s.federatedSessions.EnsureTrackFile(ctx, sid, peerKey)
		if ferr != nil {
			writeSessionError(w, ferr)
			return
		}
		meta, _ := s.federatedSessions.ResolveTrack(ctx, sid, peerKey)
		track := buildFederatedTrackModel(trackID, localPath, meta)
		guestUser := &types.User{ID: "guest:" + sessionID, StreamRole: true}
		s.serveMedia(w, r, ctx, guestUser, track, false)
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

	if sid, peerKey, ok := parseFederatedTrackID(trackID); ok && sid == sessionID {
		if s.federatedSessions == nil {
			writeSessionError(w, errSessionNotFound)
			return
		}
		child, ferr := s.federatedSessions.ResolveTrack(ctx, sid, peerKey)
		if ferr != nil {
			writeSessionError(w, ferr)
			return
		}
		writeOnzokuJSON(w, http.StatusOK, map[string]any{
			"track":       child,
			"serverNowMs": serverNowMs,
		})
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

	if sid, peerKey, ok := parseFederatedTrackID(trackID); ok && sid == sessionID {
		if s.federatedSessions == nil {
			writeSessionError(w, errSessionNotFound)
			return
		}
		imgData, contentType, ferr := s.federatedSessions.EnsureCoverArt(ctx, sid, peerKey, reqSize)
		if ferr != nil {
			writeSessionError(w, ferr)
			return
		}
		if contentType == "" {
			contentType = safeCoverContentType(imgData)
		}
		w.Header().Set("Content-Type", contentType)
		w.Header().Set("Content-Security-Policy", "sandbox")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", guestCoverCacheControl)
		w.WriteHeader(http.StatusOK)
		if r.Method != http.MethodHead {
			_, _ = w.Write(imgData)
		}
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

	fp, statErr := coverFileFingerprint(path)
	if statErr != nil {
		if os.IsNotExist(statErr) {
			writeSessionError(w, errSessionNotFound)
			return
		}
		writeOnzokuError(w, http.StatusInternalServerError, "failed to read cover art")
		return
	}

	cacheKey := fmt.Sprintf("guest-art:%s:%s:%s", path, sizeKey, fp)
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

	if sid, peerKey, ok := parseFederatedTrackID(trackID); ok && sid == sessionID {
		if s.federatedSessions == nil {
			writeSessionError(w, errSessionNotFound)
			return
		}
		enhanced := strings.EqualFold(strings.TrimSpace(q.Get("enhanced")), "true")
		structured, ferr := s.federatedSessions.ResolveLyrics(ctx, sid, peerKey, enhanced)
		if ferr != nil {
			writeSessionError(w, ferr)
			return
		}
		if structured == nil {
			structured = make([]types.StructuredLyrics, 0)
		}
		writeOnzokuJSON(w, http.StatusOK, map[string]any{
			"structuredLyrics": structured,
			"serverNowMs":      serverNowMs,
		})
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
	s.ensureTrackLyrics(ctx, ownerModel.ID, track)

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

func (s *Server) validatePeerTrackRequest(w http.ResponseWriter, r *http.Request) (string, string, *db.UserModel, *db.TrackModel, bool) {
	ip, ok := s.checkGuestRateLimit(w, r)
	if !ok {
		return "", "", nil, nil, false
	}
	if s.federatedSessions == nil {
		writeSessionError(w, errSessionNotFound)
		return "", "", nil, nil, false
	}
	q := r.URL.Query()
	sessionID := strings.TrimSpace(q.Get("sessionId"))
	trackID := strings.TrimSpace(q.Get("id"))
	token := strings.TrimSpace(r.Header.Get("X-Onzoku-Session-Token"))
	if token == "" {
		token = strings.TrimSpace(q.Get("token"))
	}

	username, err := s.federatedSessions.ValidatePeerTrackAccess(sessionID, token, trackID)
	s.recordGuestAuthResult(ip, err)
	if err != nil {
		writeSessionError(w, err)
		return "", "", nil, nil, false
	}

	ctx := r.Context()
	ownerModel, err := s.store.Users.GetUserByUsername(ctx, username)
	if err != nil || ownerModel == nil {
		writeSessionError(w, errSessionNotFound)
		return "", "", nil, nil, false
	}
	track, err := s.store.Tracks.GetTrack(ctx, ownerModel.ID, trackID)
	if err != nil || track == nil {
		writeSessionError(w, errSessionNotFound)
		return "", "", nil, nil, false
	}
	return sessionID, trackID, ownerModel, track, true
}

func (s *Server) onzokuSessionsPeerTrackHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeOnzokuError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	_, _, _, track, ok := s.validatePeerTrackRequest(w, r)
	if !ok {
		return
	}
	writeOnzokuJSON(w, http.StatusOK, map[string]any{
		"track":       track.ToAPI(),
		"serverNowMs": s.sharedSessions.nowMs(),
	})
}

func (s *Server) onzokuSessionsPeerStreamHandler(w http.ResponseWriter, r *http.Request) {
	s.activeStreams.Add(1)
	defer s.activeStreams.Add(-1)

	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeOnzokuError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	_, _, ownerModel, track, ok := s.validatePeerTrackRequest(w, r)
	if !ok {
		return
	}
	if err := r.ParseForm(); err != nil {
		writeOnzokuError(w, http.StatusBadRequest, "invalid query parameters")
		return
	}
	owner := &types.User{ID: ownerModel.ID, StreamRole: true}
	s.serveMedia(w, r, r.Context(), owner, track, false)
}

func (s *Server) onzokuSessionsPeerCoverArtHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeOnzokuError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	_, _, ownerModel, track, ok := s.validatePeerTrackRequest(w, r)
	if !ok {
		return
	}
	reqSize, sizeKey := parseGuestCoverSize(r.URL.Query().Get("size"))
	path := s.resolveTrackCoverPath(r, ownerModel.ID, track, sizeKey)
	if path == "" {
		writeSessionError(w, errSessionNotFound)
		return
	}
	fp, statErr := coverFileFingerprint(path)
	if statErr != nil {
		if os.IsNotExist(statErr) {
			writeSessionError(w, errSessionNotFound)
			return
		}
		writeOnzokuError(w, http.StatusInternalServerError, "failed to read cover art")
		return
	}
	cacheKey := fmt.Sprintf("guest-art:%s:%s:%s", path, sizeKey, fp)
	imgData, hit := s.cache.Images.Get(cacheKey)
	if !hit {
		flightKey := fmt.Sprintf("%p:%s", s, cacheKey)
		v, ferr, _ := coverArtFlight.Do(flightKey, func() (any, error) {
			if cached, ok := s.cache.Images.Get(cacheKey); ok {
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

func (s *Server) onzokuSessionsPeerLyricsHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeOnzokuError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	_, _, ownerModel, track, ok := s.validatePeerTrackRequest(w, r)
	if !ok {
		return
	}
	s.ensureTrackLyrics(r.Context(), ownerModel.ID, track)
	enhanced := strings.EqualFold(strings.TrimSpace(r.URL.Query().Get("enhanced")), "true")
	structured := make([]types.StructuredLyrics, 0)
	if text, file, ttml, src := s.resolveLyrics(r.Context(), track.Artist, track.Title, track.Album, track, enhanced, false); text != "" {
		structured = append(structured, *buildStructuredLyrics(track, text, file, ttml, enhanced, src))
	}
	writeOnzokuJSON(w, http.StatusOK, map[string]any{
		"structuredLyrics": structured,
		"serverNowMs":      s.sharedSessions.nowMs(),
	})
}

// resolveSessionTrackFallback looks up a track via the track's contributor/owner
// when the requesting user is a member of an active shared session containing trackID.
func (s *Server) resolveSessionTrackFallback(ctx context.Context, requesterUsername, trackID string) (*db.TrackModel, string) {
	if s.sharedSessions == nil {
		return nil, ""
	}
	ownerUsername, ok := s.sharedSessions.FindSessionTrackOwner(requesterUsername, trackID)
	if !ok || ownerUsername == "" {
		return nil, ""
	}
	ownerModel, err := s.store.Users.GetUserByUsername(ctx, ownerUsername)
	if err != nil || ownerModel == nil {
		return nil, ""
	}
	track, err := s.store.Tracks.GetTrack(ctx, ownerModel.ID, trackID)
	if err != nil || track == nil {
		return nil, ""
	}
	return track, ownerModel.ID
}

// resolveLocalContributedTrack resolves a federated track ID directly from the local DB
// when it refers to a track contributed by this peer server itself (avoiding loopback HTTP).
func (s *Server) resolveLocalContributedTrack(ctx context.Context, localSessionID, remoteTrackID string) (*db.TrackModel, string, bool) {
	if s.federatedSessions == nil {
		return nil, "", false
	}
	localTrackID, contributorUsername, ok := s.federatedSessions.LookupLocalContributedTrack(localSessionID, remoteTrackID)
	if !ok {
		return nil, "", false
	}
	ownerModel, err := s.store.Users.GetUserByUsername(ctx, contributorUsername)
	if err != nil || ownerModel == nil {
		return nil, "", false
	}
	track, err := s.store.Tracks.GetTrack(ctx, ownerModel.ID, localTrackID)
	if err != nil || track == nil {
		return nil, "", false
	}
	return track, ownerModel.ID, true
}
