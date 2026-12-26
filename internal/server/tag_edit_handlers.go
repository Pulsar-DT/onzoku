package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"go.senan.xyz/taglib"

	"github.com/pulsar-dt/onzoku/internal/db"
	"github.com/pulsar-dt/onzoku/internal/scanner"
	"github.com/pulsar-dt/onzoku/internal/subsonic"
	"github.com/pulsar-dt/onzoku/internal/tagger"
	"github.com/pulsar-dt/onzoku/internal/types"
)

type songTagsResponse struct {
	ID             string   `json:"id"`
	Path           string   `json:"path"`
	Title          string   `json:"title"`
	Artist         string   `json:"artist"`
	Artists        []string `json:"artists"`
	Album          string   `json:"album"`
	AlbumArtist    string   `json:"albumArtist"`
	AlbumArtists   []string `json:"albumArtists"`
	Genre          string   `json:"genre"`
	Year           int      `json:"year"`
	Track          int      `json:"track"`
	TrackTotal     int      `json:"trackTotal"`
	Disc           int      `json:"disc"`
	DiscTotal      int      `json:"discTotal"`
	Comment        string   `json:"comment"`
	Label          string   `json:"label"`
	ExplicitStatus string   `json:"explicitStatus"`
	MBRecordingID  string   `json:"mbRecordingId"`
	MBReleaseID    string   `json:"mbReleaseId"`
}

type songTagUpdateRequest struct {
	ID             string   `json:"id"`
	Title          *string  `json:"title"`
	Artist         *string  `json:"artist"`
	Artists        []string `json:"artists"`
	Album          *string  `json:"album"`
	AlbumArtist    *string  `json:"albumArtist"`
	AlbumArtists   []string `json:"albumArtists"`
	Genre          *string  `json:"genre"`
	Year           *int     `json:"year"`
	Track          *int     `json:"track"`
	TrackTotal     *int     `json:"trackTotal"`
	Disc           *int     `json:"disc"`
	DiscTotal      *int     `json:"discTotal"`
	Comment        *string  `json:"comment"`
	Label          *string  `json:"label"`
	ExplicitStatus *string  `json:"explicitStatus"`
}

type albumTagsTrackSummary struct {
	ID             string `json:"id"`
	Title          string `json:"title"`
	Artist         string `json:"artist"`
	Track          int    `json:"track"`
	Disc           int    `json:"disc"`
	ExplicitStatus string `json:"explicitStatus"`
}

type albumTagsResponse struct {
	ID             string                  `json:"id"`
	Name           string                  `json:"name"`
	AlbumArtist    string                  `json:"albumArtist"`
	AlbumArtists   []string                `json:"albumArtists"`
	Genre          string                  `json:"genre"`
	Year           int                     `json:"year"`
	Label          string                  `json:"label"`
	ExplicitStatus string                  `json:"explicitStatus"`
	DiscTotal      int                     `json:"discTotal"`
	TrackCount     int                     `json:"trackCount"`
	Tracks         []albumTagsTrackSummary `json:"tracks"`
}

type albumTagUpdateRequest struct {
	ID             string  `json:"id"`
	Album          *string `json:"album"`
	AlbumArtist    *string `json:"albumArtist"`
	Artist         *string `json:"artist"`
	Genre          *string `json:"genre"`
	Year           *int    `json:"year"`
	Label          *string `json:"label"`
	ExplicitStatus *string `json:"explicitStatus"`
	DiscTotal      *int    `json:"discTotal"`
}

type artistTagsAlbumSummary struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Year      int    `json:"year"`
	SongCount int    `json:"songCount"`
}

type artistTagsResponse struct {
	ID         string                   `json:"id"`
	Name       string                   `json:"name"`
	AlbumCount int                      `json:"albumCount"`
	SongCount  int                      `json:"songCount"`
	Albums     []artistTagsAlbumSummary `json:"albums"`
}

type artistTagRenameRequest struct {
	ID                 string `json:"id"`
	NewName            string `json:"newName"`
	UpdateTrackArtists *bool  `json:"updateTrackArtists"`
	UpdateAlbumArtists *bool  `json:"updateAlbumArtists"`
}

type taggerEnqueueLibraryRequest struct {
	SongIDs  []string `json:"songIds"`
	AlbumID  string   `json:"albumId"`
	ArtistID string   `json:"artistId"`
}

