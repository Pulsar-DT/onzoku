package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"go.senan.xyz/taglib"
	"golang.org/x/text/unicode/norm"

	"github.com/pulsar-dt/onzoku/internal/db"
)

const (
	defaultExplicitTaggerDelayMs = 250
	maxExplicitTaggerDelayMs     = 10000
	defaultDeezerAPIBase         = "https://api.deezer.com"
	defaultITunesAPIBase         = "https://itunes.apple.com"
	explicitTaggerMaxRetries     = 5
)

type explicitTaggerOptions struct {
	LibraryID int  `json:"libraryId"`
	Force     bool `json:"force"`
	WriteTags bool `json:"writeTags"`
	DelayMs   int  `json:"delayMs"`
	Limit     int  `json:"limit"`
}

type explicitTaggerStatus struct {
	Running        bool   `json:"running"`
	Cancelled      bool   `json:"cancelled"`
	StartedAt      string `json:"startedAt,omitempty"`
	FinishedAt     string `json:"finishedAt,omitempty"`
	LibraryID      int    `json:"libraryId,omitempty"`
	Force          bool   `json:"force"`
	WriteTags      bool   `json:"writeTags"`
	DelayMs        int    `json:"delayMs"`
	Total          int    `json:"total"`
	Processed      int    `json:"processed"`
	TaggedExplicit int    `json:"taggedExplicit"`
	TaggedClean    int    `json:"taggedClean"`
	Skipped        int    `json:"skipped"`
	NotFound       int    `json:"notFound"`
	Failed         int    `json:"failed"`
	WriteErrors    int    `json:"writeErrors"`
	LastError      string `json:"lastError,omitempty"`

	// Live library coverage stats populated on every status response.
	TotalTracks    int `json:"totalTracks"`
	ExplicitTracks int `json:"explicitTracks"`
	CleanTracks    int `json:"cleanTracks"`
	UntaggedTracks int `json:"untaggedTracks"`
}

type explicitLookupResult struct {
	Status string // "explicit", "clean", or ""
	Source string // "deezer_isrc", "deezer", "itunes"
}

type explicitTaggerManager struct {
	server *Server

	httpClient    *http.Client
	deezerBaseURL string
	itunesBaseURL string
	retryBaseWait time.Duration

	mu      sync.Mutex
	running bool
	cancel  context.CancelFunc
	wg      sync.WaitGroup
	status  explicitTaggerStatus
}

func newExplicitTaggerManager(s *Server) *explicitTaggerManager {
	return &explicitTaggerManager{
		server:        s,
		httpClient:    &http.Client{Timeout: 15 * time.Second},
		deezerBaseURL: defaultDeezerAPIBase,
		itunesBaseURL: defaultITunesAPIBase,
		retryBaseWait: 1200 * time.Millisecond,
		status: explicitTaggerStatus{
			WriteTags: true,
			DelayMs:   defaultExplicitTaggerDelayMs,
		},
	}
}

func (m *explicitTaggerManager) Status(ctx context.Context, libraryID int) explicitTaggerStatus {
	m.mu.Lock()
	st := m.status
	m.mu.Unlock()

	if m.server != nil && m.server.store != nil && m.server.store.Tracks != nil {
		if stats, err := m.server.store.Tracks.CountExplicitStats(ctx, libraryID); err == nil {
			st.TotalTracks = stats.Total
			st.ExplicitTracks = stats.Explicit
			st.CleanTracks = stats.Clean
			st.UntaggedTracks = stats.Untagged
		}
	}
	return st
}

func (m *explicitTaggerManager) Cancel() bool {
	m.mu.Lock()
	cancel := m.cancel
	wasRunning := m.running
	if wasRunning {
		m.status.Cancelled = true
	}
	m.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	return wasRunning
}

func (m *explicitTaggerManager) Stop() {
	if m == nil {
		return
	}
	m.Cancel()
	m.wg.Wait()
}

func (m *explicitTaggerManager) Start(baseCtx context.Context, opts explicitTaggerOptions) (explicitTaggerStatus, bool, error) {
	if opts.DelayMs < 0 {
		opts.DelayMs = defaultExplicitTaggerDelayMs
	}
	if opts.DelayMs > maxExplicitTaggerDelayMs {
		opts.DelayMs = maxExplicitTaggerDelayMs
	}
	if opts.Limit < 0 {
		opts.Limit = 0
	}

	m.mu.Lock()
	if m.running {
		st := m.status
		m.mu.Unlock()
		return st, false, nil
	}

	tracks, err := m.server.store.Tracks.ListTracksForExplicitTagging(baseCtx, opts.LibraryID, opts.Force, opts.Limit)
	if err != nil {
		m.mu.Unlock()
		return explicitTaggerStatus{}, false, err
	}

	runCtx, cancel := context.WithCancel(baseCtx)
	now := time.Now().UTC().Format(time.RFC3339)
	m.running = true
	m.cancel = cancel
	m.status = explicitTaggerStatus{
		Running:   true,
		StartedAt: now,
		LibraryID: opts.LibraryID,
		Force:     opts.Force,
		WriteTags: opts.WriteTags,
		DelayMs:   opts.DelayMs,
		Total:     len(tracks),
	}
	m.wg.Add(1)
	m.mu.Unlock()

	go m.run(runCtx, cancel, tracks, opts)
	return m.Status(baseCtx, opts.LibraryID), true, nil
}

