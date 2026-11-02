package server

import (
	"fmt"
	"net/http"
	"sort"
	"strconv"

	"github.com/ctag07/Lyra/internal/db"
	"github.com/ctag07/Lyra/internal/subsonic"
	"github.com/ctag07/Lyra/internal/types"
)

func (s *Server) getMusicFoldersHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)
	libs, _ := s.store.Core.GetAllLibraries(ctx)

	var folders []types.MusicFolder
	for _, l := range libs {
		// Filter based on user access
		for _, allowedID := range user.Folder {
			if l.ID == allowedID {
				folders = append(folders, l.ToAPI())
				break
			}
		}
	}
	resp := subsonic.NewResponse(nil)
	resp.MusicFolders = &types.MusicFolders{MusicFolder: folders}
	s.respond(w, r, resp)
}

func (s *Server) getIndexesHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)
	libID, _ := strconv.Atoi(r.Form.Get("musicFolderId"))

	// OpenSubsonic contract: without musicFolderId, index the user's
	// accessible libraries (mirrors getMusicDirectory with empty id).
	var models []*db.FolderModel
	if libID > 0 {
		models, _ = s.store.Core.GetRootFolders(ctx, libID)
	} else {
		for _, fid := range user.Folder {
			folders, _ := s.store.Core.GetRootFolders(ctx, fid)
			models = append(models, folders...)
		}
	}

	var children []types.Child
	for _, m := range models {
		children = append(children, m.ToAPI())
	}

	resp := subsonic.NewResponse(nil)
	resp.Indexes = &types.Indexes{
		IgnoredArticles: "The",
		Child:           children,
	}
	s.respond(w, r, resp)
}

func (s *Server) getMusicDirectoryHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)
	id := r.Form.Get("id")

	var dir *db.FolderModel
	var subDirs []*db.FolderModel
	var tracks []*db.TrackModel

	if id == "" {
		// OpenSubsonic contract: empty id = library root(s).
		for _, fid := range user.Folder {
			folders, _ := s.store.Core.GetRootFolders(ctx, fid)
			subDirs = append(subDirs, folders...)
		}
		dir = &db.FolderModel{ID: "", Name: ""}
	} else {
		var err error
		dir, err = s.store.Core.GetFolder(ctx, id)
		if err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
		if dir == nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
			return
		}
		subDirs, _ = s.store.Core.GetFoldersByParent(ctx, id)
		tracks, _ = s.store.Tracks.GetTracksByFolder(ctx, user.ID, id)
	}

	var children []types.Child
	for _, sd := range subDirs {
		children = append(children, sd.ToAPI())
	}
	for _, t := range tracks {
		children = append(children, t.ToAPI())
	}

	resp := subsonic.NewResponse(nil)
	resp.Directory = &types.Directory{
		ID:    dir.ID,
		Name:  dir.Name,
		Child: children,
	}
	s.respond(w, r, resp)
}

func (s *Server) getGenresHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)
	genres, _ := s.store.Tracks.GetGenreStats(ctx, user.ID)

	resp := subsonic.NewResponse(nil)
	resp.Genres = &types.Genres{Genre: genres}
	s.respond(w, r, resp)
}

func (s *Server) getArtistsHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)
	libID, _ := strconv.Atoi(r.Form.Get("musicFolderId"))

	artists, _ := s.store.Artists.GetArtists(ctx, user.ID, libID, "name")

	indicesMap := make(map[string][]types.ArtistID3)
	for _, a := range artists {
		firstChar := " "
		if len(a.Name) > 0 {
			firstChar = string(a.Name[0])
		}
		indicesMap[firstChar] = append(indicesMap[firstChar], a.ToAPI())
	}

	var indices []types.IndexID3
	// Map iteration is unordered; OpenSubsonic clients rely on the
	// index being sorted by its letter.
	keys := make([]string, 0, len(indicesMap))
	for k := range indicesMap {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		indices = append(indices, types.IndexID3{Name: k, Artist: indicesMap[k]})
	}

	resp := subsonic.NewResponse(nil)
	resp.Artists = &types.ArtistsID3{IgnoredArticles: "The", Index: indices}
	s.respond(w, r, resp)
}

func (s *Server) getArtistHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)
	id := r.Form.Get("id")

	cacheKey := fmt.Sprintf("artist:%s:%s", user.ID, id)
	if cached, ok := s.cache.Metadata.Get(cacheKey); ok {
		resp := subsonic.NewResponse(nil)
		resp.Artist = cached.(*types.ArtistWithAlbumsID3)
		s.respond(w, r, resp)
		return
	}

	artist, _ := s.store.Artists.GetArtist(ctx, user.ID, id)
	if artist == nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
		return
	}

	albums, _ := s.store.Albums.GetAlbumsByArtist(ctx, user.ID, id)
	apiAlbums := make([]types.AlbumID3, len(albums))
	for i, al := range albums {
		apiAlbums[i] = al.ToAPI()
	}

	artistData := &types.ArtistWithAlbumsID3{
		ArtistID3: artist.ToAPI(),
		Album:     apiAlbums,
	}

	s.cache.Metadata.Set(cacheKey, artistData)

	resp := subsonic.NewResponse(nil)
	resp.Artist = artistData
	s.respond(w, r, resp)
}

