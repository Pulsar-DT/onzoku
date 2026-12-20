package server

import (
	"math"
	"net/http"
	"strings"

	"github.com/pulsar-dt/onzoku/internal/db"
	"github.com/pulsar-dt/onzoku/internal/subsonic"
)

// onzokuGetChaptersHandler serves embedded (.m4b/audiobook) and CUE-sheet track chapters
// via GET /rest/onzokuGetChapters.view?id=<trackId> and /api/tracks/chapters?id=<trackId>.
func (s *Server) onzokuGetChaptersHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeOnzokuError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)
	if user == nil {
		writeOnzokuError(w, http.StatusUnauthorized, "unauthorized")
		return
	}

	id := strings.TrimSpace(r.FormValue("id"))
	if id == "" {
		id = strings.TrimSpace(r.FormValue("trackId"))
	}
	if id == "" {
		writeOnzokuError(w, http.StatusBadRequest, "id is required")
		return
	}

	track, err := s.store.Tracks.GetTrack(ctx, user.ID, id)
	if err != nil {
		writeOnzokuError(w, http.StatusInternalServerError, "failed to load track")
		return
	}
	if track == nil {
		writeOnzokuError(w, http.StatusNotFound, "track not found")
		return
	}

	chapters, err := s.store.Tracks.GetTrackChapters(ctx, track.ID)
	if err != nil {
		writeOnzokuError(w, http.StatusInternalServerError, "failed to load track chapters")
		return
	}
	if chapters == nil {
		chapters = []db.MediaChapterModel{}
	}

	writeOnzokuJSON(w, http.StatusOK, map[string]any{
		"trackId":    track.ID,
		"title":      track.Title,
		"artist":     track.Artist,
		"album":      track.Album,
		"durationMs": int64(math.Round(track.Duration * 1000)),
		"chapters":   chapters,
	})
}
