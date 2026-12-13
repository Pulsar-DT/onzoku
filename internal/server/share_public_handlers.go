package server

import (
	"context"
	_ "embed"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/rapidfuge/onzoku/internal/db"
	"github.com/rapidfuge/onzoku/internal/subsonic"
	"github.com/rapidfuge/onzoku/internal/types"
	"github.com/rapidfuge/onzoku/internal/webclient"
)

//go:embed share_page.html
var sharePageTmplRaw string

var sharePageTmpl = template.Must(template.New("share").Parse(sharePageTmplRaw))

type sharePageData struct {
	ShareID     string
	Description string
	Owner       string
	Expires     string
	HasPassword bool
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
	shareID := r.URL.Path[len("/share/"):]
	if shareID == "" || shareID == "/" {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	if (r.Method == http.MethodGet || r.Method == http.MethodHead) &&
		webclient.ServeShareSPA(w, r, s.config.WebDir) {
		return
	}
	pass := r.FormValue("pass")

	sh, err := s.store.Interactions.GetShare(r.Context(), shareID)
	if err != nil || sh == nil || (sh.Expires.Valid && sh.Expires.Time.Before(time.Now())) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte("share not found or expired\n"))
		return
	}

	badPass := false
	if sh.Password != "" && !verifySharePassword(sh.Password, pass) {
		badPass = true
	}

	base := s.requestPublicBase(r)
	data := sharePageData{
		ShareID:     sh.ID,
		Description: sh.Description,
		Owner:       sh.UserName,
		HasPassword: sh.Password != "",
		PasswordBad: badPass,
		StreamBase:  base + "/rest/shareStream.view?shareId=" + sh.ID,
		CoverBase:   base + "/rest/publicCover.view?share=" + sh.ID,
	}
	if sh.Expires.Valid {
		data.Expires = sh.Expires.Time.Format(time.RFC3339)
	}

	if !badPass {
		fIDs, _ := s.store.Interactions.GetShareFiles(r.Context(), sh.ID)
		data.Entries = make([]sharePageEntry, 0, len(fIDs))
		for _, id := range fIDs {
			if t, _ := s.store.Tracks.GetTrack(r.Context(), sh.UserID, id); t != nil {
				cover := ""
				if t.EmbedArtPath != "" {
					cover = data.CoverBase + "&id=mf-" + id
					if sh.Password != "" && pass != "" {
						cover += "&pass=" + url.QueryEscape(pass)
					}
				}
				data.Entries = append(data.Entries, sharePageEntry{
					Title:    t.Title,
					Duration: int(t.Duration / 1000),
					Stream:   data.StreamBase + "&id=" + id,
					Cover:    cover,
				})
			}
		}
	}

	if sh.Password != "" && pass != "" {
		data.StreamBase = data.StreamBase + "&pass=" + url.QueryEscape(pass)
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
	if !verifySharePassword(sh.Password, pass) {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		return nil, false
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
	size := r.Form.Get("size")

	var path string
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
		path = s.resolveCoverPath(ctx, cs.UserID, id, size)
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
		if !verifySharePassword(sh.Password, r.Form.Get("pass")) {
			s.publicCoverError(w, http.StatusBadRequest, "wrong password\n")
			return
		}
		path = s.publicCoverPath(ctx, sh, id, size)
	}

	if path == "" || !s.fileExists(path) {
		s.publicCoverError(w, http.StatusNotFound, "cover not found\n")
		return
	}

	cacheKey := fmt.Sprintf("pub:%s:%s", id, size)
	if data, ok := s.cache.Images.Get(cacheKey); ok {
		s.writePublicCover(w, data)
		return
	}
	if n, err := strconv.Atoi(size); err == nil && n > 0 {
		if resized, ok := s.resizePublicCover(id, n, path); ok {
			s.cache.Images.Set(cacheKey, resized)
			s.writePublicCover(w, resized)
			return
		}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		s.publicCoverError(w, http.StatusInternalServerError, "cover read failed\n")
		return
	}
	s.cache.Images.Set(cacheKey, data)
	s.writePublicCover(w, data)
}

func (s *Server) publicCoverPath(ctx context.Context, sh *db.ShareModel, id, size string) string {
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

func (s *Server) writePublicCover(w http.ResponseWriter, data []byte) {
	w.Header().Set("Content-Type", http.DetectContentType(data))
	w.Header().Set("Cache-Control", "public, max-age=86400")
	_, _ = w.Write(data)
}

func (s *Server) publicCoverError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(msg))
}

func publicCoverExt(contentType string) string {
	switch contentType {
	case "image/png":
		return "png"
	case "image/gif":
		return "gif"
	case "image/webp":
		return "webp"
	case "image/bmp":
		return "bmp"
	}
	return "jpg"
}

func (s *Server) resizePublicCover(id string, size int, src string) ([]byte, bool) {
	if !s.transcoder.ffmpegReady() {
		return nil, false
	}
	orig, err := os.ReadFile(src)
	if err != nil {
		return nil, false
	}
	dir := filepath.Join(s.config.DataDir, "cache", "public_covers")
	ext := publicCoverExt(http.DetectContentType(orig))
	dst := filepath.Join(dir, fmt.Sprintf("%s_%d.%s", id, size, ext))
	if data, err := os.ReadFile(dst); err == nil && len(data) > 0 {
		return data, true
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, false
	}
	tmp := filepath.Join(dir, fmt.Sprintf(".%s_%d.%s", id, size, ext))
	args := []string{"-hide_banner", "-loglevel", "error", "-i", src,
		"-vf", fmt.Sprintf("scale=%d:%d", size, size), "-y", tmp}
	if out, err := exec.Command(s.transcoder.ffmpeg, args...).CombinedOutput(); err != nil {
		s.log.Warn("public cover: resize", "id", id, "size", size, "err", err,
			"stderr", strings.TrimSpace(string(out)))
		_ = os.Remove(tmp)
		return nil, false
	}
	if err := os.Rename(tmp, dst); err != nil {
		_ = os.Remove(tmp)
		return nil, false
	}
	data, err := os.ReadFile(dst)
	if err != nil || len(data) == 0 {
		return nil, false
	}
	return data, true
}
