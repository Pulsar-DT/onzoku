package podcast

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pulsar-dt/onzoku/internal/db"
	"github.com/pulsar-dt/onzoku/internal/scanner"
)

const (
	downloadHeaderTimeout  = 30 * time.Second
	downloadTimeout        = 10 * time.Minute
	defaultRefreshInterval = time.Hour
)

type Worker struct {
	store           *db.Store
	engine          *scanner.Engine
	dataDir         string
	maxMB           int
	log             *slog.Logger
	client          *http.Client
	refreshInterval     time.Duration
	fetchFeed           func(ctx context.Context, rawURL string) (*Feed, error)
	OnEpisodeDownloaded func(ep *db.PodcastEpisodeModel, trackID string)
	OnEpisodesPruned    func(deletedMediaIDs []string)

	mu         sync.Mutex
	runCtx     context.Context
	runCancel  context.CancelFunc
	stop       chan struct{}
	done       chan struct{}
	stopOnce   sync.Once
	started    bool
	stopped    bool
	refreshing atomic.Bool
	refreshWG  sync.WaitGroup
}

func NewWorker(store *db.Store, engine *scanner.Engine, dataDir string, maxMB int, log *slog.Logger) *Worker {
	if log == nil {
		log = slog.Default()
	}
	runCtx, runCancel := context.WithCancel(context.Background())
	return &Worker{
		store:           store,
		engine:          engine,
		dataDir:         dataDir,
		maxMB:           maxMB,
		log:             log,
		client:          newSafeHTTPClient(0, downloadHeaderTimeout),
		refreshInterval: defaultRefreshInterval,
		fetchFeed:       Fetch,
		runCtx:          runCtx,
		runCancel:       runCancel,
		stop:            make(chan struct{}),
		done:            make(chan struct{}),
	}
}

// SetRefreshInterval configures the periodic background feed refresh interval.
// A non-positive duration disables periodic refreshes (manual TriggerRefresh still works).
func (w *Worker) SetRefreshInterval(d time.Duration) {
	if w == nil {
		return
	}
	w.mu.Lock()
	w.refreshInterval = d
	w.mu.Unlock()
}

// SetFetchFunc overrides the RSS feed fetcher (primarily for testing).
func (w *Worker) SetFetchFunc(fn func(ctx context.Context, rawURL string) (*Feed, error)) {
	if w == nil {
		return
	}
	w.mu.Lock()
	if fn == nil {
		w.fetchFeed = Fetch
	} else {
		w.fetchFeed = fn
	}
	w.mu.Unlock()
}

// Start launches the worker goroutine.
func (w *Worker) Start() {
	w.mu.Lock()
	if w.started || w.stopped {
		w.mu.Unlock()
		return
	}
	w.started = true
	ctx := w.runCtx
	w.mu.Unlock()

	go func() {
		defer close(w.done)
		w.Run(ctx)
	}()
}

// Stop halts the worker and waits for it (and any in-flight refresh) to exit.
func (w *Worker) Stop() {
	if w == nil {
		return
	}
	w.stopOnce.Do(func() {
		w.mu.Lock()
		w.stopped = true
		started := w.started
		cancel := w.runCancel
		w.mu.Unlock()
		if cancel != nil {
			cancel()
		}
		close(w.stop)
		if started {
			<-w.done
		}
		w.refreshWG.Wait()
	})
}

// Run is the worker loop: every 5 s, drain the download queue (sequentially, 1 at a time) until empty,
// and optionally trigger periodic feed refreshes at the configured interval.
func (w *Worker) Run(ctx context.Context) {
	w.mu.Lock()
	refreshEvery := w.refreshInterval
	w.mu.Unlock()

	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()

	var refreshCh <-chan time.Time
	if refreshEvery > 0 {
		rt := time.NewTicker(refreshEvery)
		defer rt.Stop()
		refreshCh = rt.C
	}

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			w.drain(ctx)
		case <-refreshCh:
			w.TriggerRefresh()
		}
	}
}

