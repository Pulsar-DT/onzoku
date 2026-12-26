package server

import (
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/pulsar-dt/onzoku/internal/db"
	"github.com/pulsar-dt/onzoku/internal/subsonic"
	"github.com/pulsar-dt/onzoku/internal/types"
)

const maxListSize = 500

func validateAlbumListType(listType, fromYear, toYear, genre string) error {
	t := strings.ToLower(strings.TrimSpace(listType))
	if t == "" {
		return errors.New("missing type")
	}
	if _, ok := albumListTypes[t]; !ok {
		return errors.New("unknown type " + listType)
	}
	switch t {
	case "byyear":
		if fromYear == "" || toYear == "" {
			return errors.New("byyear requires fromYear and toYear")
		}
	case "bygenre":
		if genre == "" {
			return errors.New("bygenre requires genre")
		}
	}
	return nil
}

var albumListTypes = map[string]bool{
	"random":               true,
	"newest":               true,
	"highest":              true,
	"frequent":             true,
	"recent":               true,
	"alphabeticalbyname":   true,
	"alphabeticalbyartist": true,
	"starred":              true,
	"byyear":               true,
	"bygenre":              true,
}

func (s *Server) getAlbumListHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)
	q := r.Form

	listType := q.Get("type")
	size, _ := strconv.Atoi(q.Get("size"))
	if size <= 0 {
		size = 10
	} else if size > maxListSize {
		size = maxListSize
	}
	offset, _ := strconv.Atoi(q.Get("offset"))
	if offset < 0 {
		offset = 0
	}
	fromYear, _ := strconv.Atoi(q.Get("fromYear"))
	toYear, _ := strconv.Atoi(q.Get("toYear"))
	genre := q.Get("genre")
	libID, _ := strconv.Atoi(q.Get("musicFolderId"))

	if err := validateAlbumListType(listType, q.Get("fromYear"), q.Get("toYear"), genre); err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		return
	}

	if libID > 0 && !hasLibraryAccess(user, libID) {
		resp := subsonic.NewResponse(nil)
		resp.AlbumList = &types.AlbumList{}
		s.respond(w, r, resp)
		return
	}

	models, err := s.store.Albums.GetAlbumList(ctx, user.ID, listType, size, offset, fromYear, toYear, genre, libID)
	if err != nil {
		if errors.Is(err, db.ErrInvalidListType) {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		} else {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		}
		return
	}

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
	} else if size > maxListSize {
		size = maxListSize
	}
	offset, _ := strconv.Atoi(q.Get("offset"))
	if offset < 0 {
		offset = 0
	}
	fromYear, _ := strconv.Atoi(q.Get("fromYear"))
	toYear, _ := strconv.Atoi(q.Get("toYear"))
	genre := q.Get("genre")
	libID, _ := strconv.Atoi(q.Get("musicFolderId"))

	if err := validateAlbumListType(listType, q.Get("fromYear"), q.Get("toYear"), genre); err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		return
	}

	if libID > 0 && !hasLibraryAccess(user, libID) {
		resp := subsonic.NewResponse(nil)
		resp.AlbumList2 = &types.AlbumList2{Album: make([]types.AlbumID3, 0)}
		s.respond(w, r, resp)
		return
	}

	models, err := s.store.Albums.GetAlbumList(ctx, user.ID, listType, size, offset, fromYear, toYear, genre, libID)
	if err != nil {
		if errors.Is(err, db.ErrInvalidListType) {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		} else {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		}
		return
	}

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
	} else if size > maxListSize {
		size = maxListSize
	}
	fromYear, _ := strconv.Atoi(q.Get("fromYear"))
	toYear, _ := strconv.Atoi(q.Get("toYear"))
	genre := q.Get("genre")
	libID, _ := strconv.Atoi(q.Get("musicFolderId"))

	var models []*db.TrackModel
	if libID == 0 || hasLibraryAccess(user, libID) {
		var err error
		models, err = s.store.Tracks.GetRandomSongs(ctx, user.ID, size, genre, fromYear, toYear, libID)
		if err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
	}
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
	} else if count > maxListSize {
		count = maxListSize
	}
	offset, _ := strconv.Atoi(q.Get("offset"))
	if offset < 0 {
		offset = 0
	}
	libID, _ := strconv.Atoi(q.Get("musicFolderId"))

	if genre == "" {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		return
	}

	var models []*db.TrackModel
	if libID == 0 || hasLibraryAccess(user, libID) {
		var err error
		models, err = s.store.Tracks.GetSongsByGenreInLibrary(ctx, user.ID, genre, count, offset, libID)
		if err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
	}
	songs := make([]types.Child, len(models))
	for i, m := range models {
		songs[i] = m.ToAPI()
	}

	resp := subsonic.NewResponse(nil)
	resp.SongsByGenre = &types.Songs{Song: songs}
	s.respond(w, r, resp)
}