// onzokuTagsSongHandler handles GET and POST /rest/onzoku/tags/song.
func (s *Server) onzokuTagsSongHandler(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		s.getSongTagsHandler(w, r)
	case http.MethodPost:
		s.updateSongTagsHandler(w, r)
	default:
		writeTaggerError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// onzokuTagsAlbumHandler handles GET and POST /rest/onzoku/tags/album.
func (s *Server) onzokuTagsAlbumHandler(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		s.getAlbumTagsHandler(w, r)
	case http.MethodPost:
		s.updateAlbumTagsHandler(w, r)
	default:
		writeTaggerError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// onzokuTagsArtistHandler handles GET and POST /rest/onzoku/tags/artist.
func (s *Server) onzokuTagsArtistHandler(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		s.getArtistTagsHandler(w, r)
	case http.MethodPost:
		s.renameArtistTagsHandler(w, r)
	default:
		writeTaggerError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (s *Server) loadLibrariesMap(ctx context.Context) ([]*db.LibraryModel, map[int]*db.LibraryModel, error) {
	libs, err := s.store.Core.GetAllLibraries(ctx)
	if err != nil {
		return nil, nil, err
	}
	byID := make(map[int]*db.LibraryModel, len(libs))
	for _, lib := range libs {
		if lib != nil {
			byID[lib.ID] = lib
		}
	}
	return libs, byID, nil
}

func checkTrackLibraryAccess(user *types.User, track *db.TrackModel, libs []*db.LibraryModel, libByID map[int]*db.LibraryModel) bool {
	if track == nil {
		return true
	}
	if track.LibraryID.Valid {
		return canAccessLibrary(user, int(track.LibraryID.Int64))
	}
	if lib := findContainingLibrary(libs, track.Path); lib != nil {
		return canAccessLibrary(user, lib.ID)
	}
	return false
}

func resolveTrackInLibraries(track *db.TrackModel, libs []*db.LibraryModel, libByID map[int]*db.LibraryModel) (*db.LibraryModel, string, error) {
	if track == nil || strings.TrimSpace(track.Path) == "" {
		return nil, "", errors.New("track has no file path")
	}
	var lib *db.LibraryModel
	if track.LibraryID.Valid {
		lib = libByID[int(track.LibraryID.Int64)]
	}
	if lib == nil {
		lib = findContainingLibrary(libs, track.Path)
	}
	if lib == nil {
		return nil, "", errors.New("track path is outside configured libraries")
	}
	resolved, err := resolvePathWithinLibrary(lib.Path, track.Path)
	if err != nil {
		return nil, "", err
	}
	info, err := os.Stat(resolved)
	if err != nil || info.IsDir() {
		return nil, "", fmt.Errorf("audio file %q is not accessible on disk", filepath.Base(resolved))
	}
	return lib, resolved, nil
}

func (s *Server) getSongTagsHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)
	if user == nil {
		writeTaggerError(w, http.StatusUnauthorized, "unauthorized")
		return
	}

	id := queryOrFormParam(r, "id")
	if id == "" {
		writeTaggerError(w, http.StatusBadRequest, "id is required")
		return
	}

	track, err := s.store.Tracks.GetTrack(ctx, user.ID, id)
	if err != nil {
		writeTaggerError(w, http.StatusInternalServerError, "failed to load track")
		return
	}
	if track == nil {
		writeTaggerError(w, http.StatusNotFound, "song not found")
		return
	}

	libs, libByID, err := s.loadLibrariesMap(ctx)
	if err != nil {
		writeTaggerError(w, http.StatusInternalServerError, "failed to load libraries")
		return
	}
	lib, resolved, err := resolveTrackInLibraries(track, libs, libByID)
	if err != nil {
		writeTaggerError(w, http.StatusForbidden, err.Error())
		return
	}
	if !canAccessLibrary(user, lib.ID) {
		writeTaggerError(w, http.StatusForbidden, "access to library is not permitted")
		return
	}

	song := readSongTagsWithFallback(track, resolved)
	writeTaggerJSON(w, http.StatusOK, map[string]any{
		"song": song,
	})
}

func (s *Server) updateSongTagsHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)
	if user == nil {
		writeTaggerError(w, http.StatusUnauthorized, "unauthorized")
		return
	}

	var req songTagUpdateRequest
	if err := decodeJSONBody(r, &req); err != nil {
		writeTaggerError(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
		return
	}
	req.ID = strings.TrimSpace(req.ID)
	if req.ID == "" {
		writeTaggerError(w, http.StatusBadRequest, "id is required")
		return
	}
	if req.ExplicitStatus != nil {
		norm, ok := scanner.NormalizeExplicitStatus(*req.ExplicitStatus)
		if !ok {
			writeTaggerError(w, http.StatusBadRequest, "explicitStatus must be empty, explicit, or clean")
			return
		}
		req.ExplicitStatus = &norm
	}

	track, err := s.store.Tracks.GetTrack(ctx, user.ID, req.ID)
	if err != nil {
		writeTaggerError(w, http.StatusInternalServerError, "failed to load track")
		return
	}
	if track == nil {
		writeTaggerError(w, http.StatusNotFound, "song not found")
		return
	}

	libs, libByID, err := s.loadLibrariesMap(ctx)
	if err != nil {
		writeTaggerError(w, http.StatusInternalServerError, "failed to load libraries")
		return
	}
	lib, resolved, err := resolveTrackInLibraries(track, libs, libByID)
	if err != nil {
		writeTaggerError(w, http.StatusForbidden, err.Error())
		return
	}
	if !canAccessLibrary(user, lib.ID) {
		writeTaggerError(w, http.StatusForbidden, "access to library is not permitted")
		return
	}

	existingTags, _ := taglib.ReadTags(resolved)
	updates := buildSongTagUpdates(req, existingTags)
	if len(updates) > 0 {
		if err := taglib.WriteTags(resolved, updates, 0); err != nil {
			writeTaggerError(w, http.StatusInternalServerError, "failed to write tags: "+err.Error())
			return
		}
		if err := s.reingestTrackFile(ctx, resolved, lib.ID, track.ID); err != nil {
			writeTaggerError(w, http.StatusInternalServerError, "tags written but re-ingest failed: "+err.Error())
			return
		}
		s.invalidateScanCache()
	}

	refreshed, _ := s.store.Tracks.GetTrack(ctx, user.ID, track.ID)
	if refreshed != nil {
		track = refreshed
	}
	song := readSongTagsWithFallback(track, resolved)
	writeTaggerJSON(w, http.StatusOK, map[string]any{
		"updated": 1,
		"song":    song,
	})
}

