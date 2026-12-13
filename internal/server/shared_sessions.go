package server

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"math/big"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/rapidfuge/onzoku/internal/subsonic"
)

const (
	sharedSessionStaleTimeout = 90 * time.Second
	sharedSessionReapInterval = 30 * time.Second
	sharedSessionJoinCodeLen  = 6
	sharedSessionJoinAlphabet = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"
)

var (
	errSessionNotFound   = errors.New("session not found")
	errSessionForbidden  = errors.New("forbidden")
	errSessionBadRequest = errors.New("invalid request")
	errDeviceNotFound    = errors.New("device not found in session")
)

// AudioOutputInfo describes an audio output endpoint exposed by a client device.
type AudioOutputInfo struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	IsDefault bool   `json:"isDefault"`
}

// SessionDevice represents a device participating in a SharedSession.
type SessionDevice struct {
	DeviceID       string            `json:"deviceId"`
	Name           string            `json:"name"`
	Platform       string            `json:"platform"`
	Username       string            `json:"username"`
	AudioOutputs   []AudioOutputInfo `json:"audioOutputs"`
	ActiveOutputID string            `json:"activeOutputId"`
	IsOutputActive bool              `json:"isOutputActive"`
	Volume         float64           `json:"volume"`
	LastSeenMs     int64             `json:"lastSeenMs"`
}

// SharedSession holds the synchronized playback, queue, and device state for a session.
type SharedSession struct {
	ID                string          `json:"id"`
	Name              string          `json:"name"`
	OwnerUsername     string          `json:"ownerUsername"`
	JoinCode          string          `json:"joinCode"`
	AllowOthers       bool            `json:"allowOthers"`
	Revision          int64           `json:"revision"`
	Queue             []string        `json:"queue"`
	CurrentIndex      int             `json:"currentIndex"`
	Playing           bool            `json:"playing"`
	PositionMs        int64           `json:"positionMs"`
	PositionUpdatedAt int64           `json:"positionUpdatedAtMs"`
	Shuffle           bool            `json:"shuffle"`
	RepeatMode        string          `json:"repeatMode"`
	Devices           []SessionDevice `json:"devices"`
	CreatedAtMs       int64           `json:"createdAtMs"`
	UpdatedAtMs       int64           `json:"updatedAtMs"`
}

// LivePositionMs computes the effective playback position at nowMs (UTC unix ms).
func (s *SharedSession) LivePositionMs(nowMs int64) int64 {
	if !s.Playing {
		if s.PositionMs < 0 {
			return 0
		}
		return s.PositionMs
	}
	elapsed := nowMs - s.PositionUpdatedAt
	if elapsed < 0 {
		elapsed = 0
	}
	pos := s.PositionMs + elapsed
	if pos < 0 {
		return 0
	}
	return pos
}

func (s *SharedSession) snapshotPosition(nowMs int64) {
	s.PositionMs = s.LivePositionMs(nowMs)
	s.PositionUpdatedAt = nowMs
}

func (s *SharedSession) clone() SharedSession {
	cp := *s
	cp.Queue = make([]string, len(s.Queue))
	copy(cp.Queue, s.Queue)
	cp.Devices = make([]SessionDevice, len(s.Devices))
	for i, d := range s.Devices {
		dc := d
		dc.AudioOutputs = cloneAudioOutputs(d.AudioOutputs)
		cp.Devices[i] = dc
	}
	return cp
}

func (s *SharedSession) hasUser(username string) bool {
	for _, d := range s.Devices {
		if d.Username == username {
			return true
		}
	}
	return false
}

func (s *SharedSession) deviceIndex(deviceID string) int {
	for i := range s.Devices {
		if s.Devices[i].DeviceID == deviceID {
			return i
		}
	}
	return -1
}

func cloneAudioOutputs(in []AudioOutputInfo) []AudioOutputInfo {
	out := make([]AudioOutputInfo, len(in))
	copy(out, in)
	return out
}

func audioOutputsEqual(a, b []AudioOutputInfo) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func clampVolume(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

func normalizeRepeatMode(mode string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "", "off":
		return "off", true
	case "one":
		return "one", true
	case "all":
		return "all", true
	default:
		return "", false
	}
}

type sessionSubscriber struct {
	deviceID string
	ch       chan SharedSession
	closed   bool
}

type sessionEntry struct {
	session     *SharedSession
	subscribers map[*sessionSubscriber]struct{}
}

