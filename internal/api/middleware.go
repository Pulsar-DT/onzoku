package api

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

		userModel, dbErr := s.store.Users.GetUserByUsername(ctx, params.Username)
		if dbErr != nil || userModel == nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrWrongCredentials))
			return
		}

		if !subsonic.ValidateCredentials(userModel.Password, params) {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrWrongCredentials))
			return
		}

		apiUser := &types.User{
			ID:                  userModel.ID,
			Username:            userModel.UserName,
			Email:               userModel.Email,
			LDAPAuthenticated:   userModel.LdapAuthenticated,
			AdminRole:           userModel.RoleAdmin,
			SettingsRole:        userModel.RoleSettings,
			StreamRole:          userModel.RoleStream,
			JukeboxRole:         userModel.RoleJukebox,
			DownloadRole:        userModel.RoleDownload,
			UploadRole:          userModel.RoleUpload,
			PlaylistRole:        userModel.RolePlaylist,
			CoverArtRole:        userModel.RoleCoverArt,
			CommentRole:         userModel.RoleComment,
			PodcastRole:         userModel.RolePodcast,
			ShareRole:           userModel.RoleShare,
			VideoConversionRole: userModel.RoleVideoConversion,
			CreatedAt:           userModel.CreatedAt.Format(time.RFC3339),
		}

		if !subsonic.HasPermission(apiUser, requiredRole) {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrUnauthorized))
			return
		}

		go func(uid string) {
			bgCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			_ = s.store.Users.UpdateUserLastLogin(bgCtx, uid)
		}(userModel.ID)

		ctx = subsonic.NewContext(ctx, apiUser, params)

		next(w, r.WithContext(ctx))
	}
}
