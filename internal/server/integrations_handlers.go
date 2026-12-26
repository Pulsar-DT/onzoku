package server

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/pulsar-dt/onzoku/internal/db"
	"github.com/pulsar-dt/onzoku/internal/subsonic"
	"github.com/pulsar-dt/onzoku/internal/types"
)

const (
	scrobblesDefaultLimit = 100
	scrobblesMaxLimit     = 1000
)

func (s *Server) getScrobblesHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)

	from, to, limit, offset, err := parseScrobblesParams(r.Form.Get("from"), r.Form.Get("to"), r.Form.Get("limit"), r.Form.Get("offset"))
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}

	rows, err := s.store.Integrations.GetScrobbles(ctx, user.ID, from, to, r.Form.Get("id"), limit, offset)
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

func parseScrobblesParams(fromS, toS, limitS, offsetS string) (time.Time, time.Time, int, int, error) {
	var from, to time.Time
	if fromS != "" {
		t, err := time.Parse(time.RFC3339, fromS)
		if err != nil {
			return time.Time{}, time.Time{}, 0, 0, err
		}
		from = t
	}
	if toS != "" {
		t, err := time.Parse(time.RFC3339, toS)
		if err != nil {
			return time.Time{}, time.Time{}, 0, 0, err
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
	offset := 0
	if offsetS != "" {
		n, err := strconv.Atoi(offsetS)
		if err != nil || n < 0 {
			return time.Time{}, time.Time{}, 0, 0, errors.New("invalid offset")
		}
		offset = n
	}
	return from, to, limit, offset, nil
}

func parseOptionalLibraryIDWithBody(r *http.Request) (int, error) {
	libraryID, err := parseOptionalLibraryIDParam(r)
	if err != nil {
		return 0, err
	}
	if r.Body != nil {
		var body struct {
			LibraryID int `json:"libraryId"`
		}
		if err := decodeJSONBody(r, &body); err == nil {
			if body.LibraryID < 0 {
				return 0, errors.New("invalid libraryId")
			}
			if body.LibraryID > 0 && libraryID == 0 {
				libraryID = body.LibraryID
			}
		} else if !errors.Is(err, io.EOF) {
			return 0, errors.New("invalid JSON body: " + err.Error())
		}
	}
	return libraryID, nil
}

func (s *Server) onzokuIntegrationsHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)
	target, code := s.onzokuResolveUser(ctx, r.Form.Get("user"))
	if code != 0 {
		s.respondError(w, r, subsonic.NewError(code))
		return
	}

	libraryID, err := parseOptionalLibraryIDParam(r)
	if err != nil {
		s.respondError(w, r, &types.Error{
			Code:    subsonic.ErrGeneric,
			Message: err.Error(),
		})
		return
	}

	var (
		artistInfo *types.ArtistInfoStatus
		albumInfo  *types.AlbumInfoStatus
	)
	if libraryID > 0 {
		if !canAccessLibrary(user, libraryID) {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrForbidden))
			return
		}
		libs := []int{libraryID}
		artistInfo = s.mbArtistInfoStatusForLibraries(ctx, libs)
		albumInfo = s.mbAlbumInfoStatusForLibraries(ctx, libs)
	} else if !user.AdminRole {
		artistInfo = s.mbArtistInfoStatusForLibraries(ctx, user.Folder)
		albumInfo = s.mbAlbumInfoStatusForLibraries(ctx, user.Folder)
	} else {
		artistInfo = s.mbArtistInfoStatus(ctx)
		albumInfo = s.mbAlbumInfoStatus(ctx)
	}

	lb, err := s.store.Integrations.GetListenBrainzLink(ctx, target.ID)
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}

	resp := subsonic.NewResponse(nil)
	resp.Integrations = &types.Integrations{
		ArtistInfo:       artistInfo,
		AlbumInfo:        albumInfo,
		ListenBrainz:     lbStatus(lb),
		ListenBrainzSync: s.listenBrainzSyncStatus(ctx, target.ID, lb),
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

func (s *Server) mbArtistInfoStatusForLibraries(ctx context.Context, libraryIDs []int) *types.ArtistInfoStatus {
	st := s.artistInfo.StatusForLibraries(ctx, libraryIDs)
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
	user := subsonic.UserFromContext(ctx)
	if user == nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrForbidden))
		return
	}
	if !s.artistInfo.Enabled() {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrUnauthorized))
		return
	}

	libraryID, err := parseOptionalLibraryIDWithBody(r)
	if err != nil {
		s.respondError(w, r, &types.Error{
			Code:    subsonic.ErrGeneric,
			Message: err.Error(),
		})
		return
	}
	if libraryID > 0 && !canAccessLibrary(user, libraryID) {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrForbidden))
		return
	}

	var status *types.ArtistInfoStatus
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
		if libraryID > 0 {
			status = s.mbArtistInfoStatusForLibraries(ctx, []int{libraryID})
		} else if !user.AdminRole {
			status = s.mbArtistInfoStatusForLibraries(ctx, user.Folder)
		} else {
			status = s.mbArtistInfoStatus(ctx)
		}
	} else if libraryID > 0 {
		libs := []int{libraryID}
		s.artistInfo.StartPassForLibraries(ctx, libs)
		s.log.Info("mb artist-info pass triggered", "libraryId", libraryID)
		status = s.mbArtistInfoStatusForLibraries(ctx, libs)
	} else if !user.AdminRole {
		if len(user.Folder) == 0 {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrForbidden))
			return
		}
		s.artistInfo.StartPassForLibraries(ctx, user.Folder)
		s.log.Info("mb artist-info pass triggered", "libraries", user.Folder)
		status = s.mbArtistInfoStatusForLibraries(ctx, user.Folder)
	} else {
		s.artistInfo.StartPass(ctx)
		s.log.Info("mb artist-info pass triggered")
		status = s.mbArtistInfoStatus(ctx)
	}

	resp := subsonic.NewResponse(nil)
	resp.Integrations = &types.Integrations{ArtistInfo: status}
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

