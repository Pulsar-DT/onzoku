package server

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/ctag07/Lyra/internal/subsonic"
)

func (s *Server) streamHandler(w http.ResponseWriter, r *http.Request) {
	// TODO: Implement transcoding based on maxBitRate, format, and estimatedContentLength
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)
	id := r.Form.Get("id")

	track, err := s.store.Tracks.GetTrack(ctx, user.ID, id)
	if err != nil || track == nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
		return
	}

	s.serveFile(w, r, track.Path, "")
}

func (s *Server) downloadHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)
	id := r.Form.Get("id")

	track, err := s.store.Tracks.GetTrack(ctx, user.ID, id)
	if err != nil || track == nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
		return
	}

	filename := filepath.Base(track.Path)
	s.serveFile(w, r, track.Path, filename)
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

	var path string

	if strings.HasPrefix(id, "mf-") {
		// Media File (Track)
		tid := strings.TrimPrefix(id, "mf-")
		if idx := strings.Index(tid, "_"); idx != -1 {
			tid = tid[:idx]
		}
		track, _ := s.store.Tracks.GetTrack(ctx, user.ID, tid)
		if track != nil {
			path = track.EmbedArtPath
		}
	} else if strings.HasPrefix(id, "al-") {
		// Album
		aid := strings.TrimPrefix(id, "al-")
		if idx := strings.Index(aid, "_"); idx != -1 {
			aid = aid[:idx]
		}
		album, _ := s.store.Albums.GetAlbum(ctx, user.ID, aid)
		if album != nil {
			path = album.EmbedArtPath
		}
	} else if strings.HasPrefix(id, "ar-") {
		// Artist
		arid := strings.TrimPrefix(id, "ar-")
		if idx := strings.Index(arid, "_"); idx != -1 {
			arid = arid[:idx]
		}
		artist, _ := s.store.Artists.GetArtist(ctx, user.ID, arid)
		if artist != nil {
			// Using LargeImageURL as the primary source for getCoverArt
			path = artist.LargeImageURL
		}
	}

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

func (s *Server) getLyricsHandler(w http.ResponseWriter, r *http.Request) {
	// TODO: Legacy lyrics handling
	s.respondOK(w, r)
}

func (s *Server) getLyricsBySongIdHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)
	id := r.Form.Get("id")

	track, err := s.store.Tracks.GetTrack(ctx, user.ID, id)
	if err != nil || track == nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
		return
	}

	// Logic for structured lyrics is currently limited to what is in track.Lyrics
	// This would be populated by the scanner from USLT/SYLT tags.
	s.respondOK(w, r)
}

func (s *Server) getAvatarHandler(w http.ResponseWriter, r *http.Request) {
	username := r.Form.Get("username")
	if username == "" {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		return
	}

	avatarPath := filepath.Join(s.config.Paths.Data, "avatars", username+".png")
	if !s.fileExists(avatarPath) {
		w.WriteHeader(http.StatusNotFound)
		return
	}

	s.serveFile(w, r, avatarPath, "")
}

func (s *Server) hlsHandler(w http.ResponseWriter, r *http.Request) {
	// TODO: Implement HLS streaming (hls.m3u8)
	s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
}

func (s *Server) getCaptionsHandler(w http.ResponseWriter, r *http.Request) {
	// TODO: Implement captions retrieval
	s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
}

// Internal helper for handlers in this file
func (s *Server) fileExists(path string) bool {
	info, err := os.Stat(path)
	if os.IsNotExist(err) {
		return false
	}
	return !info.IsDir()
}
