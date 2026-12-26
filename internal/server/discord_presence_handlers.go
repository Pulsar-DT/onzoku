package server

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/pulsar-dt/onzoku/internal/db"
	"github.com/pulsar-dt/onzoku/internal/integrations"
	"github.com/pulsar-dt/onzoku/internal/subsonic"
	"github.com/pulsar-dt/onzoku/internal/types"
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

func discordQRSnapshotToType(snap integrations.DiscordQRSessionSnapshot) *types.OnzokuDiscordQR {
	return &types.OnzokuDiscordQR{
		SessionID: snap.SessionID,
		QRURL:     snap.QRURL,
		Status:    snap.Status,
		Username:  snap.Username,
		Error:     snap.Error,
		ExpiresAt: snap.ExpiresAt,
	}
}

func (s *Server) onzokuDiscordPresenceQRStartHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeOnzokuError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)
	if user == nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrWrongCredentials))
		return
	}
	if s.discordPresence == nil {
		s.respondError(w, r, &types.Error{Code: subsonic.ErrGeneric, Message: "discord presence not initialized"})
		return
	}
	snap, err := s.discordPresence.StartQRSession(ctx, user.ID)
	if err != nil {
		s.respondError(w, r, &types.Error{Code: subsonic.ErrGeneric, Message: err.Error()})
		return
	}
	resp := subsonic.NewResponse(nil)
	resp.DiscordQR = discordQRSnapshotToType(snap)
	s.respond(w, r, resp)
}

func (s *Server) onzokuDiscordPresenceQRStatusHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeOnzokuError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)
	if user == nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrWrongCredentials))
		return
	}
	if s.discordPresence == nil {
		s.respondError(w, r, &types.Error{Code: subsonic.ErrGeneric, Message: "discord presence not initialized"})
		return
	}
	sessionID := strings.TrimSpace(r.URL.Query().Get("sessionId"))
	if sessionID == "" {
		sessionID = strings.TrimSpace(r.FormValue("sessionId"))
	}
	if sessionID == "" {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		return
	}
	snap, ok := s.discordPresence.GetQRSessionStatus(user.ID, sessionID)
	if !ok {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
		return
	}
	resp := subsonic.NewResponse(nil)
	resp.DiscordQR = discordQRSnapshotToType(snap)
	s.respond(w, r, resp)
}

func (s *Server) onzokuDiscordPresenceQRCancelHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeOnzokuError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)
	if user == nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrWrongCredentials))
		return
	}
	if s.discordPresence == nil {
		s.respondError(w, r, &types.Error{Code: subsonic.ErrGeneric, Message: "discord presence not initialized"})
		return
	}
	sessionID := strings.TrimSpace(r.URL.Query().Get("sessionId"))
	if sessionID == "" && r.Body != nil {
		var body struct {
			SessionID string `json:"sessionId"`
		}
		if err := decodeJSONBodyLimited(r, &body, maxDiscordPresenceBodyBytes); err == nil {
			sessionID = strings.TrimSpace(body.SessionID)
		}
	}
	if sessionID == "" {
		sessionID = strings.TrimSpace(r.FormValue("sessionId"))
	}
	if sessionID == "" {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		return
	}
	snap, ok := s.discordPresence.CancelQRSession(user.ID, sessionID)
	if !ok {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
		return
	}
	resp := subsonic.NewResponse(nil)
	resp.DiscordQR = discordQRSnapshotToType(snap)
	s.respond(w, r, resp)
}

func isPubliclyReachableURL(rawURL string) bool {
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return false
	}
	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return false
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	if host == "" || host == "localhost" ||
		strings.HasSuffix(host, ".localhost") ||
		strings.HasSuffix(host, ".local") ||
		strings.HasSuffix(host, ".internal") ||
		strings.HasSuffix(host, ".lan") ||
		strings.HasSuffix(host, ".home") {
		return false
	}
	if ip := net.ParseIP(host); ip != nil {
		if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified() || ip.IsMulticast() {
			return false
		}
	}
	return true
}

func artistID3Names(artists []types.ArtistID3) []string {
	if len(artists) == 0 {
		return nil
	}
	names := make([]string, 0, len(artists))
	for _, a := range artists {
		if name := strings.TrimSpace(a.Name); name != "" {
			names = append(names, name)
		}
	}
	return names
}

