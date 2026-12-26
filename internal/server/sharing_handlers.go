package server

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pulsar-dt/onzoku/internal/db"
	"github.com/pulsar-dt/onzoku/internal/subsonic"
	"github.com/pulsar-dt/onzoku/internal/types"
	"golang.org/x/crypto/bcrypt"
)

const (
	sharePassMaxFailures     = 10
	sharePassWindow          = 5 * time.Minute
	shareVisitTTL            = 60 * time.Second
	sharePassMaxEntries      = 16384
	sharePassCleanupInterval = 5 * time.Second
)

type sharePassLimitEntry struct {
	failures    int
	windowStart time.Time
}

type sharePassRateLimiter struct {
	mu          sync.Mutex
	entries     map[string]sharePassLimitEntry
	lastCleanup time.Time
	maxFailures int
	window      time.Duration
	maxEntries  int
}

func newSharePassRateLimiter(maxFailures int, window time.Duration) *sharePassRateLimiter {
	return &sharePassRateLimiter{
		entries:     make(map[string]sharePassLimitEntry),
		maxFailures: maxFailures,
		window:      window,
		maxEntries:  sharePassMaxEntries,
	}
}

func (l *sharePassRateLimiter) cleanupLocked(now time.Time) {
	if !l.lastCleanup.IsZero() && now.Sub(l.lastCleanup) < sharePassCleanupInterval {
		return
	}
	if len(l.entries) <= 1024 && !l.lastCleanup.IsZero() && now.Sub(l.lastCleanup) < l.window {
		return
	}
	for k, e := range l.entries {
		if now.Sub(e.windowStart) >= l.window {
			delete(l.entries, k)
		}
	}
	l.lastCleanup = now
}

func (l *sharePassRateLimiter) evictSomeLocked() {
	const targetEvict = 64
	evicted := 0
	for k := range l.entries {
		delete(l.entries, k)
		evicted++
		if evicted >= targetEvict {
			return
		}
	}
}

func (l *sharePassRateLimiter) allow(key string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.cleanupLocked(now)
	e, ok := l.entries[key]
	if !ok {
		return true
	}
	if now.Sub(e.windowStart) >= l.window {
		delete(l.entries, key)
		return true
	}
	return e.failures < l.maxFailures
}

func (l *sharePassRateLimiter) recordFailure(key string, now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.cleanupLocked(now)
	e, ok := l.entries[key]
	if !ok || now.Sub(e.windowStart) >= l.window {
		limit := l.maxEntries
		if limit <= 0 {
			limit = sharePassMaxEntries
		}
		if !ok && len(l.entries) >= limit {
			l.evictSomeLocked()
		}
		l.entries[key] = sharePassLimitEntry{failures: 1, windowStart: now}
		return
	}
	e.failures++
	l.entries[key] = e
}

func (l *sharePassRateLimiter) reset(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.entries, key)
}

var sharePassLimiter = newSharePassRateLimiter(sharePassMaxFailures, sharePassWindow)

func (s *Server) sharePassRateKey(r *http.Request, shareID string) string {
	ip := s.authClientIP(r)
	return ip + "|" + shareID
}

// HashSharePassword returns the sha256-hex of the plaintext share password; "" in → "" out (no password).
func HashSharePassword(pw string) string {
	if pw == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(pw))
	return fmt.Sprintf("%x", sum)
}

func hashSharePasswordBcrypt(pw string) (string, error) {
	if pw == "" {
		return "", nil
	}
	h, err := bcrypt.GenerateFromPassword([]byte(pw), bcrypt.DefaultCost)
	if err != nil {
		return "", err
	}
	return string(h), nil
}

func isBcryptHash(s string) bool {
	return strings.HasPrefix(s, "$2a$") || strings.HasPrefix(s, "$2b$") || strings.HasPrefix(s, "$2y$")
}

