package server

import (
	"context"
	"net/http"
	"sort"
	"strconv"
	"strings"

	"github.com/rapidfuge/onzoku/internal/db"
	"github.com/rapidfuge/onzoku/internal/subsonic"
	"github.com/rapidfuge/onzoku/internal/types"
)

func (s *Server) filterAccessibleTrackIDs(ctx context.Context, userID string, trackIDs []string) ([]string, error) {
	if len(trackIDs) == 0 {
		return trackIDs, nil
	}
	visible, err := s.store.Tracks.GetTracksByIDs(ctx, userID, trackIDs)
	if err != nil {
		return nil, err
	}
	filtered := make([]string, 0, len(trackIDs))
	for _, id := range trackIDs {
		if _, ok := visible[id]; ok {
			filtered = append(filtered, id)
		}
	}
	return filtered, nil
}

func (s *Server) playlistToAPI(m *db.PlaylistModel) types.Playlist {
	p := m.ToAPI()
	if m.SongCount > 0 || s.customPlaylistCoverPath(m.ID) != "" {
		p.CoverArt = "pl-" + m.ID
	}
	return p
}

func (s *Server) getPlaylistsHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)
	targetUsername := r.Form.Get("username")

	var models []*db.PlaylistModel
	var err error
	var playlists []types.Playlist

	if targetUsername != "" {
		if !user.AdminRole && targetUsername != user.Username {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrUnauthorized))
			return
		}
		targetUser, _ := s.store.Users.GetUserByUsername(ctx, targetUsername)
		if targetUser == nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
			return
		}
		models, err = s.store.Playlists.GetPlaylistsByUser(ctx, targetUser.ID)
		for _, m := range models {
			playlists = append(playlists, s.playlistToAPI(m))
		}
		if err == nil {
			smartModels, sErr := s.store.SmartPlaylists.ListByUser(ctx, targetUser.ID)
			if sErr != nil {
				err = sErr
			} else {
				for _, sp := range smartModels {
					if pl, evalErr := s.smartPlaylistSummaryToAPI(ctx, user.ID, sp); evalErr == nil {
						playlists = append(playlists, pl)
					}
				}
			}
		}
	} else {
		models, err = s.store.Playlists.GetPlaylists(ctx)

		for _, m := range models {
			if m.Public || m.OwnerID == user.ID {
				playlists = append(playlists, s.playlistToAPI(m))
			}
		}
		if err == nil {
			smartModels, sErr := s.store.SmartPlaylists.ListVisible(ctx, user.ID)
			if sErr != nil {
				err = sErr
			} else {
				for _, sp := range smartModels {
					if pl, evalErr := s.smartPlaylistSummaryToAPI(ctx, user.ID, sp); evalErr == nil {
						playlists = append(playlists, pl)
					}
				}
			}
		}
	}

	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}

	resp := subsonic.NewResponse(nil)
	resp.Playlists = &types.Playlists{Playlist: playlists}
	s.respond(w, r, resp)
}

func (s *Server) getPlaylistHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)
	id := r.Form.Get("id")

	if id == "" {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		return
	}

	if strings.HasPrefix(id, db.SmartPlaylistIDPrefix) {
		rawID := strings.TrimPrefix(id, db.SmartPlaylistIDPrefix)
		sp, err := s.store.SmartPlaylists.Get(ctx, rawID)
		if err != nil || sp == nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
			return
		}
		if !user.AdminRole && !sp.Public && sp.UserID != user.ID {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrUnauthorized))
			return
		}
		plAPI, tracks, err := s.smartPlaylistToAPI(ctx, user.ID, sp)
		if err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
		entries := make([]types.Child, len(tracks))
		for i, t := range tracks {
			entries[i] = t.ToAPI()
		}
		resp := subsonic.NewResponse(nil)
		resp.Playlist = &types.PlaylistWithSongs{
			Playlist: plAPI,
			Entry:    entries,
		}
		s.respond(w, r, resp)
		return
	}

	model, err := s.store.Playlists.GetPlaylist(ctx, id)
	if err != nil || model == nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
		return
	}

	if !user.AdminRole && !model.Public && model.OwnerID != user.ID {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrUnauthorized))
		return
	}

	tracks, err := s.store.Playlists.GetPlaylistTracks(ctx, user.ID, id)
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}

	entries := make([]types.Child, len(tracks))
	for i, t := range tracks {
		entries[i] = t.ToAPI()
	}

	plAPI := s.playlistToAPI(model)
	if len(tracks) > 0 && plAPI.CoverArt == "" {
		plAPI.CoverArt = "pl-" + model.ID
	}

	resp := subsonic.NewResponse(nil)
	resp.Playlist = &types.PlaylistWithSongs{
		Playlist: plAPI,
		Entry:    entries,
	}
	s.respond(w, r, resp)
}

