package server

import (
	"context"
	"encoding/json"
	"io"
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
	if s.podcastWorker != nil {
		_ = s.podcastWorker.DeleteChannelPolicy(id)
	} else if s.config != nil {
		_ = podcast.DeleteChannelPolicy(s.config.DataDir, id)
	}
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
	if ep.Status == "new" || ep.Status == "error" || ep.Status == "skipped" {
		if err := s.store.Extras.SetEpisodeStatus(ctx, id, "downloading"); err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
	}
	s.respondOK(w, r)
}

// onzokuPodcastOPMLExportHandler exports all subscribed podcast channels as an OPML 2.0 XML document.
func (s *Server) onzokuPodcastOPMLExportHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeOnzokuError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	channels, err := s.store.Extras.GetAllChannels(r.Context())
	if err != nil {
		writeOnzokuError(w, http.StatusInternalServerError, "failed to load podcast channels")
		return
	}
	xmlBytes, err := podcast.ExportChannelsOPML("Onzoku Podcasts", channels)
	if err != nil {
		writeOnzokuError(w, http.StatusInternalServerError, "failed to generate opml")
		return
	}
	w.Header().Set("Content-Type", "application/xml; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="podcasts.opml"`)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(xmlBytes)
}

// onzokuPodcastOPMLImportHandler imports podcast subscriptions from an OPML 2.0 XML document.
// Accepts a raw XML body, multipart form file ("file"), or form field ("opml").
func (s *Server) onzokuPodcastOPMLImportHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeOnzokuError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	ctx := r.Context()

	var reader io.Reader
	ct := strings.ToLower(r.Header.Get("Content-Type"))
	switch {
	case strings.HasPrefix(ct, "multipart/form-data"):
		if err := r.ParseMultipartForm(6 << 20); err != nil {
			writeOnzokuError(w, http.StatusBadRequest, "invalid multipart form")
			return
		}
		if f, _, err := r.FormFile("file"); err == nil {
			defer func() { _ = f.Close() }()
			reader = f
		} else if raw := strings.TrimSpace(r.FormValue("opml")); raw != "" {
			reader = strings.NewReader(raw)
		}
	case strings.HasPrefix(ct, "application/x-www-form-urlencoded"):
		if raw := strings.TrimSpace(r.FormValue("opml")); raw != "" {
			reader = strings.NewReader(raw)
		}
	default:
		if r.Body != nil {
			reader = http.MaxBytesReader(w, r.Body, 5<<20+1024)
		}
	}
	if reader == nil {
		writeOnzokuError(w, http.StatusBadRequest, "missing opml payload")
		return
	}

	if s.podcastWorker != nil {
		if _, err := s.podcastWorker.EnsureLibrary(ctx); err != nil {
			s.log.Warn("podcast opml import: ensure library", "err", err)
			writeOnzokuError(w, http.StatusInternalServerError, "failed to ensure podcast library")
			return
		}
	}

	res, err := podcast.ImportOPML(ctx, s.store, reader, nil)
	if err != nil {
		writeOnzokuError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeOnzokuJSON(w, http.StatusOK, res)
}

type podcastChannelConfigPayload struct {
	ID           string `json:"id"`
	ChannelID    string `json:"channelId"`
	AutoDownload *bool  `json:"autoDownload"`
	KeepLatest   *int   `json:"keepLatest"`
}

