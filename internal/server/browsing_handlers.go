package server

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"math/rand"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"github.com/pulsar-dt/onzoku/internal/db"
	"github.com/pulsar-dt/onzoku/internal/subsonic"
	"github.com/pulsar-dt/onzoku/internal/types"
)

func hasLibraryAccess(user *types.User, libraryID int) bool {
	for _, id := range user.Folder {
		if id == libraryID {
			return true
		}
	}
	return false
}

func canAccessLibrary(user *types.User, libraryID int) bool {
	return user != nil && (user.AdminRole || hasLibraryAccess(user, libraryID))
}

func (s *Server) getMusicFoldersHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)
	libs, err := s.store.Core.GetAllLibraries(ctx)
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}

	var folders []types.MusicFolder
	for _, l := range libs {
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

	if libID > 0 && !hasLibraryAccess(user, libID) {
		resp := subsonic.NewResponse(nil)
		resp.Indexes = &types.Indexes{IgnoredArticles: "The"}
		s.respond(w, r, resp)
		return
	}

	var libIDs []int
	if libID > 0 {
		libIDs = []int{libID}
	} else {
		libIDs = user.Folder
	}

	libPaths := make(map[int]string, len(libIDs))
	if libs, lerr := s.store.Core.GetAllLibraries(ctx); lerr == nil {
		for _, l := range libs {
			libPaths[l.ID] = l.Path
		}
	}

	var artistFolders []*db.FolderModel
	var rootTrackModels []*db.TrackModel
	var lastModified int64
	bumpModified := func(f *db.FolderModel) {
		if ms := f.ModifiedAt.UnixMilli(); ms > lastModified {
			lastModified = ms
		}
	}

	for _, fid := range libIDs {
		roots, err := s.store.Core.GetRootFolders(ctx, fid)
		if err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
		libRootPath := libPaths[fid]
		for _, rf := range roots {
			bumpModified(rf)
			if libRootPath != "" && rf.ID == libRootPath {
				subFolders, ferr := s.store.Core.GetFoldersByParent(ctx, user.ID, rf.ID)
				if ferr != nil {
					s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
					return
				}
				for _, sf := range subFolders {
					bumpModified(sf)
					artistFolders = append(artistFolders, sf)
				}
				rootTracks, terr := s.store.Tracks.GetTracksByFolder(ctx, user.ID, rf.ID)
				if terr != nil {
					s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
					return
				}
				rootTrackModels = append(rootTrackModels, rootTracks...)
			} else {
				artistFolders = append(artistFolders, rf)
			}
		}
	}

	if v := r.Form.Get("ifModifiedSince"); v != "" {
		since, perr := strconv.ParseInt(v, 10, 64)
		if perr == nil && lastModified <= since {
			resp := subsonic.NewResponse(nil)
			resp.Indexes = &types.Indexes{LastModified: lastModified, IgnoredArticles: "The"}
			s.respond(w, r, resp)
			return
		}
	}

	buckets := make(map[string][]types.Artist)
	for _, f := range artistFolders {
		letter := indexLetter(f.Name)
		a := types.Artist{
			ID:            f.ID,
			Name:          f.Name,
			UserRating:    f.UserRating,
			AverageRating: f.AverageRating,
		}
		if f.StarredAt.Valid {
			a.Starred = f.StarredAt.Time.UTC().Format("2006-01-02T15:04:05Z")
		}
		buckets[letter] = append(buckets[letter], a)
	}

	keys := make([]string, 0, len(buckets))
	for k := range buckets {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	indices := make([]types.Index, 0, len(keys))
	for _, k := range keys {
		list := buckets[k]
		sort.Slice(list, func(i, j int) bool {
			ki, kj := strings.ToLower(stripIgnoredArticle(list[i].Name)), strings.ToLower(stripIgnoredArticle(list[j].Name))
			if ki != kj {
				return ki < kj
			}
			li, lj := strings.ToLower(list[i].Name), strings.ToLower(list[j].Name)
			if li != lj {
				return li < lj
			}
			return list[i].ID < list[j].ID
		})
		indices = append(indices, types.Index{Name: k, Artist: list})
	}

	var children []types.Child
	for _, t := range rootTrackModels {
		children = append(children, t.ToAPI())
	}

	resp := subsonic.NewResponse(nil)
	resp.Indexes = &types.Indexes{
		LastModified:    lastModified,
		IgnoredArticles: "The",
		Index:           indices,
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
		for _, fid := range user.Folder {
			folders, _ := s.store.Core.GetRootFolders(ctx, fid)
			subDirs = append(subDirs, folders...)
		}
		dir = &db.FolderModel{ID: "", Name: ""}
	} else {
		var err error
		dir, err = s.store.Core.GetFolder(ctx, user.ID, id)
		if err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
		if dir == nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
			return
		}
		subDirs, _ = s.store.Core.GetFoldersByParent(ctx, user.ID, id)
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
		ID:     dir.ID,
		Parent: dir.ParentID,
		Name:   dir.Name,
		Child:  children,
	}
	s.respond(w, r, resp)
}

func (s *Server) getGenresHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)
	genres, err := s.store.Tracks.GetGenreStats(ctx, user.ID)
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}

	resp := subsonic.NewResponse(nil)
	resp.Genres = &types.Genres{Genre: genres}
	s.respond(w, r, resp)
}

func stripIgnoredArticle(name string) string {
	trimmed := strings.TrimSpace(name)
	if len(trimmed) > 4 && strings.EqualFold(trimmed[:4], "the ") {
		if rest := strings.TrimSpace(trimmed[4:]); rest != "" {
			return rest
		}
	}
	return trimmed
}

func indexLetter(name string) string {
	name = stripIgnoredArticle(name)
	if name == "" {
		return "#"
	}
	r := []rune(name)[0]
	if r >= 'a' && r <= 'z' {
		return string(unicode.ToUpper(r))
	}
	if (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
		return string(r)
	}
	return "#"
}

