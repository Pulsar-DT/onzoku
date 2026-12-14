package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/pulsar-dt/onzoku/internal/db"
	"github.com/pulsar-dt/onzoku/internal/subsonic"
)

const sidecarLyricFileExt = ".lyricsfile.yaml"

type sidecarLyrics struct {
	LRCPath       string
	LRC           string
	LyricFilePath string
	LyricFile     string
	HasWordSync   bool
}

func (sc sidecarLyrics) hasLRC() bool {
	return strings.TrimSpace(sc.LRC) != ""
}

func (sc sidecarLyrics) found() bool {
	return sc.hasLRC() || strings.TrimSpace(sc.LyricFile) != ""
}

func (sc sidecarLyrics) text() string {
	if strings.TrimSpace(sc.LRC) != "" {
		return sc.LRC
	}
	if strings.TrimSpace(sc.LyricFile) != "" {
		return lrcFromLyricFile(sc.LyricFile)
	}
	return ""
}

func (sc sidecarLyrics) primaryPath() string {
	if sc.LRCPath != "" {
		return sc.LRCPath
	}
	return sc.LyricFilePath
}

func (sc sidecarLyrics) rank() int {
	if !sc.found() {
		return -1
	}
	text := strings.TrimSpace(sc.text())
	if text == "" {
		return -1
	}
	if sc.HasWordSync {
		return 2
	}
	if hasLRC(text) {
		return 1
	}
	return 0
}

func sidecarBase(audioPath string) string {
	ext := filepath.Ext(audioPath)
	if ext == "" {
		return audioPath
	}
	return strings.TrimSuffix(audioPath, ext)
}

func sidecarLRCPath(audioPath string) string {
	if audioPath == "" {
		return ""
	}
	return sidecarBase(audioPath) + ".lrc"
}

func sidecarLyricFilePath(audioPath string) string {
	if audioPath == "" {
		return ""
	}
	return sidecarBase(audioPath) + sidecarLyricFileExt
}

func sidecarCandidatePaths(audioPath, suffix string) []string {
	if audioPath == "" {
		return nil
	}
	legacy := audioPath + suffix
	ext := filepath.Ext(audioPath)
	if ext == "" {
		return []string{legacy}
	}
	stem := strings.TrimSuffix(audioPath, ext) + suffix
	if stem == legacy {
		return []string{legacy}
	}
	return []string{stem, legacy}
}

func findSidecarFileWithSuffix(audioPath, suffix string) string {
	cands := sidecarCandidatePaths(audioPath, suffix)
	for _, p := range cands {
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p
		}
	}
	dir := filepath.Dir(audioPath)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	lowSuffix := strings.ToLower(suffix)
	byLower := make(map[string]string)
	for _, en := range entries {
		if en.IsDir() {
			continue
		}
		name := en.Name()
		low := strings.ToLower(name)
		if !strings.HasSuffix(low, lowSuffix) {
			continue
		}
		if cur, exists := byLower[low]; !exists || name < cur {
			byLower[low] = name
		}
	}
	for _, p := range cands {
		if name, found := byLower[strings.ToLower(filepath.Base(p))]; found {
			return filepath.Join(dir, name)
		}
	}
	return ""
}

func findSidecarLRCPath(audioPath string) string {
	return findSidecarFileWithSuffix(audioPath, ".lrc")
}

func findSidecarLyricFilePath(audioPath string) string {
	return findSidecarFileWithSuffix(audioPath, sidecarLyricFileExt)
}

func readSidecarLyrics(audioPath string) sidecarLyrics {
	if audioPath == "" {
		return sidecarLyrics{}
	}
	var sc sidecarLyrics
	if p := findSidecarLRCPath(audioPath); p != "" {
		if b, err := os.ReadFile(p); err == nil {
			sc.LRCPath = p
			sc.LRC = strings.TrimPrefix(string(b), "\uFEFF")
		}
	}
	if p := findSidecarLyricFilePath(audioPath); p != "" {
		if b, err := os.ReadFile(p); err == nil {
			sc.LyricFilePath = p
			sc.LyricFile = strings.TrimPrefix(string(b), "\uFEFF")
			sc.HasWordSync = lyricFileHasWords(sc.LyricFile)
		}
	}
	return sc
}

func formatLRCTimestamp(ms int) string {
	if ms < 0 {
		ms = 0
	}
	mins := ms / 60000
	rem := ms % 60000
	secs := rem / 1000
	centis := (rem % 1000) / 10
	return fmt.Sprintf("[%02d:%02d.%02d]", mins, secs, centis)
}

