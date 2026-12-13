package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/rapidfuge/onzoku/internal/subsonic"
)

var sharedSessionSSEPingInterval = 20 * time.Second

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
		writeSessionError(w, fmt.Errorf("%w: invalid JSON body", errSessionBadRequest))
		return
	}
	sess, serverNowMs, err := s.sharedSessions.Create(user.Username, req)
	if err != nil {
		writeSessionError(w, err)
		return
	}
	writeOnzokuJSON(w, http.StatusOK, map[string]any{
		"session":     sess,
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
		writeSessionError(w, fmt.Errorf("%w: invalid JSON body", errSessionBadRequest))
		return
	}
	sess, serverNowMs, err := s.sharedSessions.Join(user.Username, req)
	if err != nil {
		writeSessionError(w, err)
		return
	}
	writeOnzokuJSON(w, http.StatusOK, map[string]any{
		"session":     sess,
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
		writeSessionError(w, fmt.Errorf("%w: invalid JSON body", errSessionBadRequest))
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
		resp["session"] = sess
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
		writeSessionError(w, fmt.Errorf("%w: invalid JSON body", errSessionBadRequest))
		return
	}
	sess, serverNowMs, err := s.sharedSessions.ExecuteCommand(user.Username, req)
	if err != nil {
		writeSessionError(w, err)
		return
	}
	writeOnzokuJSON(w, http.StatusOK, map[string]any{
		"session":     sess,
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

	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(time.Time{})

	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	h.Set("Connection", "keep-alive")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	if err := writeSSEEvent(w, rc, "snapshot", map[string]any{
		"session":     snap,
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
				"session":     state,
				"serverNowMs": s.sharedSessions.nowMs(),
			}); err != nil {
				return
			}
		case <-ticker.C:
			nowMs := s.sharedSessions.TouchDevice(sessionID, user.Username, deviceID)
			if err := writeSSEEvent(w, rc, "ping", map[string]any{
				"serverNowMs": nowMs,
			}); err != nil {
				return
			}
		}
	}
}