// CreateSessionRequest is the payload for creating or updating a shared session.
type CreateSessionRequest struct {
	Name           string            `json:"name"`
	DeviceID       string            `json:"deviceId"`
	DeviceName     string            `json:"deviceName"`
	Platform       string            `json:"platform"`
	AudioOutputs   []AudioOutputInfo `json:"audioOutputs"`
	ActiveOutputID string            `json:"activeOutputId"`
	Queue          []string          `json:"queue"`
	CurrentIndex   *int              `json:"currentIndex"`
	Playing        *bool             `json:"playing"`
	PositionMs     *int64            `json:"positionMs"`
	Shuffle        *bool             `json:"shuffle"`
	RepeatMode     string            `json:"repeatMode"`
	Volume         *float64          `json:"volume"`
	AllowOthers    *bool             `json:"allowOthers"`
}

// JoinSessionRequest is the payload for joining an existing shared session.
type JoinSessionRequest struct {
	SessionID      string            `json:"sessionId"`
	JoinCode       string            `json:"joinCode"`
	DeviceID       string            `json:"deviceId"`
	DeviceName     string            `json:"deviceName"`
	Platform       string            `json:"platform"`
	AudioOutputs   []AudioOutputInfo `json:"audioOutputs"`
	ActiveOutputID string            `json:"activeOutputId"`
	Volume         *float64          `json:"volume"`
}

// LeaveSessionRequest is the payload for leaving a shared session.
type LeaveSessionRequest struct {
	SessionID string `json:"sessionId"`
	DeviceID  string `json:"deviceId"`
}

// SessionCommandRequest is the payload for mutating playback, queue, or device state.
type SessionCommandRequest struct {
	SessionID      string            `json:"sessionId"`
	Command        string            `json:"command"`
	PositionMs     *int64            `json:"positionMs"`
	Index          *int              `json:"index"`
	FromIndex      *int              `json:"fromIndex"`
	ToIndex        *int              `json:"toIndex"`
	TrackIDs       []string          `json:"trackIds"`
	CurrentIndex   *int              `json:"currentIndex"`
	Playing        *bool             `json:"playing"`
	Mode           string            `json:"mode"`
	Shuffle        *bool             `json:"shuffle"`
	RepeatMode     string            `json:"repeatMode"`
	TargetDeviceID string            `json:"targetDeviceId"`
	Exclusive      bool              `json:"exclusive"`
	Active         bool              `json:"active"`
	AudioOutputID  string            `json:"audioOutputId"`
	Volume         *float64          `json:"volume"`
	AllowOthers    *bool             `json:"allowOthers"`
	DeviceID       string            `json:"deviceId"`
	DeviceName     string            `json:"deviceName"`
	AudioOutputs   []AudioOutputInfo `json:"audioOutputs"`
	ActiveOutputID string            `json:"activeOutputId"`
}

// SharedSessionHub manages in-memory shared sessions, stale-device reaping, and SSE fan-out.
type SharedSessionHub struct {
	mu             sync.Mutex
	sessions       map[string]*sessionEntry
	byJoinCode     map[string]string
	staleTimeoutMs int64
	now            func() time.Time

	reapStop chan struct{}
	reapOnce sync.Once
	reapWG   sync.WaitGroup
}

// NewSharedSessionHub constructs a new thread-safe SharedSessionHub.
func NewSharedSessionHub() *SharedSessionHub {
	return &SharedSessionHub{
		sessions:       make(map[string]*sessionEntry),
		byJoinCode:     make(map[string]string),
		staleTimeoutMs: sharedSessionStaleTimeout.Milliseconds(),
		now:            time.Now,
		reapStop:       make(chan struct{}),
	}
}

func (h *SharedSessionHub) nowMs() int64 {
	return h.now().UTC().UnixMilli()
}

// StartReaper runs periodic stale-device reaping until ctx is cancelled or Close is called.
func (h *SharedSessionHub) StartReaper(ctx context.Context) {
	h.reapWG.Add(1)
	go func() {
		defer h.reapWG.Done()
		ticker := time.NewTicker(sharedSessionReapInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-h.reapStop:
				return
			case <-ticker.C:
				h.Reap()
			}
		}
	}()
}

// Reap prunes stale devices (unseen > staleTimeout with no active SSE subscriber) and empty sessions.
func (h *SharedSessionHub) Reap() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.reapLocked(h.nowMs())
}

// Close stops the reaper and closes all active subscriber channels so streaming HTTP handlers exit cleanly.
func (h *SharedSessionHub) Close() {
	h.reapOnce.Do(func() {
		close(h.reapStop)
	})
	h.reapWG.Wait()

	h.mu.Lock()
	defer h.mu.Unlock()
	for _, entry := range h.sessions {
		for sub := range entry.subscribers {
			if !sub.closed {
				sub.closed = true
				close(sub.ch)
			}
			delete(entry.subscribers, sub)
		}
	}
}

