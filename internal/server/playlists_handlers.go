package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/pulsar-dt/onzoku/internal/db"
	"github.com/pulsar-dt/onzoku/internal/subsonic"
	"github.com/pulsar-dt/onzoku/internal/types"
)

func (s *Server) filterAccessibleTrackIDs(ctx context.Context, userID string, trackIDs []string) ([]string, error) {
	if len(trackIDs) == 0 {
		return trackIDs, nil
	}
	visible, err := s.store.Tracks.GetTracksByIDs(ctx, userID, trackIDs)
	if err != nil {
		return nil, err
	}
	filtered := make([]string, 0, len(trackIDs))
	for _, id := range trackIDs {
		if _, ok := visible[id]; ok {
			filtered = append(filtered, id)
		}
	}
	return filtered, nil
}

func isPlaylistOwnerOrAdmin(user *types.User, pl *db.PlaylistModel) bool {
	if user == nil || pl == nil {
		return false
	}
	return user.AdminRole || pl.OwnerID == user.ID
}

func (s *Server) canReadPlaylist(ctx context.Context, user *types.User, pl *db.PlaylistModel) (bool, error) {
	if user == nil || pl == nil {
		return false, nil
	}
	if user.AdminRole || pl.Public || pl.OwnerID == user.ID {
		return true, nil
	}
	return s.store.Playlists.IsAllowedUser(ctx, pl.ID, user.ID)
}

func (s *Server) canEditPlaylist(ctx context.Context, user *types.User, pl *db.PlaylistModel) (bool, error) {
	if user == nil || pl == nil {
		return false, nil
	}
	if user.AdminRole || pl.OwnerID == user.ID {
		return true, nil
	}
	return s.store.Playlists.CanEditPlaylist(ctx, pl.ID, user.ID)
}

func (s *Server) canReadSmartPlaylist(ctx context.Context, user *types.User, sp *db.SmartPlaylistModel) (bool, error) {
	if user == nil || sp == nil {
		return false, nil
	}
	if user.AdminRole || sp.Public || sp.UserID == user.ID {
		return true, nil
	}
	return s.store.Playlists.IsSmartPlaylistAllowedUser(ctx, sp.ID, user.ID)
}

func (s *Server) populateAllowedUsers(ctx context.Context, models []*db.PlaylistModel) {
	if len(models) == 0 {
		return
	}
	ids := make([]string, len(models))
	for i, m := range models {
		ids[i] = m.ID
	}
	allowedMap, err := s.store.Playlists.GetAllowedUsersMap(ctx, ids)
	if err != nil {
		return
	}
	for _, m := range models {
		m.AllowedUsers = allowedMap[m.ID]
	}
}

func (s *Server) playlistToAPI(m *db.PlaylistModel) types.Playlist {
	p := m.ToAPI()
	if m.SongCount > 0 || s.customPlaylistCoverPath(m.ID) != "" {
		p.CoverArt = "pl-" + m.ID
	}
	return p
}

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
		if err == nil {
			s.populateAllowedUsers(ctx, models)
			for _, m := range models {
				playlists = append(playlists, s.playlistToAPI(m))
			}
		}
		if err == nil {
			smartModels, sErr := s.store.SmartPlaylists.ListByUser(ctx, targetUser.ID)
			if sErr != nil {
				err = sErr
			} else {
				for _, sp := range smartModels {
					if pl, evalErr := s.smartPlaylistSummaryToAPI(ctx, user.ID, sp); evalErr == nil {
						playlists = append(playlists, pl)
					}
				}
			}
		}
	} else {
		models, err = s.store.Playlists.GetPlaylists(ctx)
		if err == nil {
			allowedIDs, aErr := s.store.Playlists.GetAllowedPlaylistIDsForUser(ctx, user.ID)
			if aErr != nil {
				err = aErr
			} else {
				visible := make([]*db.PlaylistModel, 0, len(models))
				for _, m := range models {
					if m.Public || m.OwnerID == user.ID || allowedIDs[m.ID] {
						visible = append(visible, m)
					}
				}
				s.populateAllowedUsers(ctx, visible)
				for _, m := range visible {
					playlists = append(playlists, s.playlistToAPI(m))
				}
			}
		}
		if err == nil {
			smartModels, sErr := s.store.SmartPlaylists.ListVisible(ctx, user.ID)
			if sErr != nil {
				err = sErr
			} else {
				seenSmart := make(map[string]struct{}, len(smartModels))
				for _, sp := range smartModels {
					seenSmart[sp.ID] = struct{}{}
				}
				if allowedSmartIDs, aErr := s.store.Playlists.GetAllowedSmartPlaylistIDsForUser(ctx, user.ID); aErr == nil {
					for rawID := range allowedSmartIDs {
						if _, ok := seenSmart[rawID]; ok {
							continue
						}
						if sp, gErr := s.store.SmartPlaylists.Get(ctx, rawID); gErr == nil && sp != nil {
							smartModels = append(smartModels, sp)
							seenSmart[sp.ID] = struct{}{}
						}
					}
				}
				for _, sp := range smartModels {
					if pl, evalErr := s.smartPlaylistSummaryToAPI(ctx, user.ID, sp); evalErr == nil {
						if allowedUsers, aErr := s.store.Playlists.GetSmartPlaylistAllowedUsers(ctx, sp.ID); aErr == nil && len(allowedUsers) > 0 {
							pl.AllowedUser = allowedUsers
						}
						playlists = append(playlists, pl)
					}
				}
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

	if strings.HasPrefix(id, db.SmartPlaylistIDPrefix) {
		rawID := strings.TrimPrefix(id, db.SmartPlaylistIDPrefix)
		sp, err := s.store.SmartPlaylists.Get(ctx, rawID)
		if err != nil || sp == nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
			return
		}
		canRead, rErr := s.canReadSmartPlaylist(ctx, user, sp)
		if rErr != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
		if !canRead {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrUnauthorized))
			return
		}
		plAPI, tracks, err := s.smartPlaylistToAPI(ctx, user.ID, sp)
		if err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
		if allowedUsers, aErr := s.store.Playlists.GetSmartPlaylistAllowedUsers(ctx, sp.ID); aErr == nil && len(allowedUsers) > 0 {
			plAPI.AllowedUser = allowedUsers
		}
		entries := make([]types.Child, len(tracks))
		for i, t := range tracks {
			entries[i] = t.ToAPI()
		}
		resp := subsonic.NewResponse(nil)
		resp.Playlist = &types.PlaylistWithSongs{
			Playlist: plAPI,
			Entry:    entries,
		}
		s.respond(w, r, resp)
		return
	}

	model, err := s.store.Playlists.GetPlaylist(ctx, id)
	if err != nil || model == nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
		return
	}

	canRead, rErr := s.canReadPlaylist(ctx, user, model)
	if rErr != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	if !canRead {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrUnauthorized))
		return
	}

	if allowed, aErr := s.store.Playlists.GetAllowedUsers(ctx, model.ID); aErr == nil {
		model.AllowedUsers = allowed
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

	plAPI := s.playlistToAPI(model)
	if len(tracks) > 0 && plAPI.CoverArt == "" {
		plAPI.CoverArt = "pl-" + model.ID
	}

	resp := subsonic.NewResponse(nil)
	resp.Playlist = &types.PlaylistWithSongs{
		Playlist: plAPI,
		Entry:    entries,
	}
	s.respond(w, r, resp)
}