func (s *Server) getNowPlayingHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)
	allQueues := s.queue.GetAll()
	sessions := s.playback.Snapshot()
	now := time.Now()
	var entries []types.NowPlayingEntry
	seen := make(map[string]bool)

	for uid, q := range allQueues {
		if len(q.Entry) == 0 || q.Current == "" {
			continue
		}

		minutesAgo := 0
		if changed, err := time.Parse(time.RFC3339, q.Changed); err == nil {
			if d := now.Sub(changed); d > 0 {
				minutesAgo = int(d.Minutes())
			}
		}

		playerID := stablePlayerID(uid)

		for _, entry := range q.Entry {
			if entry.ID == q.Current {
				if t, err := s.store.Tracks.GetTrack(ctx, user.ID, entry.ID); err != nil || t == nil {
					break
				}
				seen[playbackKey(uid, entry.ID)] = true
				e := types.NowPlayingEntry{
					Child:      entry,
					Username:   q.Username,
					MinutesAgo: minutesAgo,
					PlayerID:   playerID,
				}
				if sess, ok := sessions[playbackKey(uid, entry.ID)]; ok {
					pos := sess.positionAt(now)
					e.State = sess.state
					e.PositionMs = &pos
					e.PlaybackRate = sess.rate
				}
				entries = append(entries, e)
				break
			}
		}
	}

	if len(sessions) > 0 {
		keys := make([]string, 0, len(sessions))
		for k := range sessions {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		usernames := make(map[string]string)
		for _, k := range keys {
			if seen[k] {
				continue
			}
			sess := sessions[k]
			if sess == nil || sess.state == playbackStateStopped {
				continue
			}
			if sess.mediaType != "" && sess.mediaType != "song" {
				continue
			}
			t, err := s.store.Tracks.GetTrack(ctx, user.ID, sess.mediaID)
			if err != nil || t == nil {
				continue
			}
			uname, ok := usernames[sess.userID]
			if !ok {
				if u, uerr := s.store.Users.GetUser(ctx, sess.userID); uerr == nil && u != nil {
					uname = u.UserName
				} else {
					uname = sess.userID
				}
				usernames[sess.userID] = uname
			}
			minutesAgo := 0
			if !sess.lastAt.IsZero() {
				if d := now.Sub(sess.lastAt); d > 0 {
					minutesAgo = int(d.Minutes())
				}
			}
			pos := sess.positionAt(now)
			entries = append(entries, types.NowPlayingEntry{
				Child:        t.ToAPI(),
				Username:     uname,
				MinutesAgo:   minutesAgo,
				PlayerID:     stablePlayerID(sess.userID),
				State:        sess.state,
				PositionMs:   &pos,
				PlaybackRate: sess.rate,
			})
		}
	}

	resp := subsonic.NewResponse(nil)
	resp.NowPlaying = &types.NowPlaying{Entry: entries}
	s.respond(w, r, resp)
}

func stablePlayerID(userID string) int {
	const offset32 = 2166136261
	const prime32 = 16777619
	var h uint32 = offset32
	for i := 0; i < len(userID); i++ {
		h ^= uint32(userID[i])
		h *= prime32
	}
	return int(h % 1_000_000_000)
}

