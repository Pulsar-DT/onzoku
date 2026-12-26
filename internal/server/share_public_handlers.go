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
	"html"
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

type shareOGMeta struct {
	Title       string
	Description string
	Type        string
	Image       string
	URL         string
	SiteName    string
	TwitterCard string
}

type bufferedResponseWriter struct {
	header http.Header
	body   bytes.Buffer
	status int
}

func (b *bufferedResponseWriter) Header() http.Header {
	if b.header == nil {
		b.header = make(http.Header)
	}
	return b.header
}

func (b *bufferedResponseWriter) WriteHeader(code int) {
	if b.status == 0 {
		b.status = code
	}
}

func (b *bufferedResponseWriter) Write(p []byte) (int, error) {
	if b.status == 0 {
		b.status = http.StatusOK
	}
	return b.body.Write(p)
}

func sanitizeMetaValue(v string) string {
	v = strings.ReplaceAll(v, "\r", " ")
	v = strings.ReplaceAll(v, "\n", " ")
	v = strings.ReplaceAll(v, "\x00", "")
	return strings.TrimSpace(v)
}

func firstNonEmptyMeta(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

func formatShareDuration(seconds float64) string {
	total := int(seconds + 0.5)
	if total <= 0 {
		return ""
	}
	hours := total / 3600
	mins := (total % 3600) / 60
	secs := total % 60
	if hours > 0 {
		return fmt.Sprintf("%d:%02d:%02d", hours, mins, secs)
	}
	return fmt.Sprintf("%d:%02d", mins, secs)
}

func isAlbumShare(tracks []*db.TrackModel, kind string) bool {
	if len(tracks) == 0 {
		return false
	}
	if kind == "playlist" {
		return false
	}
	if kind == "album" {
		return true
	}
	if len(tracks) < 2 {
		return false
	}
	firstAlbumID := ""
	if tracks[0].AlbumID.Valid {
		firstAlbumID = strings.TrimSpace(tracks[0].AlbumID.String)
	}
	if firstAlbumID != "" {
		for _, t := range tracks[1:] {
			if !t.AlbumID.Valid || strings.TrimSpace(t.AlbumID.String) != firstAlbumID {
				return false
			}
		}
		return true
	}
	firstAlbum := strings.TrimSpace(tracks[0].Album)
	if firstAlbum == "" {
		return false
	}
	for _, t := range tracks[1:] {
		if strings.TrimSpace(t.Album) != firstAlbum {
			return false
		}
	}
	return true
}

func (s *Server) pickShareCoverID(ctx context.Context, userID string, tracks []*db.TrackModel, preferAlbum bool) string {
	if preferAlbum && len(tracks) > 0 && tracks[0].AlbumID.Valid && strings.TrimSpace(tracks[0].AlbumID.String) != "" {
		alID := "al-" + tracks[0].AlbumID.String
		if s.resolveCoverPath(ctx, userID, alID, "600") != "" {
			return alID
		}
	}
	for _, t := range tracks {
		if t == nil {
			continue
		}
		if t.EmbedArtPath != "" {
			return "mf-" + t.ID
		}
		if t.AlbumID.Valid && strings.TrimSpace(t.AlbumID.String) != "" {
			alID := "al-" + t.AlbumID.String
			if s.resolveCoverPath(ctx, userID, alID, "600") != "" {
				return alID
			}
		}
	}
	return ""
}

func (s *Server) loadShareTracks(ctx context.Context, sh *db.ShareModel) []*db.TrackModel {
	if sh == nil {
		return nil
	}
	fIDs, _ := s.store.Interactions.GetShareFiles(ctx, sh.ID)
	tracks := make([]*db.TrackModel, 0, len(fIDs))
	for _, id := range fIDs {
		if t, _ := s.store.Tracks.GetTrack(ctx, sh.UserID, id); t != nil {
			tracks = append(tracks, t)
		}
	}
	return tracks
}

func (s *Server) buildShareOGMeta(r *http.Request, shareID string, sh *db.ShareModel, tracks []*db.TrackModel) shareOGMeta {
	siteName := firstNonEmptyMeta(subsonic.ServerName, "Onzoku")
	baseURL := s.requestPublicBase(r)
	shareURL := baseURL + "/share/" + url.PathEscape(shareID)

	if sh == nil || (sh.Expires.Valid && sh.Expires.Time.Before(time.Now())) {
		return shareOGMeta{
			Title:       siteName + " Share",
			Description: "This share link is unavailable or has expired.",
			Type:        "website",
			URL:         shareURL,
			SiteName:    siteName,
			TwitterCard: "summary",
		}
	}

	if sh.Password != "" {
		return shareOGMeta{
			Title:       "Protected " + siteName + " Share",
			Description: "Enter the password to listen on " + siteName + ".",
			Type:        "website",
			URL:         shareURL,
			SiteName:    siteName,
			TwitterCard: "summary",
		}
	}

	kind := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("kind")))
	sharedBy := "Listen on " + siteName
	if owner := strings.TrimSpace(sh.UserName); owner != "" {
		sharedBy = "Shared by " + owner + " on " + siteName
	}

	meta := shareOGMeta{
		Type:     "website",
		URL:      shareURL,
		SiteName: siteName,
	}

	if len(tracks) == 0 {
		meta.Title = firstNonEmptyMeta(sh.Description, siteName+" Share")
		meta.Description = sharedBy
		meta.TwitterCard = "summary"
		return meta
	}

	var totalDuration float64
	for _, t := range tracks {
		if t != nil && t.Duration > 0 {
			totalDuration += t.Duration
		}
	}
	trackCountLabel := fmt.Sprintf("%d tracks", len(tracks))
	if len(tracks) == 1 {
		trackCountLabel = "1 track"
	}

	albumShare := isAlbumShare(tracks, kind)

	switch {
	case len(tracks) == 1 && !albumShare && kind != "playlist":
		t := tracks[0]
		artist := firstNonEmptyMeta(t.DisplayArtist, t.Artist, t.DisplayAlbumArtist, t.AlbumArtist)
		switch {
		case strings.TrimSpace(t.Title) != "" && artist != "":
			meta.Title = strings.TrimSpace(t.Title) + " — " + artist
		case strings.TrimSpace(t.Title) != "":
			meta.Title = strings.TrimSpace(t.Title)
		default:
			meta.Title = firstNonEmptyMeta(sh.Description, siteName+" Share")
		}
		meta.Type = "music.song"
		var parts []string
		if d := strings.TrimSpace(sh.Description); d != "" && d != strings.TrimSpace(t.Title) {
			parts = append(parts, d)
		}
		if al := strings.TrimSpace(t.Album); al != "" {
			parts = append(parts, al)
		}
		if dur := formatShareDuration(t.Duration); dur != "" {
			parts = append(parts, dur)
		}
		parts = append(parts, sharedBy)
		meta.Description = strings.Join(parts, " · ")

	case albumShare:
		t0 := tracks[0]
		albumName := strings.TrimSpace(t0.Album)
		albumArtist := firstNonEmptyMeta(t0.DisplayAlbumArtist, t0.AlbumArtist, t0.DisplayArtist, t0.Artist)
		switch {
		case albumName != "" && albumArtist != "":
			meta.Title = albumName + " — " + albumArtist
		case albumName != "":
			meta.Title = albumName
		default:
			meta.Title = firstNonEmptyMeta(sh.Description, siteName+" Share")
		}
		meta.Type = "music.album"
		var parts []string
		if d := strings.TrimSpace(sh.Description); d != "" && d != albumName {
			parts = append(parts, d)
		}
		parts = append(parts, trackCountLabel)
		if dur := formatShareDuration(totalDuration); dur != "" {
			parts = append(parts, dur)
		}
		if t0.Year > 0 {
			parts = append(parts, strconv.Itoa(t0.Year))
		}
		parts = append(parts, sharedBy)
		meta.Description = strings.Join(parts, " · ")

	default:
		if d := strings.TrimSpace(sh.Description); d != "" {
			meta.Title = d
		} else if owner := strings.TrimSpace(sh.UserName); owner != "" {
			meta.Title = "Playlist by " + owner
		} else {
			meta.Title = fmt.Sprintf("Shared Playlist (%s)", trackCountLabel)
		}
		meta.Type = "music.playlist"
		var parts []string
		parts = append(parts, trackCountLabel)
		if dur := formatShareDuration(totalDuration); dur != "" {
			parts = append(parts, dur)
		}
		seenArtists := make(map[string]struct{}, 3)
		var artists []string
		for _, t := range tracks {
			a := firstNonEmptyMeta(t.DisplayArtist, t.Artist)
			if a == "" {
				continue
			}
			key := strings.ToLower(a)
			if _, ok := seenArtists[key]; ok {
				continue
			}
			seenArtists[key] = struct{}{}
			artists = append(artists, a)
			if len(artists) == 3 {
				break
			}
		}
		if len(artists) > 0 {
			parts = append(parts, "Featuring "+strings.Join(artists, ", "))
		}
		parts = append(parts, sharedBy)
		meta.Description = strings.Join(parts, " · ")
	}

	if coverID := s.pickShareCoverID(r.Context(), sh.UserID, tracks, albumShare); coverID != "" {
		meta.Image = baseURL + "/rest/publicCover.view?share=" + url.QueryEscape(sh.ID) + "&id=" + url.QueryEscape(coverID) + "&size=600"
		meta.TwitterCard = "summary_large_image"
	} else {
		meta.TwitterCard = "summary"
	}

	return meta
}