func (h *SharedSessionHub) reapLocked(nowMs int64) {
	for id, entry := range h.sessions {
		activeSubs := make(map[string]bool, len(entry.subscribers))
		for sub := range entry.subscribers {
			if sub.deviceID != "" {
				activeSubs[sub.deviceID] = true
			}
		}
		kept := entry.session.Devices[:0]
		removed := false
		for _, d := range entry.session.Devices {
			if activeSubs[d.DeviceID] || nowMs-d.LastSeenMs <= h.staleTimeoutMs {
				kept = append(kept, d)
			} else {
				removed = true
			}
		}
		if !removed {
			continue
		}
		entry.session.Devices = kept
		if len(entry.session.Devices) == 0 {
			h.deleteSessionLocked(id, entry)
			continue
		}
		entry.session.Revision++
		entry.session.UpdatedAtMs = nowMs
		h.broadcastLocked(entry)
	}
}

func (h *SharedSessionHub) deleteSessionLocked(id string, entry *sessionEntry) {
	delete(h.byJoinCode, entry.session.JoinCode)
	delete(h.sessions, id)
	for sub := range entry.subscribers {
		if !sub.closed {
			sub.closed = true
			close(sub.ch)
		}
		delete(entry.subscribers, sub)
	}
}

func (h *SharedSessionHub) broadcastLocked(entry *sessionEntry) {
	if len(entry.subscribers) == 0 {
		return
	}
	snap := entry.session.clone()
	for sub := range entry.subscribers {
		if sub.closed {
			continue
		}
		select {
		case sub.ch <- snap:
		default:
			// Slow client: drop oldest queued snapshot and enqueue latest without blocking.
			select {
			case <-sub.ch:
			default:
			}
			select {
			case sub.ch <- snap:
			default:
			}
		}
	}
}

func (h *SharedSessionHub) generateJoinCodeLocked() (string, error) {
	maxIdx := big.NewInt(int64(len(sharedSessionJoinAlphabet)))
	for attempt := 0; attempt < 32; attempt++ {
		buf := make([]byte, sharedSessionJoinCodeLen)
		for i := range buf {
			n, err := rand.Int(rand.Reader, maxIdx)
			if err != nil {
				return "", err
			}
			buf[i] = sharedSessionJoinAlphabet[n.Int64()]
		}
		code := string(buf)
		if _, exists := h.byJoinCode[code]; !exists {
			return code, nil
		}
	}
	return "", fmt.Errorf("failed to generate unique join code")
}

// ListForUser returns all sessions owned by username or where username is a joined member.
func (h *SharedSessionHub) ListForUser(username string) ([]SharedSession, int64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	nowMs := h.nowMs()
	h.reapLocked(nowMs)

	out := make([]SharedSession, 0)
	for _, entry := range h.sessions {
		if entry.session.OwnerUsername == username || entry.session.hasUser(username) {
			out = append(out, entry.session.clone())
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].UpdatedAtMs != out[j].UpdatedAtMs {
			return out[i].UpdatedAtMs > out[j].UpdatedAtMs
		}
		return out[i].ID < out[j].ID
	})
	return out, nowMs
}

