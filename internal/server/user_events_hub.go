package server

import (
	"sync"
	"time"
)

// Standard per-user real-time event types emitted over GET /rest/onzoku/events.
const (
	UserEventStarChanged        = "star.changed"
	UserEventRatingChanged      = "rating.changed"
	UserEventPlaylistUpdated    = "playlist.updated"
	UserEventPlaylistDeleted    = "playlist.deleted"
	UserEventPreferencesUpdated = "preferences.updated"
	UserEventPlayQueueUpdated   = "playQueue.updated"
	UserEventScanCompleted      = "scan.completed"
)

const (
	defaultUserEventSubBuffer   = 64
	defaultUserEventHistorySize = 128
)

// UserEvent is a single event delivered to a user's real-time SSE stream.
type UserEvent struct {
	ID        uint64 `json:"id"`
	Type      string `json:"type"`
	UserID    string `json:"-"`
	Timestamp int64  `json:"timestamp"`
	Payload   any    `json:"payload,omitempty"`
}

type userEventSubscriber struct {
	id uint64
	ch chan UserEvent
}

// userEventRing is a fixed-capacity ring buffer storing recent events for a
// single user to support Last-Event-ID replay on SSE reconnect.
type userEventRing struct {
	buf   []UserEvent
	start int
	count int
}

func newUserEventRing(capacity int) *userEventRing {
	return &userEventRing{
		buf: make([]UserEvent, capacity),
	}
}

func (r *userEventRing) push(ev UserEvent) {
	if len(r.buf) == 0 {
		return
	}
	if r.count < len(r.buf) {
		idx := (r.start + r.count) % len(r.buf)
		r.buf[idx] = ev
		r.count++
		return
	}
	r.buf[r.start] = ev
	r.start = (r.start + 1) % len(r.buf)
}

func (r *userEventRing) since(lastEventID uint64) []UserEvent {
	if r == nil || r.count == 0 || lastEventID == 0 {
		return nil
	}
	var out []UserEvent
	for i := 0; i < r.count; i++ {
		ev := r.buf[(r.start+i)%len(r.buf)]
		if ev.ID > lastEventID {
			out = append(out, ev)
		}
	}
	return out
}

// UserEventsHub is a thread-safe, per-user pub/sub hub for real-time SSE
// event delivery with bounded per-subscriber channels (non-blocking
// drop-oldest slow-client protection) and a per-user ring buffer for
// Last-Event-ID catch-up on reconnect.
type UserEventsHub struct {
	mu          sync.Mutex
	closed      bool
	nextID      uint64
	nextSubID   uint64
	subBuf      int
	historySize int
	subs        map[string]map[uint64]*userEventSubscriber
	history     map[string]*userEventRing
}

// NewUserEventsHub creates a UserEventsHub with default buffer and history sizes.
func NewUserEventsHub() *UserEventsHub {
	return NewUserEventsHubWithOptions(defaultUserEventSubBuffer, defaultUserEventHistorySize)
}

// NewUserEventsHubWithOptions creates a UserEventsHub with explicit per-subscriber
// channel capacity and per-user replay ring buffer size.
func NewUserEventsHubWithOptions(subBuf, historySize int) *UserEventsHub {
	if subBuf <= 0 {
		subBuf = defaultUserEventSubBuffer
	}
	if historySize <= 0 {
		historySize = defaultUserEventHistorySize
	}
	return &UserEventsHub{
		subBuf:      subBuf,
		historySize: historySize,
		subs:        make(map[string]map[uint64]*userEventSubscriber),
		history:     make(map[string]*userEventRing),
	}
}

