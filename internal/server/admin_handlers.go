package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/pulsar-dt/onzoku/internal/admin"
	"github.com/pulsar-dt/onzoku/internal/config"
	"github.com/pulsar-dt/onzoku/internal/db"
	"github.com/pulsar-dt/onzoku/internal/scanner"
	"github.com/pulsar-dt/onzoku/internal/subsonic"
	"github.com/pulsar-dt/onzoku/internal/types"
)

func (s *Server) onzokuAPIKeyHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	caller := subsonic.UserFromContext(ctx)
	if caller == nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrForbidden))
		return
	}
	action, err := admin.Action(r.Form.Get("action"), "create", "list", "revoke", "delete")
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		return
	}
	switch action {
	case "create":
		s.onzokuAPIKeyCreate(w, r, ctx, r.Form)
	case "list":
		filterUser := strings.TrimSpace(r.Form.Get("user"))
		if filterUser == "" {
			filterUser = strings.TrimSpace(r.Form.Get("username"))
		}
		if !caller.AdminRole {
			if filterUser != "" && filterUser != caller.Username {
				s.respondError(w, r, subsonic.NewError(subsonic.ErrForbidden))
				return
			}
			keys, err := s.store.Users.GetAPIKeysByUserID(ctx, caller.ID)
			if err != nil {
				s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
				return
			}
			items := make([]types.OnzokuAPIKey, 0, len(keys))
			for _, k := range keys {
				item := types.OnzokuAPIKey{
					ID:         k.ID,
					UserID:     k.UserID,
					User:       caller.Username,
					Name:       k.Name,
					KeyPrefix:  k.KeyPrefix,
					Scopes:     parseStoredAPIKeyScopes(k.Scopes),
					CreatedAt:  k.CreatedAt.UTC().Format(time.RFC3339),
					LastUsedIP: k.LastUsedIP,
				}
				if k.ExpiresAt.Valid {
					item.ExpiresAt = k.ExpiresAt.Time.UTC().Format(time.RFC3339)
				}
				if k.LastUsedAt.Valid {
					item.LastUsedAt = k.LastUsedAt.Time.UTC().Format(time.RFC3339)
				}
				items = append(items, item)
			}
			resp := subsonic.NewResponse(nil)
			resp.OnzokuAPIKeys = &types.OnzokuAPIKeys{APIKey: items}
			s.respond(w, r, resp)
			return
		}
		keys, err := s.store.Users.ListAllAPIKeys(ctx)
		if err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
		items := make([]types.OnzokuAPIKey, 0, len(keys))
		for _, k := range keys {
			if filterUser != "" && k.UserName != filterUser {
				continue
			}
			item := types.OnzokuAPIKey{
				ID:         k.ID,
				UserID:     k.UserID,
				User:       k.UserName,
				Name:       k.Name,
				KeyPrefix:  k.KeyPrefix,
				Scopes:     parseStoredAPIKeyScopes(k.Scopes),
				CreatedAt:  k.CreatedAt.UTC().Format(time.RFC3339),
				LastUsedIP: k.LastUsedIP,
			}
			if k.ExpiresAt.Valid {
				item.ExpiresAt = k.ExpiresAt.Time.UTC().Format(time.RFC3339)
			}
			if k.LastUsedAt.Valid {
				item.LastUsedAt = k.LastUsedAt.Time.UTC().Format(time.RFC3339)
			}
			items = append(items, item)
		}
		resp := subsonic.NewResponse(nil)
		resp.OnzokuAPIKeys = &types.OnzokuAPIKeys{APIKey: items}
		s.respond(w, r, resp)
	case "revoke", "delete":
		id := r.Form.Get("id")
		if id == "" {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
			return
		}
		if !caller.AdminRole {
			key, err := s.store.Users.GetAPIKeyByID(ctx, id)
			if err != nil {
				s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
				return
			}
			if key == nil {
				s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
				return
			}
			if key.UserID != caller.ID {
				s.respondError(w, r, subsonic.NewError(subsonic.ErrForbidden))
				return
			}
		}
		ok, err := s.store.Users.DeleteAPIKey(ctx, id)
		if err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
		if !ok {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
			return
		}
		s.clearAuthCache()
		s.invalidateSonicCache()
		s.respondOK(w, r)
	}
}

