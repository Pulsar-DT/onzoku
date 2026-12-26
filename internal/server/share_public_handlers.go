package server

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	_ "embed"
	"encoding/hex"
	"fmt"
	"html/template"
	"image"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pulsar-dt/onzoku/internal/db"
	"github.com/pulsar-dt/onzoku/internal/subsonic"
	"github.com/pulsar-dt/onzoku/internal/types"
	"github.com/pulsar-dt/onzoku/internal/webclient"
)

const (
	maxPublicCoverDim    = 8192
	maxPublicCoverPixels = 64_000_000
)

var (
	fallbackShareSecretOnce sync.Once
	fallbackShareSecret     []byte
)

func (s *Server) shareCookieSecret() []byte {
	if s != nil && s.config != nil && s.config.MasterKey != "" {
		sum := sha256.Sum256([]byte("onzoku-share-cookie:" + s.config.MasterKey))
		return sum[:]
	}
	if mk := subsonic.MasterKey(); len(mk) > 0 {
		h := sha256.New()
		_, _ = h.Write([]byte("onzoku-share-cookie:"))
		_, _ = h.Write(mk)
		return h.Sum(nil)
	}
	fallbackShareSecretOnce.Do(func() {
		b := make([]byte, 32)
		_, _ = rand.Read(b)
		fallbackShareSecret = b
	})
	return fallbackShareSecret
}

func shareCookieName(shareID string) string {
	return "onzoku_share_" + shareID
}

func (s *Server) shareCookieToken(sh *db.ShareModel) string {
	mac := hmac.New(sha256.New, s.shareCookieSecret())
	_, _ = mac.Write([]byte(sh.ID))
	_, _ = mac.Write([]byte{0})
	_, _ = mac.Write([]byte(sh.Password))
	return hex.EncodeToString(mac.Sum(nil))
}

func (s *Server) hasValidShareCookie(r *http.Request, sh *db.ShareModel) bool {
	if r == nil || sh == nil || sh.Password == "" {
		return false
	}
	c, err := r.Cookie(shareCookieName(sh.ID))
	if err != nil || c == nil || c.Value == "" {
		return false
	}
	want := s.shareCookieToken(sh)
	return subtle.ConstantTimeCompare([]byte(c.Value), []byte(want)) == 1
}

func (s *Server) setShareCookie(w http.ResponseWriter, r *http.Request, sh *db.ShareModel) {
	c := &http.Cookie{
		Name:     shareCookieName(sh.ID),
		Value:    s.shareCookieToken(sh),
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   s.requestIsHTTPS(r),
	}
	if sh.Expires.Valid {
		c.Expires = sh.Expires.Time
	}
	http.SetCookie(w, c)
}

func isValidPublicCoverID(id string) bool {
	if id == "" || id == "." || id == ".." {
		return false
	}
	if strings.ContainsAny(id, "/\\") || strings.Contains(id, "..") || strings.ContainsRune(id, 0) {
		return false
	}
	return true
}

//go:embed share_page.html
var sharePageTmplRaw string

var sharePageTmpl = template.Must(template.New("share").Parse(sharePageTmplRaw))

type sharePageData struct {
	ShareID     string
	KikiteURL   template.URL
	Description string
	Owner       string
	Expires     string
	HasPassword bool
	Unlocked    bool
	PasswordBad bool
	Entries     []sharePageEntry
	StreamBase  string
	CoverBase   string
}

type sharePageEntry struct {
	Title    string
	Duration int
	Stream   string
	Cover    string
}

