package server

import (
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

const playbackGCWindow = 30 * time.Minute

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
}

func (s *playbackSession) positionAt(now time.Time) int64 {
	if s.state != playbackStatePlaying || s.rate <= 0 {
		return s.posMS
	}
	pos := s.posMS + int64(now.Sub(s.lastAt).Seconds()*s.rate*1000)
	if s.durationMS > 0 && pos > s.durationMS {
		pos = s.durationMS
	}
	return pos
}

func (s *playbackSession) expireAt() time.Time {
	base := s.lastAt
	if s.state == playbackStatePlaying && s.durationMS > 0 && s.rate > 0 {
		remaining := float64(s.durationMS - s.posMS)
		if remaining < 0 {
			remaining = 0
		}
		base = s.lastAt.Add(time.Duration(remaining / s.rate * float64(time.Millisecond)))
	}
	return base.Add(playbackGCWindow)
}

// PlaybackManager holds the in-memory playback sessions.
type PlaybackManager struct {
	mu       sync.Mutex
	sessions map[string]*playbackSession
}

func NewPlaybackManager() *PlaybackManager {
	return &PlaybackManager{sessions: make(map[string]*playbackSession)}
}

func playbackKey(userID, mediaID string) string {
	return userID + "\x00" + mediaID
}

// Report applies one reportPlayback event and returns the session.
func (m *PlaybackManager) Report(userID, mediaID, mediaType, state string, posMS int64, rate float64, noScrobble bool, hasIgnore bool, durationMS int64) *playbackSession {
	now := time.Now()
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sweepLocked(now)

	key := playbackKey(userID, mediaID)
	if state == playbackStateStarting {
		sess := &playbackSession{
			userID: userID, mediaID: mediaID, mediaType: mediaType,
			state: state, posMS: posMS, rate: rate, lastAt: now,
			noScrobble: noScrobble, durationMS: durationMS,
		}
		m.sessions[key] = sess
		cp := *sess
		return &cp
	}
	sess := m.sessions[key]
	if sess == nil {
		sess = &playbackSession{
			userID: userID, mediaID: mediaID, mediaType: mediaType,
			rate: 1.0, durationMS: durationMS,
		}
		m.sessions[key] = sess
	}
	sess.state = state
	sess.posMS = posMS
	if rate > 0 {
		sess.rate = rate
	}
	sess.lastAt = now
	if hasIgnore {
		sess.noScrobble = noScrobble
	}
	if durationMS > 0 {
		sess.durationMS = durationMS
	}
	cp := *sess
	return &cp
}

// Snapshot returns a copy of the live sessions (expired ones dropped).
func (m *PlaybackManager) Snapshot() map[string]*playbackSession {
	now := time.Now()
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

func (m *PlaybackManager) sweepLocked(now time.Time) {
	for k, s := range m.sessions {
		if now.After(s.expireAt()) {
			delete(m.sessions, k)
		}
	}
}
