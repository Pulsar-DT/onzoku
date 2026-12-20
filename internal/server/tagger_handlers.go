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
	"sort"
	"strings"

	"github.com/pulsar-dt/onzoku/internal/db"
	"github.com/pulsar-dt/onzoku/internal/scanner"
	"github.com/pulsar-dt/onzoku/internal/subsonic"
	"github.com/pulsar-dt/onzoku/internal/tagger"
)

type taggerLibraryInfo struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
	Path string `json:"path"`
}

func writeTaggerJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeTaggerError(w http.ResponseWriter, status int, msg string) {
	writeTaggerJSON(w, status, map[string]any{
		"ok":    false,
		"error": msg,
	})
}

const maxJSONBodyBytes = 1 << 20 // 1 MiB

var errRequestBodyTooLarge = errors.New("request body too large")

func decodeJSONBody(r *http.Request, dst any) error {
	return decodeJSONBodyLimited(r, dst, maxJSONBodyBytes)
}

func decodeJSONBodyLimited(r *http.Request, dst any, maxBytes int64) error {
	if r.Body == nil {
		return io.EOF
	}
	lr := &io.LimitedReader{R: r.Body, N: maxBytes + 1}
	dec := json.NewDecoder(lr)
	if err := dec.Decode(dst); err != nil {
		var maxBytesErr *http.MaxBytesError
		if lr.N <= 0 || errors.As(err, &maxBytesErr) {
			return errRequestBodyTooLarge
		}
		return err
	}
	if lr.N <= 0 {
		return errRequestBodyTooLarge
	}
	return nil
}

func (s *Server) ensureTaggerReady(w http.ResponseWriter) bool {
	if s.tagger == nil {
		writeTaggerError(w, http.StatusServiceUnavailable, "tagger service is not initialized")
		return false
	}
	return true
}

func (s *Server) taggerStatusHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		writeTaggerError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if !s.ensureTaggerReady(w) {
		return
	}

	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)
	libs, err := s.store.Core.GetAllLibraries(ctx)
	if err != nil {
		writeTaggerError(w, http.StatusInternalServerError, "failed to load libraries")
		return
	}
	libInfos := make([]taggerLibraryInfo, 0, len(libs))
	for _, l := range libs {
		if !canAccessLibrary(user, l.ID) {
			continue
		}
		libInfos = append(libInfos, taggerLibraryInfo{
			ID:   l.ID,
			Name: l.Name,
			Path: l.Path,
		})
	}

	writeTaggerJSON(w, http.StatusOK, map[string]any{
		"status":    s.tagger.Status(ctx),
		"presets":   tagger.TemplatePresets,
		"libraries": libInfos,
	})
}

func (s *Server) taggerInstallHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeTaggerError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if !s.ensureTaggerReady(w) {
		return
	}

	if err := s.tagger.StartInstall(context.Background()); err != nil {
		writeTaggerError(w, http.StatusConflict, err.Error())
		return
	}

	writeTaggerJSON(w, http.StatusOK, map[string]any{
		"ok":     true,
		"status": s.tagger.Status(r.Context()),
	})
}

func (s *Server) taggerUninstallHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeTaggerError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if !s.ensureTaggerReady(w) {
		return
	}

	if err := s.tagger.Uninstall(r.Context()); err != nil {
		writeTaggerError(w, http.StatusConflict, err.Error())
		return
	}

	writeTaggerJSON(w, http.StatusOK, map[string]any{
		"ok":     true,
		"status": s.tagger.Status(r.Context()),
	})
}

func (s *Server) taggerConfigHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeTaggerError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if !s.ensureTaggerReady(w) {
		return
	}

	var cfg tagger.Config
	if err := decodeJSONBody(r, &cfg); err != nil {
		writeTaggerError(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
		return
	}

	updated, err := s.tagger.UpdateConfig(cfg)
	if err != nil {
		writeTaggerError(w, http.StatusInternalServerError, err.Error())
		return
	}

	writeTaggerJSON(w, http.StatusOK, map[string]any{
		"ok":     true,
		"config": updated,
		"status": s.tagger.Status(r.Context()),
	})
}