func (s *Server) onzokuAPIKeyCreate(w http.ResponseWriter, r *http.Request, ctx context.Context, q url.Values) {
	caller := subsonic.UserFromContext(ctx)
	if caller == nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrForbidden))
		return
	}
	name := q.Get("name")
	if name == "" {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		return
	}
	username := strings.TrimSpace(q.Get("user"))
	if username == "" {
		username = strings.TrimSpace(q.Get("username"))
	}
	if username == "" {
		username = caller.Username
	}
	if username == "" {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		return
	}
	if !caller.AdminRole && username != caller.Username {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrForbidden))
		return
	}
	user, err := s.store.Users.GetUserByUsername(ctx, username)
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	if user == nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
		return
	}
	expires, hasExpiry, err := admin.ParseExpiry(q.Get("expires"))
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		return
	}
	scopes, err := parseAPIKeyScopesInput(q)
	if err != nil {
		s.respondError(w, r, &types.Error{
			Code:    subsonic.ErrMissingParameter,
			Message: err.Error(),
			HelpURL: subsonic.HelpURL,
		})
		return
	}
	if !caller.AdminRole {
		for _, sc := range scopes {
			if sc == ScopeAdmin {
				s.respondError(w, r, subsonic.NewError(subsonic.ErrForbidden))
				return
			}
		}
	}
	plain, err := admin.GenerateKey()
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	prefix := apiKeyDisplayPrefix(plain)
	now := time.Now()
	key := &db.APIKeyModel{
		ID:         subsonic.GenerateID(),
		UserID:     user.ID,
		Name:       name,
		APIKeyHash: subsonic.HashAPIKey(plain),
		KeyPrefix:  prefix,
		Scopes:     formatStoredAPIKeyScopes(scopes),
		CreatedAt:  now,
	}
	if hasExpiry {
		key.ExpiresAt.Valid = true
		key.ExpiresAt.Time = expires
	}
	if err := s.store.Users.CreateAPIKey(ctx, key); err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	item := types.OnzokuAPIKey{
		ID:        key.ID,
		UserID:    user.ID,
		User:      username,
		Name:      name,
		Key:       plain,
		KeyPrefix: prefix,
		Scopes:    scopes,
		CreatedAt: now.UTC().Format(time.RFC3339),
	}
	if hasExpiry {
		item.ExpiresAt = expires.UTC().Format(time.RFC3339)
	}
	resp := subsonic.NewResponse(nil)
	resp.OnzokuAPIKeys = &types.OnzokuAPIKeys{APIKey: []types.OnzokuAPIKey{item}}
	s.respond(w, r, resp)
}

func (s *Server) onzokuScanHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)
	action, err := admin.Action(r.Form.Get("action"), "status", "trigger", "pause", "force")
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		return
	}
	libID, err := admin.OptionalID(r.Form.Get("libraryId"))
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		return
	}
	if user != nil && !user.AdminRole {
		switch action {
		case "status", "trigger", "pause":
			s.respondError(w, r, subsonic.NewError(subsonic.ErrForbidden))
			return
		case "force":
			own, e := s.store.Core.GetLibraryOwnedBy(ctx, user.ID)
			if e != nil || libID == 0 || libID != own {
				s.respondError(w, r, subsonic.NewError(subsonic.ErrForbidden))
				return
			}
		}
	}
	switch action {
	case "trigger":
		_, _, err = s.scanner.Trigger(ctx, libID)
	case "pause":
		_, err = s.scanner.Pause(ctx, libID)
	case "force":
		_, _, err = s.scanner.Force(ctx, libID)
	}
	if err != nil {
		if errors.Is(err, scanner.ErrLibraryUnknown) {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
		} else {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		}
		return
	}
	s.onzokuScanStatus(w, r, ctx)
}

