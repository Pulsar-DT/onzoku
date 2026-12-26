package server

import (
	"errors"
	"math"
	"net/http"
	"strconv"

	"github.com/pulsar-dt/onzoku/internal/subsonic"
)

func (s *Server) jukeboxControlHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)
	q := r.Form
	action := q.Get("action")

	if action == "" {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		return
	}

	resolveIDs := func() ([]jukeboxEntry, error) {
		ids := q["id"]
		entries := make([]jukeboxEntry, 0, len(ids))
		for _, id := range ids {
			track, err := s.store.Tracks.GetTrack(ctx, user.ID, id)
			if err != nil {
				return nil, err
			}
			if track == nil {
				return nil, errors.New("unknown id " + id)
			}
			entries = append(entries, jukeboxEntry{
				Child: track.ToAPI(),
				Path:  track.Path,
			})
		}
		return entries, nil
	}

	statusResp := func() {
		resp := subsonic.NewResponse(nil)
		st := s.jukebox.status()
		resp.JukeboxStatus = &st
		s.respond(w, r, resp)
	}

	switch action {
	case "get":
		resp := subsonic.NewResponse(nil)
		pl := s.jukebox.playlist()
		resp.JukeboxPlaylist = &pl
		s.respond(w, r, resp)
	case "status":
		statusResp()
	case "set":
		if len(q["id"]) == 0 {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
			return
		}
		entries, err := resolveIDs()
		if err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
			return
		}
		s.jukebox.setQueueEntries(entries)
		statusResp()
	case "start":
		if err := s.jukebox.start(-1); err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
			return
		}
		statusResp()
	case "stop":
		s.jukebox.play(false, -1)
		statusResp()
	case "skip":
		idxStr := q.Get("index")
		if idxStr == "" {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
			return
		}
		idx, err := strconv.Atoi(idxStr)
		if err != nil || idx < 0 {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
			return
		}
		pos := 0
		if offStr := q.Get("offset"); offStr != "" {
			off, err := strconv.Atoi(offStr)
			if err != nil || off < 0 {
				s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
				return
			}
			pos = off
		}
		if err := s.jukebox.skip(idx, pos); err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
			return
		}
		statusResp()
	case "add":
		if len(q["id"]) == 0 {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
			return
		}
		entries, err := resolveIDs()
		if err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
			return
		}
		s.jukebox.addQueueEntries(entries)
		statusResp()
	case "clear":
		s.jukebox.clear()
		statusResp()
	case "remove":
		idxStr := q.Get("index")
		if idxStr == "" {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
			return
		}
		idx, err := strconv.Atoi(idxStr)
		if err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
			return
		}
		if err := s.jukebox.remove(idx); err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
			return
		}
		statusResp()
	case "shuffle":
		s.jukebox.shuffle()
		statusResp()
	case "setGain":
		gainStr := q.Get("gain")
		if gainStr == "" {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
			return
		}
		gain, err := strconv.ParseFloat(gainStr, 64)
		if err != nil || math.IsNaN(gain) || math.IsInf(gain, 0) || gain < 0 || gain > 1 {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
			return
		}
		s.jukebox.setGain(gain)
		statusResp()
	default:
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
	}
}
