package integrations

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/pulsar-dt/onzoku/internal/db"
)

const (
	artistBioMax             = 255
	albumNotesMax            = 255
	imageDownloadCap         = 10 << 20
	imageHTTPTimeout         = 20 * time.Second
	enrichEnqueueTimeout     = 90 * time.Second
	enrichMaxRetryPasses     = 2
	enrichCooldownBase       = 5 * time.Second
	enrichCooldownMax        = 60 * time.Second
	albumEnrichedNotifyEvery = 50
)

func enrichCooldownDelay(base time.Duration, step int) time.Duration {
	if base <= 0 {
		base = enrichCooldownBase
	}
	if step <= 1 {
		if base > enrichCooldownMax {
			return enrichCooldownMax
		}
		return base
	}
	d := base
	for i := 1; i < step; i++ {
		if d >= enrichCooldownMax/2 {
			return enrichCooldownMax
		}
		d *= 2
	}
	if d > enrichCooldownMax {
		return enrichCooldownMax
	}
	return d
}

// ArtistInfoEngine enriches artists using MusicBrainz + Wikipedia REST summaries + ListenBrainz Labs similar-artists.
type ArtistInfoEngine struct {
	artists      *db.ArtistRepo
	repo         *db.IntegrationsRepo
	mb           *MusicBrainzClient
	lb           *ListenBrainzClient
	artArtistDir string
	log          *slog.Logger
	http         *http.Client
	cooldownBase time.Duration

	mu          sync.Mutex
	inFlight    map[string]bool
	passRunning bool
	bgCtx       context.Context
	wg          sync.WaitGroup
}

func NewArtistInfoEngine(artists *db.ArtistRepo, repo *db.IntegrationsRepo,
	mb *MusicBrainzClient, lb *ListenBrainzClient, artArtistDir string, log *slog.Logger) *ArtistInfoEngine {
	return &ArtistInfoEngine{
		artists:      artists,
		repo:         repo,
		mb:           mb,
		lb:           lb,
		artArtistDir: artArtistDir,
		log:          log,
		http:         &http.Client{Timeout: imageHTTPTimeout},
		inFlight:     map[string]bool{},
		bgCtx:        context.Background(),
	}
}

func (e *ArtistInfoEngine) SetContext(ctx context.Context) {
	if e == nil || ctx == nil {
		return
	}
	e.mu.Lock()
	e.bgCtx = ctx
	e.mu.Unlock()
}

func (e *ArtistInfoEngine) baseCtxLocked() context.Context {
	if e.bgCtx != nil {
		return e.bgCtx
	}
	return context.Background()
}

func (e *ArtistInfoEngine) Wait() {
	if e == nil {
		return
	}
	e.mu.Lock()
	e.mu.Unlock() //nolint:staticcheck // barrier: wait for in-flight wg.Add under mu before wg.Wait
	e.wg.Wait()
}

func (e *ArtistInfoEngine) Enabled() bool { return e != nil && e.mb.Enabled() }

func (e *ArtistInfoEngine) Running() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.passRunning
}

func (e *ArtistInfoEngine) StartPass(ctx context.Context) {
	e.startPass(ctx, nil)
}

func (e *ArtistInfoEngine) StartPassForLibraries(ctx context.Context, libraryIDs []int) {
	if len(libraryIDs) == 0 {
		return
	}
	libs := append([]int(nil), libraryIDs...)
	e.startPass(ctx, libs)
}

func (e *ArtistInfoEngine) startPass(ctx context.Context, libraryIDs []int) {
	if !e.Enabled() {
		return
	}
	e.mu.Lock()
	baseCtx := e.baseCtxLocked()
	if e.passRunning || baseCtx.Err() != nil {
		e.mu.Unlock()
		return
	}
	e.passRunning = true
	e.wg.Add(1)
	e.mu.Unlock()
	go func() {
		defer e.wg.Done()
		defer func() {
			e.mu.Lock()
			e.passRunning = false
			e.mu.Unlock()
		}()
		if n, err := e.runPassForLibraries(baseCtx, libraryIDs); err != nil {
			e.log.Warn("artist-info pass", "processed", n, "err", err)
		} else {
			e.log.Info("artist-info pass done", "processed", n)
		}
	}()
}