func (s *Server) getAlbumTagsHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)
	if user == nil {
		writeTaggerError(w, http.StatusUnauthorized, "unauthorized")
		return
	}

	id := queryOrFormParam(r, "id")
	if id == "" {
		writeTaggerError(w, http.StatusBadRequest, "id is required")
		return
	}

	album, err := s.store.Albums.GetAlbum(ctx, user.ID, id)
	if err != nil {
		writeTaggerError(w, http.StatusInternalServerError, "failed to load album")
		return
	}
	if album == nil {
		writeTaggerError(w, http.StatusNotFound, "album not found")
		return
	}

	tracks, err := s.store.Tracks.GetTracksByAlbum(ctx, user.ID, id)
	if err != nil {
		writeTaggerError(w, http.StatusInternalServerError, "failed to load album tracks")
		return
	}

	libs, libByID, err := s.loadLibrariesMap(ctx)
	if err != nil {
		writeTaggerError(w, http.StatusInternalServerError, "failed to load libraries")
		return
	}
	for _, t := range tracks {
		if !checkTrackLibraryAccess(user, t, libs, libByID) {
			writeTaggerError(w, http.StatusForbidden, "access to library is not permitted")
			return
		}
	}

	var (
		albumArtistVals []string
		genreVals       []string
		yearVals        []int
		labelVals       []string
		explicitVals    []string
		discTotalVals   []int
		maxDisc         int
	)

	trackSummaries := make([]albumTagsTrackSummary, 0, len(tracks))
	for _, t := range tracks {
		var st songTagsResponse
		if lib, resolved, rerr := resolveTrackInLibraries(t, libs, libByID); rerr == nil {
			if !canAccessLibrary(user, lib.ID) {
				writeTaggerError(w, http.StatusForbidden, "access to library is not permitted")
				return
			}
			st = readSongTagsWithFallback(t, resolved)
		} else {
			st = songTagsFromTrackModel(t)
		}
		if st.AlbumArtist != "" {
			albumArtistVals = append(albumArtistVals, st.AlbumArtist)
		}
		if st.Genre != "" {
			genreVals = append(genreVals, st.Genre)
		}
		if st.Year > 0 {
			yearVals = append(yearVals, st.Year)
		}
		if st.Label != "" {
			labelVals = append(labelVals, st.Label)
		}
		explicitVals = append(explicitVals, st.ExplicitStatus)
		if st.DiscTotal > 0 {
			discTotalVals = append(discTotalVals, st.DiscTotal)
		}
		if st.Disc > maxDisc {
			maxDisc = st.Disc
		}
		trackSummaries = append(trackSummaries, albumTagsTrackSummary{
			ID:             t.ID,
			Title:          st.Title,
			Artist:         st.Artist,
			Track:          st.Track,
			Disc:           st.Disc,
			ExplicitStatus: st.ExplicitStatus,
		})
	}

	commonAlbumArtist := commonStringValue(albumArtistVals)
	if commonAlbumArtist == "" {
		commonAlbumArtist = album.AlbumArtist
	}
	albumArtists := splitSemicolonValues(commonAlbumArtist)
	if len(albumArtists) == 0 && len(album.ArtistsJSON) > 0 {
		for _, a := range album.ArtistsJSON {
			if strings.TrimSpace(a.Name) != "" {
				albumArtists = append(albumArtists, a.Name)
			}
		}
	}
	if albumArtists == nil {
		albumArtists = []string{}
	}

	commonGenre := commonStringValue(genreVals)
	if commonGenre == "" && len(genreVals) == 0 {
		commonGenre = album.Genre
	}

	commonYear := commonIntValue(yearVals)
	if commonYear == 0 && len(yearVals) == 0 {
		commonYear = album.MaxYear
	}

	commonLabel := commonStringValue(labelVals)
	if commonLabel == "" && len(labelVals) == 0 && len(album.RecordLabelsJSON) > 0 {
		commonLabel = album.RecordLabelsJSON[0].Name
	}

	commonExplicit := commonStringValue(explicitVals)

	commonDiscTotal := commonIntValue(discTotalVals)
	if commonDiscTotal == 0 {
		commonDiscTotal = maxDisc
	}

	writeTaggerJSON(w, http.StatusOK, map[string]any{
		"album": albumTagsResponse{
			ID:             album.ID,
			Name:           album.Name,
			AlbumArtist:    commonAlbumArtist,
			AlbumArtists:   albumArtists,
			Genre:          commonGenre,
			Year:           commonYear,
			Label:          commonLabel,
			ExplicitStatus: commonExplicit,
			DiscTotal:      commonDiscTotal,
			TrackCount:     len(tracks),
			Tracks:         trackSummaries,
		},
	})
}

func (s *Server) updateAlbumTagsHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)
	if user == nil {
		writeTaggerError(w, http.StatusUnauthorized, "unauthorized")
		return
	}

	var req albumTagUpdateRequest
	if err := decodeJSONBody(r, &req); err != nil {
		writeTaggerError(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
		return
	}
	req.ID = strings.TrimSpace(req.ID)
	if req.ID == "" {
		writeTaggerError(w, http.StatusBadRequest, "id is required")
		return
	}
	if req.ExplicitStatus != nil {
		norm, ok := scanner.NormalizeExplicitStatus(*req.ExplicitStatus)
		if !ok {
			writeTaggerError(w, http.StatusBadRequest, "explicitStatus must be empty, explicit, or clean")
			return
		}
		req.ExplicitStatus = &norm
	}

	album, err := s.store.Albums.GetAlbum(ctx, user.ID, req.ID)
	if err != nil {
		writeTaggerError(w, http.StatusInternalServerError, "failed to load album")
		return
	}
	if album == nil {
		writeTaggerError(w, http.StatusNotFound, "album not found")
		return
	}

	tracks, err := s.store.Tracks.GetTracksByAlbum(ctx, user.ID, req.ID)
	if err != nil {
		writeTaggerError(w, http.StatusInternalServerError, "failed to load album tracks")
		return
	}

	libs, libByID, err := s.loadLibrariesMap(ctx)
	if err != nil {
		writeTaggerError(w, http.StatusInternalServerError, "failed to load libraries")
		return
	}
	for _, t := range tracks {
		if !checkTrackLibraryAccess(user, t, libs, libByID) {
			writeTaggerError(w, http.StatusForbidden, "access to library is not permitted")
			return
		}
	}

	updated := 0
	failed := 0
	errs := make([]string, 0)

	for _, t := range tracks {
		lib, resolved, rerr := resolveTrackInLibraries(t, libs, libByID)
		if rerr != nil {
			failed++
			errs = append(errs, fmt.Sprintf("%s: %v", t.ID, rerr))
			continue
		}
		if !canAccessLibrary(user, lib.ID) {
			writeTaggerError(w, http.StatusForbidden, "access to library is not permitted")
			return
		}

		existingTags, _ := taglib.ReadTags(resolved)
		updates := buildSongTagUpdates(songTagUpdateRequest{
			ID:             t.ID,
			Album:          req.Album,
			AlbumArtist:    req.AlbumArtist,
			Artist:         req.Artist,
			Genre:          req.Genre,
			Year:           req.Year,
			Label:          req.Label,
			ExplicitStatus: req.ExplicitStatus,
			DiscTotal:      req.DiscTotal,
		}, existingTags)

		if len(updates) == 0 {
			continue
		}
		if werr := taglib.WriteTags(resolved, updates, 0); werr != nil {
			failed++
			errs = append(errs, fmt.Sprintf("%s: %v", filepath.Base(resolved), werr))
			continue
		}
		if ierr := s.reingestTrackFile(ctx, resolved, lib.ID, t.ID); ierr != nil {
			failed++
			errs = append(errs, fmt.Sprintf("%s: re-ingest: %v", filepath.Base(resolved), ierr))
			continue
		}
		updated++
	}

	if updated > 0 {
		s.invalidateScanCache()
	}

	writeTaggerJSON(w, http.StatusOK, map[string]any{
		"updated": updated,
		"failed":  failed,
		"errors":  errs,
	})
}