func (s *Server) getArtistsHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)
	libID, _ := strconv.Atoi(r.Form.Get("musicFolderId"))

	var artists []*db.ArtistModel
	if libID == 0 || hasLibraryAccess(user, libID) {
		var err error
		artists, err = s.store.Artists.GetArtists(ctx, user.ID, libID, "name")
		if err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
	}

	indicesMap := make(map[string][]types.ArtistID3)
	for _, a := range artists {
		letter := indexLetter(a.Name)
		indicesMap[letter] = append(indicesMap[letter], s.artistToAPI(ctx, r, user.ID, a))
	}

	var indices []types.IndexID3
	keys := make([]string, 0, len(indicesMap))
	for k := range indicesMap {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		list := indicesMap[k]
		sort.Slice(list, func(i, j int) bool {
			ki, kj := strings.ToLower(stripIgnoredArticle(list[i].Name)), strings.ToLower(stripIgnoredArticle(list[j].Name))
			if ki != kj {
				return ki < kj
			}
			li, lj := strings.ToLower(list[i].Name), strings.ToLower(list[j].Name)
			if li != lj {
				return li < lj
			}
			return list[i].ID < list[j].ID
		})
		indices = append(indices, types.IndexID3{Name: k, Artist: list})
	}

	resp := subsonic.NewResponse(nil)
	resp.Artists = &types.ArtistsID3{IgnoredArticles: "The", Index: indices}
	s.respond(w, r, resp)
}

func (s *Server) libAccessGen() uint64 {
	if s.store == nil || s.store.Users == nil {
		return 0
	}
	return s.store.Users.LibAccessGen()
}

func (s *Server) getArtistHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)
	id := r.Form.Get("id")
	if id == "" {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		return
	}

	cacheKey := fmt.Sprintf("artist:%s:%d:%s", user.ID, s.libAccessGen(), id)
	if cached, ok := s.cache.Metadata.Get(cacheKey); ok {
		cp := *cached.(*types.ArtistWithAlbumsID3)
		cp.ArtistImageURL = s.resolveArtistImageURLForRequest(r, cp.ArtistImageURL)
		resp := subsonic.NewResponse(nil)
		resp.Artist = &cp
		s.respond(w, r, resp)
		return
	}

	artist, err := s.store.Artists.GetArtist(ctx, user.ID, id)
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	if artist == nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
		return
	}

	albums, err := s.store.Albums.GetAlbumsByArtist(ctx, user.ID, id)
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	apiAlbums := make([]types.AlbumID3, len(albums))
	for i, al := range albums {
		apiAlbums[i] = al.ToAPI()
	}

	artistData := &types.ArtistWithAlbumsID3{
		ArtistID3: s.artistToAPI(ctx, r, user.ID, artist),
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
	if id == "" {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		return
	}

	cacheKey := fmt.Sprintf("album:%s:%d:%s", user.ID, s.libAccessGen(), id)
	if cached, ok := s.cache.Metadata.Get(cacheKey); ok {
		resp := subsonic.NewResponse(nil)
		resp.Album = cached.(*types.AlbumID3WithSongs)
		s.respond(w, r, resp)
		return
	}

	album, err := s.store.Albums.GetAlbum(ctx, user.ID, id)
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	if album == nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
		return
	}

	tracks, err := s.store.Tracks.GetTracksByAlbum(ctx, user.ID, id)
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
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
	if id == "" {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		return
	}

	if localSessionID, remoteTrackID, ok := parseFederatedTrackID(id); ok {
		if s.federatedSessions == nil || !s.sharedSessions.IsUserInSession(localSessionID, user.Username) {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrForbidden))
			return
		}
		if localTrack, _, isLocal := s.resolveLocalContributedTrack(ctx, localSessionID, remoteTrackID); isLocal {
			songData := localTrack.ToAPI()
			songData.ID = id
			if songData.CoverArt != "" {
				songData.CoverArt = id
			}
			resp := subsonic.NewResponse(nil)
			resp.Song = &songData
			s.respond(w, r, resp)
			return
		}
		child, err := s.federatedSessions.ResolveTrack(ctx, localSessionID, remoteTrackID)
		if err != nil {
			if errors.Is(err, errSessionForbidden) {
				s.respondError(w, r, subsonic.NewError(subsonic.ErrForbidden))
			} else {
				s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
			}
			return
		}
		resp := subsonic.NewResponse(nil)
		resp.Song = child
		s.respond(w, r, resp)
		return
	}

	cacheKey := fmt.Sprintf("track:%s:%d:%s", user.ID, s.libAccessGen(), id)
	if cached, ok := s.cache.Metadata.Get(cacheKey); ok {
		resp := subsonic.NewResponse(nil)
		child := cached.(*types.Child)
		resp.Song = child
		s.respond(w, r, resp)
		return
	}

	track, err := s.store.Tracks.GetTrack(ctx, user.ID, id)
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	if track == nil {
		if fallbackTrack, _ := s.resolveSessionTrackFallback(ctx, user.Username, id); fallbackTrack != nil {
			songData := fallbackTrack.ToAPI()
			if songData.CoverArt != "" {
				songData.CoverArt = id
			}
			resp := subsonic.NewResponse(nil)
			resp.Song = &songData
			s.respond(w, r, resp)
			return
		}
		s.log.Debug("getsong: get track (DBG no row)", "id", id, "user", user.ID)
		s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
		return
	}

	songData := track.ToAPI()
	s.cache.Metadata.Set(cacheKey, &songData)

	resp := subsonic.NewResponse(nil)
	resp.Song = &songData

	s.respond(w, r, resp)
}

const maxTopSongsCount = 5000

