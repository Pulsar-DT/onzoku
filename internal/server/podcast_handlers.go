package server

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/pulsar-dt/onzoku/internal/db"
	"github.com/pulsar-dt/onzoku/internal/podcast"
	"github.com/pulsar-dt/onzoku/internal/scanner"
	"github.com/pulsar-dt/onzoku/internal/subsonic"
	"github.com/pulsar-dt/onzoku/internal/types"
)

func (s *Server) getPodcastsHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id := r.Form.Get("id")
	includeEpisodes := true
	if v := r.Form.Get("includeEpisodes"); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
			return
		}
		includeEpisodes = b
	}

	var channels []types.PodcastChannel
	if id != "" {
		m, err := s.store.Extras.GetChannel(ctx, id)
		if err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
		if m != nil {
			channels = append(channels, m.ToAPI(nil))
		}
	} else {
		models, err := s.store.Extras.GetAllChannels(ctx)
		if err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
		for _, m := range models {
			channels = append(channels, m.ToAPI(nil))
		}
	}

	if includeEpisodes {
		for i := range channels {
			eps, err := s.store.Extras.GetEpisodesByChannel(ctx, channels[i].ID)
			if err != nil {
				s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
				return
			}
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

	models, err := s.store.Extras.GetNewestEpisodes(r.Context(), count)
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	eps := make([]types.PodcastEpisode, len(models))
	for i, m := range models {
		eps[i] = m.ToAPI()
	}

	resp := subsonic.NewResponse(nil)
	resp.NewestPodcasts = &types.NewestPodcasts{Episode: eps}
	s.respond(w, r, resp)
}

func (s *Server) importFeed(ctx context.Context, feedURL string) error {
	chID := scanner.StableID("podcastchannel|" + strings.ToLower(feedURL))

	feed, err := podcast.Fetch(ctx, feedURL)
	if err != nil {
		return s.store.Extras.CreateChannel(ctx, &db.PodcastChannelModel{
			ID:           chID,
			URL:          feedURL,
			Status:       "error",
			ErrorMessage: err.Error(),
		})
	}

	if err := s.store.Extras.CreateChannel(ctx, &db.PodcastChannelModel{
		ID:               chID,
		URL:              feedURL,
		Title:            feed.Title,
		Description:      feed.Description,
		OriginalImageURL: feed.ImageURL,
		Status:           "completed",
	}); err != nil {
		return err
	}
	for _, e := range feed.Episodes {
		ep := &db.PodcastEpisodeModel{
			ID:          scanner.StableID("podcastepisode|" + strings.ToLower(e.URL)),
			ChannelID:   chID,
			Enclosure:   e.URL,
			Title:       e.Title,
			Description: e.Description,
			Status:      "new",
			Duration:    e.Duration,
			FileSize:    e.Size,
		}
		if !e.PubDate.IsZero() {
			ep.PublishDate.Valid = true
			ep.PublishDate.Time = e.PubDate
		}
		if err := s.store.Extras.UpsertEpisode(ctx, ep); err != nil {
			return err
		}
	}
	return nil
}

func (s *Server) createPodcastChannelHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	feedURL := r.Form.Get("url")
	if feedURL == "" {
		feedURL = r.Form.Get("id")
	}
	u, err := url.Parse(feedURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		return
	}
	if existing, _ := s.store.Extras.GetChannel(ctx, scanner.StableID("podcastchannel|"+strings.ToLower(feedURL))); existing != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		return
	}

	if _, err := s.podcastWorker.EnsureLibrary(ctx); err != nil {
		s.log.Warn("podcast ensure library", "err", err)
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}

	if err := s.importFeed(ctx, feedURL); err != nil {
		s.log.Warn("podcast create channel", "url", feedURL, "err", err)
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	s.respondOK(w, r)
}

func (s *Server) refreshPodcastsHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	channels, err := s.store.Extras.GetAllChannels(ctx)
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	for _, ch := range channels {
		feed, ferr := podcast.Fetch(ctx, ch.URL)
		now := time.Now()
		if ferr != nil {
			s.log.Warn("podcast refresh", "channel", ch.ID, "err", ferr)
			_ = s.store.Extras.UpdateChannel(ctx, ch.ID, ch.Title, ch.Description, ch.CoverArt, ch.OriginalImageURL, "error", ferr.Error(), now)
			continue
		}
		_ = s.store.Extras.UpdateChannel(ctx, ch.ID, feed.Title, feed.Description, ch.CoverArt, feed.ImageURL, "completed", "", now)
		for _, e := range feed.Episodes {
			ep := &db.PodcastEpisodeModel{
				ID:          scanner.StableID("podcastepisode|" + strings.ToLower(e.URL)),
				ChannelID:   ch.ID,
				Enclosure:   e.URL,
				Title:       e.Title,
				Description: e.Description,
				Status:      "new",
				Duration:    e.Duration,
				FileSize:    e.Size,
			}
			if !e.PubDate.IsZero() {
				ep.PublishDate.Valid = true
				ep.PublishDate.Time = e.PubDate
			}
			if err := s.store.Extras.UpsertEpisode(ctx, ep); err != nil {
				s.log.Warn("podcast refresh: upsert episode", "channel", ch.ID, "err", err)
			}
		}
	}
	s.respondOK(w, r)
}

func (s *Server) deletePodcastChannelHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id := r.Form.Get("id")
	if id == "" {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		return
	}
	if ch, err := s.store.Extras.GetChannel(ctx, id); err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	} else if ch == nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
		return
	} else if err := s.store.Extras.DeleteChannel(ctx, id); err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	s.respondOK(w, r)
}

func (s *Server) deletePodcastEpisodeHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id := r.Form.Get("id")
	if id == "" {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		return
	}
	if ep, err := s.store.Extras.GetEpisode(ctx, id); err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	} else if ep == nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
		return
	} else if err := s.store.Extras.DeleteEpisode(ctx, id); err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	s.respondOK(w, r)
}

func (s *Server) downloadPodcastEpisodeHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id := r.Form.Get("id")
	if id == "" {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		return
	}
	ep, err := s.store.Extras.GetEpisode(ctx, id)
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	if ep == nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
		return
	}
	if ep.Status == "new" || ep.Status == "error" {
		if err := s.store.Extras.SetEpisodeStatus(ctx, id, "downloading"); err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
	}
	s.respondOK(w, r)
}
