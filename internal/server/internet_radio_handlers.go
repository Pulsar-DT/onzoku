package server

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/rapidfuge/onzoku/internal/subsonic"
	"github.com/rapidfuge/onzoku/internal/types"
)

func (s *Server) getInternetRadioStationsHandler(w http.ResponseWriter, r *http.Request) {
	models, err := s.store.Extras.GetAllRadios(r.Context())
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	stations := make([]types.InternetRadioStation, len(models))
	for i, m := range models {
		stations[i] = m.ToAPI()
	}

	resp := subsonic.NewResponse(nil)
	resp.InternetRadioStations = &types.InternetRadioStations{InternetRadioStation: stations}
	s.respond(w, r, resp)
}

func (s *Server) createInternetRadioStationHandler(w http.ResponseWriter, r *http.Request) {
	q := r.Form
	if q.Get("name") == "" || q.Get("streamUrl") == "" {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		return
	}
	id := subsonic.GenerateID()
	cover, err := s.fetchRadioCover(r.Context(), id, q.Get("coverArt"))
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	if err := s.store.Extras.CreateRadio(r.Context(), id, q.Get("name"), q.Get("streamUrl"), q.Get("homepageUrl"), cover); err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	s.respondOK(w, r)
}

func (s *Server) updateInternetRadioStationHandler(w http.ResponseWriter, r *http.Request) {
	q := r.Form
	id := q.Get("id")
	if id == "" {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		return
	}
	st, err := s.store.Extras.GetRadio(r.Context(), id)
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	if st == nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
		return
	}
	name, streamURL, homepage := st.Name, st.StreamURL, st.HomepageURL
	if q.Has("name") {
		name = q.Get("name")
	}
	if q.Has("streamUrl") {
		streamURL = q.Get("streamUrl")
	}
	if q.Has("homepageUrl") {
		homepage = q.Get("homepageUrl")
	}
	cover := st.CoverArtPath
	if v := q.Get("coverArt"); v != "" {
		cover, err = s.fetchRadioCover(r.Context(), id, v)
		if err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
	}
	if err := s.store.Extras.UpdateRadio(r.Context(), id, name, streamURL, homepage, cover); err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	s.respondOK(w, r)
}

func (s *Server) deleteInternetRadioStationHandler(w http.ResponseWriter, r *http.Request) {
	id := r.Form.Get("id")
	if id == "" {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		return
	}
	st, err := s.store.Extras.GetRadio(r.Context(), id)
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	if st == nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
		return
	}
	if err := s.store.Extras.DeleteRadio(r.Context(), id); err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	if st.CoverArtPath != "" && s.fileExists(st.CoverArtPath) {
		_ = os.Remove(st.CoverArtPath)
	}
	s.respondOK(w, r)
}

func (s *Server) fetchRadioCover(ctx context.Context, id, rawURL string) (string, error) {
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return "", nil
	}
	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", fmt.Errorf("coverArt: bad URL %q", rawURL)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "Onzoku")
	client := &http.Client{Timeout: 15 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("coverArt: status %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 5<<20))
	if err != nil {
		return "", err
	}
	if len(data) < 64 {
		return "", fmt.Errorf("coverArt: image too small (%d bytes)", len(data))
	}
	ext := coverExt(http.DetectContentType(data))
	if ext == "" {
		return "", fmt.Errorf("coverArt: unrecognized image type")
	}
	dir := filepath.Join(s.config.DataDir, "art", "radio")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	path := filepath.Join(dir, id+"."+ext)
	if err := os.WriteFile(path, data, 0o644); err != nil {
		return "", err
	}
	return path, nil
}

func coverExt(contentType string) string {
	switch {
	case strings.Contains(contentType, "jpeg"):
		return "jpg"
	case strings.Contains(contentType, "png"):
		return "png"
	case strings.Contains(contentType, "webp"):
		return "webp"
	case strings.Contains(contentType, "gif"):
		return "gif"
	}
	return ""
}