func (s *Server) createPlaylistHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)
	q := r.Form

	name := q.Get("name")
	ids := q["songId"]

	if plID := q.Get("playlistId"); plID != "" {
		model, err := s.store.Playlists.GetPlaylist(ctx, plID)
		if err != nil || model == nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
			return
		}
		canEdit, cErr := s.canEditPlaylist(ctx, user, model)
		if cErr != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
		if !canEdit {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrUnauthorized))
			return
		}
		if isPlaylistOwnerOrAdmin(user, model) {
			newName := model.Name
			if name != "" {
				newName = name
			}
			if err := s.store.Playlists.UpdatePlaylistMetadata(ctx, plID, newName, model.Comment, model.Public); err != nil {
				s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
				return
			}
		} else if name != "" && name != model.Name {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrUnauthorized))
			return
		}
		ids, err = s.filterAccessibleTrackIDs(ctx, user.ID, ids)
		if err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
		if err := s.store.Playlists.UpdatePlaylistTracks(ctx, plID, ids); err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
		s.invalidatePlaylistCoverCache(plID)

		updated, err := s.store.Playlists.GetPlaylist(ctx, plID)
		if err != nil || updated == nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
		if allowed, aErr := s.store.Playlists.GetAllowedUsers(ctx, updated.ID); aErr == nil {
			updated.AllowedUsers = allowed
		}
		tracks, _ := s.store.Playlists.GetPlaylistTracks(ctx, user.ID, updated.ID)
		entries := make([]types.Child, len(tracks))
		for i, t := range tracks {
			entries[i] = t.ToAPI()
		}
		plAPI := s.playlistToAPI(updated)
		if len(tracks) > 0 && plAPI.CoverArt == "" {
			plAPI.CoverArt = "pl-" + updated.ID
		}
		resp := subsonic.NewResponse(nil)
		resp.Playlist = &types.PlaylistWithSongs{
			Playlist: plAPI,
			Entry:    entries,
		}
		s.respond(w, r, resp)
		return
	}

	if name == "" {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		return
	}

	ids, err := s.filterAccessibleTrackIDs(ctx, user.ID, ids)
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}

	model := &db.PlaylistModel{
		ID:      subsonic.GenerateID(),
		OwnerID: user.ID,
		Name:    name,
	}

	err = s.store.Playlists.CreatePlaylist(ctx, model, ids)
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}

	model, err = s.store.Playlists.GetPlaylist(ctx, model.ID)
	if err != nil || model == nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	tracks, _ := s.store.Playlists.GetPlaylistTracks(ctx, user.ID, model.ID)
	entries := make([]types.Child, len(tracks))
	for i, t := range tracks {
		entries[i] = t.ToAPI()
	}

	s.invalidatePlaylistCoverCache(model.ID)

	plAPI := s.playlistToAPI(model)
	if len(tracks) > 0 && plAPI.CoverArt == "" {
		plAPI.CoverArt = "pl-" + model.ID
	}

	resp := subsonic.NewResponse(nil)
	resp.Playlist = &types.PlaylistWithSongs{
		Playlist: plAPI,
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

	if strings.HasPrefix(id, db.SmartPlaylistIDPrefix) {
		e := subsonic.NewError(subsonic.ErrGeneric)
		e.Message = "smart playlists must be updated via /rest/onzoku/smartPlaylist"
		s.respondError(w, r, e)
		return
	}

	model, err := s.store.Playlists.GetPlaylist(ctx, id)
	if err != nil || model == nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
		return
	}

	canEdit, cErr := s.canEditPlaylist(ctx, user, model)
	if cErr != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	if !canEdit {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrUnauthorized))
		return
	}

	isOwnerOrAdmin := isPlaylistOwnerOrAdmin(user, model)
	allowedToAdd := splitCommaValues(q["allowedUserToAdd"])
	allowedToRemove := splitCommaValues(q["allowedUserToRemove"])

	name := q.Get("name")
	if name == "" {
		name = model.Name
	}
	comment := model.Comment
	if q.Has("comment") {
		comment = q.Get("comment")
	}
	public := model.Public
	if q.Has("public") {
		var err error
		public, err = strconv.ParseBool(q.Get("public"))
		if err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
			return
		}
	}

	if !isOwnerOrAdmin {
		if len(allowedToAdd) > 0 || len(allowedToRemove) > 0 ||
			name != model.Name || comment != model.Comment || public != model.Public {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrUnauthorized))
			return
		}
	} else {
		if err := s.store.Playlists.UpdatePlaylistMetadata(ctx, id, name, comment, public); err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
	}

	toAdd, err := s.filterAccessibleTrackIDs(ctx, user.ID, q["songIdToAdd"])
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	toRemove := q["songIndexToRemove"]

	if len(toRemove) == 0 && len(toAdd) > 0 {
		if err := s.store.Playlists.AppendPlaylistTracks(ctx, id, toAdd); err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
		s.invalidatePlaylistCoverCache(id)
	} else if len(toAdd) > 0 || len(toRemove) > 0 {
		tracks, err := s.store.Playlists.GetPlaylistTracks(ctx, user.ID, id)
		if err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
		ids := make([]string, len(tracks))
		for i, t := range tracks {
			ids[i] = t.ID
		}

		if len(toRemove) > 0 {
			seen := make(map[int]struct{}, len(toRemove))
			indices := make([]int, 0, len(toRemove))
			for _, sIdx := range toRemove {
				idx, convErr := strconv.Atoi(sIdx)
				if convErr != nil || idx < 0 || idx >= len(ids) {
					continue
				}
				if _, dup := seen[idx]; dup {
					continue
				}
				seen[idx] = struct{}{}
				indices = append(indices, idx)
			}
			sort.Sort(sort.Reverse(sort.IntSlice(indices)))

			for _, idx := range indices {
				ids = append(ids[:idx], ids[idx+1:]...)
			}
		}

		ids = append(ids, toAdd...)

		if err := s.store.Playlists.UpdatePlaylistTracks(ctx, id, ids); err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
		s.invalidatePlaylistCoverCache(id)
	}

	if isOwnerOrAdmin && (len(allowedToAdd) > 0 || len(allowedToRemove) > 0) {
		rawRole := strings.TrimSpace(q.Get("role"))
		if rawRole != "" {
			if _, rErr := db.NormalizePlaylistRole(rawRole); rErr != nil {
				s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
				return
			}
		}
		if code := s.applyPlaylistAllowedUserDeltasWithRole(ctx, model, allowedToAdd, allowedToRemove, rawRole); code != 0 {
			s.respondError(w, r, subsonic.NewError(code))
			return
		}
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

	if strings.HasPrefix(id, db.SmartPlaylistIDPrefix) {
		rawID := strings.TrimPrefix(id, db.SmartPlaylistIDPrefix)
		sp, err := s.store.SmartPlaylists.Get(ctx, rawID)
		if err != nil || sp == nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
			return
		}
		if sp.UserID != user.ID && !user.AdminRole {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrUnauthorized))
			return
		}
		if err := s.store.SmartPlaylists.Delete(ctx, rawID); err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
		s.respondOK(w, r)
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
	s.invalidatePlaylistCoverCache(id)

	s.respondOK(w, r)
}

const maxM3UImportBytes = 1 << 20 // 1 MiB (matches middleware maxBody for authenticated REST routes)

type playlistM3UImportReq struct {
	Name       string `json:"name"`
	PlaylistID string `json:"playlistId"`
	Comment    string `json:"comment"`
	Public     *bool  `json:"public"`
	Mode       string `json:"mode"`
	Content    string `json:"content"`
}

