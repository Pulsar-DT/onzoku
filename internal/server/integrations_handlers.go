package server

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/pulsar-dt/onzoku/internal/db"
	"github.com/pulsar-dt/onzoku/internal/integrations"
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

type scrobbleTargetAPIView struct {
	ID                string    `json:"id"`
	Name              string    `json:"name"`
	BaseURL           string    `json:"baseUrl"`
	Username          string    `json:"username,omitempty"`
	HasToken          bool      `json:"hasToken"`
	Enabled           bool      `json:"enabled"`
	ScrobbleEnabled   bool      `json:"scrobbleEnabled"`
	NowPlayingEnabled bool      `json:"nowPlayingEnabled"`
	LoveEnabled       bool      `json:"loveEnabled"`
	CreatedAt         time.Time `json:"createdAt"`
	UpdatedAt         time.Time `json:"updatedAt"`
}

func toScrobbleTargetAPIView(t *db.ScrobbleTarget) scrobbleTargetAPIView {
	return scrobbleTargetAPIView{
		ID:                t.ID,
		Name:              t.Name,
		BaseURL:           t.BaseURL,
		Username:          t.Username,
		HasToken:          t.Token != "",
		Enabled:           t.Enabled,
		ScrobbleEnabled:   t.ScrobbleEnabled,
		NowPlayingEnabled: t.NowPlayingEnabled,
		LoveEnabled:       t.LoveEnabled,
		CreatedAt:         t.CreatedAt,
		UpdatedAt:         t.UpdatedAt,
	}
}

type scrobbleTargetPayload struct {
	ID                string  `json:"id"`
	Action            string  `json:"action"`
	Name              *string `json:"name"`
	BaseURL           string  `json:"baseUrl"`
	Token             *string `json:"token"`
	Enabled           *bool   `json:"enabled"`
	ScrobbleEnabled   *bool   `json:"scrobbleEnabled"`
	NowPlayingEnabled *bool   `json:"nowPlayingEnabled"`
	LoveEnabled       *bool   `json:"loveEnabled"`
	Verify            *bool   `json:"verify"`
}

func parseScrobbleTargetPayload(r *http.Request) (scrobbleTargetPayload, error) {
	var p scrobbleTargetPayload
	ct := strings.ToLower(r.Header.Get("Content-Type"))
	if strings.Contains(ct, "application/json") && r.Body != nil {
		dec := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 1<<20))
		if err := dec.Decode(&p); err != nil && !errors.Is(err, io.EOF) {
			return p, err
		}
	}
	if p.ID == "" {
		p.ID = strings.TrimSpace(r.FormValue("id"))
	}
	if p.Action == "" {
		p.Action = strings.TrimSpace(r.FormValue("action"))
	}
	if p.Name == nil {
		if _, ok := r.Form["name"]; ok {
			v := strings.TrimSpace(r.FormValue("name"))
			p.Name = &v
		}
	}
	if p.BaseURL == "" {
		p.BaseURL = strings.TrimSpace(r.FormValue("baseUrl"))
	}
	if p.Token == nil {
		if _, ok := r.Form["token"]; ok {
			v := strings.TrimSpace(r.FormValue("token"))
			p.Token = &v
		}
	}
	parseOptBool := func(key string, dst **bool) error {
		if *dst != nil {
			return nil
		}
		if raw := strings.TrimSpace(r.FormValue(key)); raw != "" {
			b, err := strconv.ParseBool(raw)
			if err != nil {
				return err
			}
			*dst = &b
		}
		return nil
	}
	if err := parseOptBool("enabled", &p.Enabled); err != nil {
		return p, err
	}
	if err := parseOptBool("scrobbleEnabled", &p.ScrobbleEnabled); err != nil {
		return p, err
	}
	if err := parseOptBool("nowPlayingEnabled", &p.NowPlayingEnabled); err != nil {
		return p, err
	}
	if err := parseOptBool("loveEnabled", &p.LoveEnabled); err != nil {
		return p, err
	}
	if err := parseOptBool("verify", &p.Verify); err != nil {
		return p, err
	}
	return p, nil
}

func newScrobbleTargetID() string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return "st-" + hex.EncodeToString(b[:])
}

func (s *Server) scrobbleTargetsRepo() *db.ScrobbleTargetsRepo {
	repo, _ := db.NewScrobbleTargetsRepo(s.store.DB())
	return repo
}

