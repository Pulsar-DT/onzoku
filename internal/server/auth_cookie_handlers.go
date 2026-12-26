package server

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/pulsar-dt/onzoku/internal/db"
	"github.com/pulsar-dt/onzoku/internal/subsonic"
)

const (
	sessionCookieName       = "onzoku_session"
	sessionCookieVersion    = 1
	sessionCookieDefaultTTL = 30 * 24 * time.Hour
	sessionCookieDomainSep  = "onzoku-session-cookie-v1:"
	maxSessionLoginBodySize = 16 << 10 // 16 KiB
)

var (
	errSessionCookieInvalid = errors.New("invalid session cookie")
	errSessionCookieExpired = errors.New("session cookie expired")

	// sessionCookieNow is overridable in tests for deterministic expiration checks.
	sessionCookieNow = time.Now
)

type sessionCookiePayload struct {
	Version   int    `json:"v"`
	UserID    string `json:"uid"`
	Username  string `json:"u,omitempty"`
	IssuedAt  int64  `json:"iat"`
	ExpiresAt int64  `json:"exp"`
}

type sessionLoginRequest struct {
	Username string `json:"username"`
	Password string `json:"password"`
	U        string `json:"u"`
	P        string `json:"p"`
	Token    string `json:"t"`
	Salt     string `json:"s"`
	APIKey   string `json:"apiKey"`
}

func extractBearerToken(r *http.Request) (string, bool) {
	if r == nil {
		return "", false
	}
	auth := strings.TrimSpace(r.Header.Get("Authorization"))
	if len(auth) < len("Bearer ") || !strings.EqualFold(auth[:len("Bearer ")], "Bearer ") {
		return "", false
	}
	tok := strings.TrimSpace(auth[len("Bearer "):])
	if tok == "" {
		return "", false
	}
	return tok, true
}

func sessionCookieSigningKey() ([]byte, error) {
	mk := subsonic.MasterKey()
	if len(mk) == 0 {
		return nil, errors.New("master key not initialized")
	}
	h := sha256.New()
	_, _ = h.Write([]byte(sessionCookieDomainSep))
	_, _ = h.Write(mk)
	return h.Sum(nil), nil
}

func signSessionCookie(userID, username string, now time.Time, ttl time.Duration) (string, time.Time, error) {
	if strings.TrimSpace(userID) == "" || ttl <= 0 {
		return "", time.Time{}, errSessionCookieInvalid
	}
	key, err := sessionCookieSigningKey()
	if err != nil {
		return "", time.Time{}, err
	}
	exp := now.UTC().Add(ttl)
	payload := sessionCookiePayload{
		Version:   sessionCookieVersion,
		UserID:    userID,
		Username:  username,
		IssuedAt:  now.UTC().Unix(),
		ExpiresAt: exp.Unix(),
	}
	rawPayload, err := json.Marshal(payload)
	if err != nil {
		return "", time.Time{}, err
	}
	payloadB64 := base64.RawURLEncoding.EncodeToString(rawPayload)

	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(payloadB64))
	sigB64 := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	return payloadB64 + "." + sigB64, exp, nil
}

func verifySessionCookie(token string, now time.Time) (*sessionCookiePayload, error) {
	token = strings.TrimSpace(token)
	if token == "" {
		return nil, errSessionCookieInvalid
	}
	dot := strings.IndexByte(token, '.')
	if dot <= 0 || dot >= len(token)-1 || strings.IndexByte(token[dot+1:], '.') != -1 {
		return nil, errSessionCookieInvalid
	}
	payloadB64 := token[:dot]
	sigB64 := token[dot+1:]

	key, err := sessionCookieSigningKey()
	if err != nil {
		return nil, err
	}
	sig, err := base64.RawURLEncoding.Strict().DecodeString(sigB64)
	if err != nil {
		return nil, errSessionCookieInvalid
	}
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(payloadB64))
	expected := mac.Sum(nil)
	if !hmac.Equal(sig, expected) {
		return nil, errSessionCookieInvalid
	}

	rawPayload, err := base64.RawURLEncoding.Strict().DecodeString(payloadB64)
	if err != nil {
		return nil, errSessionCookieInvalid
	}
	var payload sessionCookiePayload
	if err := json.Unmarshal(rawPayload, &payload); err != nil {
		return nil, errSessionCookieInvalid
	}
	if payload.Version != sessionCookieVersion || strings.TrimSpace(payload.UserID) == "" || payload.ExpiresAt <= 0 {
		return nil, errSessionCookieInvalid
	}
	if now.UTC().Unix() >= payload.ExpiresAt {
		return nil, errSessionCookieExpired
	}
	return &payload, nil
}

func (s *Server) sessionCookieSecure(r *http.Request) bool {
	if s.requestIsHTTPS(r) {
		return true
	}
	if r == nil {
		return false
	}
	proto := strings.TrimSpace(strings.Split(r.Header.Get("X-Forwarded-Proto"), ",")[0])
	return strings.EqualFold(proto, "https")
}