func (m *explicitTaggerManager) run(ctx context.Context, cancel context.CancelFunc, tracks []db.ExplicitTaggerTrackRow, opts explicitTaggerOptions) {
	defer m.wg.Done()
	defer cancel()

	var (
		dirtyAlbums  = make(map[string]struct{})
		anyUpdated   bool
		libs         []*db.LibraryModel
		libByID      map[int]*db.LibraryModel
		libsLoaded   bool
		delay        = time.Duration(opts.DelayMs) * time.Millisecond
		flushCounter int
	)

	defer func() {
		if len(dirtyAlbums) > 0 && m.server != nil && m.server.store != nil && m.server.store.Tracks != nil {
			bgCtx, bgCancel := context.WithTimeout(context.Background(), 30*time.Second)
			for albumID := range dirtyAlbums {
				_ = m.server.store.Tracks.RecomputeAlbumExplicitStatus(bgCtx, albumID)
			}
			bgCancel()
		}
		if anyUpdated && m.server != nil {
			m.server.invalidateScanCache()
		}
		m.mu.Lock()
		m.running = false
		m.cancel = nil
		m.status.Running = false
		m.status.FinishedAt = time.Now().UTC().Format(time.RFC3339)
		m.mu.Unlock()
	}()

	if len(tracks) == 0 {
		return
	}

	if l, byID, err := m.server.loadLibrariesMap(ctx); err == nil {
		libs = l
		libByID = byID
		libsLoaded = true
	}

	for i, row := range tracks {
		if ctx.Err() != nil {
			return
		}
		if i > 0 && delay > 0 {
			if err := sleepWithContext(ctx, delay); err != nil {
				return
			}
		}

		updated, albumID := m.tagOne(ctx, row, opts, libs, libByID, libsLoaded)
		if updated {
			anyUpdated = true
			if albumID != "" {
				dirtyAlbums[albumID] = struct{}{}
			}
			flushCounter++
			// Periodically roll up dirty albums & refresh cache during long runs so UI
			// sees new explicit badges in real time without waiting for the entire library.
			if flushCounter >= 25 {
				for aid := range dirtyAlbums {
					if err := m.server.store.Tracks.RecomputeAlbumExplicitStatus(ctx, aid); err == nil {
						delete(dirtyAlbums, aid)
					}
				}
				m.server.invalidateScanCache()
				flushCounter = 0
			}
		}
	}
}

func (m *explicitTaggerManager) tagOne(
	ctx context.Context,
	row db.ExplicitTaggerTrackRow,
	opts explicitTaggerOptions,
	libs []*db.LibraryModel,
	libByID map[int]*db.LibraryModel,
	libsLoaded bool,
) (updated bool, albumID string) {
	// Resolve file path (for ISRC extraction and optional tag writeback).
	var resolvedPath string
	var existingTags map[string][]string
	if libsLoaded && row.Path != "" {
		stub := &db.TrackModel{
			ID:        row.ID,
			LibraryID: row.LibraryID,
			Path:      row.Path,
		}
		if _, rp, err := resolveTrackInLibraries(stub, libs, libByID); err == nil {
			resolvedPath = rp
			existingTags, _ = taglib.ReadTags(resolvedPath)
		}
	}

	isrc := ""
	if len(existingTags) > 0 {
		isrc = firstTagVal(existingTags, "ISRC")
	}

	res, err := m.lookupExplicit(ctx, row, isrc)
	if ctx.Err() != nil {
		return false, ""
	}
	if err != nil {
		m.mu.Lock()
		m.status.Processed++
		m.status.Failed++
		m.status.LastError = fmt.Sprintf("%s - %s: %v", row.Artist, row.Title, err)
		m.mu.Unlock()
		return false, ""
	}
	if res.Status == "" {
		m.mu.Lock()
		m.status.Processed++
		m.status.NotFound++
		m.mu.Unlock()
		return false, ""
	}

	// Optional tag writeback to the audio file on disk.
	var writeErr error
	if opts.WriteTags && resolvedPath != "" {
		updates := make(map[string][]string, 2)
		applyExplicitTagUpdates(updates, res.Status, existingTags)
		if len(updates) > 0 {
			if werr := taglib.WriteTags(resolvedPath, updates, 0); werr != nil {
				writeErr = fmt.Errorf("write tags %s: %w", filepath.Base(resolvedPath), werr)
			}
		}
	}

	if uerr := m.server.store.Tracks.UpdateTrackExplicitStatus(ctx, row.ID, res.Status); uerr != nil {
		m.mu.Lock()
		m.status.Processed++
		m.status.Failed++
		m.status.LastError = uerr.Error()
		m.mu.Unlock()
		return false, ""
	}

	m.mu.Lock()
	m.status.Processed++
	switch res.Status {
	case "explicit":
		m.status.TaggedExplicit++
	case "clean":
		m.status.TaggedClean++
	}
	if writeErr != nil {
		m.status.WriteErrors++
		m.status.LastError = writeErr.Error()
	}
	m.mu.Unlock()

	if row.AlbumID.Valid {
		return true, row.AlbumID.String
	}
	return true, ""
}