func isHex(s string) bool {
	if len(s) == 0 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') && (c < 'A' || c > 'F') {
			return false
		}
	}
	return true
}

func verifySharePassword(storedHash, provided string) bool {
	if storedHash == "" {
		return provided == ""
	}
	if provided == "" {
		return false
	}
	if isBcryptHash(storedHash) {
		return bcrypt.CompareHashAndPassword([]byte(storedHash), []byte(provided)) == nil
	}
	if len(storedHash) == 64 && isHex(storedHash) {
		got := HashSharePassword(provided)
		return subtle.ConstantTimeCompare([]byte(got), []byte(strings.ToLower(storedHash))) == 1
	}
	return subtle.ConstantTimeCompare([]byte(provided), []byte(storedHash)) == 1
}

func (s *Server) sharePublicURL(shareID string) string {
	return s.effectivePublicURLBase() + "/share/" + shareID
}

func isValidRequestHost(host string) bool {
	if host == "" || len(host) > 255 {
		return false
	}
	for i := 0; i < len(host); i++ {
		c := host[i]
		if c <= 0x20 || c >= 0x7f || c == '/' || c == '\\' || c == '@' || c == '?' || c == '#' {
			return false
		}
	}
	u, err := url.Parse("http://" + host)
	if err != nil || u.Host != host || u.Hostname() == "" {
		return false
	}
	return true
}

func (s *Server) requestHeaderPublicBase(r *http.Request) string {
	if r == nil {
		return ""
	}
	trustedProxy := s.isTrustedProxyRequest(r)
	host := ""
	if trustedProxy {
		if xfh := strings.TrimSpace(strings.Split(r.Header.Get("X-Forwarded-Host"), ",")[0]); isValidRequestHost(xfh) {
			host = xfh
		}
	}
	if host == "" {
		if rh := strings.TrimSpace(r.Host); isValidRequestHost(rh) {
			host = rh
		}
	}
	if host == "" {
		return ""
	}
	scheme := "http"
	if trustedProxy {
		if proto := strings.TrimSpace(strings.Split(r.Header.Get("X-Forwarded-Proto"), ",")[0]); strings.EqualFold(proto, "https") {
			scheme = "https"
		} else if proto == "" && r.TLS != nil {
			scheme = "https"
		}
	} else if r.TLS != nil {
		scheme = "https"
	}
	return scheme + "://" + host
}

func (s *Server) observeRequestPublicBase(r *http.Request) {
	if s == nil || r == nil || !s.isTrustedProxyRequest(r) {
		return
	}
	base := strings.TrimRight(s.requestHeaderPublicBase(r), "/")
	if !isPubliclyReachableURL(base) {
		return
	}
	s.observedPublicURLMu.RLock()
	cur := s.observedPublicURL
	s.observedPublicURLMu.RUnlock()
	if cur == base {
		return
	}
	s.observedPublicURLMu.Lock()
	s.observedPublicURL = base
	s.observedPublicURLMu.Unlock()
}

func (s *Server) discordPublicBaseURL() string {
	if s == nil {
		return ""
	}
	if pub := s.effectivePublicURL(); isPubliclyReachableURL(pub) {
		return pub
	}
	s.observedPublicURLMu.RLock()
	obs := s.observedPublicURL
	s.observedPublicURLMu.RUnlock()
	if isPubliclyReachableURL(obs) {
		return obs
	}
	return ""
}

func (s *Server) requestPublicBase(r *http.Request) string {
	if base := s.effectivePublicURL(); base != "" {
		return base
	}
	if base := s.requestHeaderPublicBase(r); base != "" {
		return base
	}
	return s.effectivePublicURLBase()
}

func (s *Server) sharePublicURLForRequest(r *http.Request, shareID string) string {
	return s.requestPublicBase(r) + "/share/" + shareID
}

func (s *Server) noteShareVisit(shareID string) bool {
	return s.noteShareVisitAt(shareID, time.Now())
}

