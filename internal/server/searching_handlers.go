package server

import (
	"context"
	"fmt"
	"net/http"
	"strconv"

	"github.com/rapidfuge/onzoku/internal/subsonic"
	"github.com/rapidfuge/onzoku/internal/types"
)

const (
	defaultSearchCount = 20
	maxSearchCount     = 500
)

func parseSearchCount(raw string) int {
	n, err := strconv.Atoi(raw)
	if err != nil || n <= 0 {
		return defaultSearchCount
	}
	if n > maxSearchCount {
		return maxSearchCount
	}
	return n
}

func parseSearchOffset(raw string) int {
	n, err := strconv.Atoi(raw)
	if err != nil || n < 0 {
		return 0
	}
	return n
}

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

	count := parseSearchCount(q.Get("count"))
	offset := parseSearchOffset(q.Get("offset"))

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

		m, err := s.store.Artists.GetArtist(ctx, user.ID, id)
		if err != nil {
			return nil, err
		}
		if m != nil {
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

		m, err := s.store.Albums.GetAlbum(ctx, user.ID, id)
		if err != nil {
			return nil, err
		}
		if m != nil && (libID == 0 || m.LibraryID == libID) {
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

		m, err := s.store.Tracks.GetTrack(ctx, user.ID, id)
		if err != nil {
			return nil, err
		}
		if m != nil {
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

	aCount := parseSearchCount(q.Get("artistCount"))
	aOffset := parseSearchOffset(q.Get("artistOffset"))

	alCount := parseSearchCount(q.Get("albumCount"))
	alOffset := parseSearchOffset(q.Get("albumOffset"))

	sCount := parseSearchCount(q.Get("songCount"))
	sOffset := parseSearchOffset(q.Get("songOffset"))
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

	aCount := parseSearchCount(q.Get("artistCount"))
	aOffset := parseSearchOffset(q.Get("artistOffset"))

	alCount := parseSearchCount(q.Get("albumCount"))
	alOffset := parseSearchOffset(q.Get("albumOffset"))

	sCount := parseSearchCount(q.Get("songCount"))
	sOffset := parseSearchOffset(q.Get("songOffset"))

	var artists []types.ArtistID3
	var albums []types.AlbumID3
	var songs []types.Child

	if query == "" {
		aModels, err := s.store.Artists.GetArtistsPage(ctx, user.ID, int64(libID), aCount, aOffset)
		if err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
		for _, m := range aModels {
			artists = append(artists, m.ToAPI())
		}

		alModels, err := s.store.Albums.GetAlbumList(ctx, user.ID, "alphabeticalByName", alCount, alOffset, 0, 0, "", libID)
		if err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
		for _, m := range alModels {
			albums = append(albums, m.ToAPI())
		}

		tModels, err := s.store.Tracks.GetVisibleTracksPage(ctx, user.ID, sCount, sOffset)
		if err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
		for _, m := range tModels {
			songs = append(songs, m.ToAPI())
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

			m, err := s.store.Artists.GetArtist(ctx, user.ID, id)
			if err != nil {
				s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
				return
			}
			if m != nil {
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

			m, err := s.store.Albums.GetAlbum(ctx, user.ID, id)
			if err != nil {
				s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
				return
			}
			if m != nil && (libID == 0 || m.LibraryID == libID) {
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

			m, err := s.store.Tracks.GetTrack(ctx, user.ID, id)
			if err != nil {
				s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
				return
			}
			if m != nil {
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