func lrcFromLyricFile(yamlText string) string {
	lf, err := parseLyricFile(yamlText)
	if err != nil || len(lf.Lines) == 0 {
		return ""
	}
	var b strings.Builder
	for _, l := range lf.Lines {
		val := l.Value
		if wv := concatWordValues(l.Words); wv != "" {
			val = wv
		}
		if strings.TrimSpace(val) == "" {
			continue
		}
		b.WriteString(formatLRCTimestamp(l.Start))
		b.WriteString(val)
		b.WriteByte('\n')
	}
	return strings.TrimSpace(b.String())
}

func writeSidecarAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, ".onzoku-lrc-*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmp)
		}
	}()
	if len(data) > 0 {
		if _, err := f.Write(data); err != nil {
			_ = f.Close()
			return err
		}
	}
	if err := f.Chmod(0o644); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func removeSidecarFiles(audioPath string, removeLRC, removeLyricFile bool) error {
	if audioPath == "" {
		return nil
	}
	var firstErr error
	tryRemove := func(p string) {
		if p == "" {
			return
		}
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			if firstErr == nil {
				firstErr = err
			}
		}
	}
	if removeLRC {
		if found := findSidecarLRCPath(audioPath); found != "" {
			tryRemove(found)
		}
		for _, p := range sidecarCandidatePaths(audioPath, ".lrc") {
			tryRemove(p)
		}
	}
	if removeLyricFile {
		if found := findSidecarLyricFilePath(audioPath); found != "" {
			tryRemove(found)
		}
		for _, p := range sidecarCandidatePaths(audioPath, sidecarLyricFileExt) {
			tryRemove(p)
		}
	}
	return firstErr
}

func isTrackDirWritable(audioPath string) bool {
	if audioPath == "" {
		return false
	}
	st, err := os.Stat(audioPath)
	if err != nil || st.IsDir() {
		return false
	}
	dir := filepath.Dir(audioPath)
	f, err := os.CreateTemp(dir, ".onzoku-writable-*")
	if err != nil {
		return false
	}
	name := f.Name()
	_ = f.Close()
	_ = os.Remove(name)
	return true
}

func isExternalLyricsProvider(source string) bool {
	switch source {
	case "lrclib", "lrc.red", "netease":
		return true
	default:
		return false
	}
}

func isPermissionOrROFSError(err error) bool {
	if err == nil {
		return false
	}
	return os.IsPermission(err) || errors.Is(err, syscall.EACCES) || errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.EROFS)
}

func (s *Server) autoSaveSidecarLyrics(ctx context.Context, track *db.TrackModel, text, lyricFile string) {
	if track == nil || track.Path == "" || strings.TrimSpace(text) == "" {
		return
	}
	st, err := os.Stat(track.Path)
	if err != nil || st.IsDir() {
		return
	}
	existing := readSidecarLyrics(track.Path)
	hasWords := strings.TrimSpace(lyricFile) != "" && lyricFileHasWords(lyricFile)
	newRank := timingRank(lyricFile, hasWords || hasLRC(text), text)
	if existing.found() && newRank <= existing.rank() {
		return
	}
	lrcPath := sidecarLRCPath(track.Path)
	if err := writeSidecarAtomic(lrcPath, []byte(text)); err != nil {
		s.log.Debug("lyrics: sidecar auto-save failed", "path", lrcPath, "err", err)
		return
	}
	if hasWords {
		yamlPath := sidecarLyricFilePath(track.Path)
		if err := writeSidecarAtomic(yamlPath, []byte(lyricFile)); err != nil {
			s.log.Debug("lyrics: sidecar lyricsfile auto-save failed", "path", yamlPath, "err", err)
		}
	} else {
		_ = removeSidecarFiles(track.Path, false, true)
	}
	s.syncTrackSidecarLyricsInDB(ctx, track, lrcPath, text)
}

func stripSidecarEntries(raw []byte) []storedLyricEntry {
	if len(raw) == 0 {
		return nil
	}
	var entries []storedLyricEntry
	if err := json.Unmarshal(raw, &entries); err != nil {
		return nil
	}
	out := make([]storedLyricEntry, 0, len(entries))
	for _, e := range entries {
		if strings.HasPrefix(e.Source, "sidecar:") {
			continue
		}
		out = append(out, e)
	}
	return out
}

