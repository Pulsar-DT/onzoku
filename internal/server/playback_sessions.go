package server

import (
	"math"
	"sync"
	"time"
)

const (
	playbackStateStarting = "starting"
	playbackStatePlaying  = "playing"
	playbackStatePaused   = "paused"
	playbackStateStopped  = "stopped"
)

var playbackStates = map[string]bool{
	playbackStateStarting: true,
	playbackStatePlaying:  true,
	playbackStatePaused:   true,
	playbackStateStopped:  true,
}

const (
	playbackGCWindow            = 30 * time.Minute
	playbackMaxRemaining        = 24 * time.Hour
	maxPlaybackSessionsPerUser  = 32
	scrobbleMaxThresholdMS      = 240_000 // 4 minutes
	scrobbleFallbackThresholdMS = 30_000  // 30s fallback when duration is unknown
)

type playbackSession struct {
	userID    string
	mediaID   string
	mediaType string

	state      string
	posMS      int64
	rate       float64
	lastAt     time.Time
	noScrobble bool

	durationMS int64
	playedMS   int64
}

func scrobbleThresholdMS(durationMS int64) int64 {
	if durationMS <= 0 {
		return scrobbleFallbackThresholdMS
	}
	half := durationMS / 2
	if half > scrobbleMaxThresholdMS {
		return scrobbleMaxThresholdMS
	}
	return half
}

func (s *playbackSession) shouldScrobble() bool {
	return !s.noScrobble && s.playedMS >= scrobbleThresholdMS(s.durationMS)
}

func (s *playbackSession) accumulatePlayed(now time.Time) {
	if s.state != playbackStatePlaying || s.lastAt.IsZero() {
		return
	}
	elapsed := now.Sub(s.lastAt)
	if elapsed <= 0 {
		return
	}
	r := s.rate
	if math.IsNaN(r) || math.IsInf(r, 0) || r <= 0 {
		r = 1.0
	}
	deltaF := elapsed.Seconds() * r * 1000
	if math.IsNaN(deltaF) || deltaF <= 0 {
		return
	}
	maxDelta := int64(playbackGCWindow / time.Millisecond)
	if s.durationMS > 0 && s.durationMS < maxDelta {
		maxDelta = s.durationMS
	}
	var deltaMS int64
	if math.IsInf(deltaF, 0) || deltaF >= float64(maxDelta) {
		deltaMS = maxDelta
	} else {
		deltaMS = int64(deltaF)
	}
	s.playedMS += deltaMS
}

func (s *playbackSession) positionAt(now time.Time) int64 {
	basePos := s.posMS
	if basePos < 0 {
		basePos = 0
	}
	if s.durationMS > 0 && basePos >= s.durationMS {
		return s.durationMS
	}
	if s.state != playbackStatePlaying || math.IsNaN(s.rate) || math.IsInf(s.rate, 0) || s.rate <= 0 {
		return basePos
	}
	elapsed := now.Sub(s.lastAt)
	if elapsed <= 0 {
		return basePos
	}
	deltaF := elapsed.Seconds() * s.rate * 1000
	if math.IsNaN(deltaF) || deltaF <= 0 {
		return basePos
	}
	if s.durationMS > 0 && (math.IsInf(deltaF, 0) || deltaF >= float64(s.durationMS-basePos)) {
		return s.durationMS
	}
	if math.IsInf(deltaF, 0) || deltaF >= float64(math.MaxInt64-basePos) {
		return math.MaxInt64
	}
	pos := basePos + int64(deltaF)
	if s.durationMS > 0 && pos > s.durationMS {
		return s.durationMS
	}
	return pos
}