func (m *explicitTaggerManager) lookupExplicit(ctx context.Context, row db.ExplicitTaggerTrackRow, isrc string) (explicitLookupResult, error) {
	var lastErr error

	// 1. Exact ISRC lookup on Deezer when available.
	cleanISRC := normalizeISRC(isrc)
	if cleanISRC != "" {
		res, err := m.lookupDeezerISRC(ctx, cleanISRC)
		if err == nil && res.Status != "" {
			return res, nil
		}
		if err != nil {
			lastErr = err
		}
	}

	// 2. Deezer track search (quoted strict query, then relaxed query).
	res, err := m.lookupDeezerSearch(ctx, row)
	if err == nil && res.Status != "" {
		return res, nil
	}
	if err != nil {
		lastErr = err
	}

	// 3. iTunes Search API fallback.
	res, err = m.lookupITunesSearch(ctx, row)
	if err == nil && res.Status != "" {
		return res, nil
	}
	if err != nil {
		lastErr = err
	}

	if lastErr != nil {
		return explicitLookupResult{}, lastErr
	}
	return explicitLookupResult{}, nil
}

type deezerTrack struct {
	ID                    int64  `json:"id"`
	Title                 string `json:"title"`
	TitleShort            string `json:"title_short"`
	Duration              int    `json:"duration"`
	ExplicitLyrics        bool   `json:"explicit_lyrics"`
	ExplicitContentLyrics int    `json:"explicit_content_lyrics"`
	Artist                struct {
		Name string `json:"name"`
	} `json:"artist"`
	Album struct {
		Title string `json:"title"`
	} `json:"album"`
	Error *deezerAPIError `json:"error,omitempty"`
}

type deezerSearchResponse struct {
	Data  []deezerTrack   `json:"data"`
	Error *deezerAPIError `json:"error,omitempty"`
}

type deezerAPIError struct {
	Type    string `json:"type"`
	Message string `json:"message"`
	Code    int    `json:"code"`
}

func (e *deezerAPIError) isQuota() bool {
	if e == nil {
		return false
	}
	return e.Code == 4 || strings.Contains(strings.ToLower(e.Message), "quota")
}

func deezerExplicitStatus(t deezerTrack) string {
	// Deezer explicit_content_lyrics codes:
	// 0 = Not Explicit (naturally clean)
	// 1 = Explicit
	// 2 = Unknown
	// 3 = Edited (clean version)
	// 4 = Partially Explicit (album/lyrics)
	// 6 = No Advice Available
	// 7 = Partially Clean
	if t.ExplicitLyrics || t.ExplicitContentLyrics == 1 || t.ExplicitContentLyrics == 4 {
		return "explicit"
	}
	if t.ExplicitContentLyrics == 0 || t.ExplicitContentLyrics == 3 || t.ExplicitContentLyrics == 7 {
		return "clean"
	}
	// If explicit_lyrics is false and explicit_content_lyrics is 2/6 (unknown/no advice),
	// treat as unknown so iTunes can still weigh in if it has definitive metadata.
	return ""
}

func (m *explicitTaggerManager) lookupDeezerISRC(ctx context.Context, isrc string) (explicitLookupResult, error) {
	u := strings.TrimRight(m.deezerBaseURL, "/") + "/track/isrc:" + url.PathEscape(isrc)
	body, err := m.fetchJSONWithRetry(ctx, u, true)
	if err != nil {
		return explicitLookupResult{}, err
	}
	var tr deezerTrack
	if err := json.Unmarshal(body, &tr); err != nil {
		return explicitLookupResult{}, err
	}
	if tr.Error != nil {
		// Code 800 = no data found for ISRC.
		if tr.Error.Code == 800 {
			return explicitLookupResult{}, nil
		}
		return explicitLookupResult{}, fmt.Errorf("deezer isrc error %d: %s", tr.Error.Code, tr.Error.Message)
	}
	if tr.ID == 0 {
		return explicitLookupResult{}, nil
	}
	status := deezerExplicitStatus(tr)
	if status == "" {
		return explicitLookupResult{}, nil
	}
	return explicitLookupResult{Status: status, Source: "deezer_isrc"}, nil
}

