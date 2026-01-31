package server

import (
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/ctag07/Lyra/internal/subsonic"
	"github.com/ctag07/Lyra/internal/types"
)

func (s *Server) getBookmarksHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)

	models, err := s.store.Interactions.GetBookmarks(ctx, user.ID)
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}

	bookmarks := make([]types.Bookmark, 0, len(models))
	for _, m := range models {
		cacheKey := fmt.Sprintf("track:%s:%s", user.ID, m.MediaFileID)
		if cached, ok := s.cache.Metadata.Get(cacheKey); ok {
			if data, ok := cached.(*types.Child); ok {
				b := m.ToAPI(*data)
				b.Username = user.Username
				bookmarks = append(bookmarks, b)
				continue
			}
		}

		track, err := s.store.Tracks.GetTrack(ctx, user.ID, m.MediaFileID)
		if err != nil || track == nil {
			continue
		}
		api := track.ToAPI()
		s.cache.Metadata.Set(cacheKey, &api)
		b := m.ToAPI(api)
		b.Username = user.Username
		bookmarks = append(bookmarks, b)
	}

	resp := subsonic.NewResponse(nil)
	resp.Bookmarks = &types.Bookmarks{Bookmark: bookmarks}
	s.respond(w, r, resp)
}

func (s *Server) createBookmarkHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)
	q := r.Form

	id := q.Get("id")
	posStr := q.Get("position")
	comment := q.Get("comment")

	if id == "" || posStr == "" {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		return
	}

	pos, err := strconv.ParseFloat(posStr, 64)
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}

	err = s.store.Interactions.SetBookmark(ctx, user.ID, id, pos, comment)
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}

	s.respondOK(w, r)
}

func (s *Server) deleteBookmarkHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)
	id := r.Form.Get("id")

	if id == "" {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		return
	}

	err := s.store.Interactions.DeleteBookmark(ctx, user.ID, id)
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}

	s.respondOK(w, r)
}

func (s *Server) getPlayQueueHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)

	queue, ok := s.queue.Get(user.ID)
	if !ok {
		s.respondOK(w, r)
		return
	}

	resp := subsonic.NewResponse(nil)
	resp.PlayQueue = queue
	s.respond(w, r, resp)
}

func (s *Server) savePlayQueueHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)
	params := subsonic.ParamsFromContext(ctx)

	q := r.Form
	ids := q["id"]
	currentID := q.Get("current")
	positionStr := q.Get("position")

	if len(ids) == 0 {
		s.queue.Clear(user.ID)
		s.respondOK(w, r)
		return
	}

	entries := make([]types.Child, 0, len(ids))
	for _, id := range ids {
		cacheKey := fmt.Sprintf("track:%s:%s", user.ID, id)
		if cached, ok := s.cache.Metadata.Get(cacheKey); ok {
			if data, ok := cached.(*types.Child); ok {
				entries = append(entries, *data)
				continue
			}
		}

		track, err := s.store.Tracks.GetTrack(ctx, user.ID, id)
		if err == nil && track != nil {
			api := track.ToAPI()
			s.cache.Metadata.Set(cacheKey, &api)
			entries = append(entries, api)
		}
	}

	pos := int64(0)
	if positionStr != "" {
		p, _ := strconv.ParseInt(positionStr, 10, 64)
		pos = p
	}

	newQueue := &types.PlayQueue{
		Current:   currentID,
		Position:  pos,
		Username:  user.Username,
		Changed:   time.Now().Format(time.RFC3339),
		ChangedBy: params.Client,
		Entry:     entries,
	}

	s.queue.Save(user.ID, newQueue)
	s.respondOK(w, r)
}

func (s *Server) getPlayQueueByIndexHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)

	queue, ok := s.queue.Get(user.ID)
	if !ok {
		s.respondOK(w, r)
		return
	}

	// The types.PlayQueue struct in Lyra already contains CurrentIndex
	resp := subsonic.NewResponse(nil)
	resp.PlayQueue = queue
	s.respond(w, r, resp)
}

func (s *Server) savePlayQueueByIndexHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)
	params := subsonic.ParamsFromContext(ctx)

	q := r.Form // Use Form to support POST
	ids := q["id"]
	idxStr := q.Get("currentIndex")
	positionStr := q.Get("position")

	// OS Errata: If id is empty, clear the queue
	if len(ids) == 0 {
		s.queue.Clear(user.ID)
		s.respondOK(w, r)
		return
	}

	// currentIndex is required if ids are present
	if idxStr == "" {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		return
	}

	idx, err := strconv.Atoi(idxStr)
	if err != nil || idx < 0 || idx >= len(ids) {
		// OS Spec: Must respond with error 10 if index is out of bounds
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		return
	}

	entries := make([]types.Child, 0, len(ids))
	for _, id := range ids {
		cacheKey := fmt.Sprintf("track:%s:%s", user.ID, id)
		if cached, ok := s.cache.Metadata.Get(cacheKey); ok {
			if data, ok := cached.(*types.Child); ok {
				entries = append(entries, *data)
				continue
			}
		}

		track, err := s.store.Tracks.GetTrack(ctx, user.ID, id)
		if err == nil && track != nil {
			api := track.ToAPI()
			s.cache.Metadata.Set(cacheKey, &api)
			entries = append(entries, api)
		}
	}

	pos := int64(0)
	if positionStr != "" {
		p, _ := strconv.ParseInt(positionStr, 10, 64)
		pos = p
	}

	newQueue := &types.PlayQueue{
		CurrentIndex: idx,
		// We still set Current (ID) for backward compatibility inside the manager
		Current:   ids[idx],
		Position:  pos,
		Username:  user.Username,
		Changed:   time.Now().Format(time.RFC3339),
		ChangedBy: params.Client,
		Entry:     entries,
	}

	s.queue.Save(user.ID, newQueue)
	s.respondOK(w, r)
}