func (s *Server) getTopSongsHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)
	q := r.Form

	count, _ := strconv.Atoi(q.Get("count"))
	if count <= 0 {
		count = 50
	} else if count > maxTopSongsCount {
		count = maxTopSongsCount
	}

	var (
		artist *db.ArtistModel
		err    error
	)
	switch {
	case q.Get("id") != "":
		artist, err = s.store.Artists.GetArtist(ctx, user.ID, q.Get("id"))
		if err != nil {
			s.log.Debug("getTopSongs: artist lookup", "id", q.Get("id"), "err", err)
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
	case q.Get("artist") != "":
		artist, err = s.store.Artists.GetArtistByName(ctx, user.ID, q.Get("artist"))
		if err != nil {
			s.log.Debug("getTopSongs: artist lookup", "artist", q.Get("artist"), "err", err)
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
	}
	if artist == nil && (q.Get("id") != "" || q.Get("artist") != "") {
		s.log.Debug("getTopSongs: unknown artist", "id", q.Get("id"), "artist", q.Get("artist"))
		s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
		return
	}

	var models []*db.TrackModel
	if artist != nil {
		models, err = s.artistTopSongs(ctx, user, artist, count)
	} else {
		models, err = s.store.Tracks.GetTopSongs(ctx, user.ID, count)
	}
	if err != nil {
		s.log.Debug("getTopSongs: query", "user", user.ID, "err", err)
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}

	songs := make([]types.Child, 0, len(models))
	for _, m := range models {
		songs = append(songs, m.ToAPI())
	}
	resp := subsonic.NewResponse(nil)
	resp.TopSongs = &types.TopSongs{Song: songs}
	s.respond(w, r, resp)
}

func (s *Server) artistTopSongs(ctx context.Context, user *types.User, artist *db.ArtistModel, count int) ([]*db.TrackModel, error) {
	if s.listenBz != nil && artist.MusicBrainzArtistID != "" {
		remote, rerr := s.listenBz.TopRecordingsForArtist(ctx, artist.MusicBrainzArtistID)
		if rerr != nil {
			s.log.Debug("getTopSongs: listenbrainz popularity", "artist", artist.Name, "err", rerr)
		} else if len(remote) > 0 {
			local, lerr := s.store.Tracks.GetTracksByArtist(ctx, user.ID, artist.ID, 0)
			if lerr != nil {
				return nil, lerr
			}
			byMBID := make(map[string]*db.TrackModel, len(local))
			byTitle := make(map[string]*db.TrackModel, len(local))
			for _, t := range local {
				if t.MusicBrainzRecordingID != "" {
					if _, ok := byMBID[t.MusicBrainzRecordingID]; !ok {
						byMBID[t.MusicBrainzRecordingID] = t
					}
				}
				k := normTitle(t.Title)
				if _, ok := byTitle[k]; !ok {
					byTitle[k] = t
				}
			}
			var out []*db.TrackModel
			seen := make(map[string]bool)
			for _, rt := range remote {
				var t *db.TrackModel
				if rt.RecordingMBID != "" {
					t = byMBID[rt.RecordingMBID]
				}
				if t == nil && rt.RecordingName != "" {
					t = byTitle[normTitle(rt.RecordingName)]
				}
				if t != nil && !seen[t.ID] {
					seen[t.ID] = true
					out = append(out, t)
				}
			}
			if len(out) > 0 {
				if len(out) > count {
					out = out[:count]
				}
				return out, nil
			}
		}
	}
	if models, perr := s.store.Tracks.GetTopSongsByArtist(ctx, user.ID, artist.ID, count); perr != nil {
		return nil, perr
	} else if len(models) > 0 {
		if len(models) >= count {
			return models, nil
		}
		all, aerr := s.store.Tracks.GetArtistTracksAlbumOrder(ctx, user.ID, artist.ID, count)
		if aerr != nil {
			return nil, aerr
		}
		seen := make(map[string]bool, len(models))
		for _, m := range models {
			seen[m.ID] = true
		}
		for _, t := range all {
			if len(models) >= count {
				break
			}
			if !seen[t.ID] {
				seen[t.ID] = true
				models = append(models, t)
			}
		}
		return models, nil
	}
	return s.store.Tracks.GetArtistTracksAlbumOrder(ctx, user.ID, artist.ID, count)
}

func normTitle(s string) string {
	return strings.ToLower(strings.TrimSpace(s))
}

func (s *Server) getSimilarSongsHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)
	id := r.Form.Get("id")
	if id == "" {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		return
	}
	count := r.Form.Get("count")
	if count == "" {
		count = "50"
	}
	n, _ := strconv.Atoi(count)
	if n <= 0 {
		n = 50
	} else if n > maxListSize {
		n = maxListSize
	}

	anchor, err := s.store.Tracks.GetTrack(ctx, user.ID, id)
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	if anchor == nil {
		artist, aerr := s.store.Artists.GetArtist(ctx, user.ID, id)
		if aerr != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
		if artist == nil {
			s.log.Debug("getSimilarSongs: unknown song/artist id", "id", id, "user", user.ID)
			s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
			return
		}
		songs, serr := s.similarForArtist(ctx, user, id, n, "")
		if serr != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
		resp := subsonic.NewResponse(nil)
		resp.SimilarSongs = &types.SimilarSongs{Song: songs}
		s.respond(w, r, resp)
		return
	}

	songs, err := s.similarSongsForTrack(ctx, user, anchor, n)
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}

	resp := subsonic.NewResponse(nil)
	resp.SimilarSongs = &types.SimilarSongs{Song: songs}
	s.respond(w, r, resp)
}

