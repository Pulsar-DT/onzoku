package server

import (
	"net/http"
	"time"

	"github.com/ctag07/Lyra/internal/subsonic"
	"github.com/ctag07/Lyra/internal/types"
)

func (s *Server) pingHandler(w http.ResponseWriter, r *http.Request) {
	s.respondOK(w, r)
}

func (s *Server) getLicenseHandler(w http.ResponseWriter, r *http.Request) {
	response := subsonic.NewResponse(nil)
	response.License = &types.License{
		Valid:          true,
		Email:          "no@license.needed",
		LicenseExpires: "0000-00-00 00:00:00",
		TrialExpires:   "0000-00-00 00:00:00",
	}
	s.respond(w, r, response)
}

func (s *Server) getOpenSubsonicExtensionsHandler(w http.ResponseWriter, r *http.Request) {
	response := subsonic.NewResponse(nil)
	response.Extensions = &types.OpenSubsonicExtensions{
		Extensions: []types.OpenSubsonicExtension{
			{Name: "apiKeyAuthentication", Versions: []int{1}},
			{Name: "formPost", Versions: []int{1}},
			{Name: "indexBasedQueue", Versions: []int{1}},
		},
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
