package server

import (
	"context"
	"net/http"
	"time"

	"github.com/ctag07/Lyra/internal/subsonic"
	"github.com/ctag07/Lyra/internal/types"
)

// authenticated returns a middleware that checks for Subsonic params,
// validates credentials, and enforces the specific permission.
func (s *Server) authenticated(requiredRole subsonic.Permission, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()

		params, err := subsonic.ParseParams(r)
		if err != nil {
			s.respond(w, r, subsonic.NewResponse(err))
			return
		}

		var userModel *types.User
		var userID string

		// Check if using API key authentication
		if params.ApiKey != "" {
			hashedAPIKey := subsonic.HashAPIKey(params.ApiKey)
			apiKey, dbErr := s.store.Users.GetAPIKeyByHash(ctx, hashedAPIKey)
			if dbErr != nil || apiKey == nil {
				s.respondError(w, r, subsonic.NewError(subsonic.ErrWrongCredentials))
				return
			}

			if apiKey.ExpiresAt != nil && time.Now().After(*apiKey.ExpiresAt) {
				s.respondError(w, r, subsonic.NewError(subsonic.ErrWrongCredentials))
				return
			}

			user, dbErr := s.store.Users.GetUser(ctx, apiKey.UserID)
			if dbErr != nil || user == nil {
				s.respondError(w, r, subsonic.NewError(subsonic.ErrWrongCredentials))
				return
			}

			userModel = user.ToAPI()
			userID = user.ID
		} else {
			// Traditional username/password/token authentication
			user, dbErr := s.store.Users.GetUserByUsername(ctx, params.Username)
			if dbErr != nil || user == nil {
				s.respondError(w, r, subsonic.NewError(subsonic.ErrWrongCredentials))
				return
			}

			if !subsonic.ValidateCredentials(user.Password, params) {
				s.respondError(w, r, subsonic.NewError(subsonic.ErrWrongCredentials))
				return
			}

			userModel = user.ToAPI()
			userID = user.ID
		}

		if !subsonic.HasPermission(userModel, requiredRole) {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrUnauthorized))
			return
		}

		go func(uid string) {
			bgCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			_ = s.store.Users.UpdateUserLastLogin(bgCtx, uid)
		}(userID)

		ctx = subsonic.NewContext(ctx, userModel, params)

		next(w, r.WithContext(ctx))
	}
}