func (s *Server) getArtistTagsHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)
	if user == nil {
		writeTaggerError(w, http.StatusUnauthorized, "unauthorized")
		return
	}

	id := queryOrFormParam(r, "id")
	if id == "" {
		writeTaggerError(w, http.StatusBadRequest, "id is required")
		return
	}

	artist, err := s.store.Artists.GetArtist(ctx, user.ID, id)
	if err != nil {
		writeTaggerError(w, http.StatusInternalServerError, "failed to load artist")
		return
	}
	if artist == nil {
		writeTaggerError(w, http.StatusNotFound, "artist not found")
		return
	}

	albums, err := s.store.Albums.GetAlbumsByArtist(ctx, user.ID, id)
	if err != nil {
		writeTaggerError(w, http.StatusInternalServerError, "failed to load artist albums")
		return
	}

	rawTracks, err := s.store.Tracks.GetTracksAssociatedWithArtist(ctx, user.ID, id, artist.Name)
	if err != nil {
		writeTaggerError(w, http.StatusInternalServerError, "failed to load artist tracks")
		return
	}
	tracks := filterTracksForArtist(rawTracks, id, artist.Name)

	libs, libByID, err := s.loadLibrariesMap(ctx)
	if err != nil {
		writeTaggerError(w, http.StatusInternalServerError, "failed to load libraries")
		return
	}
	for _, t := range tracks {
		if !checkTrackLibraryAccess(user, t, libs, libByID) {
			writeTaggerError(w, http.StatusForbidden, "access to library is not permitted")
			return
		}
	}

	albumSummaries := make([]artistTagsAlbumSummary, 0, len(albums))
	for _, al := range albums {
		albumSummaries = append(albumSummaries, artistTagsAlbumSummary{
			ID:        al.ID,
			Name:      al.Name,
			Year:      al.MaxYear,
			SongCount: al.SongCount,
		})
	}

	writeTaggerJSON(w, http.StatusOK, map[string]any{
		"artist": artistTagsResponse{
			ID:         artist.ID,
			Name:       artist.Name,
			AlbumCount: len(albumSummaries),
			SongCount:  len(tracks),
			Albums:     albumSummaries,
		},
	})
}

func (s *Server) renameArtistTagsHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)
	if user == nil {
		writeTaggerError(w, http.StatusUnauthorized, "unauthorized")
		return
	}

	var req artistTagRenameRequest
	if err := decodeJSONBody(r, &req); err != nil {
		writeTaggerError(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
		return
	}
	req.ID = strings.TrimSpace(req.ID)
	req.NewName = strings.TrimSpace(req.NewName)
	if req.ID == "" {
		writeTaggerError(w, http.StatusBadRequest, "id is required")
		return
	}
	if req.NewName == "" {
		writeTaggerError(w, http.StatusBadRequest, "newName is required")
		return
	}

	updateTrackArtists := true
	if req.UpdateTrackArtists != nil {
		updateTrackArtists = *req.UpdateTrackArtists
	}
	updateAlbumArtists := true
	if req.UpdateAlbumArtists != nil {
		updateAlbumArtists = *req.UpdateAlbumArtists
	}

	artist, err := s.store.Artists.GetArtist(ctx, user.ID, req.ID)
	if err != nil {
		writeTaggerError(w, http.StatusInternalServerError, "failed to load artist")
		return
	}
	if artist == nil {
		writeTaggerError(w, http.StatusNotFound, "artist not found")
		return
	}

	oldName := artist.Name
	rawTracks, err := s.store.Tracks.GetTracksAssociatedWithArtist(ctx, user.ID, req.ID, oldName)
	if err != nil {
		writeTaggerError(w, http.StatusInternalServerError, "failed to load artist tracks")
		return
	}
	tracks := filterTracksForArtist(rawTracks, req.ID, oldName)

	libs, libByID, err := s.loadLibrariesMap(ctx)
	if err != nil {
		writeTaggerError(w, http.StatusInternalServerError, "failed to load libraries")
		return
	}
	for _, t := range tracks {
		if !checkTrackLibraryAccess(user, t, libs, libByID) {
			writeTaggerError(w, http.StatusForbidden, "access to library is not permitted")
			return
		}
	}

	if oldName == req.NewName || (!updateTrackArtists && !updateAlbumArtists) {
		writeTaggerJSON(w, http.StatusOK, map[string]any{
			"updated": 0,
			"failed":  0,
			"errors":  []string{},
		})
		return
	}

	updated := 0
	failed := 0
	errs := make([]string, 0)

	for _, t := range tracks {
		lib, resolved, rerr := resolveTrackInLibraries(t, libs, libByID)
		if rerr != nil {
			failed++
			errs = append(errs, fmt.Sprintf("%s: %v", t.ID, rerr))
			continue
		}
		if !canAccessLibrary(user, lib.ID) {
			writeTaggerError(w, http.StatusForbidden, "access to library is not permitted")
			return
		}

		existingTags, terr := taglib.ReadTags(resolved)
		if terr != nil {
			failed++
			errs = append(errs, fmt.Sprintf("%s: read tags: %v", filepath.Base(resolved), terr))
			continue
		}

		updates := make(map[string][]string)

		if updateTrackArtists {
			existingList := extractArtistListFromTags(existingTags, "ARTISTS", "ARTIST")
			if replaced, changed := replaceArtistInList(existingList, oldName, req.NewName); changed {
				updates["ARTIST"] = []string{strings.Join(replaced, "; ")}
				updates["ARTISTS"] = replaced
			}
		}

		if updateAlbumArtists {
			existingList := extractArtistListFromTags(existingTags, "ALBUMARTISTS", "ALBUMARTIST")
			if replaced, changed := replaceArtistInList(existingList, oldName, req.NewName); changed {
				updates["ALBUMARTIST"] = []string{strings.Join(replaced, "; ")}
				updates["ALBUMARTISTS"] = replaced
			}
		}

		if len(updates) == 0 {
			continue
		}

		if werr := taglib.WriteTags(resolved, updates, 0); werr != nil {
			failed++
			errs = append(errs, fmt.Sprintf("%s: write tags: %v", filepath.Base(resolved), werr))
			continue
		}
		if ierr := s.reingestTrackFile(ctx, resolved, lib.ID, t.ID); ierr != nil {
			failed++
			errs = append(errs, fmt.Sprintf("%s: re-ingest: %v", filepath.Base(resolved), ierr))
			continue
		}
		updated++
	}

	if updated > 0 {
		s.invalidateScanCache()
	}

	writeTaggerJSON(w, http.StatusOK, map[string]any{
		"updated": updated,
		"failed":  failed,
		"errors":  errs,
	})
}

func (s *Server) taggerEnqueueLibraryHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeTaggerError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if !s.ensureTaggerReady(w) {
		return
	}

	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)
	if user == nil {
		writeTaggerError(w, http.StatusUnauthorized, "unauthorized")
		return
	}

	var req taggerEnqueueLibraryRequest
	if err := decodeJSONBody(r, &req); err != nil {
		writeTaggerError(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
		return
	}

	req.AlbumID = strings.TrimSpace(req.AlbumID)
	req.ArtistID = strings.TrimSpace(req.ArtistID)

	if len(req.SongIDs) == 0 && req.AlbumID == "" && req.ArtistID == "" {
		writeTaggerError(w, http.StatusBadRequest, "songIds, albumId, or artistId is required")
		return
	}

	libs, libByID, err := s.loadLibrariesMap(ctx)
	if err != nil {
		writeTaggerError(w, http.StatusInternalServerError, "failed to load libraries")
		return
	}

	type enqueueBatch struct {
		libraryID int
		label     string
		paths     []string
	}
	var batches []enqueueBatch

	appendPartitioned := func(byLib map[int][]string, libOrder []int, label string) {
		for _, lid := range libOrder {
			ps := byLib[lid]
			if len(ps) == 0 {
				continue
			}
			batches = append(batches, enqueueBatch{libraryID: lid, label: label, paths: ps})
		}
	}

	if req.AlbumID != "" {
		album, aerr := s.store.Albums.GetAlbum(ctx, user.ID, req.AlbumID)
		if aerr != nil {
			writeTaggerError(w, http.StatusInternalServerError, "failed to load album")
			return
		}
		if album == nil {
			writeTaggerError(w, http.StatusNotFound, "album not found")
			return
		}
		tracks, terr := s.store.Tracks.GetTracksByAlbum(ctx, user.ID, req.AlbumID)
		if terr != nil {
			writeTaggerError(w, http.StatusInternalServerError, "failed to load album tracks")
			return
		}
		byLib := make(map[int][]string)
		var libOrder []int
		totalPaths := 0
		for _, t := range tracks {
			lib, resolved, rerr := resolveTrackInLibraries(t, libs, libByID)
			if rerr != nil {
				writeTaggerError(w, http.StatusForbidden, rerr.Error())
				return
			}
			if !canAccessLibrary(user, lib.ID) {
				writeTaggerError(w, http.StatusForbidden, "access to library is not permitted")
				return
			}
			if _, exists := byLib[lib.ID]; !exists {
				libOrder = append(libOrder, lib.ID)
			}
			byLib[lib.ID] = append(byLib[lib.ID], resolved)
			totalPaths++
		}
		if totalPaths == 0 {
			writeTaggerError(w, http.StatusBadRequest, "album has no audio files")
			return
		}
		label := album.Name
		if album.AlbumArtist != "" && album.Name != "" {
			label = album.AlbumArtist + " - " + album.Name
		}
		appendPartitioned(byLib, libOrder, label)
	} else if req.ArtistID != "" {
		artist, aerr := s.store.Artists.GetArtist(ctx, user.ID, req.ArtistID)
		if aerr != nil {
			writeTaggerError(w, http.StatusInternalServerError, "failed to load artist")
			return
		}
		if artist == nil {
			writeTaggerError(w, http.StatusNotFound, "artist not found")
			return
		}
		albums, alErr := s.store.Albums.GetAlbumsByArtist(ctx, user.ID, req.ArtistID)
		if alErr != nil {
			writeTaggerError(w, http.StatusInternalServerError, "failed to load artist albums")
			return
		}
		seenTrack := make(map[string]bool)
		for _, al := range albums {
			tracks, terr := s.store.Tracks.GetTracksByAlbum(ctx, user.ID, al.ID)
			if terr != nil {
				writeTaggerError(w, http.StatusInternalServerError, "failed to load album tracks")
				return
			}
			byLib := make(map[int][]string)
			var libOrder []int
			for _, t := range tracks {
				lib, resolved, rerr := resolveTrackInLibraries(t, libs, libByID)
				if rerr != nil {
					writeTaggerError(w, http.StatusForbidden, rerr.Error())
					return
				}
				if !canAccessLibrary(user, lib.ID) {
					writeTaggerError(w, http.StatusForbidden, "access to library is not permitted")
					return
				}
				seenTrack[t.ID] = true
				if _, exists := byLib[lib.ID]; !exists {
					libOrder = append(libOrder, lib.ID)
				}
				byLib[lib.ID] = append(byLib[lib.ID], resolved)
			}
			if len(libOrder) > 0 {
				label := al.Name
				if artist.Name != "" && al.Name != "" {
					label = artist.Name + " - " + al.Name
				}
				appendPartitioned(byLib, libOrder, label)
			}
		}

		// Also include any associated tracks not already covered by the artist's albums
		// (e.g. guest appearances / compilation tracks).
		rawTracks, terr := s.store.Tracks.GetTracksAssociatedWithArtist(ctx, user.ID, req.ArtistID, artist.Name)
		if terr == nil {
			extraByLib := make(map[int][]string)
			var extraLibOrder []int
			for _, t := range filterTracksForArtist(rawTracks, req.ArtistID, artist.Name) {
				if seenTrack[t.ID] {
					continue
				}
				lib, resolved, rerr := resolveTrackInLibraries(t, libs, libByID)
				if rerr != nil {
					continue
				}
				if !canAccessLibrary(user, lib.ID) {
					writeTaggerError(w, http.StatusForbidden, "access to library is not permitted")
					return
				}
				seenTrack[t.ID] = true
				if _, exists := extraByLib[lib.ID]; !exists {
					extraLibOrder = append(extraLibOrder, lib.ID)
				}
				extraByLib[lib.ID] = append(extraByLib[lib.ID], resolved)
			}
			appendPartitioned(extraByLib, extraLibOrder, artist.Name)
		}
		if len(batches) == 0 {
			writeTaggerError(w, http.StatusBadRequest, "artist has no audio files")
			return
		}
	} else {
		byLib := make(map[int][]string)
		firstByLib := make(map[int]*db.TrackModel)
		var libOrder []int
		totalPaths := 0
		seenPath := make(map[string]bool)
		for _, sid := range req.SongIDs {
			sid = strings.TrimSpace(sid)
			if sid == "" {
				continue
			}
			t, terr := s.store.Tracks.GetTrack(ctx, user.ID, sid)
			if terr != nil {
				writeTaggerError(w, http.StatusInternalServerError, "failed to load track")
				return
			}
			if t == nil {
				writeTaggerError(w, http.StatusNotFound, fmt.Sprintf("song %q not found", sid))
				return
			}
			lib, resolved, rerr := resolveTrackInLibraries(t, libs, libByID)
			if rerr != nil {
				writeTaggerError(w, http.StatusForbidden, rerr.Error())
				return
			}
			if !canAccessLibrary(user, lib.ID) {
				writeTaggerError(w, http.StatusForbidden, "access to library is not permitted")
				return
			}
			if seenPath[resolved] {
				continue
			}
			seenPath[resolved] = true
			if _, exists := byLib[lib.ID]; !exists {
				libOrder = append(libOrder, lib.ID)
				firstByLib[lib.ID] = t
			}
			byLib[lib.ID] = append(byLib[lib.ID], resolved)
			totalPaths++
		}
		if totalPaths == 0 {
			writeTaggerError(w, http.StatusBadRequest, "no valid songs specified")
			return
		}
		for _, lid := range libOrder {
			ps := byLib[lid]
			label := fmt.Sprintf("%d tracks", len(ps))
			if len(ps) == 1 && firstByLib[lid] != nil {
				first := firstByLib[lid]
				if first.Artist != "" && first.Title != "" {
					label = first.Artist + " - " + first.Title
				} else if first.Title != "" {
					label = first.Title
				}
			}
			batches = append(batches, enqueueBatch{libraryID: lid, label: label, paths: ps})
		}
	}

	queued := make([]tagger.QueueItem, 0, len(batches))
	for _, b := range batches {
		item, qerr := s.tagger.EnqueueLibrary(ctx, b.libraryID, b.paths, b.label)
		if qerr != nil {
			writeTaggerError(w, http.StatusInternalServerError, "failed to enqueue library item: "+qerr.Error())
			return
		}
		if item != nil {
			queued = append(queued, *item)
		}
	}

	writeTaggerJSON(w, http.StatusOK, map[string]any{
		"queued": queued,
		"count":  len(queued),
	})
}

