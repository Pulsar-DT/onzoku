package server

import (
	"crypto/sha256"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/rapidfuge/onzoku/internal/subsonic"
	"github.com/rapidfuge/onzoku/internal/types"
)

// HashSharePassword returns the sha256-hex of the plaintext share password; "" in → "" out (no password).
func HashSharePassword(pw string) string {
	if pw == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(pw))
	return fmt.Sprintf("%x", sum)
}

func verifySharePassword(storedHash, provided string) bool {
	if storedHash == "" {
		return provided == ""
	}
	return HashSharePassword(provided) == storedHash
}

func (s *Server) sharePublicURL(shareID string) string {
	return s.config.PublicURLBase() + "/share/" + shareID
}

func (s *Server) requestPublicBase(r *http.Request) string {
	if s.config.PublicURL != "" || r == nil {
		return s.config.PublicURLBase()
	}
	host := strings.TrimSpace(strings.Split(r.Header.Get("X-Forwarded-Host"), ",")[0])
	if host == "" {
		host = strings.TrimSpace(r.Host)
	}
	if host == "" {
		return s.config.PublicURLBase()
	}
	scheme := "http"
	if proto := strings.TrimSpace(strings.Split(r.Header.Get("X-Forwarded-Proto"), ",")[0]); strings.EqualFold(proto, "https") {
		scheme = "https"
	} else if proto == "" && r.TLS != nil {
		scheme = "https"
	}
	return scheme + "://" + host
}

func (s *Server) sharePublicURLForRequest(r *http.Request, shareID string) string {
	return s.requestPublicBase(r) + "/share/" + shareID
}

func (s *Server) noteShareVisit(shareID string) bool {
	now := time.Now()
	s.shareVisitMu.Lock()
	defer s.shareVisitMu.Unlock()
	if s.shareVisits == nil {
		s.shareVisits = make(map[string]time.Time)
	}
	if last, ok := s.shareVisits[shareID]; ok && now.Sub(last) < 60*time.Second {
		return false
	}
	s.shareVisits[shareID] = now
	return true
}

func (s *Server) getSharesHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)

	models, err := s.store.Interactions.GetShares(ctx, user.ID)
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	shares := make([]types.Share, 0, len(models))
	for _, m := range models {
		fIDs, _ := s.store.Interactions.GetShareFiles(ctx, m.ID)
		entries := make([]types.Child, 0)
		for _, id := range fIDs {
			cacheKey := fmt.Sprintf("track:%s:%s", user.ID, id)
			if cached, ok := s.cache.Metadata.Get(cacheKey); ok {
				if data, ok := cached.(*types.Child); ok {
					entries = append(entries, *data)
					continue
				}
			}

			if t, _ := s.store.Tracks.GetTrack(ctx, user.ID, id); t != nil {
				api := t.ToAPI()
				s.cache.Metadata.Set(cacheKey, &api)
				entries = append(entries, api)
			}
		}
		sh := m.ToAPI(entries)
		sh.URL = s.sharePublicURLForRequest(r, m.ID)
		shares = append(shares, sh)
	}

	resp := subsonic.NewResponse(nil)
	resp.Shares = &types.Shares{Share: shares}
	s.respond(w, r, resp)
}

func (s *Server) createShareHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)
	q := r.Form

	ids := q["id"]
	if len(ids) == 0 {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		return
	}
	desc := q.Get("description")

	var expires *time.Time
	if q.Has("expires") {
		ms, err := strconv.ParseInt(q.Get("expires"), 10, 64)
		if err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
			return
		}
		t := time.UnixMilli(ms)
		expires = &t
	}

	id := subsonic.GenerateID()
	err := s.store.Interactions.CreateShare(ctx, user.ID, id, desc, HashSharePassword(q.Get("password")), expires, ids)
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	entries := make([]types.Child, 0, len(ids))
	for _, tid := range ids {
		if t, _ := s.store.Tracks.GetTrack(ctx, user.ID, tid); t != nil {
			entries = append(entries, t.ToAPI())
		}
	}
	sh := types.Share{
		ID:          id,
		URL:         s.sharePublicURLForRequest(r, id),
		Description: desc,
		Username:    user.Username,
		Created:     time.Now().Format(time.RFC3339),
		Entry:       entries,
	}
	if expires != nil {
		sh.Expires = expires.Format(time.RFC3339)
	}
	resp := subsonic.NewResponse(nil)
	resp.Shares = &types.Shares{Share: []types.Share{sh}}
	s.respond(w, r, resp)
}

func (s *Server) updateShareHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)
	q := r.Form
	id := q.Get("id")
	if id == "" {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		return
	}
	desc := q.Get("description")

	sh, err := s.store.Interactions.GetShare(ctx, id)
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	if sh == nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
		return
	}
	if sh.UserID != user.ID && !user.AdminRole {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
		return
	}

	if !q.Has("description") {
		desc = sh.Description
	}

	var expires *time.Time
	if q.Has("expires") {
		ms, err := strconv.ParseInt(q.Get("expires"), 10, 64)
		if err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
			return
		}
		t := time.UnixMilli(ms)
		expires = &t
	}

	var pwHash *string
	if q.Has("password") {
		h := HashSharePassword(q.Get("password"))
		pwHash = &h
	}

	if err := s.store.Interactions.UpdateShare(ctx, id, desc, pwHash, expires); err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	s.respondOK(w, r)
}

func (s *Server) deleteShareHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)
	id := r.Form.Get("id")
	if id == "" {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		return
	}
	sh, err := s.store.Interactions.GetShare(ctx, id)
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	if sh == nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
		return
	}
	if sh.UserID != user.ID && !user.AdminRole {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
		return
	}
	if err := s.store.Interactions.DeleteShare(ctx, id); err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	s.respondOK(w, r)
}