func (s *Server) scrobbleTargetsAllowPrivate() bool {
	return s.config != nil && s.config.WebhooksAllowPrivate
}

// onzokuScrobbleTargetsHandler manages per-user ListenBrainz-compatible scrobble targets
// (official ListenBrainz, Maloja, Koito, Libre.fm LB-compat, self-hosted LB instances, etc.).
// Supports RESTful routes (/rest/onzoku/integrations/scrobbleTargets[/{id}[/test]]) and
// action-parameter Subsonic-style calls (action=list|add|update|delete|test).
func (s *Server) onzokuScrobbleTargetsHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	targetUser, code := s.onzokuResolveUser(ctx, r.Form.Get("user"))
	if code != 0 {
		s.respondError(w, r, subsonic.NewError(code))
		return
	}

	pathID := ""
	isTestSubroute := false
	const prefix = "/rest/onzoku/integrations/scrobbleTargets/"
	if strings.HasPrefix(r.URL.Path, prefix) {
		rest := strings.Trim(strings.TrimPrefix(r.URL.Path, prefix), "/")
		if rest != "" {
			parts := strings.Split(rest, "/")
			pathID = parts[0]
			if len(parts) > 1 && parts[1] == "test" {
				isTestSubroute = true
			}
		}
	}

	if isTestSubroute {
		s.handleScrobbleTargetTest(w, r, targetUser.ID, pathID)
		return
	}

	action := strings.ToLower(strings.TrimSpace(r.FormValue("action")))
	switch {
	case (r.Method == http.MethodGet && action == "") || action == "list":
		s.handleScrobbleTargetListOrGet(w, r, targetUser.ID, pathID)
	case r.Method == http.MethodDelete || action == "delete":
		s.handleScrobbleTargetDelete(w, r, targetUser.ID, pathID)
	case action == "test":
		s.handleScrobbleTargetTest(w, r, targetUser.ID, pathID)
	case r.Method == http.MethodPut || r.Method == http.MethodPatch || action == "update":
		s.handleScrobbleTargetUpdate(w, r, targetUser.ID, pathID)
	case r.Method == http.MethodPost || action == "add" || action == "create":
		s.handleScrobbleTargetCreate(w, r, targetUser.ID)
	default:
		writeOnzokuError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (s *Server) handleScrobbleTargetListOrGet(w http.ResponseWriter, r *http.Request, userID, pathID string) {
	ctx := r.Context()
	repo := s.scrobbleTargetsRepo()
	id := pathID
	if id == "" {
		id = strings.TrimSpace(r.FormValue("id"))
	}
	if id != "" {
		t, err := repo.Get(ctx, userID, id)
		if err != nil {
			writeOnzokuError(w, http.StatusInternalServerError, "failed to load scrobble target")
			return
		}
		if t == nil {
			writeOnzokuError(w, http.StatusNotFound, "scrobble target not found")
			return
		}
		writeOnzokuJSON(w, http.StatusOK, map[string]any{
			"target": toScrobbleTargetAPIView(t),
		})
		return
	}
	list, err := repo.ListByUser(ctx, userID)
	if err != nil {
		writeOnzokuError(w, http.StatusInternalServerError, "failed to list scrobble targets")
		return
	}
	views := make([]scrobbleTargetAPIView, 0, len(list))
	for _, t := range list {
		views = append(views, toScrobbleTargetAPIView(t))
	}
	writeOnzokuJSON(w, http.StatusOK, map[string]any{
		"targets": views,
	})
}

func (s *Server) handleScrobbleTargetCreate(w http.ResponseWriter, r *http.Request, userID string) {
	ctx := r.Context()
	p, err := parseScrobbleTargetPayload(r)
	if err != nil {
		writeOnzokuError(w, http.StatusBadRequest, "invalid request payload")
		return
	}
	allowPrivate := s.scrobbleTargetsAllowPrivate()
	normalizedURL, err := integrations.ValidateScrobbleTargetURL(p.BaseURL, allowPrivate)
	if err != nil {
		writeOnzokuError(w, http.StatusBadRequest, err.Error())
		return
	}
	rawToken := ""
	if p.Token != nil {
		rawToken = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(*p.Token), "Token "))
	}
	if rawToken == "" {
		writeOnzokuError(w, http.StatusBadRequest, "scrobble target token is required")
		return
	}

	verify := true
	if p.Verify != nil {
		verify = *p.Verify
	}
	username := ""
	if verify {
		res, err := integrations.TestScrobbleTarget(ctx, normalizedURL, rawToken, allowPrivate)
		if err != nil {
			writeOnzokuError(w, http.StatusBadRequest, "scrobble target verification failed: "+err.Error())
			return
		}
		username = res.Username
	}

	encToken, err := integrations.EncryptScrobbleToken(rawToken)
	if err != nil {
		writeOnzokuError(w, http.StatusInternalServerError, "failed to encrypt scrobble target token")
		return
	}

	name := ""
	if p.Name != nil {
		name = strings.TrimSpace(*p.Name)
	}
	if name == "" {
		name = normalizedURL
	}
	enabled := true
	if p.Enabled != nil {
		enabled = *p.Enabled
	}
	scrobbleEnabled := true
	if p.ScrobbleEnabled != nil {
		scrobbleEnabled = *p.ScrobbleEnabled
	}
	nowPlayingEnabled := true
	if p.NowPlayingEnabled != nil {
		nowPlayingEnabled = *p.NowPlayingEnabled
	}
	loveEnabled := true
	if p.LoveEnabled != nil {
		loveEnabled = *p.LoveEnabled
	}

	target := &db.ScrobbleTarget{
		ID:                newScrobbleTargetID(),
		UserID:            userID,
		Name:              name,
		BaseURL:           normalizedURL,
		Token:             encToken,
		Username:          username,
		Enabled:           enabled,
		ScrobbleEnabled:   scrobbleEnabled,
		NowPlayingEnabled: nowPlayingEnabled,
		LoveEnabled:       loveEnabled,
	}
	if err := s.scrobbleTargetsRepo().Create(ctx, target); err != nil {
		writeOnzokuError(w, http.StatusInternalServerError, "failed to create scrobble target")
		return
	}
	s.log.Info("scrobble target added", "user", userID, "target", target.ID, "baseUrl", target.BaseURL)
	writeOnzokuJSON(w, http.StatusCreated, map[string]any{
		"target": toScrobbleTargetAPIView(target),
	})
}