func (s *Server) getSimilarSongs2Handler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)
	id := r.Form.Get("id")
	if id == "" {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		return
	}
	count := r.Form.Get("count")
	if count == "" {
		count = "50"
	}
	n, _ := strconv.Atoi(count)
	if n <= 0 {
		n = 50
	} else if n > maxListSize {
		n = maxListSize
	}

	artist, err := s.store.Artists.GetArtist(ctx, user.ID, id)
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	if artist == nil {
		anchor, terr := s.store.Tracks.GetTrack(ctx, user.ID, id)
		if terr != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
		if anchor == nil {
			s.log.Debug("getSimilarSongs2: unknown artist/song id", "id", id, "user", user.ID)
			s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
			return
		}
		songs, serr := s.similarSongsForTrack(ctx, user, anchor, n)
		if serr != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
		resp := subsonic.NewResponse(nil)
		resp.SimilarSongs2 = &types.SimilarSongs2{Song: songs}
		s.respond(w, r, resp)
		return
	}

	songs, err := s.similarForArtist(ctx, user, id, n, "")
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}

	resp := subsonic.NewResponse(nil)
	resp.SimilarSongs2 = &types.SimilarSongs2{Song: songs}
	s.respond(w, r, resp)
}

func (s *Server) similarForArtist(ctx context.Context, user *types.User, artistID string, count int, anchorID string) ([]types.Child, error) {
	limit := count
	if anchorID != "" {
		limit++
	}
	own, err := s.store.Tracks.GetTracksByArtist(ctx, user.ID, artistID, limit)
	if err != nil {
		return nil, err
	}
	genres := genresOf(own)
	if anchorID != "" {
		own = removeID(own, anchorID)
	}

	dedup := newRecordingDedupTracker()
	if anchorID != "" {
		dedup.addID(anchorID)
		if anchorTrack, aErr := s.store.Tracks.GetTrack(ctx, user.ID, anchorID); aErr == nil && anchorTrack != nil {
			var anchorVec []float32
			if s.store.Sonic != nil {
				anchorVec = s.ensureSonicCache().TrackStdEmbedding(ctx, s.store.Sonic, user.ID, anchorID)
			}
			dedup.add(anchorTrack, anchorVec)
		}
	}

	if sonicCands, sonicOK := s.sonicSimilarTracksForArtist(ctx, user.ID, artistID, count); sonicOK && len(sonicCands) > 0 {
		var posSonic []sonicCandidate
		for _, c := range sonicCands {
			if c.t == nil || c.t.ID == anchorID {
				continue
			}
			if 1.0-c.distance > 0.1 {
				posSonic = append(posSonic, c)
			}
		}
		if len(posSonic) > 0 {
			sonicMix := selectDiverseSonicMixWithNovelty(posSonic, "id:"+artistID, count, newFreshRand(), s.recentRadioPenaltyMap(user.ID))
			out := make([]types.Child, 0, count)
			servedIDs := make([]string, 0, count)
			add := func(t *db.TrackModel, vec []float32) {
				if t == nil || len(out) >= count {
					return
				}
				if !dedup.allowAndAdd(t, vec) {
					return
				}
				out = append(out, t.ToAPI())
				servedIDs = append(servedIDs, t.ID)
			}

			// Include a balanced share of the artist's own tracks alongside top sonic centroid neighbors.
			ownShare := count / 3
			if ownShare == 0 && count > 1 && len(own) > 0 {
				ownShare = 1
			}
			for i := 0; i < len(own) && i < ownShare; i++ {
				add(own[i], nil)
			}
			for _, c := range sonicMix {
				add(c.t, c.vec)
			}
			for i := ownShare; i < len(own) && len(out) < count; i++ {
				add(own[i], nil)
			}
			if len(out) < count && len(genres) > 0 {
				if fill, ferr := s.store.Tracks.GetTracksByGenresExcludingArtist(ctx, user.ID, genres, artistID, count); ferr == nil {
					for _, t := range fill {
						add(t, nil)
					}
				}
			}
			if len(servedIDs) > 0 {
				s.recordRecentRadio(user.ID, servedIDs)
			}
			return out, nil
		}
	}

	var fill []*db.TrackModel
	if len(own) < count && len(genres) > 0 {
		fill, err = s.store.Tracks.GetTracksByGenresExcludingArtist(ctx, user.ID, genres, artistID, count)
		if err != nil {
			return nil, err
		}
	}

	var out []types.Child
	for _, t := range rankSimilar(own, fill, count*2) {
		if len(out) >= count {
			break
		}
		if t.ID == anchorID || !dedup.allowAndAdd(t, nil) {
			continue
		}
		out = append(out, t.ToAPI())
	}
	if out == nil {
		out = []types.Child{}
	}
	return out, nil
}

func removeID(tracks []*db.TrackModel, id string) []*db.TrackModel {
	out := make([]*db.TrackModel, 0, len(tracks))
	for _, t := range tracks {
		if t.ID != id {
			out = append(out, t)
		}
	}
	return out
}

type similarScored struct {
	t     *db.TrackModel
	score float64
}