func (m *explicitTaggerManager) lookupDeezerSearch(ctx context.Context, row db.ExplicitTaggerTrackRow) (explicitLookupResult, error) {
	artist := cleanSearchQueryTerm(primaryArtistName(row.Artist))
	title := cleanSearchQueryTerm(row.Title)
	if artist == "" || title == "" {
		return explicitLookupResult{}, nil
	}

	queries := []string{
		fmt.Sprintf(`artist:"%s" track:"%s"`, artist, title),
		artist + " " + title,
	}

	var lastErr error
	for _, q := range queries {
		u := strings.TrimRight(m.deezerBaseURL, "/") + "/search/track?limit=10&q=" + url.QueryEscape(q)
		body, err := m.fetchJSONWithRetry(ctx, u, true)
		if err != nil {
			lastErr = err
			continue
		}
		var resp deezerSearchResponse
		if err := json.Unmarshal(body, &resp); err != nil {
			lastErr = err
			continue
		}
		if resp.Error != nil {
			if resp.Error.Code == 800 {
				continue
			}
			lastErr = fmt.Errorf("deezer search error %d: %s", resp.Error.Code, resp.Error.Message)
			continue
		}
		if len(resp.Data) == 0 {
			continue
		}

		cands := make([]explicitCandidate, 0, len(resp.Data))
		for _, item := range resp.Data {
			st := deezerExplicitStatus(item)
			if st == "" {
				continue
			}
			cands = append(cands, explicitCandidate{
				Title:          item.Title,
				AltTitle:       item.TitleShort,
				Artist:         item.Artist.Name,
				Album:          item.Album.Title,
				DurationSec:    float64(item.Duration),
				ExplicitStatus: st,
			})
		}
		if best, ok := selectBestExplicitCandidate(row, cands); ok {
			return explicitLookupResult{Status: best.ExplicitStatus, Source: "deezer"}, nil
		}
	}
	return explicitLookupResult{}, lastErr
}

type itunesSearchResponse struct {
	ResultCount int           `json:"resultCount"`
	Results     []itunesTrack `json:"results"`
}

type itunesTrack struct {
	TrackName         string `json:"trackName"`
	ArtistName        string `json:"artistName"`
	CollectionName    string `json:"collectionName"`
	TrackTimeMillis   int64  `json:"trackTimeMillis"`
	TrackExplicitness string `json:"trackExplicitness"`
}

func itunesExplicitStatus(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "explicit":
		return "explicit"
	case "cleaned", "notexplicit":
		return "clean"
	default:
		return ""
	}
}

func (m *explicitTaggerManager) lookupITunesSearch(ctx context.Context, row db.ExplicitTaggerTrackRow) (explicitLookupResult, error) {
	artist := cleanSearchQueryTerm(primaryArtistName(row.Artist))
	title := cleanSearchQueryTerm(row.Title)
	if artist == "" || title == "" {
		return explicitLookupResult{}, nil
	}

	params := url.Values{}
	params.Set("term", artist+" "+title)
	params.Set("media", "music")
	params.Set("entity", "song")
	params.Set("limit", "10")

	u := strings.TrimRight(m.itunesBaseURL, "/") + "/search?" + params.Encode()
	body, err := m.fetchJSONWithRetry(ctx, u, false)
	if err != nil {
		return explicitLookupResult{}, err
	}
	var resp itunesSearchResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		return explicitLookupResult{}, err
	}
	if len(resp.Results) == 0 {
		return explicitLookupResult{}, nil
	}

	cands := make([]explicitCandidate, 0, len(resp.Results))
	for _, item := range resp.Results {
		st := itunesExplicitStatus(item.TrackExplicitness)
		if st == "" {
			continue
		}
		cands = append(cands, explicitCandidate{
			Title:          item.TrackName,
			Artist:         item.ArtistName,
			Album:          item.CollectionName,
			DurationSec:    float64(item.TrackTimeMillis) / 1000.0,
			ExplicitStatus: st,
		})
	}
	if best, ok := selectBestExplicitCandidate(row, cands); ok {
		return explicitLookupResult{Status: best.ExplicitStatus, Source: "itunes"}, nil
	}
	return explicitLookupResult{}, nil
}

func (m *explicitTaggerManager) fetchJSONWithRetry(ctx context.Context, rawURL string, checkDeezerQuota bool) ([]byte, error) {
	baseWait := m.retryBaseWait
	if baseWait <= 0 {
		baseWait = time.Second
	}

	var lastErr error
	for attempt := 0; attempt < explicitTaggerMaxRetries; attempt++ {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}

		req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Accept", "application/json")
		req.Header.Set("User-Agent", "Onzoku/1.0 (https://github.com/Pulsar-DT/onzoku)")

		resp, err := m.httpClient.Do(req)
		if err != nil {
			lastErr = err
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			wait := backoffDuration(baseWait, attempt, "")
			if serr := sleepWithContext(ctx, wait); serr != nil {
				return nil, serr
			}
			continue
		}

		body, rerr := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
		_ = resp.Body.Close()
		if rerr != nil {
			lastErr = rerr
			wait := backoffDuration(baseWait, attempt, "")
			if serr := sleepWithContext(ctx, wait); serr != nil {
				return nil, serr
			}
			continue
		}

		if resp.StatusCode == http.StatusTooManyRequests ||
			resp.StatusCode == http.StatusBadGateway ||
			resp.StatusCode == http.StatusServiceUnavailable ||
			resp.StatusCode == http.StatusGatewayTimeout {
			lastErr = fmt.Errorf("HTTP %d from %s", resp.StatusCode, rawURL)
			wait := backoffDuration(baseWait, attempt, resp.Header.Get("Retry-After"))
			if serr := sleepWithContext(ctx, wait); serr != nil {
				return nil, serr
			}
			continue
		}

		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return nil, fmt.Errorf("HTTP %d from %s", resp.StatusCode, rawURL)
		}

		if checkDeezerQuota {
			var probe struct {
				Error *deezerAPIError `json:"error"`
			}
			if json.Unmarshal(body, &probe) == nil && probe.Error != nil && probe.Error.isQuota() {
				lastErr = errors.New("deezer quota limit exceeded")
				wait := backoffDuration(baseWait, attempt, "")
				if serr := sleepWithContext(ctx, wait); serr != nil {
					return nil, serr
				}
				continue
			}
		}

		return body, nil
	}

	if lastErr == nil {
		lastErr = errors.New("request failed after retries")
	}
	return nil, lastErr
}