func (e *ArtistInfoEngine) runPass(ctx context.Context) (int, error) {
	return e.runPassForLibraries(ctx, nil)
}

func (e *ArtistInfoEngine) runPassForLibraries(ctx context.Context, libraryIDs []int) (int, error) {
	var (
		pending []*db.ArtistModel
		err     error
	)
	if len(libraryIDs) > 0 {
		pending, err = e.artists.ListArtistsPendingInfoForLibraries(ctx, libraryIDs)
	} else {
		pending, err = e.artists.ListArtistsPendingInfo(ctx)
	}
	if err != nil {
		return 0, err
	}
	done := 0
	queue := pending
	for round := 0; len(queue) > 0 && round <= enrichMaxRetryPasses; round++ {
		if round > 0 {
			e.log.Info("artist-info: retrying transiently failed artists", "round", round, "count", len(queue))
			if err := sleepWithContext(ctx, enrichCooldownDelay(e.cooldownBase, round)); err != nil {
				return done, err
			}
		}
		var retryQueue []*db.ArtistModel
		roundDone := 0
		consecutiveErrs := 0
		for _, a := range queue {
			if ctx.Err() != nil {
				return done, ctx.Err()
			}
			if err := e.enrichOne(ctx, a); err != nil {
				if ctx.Err() != nil {
					return done, ctx.Err()
				}
				consecutiveErrs++
				e.log.Warn("artist-info: enrich failed, will retry", "artist", a.Name, "err", err)
				retryQueue = append(retryQueue, a)
				if err := sleepWithContext(ctx, enrichCooldownDelay(e.cooldownBase, consecutiveErrs)); err != nil {
					return done, err
				}
				continue
			}
			consecutiveErrs = 0
			done++
			roundDone++
		}
		if len(retryQueue) == 0 {
			break
		}
		if round > 0 && roundDone == 0 {
			e.log.Warn("artist-info: retry round made no progress, stopping pass", "remaining", len(retryQueue))
			break
		}
		queue = retryQueue
	}
	return done, nil
}

func (e *ArtistInfoEngine) Enqueue(ctx context.Context, artistID string) {
	if !e.Enabled() || artistID == "" {
		return
	}
	status, err := e.repo.GetMBArtistInfo(ctx, artistID)
	if err != nil || status != "" {
		return
	}
	a, err := e.artists.GetArtistByID(ctx, artistID)
	if err != nil || a == nil {
		return
	}
	e.mu.Lock()
	baseCtx := e.baseCtxLocked()
	if e.inFlight[artistID] || baseCtx.Err() != nil {
		e.mu.Unlock()
		return
	}
	e.inFlight[artistID] = true
	e.wg.Add(1)
	e.mu.Unlock()
	go func() {
		defer e.wg.Done()
		defer func() {
			e.mu.Lock()
			delete(e.inFlight, artistID)
			e.mu.Unlock()
		}()
		runCtx, cancel := context.WithTimeout(baseCtx, enrichEnqueueTimeout)
		defer cancel()
		_ = e.enrichOne(runCtx, a)
	}()
}