type m3uParsedEntry struct {
	Line        int
	RawLocation string
	EXTArtist   string
	EXTTitle    string
	Display     string
}

type m3uUnmatchedEntry struct {
	Line     int    `json:"line"`
	Location string `json:"location"`
	Title    string `json:"title,omitempty"`
}

func sanitizeM3ULineText(s string) string {
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		if r == '\r' || r == '\n' {
			return ' '
		}
		if r < 0x20 && r != '\t' {
			return -1
		}
		return r
	}, s))
}

func exportM3UFilename(name string) string {
	clean := strings.TrimSpace(strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || r == '/' || r == '\\' || r == ':' {
			return '_'
		}
		return r
	}, name))
	clean = strings.Trim(clean, ". ")
	if clean == "" {
		clean = "playlist"
	}
	if !strings.HasSuffix(strings.ToLower(clean), ".m3u8") && !strings.HasSuffix(strings.ToLower(clean), ".m3u") {
		clean += ".m3u8"
	}
	return clean
}

func (s *Server) onzokuPlaylistExportM3U8Handler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)
	if user == nil {
		writeOnzokuError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeOnzokuError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	id := strings.TrimSpace(r.Form.Get("id"))
	if id == "" {
		id = strings.TrimSpace(r.Form.Get("playlistId"))
	}
	if id == "" {
		writeOnzokuError(w, http.StatusBadRequest, "id is required")
		return
	}

	var playlistName string
	var tracks []*db.TrackModel

	if strings.HasPrefix(id, db.SmartPlaylistIDPrefix) {
		rawID := strings.TrimPrefix(id, db.SmartPlaylistIDPrefix)
		sp, err := s.store.SmartPlaylists.Get(ctx, rawID)
		if err != nil {
			writeOnzokuError(w, http.StatusInternalServerError, "failed to load smart playlist")
			return
		}
		if sp == nil {
			writeOnzokuError(w, http.StatusNotFound, "playlist not found")
			return
		}
		canRead, rErr := s.canReadSmartPlaylist(ctx, user, sp)
		if rErr != nil {
			writeOnzokuError(w, http.StatusInternalServerError, "failed to verify smart playlist access")
			return
		}
		if !canRead {
			writeOnzokuError(w, http.StatusForbidden, "forbidden")
			return
		}
		evaluated, err := s.store.SmartPlaylists.Evaluate(ctx, user.ID, sp, time.Now().UTC())
		if err != nil {
			writeOnzokuError(w, http.StatusInternalServerError, "failed to evaluate smart playlist")
			return
		}
		playlistName = sp.Name
		tracks = evaluated
	} else {
		model, err := s.store.Playlists.GetPlaylist(ctx, id)
		if err != nil {
			writeOnzokuError(w, http.StatusInternalServerError, "failed to load playlist")
			return
		}
		if model == nil {
			writeOnzokuError(w, http.StatusNotFound, "playlist not found")
			return
		}
		canRead, rErr := s.canReadPlaylist(ctx, user, model)
		if rErr != nil {
			writeOnzokuError(w, http.StatusInternalServerError, "failed to verify playlist access")
			return
		}
		if !canRead {
			writeOnzokuError(w, http.StatusForbidden, "forbidden")
			return
		}
		plTracks, err := s.store.Playlists.GetPlaylistTracks(ctx, user.ID, id)
		if err != nil {
			writeOnzokuError(w, http.StatusInternalServerError, "failed to load playlist tracks")
			return
		}
		playlistName = model.Name
		tracks = plTracks
	}

	var b strings.Builder
	b.WriteString("#EXTM3U\n")
	if cleanName := sanitizeM3ULineText(playlistName); cleanName != "" {
		b.WriteString("#PLAYLIST:")
		b.WriteString(cleanName)
		b.WriteByte('\n')
	}
	for _, t := range tracks {
		dur := int(math.Round(t.Duration))
		if dur < 0 {
			dur = -1
		}
		relPath := db.RelativeTrackPath(t.LibraryPath, t.Path)
		if relPath == "" {
			relPath = t.ID
			if t.Suffix != "" {
				relPath += "." + strings.TrimPrefix(t.Suffix, ".")
			}
		}
		artist := sanitizeM3ULineText(t.Artist)
		title := sanitizeM3ULineText(t.Title)
		display := title
		switch {
		case artist != "" && title != "":
			display = artist + " - " + title
		case display == "":
			display = path.Base(relPath)
		}
		fmt.Fprintf(&b, "#EXTINF:%d,%s\n%s\n", dur, display, relPath)
	}

	payload := b.String()
	w.Header().Set("Content-Type", "application/vnd.apple.mpegurl; charset=utf-8")
	w.Header().Set("Content-Disposition", formatAttachmentDisposition(exportM3UFilename(playlistName)))
	w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = io.WriteString(w, payload)
	}
}