func backoffDuration(base time.Duration, attempt int, retryAfter string) time.Duration {
	if retryAfter = strings.TrimSpace(retryAfter); retryAfter != "" {
		if secs, err := strconv.Atoi(retryAfter); err == nil && secs > 0 {
			d := time.Duration(secs) * time.Second
			if d > 60*time.Second {
				return 60 * time.Second
			}
			return d
		}
		if t, err := http.ParseTime(retryAfter); err == nil {
			if d := time.Until(t); d > 0 {
				if d > 60*time.Second {
					return 60 * time.Second
				}
				return d
			}
		}
	}
	d := base << attempt
	if d > 30*time.Second {
		d = 30 * time.Second
	}
	return d
}

func sleepWithContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

type explicitCandidate struct {
	Title          string
	AltTitle       string
	Artist         string
	Album          string
	DurationSec    float64
	ExplicitStatus string
}

func selectBestExplicitCandidate(row db.ExplicitTaggerTrackRow, cands []explicitCandidate) (explicitCandidate, bool) {
	wantTitle := normalizeMatchText(stripTrackNoise(row.Title))
	wantArtist := normalizeMatchText(primaryArtistName(row.Artist))
	wantAlbum := normalizeMatchText(stripTrackNoise(row.Album))
	wantCleanEdit := hasCleanEditMarker(row.Title) || hasCleanEditMarker(row.Album)

	if wantTitle == "" || wantArtist == "" {
		return explicitCandidate{}, false
	}

	var (
		best      explicitCandidate
		bestScore float64
		found     bool
	)

	for _, c := range cands {
		candTitle := normalizeMatchText(stripTrackNoise(c.Title))
		candAlt := normalizeMatchText(stripTrackNoise(c.AltTitle))
		candArtist := normalizeMatchText(primaryArtistName(c.Artist))
		if candArtist == "" || (candTitle == "" && candAlt == "") {
			continue
		}

		// Artist must match strongly.
		artistScore := matchSimilarity(wantArtist, candArtist)
		if artistScore < 0.75 {
			// Also compare against full artist string (in case row.Artist has multiple artists).
			fullRowArtist := normalizeMatchText(row.Artist)
			fullCandArtist := normalizeMatchText(c.Artist)
			if !strings.Contains(fullRowArtist, candArtist) && !strings.Contains(fullCandArtist, wantArtist) {
				continue
			}
			artistScore = 0.85
		}

		// Title must match strongly.
		titleScore := matchSimilarity(wantTitle, candTitle)
		if candAlt != "" {
			if altScore := matchSimilarity(wantTitle, candAlt); altScore > titleScore {
				titleScore = altScore
			}
		}
		if titleScore < 0.80 {
			continue
		}

		// Duration check when both sides have durations.
		durBonus := 0.0
		if row.Duration > 0 && c.DurationSec > 0 {
			diff := math.Abs(row.Duration - c.DurationSec)
			if diff > 30 {
				continue
			}
			if diff <= 5 {
				durBonus = 0.25
			} else if diff <= 12 {
				durBonus = 0.12
			} else {
				durBonus = -0.10
			}
		}

		// Album match bonus.
		albumBonus := 0.0
		candAlbum := normalizeMatchText(stripTrackNoise(c.Album))
		if wantAlbum != "" && candAlbum != "" {
			alSim := matchSimilarity(wantAlbum, candAlbum)
			if alSim >= 0.80 {
				albumBonus = 0.20
			}
		}

		// Clean/edited qualifier alignment:
		// - If the local track explicitly states "Clean" / "Radio Edit", reject explicit candidates.
		// - If the local track does NOT say clean/radio edit, prefer non-edited / explicit versions
		//   when both a clean edit and an original explicit release exist with identical metadata.
		candCleanEdit := hasCleanEditMarker(c.Title) || hasCleanEditMarker(c.Album)
		editAdjust := 0.0
		if wantCleanEdit {
			if c.ExplicitStatus == "explicit" {
				continue
			}
			if candCleanEdit {
				editAdjust = 0.15
			}
		} else {
			if candCleanEdit {
				editAdjust = -0.25
			} else if c.ExplicitStatus == "explicit" {
				// When both an explicit album edition and a clean/censored album edition exist
				// under the same title/artist/album, prefer the unedited original unless the
				// local track is marked clean/edited.
				editAdjust = 0.05
			}
		}

		score := titleScore*1.2 + artistScore + durBonus + albumBonus + editAdjust
		if !found || score > bestScore {
			best = c
			bestScore = score
			found = true
		}
	}

	return best, found
}