func (s *Server) reingestTrackFile(ctx context.Context, absPath string, libID int, trackID string) error {
	if s.scanner == nil {
		return nil
	}
	_, err := s.scanner.IngestOneWithID(ctx, absPath, libID, trackID)
	return err
}

func queryOrFormParam(r *http.Request, key string) string {
	v := strings.TrimSpace(r.URL.Query().Get(key))
	if v == "" && r.Form != nil {
		v = strings.TrimSpace(r.Form.Get(key))
	}
	return v
}

func readSongTagsWithFallback(track *db.TrackModel, resolvedPath string) songTagsResponse {
	res := songTagsFromTrackModel(track)
	res.Path = resolvedPath

	tags, err := taglib.ReadTags(resolvedPath)
	if err != nil || len(tags) == 0 {
		return res
	}

	if v := firstTagVal(tags, "TITLE"); v != "" {
		res.Title = v
	}

	artists := extractArtistListFromTags(tags, "ARTISTS", "ARTIST")
	if len(artists) > 0 {
		res.Artists = artists
		res.Artist = strings.Join(artists, "; ")
	}

	if v := firstTagVal(tags, "ALBUM"); v != "" {
		res.Album = v
	}

	albumArtists := extractArtistListFromTags(tags, "ALBUMARTISTS", "ALBUMARTIST")
	if len(albumArtists) > 0 {
		res.AlbumArtists = albumArtists
		res.AlbumArtist = strings.Join(albumArtists, "; ")
	}

	if vals := tags["GENRE"]; len(vals) > 0 {
		parts := normalizeStringList(vals)
		if len(parts) > 0 {
			res.Genre = strings.Join(parts, "; ")
		}
	}

	dateStr := firstTagVal(tags, "DATE")
	if dateStr == "" {
		dateStr = firstTagVal(tags, "YEAR")
	}
	if y := parseTagYear(dateStr); y > 0 {
		res.Year = y
	}

	if num, total := parseFractionTag(firstTagVal(tags, "TRACKNUMBER")); num > 0 || total > 0 {
		if num > 0 {
			res.Track = num
		}
		if total > 0 {
			res.TrackTotal = total
		}
	}
	if res.TrackTotal == 0 {
		if t := parsePositiveInt(firstTagVal(tags, "TRACKTOTAL")); t > 0 {
			res.TrackTotal = t
		} else if t := parsePositiveInt(firstTagVal(tags, "TOTALTRACKS")); t > 0 {
			res.TrackTotal = t
		}
	}

	if num, total := parseFractionTag(firstTagVal(tags, "DISCNUMBER")); num > 0 || total > 0 {
		if num > 0 {
			res.Disc = num
		}
		if total > 0 {
			res.DiscTotal = total
		}
	}
	if res.DiscTotal == 0 {
		if t := parsePositiveInt(firstTagVal(tags, "DISCTOTAL")); t > 0 {
			res.DiscTotal = t
		} else if t := parsePositiveInt(firstTagVal(tags, "TOTALDISCS")); t > 0 {
			res.DiscTotal = t
		}
	}

	if v := firstTagVal(tags, "COMMENT"); v != "" {
		res.Comment = v
	} else if v := firstTagVal(tags, "DESCRIPTION"); v != "" {
		res.Comment = v
	}

	if v := firstTagVal(tags, "LABEL"); v != "" {
		res.Label = v
	} else if v := firstTagVal(tags, "ORGANIZATION"); v != "" {
		res.Label = v
	}

	if v := scanner.ParseExplicitFromTags(tags); v != "" {
		res.ExplicitStatus = v
	}

	if v := firstTagVal(tags, "MUSICBRAINZ_TRACKID"); v != "" {
		res.MBRecordingID = v
	}
	if v := firstTagVal(tags, "MUSICBRAINZ_ALBUMID"); v != "" {
		res.MBReleaseID = v
	}

	return res
}

