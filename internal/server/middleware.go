package server

import (
	"context"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/rapidfuge/onzoku/internal/db"
	"github.com/rapidfuge/onzoku/internal/subsonic"
)

func (s *Server) authenticated(requiredRole subsonic.Permission, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()

		params, err := subsonic.ParseParams(r)
		if err != nil {
			s.respond(w, r, subsonic.NewResponse(err))
			return
		}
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
			code := subsonic.ErrUnauthorized
			if requiredRole == subsonic.PermAdmin {
				code = subsonic.ErrForbidden
			}
			s.respondError(w, r, subsonic.NewError(code))
			return
		}

		s.bgWG.Add(1)
		go func(uid string) {
			defer s.bgWG.Done()
			bgCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			_ = s.store.Users.UpdateUserLastLogin(bgCtx, uid)
		}(user.ID)

		ctx = subsonic.NewContext(ctx, &userAPI, params)
		next(w, r.WithContext(ctx))
	}
}

type statusWriter struct {
	http.ResponseWriter
	status int
}

func cors(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Access-Control-Allow-Origin", "*")
		h.Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
		h.Set("Access-Control-Allow-Headers", "Range, Content-Type")
		h.Set("Access-Control-Expose-Headers", "Accept-Ranges, Content-Range, Content-Length")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (w *statusWriter) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (s *Server) accessLog(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if p := r.URL.Path; p == "/admin" || strings.HasPrefix(p, "/admin/") ||
			strings.HasPrefix(p, "/assets/") || strings.HasPrefix(p, "/canvaskit/") {
			next.ServeHTTP(w, r)
			return
		}
		start := time.Now()
		rec := &statusWriter{ResponseWriter: w}
		next.ServeHTTP(rec, r)
		status := rec.status
		if status == 0 {
			status = http.StatusOK
		}
		s.log.Debug("request",
			"method", r.Method,
			"path", r.URL.Path,
			"query", accessLogQuery(r),
			"user", accessLogUser(r),
			"status", status,
			"ms", time.Since(start).Milliseconds(),
		)
	})
}

func accessLogQuery(r *http.Request) string {
	q := r.URL.Query()
	if len(q) == 0 {
		return "-"
	}
	parts := make([]string, 0, len(q))
	for k, vs := range q {
		if k == "p" || k == "t" {
			parts = append(parts, k+"=***")
			continue
		}
		for _, v := range vs {
			parts = append(parts, url.QueryEscape(k)+"="+url.QueryEscape(v))
		}
	}
	sort.Strings(parts)
	return strings.Join(parts, "&")
}

func accessLogUser(r *http.Request) string {
	u := r.URL.Query().Get("u")
	if u == "" {
		_ = r.ParseForm()
		u = r.Form.Get("u")
	}
	if u != "" {
		return u
	}
	if r.URL.Query().Get("apiKey") != "" {
		return "api-key"
	}
	return "-"
}
