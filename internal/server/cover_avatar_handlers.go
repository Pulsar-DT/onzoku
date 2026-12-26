package server

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/pulsar-dt/onzoku/internal/subsonic"
	"github.com/pulsar-dt/onzoku/internal/types"
)

const (
	maxCoverArtUploadBytes = 10 << 20 // 10 MiB
	maxAvatarUploadBytes   = 5 << 20  // 5 MiB
)

// detectAllowedImageExt validates image bytes strictly by magic header (JPEG/PNG/WebP)
// and safe decodable dimensions.
func detectAllowedImageExt(data []byte) (string, bool) {
	var ext string
	switch {
	case len(data) >= 3 && data[0] == 0xFF && data[1] == 0xD8 && data[2] == 0xFF:
		ext = ".jpg"
	case len(data) >= 8 && bytes.Equal(data[:8], []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}):
		ext = ".png"
	case len(data) >= 12 && string(data[0:4]) == "RIFF" && string(data[8:12]) == "WEBP":
		ext = ".webp"
	default:
		return "", false
	}
	if !isSafeCoverDimensions(data) {
		return "", false
	}
	return ext, true
}

func readUploadedImageBytes(r *http.Request, maxBytes int64) ([]byte, *types.Error) {
	if r == nil {
		return nil, subsonic.NewError(subsonic.ErrMissingParameter)
	}
	ct := strings.ToLower(r.Header.Get("Content-Type"))
	if strings.HasPrefix(ct, "multipart/form-data") {
		if r.MultipartForm == nil {
			if err := r.ParseMultipartForm(4 << 20); err != nil {
				var maxErr *http.MaxBytesError
				if errors.As(err, &maxErr) {
					e := subsonic.NewError(subsonic.ErrGeneric)
					e.Message = "image exceeds maximum allowed size"
					return nil, e
				}
				return nil, subsonic.NewError(subsonic.ErrMissingParameter)
			}
		}
		if r.MultipartForm != nil {
			defer func() { _ = r.MultipartForm.RemoveAll() }()
		}
		for _, field := range []string{"file", "image", "cover"} {
			f, _, err := r.FormFile(field)
			if err != nil {
				continue
			}
			defer func() { _ = f.Close() }()
			data, rerr := io.ReadAll(io.LimitReader(f, maxBytes+1))
			if rerr != nil {
				return nil, subsonic.NewError(subsonic.ErrGeneric)
			}
			if int64(len(data)) > maxBytes {
				e := subsonic.NewError(subsonic.ErrGeneric)
				e.Message = "image exceeds maximum allowed size"
				return nil, e
			}
			if len(data) == 0 {
				return nil, subsonic.NewError(subsonic.ErrMissingParameter)
			}
			return data, nil
		}
		return nil, subsonic.NewError(subsonic.ErrMissingParameter)
	}

	if r.Body == nil {
		return nil, subsonic.NewError(subsonic.ErrMissingParameter)
	}
	data, err := io.ReadAll(io.LimitReader(r.Body, maxBytes+1))
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			e := subsonic.NewError(subsonic.ErrGeneric)
			e.Message = "image exceeds maximum allowed size"
			return nil, e
		}
		return nil, subsonic.NewError(subsonic.ErrGeneric)
	}
	if int64(len(data)) > maxBytes {
		e := subsonic.NewError(subsonic.ErrGeneric)
		e.Message = "image exceeds maximum allowed size"
		return nil, e
	}
	if len(data) == 0 {
		return nil, subsonic.NewError(subsonic.ErrMissingParameter)
	}
	return data, nil
}

type coverArtTarget struct {
	subdir   string
	prefix   string
	entityID string
}