func primaryArtistName(raw string) string {
	s := strings.TrimSpace(raw)
	for _, sep := range []string{";", " feat. ", " ft. ", " featuring ", " x ", " & ", ", "} {
		if idx := strings.Index(strings.ToLower(s), sep); idx > 0 {
			candidate := strings.TrimSpace(s[:idx])
			if len(candidate) >= 2 {
				s = candidate
			}
		}
	}
	return strings.TrimSpace(s)
}

func cleanSearchQueryTerm(s string) string {
	s = strings.ReplaceAll(s, `"`, " ")
	s = strings.TrimSpace(s)
	return strings.Join(strings.Fields(s), " ")
}

func normalizeISRC(raw string) string {
	var b strings.Builder
	for _, r := range strings.ToUpper(strings.TrimSpace(raw)) {
		if (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		}
	}
	out := b.String()
	if len(out) != 12 {
		return ""
	}
	return out
}

func hasCleanEditMarker(raw string) bool {
	low := strings.ToLower(raw)
	for _, marker := range []string{
		"radio edit",
		"clean version",
		"clean edit",
		"(clean)",
		"[clean]",
		"(edited)",
		"[edited]",
		"censored",
	} {
		if strings.Contains(low, marker) {
			return true
		}
	}
	return false
}

func stripTrackNoise(raw string) string {
	s := strings.TrimSpace(raw)
	// Remove trailing parenthetical/bracketed feat. or remaster qualifiers while
	// keeping core title words intact.
	for _, openClose := range [][2]byte{{'(', ')'}, {'[', ']'}} {
		for {
			start := strings.IndexByte(s, openClose[0])
			if start < 0 {
				break
			}
			end := strings.IndexByte(s[start:], openClose[1])
			if end < 0 {
				break
			}
			inner := strings.ToLower(strings.TrimSpace(s[start+1 : start+end]))
			if isStrippableQualifier(inner) {
				s = strings.TrimSpace(s[:start] + " " + s[start+end+1:])
				continue
			}
			break
		}
	}
	if idx := strings.Index(strings.ToLower(s), " feat. "); idx > 0 {
		s = strings.TrimSpace(s[:idx])
	}
	if idx := strings.Index(strings.ToLower(s), " ft. "); idx > 0 {
		s = strings.TrimSpace(s[:idx])
	}
	return s
}

func isStrippableQualifier(inner string) bool {
	for _, kw := range []string{
		"feat.", "ft.", "featuring", "with ", "remaster", "deluxe", "bonus",
		"album version", "single version", "explicit", "original mix",
	} {
		if strings.Contains(inner, kw) {
			return true
		}
	}
	return false
}

func normalizeMatchText(s string) string {
	s = norm.NFD.String(strings.ToLower(strings.TrimSpace(s)))
	s = strings.ReplaceAll(s, "&", " and ")
	var b strings.Builder
	b.Grow(len(s))
	lastSpace := true
	for _, r := range s {
		if unicode.Is(unicode.Mn, r) {
			continue
		}
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
			lastSpace = false
		} else if !lastSpace {
			b.WriteByte(' ')
			lastSpace = true
		}
	}
	return strings.TrimSpace(b.String())
}

func matchSimilarity(a, b string) float64 {
	if a == "" || b == "" {
		return 0
	}
	if a == b {
		return 1.0
	}
	// Check prefix/containment when one has minor extra subtitle words.
	if strings.HasPrefix(b, a+" ") || strings.HasPrefix(a, b+" ") {
		return 0.90
	}
	ta := strings.Fields(a)
	tb := strings.Fields(b)
	if len(ta) == 0 || len(tb) == 0 {
		return 0
	}
	setA := make(map[string]struct{}, len(ta))
	for _, w := range ta {
		setA[w] = struct{}{}
	}
	setB := make(map[string]struct{}, len(tb))
	for _, w := range tb {
		setB[w] = struct{}{}
	}
	inter := 0
	for w := range setA {
		if _, ok := setB[w]; ok {
			inter++
		}
	}
	union := len(setA) + len(setB) - inter
	if union == 0 {
		return 0
	}
	return float64(inter) / float64(union)
}

func (s *Server) ensureExplicitTagger() *explicitTaggerManager {
	if s.explicitTagger == nil {
		s.explicitTagger = newExplicitTaggerManager(s)
	}
	return s.explicitTagger
}

type explicitTaggerActionReq struct {
	Action    string `json:"action"`
	LibraryID *int   `json:"libraryId"`
	Force     *bool  `json:"force"`
	WriteTags *bool  `json:"writeTags"`
	DelayMs   *int   `json:"delayMs"`
	Limit     *int   `json:"limit"`
}