func (s *Server) syncTrackSidecarLyricsInDB(ctx context.Context, track *db.TrackModel, lrcPath, lrcText string) {
	if s.store == nil || s.store.Scanner == nil || track == nil || track.ID == "" {
		return
	}
	entries := stripSidecarEntries(track.Lyrics)
	if strings.TrimSpace(lrcText) != "" && lrcPath != "" {
		entries = append([]storedLyricEntry{{
			Text:   lrcText,
			Source: "sidecar:" + lrcPath,
		}}, entries...)
	}
	var encoded []byte
	if len(entries) > 0 {
		b, err := json.Marshal(entries)
		if err != nil {
			return
		}
		encoded = b
	}
	if err := s.store.Scanner.SetLyrics(ctx, track.ID, encoded); err != nil {
		s.log.Debug("lyrics: sync track sidecar in db failed", "trackId", track.ID, "err", err)
		return
	}
	track.Lyrics = encoded
}

type onzokuRawLyricsResponse struct {
	TrackID     string `json:"trackId"`
	Title       string `json:"title"`
	Artist      string `json:"artist"`
	Source      string `json:"source"`
	Path        string `json:"path"`
	LRC         string `json:"lrc"`
	LyricFile   string `json:"lyricsfile"`
	HasWordSync bool   `json:"hasWordSync"`
	Writable    bool   `json:"writable"`
}

func writeLyricsEditorJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeLyricsEditorError(w http.ResponseWriter, status int, msg string) {
	writeLyricsEditorJSON(w, status, map[string]any{
		"ok":    false,
		"error": msg,
	})
}

func (s *Server) ctxWithUserLyricPrefs(ctx context.Context) context.Context {
	if s.store == nil || s.store.Users == nil {
		return ctx
	}
	user := subsonic.UserFromContext(ctx)
	var rawPrefs string
	var hasAllow bool
	var allowVal bool

	if user != nil {
		if raw, err := s.store.Users.GetUserProp(ctx, user.ID, lyricPropKey); err == nil && strings.TrimSpace(raw) != "" {
			rawPrefs = raw
		}
		if raw, err := s.store.Users.GetUserProp(ctx, user.ID, lyricAllowByModelPropKey); err == nil && strings.TrimSpace(raw) != "" {
			hasAllow = true
			allowVal = parseAllowByModel(raw)
		}
	}

	// Fall back to the server admin's configured lyrics priority & allow-by-model
	// so non-admin users inherit settings configured in Server Admin -> Lyrics.
	if rawPrefs == "" || !hasAllow {
		if users, err := s.store.Users.GetAllUsers(ctx); err == nil {
			for _, u := range users {
				if !u.RoleAdmin {
					continue
				}
				if rawPrefs == "" {
					if raw, err := s.store.Users.GetUserProp(ctx, u.ID, lyricPropKey); err == nil && strings.TrimSpace(raw) != "" {
						rawPrefs = raw
					}
				}
				if !hasAllow {
					if raw, err := s.store.Users.GetUserProp(ctx, u.ID, lyricAllowByModelPropKey); err == nil && strings.TrimSpace(raw) != "" {
						hasAllow = true
						allowVal = parseAllowByModel(raw)
					}
				}
				if rawPrefs != "" && hasAllow {
					break
				}
			}
		}
	}

	if rawPrefs != "" {
		ctx = ctxWithLyricPref(ctx, normalizeLyricPrefs(rawPrefs))
	}
	if hasAllow {
		ctx = ctxWithLyricAllowByModel(ctx, allowVal)
	}
	return ctx
}

func (s *Server) buildRawLyricsPayload(ctx context.Context, track *db.TrackModel) onzokuRawLyricsResponse {
	resp := onzokuRawLyricsResponse{
		TrackID:  track.ID,
		Title:    track.Title,
		Artist:   track.Artist,
		Source:   "none",
		Path:     sidecarLRCPath(track.Path),
		Writable: isTrackDirWritable(track.Path),
	}

	sidecar := readSidecarLyrics(track.Path)
	if sidecar.found() {
		resp.Source = "stored:sidecar"
		if p := sidecar.primaryPath(); p != "" {
			resp.Path = p
		}
		resp.LRC = sidecar.text()
		resp.LyricFile = sidecar.LyricFile
		resp.HasWordSync = sidecar.HasWordSync
		return resp
	}

	if stored, storedSrc := localLyrics(track.Lyrics); strings.TrimSpace(stored) != "" {
		resp.Source = "stored:" + storedSrc
		resp.LRC = stored
		return resp
	}

	if s.lyricProv != nil {
		if env, ok := s.lyricProv.readCached(ctx, track.Artist, track.Title, track.Album); ok && strings.TrimSpace(env.Text) != "" {
			src := env.Source
			if src == "" {
				src = "cache"
			}
			resp.Source = src
			resp.LRC = env.Text
			resp.LyricFile = env.LyricFile
			resp.HasWordSync = env.Words
			return resp
		}
	}

	return resp
}