func (s *Server) onzokuPlaylistImportM3U8Handler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)
	if user == nil {
		writeOnzokuError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	if r.Method != http.MethodPost && r.Method != http.MethodPut {
		writeOnzokuError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	req, uploadedName, statusCode, errMsg := readM3UImportPayload(r)
	if errMsg != "" {
		writeOnzokuError(w, statusCode, errMsg)
		return
	}

	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	if mode == "" {
		mode = "replace"
	}
	if mode != "replace" && mode != "append" {
		writeOnzokuError(w, http.StatusBadRequest, "mode must be 'replace' or 'append'")
		return
	}

	if strings.HasPrefix(req.PlaylistID, db.SmartPlaylistIDPrefix) {
		writeOnzokuError(w, http.StatusBadRequest, "cannot import into a smart playlist")
		return
	}

	var existing *db.PlaylistModel
	if req.PlaylistID != "" {
		var err error
		existing, err = s.store.Playlists.GetPlaylist(ctx, req.PlaylistID)
		if err != nil {
			writeOnzokuError(w, http.StatusInternalServerError, "failed to load playlist")
			return
		}
		if existing == nil {
			writeOnzokuError(w, http.StatusNotFound, "playlist not found")
			return
		}
		if existing.OwnerID != user.ID && !user.AdminRole {
			writeOnzokuError(w, http.StatusForbidden, "forbidden")
			return
		}
	}

	directiveName, entries := parseM3U(req.Content)
	if len(entries) == 0 && strings.TrimSpace(strings.TrimPrefix(req.Content, "\uFEFF")) == "" {
		writeOnzokuError(w, http.StatusBadRequest, "playlist content is empty")
		return
	}

	candidates, err := s.store.Tracks.ListPlaylistTrackCandidates(ctx, user.ID)
	if err != nil {
		writeOnzokuError(w, http.StatusInternalServerError, "failed to load tracks")
		return
	}

	matchedIDs, unmatched := matchM3UEntries(entries, candidates)

	var playlistModel *db.PlaylistModel
	created := false
	if existing != nil {
		newName := existing.Name
		if trimmed := strings.TrimSpace(req.Name); trimmed != "" {
			newName = trimmed
		}
		newComment := existing.Comment
		if req.Comment != "" || r.Form.Has("comment") || r.URL.Query().Has("comment") {
			newComment = req.Comment
		}
		newPublic := existing.Public
		if req.Public != nil {
			newPublic = *req.Public
		}
		if err := s.store.Playlists.UpdatePlaylistMetadata(ctx, existing.ID, newName, newComment, newPublic); err != nil {
			writeOnzokuError(w, http.StatusInternalServerError, "failed to update playlist metadata")
			return
		}
		if mode == "append" {
			if err := s.store.Playlists.AppendPlaylistTracks(ctx, existing.ID, matchedIDs); err != nil {
				writeOnzokuError(w, http.StatusInternalServerError, "failed to append playlist tracks")
				return
			}
		} else {
			if err := s.store.Playlists.UpdatePlaylistTracks(ctx, existing.ID, matchedIDs); err != nil {
				writeOnzokuError(w, http.StatusInternalServerError, "failed to update playlist tracks")
				return
			}
		}
		s.invalidatePlaylistCoverCache(existing.ID)
		playlistModel, err = s.store.Playlists.GetPlaylist(ctx, existing.ID)
		if err != nil || playlistModel == nil {
			playlistModel = existing
		}
	} else {
		name := strings.TrimSpace(req.Name)
		if name == "" {
			name = strings.TrimSpace(directiveName)
		}
		if name == "" && uploadedName != "" {
			base := filepath.Base(uploadedName)
			ext := filepath.Ext(base)
			name = strings.TrimSpace(strings.TrimSuffix(base, ext))
		}
		if name == "" {
			name = "Imported Playlist"
		}
		isPublic := false
		if req.Public != nil {
			isPublic = *req.Public
		}
		playlistModel = &db.PlaylistModel{
			ID:      subsonic.GenerateID(),
			OwnerID: user.ID,
			Name:    name,
			Comment: req.Comment,
			Public:  isPublic,
		}
		if err := s.store.Playlists.CreatePlaylist(ctx, playlistModel, matchedIDs); err != nil {
			writeOnzokuError(w, http.StatusInternalServerError, "failed to create playlist")
			return
		}
		s.invalidatePlaylistCoverCache(playlistModel.ID)
		created = true
		if refreshed, rErr := s.store.Playlists.GetPlaylist(ctx, playlistModel.ID); rErr == nil && refreshed != nil {
			playlistModel = refreshed
		}
	}

	tracks, err := s.store.Playlists.GetPlaylistTracks(ctx, user.ID, playlistModel.ID)
	if err != nil {
		writeOnzokuError(w, http.StatusInternalServerError, "failed to load imported playlist tracks")
		return
	}
	entriesAPI := make([]types.Child, len(tracks))
	for i, t := range tracks {
		entriesAPI[i] = t.ToAPI()
	}

	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	writeOnzokuJSON(w, status, map[string]any{
		"ok":             true,
		"created":        created,
		"playlist":       s.playlistToAPI(playlistModel),
		"totalEntries":   len(entries),
		"matchedCount":   len(matchedIDs),
		"unmatchedCount": len(unmatched),
		"unmatched":      unmatched,
		"tracks":         entriesAPI,
	})
}

func readM3UImportPayload(r *http.Request) (req playlistM3UImportReq, uploadedName string, statusCode int, errMsg string) {
	req.Name = strings.TrimSpace(r.Form.Get("name"))
	req.PlaylistID = strings.TrimSpace(r.Form.Get("playlistId"))
	req.Comment = r.Form.Get("comment")
	req.Mode = strings.TrimSpace(r.Form.Get("mode"))
	if pubStr := strings.TrimSpace(r.Form.Get("public")); pubStr != "" {
		b, err := strconv.ParseBool(pubStr)
		if err != nil {
			return req, "", http.StatusBadRequest, "invalid public boolean"
		}
		req.Public = &b
	}

	ct := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type")))
	switch {
	case strings.HasPrefix(ct, "multipart/form-data"):
		if r.MultipartForm == nil {
			if err := r.ParseMultipartForm(4 << 20); err != nil {
				var maxErr *http.MaxBytesError
				if errors.As(err, &maxErr) {
					return req, "", http.StatusRequestEntityTooLarge, "playlist file too large"
				}
				return req, "", http.StatusBadRequest, "invalid multipart form"
			}
		}
		if r.MultipartForm != nil {
			defer func() { _ = r.MultipartForm.RemoveAll() }()
		}
		if v := strings.TrimSpace(r.FormValue("name")); v != "" && req.Name == "" {
			req.Name = v
		}
		if v := strings.TrimSpace(r.FormValue("playlistId")); v != "" && req.PlaylistID == "" {
			req.PlaylistID = v
		}
		if r.FormValue("comment") != "" && req.Comment == "" {
			req.Comment = r.FormValue("comment")
		}
		if v := strings.TrimSpace(r.FormValue("mode")); v != "" && req.Mode == "" {
			req.Mode = v
		}
		if pubStr := strings.TrimSpace(r.FormValue("public")); pubStr != "" && req.Public == nil {
			b, err := strconv.ParseBool(pubStr)
			if err != nil {
				return req, "", http.StatusBadRequest, "invalid public boolean"
			}
			req.Public = &b
		}
		for _, field := range []string{"file", "playlist", "m3u", "m3u8"} {
			if r.MultipartForm != nil && len(r.MultipartForm.File[field]) > 0 {
				fh := r.MultipartForm.File[field][0]
				uploadedName = fh.Filename
				f, err := fh.Open()
				if err != nil {
					return req, "", http.StatusBadRequest, "failed to read uploaded playlist file"
				}
				defer func() { _ = f.Close() }()
				raw, err := io.ReadAll(io.LimitReader(f, maxM3UImportBytes+1))
				if err != nil {
					return req, "", http.StatusBadRequest, "failed to read uploaded playlist file"
				}
				if int64(len(raw)) > maxM3UImportBytes {
					return req, "", http.StatusRequestEntityTooLarge, "playlist file too large"
				}
				req.Content = string(raw)
				return req, uploadedName, 0, ""
			}
		}
		if r.MultipartForm != nil {
			for _, fhs := range r.MultipartForm.File {
				if len(fhs) == 0 {
					continue
				}
				fh := fhs[0]
				uploadedName = fh.Filename
				f, err := fh.Open()
				if err != nil {
					return req, "", http.StatusBadRequest, "failed to read uploaded playlist file"
				}
				defer func() { _ = f.Close() }()
				raw, err := io.ReadAll(io.LimitReader(f, maxM3UImportBytes+1))
				if err != nil {
					return req, "", http.StatusBadRequest, "failed to read uploaded playlist file"
				}
				if int64(len(raw)) > maxM3UImportBytes {
					return req, "", http.StatusRequestEntityTooLarge, "playlist file too large"
				}
				req.Content = string(raw)
				return req, uploadedName, 0, ""
			}
		}
		req.Content = r.FormValue("content")

	case strings.HasPrefix(ct, "application/json"):
		var bodyReq playlistM3UImportReq
		if err := decodeJSONBodyLimited(r, &bodyReq, maxM3UImportBytes); err != nil {
			if errors.Is(err, errRequestBodyTooLarge) {
				return req, "", http.StatusRequestEntityTooLarge, "request body too large"
			}
			return req, "", http.StatusBadRequest, "invalid JSON body"
		}
		if bodyReq.Name != "" {
			req.Name = strings.TrimSpace(bodyReq.Name)
		}
		if bodyReq.PlaylistID != "" {
			req.PlaylistID = strings.TrimSpace(bodyReq.PlaylistID)
		}
		if bodyReq.Comment != "" {
			req.Comment = bodyReq.Comment
		}
		if bodyReq.Public != nil {
			req.Public = bodyReq.Public
		}
		if bodyReq.Mode != "" {
			req.Mode = strings.TrimSpace(bodyReq.Mode)
		}
		req.Content = bodyReq.Content

	case strings.HasPrefix(ct, "application/x-www-form-urlencoded"):
		req.Content = r.Form.Get("content")

	default:
		if r.Body != nil {
			raw, err := io.ReadAll(io.LimitReader(r.Body, maxM3UImportBytes+1))
			if err != nil {
				var maxErr *http.MaxBytesError
				if errors.As(err, &maxErr) {
					return req, "", http.StatusRequestEntityTooLarge, "playlist body too large"
				}
				return req, "", http.StatusBadRequest, "failed to read playlist body"
			}
			if int64(len(raw)) > maxM3UImportBytes {
				return req, "", http.StatusRequestEntityTooLarge, "playlist body too large"
			}
			req.Content = string(raw)
		}
		if strings.TrimSpace(req.Content) == "" {
			req.Content = r.Form.Get("content")
		}
	}

	if strings.TrimSpace(strings.TrimPrefix(req.Content, "\uFEFF")) == "" {
		return req, uploadedName, http.StatusBadRequest, "playlist content is required"
	}
	return req, uploadedName, 0, ""
}

func parseM3U(raw string) (playlistName string, entries []m3uParsedEntry) {
	raw = strings.TrimPrefix(raw, "\uFEFF")
	raw = strings.ReplaceAll(raw, "\r\n", "\n")
	raw = strings.ReplaceAll(raw, "\r", "\n")

	lines := strings.Split(raw, "\n")
	var pendingArtist, pendingTitle, pendingDisplay string

	for idx, line := range lines {
		lineNum := idx + 1
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		if strings.HasPrefix(trimmed, "#") {
			upper := strings.ToUpper(trimmed)
			switch {
			case strings.HasPrefix(upper, "#PLAYLIST:"):
				if name := strings.TrimSpace(trimmed[len("#PLAYLIST:"):]); name != "" && playlistName == "" {
					playlistName = name
				}
			case strings.HasPrefix(upper, "#EXTINF:"):
				pendingArtist, pendingTitle, pendingDisplay = parseEXTINF(trimmed[len("#EXTINF:"):])
			}
			continue
		}

		entries = append(entries, m3uParsedEntry{
			Line:        lineNum,
			RawLocation: trimmed,
			EXTArtist:   pendingArtist,
			EXTTitle:    pendingTitle,
			Display:     pendingDisplay,
		})
		pendingArtist, pendingTitle, pendingDisplay = "", "", ""
	}
	return playlistName, entries
}

func parseEXTINF(rest string) (artist, title, display string) {
	comma := strings.IndexByte(rest, ',')
	if comma < 0 {
		return "", "", ""
	}
	display = strings.TrimSpace(rest[comma+1:])
	if display == "" {
		return "", "", ""
	}
	if parts := strings.SplitN(display, " - ", 2); len(parts) == 2 {
		a := strings.TrimSpace(parts[0])
		t := strings.TrimSpace(parts[1])
		if a != "" && t != "" {
			return a, t, display
		}
	}
	return "", display, display
}

type indexedTrackCandidate struct {
	cand        db.PlaylistTrackCandidate
	relSlash    string
	relLower    string
	absSlash    string
	absLower    string
	baseLower   string
	parentLower string
	artistLower string
	titleLower  string
}

type m3uMatcherIndex struct {
	items         []indexedTrackCandidate
	byRelExact    map[string]int
	byRelLower    map[string][]int
	byAbsExact    map[string]int
	byAbsLower    map[string][]int
	byBaseLower   map[string][]int
	byArtistTitle map[string][]int
	byTitleLower  map[string][]int
}

func buildM3UMatcherIndex(candidates []db.PlaylistTrackCandidate) *m3uMatcherIndex {
	idx := &m3uMatcherIndex{
		items:         make([]indexedTrackCandidate, 0, len(candidates)),
		byRelExact:    make(map[string]int, len(candidates)),
		byRelLower:    make(map[string][]int, len(candidates)),
		byAbsExact:    make(map[string]int, len(candidates)),
		byAbsLower:    make(map[string][]int, len(candidates)),
		byBaseLower:   make(map[string][]int, len(candidates)),
		byArtistTitle: make(map[string][]int, len(candidates)),
		byTitleLower:  make(map[string][]int, len(candidates)),
	}

	for _, c := range candidates {
		rel := normalizeM3USlashPath(db.RelativeTrackPath(c.LibraryPath, c.Path))
		abs := normalizeM3USlashPath(c.Path)
		relL := strings.ToLower(rel)
		absL := strings.ToLower(abs)
		baseL := strings.ToLower(path.Base(absL))
		if baseL == "." || baseL == "/" {
			baseL = ""
		}
		parentL := strings.ToLower(path.Base(path.Dir(absL)))
		if parentL == "." || parentL == "/" {
			parentL = ""
		}
		artL := strings.ToLower(strings.TrimSpace(c.Artist))
		titL := strings.ToLower(strings.TrimSpace(c.Title))

		pos := len(idx.items)
		idx.items = append(idx.items, indexedTrackCandidate{
			cand:        c,
			relSlash:    rel,
			relLower:    relL,
			absSlash:    abs,
			absLower:    absL,
			baseLower:   baseL,
			parentLower: parentL,
			artistLower: artL,
			titleLower:  titL,
		})

		if rel != "" {
			if _, ok := idx.byRelExact[rel]; !ok {
				idx.byRelExact[rel] = pos
			}
			idx.byRelLower[relL] = append(idx.byRelLower[relL], pos)
		}
		if abs != "" {
			if _, ok := idx.byAbsExact[abs]; !ok {
				idx.byAbsExact[abs] = pos
			}
			idx.byAbsLower[absL] = append(idx.byAbsLower[absL], pos)
		}
		if baseL != "" {
			idx.byBaseLower[baseL] = append(idx.byBaseLower[baseL], pos)
		}
		if artL != "" && titL != "" {
			key := artL + "\x00" + titL
			idx.byArtistTitle[key] = append(idx.byArtistTitle[key], pos)
		}
		if titL != "" {
			idx.byTitleLower[titL] = append(idx.byTitleLower[titL], pos)
		}
	}
	return idx
}

func normalizeM3USlashPath(raw string) string {
	s := strings.TrimSpace(raw)
	s = strings.Trim(s, `"'`)
	if s == "" {
		return ""
	}
	if strings.HasPrefix(strings.ToLower(s), "file://") {
		if u, err := url.Parse(s); err == nil {
			s = u.Path
			if u.Host != "" && !strings.EqualFold(u.Host, "localhost") && !strings.HasPrefix(s, "/") {
				s = u.Host + "/" + s
			}
		}
	}
	s = strings.ReplaceAll(s, "\\", "/")
	// Strip Windows drive letter prefix like C:/ or /C:/
	if len(s) >= 3 && s[0] == '/' && s[2] == ':' && ((s[1] >= 'A' && s[1] <= 'Z') || (s[1] >= 'a' && s[1] <= 'z')) {
		s = s[3:]
	} else if len(s) >= 2 && s[1] == ':' && ((s[0] >= 'A' && s[0] <= 'Z') || (s[0] >= 'a' && s[0] <= 'z')) {
		s = s[2:]
	}
	cleaned := path.Clean(s)
	if cleaned == "." || cleaned == "/" {
		return ""
	}
	return strings.TrimPrefix(cleaned, "/")
}

func (idx *m3uMatcherIndex) disambiguate(indices []int, locLower string, entry m3uParsedEntry) int {
	if len(indices) == 1 {
		return indices[0]
	}
	locParent := strings.ToLower(path.Base(path.Dir(locLower)))
	if locParent == "." || locParent == "/" {
		locParent = ""
	}
	extArt := strings.ToLower(strings.TrimSpace(entry.EXTArtist))
	extTitle := strings.ToLower(strings.TrimSpace(entry.EXTTitle))

	bestPos := indices[0]
	bestScore := -1
	for _, pos := range indices {
		it := idx.items[pos]
		score := 0
		if locLower != "" && (strings.HasSuffix(it.relLower, "/"+locLower) || strings.HasSuffix(it.absLower, "/"+locLower)) {
			score += 8
		}
		if locParent != "" && it.parentLower == locParent {
			score += 4
		}
		if extArt != "" && it.artistLower == extArt {
			score += 4
		}
		if extTitle != "" && it.titleLower == extTitle {
			score += 4
		}
		if score > bestScore {
			bestScore = score
			bestPos = pos
		}
	}
	return bestPos
}

func (idx *m3uMatcherIndex) matchEntry(entry m3uParsedEntry) (string, bool) {
	locVariants := make([]string, 0, 2)
	if norm := normalizeM3USlashPath(entry.RawLocation); norm != "" {
		locVariants = append(locVariants, norm)
		if unescaped, err := url.PathUnescape(norm); err == nil {
			if normUnesc := normalizeM3USlashPath(unescaped); normUnesc != "" && normUnesc != norm {
				locVariants = append(locVariants, normUnesc)
			}
		}
	}

	// 1. Exact relative path or exact full path (case-sensitive, then case-insensitive)
	for _, loc := range locVariants {
		if pos, ok := idx.byRelExact[loc]; ok {
			return idx.items[pos].cand.ID, true
		}
		if pos, ok := idx.byAbsExact[loc]; ok {
			return idx.items[pos].cand.ID, true
		}
	}
	for _, loc := range locVariants {
		locLower := strings.ToLower(loc)
		if matches := idx.byRelLower[locLower]; len(matches) > 0 {
			return idx.items[idx.disambiguate(matches, locLower, entry)].cand.ID, true
		}
		if matches := idx.byAbsLower[locLower]; len(matches) > 0 {
			return idx.items[idx.disambiguate(matches, locLower, entry)].cand.ID, true
		}
	}

	// 1b. Path suffix match (when M3U includes extra parent folders or omits top library folder)
	for _, loc := range locVariants {
		locLower := strings.ToLower(loc)
		if !strings.Contains(locLower, "/") {
			continue
		}
		suffix := "/" + locLower
		var suffixMatches []int
		for i, it := range idx.items {
			if strings.HasSuffix(it.relLower, suffix) || strings.HasSuffix(it.absLower, suffix) || strings.HasSuffix(locLower, "/"+it.relLower) {
				suffixMatches = append(suffixMatches, i)
			}
		}
		if len(suffixMatches) > 0 {
			return idx.items[idx.disambiguate(suffixMatches, locLower, entry)].cand.ID, true
		}
	}

	// 2. Filename match (disambiguated by parent directory and #EXTINF artist/title)
	for _, loc := range locVariants {
		locLower := strings.ToLower(loc)
		base := strings.ToLower(path.Base(locLower))
		if base == "" || base == "." || base == "/" {
			continue
		}
		if matches := idx.byBaseLower[base]; len(matches) > 0 {
			return idx.items[idx.disambiguate(matches, locLower, entry)].cand.ID, true
		}
	}

	// 3. #EXTINF Artist + Title match (or unique Title match)
	extArt := strings.ToLower(strings.TrimSpace(entry.EXTArtist))
	extTitle := strings.ToLower(strings.TrimSpace(entry.EXTTitle))
	if extArt != "" && extTitle != "" {
		if matches := idx.byArtistTitle[extArt+"\x00"+extTitle]; len(matches) > 0 {
			return idx.items[matches[0]].cand.ID, true
		}
	}
	if extTitle != "" {
		if matches := idx.byTitleLower[extTitle]; len(matches) == 1 {
			return idx.items[matches[0]].cand.ID, true
		}
	}

	return "", false
}

func matchM3UEntries(entries []m3uParsedEntry, candidates []db.PlaylistTrackCandidate) (matchedIDs []string, unmatched []m3uUnmatchedEntry) {
	idx := buildM3UMatcherIndex(candidates)
	matchedIDs = make([]string, 0, len(entries))
	unmatched = make([]m3uUnmatchedEntry, 0)

	for _, e := range entries {
		if id, ok := idx.matchEntry(e); ok {
			matchedIDs = append(matchedIDs, id)
		} else {
			unmatched = append(unmatched, m3uUnmatchedEntry{
				Line:     e.Line,
				Location: e.RawLocation,
				Title:    e.Display,
			})
		}
	}
	return matchedIDs, unmatched
}

func splitCommaValues(vals []string) []string {
	var out []string
	for _, v := range vals {
		for _, part := range strings.Split(v, ",") {
			if part = strings.TrimSpace(part); part != "" {
				out = append(out, part)
			}
		}
	}
	return out
}

func (s *Server) applyPlaylistAllowedUserDeltas(ctx context.Context, pl *db.PlaylistModel, toAdd, toRemove []string) int {
	return s.applyPlaylistAllowedUserDeltasWithRole(ctx, pl, toAdd, toRemove, "")
}

func (s *Server) applyPlaylistAllowedUserDeltasWithRole(ctx context.Context, pl *db.PlaylistModel, toAdd, toRemove []string, rawRole string) int {
	explicitRole := strings.TrimSpace(rawRole)
	var normRole string
	if explicitRole != "" {
		var err error
		normRole, err = db.NormalizePlaylistRole(explicitRole)
		if err != nil {
			return subsonic.ErrMissingParameter
		}
	}
	for _, uname := range toAdd {
		u, err := s.store.Users.GetUserByUsername(ctx, uname)
		if err != nil {
			return subsonic.ErrGeneric
		}
		if u == nil {
			return subsonic.ErrDataNotFound
		}
		if u.ID == pl.OwnerID {
			continue
		}
		if explicitRole != "" {
			if err := s.store.Playlists.AddAllowedUserWithRole(ctx, pl.ID, u.ID, normRole); err != nil {
				return subsonic.ErrGeneric
			}
		} else {
			if err := s.store.Playlists.AddAllowedUser(ctx, pl.ID, u.ID); err != nil {
				return subsonic.ErrGeneric
			}
		}
	}
	for _, uname := range toRemove {
		u, err := s.store.Users.GetUserByUsername(ctx, uname)
		if err != nil {
			return subsonic.ErrGeneric
		}
		if u == nil {
			continue
		}
		if err := s.store.Playlists.RemoveAllowedUser(ctx, pl.ID, u.ID); err != nil {
			return subsonic.ErrGeneric
		}
	}
	return 0
}

type playlistCollaboratorInput struct {
	Username string `json:"username"`
	Role     string `json:"role"`
}

type playlistAccessRequest struct {
	PlaylistID          string                       `json:"playlistId"`
	ID                  string                       `json:"id"`
	Role                string                       `json:"role"`
	AllowedUserToAdd    []string                     `json:"allowedUserToAdd"`
	Add                 []string                     `json:"add"`
	AllowedUserToRemove []string                     `json:"allowedUserToRemove"`
	Remove              []string                     `json:"remove"`
	AllowedUsers        *[]string                    `json:"allowedUsers"`
	Collaborators       *[]playlistCollaboratorInput `json:"collaborators"`
}

func (s *Server) resolveCallerPlaylistRole(ctx context.Context, user *types.User, pl *db.PlaylistModel) string {
	if isPlaylistOwnerOrAdmin(user, pl) {
		return "owner"
	}
	if role, ok, err := s.store.Playlists.GetAllowedUserRole(ctx, pl.ID, user.ID); err == nil && ok {
		return role
	}
	if pl.Public {
		return db.PlaylistRoleViewer
	}
	return ""
}

// onzokuPlaylistAccessHandler manages per-user shared access (with viewer/editor roles)
// for a playlist or smart playlist via /rest/onzokuPlaylistAccess.view and /api/playlists/access.
func (s *Server) onzokuPlaylistAccessHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)
	if user == nil {
		writeOnzokuError(w, http.StatusUnauthorized, "unauthorized")
		return
	}

	var req playlistAccessRequest
	if r.Method != http.MethodGet && strings.Contains(strings.ToLower(r.Header.Get("Content-Type")), "application/json") && r.Body != nil {
		if err := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 1<<20)).Decode(&req); err != nil {
			writeOnzokuError(w, http.StatusBadRequest, "invalid JSON payload")
			return
		}
	}

	plID := strings.TrimSpace(req.PlaylistID)
	if plID == "" {
		plID = strings.TrimSpace(req.ID)
	}
	if plID == "" {
		plID = strings.TrimSpace(r.FormValue("playlistId"))
	}
	if plID == "" {
		plID = strings.TrimSpace(r.FormValue("id"))
	}
	if plID == "" {
		writeOnzokuError(w, http.StatusBadRequest, "playlistId is required")
		return
	}

	if strings.HasPrefix(plID, db.SmartPlaylistIDPrefix) {
		s.handleSmartPlaylistAccess(w, r, ctx, user, plID, &req)
		return
	}

	pl, err := s.store.Playlists.GetPlaylist(ctx, plID)
	if err != nil {
		writeOnzokuError(w, http.StatusInternalServerError, "failed to load playlist")
		return
	}
	if pl == nil {
		writeOnzokuError(w, http.StatusNotFound, "playlist not found")
		return
	}

	if r.Method == http.MethodGet {
		canRead, err := s.canReadPlaylist(ctx, user, pl)
		if err != nil {
			writeOnzokuError(w, http.StatusInternalServerError, "failed to check playlist access")
			return
		}
		if !canRead {
			writeOnzokuError(w, http.StatusForbidden, "forbidden")
			return
		}
		collabs, err := s.store.Playlists.GetCollaborators(ctx, pl.ID)
		if err != nil {
			writeOnzokuError(w, http.StatusInternalServerError, "failed to load collaborators")
			return
		}
		if collabs == nil {
			collabs = []db.PlaylistCollaborator{}
		}
		allowed := make([]string, len(collabs))
		for i, c := range collabs {
			allowed[i] = c.Username
		}
		writeOnzokuJSON(w, http.StatusOK, map[string]any{
			"playlistId":    pl.ID,
			"allowedUser":   allowed,
			"collaborators": collabs,
			"role":          s.resolveCallerPlaylistRole(ctx, user, pl),
		})
		return
	}

	if r.Method != http.MethodPost && r.Method != http.MethodPut {
		writeOnzokuError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	if !isPlaylistOwnerOrAdmin(user, pl) {
		writeOnzokuError(w, http.StatusForbidden, "only the playlist owner or an admin can manage access")
		return
	}

	rawRole := strings.TrimSpace(req.Role)
	if rawRole == "" {
		rawRole = strings.TrimSpace(r.FormValue("role"))
	}
	defaultRole, rErr := db.NormalizePlaylistRole(rawRole)
	if rErr != nil {
		writeOnzokuError(w, http.StatusBadRequest, rErr.Error())
		return
	}

	switch {
	case req.Collaborators != nil:
		collabs := make([]db.PlaylistCollaborator, 0, len(*req.Collaborators))
		for _, item := range *req.Collaborators {
			uname := strings.TrimSpace(item.Username)
			if uname == "" {
				continue
			}
			role, err := db.NormalizePlaylistRole(item.Role)
			if err != nil {
				writeOnzokuError(w, http.StatusBadRequest, err.Error())
				return
			}
			u, uerr := s.store.Users.GetUserByUsername(ctx, uname)
			if uerr != nil {
				writeOnzokuError(w, http.StatusInternalServerError, "failed to look up user")
				return
			}
			if u == nil {
				writeOnzokuError(w, http.StatusNotFound, fmt.Sprintf("user %q not found", uname))
				return
			}
			if u.ID != pl.OwnerID {
				collabs = append(collabs, db.PlaylistCollaborator{
					UserID:   u.ID,
					Username: u.UserName,
					Role:     role,
				})
			}
		}
		if err := s.store.Playlists.SetCollaborators(ctx, pl.ID, collabs); err != nil {
			writeOnzokuError(w, http.StatusInternalServerError, "failed to update collaborators")
			return
		}
	case req.AllowedUsers != nil:
		collabs := make([]db.PlaylistCollaborator, 0, len(*req.AllowedUsers))
		for _, uname := range *req.AllowedUsers {
			uname = strings.TrimSpace(uname)
			if uname == "" {
				continue
			}
			u, uerr := s.store.Users.GetUserByUsername(ctx, uname)
			if uerr != nil {
				writeOnzokuError(w, http.StatusInternalServerError, "failed to look up user")
				return
			}
			if u == nil {
				writeOnzokuError(w, http.StatusNotFound, fmt.Sprintf("user %q not found", uname))
				return
			}
			if u.ID != pl.OwnerID {
				collabs = append(collabs, db.PlaylistCollaborator{
					UserID:   u.ID,
					Username: u.UserName,
					Role:     defaultRole,
				})
			}
		}
		if err := s.store.Playlists.SetCollaborators(ctx, pl.ID, collabs); err != nil {
			writeOnzokuError(w, http.StatusInternalServerError, "failed to update allowed users")
			return
		}
	default:
		toAdd := append(append([]string(nil), req.AllowedUserToAdd...), req.Add...)
		toAdd = append(toAdd, splitCommaValues(r.Form["allowedUserToAdd"])...)
		toAdd = append(toAdd, splitCommaValues(r.Form["add"])...)

		toRemove := append(append([]string(nil), req.AllowedUserToRemove...), req.Remove...)
		toRemove = append(toRemove, splitCommaValues(r.Form["allowedUserToRemove"])...)
		toRemove = append(toRemove, splitCommaValues(r.Form["remove"])...)

		if code := s.applyPlaylistAllowedUserDeltasWithRole(ctx, pl, toAdd, toRemove, rawRole); code != 0 {
			if code == subsonic.ErrDataNotFound {
				writeOnzokuError(w, http.StatusNotFound, "user not found")
				return
			}
			writeOnzokuError(w, http.StatusInternalServerError, "failed to update allowed users")
			return
		}
	}

	collabs, err := s.store.Playlists.GetCollaborators(ctx, pl.ID)
	if err != nil {
		writeOnzokuError(w, http.StatusInternalServerError, "failed to load collaborators")
		return
	}
	if collabs == nil {
		collabs = []db.PlaylistCollaborator{}
	}
	allowed := make([]string, len(collabs))
	for i, c := range collabs {
		allowed[i] = c.Username
	}
	pl.AllowedUsers = allowed

	writeOnzokuJSON(w, http.StatusOK, map[string]any{
		"playlistId":    pl.ID,
		"allowedUser":   allowed,
		"collaborators": collabs,
		"role":          s.resolveCallerPlaylistRole(ctx, user, pl),
		"playlist":      s.playlistToAPI(pl),
	})
}