func (s *Server) resolveCoverArtTarget(ctx context.Context, user *types.User, rawID string) (*coverArtTarget, *types.Error) {
	id := strings.TrimSpace(rawID)
	if id == "" {
		return nil, subsonic.NewError(subsonic.ErrMissingParameter)
	}

	checkAlbum := func(aid string) (*coverArtTarget, *types.Error) {
		if idx := strings.Index(aid, "_"); idx != -1 {
			aid = aid[:idx]
		}
		if !isValidPlaylistCoverID(aid) {
			return nil, subsonic.NewError(subsonic.ErrDataNotFound)
		}
		al, err := s.store.Albums.GetAlbum(ctx, user.ID, aid)
		if err != nil {
			return nil, subsonic.NewError(subsonic.ErrGeneric)
		}
		if al == nil && user.AdminRole {
			al, err = s.store.Albums.GetAlbumRow(ctx, aid)
			if err != nil {
				return nil, subsonic.NewError(subsonic.ErrGeneric)
			}
		}
		if al == nil {
			return nil, subsonic.NewError(subsonic.ErrDataNotFound)
		}
		return &coverArtTarget{subdir: "albums", prefix: "al-", entityID: al.ID}, nil
	}

	checkArtist := func(arid string) (*coverArtTarget, *types.Error) {
		if idx := strings.Index(arid, "_"); idx != -1 {
			arid = arid[:idx]
		}
		if !isValidPlaylistCoverID(arid) {
			return nil, subsonic.NewError(subsonic.ErrDataNotFound)
		}
		ar, err := s.store.Artists.GetArtist(ctx, user.ID, arid)
		if err != nil {
			return nil, subsonic.NewError(subsonic.ErrGeneric)
		}
		if ar == nil && user.AdminRole {
			ar, err = s.store.Artists.GetArtistByID(ctx, arid)
			if err != nil {
				return nil, subsonic.NewError(subsonic.ErrGeneric)
			}
		}
		if ar == nil {
			return nil, subsonic.NewError(subsonic.ErrDataNotFound)
		}
		return &coverArtTarget{subdir: "artists", prefix: "ar-", entityID: ar.ID}, nil
	}

	checkPlaylist := func(plID string) (*coverArtTarget, *types.Error) {
		if !isValidPlaylistCoverID(plID) {
			return nil, subsonic.NewError(subsonic.ErrDataNotFound)
		}
		pl, err := s.store.Playlists.GetPlaylist(ctx, plID)
		if err != nil {
			return nil, subsonic.NewError(subsonic.ErrGeneric)
		}
		if pl == nil {
			return nil, subsonic.NewError(subsonic.ErrDataNotFound)
		}
		if !user.AdminRole && pl.OwnerID != user.ID {
			return nil, subsonic.NewError(subsonic.ErrForbidden)
		}
		return &coverArtTarget{subdir: "playlists", prefix: "pl-", entityID: pl.ID}, nil
	}

	switch {
	case strings.HasPrefix(id, "al-"):
		return checkAlbum(strings.TrimPrefix(id, "al-"))
	case strings.HasPrefix(id, "ar-"):
		return checkArtist(strings.TrimPrefix(id, "ar-"))
	case strings.HasPrefix(id, "pl-"):
		return checkPlaylist(strings.TrimPrefix(id, "pl-"))
	}

	// Raw entity ID without prefix: resolve playlist -> album -> artist.
	if pl, err := s.store.Playlists.GetPlaylist(ctx, id); err == nil && pl != nil {
		if !user.AdminRole && pl.OwnerID != user.ID {
			return nil, subsonic.NewError(subsonic.ErrForbidden)
		}
		if !isValidPlaylistCoverID(pl.ID) {
			return nil, subsonic.NewError(subsonic.ErrDataNotFound)
		}
		return &coverArtTarget{subdir: "playlists", prefix: "pl-", entityID: pl.ID}, nil
	}
	if al, err := s.store.Albums.GetAlbum(ctx, user.ID, id); err == nil && al != nil {
		if !isValidPlaylistCoverID(al.ID) {
			return nil, subsonic.NewError(subsonic.ErrDataNotFound)
		}
		return &coverArtTarget{subdir: "albums", prefix: "al-", entityID: al.ID}, nil
	}
	if user.AdminRole {
		if al, err := s.store.Albums.GetAlbumRow(ctx, id); err == nil && al != nil {
			if !isValidPlaylistCoverID(al.ID) {
				return nil, subsonic.NewError(subsonic.ErrDataNotFound)
			}
			return &coverArtTarget{subdir: "albums", prefix: "al-", entityID: al.ID}, nil
		}
	}
	if ar, err := s.store.Artists.GetArtist(ctx, user.ID, id); err == nil && ar != nil {
		if !isValidPlaylistCoverID(ar.ID) {
			return nil, subsonic.NewError(subsonic.ErrDataNotFound)
		}
		return &coverArtTarget{subdir: "artists", prefix: "ar-", entityID: ar.ID}, nil
	}
	if user.AdminRole {
		if ar, err := s.store.Artists.GetArtistByID(ctx, id); err == nil && ar != nil {
			if !isValidPlaylistCoverID(ar.ID) {
				return nil, subsonic.NewError(subsonic.ErrDataNotFound)
			}
			return &coverArtTarget{subdir: "artists", prefix: "ar-", entityID: ar.ID}, nil
		}
	}
	return nil, subsonic.NewError(subsonic.ErrDataNotFound)
}

