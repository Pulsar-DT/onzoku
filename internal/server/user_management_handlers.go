package server

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode"

	"github.com/pulsar-dt/onzoku/internal/db"
	"github.com/pulsar-dt/onzoku/internal/subsonic"
	"github.com/pulsar-dt/onzoku/internal/types"
)

func (s *Server) getUserHandler(w http.ResponseWriter, r *http.Request) {
	username := r.Form.Get("username")
	ctx := r.Context()
	me := subsonic.UserFromContext(ctx)

	if username == "" {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		return
	}
	if !me.AdminRole && username != me.Username {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrForbidden))
		return
	}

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

	if !isValidUsername(username) || password == "" {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		return
	}
	if email != "" && !strings.Contains(email, "@") {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		return
	}

	plainPass, err := subsonic.DecodePasswordInput(password)
	if err != nil || plainPass == "" {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		return
	}
	encPass, err := subsonic.EncryptPassword(plainPass)
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}

	ldap, roleVals, roleErr := parseUserRoles(q, false)
	if roleErr != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		return
	}

	user := &db.UserModel{
		ID:                  subsonic.GenerateID(),
		UserName:            username,
		Password:            encPass,
		Email:               email,
		RoleAdmin:           roleVals["adminRole"],
		RoleSettings:        roleVals["settingsRole"],
		RoleStream:          roleVals["streamRole"],
		RoleJukebox:         roleVals["jukeboxRole"],
		RoleDownload:        roleVals["downloadRole"],
		RoleUpload:          roleVals["uploadRole"],
		RolePlaylist:        roleVals["playlistRole"],
		RoleCoverArt:        roleVals["coverArtRole"],
		RoleComment:         roleVals["commentRole"],
		RolePodcast:         roleVals["podcastRole"],
		RoleShare:           roleVals["shareRole"],
		RoleVideoConversion: roleVals["videoConversionRole"],
		LdapAuthenticated:   ldap,
	}

	var explicitFolders []int
	if q.Has("musicFolderId") {
		explicitFolders = make([]int, 0, len(q["musicFolderId"]))
		for _, v := range q["musicFolderId"] {
			fid, err := strconv.Atoi(v)
			if err != nil || fid <= 0 {
				s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
				return
			}
			explicitFolders = append(explicitFolders, fid)
		}
	}

	var libs []*db.LibraryModel
	var existing []*db.UserModel
	var libsErr, usersErr error
	if len(explicitFolders) == 0 {
		libs, libsErr = s.store.Core.GetAllLibraries(r.Context())
		existing, usersErr = s.store.Users.GetAllUsers(r.Context())
	}

	if err := s.store.Users.CreateUser(r.Context(), user); err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}

	if len(explicitFolders) > 0 {
		for _, fid := range explicitFolders {
			if err := s.store.Users.GrantLibraryAccess(r.Context(), user.ID, fid); err != nil {
				s.log.Warn("createUser: grant explicit folder", "lib", fid, "err", err)
			}
		}
	} else if libsErr == nil && usersErr == nil {
		for _, l := range libs {
			if l.UserID != "" {
				n, err := s.store.Users.CountLibraryAccess(r.Context(), l.ID)
				if err != nil || n != len(existing) {
					continue
				}
			}
			if err := s.store.Users.GrantLibraryAccess(r.Context(), user.ID, l.ID); err != nil {
				s.log.Warn("createUser: grant library", "lib", l.ID, "err", err)
			}
		}
	}

	s.cache.Auth.Delete("api_user:" + user.UserName)

	s.respondOK(w, r)
}

var roleParamKeys = []string{
	"adminRole", "settingsRole", "streamRole", "jukeboxRole",
	"downloadRole", "uploadRole", "playlistRole", "coverArtRole",
	"commentRole", "podcastRole", "shareRole", "videoConversionRole",
}

