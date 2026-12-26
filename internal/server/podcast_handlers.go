package server

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"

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

func (s *Server) getPodcastEpisodeHandler(w http.ResponseWriter, r *http.Request) {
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
	apiEp := ep.ToAPI()
	resp := subsonic.NewResponse(nil)
	resp.PodcastEpisode = &apiEp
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

	if s.podcastWorker == nil {
		s.log.Warn("podcast create channel: podcast worker unavailable")
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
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
	if s.podcastWorker != nil {
		s.podcastWorker.TriggerRefresh()
		s.respondOK(w, r)
		return
	}
	// Fallback for minimal setups where podcastWorker was not started: run async on bgCtx.
	bgCtx := s.bgCtx
	if bgCtx == nil {
		bgCtx = context.Background()
	}
	wkr := podcast.NewWorker(s.store, s.scanner, s.config.DataDir, s.config.PodcastMaxMB, s.log.With("scope", "podcast"))
	s.bgWG.Add(1)
	go func() {
		defer s.bgWG.Done()
		defer wkr.Stop()
		if err := wkr.RefreshAll(bgCtx); err != nil && bgCtx.Err() == nil {
			s.log.Warn("podcast refresh failed", "err", err)
		}
	}()
	s.respondOK(w, r)
}

func (s *Server) deletePodcastChannelHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id := r.Form.Get("id")
	if id == "" {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		return
	}
	ch, err := s.store.Extras.GetChannel(ctx, id)
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	if ch == nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
		return
	}
	episodes, err := s.store.Extras.GetEpisodesByChannel(ctx, id)
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	if err := s.store.Extras.DeleteChannel(ctx, id); err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}

	deletedMediaIDs := make([]string, 0, len(episodes))
	for _, ep := range episodes {
		if mfID := s.cleanupPodcastEpisodeFilesAndDB(ctx, ep); mfID != "" {
			deletedMediaIDs = append(deletedMediaIDs, mfID)
		}
	}
	s.removePodcastChannelDir(id)
	s.finalizePodcastMediaCleanup(ctx, deletedMediaIDs)
	s.respondOK(w, r)
}

func (s *Server) deletePodcastEpisodeHandler(w http.ResponseWriter, r *http.Request) {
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
	if err := s.store.Extras.DeleteEpisode(ctx, id); err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}

	var deletedMediaIDs []string
	if mfID := s.cleanupPodcastEpisodeFilesAndDB(ctx, ep); mfID != "" {
		deletedMediaIDs = append(deletedMediaIDs, mfID)
	}
	s.removeEmptyPodcastChannelDir(ep.ChannelID)
	s.finalizePodcastMediaCleanup(ctx, deletedMediaIDs)
	s.respondOK(w, r)
}

func (s *Server) podcastChannelDir(channelID string) (string, bool) {
	if s.config == nil || s.config.DataDir == "" || channelID == "" {
		return "", false
	}
	if strings.ContainsAny(channelID, `/\`) || channelID == "." || channelID == ".." {
		return "", false
	}
	root := filepath.Clean(filepath.Join(s.config.DataDir, "podcasts"))
	dir := filepath.Clean(filepath.Join(root, channelID))
	rel, err := filepath.Rel(root, dir)
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") {
		return "", false
	}
	return dir, true
}

func (s *Server) cleanupPodcastEpisodeFilesAndDB(ctx context.Context, ep *db.PodcastEpisodeModel) string {
	if ep == nil {
		return ""
	}
	// Remove downloaded files on disk matching <data>/podcasts/<channelID>/<episodeID>.*
	if chDir, ok := s.podcastChannelDir(ep.ChannelID); ok && ep.ID != "" &&
		!strings.ContainsAny(ep.ID, `/\`) && ep.ID != "." && ep.ID != ".." {
		if entries, err := os.ReadDir(chDir); err == nil {
			prefix := ep.ID + "."
			for _, ent := range entries {
				if ent.IsDir() {
					continue
				}
				name := ent.Name()
				if name == ep.ID || strings.HasPrefix(name, prefix) {
					p := filepath.Join(chDir, name)
					if rerr := os.Remove(p); rerr != nil && !os.IsNotExist(rerr) {
						s.log.Warn("podcast cleanup: remove episode file", "path", p, "err", rerr)
					}
					if s.store != nil && s.store.Scanner != nil {
						_ = s.store.Scanner.DeleteScanFileByPath(ctx, p)
					}
				}
			}
		}
	}

	mfID := ""
	if ep.MediaFileID.Valid && ep.MediaFileID.String != "" {
		mfID = ep.MediaFileID.String
	}
	if mfID != "" && s.store != nil && s.store.Scanner != nil {
		if trackPath, err := s.store.Scanner.GetTrackPath(ctx, mfID); err == nil && trackPath != "" {
			if rerr := os.Remove(trackPath); rerr != nil && !os.IsNotExist(rerr) {
				s.log.Warn("podcast cleanup: remove ingested track file", "path", trackPath, "err", rerr)
			}
			_ = s.store.Scanner.DeleteScanFileByPath(ctx, trackPath)
		}
		if err := s.store.Scanner.DeleteTrack(ctx, mfID); err != nil {
			s.log.Warn("podcast cleanup: delete media_file", "mediaFileId", mfID, "err", err)
		}
	}
	return mfID
}

func (s *Server) removePodcastChannelDir(channelID string) {
	chDir, ok := s.podcastChannelDir(channelID)
	if !ok {
		return
	}
	if err := os.RemoveAll(chDir); err != nil && !os.IsNotExist(err) {
		s.log.Warn("podcast cleanup: remove channel dir", "dir", chDir, "err", err)
	}
}

func (s *Server) removeEmptyPodcastChannelDir(channelID string) {
	chDir, ok := s.podcastChannelDir(channelID)
	if !ok {
		return
	}
	// os.Remove only succeeds if the directory is empty.
	_ = os.Remove(chDir)
}

func (s *Server) finalizePodcastMediaCleanup(ctx context.Context, deletedMediaIDs []string) {
	if len(deletedMediaIDs) == 0 {
		return
	}
	if s.store != nil && s.store.Scanner != nil {
		_, _ = s.store.Scanner.DeleteOrphanAlbums(ctx)
		_, _ = s.store.Scanner.DeleteOrphanArtists(ctx)
	}
	if s.transcoder != nil {
		s.transcoder.InvalidateTracks(deletedMediaIDs)
	}
	s.invalidateScanCache()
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