func (s *Server) onzokuScanStatus(w http.ResponseWriter, r *http.Request, ctx context.Context) {
	libs, err := s.store.Core.GetAllLibraries(ctx)
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	if c := subsonic.UserFromContext(ctx); c != nil && !c.AdminRole {
		kept := libs[:0]
		for _, l := range libs {
			if l.UserID == c.ID {
				kept = append(kept, l)
			}
		}
		libs = kept
	}
	rows, err := s.store.Scanner.LatestPerLibrary(ctx)
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	byLibrary := make(map[int]*db.ScanRecord, len(rows))
	for i := range rows {
		byLibrary[rows[i].LibraryID] = &rows[i]
	}

	var (
		anyScanning, anyPaused   bool
		aggrProcessed, aggrTotal int
		lastScan                 string
	)
	items := make([]types.OnzokuLibraryScan, 0, len(libs))
	for _, l := range libs {
		item := types.OnzokuLibraryScan{
			LibraryID: l.ID,
			Name:      l.Name,
			Path:      l.Path,
			State:     "idle",
		}
		if row, ok := byLibrary[l.ID]; ok {
			switch row.Status {
			case "scanning":
				item.State = "scanning"
				anyScanning = true
			case "paused":
				item.State = "paused"
				anyPaused = true
			}
			item.Phase = row.Phase
			item.Processed = row.Processed
			item.Total = row.Total
			if len(row.ErrorsJSON) > 0 {
				var errs []string
				if err := json.Unmarshal(row.ErrorsJSON, &errs); err == nil {
					item.Errors = errs
				}
			}
			if item.State == "scanning" || item.State == "paused" {
				aggrProcessed += row.Processed
				aggrTotal += row.Total
			}
		}
		if !l.LastScanAt.IsZero() && l.LastScanAt.Year() > 1 {
			ts := l.LastScanAt.UTC().Format(time.RFC3339)
			item.LastScan = ts
			if ts > lastScan {
				lastScan = ts
			}
		}
		items = append(items, item)
	}

	resp := subsonic.NewResponse(nil)
	resp.OnzokuScan = &types.OnzokuScan{
		Scanning:  anyScanning,
		Paused:    anyPaused,
		Processed: aggrProcessed,
		Total:     aggrTotal,
		LastScan:  lastScan,
		Libraries: items,
	}
	s.respond(w, r, resp)
}