// TriggerRefresh starts an asynchronous, deduplicated refresh of all podcast channels.
// Returns true if a new refresh was started, or false if one is already running or the worker is stopped.
func (w *Worker) TriggerRefresh() bool {
	if w == nil {
		return false
	}
	w.mu.Lock()
	if w.stopped || w.runCtx == nil || w.runCtx.Err() != nil {
		w.mu.Unlock()
		return false
	}
	if !w.refreshing.CompareAndSwap(false, true) {
		w.mu.Unlock()
		return false
	}
	ctx := w.runCtx
	w.refreshWG.Add(1)
	w.mu.Unlock()

	go func() {
		defer w.refreshWG.Done()
		defer w.refreshing.Store(false)
		if err := w.RefreshAll(ctx); err != nil && ctx.Err() == nil {
			w.log.Warn("podcast refresh failed", "err", err)
		}
	}()
	return true
}

// RefreshAll fetches all subscribed podcast feeds and upserts newly discovered episodes.
func (w *Worker) RefreshAll(ctx context.Context) error {
	if w == nil || w.store == nil || w.store.Extras == nil {
		return nil
	}
	channels, err := w.store.Extras.GetAllChannels(ctx)
	if err != nil {
		return err
	}
	w.mu.Lock()
	fetcher := w.fetchFeed
	w.mu.Unlock()
	if fetcher == nil {
		fetcher = Fetch
	}
	for _, ch := range channels {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		feed, ferr := fetcher(ctx, ch.URL)
		now := time.Now()
		if ferr != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			w.log.Warn("podcast refresh", "channel", ch.ID, "err", ferr)
			_ = w.store.Extras.UpdateChannel(ctx, ch.ID, ch.Title, ch.Description, ch.CoverArt, ch.OriginalImageURL, "error", ferr.Error(), now)
			continue
		}
		_ = w.store.Extras.UpdateChannel(ctx, ch.ID, feed.Title, feed.Description, ch.CoverArt, feed.ImageURL, "completed", "", now)
		for _, e := range feed.Episodes {
			if ctx.Err() != nil {
				return ctx.Err()
			}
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
			if err := w.store.Extras.UpsertEpisode(ctx, ep); err != nil {
				w.log.Warn("podcast refresh: upsert episode", "channel", ch.ID, "err", err)
			}
		}
		if _, aerr := w.ApplyAutoDownload(ctx, ch.ID); aerr != nil && ctx.Err() == nil {
			w.log.Warn("podcast refresh: auto-download", "channel", ch.ID, "err", aerr)
		}
		if _, perr := w.PruneChannel(ctx, ch.ID); perr != nil && ctx.Err() == nil {
			w.log.Warn("podcast refresh: prune", "channel", ch.ID, "err", perr)
		}
	}
	return nil
}

// GetChannelPolicy returns the persisted auto-download and retention policy for channelID.
func (w *Worker) GetChannelPolicy(channelID string) (ChannelPolicy, error) {
	if w == nil {
		return ChannelPolicy{}, nil
	}
	return LoadChannelPolicy(w.dataDir, channelID)
}

// GetAllChannelPolicies returns all persisted per-channel policies.
func (w *Worker) GetAllChannelPolicies() (map[string]ChannelPolicy, error) {
	if w == nil {
		return map[string]ChannelPolicy{}, nil
	}
	return LoadChannelPolicies(w.dataDir)
}

// SetChannelPolicy persists the auto-download and retention policy for channelID.
func (w *Worker) SetChannelPolicy(channelID string, p ChannelPolicy) error {
	if w == nil {
		return nil
	}
	return SaveChannelPolicy(w.dataDir, channelID, p)
}

// DeleteChannelPolicy removes any persisted policy for channelID.
func (w *Worker) DeleteChannelPolicy(channelID string) error {
	if w == nil {
		return nil
	}
	return DeleteChannelPolicy(w.dataDir, channelID)
}

