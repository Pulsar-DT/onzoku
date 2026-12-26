package integrations

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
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
		http:         newSSRFProtectedImageClient(imageHTTPTimeout),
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
	if e == nil {
		return false
	}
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

func (e *ArtistInfoEngine) claimInFlight(id string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.inFlight == nil {
		e.inFlight = map[string]bool{}
	}
	if e.inFlight[id] {
		return false
	}
	e.inFlight[id] = true
	return true
}

func (e *ArtistInfoEngine) releaseInFlight(id string) {
	e.mu.Lock()
	delete(e.inFlight, id)
	e.mu.Unlock()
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
			if !e.claimInFlight(a.ID) {
				continue
			}
			err := e.enrichOne(ctx, a)
			e.releaseInFlight(a.ID)
			if err != nil {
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
	if e == nil {
		return false
	}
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

func (e *AlbumInfoEngine) claimInFlight(id string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.inFlight == nil {
		e.inFlight = map[string]bool{}
	}
	if e.inFlight[id] {
		return false
	}
	e.inFlight[id] = true
	return true
}

func (e *AlbumInfoEngine) releaseInFlight(id string) {
	e.mu.Lock()
	delete(e.inFlight, id)
	e.mu.Unlock()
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
			if !e.claimInFlight(a.ID) {
				continue
			}
			err := e.enrichOne(ctx, a)
			e.releaseInFlight(a.ID)
			if err != nil {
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

func isBlockedArtHost(host string) bool {
	h := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	return h == "" || h == "localhost" || strings.HasSuffix(h, ".localhost")
}

var artBlockedPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("10.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("127.0.0.0/8"),
	netip.MustParsePrefix("169.254.0.0/16"),
	netip.MustParsePrefix("172.16.0.0/12"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("192.168.0.0/16"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("224.0.0.0/4"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("::/128"),
	netip.MustParsePrefix("::1/128"),
	netip.MustParsePrefix("::/96"),
	netip.MustParsePrefix("::ffff:0:0:0/96"),
	netip.MustParsePrefix("64:ff9b::/96"),
	netip.MustParsePrefix("64:ff9b:1::/48"),
	netip.MustParsePrefix("100::/64"),
	netip.MustParsePrefix("2001::/32"),
	netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("2002::/16"),
	netip.MustParsePrefix("fc00::/7"),
	netip.MustParsePrefix("fe80::/10"),
	netip.MustParsePrefix("fec0::/10"),
	netip.MustParsePrefix("ff00::/8"),
}

func isBlockedArtAddr(addr netip.Addr) bool {
	if !addr.IsValid() {
		return true
	}
	addr = addr.WithZone("").Unmap()
	if !addr.IsValid() || addr.IsLoopback() || addr.IsPrivate() || addr.IsLinkLocalUnicast() ||
		addr.IsLinkLocalMulticast() || addr.IsMulticast() || addr.IsUnspecified() {
		return true
	}
	for _, p := range artBlockedPrefixes {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}

func isBlockedArtIP(ip net.IP) bool {
	if ip == nil {
		return true
	}
	addr, ok := netip.AddrFromSlice(ip)
	if !ok {
		return true
	}
	return isBlockedArtAddr(addr)
}

func newSSRFProtectedImageClient(timeout time.Duration) *http.Client {
	dialer := &net.Dialer{
		Timeout:   10 * time.Second,
		KeepAlive: 30 * time.Second,
	}
	dialContext := func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, fmt.Errorf("ssrf: invalid address %q: %w", addr, err)
		}
		if isBlockedArtHost(host) {
			return nil, fmt.Errorf("ssrf: blocked host %q", host)
		}
		if ipAddr, err := netip.ParseAddr(host); err == nil {
			if isBlockedArtAddr(ipAddr) {
				return nil, fmt.Errorf("ssrf: blocked IP %s", ipAddr)
			}
			return dialer.DialContext(ctx, network, net.JoinHostPort(ipAddr.String(), port))
		}
		ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
		if err != nil {
			return nil, err
		}
		if len(ips) == 0 {
			return nil, fmt.Errorf("ssrf: host %q resolved to no addresses", host)
		}
		for _, ipAddr := range ips {
			if isBlockedArtIP(ipAddr.IP) {
				return nil, fmt.Errorf("ssrf: host %q resolved to blocked IP %s", host, ipAddr.IP)
			}
		}
		var lastErr error
		for _, ipAddr := range ips {
			conn, derr := dialer.DialContext(ctx, network, net.JoinHostPort(ipAddr.IP.String(), port))
			if derr == nil {
				return conn, nil
			}
			lastErr = derr
		}
		return nil, lastErr
	}

	checkRedirect := func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return errors.New("stopped after 10 redirects")
		}
		if req.URL.Scheme != "http" && req.URL.Scheme != "https" {
			return fmt.Errorf("ssrf: disallowed redirect scheme %q", req.URL.Scheme)
		}
		if req.URL.User != nil {
			return errors.New("ssrf: disallowed redirect userinfo")
		}
		host := req.URL.Hostname()
		if isBlockedArtHost(host) {
			return fmt.Errorf("ssrf: blocked redirect host %q", host)
		}
		if ipAddr, err := netip.ParseAddr(host); err == nil && isBlockedArtAddr(ipAddr) {
			return fmt.Errorf("ssrf: blocked redirect IP %s", ipAddr)
		}
		return nil
	}

	return &http.Client{
		Timeout:       timeout,
		CheckRedirect: checkRedirect,
		Transport: &http.Transport{
			Proxy:                 nil,
			DialContext:           dialContext,
			ResponseHeaderTimeout: 15 * time.Second,
			MaxIdleConns:          16,
			IdleConnTimeout:       60 * time.Second,
			TLSHandshakeTimeout:   10 * time.Second,
			ExpectContinueTimeout: 1 * time.Second,
		},
	}
}

func downloadArtFile(ctx context.Context, client *http.Client, dir, id, imageURL string) (string, error) {
	parsedURL, err := url.Parse(strings.TrimSpace(imageURL))
	if err != nil {
		return "", fmt.Errorf("invalid image URL: %w", err)
	}
	if parsedURL.Scheme != "http" && parsedURL.Scheme != "https" {
		return "", fmt.Errorf("unsupported image URL scheme %q", parsedURL.Scheme)
	}
	if parsedURL.User != nil {
		return "", errors.New("image URL must not contain userinfo")
	}
	if client == nil {
		client = newSSRFProtectedImageClient(imageHTTPTimeout)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, parsedURL.String(), nil)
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
	data, err := io.ReadAll(io.LimitReader(resp.Body, imageDownloadCap+1))
	if err != nil {
		return "", err
	}
	if len(data) == 0 {
		return "", fmt.Errorf("empty image")
	}
	if len(data) > imageDownloadCap {
		return "", fmt.Errorf("image exceeds max size of %d bytes", imageDownloadCap)
	}
	detectedMime := http.DetectContentType(data)
	ext := extFromMime(detectedMime)
	if ext == "" {
		return "", fmt.Errorf("unsupported image format: %s", detectedMime)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	final := filepath.Join(dir, id+"."+ext)
	tmpFile, err := os.CreateTemp(dir, id+".*.tmp")
	if err != nil {
		return "", err
	}
	tmpPath := tmpFile.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if _, err := tmpFile.Write(data); err != nil {
		_ = tmpFile.Close()
		return "", err
	}
	if err := tmpFile.Chmod(0o644); err != nil {
		_ = tmpFile.Close()
		return "", err
	}
	if err := tmpFile.Close(); err != nil {
		return "", err
	}
	if err := os.Rename(tmpPath, final); err != nil {
		return "", err
	}
	cleanup = false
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

func truncateRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}