func (s *Server) onzokuServerHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	info := &types.OnzokuServerInfo{
		Version:   subsonic.Version,
		GitCommit: subsonic.GitCommit,
		BuildDate: subsonic.BuildDate,
		StartedAt: s.startedAt.UTC().Format(time.RFC3339),
		UptimeSec: int64(time.Since(s.startedAt) / time.Second),
	}
	q := s.store.DB()
	switch s.config.DBEngine {
	case config.DBPostgres:
		info.DB.Engine = config.DBPostgres
		if err := q.QueryRowContext(ctx, `SELECT pg_database_size(current_database())`).Scan(&info.DB.SizeBytes); err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
		if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM search_index WHERE item_type = 'track'`).Scan(&info.DB.FTSRows); err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
		if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM media_file`).Scan(&info.DB.MediaFiles); err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
		var nullVectors int64
		if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM search_index WHERE tv IS NULL`).Scan(&nullVectors); err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
		info.DB.FTSHealthy = nullVectors == 0
	default:
		info.DB.Engine = config.DBSQLite
		if fi, err := os.Stat(s.config.DBPath()); err == nil {
			info.DB.SizeBytes = fi.Size()
		}
		if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM search_index WHERE item_type = 'track'`).Scan(&info.DB.FTSRows); err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
		if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM media_file`).Scan(&info.DB.MediaFiles); err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
		info.DB.FTSHealthy = info.DB.FTSRows == info.DB.MediaFiles
	}

	path := s.config.FFmpegPath
	if path != "" {
		info.FFmpeg.Path = path
		fctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		out, err := exec.CommandContext(fctx, path, "-version").Output()
		if err == nil {
			info.FFmpeg.Present = true
			line := string(out)
			if i := strings.IndexByte(line, '\n'); i >= 0 {
				line = line[:i]
			}
			info.FFmpeg.Version = strings.TrimSpace(line)
		}
	}

	libs, err := s.store.Core.GetAllLibraries(ctx)
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	info.Libraries.Count = len(libs)
	for _, l := range libs {
		info.Libraries.Songs += l.TotalSongs
		info.Libraries.Albums += l.TotalAlbums
		info.Libraries.Artists += l.TotalArtists
		info.Libraries.SizeBytes += l.TotalSize
		info.Libraries.DurationSec += l.TotalDuration
	}

	resp := subsonic.NewResponse(nil)
	resp.OnzokuServerInfo = info
	s.respond(w, r, resp)
}

func (s *Server) onzokuLogsHandler(w http.ResponseWriter, r *http.Request) {
	q := r.Form
	query, err := admin.ParseLogsQuery(q.Get("level"), q.Get("q"), q.Get("after"), q.Get("limit"))
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		return
	}
	ring := s.logger.Ring()
	entries := ring.Entries()
	filtered, next := admin.FilterEntries(entries, query)
	items := make([]types.OnzokuLogEntry, 0, len(filtered))
	for _, e := range filtered {
		items = append(items, types.OnzokuLogEntry{
			Seq:   e.Seq,
			Time:  e.Time.UTC().Format(time.RFC3339),
			Level: e.Level.String(),
			Line:  e.Line,
		})
	}
	resp := subsonic.NewResponse(nil)
	resp.OnzokuLogEntries = &types.OnzokuLogEntries{
		Next:     next,
		Count:    len(entries),
		Capacity: ring.Capacity(),
		Entries:  items,
	}
	s.respond(w, r, resp)
}

func (s *Server) onzokuLogsDownloadHandler(w http.ResponseWriter, r *http.Request) {
	entries := s.logger.Ring().Entries()
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="onzoku.log"`)
	_, _ = w.Write([]byte(admin.FormatDownload(entries)))
}

const maxTranscodeBitRate = 1024

func validProfileBitRate(format string, bitrate int) bool {
	if format == "flac" {
		return bitrate == 0
	}
	return bitrate > 0 && bitrate <= maxTranscodeBitRate
}

func (s *Server) onzokuTranscodeProfileHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	q := r.Form
	action, err := admin.Action(q.Get("action"),
		"list", "create", "update", "delete", "setOverride", "clearOverride")
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		return
	}
	caller := subsonic.UserFromContext(ctx)
	isAdmin := caller != nil && caller.AdminRole
	if action != "list" && !isAdmin {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrForbidden))
		return
	}
	switch action {
	case "list":
		profiles, err := s.store.Transcode.ListAllProfiles(ctx)
		if err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
		items := make([]types.OnzokuTranscodeProfile, 0, len(profiles))
		for _, p := range profiles {
			if !isAdmin && !p.Enabled {
				continue
			}
			items = append(items, types.OnzokuTranscodeProfile{
				ID:      p.ID,
				Format:  p.Format,
				BitRate: p.BitRate,
				Builtin: p.Builtin,
				Enabled: p.Enabled,
			})
		}
		var prefsOut *types.OnzokuTranscodePrefs
		if isAdmin {
			prefs, err := s.store.Transcode.ListPrefs(ctx)
			if err != nil {
				s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
				return
			}
			prefItems := make([]types.OnzokuTranscodePref, 0, len(prefs))
			for _, p := range prefs {
				prefItems = append(prefItems, types.OnzokuTranscodePref{
					UserID:  p.UserID,
					User:    p.UserName,
					Client:  p.Client,
					Format:  p.Format,
					BitRate: p.BitRate,
				})
			}
			prefsOut = &types.OnzokuTranscodePrefs{Pref: prefItems}
		}
		resp := subsonic.NewResponse(nil)
		resp.OnzokuTranscodeProfiles = &types.OnzokuTranscodeProfiles{
			Profiles: items,
			Prefs:    prefsOut,
		}
		s.respond(w, r, resp)

	case "create":
		format := q.Get("format")
		if format == "" || !admin.ValidFormat(format) {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
			return
		}
		bitrate, err := admin.BitRate(q.Get("bitrate"))
		if err != nil || !validProfileBitRate(format, bitrate) {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
			return
		}
		id := admin.ProfileID(format, bitrate)
		if existing, _ := s.store.Transcode.GetProfile(ctx, id); existing != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
		p := &db.TranscodeProfile{ID: id, Format: format, BitRate: bitrate, Enabled: true, Builtin: false}
		if err := s.store.Transcode.CreateProfile(ctx, p); err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
		resp := subsonic.NewResponse(nil)
		resp.OnzokuTranscodeProfiles = &types.OnzokuTranscodeProfiles{
			Profiles: []types.OnzokuTranscodeProfile{{ID: id, Format: format, BitRate: bitrate, Builtin: false, Enabled: true}},
		}
		s.respond(w, r, resp)

	case "update":
		id := q.Get("id")
		if id == "" {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
			return
		}
		enabled, err := admin.Bool("enabled", q.Get("enabled"))
		if err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
			return
		}
		p, err := s.store.Transcode.GetProfile(ctx, id)
		if err != nil || p == nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
			return
		}
		if err := s.store.Transcode.SetProfileEnabled(ctx, id, enabled); err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
		s.respondOK(w, r)

	case "delete":
		id := q.Get("id")
		if id == "" {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
			return
		}
		p, err := s.store.Transcode.GetProfile(ctx, id)
		if err != nil || p == nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
			return
		}
		if p.Builtin {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
		if err := s.store.Transcode.DeleteProfile(ctx, id); err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
		s.respondOK(w, r)

	case "setOverride":
		user, code := s.onzokuResolveUser(ctx, q.Get("user"))
		if code != 0 {
			s.respondError(w, r, subsonic.NewError(code))
			return
		}
		format := q.Get("format")
		if format == "" || !admin.ValidFormat(format) {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
			return
		}
		bitrate, err := admin.BitRate(q.Get("bitrate"))
		if err != nil || bitrate > maxTranscodeBitRate || (format == "flac" && bitrate != 0) {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
			return
		}
		if format != "flac" && q.Has("bitrate") && q.Get("bitrate") != "" && bitrate <= 0 {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
			return
		}
		pref := &db.TranscodePref{UserID: user.ID, Client: q.Get("client"), Format: format, BitRate: bitrate}
		if err := s.store.Transcode.UpsertPref(ctx, pref); err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
		s.respondOK(w, r)

	case "clearOverride":
		user, code := s.onzokuResolveUser(ctx, q.Get("user"))
		if code != 0 {
			s.respondError(w, r, subsonic.NewError(code))
			return
		}
		if err := s.store.Transcode.DeletePref(ctx, user.ID, q.Get("client")); err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
		s.respondOK(w, r)
	}
}

func (s *Server) onzokuResolveUser(ctx context.Context, username string) (*db.UserModel, int) {
	caller := subsonic.UserFromContext(ctx)
	username = strings.TrimSpace(username)
	if username == "" {
		if caller != nil {
			username = caller.Username
		}
	}
	if username == "" {
		return nil, subsonic.ErrMissingParameter
	}
	if caller != nil && !caller.AdminRole && username != caller.Username {
		return nil, subsonic.ErrForbidden
	}
	user, err := s.store.Users.GetUserByUsername(ctx, username)
	if err != nil || user == nil {
		return nil, subsonic.ErrDataNotFound
	}
	if caller != nil && !caller.AdminRole && caller.ID != user.ID {
		return nil, subsonic.ErrForbidden
	}
	return user, 0
}

