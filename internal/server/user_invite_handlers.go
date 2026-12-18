package server

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/pulsar-dt/onzoku/internal/db"
	"github.com/pulsar-dt/onzoku/internal/subsonic"
	"github.com/pulsar-dt/onzoku/internal/webclient"
)

const (
	inviteTokenPropKey        = "onzoku.invite_token"
	defaultInviteExpiresHours = 72
	maxInviteExpiresHours     = 24 * 30 // 30 days

	inviteKindInvite = "invite"
	inviteKindReset  = "reset"

	inviteAuthMaxFailures = 20
	inviteAuthWindow      = 5 * time.Minute
)

var (
	errInviteNotFound = errors.New("invite token not found")
	errInviteExpired  = errors.New("invite token expired")
)

type userInviteTokenRecord struct {
	Hash      string `json:"hash"`
	ExpiresAt string `json:"expiresAt"`
	Kind      string `json:"kind"`
}

type adminUserInviteRequest struct {
	Username       string          `json:"username"`
	Email          string          `json:"email"`
	MaxBitRate     int             `json:"maxBitRate"`
	Roles          map[string]bool `json:"roles"`
	MusicFolderIDs []int           `json:"musicFolderIds"`
	ExpiresHours   int             `json:"expiresHours"`
}

type adminUserResetLinkRequest struct {
	Username     string `json:"username"`
	ExpiresHours int    `json:"expiresHours"`
}

type inviteAcceptRequest struct {
	Token       string  `json:"token"`
	Password    string  `json:"password"`
	NewUsername *string `json:"newUsername"`
	Email       *string `json:"email"`
}

func (s *Server) inviteLimiter() *sharePassRateLimiter {
	if s.inviteAuthLimiter != nil {
		return s.inviteAuthLimiter
	}
	return s.guestLimiter()
}

func (s *Server) checkInviteRateLimit(w http.ResponseWriter, r *http.Request) (string, bool) {
	ip := s.authClientIP(r)
	if !s.inviteLimiter().allow(ip, time.Now()) {
		w.Header().Set("Retry-After", strconv.Itoa(int(inviteAuthWindow.Seconds())))
		writeOnzokuError(w, http.StatusTooManyRequests, "too many invalid invite attempts")
		return "", false
	}
	return ip, true
}

func generateRandomToken() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

