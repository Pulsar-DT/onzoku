package server

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/rapidfuge/onzoku/internal/db"
	"github.com/rapidfuge/onzoku/internal/subsonic"
	"github.com/rapidfuge/onzoku/internal/transcode"
	"github.com/rapidfuge/onzoku/internal/types"
)

var discCoverID = regexp.MustCompile(`^(al-.+)-d([0-9]+)$`)

func (s *Server) streamHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)
	id := r.Form.Get("id")
	if id == "" {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		return
	}

	track, err := s.store.Tracks.GetTrack(ctx, user.ID, id)
	if err != nil {
		s.log.Warn("stream: get track", "id", id, "err", err)
	} else if track == nil {
		s.log.Debug("stream: get track (DBG no row)", "id", id, "user", user.ID)
	}
	if err == nil && track != nil {
		s.serveMedia(w, r, ctx, user, track, false)
		return
	}

	st, rerr := s.store.Extras.GetRadio(ctx, id)
	if rerr == nil && st != nil && st.StreamURL != "" {
		s.proxyRadioStream(w, r, ctx, st)
		return
	}
	s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
}

func (s *Server) proxyRadioStream(w http.ResponseWriter, r *http.Request, ctx context.Context, st *db.RadioStationModel) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, st.StreamURL, nil)
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	client := &http.Client{
		Transport: &http.Transport{
			DialContext: (&net.Dialer{Timeout: 15 * time.Second}).DialContext,
		},
	}
	up, err := client.Do(req)
	if err != nil {
		s.log.Warn("radio stream: upstream", "station", st.ID, "err", err)
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	defer up.Body.Close()
	if ct := up.Header.Get("Content-Type"); ct != "" {
		w.Header().Set("Content-Type", ct)
	}
	if _, err := io.Copy(w, up.Body); err != nil {
		s.log.Debug("radio stream: copy", "station", st.ID, "err", err)
	}
}

func (s *Server) downloadHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)
	id := r.Form.Get("id")
	if id == "" {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		return
	}

	track, err := s.store.Tracks.GetTrack(ctx, user.ID, id)
	if err != nil {
		s.log.Warn("download: get track", "id", id, "err", err)
	}
	if err != nil || track == nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
		return
	}

	s.serveFile(w, r, track.Path, filepath.Base(track.Path))
}

func (s *Server) serveMedia(w http.ResponseWriter, r *http.Request, ctx context.Context, user *types.User, track *db.TrackModel, download bool) {
	dec, err := s.resolveDecision(ctx, user, r, track)
	if err != nil {
		s.log.Warn("stream: resolve", "id", track.ID, "err", err)
		s.respondError(w, r, err)
		return
	}
	if dec.Raw {
		filename := ""
		if download {
			filename = filepath.Base(track.Path)
		}
		s.log.Debug("stream: raw", "id", track.ID, "reason", dec.Reason)
		s.serveFile(w, r, track.Path, filename)
		return
	}

	_, _, suffix, _ := transcode.ContainerFor(dec.Profile.Format)
	if download {
		base := strings.TrimSuffix(filepath.Base(track.Path), filepath.Ext(track.Path))
		w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", base+suffix))
	}

	s.log.Info("stream: transcode", "id", track.ID, "profile", dec.Profile.ID, "reason", dec.Reason)
	if err := s.serveTranscoded(w, r, track, dec.Profile); err != nil {
		s.log.Warn("stream: transcode failed", "id", track.ID, "profile", dec.Profile.ID, "err", err)
		if errors.Is(err, context.Canceled) {
			return
		}
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
	}
}

func (s *Server) getCoverArtHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)
	id := r.Form.Get("id")
	size := r.Form.Get("size")

	if id == "" {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		return
	}

	cacheKey := fmt.Sprintf("art:%s:%s", id, size)
	if imgData, ok := s.cache.Images.Get(cacheKey); ok {
		w.Header().Set("Content-Type", http.DetectContentType(imgData))
		w.Header().Set("X-Cache", "HIT")
		_, _ = w.Write(imgData)
		return
	}

	path := s.resolveCoverPath(ctx, user.ID, id, size)

	if path == "" || !s.fileExists(path) {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
		return
	}

	// TODO: Image resizing
	imgData, err := os.ReadFile(path)
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}

	s.cache.Images.Set(cacheKey, imgData)

	w.Header().Set("Content-Type", http.DetectContentType(imgData))
	w.Header().Set("X-Cache", "MISS")
	_, _ = w.Write(imgData)
}

