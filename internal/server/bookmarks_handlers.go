package server

import (
	"net/http"
	"strconv"
	"time"

	"github.com/pulsar-dt/onzoku/internal/subsonic"
	"github.com/pulsar-dt/onzoku/internal/types"
)

func (s *Server) getBookmarksHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)

	models, err := s.store.Interactions.GetBookmarks(ctx, user.ID)
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}

	trackIDs := make([]string, len(models))
	for i, m := range models {
		trackIDs[i] = m.MediaFileID
	}
	hydrated, err := s.hydrateTracksByIDs(ctx, user.ID, trackIDs)
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	trackMap := make(map[string]types.Child, len(hydrated))
	for _, t := range hydrated {
		trackMap[t.ID] = t
	}

	bookmarks := make([]types.Bookmark, 0, len(models))
	for _, m := range models {
		t, ok := trackMap[m.MediaFileID]
		if !ok {
			continue
		}
		b := m.ToAPI(t)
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

	pos, err := strconv.ParseInt(posStr, 10, 64)
	if err != nil || pos < 0 {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		return
	}

	track, err := s.store.Tracks.GetTrack(ctx, user.ID, id)
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	if track == nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
		return
	}

	err = s.store.Interactions.SetBookmark(ctx, user.ID, id, float64(pos), comment)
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

	queue, ok, err := s.queue.Get(user.ID)
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	if !ok {
		s.respondOK(w, r)
		return
	}

	resp := subsonic.NewResponse(nil)
	resp.PlayQueue = queue
	s.respond(w, r, resp)
}

const maxPlayQueueEntries = 5000

func (s *Server) savePlayQueueHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)
	params := subsonic.ParamsFromContext(ctx)

	q := r.Form
	ids := q["id"]
	currentID := q.Get("current")
	positionStr := q.Get("position")

	if len(ids) == 0 {
		if err := s.queue.Clear(user.ID); err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
		s.respondOK(w, r)
		return
	}
	if len(ids) > maxPlayQueueEntries {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}

	libGen := s.libAccessGen()
	entries, err := s.hydrateTracksByIDs(ctx, user.ID, ids)
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}

	currentIndex := 0
	if currentID != "" {
		found := false
		for i, e := range entries {
			if e.ID == currentID {
				currentIndex = i
				found = true
				break
			}
		}
		if !found {
			currentID = ""
			currentIndex = 0
		}
	}

	pos := int64(0)
	if positionStr != "" {
		p, _ := strconv.ParseInt(positionStr, 10, 64)
		pos = p
	}

	newQueue := &types.PlayQueue{
		CurrentIndex: currentIndex,
		Current:      currentID,
		Position:     pos,
		Username:     user.Username,
		Changed:      time.Now().Format(time.RFC3339),
		ChangedBy:    params.Client,
		Entry:        entries,
	}

	if err := s.queue.SaveWithLibGen(user.ID, newQueue, libGen); err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	s.respondOK(w, r)
}

func (s *Server) getPlayQueueByIndexHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)

	queue, ok, err := s.queue.Get(user.ID)
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	if !ok {
		s.respondOK(w, r)
		return
	}

	hasCurrent := false
	idx := queue.CurrentIndex
	if queue.Current != "" {
		if idx >= 0 && idx < len(queue.Entry) && queue.Entry[idx].ID == queue.Current {
			hasCurrent = true
		} else {
			for i, e := range queue.Entry {
				if e.ID == queue.Current {
					idx = i
					hasCurrent = true
					break
				}
			}
		}
	} else if idx > 0 && idx < len(queue.Entry) {
		hasCurrent = true
	}

	pq := &types.PlayQueueByIndex{
		Position:  queue.Position,
		Username:  queue.Username,
		Changed:   queue.Changed,
		ChangedBy: queue.ChangedBy,
		Entry:     queue.Entry,
	}
	if hasCurrent {
		currentIdx := idx
		pq.CurrentIndex = &currentIdx
	}

	resp := subsonic.NewResponse(nil)
	resp.PlayQueueByIndex = pq
	s.respond(w, r, resp)
}

func (s *Server) savePlayQueueByIndexHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)
	params := subsonic.ParamsFromContext(ctx)

	q := r.Form
	ids := q["id"]
	idxStr := q.Get("currentIndex")
	positionStr := q.Get("position")

	if len(ids) == 0 {
		if err := s.queue.Clear(user.ID); err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
		s.respondOK(w, r)
		return
	}
	if len(ids) > maxPlayQueueEntries {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}

	if idxStr == "" {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		return
	}

	idx, err := strconv.Atoi(idxStr)
	if err != nil || idx < 0 || idx >= len(ids) {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		return
	}

	libGen := s.libAccessGen()
	entries, err := s.hydrateTracksByIDs(ctx, user.ID, ids)
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}

	currentID := ids[idx]
	remappedIdx := 0
	found := false
	ePos := 0
	for i, id := range ids {
		if ePos < len(entries) && entries[ePos].ID == id {
			if i == idx {
				remappedIdx = ePos
				found = true
				break
			}
			ePos++
		}
		if i == idx {
			break
		}
	}
	if !found {
		if len(entries) == 0 {
			currentID = ""
			remappedIdx = 0
		} else {
			if ePos >= len(entries) {
				remappedIdx = len(entries) - 1
			} else {
				remappedIdx = ePos
			}
			currentID = entries[remappedIdx].ID
		}
	}

	pos := int64(0)
	if positionStr != "" {
		p, _ := strconv.ParseInt(positionStr, 10, 64)
		pos = p
	}

	newQueue := &types.PlayQueue{
		CurrentIndex: remappedIdx,
		Current:      currentID,
		Position:     pos,
		Username:     user.Username,
		Changed:      time.Now().Format(time.RFC3339),
		ChangedBy:    params.Client,
		Entry:        entries,
	}

	if err := s.queue.SaveWithLibGen(user.ID, newQueue, libGen); err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	s.respondOK(w, r)
}