func (s *Server) similarSongsForTrack(ctx context.Context, user *types.User, anchor *db.TrackModel, count int) ([]types.Child, error) {
	candLimit := count * 12
	if candLimit < 400 {
		candLimit = 400
	}
	if candLimit > 1000 {
		candLimit = 1000
	}

	pool, err := s.store.Tracks.GetSimilarTrackCandidates(ctx, user.ID, anchor, candLimit)
	if err != nil {
		return nil, err
	}
	seenIDs := make(map[string]struct{}, len(pool)+1)
	seenIDs[anchor.ID] = struct{}{}
	for _, t := range pool {
		seenIDs[t.ID] = struct{}{}
	}

	// If targeted signals returned fewer candidates than requested, top up with a bounded visible slice.
	if len(pool) < count {
		fallbackLimit := count * 4
		if fallbackLimit < 100 {
			fallbackLimit = 100
		}
		if extra, ferr := s.store.Tracks.GetVisibleTracksPage(ctx, user.ID, fallbackLimit, 0); ferr == nil {
			for _, t := range extra {
				if _, ok := seenIDs[t.ID]; !ok {
					seenIDs[t.ID] = struct{}{}
					pool = append(pool, t)
				}
			}
		}
	}

	boosts := make(map[string]float64)
	if s.listenBz != nil && anchor.MusicBrainzRecordingID != "" {
		if sims, serr := s.listenBz.SimilarRecordings(ctx, anchor.MusicBrainzRecordingID); serr != nil {
			s.log.Debug("getSimilarSongs: listenbrainz similar-recordings", "err", serr)
		} else if len(sims) > 0 {
			mbids := make([]string, 0, len(sims))
			lowerTitles := make([]string, 0, len(sims))
			for _, sim := range sims {
				if sim.RecordingMBID != "" {
					mbids = append(mbids, sim.RecordingMBID)
				}
				if sim.RecordingName != "" {
					lowerTitles = append(lowerTitles, strings.ToLower(strings.TrimSpace(sim.RecordingName)))
				}
			}
			// Pull any ListenBrainz-matched tracks not already in the targeted candidate pool.
			if len(mbids) > 0 {
				if matched, merr := s.store.Tracks.GetTracksByRecordingMBIDs(ctx, user.ID, mbids); merr == nil {
					for _, t := range matched {
						if _, ok := seenIDs[t.ID]; !ok {
							seenIDs[t.ID] = struct{}{}
							pool = append(pool, t)
						}
					}
				}
			}
			if len(lowerTitles) > 0 {
				if matched, merr := s.store.Tracks.GetTracksByLowerTitles(ctx, user.ID, lowerTitles, 200); merr == nil {
					for _, t := range matched {
						if _, ok := seenIDs[t.ID]; !ok {
							seenIDs[t.ID] = struct{}{}
							pool = append(pool, t)
						}
					}
				}
			}

			poolMBID := make(map[string]string, len(pool))
			poolKey := make(map[string]string, len(pool))
			for _, t := range pool {
				if t.MusicBrainzRecordingID != "" {
					poolMBID[t.MusicBrainzRecordingID] = t.ID
				}
				poolKey[normTitle(t.Artist)+"|"+normTitle(t.Title)] = t.ID
			}
			for _, sim := range sims {
				id := poolMBID[sim.RecordingMBID]
				if id == "" && sim.ArtistName != "" && sim.RecordingName != "" {
					id = poolKey[normTitle(sim.ArtistName)+"|"+normTitle(sim.RecordingName)]
				}
				if id != "" {
					if b := sim.Score; b > boosts[id] {
						boosts[id] = b
					}
				}
			}
		}
	}

	baseGenre := normTitle(anchor.Genre)
	baseArtists := artistSet(anchor)
	scored := make([]similarScored, 0, len(pool))
	for _, t := range pool {
		if t.ID == anchor.ID {
			continue
		}
		scored = append(scored, similarScored{t, trackSimilarityPrecomputed(anchor, baseGenre, baseArtists, t) + boosts[t.ID]})
	}

	dedup := newRecordingDedupTracker()
	var anchorVec []float32
	if s.store != nil && s.store.Sonic != nil {
		anchorVec = s.ensureSonicCache().TrackStdEmbedding(ctx, s.store.Sonic, user.ID, anchor.ID)
	}
	dedup.add(anchor, anchorVec)

	freshSeed := strconv.FormatInt(freshSeedInt64(), 10)

	// Prioritize top sonic neighbors (strictly scoped to user's visible libraries via CorpusCache)
	// and blend with ListenBrainz and metadata/genre fallbacks.
	if sonicCands, sonicOK := s.localSonicSimilar(ctx, user.ID, anchor.ID, count); sonicOK && len(sonicCands) > 0 {
		posSonic := make([]sonicCandidate, 0, len(sonicCands))
		for _, c := range sonicCands {
			if c.t == nil || c.t.ID == anchor.ID {
				continue
			}
			sim := 1.0 - c.distance
			if sim < 0.15 {
				continue
			}
			// Slightly favor tracks corroborated by ListenBrainz similarity as well.
			if b := boosts[c.t.ID]; b > 0 {
				adj := c.distance - 0.05
				if adj < 0 {
					adj = 0
				}
				c.distance = adj
			}
			posSonic = append(posSonic, c)
		}
		if len(posSonic) > 0 {
			sonicMix := selectDiverseSonicMixWithNovelty(posSonic, sonicArtistKey(anchor), count, newFreshRand(), s.recentRadioPenaltyMap(user.ID))
			mixedFallback := buildSimilarMix(scored, freshSeed, count*2)

			out := make([]types.Child, 0, count)
			servedIDs := make([]string, 0, count)
			appendTrack := func(t *db.TrackModel, vec []float32) {
				if t == nil || len(out) >= count {
					return
				}
				if !dedup.allowAndAdd(t, vec) {
					return
				}
				out = append(out, t.ToAPI())
				servedIDs = append(servedIDs, t.ID)
			}

			for _, c := range sonicMix {
				appendTrack(c.t, c.vec)
			}
			for _, t := range mixedFallback {
				appendTrack(t, nil)
			}
			if len(servedIDs) > 0 {
				s.recordRecentRadio(user.ID, servedIDs)
			}
			return out, nil
		}
	}

	mixed := buildSimilarMix(scored, freshSeed, count*2)
	out := make([]types.Child, 0, count)
	servedIDs := make([]string, 0, count)
	for _, t := range mixed {
		if len(out) >= count {
			break
		}
		if !dedup.allowAndAdd(t, nil) {
			continue
		}
		out = append(out, t.ToAPI())
		servedIDs = append(servedIDs, t.ID)
	}
	if len(servedIDs) > 0 {
		s.recordRecentRadio(user.ID, servedIDs)
	}
	return out, nil
}

