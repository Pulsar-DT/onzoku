package integrations

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	defaultDiscordAPIBase     = "https://discord.com/api/v9"
	defaultDiscordMBZBase     = "https://musicbrainz.org/ws/2"
	defaultDiscordCAABase     = "https://coverartarchive.org"
	discordCoverCacheMax      = 512
	discordCoverHTTPTimeout   = 5 * time.Second
	discordCoverMaxBodyBytes  = 256 << 10 // 256 KiB
	discordMBZUserAgent       = "Onzoku/1.0 (https://github.com/Pulsar-DT/onzoku)"
)

// SetDiscordAPIBase overrides the Discord REST API base URL (primarily for tests).
func (m *DiscordPresenceManager) SetDiscordAPIBase(u string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if trimmed := strings.TrimRight(strings.TrimSpace(u), "/"); trimmed != "" {
		m.discordAPIBase = trimmed
	}
}

// SetCoverArtBases overrides the MusicBrainz and Cover Art Archive base URLs (primarily for tests).
func (m *DiscordPresenceManager) SetCoverArtBases(mbzBase, caaBase string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if trimmed := strings.TrimRight(strings.TrimSpace(mbzBase), "/"); trimmed != "" {
		m.musicBrainzBase = trimmed
	}
	if trimmed := strings.TrimRight(strings.TrimSpace(caaBase), "/"); trimmed != "" {
		m.caaBase = trimmed
	}
}

// SetMusicBrainzLimiter sets the shared MusicBrainz RateLimiter used by cover art lookups.
func (m *DiscordPresenceManager) SetMusicBrainzLimiter(rl *RateLimiter) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.mbLimiter = rl
}

func boundedCacheGet(cache map[string]string, key string) (string, bool) {
	v, ok := cache[key]
	return v, ok
}

func boundedCachePut(cache map[string]string, key, val string, maxSize int) {
	if _, exists := cache[key]; !exists && len(cache) >= maxSize {
		for k := range cache {
			delete(cache, k)
			if len(cache) < maxSize {
				break
			}
		}
	}
	cache[key] = val
}

func (m *DiscordPresenceManager) resolveCoverAsset(ctx context.Context, clientID, userToken string, st DiscordPlaybackState, imagePriority string) string {
	coverURL := m.resolveCoverURL(ctx, st, imagePriority)
	if coverURL == "" {
		return ""
	}
	if strings.HasPrefix(coverURL, "mp:") {
		return coverURL
	}
	return m.proxyDiscordExternalAsset(ctx, clientID, userToken, coverURL)
}

func (m *DiscordPresenceManager) resolveCoverURL(ctx context.Context, st DiscordPlaybackState, imagePriority string) string {
	switch normalizeDiscordImagePriority(imagePriority) {
	case "none":
		return ""
	case "musicbrainz":
		if u := m.resolveMusicBrainzCoverURL(ctx, st); u != "" {
			return u
		}
		return strings.TrimSpace(st.PublicCoverURL)
	default: // "server"
		if u := strings.TrimSpace(st.PublicCoverURL); u != "" {
			return u
		}
		return m.resolveMusicBrainzCoverURL(ctx, st)
	}
}

func isTransientCoverHTTPStatus(code int) bool {
	return code == http.StatusTooManyRequests || code >= 500
}

func (m *DiscordPresenceManager) resolveMusicBrainzCoverURL(ctx context.Context, st DiscordPlaybackState) string {
	mbid := strings.TrimSpace(st.AlbumMBID)
	artist := st.FormattedArtist()
	album := strings.TrimSpace(st.Album)

	var cacheKey string
	if mbid != "" {
		cacheKey = "mbid:" + mbid
	} else if artist != "" && album != "" {
		cacheKey = "meta:" + strings.ToLower(artist) + "\x00" + strings.ToLower(album)
	} else {
		return ""
	}

	m.coverMu.Lock()
	if cached, ok := boundedCacheGet(m.coverURLCache, cacheKey); ok {
		m.coverMu.Unlock()
		return cached
	}
	m.coverMu.Unlock()

	reqCtx, cancel := context.WithTimeout(ctx, discordCoverHTTPTimeout)
	defer cancel()

	var resolved string
	var transientErr bool
	if mbid != "" {
		resolved, transientErr = m.fetchCAACoverURL(reqCtx, mbid)
	} else {
		var rgID string
		rgID, transientErr = m.lookupMBZReleaseGroup(reqCtx, artist, album)
		if rgID != "" {
			resolved, transientErr = m.fetchCAACoverURL(reqCtx, rgID)
		}
	}

	if resolved != "" || !transientErr {
		m.coverMu.Lock()
		boundedCachePut(m.coverURLCache, cacheKey, resolved, discordCoverCacheMax)
		m.coverMu.Unlock()
	}
	return resolved
}

