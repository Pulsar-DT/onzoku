package server

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/pulsar-dt/onzoku/internal/subsonic"
)

const (
	sharedSessionStaleTimeout = 90 * time.Second
	sharedSessionReapInterval = 30 * time.Second
	sharedSessionJoinCodeLen  = 6
	sharedSessionJoinAlphabet = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"

	GuestAccessListen  = "listen"
	GuestAccessControl = "control"
	GuestAccessQueue   = "queue"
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
	IsGuest        bool              `json:"isGuest"`
	AudioOutputs   []AudioOutputInfo `json:"audioOutputs"`
	ActiveOutputID string            `json:"activeOutputId"`
	IsOutputActive bool              `json:"isOutputActive"`
	Volume         float64           `json:"volume"`
	LastSeenMs     int64             `json:"lastSeenMs"`
	RttMs          int64             `json:"rttMs,omitempty"`
}

// SharedSession holds the synchronized playback, queue, and device state for a session.
type SharedSession struct {
	ID                string          `json:"id"`
	Name              string          `json:"name"`
	OwnerUsername     string          `json:"ownerUsername"`
	JoinCode          string          `json:"joinCode"`
	AllowOthers       bool            `json:"allowOthers"`
	GuestAccess       string          `json:"guestAccess"`
	ShowInDiscordRPC  bool            `json:"showInDiscordRpc"`
	Revision          int64           `json:"revision"`
	Queue             []string        `json:"queue"`
	CurrentIndex      int             `json:"currentIndex"`
	Playing           bool            `json:"playing"`
	PositionMs          int64           `json:"positionMs"`
	PositionUpdatedAt   int64           `json:"positionUpdatedAtMs"`
	StartAtMs           int64           `json:"startAtMs,omitempty"`
	SeekRevision        int64           `json:"seekRevision,omitempty"`
	LastCommandDeviceID string          `json:"lastCommandDeviceId,omitempty"`
	Shuffle             bool            `json:"shuffle"`
	RepeatMode        string          `json:"repeatMode"`
	Devices           []SessionDevice `json:"devices"`
	IsFederated       bool            `json:"isFederated,omitempty"`
	RemoteServer      string          `json:"remoteServer,omitempty"`
	RemoteDeviceCount int             `json:"remoteDeviceCount,omitempty"`
	PublicURL         string          `json:"publicUrl,omitempty"`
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
	if s.StartAtMs > 0 {
		if nowMs < s.StartAtMs {
			if s.PositionMs < 0 {
				return 0
			}
			return s.PositionMs
		}
		anchor := s.StartAtMs
		if s.PositionUpdatedAt > anchor {
			anchor = s.PositionUpdatedAt
		}
		elapsed := nowMs - anchor
		if elapsed < 0 {
			elapsed = 0
		}
		pos := s.PositionMs + elapsed
		if pos < 0 {
			return 0
		}
		return pos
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
	if !s.Playing {
		if s.PositionMs < 0 {
			s.PositionMs = 0
		}
		s.StartAtMs = 0
		s.PositionUpdatedAt = nowMs
		return
	}
	if s.StartAtMs > 0 {
		if nowMs < s.StartAtMs {
			if s.PositionMs < 0 {
				s.PositionMs = 0
			}
			s.PositionUpdatedAt = nowMs
			return
		}
		anchor := s.StartAtMs
		if s.PositionUpdatedAt > anchor {
			anchor = s.PositionUpdatedAt
		}
		elapsed := nowMs - anchor
		if elapsed < 0 {
			elapsed = 0
		}
		s.PositionMs += elapsed
		if s.PositionMs < 0 {
			s.PositionMs = 0
		}
		s.PositionUpdatedAt = nowMs
		s.StartAtMs = 0
		return
	}
	s.PositionMs = s.LivePositionMs(nowMs)
	s.PositionUpdatedAt = nowMs
}

func syncLeadMsLocked(s *SharedSession) int64 {
	isFederated := s.IsFederated || s.RemoteDeviceCount > 0
	if !isFederated {
		for _, d := range s.Devices {
			if d.Platform == "onzoku-federation" {
				isFederated = true
				break
			}
		}
	}
	activeOutputs := 0
	for _, d := range s.Devices {
		if d.IsOutputActive {
			activeOutputs++
		}
	}
	if activeOutputs <= 1 && !isFederated {
		return 0
	}
	var maxRttMs int64
	for _, d := range s.Devices {
		if d.RttMs > maxRttMs {
			maxRttMs = d.RttMs
		}
	}
	if maxRttMs > 0 {
		lead := maxRttMs + 80
		if isFederated {
			lead += 100
			if lead < 150 {
				return 150
			}
			if lead > 1500 {
				return 1500
			}
			return lead
		}
		if lead < 100 {
			return 100
		}
		if lead > 1200 {
			return 1200
		}
		return lead
	}
	if isFederated {
		return 400
	}
	return 250
}

func scheduleStartAtLocked(s *SharedSession, nowMs int64) {
	if !s.Playing {
		s.StartAtMs = 0
		return
	}
	if lead := syncLeadMsLocked(s); lead > 0 {
		s.StartAtMs = nowMs + lead
	} else {
		s.StartAtMs = 0
	}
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
		if !d.IsGuest && d.Username == username {
			return true
		}
	}
	return false
}

func (s *SharedSession) hasMember(username string) bool {
	if s.IsFederated {
		return s.hasUser(username)
	}
	return s.OwnerUsername == username || s.hasUser(username)
}

func (s *SharedSession) deviceIndex(deviceID string) int {
	for i := range s.Devices {
		if s.Devices[i].DeviceID == deviceID {
			return i
		}
	}
	return -1
}

