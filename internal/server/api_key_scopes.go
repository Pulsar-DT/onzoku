package server

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/pulsar-dt/onzoku/internal/subsonic"
)

const (
	ScopeAll       = "*"
	ScopeBrowse    = "browse"
	ScopeStream    = "stream"
	ScopePlaylists = "playlists"
	ScopeScrobble  = "scrobble"
	ScopeUpload    = "upload"
	ScopeTagger    = "tagger"
	ScopeAdmin     = "admin"

	// DefaultDevicePairScopes are granted to TV/device pairing API keys:
	// full playback/browsing/playlists/scrobbling, without admin/upload/tagger.
	DefaultDevicePairScopes = "browse,stream,playlists,scrobble"
)

var validAPIKeyScopes = map[string]string{
	"*":         ScopeAll,
	"browse":    ScopeBrowse,
	"read":      ScopeBrowse,
	"stream":    ScopeStream,
	"playlists": ScopePlaylists,
	"playlist":  ScopePlaylists,
	"scrobble":  ScopeScrobble,
	"upload":    ScopeUpload,
	"tagger":    ScopeTagger,
	"admin":     ScopeAdmin,
}

// parseAPIKeyScopesInput parses comma-separated or repeated scope values from
// HTTP query/form parameters. Empty input defaults to ["*"] for backward
// compatibility. Unknown scopes return an error.
func parseAPIKeyScopesInput(q url.Values) ([]string, error) {
	rawVals := append([]string{}, q["scopes"]...)
	if len(rawVals) == 0 {
		rawVals = append(rawVals, q["scope"]...)
	}
	if len(rawVals) == 0 {
		return []string{ScopeAll}, nil
	}

	var out []string
	seen := make(map[string]struct{})
	for _, raw := range rawVals {
		for _, part := range strings.Split(raw, ",") {
			tok := strings.ToLower(strings.TrimSpace(part))
			if tok == "" {
				continue
			}
			canon, ok := validAPIKeyScopes[tok]
			if !ok {
				return nil, fmt.Errorf("unknown scope: %q", tok)
			}
			if canon == ScopeAll {
				return []string{ScopeAll}, nil
			}
			if _, dup := seen[canon]; !dup {
				seen[canon] = struct{}{}
				out = append(out, canon)
			}
		}
	}
	if len(out) == 0 {
		return []string{ScopeAll}, nil
	}
	return out, nil
}

// formatStoredAPIKeyScopes serializes a canonical scope slice for DB storage.
func formatStoredAPIKeyScopes(scopes []string) string {
	if len(scopes) == 0 {
		return ScopeAll
	}
	if slices.Contains(scopes, ScopeAll) {
		return ScopeAll
	}
	return strings.Join(scopes, ",")
}

// parseStoredAPIKeyScopes parses the DB scopes column into a canonical slice.
// Empty/unscoped legacy rows default to ["*"].
func parseStoredAPIKeyScopes(stored string) []string {
	stored = strings.TrimSpace(stored)
	if stored == "" || stored == ScopeAll {
		return []string{ScopeAll}
	}
	var out []string
	seen := make(map[string]struct{})
	for _, part := range strings.Split(stored, ",") {
		tok := strings.ToLower(strings.TrimSpace(part))
		if tok == "" {
			continue
		}
		if canon, ok := validAPIKeyScopes[tok]; ok {
			if canon == ScopeAll {
				return []string{ScopeAll}
			}
			if _, dup := seen[canon]; !dup {
				seen[canon] = struct{}{}
				out = append(out, canon)
			}
		}
	}
	if len(out) == 0 {
		return []string{ScopeAll}
	}
	return out
}

// apiKeyDisplayPrefix returns a short non-secret display prefix for an API key.
func apiKeyDisplayPrefix(plain string) string {
	const prefixLen = 8
	if len(plain) <= prefixLen {
		return plain
	}
	return plain[:prefixLen]
}

