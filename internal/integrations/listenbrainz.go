package integrations

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	DefaultListenBrainzBase     = "https://api.listenbrainz.org"
	DefaultListenBrainzLabsBase = "https://labs.api.listenbrainz.org"
	lbHTTPTimeout               = 15 * time.Second
	lbRecTimeout                = 5 * time.Second
	lbRecCacheTTL               = 6 * time.Hour
	lbRecCacheMaxEntries        = 2048
	lbMaxRateLimitDelay         = 10 * time.Minute
	defaultSimilarArtistsAlgo   = "session_based_days_7500_session_300_contribution_5_threshold_10_limit_100_filter_True_skip_30"
	defaultSimilarRecsAlgo      = "session_based_days_7500_session_300_contribution_5_threshold_10_limit_100_filter_True_skip_30"
)

// LBRateLimitError is returned when ListenBrainz responds with HTTP 429 Too Many Requests.
type LBRateLimitError struct {
	RetryAfter time.Duration
	Body       string
}

func (e *LBRateLimitError) Error() string {
	if e.RetryAfter > 0 {
		return fmt.Sprintf("listenbrainz: http 429 rate limited (retry after %s): %s", e.RetryAfter.Round(time.Second), e.Body)
	}
	return fmt.Sprintf("listenbrainz: http 429 rate limited: %s", e.Body)
}

func parseLBRateLimitDelay(h http.Header, now time.Time) time.Duration {
	if v := strings.TrimSpace(h.Get("X-RateLimit-Reset-In")); v != "" {
		if secs, err := strconv.ParseFloat(v, 64); err == nil && !math.IsNaN(secs) && !math.IsInf(secs, 0) && secs > 0 {
			d := time.Duration(math.Ceil(secs * float64(time.Second)))
			if d > lbMaxRateLimitDelay {
				d = lbMaxRateLimitDelay
			}
			return d
		}
	}
	if v := strings.TrimSpace(h.Get("Retry-After")); v != "" {
		if secs, err := strconv.ParseFloat(v, 64); err == nil && !math.IsNaN(secs) && !math.IsInf(secs, 0) && secs > 0 {
			d := time.Duration(math.Ceil(secs * float64(time.Second)))
			if d > lbMaxRateLimitDelay {
				d = lbMaxRateLimitDelay
			}
			return d
		}
		if t, err := http.ParseTime(v); err == nil {
			if d := t.Sub(now); d > 0 {
				if d > lbMaxRateLimitDelay {
					d = lbMaxRateLimitDelay
				}
				return d
			}
		}
	}
	return 0
}

type lbCacheEntry[V any] struct {
	val       V
	expiresAt time.Time
}

type lbTTLCache[V any] struct {
	mu      sync.Mutex
	entries map[string]lbCacheEntry[V]
	ttl     time.Duration
	maxSize int
}

func newLBTTLCache[V any](ttl time.Duration, maxSize int) *lbTTLCache[V] {
	return &lbTTLCache[V]{
		entries: make(map[string]lbCacheEntry[V]),
		ttl:     ttl,
		maxSize: maxSize,
	}
}

func (c *lbTTLCache[V]) get(key string, now time.Time) (V, bool) {
	var zero V
	if c == nil {
		return zero, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[key]
	if !ok {
		return zero, false
	}
	if !now.Before(e.expiresAt) {
		delete(c.entries, key)
		return zero, false
	}
	return e.val, true
}

func (c *lbTTLCache[V]) set(key string, val V, now time.Time) {
	if c == nil || c.ttl <= 0 || c.maxSize <= 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.entries) >= c.maxSize {
		for k, e := range c.entries {
			if !now.Before(e.expiresAt) {
				delete(c.entries, k)
			}
		}
		if len(c.entries) >= c.maxSize {
			var oldestKey string
			var oldestExp time.Time
			for k, e := range c.entries {
				if oldestKey == "" || e.expiresAt.Before(oldestExp) {
					oldestKey = k
					oldestExp = e.expiresAt
				}
			}
			if oldestKey != "" {
				delete(c.entries, oldestKey)
			}
		}
	}
	c.entries[key] = lbCacheEntry[V]{val: val, expiresAt: now.Add(c.ttl)}
}