func parseUserRoles(q url.Values, ldapDefault bool) (bool, map[string]bool, error) {
	ldap, err := parseRoleBool(q, "ldapAuthenticated", ldapDefault)
	if err != nil {
		return false, nil, err
	}
	vals := make(map[string]bool, len(roleParamKeys))
	for _, key := range roleParamKeys {
		def := key == "streamRole" || key == "settingsRole"
		v, err := parseRoleBool(q, key, def)
		if err != nil {
			return false, nil, err
		}
		vals[key] = v
	}
	return ldap, vals, nil
}

func isValidUsername(u string) bool {
	if u == "" || u == "." || strings.Contains(u, "..") {
		return false
	}
	for _, r := range u {
		if r == '/' || r == '\\' || unicode.IsControl(r) {
			return false
		}
	}
	return true
}

func isValidNewUsername(u string) bool {
	if !isValidUsername(u) || len(u) > 64 {
		return false
	}
	for _, r := range u {
		if unicode.IsSpace(r) {
			return false
		}
	}
	return true
}

func parseRoleBool(q url.Values, key string, def bool) (bool, error) {
	if !q.Has(key) {
		return def, nil
	}
	val, err := strconv.ParseBool(q.Get(key))
	if err != nil {
		return false, fmt.Errorf("%s: %q", key, q.Get(key))
	}
	return val, nil
}

func applyUserRoleUpdates(q url.Values, user *db.UserModel) error {
	fields := []struct {
		key string
		dst *bool
	}{
		{"ldapAuthenticated", &user.LdapAuthenticated},
		{"adminRole", &user.RoleAdmin},
		{"settingsRole", &user.RoleSettings},
		{"streamRole", &user.RoleStream},
		{"jukeboxRole", &user.RoleJukebox},
		{"downloadRole", &user.RoleDownload},
		{"uploadRole", &user.RoleUpload},
		{"playlistRole", &user.RolePlaylist},
		{"coverArtRole", &user.RoleCoverArt},
		{"commentRole", &user.RoleComment},
		{"podcastRole", &user.RolePodcast},
		{"shareRole", &user.RoleShare},
		{"videoConversionRole", &user.RoleVideoConversion},
	}
	type update struct {
		dst *bool
		val bool
	}
	updates := make([]update, 0, len(fields))
	for _, f := range fields {
		if !q.Has(f.key) {
			continue
		}
		v, err := strconv.ParseBool(q.Get(f.key))
		if err != nil {
			return fmt.Errorf("%s: %q", f.key, q.Get(f.key))
		}
		updates = append(updates, update{f.dst, v})
	}
	for _, u := range updates {
		*u.dst = u.val
	}
	return nil
}

