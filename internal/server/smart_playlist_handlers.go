package server

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/pulsar-dt/onzoku/internal/db"
	"github.com/pulsar-dt/onzoku/internal/subsonic"
	"github.com/pulsar-dt/onzoku/internal/types"
)

const smartPlaylistSummaryTTL = 30 * time.Second

type cachedSmartPlaylistSummary struct {
	updatedAt   int64
	scrobbleGen uint64
	cachedAt    time.Time
	summary     *db.SmartPlaylistSummary
}

func (s *Server) evictSmartPlaylistSummary(spID string) {
	if s.cache == nil || spID == "" {
		return
	}
	suffix := ":" + spID
	s.cache.Metadata.DeleteByFunc(func(key string, _ any) bool {
		return strings.HasPrefix(key, "smartpl:sum:") && strings.HasSuffix(key, suffix)
	})
}

type smartPlaylistUpsertReq struct {
	ID           string                `json:"id"`
	Name         string                `json:"name"`
	Comment      string                `json:"comment"`
	Public       bool                  `json:"public"`
	Rules        db.SmartPlaylistRules `json:"rules"`
	SortBy       string                `json:"sortBy"`
	MaxItems     int                   `json:"maxItems"`
	MaxPerArtist int                   `json:"maxPerArtist"`
}

type smartPlaylistDeleteReq struct {
	ID string `json:"id"`
}

type smartPlaylistPreviewReq struct {
	Rules        db.SmartPlaylistRules `json:"rules"`
	SortBy       string                `json:"sortBy"`
	MaxItems     int                   `json:"maxItems"`
	MaxPerArtist int                   `json:"maxPerArtist"`
	SampleLimit  int                   `json:"sampleLimit"`
	Limit        int                   `json:"limit"`
}

type smartPlaylistFreezeReq struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Comment string `json:"comment"`
	Public  *bool  `json:"public"`
}

