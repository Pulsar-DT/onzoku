package server

import (
	"fmt"
	"net/http"
	"strconv"

	"github.com/ctag07/Lyra/internal/subsonic"
	"github.com/ctag07/Lyra/internal/types"
)

func (s *Server) searchHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)
	q := r.Form

	// Map all legacy fields to a single search query
	query := q.Get("any") + " " + q.Get("artist") + " " + q.Get("album") + " " + q.Get("title")
	count, _ := strconv.Atoi(q.Get("count"))
	if count <= 0 {
		count = 20
	}
	offset, _ := strconv.Atoi(q.Get("offset"))

	// V1 Search primarily returns tracks
	ids, _ := s.store.Search.SearchByType(ctx, query, "track", count, offset)

	songs := make([]types.Child, 0)
	for _, id := range ids {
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
	resp.SearchResult = &types.SearchResult2{Song: songs}
	s.respond(w, r, resp)
}

func (s *Server) search2Handler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)
	q := r.Form
	query := q.Get("query")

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

	// Hydrate Artists
	artists := make([]types.Artist, 0)
	aIds, _ := s.store.Search.SearchByType(ctx, query, "artist", aCount, aOffset)
	for _, id := range aIds {
		cacheKey := fmt.Sprintf("artist:%s:%s", user.ID, id)
		if cached, ok := s.cache.Metadata.Get(cacheKey); ok {
			if data, ok := cached.(*types.ArtistWithAlbumsID3); ok {
				// Convert to legacy Artist type
				// Note: converting from ID3 artist to legacy might lose some specific legacy fields if not careful,
				// but here we map what we have.
				artists = append(artists, types.Artist{
					ID: data.ID, Name: data.Name, CoverArt: data.CoverArt,
					ArtistImageURL: data.ArtistImageURL, Starred: data.Starred,
					UserRating: data.UserRating,
				})
				continue
			}
		}

		if m, _ := s.store.Artists.GetArtist(ctx, user.ID, id); m != nil {
			// Fetch extra data to populate cache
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

			api := m.ToAPI()
			artists = append(artists, types.Artist{
				ID: api.ID, Name: api.Name, CoverArt: api.CoverArt,
				ArtistImageURL: api.ArtistImageURL, Starred: api.Starred,
				UserRating: api.UserRating,
			})
		}
	}

	// Hydrate Albums (Returned as Child in SearchResult2)
	albums := make([]types.Child, 0)
	alIds, _ := s.store.Search.SearchByType(ctx, query, "album", alCount, alOffset)
	for _, id := range alIds {
		cacheKey := fmt.Sprintf("album:%s:%s", user.ID, id)
		if cached, ok := s.cache.Metadata.Get(cacheKey); ok {
			if data, ok := cached.(*types.AlbumID3WithSongs); ok {
				albums = append(albums, types.Child{
					ID: data.ID, IsDir: true, Title: data.Name, Artist: data.Artist,
					Year: data.Year, Genre: data.Genre, CoverArt: data.CoverArt,
					ArtistID: data.ArtistID, Type: "music",
				})
				continue
			}
		}

		if m, _ := s.store.Albums.GetAlbum(ctx, user.ID, id); m != nil {
			// Fetch extra data to populate cache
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

			api := m.ToAPI()
			albums = append(albums, types.Child{
				ID: api.ID, IsDir: true, Title: api.Name, Artist: api.Artist,
				Year: api.Year, Genre: api.Genre, CoverArt: api.CoverArt,
				ArtistID: api.ArtistID, Type: "music",
			})
		}
	}

	// Hydrate Songs
	songs := make([]types.Child, 0)
	sIds, _ := s.store.Search.SearchByType(ctx, query, "track", sCount, sOffset)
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
	query := q.Get("query")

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
		// OpenSubsonic requirement: support empty query for sync purposes.
		// We fetch a flat list of artists/albums/songs using standard Repo methods.
		aModels, _ := s.store.Artists.GetArtists(ctx, user.ID, 0, "name")
		for i := aOffset; i < len(aModels) && len(artists) < aCount; i++ {
			artists = append(artists, aModels[i].ToAPI())
		}

		alModels, _ := s.store.Albums.GetAlbumList(ctx, user.ID, "alphabeticalByName", alCount, alOffset, 0, 0, "", 0)
		for _, m := range alModels {
			albums = append(albums, m.ToAPI())
		}

		sModels, _ := s.store.Tracks.GetRandomSongs(ctx, user.ID, sCount, "", 0, 0, 0)
		for _, m := range sModels {
			songs = append(songs, m.ToAPI())
		}
	} else {
		// Hydrate ArtistsID3
		aIds, _ := s.store.Search.SearchByType(ctx, query, "artist", aCount, aOffset)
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

		// Hydrate AlbumID3
		alIds, _ := s.store.Search.SearchByType(ctx, query, "album", alCount, alOffset)
		for _, id := range alIds {
			cacheKey := fmt.Sprintf("album:%s:%s", user.ID, id)
			if cached, ok := s.cache.Metadata.Get(cacheKey); ok {
				if data, ok := cached.(*types.AlbumID3WithSongs); ok {
					albums = append(albums, data.AlbumID3)
					continue
				}
			}

			if m, _ := s.store.Albums.GetAlbum(ctx, user.ID, id); m != nil {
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

		// Hydrate Songs
		sIds, _ := s.store.Search.SearchByType(ctx, query, "track", sCount, sOffset)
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