func (s *Server) sharePageHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Referrer-Policy", "no-referrer")

	shareID := strings.TrimPrefix(r.URL.Path, "/share/")
	if shareID == "" || shareID == "/" {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead && r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if (r.Method == http.MethodGet || r.Method == http.MethodHead) &&
		webclient.ServeShareSPA(w, r, s.config.WebDir) {
		return
	}

	w.Header().Set("Content-Security-Policy", uiContentSecurityPolicy)

	sh, err := s.store.Interactions.GetShare(r.Context(), shareID)
	if err != nil || sh == nil || (sh.Expires.Valid && sh.Expires.Time.Before(time.Now())) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte("share not found or expired\n"))
		return
	}

	unlocked := sh.Password == ""
	badPass := false

	if sh.Password != "" {
		key := s.sharePassRateKey(r, sh.ID)
		if r.Method == http.MethodPost {
			_ = r.ParseForm()
			pass := r.PostForm.Get("pass")
			if !sharePassLimiter.allow(key, time.Now()) {
				w.Header().Set("Content-Type", "text/plain; charset=utf-8")
				w.Header().Set("Retry-After", strconv.Itoa(int(sharePassWindow.Seconds())))
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = w.Write([]byte("too many password attempts\n"))
				return
			}
			if verifySharePassword(sh.Password, pass) {
				sharePassLimiter.reset(key)
				s.setShareCookie(w, r, sh)
				http.Redirect(w, r, "/share/"+sh.ID, http.StatusSeeOther)
				return
			}
			sharePassLimiter.recordFailure(key, time.Now())
			badPass = true
		} else if s.hasValidShareCookie(r, sh) {
			unlocked = true
		} else if pass := r.URL.Query().Get("pass"); pass != "" {
			if !sharePassLimiter.allow(key, time.Now()) {
				w.Header().Set("Content-Type", "text/plain; charset=utf-8")
				w.Header().Set("Retry-After", strconv.Itoa(int(sharePassWindow.Seconds())))
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = w.Write([]byte("too many password attempts\n"))
				return
			}
			if verifySharePassword(sh.Password, pass) {
				sharePassLimiter.reset(key)
				s.setShareCookie(w, r, sh)
				http.Redirect(w, r, "/share/"+sh.ID, http.StatusSeeOther)
				return
			}
			sharePassLimiter.recordFailure(key, time.Now())
			badPass = true
		}
	}

	data := sharePageData{
		ShareID:     sh.ID,
		KikiteURL:   template.URL("kikite://share/" + url.PathEscape(sh.ID)),
		Description: sh.Description,
		Owner:       sh.UserName,
		HasPassword: sh.Password != "",
		Unlocked:    unlocked,
		PasswordBad: badPass,
		StreamBase:  "/rest/shareStream.view?shareId=" + url.QueryEscape(sh.ID),
		CoverBase:   "/rest/publicCover.view?share=" + url.QueryEscape(sh.ID),
	}
	if sh.Expires.Valid {
		data.Expires = sh.Expires.Time.Format(time.RFC3339)
	}

	if unlocked {
		fIDs, _ := s.store.Interactions.GetShareFiles(r.Context(), sh.ID)
		data.Entries = make([]sharePageEntry, 0, len(fIDs))
		for _, id := range fIDs {
			if t, _ := s.store.Tracks.GetTrack(r.Context(), sh.UserID, id); t != nil {
				cover := ""
				if t.EmbedArtPath != "" {
					cover = data.CoverBase + "&id=mf-" + url.QueryEscape(id)
				}
				data.Entries = append(data.Entries, sharePageEntry{
					Title:    t.Title,
					Duration: int(t.Duration),
					Stream:   data.StreamBase + "&id=" + url.QueryEscape(id),
					Cover:    cover,
				})
			}
		}
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := sharePageTmpl.Execute(w, data); err != nil {
		s.log.Debug("share page render", "share", sh.ID, "err", err)
	}
}