func (s *Server) onzokuLyricsRawHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		writeLyricsEditorError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)
	id := strings.TrimSpace(r.Form.Get("id"))
	if id == "" {
		id = strings.TrimSpace(r.URL.Query().Get("id"))
	}
	if id == "" {
		writeLyricsEditorError(w, http.StatusBadRequest, "missing required parameter: id")
		return
	}

	track, err := s.store.Tracks.GetTrack(ctx, user.ID, id)
	if err != nil || track == nil {
		writeLyricsEditorError(w, http.StatusNotFound, "track not found")
		return
	}

	ctx = s.ctxWithUserLyricPrefs(ctx)
	writeLyricsEditorJSON(w, http.StatusOK, s.buildRawLyricsPayload(ctx, track))
}

type lyricsSaveRequest struct {
	ID        string `json:"id"`
	LRC       string `json:"lrc"`
	LyricFile string `json:"lyricsfile"`
}

func (s *Server) onzokuLyricsSaveHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeLyricsEditorError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)

	var req lyricsSaveRequest
	ct := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type")))
	if strings.HasPrefix(ct, "application/json") {
		if err := decodeJSONBody(r, &req); err != nil && !errors.Is(err, io.EOF) {
			writeLyricsEditorError(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
			return
		}
		if strings.TrimSpace(req.ID) == "" {
			req.ID = r.Form.Get("id")
		}
	} else {
		req.ID = r.Form.Get("id")
		req.LRC = r.Form.Get("lrc")
		req.LyricFile = r.Form.Get("lyricsfile")
	}

	req.ID = strings.TrimSpace(req.ID)
	if req.ID == "" {
		writeLyricsEditorError(w, http.StatusBadRequest, "missing required parameter: id")
		return
	}

	track, err := s.store.Tracks.GetTrack(ctx, user.ID, req.ID)
	if err != nil || track == nil {
		writeLyricsEditorError(w, http.StatusNotFound, "track not found")
		return
	}
	if track.Path == "" {
		writeLyricsEditorError(w, http.StatusBadRequest, "track has no file path")
		return
	}
	st, err := os.Stat(track.Path)
	if err != nil || st.IsDir() {
		writeLyricsEditorError(w, http.StatusBadRequest, "track audio file not found on disk")
		return
	}

	ctx = s.ctxWithUserLyricPrefs(ctx)
	lrcPath := sidecarLRCPath(track.Path)
	yamlPath := sidecarLyricFilePath(track.Path)
	trimmedLRC := strings.TrimSpace(req.LRC)
	trimmedLF := strings.TrimSpace(req.LyricFile)

	if trimmedLRC == "" {
		if err := removeSidecarFiles(track.Path, true, true); err != nil {
			status := http.StatusInternalServerError
			if isPermissionOrROFSError(err) {
				status = http.StatusForbidden
			}
			writeLyricsEditorError(w, status, "failed to remove sidecar lyrics: "+err.Error())
			return
		}
		s.syncTrackSidecarLyricsInDB(ctx, track, "", "")
	} else {
		prevLRC := findSidecarLRCPath(track.Path)
		if err := writeSidecarAtomic(lrcPath, []byte(req.LRC)); err != nil {
			status := http.StatusInternalServerError
			if isPermissionOrROFSError(err) {
				status = http.StatusForbidden
			}
			writeLyricsEditorError(w, status, "failed to write sidecar lyrics: "+err.Error())
			return
		}
		if prevLRC != "" && prevLRC != lrcPath {
			same := false
			if stPrev, e1 := os.Stat(prevLRC); e1 == nil {
				if stCur, e2 := os.Stat(lrcPath); e2 == nil {
					same = os.SameFile(stPrev, stCur)
				}
			}
			if !same {
				if rerr := os.Remove(prevLRC); rerr != nil && !errors.Is(rerr, os.ErrNotExist) {
					s.log.Debug("lyrics: remove stale sidecar lrc failed", "path", prevLRC, "err", rerr)
				}
			}
		}
		if trimmedLF != "" {
			if err := writeSidecarAtomic(yamlPath, []byte(req.LyricFile)); err != nil {
				status := http.StatusInternalServerError
				if isPermissionOrROFSError(err) {
					status = http.StatusForbidden
				}
				writeLyricsEditorError(w, status, "failed to write sidecar lyricsfile: "+err.Error())
				return
			}
		} else {
			if err := removeSidecarFiles(track.Path, false, true); err != nil {
				s.log.Debug("lyrics: remove stale lyricsfile failed", "path", yamlPath, "err", err)
			}
		}
		s.syncTrackSidecarLyricsInDB(ctx, track, lrcPath, req.LRC)
	}

	if s.lyricProv != nil {
		s.lyricProv.invalidateCache(ctx, track.Artist, track.Title, track.Album)
	}

	writeLyricsEditorJSON(w, http.StatusOK, s.buildRawLyricsPayload(ctx, track))
}