func (s *Server) mbAlbumInfoStatusForLibraries(ctx context.Context, libraryIDs []int) *types.AlbumInfoStatus {
	st := s.albumInfo.StatusForLibraries(ctx, libraryIDs)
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
	user := subsonic.UserFromContext(ctx)
	if user == nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrForbidden))
		return
	}
	if !s.albumInfo.Enabled() {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrUnauthorized))
		return
	}

	libraryID, err := parseOptionalLibraryIDWithBody(r)
	if err != nil {
		s.respondError(w, r, &types.Error{
			Code:    subsonic.ErrGeneric,
			Message: err.Error(),
		})
		return
	}
	if libraryID > 0 && !canAccessLibrary(user, libraryID) {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrForbidden))
		return
	}

	var status *types.AlbumInfoStatus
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
		if libraryID > 0 {
			status = s.mbAlbumInfoStatusForLibraries(ctx, []int{libraryID})
		} else if !user.AdminRole {
			status = s.mbAlbumInfoStatusForLibraries(ctx, user.Folder)
		} else {
			status = s.mbAlbumInfoStatus(ctx)
		}
	} else if libraryID > 0 {
		libs := []int{libraryID}
		s.albumInfo.StartPassForLibraries(ctx, libs)
		s.log.Info("mb album-info pass triggered", "libraryId", libraryID)
		status = s.mbAlbumInfoStatusForLibraries(ctx, libs)
	} else if !user.AdminRole {
		if len(user.Folder) == 0 {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrForbidden))
			return
		}
		s.albumInfo.StartPassForLibraries(ctx, user.Folder)
		s.log.Info("mb album-info pass triggered", "libraries", user.Folder)
		status = s.mbAlbumInfoStatusForLibraries(ctx, user.Folder)
	} else {
		s.albumInfo.StartPass(ctx)
		s.log.Info("mb album-info pass triggered")
		status = s.mbAlbumInfoStatus(ctx)
	}

	resp := subsonic.NewResponse(nil)
	resp.Integrations = &types.Integrations{AlbumInfo: status}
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
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	_ = s.store.Integrations.DeleteListenBrainzSync(ctx, target.ID)
	dropped, _ := s.store.Integrations.DropOutboxService(ctx, target.ID, db.OutboxServiceListenBrainz)
	s.log.Info("listenbrainz unlink", "user", target.ID, "pendingDropped", dropped)
	s.respondOK(w, r)
}