// Create creates a new shared session or updates an existing session owned by username on deviceId.
func (h *SharedSessionHub) Create(username string, req CreateSessionRequest) (SharedSession, int64, error) {
	deviceID := strings.TrimSpace(req.DeviceID)
	if deviceID == "" {
		return SharedSession{}, 0, fmt.Errorf("%w: deviceId is required", errSessionBadRequest)
	}
	repeatMode, ok := normalizeRepeatMode(req.RepeatMode)
	if !ok {
		return SharedSession{}, 0, fmt.Errorf("%w: invalid repeatMode", errSessionBadRequest)
	}

	h.mu.Lock()
	defer h.mu.Unlock()
	nowMs := h.nowMs()
	h.reapLocked(nowMs)

	vol := 1.0
	if req.Volume != nil {
		vol = clampVolume(*req.Volume)
	}
	deviceName := strings.TrimSpace(req.DeviceName)
	if deviceName == "" {
		deviceName = deviceID
	}

	// If this device already owns a session, update it in place.
	for _, entry := range h.sessions {
		if entry.session.OwnerUsername != username {
			continue
		}
		idx := entry.session.deviceIndex(deviceID)
		if idx < 0 {
			continue
		}
		sess := entry.session
		if name := strings.TrimSpace(req.Name); name != "" {
			sess.Name = name
		}
		if req.AllowOthers != nil {
			sess.AllowOthers = *req.AllowOthers
		}
		if req.Queue != nil {
			sess.Queue = make([]string, len(req.Queue))
			copy(sess.Queue, req.Queue)
			if len(sess.Queue) == 0 {
				sess.CurrentIndex = 0
				sess.Playing = false
			} else if sess.CurrentIndex >= len(sess.Queue) {
				sess.CurrentIndex = len(sess.Queue) - 1
			}
		}
		if req.CurrentIndex != nil {
			if len(sess.Queue) == 0 {
				sess.CurrentIndex = 0
			} else {
				ci := *req.CurrentIndex
				if ci < 0 {
					ci = 0
				}
				if ci >= len(sess.Queue) {
					ci = len(sess.Queue) - 1
				}
				sess.CurrentIndex = ci
			}
		}
		if req.PositionMs != nil {
			pos := *req.PositionMs
			if pos < 0 {
				pos = 0
			}
			sess.PositionMs = pos
			sess.PositionUpdatedAt = nowMs
		}
		if req.Playing != nil {
			sess.snapshotPosition(nowMs)
			sess.Playing = *req.Playing && len(sess.Queue) > 0
		}
		if req.Shuffle != nil {
			sess.Shuffle = *req.Shuffle
		}
		if strings.TrimSpace(req.RepeatMode) != "" {
			sess.RepeatMode = repeatMode
		}

		d := &sess.Devices[idx]
		d.Name = deviceName
		if p := strings.TrimSpace(req.Platform); p != "" {
			d.Platform = p
		}
		if req.AudioOutputs != nil {
			d.AudioOutputs = cloneAudioOutputs(req.AudioOutputs)
		}
		if req.ActiveOutputID != "" {
			d.ActiveOutputID = req.ActiveOutputID
		}
		d.IsOutputActive = true
		if req.Volume != nil {
			d.Volume = vol
		}
		d.LastSeenMs = nowMs

		sess.Revision++
		sess.UpdatedAtMs = nowMs
		h.broadcastLocked(entry)
		return sess.clone(), nowMs, nil
	}

	joinCode, err := h.generateJoinCodeLocked()
	if err != nil {
		return SharedSession{}, nowMs, err
	}

	queue := make([]string, len(req.Queue))
	copy(queue, req.Queue)

	curIdx := 0
	if req.CurrentIndex != nil && len(queue) > 0 {
		curIdx = *req.CurrentIndex
		if curIdx < 0 {
			curIdx = 0
		}
		if curIdx >= len(queue) {
			curIdx = len(queue) - 1
		}
	}

	playing := false
	if req.Playing != nil && len(queue) > 0 {
		playing = *req.Playing
	}

	var posMs int64
	if req.PositionMs != nil && *req.PositionMs > 0 {
		posMs = *req.PositionMs
	}

	shuffle := false
	if req.Shuffle != nil {
		shuffle = *req.Shuffle
	}

	allowOthers := false
	if req.AllowOthers != nil {
		allowOthers = *req.AllowOthers
	}

	sessName := strings.TrimSpace(req.Name)
	if sessName == "" {
		sessName = deviceName
	}

	sess := &SharedSession{
		ID:                subsonic.GenerateID(),
		Name:              sessName,
		OwnerUsername:     username,
		JoinCode:          joinCode,
		AllowOthers:       allowOthers,
		Revision:          1,
		Queue:             queue,
		CurrentIndex:      curIdx,
		Playing:           playing,
		PositionMs:        posMs,
		PositionUpdatedAt: nowMs,
		Shuffle:           shuffle,
		RepeatMode:        repeatMode,
		Devices: []SessionDevice{
			{
				DeviceID:       deviceID,
				Name:           deviceName,
				Platform:       strings.TrimSpace(req.Platform),
				Username:       username,
				AudioOutputs:   cloneAudioOutputs(req.AudioOutputs),
				ActiveOutputID: req.ActiveOutputID,
				IsOutputActive: true,
				Volume:         vol,
				LastSeenMs:     nowMs,
			},
		},
		CreatedAtMs: nowMs,
		UpdatedAtMs: nowMs,
	}

	entry := &sessionEntry{
		session:     sess,
		subscribers: make(map[*sessionSubscriber]struct{}),
	}
	h.sessions[sess.ID] = entry
	h.byJoinCode[sess.JoinCode] = sess.ID

	return sess.clone(), nowMs, nil
}