type ListenBrainzClient struct {
	BaseURL     string
	LabsBaseURL string
	HTTP        *http.Client
	RecTimeout  time.Duration

	topRecCache    *lbTTLCache[[]LBTopRecording]
	simRecCache    *lbTTLCache[[]LBSimilarRecording]
	simArtistCache *lbTTLCache[[]LBSimilarArtist]
}

func NewListenBrainzClient(baseURL string) *ListenBrainzClient {
	return NewListenBrainzClientWithHTTP(baseURL, &http.Client{Timeout: lbHTTPTimeout})
}

// NewListenBrainzClientWithHTTP creates a ListenBrainz-compatible client using a custom *http.Client
// (for example, an SSRF-hardened client for user-configured custom targets).
func NewListenBrainzClientWithHTTP(baseURL string, httpClient *http.Client) *ListenBrainzClient {
	if baseURL == "" {
		baseURL = DefaultListenBrainzBase
	}
	if httpClient == nil {
		httpClient = &http.Client{Timeout: lbHTTPTimeout}
	}
	return &ListenBrainzClient{
		BaseURL:        strings.TrimRight(baseURL, "/"),
		LabsBaseURL:    DefaultListenBrainzLabsBase,
		HTTP:           httpClient,
		RecTimeout:     lbRecTimeout,
		topRecCache:    newLBTTLCache[[]LBTopRecording](lbRecCacheTTL, lbRecCacheMaxEntries),
		simRecCache:    newLBTTLCache[[]LBSimilarRecording](lbRecCacheTTL, lbRecCacheMaxEntries),
		simArtistCache: newLBTTLCache[[]LBSimilarArtist](lbRecCacheTTL, lbRecCacheMaxEntries),
	}
}

func (c *ListenBrainzClient) recContext(ctx context.Context) (context.Context, context.CancelFunc) {
	timeout := c.RecTimeout
	if timeout <= 0 {
		timeout = lbRecTimeout
	}
	return context.WithTimeout(ctx, timeout)
}

// VerifyToken validates a user token against ListenBrainz (/1/validate-token) and returns the ListenBrainz username.
func (c *ListenBrainzClient) VerifyToken(ctx context.Context, token string) (string, error) {
	username, err := c.verifyToken(ctx, token, true)
	return username, err
}

// VerifyTargetToken validates a user token against a ListenBrainz-compatible endpoint (/1/validate-token).
// Unlike VerifyToken, it accepts valid responses where user_name is omitted (common on some self-hosted servers).
func (c *ListenBrainzClient) VerifyTargetToken(ctx context.Context, token string) (string, error) {
	return c.verifyToken(ctx, token, false)
}

func (c *ListenBrainzClient) verifyToken(ctx context.Context, token string, requireUsername bool) (string, error) {
	token = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(token), "Token "))
	if token == "" {
		return "", fmt.Errorf("listenbrainz: empty token")
	}
	target := c.BaseURL + "/1/validate-token"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Token "+token)
	res, err := c.HTTP.Do(req)
	if err != nil {
		return "", fmt.Errorf("listenbrainz: %w", err)
	}
	defer func() { _ = res.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return "", fmt.Errorf("listenbrainz: read: %w", err)
	}
	if res.StatusCode == http.StatusTooManyRequests {
		return "", &LBRateLimitError{
			RetryAfter: parseLBRateLimitDelay(res.Header, time.Now()),
			Body:       truncate(string(data), 200),
		}
	}
	if res.StatusCode != http.StatusOK {
		return "", fmt.Errorf("listenbrainz: validate-token http %d: %s", res.StatusCode, truncate(string(data), 200))
	}
	var body struct {
		Code     int    `json:"code"`
		Message  string `json:"message"`
		Valid    bool   `json:"valid"`
		UserName string `json:"user_name"`
	}
	if err := json.Unmarshal(data, &body); err != nil {
		return "", fmt.Errorf("listenbrainz: validate-token: %w", err)
	}
	if !body.Valid || (requireUsername && body.UserName == "") {
		msg := body.Message
		if msg == "" {
			msg = truncate(string(data), 200)
		}
		return "", fmt.Errorf("listenbrainz: invalid token (%s)", msg)
	}
	return body.UserName, nil
}