func (s *Server) updateUserHandler(w http.ResponseWriter, r *http.Request) {
	q := r.Form
	username := q.Get("username")
	ctx := r.Context()
	me := subsonic.UserFromContext(ctx)

	if username == "" {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		return
	}
	if !me.AdminRole && username != me.Username {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrForbidden))
		return
	}

	user, err := s.store.Users.GetUserByUsername(ctx, username)
	if err != nil || user == nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
		return
	}

	renamedFrom := ""
	if newUsername := strings.TrimSpace(q.Get("newUsername")); newUsername != "" && newUsername != user.UserName {
		if !isValidNewUsername(newUsername) {
			s.respondError(w, r, &types.Error{
				Code:    subsonic.ErrMissingParameter,
				Message: "invalid username",
				HelpURL: subsonic.HelpURL,
			})
			return
		}
		existing, err := s.store.Users.GetUserByUsername(ctx, newUsername)
		if err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
		if existing != nil && existing.ID != user.ID {
			s.respondError(w, r, &types.Error{
				Code:    subsonic.ErrMissingParameter,
				Message: "username already exists",
				HelpURL: subsonic.HelpURL,
			})
			return
		}
		oldUsername := user.UserName
		renamedFrom = oldUsername
		user.UserName = newUsername
		if user.Name == "" || user.Name == oldUsername {
			user.Name = newUsername
		}
	}

	if q.Has("email") {
		email := q.Get("email")
		if email != "" && !strings.Contains(email, "@") {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
			return
		}
		user.Email = email
	}
	if q.Has("password") {
		plain, err := subsonic.DecodePasswordInput(q.Get("password"))
		if err != nil || plain == "" {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
			return
		}
		user.Password, err = subsonic.EncryptPassword(plain)
		if err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
	}

	if err := applyUserRoleUpdates(q, user); err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		return
	}

	if q.Has("maxBitRate") {
		bitrate, _ := strconv.Atoi(q.Get("maxBitRate"))
		user.MaxBitRate = bitrate
	}

	if err := s.store.Users.UpdateUser(ctx, user); err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	if renamedFrom != "" && s.sharedSessions != nil {
		s.sharedSessions.RenameUser(renamedFrom, user.UserName)
	}
	defer s.clearAuthCache()

	if q.Has("id") || q.Has("musicFolderId") {
		folderVals := q["id"]
		if len(q["musicFolderId"]) > 0 {
			folderVals = append(append([]string{}, folderVals...), q["musicFolderId"]...)
		}
		ids := make([]int, 0, len(folderVals))
		for _, v := range folderVals {
			id, err := strconv.Atoi(v)
			if err != nil || id <= 0 {
				s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
				return
			}
			ids = append(ids, id)
		}
		if own, err := s.store.Core.GetLibraryOwnedBy(ctx, user.ID); err == nil && own > 0 {
			keep := false
			for _, id := range ids {
				if id == own {
					keep = true
				}
			}
			if !keep {
				ids = append(ids, own)
			}
		}
		if err := s.store.ExecTx(ctx, func(ts *db.Store) error {
			return ts.Users.SetUserLibraryAccess(ctx, user.ID, ids)
		}); err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
		if s.cache != nil {
			s.cache.ClearMetadata()
		}
		s.ensureSonicCache().InvalidateUser(user.ID)
	}

	s.clearAuthCache()
	s.respondOK(w, r)
}

func (s *Server) deleteUserHandler(w http.ResponseWriter, r *http.Request) {
	username := r.Form.Get("username")
	ctx := r.Context()

	user, _ := s.store.Users.GetUserByUsername(ctx, username)
	if user == nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
		return
	}

	deletedOwnedLib := false
	if own, err := s.store.Core.GetLibraryOwnedBy(ctx, user.ID); err == nil && own > 0 {
		if err := s.store.ExecTx(ctx, func(ts *db.Store) error {
			if e := ts.Core.DeleteLibraryContent(ctx, own); e != nil {
				return e
			}
			return ts.Core.DeleteLibrary(ctx, own)
		}); err != nil {
			s.log.Warn("deleteUser: drop owned library", "lib", own, "err", err)
		} else {
			deletedOwnedLib = true
		}
	}

	if err := s.store.Users.DeleteUser(ctx, user.ID); err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	if deletedOwnedLib {
		s.ensureSonicCache().InvalidateAll()
	} else {
		s.ensureSonicCache().InvalidateUser(user.ID)
	}

	if s.discordPresence != nil {
		s.discordPresence.RemoveUser(user.ID)
	}
	if s.queue != nil {
		_ = s.queue.Clear(user.ID)
	}
	if s.sharedSessions != nil {
		s.sharedSessions.RemoveUser(user.UserName)
	}
	if deletedOwnedLib && s.cache != nil {
		s.cache.Metadata.Clear()
	}

	s.clearAuthCache()
	s.respondOK(w, r)
}

func (s *Server) changePasswordHandler(w http.ResponseWriter, r *http.Request) {
	username := r.Form.Get("username")
	newPass := r.Form.Get("password")
	ctx := r.Context()
	me := subsonic.UserFromContext(ctx)

	if username == "" || newPass == "" {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		return
	}
	if !me.AdminRole && username != me.Username {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrForbidden))
		return
	}

	user, err := s.store.Users.GetUserByUsername(ctx, username)
	if err != nil || user == nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
		return
	}

	plain, err := subsonic.DecodePasswordInput(newPass)
	if err != nil || plain == "" {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		return
	}
	encPass, err := subsonic.EncryptPassword(plain)
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	user.Password = encPass

	if err = s.store.Users.UpdateUser(ctx, user); err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}

	s.clearAuthCache()

	s.respondOK(w, r)
}