func renderShareMetaTags(m shareOGMeta) string {
	var b strings.Builder
	writeProp := func(prop, val string) {
		val = sanitizeMetaValue(val)
		if val == "" {
			return
		}
		b.WriteString(`<meta property="`)
		b.WriteString(prop)
		b.WriteString(`" content="`)
		b.WriteString(html.EscapeString(val))
		b.WriteString("\">\n")
	}
	writeName := func(name, val string) {
		val = sanitizeMetaValue(val)
		if val == "" {
			return
		}
		b.WriteString(`<meta name="`)
		b.WriteString(name)
		b.WriteString(`" content="`)
		b.WriteString(html.EscapeString(val))
		b.WriteString("\">\n")
	}

	card := m.TwitterCard
	if card == "" {
		if m.Image != "" {
			card = "summary_large_image"
		} else {
			card = "summary"
		}
	}

	writeProp("og:title", m.Title)
	writeProp("og:description", m.Description)
	writeProp("og:type", m.Type)
	writeProp("og:image", m.Image)
	writeProp("og:url", m.URL)
	writeProp("og:site_name", m.SiteName)
	writeName("twitter:card", card)
	writeName("twitter:title", m.Title)
	writeName("twitter:description", m.Description)
	writeName("twitter:image", m.Image)
	return b.String()
}