func (s *Server) createPlaylistHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)
	q := r.Form

	name := q.Get("name")
	ids := q["songId"]

	if plID := q.Get("playlistId"); plID != "" {
		model, err := s.store.Playlists.GetPlaylist(ctx, plID)
		if err != nil || model == nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
			return
		}
		if model.OwnerID != user.ID {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrUnauthorized))
			return
		}
		newName := model.Name
		if name != "" {
			newName = name
		}
		if err := s.store.Playlists.UpdatePlaylistMetadata(ctx, plID, newName, model.Comment, model.Public); err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
		ids, err = s.filterAccessibleTrackIDs(ctx, user.ID, ids)
		if err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
		if err := s.store.Playlists.UpdatePlaylistTracks(ctx, plID, ids); err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
		s.invalidatePlaylistCoverCache(plID)

		updated, err := s.store.Playlists.GetPlaylist(ctx, plID)
		if err != nil || updated == nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
		tracks, _ := s.store.Playlists.GetPlaylistTracks(ctx, user.ID, updated.ID)
		entries := make([]types.Child, len(tracks))
		for i, t := range tracks {
			entries[i] = t.ToAPI()
		}
		plAPI := s.playlistToAPI(updated)
		if len(tracks) > 0 && plAPI.CoverArt == "" {
			plAPI.CoverArt = "pl-" + updated.ID
		}
		resp := subsonic.NewResponse(nil)
		resp.Playlist = &types.PlaylistWithSongs{
			Playlist: plAPI,
			Entry:    entries,
		}
		s.respond(w, r, resp)
		return
	}

	if name == "" {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		return
	}

	ids, err := s.filterAccessibleTrackIDs(ctx, user.ID, ids)
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}

	model := &db.PlaylistModel{
		ID:      subsonic.GenerateID(),
		OwnerID: user.ID,
		Name:    name,
	}

	err = s.store.Playlists.CreatePlaylist(ctx, model, ids)
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}

	model, err = s.store.Playlists.GetPlaylist(ctx, model.ID)
	if err != nil || model == nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	tracks, _ := s.store.Playlists.GetPlaylistTracks(ctx, user.ID, model.ID)
	entries := make([]types.Child, len(tracks))
	for i, t := range tracks {
		entries[i] = t.ToAPI()
	}

	s.invalidatePlaylistCoverCache(model.ID)

	plAPI := s.playlistToAPI(model)
	if len(tracks) > 0 && plAPI.CoverArt == "" {
		plAPI.CoverArt = "pl-" + model.ID
	}

	resp := subsonic.NewResponse(nil)
	resp.Playlist = &types.PlaylistWithSongs{
		Playlist: plAPI,
		Entry:    entries,
	}
	s.respond(w, r, resp)
}

func (s *Server) updatePlaylistHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)
	q := r.Form

	id := q.Get("playlistId")
	if id == "" {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		return
	}

	if strings.HasPrefix(id, db.SmartPlaylistIDPrefix) {
		e := subsonic.NewError(subsonic.ErrGeneric)
		e.Message = "smart playlists must be updated via /rest/onzoku/smartPlaylist"
		s.respondError(w, r, e)
		return
	}

	model, err := s.store.Playlists.GetPlaylist(ctx, id)
	if err != nil || model == nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
		return
	}

	if model.OwnerID != user.ID {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrUnauthorized))
		return
	}

	name := q.Get("name")
	if name == "" {
		name = model.Name
	}
	comment := model.Comment
	if q.Has("comment") {
		comment = q.Get("comment")
	}
	public := model.Public
	if q.Has("public") {
		var err error
		public, err = strconv.ParseBool(q.Get("public"))
		if err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
			return
		}
	}

	if err := s.store.Playlists.UpdatePlaylistMetadata(ctx, id, name, comment, public); err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}

	toAdd, err := s.filterAccessibleTrackIDs(ctx, user.ID, q["songIdToAdd"])
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	toRemove := q["songIndexToRemove"]

	if len(toRemove) == 0 && len(toAdd) > 0 {
		if err := s.store.Playlists.AppendPlaylistTracks(ctx, id, toAdd); err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
		s.invalidatePlaylistCoverCache(id)
	} else if len(toAdd) > 0 || len(toRemove) > 0 {
		tracks, err := s.store.Playlists.GetPlaylistTracks(ctx, user.ID, id)
		if err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
		ids := make([]string, len(tracks))
		for i, t := range tracks {
			ids[i] = t.ID
		}

		if len(toRemove) > 0 {
			seen := make(map[int]struct{}, len(toRemove))
			indices := make([]int, 0, len(toRemove))
			for _, sIdx := range toRemove {
				idx, convErr := strconv.Atoi(sIdx)
				if convErr != nil || idx < 0 || idx >= len(ids) {
					continue
				}
				if _, dup := seen[idx]; dup {
					continue
				}
				seen[idx] = struct{}{}
				indices = append(indices, idx)
			}
			sort.Sort(sort.Reverse(sort.IntSlice(indices)))

			for _, idx := range indices {
				ids = append(ids[:idx], ids[idx+1:]...)
			}
		}

		ids = append(ids, toAdd...)

		if err := s.store.Playlists.UpdatePlaylistTracks(ctx, id, ids); err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
		s.invalidatePlaylistCoverCache(id)
	}

	s.respondOK(w, r)
}

func (s *Server) deletePlaylistHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)
	id := r.Form.Get("id")

	if id == "" {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		return
	}

	if strings.HasPrefix(id, db.SmartPlaylistIDPrefix) {
		rawID := strings.TrimPrefix(id, db.SmartPlaylistIDPrefix)
		sp, err := s.store.SmartPlaylists.Get(ctx, rawID)
		if err != nil || sp == nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
			return
		}
		if sp.UserID != user.ID && !user.AdminRole {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrUnauthorized))
			return
		}
		if err := s.store.SmartPlaylists.Delete(ctx, rawID); err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
		s.respondOK(w, r)
		return
	}

	model, err := s.store.Playlists.GetPlaylist(ctx, id)
	if err != nil || model == nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
		return
	}

	if model.OwnerID != user.ID && !user.AdminRole {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrUnauthorized))
		return
	}

	if err = s.store.Playlists.DeletePlaylist(ctx, id); err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	s.invalidatePlaylistCoverCache(id)

	s.respondOK(w, r)
}