// onzokuPodcastChannelConfigHandler gets or updates per-channel auto-download and retention settings.
func (s *Server) onzokuPodcastChannelConfigHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	dataDir := ""
	if s.config != nil {
		dataDir = s.config.DataDir
	}

	switch r.Method {
	case http.MethodGet:
		id := strings.TrimSpace(r.FormValue("id"))
		if id == "" {
			id = strings.TrimSpace(r.FormValue("channelId"))
		}
		if id == "" {
			var (
				all map[string]podcast.ChannelPolicy
				err error
			)
			if s.podcastWorker != nil {
				all, err = s.podcastWorker.GetAllChannelPolicies()
			} else {
				all, err = podcast.LoadChannelPolicies(dataDir)
			}
			if err != nil {
				writeOnzokuError(w, http.StatusInternalServerError, "failed to load podcast channel policies")
				return
			}
			writeOnzokuJSON(w, http.StatusOK, map[string]any{"policies": all})
			return
		}
		ch, err := s.store.Extras.GetChannel(ctx, id)
		if err != nil {
			writeOnzokuError(w, http.StatusInternalServerError, "failed to load podcast channel")
			return
		}
		if ch == nil {
			writeOnzokuError(w, http.StatusNotFound, "podcast channel not found")
			return
		}
		var policy podcast.ChannelPolicy
		if s.podcastWorker != nil {
			policy, err = s.podcastWorker.GetChannelPolicy(id)
		} else {
			policy, err = podcast.LoadChannelPolicy(dataDir, id)
		}
		if err != nil {
			writeOnzokuError(w, http.StatusInternalServerError, "failed to load podcast channel policy")
			return
		}
		writeOnzokuJSON(w, http.StatusOK, map[string]any{
			"channelId":    id,
			"autoDownload": policy.AutoDownload,
			"keepLatest":   policy.KeepLatest,
		})
		return

	case http.MethodPost, http.MethodPut, http.MethodPatch:
		var p podcastChannelConfigPayload
		ct := strings.ToLower(r.Header.Get("Content-Type"))
		if strings.Contains(ct, "application/json") && r.Body != nil {
			dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
			if err := dec.Decode(&p); err != nil {
				writeOnzokuError(w, http.StatusBadRequest, "invalid json payload")
				return
			}
		}
		id := strings.TrimSpace(p.ID)
		if id == "" {
			id = strings.TrimSpace(p.ChannelID)
		}
		if id == "" {
			id = strings.TrimSpace(r.FormValue("id"))
		}
		if id == "" {
			id = strings.TrimSpace(r.FormValue("channelId"))
		}
		if id == "" {
			writeOnzokuError(w, http.StatusBadRequest, "missing channel id")
			return
		}
		if p.AutoDownload == nil {
			if raw := strings.TrimSpace(r.FormValue("autoDownload")); raw != "" {
				b, err := strconv.ParseBool(raw)
				if err != nil {
					writeOnzokuError(w, http.StatusBadRequest, "invalid autoDownload value")
					return
				}
				p.AutoDownload = &b
			}
		}
		if p.KeepLatest == nil {
			if raw := strings.TrimSpace(r.FormValue("keepLatest")); raw != "" {
				n, err := strconv.Atoi(raw)
				if err != nil {
					writeOnzokuError(w, http.StatusBadRequest, "invalid keepLatest value")
					return
				}
				p.KeepLatest = &n
			}
		}

		ch, err := s.store.Extras.GetChannel(ctx, id)
		if err != nil {
			writeOnzokuError(w, http.StatusInternalServerError, "failed to load podcast channel")
			return
		}
		if ch == nil {
			writeOnzokuError(w, http.StatusNotFound, "podcast channel not found")
			return
		}

		var cur podcast.ChannelPolicy
		if s.podcastWorker != nil {
			cur, err = s.podcastWorker.GetChannelPolicy(id)
		} else {
			cur, err = podcast.LoadChannelPolicy(dataDir, id)
		}
		if err != nil {
			writeOnzokuError(w, http.StatusInternalServerError, "failed to load podcast channel policy")
			return
		}
		if p.AutoDownload != nil {
			cur.AutoDownload = *p.AutoDownload
		}
		if p.KeepLatest != nil {
			if *p.KeepLatest < 0 {
				writeOnzokuError(w, http.StatusBadRequest, "keepLatest must be >= 0")
				return
			}
			cur.KeepLatest = *p.KeepLatest
		}

		if s.podcastWorker != nil {
			err = s.podcastWorker.SetChannelPolicy(id, cur)
		} else {
			err = podcast.SaveChannelPolicy(dataDir, id, cur)
		}
		if err != nil {
			writeOnzokuError(w, http.StatusInternalServerError, "failed to save podcast channel policy")
			return
		}

		prunedCount := 0
		queuedCount := 0
		if s.podcastWorker != nil {
			if cur.KeepLatest > 0 {
				if pres, perr := s.podcastWorker.PruneChannel(ctx, id); perr != nil {
					s.log.Warn("podcast config: prune channel", "channel", id, "err", perr)
				} else {
					prunedCount = len(pres.PrunedEpisodeIDs)
					s.finalizePodcastMediaCleanup(ctx, pres.DeletedMediaIDs)
				}
			}
			if cur.AutoDownload {
				if q, qerr := s.podcastWorker.ApplyAutoDownload(ctx, id); qerr != nil {
					s.log.Warn("podcast config: auto-download", "channel", id, "err", qerr)
				} else {
					queuedCount = q
				}
			}
		}

		writeOnzokuJSON(w, http.StatusOK, map[string]any{
			"channelId":    id,
			"autoDownload": cur.AutoDownload,
			"keepLatest":   cur.KeepLatest,
			"prunedCount":  prunedCount,
			"queuedCount":  queuedCount,
		})
		return

	default:
		writeOnzokuError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}