func (s *Server) onzokuLibraryHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	q := r.Form
	action, err := admin.Action(q.Get("action"), "list", "add", "remove", "forceRescan", "share", "unshare")
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		return
	}
	switch action {
	case "list":
		libs, err := s.store.Core.GetAllLibraries(ctx)
		if err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
		items := make([]types.OnzokuLibrary, 0, len(libs))
		ownerName := map[string]string{}
		needOwners := false
		for _, l := range libs {
			if l.UserID != "" {
				needOwners = true
			}
		}
		if needOwners {
			users, uerr := s.store.Users.GetAllUsers(ctx)
			if uerr == nil {
				for _, u := range users {
					ownerName[u.ID] = u.UserName
				}
			}
		}
		for _, l := range libs {
			item := types.OnzokuLibrary{
				ID:       l.ID,
				Name:     l.Name,
				Path:     l.Path,
				Owner:    ownerName[l.UserID],
				Songs:    l.TotalSongs,
				Albums:   l.TotalAlbums,
				Artists:  l.TotalArtists,
				Size:     l.TotalSize,
				Duration: l.TotalDuration,
				Scanning: l.FullScanInProgress,
			}
			if !l.LastScanAt.IsZero() && l.LastScanAt.Year() > 1 {
				item.LastScan = l.LastScanAt.UTC().Format(time.RFC3339)
			}
			items = append(items, item)
		}
		resp := subsonic.NewResponse(nil)
		resp.OnzokuLibraries = &types.OnzokuLibraries{Library: items}
		s.respond(w, r, resp)

	case "add":
		path := q.Get("path")
		if path == "" || !filepath.IsAbs(path) {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
			return
		}
		abs, err := filepath.Abs(path)
		if err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
			return
		}
		fi, err := os.Stat(abs)
		if err != nil || !fi.IsDir() {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
			return
		}
		libs, err := s.store.Core.GetAllLibraries(ctx)
		if err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
		for _, l := range libs {
			if l.Path == abs {
				s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
				return
			}
		}
		id, err := s.store.Scanner.UpsertLibrary(ctx, filepath.Base(abs), abs)
		if err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
		users, err := s.store.Users.GetAllUsers(ctx)
		if err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
		for _, u := range users {
			if err := s.store.Users.GrantLibraryAccess(ctx, u.ID, id); err != nil {
				s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
				return
			}
		}
		s.ensureSonicCache().InvalidateAll()
		s.clearAuthCache()
		lib, err := s.store.Core.GetLibrary(ctx, id)
		if err != nil || lib == nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
		s.addWatchTarget(id, abs)
		resp := subsonic.NewResponse(nil)
		resp.OnzokuLibraries = &types.OnzokuLibraries{Library: []types.OnzokuLibrary{
			{ID: lib.ID, Name: lib.Name, Path: lib.Path, Scanning: lib.FullScanInProgress},
		}}
		s.respond(w, r, resp)

	case "remove":
		id, err := admin.RequiredID(q.Get("id"))
		if err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
			return
		}
		lib, err := s.store.Core.GetLibrary(ctx, id)
		if err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
		if lib == nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
			return
		}
		err = s.store.ExecTx(ctx, func(ts *db.Store) error {
			if e := ts.Core.DeleteLibraryContent(ctx, id); e != nil {
				return e
			}
			e := ts.Core.DeleteLibrary(ctx, id)
			return e
		})
		if err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
		s.clearAuthCache()
		s.invalidateSonicCache()
		s.respondOK(w, r)

	case "share", "unshare":
		id, err := admin.RequiredID(q.Get("id"))
		if err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
			return
		}
		lib, err := s.store.Core.GetLibrary(ctx, id)
		if err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
		if lib == nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
			return
		}
		if err := s.setLibraryGlobal(ctx, id, lib.UserID, action == "share"); err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
		s.clearAuthCache()
		s.invalidateSonicCache()
		s.respondOK(w, r)

	case "forceRescan":
		id, err := admin.RequiredID(q.Get("id"))
		if err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
			return
		}
		_, _, err = s.scanner.Force(ctx, id)
		if err != nil {
			if errors.Is(err, scanner.ErrLibraryUnknown) {
				s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
			} else {
				s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			}
			return
		}
		s.onzokuScanStatus(w, r, ctx)
	}
}