func (s *Server) buildDiscordTrackState(ctx context.Context, userID string, tr *db.TrackModel, playing bool, posMs int64) integrations.DiscordPlaybackState {
	state := integrations.DiscordPlaybackState{
		TrackTitle:    tr.Title,
		Artist:        tr.Artist,
		DisplayArtist: tr.DisplayArtist,
		Artists:       artistID3Names(tr.ArtistsJSON),
		Album:         tr.Album,
		DurationMs:    int64(tr.Duration * 1000),
		PositionMs:    posMs,
		Playing:       playing,
	}

	albumMBID := strings.TrimSpace(tr.MBZReleaseGroupID)
	if albumMBID == "" {
		albumMBID = strings.TrimSpace(tr.MBZAlbumReleaseID)
	}

	var album *db.AlbumModel
	if tr.AlbumID.Valid && tr.AlbumID.String != "" && s.store != nil && s.store.Albums != nil {
		if a, err := s.store.Albums.GetAlbum(ctx, userID, tr.AlbumID.String); err == nil && a != nil {
			album = a
			if albumMBID == "" {
				albumMBID = strings.TrimSpace(a.MusicBrainzReleaseGroupID)
			}
			if albumMBID == "" {
				albumMBID = strings.TrimSpace(a.MusicBrainzAlbumID)
			}
		}
	}
	state.AlbumMBID = albumMBID

	if pubURL := s.discordPublicBaseURL(); pubURL != "" && s.store != nil && s.store.Interactions != nil {
		var coverID string
		if tr.EmbedArtPath != "" {
			coverID = "mf-" + tr.ID
		} else if album != nil && tr.DiscNumber > 0 && s.store.Tracks != nil {
			if p, err := s.store.Tracks.GetDiscArtPath(ctx, album.ID, tr.DiscNumber); err == nil && p != "" {
				coverID = fmt.Sprintf("al-%s-d%d", album.ID, tr.DiscNumber)
			}
		}
		if coverID == "" && album != nil && (album.EmbedArtPath != "" || album.LargeImageURL != "" || album.MediumImageURL != "" || album.SmallImageURL != "") {
			coverID = "al-" + album.ID
		}
		if coverID != "" {
			if tok, err := s.store.Interactions.GetOrCreateCoverShare(ctx, coverID, userID); err == nil && tok != "" {
				state.PublicCoverURL = formatPublicCoverURL(pubURL, coverID, tok, 512)
			}
		}
	}

	return state
}

func (s *Server) buildDiscordFederatedTrackState(ctx context.Context, userID, trackID string, playing bool, posMs int64) (integrations.DiscordPlaybackState, bool) {
	sid, rtid, ok := parseFederatedTrackID(trackID)
	if !ok || s.federatedSessions == nil {
		return integrations.DiscordPlaybackState{}, false
	}
	child, err := s.federatedSessions.ResolveTrack(ctx, sid, rtid)
	if err != nil || child == nil {
		return integrations.DiscordPlaybackState{}, false
	}
	state := integrations.DiscordPlaybackState{
		TrackTitle:    child.Title,
		Artist:        child.Artist,
		DisplayArtist: child.DisplayArtist,
		Artists:       artistID3Names(child.Artists),
		Album:         child.Album,
		DurationMs:    int64(child.Duration) * 1000,
		PositionMs:    posMs,
		Playing:       playing,
	}
	coverArt := strings.TrimSpace(child.CoverArt)
	if isPubliclyReachableURL(coverArt) {
		state.PublicCoverURL = coverArt
	} else if coverArt != "" && s.store != nil && s.store.Interactions != nil {
		if pubURL := s.discordPublicBaseURL(); pubURL != "" {
			coverID := formatFederatedTrackID(sid, rtid)
			if tok, tokErr := s.store.Interactions.GetOrCreateCoverShare(ctx, coverID, userID); tokErr == nil && tok != "" {
				state.PublicCoverURL = formatPublicCoverURL(pubURL, coverID, tok, 512)
			}
		}
	}
	return state, true
}