func trackSimilarityPrecomputed(base *db.TrackModel, baseGenre string, baseSet map[string]bool, cand *db.TrackModel) float64 {
	var score float64

	if baseGenre != "" && baseGenre == normTitle(cand.Genre) {
		score += 20
	} else if len(base.GenresJSON) > 0 && len(cand.GenresJSON) > 0 {
	outer:
		for _, g1 := range base.GenresJSON {
			for _, g2 := range cand.GenresJSON {
				if normTitle(g1.Name) != "" && normTitle(g1.Name) == normTitle(g2.Name) {
					score += 15
					break outer
				}
			}
		}
	}

	candSet := artistSet(cand)
	common := 0
	for id := range baseSet {
		if candSet[id] {
			common++
		}
	}
	if common > 0 {
		score += 4
		if common == len(baseSet) {
			score += 2
		}
	}

	if base.AlbumID.Valid && cand.AlbumID.Valid && base.AlbumID.String == cand.AlbumID.String {
		score += 2
	}

	if base.BPM > 0 && cand.BPM > 0 {
		switch d := absInt(base.BPM - cand.BPM); {
		case d <= 5:
			score += 12
		case d <= 10:
			score += 8
		case d <= 20:
			score += 4
		}
	}
	if base.Year > 0 && cand.Year > 0 {
		switch d := absInt(base.Year - cand.Year); {
		case d <= 3:
			score += 8
		case d <= 7:
			score += 5
		case d <= 15:
			score += 2
		}
	}
	if base.StarredAt.Valid && cand.StarredAt.Valid {
		score += 25
	}
	if base.UserRating != 0 && cand.UserRating != 0 {
		switch d := absInt(base.UserRating - cand.UserRating); {
		case d == 0:
			score += 20
		case d <= 1:
			score += 15
		case d <= 2:
			score += 8
		}
	}
	if base.PlayCount > 0 && cand.PlayCount > 0 {
		d := absInt(int(base.PlayCount) - int(cand.PlayCount))
		if b := 20 - float64(d)/5; b > 0 {
			score += b
		}
	}
	return score
}

