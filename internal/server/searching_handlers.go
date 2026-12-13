package server

import (
	"context"
	"fmt"
	"net/http"
	"strconv"

	"github.com/rapidfuge/onzoku/internal/subsonic"
	"github.com/rapidfuge/onzoku/internal/types"
)

func (s *Server) searchHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)
	q := r.Form

	anyQ := q.Get("any")
	artistQ := q.Get("artist")
	if artistQ == "" {
		artistQ = anyQ
	}
	albumQ := q.Get("album")
	if albumQ == "" {
		albumQ = anyQ
	}
	titleQ := q.Get("title")
	if titleQ == "" {
		titleQ = anyQ
	}

	count, _ := strconv.Atoi(q.Get("count"))
	if count <= 0 {
		count = 20
	}
	offset, _ := strconv.Atoi(q.Get("offset"))

	artists, err := s.hydrateSearchArtists(ctx, user, artistQ, count, offset)
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	albums, err := s.hydrateSearchAlbums(ctx, user, albumQ, count, offset, 0)
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	songs, err := s.hydrateSearchSongs(ctx, user, titleQ, count, offset)
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}

	resp := subsonic.NewResponse(nil)
	resp.SearchResult = &types.SearchResult2{
		Artist: artists,
		Album:  albums,
		Song:   songs,
	}
	s.respond(w, r, resp)
}

// hydrateSearchArtists resolves an FTS query to legacy Artist rows.
func (s *Server) hydrateSearchArtists(ctx context.Context, user *types.User, query string, count, offset int) ([]types.Artist, error) {
	artists := make([]types.Artist, 0)
	aIds, err := s.store.Search.SearchByType(ctx, query, "artist", count, offset)
	if err != nil {
		return artists, err
	}
	for _, id := range aIds {
		cacheKey := fmt.Sprintf("artist:%s:%s", user.ID, id)
		if cached, ok := s.cache.Metadata.Get(cacheKey); ok {
			if data, ok := cached.(*types.ArtistWithAlbumsID3); ok {
				artists = append(artists, types.Artist{
					ID: data.ID, Name: data.Name, CoverArt: data.CoverArt,
					ArtistImageURL: data.ArtistImageURL, Starred: data.Starred,
					UserRating: data.UserRating,
				})
				continue
			}
		}

		if m, _ := s.store.Artists.GetArtist(ctx, user.ID, id); m != nil {
			alb, _ := s.store.Albums.GetAlbumsByArtist(ctx, user.ID, id)
			apiAlbums := make([]types.AlbumID3, len(alb))
			for i, al := range alb {
				apiAlbums[i] = al.ToAPI()
			}
			s.cache.Metadata.Set(cacheKey, &types.ArtistWithAlbumsID3{
				ArtistID3: m.ToAPI(),
				Album:     apiAlbums,
			})

			api := m.ToAPI()
			artists = append(artists, types.Artist{
				ID: api.ID, Name: api.Name, CoverArt: api.CoverArt,
				ArtistImageURL: api.ArtistImageURL, Starred: api.Starred,
				UserRating: api.UserRating,
			})
		}
	}
	return artists, nil
}

// hydrateSearchAlbums resolves an FTS query to legacy Child album rows.
func (s *Server) hydrateSearchAlbums(ctx context.Context, user *types.User, query string, count, offset, libID int) ([]types.Child, error) {
	albums := make([]types.Child, 0)
	alIds, err := s.store.Search.SearchByType(ctx, query, "album", count, offset)
	if err != nil {
		return albums, err
	}
	for _, id := range alIds {
		cacheKey := fmt.Sprintf("album:%s:%s", user.ID, id)
		if cached, ok := s.cache.Metadata.Get(cacheKey); ok {
			if data, ok := cached.(*types.AlbumID3WithSongs); ok {
				if libID > 0 && data.LibraryID != libID {
					continue
				}
				albums = append(albums, types.Child{
					ID: data.ID, IsDir: true, Title: data.Name, Artist: data.Artist,
					Year: data.Year, Genre: data.Genre, CoverArt: data.CoverArt,
					ArtistID: data.ArtistID, Type: "music",
				})
				continue
			}
		}

		if m, err := s.store.Albums.GetAlbum(ctx, user.ID, id); err == nil && m != nil && (libID == 0 || m.LibraryID == libID) {
			tr, _ := s.store.Tracks.GetTracksByAlbum(ctx, user.ID, id)
			apiTracks := make([]types.Child, len(tr))
			for i, t := range tr {
				apiTracks[i] = t.ToAPI()
			}
			s.cache.Metadata.Set(cacheKey, &types.AlbumID3WithSongs{
				AlbumID3: m.ToAPI(),
				Song:     apiTracks,
			})

			api := m.ToAPI()
			albums = append(albums, types.Child{
				ID: api.ID, IsDir: true, Title: api.Name, Artist: api.Artist,
				Year: api.Year, Genre: api.Genre, CoverArt: api.CoverArt,
				ArtistID: api.ArtistID, Type: "music",
			})
		}
	}
	return albums, nil
}