func (s *playbackSession) expireAt() time.Time {
	base := s.lastAt
	if s.state == playbackStatePlaying && s.durationMS > 0 && !math.IsNaN(s.rate) && !math.IsInf(s.rate, 0) && s.rate > 0 {
		basePos := s.posMS
		if basePos < 0 {
			basePos = 0
		}
		remaining := float64(s.durationMS - basePos)
		if remaining > 0 {
			remNS := remaining / s.rate * float64(time.Millisecond)
			var extra time.Duration
			if math.IsNaN(remNS) || math.IsInf(remNS, 0) || remNS >= float64(playbackMaxRemaining) {
				extra = playbackMaxRemaining
			} else {
				extra = time.Duration(remNS)
			}
			base = s.lastAt.Add(extra)
		}
	}
	return base.Add(playbackGCWindow)
}

// PlaybackManager holds the in-memory playback sessions.
type PlaybackManager struct {
	mu       sync.Mutex
	sessions map[string]*playbackSession
	now      func() time.Time
}

func NewPlaybackManager() *PlaybackManager {
	return &PlaybackManager{
		sessions: make(map[string]*playbackSession),
		now:      time.Now,
	}
}

func (m *PlaybackManager) currentTime() time.Time {
	if m.now != nil {
		return m.now()
	}
	return time.Now()
}

func playbackKey(userID, mediaID string) string {
	return userID + "\x00" + mediaID
}

// Report applies one reportPlayback event and returns the session.
func (m *PlaybackManager) Report(userID, mediaID, mediaType, state string, posMS int64, rate float64, noScrobble bool, hasIgnore bool, durationMS int64) *playbackSession {
	if posMS < 0 {
		posMS = 0
	}
	now := m.currentTime()
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sweepLocked(now)

	key := playbackKey(userID, mediaID)
	if state == playbackStateStarting {
		if _, exists := m.sessions[key]; !exists {
			m.evictOldestForUserLocked(userID)
		}
		startRate := rate
		if math.IsNaN(startRate) || math.IsInf(startRate, 0) || startRate <= 0 {
			startRate = 1.0
		}
		sess := &playbackSession{
			userID: userID, mediaID: mediaID, mediaType: mediaType,
			state: state, posMS: posMS, rate: startRate, lastAt: now,
			noScrobble: noScrobble, durationMS: durationMS,
		}
		m.sessions[key] = sess
		cp := *sess
		return &cp
	}
	sess := m.sessions[key]
	if sess == nil {
		m.evictOldestForUserLocked(userID)
		sess = &playbackSession{
			userID: userID, mediaID: mediaID, mediaType: mediaType,
			rate: 1.0, durationMS: durationMS,
		}
		m.sessions[key] = sess
	}
	if durationMS > 0 {
		sess.durationMS = durationMS
	}
	sess.accumulatePlayed(now)
	sess.state = state
	sess.posMS = posMS
	if !math.IsNaN(rate) && !math.IsInf(rate, 0) && rate > 0 {
		sess.rate = rate
	}
	sess.lastAt = now
	if hasIgnore {
		sess.noScrobble = noScrobble
	}
	cp := *sess
	if state == playbackStateStopped {
		sess.playedMS = 0
	}
	return &cp
}

// Snapshot returns a copy of the live sessions (expired ones dropped).
func (m *PlaybackManager) Snapshot() map[string]*playbackSession {
	now := m.currentTime()
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sweepLocked(now)
	out := make(map[string]*playbackSession, len(m.sessions))
	for k, v := range m.sessions {
		cp := *v
		out[k] = &cp
	}
	return out
}

func (m *PlaybackManager) evictOldestForUserLocked(userID string) {
	count := 0
	var oldestKey string
	var oldestAt time.Time
	for k, s := range m.sessions {
		if s.userID != userID {
			continue
		}
		count++
		if oldestKey == "" || s.lastAt.Before(oldestAt) || (s.lastAt.Equal(oldestAt) && k < oldestKey) {
			oldestKey = k
			oldestAt = s.lastAt
		}
	}
	if count >= maxPlaybackSessionsPerUser && oldestKey != "" {
		delete(m.sessions, oldestKey)
	}
}

func (m *PlaybackManager) sweepLocked(now time.Time) {
	for k, s := range m.sessions {
		if now.After(s.expireAt()) {
			delete(m.sessions, k)
		}
	}
}