func absInt(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

func artistSet(t *db.TrackModel) map[string]bool {
	set := make(map[string]bool)
	if t.ArtistID.Valid {
		set[t.ArtistID.String] = true
	}
	if len(t.ArtistsJSON) > 0 {
		for _, a := range t.ArtistsJSON {
			if a.ID != "" {
				set[a.ID] = true
			} else if a.Name != "" {
				set["n:"+normTitle(a.Name)] = true
			}
		}
	}
	return set
}

func buildSimilarMix(scored []similarScored, seed string, count int) []*db.TrackModel {
	if len(scored) == 0 || count <= 0 {
		return nil
	}
	maxScore := 0.0
	for _, it := range scored {
		if it.score > maxScore {
			maxScore = it.score
		}
	}
	var tiers [4][]*db.TrackModel
	for _, it := range scored {
		switch {
		case it.score == 0:
			tiers[3] = append(tiers[3], it.t)
		case maxScore > 0 && it.score >= maxScore*0.6:
			tiers[0] = append(tiers[0], it.t)
		case maxScore > 0 && it.score >= maxScore*0.25:
			tiers[1] = append(tiers[1], it.t)
		default:
			tiers[2] = append(tiers[2], it.t)
		}
	}
	rng := rand.New(rand.NewSource(int64(fnvHash64(seed))))
	for i := range tiers {
		rng.Shuffle(len(tiers[i]), func(a, b int) {
			tiers[i][a], tiers[i][b] = tiers[i][b], tiers[i][a]
		})
	}
	var ordered []*db.TrackModel
	for i := range tiers {
		ordered = append(ordered, interleaveArtists(tiers[i])...)
	}

	const minArtistGap = 3
	result := make([]*db.TrackModel, 0, count)
	pending := ordered
	for len(result) < count && len(pending) > 0 {
		placed := false
		for i, t := range pending {
			if !artistTooClose(t, result, minArtistGap) {
				result = append(result, t)
				pending = append(pending[:i], pending[i+1:]...)
				placed = true
				break
			}
		}
		if !placed {
			result = append(result, pending[0])
			pending = pending[1:]
		}
	}
	return result
}

func interleaveArtists(tracks []*db.TrackModel) []*db.TrackModel {
	idx := make(map[string]int)
	var queues [][]*db.TrackModel
	for _, t := range tracks {
		key := ""
		if t.ArtistID.Valid {
			key = t.ArtistID.String
		} else {
			key = "n:" + normTitle(t.Artist)
		}
		i, ok := idx[key]
		if !ok {
			i = len(queues)
			idx[key] = i
			queues = append(queues, nil)
		}
		queues[i] = append(queues[i], t)
	}
	out := make([]*db.TrackModel, 0, len(tracks))
	round := 0
	for len(out) < len(tracks) {
		added := false
		for q := 0; q < len(queues); q++ {
			i := (q + round) % len(queues)
			if len(queues[i]) > 0 {
				out = append(out, queues[i][0])
				queues[i] = queues[i][1:]
				added = true
			}
		}
		if !added {
			break
		}
		round++
	}
	return out
}

func artistTooClose(t *db.TrackModel, placed []*db.TrackModel, minArtistGap int) bool {
	set := artistSet(t)
	back := minArtistGap
	if back > len(placed) {
		back = len(placed)
	}
	for b := 1; b <= back; b++ {
		other := artistSet(placed[len(placed)-b])
		for k := range set {
			if other[k] {
				return true
			}
		}
	}
	return false
}

func fnvHash64(s string) uint64 {
	h := fnv.New64a()
	_, _ = h.Write([]byte(s))
	return h.Sum64()
}

func (s *Server) resolveArtistForInfo(ctx context.Context, user *types.User, id string) *db.ArtistModel {
	if a, err := s.store.Artists.GetArtist(ctx, user.ID, id); err == nil && a != nil {
		return a
	}
	if a, err := s.store.Artists.GetArtistByName(ctx, user.ID, id); err == nil && a != nil {
		return a
	}
	if al, err := s.store.Albums.GetAlbum(ctx, user.ID, id); err == nil && al != nil && al.AlbumArtistID.Valid {
		if a, err := s.store.Artists.GetArtist(ctx, user.ID, al.AlbumArtistID.String); err == nil && a != nil {
			return a
		}
	}
	if t, err := s.store.Tracks.GetTrack(ctx, user.ID, id); err == nil && t != nil && t.ArtistID.Valid {
		if a, err := s.store.Artists.GetArtist(ctx, user.ID, t.ArtistID.String); err == nil && a != nil {
			return a
		}
	}
	return nil
}

func (s *Server) publicCoverURLBase(r *http.Request) string {
	return s.requestPublicBase(r)
}

func formatPublicCoverURL(base, coverID, tok string, size int) string {
	u := base + "/rest/publicCover.view?id=" + url.QueryEscape(coverID) + "&token=" + url.QueryEscape(tok)
	if size > 0 {
		u += "&size=" + strconv.Itoa(size)
	}
	return u
}

func (s *Server) publicCoverURL(ctx context.Context, r *http.Request, userID, coverID string, size int) string {
	tok, err := s.store.Interactions.GetOrCreateCoverShare(ctx, coverID, userID)
	if err != nil || tok == "" {
		return ""
	}
	return formatPublicCoverURL(s.publicCoverURLBase(r), coverID, tok, size)
}

func isAbsoluteHTTPURL(raw string) bool {
	trimmed := strings.TrimSpace(raw)
	if len(trimmed) < 8 {
		return false
	}
	lower := strings.ToLower(trimmed)
	return strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://")
}

// artistImageURL resolves a stored artist image reference (external http(s) URL,
// server-relative /rest/... path, or local art file path) into a full absolute URL.
func (s *Server) artistImageURL(ctx context.Context, r *http.Request, userID, artistID, raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if isAbsoluteHTTPURL(raw) {
		return raw
	}
	if strings.HasPrefix(raw, "/rest/") {
		return s.requestPublicBase(r) + raw
	}
	if artistID == "" {
		return ""
	}
	return s.publicCoverURL(ctx, r, userID, "ar-"+artistID, 0)
}

// resolveArtistImageURLForRequest ensures an already-populated ArtistImageURL
// (such as one read from the metadata cache) is a full absolute URL using the
// current request's public base if it points to this server's /rest/ endpoints,
// while preserving external http(s):// URLs intact.
func (s *Server) resolveArtistImageURLForRequest(r *http.Request, raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if strings.HasPrefix(raw, "/rest/") {
		return s.requestPublicBase(r) + raw
	}
	if isAbsoluteHTTPURL(raw) {
		if u, err := url.Parse(raw); err == nil && u.Path == "/rest/publicCover.view" {
			return s.requestPublicBase(r) + u.RequestURI()
		}
		return raw
	}
	return ""
}

func (s *Server) artistToAPI(ctx context.Context, r *http.Request, userID string, m *db.ArtistModel) types.ArtistID3 {
	api := m.ToAPI()
	api.ArtistImageURL = s.artistImageURL(ctx, r, userID, m.ID, m.LargeImageURL)
	return api
}

func parseSimilarParams(q url.Values) (int, bool) {
	count := 0
	if v := q.Get("count"); v != "" {
		if c, err := strconv.Atoi(v); err == nil && c > 0 {
			count = c
		}
	}
	includeNotPresent := false
	if v := q.Get("includeNotPresent"); v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			includeNotPresent = b
		}
	}
	return count, includeNotPresent
}

func (s *Server) fillSimilarArtists(ctx context.Context, r *http.Request, user *types.User, a *db.ArtistModel, count int, includeNotPresent bool) []types.ArtistID3 {
	out := make([]types.ArtistID3, 0, len(a.SimilarArtists))
	seenIDs := make(map[string]struct{})
	seenNames := make(map[string]struct{})
	seenIDs[a.ID] = struct{}{}
	if norm := strings.ToLower(strings.TrimSpace(a.Name)); norm != "" {
		seenNames[norm] = struct{}{}
	}

	// Prioritize artist-level sonic centroid similarity when embeddings are available.
	if sonicArtists, ok := s.sonicSimilarArtists(ctx, user.ID, a.ID, count); ok {
		for _, sa := range sonicArtists {
			if sa == nil {
				continue
			}
			if _, exists := seenIDs[sa.ID]; exists {
				continue
			}
			seenIDs[sa.ID] = struct{}{}
			if norm := strings.ToLower(strings.TrimSpace(sa.Name)); norm != "" {
				seenNames[norm] = struct{}{}
			}
			out = append(out, s.artistToAPI(ctx, r, user.ID, sa))
			if count > 0 && len(out) >= count {
				return out
			}
		}
	}

	for _, n := range a.SimilarArtists {
		norm := strings.ToLower(strings.TrimSpace(n))
		if norm != "" {
			if _, exists := seenNames[norm]; exists {
				continue
			}
		}
		if sa, err := s.store.Artists.GetArtistByName(ctx, user.ID, n); err == nil && sa != nil {
			if _, exists := seenIDs[sa.ID]; exists {
				continue
			}
			seenIDs[sa.ID] = struct{}{}
			if norm != "" {
				seenNames[norm] = struct{}{}
			}
			out = append(out, s.artistToAPI(ctx, r, user.ID, sa))
		} else if includeNotPresent {
			if norm != "" {
				seenNames[norm] = struct{}{}
			}
			out = append(out, types.ArtistID3{Name: n})
		}
		if count > 0 && len(out) >= count {
			break
		}
	}
	return out
}