func (s *Server) lyricsTraceHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)
	if user == nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrForbidden))
		return
	}
	id := r.Form.Get("id")
	if id == "" {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		return
	}
	track, err := s.store.Tracks.GetTrack(ctx, user.ID, id)
	if err != nil || track == nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
		return
	}
	if !s.canUserAccessTrack(ctx, user, track) {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrForbidden))
		return
	}
	s.ensureTrackLyrics(ctx, user.ID, track)
	enhanced := r.Form.Get("enhanced") == "true"
	skipStored := r.Form.Get("enhancedSource") == "provider"
	live := r.Form.Get("live") == "true"
	allProviders := r.Form.Get("all") == "true"
	if live || allProviders {
		ctx = ctxWithLyricTrace(ctx, lyricTraceOptions{
			SkipCache:    live,
			AllProviders: allProviders,
		})
	}
	_, _, _, src := s.resolveLyrics(ctx, track.Artist, track.Title, track.Album, track, enhanced, skipStored)
	step := make([]types.OnzokuLyricsStep, 0, len(src.Steps))
	for _, st := range src.Steps {
		step = append(step, types.OnzokuLyricsStep{Provider: st.Provider, Consulted: st.Consulted, Outcome: st.Outcome, Rank: st.Rank, Detail: st.Detail})
	}
	timing := src.timing()
	if timing == "-" {
		timing = ""
	}
	response := subsonic.NewResponse(nil)
	response.OnzokuLyricsTrace = &types.OnzokuLyricsTrace{
		ID:     track.ID,
		Title:  track.Title,
		Artist: track.Artist,
		Winner: src.Source,
		Timing: timing,
		Cached: src.Cached,
		Ref:    src.Ref,
		Step:   step,
	}
	s.respond(w, r, response)
}

func (s *Server) getLyricProvidersHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)
	raw, err := s.store.Users.GetUserProp(ctx, user.ID, lyricPropKey)
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	allowByModel, err := s.getUserAllowByModel(ctx, user.ID)
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	s.respondLyricProviders(w, r, normalizeLyricPrefs(raw), allowByModel)
}

