package server

import (
	"fmt"
	"net/http"
	"strconv"

	"github.com/ctag07/Lyra/internal/subsonic"
	"github.com/ctag07/Lyra/internal/types"
)

func (s *Server) getAlbumListHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)
	q := r.Form

	listType := q.Get("type")
	size, _ := strconv.Atoi(q.Get("size"))
	if size <= 0 {
		size = 10
	}
	offset, _ := strconv.Atoi(q.Get("offset"))
	fromYear, _ := strconv.Atoi(q.Get("fromYear"))
	toYear, _ := strconv.Atoi(q.Get("toYear"))
	genre := q.Get("genre")
	libID, _ := strconv.Atoi(q.Get("musicFolderId"))

	models, _ := s.store.Albums.GetAlbumList(ctx, user.ID, listType, size, offset, fromYear, toYear, genre, libID)

	var albums []types.Child
	for _, m := range models {
		api := m.ToAPI()
		albums = append(albums, types.Child{
			ID: api.ID, IsDir: true, Title: api.Name, Artist: api.Artist,
			Year: api.Year, Genre: api.Genre, CoverArt: api.CoverArt,
		})
	}
	resp := subsonic.NewResponse(nil)
	resp.AlbumList = &types.AlbumList{Album: albums}
	s.respond(w, r, resp)
}

func (s *Server) getAlbumList2Handler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)
	q := r.Form

	listType := q.Get("type")
	size, _ := strconv.Atoi(q.Get("size"))
	if size <= 0 {
		size = 10
	}
	offset, _ := strconv.Atoi(q.Get("offset"))
	fromYear, _ := strconv.Atoi(q.Get("fromYear"))
	toYear, _ := strconv.Atoi(q.Get("toYear"))
	genre := q.Get("genre")
	libID, _ := strconv.Atoi(q.Get("musicFolderId"))

	models, _ := s.store.Albums.GetAlbumList(ctx, user.ID, listType, size, offset, fromYear, toYear, genre, libID)

	albums := make([]types.AlbumID3, len(models))
	for i, m := range models {
		albums[i] = m.ToAPI()
	}

	resp := subsonic.NewResponse(nil)
	resp.AlbumList2 = &types.AlbumList2{Album: albums}
	s.respond(w, r, resp)
}

func (s *Server) getRandomSongsHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)
	q := r.Form

	size, _ := strconv.Atoi(q.Get("size"))
	if size <= 0 {
		size = 10
	}
	fromYear, _ := strconv.Atoi(q.Get("fromYear"))
	toYear, _ := strconv.Atoi(q.Get("toYear"))
	genre := q.Get("genre")
	libID, _ := strconv.Atoi(q.Get("musicFolderId"))

	models, _ := s.store.Tracks.GetRandomSongs(ctx, user.ID, size, genre, fromYear, toYear, libID)
	songs := make([]types.Child, len(models))
	for i, m := range models {
		songs[i] = m.ToAPI()
	}

	resp := subsonic.NewResponse(nil)
	resp.RandomSongs = &types.Songs{Song: songs}
	s.respond(w, r, resp)
}

func (s *Server) getSongsByGenreHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)
	q := r.Form

	genre := q.Get("genre")
	count, _ := strconv.Atoi(q.Get("count"))
	if count <= 0 {
		count = 10
	}
	offset, _ := strconv.Atoi(q.Get("offset"))

	models, _ := s.store.Tracks.GetSongsByGenre(ctx, user.ID, genre, count, offset)
	songs := make([]types.Child, len(models))
	for i, m := range models {
		songs[i] = m.ToAPI()
	}

	resp := subsonic.NewResponse(nil)
	resp.SongsByGenre = &types.Songs{Song: songs}
	s.respond(w, r, resp)
}

func (s *Server) getNowPlayingHandler(w http.ResponseWriter, r *http.Request) {
	allQueues := s.queue.GetAll()
	var entries []types.NowPlayingEntry

	for _, q := range allQueues {
		// If queue is empty or current ID not set, skip
		if len(q.Entry) == 0 || q.Current == "" {
			continue
		}

		// Find the current entry in the user's queue
		for _, entry := range q.Entry {
			if entry.ID == q.Current {
				entries = append(entries, types.NowPlayingEntry{
					Child:    entry,
					Username: q.Username,
				})
				break
			}
		}
	}

	resp := subsonic.NewResponse(nil)
	resp.NowPlaying = &types.NowPlaying{Entry: entries}
	s.respond(w, r, resp)
}

func (s *Server) getStarredHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)

	tIDs, _ := s.store.Interactions.GetStarredTrackIDs(ctx, user.ID)
	songs := make([]types.Child, 0)
	for _, id := range tIDs {
		cacheKey := fmt.Sprintf("track:%s:%s", user.ID, id)
		if cached, ok := s.cache.Metadata.Get(cacheKey); ok {
			if data, ok := cached.(*types.Child); ok {
				songs = append(songs, *data)
				continue
			}
		}

		if m, _ := s.store.Tracks.GetTrack(ctx, user.ID, id); m != nil {
			api := m.ToAPI()
			s.cache.Metadata.Set(cacheKey, &api)
			songs = append(songs, api)
		}
	}

	resp := subsonic.NewResponse(nil)
	resp.Starred = &types.Starred{Song: songs}
	s.respond(w, r, resp)
}

func (s *Server) getStarred2Handler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)

	tIDs, _ := s.store.Interactions.GetStarredTrackIDs(ctx, user.ID)
	songs := make([]types.Child, 0)
	for _, id := range tIDs {
		cacheKey := fmt.Sprintf("track:%s:%s", user.ID, id)
		if cached, ok := s.cache.Metadata.Get(cacheKey); ok {
			if data, ok := cached.(*types.Child); ok {
				songs = append(songs, *data)
				continue
			}
		}

		if m, _ := s.store.Tracks.GetTrack(ctx, user.ID, id); m != nil {
			api := m.ToAPI()
			s.cache.Metadata.Set(cacheKey, &api)
			songs = append(songs, api)
		}
	}

	alIDs, _ := s.store.Interactions.GetStarredAlbumIDs(ctx, user.ID)
	albums := make([]types.AlbumID3, 0)
	for _, id := range alIDs {
		cacheKey := fmt.Sprintf("album:%s:%s", user.ID, id)
		if cached, ok := s.cache.Metadata.Get(cacheKey); ok {
			if data, ok := cached.(*types.AlbumID3WithSongs); ok {
				albums = append(albums, data.AlbumID3)
				continue
			}
		}

		if m, _ := s.store.Albums.GetAlbum(ctx, user.ID, id); m != nil {
			// Populate cache fully
			tr, _ := s.store.Tracks.GetTracksByAlbum(ctx, user.ID, id)
			apiTracks := make([]types.Child, len(tr))
			for i, t := range tr {
				apiTracks[i] = t.ToAPI()
			}
			albumData := &types.AlbumID3WithSongs{
				AlbumID3: m.ToAPI(),
				Song:     apiTracks,
			}
			s.cache.Metadata.Set(cacheKey, albumData)
			albums = append(albums, m.ToAPI())
		}
	}

	resp := subsonic.NewResponse(nil)
	resp.Starred2 = &types.Starred2{Song: songs, Album: albums}
	s.respond(w, r, resp)
}