// ApplyAutoDownload queues newly discovered episodes for download according to the channel's policy.
// When KeepLatest > 0, only episodes within the newest KeepLatest window are queued.
func (w *Worker) ApplyAutoDownload(ctx context.Context, channelID string) (int, error) {
	if w == nil || w.store == nil || w.store.Extras == nil || channelID == "" {
		return 0, nil
	}
	policy, err := LoadChannelPolicy(w.dataDir, channelID)
	if err != nil {
		return 0, err
	}
	if !policy.AutoDownload {
		return 0, nil
	}
	eps, err := w.store.Extras.GetEpisodesByChannel(ctx, channelID)
	if err != nil {
		return 0, err
	}
	limit := len(eps)
	if policy.KeepLatest > 0 && policy.KeepLatest < limit {
		limit = policy.KeepLatest
	}
	queued := 0
	for _, ep := range eps[:limit] {
		if ctx.Err() != nil {
			return queued, ctx.Err()
		}
		if ep.Status == "new" {
			if err := w.store.Extras.SetEpisodeStatus(ctx, ep.ID, "downloading"); err != nil {
				return queued, err
			}
			queued++
		}
	}
	return queued, nil
}

// PruneChannel enforces the channel's KeepLatest retention count by removing local audio files
// and ingested media records for downloaded episodes older than the newest KeepLatest, and
// resetting their episode status cleanly to "skipped".
func (w *Worker) PruneChannel(ctx context.Context, channelID string) (PruneResult, error) {
	res := PruneResult{
		ChannelID:        channelID,
		PrunedEpisodeIDs: []string{},
		DeletedMediaIDs:  []string{},
	}
	if w == nil || w.store == nil || w.store.Extras == nil || channelID == "" {
		return res, nil
	}
	policy, err := LoadChannelPolicy(w.dataDir, channelID)
	if err != nil {
		return res, err
	}
	if policy.KeepLatest <= 0 {
		return res, nil
	}
	eps, err := w.store.Extras.GetEpisodesByChannel(ctx, channelID)
	if err != nil {
		return res, err
	}
	var completed []*db.PodcastEpisodeModel
	for _, ep := range eps {
		if ep.Status == "completed" {
			completed = append(completed, ep)
		}
	}
	if len(completed) <= policy.KeepLatest {
		return res, nil
	}

	for _, ep := range completed[policy.KeepLatest:] {
		if ctx.Err() != nil {
			return res, ctx.Err()
		}
		mfID := w.removeEpisodeLocalFiles(ctx, ep)
		if w.store.DB() != nil {
			if _, err := w.store.DB().ExecContext(
				ctx,
				`UPDATE podcast_episode SET status = 'skipped', media_file_id = NULL, stream_id = '' WHERE id = ?`,
				ep.ID,
			); err != nil {
				return res, fmt.Errorf("reset pruned episode %s: %w", ep.ID, err)
			}
		} else {
			if err := w.store.Extras.SetEpisodeStatus(ctx, ep.ID, "skipped"); err != nil {
				return res, err
			}
		}
		res.PrunedEpisodeIDs = append(res.PrunedEpisodeIDs, ep.ID)
		if mfID != "" {
			res.DeletedMediaIDs = append(res.DeletedMediaIDs, mfID)
		}
	}

	if len(res.DeletedMediaIDs) > 0 {
		if w.store.Scanner != nil {
			_, _ = w.store.Scanner.DeleteOrphanAlbums(ctx)
			_, _ = w.store.Scanner.DeleteOrphanArtists(ctx)
		}
		if w.OnEpisodesPruned != nil {
			w.OnEpisodesPruned(res.DeletedMediaIDs)
		}
	}
	return res, nil
}

