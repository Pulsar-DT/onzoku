package server

import (
	"net/http"
	"time"

	"github.com/rapidfuge/onzoku/internal/subsonic"
	"github.com/rapidfuge/onzoku/internal/types"
)

func (s *Server) pingHandler(w http.ResponseWriter, r *http.Request) {
	s.respondOK(w, r)
}

func (s *Server) getLicenseHandler(w http.ResponseWriter, r *http.Request) {
	response := subsonic.NewResponse(nil)
	response.License = &types.License{Valid: true}
	s.respond(w, r, response)
}

func (s *Server) getOpenSubsonicExtensionsHandler(w http.ResponseWriter, r *http.Request) {
	response := subsonic.NewResponse(nil)
	caps := []string{
		"apiKey", "integrations", "library", "logs",
		"scan", "server", "sharedSessions", "transcodeProfile", "transcodeStats",
	}
	if s.config != nil && s.config.Federation {
		caps = append(caps, "federatedSessions")
	}
	response.Extensions = []types.OpenSubsonicExtension{
		{Name: "apiKeyAuthentication", Versions: []int{1}},
		{Name: "formPost", Versions: []int{1}},
		{Name: "getQuickPicks", Versions: []int{1}},
		{Name: "indexBasedQueue", Versions: []int{1}},
		{Name: "lyricsTrace", Versions: []int{1}},
		{Name: "playbackReport", Versions: []int{1}},
		{Name: "sharedSessions", Versions: []int{1}},
		{Name: "songLyrics", Versions: []int{1, 2}},
		{Name: "transcodeOffset", Versions: []int{1}},
		{Name: "transcoding", Versions: []int{1}},
		{Name: "uploadLibrary", Versions: []int{1}},
		{
			Name:          "onzoku",
			Versions:      []int{1},
			ServerVersion: subsonic.Version,
			Capabilities:  caps,
		},
	}
	if s.config != nil && s.config.Federation {
		response.Extensions = append(response.Extensions,
			types.OpenSubsonicExtension{Name: "federatedSessions", Versions: []int{1}})
	}
	sonicReady := false
	if client, ok := s.audioMuseClient(r.Context()); ok && client.Enabled() {
		sonicReady = true
	} else if s.sonic != nil {
		st := s.sonic.Status(r.Context())
		if st.Enabled || st.Analyzed > 0 {
			sonicReady = true
		}
	} else if s.store != nil && s.store.Sonic != nil {
		if analyzed, _, err := s.store.Sonic.CountStats(r.Context()); err == nil && analyzed > 0 {
			sonicReady = true
		}
	}
	if sonicReady {
		response.Extensions = append(response.Extensions,
			types.OpenSubsonicExtension{Name: "sonicSimilarity", Versions: []int{1}})
	}
	s.respond(w, r, response)
}

func (s *Server) tokenInfoHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	params := subsonic.ParamsFromContext(ctx)

	if params.ApiKey == "" {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrInvalidApiKey))
		return
	}

	response := subsonic.NewResponse(nil)

	hashedAPIKey := subsonic.HashAPIKey(params.ApiKey)
	apiKey, err := s.store.Users.GetAPIKeyByHash(ctx, hashedAPIKey)
	if err != nil || apiKey == nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrInvalidApiKey))
		return
	}

	if apiKey.ExpiresAt.Valid && time.Now().After(apiKey.ExpiresAt.Time) {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrInvalidApiKey))
		return
	}

	user, err := s.store.Users.GetUser(ctx, apiKey.UserID)
	if err != nil || user == nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrInvalidApiKey))
		return
	}

	response.TokenInfo = &types.TokenInfo{
		Username: user.UserName,
	}

	s.respond(w, r, response)
}