func (e *ArtistInfoEngine) enrichOne(ctx context.Context, a *db.ArtistModel) error {
	info, err := e.mb.LookupArtist(ctx, a.Name, a.MusicBrainzArtistID)
	if err != nil {
		if errors.Is(err, ErrArtistNotFound) {
			_ = e.repo.MarkMBArtistInfo(ctx, a.ID, "missing")
			return nil
		}
		return err
	}

	mbid := a.MusicBrainzArtistID
	if mbid == "" {
		mbid = info.MBID
	}

	similar := []string{}
	if e.lb != nil && mbid != "" {
		if sims, serr := e.lb.SimilarArtists(ctx, mbid); serr == nil {
			for _, s := range sims {
				if s.Name != "" {
					similar = append(similar, s.Name)
				}
			}
		}
	}

	imgPath := a.LargeImageURL
	if !pathExists(imgPath) && info.ImageURL != "" {
		if p, derr := downloadArtFile(ctx, e.http, e.artArtistDir, a.ID, info.ImageURL); derr != nil {
			e.log.Debug("artist-info: image", "artist", a.Name, "err", derr)
		} else {
			imgPath = p
		}
	}

	bio := truncateRunes(info.Bio, artistBioMax)
	if bio == "" && info.Disambiguation != "" {
		bio = truncateRunes(info.Disambiguation, artistBioMax)
	}

	if err := e.artists.SetArtistExternalInfo(ctx, a.ID, bio, info.URL, mbid, db.JSONSlice[string](similar), imgPath); err != nil {
		return err
	}
	return e.repo.MarkMBArtistInfo(ctx, a.ID, "ok")
}

type ArtistInfoStats struct {
	Enabled  bool
	Running  bool
	Total    int
	Enriched int
	Missing  int
}

func (e *ArtistInfoEngine) Status(ctx context.Context) ArtistInfoStats {
	st := ArtistInfoStats{Enabled: e.Enabled(), Running: e.Running()}
	if !st.Enabled {
		return st
	}
	st.Total, _ = e.artists.CountArtists(ctx)
	st.Enriched, st.Missing, _ = e.repo.CountMBArtistInfo(ctx)
	return st
}

func (e *ArtistInfoEngine) StatusForLibraries(ctx context.Context, libraryIDs []int) ArtistInfoStats {
	st := ArtistInfoStats{Enabled: e.Enabled(), Running: e.Running()}
	if !st.Enabled || len(libraryIDs) == 0 {
		return st
	}
	st.Total, _ = e.artists.CountArtistsForLibraries(ctx, libraryIDs)
	st.Enriched, st.Missing, _ = e.repo.CountMBArtistInfoForLibraries(ctx, libraryIDs)
	return st
}

type AlbumInfoEngine struct {
	albums          *db.AlbumRepo
	repo            *db.IntegrationsRepo
	mb              *MusicBrainzClient
	log             *slog.Logger
	OnAlbumEnriched func()
	cooldownBase    time.Duration

	mu          sync.Mutex
	inFlight    map[string]bool
	passRunning bool
	bgCtx       context.Context
	wg          sync.WaitGroup
}

func NewAlbumInfoEngine(albums *db.AlbumRepo, repo *db.IntegrationsRepo,
	mb *MusicBrainzClient, log *slog.Logger) *AlbumInfoEngine {
	return &AlbumInfoEngine{
		albums:   albums,
		repo:     repo,
		mb:       mb,
		log:      log,
		inFlight: map[string]bool{},
		bgCtx:    context.Background(),
	}
}

func (e *AlbumInfoEngine) SetContext(ctx context.Context) {
	if e == nil || ctx == nil {
		return
	}
	e.mu.Lock()
	e.bgCtx = ctx
	e.mu.Unlock()
}

func (e *AlbumInfoEngine) baseCtxLocked() context.Context {
	if e.bgCtx != nil {
		return e.bgCtx
	}
	return context.Background()
}

func (e *AlbumInfoEngine) Wait() {
	if e == nil {
		return
	}
	e.mu.Lock()
	e.mu.Unlock() //nolint:staticcheck // barrier: wait for in-flight wg.Add under mu before wg.Wait
	e.wg.Wait()
}

func (e *AlbumInfoEngine) Enabled() bool { return e != nil && e.mb.Enabled() }

func (e *AlbumInfoEngine) Running() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.passRunning
}

func (e *AlbumInfoEngine) StartPass(ctx context.Context) {
	e.startPass(ctx, nil)
}