// Subscribe registers a subscriber for userID. If lastEventID > 0, any retained
// events for userID with ID > lastEventID are returned in replay atomically
// before live events arrive on ch (no gap and no duplicates).
// Callers must invoke unsub when done.
func (h *UserEventsHub) Subscribe(userID string, lastEventID uint64) (replay []UserEvent, ch <-chan UserEvent, unsub func()) {
	h.mu.Lock()
	if h.closed || userID == "" {
		h.mu.Unlock()
		closedCh := make(chan UserEvent)
		close(closedCh)
		return nil, closedCh, func() {}
	}

	if lastEventID > 0 {
		if ring := h.history[userID]; ring != nil {
			replay = ring.since(lastEventID)
		}
	}

	h.nextSubID++
	subID := h.nextSubID
	sub := &userEventSubscriber{
		id: subID,
		ch: make(chan UserEvent, h.subBuf),
	}
	userSubs := h.subs[userID]
	if userSubs == nil {
		userSubs = make(map[uint64]*userEventSubscriber)
		h.subs[userID] = userSubs
	}
	userSubs[subID] = sub
	h.mu.Unlock()

	var once sync.Once
	unsub = func() {
		once.Do(func() {
			h.mu.Lock()
			defer h.mu.Unlock()
			if userSubs, ok := h.subs[userID]; ok {
				if existing, exists := userSubs[subID]; exists {
					delete(userSubs, subID)
					if len(userSubs) == 0 {
						delete(h.subs, userID)
					}
					close(existing.ch)
				}
			}
		})
	}
	return replay, sub.ch, unsub
}

// Publish records and fans out an event to all active subscribers of userID.
// Slow subscribers have their oldest buffered event dropped so Publish never blocks.
// Returns the assigned UserEvent (ID == 0 if hub is closed or arguments are empty).
func (h *UserEventsHub) Publish(userID, eventType string, payload any) UserEvent {
	if h == nil || userID == "" || eventType == "" {
		return UserEvent{}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return UserEvent{}
	}

	h.nextID++
	ev := UserEvent{
		ID:        h.nextID,
		Type:      eventType,
		UserID:    userID,
		Timestamp: time.Now().UnixMilli(),
		Payload:   payload,
	}

	ring := h.history[userID]
	if ring == nil {
		ring = newUserEventRing(h.historySize)
		h.history[userID] = ring
	}
	ring.push(ev)

	for _, sub := range h.subs[userID] {
		enqueueDropOldest(sub.ch, ev)
	}
	return ev
}

// Broadcast fans out a server-wide event (such as scan.completed) to all users
// currently tracked by the hub (active subscribers and users with replay history).
func (h *UserEventsHub) Broadcast(eventType string, payload any) UserEvent {
	if h == nil || eventType == "" {
		return UserEvent{}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return UserEvent{}
	}

	h.nextID++
	ev := UserEvent{
		ID:        h.nextID,
		Type:      eventType,
		Timestamp: time.Now().UnixMilli(),
		Payload:   payload,
	}

	seen := make(map[string]struct{}, len(h.subs)+len(h.history))
	for uid, userSubs := range h.subs {
		seen[uid] = struct{}{}
		ring := h.history[uid]
		if ring == nil {
			ring = newUserEventRing(h.historySize)
			h.history[uid] = ring
		}
		userEv := ev
		userEv.UserID = uid
		ring.push(userEv)
		for _, sub := range userSubs {
			enqueueDropOldest(sub.ch, userEv)
		}
	}
	for uid, ring := range h.history {
		if _, ok := seen[uid]; ok {
			continue
		}
		userEv := ev
		userEv.UserID = uid
		ring.push(userEv)
	}
	return ev
}

// SubscriberCount returns the number of active subscribers for userID.
func (h *UserEventsHub) SubscriberCount(userID string) int {
	if h == nil {
		return 0
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.subs[userID])
}

// Close shuts down the hub and closes all active subscriber channels.
// Safe to call multiple times.
func (h *UserEventsHub) Close() {
	if h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return
	}
	h.closed = true
	for _, userSubs := range h.subs {
		for _, sub := range userSubs {
			close(sub.ch)
		}
	}
	h.subs = make(map[string]map[uint64]*userEventSubscriber)
	h.history = make(map[string]*userEventRing)
}

// enqueueDropOldest performs a non-blocking send onto ch, dropping the oldest
// queued event if ch is full. Caller must hold h.mu so only one writer accesses ch.
func enqueueDropOldest(ch chan UserEvent, ev UserEvent) (dropped bool) {
	select {
	case ch <- ev:
		return false
	default:
	}
	select {
	case <-ch:
		dropped = true
	default:
	}
	select {
	case ch <- ev:
	default:
		dropped = true
	}
	return dropped
}