func hashInviteToken(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

func normalizeInviteExpiresHours(hours int) int {
	if hours <= 0 {
		return defaultInviteExpiresHours
	}
	if hours > maxInviteExpiresHours {
		return maxInviteExpiresHours
	}
	return hours
}

func (s *Server) storeInviteToken(ctx context.Context, userID, kind string, expiresHours int) (string, string, error) {
	rawToken, err := generateRandomToken()
	if err != nil {
		return "", "", fmt.Errorf("generate invite token: %w", err)
	}
	hours := normalizeInviteExpiresHours(expiresHours)
	expiresAt := time.Now().UTC().Add(time.Duration(hours) * time.Hour).Format(time.RFC3339)

	rec := userInviteTokenRecord{
		Hash:      hashInviteToken(rawToken),
		ExpiresAt: expiresAt,
		Kind:      kind,
	}
	encoded, err := json.Marshal(rec)
	if err != nil {
		return "", "", fmt.Errorf("marshal invite token: %w", err)
	}
	if err := s.store.Users.SetUserProp(ctx, userID, inviteTokenPropKey, string(encoded)); err != nil {
		return "", "", fmt.Errorf("store invite token: %w", err)
	}
	return rawToken, expiresAt, nil
}

func (s *Server) lookupInviteToken(ctx context.Context, rawToken string) (*db.UserModel, *userInviteTokenRecord, error) {
	return lookupInviteTokenWithStore(ctx, s.store, rawToken)
}

func lookupInviteTokenWithStore(ctx context.Context, store *db.Store, rawToken string) (*db.UserModel, *userInviteTokenRecord, error) {
	if rawToken == "" {
		return nil, nil, errInviteNotFound
	}
	rows, err := store.Users.FindUserPropsByKey(ctx, inviteTokenPropKey)
	if err != nil {
		return nil, nil, err
	}

	wantHash := []byte(hashInviteToken(rawToken))
	var matchedUserID string
	var matchedRec userInviteTokenRecord
	found := false

	for _, row := range rows {
		var rec userInviteTokenRecord
		if err := json.Unmarshal([]byte(row.Value), &rec); err != nil || rec.Hash == "" {
			continue
		}
		if subtle.ConstantTimeCompare(wantHash, []byte(rec.Hash)) == 1 {
			matchedUserID = row.UserID
			matchedRec = rec
			found = true
		}
	}
	if !found {
		return nil, nil, errInviteNotFound
	}

	exp, err := time.Parse(time.RFC3339, matchedRec.ExpiresAt)
	if err != nil || time.Now().After(exp) {
		return nil, nil, errInviteExpired
	}

	user, err := store.Users.GetUser(ctx, matchedUserID)
	if err != nil {
		return nil, nil, err
	}
	if user == nil {
		return nil, nil, errInviteNotFound
	}
	return user, &matchedRec, nil
}

func (s *Server) onzokuAdminUserInviteHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeOnzokuError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	ctx := r.Context()

	var req adminUserInviteRequest
	if err := decodeJSONBodyLimited(r, &req, maxUserAccountBodyBytes); err != nil {
		if errors.Is(err, errRequestBodyTooLarge) {
			writeOnzokuError(w, http.StatusRequestEntityTooLarge, "request body too large")
			return
		}
		writeOnzokuError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}

	username := strings.TrimSpace(req.Username)
	if !isValidNewUsername(username) {
		writeOnzokuError(w, http.StatusBadRequest, "invalid username")
		return
	}

	email := strings.TrimSpace(req.Email)
	if email != "" && !strings.Contains(email, "@") {
		writeOnzokuError(w, http.StatusBadRequest, "invalid email")
		return
	}

	for _, fid := range req.MusicFolderIDs {
		if fid <= 0 {
			writeOnzokuError(w, http.StatusBadRequest, "invalid musicFolderId")
			return
		}
	}

	existingUser, err := s.store.Users.GetUserByUsername(ctx, username)
	if err != nil {
		writeOnzokuError(w, http.StatusInternalServerError, "failed to check username")
		return
	}
	if existingUser != nil {
		writeOnzokuError(w, http.StatusConflict, "username already exists")
		return
	}

	// Generate a cryptographically random 32-byte unguessable internal password
	// so nobody can authenticate with a blank password before claiming the invite.
	randPass, err := generateRandomToken()
	if err != nil {
		writeOnzokuError(w, http.StatusInternalServerError, "failed to generate initial password")
		return
	}
	encPass, err := subsonic.EncryptPassword(randPass)
	if err != nil {
		writeOnzokuError(w, http.StatusInternalServerError, "failed to encrypt initial password")
		return
	}

	roleVals := make(map[string]bool, len(roleParamKeys))
	for _, key := range roleParamKeys {
		roleVals[key] = key == "streamRole" || key == "settingsRole"
	}
	ldapAuth := false
	for k, v := range req.Roles {
		if k == "ldapAuthenticated" {
			ldapAuth = v
			continue
		}
		if _, ok := roleVals[k]; ok {
			roleVals[k] = v
		}
	}

	maxBitRate := req.MaxBitRate
	if maxBitRate < 0 {
		maxBitRate = 0
	}

	user := &db.UserModel{
		ID:                  subsonic.GenerateID(),
		UserName:            username,
		Name:                username,
		Email:               email,
		Password:            encPass,
		LdapAuthenticated:   ldapAuth,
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
		MaxBitRate:          maxBitRate,
	}

	var libs []*db.LibraryModel
	var existingUsers []*db.UserModel
	var libsErr, usersErr error
	if len(req.MusicFolderIDs) == 0 {
		libs, libsErr = s.store.Core.GetAllLibraries(ctx)
		existingUsers, usersErr = s.store.Users.GetAllUsers(ctx)
	}

	if err := s.store.Users.CreateUser(ctx, user); err != nil {
		writeOnzokuError(w, http.StatusInternalServerError, "failed to create user")
		return
	}

	if len(req.MusicFolderIDs) > 0 {
		for _, fid := range req.MusicFolderIDs {
			if err := s.store.Users.GrantLibraryAccess(ctx, user.ID, fid); err != nil {
				s.log.Warn("inviteUser: grant explicit folder", "lib", fid, "err", err)
			}
		}
	} else if libsErr == nil && usersErr == nil {
		for _, l := range libs {
			if l.UserID != "" {
				n, err := s.store.Users.CountLibraryAccess(ctx, l.ID)
				if err != nil || n != len(existingUsers) {
					continue
				}
			}
			if err := s.store.Users.GrantLibraryAccess(ctx, user.ID, l.ID); err != nil {
				s.log.Warn("inviteUser: grant library", "lib", l.ID, "err", err)
			}
		}
	}

	rawToken, expiresAt, err := s.storeInviteToken(ctx, user.ID, inviteKindInvite, req.ExpiresHours)
	if err != nil {
		writeOnzokuError(w, http.StatusInternalServerError, "failed to create invite token")
		return
	}

	s.clearAuthCache()

	w.Header().Set("Cache-Control", "no-store")
	writeOnzokuJSON(w, http.StatusOK, map[string]any{
		"status":    "ok",
		"username":  user.UserName,
		"token":     rawToken,
		"expiresAt": expiresAt,
		"path":      "/invite/" + rawToken,
	})
}