func (s *Server) getAlbumHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)
	id := r.Form.Get("id")

	cacheKey := fmt.Sprintf("album:%s:%s", user.ID, id)
	if cached, ok := s.cache.Metadata.Get(cacheKey); ok {
		resp := subsonic.NewResponse(nil)
		resp.Album = cached.(*types.AlbumID3WithSongs)
		s.respond(w, r, resp)
		return
	}

	album, _ := s.store.Albums.GetAlbum(ctx, user.ID, id)
	if album == nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
		return
	}

	tracks, _ := s.store.Tracks.GetTracksByAlbum(ctx, user.ID, id)
	apiTracks := make([]types.Child, len(tracks))
	for i, t := range tracks {
		apiTracks[i] = t.ToAPI()
	}

	albumData := &types.AlbumID3WithSongs{
		AlbumID3: album.ToAPI(),
		Song:     apiTracks,
	}

	s.cache.Metadata.Set(cacheKey, albumData)

	resp := subsonic.NewResponse(nil)
	resp.Album = albumData
	s.respond(w, r, resp)
}

func (s *Server) getSongHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)
	id := r.Form.Get("id")

	cacheKey := fmt.Sprintf("track:%s:%s", user.ID, id)
	if cached, ok := s.cache.Metadata.Get(cacheKey); ok {
		resp := subsonic.NewResponse(nil)
		child := cached.(*types.Child)
		resp.Song = child
		s.respond(w, r, resp)
		return
	}

	track, _ := s.store.Tracks.GetTrack(ctx, user.ID, id)
	if track == nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
		return
	}

	songData := track.ToAPI()
	s.cache.Metadata.Set(cacheKey, &songData)

	resp := subsonic.NewResponse(nil)
	resp.Song = &songData

	s.respond(w, r, resp)
}

func (s *Server) getTopSongsHandler(w http.ResponseWriter, r *http.Request) {
	// TODO: Implement external metadata provider (Last.fm) to fetch global top tracks for an artist
	resp := subsonic.NewResponse(nil)
	resp.TopSongs = &types.TopSongs{Song: []types.Child{}}
	s.respond(w, r, resp)
}

func (s *Server) getSimilarSongsHandler(w http.ResponseWriter, r *http.Request) {
	// TODO: Implement recommendation logic or external API lookup (Last.fm)
	resp := subsonic.NewResponse(nil)
	resp.SimilarSongs = &types.SimilarSongs{Song: []types.Child{}}
	s.respond(w, r, resp)
}

func (s *Server) getSimilarSongs2Handler(w http.ResponseWriter, r *http.Request) {
	// TODO: Implement recommendation logic or external API lookup (Last.fm)
	resp := subsonic.NewResponse(nil)
	resp.SimilarSongs2 = &types.SimilarSongs2{Song: []types.Child{}}
	s.respond(w, r, resp)
}

func (s *Server) getArtistInfoHandler(w http.ResponseWriter, r *http.Request) {
	// TODO: Implement Last.fm/MusicBrainz fetcher for artist biography and images
	resp := subsonic.NewResponse(nil)
	resp.ArtistInfo = &types.ArtistInfo{}
	s.respond(w, r, resp)
}

func (s *Server) getArtistInfo2Handler(w http.ResponseWriter, r *http.Request) {
	// TODO: Implement Last.fm/MusicBrainz fetcher for artist biography and images
	resp := subsonic.NewResponse(nil)
	resp.ArtistInfo2 = &types.ArtistInfo2{}
	s.respond(w, r, resp)
}

func (s *Server) getAlbumInfoHandler(w http.ResponseWriter, r *http.Request) {
	// TODO: Implement Last.fm/MusicBrainz fetcher for album notes and images
	resp := subsonic.NewResponse(nil)
	resp.AlbumInfo = &types.AlbumInfo{}
	s.respond(w, r, resp)
}

func (s *Server) getAlbumInfo2Handler(w http.ResponseWriter, r *http.Request) {
	// TODO: Implement Last.fm/MusicBrainz fetcher for album notes and images
	resp := subsonic.NewResponse(nil)
	resp.AlbumInfo = &types.AlbumInfo{}
	s.respond(w, r, resp)
}

func (s *Server) getVideosHandler(w http.ResponseWriter, r *http.Request) {
	// Videos are explicitly not supported in Lyra.
	// Return an empty list to allow clients to behave gracefully.
	resp := subsonic.NewResponse(nil)
	resp.Videos = &types.Videos{Video: []types.Child{}}
	s.respond(w, r, resp)
}

func (s *Server) getVideoInfoHandler(w http.ResponseWriter, r *http.Request) {
	// Videos are explicitly not supported in Lyra.
	s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
}