// Listen is one submit-listens item.
type Listen struct {
	ListenedAt    int64
	Artist        string
	Track         string
	Album         string
	DurationMS    int
	RecordingMBID string
	ReleaseMBID   string
	ArtistMBIDs   []string
	ISRC          string
}

// SubmitListens submits listens under the user token using "single" for one item or "import" for batches.
func (c *ListenBrainzClient) SubmitListens(ctx context.Context, token string, listens []Listen) error {
	if len(listens) == 0 {
		return nil
	}
	items := make([]map[string]any, len(listens))
	for i, l := range listens {
		items[i] = map[string]any{
			"listened_at":    l.ListenedAt,
			"track_metadata": listenTrack(l),
		}
	}
	listenType := "single"
	if len(items) > 1 {
		listenType = "import"
	}
	return c.submitPayload(ctx, token, map[string]any{
		"listen_type": listenType,
		"payload":     items,
	})
}

// SubmitPlayingNow sends a playing_now notification (no listened_at).
func (c *ListenBrainzClient) SubmitPlayingNow(ctx context.Context, token string, l Listen) error {
	return c.submitPayload(ctx, token, map[string]any{
		"listen_type": "playing_now",
		"payload":     []map[string]any{{"track_metadata": listenTrack(l)}},
	})
}

func listenTrack(l Listen) map[string]any {
	track := map[string]any{
		"artist_name": l.Artist,
		"track_name":  l.Track,
	}
	if l.Album != "" {
		track["release_name"] = l.Album
	}
	add := map[string]any{}
	if l.DurationMS > 0 {
		add["duration_ms"] = l.DurationMS
	}
	if l.RecordingMBID != "" {
		add["recording_mbid"] = l.RecordingMBID
	}
	if l.ReleaseMBID != "" {
		add["release_mbid"] = l.ReleaseMBID
	}
	if len(l.ArtistMBIDs) > 0 {
		add["artist_mbids"] = l.ArtistMBIDs
	}
	if l.ISRC != "" {
		add["isrc"] = l.ISRC
	}
	if len(add) > 0 {
		track["additional_info"] = add
	}
	return track
}

func (c *ListenBrainzClient) submitPayload(ctx context.Context, token string, doc map[string]any) error {
	payload, err := json.Marshal(doc)
	if err != nil {
		return fmt.Errorf("listenbrainz: encode: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.BaseURL+"/1/submit-listens", bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Token "+strings.TrimPrefix(token, "Token "))

	res, err := c.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("listenbrainz: %w", err)
	}
	defer func() { _ = res.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return fmt.Errorf("listenbrainz: read: %w", err)
	}
	if res.StatusCode == http.StatusTooManyRequests {
		return &LBRateLimitError{
			RetryAfter: parseLBRateLimitDelay(res.Header, time.Now()),
			Body:       truncate(string(data), 200),
		}
	}
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("listenbrainz: submit http %d: %s", res.StatusCode, truncate(string(data), 200))
	}
	var body struct {
		Status string `json:"status"`
	}
	if err := json.Unmarshal(data, &body); err != nil {
		return fmt.Errorf("listenbrainz: submit: %w", err)
	}
	if body.Status != "ok" {
		return fmt.Errorf("listenbrainz: submit status=%q", body.Status)
	}
	return nil
}