func (w *Worker) safePodcastChannelDir(channelID string) (string, string, bool) {
	if w.dataDir == "" || channelID == "" {
		return "", "", false
	}
	if strings.ContainsAny(channelID, `/\`) || channelID == "." || channelID == ".." {
		return "", "", false
	}
	root := filepath.Clean(filepath.Join(w.dataDir, "podcasts"))
	dir := filepath.Clean(filepath.Join(root, channelID))
	rel, err := filepath.Rel(root, dir)
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") {
		return "", "", false
	}
	return root, dir, true
}

func isPathWithin(root, target string) bool {
	if root == "" || target == "" {
		return false
	}
	cleanRoot := filepath.Clean(root)
	cleanTarget := filepath.Clean(target)
	rel, err := filepath.Rel(cleanRoot, cleanTarget)
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") || filepath.IsAbs(rel) {
		return false
	}
	return true
}

func (w *Worker) removeEpisodeLocalFiles(ctx context.Context, ep *db.PodcastEpisodeModel) string {
	if ep == nil {
		return ""
	}
	root, chDir, dirOK := w.safePodcastChannelDir(ep.ChannelID)
	if dirOK && ep.ID != "" && !strings.ContainsAny(ep.ID, `/\`) && ep.ID != "." && ep.ID != ".." {
		if entries, err := os.ReadDir(chDir); err == nil {
			prefix := ep.ID + "."
			for _, ent := range entries {
				if ent.IsDir() {
					continue
				}
				name := ent.Name()
				if name == ep.ID || strings.HasPrefix(name, prefix) {
					p := filepath.Join(chDir, name)
					if isPathWithin(chDir, p) {
						if rerr := os.Remove(p); rerr != nil && !os.IsNotExist(rerr) {
							w.log.Warn("podcast prune: remove episode file", "path", p, "err", rerr)
						}
						if w.store != nil && w.store.Scanner != nil {
							_ = w.store.Scanner.DeleteScanFileByPath(ctx, p)
						}
					}
				}
			}
		}
	}

	mfID := ""
	if ep.MediaFileID.Valid && ep.MediaFileID.String != "" {
		mfID = ep.MediaFileID.String
	}
	if mfID != "" && w.store != nil && w.store.Scanner != nil {
		if trackPath, err := w.store.Scanner.GetTrackPath(ctx, mfID); err == nil && trackPath != "" {
			if dirOK && isPathWithin(root, trackPath) {
				if rerr := os.Remove(trackPath); rerr != nil && !os.IsNotExist(rerr) {
					w.log.Warn("podcast prune: remove ingested track file", "path", trackPath, "err", rerr)
				}
				_ = w.store.Scanner.DeleteScanFileByPath(ctx, trackPath)
			}
		}
		if err := w.store.Scanner.DeleteTrack(ctx, mfID); err != nil {
			w.log.Warn("podcast prune: delete media_file", "mediaFileId", mfID, "err", err)
		}
	}
	return mfID
}

func (w *Worker) drain(ctx context.Context) {
	for i := 0; i < 1000; i++ {
		if ctx.Err() != nil {
			return
		}
		ep, err := w.store.Extras.GetDownloadingEpisode(ctx)
		if err != nil {
			w.log.Warn("podcast queue: get", "err", err)
			return
		}
		if ep == nil {
			return
		}
		if err := w.processEpisode(ctx, ep); err != nil {
			w.log.Warn("podcast download failed", "episode", ep.ID, "err", err)
			if serr := w.store.Extras.SetEpisodeStatus(ctx, ep.ID, "error"); serr != nil {
				w.log.Warn("podcast set error status", "episode", ep.ID, "err", serr)
			}
			continue
		}
	}
}

func (w *Worker) processEpisode(ctx context.Context, ep *db.PodcastEpisodeModel) error {
	if ep.Enclosure == "" {
		return fmt.Errorf("episode %s has no enclosure url", ep.ID)
	}
	ch, err := w.store.Extras.GetChannel(ctx, ep.ChannelID)
	if err != nil {
		return err
	}
	if ch == nil {
		return fmt.Errorf("channel %s not found", ep.ChannelID)
	}

	libID, err := w.EnsureLibrary(ctx)
	if err != nil {
		return err
	}

	dir := filepath.Join(w.dataDir, "podcasts", ch.ID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("mkdir: %w", err)
	}

	ext, err := w.download(ctx, ep.Enclosure, filepath.Join(dir, ep.ID), maxBytes(w.maxMB))
	if err != nil {
		return err
	}
	dst := filepath.Join(dir, ep.ID+ext)

	pf, err := w.engine.IngestOne(ctx, dst, libID)
	if err != nil {
		_ = os.Remove(dst)
		return fmt.Errorf("ingest: %w", err)
	}
	if err := w.store.Extras.UpdateEpisodeDownload(ctx, ep.ID, pf.Track.ID, pf.Track.ID, pf.Track.Size); err != nil {
		return err
	}
	if w.OnEpisodeDownloaded != nil {
		w.OnEpisodeDownloaded(ep, pf.Track.ID)
	}
	if _, perr := w.PruneChannel(ctx, ch.ID); perr != nil && ctx.Err() == nil {
		w.log.Warn("podcast post-download prune failed", "channel", ch.ID, "err", perr)
	}
	return nil
}

func (w *Worker) download(ctx context.Context, rawURL, dstNoExt string, limit int64) (string, error) {
	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", fmt.Errorf("enclosure url must be http(s): %q", rawURL)
	}
	client := w.client
	if client == nil {
		client = newSafeHTTPClient(0, downloadHeaderTimeout)
	}
	dlCtx, cancel := context.WithTimeout(ctx, downloadTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(dlCtx, http.MethodGet, rawURL, nil)
	if err != nil {
		return "", err
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("fetch enclosure: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("fetch enclosure: status %d", resp.StatusCode)
	}

	ext, err := extForContentType(resp.Header.Get("Content-Type"))
	if err != nil {
		return "", err
	}

	tmp := dstNoExt + ".part"
	out, err := os.Create(tmp)
	if err != nil {
		return "", err
	}
	n, overflow, err := copyLimited(out, resp.Body, limit)
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err == nil && overflow {
		err = fmt.Errorf("enclosure exceeds %d MB", w.maxMB)
	}
	if err != nil {
		_ = os.Remove(tmp)
		return "", err
	}
	if err := os.Rename(tmp, dstNoExt+ext); err != nil {
		_ = os.Remove(tmp)
		return "", err
	}
	w.log.Info("podcast downloaded", "bytes", n, "path", dstNoExt+ext)
	return ext, nil
}

// EnsureLibrary creates (or re-asserts) the Podcasts library at <data>/podcasts and grants every user access.
func (w *Worker) EnsureLibrary(ctx context.Context) (int, error) {
	path := filepath.Join(w.dataDir, "podcasts")
	if err := os.MkdirAll(path, 0o755); err != nil {
		return 0, err
	}
	libID, err := w.store.Scanner.UpsertLibrary(ctx, "Podcasts", path)
	if err != nil {
		return 0, err
	}
	users, err := w.store.Users.GetAllUsers(ctx)
	if err != nil {
		return 0, err
	}
	for _, u := range users {
		if err := w.store.Users.GrantLibraryAccess(ctx, u.ID, libID); err != nil {
			return 0, err
		}
	}
	return libID, nil
}

func extForContentType(ct string) (string, error) {
	media := strings.TrimSpace(strings.ToLower(ct))
	if i := strings.IndexByte(media, ';'); i >= 0 {
		media = strings.TrimSpace(media[:i])
	}
	if media == "" || media == "application/octet-stream" {
		return ".mp3", nil
	}
	if !strings.HasPrefix(media, "audio/") {
		return "", fmt.Errorf("non-audio content type %q", media)
	}
	m := map[string]string{
		"audio/mpeg":   ".mp3",
		"audio/flac":   ".flac",
		"audio/ogg":    ".ogg",
		"audio/opus":   ".opus",
		"audio/mp4":    ".m4a",
		"audio/x-m4a":  ".m4a",
		"audio/aac":    ".aac",
		"audio/wav":    ".wav",
		"audio/x-wav":  ".wav",
		"audio/webm":   ".webm",
		"audio/aiff":   ".aiff",
		"audio/x-aiff": ".aiff",
	}
	if ext, ok := m[media]; ok {
		return ext, nil
	}
	if exts, err := mime.ExtensionsByType(media); err == nil && len(exts) > 0 {
		return exts[0], nil
	}
	return ".mp3", nil
}

func maxBytes(mb int) int64 { return int64(mb) << 20 }

func copyLimited(dst io.Writer, src io.Reader, limit int64) (int64, bool, error) {
	n, err := io.Copy(io.Discard, io.LimitReader(io.TeeReader(src, dst), limit+1))
	if err != nil {
		return n, false, err
	}
	return n, n > limit, nil
}
