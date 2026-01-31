package server

import (
	"fmt"
	"net/http"
	"net/url"
	"strconv"

	"github.com/ctag07/Lyra/internal/db"
	"github.com/ctag07/Lyra/internal/subsonic"
	"github.com/ctag07/Lyra/internal/types"
)

func (s *Server) getUserHandler(w http.ResponseWriter, r *http.Request) {
	username := r.Form.Get("username")
	ctx := r.Context()

	cacheKey := fmt.Sprintf("api_user:%s", username)
	if cached, ok := s.cache.Auth.Get(cacheKey); ok {
		resp := subsonic.NewResponse(nil)
		resp.User = cached.(*types.User)
		s.respond(w, r, resp)
		return
	}

	user, err := s.store.Users.GetUserByUsername(ctx, username)
	if err != nil || user == nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
		return
	}

	folders, _ := s.store.Users.GetUserLibraryAccess(ctx, user.ID)

	userAPI := user.ToAPI(folders, true)
	s.cache.Auth.Set(cacheKey, &userAPI)

	resp := subsonic.NewResponse(nil)
	resp.User = &userAPI
	s.respond(w, r, resp)
}

func (s *Server) getUsersHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	users, err := s.store.Users.GetAllUsers(ctx)
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}

	list := make([]types.User, len(users))
	for i, u := range users {
		folders, _ := s.store.Users.GetUserLibraryAccess(ctx, u.ID)
		list[i] = u.ToAPI(folders, true)
	}

	resp := subsonic.NewResponse(nil)
	resp.Users = &types.Users{User: list}
	s.respond(w, r, resp)
}

func (s *Server) createUserHandler(w http.ResponseWriter, r *http.Request) {
	q := r.Form
	username := q.Get("username")
	password := q.Get("password")
	email := q.Get("email")

	if username == "" || password == "" {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		return
	}

	encPass, _ := subsonic.EncryptPassword(password)
	user := &db.UserModel{
		ID:                subsonic.GenerateID(),
		UserName:          username,
		Password:          encPass,
		Email:             email,
		RoleStream:        true,
		RoleSettings:      true,
		LdapAuthenticated: false,
	}

	if err := s.store.Users.CreateUser(r.Context(), user); err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}

	s.respondOK(w, r)
}

func (s *Server) updateUserHandler(w http.ResponseWriter, r *http.Request) {
	q := r.Form
	username := q.Get("username")
	ctx := r.Context()

	user, err := s.store.Users.GetUserByUsername(ctx, username)
	if err != nil || user == nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
		return
	}

	// Update fields if provided
	if q.Has("email") {
		user.Email = q.Get("email")
	}
	if q.Has("password") {
		user.Password, _ = subsonic.EncryptPassword(q.Get("password"))
	}

	// Roles
	updateBoolRole(q, "adminRole", &user.RoleAdmin)
	updateBoolRole(q, "settingsRole", &user.RoleSettings)
	updateBoolRole(q, "streamRole", &user.RoleStream)
	updateBoolRole(q, "jukeboxRole", &user.RoleJukebox)
	updateBoolRole(q, "downloadRole", &user.RoleDownload)
	updateBoolRole(q, "uploadRole", &user.RoleUpload)
	updateBoolRole(q, "playlistRole", &user.RolePlaylist)
	updateBoolRole(q, "coverArtRole", &user.RoleCoverArt)
	updateBoolRole(q, "commentRole", &user.RoleComment)
	updateBoolRole(q, "podcastRole", &user.RolePodcast)
	updateBoolRole(q, "shareRole", &user.RoleShare)
	updateBoolRole(q, "videoConversionRole", &user.RoleVideoConversion)

	if q.Has("maxBitRate") {
		bitrate, _ := strconv.Atoi(q.Get("maxBitRate"))
		user.MaxBitRate = bitrate
	}

	if err := s.store.Users.UpdateUser(ctx, user); err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}

	// Invalidate cache
	s.cache.Auth.Delete("auth:user:" + user.UserName)
	s.cache.Auth.Delete("api_user:" + user.UserName)
	s.respondOK(w, r)
}

func updateBoolRole(q url.Values, key string, target *bool) {
	if q.Has(key) {
		val, _ := strconv.ParseBool(q.Get(key))
		*target = val
	}
}

func (s *Server) deleteUserHandler(w http.ResponseWriter, r *http.Request) {
	username := r.Form.Get("username")
	ctx := r.Context()

	user, _ := s.store.Users.GetUserByUsername(ctx, username)
	if user == nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
		return
	}

	if err := s.store.Users.DeleteUser(ctx, user.ID); err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}

	s.cache.Auth.Delete("auth:user:" + user.UserName)
	s.cache.Auth.Delete("api_user:" + user.UserName)
	s.respondOK(w, r)
}

func (s *Server) changePasswordHandler(w http.ResponseWriter, r *http.Request) {
	username := r.Form.Get("username")
	newPass := r.Form.Get("password")
	ctx := r.Context()

	user, err := s.store.Users.GetUserByUsername(ctx, username)
	if err != nil || user == nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
		return
	}

	encPass, _ := subsonic.EncryptPassword(newPass)
	user.Password = encPass

	if err = s.store.Users.UpdateUser(ctx, user); err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}

	s.cache.Auth.Delete("auth:user:" + user.UserName)
	s.cache.Auth.Delete("api_user:" + user.UserName)

	s.respondOK(w, r)
}