func (s *Server) handleScrobbleTargetUpdate(w http.ResponseWriter, r *http.Request, userID, pathID string) {
	ctx := r.Context()
	p, err := parseScrobbleTargetPayload(r)
	if err != nil {
		writeOnzokuError(w, http.StatusBadRequest, "invalid request payload")
		return
	}
	id := pathID
	if id == "" {
		id = p.ID
	}
	if id == "" {
		writeOnzokuError(w, http.StatusBadRequest, "scrobble target id is required")
		return
	}

	repo := s.scrobbleTargetsRepo()
	existing, err := repo.Get(ctx, userID, id)
	if err != nil {
		writeOnzokuError(w, http.StatusInternalServerError, "failed to load scrobble target")
		return
	}
	if existing == nil {
		writeOnzokuError(w, http.StatusNotFound, "scrobble target not found")
		return
	}

	allowPrivate := s.scrobbleTargetsAllowPrivate()
	endpointChanged := false
	rawToken := ""

	if p.BaseURL != "" {
		normalizedURL, err := integrations.ValidateScrobbleTargetURL(p.BaseURL, allowPrivate)
		if err != nil {
			writeOnzokuError(w, http.StatusBadRequest, err.Error())
			return
		}
		if normalizedURL != existing.BaseURL {
			existing.BaseURL = normalizedURL
			endpointChanged = true
		}
	}
	if p.Name != nil {
		existing.Name = strings.TrimSpace(*p.Name)
	}
	if p.Token != nil {
		tok := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(*p.Token), "Token "))
		if tok != "" {
			rawToken = tok
			endpointChanged = true
		}
	}
	if p.Enabled != nil {
		existing.Enabled = *p.Enabled
	}
	if p.ScrobbleEnabled != nil {
		existing.ScrobbleEnabled = *p.ScrobbleEnabled
	}
	if p.NowPlayingEnabled != nil {
		existing.NowPlayingEnabled = *p.NowPlayingEnabled
	}
	if p.LoveEnabled != nil {
		existing.LoveEnabled = *p.LoveEnabled
	}

	shouldVerify := (p.Verify != nil && *p.Verify) || (endpointChanged && (p.Verify == nil || *p.Verify))
	if shouldVerify {
		verifyTok := rawToken
		if verifyTok == "" {
			dec, err := integrations.DecryptScrobbleToken(existing.Token)
			if err != nil {
				writeOnzokuError(w, http.StatusInternalServerError, "failed to decrypt stored scrobble target token")
				return
			}
			verifyTok = dec
		}
		res, err := integrations.TestScrobbleTarget(ctx, existing.BaseURL, verifyTok, allowPrivate)
		if err != nil {
			writeOnzokuError(w, http.StatusBadRequest, "scrobble target verification failed: "+err.Error())
			return
		}
		existing.Username = res.Username
	}

	if rawToken != "" {
		enc, err := integrations.EncryptScrobbleToken(rawToken)
		if err != nil {
			writeOnzokuError(w, http.StatusInternalServerError, "failed to encrypt scrobble target token")
			return
		}
		existing.Token = enc
	}

	if err := repo.Update(ctx, existing); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeOnzokuError(w, http.StatusNotFound, "scrobble target not found")
			return
		}
		writeOnzokuError(w, http.StatusInternalServerError, "failed to update scrobble target")
		return
	}
	writeOnzokuJSON(w, http.StatusOK, map[string]any{
		"target": toScrobbleTargetAPIView(existing),
	})
}