func (s *Server) onSharedSessionUpdated(snap SharedSession) {
	if s.discordPresence == nil || s.store == nil {
		return
	}
	ctx := s.bgCtx
	if ctx == nil || ctx.Err() != nil {
		return
	}

	s.discordSyncMu.Lock()
	if s.discordSyncClosed {
		s.discordSyncMu.Unlock()
		return
	}
	if s.discordSyncPending == nil {
		s.discordSyncPending = make(map[string]SharedSession)
	}
	if prev, ok := s.discordSyncPending[snap.ID]; !ok || snap.Revision >= prev.Revision {
		s.discordSyncPending[snap.ID] = snap
	}
	if !s.discordSyncRunning {
		s.discordSyncRunning = true
		s.bgWG.Add(1)
		go s.runDiscordPresenceWorker(ctx)
	}
	s.discordSyncMu.Unlock()
}

type discordTrackUpdate struct {
	trackID string
	posMS   int64
	playing bool
}

type discordTrackCoalescer struct {
	mu      sync.Mutex
	closed  bool
	pending map[string]discordTrackUpdate
	running map[string]bool
}

var (
	discordTrackCoalescersMu sync.Mutex
	discordTrackCoalescers   = make(map[*Server]*discordTrackCoalescer)
)

func (s *Server) getDiscordTrackCoalescer(create bool) *discordTrackCoalescer {
	discordTrackCoalescersMu.Lock()
	defer discordTrackCoalescersMu.Unlock()
	c, ok := discordTrackCoalescers[s]
	if !ok && create {
		c = &discordTrackCoalescer{
			pending: make(map[string]discordTrackUpdate),
			running: make(map[string]bool),
		}
		discordTrackCoalescers[s] = c
	}
	return c
}

func (s *Server) stopDiscordPresenceWorker() {
	s.discordSyncMu.Lock()
	s.discordSyncClosed = true
	s.discordSyncPending = nil
	s.discordSyncMu.Unlock()

	discordTrackCoalescersMu.Lock()
	c := discordTrackCoalescers[s]
	delete(discordTrackCoalescers, s)
	discordTrackCoalescersMu.Unlock()
	if c != nil {
		c.mu.Lock()
		c.closed = true
		c.pending = nil
		c.mu.Unlock()
	}
}

func (s *Server) runDiscordPresenceWorker(ctx context.Context) {
	defer s.bgWG.Done()
	for {
		s.discordSyncMu.Lock()
		if ctx.Err() != nil || s.discordSyncClosed || len(s.discordSyncPending) == 0 {
			s.discordSyncRunning = false
			s.discordSyncMu.Unlock()
			return
		}
		batch := s.discordSyncPending
		s.discordSyncPending = make(map[string]SharedSession)
		s.discordSyncMu.Unlock()

		for _, snap := range batch {
			if ctx.Err() != nil {
				s.discordSyncMu.Lock()
				s.discordSyncRunning = false
				s.discordSyncMu.Unlock()
				return
			}
			s.syncDiscordPresenceForSession(ctx, snap)
		}
	}
}

func (s *Server) syncDiscordPresenceForSession(ctx context.Context, snap SharedSession) {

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
	if hasActiveOutput && snap.CurrentIndex >= 0 && snap.CurrentIndex < len(snap.Queue) {
		currentTrackID = snap.Queue[snap.CurrentIndex]
	}
	totalListeners := len(snap.Devices) + snap.RemoteDeviceCount
	if totalListeners < 1 {
		totalListeners = 1
	}
	joinCode := strings.TrimSpace(snap.JoinCode)
	showParty := snap.ShowInDiscordRPC && (totalListeners > 1 || snap.IsFederated || (snap.AllowOthers && joinCode != ""))
	var inviteURL string
	if showParty && snap.AllowOthers && joinCode != "" {
		var base string
		if snap.IsFederated {
			if rs := strings.TrimSpace(snap.RemoteServer); strings.HasPrefix(rs, "https://") {
				base = rs
			}
		}
		if base == "" {
			if pub := strings.TrimSpace(s.discordPublicBaseURL()); strings.HasPrefix(pub, "https://") {
				base = pub
			}
		}
		if base != "" {
			inviteURL = strings.TrimRight(base, "/") + "/session/" + url.PathEscape(joinCode)
		}
	}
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

		var state integrations.DiscordPlaybackState
		if _, _, isFed := parseFederatedTrackID(currentTrackID); isFed {
			if fedState, ok := s.buildDiscordFederatedTrackState(ctx, u.ID, currentTrackID, snap.Playing, snap.LivePositionMs(nowMs)); ok {
				state = fedState
			}
		} else if tr, terr := s.store.Tracks.GetTrack(ctx, u.ID, currentTrackID); terr == nil && tr != nil {
			state = s.buildDiscordTrackState(ctx, u.ID, tr, snap.Playing, snap.LivePositionMs(nowMs))
		}
		if state.TrackTitle == "" && state.FormattedArtist() == "" {
			continue
		}
		if showParty {
			state.PartyID = snap.ID
			state.PartySize = totalListeners
			state.InviteURL = inviteURL
		}
		s.discordPresence.UpdatePlayback(u.ID, state)
	}
}

