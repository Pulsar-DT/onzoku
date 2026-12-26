package server

import (
	"context"
	"fmt"
	"net/http"
	"strconv"

	"github.com/pulsar-dt/onzoku/internal/subsonic"
	"github.com/pulsar-dt/onzoku/internal/types"
)

const (
	defaultSearchCount = 20
	maxSearchCount     = 500
)

func parseSearchCount(raw string) int {
	if raw == "" {
		return defaultSearchCount
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 0 {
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

	artists, err := s.hydrateSearchArtists(ctx, r, user, artistQ, count, offset, 0)
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	albums, err := s.hydrateSearchAlbums(ctx, user, albumQ, count, offset, 0)
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	songs, err := s.hydrateSearchSongs(ctx, user, titleQ, count, offset, 0)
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
func (s *Server) hydrateSearchArtists(ctx context.Context, r *http.Request, user *types.User, query string, count, offset, libID int) ([]types.Artist, error) {
	artists := make([]types.Artist, 0)
	if count <= 0 {
		return artists, nil
	}
	aIds, err := s.store.Search.SearchByTypeForUser(ctx, query, "artist", user.ID, libID, count, offset)
	if err != nil {
		return artists, err
	}
	if len(aIds) == 0 {
		return artists, nil
	}

	libGen := s.libAccessGen()
	cached := make(map[string]*types.ArtistWithAlbumsID3, len(aIds))
	missing := make([]string, 0, len(aIds))
	for _, id := range aIds {
		if libID == 0 {
			cacheKey := fmt.Sprintf("artist:%s:%d:%s", user.ID, libGen, id)
			if val, ok := s.cache.Metadata.Get(cacheKey); ok {
				if data, ok := val.(*types.ArtistWithAlbumsID3); ok {
					cached[id] = data
					continue
				}
			}
		}
		missing = append(missing, id)
	}

	fetched, err := s.store.Artists.GetArtistsByIDsInLibrary(ctx, user.ID, missing, libID)
	if err != nil {
		return nil, err
	}

	for _, id := range aIds {
		if data, ok := cached[id]; ok {
			artists = append(artists, types.Artist{
				ID: data.ID, Name: data.Name, CoverArt: data.CoverArt,
				ArtistImageURL: s.resolveArtistImageURLForRequest(r, data.ArtistImageURL), Starred: data.Starred,
				UserRating: data.UserRating,
			})
			continue
		}
		if m, ok := fetched[id]; ok && m != nil {
			api := s.artistToAPI(ctx, r, user.ID, m)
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
	if count <= 0 {
		return albums, nil
	}
	alIds, err := s.store.Search.SearchByTypeForUser(ctx, query, "album", user.ID, libID, count, offset)
	if err != nil {
		return albums, err
	}
	if len(alIds) == 0 {
		return albums, nil
	}

	libGen := s.libAccessGen()
	cached := make(map[string]*types.AlbumID3WithSongs, len(alIds))
	missing := make([]string, 0, len(alIds))
	for _, id := range alIds {
		cacheKey := fmt.Sprintf("album:%s:%d:%s", user.ID, libGen, id)
		if val, ok := s.cache.Metadata.Get(cacheKey); ok {
			if data, ok := val.(*types.AlbumID3WithSongs); ok {
				cached[id] = data
				continue
			}
		}
		missing = append(missing, id)
	}

	fetched, err := s.store.Albums.GetAlbumsByIDs(ctx, user.ID, missing)
	if err != nil {
		return nil, err
	}

	for _, id := range alIds {
		if data, ok := cached[id]; ok {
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
		if m, ok := fetched[id]; ok && m != nil && (libID == 0 || m.LibraryID == libID) {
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

// hydrateTracksByIDs resolves track IDs in order, using Metadata cache and chunked DB batch fetch for misses.
func (s *Server) hydrateTracksByIDs(ctx context.Context, userID string, ids []string) ([]types.Child, error) {
	return s.hydrateTracksByIDsInLibrary(ctx, userID, ids, 0)
}

// hydrateTracksByIDsInLibrary resolves track IDs in order, optionally restricted to libID.
func (s *Server) hydrateTracksByIDsInLibrary(ctx context.Context, userID string, ids []string, libID int) ([]types.Child, error) {
	songs := make([]types.Child, 0, len(ids))
	if len(ids) == 0 {
		return songs, nil
	}

	libGen := s.libAccessGen()
	cached := make(map[string]*types.Child, len(ids))
	missing := make([]string, 0, len(ids))
	for _, id := range ids {
		if _, ok := cached[id]; ok {
			continue
		}
		if libID == 0 {
			cacheKey := fmt.Sprintf("track:%s:%d:%s", userID, libGen, id)
			if val, ok := s.cache.Metadata.Get(cacheKey); ok {
				if data, ok := val.(*types.Child); ok {
					cached[id] = data
					continue
				}
			}
		}
		missing = append(missing, id)
	}

	fetched, err := s.store.Tracks.GetTracksByIDsInLibrary(ctx, userID, missing, libID)
	if err != nil {
		return nil, err
	}
	for id, m := range fetched {
		if m == nil {
			continue
		}
		api := m.ToAPI()
		if libID == 0 {
			s.cache.Metadata.Set(fmt.Sprintf("track:%s:%d:%s", userID, libGen, id), &api)
		}
		cached[id] = &api
	}

	for _, id := range ids {
		if data, ok := cached[id]; ok && data != nil {
			songs = append(songs, *data)
		}
	}
	return songs, nil
}

// hydrateSearchSongs resolves an FTS query to Child song rows.
func (s *Server) hydrateSearchSongs(ctx context.Context, user *types.User, query string, count, offset, libID int) ([]types.Child, error) {
	if count <= 0 {
		return make([]types.Child, 0), nil
	}
	sIds, err := s.store.Search.SearchByTypeForUser(ctx, query, "track", user.ID, libID, count, offset)
	if err != nil {
		return make([]types.Child, 0), err
	}
	return s.hydrateTracksByIDsInLibrary(ctx, user.ID, sIds, libID)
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
	if query == `""` {
		query = ""
	}

	aCount := parseSearchCount(q.Get("artistCount"))
	aOffset := parseSearchOffset(q.Get("artistOffset"))

	alCount := parseSearchCount(q.Get("albumCount"))
	alOffset := parseSearchOffset(q.Get("albumOffset"))

	sCount := parseSearchCount(q.Get("songCount"))
	sOffset := parseSearchOffset(q.Get("songOffset"))
	libID, _ := strconv.Atoi(q.Get("musicFolderId"))
	if libID > 0 && !hasLibraryAccess(user, libID) {
		resp := subsonic.NewResponse(nil)
		resp.SearchResult2 = &types.SearchResult2{
			Artist: make([]types.Artist, 0),
			Album:  make([]types.Child, 0),
			Song:   make([]types.Child, 0),
		}
		s.respond(w, r, resp)
		return
	}

	artists, err := s.hydrateSearchArtists(ctx, r, user, query, aCount, aOffset, libID)
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	albums, err := s.hydrateSearchAlbums(ctx, user, query, alCount, alOffset, libID)
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	songs, err := s.hydrateSearchSongs(ctx, user, query, sCount, sOffset, libID)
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
	if query == `""` {
		query = ""
	}
	libID, _ := strconv.Atoi(q.Get("musicFolderId"))
	if libID > 0 && !hasLibraryAccess(user, libID) {
		resp := subsonic.NewResponse(nil)
		resp.SearchResult3 = &types.SearchResult3{
			Artist: make([]types.ArtistID3, 0),
			Album:  make([]types.AlbumID3, 0),
			Song:   make([]types.Child, 0),
		}
		s.respond(w, r, resp)
		return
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
		if aCount > 0 {
			aModels, err := s.store.Artists.GetArtistsPage(ctx, user.ID, int64(libID), aCount, aOffset)
			if err != nil {
				s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
				return
			}
			for _, m := range aModels {
				artists = append(artists, s.artistToAPI(ctx, r, user.ID, m))
			}
		}

		if alCount > 0 {
			alModels, err := s.store.Albums.GetAlbumList(ctx, user.ID, "alphabeticalByName", alCount, alOffset, 0, 0, "", libID)
			if err != nil {
				s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
				return
			}
			for _, m := range alModels {
				albums = append(albums, m.ToAPI())
			}
		}

		if sCount > 0 {
			tModels, err := s.store.Tracks.GetVisibleTracksPageInLibrary(ctx, user.ID, libID, sCount, sOffset)
			if err != nil {
				s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
				return
			}
			for _, m := range tModels {
				songs = append(songs, m.ToAPI())
			}
		}
	} else {
		if aCount > 0 {
			aIds, err := s.store.Search.SearchByTypeForUser(ctx, query, "artist", user.ID, libID, aCount, aOffset)
			if err != nil {
				s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
				return
			}
			if len(aIds) > 0 {
				libGen := s.libAccessGen()
				cachedArtists := make(map[string]*types.ArtistWithAlbumsID3, len(aIds))
				missingArtists := make([]string, 0, len(aIds))
				for _, id := range aIds {
					if libID == 0 {
						cacheKey := fmt.Sprintf("artist:%s:%d:%s", user.ID, libGen, id)
						if val, ok := s.cache.Metadata.Get(cacheKey); ok {
							if data, ok := val.(*types.ArtistWithAlbumsID3); ok {
								cachedArtists[id] = data
								continue
							}
						}
					}
					missingArtists = append(missingArtists, id)
				}
				fetchedArtists, err := s.store.Artists.GetArtistsByIDsInLibrary(ctx, user.ID, missingArtists, libID)
				if err != nil {
					s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
					return
				}
				for _, id := range aIds {
					if data, ok := cachedArtists[id]; ok {
						ar := data.ArtistID3
						ar.ArtistImageURL = s.resolveArtistImageURLForRequest(r, ar.ArtistImageURL)
						artists = append(artists, ar)
						continue
					}
					if m, ok := fetchedArtists[id]; ok && m != nil {
						artists = append(artists, s.artistToAPI(ctx, r, user.ID, m))
					}
				}
			}
		}

		if alCount > 0 {
			alIds, err := s.store.Search.SearchByTypeForUser(ctx, query, "album", user.ID, libID, alCount, alOffset)
			if err != nil {
				s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
				return
			}
			if len(alIds) > 0 {
				libGen := s.libAccessGen()
				cachedAlbums := make(map[string]*types.AlbumID3WithSongs, len(alIds))
				missingAlbums := make([]string, 0, len(alIds))
				for _, id := range alIds {
					cacheKey := fmt.Sprintf("album:%s:%d:%s", user.ID, libGen, id)
					if val, ok := s.cache.Metadata.Get(cacheKey); ok {
						if data, ok := val.(*types.AlbumID3WithSongs); ok {
							cachedAlbums[id] = data
							continue
						}
					}
					missingAlbums = append(missingAlbums, id)
				}
				fetchedAlbums, err := s.store.Albums.GetAlbumsByIDs(ctx, user.ID, missingAlbums)
				if err != nil {
					s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
					return
				}
				for _, id := range alIds {
					if data, ok := cachedAlbums[id]; ok {
						if libID == 0 || data.LibraryID == libID {
							albums = append(albums, data.AlbumID3)
						}
						continue
					}
					if m, ok := fetchedAlbums[id]; ok && m != nil && (libID == 0 || m.LibraryID == libID) {
						albums = append(albums, m.ToAPI())
					}
				}
			}
		}

		if sCount > 0 {
			sIds, err := s.store.Search.SearchByTypeForUser(ctx, query, "track", user.ID, libID, sCount, sOffset)
			if err != nil {
				s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
				return
			}
			songs, err = s.hydrateTracksByIDsInLibrary(ctx, user.ID, sIds, libID)
			if err != nil {
				s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
				return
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