// SubmitFeedback sends a recording feedback score (1 = love, 0 = remove).
func (c *ListenBrainzClient) SubmitFeedback(ctx context.Context, token, recordingMBID string, score int) error {
	if recordingMBID == "" {
		return nil
	}
	payload, err := json.Marshal(map[string]any{
		"recording_mbid": recordingMBID,
		"score":          score,
	})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.BaseURL+"/1/feedback/recording-feedback", bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Token "+strings.TrimPrefix(token, "Token "))
	res, err := c.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("listenbrainz: %w", err)
	}
	defer func() { _ = res.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return fmt.Errorf("listenbrainz: read: %w", err)
	}
	if res.StatusCode == http.StatusTooManyRequests {
		return &LBRateLimitError{
			RetryAfter: parseLBRateLimitDelay(res.Header, time.Now()),
			Body:       truncate(string(data), 200),
		}
	}
	if res.StatusCode == http.StatusNotFound || res.StatusCode == http.StatusMethodNotAllowed || res.StatusCode == http.StatusNotImplemented {
		return fmt.Errorf("%w: http %d", ErrLBFeedbackUnsupported, res.StatusCode)
	}
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("listenbrainz: feedback http %d: %s", res.StatusCode, truncate(string(data), 200))
	}
	return nil
}

// LBFeedbackItem is one loved recording returned by GetUserFeedback.
type LBFeedbackItem struct {
	RecordingMBID string
	Artist        string
	Track         string
}

// GetUserFeedback fetches one page of a user's loved (score=1) recordings.
func (c *ListenBrainzClient) GetUserFeedback(ctx context.Context, username string, offset, count int) (items []LBFeedbackItem, total int, err error) {
	u := fmt.Sprintf("%s/1/feedback/user/%s/get-feedback?score=1&metadata=true&count=%d&offset=%d",
		c.BaseURL, url.PathEscape(username), count, offset)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, 0, err
	}
	res, err := c.HTTP.Do(req)
	if err != nil {
		return nil, 0, fmt.Errorf("listenbrainz: %w", err)
	}
	defer func() { _ = res.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(res.Body, 2<<20))
	if err != nil {
		return nil, 0, fmt.Errorf("listenbrainz: read: %w", err)
	}
	if res.StatusCode == http.StatusTooManyRequests {
		return nil, 0, &LBRateLimitError{
			RetryAfter: parseLBRateLimitDelay(res.Header, time.Now()),
			Body:       truncate(string(data), 200),
		}
	}
	if res.StatusCode != http.StatusOK {
		return nil, 0, fmt.Errorf("listenbrainz: get-feedback http %d: %s", res.StatusCode, truncate(string(data), 200))
	}
	var body struct {
		TotalCount int `json:"total_count"`
		Feedback   []struct {
			RecordingMBID string `json:"recording_mbid"`
			TrackMetadata struct {
				TrackName  string `json:"track_name"`
				ArtistName string `json:"artist_name"`
			} `json:"track_metadata"`
		} `json:"feedback"`
	}
	if err := json.Unmarshal(data, &body); err != nil {
		return nil, 0, fmt.Errorf("listenbrainz: get-feedback: %w", err)
	}
	out := make([]LBFeedbackItem, 0, len(body.Feedback))
	for _, f := range body.Feedback {
		out = append(out, LBFeedbackItem{
			RecordingMBID: f.RecordingMBID,
			Artist:        f.TrackMetadata.ArtistName,
			Track:         f.TrackMetadata.TrackName,
		})
	}
	return out, body.TotalCount, nil
}

// LBTopRecording is one entry from /1/popularity/top-recordings-for-artist.
type LBTopRecording struct {
	RecordingMBID    string `json:"recording_mbid"`
	RecordingName    string `json:"recording_name"`
	TotalListenCount int    `json:"total_listen_count"`
}