// Join adds (or updates) a device on an existing session by sessionId or joinCode.
func (h *SharedSessionHub) Join(username string, req JoinSessionRequest) (SharedSession, int64, error) {
	deviceID := strings.TrimSpace(req.DeviceID)
	if deviceID == "" {
		return SharedSession{}, 0, fmt.Errorf("%w: deviceId is required", errSessionBadRequest)
	}
	sessionID := strings.TrimSpace(req.SessionID)
	joinCode := strings.ToUpper(strings.TrimSpace(req.JoinCode))
	if sessionID == "" && joinCode == "" {
		return SharedSession{}, 0, fmt.Errorf("%w: sessionId or joinCode is required", errSessionBadRequest)
	}

	h.mu.Lock()
	defer h.mu.Unlock()
	nowMs := h.nowMs()
	h.reapLocked(nowMs)

	var entry *sessionEntry
	if sessionID != "" {
		entry = h.sessions[sessionID]
	} else {
		if id, ok := h.byJoinCode[joinCode]; ok {
			entry = h.sessions[id]
		}
	}
	if entry == nil {
		return SharedSession{}, nowMs, errSessionNotFound
	}

	sess := entry.session
	if sess.OwnerUsername != username && !sess.AllowOthers {
		return SharedSession{}, nowMs, errSessionForbidden
	}

	deviceName := strings.TrimSpace(req.DeviceName)
	if deviceName == "" {
		deviceName = deviceID
	}

	if idx := sess.deviceIndex(deviceID); idx >= 0 {
		d := &sess.Devices[idx]
		if d.Username != username && sess.OwnerUsername != username {
			return SharedSession{}, nowMs, errSessionForbidden
		}
		if strings.TrimSpace(req.DeviceName) != "" {
			d.Name = deviceName
		}
		if p := strings.TrimSpace(req.Platform); p != "" {
			d.Platform = p
		}
		if req.AudioOutputs != nil {
			d.AudioOutputs = cloneAudioOutputs(req.AudioOutputs)
		}
		if req.ActiveOutputID != "" {
			d.ActiveOutputID = req.ActiveOutputID
		}
		if req.Volume != nil {
			d.Volume = clampVolume(*req.Volume)
		}
		d.LastSeenMs = nowMs
	} else {
		vol := 1.0
		if req.Volume != nil {
			vol = clampVolume(*req.Volume)
		}
		sess.Devices = append(sess.Devices, SessionDevice{
			DeviceID:       deviceID,
			Name:           deviceName,
			Platform:       strings.TrimSpace(req.Platform),
			Username:       username,
			AudioOutputs:   cloneAudioOutputs(req.AudioOutputs),
			ActiveOutputID: req.ActiveOutputID,
			IsOutputActive: false,
			Volume:         vol,
			LastSeenMs:     nowMs,
		})
	}

	sess.Revision++
	sess.UpdatedAtMs = nowMs
	h.broadcastLocked(entry)
	return sess.clone(), nowMs, nil
}

// Leave removes a device from a session and deletes the session if no devices remain.
func (h *SharedSessionHub) Leave(username string, req LeaveSessionRequest) (*SharedSession, bool, int64, error) {
	sessionID := strings.TrimSpace(req.SessionID)
	deviceID := strings.TrimSpace(req.DeviceID)
	if sessionID == "" || deviceID == "" {
		return nil, false, 0, fmt.Errorf("%w: sessionId and deviceId are required", errSessionBadRequest)
	}

	h.mu.Lock()
	defer h.mu.Unlock()
	nowMs := h.nowMs()
	h.reapLocked(nowMs)

	entry := h.sessions[sessionID]
	if entry == nil {
		return nil, false, nowMs, errSessionNotFound
	}
	sess := entry.session
	idx := sess.deviceIndex(deviceID)
	if idx < 0 {
		return nil, false, nowMs, errDeviceNotFound
	}
	if sess.Devices[idx].Username != username && sess.OwnerUsername != username {
		return nil, false, nowMs, errSessionForbidden
	}

	sess.Devices = append(sess.Devices[:idx], sess.Devices[idx+1:]...)
	if len(sess.Devices) == 0 {
		h.deleteSessionLocked(sessionID, entry)
		return nil, true, nowMs, nil
	}

	sess.Revision++
	sess.UpdatedAtMs = nowMs
	h.broadcastLocked(entry)
	snap := sess.clone()
	return &snap, false, nowMs, nil
}