func songTagsFromTrackModel(track *db.TrackModel) songTagsResponse {
	artists := make([]string, 0, len(track.ArtistsJSON))
	for _, a := range track.ArtistsJSON {
		if n := strings.TrimSpace(a.Name); n != "" {
			artists = append(artists, n)
		}
	}
	if len(artists) == 0 && strings.TrimSpace(track.Artist) != "" {
		artists = splitSemicolonValues(track.Artist)
	}
	artistStr := strings.Join(artists, "; ")
	if artistStr == "" {
		artistStr = track.Artist
	}

	albumArtists := make([]string, 0, len(track.AlbumArtistsJSON))
	for _, a := range track.AlbumArtistsJSON {
		if n := strings.TrimSpace(a.Name); n != "" {
			albumArtists = append(albumArtists, n)
		}
	}
	if len(albumArtists) == 0 && strings.TrimSpace(track.AlbumArtist) != "" {
		albumArtists = splitSemicolonValues(track.AlbumArtist)
	}
	albumArtistStr := strings.Join(albumArtists, "; ")
	if albumArtistStr == "" {
		albumArtistStr = track.AlbumArtist
	}

	return songTagsResponse{
		ID:             track.ID,
		Path:           track.Path,
		Title:          track.Title,
		Artist:         artistStr,
		Artists:        artists,
		Album:          track.Album,
		AlbumArtist:    albumArtistStr,
		AlbumArtists:   albumArtists,
		Genre:          track.Genre,
		Year:           track.Year,
		Track:          track.TrackNumber,
		TrackTotal:     0,
		Disc:           track.DiscNumber,
		DiscTotal:      0,
		Comment:        track.Comment,
		Label:          track.Label,
		ExplicitStatus: track.ExplicitStatus,
		MBRecordingID:  track.MusicBrainzRecordingID,
		MBReleaseID:    track.MBZAlbumReleaseID,
	}
}

func buildSongTagUpdates(req songTagUpdateRequest, existingTags map[string][]string) map[string][]string {
	updates := make(map[string][]string)

	if req.Title != nil {
		v := strings.TrimSpace(*req.Title)
		if v == "" {
			updates["TITLE"] = []string{}
		} else {
			updates["TITLE"] = []string{v}
		}
	}

	if req.Artist != nil {
		parts := splitSemicolonValues(*req.Artist)
		if len(parts) == 0 {
			updates["ARTIST"] = []string{}
			updates["ARTISTS"] = []string{}
		} else {
			updates["ARTIST"] = []string{strings.Join(parts, "; ")}
			updates["ARTISTS"] = parts
		}
	} else if req.Artists != nil {
		parts := normalizeStringList(req.Artists)
		if len(parts) == 0 {
			updates["ARTIST"] = []string{}
			updates["ARTISTS"] = []string{}
		} else {
			updates["ARTIST"] = []string{strings.Join(parts, "; ")}
			updates["ARTISTS"] = parts
		}
	}

	if req.Album != nil {
		v := strings.TrimSpace(*req.Album)
		if v == "" {
			updates["ALBUM"] = []string{}
		} else {
			updates["ALBUM"] = []string{v}
		}
	}

	if req.AlbumArtist != nil {
		parts := splitSemicolonValues(*req.AlbumArtist)
		if len(parts) == 0 {
			updates["ALBUMARTIST"] = []string{}
			updates["ALBUMARTISTS"] = []string{}
		} else {
			updates["ALBUMARTIST"] = []string{strings.Join(parts, "; ")}
			updates["ALBUMARTISTS"] = parts
		}
	} else if req.AlbumArtists != nil {
		parts := normalizeStringList(req.AlbumArtists)
		if len(parts) == 0 {
			updates["ALBUMARTIST"] = []string{}
			updates["ALBUMARTISTS"] = []string{}
		} else {
			updates["ALBUMARTIST"] = []string{strings.Join(parts, "; ")}
			updates["ALBUMARTISTS"] = parts
		}
	}

	if req.Genre != nil {
		v := strings.TrimSpace(*req.Genre)
		if v == "" {
			updates["GENRE"] = []string{}
		} else {
			updates["GENRE"] = []string{v}
		}
	}

	if req.Year != nil {
		if *req.Year > 0 {
			updates["DATE"] = []string{fmt.Sprintf("%04d", *req.Year)}
		} else {
			updates["DATE"] = []string{}
			updates["YEAR"] = []string{}
		}
	}

	if req.Track != nil || req.TrackTotal != nil {
		curNum, curTotal := parseFractionTag(firstTagVal(existingTags, "TRACKNUMBER"))
		if curTotal == 0 {
			curTotal = parsePositiveInt(firstTagVal(existingTags, "TRACKTOTAL"))
		}
		if curTotal == 0 {
			curTotal = parsePositiveInt(firstTagVal(existingTags, "TOTALTRACKS"))
		}
		num := curNum
		total := curTotal
		if req.Track != nil {
			num = *req.Track
		}
		if req.TrackTotal != nil {
			total = *req.TrackTotal
		}
		if num <= 0 {
			updates["TRACKNUMBER"] = []string{}
		} else if total > 0 {
			updates["TRACKNUMBER"] = []string{fmt.Sprintf("%d/%d", num, total)}
		} else {
			updates["TRACKNUMBER"] = []string{strconv.Itoa(num)}
		}
		if req.TrackTotal != nil && total <= 0 {
			updates["TRACKTOTAL"] = []string{}
			updates["TOTALTRACKS"] = []string{}
		}
	}

	if req.Disc != nil || req.DiscTotal != nil {
		curNum, curTotal := parseFractionTag(firstTagVal(existingTags, "DISCNUMBER"))
		if curTotal == 0 {
			curTotal = parsePositiveInt(firstTagVal(existingTags, "DISCTOTAL"))
		}
		if curTotal == 0 {
			curTotal = parsePositiveInt(firstTagVal(existingTags, "TOTALDISCS"))
		}
		num := curNum
		total := curTotal
		if req.Disc != nil {
			num = *req.Disc
		}
		if req.DiscTotal != nil {
			total = *req.DiscTotal
		}
		if num <= 0 && total > 0 {
			num = 1
		}
		if num <= 0 {
			updates["DISCNUMBER"] = []string{}
		} else if total > 0 {
			updates["DISCNUMBER"] = []string{fmt.Sprintf("%d/%d", num, total)}
		} else {
			updates["DISCNUMBER"] = []string{strconv.Itoa(num)}
		}
		if req.DiscTotal != nil && total <= 0 {
			updates["DISCTOTAL"] = []string{}
			updates["TOTALDISCS"] = []string{}
		}
	}

	if req.Comment != nil {
		v := strings.TrimSpace(*req.Comment)
		if v == "" {
			updates["COMMENT"] = []string{}
			updates["DESCRIPTION"] = []string{}
		} else {
			updates["COMMENT"] = []string{v}
			updates["DESCRIPTION"] = []string{v}
		}
	}

	if req.Label != nil {
		v := strings.TrimSpace(*req.Label)
		if v == "" {
			updates["LABEL"] = []string{}
			updates["ORGANIZATION"] = []string{}
		} else {
			updates["LABEL"] = []string{v}
			updates["ORGANIZATION"] = []string{v}
		}
	}

	if req.ExplicitStatus != nil {
		applyExplicitTagUpdates(updates, *req.ExplicitStatus, existingTags)
	}

	return updates
}