func (s *Server) onzokuSmartPlaylistPreviewHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)
	if user == nil {
		writeOnzokuError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	if r.Method != http.MethodPost && r.Method != http.MethodPut {
		writeOnzokuError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	var req smartPlaylistPreviewReq
	if err := decodeJSONBody(r, &req); err != nil {
		writeOnzokuError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}

	if req.MaxPerArtist != 0 {
		req.Rules.MaxPerArtist = req.MaxPerArtist
	}

	sortBy, maxItems, err := db.ValidateSmartPlaylist(&req.Rules, req.SortBy, req.MaxItems)
	if err != nil {
		writeOnzokuError(w, http.StatusBadRequest, err.Error())
		return
	}

	sampleLimit := req.SampleLimit
	if sampleLimit <= 0 {
		sampleLimit = req.Limit
	}
	if sampleLimit <= 0 {
		sampleLimit = 20
	}
	if sampleLimit > 100 {
		sampleLimit = 100
	}
	if req.MaxItems > 0 && sampleLimit > req.MaxItems {
		sampleLimit = req.MaxItems
	}

	totalCount, tracks, err := s.store.SmartPlaylists.EvaluatePreview(ctx, user.ID, &db.SmartPlaylistModel{
		Rules:        req.Rules,
		SortBy:       sortBy,
		MaxItems:     maxItems,
		MaxPerArtist: req.Rules.MaxPerArtist,
	}, sampleLimit, time.Now().UTC())
	if err != nil {
		writeOnzokuError(w, http.StatusInternalServerError, "failed to evaluate smart playlist preview")
		return
	}

	sampleTracks := make([]types.Child, len(tracks))
	for i, t := range tracks {
		sampleTracks[i] = t.ToAPI()
	}

	writeOnzokuJSON(w, http.StatusOK, map[string]any{
		"totalCount":   totalCount,
		"sampleTracks": sampleTracks,
	})
}

func (s *Server) onzokuSmartPlaylistHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)
	if user == nil {
		writeOnzokuError(w, http.StatusUnauthorized, "unauthorized")
		return
	}

	switch r.Method {
	case http.MethodGet:
		s.onzokuSmartPlaylistGet(w, r, ctx, user)
	case http.MethodPost, http.MethodPut:
		if strings.EqualFold(strings.TrimSpace(r.Form.Get("action")), "freeze") {
			s.onzokuSmartPlaylistFreezeHandler(w, r)
			return
		}
		s.onzokuSmartPlaylistUpsert(w, r, ctx, user)
	case http.MethodDelete:
		s.onzokuSmartPlaylistDelete(w, r, ctx, user)
	default:
		writeOnzokuError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// onzokuSmartPlaylistFreezeHandler evaluates a smart playlist and materializes
// the currently matching tracks as a new static playlist owned by the caller.
func (s *Server) onzokuSmartPlaylistFreezeHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)
	if user == nil {
		writeOnzokuError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	if r.Method != http.MethodPost && r.Method != http.MethodPut {
		writeOnzokuError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	var req smartPlaylistFreezeReq
	if r.Body != nil && r.ContentLength != 0 {
		if err := decodeJSONBody(r, &req); err != nil {
			writeOnzokuError(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
	}
	id := strings.TrimSpace(req.ID)
	if id == "" {
		id = strings.TrimSpace(r.Form.Get("id"))
	}
	rawID := strings.TrimPrefix(id, db.SmartPlaylistIDPrefix)
	if rawID == "" {
		writeOnzokuError(w, http.StatusBadRequest, "id is required")
		return
	}

	sp, err := s.store.SmartPlaylists.Get(ctx, rawID)
	if err != nil {
		writeOnzokuError(w, http.StatusInternalServerError, "failed to load smart playlist")
		return
	}
	if sp == nil {
		writeOnzokuError(w, http.StatusNotFound, "smart playlist not found")
		return
	}
	if !user.AdminRole && !sp.Public && sp.UserID != user.ID {
		writeOnzokuError(w, http.StatusForbidden, "forbidden")
		return
	}

	tracks, err := s.store.SmartPlaylists.Evaluate(ctx, user.ID, sp, time.Now().UTC())
	if err != nil {
		writeOnzokuError(w, http.StatusInternalServerError, "failed to evaluate smart playlist")
		return
	}
	trackIDs := make([]string, len(tracks))
	for i, t := range tracks {
		trackIDs[i] = t.ID
	}

	name := strings.TrimSpace(req.Name)
	if name == "" {
		name = sp.Name
	}
	comment := req.Comment
	if comment == "" {
		comment = sp.Comment
	}
	isPublic := sp.Public
	if req.Public != nil {
		isPublic = *req.Public
	}

	plModel := &db.PlaylistModel{
		ID:      subsonic.GenerateID(),
		OwnerID: user.ID,
		Name:    name,
		Comment: comment,
		Public:  isPublic,
	}
	if err := s.store.Playlists.CreatePlaylist(ctx, plModel, trackIDs); err != nil {
		writeOnzokuError(w, http.StatusInternalServerError, "failed to create static playlist")
		return
	}
	s.invalidatePlaylistCoverCache(plModel.ID)

	created, err := s.store.Playlists.GetPlaylist(ctx, plModel.ID)
	if err != nil || created == nil {
		plModel.OwnerName = user.Username
		plModel.SongCount = len(trackIDs)
		created = plModel
	}
	plAPI := created.ToAPI()
	if len(trackIDs) > 0 {
		plAPI.CoverArt = "pl-" + plAPI.ID
	}

	writeOnzokuJSON(w, http.StatusCreated, map[string]any{
		"playlist":  plAPI,
		"songCount": len(trackIDs),
		"sourceId":  sp.ID,
	})
}

func (s *Server) onzokuSmartPlaylistGet(w http.ResponseWriter, r *http.Request, ctx context.Context, user *types.User) {
	if id := strings.TrimSpace(r.Form.Get("id")); id != "" {
		rawID := strings.TrimPrefix(id, db.SmartPlaylistIDPrefix)
		sp, err := s.store.SmartPlaylists.Get(ctx, rawID)
		if err != nil {
			writeOnzokuError(w, http.StatusInternalServerError, "failed to load smart playlist")
			return
		}
		if sp == nil {
			writeOnzokuError(w, http.StatusNotFound, "smart playlist not found")
			return
		}
		if !user.AdminRole && !sp.Public && sp.UserID != user.ID {
			writeOnzokuError(w, http.StatusForbidden, "forbidden")
			return
		}
		writeOnzokuJSON(w, http.StatusOK, map[string]any{
			"smartPlaylist": sp,
		})
		return
	}

	items, err := s.store.SmartPlaylists.ListVisible(ctx, user.ID)
	if err != nil {
		writeOnzokuError(w, http.StatusInternalServerError, "failed to list smart playlists")
		return
	}
	writeOnzokuJSON(w, http.StatusOK, map[string]any{
		"smartPlaylists": items,
	})
}

func (s *Server) onzokuSmartPlaylistUpsert(w http.ResponseWriter, r *http.Request, ctx context.Context, user *types.User) {
	var req smartPlaylistUpsertReq
	if err := decodeJSONBody(r, &req); err != nil {
		writeOnzokuError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}

	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" {
		writeOnzokuError(w, http.StatusBadRequest, "name is required")
		return
	}

	if req.MaxPerArtist != 0 {
		req.Rules.MaxPerArtist = req.MaxPerArtist
	}

	sortBy, maxItems, err := db.ValidateSmartPlaylist(&req.Rules, req.SortBy, req.MaxItems)
	if err != nil {
		writeOnzokuError(w, http.StatusBadRequest, err.Error())
		return
	}

	rawID := strings.TrimPrefix(strings.TrimSpace(req.ID), db.SmartPlaylistIDPrefix)
	if rawID != "" {
		existing, err := s.store.SmartPlaylists.Get(ctx, rawID)
		if err != nil {
			writeOnzokuError(w, http.StatusInternalServerError, "failed to load smart playlist")
			return
		}
		if existing == nil {
			writeOnzokuError(w, http.StatusNotFound, "smart playlist not found")
			return
		}
		if existing.UserID != user.ID && !user.AdminRole {
			writeOnzokuError(w, http.StatusForbidden, "forbidden")
			return
		}
		existing.Name = req.Name
		existing.Comment = req.Comment
		existing.Public = req.Public
		existing.Rules = req.Rules
		existing.SortBy = sortBy
		existing.MaxItems = maxItems
		existing.MaxPerArtist = req.Rules.MaxPerArtist

		if err := s.store.SmartPlaylists.Update(ctx, existing); err != nil {
			writeOnzokuError(w, http.StatusInternalServerError, "failed to update smart playlist")
			return
		}
		s.evictSmartPlaylistSummary(existing.ID)
		updated, err := s.store.SmartPlaylists.Get(ctx, existing.ID)
		if err != nil || updated == nil {
			updated = existing
		}
		writeOnzokuJSON(w, http.StatusOK, map[string]any{
			"smartPlaylist": updated,
		})
		return
	}

	model := &db.SmartPlaylistModel{
		ID:           subsonic.GenerateID(),
		UserID:       user.ID,
		Name:         req.Name,
		Comment:      req.Comment,
		Public:       req.Public,
		Rules:        req.Rules,
		SortBy:       sortBy,
		MaxItems:     maxItems,
		MaxPerArtist: req.Rules.MaxPerArtist,
	}
	if err := s.store.SmartPlaylists.Create(ctx, model); err != nil {
		writeOnzokuError(w, http.StatusInternalServerError, "failed to create smart playlist")
		return
	}
	created, err := s.store.SmartPlaylists.Get(ctx, model.ID)
	if err != nil || created == nil {
		created = model
	}
	writeOnzokuJSON(w, http.StatusCreated, map[string]any{
		"smartPlaylist": created,
	})
}

func (s *Server) onzokuSmartPlaylistDelete(w http.ResponseWriter, r *http.Request, ctx context.Context, user *types.User) {
	id := strings.TrimSpace(r.Form.Get("id"))
	if id == "" && r.Body != nil {
		var req smartPlaylistDeleteReq
		if err := decodeJSONBody(r, &req); err == nil {
			id = strings.TrimSpace(req.ID)
		}
	}
	rawID := strings.TrimPrefix(id, db.SmartPlaylistIDPrefix)
	if rawID == "" {
		writeOnzokuError(w, http.StatusBadRequest, "id is required")
		return
	}

	existing, err := s.store.SmartPlaylists.Get(ctx, rawID)
	if err != nil {
		writeOnzokuError(w, http.StatusInternalServerError, "failed to load smart playlist")
		return
	}
	if existing == nil {
		writeOnzokuError(w, http.StatusNotFound, "smart playlist not found")
		return
	}
	if existing.UserID != user.ID && !user.AdminRole {
		writeOnzokuError(w, http.StatusForbidden, "forbidden")
		return
	}

	if err := s.store.SmartPlaylists.Delete(ctx, rawID); err != nil {
		writeOnzokuError(w, http.StatusInternalServerError, "failed to delete smart playlist")
		return
	}
	s.evictSmartPlaylistSummary(rawID)
	writeOnzokuJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) smartPlaylistSummaryToAPI(ctx context.Context, userID string, sp *db.SmartPlaylistModel) (types.Playlist, error) {
	now := time.Now().UTC()
	scrobbleGen := s.store.Interactions.ScrobbleGen()
	updatedNano := sp.UpdatedAt.UnixNano()
	cacheKey := fmt.Sprintf("smartpl:sum:%s:%d:%s", userID, s.libAccessGen(), sp.ID)

	var summary *db.SmartPlaylistSummary
	if s.cache != nil {
		if val, ok := s.cache.Metadata.Get(cacheKey); ok {
			if entry, ok := val.(*cachedSmartPlaylistSummary); ok && entry != nil &&
				entry.updatedAt == updatedNano &&
				entry.scrobbleGen == scrobbleGen &&
				now.Sub(entry.cachedAt) < smartPlaylistSummaryTTL {
				summary = entry.summary
			}
		}
	}
	if summary == nil {
		var err error
		summary, err = s.store.SmartPlaylists.EvaluateSummary(ctx, userID, sp, now)
		if err != nil {
			return types.Playlist{}, err
		}
		if s.cache != nil {
			s.cache.Metadata.Set(cacheKey, &cachedSmartPlaylistSummary{
				updatedAt:   updatedNano,
				scrobbleGen: scrobbleGen,
				cachedAt:    now,
				summary:     summary,
			})
		}
	}

	pl := types.Playlist{
		ID:        db.SmartPlaylistIDPrefix + sp.ID,
		Name:      sp.Name,
		Comment:   sp.Comment,
		Owner:     sp.OwnerName,
		Public:    sp.Public,
		SongCount: summary.SongCount,
		Duration:  summary.TotalDuration,
		Created:   sp.CreatedAt.UTC().Format(time.RFC3339),
		Changed:   sp.UpdatedAt.UTC().Format(time.RFC3339),
	}
	if summary.FirstTrackID != "" {
		pl.CoverArt = "mf-" + summary.FirstTrackID
	}
	return pl, nil
}

func (s *Server) smartPlaylistToAPI(ctx context.Context, userID string, sp *db.SmartPlaylistModel) (types.Playlist, []*db.TrackModel, error) {
	tracks, err := s.store.SmartPlaylists.Evaluate(ctx, userID, sp, time.Now().UTC())
	if err != nil {
		return types.Playlist{}, nil, err
	}
	var totalDur int
	for _, t := range tracks {
		totalDur += int(t.Duration)
	}
	pl := types.Playlist{
		ID:        db.SmartPlaylistIDPrefix + sp.ID,
		Name:      sp.Name,
		Comment:   sp.Comment,
		Owner:     sp.OwnerName,
		Public:    sp.Public,
		SongCount: len(tracks),
		Duration:  totalDur,
		Created:   sp.CreatedAt.UTC().Format(time.RFC3339),
		Changed:   sp.UpdatedAt.UTC().Format(time.RFC3339),
	}
	if len(tracks) > 0 {
		pl.CoverArt = "mf-" + tracks[0].ID
	}
	return pl, tracks, nil
}