func (s *Server) resolveCoverPath(ctx context.Context, userID, id, size string) string {
	var path string

	if strings.HasPrefix(id, "mf-") {
		tid := strings.TrimPrefix(id, "mf-")
		if idx := strings.Index(tid, "_"); idx != -1 {
			tid = tid[:idx]
		}
		track, _ := s.store.Tracks.GetTrack(ctx, userID, tid)
		if track != nil {
			path = track.EmbedArtPath
		}
	} else if m := discCoverID.FindStringSubmatch(id); m != nil {
		aid := strings.TrimPrefix(m[1], "al-")
		disc, _ := strconv.Atoi(m[2])
		path, _ = s.store.Tracks.GetDiscArtPath(ctx, aid, disc)
	} else if strings.HasPrefix(id, "al-") {
		aid := strings.TrimPrefix(id, "al-")
		if idx := strings.Index(aid, "_"); idx != -1 {
			aid = aid[:idx]
		}
		album, _ := s.store.Albums.GetAlbum(ctx, userID, aid)
		if album != nil {
			path = pickAlbumCover(album, size)
		}
	} else if strings.HasPrefix(id, "ar-") {
		arid := strings.TrimPrefix(id, "ar-")
		if idx := strings.Index(arid, "_"); idx != -1 {
			arid = arid[:idx]
		}
		artist, _ := s.store.Artists.GetArtist(ctx, userID, arid)
		if artist != nil {
			path = artist.LargeImageURL
		}
	} else if strings.HasPrefix(id, "ir-") {
		rid := strings.TrimPrefix(id, "ir-")
		st, _ := s.store.Extras.GetRadio(ctx, rid)
		if st != nil {
			path = st.CoverArtPath
		}
	}
	return path
}

func pickAlbumCover(a *db.AlbumModel, size string) string {
	n, err := strconv.Atoi(size)
	if err != nil || n <= 0 {
		return a.EmbedArtPath
	}
	var cands []string
	switch {
	case n < 220:
		cands = []string{a.SmallImageURL}
	case n < 384:
		cands = []string{a.MediumImageURL, a.SmallImageURL}
	default:
		cands = []string{a.LargeImageURL, a.MediumImageURL, a.SmallImageURL}
	}
	for _, c := range cands {
		if c != "" {
			return c
		}
	}
	return a.EmbedArtPath
}

func (s *Server) getAvatarHandler(w http.ResponseWriter, r *http.Request) {
	username := r.Form.Get("username")
	if username == "" {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		return
	}

	avatarPath := filepath.Join(s.config.DataDir, "avatars", username+".png")
	if !s.fileExists(avatarPath) {
		w.WriteHeader(http.StatusNotFound)
		return
	}

	s.serveFile(w, r, avatarPath, "")
}

func (s *Server) hlsHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id := r.Form.Get("id")
	if id == "" {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		return
	}
	isTrack, err := s.store.Tracks.IsTrackID(ctx, id)
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	if !isTrack {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
		return
	}
	e := subsonic.NewError(subsonic.ErrDataNotFound)
	e.Message = "HLS is not supported for this media yet"
	s.respondError(w, r, e)
}

func (s *Server) getCaptionsHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id := r.Form.Get("id")
	if id == "" {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		return
	}
	if format := r.Form.Get("format"); format != "" && format != "srt" && format != "vtt" {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		return
	}
	isTrack, err := s.store.Tracks.IsTrackID(ctx, id)
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	if !isTrack {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
		return
	}
	e := subsonic.NewError(subsonic.ErrDataNotFound)
	e.Message = "no captions found for this video"
	s.respondError(w, r, e)
}

func (s *Server) fileExists(path string) bool {
	info, err := os.Stat(path)
	if os.IsNotExist(err) {
		return false
	}
	return !info.IsDir()
}
