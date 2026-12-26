package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pulsar-dt/onzoku/internal/subsonic"
)

var (
	userEventsKeepaliveInterval = 25 * time.Second

	userEventsHubsMu sync.Mutex
	userEventsHubs   = make(map[*Server]*UserEventsHub)
)

// userEvents lazily returns the per-Server UserEventsHub without requiring a
// dedicated field on Server. When s.bgCtx is cancelled during shutdown, the
// hub is automatically closed and removed from the registry.
func (s *Server) userEvents() *UserEventsHub {
	if s == nil {
		return nil
	}
	userEventsHubsMu.Lock()
	hub, ok := userEventsHubs[s]
	if !ok {
		hub = NewUserEventsHub()
		userEventsHubs[s] = hub
		if s.bgCtx != nil {
			context.AfterFunc(s.bgCtx, func() {
				userEventsHubsMu.Lock()
				if cur, exists := userEventsHubs[s]; exists && cur == hub {
					delete(userEventsHubs, s)
				}
				userEventsHubsMu.Unlock()
				hub.Close()
			})
		}
	}
	userEventsHubsMu.Unlock()
	return hub
}

// emitUserEvent publishes a real-time event to a specific user's SSE subscribers.
func (s *Server) emitUserEvent(userID, eventType string, payload any) {
	if s == nil || userID == "" || eventType == "" {
		return
	}
	if hub := s.userEvents(); hub != nil {
		hub.Publish(userID, eventType, payload)
	}
}

// emitBroadcastUserEvent publishes a server-wide event (e.g. scan.completed)
// to all active user event streams.
func (s *Server) emitBroadcastUserEvent(eventType string, payload any) {
	if s == nil || eventType == "" {
		return
	}
	if hub := s.userEvents(); hub != nil {
		hub.Broadcast(eventType, payload)
	}
}

func parseLastEventID(r *http.Request) uint64 {
	raw := strings.TrimSpace(r.Header.Get("Last-Event-ID"))
	if raw == "" {
		raw = strings.TrimSpace(r.URL.Query().Get("lastEventId"))
	}
	if raw == "" {
		return 0
	}
	id, err := strconv.ParseUint(raw, 10, 64)
	if err != nil {
		return 0
	}
	return id
}

func writeUserSSEEvent(w http.ResponseWriter, rc *http.ResponseController, ev UserEvent) error {
	b, err := json.Marshal(ev)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(w, "id: %d\nevent: %s\ndata: %s\n\n", ev.ID, ev.Type, b); err != nil {
		return err
	}
	if err := rc.Flush(); err != nil && !errors.Is(err, http.ErrNotSupported) {
		return err
	}
	return nil
}

func writeUserSSEComment(w http.ResponseWriter, rc *http.ResponseController, comment string) error {
	if _, err := fmt.Fprintf(w, ": %s\n\n", comment); err != nil {
		return err
	}
	if err := rc.Flush(); err != nil && !errors.Is(err, http.ErrNotSupported) {
		return err
	}
	return nil
}

// onzokuUserEventsHandler serves GET /rest/onzoku/events as an authenticated
// per-user Server-Sent Events stream with Last-Event-ID replay and periodic
// keepalive comments.
func (s *Server) onzokuUserEventsHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeOnzokuError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	user := subsonic.UserFromContext(r.Context())
	if user == nil {
		writeOnzokuError(w, http.StatusUnauthorized, "unauthorized")
		return
	}

	hub := s.userEvents()
	if hub == nil {
		writeOnzokuError(w, http.StatusServiceUnavailable, "event hub unavailable")
		return
	}

	lastEventID := parseLastEventID(r)
	replay, ch, unsub := hub.Subscribe(user.ID, lastEventID)
	defer unsub()

	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(time.Time{})

	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	h.Set("Content-Encoding", "identity")
	h.Set("Connection", "keep-alive")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	if err := writeUserSSEComment(w, rc, "connected"); err != nil {
		return
	}

	for _, ev := range replay {
		if err := writeUserSSEEvent(w, rc, ev); err != nil {
			return
		}
	}

	ticker := time.NewTicker(userEventsKeepaliveInterval)
	defer ticker.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case ev, ok := <-ch:
			if !ok {
				return
			}
			if err := writeUserSSEEvent(w, rc, ev); err != nil {
				return
			}
		case <-ticker.C:
			if err := writeUserSSEComment(w, rc, "keepalive"); err != nil {
				return
			}
		}
	}
}