type lyricsRefetchRequest struct {
	ID string `json:"id"`
}

func (s *Server) onzokuLyricsRefetchHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeLyricsEditorError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)

	var id string
	ct := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type")))
	if strings.HasPrefix(ct, "application/json") {
		var req lyricsRefetchRequest
		if err := decodeJSONBody(r, &req); err != nil && !errors.Is(err, io.EOF) {
			writeLyricsEditorError(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
			return
		}
		id = req.ID
	}
	if strings.TrimSpace(id) == "" {
		id = r.Form.Get("id")
	}
	if strings.TrimSpace(id) == "" {
		id = r.URL.Query().Get("id")
	}
	id = strings.TrimSpace(id)
	if id == "" {
		writeLyricsEditorError(w, http.StatusBadRequest, "missing required parameter: id")
		return
	}

	track, err := s.store.Tracks.GetTrack(ctx, user.ID, id)
	if err != nil || track == nil {
		writeLyricsEditorError(w, http.StatusNotFound, "track not found")
		return
	}

	ctx = s.ctxWithUserLyricPrefs(ctx)

	var prevSidecar sidecarLyrics
	if track.Path != "" {
		prevSidecar = readSidecarLyrics(track.Path)
	}
	prevRank := prevSidecar.rank()

	if s.lyricProv != nil {
		s.lyricProv.invalidateCache(ctx, track.Artist, track.Title, track.Album)
	}

	fetchCtx := ctxWithLyricTrace(ctx, lyricTraceOptions{SkipCache: true})
	text, file, ttml, src := s.resolveLyrics(fetchCtx, track.Artist, track.Title, track.Album, track, true, true)

	hasWords := file != "" && lyricFileHasWords(file)
	newRank := -1
	if strings.TrimSpace(text) != "" {
		newRank = timingRank(file, hasWords || src.LineSync || hasLRC(text), text)
	}

	if strings.TrimSpace(text) != "" && isExternalLyricsProvider(src.Source) && (!prevSidecar.found() || newRank >= prevRank) {
		if s.lyricProv != nil {
			env := cacheEnvelope{
				Text:         text,
				LyricFile:    file,
				TTML:         ttml,
				Source:       src.Source,
				Synced:       src.LineSync,
				Words:        hasWords,
				Link:         src.Ref,
				Instrumental: src.Instrumental,
			}
			if werr := s.lyricProv.writeCache(ctx, track.Artist, track.Title, track.Album, env); werr != nil {
				s.log.Debug("lyrics: refetch cache write failed", "err", werr)
			}
		}
		if track.Path != "" {
			if st, serr := os.Stat(track.Path); serr == nil && !st.IsDir() {
				lrcPath := sidecarLRCPath(track.Path)
				if werr := writeSidecarAtomic(lrcPath, []byte(text)); werr != nil {
					s.log.Debug("lyrics: refetch sidecar write failed", "path", lrcPath, "err", werr)
				} else {
					if hasWords {
						yamlPath := sidecarLyricFilePath(track.Path)
						if werr := writeSidecarAtomic(yamlPath, []byte(file)); werr != nil {
							s.log.Debug("lyrics: refetch sidecar lyricsfile write failed", "path", yamlPath, "err", werr)
						}
					} else {
						_ = removeSidecarFiles(track.Path, false, true)
					}
					s.syncTrackSidecarLyricsInDB(ctx, track, lrcPath, text)
				}
			}
		}
	} else if prevSidecar.found() {
		// Keep existing sidecar lyrics if external providers returned nothing or lower-tier timing.
		text = prevSidecar.text()
		file = prevSidecar.LyricFile
		hasWords = prevSidecar.HasWordSync
		src.Source = "stored:sidecar"
	}

	source := src.Source
	if source == "" {
		source = "none"
	}
	resp := onzokuRawLyricsResponse{
		TrackID:     track.ID,
		Title:       track.Title,
		Artist:      track.Artist,
		Source:      source,
		Path:        sidecarLRCPath(track.Path),
		LRC:         text,
		LyricFile:   file,
		HasWordSync: hasWords,
		Writable:    isTrackDirWritable(track.Path),
	}
	writeLyricsEditorJSON(w, http.StatusOK, resp)
}
