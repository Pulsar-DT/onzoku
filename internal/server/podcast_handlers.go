package server

import (
	"net/http"
	"strconv"

	"github.com/ctag07/Lyra/internal/subsonic"
	"github.com/ctag07/Lyra/internal/types"
)

func (s *Server) getPodcastsHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id := r.Form.Get("id")
	includeEpisodes, _ := strconv.ParseBool(r.Form.Get("includeEpisodes"))

	var channels []types.PodcastChannel
	if id != "" {
		m, _ := s.store.Extras.GetChannel(ctx, id)
		if m != nil {
			channels = append(channels, m.ToAPI(nil))
		}
	} else {
		models, _ := s.store.Extras.GetAllChannels(ctx)
		for _, m := range models {
			channels = append(channels, m.ToAPI(nil))
		}
	}

	if includeEpisodes {
		for i := range channels {
			eps, _ := s.store.Extras.GetEpisodesByChannel(ctx, channels[i].ID)
			apiEps := make([]types.PodcastEpisode, len(eps))
			for j, e := range eps {
				apiEps[j] = e.ToAPI()
			}
			channels[i].Episode = apiEps
		}
	}

	resp := subsonic.NewResponse(nil)
	resp.Podcasts = &types.Podcasts{Channel: channels}
	s.respond(w, r, resp)
}

func (s *Server) getNewestPodcastsHandler(w http.ResponseWriter, r *http.Request) {
	count, _ := strconv.Atoi(r.Form.Get("count"))
	if count <= 0 {
		count = 20
	}

	models, _ := s.store.Extras.GetNewestEpisodes(r.Context(), count)
	eps := make([]types.PodcastEpisode, len(models))
	for i, m := range models {
		eps[i] = m.ToAPI()
	}

	resp := subsonic.NewResponse(nil)
	resp.NewestPodcasts = &types.NewestPodcasts{Episode: eps}
	s.respond(w, r, resp)
}

func (s *Server) refreshPodcastsHandler(w http.ResponseWriter, r *http.Request) {
	// TODO: Requires RSS background worker
	s.respondOK(w, r)
}

func (s *Server) createPodcastChannelHandler(w http.ResponseWriter, r *http.Request) {
	// TODO: Requires RSS parsing before creation
	s.respondOK(w, r)
}

func (s *Server) deletePodcastChannelHandler(w http.ResponseWriter, r *http.Request) {
	_ = s.store.Extras.DeleteChannel(r.Context(), r.Form.Get("id"))
	s.respondOK(w, r)
}

func (s *Server) deletePodcastEpisodeHandler(w http.ResponseWriter, r *http.Request) {
	_ = s.store.Extras.DeleteEpisode(r.Context(), r.Form.Get("id"))
	s.respondOK(w, r)
}

func (s *Server) downloadPodcastEpisodeHandler(w http.ResponseWriter, r *http.Request) {
	// TODO: Requires download manager
	s.respondOK(w, r)
}