func (s *Server) handleSmartPlaylistAccess(w http.ResponseWriter, r *http.Request, ctx context.Context, user *types.User, plID string, req *playlistAccessRequest) {
	rawID := strings.TrimPrefix(plID, db.SmartPlaylistIDPrefix)
	sp, err := s.store.SmartPlaylists.Get(ctx, rawID)
	if err != nil {
		writeOnzokuError(w, http.StatusInternalServerError, "failed to load smart playlist")
		return
	}
	if sp == nil {
		writeOnzokuError(w, http.StatusNotFound, "smart playlist not found")
		return
	}

	if r.Method == http.MethodGet {
		canRead, err := s.canReadSmartPlaylist(ctx, user, sp)
		if err != nil {
			writeOnzokuError(w, http.StatusInternalServerError, "failed to check smart playlist access")
			return
		}
		if !canRead {
			writeOnzokuError(w, http.StatusForbidden, "forbidden")
			return
		}
		collabs, err := s.store.Playlists.GetSmartPlaylistCollaborators(ctx, sp.ID)
		if err != nil {
			writeOnzokuError(w, http.StatusInternalServerError, "failed to load collaborators")
			return
		}
		if collabs == nil {
			collabs = []db.PlaylistCollaborator{}
		}
		allowed := make([]string, len(collabs))
		for i, c := range collabs {
			allowed[i] = c.Username
		}
		callerRole := db.PlaylistRoleViewer
		if user.AdminRole || sp.UserID == user.ID {
			callerRole = "owner"
		}
		writeOnzokuJSON(w, http.StatusOK, map[string]any{
			"playlistId":    plID,
			"allowedUser":   allowed,
			"collaborators": collabs,
			"role":          callerRole,
		})
		return
	}

	if r.Method != http.MethodPost && r.Method != http.MethodPut {
		writeOnzokuError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	if sp.UserID != user.ID && !user.AdminRole {
		writeOnzokuError(w, http.StatusForbidden, "only the playlist owner or an admin can manage access")
		return
	}

	rawRole := strings.TrimSpace(req.Role)
	if rawRole == "" {
		rawRole = strings.TrimSpace(r.FormValue("role"))
	}
	defaultRole, rErr := db.NormalizePlaylistRole(rawRole)
	if rErr != nil {
		writeOnzokuError(w, http.StatusBadRequest, rErr.Error())
		return
	}

	switch {
	case req.Collaborators != nil:
		collabs := make([]db.PlaylistCollaborator, 0, len(*req.Collaborators))
		for _, item := range *req.Collaborators {
			uname := strings.TrimSpace(item.Username)
			if uname == "" {
				continue
			}
			role, err := db.NormalizePlaylistRole(item.Role)
			if err != nil {
				writeOnzokuError(w, http.StatusBadRequest, err.Error())
				return
			}
			u, uerr := s.store.Users.GetUserByUsername(ctx, uname)
			if uerr != nil {
				writeOnzokuError(w, http.StatusInternalServerError, "failed to look up user")
				return
			}
			if u == nil {
				writeOnzokuError(w, http.StatusNotFound, fmt.Sprintf("user %q not found", uname))
				return
			}
			if u.ID != sp.UserID {
				collabs = append(collabs, db.PlaylistCollaborator{
					UserID:   u.ID,
					Username: u.UserName,
					Role:     role,
				})
			}
		}
		if err := s.store.Playlists.SetSmartPlaylistCollaborators(ctx, sp.ID, collabs); err != nil {
			writeOnzokuError(w, http.StatusInternalServerError, "failed to update collaborators")
			return
		}
	case req.AllowedUsers != nil:
		collabs := make([]db.PlaylistCollaborator, 0, len(*req.AllowedUsers))
		for _, uname := range *req.AllowedUsers {
			uname = strings.TrimSpace(uname)
			if uname == "" {
				continue
			}
			u, uerr := s.store.Users.GetUserByUsername(ctx, uname)
			if uerr != nil {
				writeOnzokuError(w, http.StatusInternalServerError, "failed to look up user")
				return
			}
			if u == nil {
				writeOnzokuError(w, http.StatusNotFound, fmt.Sprintf("user %q not found", uname))
				return
			}
			if u.ID != sp.UserID {
				collabs = append(collabs, db.PlaylistCollaborator{
					UserID:   u.ID,
					Username: u.UserName,
					Role:     defaultRole,
				})
			}
		}
		if err := s.store.Playlists.SetSmartPlaylistCollaborators(ctx, sp.ID, collabs); err != nil {
			writeOnzokuError(w, http.StatusInternalServerError, "failed to update allowed users")
			return
		}
	default:
		toAdd := append(append([]string(nil), req.AllowedUserToAdd...), req.Add...)
		toAdd = append(toAdd, splitCommaValues(r.Form["allowedUserToAdd"])...)
		toAdd = append(toAdd, splitCommaValues(r.Form["add"])...)

		toRemove := append(append([]string(nil), req.AllowedUserToRemove...), req.Remove...)
		toRemove = append(toRemove, splitCommaValues(r.Form["allowedUserToRemove"])...)
		toRemove = append(toRemove, splitCommaValues(r.Form["remove"])...)

		for _, uname := range toAdd {
			u, uerr := s.store.Users.GetUserByUsername(ctx, uname)
			if uerr != nil {
				writeOnzokuError(w, http.StatusInternalServerError, "failed to look up user")
				return
			}
			if u == nil {
				writeOnzokuError(w, http.StatusNotFound, fmt.Sprintf("user %q not found", uname))
				return
			}
			if u.ID == sp.UserID {
				continue
			}
			if err := s.store.Playlists.AddSmartPlaylistAllowedUserWithRole(ctx, sp.ID, u.ID, defaultRole); err != nil {
				writeOnzokuError(w, http.StatusInternalServerError, "failed to update allowed users")
				return
			}
		}
		for _, uname := range toRemove {
			u, uerr := s.store.Users.GetUserByUsername(ctx, uname)
			if uerr != nil {
				writeOnzokuError(w, http.StatusInternalServerError, "failed to look up user")
				return
			}
			if u == nil {
				continue
			}
			if err := s.store.Playlists.RemoveSmartPlaylistAllowedUser(ctx, sp.ID, u.ID); err != nil {
				writeOnzokuError(w, http.StatusInternalServerError, "failed to update allowed users")
				return
			}
		}
	}

	collabs, err := s.store.Playlists.GetSmartPlaylistCollaborators(ctx, sp.ID)
	if err != nil {
		writeOnzokuError(w, http.StatusInternalServerError, "failed to load collaborators")
		return
	}
	if collabs == nil {
		collabs = []db.PlaylistCollaborator{}
	}
	allowed := make([]string, len(collabs))
	for i, c := range collabs {
		allowed[i] = c.Username
	}

	respBody := map[string]any{
		"playlistId":    plID,
		"allowedUser":   allowed,
		"collaborators": collabs,
		"role":          "owner",
	}
	if plAPI, evalErr := s.smartPlaylistSummaryToAPI(ctx, user.ID, sp); evalErr == nil {
		plAPI.AllowedUser = allowed
		respBody["playlist"] = plAPI
	}
	writeOnzokuJSON(w, http.StatusOK, respBody)
}