func (s *Server) noteShareVisitAt(shareID string, now time.Time) bool {
	s.shareVisitMu.Lock()
	defer s.shareVisitMu.Unlock()
	if s.shareVisits == nil {
		s.shareVisits = make(map[string]time.Time)
	}
	for id, last := range s.shareVisits {
		if now.Sub(last) >= shareVisitTTL {
			delete(s.shareVisits, id)
		}
	}
	if last, ok := s.shareVisits[shareID]; ok && now.Sub(last) < shareVisitTTL {
		return false
	}
	s.shareVisits[shareID] = now
	return true
}

func (s *Server) getSharesHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)

	models, err := s.store.Interactions.GetShares(ctx, user.ID)
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	libGen := s.libAccessGen()
	shares := make([]types.Share, 0, len(models))
	for _, m := range models {
		fIDs, _ := s.store.Interactions.GetShareFiles(ctx, m.ID)
		entries := make([]types.Child, 0)
		for _, id := range fIDs {
			cacheKey := fmt.Sprintf("track:%s:%d:%s", user.ID, libGen, id)
			if cached, ok := s.cache.Metadata.Get(cacheKey); ok {
				if data, ok := cached.(*types.Child); ok {
					entries = append(entries, *data)
					continue
				}
			}

			if t, _ := s.store.Tracks.GetTrack(ctx, user.ID, id); t != nil {
				api := t.ToAPI()
				s.cache.Metadata.Set(cacheKey, &api)
				entries = append(entries, api)
			}
		}
		sh := m.ToAPI(entries)
		sh.URL = s.sharePublicURLForRequest(r, m.ID)
		shares = append(shares, sh)
	}

	resp := subsonic.NewResponse(nil)
	resp.Shares = &types.Shares{Share: shares}
	s.respond(w, r, resp)
}

func (s *Server) resolveShareTracks(ctx context.Context, user *types.User, rawIDs []string) ([]string, []*db.TrackModel, error) {
	seen := make(map[string]struct{}, len(rawIDs))
	var trackIDs []string
	var tracks []*db.TrackModel

	appendTracks := func(list []*db.TrackModel) {
		for _, t := range list {
			if t == nil || t.ID == "" {
				continue
			}
			if _, dup := seen[t.ID]; dup {
				continue
			}
			seen[t.ID] = struct{}{}
			trackIDs = append(trackIDs, t.ID)
			tracks = append(tracks, t)
		}
	}

	now := time.Now().UTC()
	for _, raw := range rawIDs {
		id := strings.TrimSpace(raw)
		if id == "" {
			continue
		}

		// 1. Smart playlist (smart:<id>)
		if strings.HasPrefix(id, db.SmartPlaylistIDPrefix) {
			spID := strings.TrimPrefix(id, db.SmartPlaylistIDPrefix)
			sp, err := s.store.SmartPlaylists.Get(ctx, spID)
			if err != nil {
				return nil, nil, err
			}
			if sp != nil && (user.AdminRole || sp.Public || sp.UserID == user.ID) {
				list, err := s.store.SmartPlaylists.Evaluate(ctx, user.ID, sp, now)
				if err != nil {
					return nil, nil, err
				}
				appendTracks(list)
			}
			continue
		}

		// 2. Regular playlist
		if pl, err := s.store.Playlists.GetPlaylist(ctx, id); err != nil {
			return nil, nil, err
		} else if pl != nil {
			allowed, aErr := s.canReadPlaylist(ctx, user, pl)
			if aErr != nil {
				return nil, nil, aErr
			}
			if allowed {
				list, err := s.store.Playlists.GetPlaylistTracks(ctx, user.ID, pl.ID)
				if err != nil {
					return nil, nil, err
				}
				appendTracks(list)
			}
			continue
		}

		// 3. Album (tracks ordered by disc/track number, filtered to user's visible libraries)
		if al, err := s.store.Albums.GetAlbum(ctx, user.ID, id); err != nil {
			return nil, nil, err
		} else if al != nil {
			list, err := s.store.Tracks.GetTracksByAlbum(ctx, user.ID, al.ID)
			if err != nil {
				return nil, nil, err
			}
			appendTracks(list)
			continue
		}

		// 4. Artist (visible tracks in album/disc/track order)
		if ar, err := s.store.Artists.GetArtist(ctx, user.ID, id); err != nil {
			return nil, nil, err
		} else if ar != nil {
			list, err := s.store.Tracks.GetArtistTracksAlbumOrder(ctx, user.ID, ar.ID, 0)
			if err != nil {
				return nil, nil, err
			}
			appendTracks(list)
			continue
		}

		// 5. Individual media_file track (visibility verified)
		if tr, err := s.store.Tracks.GetTrack(ctx, user.ID, id); err != nil {
			return nil, nil, err
		} else if tr != nil {
			appendTracks([]*db.TrackModel{tr})
		}
	}

	return trackIDs, tracks, nil
}

