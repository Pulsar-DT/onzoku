package server

import (
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/ctag07/Lyra/internal/subsonic"
	"github.com/ctag07/Lyra/internal/types"
)

func (s *Server) getSharesHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)

	models, _ := s.store.Interactions.GetShares(ctx, user.ID)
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
		shares = append(shares, m.ToAPI(entries))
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
	desc := q.Get("description")

	var expires *time.Time
	if q.Has("expires") {
		ms, _ := strconv.ParseInt(q.Get("expires"), 10, 64)
		t := time.UnixMilli(ms)
		expires = &t
	}

	id := subsonic.GenerateID()
	_ = s.store.Interactions.CreateShare(ctx, user.ID, id, desc, expires, ids)
	s.respondOK(w, r)
}

func (s *Server) updateShareHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	q := r.Form
	id := q.Get("id")
	desc := q.Get("description")

	var expires *time.Time
	if q.Has("expires") {
		ms, _ := strconv.ParseInt(q.Get("expires"), 10, 64)
		t := time.UnixMilli(ms)
		expires = &t
	}

	_ = s.store.Interactions.UpdateShare(ctx, id, desc, expires)
	s.respondOK(w, r)
}

func (s *Server) deleteShareHandler(w http.ResponseWriter, r *http.Request) {
	_ = s.store.Interactions.DeleteShare(r.Context(), r.Form.Get("id"))
	s.respondOK(w, r)
}