func applyExplicitTagUpdates(updates map[string][]string, explicitStatus string, existingTags map[string][]string) {
	norm, ok := scanner.NormalizeExplicitStatus(explicitStatus)
	if !ok {
		return
	}
	switch norm {
	case "explicit":
		updates["EXPLICIT"] = []string{"true"}
		updates["ITUNESADVISORY"] = []string{"1"}
	case "clean":
		updates["EXPLICIT"] = []string{"false"}
		updates["ITUNESADVISORY"] = []string{"2"}
	default:
		updates["EXPLICIT"] = []string{}
		updates["ITUNESADVISORY"] = []string{}
		for _, k := range []string{"RTNG", "ADVISORY", "CONTENTADVISORY", "PARENTAL_ADVISORY", "PARENTALADVISORY"} {
			if len(existingTags[k]) > 0 {
				updates[k] = []string{}
			}
		}
	}
}

func firstTagVal(tags map[string][]string, key string) string {
	vals := tags[key]
	for _, v := range vals {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func splitSemicolonValues(raw string) []string {
	parts := strings.Split(raw, ";")
	return normalizeStringList(parts)
}

func normalizeStringList(raw []string) []string {
	out := make([]string, 0, len(raw))
	seen := make(map[string]bool, len(raw))
	for _, item := range raw {
		for _, seg := range strings.Split(item, ";") {
			seg = strings.TrimSpace(seg)
			if seg == "" {
				continue
			}
			key := strings.ToLower(seg)
			if seen[key] {
				continue
			}
			seen[key] = true
			out = append(out, seg)
		}
	}
	return out
}

func extractArtistListFromTags(tags map[string][]string, pluralKey, singularKey string) []string {
	if vals := tags[pluralKey]; len(vals) > 0 {
		if list := normalizeStringList(vals); len(list) > 0 {
			return list
		}
	}
	if vals := tags[singularKey]; len(vals) > 0 {
		if list := normalizeStringList(vals); len(list) > 0 {
			return list
		}
	}
	return nil
}

func replaceArtistInList(list []string, oldName, newName string) ([]string, bool) {
	if len(list) == 0 {
		return nil, false
	}
	out := make([]string, 0, len(list))
	seen := make(map[string]bool, len(list))
	changed := false
	for _, name := range list {
		candidate := name
		if strings.EqualFold(strings.TrimSpace(name), oldName) {
			candidate = newName
			if name != newName {
				changed = true
			}
		}
		key := strings.ToLower(strings.TrimSpace(candidate))
		if key == "" || seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, candidate)
	}
	return out, changed
}

func filterTracksForArtist(tracks []*db.TrackModel, artistID, artistName string) []*db.TrackModel {
	if len(tracks) == 0 {
		return nil
	}
	out := make([]*db.TrackModel, 0, len(tracks))
	seen := make(map[string]bool, len(tracks))
	for _, t := range tracks {
		if t == nil || seen[t.ID] {
			continue
		}
		matched := t.ArtistID.Valid && t.ArtistID.String == artistID
		if !matched {
			for _, a := range t.ArtistsJSON {
				if a.ID == artistID || strings.EqualFold(a.Name, artistName) {
					matched = true
					break
				}
			}
		}
		if !matched {
			for _, a := range t.AlbumArtistsJSON {
				if a.ID == artistID || strings.EqualFold(a.Name, artistName) {
					matched = true
					break
				}
			}
		}
		if !matched && artistName != "" {
			for _, part := range splitSemicolonValues(t.AlbumArtist) {
				if strings.EqualFold(part, artistName) {
					matched = true
					break
				}
			}
		}
		if matched {
			seen[t.ID] = true
			out = append(out, t)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Album != out[j].Album {
			return out[i].Album < out[j].Album
		}
		if out[i].DiscNumber != out[j].DiscNumber {
			return out[i].DiscNumber < out[j].DiscNumber
		}
		if out[i].TrackNumber != out[j].TrackNumber {
			return out[i].TrackNumber < out[j].TrackNumber
		}
		return out[i].ID < out[j].ID
	})
	return out
}

func parseFractionTag(s string) (int, int) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, 0
	}
	if idx := strings.IndexByte(s, '/'); idx >= 0 {
		num := parsePositiveInt(s[:idx])
		total := parsePositiveInt(s[idx+1:])
		return num, total
	}
	return parsePositiveInt(s), 0
}

func parsePositiveInt(s string) int {
	n, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil || n < 0 {
		return 0
	}
	return n
}

func parseTagYear(s string) int {
	digits := make([]byte, 0, 4)
	for i := 0; i < len(s) && len(digits) < 4; i++ {
		if s[i] >= '0' && s[i] <= '9' {
			digits = append(digits, s[i])
		}
	}
	if len(digits) != 4 {
		return 0
	}
	y, _ := strconv.Atoi(string(digits))
	if y < 1000 || y > 9999 {
		return 0
	}
	return y
}

func commonStringValue(vals []string) string {
	if len(vals) == 0 {
		return ""
	}
	first := vals[0]
	for _, v := range vals[1:] {
		if v != first {
			return ""
		}
	}
	return first
}

func commonIntValue(vals []int) int {
	if len(vals) == 0 {
		return 0
	}
	first := vals[0]
	for _, v := range vals[1:] {
		if v != first {
			return 0
		}
	}
	return first
}
