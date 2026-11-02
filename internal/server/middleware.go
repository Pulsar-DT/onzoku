package server

import (
	"context"
	"net/http"
	"time"

	"github.com/ctag07/Lyra/internal/db"
	"github.com/ctag07/Lyra/internal/subsonic"
)

func (s *Server) authenticated(requiredRole subsonic.Permission, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()

		params, err := subsonic.ParseParams(r)
		if err != nil {
			s.respond(w, r, subsonic.NewResponse(err))
			return
		}
		// Carry params in the context from here on so early error
		// envelopes (bad creds, permission) honour the requested format.
		ctx = subsonic.NewContext(ctx, nil, params)
		r = r.WithContext(ctx)

		var user *db.UserModel
		var cacheKey string

		if params.ApiKey != "" {
			cacheKey = "auth:key:" + subsonic.HashAPIKey(params.ApiKey)
		} else {
			cacheKey = "auth:user:" + params.Username
		}

		if val, ok := s.cache.Auth.Get(cacheKey); ok {
			user = val.(*db.UserModel)
		} else {
			if params.ApiKey != "" {
				hashed := subsonic.HashAPIKey(params.ApiKey)
				apiKey, dbErr := s.store.Users.GetAPIKeyByHash(ctx, hashed)
				if dbErr != nil || apiKey == nil {
					s.respondError(w, r, subsonic.NewError(subsonic.ErrInvalidApiKey))
					return
				}
				if apiKey.ExpiresAt.Valid && time.Now().After(apiKey.ExpiresAt.Time) {
					s.respondError(w, r, subsonic.NewError(subsonic.ErrInvalidApiKey))
					return
				}
				user, _ = s.store.Users.GetUser(ctx, apiKey.UserID)
			} else {
				var dbErr error
				user, dbErr = s.store.Users.GetUserByUsername(ctx, params.Username)
				if dbErr != nil || user == nil {
					s.respondError(w, r, subsonic.NewError(subsonic.ErrWrongCredentials))
					return
				}
			}

			if user != nil {
				s.cache.Auth.Set(cacheKey, user)
			}
		}

		if params.ApiKey == "" && !subsonic.ValidateCredentials(user.Password, params) {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrWrongCredentials))
			return
		}

		folderIDs, _ := s.store.Users.GetUserLibraryAccess(ctx, user.ID)
		userAPI := user.ToAPI(folderIDs, true)

		if !subsonic.HasPermission(&userAPI, requiredRole) {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrUnauthorized))
			return
		}

		go func(uid string) {
			bgCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			_ = s.store.Users.UpdateUserLastLogin(bgCtx, uid)
		}(user.ID)

		ctx = subsonic.NewContext(ctx, &userAPI, params)
		next(w, r.WithContext(ctx))
	}
}