func (s *Server) taggerPreviewPathHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost && r.Method != http.MethodGet {
		writeTaggerError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if !s.ensureTaggerReady(w) {
		return
	}

	var body struct {
		Template string `json:"template"`
	}
	tmpl := strings.TrimSpace(r.URL.Query().Get("template"))
	if tmpl == "" && r.Form != nil {
		tmpl = strings.TrimSpace(r.Form.Get("template"))
	}
	if err := decodeJSONBody(r, &body); err == nil {
		if strings.TrimSpace(body.Template) != "" {
			tmpl = strings.TrimSpace(body.Template)
		}
	} else if !errors.Is(err, io.EOF) && tmpl == "" {
		writeTaggerError(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
		return
	}
	if tmpl == "" {
		tmpl = tagger.DefaultPathTemplate
	}

	writeTaggerJSON(w, http.StatusOK, map[string]any{
		"template": tmpl,
		"samples":  tagger.PreviewTemplate(tmpl),
	})
}

func (s *Server) taggerQueueHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		writeTaggerError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if !s.ensureTaggerReady(w) {
		return
	}

	user := subsonic.UserFromContext(r.Context())
	allItems := s.tagger.Queue()
	items := make([]tagger.QueueItem, 0, len(allItems))
	for _, item := range allItems {
		if canAccessLibrary(user, item.LibraryID) {
			items = append(items, item)
		}
	}
	writeTaggerJSON(w, http.StatusOK, map[string]any{
		"items": items,
	})
}

type taggerIdentifyRequest struct {
	LibraryID int      `json:"libraryId"`
	Dir       string   `json:"dir"`
	TrackIDs  []string `json:"trackIds"`
}

func (s *Server) taggerIdentifyHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeTaggerError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if !s.ensureTaggerReady(w) {
		return
	}

	var req taggerIdentifyRequest
	if err := decodeJSONBody(r, &req); err != nil {
		writeTaggerError(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
		return
	}

	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)
	if user == nil {
		writeTaggerError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	libs, err := s.store.Core.GetAllLibraries(ctx)
	if err != nil {
		writeTaggerError(w, http.StatusInternalServerError, "failed to load libraries")
		return
	}
	libByID := make(map[int]*db.LibraryModel, len(libs))
	for _, lib := range libs {
		if lib != nil {
			libByID[lib.ID] = lib
		}
	}

	var (
		libID     int
		sourceDir string
		files     []string
	)

	if len(req.TrackIDs) > 0 {
		var targetLib *db.LibraryModel
		if req.LibraryID > 0 {
			var ok bool
			targetLib, ok = libByID[req.LibraryID]
			if !ok {
				writeTaggerError(w, http.StatusNotFound, fmt.Sprintf("library %d not found", req.LibraryID))
				return
			}
			if !canAccessLibrary(user, targetLib.ID) {
				writeTaggerError(w, http.StatusForbidden, "access to library is not permitted")
				return
			}
		}

		for _, tid := range req.TrackIDs {
			tid = strings.TrimSpace(tid)
			if tid == "" {
				continue
			}
			track, terr := s.store.Tracks.GetTrack(ctx, user.ID, tid)
			if terr != nil {
				writeTaggerError(w, http.StatusInternalServerError, "failed to look up track")
				return
			}
			if track == nil {
				writeTaggerError(w, http.StatusNotFound, fmt.Sprintf("track %q not found", tid))
				return
			}

			lib := targetLib
			if lib == nil && track.LibraryID.Valid {
				lib = libByID[int(track.LibraryID.Int64)]
			}
			if lib == nil {
				lib = findContainingLibrary(libs, track.Path)
			}
			if lib == nil {
				writeTaggerError(w, http.StatusForbidden, "track path is outside configured libraries")
				return
			}
			if !canAccessLibrary(user, lib.ID) {
				writeTaggerError(w, http.StatusForbidden, "access to library is not permitted")
				return
			}
			resolved, rerr := resolvePathWithinLibrary(lib.Path, track.Path)
			if rerr != nil {
				writeTaggerError(w, http.StatusForbidden, rerr.Error())
				return
			}
			info, serr := os.Stat(resolved)
			if serr != nil || info.IsDir() {
				writeTaggerError(w, http.StatusBadRequest, fmt.Sprintf("track file %q is not accessible", filepath.Base(resolved)))
				return
			}
			files = append(files, resolved)
			if libID == 0 {
				libID = lib.ID
			}
			if sourceDir == "" {
				if absLib, aerr := filepath.Abs(lib.Path); aerr == nil {
					sourceDir = absLib
				} else {
					sourceDir = lib.Path
				}
			}
		}
		if len(files) == 0 {
			writeTaggerError(w, http.StatusBadRequest, "no valid tracks specified")
			return
		}
	} else {
		dir := strings.TrimSpace(req.Dir)
		var lib *db.LibraryModel
		if req.LibraryID > 0 {
			var ok bool
			lib, ok = libByID[req.LibraryID]
			if !ok {
				writeTaggerError(w, http.StatusNotFound, fmt.Sprintf("library %d not found", req.LibraryID))
				return
			}
		} else if dir != "" && filepath.IsAbs(dir) {
			lib = findContainingLibrary(libs, dir)
			if lib == nil {
				writeTaggerError(w, http.StatusForbidden, "path is outside configured libraries")
				return
			}
		} else {
			writeTaggerError(w, http.StatusBadRequest, "libraryId is required")
			return
		}
		if !canAccessLibrary(user, lib.ID) {
			writeTaggerError(w, http.StatusForbidden, "access to library is not permitted")
			return
		}

		var targetPath string
		if dir == "" {
			absLib, aerr := filepath.Abs(lib.Path)
			if aerr != nil {
				writeTaggerError(w, http.StatusInternalServerError, "invalid library path")
				return
			}
			targetPath = absLib
		} else {
			resolved, rerr := resolvePathWithinLibrary(lib.Path, dir)
			if rerr != nil {
				writeTaggerError(w, http.StatusForbidden, rerr.Error())
				return
			}
			targetPath = resolved
		}

		info, serr := os.Stat(targetPath)
		if serr != nil {
			if os.IsNotExist(serr) {
				writeTaggerError(w, http.StatusNotFound, "target path does not exist")
				return
			}
			writeTaggerError(w, http.StatusBadRequest, "cannot access target path: "+serr.Error())
			return
		}

		libID = lib.ID
		absLibRoot, aerr := filepath.Abs(lib.Path)
		if aerr != nil {
			absLibRoot = lib.Path
		}
		sourceDir = absLibRoot
		if !info.IsDir() {
			ext := strings.TrimPrefix(strings.ToLower(filepath.Ext(targetPath)), ".")
			if !scanner.IsAudioExt(ext) {
				writeTaggerError(w, http.StatusBadRequest, "target file is not a supported audio file")
				return
			}
			files = []string{targetPath}
		} else {
			collected, cerr := collectAudioFilesWithinLibrary(lib.Path, targetPath)
			if cerr != nil {
				writeTaggerError(w, http.StatusBadRequest, cerr.Error())
				return
			}
			files = collected
		}

		if len(files) == 0 {
			writeTaggerError(w, http.StatusBadRequest, "no audio files found")
			return
		}
	}

	item, err := s.tagger.IdentifyNow(ctx, libID, sourceDir, files)
	if err != nil {
		writeTaggerError(w, http.StatusInternalServerError, err.Error())
		return
	}

	writeTaggerJSON(w, http.StatusOK, map[string]any{
		"item": item,
	})
}

