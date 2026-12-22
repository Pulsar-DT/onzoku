package integrations

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"
)

const (
	DefaultMusicBrainzBase = "https://musicbrainz.org/ws/2"
	DefaultWikipediaBase   = "https://en.wikipedia.org/api/rest_v1"
	DefaultWikidataBase    = "https://www.wikidata.org/w/api.php"
	mbHTTPTimeout           = 15 * time.Second
	mbResponseCap           = 2 << 20
	mbUserAgent             = "Onzoku/1.0 (https://github.com/Pulsar-DT/onzoku)"
	mbDefaultMaxRetries     = 5
	mbDefaultRetryBaseDelay = 2 * time.Second
	mbMaxRetryDelay         = 60 * time.Second
	mbMaxRetryAfter         = 5 * time.Minute
)

var (
	// ErrArtistNotFound indicates MusicBrainz has no matching artist.
	ErrArtistNotFound = errors.New("musicbrainz: artist not found")
	// ErrAlbumNotFound indicates MusicBrainz has no matching release.
	ErrAlbumNotFound = errors.New("musicbrainz: album not found")
)

// MusicBrainzClient queries MusicBrainz WS/2 (plus Wikipedia REST summaries via MB url-rels for artist bios).
type MusicBrainzClient struct {
	BaseURL        string
	WikipediaBase  string
	WikidataBase   string
	HTTP           *http.Client
	Limiter        *RateLimiter
	RetryBaseDelay time.Duration
	MaxRetries     int
}

// NewMusicBrainzClient builds a MusicBrainz WS/2 client.
func NewMusicBrainzClient(baseURL string) *MusicBrainzClient {
	if baseURL == "" {
		baseURL = DefaultMusicBrainzBase
	}
	return &MusicBrainzClient{
		BaseURL:       strings.TrimRight(baseURL, "/"),
		WikipediaBase: DefaultWikipediaBase,
		WikidataBase:  DefaultWikidataBase,
		HTTP:          &http.Client{Timeout: mbHTTPTimeout},
	}
}

// Enabled reports whether the client is configured (BaseURL set).
func (c *MusicBrainzClient) Enabled() bool {
	return c != nil && c.BaseURL != ""
}

// MBArtistInfo holds real MusicBrainz + Wikipedia metadata for an artist.
type MBArtistInfo struct {
	MBID           string
	Name           string
	URL            string
	Disambiguation string
	Bio            string
	ImageURL       string
}

// MBReleaseInfo holds real MusicBrainz metadata for an album/release.
type MBReleaseInfo struct {
	ReleaseMBID      string
	ReleaseGroupMBID string
	URL              string
	Notes            string
}

func (c *MusicBrainzClient) retryBaseDelay() time.Duration {
	if c != nil && c.RetryBaseDelay > 0 {
		return c.RetryBaseDelay
	}
	return mbDefaultRetryBaseDelay
}

func (c *MusicBrainzClient) maxRetries() int {
	if c != nil && c.MaxRetries > 0 {
		return c.MaxRetries
	}
	return mbDefaultMaxRetries
}

func isRetryableStatus(status int) bool {
	switch status {
	case http.StatusTooManyRequests,
		http.StatusBadGateway,
		http.StatusServiceUnavailable,
		http.StatusGatewayTimeout:
		return true
	default:
		return false
	}
}

func parseRetryAfter(header string, now time.Time) (time.Duration, bool) {
	v := strings.TrimSpace(header)
	if v == "" {
		return 0, false
	}
	if secs, err := strconv.Atoi(v); err == nil {
		if secs <= 0 {
			return 0, false
		}
		d := time.Duration(secs) * time.Second
		if d > mbMaxRetryAfter {
			d = mbMaxRetryAfter
		}
		return d, true
	}
	if t, err := http.ParseTime(v); err == nil {
		d := t.Sub(now)
		if d <= 0 {
			return 0, false
		}
		if d > mbMaxRetryAfter {
			d = mbMaxRetryAfter
		}
		return d, true
	}
	return 0, false
}