// ExecuteCommand applies a playback, queue, output, volume, shareability, or heartbeat command.
func (h *SharedSessionHub) ExecuteCommand(username string, req SessionCommandRequest) (SharedSession, int64, error) {
	sessionID := strings.TrimSpace(req.SessionID)
	cmd := strings.TrimSpace(req.Command)
	if sessionID == "" || cmd == "" {
		return SharedSession{}, 0, fmt.Errorf("%w: sessionId and command are required", errSessionBadRequest)
	}

	h.mu.Lock()
	defer h.mu.Unlock()
	nowMs := h.nowMs()
	h.reapLocked(nowMs)

	entry := h.sessions[sessionID]
	if entry == nil {
		return SharedSession{}, nowMs, errSessionNotFound
	}
	sess := entry.session
	if sess.OwnerUsername != username && !sess.hasUser(username) {
		return SharedSession{}, nowMs, errSessionForbidden
	}

	broadcast := true

	switch cmd {
	case "play":
		sess.snapshotPosition(nowMs)
		sess.Playing = len(sess.Queue) > 0

	case "pause":
		sess.snapshotPosition(nowMs)
		sess.Playing = false

	case "toggle":
		sess.snapshotPosition(nowMs)
		if sess.Playing {
			sess.Playing = false
		} else {
			sess.Playing = len(sess.Queue) > 0
		}

	case "seek":
		if req.PositionMs == nil {
			return SharedSession{}, nowMs, fmt.Errorf("%w: positionMs is required", errSessionBadRequest)
		}
		pos := *req.PositionMs
		if pos < 0 {
			pos = 0
		}
		sess.PositionMs = pos
		sess.PositionUpdatedAt = nowMs

	case "next":
		if len(sess.Queue) == 0 {
			sess.CurrentIndex = 0
			sess.PositionMs = 0
			sess.PositionUpdatedAt = nowMs
			sess.Playing = false
		} else if sess.CurrentIndex+1 < len(sess.Queue) {
			sess.CurrentIndex++
			sess.PositionMs = 0
			sess.PositionUpdatedAt = nowMs
		} else if sess.RepeatMode == "all" {
			sess.CurrentIndex = 0
			sess.PositionMs = 0
			sess.PositionUpdatedAt = nowMs
		} else {
			sess.CurrentIndex = len(sess.Queue) - 1
			sess.PositionMs = 0
			sess.PositionUpdatedAt = nowMs
			sess.Playing = false
		}

	case "previous":
		if len(sess.Queue) == 0 {
			sess.CurrentIndex = 0
			sess.PositionMs = 0
			sess.PositionUpdatedAt = nowMs
			sess.Playing = false
		} else if sess.CurrentIndex > 0 {
			sess.CurrentIndex--
			sess.PositionMs = 0
			sess.PositionUpdatedAt = nowMs
		} else if sess.RepeatMode == "all" {
			sess.CurrentIndex = len(sess.Queue) - 1
			sess.PositionMs = 0
			sess.PositionUpdatedAt = nowMs
		} else {
			sess.CurrentIndex = 0
			sess.PositionMs = 0
			sess.PositionUpdatedAt = nowMs
		}

	case "jump":
		if req.Index == nil || *req.Index < 0 || *req.Index >= len(sess.Queue) {
			return SharedSession{}, nowMs, fmt.Errorf("%w: index out of range", errSessionBadRequest)
		}
		sess.CurrentIndex = *req.Index
		sess.PositionMs = 0
		sess.PositionUpdatedAt = nowMs

	case "setQueue":
		queue := make([]string, len(req.TrackIDs))
		copy(queue, req.TrackIDs)
		sess.Queue = queue
		if len(queue) == 0 {
			sess.CurrentIndex = 0
			sess.Playing = false
			sess.PositionMs = 0
			sess.PositionUpdatedAt = nowMs
		} else {
			idx := 0
			if req.CurrentIndex != nil {
				idx = *req.CurrentIndex
			}
			if idx < 0 {
				idx = 0
			}
			if idx >= len(queue) {
				idx = len(queue) - 1
			}
			sess.CurrentIndex = idx
			if req.Playing != nil {
				sess.Playing = *req.Playing
			}
			if req.PositionMs != nil && *req.PositionMs > 0 {
				sess.PositionMs = *req.PositionMs
			} else {
				sess.PositionMs = 0
			}
			sess.PositionUpdatedAt = nowMs
		}

	case "enqueue":
		mode := strings.ToLower(strings.TrimSpace(req.Mode))
		if mode != "" && mode != "next" && mode != "end" {
			return SharedSession{}, nowMs, fmt.Errorf("%w: mode must be 'next' or 'end'", errSessionBadRequest)
		}
		if len(req.TrackIDs) > 0 {
			if len(sess.Queue) == 0 {
				sess.Queue = make([]string, len(req.TrackIDs))
				copy(sess.Queue, req.TrackIDs)
				sess.CurrentIndex = 0
			} else if mode == "next" {
				insertAt := sess.CurrentIndex + 1
				if insertAt > len(sess.Queue) {
					insertAt = len(sess.Queue)
				}
				nextQueue := make([]string, 0, len(sess.Queue)+len(req.TrackIDs))
				nextQueue = append(nextQueue, sess.Queue[:insertAt]...)
				nextQueue = append(nextQueue, req.TrackIDs...)
				nextQueue = append(nextQueue, sess.Queue[insertAt:]...)
				sess.Queue = nextQueue
			} else {
				sess.Queue = append(sess.Queue, req.TrackIDs...)
			}
		}

	case "removeAt":
		if req.Index == nil || *req.Index < 0 || *req.Index >= len(sess.Queue) {
			return SharedSession{}, nowMs, fmt.Errorf("%w: index out of range", errSessionBadRequest)
		}
		idx := *req.Index
		sess.Queue = append(sess.Queue[:idx], sess.Queue[idx+1:]...)
		if len(sess.Queue) == 0 {
			sess.CurrentIndex = 0
			sess.Playing = false
			sess.PositionMs = 0
			sess.PositionUpdatedAt = nowMs
		} else if idx < sess.CurrentIndex {
			sess.CurrentIndex--
		} else if idx == sess.CurrentIndex {
			sess.PositionMs = 0
			sess.PositionUpdatedAt = nowMs
			if sess.CurrentIndex >= len(sess.Queue) {
				sess.CurrentIndex = len(sess.Queue) - 1
			}
		}

	case "move":
		if req.FromIndex == nil || req.ToIndex == nil ||
			*req.FromIndex < 0 || *req.FromIndex >= len(sess.Queue) ||
			*req.ToIndex < 0 || *req.ToIndex >= len(sess.Queue) {
			return SharedSession{}, nowMs, fmt.Errorf("%w: fromIndex/toIndex out of range", errSessionBadRequest)
		}
		from, to := *req.FromIndex, *req.ToIndex
		if from != to {
			item := sess.Queue[from]
			without := append(sess.Queue[:from], sess.Queue[from+1:]...)
			moved := make([]string, 0, len(without)+1)
			moved = append(moved, without[:to]...)
			moved = append(moved, item)
			moved = append(moved, without[to:]...)
			sess.Queue = moved

			switch {
			case sess.CurrentIndex == from:
				sess.CurrentIndex = to
			case from < sess.CurrentIndex && sess.CurrentIndex <= to:
				sess.CurrentIndex--
			case to <= sess.CurrentIndex && sess.CurrentIndex < from:
				sess.CurrentIndex++
			}
		}

	case "clearQueue":
		sess.Queue = make([]string, 0)
		sess.CurrentIndex = 0
		sess.Playing = false
		sess.PositionMs = 0
		sess.PositionUpdatedAt = nowMs

	case "setShuffle":
		if req.Shuffle == nil {
			return SharedSession{}, nowMs, fmt.Errorf("%w: shuffle is required", errSessionBadRequest)
		}
		sess.Shuffle = *req.Shuffle

	case "setRepeat":
		mode, ok := normalizeRepeatMode(req.RepeatMode)
		if !ok || strings.TrimSpace(req.RepeatMode) == "" {
			return SharedSession{}, nowMs, fmt.Errorf("%w: repeatMode must be 'off', 'one', or 'all'", errSessionBadRequest)
		}
		sess.RepeatMode = mode

	case "setOutput":
		targetID := strings.TrimSpace(req.TargetDeviceID)
		if targetID == "" {
			return SharedSession{}, nowMs, fmt.Errorf("%w: targetDeviceId is required", errSessionBadRequest)
		}
		idx := sess.deviceIndex(targetID)
		if idx < 0 {
			return SharedSession{}, nowMs, errDeviceNotFound
		}
		sess.snapshotPosition(nowMs)
		if req.Exclusive {
			for i := range sess.Devices {
				sess.Devices[i].IsOutputActive = (sess.Devices[i].DeviceID == targetID)
			}
		} else {
			sess.Devices[idx].IsOutputActive = req.Active
		}
		if req.AudioOutputID != "" {
			sess.Devices[idx].ActiveOutputID = req.AudioOutputID
		}

	case "setDeviceVolume":
		targetID := strings.TrimSpace(req.TargetDeviceID)
		if targetID == "" || req.Volume == nil {
			return SharedSession{}, nowMs, fmt.Errorf("%w: targetDeviceId and volume are required", errSessionBadRequest)
		}
		idx := sess.deviceIndex(targetID)
		if idx < 0 {
			return SharedSession{}, nowMs, errDeviceNotFound
		}
		sess.Devices[idx].Volume = clampVolume(*req.Volume)

	case "setShareable":
		if sess.OwnerUsername != username {
			return SharedSession{}, nowMs, errSessionForbidden
		}
		if req.AllowOthers == nil {
			return SharedSession{}, nowMs, fmt.Errorf("%w: allowOthers is required", errSessionBadRequest)
		}
		sess.AllowOthers = *req.AllowOthers

	case "heartbeat":
		deviceID := strings.TrimSpace(req.DeviceID)
		if deviceID == "" {
			return SharedSession{}, nowMs, fmt.Errorf("%w: deviceId is required", errSessionBadRequest)
		}
		idx := sess.deviceIndex(deviceID)
		if idx < 0 {
			return SharedSession{}, nowMs, errDeviceNotFound
		}
		d := &sess.Devices[idx]
		if d.Username != username && sess.OwnerUsername != username {
			return SharedSession{}, nowMs, errSessionForbidden
		}
		d.LastSeenMs = nowMs
		changed := false
		if name := strings.TrimSpace(req.DeviceName); name != "" && name != d.Name {
			d.Name = name
			changed = true
		}
		if req.AudioOutputs != nil && !audioOutputsEqual(d.AudioOutputs, req.AudioOutputs) {
			d.AudioOutputs = cloneAudioOutputs(req.AudioOutputs)
			changed = true
		}
		if req.ActiveOutputID != "" && req.ActiveOutputID != d.ActiveOutputID {
			d.ActiveOutputID = req.ActiveOutputID
			changed = true
		}
		broadcast = changed

	default:
		return SharedSession{}, nowMs, fmt.Errorf("%w: unknown command %q", errSessionBadRequest, cmd)
	}

	if broadcast {
		sess.Revision++
		sess.UpdatedAtMs = nowMs
		h.broadcastLocked(entry)
	}
	return sess.clone(), nowMs, nil
}