func (m *DiscordPresenceManager) lookupMBZReleaseGroup(ctx context.Context, artist, album string) (string, bool) {
	m.mu.Lock()
	mbzBase := m.musicBrainzBase
	client := m.httpClient
	limiter := m.mbLimiter
	m.mu.Unlock()

	if limiter != nil {
		if err := limiter.Acquire(ctx); err != nil {
			return "", true
		}
	}

	esc := func(s string) string {
		return strings.ReplaceAll(s, `"`, `\"`)
	}
	query := fmt.Sprintf(`artist:"%s" AND releasegroup:"%s"`, esc(artist), esc(album))
	endpoint := mbzBase + "/release-group/?query=" + url.QueryEscape(query) + "&fmt=json&limit=1"

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return "", false
	}
	req.Header.Set("User-Agent", discordMBZUserAgent)
	req.Header.Set("Accept", "application/json")

	resp, err := client.Do(req)
	if err != nil {
		return "", true
	}
	defer func() { _ = resp.Body.Close() }()
	if isTransientCoverHTTPStatus(resp.StatusCode) {
		if limiter != nil && (resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusServiceUnavailable) {
			if d, ok := parseRetryAfter(resp.Header.Get("Retry-After"), time.Now()); ok {
				limiter.Backoff(d)
			}
		}
		return "", true
	}
	if resp.StatusCode != http.StatusOK {
		return "", false
	}

	var parsed struct {
		ReleaseGroups []struct {
			ID string `json:"id"`
		} `json:"release-groups"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, discordCoverMaxBodyBytes)).Decode(&parsed); err != nil {
		return "", true
	}
	if len(parsed.ReleaseGroups) == 0 {
		return "", false
	}
	return strings.TrimSpace(parsed.ReleaseGroups[0].ID), false
}

func (m *DiscordPresenceManager) fetchCAACoverURL(ctx context.Context, mbid string) (string, bool) {
	m.mu.Lock()
	caaBase := m.caaBase
	client := m.httpClient
	m.mu.Unlock()

	hadTransient := false
	for _, kind := range []string{"release-group", "release"} {
		endpoint := caaBase + "/" + kind + "/" + url.PathEscape(mbid)
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			continue
		}
		req.Header.Set("User-Agent", discordMBZUserAgent)
		req.Header.Set("Accept", "application/json")

		resp, err := client.Do(req)
		if err != nil {
			hadTransient = true
			continue
		}
		bodyBytes, readErr := io.ReadAll(io.LimitReader(resp.Body, discordCoverMaxBodyBytes))
		_ = resp.Body.Close()
		if readErr != nil {
			hadTransient = true
			continue
		}
		if isTransientCoverHTTPStatus(resp.StatusCode) {
			hadTransient = true
			continue
		}
		if resp.StatusCode != http.StatusOK {
			continue
		}

		var parsed struct {
			Images []struct {
				Front      bool              `json:"front"`
				Image      string            `json:"image"`
				Thumbnails map[string]string `json:"thumbnails"`
			} `json:"images"`
		}
		if err := json.Unmarshal(bodyBytes, &parsed); err != nil || len(parsed.Images) == 0 {
			continue
		}

		pick := parsed.Images[0]
		for _, img := range parsed.Images {
			if img.Front {
				pick = img
				break
			}
		}
		chosen := pick.Thumbnails["500"]
		if chosen == "" {
			chosen = pick.Thumbnails["250"]
		}
		if chosen == "" {
			chosen = pick.Image
		}
		chosen = strings.TrimSpace(chosen)
		if strings.HasPrefix(chosen, "http://") {
			chosen = "https://" + strings.TrimPrefix(chosen, "http://")
		}
		if chosen != "" {
			return chosen, false
		}
	}
	return "", hadTransient
}

func (m *DiscordPresenceManager) proxyDiscordExternalAsset(ctx context.Context, clientID, userToken, coverURL string) string {
	if clientID == "" || userToken == "" || coverURL == "" {
		return ""
	}
	cacheKey := clientID + "\x00" + coverURL

	m.coverMu.Lock()
	if cached, ok := boundedCacheGet(m.externalAssetCache, cacheKey); ok {
		m.coverMu.Unlock()
		return cached
	}
	m.coverMu.Unlock()

	m.mu.Lock()
	apiBase := m.discordAPIBase
	client := m.httpClient
	m.mu.Unlock()

	reqCtx, cancel := context.WithTimeout(ctx, discordCoverHTTPTimeout)
	defer cancel()

	body, err := json.Marshal(map[string]any{
		"urls": []string{coverURL},
	})
	if err != nil {
		return ""
	}

	endpoint := apiBase + "/applications/" + url.PathEscape(clientID) + "/external-assets"
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return ""
	}
	req.Header.Set("Authorization", userToken)
	req.Header.Set("Content-Type", "application/json")

	resp, err := client.Do(req)
	if err != nil {
		m.log.Debug("discord presence: external-assets request failed", "err", err)
		return ""
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		m.log.Debug("discord presence: external-assets non-2xx", "status", resp.StatusCode)
		return ""
	}

	var parsed []struct {
		URL               string `json:"url"`
		ExternalAssetPath string `json:"external_asset_path"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, discordCoverMaxBodyBytes)).Decode(&parsed); err != nil {
		m.log.Debug("discord presence: external-assets decode failed", "err", err)
		return ""
	}
	if len(parsed) == 0 || strings.TrimSpace(parsed[0].ExternalAssetPath) == "" {
		return ""
	}

	assetPath := strings.TrimSpace(parsed[0].ExternalAssetPath)
	assetKey := assetPath
	if !strings.HasPrefix(assetKey, "mp:") {
		assetKey = "mp:" + assetKey
	}

	m.coverMu.Lock()
	boundedCachePut(m.externalAssetCache, cacheKey, assetKey, discordCoverCacheMax)
	m.coverMu.Unlock()
	return assetKey
}
