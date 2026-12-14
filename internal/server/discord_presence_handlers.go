package server

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/rapidfuge/onzoku/internal/integrations"
	"github.com/rapidfuge/onzoku/internal/subsonic"
)

const maxDiscordPresenceBodyBytes = 16 << 10 // 16 KiB

func (s *Server) onzokuDiscordPresenceHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)
	if user == nil {
		writeOnzokuError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	if s.discordPresence == nil {
		writeOnzokuError(w, http.StatusServiceUnavailable, "discord presence not initialized")
		return
	}

	switch r.Method {
	case http.MethodGet:
		cfg, err := s.discordPresence.GetConfig(ctx, user.ID)
		if err != nil {
			writeOnzokuError(w, http.StatusInternalServerError, "failed to load discord presence config")
			return
		}
		writeOnzokuJSON(w, http.StatusOK, cfg)

	case http.MethodPut, http.MethodPost:
		if r.Body != nil {
			r.Body = http.MaxBytesReader(w, r.Body, maxDiscordPresenceBodyBytes)
		}
		var req integrations.DiscordPresenceUpdateRequest
		if err := decodeJSONBodyLimited(r, &req, maxDiscordPresenceBodyBytes); err != nil {
			if errors.Is(err, errRequestBodyTooLarge) {
				writeOnzokuError(w, http.StatusRequestEntityTooLarge, "request body too large")
				return
			}
			writeOnzokuError(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		cfg, err := s.discordPresence.SaveConfig(ctx, user.ID, req)
		if err != nil {
			writeOnzokuError(w, http.StatusInternalServerError, "failed to save discord presence config")
			return
		}
		writeOnzokuJSON(w, http.StatusOK, cfg)

	case http.MethodDelete:
		cfg, err := s.discordPresence.DeleteConfig(ctx, user.ID)
		if err != nil {
			writeOnzokuError(w, http.StatusInternalServerError, "failed to delete discord presence config")
			return
		}
		writeOnzokuJSON(w, http.StatusOK, cfg)

	default:
		writeOnzokuError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (s *Server) onSharedSessionUpdated(snap SharedSession) {
	if s.discordPresence == nil || s.store == nil {
		return
	}
	ctx := s.bgCtx
	if ctx == nil || ctx.Err() != nil {
		return
	}

	// Collect unique non-guest usernames participating in this session.
	seen := make(map[string]struct{}, len(snap.Devices))
	usernames := make([]string, 0, len(snap.Devices))
	hasActiveOutput := false
	for _, d := range snap.Devices {
		if d.IsOutputActive {
			hasActiveOutput = true
		}
		if d.IsGuest || d.Username == "" {
			continue
		}
		if _, ok := seen[d.Username]; !ok {
			seen[d.Username] = struct{}{}
			usernames = append(usernames, d.Username)
		}
	}
	if len(usernames) == 0 {
		return
	}

	var currentTrackID string
	if snap.Playing && hasActiveOutput && snap.CurrentIndex >= 0 && snap.CurrentIndex < len(snap.Queue) {
		currentTrackID = snap.Queue[snap.CurrentIndex]
	}
	partySize := len(snap.Devices) + snap.RemoteDeviceCount
	nowMs := time.Now().UTC().UnixMilli()

	for _, uname := range usernames {
		u, err := s.store.Users.GetUserByUsername(ctx, uname)
		if err != nil || u == nil {
			continue
		}
		if !s.discordPresence.IsEnabled(ctx, u.ID) {
			continue
		}

		if currentTrackID == "" {
			s.discordPresence.UpdatePlayback(u.ID, integrations.DiscordPlaybackState{
				Playing: false,
			})
			continue
		}

		state := integrations.DiscordPlaybackState{
			Playing:    true,
			PositionMs: snap.LivePositionMs(nowMs),
			PartyID:    snap.ID,
			PartySize:  partySize,
		}
		if sid, rtid, ok := parseFederatedTrackID(currentTrackID); ok && s.federatedSessions != nil {
			if child, rerr := s.federatedSessions.ResolveTrack(ctx, sid, rtid); rerr == nil && child != nil {
				state.TrackTitle = child.Title
				state.Artist = child.Artist
				state.Album = child.Album
				state.DurationMs = int64(child.Duration) * 1000
			}
		} else if tr, terr := s.store.Tracks.GetTrack(ctx, u.ID, currentTrackID); terr == nil && tr != nil {
			state.TrackTitle = tr.Title
			state.Artist = tr.Artist
			state.Album = tr.Album
			state.DurationMs = int64(tr.Duration * 1000)
		}
		if state.TrackTitle == "" && state.Artist == "" {
			continue
		}
		s.discordPresence.UpdatePlayback(u.ID, state)
	}
}

func (s *Server) notifyDiscordTrackPlayback(ctx context.Context, userID, trackID string, posMS int64, playing bool) {
	if s.discordPresence == nil || !s.discordPresence.IsEnabled(ctx, userID) {
		return
	}
	if !playing {
		s.discordPresence.UpdatePlayback(userID, integrations.DiscordPlaybackState{
			Playing: false,
		})
		return
	}
	tr, err := s.store.Tracks.GetTrack(ctx, userID, trackID)
	if err != nil || tr == nil {
		return
	}
	s.discordPresence.UpdatePlayback(userID, integrations.DiscordPlaybackState{
		TrackTitle: tr.Title,
		Artist:     tr.Artist,
		Album:      tr.Album,
		DurationMs: int64(tr.Duration * 1000),
		PositionMs: posMS,
		Playing:    true,
	})
}