func (s *Server) notifyDiscordTrackPlaybackAsync(userID, trackID string, posMS int64, playing bool) {
	if s.discordPresence == nil || s.store == nil || userID == "" {
		return
	}
	if s.bgCtx != nil && s.bgCtx.Err() != nil {
		return
	}
	parentCtx := s.bgCtx
	if parentCtx == nil {
		parentCtx = context.Background()
	}

	c := s.getDiscordTrackCoalescer(true)
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	if c.pending == nil {
		c.pending = make(map[string]discordTrackUpdate)
	}
	if c.running == nil {
		c.running = make(map[string]bool)
	}
	c.pending[userID] = discordTrackUpdate{
		trackID: trackID,
		posMS:   posMS,
		playing: playing,
	}
	if c.running[userID] {
		c.mu.Unlock()
		return
	}
	c.running[userID] = true
	s.bgWG.Add(1)
	c.mu.Unlock()

	go func(uid string) {
		defer s.bgWG.Done()
		for {
			c.mu.Lock()
			if c.closed || parentCtx.Err() != nil {
				delete(c.running, uid)
				delete(c.pending, uid)
				c.mu.Unlock()
				return
			}
			upd, ok := c.pending[uid]
			if !ok {
				delete(c.running, uid)
				c.mu.Unlock()
				return
			}
			delete(c.pending, uid)
			c.mu.Unlock()

			bgCtx, cancel := context.WithTimeout(parentCtx, 5*time.Second)
			s.notifyDiscordTrackPlayback(bgCtx, uid, upd.trackID, upd.posMS, upd.playing)
			cancel()
		}
	}(userID)
}

func (s *Server) notifyDiscordTrackPlayback(ctx context.Context, userID, trackID string, posMS int64, playing bool) {
	if s.discordPresence == nil || !s.discordPresence.IsEnabled(ctx, userID) {
		return
	}
	trackID = strings.TrimSpace(trackID)
	if trackID == "" {
		s.discordPresence.UpdatePlayback(userID, integrations.DiscordPlaybackState{
			Playing: false,
		})
		return
	}
	if sid, _, isFed := parseFederatedTrackID(trackID); isFed {
		u, uerr := s.store.Users.GetUser(ctx, userID)
		if uerr == nil && u != nil && s.sharedSessions != nil && s.sharedSessions.IsUserInSession(sid, u.UserName) {
			if state, ok := s.buildDiscordFederatedTrackState(ctx, userID, trackID, playing, posMS); ok {
				s.discordPresence.UpdatePlayback(userID, state)
				return
			}
		}
		if !playing {
			s.discordPresence.UpdatePlayback(userID, integrations.DiscordPlaybackState{
				Playing: false,
			})
		}
		return
	}
	tr, err := s.store.Tracks.GetTrack(ctx, userID, trackID)
	if err != nil || tr == nil {
		if !playing {
			s.discordPresence.UpdatePlayback(userID, integrations.DiscordPlaybackState{
				Playing: false,
			})
		}
		return
	}
	s.discordPresence.UpdatePlayback(userID, s.buildDiscordTrackState(ctx, userID, tr, playing, posMS))
}