func (s *Server) shareGate(w http.ResponseWriter, r *http.Request, shareID, pass string) (*db.ShareModel, bool) {
	ctx := r.Context()
	sh, err := s.store.Interactions.GetShare(ctx, shareID)
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return nil, false
	}
	if sh == nil || (sh.Expires.Valid && sh.Expires.Time.Before(time.Now())) {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
		return nil, false
	}
	if sh.Password != "" && s.hasValidShareCookie(r, sh) {
		return sh, true
	}
	key := s.sharePassRateKey(r, sh.ID)
	if sh.Password != "" && !sharePassLimiter.allow(key, time.Now()) {
		w.Header().Set("Retry-After", strconv.Itoa(int(sharePassWindow.Seconds())))
		w.WriteHeader(http.StatusTooManyRequests)
		return nil, false
	}
	if !verifySharePassword(sh.Password, pass) {
		if sh.Password != "" {
			sharePassLimiter.recordFailure(key, time.Now())
		}
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		return nil, false
	}
	if sh.Password != "" {
		sharePassLimiter.reset(key)
	}
	return sh, true
}

func (s *Server) getShareViewHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if err := r.ParseForm(); err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	shareID := r.Form.Get("shareId")
	if shareID == "" {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		return
	}
	sh, ok := s.shareGate(w, r, shareID, r.Form.Get("pass"))
	if !ok {
		return
	}

	if s.noteShareVisit(sh.ID) {
		if err := s.store.Interactions.TouchShareVisit(ctx, sh.ID, time.Now()); err != nil {
			s.log.Debug("share visit touch", "share", sh.ID, "err", err)
		}
	}

	fIDs, _ := s.store.Interactions.GetShareFiles(ctx, shareID)
	entries := make([]types.Child, 0, len(fIDs))
	for _, id := range fIDs {
		if t, _ := s.store.Tracks.GetTrack(ctx, sh.UserID, id); t != nil {
			entries = append(entries, t.ToAPI())
		}
	}

	api := sh.ToAPI(entries)
	api.URL = s.sharePublicURLForRequest(r, sh.ID)

	resp := subsonic.NewResponse(nil)
	resp.Share = &api
	s.respond(w, r, resp)
}

func (s *Server) shareStreamViewHandler(w http.ResponseWriter, r *http.Request) {
	s.activeStreams.Add(1)
	defer s.activeStreams.Add(-1)

	ctx := r.Context()
	if err := r.ParseForm(); err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	shareID := r.Form.Get("shareId")
	if shareID == "" {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		return
	}
	trackID := r.Form.Get("id")
	if trackID == "" {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		return
	}
	sh, ok := s.shareGate(w, r, shareID, r.Form.Get("pass"))
	if !ok {
		return
	}

	files, _ := s.store.Interactions.GetShareFiles(ctx, shareID)
	inShare := false
	for _, id := range files {
		if id == trackID {
			inShare = true
			break
		}
	}
	if !inShare {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
		return
	}

	track, err := s.store.Tracks.GetTrack(ctx, sh.UserID, trackID)
	if err != nil || track == nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
		return
	}

	owner := &types.User{ID: sh.UserID, StreamRole: true}
	s.serveMedia(w, r, ctx, owner, track, false)
}

func (s *Server) shareLyricsViewHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if err := r.ParseForm(); err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	shareID := r.Form.Get("shareId")
	trackID := r.Form.Get("id")
	if shareID == "" || trackID == "" {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		return
	}
	sh, ok := s.shareGate(w, r, shareID, r.Form.Get("pass"))
	if !ok {
		return
	}

	files, _ := s.store.Interactions.GetShareFiles(ctx, shareID)
	inShare := false
	for _, id := range files {
		if id == trackID {
			inShare = true
			break
		}
	}
	if !inShare {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
		return
	}

	track, err := s.store.Tracks.GetTrack(ctx, sh.UserID, trackID)
	if err != nil || track == nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
		return
	}

	response := subsonic.NewResponse(nil)
	response.LyricsList = &types.LyricsList{}
	enhanced := r.Form.Get("enhanced") == "true"
	skipStored := r.Form.Get("enhancedSource") == "provider"
	if text, file, ttml, src := s.resolveLyrics(ctx, track.Artist, track.Title, track.Album, track, enhanced, skipStored); text != "" {
		response.LyricsList.StructuredLyrics = []types.StructuredLyrics{
			*buildStructuredLyrics(track, text, file, ttml, enhanced, src),
		}
	}
	s.respond(w, r, response)
}