func (s *Server) onzokuAdminUserResetLinkHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeOnzokuError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	ctx := r.Context()

	var req adminUserResetLinkRequest
	if err := decodeJSONBodyLimited(r, &req, maxUserAccountBodyBytes); err != nil {
		if errors.Is(err, errRequestBodyTooLarge) {
			writeOnzokuError(w, http.StatusRequestEntityTooLarge, "request body too large")
			return
		}
		writeOnzokuError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}

	username := strings.TrimSpace(req.Username)
	if username == "" {
		writeOnzokuError(w, http.StatusBadRequest, "missing username")
		return
	}

	user, err := s.store.Users.GetUserByUsername(ctx, username)
	if err != nil {
		writeOnzokuError(w, http.StatusInternalServerError, "failed to look up user")
		return
	}
	if user == nil {
		writeOnzokuError(w, http.StatusNotFound, "user not found")
		return
	}

	rawToken, expiresAt, err := s.storeInviteToken(ctx, user.ID, inviteKindReset, req.ExpiresHours)
	if err != nil {
		writeOnzokuError(w, http.StatusInternalServerError, "failed to create reset token")
		return
	}

	w.Header().Set("Cache-Control", "no-store")
	writeOnzokuJSON(w, http.StatusOK, map[string]any{
		"status":    "ok",
		"username":  user.UserName,
		"token":     rawToken,
		"expiresAt": expiresAt,
		"path":      "/invite/" + rawToken,
	})
}

func (s *Server) onzokuInviteInfoHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodGet {
		writeOnzokuError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	ip, ok := s.checkInviteRateLimit(w, r)
	if !ok {
		return
	}

	token := strings.TrimSpace(r.URL.Query().Get("token"))
	if token == "" {
		s.inviteLimiter().recordFailure(ip, time.Now())
		writeOnzokuError(w, http.StatusNotFound, "invite token not found")
		return
	}

	user, rec, err := s.lookupInviteToken(r.Context(), token)
	if err != nil {
		switch {
		case errors.Is(err, errInviteNotFound):
			s.inviteLimiter().recordFailure(ip, time.Now())
			writeOnzokuError(w, http.StatusNotFound, "invite token not found")
		case errors.Is(err, errInviteExpired):
			s.inviteLimiter().recordFailure(ip, time.Now())
			writeOnzokuError(w, http.StatusGone, "invite token expired")
		default:
			writeOnzokuError(w, http.StatusInternalServerError, "failed to validate invite token")
		}
		return
	}

	writeOnzokuJSON(w, http.StatusOK, map[string]any{
		"status":    "ok",
		"username":  user.UserName,
		"kind":      rec.Kind,
		"expiresAt": rec.ExpiresAt,
	})
}

type inviteHTTPStatusError struct {
	status        int
	message       string
	recordFailure bool
}

func (e *inviteHTTPStatusError) Error() string {
	return e.message
}

func (s *Server) onzokuInviteAcceptHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodPost {
		writeOnzokuError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	ip, ok := s.checkInviteRateLimit(w, r)
	if !ok {
		return
	}

	var req inviteAcceptRequest
	if err := decodeJSONBodyLimited(r, &req, maxUserAccountBodyBytes); err != nil {
		if errors.Is(err, errRequestBodyTooLarge) {
			writeOnzokuError(w, http.StatusRequestEntityTooLarge, "request body too large")
			return
		}
		writeOnzokuError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}

	token := strings.TrimSpace(req.Token)
	if token == "" {
		s.inviteLimiter().recordFailure(ip, time.Now())
		writeOnzokuError(w, http.StatusBadRequest, "missing token")
		return
	}
	if len(req.Password) < 1 {
		writeOnzokuError(w, http.StatusBadRequest, "password is required")
		return
	}

	ctx := r.Context()
	var finalUsername string
	var renamedFrom string

	s.inviteRedeemMu.Lock()
	err := s.store.ExecTx(ctx, func(ts *db.Store) error {
		user, _, err := lookupInviteTokenWithStore(ctx, ts, token)
		if err != nil {
			switch {
			case errors.Is(err, errInviteNotFound):
				return &inviteHTTPStatusError{status: http.StatusNotFound, message: "invite token not found", recordFailure: true}
			case errors.Is(err, errInviteExpired):
				return &inviteHTTPStatusError{status: http.StatusGone, message: "invite token expired", recordFailure: true}
			default:
				return &inviteHTTPStatusError{status: http.StatusInternalServerError, message: "failed to validate invite token"}
			}
		}

		if req.NewUsername != nil {
			newUsername := strings.TrimSpace(*req.NewUsername)
			if newUsername != "" && newUsername != user.UserName {
				if !isValidNewUsername(newUsername) {
					return &inviteHTTPStatusError{status: http.StatusBadRequest, message: "invalid username"}
				}
				existing, err := ts.Users.GetUserByUsername(ctx, newUsername)
				if err != nil {
					return &inviteHTTPStatusError{status: http.StatusInternalServerError, message: "failed to check username"}
				}
				if existing != nil && existing.ID != user.ID {
					return &inviteHTTPStatusError{status: http.StatusConflict, message: "username already exists"}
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
				return &inviteHTTPStatusError{status: http.StatusBadRequest, message: "invalid email"}
			}
			user.Email = email
		}

		encPass, err := subsonic.EncryptPassword(req.Password)
		if err != nil {
			return &inviteHTTPStatusError{status: http.StatusInternalServerError, message: "failed to encrypt password"}
		}
		user.Password = encPass

		if err := ts.Users.UpdateUser(ctx, user); err != nil {
			return &inviteHTTPStatusError{status: http.StatusInternalServerError, message: "failed to update user"}
		}
		if err := ts.Users.DeleteUserProp(ctx, user.ID, inviteTokenPropKey); err != nil {
			return &inviteHTTPStatusError{status: http.StatusInternalServerError, message: "failed to consume invite token"}
		}
		finalUsername = user.UserName
		return nil
	})
	s.inviteRedeemMu.Unlock()

	if err != nil {
		var httpErr *inviteHTTPStatusError
		if errors.As(err, &httpErr) {
			if httpErr.recordFailure {
				s.inviteLimiter().recordFailure(ip, time.Now())
			}
			writeOnzokuError(w, httpErr.status, httpErr.message)
			return
		}
		writeOnzokuError(w, http.StatusInternalServerError, "failed to redeem invite token")
		return
	}

	if renamedFrom != "" && finalUsername != "" && renamedFrom != finalUsername && s.sharedSessions != nil {
		s.sharedSessions.RenameUser(renamedFrom, finalUsername)
	}
	s.clearAuthCache()
	s.inviteLimiter().reset(ip)

	writeOnzokuJSON(w, http.StatusOK, map[string]any{
		"status":   "ok",
		"username": finalUsername,
	})
}

var inviteFallbackTmpl = template.Must(template.New("invite").Parse(`<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>Onzoku — Account Invite</title>
<style>
  :root { color-scheme: dark light; }
  body { font-family: system-ui, -apple-system, sans-serif; margin: 3rem auto; max-width: 34rem; padding: 0 1.25rem; background: #0f0f11; color: #eceef2; }
  h1 { font-size: 1.4rem; margin-bottom: .5rem; }
  p { color: #9ca3af; line-height: 1.5; }
  .open-app { display: inline-block; margin: 1rem 0; padding: .6rem 1.2rem; border-radius: 6px; background: #3b82f6; color: #fff; text-decoration: none; font-weight: 500; }
  .open-app:hover { background: #2563eb; }
</style>
</head>
<body>
<h1>Set up your Onzoku account</h1>
<p>Open this invite link in the Kikite app to choose your password and finish setting up your account.</p>
<p><a class="open-app" href="{{.KikiteURL}}">Open in Kikite</a></p>
</body>
</html>`))

type inviteFallbackData struct {
	KikiteURL template.URL
}

func (s *Server) invitePageHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Frame-Options", "SAMEORIGIN")
	w.Header().Set("Cache-Control", "no-store")

	token := strings.TrimPrefix(r.URL.Path, "/invite/")
	if token == "" || token == "/" || strings.Contains(token, "/") {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if webclient.ServeShareSPA(w, r, s.config.WebDir) {
		return
	}

	w.Header().Set("Content-Security-Policy", uiContentSecurityPolicy)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if r.Method == http.MethodHead {
		return
	}

	serverURL := s.effectivePublicURL()
	if serverURL == "" {
		scheme := "http"
		if r.TLS != nil || strings.EqualFold(strings.TrimSpace(strings.Split(r.Header.Get("X-Forwarded-Proto"), ",")[0]), "https") {
			scheme = "https"
		}
		if r.Host != "" {
			serverURL = scheme + "://" + r.Host
		}
	}
	q := url.Values{}
	if serverURL != "" {
		q.Set("server", serverURL)
	}
	q.Set("token", token)
	kikiteURL := "kikite://invite?" + q.Encode()

	_ = inviteFallbackTmpl.Execute(w, inviteFallbackData{
		KikiteURL: template.URL(kikiteURL),
	})
}