func (s *Server) removeCustomEntityCovers(subdir, prefix, entityID string) error {
	if !isValidPlaylistCoverID(entityID) || s.config == nil || s.config.DataDir == "" {
		return nil
	}
	dir := filepath.Clean(filepath.Join(s.config.DataDir, "covers", subdir))
	for _, ext := range customCoverExts {
		p := filepath.Clean(filepath.Join(dir, prefix+entityID+ext))
		rel, err := filepath.Rel(dir, p)
		if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
			continue
		}
		if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return nil
}

func (s *Server) removeCustomAvatars(username string) error {
	if !isValidAvatarUsername(username) || s.config == nil || s.config.DataDir == "" {
		return nil
	}
	dir := filepath.Clean(filepath.Join(s.config.DataDir, "avatars"))
	for _, ext := range avatarExts {
		p := filepath.Clean(filepath.Join(dir, username+ext))
		rel, err := filepath.Rel(dir, p)
		if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
			continue
		}
		if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return nil
}

func (s *Server) onzokuSetCoverArtHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost && r.Method != http.MethodPut {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)
	if !user.AdminRole && !subsonic.HasPermission(user, subsonic.PermCoverArt) {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrForbidden))
		return
	}

	target, subErr := s.resolveCoverArtTarget(ctx, user, r.Form.Get("id"))
	if subErr != nil {
		s.respondError(w, r, subErr)
		return
	}

	data, imgErr := readUploadedImageBytes(r, maxCoverArtUploadBytes)
	if imgErr != nil {
		s.respondError(w, r, imgErr)
		return
	}
	ext, ok := detectAllowedImageExt(data)
	if !ok {
		e := subsonic.NewError(subsonic.ErrGeneric)
		e.Message = "unsupported or invalid image format (expected JPEG, PNG, or WebP)"
		s.respondError(w, r, e)
		return
	}

	dir := filepath.Clean(filepath.Join(s.config.DataDir, "covers", target.subdir))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	dstPath := filepath.Clean(filepath.Join(dir, target.prefix+target.entityID+ext))
	rel, err := filepath.Rel(dir, dstPath)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}

	if err := s.removeCustomEntityCovers(target.subdir, target.prefix, target.entityID); err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	if err := writeFileAtomic(dstPath, data, 0o644); err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}

	s.invalidateCoverCachePrefix(target.prefix + target.entityID)
	if s.cache != nil {
		s.cache.ClearMetadata()
	}
	s.respondOK(w, r)
}

func (s *Server) onzokuDeleteCoverArtHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodDelete && r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)
	if !user.AdminRole && !subsonic.HasPermission(user, subsonic.PermCoverArt) {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrForbidden))
		return
	}

	target, subErr := s.resolveCoverArtTarget(ctx, user, r.Form.Get("id"))
	if subErr != nil {
		s.respondError(w, r, subErr)
		return
	}

	if err := s.removeCustomEntityCovers(target.subdir, target.prefix, target.entityID); err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}

	s.invalidateCoverCachePrefix(target.prefix + target.entityID)
	if s.cache != nil {
		s.cache.ClearMetadata()
	}
	s.respondOK(w, r)
}

func (s *Server) resolveAvatarTargetUser(ctx context.Context, me *types.User, rawUsername string) (string, *types.Error) {
	target := strings.TrimSpace(rawUsername)
	if target == "" {
		target = me.Username
	}
	if !me.AdminRole && target != me.Username {
		return "", subsonic.NewError(subsonic.ErrForbidden)
	}
	if !isValidAvatarUsername(target) {
		return "", subsonic.NewError(subsonic.ErrMissingParameter)
	}
	u, err := s.store.Users.GetUserByUsername(ctx, target)
	if err != nil {
		return "", subsonic.NewError(subsonic.ErrGeneric)
	}
	if u == nil {
		return "", subsonic.NewError(subsonic.ErrDataNotFound)
	}
	return u.UserName, nil
}

func (s *Server) touchAvatarChanged(ctx context.Context, username string) {
	if u, err := s.store.Users.GetUserByUsername(ctx, username); err == nil && u != nil {
		u.AvatarLastChanged = sql.NullTime{Time: time.Now().UTC(), Valid: true}
		_ = s.store.Users.UpdateUser(ctx, u)
	}
	if s.cache != nil {
		s.cache.Auth.Delete("auth:user:" + username)
		s.cache.Auth.Delete("api_user:" + username)
	}
}

func (s *Server) onzokuSetAvatarHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost && r.Method != http.MethodPut {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	ctx := r.Context()
	me := subsonic.UserFromContext(ctx)

	targetUser, subErr := s.resolveAvatarTargetUser(ctx, me, r.Form.Get("username"))
	if subErr != nil {
		s.respondError(w, r, subErr)
		return
	}

	data, imgErr := readUploadedImageBytes(r, maxAvatarUploadBytes)
	if imgErr != nil {
		s.respondError(w, r, imgErr)
		return
	}
	ext, ok := detectAllowedImageExt(data)
	if !ok {
		e := subsonic.NewError(subsonic.ErrGeneric)
		e.Message = "unsupported or invalid image format (expected JPEG, PNG, or WebP)"
		s.respondError(w, r, e)
		return
	}

	avatarsDir := filepath.Clean(filepath.Join(s.config.DataDir, "avatars"))
	if err := os.MkdirAll(avatarsDir, 0o755); err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	dstPath := filepath.Clean(filepath.Join(avatarsDir, targetUser+ext))
	rel, err := filepath.Rel(avatarsDir, dstPath)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}

	if err := s.removeCustomAvatars(targetUser); err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	if err := writeFileAtomic(dstPath, data, 0o644); err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}

	s.touchAvatarChanged(ctx, targetUser)
	s.respondOK(w, r)
}

func (s *Server) onzokuDeleteAvatarHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodDelete && r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	ctx := r.Context()
	me := subsonic.UserFromContext(ctx)

	targetUser, subErr := s.resolveAvatarTargetUser(ctx, me, r.Form.Get("username"))
	if subErr != nil {
		s.respondError(w, r, subErr)
		return
	}

	if err := s.removeCustomAvatars(targetUser); err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}

	s.touchAvatarChanged(ctx, targetUser)
	s.respondOK(w, r)
}

func (s *Server) apiCoverArtHandler(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodPost, http.MethodPut:
		s.onzokuSetCoverArtHandler(w, r)
	case http.MethodDelete:
		s.onzokuDeleteCoverArtHandler(w, r)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func (s *Server) apiAvatarHandler(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodPost, http.MethodPut:
		s.onzokuSetAvatarHandler(w, r)
	case http.MethodDelete:
		s.onzokuDeleteAvatarHandler(w, r)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}