func (s *Server) createShareHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)
	q := r.Form

	rawIDs := q["id"]
	if len(rawIDs) == 0 {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		return
	}
	desc := q.Get("description")

	var expires *time.Time
	if q.Has("expires") {
		ms, err := strconv.ParseInt(q.Get("expires"), 10, 64)
		if err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
			return
		}
		t := time.UnixMilli(ms)
		expires = &t
	}

	resolvedIDs, resolvedTracks, err := s.resolveShareTracks(ctx, user, rawIDs)
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	if len(resolvedIDs) == 0 {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
		return
	}

	pwHash, err := hashSharePasswordBcrypt(q.Get("password"))
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	id := subsonic.GenerateID()
	err = s.store.Interactions.CreateShare(ctx, user.ID, id, desc, pwHash, expires, resolvedIDs)
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	entries := make([]types.Child, 0, len(resolvedTracks))
	for _, t := range resolvedTracks {
		entries = append(entries, t.ToAPI())
	}
	sh := types.Share{
		ID:          id,
		URL:         s.sharePublicURLForRequest(r, id),
		Description: desc,
		Username:    user.Username,
		Created:     time.Now().Format(time.RFC3339),
		HasPassword: pwHash != "",
		Entry:       entries,
	}
	if expires != nil {
		sh.Expires = expires.Format(time.RFC3339)
	}
	resp := subsonic.NewResponse(nil)
	resp.Shares = &types.Shares{Share: []types.Share{sh}}
	s.respond(w, r, resp)
}

func (s *Server) updateShareHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)
	q := r.Form
	id := q.Get("id")
	if id == "" {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		return
	}
	desc := q.Get("description")

	sh, err := s.store.Interactions.GetShare(ctx, id)
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	if sh == nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
		return
	}
	if sh.UserID != user.ID && !user.AdminRole {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
		return
	}

	if !q.Has("description") {
		desc = sh.Description
	}

	var expires *time.Time
	if q.Has("expires") {
		ms, err := strconv.ParseInt(q.Get("expires"), 10, 64)
		if err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
			return
		}
		t := time.UnixMilli(ms)
		expires = &t
	}

	var pwHash *string
	if q.Has("password") {
		h, err := hashSharePasswordBcrypt(q.Get("password"))
		if err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
		pwHash = &h
	}

	if err := s.store.Interactions.UpdateShare(ctx, id, desc, pwHash, expires); err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	s.respondOK(w, r)
}

func (s *Server) deleteShareHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)
	id := r.Form.Get("id")
	if id == "" {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		return
	}
	sh, err := s.store.Interactions.GetShare(ctx, id)
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	if sh == nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
		return
	}
	if sh.UserID != user.ID && !user.AdminRole {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
		return
	}
	if err := s.store.Interactions.DeleteShare(ctx, id); err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	s.respondOK(w, r)
}