func retryDelay(base time.Duration, attempt int) time.Duration {
	if base <= 0 {
		base = mbDefaultRetryBaseDelay
	}
	d := base
	for i := 0; i < attempt; i++ {
		if d >= mbMaxRetryDelay/2 {
			return mbMaxRetryDelay
		}
		d *= 2
	}
	if d > mbMaxRetryDelay {
		return mbMaxRetryDelay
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

func (c *MusicBrainzClient) getJSON(ctx context.Context, rawURL string, rateLimit bool, out any) (int, error) {
	maxRetries := c.maxRetries()
	baseDelay := c.retryBaseDelay()

	for attempt := 0; ; attempt++ {
		if rateLimit && c.Limiter != nil {
			if err := c.Limiter.Acquire(ctx); err != nil {
				return 0, err
			}
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
		if err != nil {
			return 0, err
		}
		req.Header.Set("User-Agent", mbUserAgent)
		req.Header.Set("Accept", "application/json")
		res, err := c.HTTP.Do(req)
		if err != nil {
			if ctx.Err() != nil || attempt >= maxRetries {
				return 0, err
			}
			wait := retryDelay(baseDelay, attempt)
			if serr := sleepWithContext(ctx, wait); serr != nil {
				return 0, serr
			}
			continue
		}
		data, readErr := io.ReadAll(io.LimitReader(res.Body, mbResponseCap))
		_ = res.Body.Close()
		if readErr != nil {
			if ctx.Err() != nil || attempt >= maxRetries {
				return res.StatusCode, readErr
			}
			wait := retryDelay(baseDelay, attempt)
			if serr := sleepWithContext(ctx, wait); serr != nil {
				return res.StatusCode, serr
			}
			continue
		}
		if res.StatusCode == http.StatusOK {
			if err := json.Unmarshal(data, out); err != nil {
				return res.StatusCode, err
			}
			return res.StatusCode, nil
		}
		if isRetryableStatus(res.StatusCode) && attempt < maxRetries {
			wait, ok := parseRetryAfter(res.Header.Get("Retry-After"), time.Now())
			if !ok {
				wait = retryDelay(baseDelay, attempt)
			}
			if rateLimit && c.Limiter != nil &&
				(res.StatusCode == http.StatusTooManyRequests || res.StatusCode == http.StatusServiceUnavailable) {
				c.Limiter.Backoff(wait)
			}
			if serr := sleepWithContext(ctx, wait); serr != nil {
				return res.StatusCode, serr
			}
			continue
		}
		return res.StatusCode, fmt.Errorf("http %d: %s", res.StatusCode, truncate(string(data), 200))
	}
}

type mbRelation struct {
	Type string `json:"type"`
	URL  struct {
		Resource string `json:"resource"`
	} `json:"url"`
}

type mbArtistResp struct {
	ID             string       `json:"id"`
	Name           string       `json:"name"`
	Disambiguation string       `json:"disambiguation"`
	Relations      []mbRelation `json:"relations"`
}

func (c *MusicBrainzClient) LookupArtist(ctx context.Context, name, mbid string) (*MBArtistInfo, error) {
	if !c.Enabled() {
		return nil, fmt.Errorf("musicbrainz: disabled")
	}
	if mbid == "" {
		found, err := c.searchArtistMBID(ctx, name)
		if err != nil {
			return nil, err
		}
		mbid = found
	}

	var ar mbArtistResp
	u := fmt.Sprintf("%s/artist/%s?inc=url-rels&fmt=json", c.BaseURL, url.PathEscape(mbid))
	status, err := c.getJSON(ctx, u, true, &ar)
	if err != nil {
		if status == http.StatusNotFound {
			return nil, ErrArtistNotFound
		}
		return nil, fmt.Errorf("musicbrainz artist %s: %w", mbid, err)
	}
	if ar.ID == "" {
		return nil, ErrArtistNotFound
	}

	out := &MBArtistInfo{
		MBID:           ar.ID,
		Name:           ar.Name,
		URL:            "https://musicbrainz.org/artist/" + ar.ID,
		Disambiguation: strings.TrimSpace(ar.Disambiguation),
	}

	var wikiLang, wikiTitle, wikidataID string
	for _, rel := range ar.Relations {
		res := rel.URL.Resource
		if res == "" {
			continue
		}
		switch rel.Type {
		case "wikipedia":
			if lang, title, ok := parseWikipediaURL(res); ok && (wikiTitle == "" || lang == "en") {
				wikiLang, wikiTitle = lang, title
			}
		case "wikidata":
			if id := parseWikidataID(res); id != "" && wikidataID == "" {
				wikidataID = id
			}
		case "image":
			if out.ImageURL == "" {
				out.ImageURL = resolveWikimediaImage(res)
			}
		}
	}

	if wikiTitle == "" && wikidataID != "" {
		if lang, title, p18 := c.fetchWikidata(ctx, wikidataID); title != "" || p18 != "" {
			if title != "" {
				wikiLang, wikiTitle = lang, title
			}
			if out.ImageURL == "" && p18 != "" {
				out.ImageURL = commonsThumbURL(p18)
			}
		}
	}

	if wikiTitle != "" {
		if bio, img := c.fetchWikipediaSummary(ctx, wikiLang, wikiTitle); bio != "" || img != "" {
			out.Bio = bio
			if out.ImageURL == "" && img != "" {
				out.ImageURL = img
			}
		}
	}
	return out, nil
}

func (c *MusicBrainzClient) searchArtistMBID(ctx context.Context, name string) (string, error) {
	q := fmt.Sprintf(`artist:"%s"`, escapeMBQuery(name))
	u := fmt.Sprintf("%s/artist/?query=%s&limit=5&fmt=json", c.BaseURL, url.QueryEscape(q))
	var resp struct {
		Artists []struct {
			ID    string `json:"id"`
			Name  string `json:"name"`
			Score int    `json:"score"`
		} `json:"artists"`
	}
	if _, err := c.getJSON(ctx, u, true, &resp); err != nil {
		return "", fmt.Errorf("musicbrainz search artist: %w", err)
	}
	want := strings.ToLower(strings.TrimSpace(name))
	for _, a := range resp.Artists {
		if a.ID != "" && (strings.ToLower(strings.TrimSpace(a.Name)) == want || a.Score >= 90) {
			return a.ID, nil
		}
	}
	return "", ErrArtistNotFound
}

// LookupRelease resolves a release or release-group on MusicBrainz.
func (c *MusicBrainzClient) LookupRelease(ctx context.Context, artist, album, mbid, rgid string) (*MBReleaseInfo, error) {
	if !c.Enabled() {
		return nil, fmt.Errorf("musicbrainz: disabled")
	}
	if mbid == "" && rgid != "" {
		if found := c.firstReleaseInGroup(ctx, rgid); found != "" {
			mbid = found
		}
	}
	if mbid == "" {
		found, err := c.searchReleaseMBID(ctx, artist, album)
		if err != nil {
			return nil, err
		}
		mbid = found
	}

	u := fmt.Sprintf("%s/release/%s?inc=release-groups+annotation&fmt=json", c.BaseURL, url.PathEscape(mbid))
	var rel struct {
		ID             string `json:"id"`
		Title          string `json:"title"`
		Disambiguation string `json:"disambiguation"`
		Annotation     string `json:"annotation"`
		ReleaseGroup   struct {
			ID string `json:"id"`
		} `json:"release-group"`
	}
	status, err := c.getJSON(ctx, u, true, &rel)
	if err != nil {
		if status == http.StatusNotFound {
			return nil, ErrAlbumNotFound
		}
		return nil, fmt.Errorf("musicbrainz release %s: %w", mbid, err)
	}
	if rel.ID == "" {
		return nil, ErrAlbumNotFound
	}
	notes := strings.TrimSpace(rel.Annotation)
	if notes == "" {
		notes = strings.TrimSpace(rel.Disambiguation)
	}
	return &MBReleaseInfo{
		ReleaseMBID:      rel.ID,
		ReleaseGroupMBID: rel.ReleaseGroup.ID,
		URL:              "https://musicbrainz.org/release/" + rel.ID,
		Notes:            notes,
	}, nil
}

func (c *MusicBrainzClient) firstReleaseInGroup(ctx context.Context, rgid string) string {
	u := fmt.Sprintf("%s/release-group/%s?inc=releases&fmt=json", c.BaseURL, url.PathEscape(rgid))
	var rg struct {
		Releases []struct {
			ID     string `json:"id"`
			Status string `json:"status"`
		} `json:"releases"`
	}
	if _, err := c.getJSON(ctx, u, true, &rg); err != nil {
		return ""
	}
	for _, r := range rg.Releases {
		if strings.EqualFold(r.Status, "Official") && r.ID != "" {
			return r.ID
		}
	}
	if len(rg.Releases) > 0 {
		return rg.Releases[0].ID
	}
	return ""
}

func (c *MusicBrainzClient) searchReleaseMBID(ctx context.Context, artist, album string) (string, error) {
	var q string
	if artist != "" && !strings.EqualFold(artist, "Various Artists") {
		q = fmt.Sprintf(`release:"%s" AND artist:"%s"`, escapeMBQuery(album), escapeMBQuery(artist))
	} else {
		q = fmt.Sprintf(`release:"%s"`, escapeMBQuery(album))
	}
	u := fmt.Sprintf("%s/release/?query=%s&limit=5&fmt=json", c.BaseURL, url.QueryEscape(q))
	var resp struct {
		Releases []struct {
			ID    string `json:"id"`
			Title string `json:"title"`
			Score int    `json:"score"`
		} `json:"releases"`
	}
	if _, err := c.getJSON(ctx, u, true, &resp); err != nil {
		return "", fmt.Errorf("musicbrainz search release: %w", err)
	}
	want := strings.ToLower(strings.TrimSpace(album))
	for _, r := range resp.Releases {
		if r.ID != "" && (strings.ToLower(strings.TrimSpace(r.Title)) == want || r.Score >= 90) {
			return r.ID, nil
		}
	}
	return "", ErrAlbumNotFound
}

func (c *MusicBrainzClient) fetchWikipediaSummary(ctx context.Context, lang, title string) (bio, imageURL string) {
	if c.WikipediaBase == "" || title == "" {
		return "", ""
	}
	base := c.WikipediaBase
	// Preserve explicit mock base URLs.
	if lang != "" && lang != "en" && base == DefaultWikipediaBase {
		base = fmt.Sprintf("https://%s.wikipedia.org/api/rest_v1", lang)
	}
	u := strings.TrimRight(base, "/") + "/page/summary/" + url.PathEscape(strings.ReplaceAll(title, " ", "_"))
	var sum struct {
		Extract   string `json:"extract"`
		Thumbnail struct {
			Source string `json:"source"`
		} `json:"thumbnail"`
		OriginalImage struct {
			Source string `json:"source"`
		} `json:"originalimage"`
	}
	if _, err := c.getJSON(ctx, u, false, &sum); err != nil {
		return "", ""
	}
	img := sum.OriginalImage.Source
	if img == "" {
		img = sum.Thumbnail.Source
	}
	return strings.TrimSpace(sum.Extract), img
}

func (c *MusicBrainzClient) fetchWikidata(ctx context.Context, id string) (lang, wikiTitle, imageName string) {
	if c.WikidataBase == "" || id == "" {
		return "", "", ""
	}
	u := fmt.Sprintf("%s?action=wbgetentities&ids=%s&props=sitelinks|claims&format=json",
		strings.TrimRight(c.WikidataBase, "/"), url.QueryEscape(id))
	var resp struct {
		Entities map[string]struct {
			Sitelinks map[string]struct {
				Title string `json:"title"`
			} `json:"sitelinks"`
			Claims map[string][]struct {
				Mainsnak struct {
					Datavalue struct {
						Value any `json:"value"`
					} `json:"datavalue"`
				} `json:"mainsnak"`
			} `json:"claims"`
		} `json:"entities"`
	}
	if _, err := c.getJSON(ctx, u, false, &resp); err != nil {
		return "", "", ""
	}
	ent, ok := resp.Entities[id]
	if !ok {
		return "", "", ""
	}
	if sl, ok := ent.Sitelinks["enwiki"]; ok && sl.Title != "" {
		lang, wikiTitle = "en", sl.Title
	}
	if p18, ok := ent.Claims["P18"]; ok && len(p18) > 0 {
		if s, ok := p18[0].Mainsnak.Datavalue.Value.(string); ok {
			imageName = s
		}
	}
	return lang, wikiTitle, imageName
}

func parseWikipediaURL(raw string) (lang, title string, ok bool) {
	u, err := url.Parse(raw)
	if err != nil || !strings.Contains(u.Host, "wikipedia.org") {
		return "", "", false
	}
	parts := strings.Split(u.Host, ".")
	lang = "en"
	if len(parts) >= 3 {
		lang = parts[0]
	}
	p := strings.TrimPrefix(u.Path, "/wiki/")
	if p == "" || p == u.Path {
		return "", "", false
	}
	dec, err := url.PathUnescape(p)
	if err != nil {
		dec = p
	}
	return lang, dec, true
}

func parseWikidataID(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	base := path.Base(strings.TrimRight(u.Path, "/"))
	if strings.HasPrefix(base, "Q") {
		return base
	}
	return ""
}

func resolveWikimediaImage(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	if strings.Contains(u.Host, "commons.wikimedia.org") && strings.HasPrefix(u.Path, "/wiki/File:") {
		name := strings.TrimPrefix(u.Path, "/wiki/File:")
		if dec, err := url.PathUnescape(name); err == nil {
			name = dec
		}
		return commonsThumbURL(name)
	}
	return raw
}

func commonsThumbURL(filename string) string {
	name := strings.ReplaceAll(strings.TrimSpace(filename), " ", "_")
	if name == "" {
		return ""
	}
	sum := md5.Sum([]byte(name))
	h := hex.EncodeToString(sum[:])
	return fmt.Sprintf("https://upload.wikimedia.org/wikipedia/commons/thumb/%s/%s/%s/500px-%s",
		h[:1], h[:2], url.PathEscape(name), url.PathEscape(name))
}

func escapeMBQuery(s string) string {
	return strings.ReplaceAll(strings.TrimSpace(s), `"`, `\"`)
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}