func parseExplicitLibraryIDParam(r *http.Request) int {
	raw := strings.TrimSpace(r.URL.Query().Get("libraryId"))
	if raw == "" && r.Form != nil {
		raw = strings.TrimSpace(r.Form.Get("libraryId"))
	}
	if raw == "" {
		return 0
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 0 {
		return 0
	}
	return n
}

func (s *Server) onzokuExplicitTaggerStatusHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeOnzokuError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	mgr := s.ensureExplicitTagger()
	libID := parseExplicitLibraryIDParam(r)
	writeOnzokuJSON(w, http.StatusOK, map[string]any{
		"status": mgr.Status(r.Context(), libID),
	})
}

func (s *Server) onzokuExplicitTaggerHandler(w http.ResponseWriter, r *http.Request) {
	mgr := s.ensureExplicitTagger()

	if r.Method == http.MethodGet {
		libID := parseExplicitLibraryIDParam(r)
		writeOnzokuJSON(w, http.StatusOK, map[string]any{
			"status": mgr.Status(r.Context(), libID),
		})
		return
	}

	if r.Method == http.MethodDelete {
		cancelled := mgr.Cancel()
		libID := parseExplicitLibraryIDParam(r)
		writeOnzokuJSON(w, http.StatusOK, map[string]any{
			"cancelled": cancelled,
			"status":    mgr.Status(r.Context(), libID),
		})
		return
	}

	if r.Method != http.MethodPost {
		writeOnzokuError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	var req explicitTaggerActionReq
	if strings.Contains(strings.ToLower(r.Header.Get("Content-Type")), "application/json") && r.Body != nil {
		if err := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 1<<20)).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
			writeOnzokuError(w, http.StatusBadRequest, "invalid JSON payload")
			return
		}
	}

	action := strings.ToLower(strings.TrimSpace(req.Action))
	if action == "" {
		action = strings.ToLower(strings.TrimSpace(r.FormValue("action")))
	}
	if action == "" {
		action = "start"
	}

	switch action {
	case "cancel", "stop":
		cancelled := mgr.Cancel()
		libID := parseExplicitLibraryIDParam(r)
		if req.LibraryID != nil && *req.LibraryID > 0 {
			libID = *req.LibraryID
		}
		writeOnzokuJSON(w, http.StatusOK, map[string]any{
			"cancelled": cancelled,
			"status":    mgr.Status(r.Context(), libID),
		})
		return

	case "start":
		opts := explicitTaggerOptions{
			WriteTags: true,
			DelayMs:   defaultExplicitTaggerDelayMs,
		}
		if req.LibraryID != nil {
			if *req.LibraryID < 0 {
				writeOnzokuError(w, http.StatusBadRequest, "libraryId must be a non-negative integer")
				return
			}
			opts.LibraryID = *req.LibraryID
		} else if raw := strings.TrimSpace(r.FormValue("libraryId")); raw != "" {
			n, err := strconv.Atoi(raw)
			if err != nil || n < 0 {
				writeOnzokuError(w, http.StatusBadRequest, "libraryId must be a non-negative integer")
				return
			}
			opts.LibraryID = n
		}
		if req.Force != nil {
			opts.Force = *req.Force
		} else if raw := strings.TrimSpace(r.FormValue("force")); raw != "" {
			opts.Force = strings.EqualFold(raw, "true") || raw == "1"
		}
		if req.WriteTags != nil {
			opts.WriteTags = *req.WriteTags
		} else if raw := strings.TrimSpace(r.FormValue("writeTags")); raw != "" {
			opts.WriteTags = !strings.EqualFold(raw, "false") && raw != "0"
		}
		if req.DelayMs != nil {
			opts.DelayMs = *req.DelayMs
		} else if raw := strings.TrimSpace(r.FormValue("delayMs")); raw != "" {
			n, err := strconv.Atoi(raw)
			if err != nil || n < 0 {
				writeOnzokuError(w, http.StatusBadRequest, "delayMs must be a non-negative integer")
				return
			}
			opts.DelayMs = n
		}
		if req.Limit != nil {
			opts.Limit = *req.Limit
		} else if raw := strings.TrimSpace(r.FormValue("limit")); raw != "" {
			n, err := strconv.Atoi(raw)
			if err != nil || n < 0 {
				writeOnzokuError(w, http.StatusBadRequest, "limit must be a non-negative integer")
				return
			}
			opts.Limit = n
		}

		baseCtx := s.bgCtx
		if baseCtx == nil {
			baseCtx = context.Background()
		}
		st, started, err := mgr.Start(baseCtx, opts)
		if err != nil {
			writeOnzokuError(w, http.StatusInternalServerError, "failed to start explicit tagger")
			return
		}
		writeOnzokuJSON(w, http.StatusOK, map[string]any{
			"started":        started,
			"alreadyRunning": !started,
			"status":         st,
		})
		return

	default:
		writeOnzokuError(w, http.StatusBadRequest, "action must be start or cancel")
	}
}

type explicitTaggerTrackItem struct {
	ID             string `json:"id"`
	LibraryID      int    `json:"libraryId"`
	AlbumID        string `json:"albumId,omitempty"`
	Title          string `json:"title"`
	Artist         string `json:"artist"`
	Album          string `json:"album"`
	Path           string `json:"path"`
	Duration       int    `json:"duration"`
	ExplicitStatus string `json:"explicitStatus"`
}