func (s *Server) publicCoverViewHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if err := r.ParseForm(); err != nil {
		s.publicCoverError(w, http.StatusBadRequest, "bad request\n")
		return
	}
	shareID := r.Form.Get("share")
	token := r.Form.Get("token")
	id := r.Form.Get("id")
	reqSize, sizeKey := parseCoverSize(r.Form.Get("size"))

	if id != "" && !isValidPublicCoverID(id) {
		s.publicCoverError(w, http.StatusBadRequest, "invalid id\n")
		return
	}

	var path string
	privateCache := false
	if token != "" && shareID == "" {
		if id == "" {
			s.publicCoverError(w, http.StatusBadRequest, "missing id\n")
			return
		}
		cs, err := s.store.Interactions.GetCoverShareByToken(ctx, token)
		if err != nil {
			s.publicCoverError(w, http.StatusInternalServerError, "cover share lookup failed\n")
			return
		}
		if cs == nil || cs.CoverID != id {
			s.publicCoverError(w, http.StatusNotFound, "cover not found\n")
			return
		}
		if localSessionID, remoteTrackID, ok := parseFederatedTrackID(id); ok {
			if s.federatedSessions == nil {
				s.publicCoverError(w, http.StatusNotFound, "cover not found\n")
				return
			}
			imgData, _, ferr := s.federatedSessions.EnsureCoverArt(ctx, localSessionID, remoteTrackID, reqSize)
			if ferr != nil || len(imgData) == 0 {
				s.publicCoverError(w, http.StatusNotFound, "cover not found\n")
				return
			}
			s.writePublicCover(w, r, imgData, false)
			return
		}
		path = s.resolveCoverPath(ctx, cs.UserID, id, sizeKey)
	} else {
		if shareID == "" || id == "" {
			s.publicCoverError(w, http.StatusBadRequest, "missing share or id\n")
			return
		}
		sh, err := s.store.Interactions.GetShare(ctx, shareID)
		if err != nil {
			s.publicCoverError(w, http.StatusInternalServerError, "share lookup failed\n")
			return
		}
		if sh == nil || (sh.Expires.Valid && sh.Expires.Time.Before(time.Now())) {
			s.publicCoverError(w, http.StatusNotFound, "share not found or expired\n")
			return
		}
		privateCache = sh.Password != ""
		if sh.Password != "" && !s.hasValidShareCookie(r, sh) {
			key := s.sharePassRateKey(r, sh.ID)
			if !sharePassLimiter.allow(key, time.Now()) {
				w.Header().Set("Retry-After", strconv.Itoa(int(sharePassWindow.Seconds())))
				s.publicCoverError(w, http.StatusTooManyRequests, "too many password attempts\n")
				return
			}
			if !verifySharePassword(sh.Password, r.Form.Get("pass")) {
				sharePassLimiter.recordFailure(key, time.Now())
				s.publicCoverError(w, http.StatusBadRequest, "wrong password\n")
				return
			}
			sharePassLimiter.reset(key)
		}
		path = s.publicCoverPath(ctx, sh, id, sizeKey)
	}

	if path == "" || !s.fileExists(path) {
		s.publicCoverError(w, http.StatusNotFound, "cover not found\n")
		return
	}

	fp, statErr := coverFileFingerprint(path)
	if statErr != nil {
		s.publicCoverError(w, http.StatusNotFound, "cover not found\n")
		return
	}

	cacheKey := fmt.Sprintf("pub:%s:%s:%s", id, sizeKey, fp)
	if data, ok := s.cache.Images.Get(cacheKey); ok {
		s.writePublicCover(w, r, data, privateCache)
		return
	}

	flightKey := fmt.Sprintf("%p:%s:%s", s, cacheKey, path)
	v, err, _ := coverArtFlight.Do(flightKey, func() (any, error) {
		if data, ok := s.cache.Images.Get(cacheKey); ok {
			return data, nil
		}
		orig, readErr := os.ReadFile(path)
		if readErr != nil {
			return nil, readErr
		}
		if len(orig) == 0 {
			return nil, os.ErrNotExist
		}
		data := orig
		if reqSize > 0 {
			if resized, ok := resizePublicCoverData(orig, reqSize); ok {
				data = resized
			}
		}
		if len(data) == 0 {
			return nil, os.ErrNotExist
		}
		s.cache.Images.Set(cacheKey, data)
		return data, nil
	})
	if err != nil {
		if os.IsNotExist(err) {
			s.publicCoverError(w, http.StatusNotFound, "cover not found\n")
			return
		}
		s.publicCoverError(w, http.StatusInternalServerError, "cover read failed\n")
		return
	}
	data, _ := v.([]byte)
	s.writePublicCover(w, r, data, privateCache)
}