func (s *Server) getArtistInfoHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)
	id := strings.TrimPrefix(r.Form.Get("id"), "ar-")
	if id == "" {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		return
	}
	a := s.resolveArtistForInfo(ctx, user, id)
	if a == nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
		return
	}
	info := &types.ArtistInfo{}
	if a.Biography != "" {
		info.Biography = a.Biography
	}
	info.MusicBrainzID = a.MusicBrainzArtistID
	if a.LargeImageURL != "" {
		info.LargeImageURL = s.artistImageURL(ctx, r, user.ID, a.ID, a.LargeImageURL)
	}
	count, includeNotPresent := parseSimilarParams(r.Form)
	if simID3 := s.fillSimilarArtists(ctx, r, user, a, count, includeNotPresent); len(simID3) > 0 {
		sim := make([]types.Artist, len(simID3))
		for i, sa := range simID3 {
			sim[i] = types.Artist{
				ID:             sa.ID,
				Name:           sa.Name,
				ArtistImageURL: sa.ArtistImageURL,
				Starred:        sa.Starred,
				UserRating:     sa.UserRating,
			}
		}
		info.SimilarArtist = sim
	}
	s.artistInfo.Enqueue(ctx, a.ID)
	resp := subsonic.NewResponse(nil)
	resp.ArtistInfo = info
	s.respond(w, r, resp)
}

func (s *Server) getArtistInfo2Handler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)
	id := strings.TrimPrefix(r.Form.Get("id"), "ar-")
	if id == "" {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		return
	}
	a := s.resolveArtistForInfo(ctx, user, id)
	if a == nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
		return
	}
	info := &types.ArtistInfo2{}
	if a.Biography != "" {
		info.Biography = a.Biography
	}
	info.MusicBrainzID = a.MusicBrainzArtistID
	if a.LargeImageURL != "" {
		info.LargeImageURL = s.artistImageURL(ctx, r, user.ID, a.ID, a.LargeImageURL)
	}
	count, includeNotPresent := parseSimilarParams(r.Form)
	info.SimilarArtist = s.fillSimilarArtists(ctx, r, user, a, count, includeNotPresent)
	s.artistInfo.Enqueue(ctx, a.ID)
	resp := subsonic.NewResponse(nil)
	resp.ArtistInfo2 = info
	s.respond(w, r, resp)
}

func (s *Server) getAlbumInfoHandler(w http.ResponseWriter, r *http.Request) {
	s.respondAlbumInfo(w, r)
}

func (s *Server) getAlbumInfo2Handler(w http.ResponseWriter, r *http.Request) {
	s.respondAlbumInfo(w, r)
}

func (s *Server) respondAlbumInfo(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)
	id := strings.TrimPrefix(r.Form.Get("id"), "al-")
	if id == "" {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		return
	}
	if localSessionID, remoteTrackID, ok := parseFederatedTrackID(id); ok {
		if s.federatedSessions == nil || s.sharedSessions == nil || !s.sharedSessions.IsUserInSession(localSessionID, user.Username) {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrForbidden))
			return
		}
		child, ferr := s.federatedSessions.ResolveTrack(ctx, localSessionID, remoteTrackID)
		if ferr != nil || child == nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
			return
		}
		info := &types.AlbumInfo{}
		if strings.TrimSpace(child.CoverArt) != "" {
			coverID := formatFederatedTrackID(localSessionID, remoteTrackID)
			if tok, tokErr := s.store.Interactions.GetOrCreateCoverShare(ctx, coverID, user.ID); tokErr == nil && tok != "" {
				base := s.publicCoverURLBase(r)
				info.SmallImageURL = formatPublicCoverURL(base, coverID, tok, 120)
				info.MediumImageURL = formatPublicCoverURL(base, coverID, tok, 220)
				info.LargeImageURL = formatPublicCoverURL(base, coverID, tok, 384)
			}
		}
		resp := subsonic.NewResponse(nil)
		resp.AlbumInfo = info
		s.respond(w, r, resp)
		return
	}
	a, err := s.store.Albums.GetAlbum(ctx, user.ID, id)
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	if a == nil {
		if t, terr := s.store.Tracks.GetTrack(ctx, user.ID, id); terr == nil && t != nil && t.AlbumID.Valid {
			a, err = s.store.Albums.GetAlbum(ctx, user.ID, t.AlbumID.String)
			if err != nil {
				s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
				return
			}
		}
	}
	if a == nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
		return
	}
	info := &types.AlbumInfo{}
	if a.Description != "" {
		info.Notes = a.Description
	}
	info.MusicBrainzID = a.MusicBrainzAlbumID
	if a.EmbedArtPath != "" || a.SmallImageURL != "" || a.MediumImageURL != "" || a.LargeImageURL != "" {
		coverID := "al-" + a.ID
		if tok, tokErr := s.store.Interactions.GetOrCreateCoverShare(ctx, coverID, user.ID); tokErr == nil && tok != "" {
			base := s.publicCoverURLBase(r)
			info.SmallImageURL = formatPublicCoverURL(base, coverID, tok, 120)
			info.MediumImageURL = formatPublicCoverURL(base, coverID, tok, 220)
			info.LargeImageURL = formatPublicCoverURL(base, coverID, tok, 384)
		}
	}
	s.albumInfo.Enqueue(ctx, a.ID)
	resp := subsonic.NewResponse(nil)
	resp.AlbumInfo = info
	s.respond(w, r, resp)
}

func (s *Server) getVideosHandler(w http.ResponseWriter, r *http.Request) {
	resp := subsonic.NewResponse(nil)
	resp.Videos = &types.Videos{Video: []types.Child{}}
	s.respond(w, r, resp)
}

func (s *Server) getVideoInfoHandler(w http.ResponseWriter, r *http.Request) {
	s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
}