func (s *Server) taggerApplyHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeTaggerError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if !s.ensureTaggerReady(w) {
		return
	}

	var req tagger.ApplyRequest
	if err := decodeJSONBody(r, &req); err != nil {
		writeTaggerError(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
		return
	}

	user := subsonic.UserFromContext(r.Context())
	if qItem, ok := s.tagger.GetQueueItem(req.QueueID); ok && !canAccessLibrary(user, qItem.LibraryID) {
		writeTaggerError(w, http.StatusForbidden, "access to library is not permitted")
		return
	}

	item, err := s.tagger.Apply(r.Context(), req)
	if err != nil {
		writeTaggerError(w, http.StatusBadRequest, err.Error())
		return
	}

	writeTaggerJSON(w, http.StatusOK, map[string]any{
		"item": item,
	})
}

func (s *Server) taggerSkipHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeTaggerError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if !s.ensureTaggerReady(w) {
		return
	}

	id, ok := decodeIDParam(w, r)
	if !ok {
		return
	}

	user := subsonic.UserFromContext(r.Context())
	if qItem, exists := s.tagger.GetQueueItem(id); exists && !canAccessLibrary(user, qItem.LibraryID) {
		writeTaggerError(w, http.StatusForbidden, "access to library is not permitted")
		return
	}

	if _, err := s.tagger.Skip(id); err != nil {
		writeTaggerError(w, http.StatusNotFound, err.Error())
		return
	}

	writeTaggerJSON(w, http.StatusOK, map[string]any{
		"ok": true,
	})
}

func (s *Server) taggerDeleteHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeTaggerError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if !s.ensureTaggerReady(w) {
		return
	}

	id, ok := decodeIDParam(w, r)
	if !ok {
		return
	}

	user := subsonic.UserFromContext(r.Context())
	if qItem, exists := s.tagger.GetQueueItem(id); exists && !canAccessLibrary(user, qItem.LibraryID) {
		writeTaggerError(w, http.StatusForbidden, "access to library is not permitted")
		return
	}

	if err := s.tagger.Delete(id); err != nil {
		writeTaggerError(w, http.StatusNotFound, err.Error())
		return
	}

	writeTaggerJSON(w, http.StatusOK, map[string]any{
		"ok": true,
	})
}