const maxUserAccountBodyBytes = 16 << 10 // 16 KiB

type onzokuAccountPayload struct {
	Username     string `json:"username"`
	Email        string `json:"email"`
	AdminRole    bool   `json:"adminRole"`
	SettingsRole bool   `json:"settingsRole"`
}

type onzokuAccountUpdateRequest struct {
	NewUsername *string `json:"newUsername"`
	Email       *string `json:"email"`
	Password    *string `json:"password"`
}

func writeOnzokuAccount(w http.ResponseWriter, user *db.UserModel) {
	writeOnzokuJSON(w, http.StatusOK, map[string]any{
		"status": "ok",
		"account": onzokuAccountPayload{
			Username:     user.UserName,
			Email:        user.Email,
			AdminRole:    user.RoleAdmin,
			SettingsRole: user.RoleSettings,
		},
	})
}

func (s *Server) onzokuUserAccountHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	me := subsonic.UserFromContext(ctx)
	if me == nil {
		writeOnzokuError(w, http.StatusUnauthorized, "unauthorized")
		return
	}

	user, err := s.store.Users.GetUser(ctx, me.ID)
	if err != nil {
		writeOnzokuError(w, http.StatusInternalServerError, "failed to load account")
		return
	}
	if user == nil {
		writeOnzokuError(w, http.StatusNotFound, "user not found")
		return
	}

	switch r.Method {
	case http.MethodGet:
		writeOnzokuAccount(w, user)
	case http.MethodPut, http.MethodPost:
		if r.Body != nil {
			r.Body = http.MaxBytesReader(w, r.Body, maxUserAccountBodyBytes)
		}
		var req onzokuAccountUpdateRequest
		if err := decodeJSONBodyLimited(r, &req, maxUserAccountBodyBytes); err != nil {
			if errors.Is(err, errRequestBodyTooLarge) {
				writeOnzokuError(w, http.StatusRequestEntityTooLarge, "request body too large")
				return
			}
			writeOnzokuError(w, http.StatusBadRequest, "invalid JSON body")
			return
		}

		renamedFrom := ""
		if req.NewUsername != nil {
			newUsername := strings.TrimSpace(*req.NewUsername)
			if newUsername != "" && newUsername != user.UserName {
				if !isValidNewUsername(newUsername) {
					writeOnzokuError(w, http.StatusBadRequest, "invalid username")
					return
				}
				existing, err := s.store.Users.GetUserByUsername(ctx, newUsername)
				if err != nil {
					writeOnzokuError(w, http.StatusInternalServerError, "failed to check username")
					return
				}
				if existing != nil && existing.ID != user.ID {
					writeOnzokuError(w, http.StatusConflict, "username already exists")
					return
				}
				oldUsername := user.UserName
				renamedFrom = oldUsername
				user.UserName = newUsername
				if user.Name == "" || user.Name == oldUsername {
					user.Name = newUsername
				}
			}
		}

		if req.Email != nil {
			email := strings.TrimSpace(*req.Email)
			if email != "" && !strings.Contains(email, "@") {
				writeOnzokuError(w, http.StatusBadRequest, "invalid email")
				return
			}
			user.Email = email
		}

		if req.Password != nil && *req.Password != "" {
			encPass, err := subsonic.EncryptPassword(*req.Password)
			if err != nil {
				writeOnzokuError(w, http.StatusInternalServerError, "failed to encrypt password")
				return
			}
			user.Password = encPass
		}

		if err := s.store.Users.UpdateUser(ctx, user); err != nil {
			writeOnzokuError(w, http.StatusInternalServerError, "failed to update account")
			return
		}
		if renamedFrom != "" && s.sharedSessions != nil {
			s.sharedSessions.RenameUser(renamedFrom, user.UserName)
		}
		s.clearAuthCache()
		writeOnzokuAccount(w, user)
	default:
		writeOnzokuError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}