func injectShareMetaTags(rawHTML []byte, metaBlock string) []byte {
	if metaBlock == "" {
		return rawHTML
	}
	lower := bytes.ToLower(rawHTML)
	if idx := bytes.Index(lower, []byte("</head>")); idx != -1 {
		var out bytes.Buffer
		out.Grow(len(rawHTML) + len(metaBlock))
		out.Write(rawHTML[:idx])
		out.WriteString(metaBlock)
		out.Write(rawHTML[idx:])
		return out.Bytes()
	}
	if idx := bytes.Index(lower, []byte("<html")); idx != -1 {
		if gt := bytes.IndexByte(rawHTML[idx:], '>'); gt != -1 {
			insertAt := idx + gt + 1
			var out bytes.Buffer
			out.Grow(len(rawHTML) + len(metaBlock) + len("<head>\n</head>"))
			out.Write(rawHTML[:insertAt])
			out.WriteString("<head>\n")
			out.WriteString(metaBlock)
			out.WriteString("</head>")
			out.Write(rawHTML[insertAt:])
			return out.Bytes()
		}
	}
	var out bytes.Buffer
	out.Grow(len(rawHTML) + len(metaBlock))
	out.WriteString(metaBlock)
	out.Write(rawHTML)
	return out.Bytes()
}