func (s *Server) handleScrobbleTargetDelete(w http.ResponseWriter, r *http.Request, userID, pathID string) {
	ctx := r.Context()
	p, _ := parseScrobbleTargetPayload(r)
	id := pathID
	if id == "" {
		id = p.ID
	}
	if id == "" {
		writeOnzokuError(w, http.StatusBadRequest, "scrobble target id is required")
		return
	}
	if err := s.scrobbleTargetsRepo().Delete(ctx, userID, id); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeOnzokuError(w, http.StatusNotFound, "scrobble target not found")
			return
		}
		writeOnzokuError(w, http.StatusInternalServerError, "failed to delete scrobble target")
		return
	}
	dropped, _ := s.store.Integrations.DropOutboxService(ctx, userID, db.OutboxServiceForTarget(id))
	s.log.Info("scrobble target deleted", "user", userID, "target", id, "pendingDropped", dropped)
	writeOnzokuJSON(w, http.StatusOK, map[string]any{
		"deleted":        true,
		"id":             id,
		"pendingDropped": dropped,
	})
}

func (s *Server) handleScrobbleTargetTest(w http.ResponseWriter, r *http.Request, userID, pathID string) {
	ctx := r.Context()
	p, err := parseScrobbleTargetPayload(r)
	if err != nil {
		writeOnzokuError(w, http.StatusBadRequest, "invalid request payload")
		return
	}
	id := pathID
	if id == "" {
		id = p.ID
	}

	baseURL := p.BaseURL
	token := ""
	if p.Token != nil {
		token = strings.TrimSpace(*p.Token)
	}

	if id != "" {
		existing, err := s.scrobbleTargetsRepo().Get(ctx, userID, id)
		if err != nil {
			writeOnzokuError(w, http.StatusInternalServerError, "failed to load scrobble target")
			return
		}
		if existing == nil {
			writeOnzokuError(w, http.StatusNotFound, "scrobble target not found")
			return
		}
		if baseURL == "" {
			baseURL = existing.BaseURL
		}
		if token == "" {
			dec, err := integrations.DecryptScrobbleToken(existing.Token)
			if err != nil {
				writeOnzokuError(w, http.StatusInternalServerError, "failed to decrypt scrobble target token")
				return
			}
			token = dec
		}
	}

	res, err := integrations.TestScrobbleTarget(ctx, baseURL, token, s.scrobbleTargetsAllowPrivate())
	if err != nil {
		status := http.StatusBadGateway
		if errors.Is(err, integrations.ErrScrobbleTargetSSRFBlocked) || strings.Contains(err.Error(), "baseUrl") || strings.Contains(err.Error(), "token is required") {
			status = http.StatusBadRequest
		}
		writeOnzokuError(w, status, err.Error())
		return
	}
	writeOnzokuJSON(w, http.StatusOK, map[string]any{
		"ok":        true,
		"username":  res.Username,
		"latencyMs": res.LatencyMS,
	})
}