type taggerReidentifyRequest struct {
	ID           string `json:"id"`
	QueueID      string `json:"queueId"`
	SplitSingles bool   `json:"splitSingles"`
}

func (s *Server) taggerReidentifyHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeTaggerError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if !s.ensureTaggerReady(w) {
		return
	}

	var req taggerReidentifyRequest
	id := strings.TrimSpace(r.URL.Query().Get("id"))
	if id == "" {
		id = strings.TrimSpace(r.URL.Query().Get("queueId"))
	}
	splitParam := strings.TrimSpace(r.URL.Query().Get("splitSingles"))
	splitSingles := strings.EqualFold(splitParam, "true") || splitParam == "1"

	if err := decodeJSONBody(r, &req); err == nil {
		if strings.TrimSpace(req.QueueID) != "" {
			id = strings.TrimSpace(req.QueueID)
		} else if strings.TrimSpace(req.ID) != "" {
			id = strings.TrimSpace(req.ID)
		}
		if req.SplitSingles {
			splitSingles = true
		}
	} else if !errors.Is(err, io.EOF) && id == "" {
		writeTaggerError(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
		return
	}

	if id == "" {
		writeTaggerError(w, http.StatusBadRequest, "queueId is required")
		return
	}

	user := subsonic.UserFromContext(r.Context())
	qItem, exists := s.tagger.GetQueueItem(id)
	if !exists {
		writeTaggerError(w, http.StatusNotFound, fmt.Sprintf("queue item %q not found", id))
		return
	}
	if !canAccessLibrary(user, qItem.LibraryID) {
		writeTaggerError(w, http.StatusForbidden, "access to library is not permitted")
		return
	}

	items, err := s.tagger.Reidentify(r.Context(), id, splitSingles)
	if err != nil {
		writeTaggerError(w, http.StatusBadRequest, err.Error())
		return
	}

	resp := map[string]any{
		"ok":    true,
		"items": items,
	}
	if len(items) == 1 {
		resp["item"] = items[0]
	}
	writeTaggerJSON(w, http.StatusOK, resp)
}

func (s *Server) taggerSearchHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeTaggerError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if !s.ensureTaggerReady(w) {
		return
	}

	var body struct {
		tagger.SearchRequest
		ID string `json:"id"`
	}
	if err := decodeJSONBody(r, &body); err != nil {
		writeTaggerError(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
		return
	}

	req := body.SearchRequest
	req.QueueID = strings.TrimSpace(req.QueueID)
	if req.QueueID == "" {
		req.QueueID = strings.TrimSpace(body.ID)
	}
	if req.QueueID == "" {
		writeTaggerError(w, http.StatusBadRequest, "queueId is required")
		return
	}
	if strings.TrimSpace(req.Artist) == "" &&
		strings.TrimSpace(req.Album) == "" &&
		strings.TrimSpace(req.Title) == "" &&
		strings.TrimSpace(req.Query) == "" &&
		strings.TrimSpace(req.ReleaseID) == "" &&
		strings.TrimSpace(req.RecordingID) == "" {
		writeTaggerError(w, http.StatusBadRequest, "search query or MBID is required")
		return
	}

	user := subsonic.UserFromContext(r.Context())
	qItem, exists := s.tagger.GetQueueItem(req.QueueID)
	if !exists {
		writeTaggerError(w, http.StatusNotFound, fmt.Sprintf("queue item %q not found", req.QueueID))
		return
	}
	if !canAccessLibrary(user, qItem.LibraryID) {
		writeTaggerError(w, http.StatusForbidden, "access to library is not permitted")
		return
	}

	candidates, err := s.tagger.SearchCandidates(r.Context(), req)
	if err != nil {
		writeTaggerError(w, http.StatusBadRequest, err.Error())
		return
	}
	if candidates == nil {
		candidates = []tagger.Candidate{}
	}

	writeTaggerJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"candidates": candidates,
	})
}