func filterNonEmptyTrackIDs(ids []string) []string {
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		if trimmed := strings.TrimSpace(id); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

func pruneTrackOwnersLocked(entry *sessionEntry) {
	if entry == nil || len(entry.trackOwners) == 0 {
		return
	}
	if len(entry.session.Queue) == 0 {
		clear(entry.trackOwners)
		return
	}
	present := make(map[string]struct{}, len(entry.session.Queue))
	for _, tid := range entry.session.Queue {
		present[tid] = struct{}{}
	}
	for tid := range entry.trackOwners {
		if _, ok := present[tid]; !ok {
			delete(entry.trackOwners, tid)
		}
	}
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

func clampRttMs(v int64) int64 {
	if v < 0 {
		return 0
	}
	if v > 5000 {
		return 5000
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

func normalizeGuestAccess(access string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(access)) {
	case "", GuestAccessListen:
		return GuestAccessListen, true
	case GuestAccessControl:
		return GuestAccessControl, true
	case GuestAccessQueue:
		return GuestAccessQueue, true
	default:
		return "", false
	}
}

func guestCommandAllowed(tier, cmd string) (allowed bool, known bool) {
	if tier == "" {
		tier = GuestAccessListen
	}
	switch cmd {
	case "heartbeat", "setOutput", "setDeviceVolume":
		return true, true
	case "play", "pause", "toggle", "seek", "next", "previous", "jump",
		"removeAt", "move", "setShuffle", "setRepeat":
		return tier == GuestAccessControl || tier == GuestAccessQueue, true
	case "enqueue", "setQueue", "clearQueue":
		return tier == GuestAccessQueue, true
	case "setShareable", "setDiscordRpc":
		return false, true
	default:
		return false, false
	}
}

func constantTimeEqual(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

func generateGuestToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

type sessionSubscriber struct {
	username string
	deviceID string
	isGuest  bool
	ch       chan SharedSession
	closed   bool
}

type sessionEntry struct {
	session       *SharedSession
	subscribers   map[*sessionSubscriber]struct{}
	guestTokens   map[string]string
	trackOwners   map[string]string
	lastRemoteRev int64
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
	AllowOthers      *bool             `json:"allowOthers"`
	GuestAccess      string            `json:"guestAccess"`
	ShowInDiscordRPC *bool             `json:"showInDiscordRpc"`
}

// JoinSessionRequest is the payload for joining an existing shared session.
type JoinSessionRequest struct {
	SessionID      string            `json:"sessionId"`
	JoinCode       string            `json:"joinCode"`
	Code           string            `json:"code"`
	RemoteServer   string            `json:"remoteServer"`
	DeviceID       string            `json:"deviceId"`
	DeviceName     string            `json:"deviceName"`
	Platform       string            `json:"platform"`
	AudioOutputs   []AudioOutputInfo `json:"audioOutputs"`
	ActiveOutputID string            `json:"activeOutputId"`
	Volume         *float64          `json:"volume"`
	RttMs          int64             `json:"rttMs,omitempty"`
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
	AllowOthers      *bool             `json:"allowOthers"`
	GuestAccess      string            `json:"guestAccess"`
	ShowInDiscordRPC *bool             `json:"showInDiscordRpc"`
	DeviceID         string            `json:"deviceId"`
	DeviceName     string            `json:"deviceName"`
	AudioOutputs   []AudioOutputInfo `json:"audioOutputs"`
	ActiveOutputID string            `json:"activeOutputId"`
	RttMs          int64             `json:"rttMs,omitempty"`
}

// GuestJoinRequest is the payload for an unauthenticated guest joining a shared session by code.
type GuestJoinRequest struct {
	Code           string            `json:"code"`
	JoinCode       string            `json:"joinCode"`
	DeviceID       string            `json:"deviceId"`
	DeviceName     string            `json:"deviceName"`
	Platform       string            `json:"platform"`
	AudioOutputs   []AudioOutputInfo `json:"audioOutputs"`
	ActiveOutputID string            `json:"activeOutputId"`
	Volume         *float64          `json:"volume"`
	RttMs          int64             `json:"rttMs,omitempty"`
	GuestToken     string            `json:"guestToken,omitempty"`
}

// SessionTrackSource describes a peer server that owns a guest-contributed track.
type SessionTrackSource struct {
	ServerURL string `json:"serverUrl"`
	SessionID string `json:"sessionId"`
	Token     string `json:"token"`
	TrackID   string `json:"trackId"`
}

// GuestCommandRequest is the payload for a guest issuing a session command.
type GuestCommandRequest struct {
	SessionCommandRequest
	Code         string                        `json:"code"`
	JoinCode     string                        `json:"joinCode"`
	GuestToken   string                        `json:"guestToken"`
	TrackSources map[string]SessionTrackSource `json:"trackSources,omitempty"`
}

// GuestLeaveRequest is the payload for a guest leaving a shared session.
type GuestLeaveRequest struct {
	SessionID  string `json:"sessionId"`
	DeviceID   string `json:"deviceId"`
	Code       string `json:"code"`
	JoinCode   string `json:"joinCode"`
	GuestToken string `json:"guestToken"`
}

// SharedSessionHub manages in-memory shared sessions, stale-device reaping, and SSE fan-out.
type SharedSessionHub struct {
	mu             sync.Mutex
	closed         bool
	sessions       map[string]*sessionEntry
	byJoinCode     map[string]string
	staleTimeoutMs   int64
	now              func() time.Time
	onSessionDeleted func(sessionID string)
	onSessionUpdated func(snap SharedSession)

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

// SetOnSessionDeleted registers a callback invoked (outside the hub lock) when a session is removed.
func (h *SharedSessionHub) SetOnSessionDeleted(fn func(sessionID string)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.onSessionDeleted = fn
}

// SetOnSessionUpdated registers a callback invoked (outside the hub lock) when a session's state changes.
func (h *SharedSessionHub) SetOnSessionUpdated(fn func(snap SharedSession)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.onSessionUpdated = fn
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
	h.closed = true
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

// RenameUser updates OwnerUsername and any non-guest device Username matching oldUsername,
// broadcasting the updated state to subscribers.
func (h *SharedSessionHub) RenameUser(oldUsername, newUsername string) {
	if oldUsername == "" || newUsername == "" || oldUsername == newUsername {
		return
	}

	var notifyUpdated func(SharedSession)
	var updatedSnaps []SharedSession

	h.mu.Lock()
	nowMs := h.nowMs()
	notifyUpdated = h.onSessionUpdated
	for _, entry := range h.sessions {
		changed := false
		if !entry.session.IsFederated && entry.session.OwnerUsername == oldUsername {
			entry.session.OwnerUsername = newUsername
			changed = true
		}
		for i := range entry.session.Devices {
			if !entry.session.Devices[i].IsGuest && entry.session.Devices[i].Username == oldUsername {
				entry.session.Devices[i].Username = newUsername
				changed = true
			}
		}
		for sub := range entry.subscribers {
			if !sub.isGuest && sub.username == oldUsername {
				sub.username = newUsername
			}
		}
		for tid, owner := range entry.trackOwners {
			if owner == oldUsername {
				entry.trackOwners[tid] = newUsername
			}
		}
		if changed {
			entry.session.Revision++
			entry.session.UpdatedAtMs = nowMs
			h.broadcastLocked(entry)
			if notifyUpdated != nil {
				updatedSnaps = append(updatedSnaps, entry.session.clone())
			}
		}
	}
	h.mu.Unlock()

	if notifyUpdated != nil {
		for _, snap := range updatedSnaps {
			notifyUpdated(snap)
		}
	}
}

// RemoveUser closes sessions owned by username and removes any non-guest devices belonging to username.
func (h *SharedSessionHub) RemoveUser(username string) {
	if username == "" {
		return
	}

	var notifyDeleted func(string)
	var notifyUpdated func(SharedSession)
	var deletedIDs []string
	var updatedSnaps []SharedSession

	h.mu.Lock()
	nowMs := h.nowMs()
	notifyDeleted = h.onSessionDeleted
	notifyUpdated = h.onSessionUpdated

	for id, entry := range h.sessions {
		if !entry.session.IsFederated && entry.session.OwnerUsername == username {
			h.deleteSessionLocked(id, entry)
			if notifyDeleted != nil {
				deletedIDs = append(deletedIDs, id)
			}
			continue
		}

		kept := entry.session.Devices[:0]
		removedDeviceIDs := make(map[string]bool)
		for _, d := range entry.session.Devices {
			if !d.IsGuest && d.Username == username {
				removedDeviceIDs[d.DeviceID] = true
			} else {
				kept = append(kept, d)
			}
		}
		for sub := range entry.subscribers {
			if !sub.isGuest && (sub.username == username || removedDeviceIDs[sub.deviceID]) {
				if !sub.closed {
					sub.closed = true
					close(sub.ch)
				}
				delete(entry.subscribers, sub)
			}
		}
		for tid, owner := range entry.trackOwners {
			if owner == username {
				delete(entry.trackOwners, tid)
			}
		}
		if len(removedDeviceIDs) == 0 {
			continue
		}

		entry.session.Devices = kept

		if len(entry.session.Devices) == 0 {
			h.deleteSessionLocked(id, entry)
			if notifyDeleted != nil {
				deletedIDs = append(deletedIDs, id)
			}
			continue
		}

		entry.session.LastCommandDeviceID = ""
		entry.session.Revision++
		entry.session.UpdatedAtMs = nowMs
		h.broadcastLocked(entry)
		if notifyUpdated != nil {
			updatedSnaps = append(updatedSnaps, entry.session.clone())
		}
	}
	h.mu.Unlock()

	if notifyDeleted != nil {
		for _, sid := range deletedIDs {
			notifyDeleted(sid)
		}
	}
	if notifyUpdated != nil {
		for _, snap := range updatedSnaps {
			notifyUpdated(snap)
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
				delete(entry.guestTokens, d.DeviceID)
				removed = true
			}
		}
		if !removed {
			continue
		}
		entry.session.Devices = kept
		if len(entry.session.Devices) == 0 {
			h.deleteSessionLocked(id, entry)
			if h.onSessionDeleted != nil {
				fn := h.onSessionDeleted
				sid := id
				go fn(sid)
			}
			continue
		}
		for sub := range entry.subscribers {
			if (!sub.isGuest && !entry.session.hasMember(sub.username)) || (sub.deviceID != "" && entry.session.deviceIndex(sub.deviceID) < 0) {
				if !sub.closed {
					sub.closed = true
					close(sub.ch)
				}
				delete(entry.subscribers, sub)
			}
		}
		entry.session.LastCommandDeviceID = ""
		entry.session.Revision++
		entry.session.UpdatedAtMs = nowMs
		h.broadcastLocked(entry)
	}
}

func (h *SharedSessionHub) deleteSessionLocked(id string, entry *sessionEntry) {
	if h.byJoinCode[entry.session.JoinCode] == id {
		delete(h.byJoinCode, entry.session.JoinCode)
	}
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
		for {
			select {
			case sub.ch <- snap:
				goto nextSub
			default:
				// Slow client: drop oldest queued snapshot and retry enqueueing latest without blocking.
				select {
				case <-sub.ch:
				default:
				}
			}
		}
	nextSub:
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
		if entry.session.hasMember(username) {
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
	guestAccess, ok := normalizeGuestAccess(req.GuestAccess)
	if !ok {
		return SharedSession{}, 0, fmt.Errorf("%w: invalid guestAccess", errSessionBadRequest)
	}

	var notifyFn func(SharedSession)
	var notifySnap SharedSession
	var shouldNotify bool
	defer func() {
		if shouldNotify && notifyFn != nil {
			notifyFn(notifySnap)
		}
	}()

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
		if entry.session.IsFederated || entry.session.OwnerUsername != username {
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
			if !sess.AllowOthers {
				for sub := range entry.subscribers {
					if sub.isGuest {
						if !sub.closed {
							sub.closed = true
							close(sub.ch)
						}
						delete(entry.subscribers, sub)
					}
				}
			}
		}
		if req.ShowInDiscordRPC != nil {
			sess.ShowInDiscordRPC = *req.ShowInDiscordRPC
		}
		if strings.TrimSpace(req.GuestAccess) != "" {
			sess.GuestAccess = guestAccess
		} else if sess.GuestAccess == "" {
			sess.GuestAccess = GuestAccessListen
		}
		if req.Queue != nil {
			sess.Queue = filterNonEmptyTrackIDs(req.Queue)
			if entry.trackOwners == nil {
				entry.trackOwners = make(map[string]string, len(sess.Queue))
			}
			for _, tid := range sess.Queue {
				if _, exists := entry.trackOwners[tid]; !exists {
					entry.trackOwners[tid] = username
				}
			}
			pruneTrackOwnersLocked(entry)
			if len(sess.Queue) == 0 {
				sess.CurrentIndex = 0
				sess.Playing = false
				sess.StartAtMs = 0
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
			sess.StartAtMs = 0
		}
		if req.Playing != nil {
			sess.snapshotPosition(nowMs)
			sess.Playing = *req.Playing && len(sess.Queue) > 0
			if !sess.Playing {
				sess.StartAtMs = 0
			}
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

		if req.PositionMs == nil && req.Playing == nil {
			sess.snapshotPosition(nowMs)
		}
		sess.LastCommandDeviceID = deviceID
		sess.Revision++
		sess.UpdatedAtMs = nowMs
		h.broadcastLocked(entry)
		notifySnap = sess.clone()
		notifyFn = h.onSessionUpdated
		shouldNotify = true
		return notifySnap, nowMs, nil
	}

	joinCode, err := h.generateJoinCodeLocked()
	if err != nil {
		return SharedSession{}, nowMs, err
	}

	queue := filterNonEmptyTrackIDs(req.Queue)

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

	showInDiscordRPC := false
	if req.ShowInDiscordRPC != nil {
		showInDiscordRPC = *req.ShowInDiscordRPC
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
		GuestAccess:       guestAccess,
		ShowInDiscordRPC:  showInDiscordRPC,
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
				IsGuest:        false,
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

	trackOwners := make(map[string]string, len(queue))
	for _, tid := range queue {
		if tid != "" {
			trackOwners[tid] = username
		}
	}
	entry := &sessionEntry{
		session:     sess,
		subscribers: make(map[*sessionSubscriber]struct{}),
		guestTokens: make(map[string]string),
		trackOwners: trackOwners,
	}
	h.sessions[sess.ID] = entry
	h.byJoinCode[sess.JoinCode] = sess.ID

	notifySnap = sess.clone()
	notifyFn = h.onSessionUpdated
	shouldNotify = true
	return notifySnap, nowMs, nil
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

	var notifyFn func(SharedSession)
	var notifySnap SharedSession
	var shouldNotify bool
	defer func() {
		if shouldNotify && notifyFn != nil {
			notifyFn(notifySnap)
		}
	}()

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
	if (sess.IsFederated || sess.OwnerUsername != username) && !sess.AllowOthers {
		return SharedSession{}, nowMs, errSessionForbidden
	}

	deviceName := strings.TrimSpace(req.DeviceName)
	if deviceName == "" {
		deviceName = deviceID
	}

	if idx := sess.deviceIndex(deviceID); idx >= 0 {
		d := &sess.Devices[idx]
		if (d.IsGuest || d.Username != username) && (sess.IsFederated || sess.OwnerUsername != username) {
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
		if req.RttMs > 0 {
			d.RttMs = clampRttMs(req.RttMs)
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
			RttMs:          clampRttMs(req.RttMs),
		})
	}

	sess.snapshotPosition(nowMs)
	sess.LastCommandDeviceID = ""
	sess.Revision++
	sess.UpdatedAtMs = nowMs
	h.broadcastLocked(entry)
	notifySnap = sess.clone()
	notifyFn = h.onSessionUpdated
	shouldNotify = true
	return notifySnap, nowMs, nil
}

// Leave removes a device from a session and deletes the session if no devices remain.
func (h *SharedSessionHub) Leave(username string, req LeaveSessionRequest) (*SharedSession, bool, int64, error) {
	sessionID := strings.TrimSpace(req.SessionID)
	deviceID := strings.TrimSpace(req.DeviceID)
	if sessionID == "" || deviceID == "" {
		return nil, false, 0, fmt.Errorf("%w: sessionId and deviceId are required", errSessionBadRequest)
	}

	var deletedCallback func(string)
	h.mu.Lock()
	nowMs := h.nowMs()
	h.reapLocked(nowMs)

	entry := h.sessions[sessionID]
	if entry == nil {
		h.mu.Unlock()
		return nil, false, nowMs, errSessionNotFound
	}
	sess := entry.session
	idx := sess.deviceIndex(deviceID)
	if idx < 0 {
		h.mu.Unlock()
		return nil, false, nowMs, errDeviceNotFound
	}
	if (sess.Devices[idx].IsGuest || sess.Devices[idx].Username != username) && (sess.IsFederated || sess.OwnerUsername != username) {
		h.mu.Unlock()
		return nil, false, nowMs, errSessionForbidden
	}

	removedDevice := sess.Devices[idx]
	sess.Devices = append(sess.Devices[:idx], sess.Devices[idx+1:]...)
	delete(entry.guestTokens, deviceID)
	if len(sess.Devices) == 0 {
		deletedCallback = h.onSessionDeleted
		h.deleteSessionLocked(sessionID, entry)
		h.mu.Unlock()
		if deletedCallback != nil {
			deletedCallback(sessionID)
		}
		return nil, true, nowMs, nil
	}

	revokeUserSubs := false
	if !removedDevice.IsGuest && removedDevice.Username != "" {
		hasRemainingDevice := false
		for _, d := range sess.Devices {
			if !d.IsGuest && d.Username == removedDevice.Username {
				hasRemainingDevice = true
				break
			}
		}
		if !hasRemainingDevice && (sess.IsFederated || removedDevice.Username != sess.OwnerUsername) {
			revokeUserSubs = true
		}
	}
	for sub := range entry.subscribers {
		if sub.deviceID == deviceID || (revokeUserSubs && !sub.isGuest && sub.username == removedDevice.Username) {
			if !sub.closed {
				sub.closed = true
				close(sub.ch)
			}
			delete(entry.subscribers, sub)
		}
	}

	sess.snapshotPosition(nowMs)
	sess.LastCommandDeviceID = ""
	sess.Revision++
	sess.UpdatedAtMs = nowMs
	h.broadcastLocked(entry)
	snap := sess.clone()
	notifyFn := h.onSessionUpdated
	h.mu.Unlock()
	if notifyFn != nil {
		notifyFn(snap)
	}
	return &snap, false, nowMs, nil
}

// ExecuteCommand applies a playback, queue, output, volume, shareability, or heartbeat command.
func (h *SharedSessionHub) ExecuteCommand(username string, req SessionCommandRequest) (SharedSession, int64, error) {
	sessionID := strings.TrimSpace(req.SessionID)
	cmd := strings.TrimSpace(req.Command)
	if sessionID == "" || cmd == "" {
		return SharedSession{}, 0, fmt.Errorf("%w: sessionId and command are required", errSessionBadRequest)
	}

	var notifyFn func(SharedSession)
	var notifySnap SharedSession
	var shouldNotify bool
	defer func() {
		if shouldNotify && notifyFn != nil {
			notifyFn(notifySnap)
		}
	}()

	h.mu.Lock()
	defer h.mu.Unlock()
	nowMs := h.nowMs()
	h.reapLocked(nowMs)

	entry := h.sessions[sessionID]
	if entry == nil {
		return SharedSession{}, nowMs, errSessionNotFound
	}
	sess := entry.session
	if !sess.hasMember(username) {
		return SharedSession{}, nowMs, errSessionForbidden
	}

	snap, ts, err := h.applyCommandLocked(entry, username, req, nowMs)
	if err == nil {
		notifySnap = snap
		notifyFn = h.onSessionUpdated
		shouldNotify = true
	}
	return snap, ts, err
}

func (h *SharedSessionHub) applyCommandLocked(entry *sessionEntry, username string, req SessionCommandRequest, nowMs int64) (SharedSession, int64, error) {
	sess := entry.session
	cmd := strings.TrimSpace(req.Command)
	broadcast := true

	switch cmd {
	case "play":
		sess.snapshotPosition(nowMs)
		sess.Playing = len(sess.Queue) > 0
		scheduleStartAtLocked(sess, nowMs)

	case "pause":
		sess.snapshotPosition(nowMs)
		sess.Playing = false
		sess.StartAtMs = 0

	case "toggle":
		sess.snapshotPosition(nowMs)
		if sess.Playing {
			sess.Playing = false
			sess.StartAtMs = 0
		} else {
			sess.Playing = len(sess.Queue) > 0
			scheduleStartAtLocked(sess, nowMs)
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
		sess.SeekRevision++
		scheduleStartAtLocked(sess, nowMs)

	case "next":
		prevIdx := sess.CurrentIndex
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
			if sess.CurrentIndex == prevIdx {
				sess.SeekRevision++
			}
		} else {
			sess.CurrentIndex = len(sess.Queue) - 1
			sess.PositionMs = 0
			sess.PositionUpdatedAt = nowMs
			sess.Playing = false
		}
		scheduleStartAtLocked(sess, nowMs)

	case "previous":
		prevIdx := sess.CurrentIndex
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
			if sess.CurrentIndex == prevIdx {
				sess.SeekRevision++
			}
		} else {
			sess.CurrentIndex = 0
			sess.PositionMs = 0
			sess.PositionUpdatedAt = nowMs
			if sess.CurrentIndex == prevIdx {
				sess.SeekRevision++
			}
		}
		scheduleStartAtLocked(sess, nowMs)

	case "jump":
		if req.Index == nil || *req.Index < 0 || *req.Index >= len(sess.Queue) {
			return SharedSession{}, nowMs, fmt.Errorf("%w: index out of range", errSessionBadRequest)
		}
		prevIdx := sess.CurrentIndex
		sess.CurrentIndex = *req.Index
		sess.PositionMs = 0
		sess.PositionUpdatedAt = nowMs
		if sess.CurrentIndex == prevIdx {
			sess.SeekRevision++
		}
		scheduleStartAtLocked(sess, nowMs)

	case "setQueue":
		var prevTrackID string
		if sess.CurrentIndex >= 0 && sess.CurrentIndex < len(sess.Queue) {
			prevTrackID = sess.Queue[sess.CurrentIndex]
		}
		queue := filterNonEmptyTrackIDs(req.TrackIDs)
		sess.Queue = queue
		pruneTrackOwnersLocked(entry)
		if req.Shuffle != nil {
			sess.Shuffle = *req.Shuffle
		}
		if len(queue) == 0 {
			sess.CurrentIndex = 0
			sess.Playing = false
			sess.PositionMs = 0
			sess.PositionUpdatedAt = nowMs
			sess.StartAtMs = 0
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
			nextTrackID := queue[idx]
			samePlayingTrack := prevTrackID != "" && prevTrackID == nextTrackID && sess.Playing && req.Playing == nil
			if samePlayingTrack && req.PositionMs == nil {
				sess.snapshotPosition(nowMs)
			}
			sess.CurrentIndex = idx
			if req.Playing != nil {
				sess.Playing = *req.Playing
			}
			if req.PositionMs != nil {
				pos := *req.PositionMs
				if pos < 0 {
					pos = 0
				}
				sess.PositionMs = pos
				sess.PositionUpdatedAt = nowMs
				if samePlayingTrack {
					sess.SeekRevision++
				}
			} else if !samePlayingTrack {
				sess.PositionMs = 0
				sess.PositionUpdatedAt = nowMs
			}
			if !samePlayingTrack {
				scheduleStartAtLocked(sess, nowMs)
			}
		}

	case "enqueue":
		mode := strings.ToLower(strings.TrimSpace(req.Mode))
		if mode != "" && mode != "next" && mode != "end" {
			return SharedSession{}, nowMs, fmt.Errorf("%w: mode must be 'next' or 'end'", errSessionBadRequest)
		}
		trackIDs := filterNonEmptyTrackIDs(req.TrackIDs)
		if len(trackIDs) > 0 {
			if len(sess.Queue) == 0 {
				sess.Queue = trackIDs
				sess.CurrentIndex = 0
				sess.PositionMs = 0
				sess.PositionUpdatedAt = nowMs
			} else {
				sess.snapshotPosition(nowMs)
				if mode == "next" {
					insertAt := sess.CurrentIndex + 1
					if insertAt > len(sess.Queue) {
						insertAt = len(sess.Queue)
					}
					nextQueue := make([]string, 0, len(sess.Queue)+len(trackIDs))
					nextQueue = append(nextQueue, sess.Queue[:insertAt]...)
					nextQueue = append(nextQueue, trackIDs...)
					nextQueue = append(nextQueue, sess.Queue[insertAt:]...)
					sess.Queue = nextQueue
				} else {
					sess.Queue = append(sess.Queue, trackIDs...)
				}
			}
		} else {
			sess.snapshotPosition(nowMs)
		}

	case "removeAt":
		if req.Index == nil || *req.Index < 0 || *req.Index >= len(sess.Queue) {
			return SharedSession{}, nowMs, fmt.Errorf("%w: index out of range", errSessionBadRequest)
		}
		idx := *req.Index
		sess.Queue = append(sess.Queue[:idx], sess.Queue[idx+1:]...)
		pruneTrackOwnersLocked(entry)
		if len(sess.Queue) == 0 {
			sess.CurrentIndex = 0
			sess.Playing = false
			sess.PositionMs = 0
			sess.PositionUpdatedAt = nowMs
			sess.StartAtMs = 0
		} else if idx < sess.CurrentIndex {
			sess.snapshotPosition(nowMs)
			sess.CurrentIndex--
		} else if idx == sess.CurrentIndex {
			sess.PositionMs = 0
			sess.PositionUpdatedAt = nowMs
			if sess.CurrentIndex >= len(sess.Queue) {
				sess.CurrentIndex = len(sess.Queue) - 1
			}
			scheduleStartAtLocked(sess, nowMs)
		} else {
			sess.snapshotPosition(nowMs)
		}

	case "move":
		if req.FromIndex == nil || req.ToIndex == nil ||
			*req.FromIndex < 0 || *req.FromIndex >= len(sess.Queue) ||
			*req.ToIndex < 0 || *req.ToIndex >= len(sess.Queue) {
			return SharedSession{}, nowMs, fmt.Errorf("%w: fromIndex/toIndex out of range", errSessionBadRequest)
		}
		sess.snapshotPosition(nowMs)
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
		pruneTrackOwnersLocked(entry)
		sess.CurrentIndex = 0
		sess.Playing = false
		sess.PositionMs = 0
		sess.PositionUpdatedAt = nowMs
		sess.StartAtMs = 0

	case "setShuffle":
		if req.Shuffle == nil {
			return SharedSession{}, nowMs, fmt.Errorf("%w: shuffle is required", errSessionBadRequest)
		}
		if len(req.TrackIDs) > 0 {
			queue := filterNonEmptyTrackIDs(req.TrackIDs)
			if len(queue) > 0 {
				existing := make(map[string]struct{}, len(sess.Queue))
				for _, tid := range sess.Queue {
					existing[tid] = struct{}{}
				}
				for _, tid := range queue {
					if _, ok := existing[tid]; !ok {
						return SharedSession{}, nowMs, fmt.Errorf("%w: setShuffle cannot introduce tracks not already in the queue", errSessionForbidden)
					}
				}
			}
		}
		sess.snapshotPosition(nowMs)
		sess.Shuffle = *req.Shuffle
		if len(req.TrackIDs) > 0 {
			queue := filterNonEmptyTrackIDs(req.TrackIDs)
			if len(queue) > 0 {
				sess.Queue = queue
				pruneTrackOwnersLocked(entry)
				if req.CurrentIndex != nil {
					idx := *req.CurrentIndex
					if idx < 0 {
						idx = 0
					}
					if idx >= len(queue) {
						idx = len(queue) - 1
					}
					sess.CurrentIndex = idx
				} else if sess.CurrentIndex >= len(queue) {
					sess.CurrentIndex = len(queue) - 1
				}
				if req.PositionMs != nil {
					pos := *req.PositionMs
					if pos < 0 {
						pos = 0
					}
					sess.PositionMs = pos
					sess.PositionUpdatedAt = nowMs
				}
			}
		}

	case "setRepeat":
		mode, ok := normalizeRepeatMode(req.RepeatMode)
		if !ok || strings.TrimSpace(req.RepeatMode) == "" {
			return SharedSession{}, nowMs, fmt.Errorf("%w: repeatMode must be 'off', 'one', or 'all'", errSessionBadRequest)
		}
		sess.snapshotPosition(nowMs)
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
		if sess.IsFederated || sess.OwnerUsername != username {
			return SharedSession{}, nowMs, errSessionForbidden
		}
		if req.AllowOthers == nil && strings.TrimSpace(req.GuestAccess) == "" {
			return SharedSession{}, nowMs, fmt.Errorf("%w: allowOthers or guestAccess is required", errSessionBadRequest)
		}
		if strings.TrimSpace(req.GuestAccess) != "" {
			access, ok := normalizeGuestAccess(req.GuestAccess)
			if !ok {
				return SharedSession{}, nowMs, fmt.Errorf("%w: guestAccess must be 'listen', 'control', or 'queue'", errSessionBadRequest)
			}
			sess.GuestAccess = access
		} else if sess.GuestAccess == "" {
			sess.GuestAccess = GuestAccessListen
		}
		if req.AllowOthers != nil {
			sess.AllowOthers = *req.AllowOthers
			if !sess.AllowOthers {
				for sub := range entry.subscribers {
					if sub.isGuest {
						if !sub.closed {
							sub.closed = true
							close(sub.ch)
						}
						delete(entry.subscribers, sub)
					}
				}
			}
		}

	case "setDiscordRpc":
		if sess.IsFederated || sess.OwnerUsername != username {
			return SharedSession{}, nowMs, errSessionForbidden
		}
		if req.ShowInDiscordRPC == nil {
			return SharedSession{}, nowMs, fmt.Errorf("%w: showInDiscordRpc is required", errSessionBadRequest)
		}
		sess.ShowInDiscordRPC = *req.ShowInDiscordRPC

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
		if d.Username != username && (sess.IsFederated || sess.OwnerUsername != username) {
			return SharedSession{}, nowMs, errSessionForbidden
		}
		d.LastSeenMs = nowMs
		if req.RttMs > 0 {
			d.RttMs = clampRttMs(req.RttMs)
		}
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
		if changed {
			sess.snapshotPosition(nowMs)
		}
		broadcast = changed

	default:
		return SharedSession{}, nowMs, fmt.Errorf("%w: unknown command %q", errSessionBadRequest, cmd)
	}

	if broadcast {
		sess.LastCommandDeviceID = strings.TrimSpace(req.DeviceID)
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
	if h.closed {
		return SharedSession{}, nil, nil, nowMs, errSessionNotFound
	}
	h.reapLocked(nowMs)

	entry := h.sessions[sessionID]
	if entry == nil {
		return SharedSession{}, nil, nil, nowMs, errSessionNotFound
	}
	sess := entry.session
	if !sess.hasMember(username) {
		return SharedSession{}, nil, nil, nowMs, errSessionForbidden
	}

	boundDeviceID := ""
	if deviceID != "" {
		if idx := sess.deviceIndex(deviceID); idx >= 0 && !sess.Devices[idx].IsGuest && sess.Devices[idx].Username == username {
			sess.Devices[idx].LastSeenMs = nowMs
			boundDeviceID = deviceID
		}
	}

	sub := &sessionSubscriber{
		username: username,
		deviceID: boundDeviceID,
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
		if idx := entry.session.deviceIndex(deviceID); idx >= 0 && !entry.session.Devices[idx].IsGuest && entry.session.Devices[idx].Username == username {
			entry.session.Devices[idx].LastSeenMs = nowMs
		}
	}
	return nowMs
}

func resolveGuestCode(code, joinCode string) string {
	c := strings.ToUpper(strings.TrimSpace(code))
	if c == "" {
		c = strings.ToUpper(strings.TrimSpace(joinCode))
	}
	return c
}

func (h *SharedSessionHub) verifyGuestEntryLocked(sessionID, code string) (*sessionEntry, error) {
	entry := h.sessions[sessionID]
	if entry == nil {
		return nil, errSessionNotFound
	}
	sess := entry.session
	if sess.IsFederated || !sess.AllowOthers || !constantTimeEqual(sess.JoinCode, code) {
		return nil, errSessionForbidden
	}
	return entry, nil
}

func (h *SharedSessionHub) verifyGuestDeviceLocked(entry *sessionEntry, deviceID, guestToken string) (int, error) {
	idx := entry.session.deviceIndex(deviceID)
	if idx < 0 {
		return -1, errDeviceNotFound
	}
	if !entry.session.Devices[idx].IsGuest {
		return -1, errSessionForbidden
	}
	token := strings.TrimSpace(guestToken)
	stored := entry.guestTokens[deviceID]
	if token == "" || stored == "" || !constantTimeEqual(stored, token) {
		return -1, errSessionForbidden
	}
	return idx, nil
}

// JoinGuest adds (or updates) an unauthenticated guest device on an existing shareable session by join code.
func (h *SharedSessionHub) JoinGuest(req GuestJoinRequest) (SharedSession, string, int64, error) {
	code := resolveGuestCode(req.Code, req.JoinCode)
	if code == "" {
		return SharedSession{}, "", 0, fmt.Errorf("%w: code is required", errSessionBadRequest)
	}
	deviceID := strings.TrimSpace(req.DeviceID)
	if deviceID == "" {
		return SharedSession{}, "", 0, fmt.Errorf("%w: deviceId is required", errSessionBadRequest)
	}

	h.mu.Lock()
	defer h.mu.Unlock()
	nowMs := h.nowMs()
	h.reapLocked(nowMs)

	sessionID, ok := h.byJoinCode[code]
	if !ok {
		return SharedSession{}, "", nowMs, errSessionNotFound
	}
	entry := h.sessions[sessionID]
	if entry == nil {
		return SharedSession{}, "", nowMs, errSessionNotFound
	}
	sess := entry.session
	if !sess.AllowOthers {
		return SharedSession{}, "", nowMs, errSessionForbidden
	}
	if existingTok := entry.guestTokens[deviceID]; existingTok != "" {
		supplied := strings.TrimSpace(req.GuestToken)
		if supplied == "" || !constantTimeEqual(existingTok, supplied) {
			return SharedSession{}, "", nowMs, errSessionForbidden
		}
	}

	deviceName := strings.TrimSpace(req.DeviceName)
	if deviceName == "" {
		deviceName = deviceID
	}
	guestUsername := "guest:" + deviceName

	if idx := sess.deviceIndex(deviceID); idx >= 0 {
		d := &sess.Devices[idx]
		if !d.IsGuest {
			return SharedSession{}, "", nowMs, errSessionForbidden
		}
		if strings.TrimSpace(req.DeviceName) != "" {
			d.Name = deviceName
			d.Username = guestUsername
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
		if req.RttMs > 0 {
			d.RttMs = clampRttMs(req.RttMs)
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
			Username:       guestUsername,
			IsGuest:        true,
			AudioOutputs:   cloneAudioOutputs(req.AudioOutputs),
			ActiveOutputID: req.ActiveOutputID,
			IsOutputActive: false,
			Volume:         vol,
			LastSeenMs:     nowMs,
			RttMs:          clampRttMs(req.RttMs),
		})
	}

	token, err := generateGuestToken()
	if err != nil {
		return SharedSession{}, "", nowMs, err
	}
	if entry.guestTokens == nil {
		entry.guestTokens = make(map[string]string)
	}
	entry.guestTokens[deviceID] = token

	sess.LastCommandDeviceID = ""
	sess.Revision++
	sess.UpdatedAtMs = nowMs
	h.broadcastLocked(entry)
	return sess.clone(), token, nowMs, nil
}

// ExecuteGuestCommand validates guest credentials and enforces the session's GuestAccess policy before running a command.
func (h *SharedSessionHub) ExecuteGuestCommand(req GuestCommandRequest) (SharedSession, int64, error) {
	sessionID := strings.TrimSpace(req.SessionID)
	deviceID := strings.TrimSpace(req.DeviceID)
	code := resolveGuestCode(req.Code, req.JoinCode)
	cmd := strings.TrimSpace(req.Command)
	if sessionID == "" || deviceID == "" || code == "" || cmd == "" {
		return SharedSession{}, 0, fmt.Errorf("%w: sessionId, deviceId, code, and command are required", errSessionBadRequest)
	}

	var notifyFn func(SharedSession)
	var notifySnap SharedSession
	var shouldNotify bool
	defer func() {
		if shouldNotify && notifyFn != nil {
			notifyFn(notifySnap)
		}
	}()

	h.mu.Lock()
	defer h.mu.Unlock()
	nowMs := h.nowMs()
	h.reapLocked(nowMs)

	entry, err := h.verifyGuestEntryLocked(sessionID, code)
	if err != nil {
		return SharedSession{}, nowMs, err
	}
	idx, err := h.verifyGuestDeviceLocked(entry, deviceID, req.GuestToken)
	if err != nil {
		return SharedSession{}, nowMs, err
	}

	sess := entry.session
	allowed, known := guestCommandAllowed(sess.GuestAccess, cmd)
	if !known {
		return SharedSession{}, nowMs, fmt.Errorf("%w: unknown command %q", errSessionBadRequest, cmd)
	}
	if !allowed {
		return SharedSession{}, nowMs, errSessionForbidden
	}

	cmdReq := req.SessionCommandRequest
	switch cmd {
	case "setOutput":
		if cmdReq.Exclusive {
			return SharedSession{}, nowMs, errSessionForbidden
		}
		targetID := strings.TrimSpace(cmdReq.TargetDeviceID)
		if targetID == "" {
			targetID = deviceID
			cmdReq.TargetDeviceID = deviceID
		}
		if targetID != deviceID {
			return SharedSession{}, nowMs, errSessionForbidden
		}
	case "setDeviceVolume":
		targetID := strings.TrimSpace(cmdReq.TargetDeviceID)
		if targetID == "" {
			targetID = deviceID
			cmdReq.TargetDeviceID = deviceID
		}
		if targetID != deviceID {
			return SharedSession{}, nowMs, errSessionForbidden
		}
	}

	guestUsername := sess.Devices[idx].Username
	snap, ts, err := h.applyCommandLocked(entry, guestUsername, cmdReq, nowMs)
	if err == nil {
		notifySnap = snap
		notifyFn = h.onSessionUpdated
		shouldNotify = true
	}
	return snap, ts, err
}

// LeaveGuest removes a guest device from a session and deletes the session if no devices remain.
func (h *SharedSessionHub) LeaveGuest(req GuestLeaveRequest) (*SharedSession, bool, int64, error) {
	sessionID := strings.TrimSpace(req.SessionID)
	deviceID := strings.TrimSpace(req.DeviceID)
	code := resolveGuestCode(req.Code, req.JoinCode)
	if sessionID == "" || deviceID == "" || code == "" {
		return nil, false, 0, fmt.Errorf("%w: sessionId, deviceId, and code are required", errSessionBadRequest)
	}

	h.mu.Lock()
	nowMs := h.nowMs()
	h.reapLocked(nowMs)

	entry, err := h.verifyGuestEntryLocked(sessionID, code)
	if err != nil {
		h.mu.Unlock()
		return nil, false, nowMs, err
	}
	idx, err := h.verifyGuestDeviceLocked(entry, deviceID, req.GuestToken)
	if err != nil {
		h.mu.Unlock()
		return nil, false, nowMs, err
	}

	sess := entry.session
	sess.Devices = append(sess.Devices[:idx], sess.Devices[idx+1:]...)
	delete(entry.guestTokens, deviceID)
	if len(sess.Devices) == 0 {
		deletedCallback := h.onSessionDeleted
		h.deleteSessionLocked(sessionID, entry)
		h.mu.Unlock()
		if deletedCallback != nil {
			deletedCallback(sessionID)
		}
		return nil, true, nowMs, nil
	}

	for sub := range entry.subscribers {
		if sub.deviceID == deviceID {
			if !sub.closed {
				sub.closed = true
				close(sub.ch)
			}
			delete(entry.subscribers, sub)
		}
	}

	sess.LastCommandDeviceID = ""
	sess.Revision++
	sess.UpdatedAtMs = nowMs
	h.broadcastLocked(entry)
	snap := sess.clone()
	h.mu.Unlock()
	return &snap, false, nowMs, nil
}

// SubscribeGuest registers an SSE subscriber for a joined guest device.
func (h *SharedSessionHub) SubscribeGuest(sessionID, deviceID, code, guestToken string) (SharedSession, <-chan SharedSession, func(), int64, error) {
	sessionID = strings.TrimSpace(sessionID)
	deviceID = strings.TrimSpace(deviceID)
	code = strings.ToUpper(strings.TrimSpace(code))
	if sessionID == "" || deviceID == "" || code == "" {
		return SharedSession{}, nil, nil, 0, fmt.Errorf("%w: sessionId, deviceId, and code are required", errSessionBadRequest)
	}

	h.mu.Lock()
	defer h.mu.Unlock()
	nowMs := h.nowMs()
	if h.closed {
		return SharedSession{}, nil, nil, nowMs, errSessionNotFound
	}
	h.reapLocked(nowMs)

	entry, err := h.verifyGuestEntryLocked(sessionID, code)
	if err != nil {
		return SharedSession{}, nil, nil, nowMs, err
	}
	idx, err := h.verifyGuestDeviceLocked(entry, deviceID, guestToken)
	if err != nil {
		return SharedSession{}, nil, nil, nowMs, err
	}

	sess := entry.session
	sess.Devices[idx].LastSeenMs = nowMs

	sub := &sessionSubscriber{
		deviceID: deviceID,
		isGuest:  true,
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

// GetGuestState returns the authoritative session snapshot for a joined guest device.
// Authenticates via (sessionId + deviceId + code [+ guestToken]) or (sessionId + guestToken).
func (h *SharedSessionHub) GetGuestState(sessionID, deviceID, code, guestToken string) (SharedSession, int64, error) {
	sessionID = strings.TrimSpace(sessionID)
	deviceID = strings.TrimSpace(deviceID)
	code = strings.ToUpper(strings.TrimSpace(code))
	guestToken = strings.TrimSpace(guestToken)
	if sessionID == "" {
		return SharedSession{}, 0, fmt.Errorf("%w: sessionId is required", errSessionBadRequest)
	}
	if guestToken == "" && (deviceID == "" || code == "") {
		return SharedSession{}, 0, fmt.Errorf("%w: guestToken or deviceId and code are required", errSessionBadRequest)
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
	if sess.IsFederated || !sess.AllowOthers {
		return SharedSession{}, nowMs, errSessionForbidden
	}
	if code != "" && !constantTimeEqual(sess.JoinCode, code) {
		return SharedSession{}, nowMs, errSessionForbidden
	}

	if deviceID != "" {
		idx, err := h.verifyGuestDeviceLocked(entry, deviceID, guestToken)
		if err != nil {
			return SharedSession{}, nowMs, err
		}
		sess.Devices[idx].LastSeenMs = nowMs
	} else {
		matchedDevID := ""
		for devID, stored := range entry.guestTokens {
			if stored != "" && constantTimeEqual(stored, guestToken) {
				matchedDevID = devID
				break
			}
		}
		if matchedDevID == "" {
			return SharedSession{}, nowMs, errSessionForbidden
		}
		idx := sess.deviceIndex(matchedDevID)
		if idx < 0 || !sess.Devices[idx].IsGuest {
			return SharedSession{}, nowMs, errSessionForbidden
		}
		sess.Devices[idx].LastSeenMs = nowMs
	}

	return sess.clone(), nowMs, nil
}

// TouchGuestDevice refreshes LastSeenMs for a guest device during active SSE ping intervals.
func (h *SharedSessionHub) TouchGuestDevice(sessionID, deviceID, code string) int64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	nowMs := h.nowMs()
	if deviceID == "" {
		return nowMs
	}
	code = strings.ToUpper(strings.TrimSpace(code))
	if entry, err := h.verifyGuestEntryLocked(sessionID, code); err == nil {
		if idx := entry.session.deviceIndex(deviceID); idx >= 0 && entry.session.Devices[idx].IsGuest {
			entry.session.Devices[idx].LastSeenMs = nowMs
		}
	}
	return nowMs
}

// RecordTrackOwners records which local username contributed each track ID to a session.
// Existing entries are preserved unless empty.
func (h *SharedSessionHub) RecordTrackOwners(sessionID string, owners map[string]string) {
	if sessionID == "" || len(owners) == 0 {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	entry, ok := h.sessions[sessionID]
	if !ok {
		return
	}
	if entry.trackOwners == nil {
		entry.trackOwners = make(map[string]string, len(owners))
	}
	for tid, uname := range owners {
		tid = strings.TrimSpace(tid)
		uname = strings.TrimSpace(uname)
		if tid == "" || uname == "" {
			continue
		}
		if _, exists := entry.trackOwners[tid]; !exists {
			entry.trackOwners[tid] = uname
		}
	}
	pruneTrackOwnersLocked(entry)
}

// FindSessionTrackOwner checks whether requesterUsername is a member of any active
// non-federated shared session whose queue currently contains trackID.
// If so, it returns the username that owns/contributed that track.
func (h *SharedSessionHub) FindSessionTrackOwner(requesterUsername, trackID string) (string, bool) {
	requesterUsername = strings.TrimSpace(requesterUsername)
	trackID = strings.TrimSpace(trackID)
	if requesterUsername == "" || trackID == "" {
		return "", false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.reapLocked(h.nowMs())
	for _, entry := range h.sessions {
		if entry.session.IsFederated {
			continue
		}
		if !entry.session.hasMember(requesterUsername) {
			continue
		}
		for _, qid := range entry.session.Queue {
			if qid == trackID {
				if owner := entry.trackOwners[trackID]; owner != "" {
					return owner, true
				}
				if entry.trackOwners == nil && entry.session.OwnerUsername != "" {
					return entry.session.OwnerUsername, true
				}
				break
			}
		}
	}
	return "", false
}

// ValidateGuestQueueCommand verifies guest credentials and that the session permits queue mutations
// (GuestAccessQueue) before registering external track sources.
func (h *SharedSessionHub) ValidateGuestQueueCommand(req GuestCommandRequest) (string, error) {
	sessionID := strings.TrimSpace(req.SessionID)
	deviceID := strings.TrimSpace(req.DeviceID)
	code := resolveGuestCode(req.Code, req.JoinCode)
	cmd := strings.TrimSpace(req.Command)
	if sessionID == "" || deviceID == "" || code == "" || cmd == "" {
		return "", fmt.Errorf("%w: sessionId, deviceId, code, and command are required", errSessionBadRequest)
	}
	if cmd != "enqueue" && cmd != "setQueue" {
		return "", fmt.Errorf("%w: trackSources are only valid for enqueue or setQueue", errSessionBadRequest)
	}

	h.mu.Lock()
	defer h.mu.Unlock()
	nowMs := h.nowMs()
	h.reapLocked(nowMs)

	entry, err := h.verifyGuestEntryLocked(sessionID, code)
	if err != nil {
		return "", err
	}
	if _, err := h.verifyGuestDeviceLocked(entry, deviceID, req.GuestToken); err != nil {
		return "", err
	}
	allowed, known := guestCommandAllowed(entry.session.GuestAccess, cmd)
	if !known {
		return "", fmt.Errorf("%w: unknown command %q", errSessionBadRequest, cmd)
	}
	if !allowed {
		return "", errSessionForbidden
	}
	return entry.session.ID, nil
}

// ValidateGuestTrackAccess verifies that a shareable session matches code and that trackID is currently in session.Queue.
// It returns the track contributor's username (falling back to the session owner's username) on success.
func (h *SharedSessionHub) ValidateGuestTrackAccess(sessionID, code, trackID string) (string, int64, error) {
	sessionID = strings.TrimSpace(sessionID)
	code = strings.ToUpper(strings.TrimSpace(code))
	trackID = strings.TrimSpace(trackID)
	if sessionID == "" || code == "" || trackID == "" {
		return "", 0, fmt.Errorf("%w: sessionId, code, and id are required", errSessionBadRequest)
	}

	h.mu.Lock()
	defer h.mu.Unlock()
	nowMs := h.nowMs()
	h.reapLocked(nowMs)

	entry, err := h.verifyGuestEntryLocked(sessionID, code)
	if err != nil {
		return "", nowMs, err
	}
	for _, qid := range entry.session.Queue {
		if qid == trackID {
			if owner := entry.trackOwners[trackID]; owner != "" {
				return owner, nowMs, nil
			}
			if sid, _, ok := parseFederatedTrackID(trackID); ok && sid == sessionID {
				return "", nowMs, nil
			}
			if entry.trackOwners == nil && entry.session.OwnerUsername != "" {
				return entry.session.OwnerUsername, nowMs, nil
			}
			return "", nowMs, errSessionForbidden
		}
	}
	return "", nowMs, errSessionForbidden
}

func namespaceFederatedQueue(localSessionID string, remoteQueue []string) []string {
	out := make([]string, len(remoteQueue))
	for i, tid := range remoteQueue {
		out[i] = formatFederatedTrackID(localSessionID, tid)
	}
	return out
}

// RegisterFederatedSession creates a mirrored local SharedSession backed by a remote host session.
func (h *SharedSessionHub) RegisterFederatedSession(localSessionID, remoteServer string, remoteSnap SharedSession, remoteServerNowMs int64, localUsername string, req JoinSessionRequest) (SharedSession, int64) {
	var notifyFn func(SharedSession)
	var notifySnap SharedSession
	var shouldNotify bool
	defer func() {
		if shouldNotify && notifyFn != nil {
			notifyFn(notifySnap)
		}
	}()

	h.mu.Lock()
	defer h.mu.Unlock()
	nowMs := h.nowMs()

	deviceID := strings.TrimSpace(req.DeviceID)
	deviceName := strings.TrimSpace(req.DeviceName)
	if deviceName == "" {
		deviceName = deviceID
	}
	vol := 1.0
	if req.Volume != nil {
		vol = clampVolume(*req.Volume)
	}

	repeatMode := remoteSnap.RepeatMode
	if repeatMode == "" {
		repeatMode = "off"
	}
	guestAccess := remoteSnap.GuestAccess
	if guestAccess == "" {
		guestAccess = GuestAccessListen
	}
	var deltaMs int64
	if remoteServerNowMs > 0 {
		deltaMs = nowMs - remoteServerNowMs
	}
	posUpdated := remoteSnap.PositionUpdatedAt
	if posUpdated == 0 {
		posUpdated = nowMs
	} else if remoteServerNowMs > 0 {
		posUpdated += deltaMs
	}
	startAtMs := remoteSnap.StartAtMs
	if startAtMs != 0 && remoteServerNowMs > 0 {
		startAtMs += deltaMs
	}
	createdAt := remoteSnap.CreatedAtMs
	if createdAt == 0 {
		createdAt = nowMs
	}

	sess := &SharedSession{
		ID:                localSessionID,
		Name:              remoteSnap.Name,
		OwnerUsername:     remoteSnap.OwnerUsername,
		JoinCode:          remoteSnap.JoinCode,
		AllowOthers:       remoteSnap.AllowOthers,
		GuestAccess:       guestAccess,
		ShowInDiscordRPC:  remoteSnap.ShowInDiscordRPC,
		Revision:          1,
		Queue:             namespaceFederatedQueue(localSessionID, remoteSnap.Queue),
		CurrentIndex:      remoteSnap.CurrentIndex,
		Playing:           remoteSnap.Playing,
		PositionMs:        remoteSnap.PositionMs,
		PositionUpdatedAt: posUpdated,
		StartAtMs:         startAtMs,
		SeekRevision:      remoteSnap.SeekRevision,
		Shuffle:           remoteSnap.Shuffle,
		RepeatMode:        repeatMode,
		IsFederated:       true,
		RemoteServer:      remoteServer,
		RemoteDeviceCount: len(remoteSnap.Devices),
		Devices: []SessionDevice{
			{
				DeviceID:       deviceID,
				Name:           deviceName,
				Platform:       strings.TrimSpace(req.Platform),
				Username:       localUsername,
				IsGuest:        false,
				AudioOutputs:   cloneAudioOutputs(req.AudioOutputs),
				ActiveOutputID: req.ActiveOutputID,
				IsOutputActive: true,
				Volume:         vol,
				LastSeenMs:     nowMs,
				RttMs:          clampRttMs(req.RttMs),
			},
		},
		CreatedAtMs: createdAt,
		UpdatedAtMs: nowMs,
	}

	entry := &sessionEntry{
		session:       sess,
		subscribers:   make(map[*sessionSubscriber]struct{}),
		guestTokens:   make(map[string]string),
		lastRemoteRev: remoteSnap.Revision,
	}
	h.sessions[localSessionID] = entry
	notifySnap = sess.clone()
	notifyFn = h.onSessionUpdated
	shouldNotify = true
	return notifySnap, nowMs
}

// JoinExistingFederated adds or updates a local device on an already-mirrored federated session.
func (h *SharedSessionHub) JoinExistingFederated(localSessionID, username string, req JoinSessionRequest) (SharedSession, int64, error) {
	deviceID := strings.TrimSpace(req.DeviceID)
	if deviceID == "" {
		return SharedSession{}, 0, fmt.Errorf("%w: deviceId is required", errSessionBadRequest)
	}

	var notifyFn func(SharedSession)
	var notifySnap SharedSession
	var shouldNotify bool
	defer func() {
		if shouldNotify && notifyFn != nil {
			notifyFn(notifySnap)
		}
	}()

	h.mu.Lock()
	defer h.mu.Unlock()
	nowMs := h.nowMs()
	h.reapLocked(nowMs)

	entry := h.sessions[localSessionID]
	if entry == nil || !entry.session.IsFederated {
		return SharedSession{}, nowMs, errSessionNotFound
	}
	sess := entry.session
	if !sess.AllowOthers {
		return SharedSession{}, nowMs, errSessionForbidden
	}

	deviceName := strings.TrimSpace(req.DeviceName)
	if deviceName == "" {
		deviceName = deviceID
	}

	if idx := sess.deviceIndex(deviceID); idx >= 0 {
		d := &sess.Devices[idx]
		if d.Username != username {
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
		if req.RttMs > 0 {
			d.RttMs = clampRttMs(req.RttMs)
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
			RttMs:          clampRttMs(req.RttMs),
		})
	}

	sess.snapshotPosition(nowMs)
	sess.LastCommandDeviceID = ""
	sess.Revision++
	sess.UpdatedAtMs = nowMs
	h.broadcastLocked(entry)
	notifySnap = sess.clone()
	notifyFn = h.onSessionUpdated
	shouldNotify = true
	return notifySnap, nowMs, nil
}

// UpdateFederatedState mirrors playback/queue updates from the remote host while preserving local devices.
func (h *SharedSessionHub) UpdateFederatedState(localSessionID string, remoteSnap SharedSession, remoteServerNowMs int64) (SharedSession, int64, bool) {
	var notifyFn func(SharedSession)
	var notifySnap SharedSession
	var shouldNotify bool
	defer func() {
		if shouldNotify && notifyFn != nil {
			notifyFn(notifySnap)
		}
	}()

	h.mu.Lock()
	defer h.mu.Unlock()
	nowMs := h.nowMs()

	entry := h.sessions[localSessionID]
	if entry == nil || !entry.session.IsFederated {
		return SharedSession{}, nowMs, false
	}
	sess := entry.session
	if remoteSnap.Revision > 0 && remoteSnap.Revision < entry.lastRemoteRev {
		return sess.clone(), nowMs, true
	}
	if remoteSnap.Revision > entry.lastRemoteRev {
		entry.lastRemoteRev = remoteSnap.Revision
	}
	if remoteSnap.Name != "" {
		sess.Name = remoteSnap.Name
	}
	if remoteSnap.OwnerUsername != "" {
		sess.OwnerUsername = remoteSnap.OwnerUsername
	}
	sess.AllowOthers = remoteSnap.AllowOthers
	sess.ShowInDiscordRPC = remoteSnap.ShowInDiscordRPC
	if remoteSnap.GuestAccess != "" {
		sess.GuestAccess = remoteSnap.GuestAccess
	}
	sess.Queue = namespaceFederatedQueue(localSessionID, remoteSnap.Queue)
	sess.CurrentIndex = remoteSnap.CurrentIndex
	sess.Playing = remoteSnap.Playing
	sess.PositionMs = remoteSnap.PositionMs
	var deltaMs int64
	if remoteServerNowMs > 0 {
		deltaMs = nowMs - remoteServerNowMs
	}
	if remoteSnap.PositionUpdatedAt != 0 {
		if remoteServerNowMs > 0 {
			sess.PositionUpdatedAt = remoteSnap.PositionUpdatedAt + deltaMs
		} else {
			sess.PositionUpdatedAt = remoteSnap.PositionUpdatedAt
		}
	} else {
		sess.PositionUpdatedAt = nowMs
	}
	if remoteSnap.StartAtMs != 0 && remoteServerNowMs > 0 {
		sess.StartAtMs = remoteSnap.StartAtMs + deltaMs
	} else {
		sess.StartAtMs = remoteSnap.StartAtMs
	}
	sess.SeekRevision = remoteSnap.SeekRevision
	sess.Shuffle = remoteSnap.Shuffle
	sess.RemoteDeviceCount = len(remoteSnap.Devices)
	if remoteSnap.RepeatMode != "" {
		sess.RepeatMode = remoteSnap.RepeatMode
	}
	sess.LastCommandDeviceID = ""
	sess.Revision++
	sess.UpdatedAtMs = nowMs
	h.broadcastLocked(entry)
	notifySnap = sess.clone()
	notifyFn = h.onSessionUpdated
	shouldNotify = true
	return notifySnap, nowMs, true
}

// CloseFederatedSession removes a mirrored federated session and closes all local SSE subscribers.
func (h *SharedSessionHub) CloseFederatedSession(localSessionID string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	entry := h.sessions[localSessionID]
	if entry == nil || !entry.session.IsFederated {
		return
	}
	h.deleteSessionLocked(localSessionID, entry)
}

// IsFederatedSession reports whether sessionID is a mirrored federated session.
func (h *SharedSessionHub) IsFederatedSession(sessionID string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	entry := h.sessions[strings.TrimSpace(sessionID)]
	return entry != nil && entry.session.IsFederated
}

// GetSession returns a snapshot of the session by ID, if present.
func (h *SharedSessionHub) GetSession(sessionID string) (SharedSession, int64, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	nowMs := h.nowMs()
	entry := h.sessions[strings.TrimSpace(sessionID)]
	if entry == nil {
		return SharedSession{}, nowMs, false
	}
	return entry.session.clone(), nowMs, true
}

// IsUserInSession reports whether username is an active member of sessionID.
func (h *SharedSessionHub) IsUserInSession(sessionID, username string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	entry := h.sessions[strings.TrimSpace(sessionID)]
	if entry == nil {
		return false
	}
	return entry.session.hasMember(username)
}
