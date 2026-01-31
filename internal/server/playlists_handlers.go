package server

import (
	"net/http"
	"sort"
	"strconv"

	"github.com/ctag07/Lyra/internal/db"
	"github.com/ctag07/Lyra/internal/subsonic"
	"github.com/ctag07/Lyra/internal/types"
)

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
			playlists = append(playlists, m.ToAPI())
		}
	} else {
		// Fetch all and filter based on ownership or public status
		models, err = s.store.Playlists.GetPlaylists(ctx)

		for _, m := range models {
			if m.Public || m.OwnerID == user.ID {
				playlists = append(playlists, m.ToAPI())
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

	resp := subsonic.NewResponse(nil)
	resp.Playlist = &types.PlaylistWithSongs{
		Playlist: model.ToAPI(),
		Entry:    entries,
	}
	s.respond(w, r, resp)
}

func (s *Server) createPlaylistHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)
	q := r.Form

	name := q.Get("name")
	if name == "" {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		return
	}

	ids := q["songId"]
	model := &db.PlaylistModel{
		ID:      subsonic.GenerateID(),
		OwnerID: user.ID,
		Name:    name,
	}

	err := s.store.Playlists.CreatePlaylist(ctx, model, ids)
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}

	// Subsonic 1.14.0+ expects the newly created playlist in the response
	model, _ = s.store.Playlists.GetPlaylist(ctx, model.ID)
	tracks, _ := s.store.Playlists.GetPlaylistTracks(ctx, user.ID, model.ID)
	entries := make([]types.Child, len(tracks))
	for i, t := range tracks {
		entries[i] = t.ToAPI()
	}

	resp := subsonic.NewResponse(nil)
	resp.Playlist = &types.PlaylistWithSongs{
		Playlist: model.ToAPI(),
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
	comment := q.Get("comment")
	if comment == "" {
		comment = model.Comment
	}
	public := model.Public
	if q.Has("public") {
		public, _ = strconv.ParseBool(q.Get("public"))
	}

	// Update basic metadata
	_ = s.store.Playlists.UpdatePlaylistMetadata(ctx, id, name, comment, public)

	// Modification logic: songIdToAdd and songIndexToRemove
	toAdd := q["songIdToAdd"]
	toRemove := q["songIndexToRemove"]

	if len(toAdd) > 0 || len(toRemove) > 0 {
		tracks, _ := s.store.Playlists.GetPlaylistTracks(ctx, user.ID, id)
		ids := make([]string, len(tracks))
		for i, t := range tracks {
			ids[i] = t.ID
		}

		// Add new songs to the end of the existing list
		ids = append(ids, toAdd...)

		// To remove by index correctly, we sort indices descending to prevent shifting
		if len(toRemove) > 0 {
			indices := make([]int, 0, len(toRemove))
			for _, sIdx := range toRemove {
				var idx int
				if idx, err = strconv.Atoi(sIdx); err == nil {
					indices = append(indices, idx)
				}
			}
			sort.Sort(sort.Reverse(sort.IntSlice(indices)))

			for _, idx := range indices {
				if idx >= 0 && idx < len(ids) {
					ids = append(ids[:idx], ids[idx+1:]...)
				}
			}
		}

		_ = s.store.Playlists.UpdatePlaylistTracks(ctx, id, ids)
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

	s.respondOK(w, r)
}