// hydrateSearchSongs resolves an FTS query to Child song rows.
func (s *Server) hydrateSearchSongs(ctx context.Context, user *types.User, query string, count, offset int) ([]types.Child, error) {
	songs := make([]types.Child, 0)
	sIds, err := s.store.Search.SearchByType(ctx, query, "track", count, offset)
	if err != nil {
		return songs, err
	}
	for _, id := range sIds {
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
	return songs, nil
}

func (s *Server) search2Handler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)
	q := r.Form
	if !q.Has("query") && !q.Has("q") {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		return
	}
	query := q.Get("query")
	if query == "" {
		query = q.Get("q")
	}

	aCount, _ := strconv.Atoi(q.Get("artistCount"))
	if aCount <= 0 {
		aCount = 20
	}
	aOffset, _ := strconv.Atoi(q.Get("artistOffset"))

	alCount, _ := strconv.Atoi(q.Get("albumCount"))
	if alCount <= 0 {
		alCount = 20
	}
	alOffset, _ := strconv.Atoi(q.Get("albumOffset"))

	sCount, _ := strconv.Atoi(q.Get("songCount"))
	if sCount <= 0 {
		sCount = 20
	}
	sOffset, _ := strconv.Atoi(q.Get("songOffset"))
	libID, _ := strconv.Atoi(q.Get("musicFolderId"))
	if libID > 0 && !hasLibraryAccess(user, libID) {
		libID = 0
	}

	artists, err := s.hydrateSearchArtists(ctx, user, query, aCount, aOffset)
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	albums, err := s.hydrateSearchAlbums(ctx, user, query, alCount, alOffset, libID)
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	songs, err := s.hydrateSearchSongs(ctx, user, query, sCount, sOffset)
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}

	resp := subsonic.NewResponse(nil)
	resp.SearchResult2 = &types.SearchResult2{
		Artist: artists,
		Album:  albums,
		Song:   songs,
	}
	s.respond(w, r, resp)
}

func (s *Server) search3Handler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)
	q := r.Form
	if !q.Has("query") && !q.Has("q") {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		return
	}
	query := q.Get("query")
	if query == "" {
		query = q.Get("q")
	}
	libID, _ := strconv.Atoi(q.Get("musicFolderId"))
	if libID > 0 && !hasLibraryAccess(user, libID) {
		libID = 0
	}

	aCount, _ := strconv.Atoi(q.Get("artistCount"))
	if aCount <= 0 {
		aCount = 20
	}
	aOffset, _ := strconv.Atoi(q.Get("artistOffset"))

	alCount, _ := strconv.Atoi(q.Get("albumCount"))
	if alCount <= 0 {
		alCount = 20
	}
	alOffset, _ := strconv.Atoi(q.Get("albumOffset"))

	sCount, _ := strconv.Atoi(q.Get("songCount"))
	if sCount <= 0 {
		sCount = 20
	}
	sOffset, _ := strconv.Atoi(q.Get("songOffset"))

	var artists []types.ArtistID3
	var albums []types.AlbumID3
	var songs []types.Child

	if query == "" {
		aModels, err := s.store.Artists.GetArtists(ctx, user.ID, 0, "name")
		if err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
		for i := aOffset; i < len(aModels) && len(artists) < aCount; i++ {
			artists = append(artists, aModels[i].ToAPI())
		}

		alModels, err := s.store.Albums.GetAlbumList(ctx, user.ID, "alphabeticalByName", alCount, alOffset, 0, 0, "", libID)
		if err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
		for _, m := range alModels {
			albums = append(albums, m.ToAPI())
		}

		tModels, err := s.store.Tracks.GetVisibleTracks(ctx, user.ID)
		if err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
		for i := sOffset; i < len(tModels) && len(songs) < sCount; i++ {
			songs = append(songs, tModels[i].ToAPI())
		}
	} else {
		aIds, err := s.store.Search.SearchByType(ctx, query, "artist", aCount, aOffset)
		if err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
		for _, id := range aIds {
			cacheKey := fmt.Sprintf("artist:%s:%s", user.ID, id)
			if cached, ok := s.cache.Metadata.Get(cacheKey); ok {
				if data, ok := cached.(*types.ArtistWithAlbumsID3); ok {
					artists = append(artists, data.ArtistID3)
					continue
				}
			}

			if m, _ := s.store.Artists.GetArtist(ctx, user.ID, id); m != nil {
				alb, _ := s.store.Albums.GetAlbumsByArtist(ctx, user.ID, id)
				apiAlbums := make([]types.AlbumID3, len(alb))
				for i, al := range alb {
					apiAlbums[i] = al.ToAPI()
				}
				artistData := &types.ArtistWithAlbumsID3{
					ArtistID3: m.ToAPI(),
					Album:     apiAlbums,
				}
				s.cache.Metadata.Set(cacheKey, artistData)
				artists = append(artists, m.ToAPI())
			}
		}

		alIds, err := s.store.Search.SearchByType(ctx, query, "album", alCount, alOffset)
		if err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
		for _, id := range alIds {
			cacheKey := fmt.Sprintf("album:%s:%s", user.ID, id)
			if cached, ok := s.cache.Metadata.Get(cacheKey); ok {
				if data, ok := cached.(*types.AlbumID3WithSongs); ok {
					if libID == 0 || data.AlbumID3.LibraryID == libID {
						albums = append(albums, data.AlbumID3)
					}
					continue
				}
			}

			if m, err := s.store.Albums.GetAlbum(ctx, user.ID, id); err == nil && m != nil && (libID == 0 || m.LibraryID == libID) {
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

		sIds, err := s.store.Search.SearchByType(ctx, query, "track", sCount, sOffset)
		if err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
		for _, id := range sIds {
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
	}

	resp := subsonic.NewResponse(nil)
	resp.SearchResult3 = &types.SearchResult3{
		Artist: artists,
		Album:  albums,
		Song:   songs,
	}
	s.respond(w, r, resp)
}
