package server

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/rapidfuge/onzoku/internal/db"
	"github.com/rapidfuge/onzoku/internal/subsonic"
	"github.com/rapidfuge/onzoku/internal/types"
)

const (
	scrobblesDefaultLimit = 100
	scrobblesMaxLimit     = 1000
)

func (s *Server) getScrobblesHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)

	from, to, limit, err := parseScrobblesParams(r.Form.Get("from"), r.Form.Get("to"), r.Form.Get("limit"))
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}

	rows, err := s.store.Integrations.GetScrobbles(ctx, user.ID, from, to, r.Form.Get("id"), limit)
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}

	out := make([]types.Scrobble, 0, len(rows))
	for _, row := range rows {
		out = append(out, types.Scrobble{
			MediaFileID: row.MediaFileID,
			Time:        row.SubmissionTime.UTC().Format(time.RFC3339),
		})
	}
	resp := subsonic.NewResponse(nil)
	resp.Scrobbles = &types.Scrobbles{Scrobble: out}
	s.respond(w, r, resp)
}

func parseScrobblesParams(fromS, toS, limitS string) (time.Time, time.Time, int, error) {
	var from, to time.Time
	if fromS != "" {
		t, err := time.Parse(time.RFC3339, fromS)
		if err != nil {
			return time.Time{}, time.Time{}, 0, err
		}
		from = t
	}
	if toS != "" {
		t, err := time.Parse(time.RFC3339, toS)
		if err != nil {
			return time.Time{}, time.Time{}, 0, err
		}
		to = t
	}
	limit := scrobblesDefaultLimit
	if limitS != "" {
		n, err := strconv.Atoi(limitS)
		if err == nil {
			limit = n
		}
	}
	if limit <= 0 {
		limit = scrobblesDefaultLimit
	}
	if limit > scrobblesMaxLimit {
		limit = scrobblesMaxLimit
	}
	return from, to, limit, nil
}

func (s *Server) onzokuIntegrationsHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	target, code := s.onzokuResolveUser(ctx, r.Form.Get("user"))
	if code != 0 {
		s.respondError(w, r, subsonic.NewError(code))
		return
	}

	lb, err := s.store.Integrations.GetListenBrainzLink(ctx, target.ID)
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrUnauthorized))
		return
	}

	resp := subsonic.NewResponse(nil)
	resp.Integrations = &types.Integrations{
		ArtistInfo:       s.mbArtistInfoStatus(ctx),
		AlbumInfo:        s.mbAlbumInfoStatus(ctx),
		ListenBrainz:     lbStatus(lb),
		ListenBrainzSync: s.listenBrainzSyncStatus(ctx, target.ID, lb),
		AudioMuse:        s.audioMuseStatus(ctx),
	}
	s.respond(w, r, resp)
}

func (s *Server) listenBrainzSyncStatus(ctx context.Context, userID string, lb *db.ListenBrainzLink) *types.ListenBrainzSyncStatus {
	st := &types.ListenBrainzSyncStatus{Linked: lb != nil}
	if lb != nil {
		st.Username = lb.Username
	}
	row, err := s.store.Integrations.GetListenBrainzSync(ctx, userID)
	if err != nil || row == nil {
		return st
	}
	st.Syncing = row.Syncing
	st.Total = row.Total
	st.NextOffset = row.NextOffset
	if row.FirstSynced.Valid {
		st.FirstSynced = row.FirstSynced.Time.UTC().Format(time.RFC3339)
	}
	if row.LastSyncedAt.Valid {
		st.LastSynced = row.LastSyncedAt.Time.UTC().Format(time.RFC3339)
	}
	return st
}

func (s *Server) listenBrainzSyncHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	target, code := s.onzokuResolveUser(ctx, r.Form.Get("user"))
	if code != 0 {
		s.respondError(w, r, subsonic.NewError(code))
		return
	}
	link, err := s.store.Integrations.GetListenBrainzLink(ctx, target.ID)
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	if link == nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
		return
	}
	s.listenBzSync.StartUserSync(ctx, target.ID)
	s.log.Info("listenbrainz sync triggered", "user", target.ID)

	resp := subsonic.NewResponse(nil)
	resp.Integrations = &types.Integrations{ListenBrainzSync: s.listenBrainzSyncStatus(ctx, target.ID, link)}
	s.respond(w, r, resp)
}

func (s *Server) mbArtistInfoStatus(ctx context.Context) *types.ArtistInfoStatus {
	st := s.artistInfo.Status(ctx)
	return &types.ArtistInfoStatus{
		Enabled:  st.Enabled,
		Running:  st.Running,
		Total:    st.Total,
		Enriched: st.Enriched,
		Missing:  st.Missing,
	}
}

func (s *Server) musicBrainzArtistInfoHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if !s.artistInfo.Enabled() {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrUnauthorized))
		return
	}
	if name := r.Form.Get("artist"); name != "" {
		target, code := s.onzokuResolveUser(ctx, r.Form.Get("user"))
		if code != 0 {
			s.respondError(w, r, subsonic.NewError(code))
			return
		}
		id := name
		if a, err := s.store.Artists.GetArtistByName(ctx, target.ID, name); err == nil && a != nil {
			id = a.ID
		}
		s.artistInfo.Enqueue(ctx, id)
		s.log.Info("mb artist-info triggered", "artist", id)
	} else {
		s.artistInfo.StartPass(ctx)
		s.log.Info("mb artist-info pass triggered")
	}

	resp := subsonic.NewResponse(nil)
	resp.Integrations = &types.Integrations{ArtistInfo: s.mbArtistInfoStatus(ctx)}
	s.respond(w, r, resp)
}

func (s *Server) mbAlbumInfoStatus(ctx context.Context) *types.AlbumInfoStatus {
	st := s.albumInfo.Status(ctx)
	return &types.AlbumInfoStatus{
		Enabled:  st.Enabled,
		Running:  st.Running,
		Total:    st.Total,
		Enriched: st.Enriched,
		Missing:  st.Missing,
	}
}

func (s *Server) musicBrainzAlbumInfoHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if !s.albumInfo.Enabled() {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrUnauthorized))
		return
	}
	if name := r.Form.Get("album"); name != "" {
		target, code := s.onzokuResolveUser(ctx, r.Form.Get("user"))
		if code != 0 {
			s.respondError(w, r, subsonic.NewError(code))
			return
		}
		id := name
		if a, err := s.store.Albums.GetAlbumByName(ctx, target.ID, name); err == nil && a != nil {
			id = a.ID
		}
		s.albumInfo.Enqueue(ctx, id)
		s.log.Info("mb album-info triggered", "album", id)
	} else {
		s.albumInfo.StartPass(ctx)
		s.log.Info("mb album-info pass triggered")
	}

	resp := subsonic.NewResponse(nil)
	resp.Integrations = &types.Integrations{AlbumInfo: s.mbAlbumInfoStatus(ctx)}
	s.respond(w, r, resp)
}

func (s *Server) resyncListenBrainz(ctx context.Context) {
	if s.listenBz == nil || s.listenBzSync == nil {
		return
	}
	links, err := s.store.Integrations.ListListenBrainzLinks(ctx)
	if err != nil {
		s.log.Warn("listenbrainz resync: list links", "err", err)
		return
	}
	for _, l := range links {
		s.listenBzSync.StartUserSync(ctx, l.UserID)
	}
}

func (s *Server) audioMuseStatus(ctx context.Context) *types.AudioMuseStatus {
	client, ok := s.audioMuseClient(ctx)
	if !ok {
		return &types.AudioMuseStatus{Linked: false}
	}
	return &types.AudioMuseStatus{Linked: true, Username: client.BaseURL}
}

func lbStatus(lb *db.ListenBrainzLink) *types.IntegrationStatus {
	if lb == nil {
		return &types.IntegrationStatus{Linked: false}
	}
	return &types.IntegrationStatus{Linked: true, Username: lb.Username}
}

func (s *Server) listenBrainzLinkHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	target, code := s.onzokuResolveUser(ctx, r.Form.Get("user"))
	if code != 0 {
		s.respondError(w, r, subsonic.NewError(code))
		return
	}
	token := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(r.Form.Get("token")), "Token "))
	if token == "" {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		return
	}
	if s.listenBz == nil {
		s.log.Error("listenbrainz link: client not initialized", "user", target.ID)
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}

	username, err := s.listenBz.VerifyToken(ctx, token)
	if err != nil {
		s.log.Warn("listenbrainz link: verify failed", "user", target.ID, "err", err)
		errResp := subsonic.NewError(subsonic.ErrUnauthorized)
		errResp.Message = "ListenBrainz token rejected: " + err.Error()
		s.respondError(w, r, errResp)
		return
	}
	if err := s.store.Integrations.SetListenBrainzLink(ctx, &db.ListenBrainzLink{
		UserID:   target.ID,
		Token:    token,
		Username: username,
		LinkedAt: time.Now(),
	}); err != nil {
		s.log.Warn("listenbrainz link: store failed", "user", target.ID, "err", err)
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	if s.listenBzSync != nil {
		s.listenBzSync.StartUserSync(ctx, target.ID)
	}
	s.log.Info("listenbrainz linked", "user", target.ID, "lbUser", username)
	resp := subsonic.NewResponse(nil)
	resp.ListenBrainzLink = &types.ListenBrainzLinkResult{Username: username}
	s.respond(w, r, resp)
}

func (s *Server) listenBrainzUnlinkHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	target, code := s.onzokuResolveUser(ctx, r.Form.Get("user"))
	if code != 0 {
		s.respondError(w, r, subsonic.NewError(code))
		return
	}
	if err := s.store.Integrations.DeleteListenBrainzLink(ctx, target.ID); err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrUnauthorized))
		return
	}
	_ = s.store.Integrations.DeleteListenBrainzSync(ctx, target.ID)
	dropped, _ := s.store.Integrations.DropOutboxService(ctx, target.ID, db.OutboxServiceListenBrainz)
	s.log.Info("listenbrainz unlink", "user", target.ID, "pendingDropped", dropped)
	s.respondOK(w, r)
}