// apiKeyHasAnyScope reports whether keyScopes satisfies at least one scope in
// allowed. An empty allowed slice means any valid API key is permitted. An
// empty keyScopes slice or one containing "*" grants full access.
func apiKeyHasAnyScope(keyScopes []string, allowed []string) bool {
	if len(allowed) == 0 {
		return true
	}
	if len(keyScopes) == 0 {
		return true
	}
	for _, ks := range keyScopes {
		if ks == ScopeAll {
			return true
		}
		if slices.Contains(allowed, ks) {
			return true
		}
	}
	return false
}

// requiredScopesForRequest returns the set of scopes any one of which permits
// an API-key-authenticated request to proceed. Returning nil permits any valid
// API key regardless of scopes (e.g. ping, getLicense, tokenInfo).
func requiredScopesForRequest(r *http.Request, requiredRole subsonic.Permission) []string {
	if requiredRole == subsonic.PermAdmin {
		return []string{ScopeAdmin}
	}

	p := strings.ToLower(strings.TrimSuffix(r.URL.Path, ".view"))
	mutating := isStateChangingRequest(r)

	// Always allowed for any valid API key.
	switch p {
	case "/rest/ping", "/rest/getlicense", "/rest/tokeninfo":
		return nil
	}

	// API key management is strictly admin-scoped for API-key callers.
	if p == "/rest/onzoku/apikey" {
		return []string{ScopeAdmin}
	}

	// Streaming & downloads.
	if requiredRole == subsonic.PermStream || requiredRole == subsonic.PermDownload {
		return []string{ScopeStream}
	}

	// Uploads & upload library management.
	if requiredRole == subsonic.PermUpload || p == "/rest/onzoku/uploadlibrary" {
		return []string{ScopeUpload}
	}

	// Playlists & smart playlists.
	switch p {
	case "/rest/getplaylists", "/rest/getplaylist",
		"/rest/onzoku/playlist/export.m3u8", "/rest/onzoku/smartplaylist/preview":
		return []string{ScopeBrowse, ScopePlaylists}
	case "/rest/createplaylist", "/rest/updateplaylist", "/rest/deleteplaylist",
		"/rest/onzoku/playlist/import.m3u8":
		return []string{ScopePlaylists}
	case "/rest/onzoku/smartplaylist", "/rest/onzokuplaylistaccess", "/api/playlists/access":
		if mutating {
			return []string{ScopePlaylists}
		}
		return []string{ScopeBrowse, ScopePlaylists}
	}

	// Scrobbling, playback reporting, stars, ratings, bookmarks, play queue, integrations.
	switch p {
	case "/rest/scrobble", "/rest/reportplayback",
		"/rest/star", "/rest/unstar", "/rest/setrating",
		"/rest/saveplayqueue", "/rest/saveplayqueuebyindex",
		"/rest/createbookmark", "/rest/deletebookmark",
		"/rest/onzokuimportscrobbles", "/api/scrobbles/import",
		"/rest/onzoku/integrations/listenbrainz/link",
		"/rest/onzoku/integrations/listenbrainz/unlink",
		"/rest/onzoku/integrations/listenbrainz/sync",
		"/rest/onzoku/discordpresence/qr/start",
		"/rest/onzoku/discordpresence/qr/cancel":
		return []string{ScopeScrobble}
	case "/rest/onzoku/user/discord-presence", "/rest/onzoku/discordpresence":
		if mutating {
			return []string{ScopeScrobble}
		}
		return []string{ScopeBrowse, ScopeScrobble}
	case "/rest/getscrobbles", "/rest/onzokuexportscrobbles", "/api/scrobbles/export",
		"/rest/getplayqueue", "/rest/getplayqueuebyindex", "/rest/getbookmarks",
		"/rest/onzoku/stats", "/rest/onzoku/integrations",
		"/rest/onzoku/discordpresence/qr/status":
		return []string{ScopeBrowse, ScopeScrobble}
	}

	// Tagger, tag editing, cover art / avatar / lyrics mutations.
	if strings.HasPrefix(p, "/rest/onzoku/tagger/") ||
		strings.HasPrefix(p, "/rest/onzokutagger") ||
		strings.HasPrefix(p, "/api/tagger/") ||
		strings.HasPrefix(p, "/rest/onzoku/tags/") {
		if mutating {
			return []string{ScopeTagger}
		}
		return []string{ScopeBrowse, ScopeTagger}
	}
	switch p {
	case "/rest/onzokusetcoverart", "/rest/onzokudeletecoverart",
		"/rest/onzokusetavatar", "/rest/onzokudeleteavatar",
		"/rest/onzoku/lyrics/save", "/rest/onzoku/lyrics/refetch",
		"/rest/setlyricproviders", "/rest/onzoku/sonic/analyze":
		return []string{ScopeTagger}
	case "/api/coverart", "/api/avatar":
		if mutating {
			return []string{ScopeTagger}
		}
		return []string{ScopeBrowse}
	}

	// Playback sessions & jukebox.
	if strings.HasPrefix(p, "/rest/onzoku/sessions") || p == "/rest/jukeboxcontrol" {
		if mutating {
			return []string{ScopeStream}
		}
		return []string{ScopeBrowse, ScopeStream}
	}

	// Shares & chat mutations.
	switch p {
	case "/rest/createshare", "/rest/updateshare", "/rest/deleteshare", "/rest/addchatmessage":
		return []string{ScopePlaylists}
	}

	// Account, password, device pairing approval, scan/transcode mutations.
	switch p {
	case "/rest/changepassword", "/rest/onzoku/devicepair/approve":
		return []string{ScopeAdmin}
	case "/rest/onzoku/user/account", "/rest/onzoku/user/preferences",
		"/rest/onzoku/scan", "/rest/onzoku/transcodeprofile":
		if mutating {
			return []string{ScopeAdmin}
		}
		return []string{ScopeBrowse}
	}

	// Fail closed for any other state-changing endpoint.
	if mutating {
		return []string{ScopeAdmin}
	}

	// All remaining read-only browsing/metadata/search endpoints require browse.
	return []string{ScopeBrowse}
}