func (s *Server) getStarredHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)
	libID, _ := strconv.Atoi(r.Form.Get("musicFolderId"))

	if libID > 0 && !hasLibraryAccess(user, libID) {
		resp := subsonic.NewResponse(nil)
		resp.Starred = &types.Starred{
			Artist: make([]types.Artist, 0),
			Album:  make([]types.Child, 0),
			Song:   make([]types.Child, 0),
		}
		s.respond(w, r, resp)
		return
	}

	tIDs, _ := s.store.Interactions.GetStarredTrackIDs(ctx, user.ID)
	songs, _ := s.hydrateTracksByIDsInLibrary(ctx, user.ID, tIDs, libID)
	if songs == nil {
		songs = make([]types.Child, 0)
	}

	alIDs, _ := s.store.Interactions.GetStarredAlbumIDs(ctx, user.ID)
	albumModels, _ := s.store.Albums.GetAlbumsByIDs(ctx, user.ID, alIDs)
	albums := make([]types.Child, 0, len(alIDs))
	for _, id := range alIDs {
		m := albumModels[id]
		if m == nil {
			continue
		}
		if libID > 0 && m.LibraryID != libID {
			continue
		}
		api := m.ToAPI()
		albums = append(albums, types.Child{
			ID: api.ID, IsDir: true, Title: api.Name, Artist: api.Artist,
			Year: api.Year, Genre: api.Genre, CoverArt: api.CoverArt,
		})
	}

	aIDs, _ := s.store.Interactions.GetStarredArtistIDs(ctx, user.ID)
	artistModels, _ := s.store.Artists.GetArtistsByIDsInLibrary(ctx, user.ID, aIDs, libID)
	artists := make([]types.Artist, 0, len(aIDs))
	for _, id := range aIDs {
		if m := artistModels[id]; m != nil {
			ar := types.Artist{
				ID:   m.ID,
				Name: m.Name,
			}
			if m.LargeImageURL != "" {
				ar.CoverArt = "ar-" + m.ID
				ar.ArtistImageURL = s.artistImageURL(ctx, r, user.ID, m.ID, m.LargeImageURL)
			}
			artists = append(artists, ar)
		}
	}

	resp := subsonic.NewResponse(nil)
	resp.Starred = &types.Starred{Artist: artists, Album: albums, Song: songs}
	s.respond(w, r, resp)
}

func (s *Server) getStarred2Handler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)
	libID, _ := strconv.Atoi(r.Form.Get("musicFolderId"))

	if libID > 0 && !hasLibraryAccess(user, libID) {
		resp := subsonic.NewResponse(nil)
		resp.Starred2 = &types.Starred2{
			Artist: make([]types.ArtistID3, 0),
			Album:  make([]types.AlbumID3, 0),
			Song:   make([]types.Child, 0),
		}
		s.respond(w, r, resp)
		return
	}

	tIDs, _ := s.store.Interactions.GetStarredTrackIDs(ctx, user.ID)
	songs, _ := s.hydrateTracksByIDsInLibrary(ctx, user.ID, tIDs, libID)
	if songs == nil {
		songs = make([]types.Child, 0)
	}

	alIDs, _ := s.store.Interactions.GetStarredAlbumIDs(ctx, user.ID)
	libGen := s.libAccessGen()
	cachedAlbums := make(map[string]*types.AlbumID3WithSongs, len(alIDs))
	missingAlbums := make([]string, 0, len(alIDs))
	for _, id := range alIDs {
		if libID == 0 {
			cacheKey := fmt.Sprintf("album:%s:%d:%s", user.ID, libGen, id)
			if val, ok := s.cache.Metadata.Get(cacheKey); ok {
				if data, ok := val.(*types.AlbumID3WithSongs); ok {
					cachedAlbums[id] = data
					continue
				}
			}
		}
		missingAlbums = append(missingAlbums, id)
	}
	albumModels, _ := s.store.Albums.GetAlbumsByIDs(ctx, user.ID, missingAlbums)
	albums := make([]types.AlbumID3, 0, len(alIDs))
	for _, id := range alIDs {
		if data, ok := cachedAlbums[id]; ok {
			albums = append(albums, data.AlbumID3)
			continue
		}
		if m := albumModels[id]; m != nil {
			if libID > 0 && m.LibraryID != libID {
				continue
			}
			albums = append(albums, m.ToAPI())
		}
	}

	aIDs, _ := s.store.Interactions.GetStarredArtistIDs(ctx, user.ID)
	artistModels, _ := s.store.Artists.GetArtistsByIDsInLibrary(ctx, user.ID, aIDs, libID)
	artists := make([]types.ArtistID3, 0, len(aIDs))
	for _, id := range aIDs {
		if m := artistModels[id]; m != nil {
			artists = append(artists, s.artistToAPI(ctx, r, user.ID, m))
		}
	}

	resp := subsonic.NewResponse(nil)
	resp.Starred2 = &types.Starred2{Artist: artists, Song: songs, Album: albums}
	s.respond(w, r, resp)
}