func (e *AlbumInfoEngine) StartPassForLibraries(ctx context.Context, libraryIDs []int) {
	if len(libraryIDs) == 0 {
		return
	}
	libs := append([]int(nil), libraryIDs...)
	e.startPass(ctx, libs)
}

func (e *AlbumInfoEngine) startPass(ctx context.Context, libraryIDs []int) {
	if !e.Enabled() {
		return
	}
	e.mu.Lock()
	baseCtx := e.baseCtxLocked()
	if e.passRunning || baseCtx.Err() != nil {
		e.mu.Unlock()
		return
	}
	e.passRunning = true
	e.wg.Add(1)
	e.mu.Unlock()
	go func() {
		defer e.wg.Done()
		defer func() {
			e.mu.Lock()
			e.passRunning = false
			e.mu.Unlock()
		}()
		n, err := e.runPassForLibraries(baseCtx, libraryIDs)
		if err != nil {
			e.log.Warn("album-info pass", "processed", n, "err", err)
		} else {
			e.log.Info("album-info pass done", "processed", n)
		}
		if n > 0 && e.OnAlbumEnriched != nil {
			e.OnAlbumEnriched()
		}
	}()
}

func (e *AlbumInfoEngine) runPass(ctx context.Context) (int, error) {
	return e.runPassForLibraries(ctx, nil)
}

func (e *AlbumInfoEngine) runPassForLibraries(ctx context.Context, libraryIDs []int) (int, error) {
	var (
		pending []*db.AlbumModel
		err     error
	)
	if len(libraryIDs) > 0 {
		pending, err = e.albums.ListAlbumsPendingInfoForLibraries(ctx, libraryIDs)
	} else {
		pending, err = e.albums.ListAlbumsPendingInfo(ctx)
	}
	if err != nil {
		return 0, err
	}
	done := 0
	queue := pending
	for round := 0; len(queue) > 0 && round <= enrichMaxRetryPasses; round++ {
		if round > 0 {
			e.log.Info("album-info: retrying transiently failed albums", "round", round, "count", len(queue))
			if err := sleepWithContext(ctx, enrichCooldownDelay(e.cooldownBase, round)); err != nil {
				return done, err
			}
		}
		var retryQueue []*db.AlbumModel
		roundDone := 0
		consecutiveErrs := 0
		for _, a := range queue {
			if ctx.Err() != nil {
				return done, ctx.Err()
			}
			if err := e.enrichOne(ctx, a); err != nil {
				if ctx.Err() != nil {
					return done, ctx.Err()
				}
				consecutiveErrs++
				e.log.Warn("album-info: enrich failed, will retry", "album", a.Name, "err", err)
				retryQueue = append(retryQueue, a)
				if err := sleepWithContext(ctx, enrichCooldownDelay(e.cooldownBase, consecutiveErrs)); err != nil {
					return done, err
				}
				continue
			}
			consecutiveErrs = 0
			done++
			roundDone++
			if e.OnAlbumEnriched != nil && done%albumEnrichedNotifyEvery == 0 {
				e.OnAlbumEnriched()
			}
		}
		if len(retryQueue) == 0 {
			break
		}
		if round > 0 && roundDone == 0 {
			e.log.Warn("album-info: retry round made no progress, stopping pass", "remaining", len(retryQueue))
			break
		}
		queue = retryQueue
	}
	return done, nil
}

func (e *AlbumInfoEngine) Enqueue(ctx context.Context, albumID string) {
	if !e.Enabled() || albumID == "" {
		return
	}
	status, err := e.repo.GetMBAlbumInfo(ctx, albumID)
	if err != nil || status != "" {
		return
	}
	a, err := e.albums.GetAlbumRow(ctx, albumID)
	if err != nil || a == nil {
		return
	}
	e.mu.Lock()
	baseCtx := e.baseCtxLocked()
	if e.inFlight[albumID] || baseCtx.Err() != nil {
		e.mu.Unlock()
		return
	}
	e.inFlight[albumID] = true
	e.wg.Add(1)
	e.mu.Unlock()
	go func() {
		defer e.wg.Done()
		defer func() {
			e.mu.Lock()
			delete(e.inFlight, albumID)
			e.mu.Unlock()
		}()
		runCtx, cancel := context.WithTimeout(baseCtx, enrichEnqueueTimeout)
		defer cancel()
		if err := e.enrichOne(runCtx, a); err == nil && e.OnAlbumEnriched != nil {
			e.OnAlbumEnriched()
		}
	}()
}