// Subscribe registers an SSE subscriber for a session and returns the initial snapshot,
// update channel, unsubscribe callback, and serverNowMs.
func (h *SharedSessionHub) Subscribe(sessionID, username, deviceID string) (SharedSession, <-chan SharedSession, func(), int64, error) {
	sessionID = strings.TrimSpace(sessionID)
	deviceID = strings.TrimSpace(deviceID)
	if sessionID == "" {
		return SharedSession{}, nil, nil, 0, fmt.Errorf("%w: sessionId is required", errSessionBadRequest)
	}

	h.mu.Lock()
	defer h.mu.Unlock()
	nowMs := h.nowMs()
	h.reapLocked(nowMs)

	entry := h.sessions[sessionID]
	if entry == nil {
		return SharedSession{}, nil, nil, nowMs, errSessionNotFound
	}
	sess := entry.session
	if sess.OwnerUsername != username && !sess.hasUser(username) {
		return SharedSession{}, nil, nil, nowMs, errSessionForbidden
	}

	if deviceID != "" {
		if idx := sess.deviceIndex(deviceID); idx >= 0 && sess.Devices[idx].Username == username {
			sess.Devices[idx].LastSeenMs = nowMs
		}
	}

	sub := &sessionSubscriber{
		deviceID: deviceID,
		ch:       make(chan SharedSession, 16),
	}
	entry.subscribers[sub] = struct{}{}

	var unsubOnce sync.Once
	unsub := func() {
		unsubOnce.Do(func() {
			h.mu.Lock()
			defer h.mu.Unlock()
			if cur, ok := h.sessions[sessionID]; ok {
				delete(cur.subscribers, sub)
			}
		})
	}

	return sess.clone(), sub.ch, unsub, nowMs, nil
}

// TouchDevice refreshes LastSeenMs for a device during active SSE ping intervals.
func (h *SharedSessionHub) TouchDevice(sessionID, username, deviceID string) int64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	nowMs := h.nowMs()
	if deviceID == "" {
		return nowMs
	}
	if entry := h.sessions[sessionID]; entry != nil {
		if idx := entry.session.deviceIndex(deviceID); idx >= 0 && entry.session.Devices[idx].Username == username {
			entry.session.Devices[idx].LastSeenMs = nowMs
		}
	}
	return nowMs
}