func (s *Server) publicCoverPath(ctx context.Context, sh *db.ShareModel, id, size string) string {
	if !isValidPublicCoverID(id) {
		return ""
	}
	fIDs, _ := s.store.Interactions.GetShareFiles(ctx, sh.ID)
	if len(fIDs) == 0 {
		return ""
	}
	if strings.HasPrefix(id, "mf-") {
		tid := strings.TrimPrefix(id, "mf-")
		if idx := strings.Index(tid, "_"); idx != -1 {
			tid = tid[:idx]
		}
		for _, fid := range fIDs {
			if fid == tid {
				return s.resolveCoverPath(ctx, sh.UserID, id, size)
			}
		}
		return ""
	}

	var wantAlbum, wantArtist string
	if m := discCoverID.FindStringSubmatch(id); m != nil {
		wantAlbum = strings.TrimPrefix(m[1], "al-")
	} else if strings.HasPrefix(id, "al-") {
		wantAlbum = strings.TrimPrefix(id, "al-")
		if idx := strings.Index(wantAlbum, "_"); idx != -1 {
			wantAlbum = wantAlbum[:idx]
		}
	} else if strings.HasPrefix(id, "ar-") {
		wantArtist = strings.TrimPrefix(id, "ar-")
		if idx := strings.Index(wantArtist, "_"); idx != -1 {
			wantArtist = wantArtist[:idx]
		}
	} else {
		return ""
	}
	for _, fid := range fIDs {
		t, err := s.store.Tracks.GetTrack(ctx, sh.UserID, fid)
		if err != nil || t == nil {
			continue
		}
		if (wantAlbum != "" && t.AlbumID.Valid && t.AlbumID.String == wantAlbum) ||
			(wantArtist != "" && t.ArtistID.Valid && t.ArtistID.String == wantArtist) {
			return s.resolveCoverPath(ctx, sh.UserID, id, size)
		}
	}
	return ""
}

func (s *Server) writePublicCover(w http.ResponseWriter, r *http.Request, data []byte, privateCache bool) {
	w.Header().Set("Content-Type", safeCoverContentType(data))
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.Header().Set("Content-Security-Policy", "sandbox")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if privateCache {
		w.Header().Set("Cache-Control", "private, no-store")
	} else {
		w.Header().Set("Cache-Control", "public, max-age=86400")
	}
	if r != nil && r.Method == http.MethodHead {
		w.WriteHeader(http.StatusOK)
		return
	}
	_, _ = w.Write(data)
}

func (s *Server) publicCoverError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(msg))
}

func resizePublicCoverData(orig []byte, size int) ([]byte, bool) {
	if len(orig) == 0 {
		return nil, false
	}
	if size < minCoverSize {
		size = minCoverSize
	} else if size > maxCoverSize {
		size = maxCoverSize
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(orig))
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 ||
		cfg.Width > maxPublicCoverDim || cfg.Height > maxPublicCoverDim ||
		int64(cfg.Width)*int64(cfg.Height) > maxPublicCoverPixels {
		return nil, false
	}

	resized := resizeCoverImage(orig, size)
	if len(resized) == 0 {
		return nil, false
	}
	return resized, true
}