func (e *AlbumInfoEngine) enrichOne(ctx context.Context, a *db.AlbumModel) error {
	info, err := e.mb.LookupRelease(ctx, a.AlbumArtist, a.Name, a.MusicBrainzAlbumID, a.MusicBrainzReleaseGroupID)
	if err != nil {
		if errors.Is(err, ErrAlbumNotFound) {
			_ = e.repo.MarkMBAlbumInfo(ctx, a.ID, "missing")
			return nil
		}
		return err
	}
	notes := truncateRunes(info.Notes, albumNotesMax)
	if err := e.albums.SetAlbumExternalInfo(ctx, a.ID, notes, info.URL, info.ReleaseMBID, info.ReleaseGroupMBID); err != nil {
		return err
	}
	return e.repo.MarkMBAlbumInfo(ctx, a.ID, "ok")
}

type AlbumInfoStats struct {
	Enabled  bool
	Running  bool
	Total    int
	Enriched int
	Missing  int
}

func (e *AlbumInfoEngine) Status(ctx context.Context) AlbumInfoStats {
	st := AlbumInfoStats{Enabled: e.Enabled(), Running: e.Running()}
	if !st.Enabled {
		return st
	}
	st.Total, _ = e.albums.CountAlbums(ctx)
	st.Enriched, st.Missing, _ = e.repo.CountMBAlbumInfo(ctx)
	return st
}

func (e *AlbumInfoEngine) StatusForLibraries(ctx context.Context, libraryIDs []int) AlbumInfoStats {
	st := AlbumInfoStats{Enabled: e.Enabled(), Running: e.Running()}
	if !st.Enabled || len(libraryIDs) == 0 {
		return st
	}
	st.Total, _ = e.albums.CountAlbumsForLibraries(ctx, libraryIDs)
	st.Enriched, st.Missing, _ = e.repo.CountMBAlbumInfoForLibraries(ctx, libraryIDs)
	return st
}

func downloadArtFile(ctx context.Context, client *http.Client, dir, id, imageURL string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, imageURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", mbUserAgent)
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("image http %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, imageDownloadCap))
	if err != nil {
		return "", err
	}
	if len(data) == 0 {
		return "", fmt.Errorf("empty image")
	}
	ext := extFromMime(resp.Header.Get("Content-Type"))
	if ext == "" {
		ext = extFromURL(imageURL)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	name := id + "." + ext
	final := filepath.Join(dir, name)
	tmp := filepath.Join(dir, name+".tmp")
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return "", err
	}
	if err := os.Rename(tmp, final); err != nil {
		_ = os.Remove(tmp)
		return "", err
	}
	return final, nil
}

func pathExists(p string) bool {
	if p == "" {
		return false
	}
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}

func extFromMime(mime string) string {
	switch {
	case strings.HasPrefix(mime, "image/jpeg"):
		return "jpg"
	case strings.HasPrefix(mime, "image/png"):
		return "png"
	case strings.HasPrefix(mime, "image/webp"):
		return "webp"
	case strings.HasPrefix(mime, "image/gif"):
		return "gif"
	case strings.HasPrefix(mime, "image/bmp"):
		return "bmp"
	}
	return ""
}

func extFromURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return "jpg"
	}
	ext := strings.TrimPrefix(filepath.Ext(u.Path), ".")
	if ext == "" || len(ext) > 5 {
		return "jpg"
	}
	return ext
}

func truncateRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}