func (s *Server) setLyricProvidersHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)
	spec := strings.TrimSpace(r.Form.Get("providers"))
	rawAllow := strings.TrimSpace(r.Form.Get("allowByModel"))
	if spec == "" && rawAllow == "" {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		return
	}

	var (
		hasAllowByModel bool
		allowByModel    bool
	)
	if rawAllow != "" {
		switch strings.ToLower(rawAllow) {
		case "true", "1":
			allowByModel = true
		case "false", "0":
			allowByModel = false
		default:
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
		hasAllowByModel = true
	}

	var rows []types.OnzokuLyricProvider
	if spec != "" {
		rows = make([]types.OnzokuLyricProvider, 0, len(lyricPrefCatalog))
		seen := make(map[string]bool, len(lyricPrefCatalog))
		for _, tok := range strings.Split(spec, ",") {
			tok = strings.TrimSpace(tok)
			if tok == "" {
				continue
			}
			enabled := true
			if strings.HasPrefix(tok, "off:") {
				enabled = false
				tok = strings.TrimSpace(strings.TrimPrefix(tok, "off:"))
			}
			prov := tok
			qual := ""
			if idx := strings.LastIndex(tok, ":"); idx > 0 {
				prov = strings.TrimSpace(tok[:idx])
				qual = strings.TrimSpace(tok[idx+1:])
			}
			if prov == "qq" {
				prov = "netease"
			}
			if qual != "" {
				key := lyricPrefKeyName(prov, qual)
				if seen[key] || !isValidLyricPref(prov, qual) {
					s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
					return
				}
				seen[key] = true
				rows = append(rows, types.OnzokuLyricProvider{Provider: prov, Enabled: enabled, Order: len(rows), Quality: qual})
				continue
			}
			tiers := expandLegacyProvider(prov)
			if len(tiers) == 0 {
				s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
				return
			}
			addedAny := false
			for _, q := range tiers {
				key := lyricPrefKeyName(prov, q)
				if seen[key] {
					continue
				}
				seen[key] = true
				addedAny = true
				rows = append(rows, types.OnzokuLyricProvider{Provider: prov, Enabled: enabled, Order: len(rows), Quality: q})
			}
			if !addedAny {
				s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
				return
			}
		}
		if len(rows) == 0 {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
			return
		}
		raw, err := json.Marshal(rows)
		if err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
		if err := s.store.Users.SetUserProp(ctx, user.ID, lyricPropKey, string(raw)); err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
	} else {
		raw, err := s.store.Users.GetUserProp(ctx, user.ID, lyricPropKey)
		if err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
		rows = normalizeLyricPrefs(raw)
	}

	if hasAllowByModel {
		if err := s.setUserAllowByModel(ctx, user.ID, allowByModel); err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
	} else {
		var err error
		allowByModel, err = s.getUserAllowByModel(ctx, user.ID)
		if err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
	}
	s.respondLyricProviders(w, r, rows, allowByModel)
}

func (s *Server) respondLyricProviders(w http.ResponseWriter, r *http.Request, rows []types.OnzokuLyricProvider, allowByModel bool) {
	response := subsonic.NewResponse(nil)
	response.OnzokuLyricProviders = &types.OnzokuLyricProviders{
		AllowByModel: allowByModel,
		Provider:     rows,
	}
	s.respond(w, r, response)
}

func (s *Server) onzokuTranscodeStatsHandler(w http.ResponseWriter, r *http.Request) {
	stats := &types.OnzokuTranscodeStats{}
	if t := s.transcoder; t != nil {
		stats.FFmpegReady = t.ffmpegReady()
		stats.FFmpegPath = t.ffmpeg
		stats.CacheDir = t.dir
		stats.MaxBytes = t.budget
		stats.MaxConcurrent = cap(t.sem)
		if t.dir != "" {
			if entries, err := os.ReadDir(t.dir); err == nil {
				for _, e := range entries {
					if e.IsDir() || strings.HasSuffix(e.Name(), ".tmp") {
						continue
					}
					if info, err := e.Info(); err == nil {
						stats.FileCount++
						stats.SizeBytes += info.Size()
					}
				}
			}
		}
	}
	resp := subsonic.NewResponse(nil)
	resp.OnzokuTranscodeStats = stats
	s.respond(w, r, resp)
}

func (s *Server) onzokuTranscodeClearHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		s.respondError(w, r, &types.Error{
			Code:    subsonic.ErrGeneric,
			Message: "Method not allowed",
			HelpURL: subsonic.HelpURL,
		})
		return
	}
	removed := 0
	if t := s.transcoder; t != nil && t.dir != "" {
		t.evictMu.Lock()
		if entries, err := os.ReadDir(t.dir); err == nil {
			for _, e := range entries {
				if e.IsDir() || strings.HasSuffix(e.Name(), ".tmp") {
					continue
				}
				if err := os.Remove(filepath.Join(t.dir, e.Name())); err == nil {
					removed++
				}
			}
		}
		t.evictMu.Unlock()
	}
	resp := subsonic.NewResponse(nil)
	resp.OnzokuTranscodeClear = &types.OnzokuTranscodeClear{Removed: removed}
	s.respond(w, r, resp)
}