// TopRecordingsForArtist fetches global top recordings for a MusicBrainz artist ID.
func (c *ListenBrainzClient) TopRecordingsForArtist(ctx context.Context, artistMBID string) ([]LBTopRecording, error) {
	if artistMBID == "" {
		return nil, nil
	}
	cacheKey := strings.TrimRight(c.BaseURL, "/") + "|" + artistMBID
	now := time.Now()
	if cached, ok := c.topRecCache.get(cacheKey, now); ok {
		return append([]LBTopRecording(nil), cached...), nil
	}

	reqCtx, cancel := c.recContext(ctx)
	defer cancel()

	u := fmt.Sprintf("%s/1/popularity/top-recordings-for-artist/%s", c.BaseURL, url.PathEscape(artistMBID))
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	res, err := c.HTTP.Do(req)
	if err != nil {
		return nil, fmt.Errorf("listenbrainz: %w", err)
	}
	defer func() { _ = res.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(res.Body, 2<<20))
	if err != nil {
		return nil, err
	}
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("listenbrainz: top-recordings http %d", res.StatusCode)
	}
	var out []LBTopRecording
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, err
	}
	c.topRecCache.set(cacheKey, append([]LBTopRecording(nil), out...), time.Now())
	return out, nil
}

// LBSimilarArtist is one entry from ListenBrainz Labs similar-artists.
type LBSimilarArtist struct {
	ArtistMBID string  `json:"artist_mbid"`
	Name       string  `json:"name"`
	Score      float64 `json:"score"`
}

// SimilarArtists queries ListenBrainz Labs similar-artists for an artist MBID.
func (c *ListenBrainzClient) SimilarArtists(ctx context.Context, artistMBID string) ([]LBSimilarArtist, error) {
	if artistMBID == "" || c.LabsBaseURL == "" {
		return nil, nil
	}
	cacheKey := strings.TrimRight(c.LabsBaseURL, "/") + "|" + artistMBID
	now := time.Now()
	if cached, ok := c.simArtistCache.get(cacheKey, now); ok {
		return append([]LBSimilarArtist(nil), cached...), nil
	}

	reqCtx, cancel := c.recContext(ctx)
	defer cancel()

	u := fmt.Sprintf("%s/similar-artists/json?artist_mbids=%s&algorithm=%s",
		strings.TrimRight(c.LabsBaseURL, "/"), url.QueryEscape(artistMBID), url.QueryEscape(defaultSimilarArtistsAlgo))
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	res, err := c.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("listenbrainz labs similar-artists http %d", res.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	var out []LBSimilarArtist
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, err
	}
	c.simArtistCache.set(cacheKey, append([]LBSimilarArtist(nil), out...), time.Now())
	return out, nil
}

// LBSimilarRecording is one entry from ListenBrainz Labs similar-recordings.
type LBSimilarRecording struct {
	RecordingMBID string  `json:"recording_mbid"`
	RecordingName string  `json:"recording_name"`
	ArtistName    string  `json:"artist_name"`
	Score         float64 `json:"score"`
}

// SimilarRecordings queries ListenBrainz Labs similar-recordings for a recording MBID.
func (c *ListenBrainzClient) SimilarRecordings(ctx context.Context, recordingMBID string) ([]LBSimilarRecording, error) {
	if recordingMBID == "" || c.LabsBaseURL == "" {
		return nil, nil
	}
	cacheKey := strings.TrimRight(c.LabsBaseURL, "/") + "|" + recordingMBID
	now := time.Now()
	if cached, ok := c.simRecCache.get(cacheKey, now); ok {
		return append([]LBSimilarRecording(nil), cached...), nil
	}

	reqCtx, cancel := c.recContext(ctx)
	defer cancel()

	u := fmt.Sprintf("%s/similar-recordings/json?recording_mbids=%s&algorithm=%s",
		strings.TrimRight(c.LabsBaseURL, "/"), url.QueryEscape(recordingMBID), url.QueryEscape(defaultSimilarRecsAlgo))
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	res, err := c.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("listenbrainz labs similar-recordings http %d", res.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	var out []LBSimilarRecording
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, err
	}
	c.simRecCache.set(cacheKey, append([]LBSimilarRecording(nil), out...), time.Now())
	return out, nil
}
