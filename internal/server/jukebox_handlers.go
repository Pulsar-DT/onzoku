package server

import (
	"net/http"

	"github.com/ctag07/Lyra/internal/subsonic"
	"github.com/ctag07/Lyra/internal/types"
)

// https://github.com/ebitengine/oto should be used for audio handling

func (s *Server) jukeboxControlHandler(w http.ResponseWriter, r *http.Request) {
	// TODO: Jukebox requires integration with host audio hardware
	// These handlers are currently stubs to fulfill the OpenSubsonic API surface requirements.

	q := r.Form
	action := q.Get("action")

	if action == "" {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		return
	}

	resp := subsonic.NewResponse(nil)

	// According to Subsonic API: 'get' returns jukeboxPlaylist, others return jukeboxStatus
	if action == "get" {
		resp.JukeboxPlaylist = &types.JukeboxPlaylist{
			JukeboxStatus: types.JukeboxStatus{
				CurrentIndex: 0,
				Playing:      false,
				Gain:         1.0,
				Position:     0,
			},
			Entry: []types.Child{},
		}
	} else {
		// Actions: status, set, start, stop, skip, add, clear, remove, shuffle, setGain
		resp.JukeboxStatus = &types.JukeboxStatus{
			CurrentIndex: 0,
			Playing:      false,
			Gain:         1.0,
			Position:     0,
		}
	}

	s.respond(w, r, resp)
}