func (s *Server) serveShareSPAWithOG(w http.ResponseWriter, r *http.Request, shareID string) bool {
	spaReq := r.Clone(r.Context())
	spaReq.Method = http.MethodGet
	spaReq.Header = r.Header.Clone()
	spaReq.Header.Del("Accept-Encoding")
	spaReq.Header.Del("If-None-Match")
	spaReq.Header.Del("If-Modified-Since")
	spaReq.Header.Del("Range")

	bufW := &bufferedResponseWriter{}
	if !webclient.ServeShareSPA(bufW, spaReq, s.config.WebDir) {
		return false
	}

	sh, err := s.store.Interactions.GetShare(r.Context(), shareID)
	var tracks []*db.TrackModel
	if err == nil && sh != nil && (!sh.Expires.Valid || !sh.Expires.Time.Before(time.Now())) && sh.Password == "" {
		tracks = s.loadShareTracks(r.Context(), sh)
	}
	var activeShare *db.ShareModel
	if err == nil {
		activeShare = sh
	}

	meta := s.buildShareOGMeta(r, shareID, activeShare, tracks)
	body := injectShareMetaTags(bufW.body.Bytes(), renderShareMetaTags(meta))

	for k, vals := range bufW.header {
		switch http.CanonicalHeaderKey(k) {
		case "Content-Length", "Etag", "Content-Encoding":
			continue
		}
		for _, v := range vals {
			w.Header().Add(k, v)
		}
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if activeShare != nil && activeShare.Password != "" {
		w.Header().Set("Cache-Control", "private, no-store")
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))

	status := bufW.status
	if status == 0 {
		status = http.StatusOK
	}
	w.WriteHeader(status)
	if r.Method != http.MethodHead {
		_, _ = w.Write(body)
	}
	return true
}

func (s *Server) writeShareNotFoundHTML(w http.ResponseWriter, r *http.Request, shareID string) {
	meta := s.buildShareOGMeta(r, shareID, nil, nil)
	metaTags := renderShareMetaTags(meta)
	var body bytes.Buffer
	body.WriteString("<!doctype html>\n<html lang=\"en\">\n<head>\n<meta charset=\"utf-8\">\n<meta name=\"viewport\" content=\"width=device-width, initial-scale=1\">\n<title>")
	body.WriteString(html.EscapeString(meta.Title))
	body.WriteString("</title>\n")
	body.WriteString(metaTags)
	body.WriteString("</head>\n<body>\n<p>share not found or expired</p>\n</body>\n</html>\n")

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Length", strconv.Itoa(body.Len()))
	w.WriteHeader(http.StatusNotFound)
	if r.Method != http.MethodHead {
		_, _ = w.Write(body.Bytes())
	}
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
		s.serveShareSPAWithOG(w, r, shareID) {
		return
	}

	w.Header().Set("Content-Security-Policy", uiContentSecurityPolicy)

	sh, err := s.store.Interactions.GetShare(r.Context(), shareID)
	if err != nil || sh == nil || (sh.Expires.Valid && sh.Expires.Time.Before(time.Now())) {
		s.writeShareNotFoundHTML(w, r, shareID)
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

	var tracks []*db.TrackModel
	if unlocked {
		tracks = s.loadShareTracks(r.Context(), sh)
		data.Entries = make([]sharePageEntry, 0, len(tracks))
		for _, t := range tracks {
			cover := ""
			if t.EmbedArtPath != "" {
				cover = data.CoverBase + "&id=mf-" + url.QueryEscape(t.ID)
			}
			data.Entries = append(data.Entries, sharePageEntry{
				Title:    t.Title,
				Duration: int(t.Duration),
				Stream:   data.StreamBase + "&id=" + url.QueryEscape(t.ID),
				Cover:    cover,
			})
		}
	}

	var pageBuf bytes.Buffer
	if err := sharePageTmpl.Execute(&pageBuf, data); err != nil {
		s.log.Debug("share page render", "share", sh.ID, "err", err)
		return
	}
	meta := s.buildShareOGMeta(r, sh.ID, sh, tracks)
	body := injectShareMetaTags(pageBuf.Bytes(), renderShareMetaTags(meta))

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	if r.Method != http.MethodHead {
		_, _ = w.Write(body)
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
	s.ensureTrackLyrics(ctx, sh.UserID, track)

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