func (s *Server) onzokuExplicitTaggerTracksHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeOnzokuError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	status := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("status")))
	if status == "" {
		status = "untagged"
	}
	if status != "untagged" && status != "explicit" && status != "clean" {
		writeOnzokuError(w, http.StatusBadRequest, "status must be untagged, explicit, or clean")
		return
	}

	libID := parseExplicitLibraryIDParam(r)
	qStr := strings.TrimSpace(r.URL.Query().Get("q"))
	limit := 100
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			limit = n
		}
	}
	if limit > 500 {
		limit = 500
	}
	offset := 0
	if raw := strings.TrimSpace(r.URL.Query().Get("offset")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n >= 0 {
			offset = n
		}
	}

	rows, total, err := s.store.Tracks.ListTracksByExplicitStatus(r.Context(), libID, status, qStr, limit, offset)
	if err != nil {
		writeOnzokuError(w, http.StatusInternalServerError, "failed to list tracks")
		return
	}

	items := make([]explicitTaggerTrackItem, 0, len(rows))
	for _, row := range rows {
		albumID := ""
		if row.AlbumID.Valid {
			albumID = row.AlbumID.String
		}
		libIDVal := 0
		if row.LibraryID.Valid {
			libIDVal = int(row.LibraryID.Int64)
		}
		items = append(items, explicitTaggerTrackItem{
			ID:             row.ID,
			LibraryID:      libIDVal,
			AlbumID:        albumID,
			Title:          row.Title,
			Artist:         row.Artist,
			Album:          row.Album,
			Path:           row.Path,
			Duration:       int(math.Round(row.Duration)),
			ExplicitStatus: row.ExplicitStatus,
		})
	}

	writeOnzokuJSON(w, http.StatusOK, map[string]any{
		"filter": status,
		"total":  total,
		"limit":  limit,
		"offset": offset,
		"tracks": items,
	})
}

type explicitTaggerSetReq struct {
	TrackID        string `json:"trackId"`
	ExplicitStatus string `json:"explicitStatus"`
	WriteTags      *bool  `json:"writeTags"`
	LibraryID      *int   `json:"libraryId"`
}

func (s *Server) onzokuExplicitTaggerSetHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeOnzokuError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	var req explicitTaggerSetReq
	if r.Body == nil {
		writeOnzokuError(w, http.StatusBadRequest, "missing request body")
		return
	}
	if err := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 1<<20)).Decode(&req); err != nil {
		writeOnzokuError(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}

	trackID := strings.TrimSpace(req.TrackID)
	if trackID == "" {
		writeOnzokuError(w, http.StatusBadRequest, "trackId is required")
		return
	}

	status := strings.ToLower(strings.TrimSpace(req.ExplicitStatus))
	if status != "" && status != "explicit" && status != "clean" {
		writeOnzokuError(w, http.StatusBadRequest, "explicitStatus must be explicit, clean, or empty")
		return
	}

	ctx := r.Context()
	row, err := s.store.Tracks.GetExplicitTaggerTrackByID(ctx, trackID)
	if err != nil {
		writeOnzokuError(w, http.StatusInternalServerError, "failed to load track")
		return
	}
	if row == nil {
		writeOnzokuError(w, http.StatusNotFound, "track not found")
		return
	}

	writeTags := true
	if req.WriteTags != nil {
		writeTags = *req.WriteTags
	}

	var writeErrMsg string
	if writeTags && row.Path != "" {
		if libs, libByID, lerr := s.loadLibrariesMap(ctx); lerr == nil {
			stub := &db.TrackModel{
				ID:        row.ID,
				LibraryID: row.LibraryID,
				Path:      row.Path,
			}
			if _, resolvedPath, rerr := resolveTrackInLibraries(stub, libs, libByID); rerr == nil && resolvedPath != "" {
				existingTags, _ := taglib.ReadTags(resolvedPath)
				updates := make(map[string][]string, 2)
				applyExplicitTagUpdates(updates, status, existingTags)
				if len(updates) > 0 {
					if werr := taglib.WriteTags(resolvedPath, updates, 0); werr != nil {
						writeErrMsg = fmt.Sprintf("write tags %s: %v", filepath.Base(resolvedPath), werr)
					}
				}
			}
		}
	}

	if err := s.store.Tracks.UpdateTrackExplicitStatus(ctx, row.ID, status); err != nil {
		writeOnzokuError(w, http.StatusInternalServerError, "failed to update explicit status")
		return
	}
	if row.AlbumID.Valid && row.AlbumID.String != "" {
		_ = s.store.Tracks.RecomputeAlbumExplicitStatus(ctx, row.AlbumID.String)
	}
	s.invalidateScanCache()

	libID := 0
	if req.LibraryID != nil && *req.LibraryID > 0 {
		libID = *req.LibraryID
	}
	mgr := s.ensureExplicitTagger()
	writeOnzokuJSON(w, http.StatusOK, map[string]any{
		"ok":             true,
		"trackId":        row.ID,
		"explicitStatus": status,
		"writeError":     writeErrMsg,
		"status":         mgr.Status(ctx, libID),
	})
}