// onzokuSessionLoginHandler authenticates a user (via username/password, Subsonic token+salt,
// or API key / Authorization: Bearer) and sets a signed HttpOnly session cookie.
func (s *Server) onzokuSessionLoginHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		writeOnzokuError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	now := sessionCookieNow()
	failKey := authFailKey{srv: s, ip: s.authClientIP(r)}
	if !authLimiter.allow(failKey, now) {
		retryAfter := int(authFailWindow.Seconds())
		if retryAfter < 1 {
			retryAfter = 1
		}
		w.Header().Set("Retry-After", strconv.Itoa(retryAfter))
		writeOnzokuError(w, http.StatusTooManyRequests, "too many authentication attempts")
		return
	}

	var req sessionLoginRequest
	if bearer, ok := extractBearerToken(r); ok {
		req.APIKey = bearer
	}

	ct := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type")))
	if strings.HasPrefix(ct, "application/json") && r.Body != nil {
		body := io.LimitReader(r.Body, maxSessionLoginBodySize+1)
		raw, err := io.ReadAll(body)
		if err != nil {
			writeOnzokuError(w, http.StatusBadRequest, "failed to read request body")
			return
		}
		if len(raw) > maxSessionLoginBodySize {
			writeOnzokuError(w, http.StatusRequestEntityTooLarge, "request body too large")
			return
		}
		if len(strings.TrimSpace(string(raw))) > 0 {
			if err := json.Unmarshal(raw, &req); err != nil {
				writeOnzokuError(w, http.StatusBadRequest, "invalid json body")
				return
			}
		}
	} else {
		if r.Body != nil {
			r.Body = http.MaxBytesReader(w, r.Body, maxSessionLoginBodySize)
		}
		_ = r.ParseForm()
		if req.Username == "" {
			req.Username = r.Form.Get("username")
		}
		if req.U == "" {
			req.U = r.Form.Get("u")
		}
		if req.Password == "" {
			req.Password = r.Form.Get("password")
		}
		if req.P == "" {
			req.P = r.Form.Get("p")
		}
		if req.Token == "" {
			req.Token = r.Form.Get("t")
		}
		if req.Salt == "" {
			req.Salt = r.Form.Get("s")
		}
		if req.APIKey == "" {
			req.APIKey = r.Form.Get("apiKey")
		}
	}

	username := strings.TrimSpace(req.Username)
	if username == "" {
		username = strings.TrimSpace(req.U)
	}
	password := req.Password
	if password == "" {
		password = req.P
	}
	apiKey := strings.TrimSpace(req.APIKey)

	ctx := r.Context()
	var user *db.UserModel

	switch {
	case apiKey != "":
		hashed := subsonic.HashAPIKey(apiKey)
		keyModel, err := s.store.Users.GetAPIKeyByHash(ctx, hashed)
		if err != nil || keyModel == nil {
			authLimiter.recordFailure(failKey, now)
			writeOnzokuError(w, http.StatusUnauthorized, "invalid credentials")
			return
		}
		if keyModel.ExpiresAt.Valid && now.After(keyModel.ExpiresAt.Time) {
			authLimiter.recordFailure(failKey, now)
			writeOnzokuError(w, http.StatusUnauthorized, "invalid credentials")
			return
		}
		u, err := s.store.Users.GetUser(ctx, keyModel.UserID)
		if err != nil || u == nil {
			authLimiter.recordFailure(failKey, now)
			writeOnzokuError(w, http.StatusUnauthorized, "invalid credentials")
			return
		}
		user = u
		s.maybeUpdateAPIKeyLastUsed(keyModel.ID, s.authClientIP(r))

	case username != "" && (password != "" || (req.Token != "" && req.Salt != "")):
		u, err := s.store.Users.GetUserByUsername(ctx, username)
		if err != nil || u == nil {
			authLimiter.recordFailure(failKey, now)
			writeOnzokuError(w, http.StatusUnauthorized, "invalid credentials")
			return
		}
		params := &subsonic.Params{
			Username: username,
			Password: password,
			Token:    req.Token,
			Salt:     req.Salt,
		}
		if !subsonic.ValidateCredentials(u.Password, params) {
			authLimiter.recordFailure(failKey, now)
			writeOnzokuError(w, http.StatusUnauthorized, "invalid credentials")
			return
		}
		user = u

	default:
		writeOnzokuError(w, http.StatusBadRequest, "missing credentials")
		return
	}

	signed, expiresAt, err := signSessionCookie(user.ID, user.UserName, now, sessionCookieDefaultTTL)
	if err != nil {
		s.log.Warn("session login: sign cookie failed", "user", user.ID, "err", err)
		writeOnzokuError(w, http.StatusInternalServerError, "failed to create session")
		return
	}

	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    signed,
		Path:     "/",
		Expires:  expiresAt,
		MaxAge:   int(sessionCookieDefaultTTL.Seconds()),
		HttpOnly: true,
		Secure:   s.sessionCookieSecure(r),
		SameSite: http.SameSiteLaxMode,
	})

	s.maybeUpdateLastLogin(user.ID)

	writeOnzokuJSON(w, http.StatusOK, map[string]any{
		"ok":        true,
		"userId":    user.ID,
		"username":  user.UserName,
		"adminRole": user.RoleAdmin,
		"expiresAt": expiresAt.UTC().Format(time.RFC3339),
	})
}

// onzokuSessionLogoutHandler clears the onzoku_session HttpOnly cookie.
func (s *Server) onzokuSessionLogoutHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		writeOnzokuError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    "",
		Path:     "/",
		Expires:  time.Unix(0, 0).UTC(),
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   s.sessionCookieSecure(r),
		SameSite: http.SameSiteLaxMode,
	})

	writeOnzokuJSON(w, http.StatusOK, map[string]any{
		"ok": true,
	})
}