func (s *Server) taggerAttachHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeTaggerError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if !s.ensureTaggerReady(w) {
		return
	}

	var body struct {
		tagger.AttachCandidateRequest
		ID string `json:"id"`
	}
	if err := decodeJSONBody(r, &body); err != nil {
		writeTaggerError(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
		return
	}

	req := body.AttachCandidateRequest
	req.QueueID = strings.TrimSpace(req.QueueID)
	if req.QueueID == "" {
		req.QueueID = strings.TrimSpace(body.ID)
	}
	if req.QueueID == "" {
		writeTaggerError(w, http.StatusBadRequest, "queueId is required")
		return
	}
	if strings.TrimSpace(req.ReleaseID) == "" &&
		strings.TrimSpace(req.RecordingID) == "" &&
		req.Candidate == nil {
		writeTaggerError(w, http.StatusBadRequest, "releaseId, recordingId, or candidate is required")
		return
	}

	user := subsonic.UserFromContext(r.Context())
	qItem, exists := s.tagger.GetQueueItem(req.QueueID)
	if !exists {
		writeTaggerError(w, http.StatusNotFound, fmt.Sprintf("queue item %q not found", req.QueueID))
		return
	}
	if !canAccessLibrary(user, qItem.LibraryID) {
		writeTaggerError(w, http.StatusForbidden, "access to library is not permitted")
		return
	}

	item, candidate, err := s.tagger.AttachCandidate(r.Context(), req)
	if err != nil {
		writeTaggerError(w, http.StatusBadRequest, err.Error())
		return
	}

	writeTaggerJSON(w, http.StatusOK, map[string]any{
		"ok":        true,
		"item":      item,
		"candidate": candidate,
	})
}

func decodeIDParam(w http.ResponseWriter, r *http.Request) (string, bool) {
	var body struct {
		ID string `json:"id"`
	}
	id := strings.TrimSpace(r.URL.Query().Get("id"))
	if id == "" && r.Form != nil {
		id = strings.TrimSpace(r.Form.Get("id"))
	}
	if err := decodeJSONBody(r, &body); err == nil {
		if strings.TrimSpace(body.ID) != "" {
			id = strings.TrimSpace(body.ID)
		}
	} else if !errors.Is(err, io.EOF) && id == "" {
		writeTaggerError(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
		return "", false
	}
	if id == "" {
		writeTaggerError(w, http.StatusBadRequest, "id is required")
		return "", false
	}
	return id, true
}

func findContainingLibrary(libs []*db.LibraryModel, target string) *db.LibraryModel {
	absTarget, err := filepath.Abs(target)
	if err != nil {
		return nil
	}
	for _, lib := range libs {
		if lib == nil {
			continue
		}
		absLib, lerr := filepath.Abs(lib.Path)
		if lerr != nil {
			continue
		}
		if isWithinDir(absLib, absTarget) {
			return lib
		}
	}
	return nil
}

func resolvePathWithinLibrary(libPath, rawPath string) (string, error) {
	absLib, err := filepath.Abs(libPath)
	if err != nil {
		return "", fmt.Errorf("invalid library path")
	}

	var candidate string
	if filepath.IsAbs(rawPath) {
		candidate = filepath.Clean(rawPath)
	} else {
		for _, seg := range strings.FieldsFunc(rawPath, func(r rune) bool { return r == '/' || r == '\\' }) {
			if seg == ".." {
				return "", errors.New("path traversal is not allowed")
			}
		}
		candidate = filepath.Join(absLib, filepath.FromSlash(rawPath))
	}

	absCandidate, err := filepath.Abs(candidate)
	if err != nil {
		return "", fmt.Errorf("invalid target path")
	}
	if !isWithinDir(absLib, absCandidate) {
		return "", errors.New("path is outside configured library")
	}

	if realLib, err := filepath.EvalSymlinks(absLib); err == nil {
		if realCandidate, cerr := filepath.EvalSymlinks(absCandidate); cerr == nil {
			if !isWithinDir(realLib, realCandidate) {
				return "", errors.New("path resolves outside configured library")
			}
		}
	}

	return absCandidate, nil
}

func collectAudioFilesWithinLibrary(libPath, targetDir string) ([]string, error) {
	absLib, err := filepath.Abs(libPath)
	if err != nil {
		return nil, fmt.Errorf("invalid library path")
	}
	realLib, _ := filepath.EvalSymlinks(absLib)

	var files []string
	err = filepath.WalkDir(targetDir, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			if path != targetDir && strings.HasPrefix(d.Name(), ".") {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasPrefix(d.Name(), ".") {
			return nil
		}
		ext := strings.TrimPrefix(strings.ToLower(filepath.Ext(d.Name())), ".")
		if !scanner.IsAudioExt(ext) {
			return nil
		}
		absPath, aerr := filepath.Abs(path)
		if aerr != nil || !isWithinDir(absLib, absPath) {
			return nil
		}
		if realLib != "" {
			if realPath, rerr := filepath.EvalSymlinks(absPath); rerr == nil && !isWithinDir(realLib, realPath) {
				return nil
			}
		}
		files = append(files, absPath)
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(files)
	return files, nil
}