// Throttled last_used_at / last_used_ip telemetry for API keys.
var apiKeyLastUsedDebounce = 5 * time.Minute

type apiKeyLastUsedKey struct {
	srv   *Server
	keyID string
}

var (
	apiKeyLastUsedMu    sync.Mutex
	apiKeyLastUsedTimes = make(map[apiKeyLastUsedKey]time.Time)
)

func (s *Server) maybeUpdateAPIKeyLastUsed(keyID, clientIP string) {
	if keyID == "" {
		return
	}
	if s.bgCtx != nil && s.bgCtx.Err() != nil {
		return
	}
	now := time.Now().UTC()
	debounce := apiKeyLastUsedDebounce
	k := apiKeyLastUsedKey{srv: s, keyID: keyID}

	apiKeyLastUsedMu.Lock()
	if prev, ok := apiKeyLastUsedTimes[k]; ok && now.Sub(prev) < debounce {
		apiKeyLastUsedMu.Unlock()
		return
	}
	if len(apiKeyLastUsedTimes) > 1024 {
		for ek, ts := range apiKeyLastUsedTimes {
			if now.Sub(ts) >= debounce {
				delete(apiKeyLastUsedTimes, ek)
			}
		}
	}
	apiKeyLastUsedTimes[k] = now
	apiKeyLastUsedMu.Unlock()

	if s.bgCtx != nil && s.bgCtx.Err() != nil {
		return
	}
	parentCtx := s.bgCtx
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	s.bgWG.Add(1)
	go func(id string, usedAt time.Time, ip string) {
		defer s.bgWG.Done()
		bgCtx, cancel := context.WithTimeout(parentCtx, 2*time.Second)
		defer cancel()
		_ = s.store.Users.UpdateAPIKeyLastUsed(bgCtx, id, usedAt, ip)
	}(keyID, now, clientIP)
}
