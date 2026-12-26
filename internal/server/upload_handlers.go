package server

import (
	"archive/tar"
	"archive/zip"
	"compress/bzip2"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/pulsar-dt/onzoku/internal/admin"
	"github.com/pulsar-dt/onzoku/internal/db"
	"github.com/pulsar-dt/onzoku/internal/scanner"
	"github.com/pulsar-dt/onzoku/internal/subsonic"
	"github.com/pulsar-dt/onzoku/internal/types"
	"github.com/pulsar-dt/onzoku/internal/webhooks"
)

type uploadResolveError struct {
	code int
	msg  string
}

func (e *uploadResolveError) Error() string { return e.msg }

type archiveClientError struct {
	msg string
}

func (e *archiveClientError) Error() string { return e.msg }

type uploadTarget struct {
	dir     string
	libID   int
	libPath string
}

type uploadBatch struct {
	libID     int
	libPath   string
	files     []string
	updatedAt time.Time
}

const uploadBatchTTL = 30 * time.Minute

var companionExts = map[string]bool{
	"jpg": true, "jpeg": true, "png": true, "webp": true, "lrc": true, "txt": true,
}

func isCompanionExt(ext string) bool {
	return companionExts[strings.ToLower(ext)]
}

func sanitizeUploadName(raw string) string {
	name := filepath.Base(raw)
	name = strings.TrimPrefix(name, ".")
	var b strings.Builder
	for _, r := range name {
		if r == '/' || r == '\\' || r < 0x20 {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

func sanitizeRelativePath(raw, fallbackFilename string) (dirRel, fileName string, err error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", sanitizeUploadName(fallbackFilename), nil
	}
	if strings.HasPrefix(trimmed, "/") || strings.HasPrefix(trimmed, "\\") || filepath.IsAbs(trimmed) {
		return "", "", fmt.Errorf("invalid relativePath: absolute paths are not allowed")
	}
	norm := strings.ReplaceAll(trimmed, "\\", "/")
	if len(norm) >= 2 && norm[1] == ':' {
		return "", "", fmt.Errorf("invalid relativePath: drive paths are not allowed")
	}
	rawParts := strings.Split(norm, "/")
	parts := make([]string, 0, len(rawParts))
	for _, seg := range rawParts {
		if seg == "" || seg == "." {
			continue
		}
		if seg == ".." {
			return "", "", fmt.Errorf("invalid relativePath: path traversal is not allowed")
		}
		clean := sanitizeUploadName(seg)
		if clean == "" || clean == "." || clean == ".." {
			return "", "", fmt.Errorf("invalid relativePath segment %q", seg)
		}
		parts = append(parts, clean)
	}
	if len(parts) == 0 {
		return "", sanitizeUploadName(fallbackFilename), nil
	}
	endsWithSlash := strings.HasSuffix(norm, "/")
	last := parts[len(parts)-1]
	if endsWithSlash || (filepath.Ext(last) == "" && filepath.Ext(fallbackFilename) != "") {
		return filepath.Join(parts...), sanitizeUploadName(fallbackFilename), nil
	}
	if len(parts) == 1 {
		return "", last, nil
	}
	return filepath.Join(parts[:len(parts)-1]...), last, nil
}

func splitUploadExt(name string) (base, ext string) {
	lower := strings.ToLower(name)
	for _, compound := range []string{".tar.gz", ".tar.bz2", ".tar.xz"} {
		if strings.HasSuffix(lower, compound) {
			return name[:len(name)-len(compound)], name[len(name)-len(compound):]
		}
	}
	ext = filepath.Ext(name)
	return name[:len(name)-len(ext)], ext
}

const maxUniqueUploadAttempts = 10000

func uniqueUploadPath(dir, name string) (string, error) {
	base, ext := splitUploadExt(name)
	candidate := filepath.Join(dir, name)
	for n := 1; n <= maxUniqueUploadAttempts; n++ {
		_, err := os.Stat(candidate)
		if err != nil {
			if os.IsNotExist(err) {
				return candidate, nil
			}
			return "", fmt.Errorf("stat upload path %q: %w", candidate, err)
		}
		candidate = filepath.Join(dir, fmt.Sprintf("%s (%d)%s", base, n, ext))
	}
	return "", fmt.Errorf("could not allocate unique upload path for %q after %d attempts", name, maxUniqueUploadAttempts)
}

func isWithinDir(parent, child string) bool {
	cleanParent := filepath.Clean(parent)
	cleanChild := filepath.Clean(child)
	if cleanParent == cleanChild {
		return true
	}
	rel, err := filepath.Rel(cleanParent, cleanChild)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

func (s *Server) uploadLandingDir(libPath string) string {
	s.settingsMu.RLock()
	folder := strings.TrimSpace(s.config.UploadFolder)
	s.settingsMu.RUnlock()
	if folder == "" {
		folder = "Uploads"
	}
	if filepath.IsAbs(folder) {
		return filepath.Clean(folder)
	}
	return filepath.Join(libPath, folder)
}

func (s *Server) uploadLandingTarget(ctx context.Context, user *types.User, lib *db.LibraryModel) (uploadTarget, error) {
	if lib.UserID != "" && !user.AdminRole && lib.UserID != user.ID {
		return uploadTarget{}, &uploadResolveError{
			code: subsonic.ErrUnauthorized,
			msg:  fmt.Sprintf("upload to library %d is not permitted", lib.ID),
		}
	}
	dir := s.uploadLandingDir(lib.Path)
	if isWithinDir(lib.Path, dir) && filepath.Clean(dir) != filepath.Clean(lib.Path) {
		if err := s.ensureUploadSubfolder(ctx, lib.ID, lib.Path, dir); err != nil {
			return uploadTarget{}, &uploadResolveError{code: subsonic.ErrGeneric, msg: err.Error()}
		}
	} else {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return uploadTarget{}, &uploadResolveError{code: subsonic.ErrGeneric, msg: err.Error()}
		}
	}
	return uploadTarget{dir: dir, libID: lib.ID, libPath: lib.Path}, nil
}

func (s *Server) resolveUploadFolder(ctx context.Context, user *types.User, sid string) (string, int, error) {
	t, err := s.resolveUploadTarget(ctx, user, sid)
	if err != nil {
		return "", 0, err
	}
	return t.dir, t.libID, nil
}

func (s *Server) resolveUploadTarget(ctx context.Context, user *types.User, sid string) (uploadTarget, error) {
	if sid != "" {
		f, err := s.store.Core.GetFolder(ctx, user.ID, sid)
		if err != nil {
			return uploadTarget{}, &uploadResolveError{code: subsonic.ErrGeneric, msg: err.Error()}
		}
		if f != nil {
			lib, err := s.store.Core.GetLibrary(ctx, f.LibraryID)
			if err != nil {
				return uploadTarget{}, &uploadResolveError{code: subsonic.ErrGeneric, msg: err.Error()}
			}
			if lib == nil {
				return uploadTarget{}, &uploadResolveError{
					code: subsonic.ErrDataNotFound,
					msg:  fmt.Sprintf("unknown library %d", f.LibraryID),
				}
			}
			if !hasLibraryAccess(user, lib.ID) {
				return uploadTarget{}, &uploadResolveError{
					code: subsonic.ErrUnauthorized,
					msg:  fmt.Sprintf("upload to folder %q is not permitted", sid),
				}
			}
			if f.ID == lib.Path {
				return s.uploadLandingTarget(ctx, user, lib)
			}
			if !user.AdminRole {
				if lib.UserID != "" {
					if lib.UserID != user.ID {
						return uploadTarget{}, &uploadResolveError{
							code: subsonic.ErrUnauthorized,
							msg:  fmt.Sprintf("upload to folder %q is not permitted", sid),
						}
					}
				} else {
					landingDir := s.uploadLandingDir(lib.Path)
					if !isWithinDir(landingDir, f.ID) {
						return uploadTarget{}, &uploadResolveError{
							code: subsonic.ErrUnauthorized,
							msg:  fmt.Sprintf("upload to folder %q is not permitted", sid),
						}
					}
				}
			}
			if err := os.MkdirAll(f.ID, 0o755); err != nil {
				return uploadTarget{}, &uploadResolveError{code: subsonic.ErrGeneric, msg: err.Error()}
			}
			return uploadTarget{dir: f.ID, libID: lib.ID, libPath: lib.Path}, nil
		}

		// A client that only knows getMusicFolders has library ids, not
		// folder ids. Resolve a numeric sid as that library's upload landing folder.
		if id, aerr := strconv.Atoi(sid); aerr == nil && id > 0 {
			lib, lerr := s.store.Core.GetLibrary(ctx, id)
			if lerr != nil {
				return uploadTarget{}, &uploadResolveError{code: subsonic.ErrGeneric, msg: lerr.Error()}
			}
			if lib == nil {
				return uploadTarget{}, &uploadResolveError{
					code: subsonic.ErrDataNotFound,
					msg:  fmt.Sprintf("library %d not found", id),
				}
			}
			if !hasLibraryAccess(user, id) {
				return uploadTarget{}, &uploadResolveError{
					code: subsonic.ErrUnauthorized,
					msg:  fmt.Sprintf("upload to library %d is not permitted", id),
				}
			}
			return s.uploadLandingTarget(ctx, user, lib)
		}
		return uploadTarget{}, &uploadResolveError{
			code: subsonic.ErrDataNotFound,
			msg:  fmt.Sprintf("unknown folder %q", sid),
		}
	}

	libs, err := s.store.Core.GetAllLibraries(ctx)
	if err != nil {
		return uploadTarget{}, &uploadResolveError{code: subsonic.ErrGeneric, msg: err.Error()}
	}
	sort.Slice(libs, func(i, j int) bool { return libs[i].ID < libs[j].ID })
	for _, l := range libs {
		if l == nil || l.Path == "" || !hasLibraryAccess(user, l.ID) {
			continue
		}
		if !user.AdminRole && l.UserID != "" && l.UserID != user.ID {
			continue
		}
		return s.uploadLandingTarget(ctx, user, l)
	}
	return uploadTarget{}, &uploadResolveError{
		code: subsonic.ErrDataNotFound,
		msg:  "no uploadable library configured",
	}
}

func (s *Server) ensureUploadSubfolder(ctx context.Context, libID int, root, abs string) error {
	cleanRoot := filepath.Clean(root)
	cleanAbs := filepath.Clean(abs)
	rel, err := filepath.Rel(cleanRoot, cleanAbs)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return fmt.Errorf("upload subfolder %q is outside library root %q", abs, root)
	}
	if err := os.MkdirAll(cleanAbs, 0o755); err != nil {
		return err
	}
	for dir := cleanAbs; ; dir = filepath.Dir(dir) {
		parent := filepath.Dir(dir)
		if err := s.store.Scanner.UpsertFolder(ctx, dir, libID, parent, filepath.Base(dir)); err != nil {
			return err
		}
		if parent == cleanRoot || parent == dir {
			return nil
		}
	}
}

func copyLimited(dst io.Writer, src io.Reader, limit int64) (int64, bool, error) {
	n, err := io.Copy(io.Discard, io.LimitReader(io.TeeReader(src, dst), limit+1))
	if err != nil {
		return n, false, err
	}
	return n, n > limit, nil
}

func (s *Server) taggerAutoTagActive() bool {
	return s.tagger != nil && s.tagger.AutoTagEnabled()
}

func (s *Server) stageUploadBatch(userID, batchID string, libID int, libPath string, files []string) {
	key := userID + ":" + batchID
	now := time.Now()
	s.uploadBatchMu.Lock()
	defer s.uploadBatchMu.Unlock()
	if s.uploadBatches == nil {
		s.uploadBatches = make(map[string]*uploadBatch)
	}
	s.pruneUploadBatchesLocked(now)
	b, ok := s.uploadBatches[key]
	if !ok {
		b = &uploadBatch{libID: libID, libPath: libPath}
		s.uploadBatches[key] = b
	}
	if b.libID == 0 {
		b.libID = libID
		b.libPath = libPath
	}
	b.files = append(b.files, files...)
	b.updatedAt = now
}

func (s *Server) popUploadBatch(userID, batchID string, libID int, libPath string, extra []string) ([]string, int, string) {
	key := userID + ":" + batchID
	now := time.Now()
	s.uploadBatchMu.Lock()
	defer s.uploadBatchMu.Unlock()
	if s.uploadBatches == nil {
		return extra, libID, libPath
	}
	s.pruneUploadBatchesLocked(now)
	b, ok := s.uploadBatches[key]
	if !ok {
		return extra, libID, libPath
	}
	delete(s.uploadBatches, key)
	all := append(b.files, extra...)
	if b.libID != 0 {
		libID = b.libID
		libPath = b.libPath
	}
	return all, libID, libPath
}

func (s *Server) hasUploadBatch(userID, batchID string) bool {
	key := userID + ":" + batchID
	s.uploadBatchMu.Lock()
	defer s.uploadBatchMu.Unlock()
	if s.uploadBatches == nil {
		return false
	}
	_, ok := s.uploadBatches[key]
	return ok
}

func (s *Server) pruneUploadBatchesLocked(now time.Time) {
	for k, b := range s.uploadBatches {
		if now.Sub(b.updatedAt) > uploadBatchTTL {
			delete(s.uploadBatches, k)
		}
	}
}

func (s *Server) uploadHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)

	q := r.URL.Query()
	sid := q.Get("sid")
	batchID := strings.TrimSpace(q.Get("batchId"))
	batchCompleteStr := strings.TrimSpace(q.Get("batchComplete"))
	defaultRelPath := q.Get("relativePath")

	taggerActive := s.taggerAutoTagActive()
	maxBytes := int64(s.config.UploadMaxMB) << 20

	var (
		target         uploadTarget
		targetResolved bool
		uploads        []types.Upload
		skipped        []types.UploadSkipped
		audioPaths     []string
		hasCompanion   bool
		fileCount      int
	)

	ensureTarget := func() error {
		if targetResolved {
			return nil
		}
		t, err := s.resolveUploadTarget(ctx, user, sid)
		if err != nil {
			return err
		}
		target = t
		targetResolved = true
		return nil
	}

	processPart := func(rawFilename, relPath string, src io.Reader) (int, string) {
		dirRel, name, rerr := sanitizeRelativePath(relPath, rawFilename)
		if rerr != nil {
			return subsonic.ErrMissingParameter, rerr.Error()
		}
		ext := strings.TrimPrefix(strings.ToLower(filepath.Ext(name)), ".")
		archExt := uploadArchiveExt(name)
		archive := archExt != ""
		companion := isCompanionExt(ext)
		if archExt == "txz" {
			return subsonic.ErrMissingParameter, ".txz/.tar.xz (xz) archives are not supported in this build — repack as .tar.gz/.tgz or .tar.bz2/.tbz2"
		}
		if name == "" || (!scanner.IsAudioExt(ext) && !archive && !companion) {
			return subsonic.ErrMissingParameter, "not a supported upload (audio: .flac .mp3 .ogg .opus .m4a .aac .wav .aiff .ape .wv .dsf · companions: .jpg .jpeg .png .webp .lrc .txt · archives: .zip .tar .tar.gz .tgz .tar.bz2 .tbz2)"
		}

		if err := ensureTarget(); err != nil {
			var re *uploadResolveError
			if errors.As(err, &re) {
				return re.code, re.msg
			}
			return subsonic.ErrGeneric, err.Error()
		}

		destDir := target.dir
		if dirRel != "" {
			destDir = filepath.Join(target.dir, dirRel)
			if !isWithinDir(target.dir, destDir) {
				return subsonic.ErrMissingParameter, "invalid relativePath: escapes upload directory"
			}
			if err := os.MkdirAll(destDir, 0o755); err != nil {
				return subsonic.ErrGeneric, "cannot create upload subdirectory: " + err.Error()
			}
		}

		tmpOut, err := os.CreateTemp(destDir, ".upload-*."+ext)
		if err != nil {
			return subsonic.ErrGeneric, "cannot write to the upload folder: " + err.Error()
		}
		tmp := tmpOut.Name()
		n, overflow, err := copyLimited(tmpOut, src, maxBytes)
		closeErr := tmpOut.Close()
		if err == nil {
			err = closeErr
		}
		if overflow {
			_ = os.Remove(tmp)
			return subsonic.ErrMissingParameter, fmt.Sprintf("file exceeds ONZOKU_UPLOAD_MAX_MB (%d MB)", s.config.UploadMaxMB)
		}
		if err != nil {
			_ = os.Remove(tmp)
			var maxErr *http.MaxBytesError
			if errors.As(err, &maxErr) {
				return subsonic.ErrMissingParameter, fmt.Sprintf("file exceeds ONZOKU_UPLOAD_MAX_MB (%d MB)", s.config.UploadMaxMB)
			}
			s.log.Warn("upload: write failed", "name", name, "err", err)
			return subsonic.ErrGeneric, "failed to save uploaded file: " + err.Error()
		}

		if companion {
			dst := filepath.Join(destDir, name)
			if err := os.Rename(tmp, dst); err != nil {
				_ = os.Remove(tmp)
				return subsonic.ErrGeneric, "cannot finalize companion file: " + err.Error()
			}
			hasCompanion = true
			fileCount++
			return 0, ""
		}

		if archive {
			dst, err := uniqueUploadPath(destDir, name)
			if err != nil {
				_ = os.Remove(tmp)
				return subsonic.ErrGeneric, "cannot allocate upload path: " + err.Error()
			}
			if err := os.Rename(tmp, dst); err != nil {
				_ = os.Remove(tmp)
				return subsonic.ErrGeneric, "cannot finalize the uploaded file: " + err.Error()
			}
			archUploads, archSkipped, archAudio, archComp, code, msg := s.processArchiveUpload(ctx, dst, destDir, target, taggerActive)
			if msg != "" {
				return code, msg
			}
			uploads = append(uploads, archUploads...)
			skipped = append(skipped, archSkipped...)
			audioPaths = append(audioPaths, archAudio...)
			if archComp {
				hasCompanion = true
			}
			fileCount++
			return 0, ""
		}

		if taggerActive {
			dst, err := uniqueUploadPath(destDir, name)
			if err != nil {
				_ = os.Remove(tmp)
				return subsonic.ErrGeneric, "cannot allocate upload path: " + err.Error()
			}
			if err := os.Rename(tmp, dst); err != nil {
				_ = os.Remove(tmp)
				return subsonic.ErrGeneric, "cannot finalize uploaded file: " + err.Error()
			}
			audioPaths = append(audioPaths, dst)
			uploads = append(uploads, parseUploadPreview(dst, name, ext, n))
			fileCount++
			return 0, ""
		}

		pf, err := s.ingestUploadedAudio(ctx, tmp, target.dir, destDir, name, target.libID)
		if err != nil {
			_ = os.Remove(tmp)
			s.log.Warn("upload: ingest", "name", name, "err", err)
			return subsonic.ErrGeneric, "ingest failed: " + err.Error()
		}
		uploads = append(uploads, uploadEntryFromParsed(pf))
		audioPaths = append(audioPaths, pf.Path)
		fileCount++
		return 0, ""
	}

	if r.MultipartForm != nil {
		if sid == "" {
			sid = r.Form.Get("sid")
		}
		if batchID == "" {
			batchID = strings.TrimSpace(r.Form.Get("batchId"))
		}
		if batchCompleteStr == "" {
			batchCompleteStr = strings.TrimSpace(r.Form.Get("batchComplete"))
		}
		relPaths := r.MultipartForm.Value["relativePath"]
		fhs := r.MultipartForm.File["file"]
		for i, hdr := range fhs {
			fh, err := hdr.Open()
			if err != nil {
				s.uploadError(w, r, subsonic.ErrGeneric, "cannot read uploaded file: "+err.Error())
				return
			}
			rp := defaultRelPath
			if i < len(relPaths) && relPaths[i] != "" {
				rp = relPaths[i]
			}
			code, msg := processPart(hdr.Filename, rp, fh)
			_ = fh.Close()
			if msg != "" {
				s.uploadError(w, r, code, msg)
				return
			}
		}
	} else {
		mr, err := r.MultipartReader()
		if err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
			return
		}
		var pendingRelPath string
		for {
			part, err := mr.NextPart()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				var maxErr *http.MaxBytesError
				if errors.As(err, &maxErr) {
					s.uploadError(w, r, subsonic.ErrMissingParameter, fmt.Sprintf("file exceeds ONZOKU_UPLOAD_MAX_MB (%d MB)", s.config.UploadMaxMB))
					return
				}
				s.uploadError(w, r, subsonic.ErrGeneric, "failed to read multipart upload: "+err.Error())
				return
			}

			fieldName := part.FormName()
			if fieldName != "file" {
				rawVal, _ := io.ReadAll(io.LimitReader(part, 64<<10))
				_ = part.Close()
				val := strings.TrimSpace(string(rawVal))
				switch fieldName {
				case "sid":
					if sid == "" {
						sid = val
					}
				case "batchId":
					if batchID == "" {
						batchID = val
					}
				case "batchComplete":
					if batchCompleteStr == "" {
						batchCompleteStr = val
					}
				case "relativePath":
					pendingRelPath = val
				}
				continue
			}

			rp := defaultRelPath
			if pendingRelPath != "" {
				rp = pendingRelPath
				pendingRelPath = ""
			}
			code, msg := processPart(part.FileName(), rp, part)
			_ = part.Close()
			if msg != "" {
				s.uploadError(w, r, code, msg)
				return
			}
		}
	}

	batchComplete := true
	if batchID != "" {
		batchComplete = strings.EqualFold(batchCompleteStr, "true") || batchCompleteStr == "1"
	}

	if fileCount == 0 {
		if batchID == "" || !batchComplete || !taggerActive || !s.hasUploadBatch(user.ID, batchID) {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
			return
		}
	}

	taggerStatus := "disabled"
	taggerQueueID := ""
	var taggerQueueIDs []string

	if taggerActive {
		if batchID != "" && !batchComplete {
			if len(audioPaths) > 0 {
				s.stageUploadBatch(user.ID, batchID, target.libID, target.libPath, audioPaths)
			}
			taggerStatus = "batching"
		} else {
			toEnqueue := audioPaths
			enqLibID := target.libID
			enqLibPath := target.libPath
			if batchID != "" {
				toEnqueue, enqLibID, enqLibPath = s.popUploadBatch(user.ID, batchID, target.libID, target.libPath, audioPaths)
			}
			if len(toEnqueue) > 0 {
				items, err := s.tagger.EnqueueUploadClustered(s.bgCtx, enqLibID, enqLibPath, toEnqueue)
				if err != nil {
					s.log.Warn("tagger: enqueue upload failed, falling back to direct ingest", "libraryId", enqLibID, "dir", enqLibPath, "err", err)
					if s.scanner != nil {
						for _, p := range toEnqueue {
							if _, ierr := s.ingestUploadedAudio(ctx, p, enqLibPath, filepath.Dir(p), filepath.Base(p), enqLibID); ierr != nil {
								s.log.Warn("upload: fallback ingest failed", "path", p, "err", ierr)
							}
						}
					}
				} else if len(items) > 0 {
					taggerStatus = "queued"
					taggerQueueID = items[0].ID
					if len(items) > 1 {
						taggerQueueIDs = make([]string, 0, len(items))
						for _, it := range items {
							if it != nil && it.ID != "" {
								taggerQueueIDs = append(taggerQueueIDs, it.ID)
							}
						}
					}
				}
			}
		}
	} else if hasCompanion && batchComplete && targetResolved && s.scanner != nil {
		if _, _, err := s.scanner.Trigger(s.bgCtx, target.libID); err != nil {
			s.log.Debug("upload: companion rescan trigger", "libraryId", target.libID, "err", err)
		}
	}

	if s.webhooks != nil && len(uploads) > 0 {
		trackIDs := make([]string, 0, len(uploads))
		for _, u := range uploads {
			if u.ID != "" {
				trackIDs = append(trackIDs, u.ID)
			}
		}
		s.webhooks.Emit(webhooks.EventUploadCompleted, map[string]any{
			"username":      user.Username,
			"uploadedCount": len(uploads),
			"skippedCount":  len(skipped),
			"trackIds":      trackIDs,
		})
	}

	resp := subsonic.NewResponse(nil)
	resp.Upload = &types.UploadResult{
		Uploads:        uploads,
		Skipped:        skipped,
		TaggerStatus:   taggerStatus,
		TaggerQueueID:  taggerQueueID,
		TaggerQueueIDs: taggerQueueIDs,
	}
	s.respond(w, r, resp)
}

func parseUploadPreview(path, name, ext string, size int64) types.Upload {
	if pf, err := scanner.ParseFile(path); err == nil && pf != nil {
		return uploadEntryFromParsed(pf)
	}
	return types.Upload{
		Title:  strings.TrimSuffix(name, filepath.Ext(name)),
		Suffix: ext,
		Size:   size,
	}
}

func (s *Server) ingestUploadedAudio(ctx context.Context, tmpPath, uploadRoot, destDir, name string, libID int) (*scanner.ParsedFile, error) {
	parsed, err := scanner.ParseFile(tmpPath)
	if err != nil {
		return nil, err
	}
	cleanDst := filepath.Join(destDir, name)
	parsed.Path = cleanDst
	parsed.Track.FolderID = destDir

	matched := s.findUploadMatch(ctx, libID, uploadRoot, cleanDst, parsed)
	dst := cleanDst
	preserveID := ""
	oldPath := ""
	if matched != nil {
		preserveID = matched.ID
		if matched.Path != cleanDst {
			oldPath = matched.Path
		}
	} else if tmpPath != cleanDst {
		var uerr error
		dst, uerr = uniqueUploadPath(destDir, name)
		if uerr != nil {
			return nil, fmt.Errorf("allocate upload path: %w", uerr)
		}
	}
	if tmpPath != dst {
		if err := os.Rename(tmpPath, dst); err != nil {
			return nil, fmt.Errorf("finalize upload: %w", err)
		}
	}
	pf, err := s.scanner.IngestOneWithID(ctx, dst, libID, preserveID)
	if err != nil {
		_ = os.Remove(dst)
		return nil, err
	}
	if oldPath != "" {
		if merr := s.store.Scanner.MoveTrack(ctx, matched.ID, cleanDst, destDir); merr != nil {
			_ = os.Remove(dst)
			return nil, merr
		}
		_ = os.Remove(oldPath)
		_ = s.store.Scanner.DeleteScanFileByPath(ctx, oldPath)
	}
	return pf, nil
}

func (s *Server) findUploadMatch(ctx context.Context, libID int, uploadRoot, targetPath string, parsed *scanner.ParsedFile) *db.TrackMatchCandidate {
	all, err := s.store.Scanner.ListLibraryTrackMatchCandidates(ctx, libID)
	if err != nil || len(all) == 0 {
		return nil
	}
	prefix := uploadRoot + string(filepath.Separator)
	scoped := make([]db.TrackMatchCandidate, 0, len(all))
	for _, c := range all {
		if c.Path == uploadRoot || strings.HasPrefix(c.Path, prefix) {
			if c.Path == targetPath {
				cc := c
				return &cc
			}
			scoped = append(scoped, c)
		}
	}
	return scanner.MatchTrackCandidate(parsed, scoped)
}

func uploadEntryFromParsed(pf *scanner.ParsedFile) types.Upload {
	up := types.Upload{
		ID:     pf.Track.ID,
		Title:  pf.Track.Title,
		Artist: pf.Track.DisplayArtist,
		Album:  pf.Track.Album,
		Genre:  pf.Track.Genre,
		Suffix: pf.Track.Suffix,
		Size:   pf.Track.Size,
	}
	if pf.Track.TrackNumber > 0 {
		v := pf.Track.TrackNumber
		up.TrackNumber = &v
	}
	if pf.Track.Year > 0 {
		v := pf.Track.Year
		up.Year = &v
	}
	if pf.Track.BPM > 0 {
		v := pf.Track.BPM
		up.BPM = &v
	}
	return up
}

var archiveExts = map[string]bool{
	"zip": true, "tar": true, "tgz": true, "tbz2": true, "txz": true,
}

func uploadArchiveExt(name string) string {
	lower := strings.ToLower(name)
	switch {
	case strings.HasSuffix(lower, ".tar.gz"):
		return "tar.gz"
	case strings.HasSuffix(lower, ".tar.bz2"):
		return "tar.bz2"
	case strings.HasSuffix(lower, ".tar.xz"):
		return "txz"
	}
	ext := strings.TrimPrefix(strings.ToLower(filepath.Ext(name)), ".")
	if archiveExts[ext] {
		return ext
	}
	return ""
}

const (
	archiveMaxFiles   = 500
	archiveMaxEntries = 10000
)

type archiveWalk struct {
	destDir  string
	maxFile  int64
	maxTotal int64
	entries  int
	files    int
	unpacked int64
	audio    []string
	skipped  []types.UploadSkipped
}

func (a *archiveWalk) entry(name string, size int64, r io.Reader, isDir bool) error {
	a.entries++
	if a.entries > archiveMaxEntries {
		return &archiveClientError{msg: fmt.Sprintf("archive has too many entries (cap %d)", archiveMaxEntries)}
	}
	dest := filepath.Join(a.destDir, name)
	if dest != a.destDir && !strings.HasPrefix(dest, a.destDir+string(filepath.Separator)) {
		return &archiveClientError{msg: fmt.Sprintf("archive entry %q escapes the upload folder (zip-slip)", name)}
	}
	if isDir || dest == a.destDir {
		if err := os.MkdirAll(dest, 0o755); err != nil {
			return err
		}
		return nil
	}
	a.files++
	if a.files > archiveMaxFiles {
		return &archiveClientError{msg: fmt.Sprintf("archive has too many files (cap %d)", archiveMaxFiles)}
	}
	ext := strings.TrimPrefix(strings.ToLower(filepath.Ext(dest)), ".")
	cls := scanner.Classify(ext)
	if cls == "other" && !isCompanionExt(ext) {
		reason := "not audio (kept: audio files, art, .lrc/.txt sidecars)"
		if uploadArchiveExt(dest) != "" {
			reason = "nested archive (not unpacked)"
		}
		a.skipped = append(a.skipped, types.UploadSkipped{Name: name, Reason: reason})
		return nil
	}
	if size > a.maxFile {
		a.skipped = append(a.skipped, types.UploadSkipped{Name: name, Reason: fmt.Sprintf("exceeds ONZOKU_UPLOAD_MAX_MB (%d MB) per file", a.maxFile>>20)})
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	dest, uerr := uniqueUploadPath(filepath.Dir(dest), filepath.Base(dest))
	if uerr != nil {
		return uerr
	}
	out, err := os.OpenFile(dest, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	written, overflow, err := copyLimited(out, r, a.maxFile)
	closeErr := out.Close()
	if err == nil {
		err = closeErr
	}
	if overflow {
		_ = os.Remove(dest)
		return &archiveClientError{msg: fmt.Sprintf("entry %q exceeds ONZOKU_UPLOAD_MAX_MB (%d MB) per file", name, a.maxFile>>20)}
	}
	if err != nil {
		_ = os.Remove(dest)
		return fmt.Errorf("extract entry %q: %w", name, err)
	}
	a.unpacked += written
	if a.unpacked > a.maxTotal {
		_ = os.Remove(dest)
		return &archiveClientError{msg: fmt.Sprintf("archive unpacks to more than ONZOKU_UPLOAD_MAX_UNPACKED_MB (%d MB)", a.maxTotal>>20)}
	}
	if cls == "audio" {
		a.audio = append(a.audio, dest)
	}
	return nil
}

func (s *Server) extractArchive(dst, destDir string, maxFile, maxTotal int64) ([]string, []types.UploadSkipped, error) {
	a := &archiveWalk{destDir: destDir, maxFile: maxFile, maxTotal: maxTotal}
	f, err := os.Open(dst)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = f.Close() }()

	switch strings.TrimPrefix(strings.ToLower(filepath.Ext(dst)), ".") {
	case "zip":
		fi, err := f.Stat()
		if err != nil {
			return nil, nil, err
		}
		zr, err := zip.NewReader(f, fi.Size())
		if err != nil {
			return nil, nil, &archiveClientError{msg: fmt.Sprintf("corrupt zip: %v", err)}
		}
		for _, h := range zr.File {
			err := func() error {
				var r io.Reader
				if !h.FileInfo().IsDir() {
					er, err := h.Open()
					if err != nil {
						return &archiveClientError{msg: fmt.Sprintf("corrupt zip entry %q: %v", h.Name, err)}
					}
					defer func() { _ = er.Close() }()
					r = er
				}
				return a.entry(h.Name, int64(h.UncompressedSize64), r, h.FileInfo().IsDir())
			}()
			if err != nil {
				return nil, nil, err
			}
		}
	default:
		var zr io.Reader = f
		var limited *io.LimitedReader
		lowerDst := strings.ToLower(dst)
		if strings.HasSuffix(lowerDst, ".tgz") || strings.HasSuffix(lowerDst, ".tar.gz") {
			gz, err := gzip.NewReader(f)
			if err != nil {
				return nil, nil, &archiveClientError{msg: fmt.Sprintf("corrupt gzip: %v", err)}
			}
			defer func() { _ = gz.Close() }()
			limited = &io.LimitedReader{R: gz, N: maxTotal + 1}
			zr = limited
		} else if strings.HasSuffix(lowerDst, ".tbz2") || strings.HasSuffix(lowerDst, ".tar.bz2") {
			limited = &io.LimitedReader{R: bzip2.NewReader(f), N: maxTotal + 1}
			zr = limited
		}
		tr := tar.NewReader(zr)
		for {
			h, err := tr.Next()
			if limited != nil && limited.N == 0 {
				return nil, nil, &archiveClientError{msg: fmt.Sprintf("archive unpacks to more than ONZOKU_UPLOAD_MAX_UNPACKED_MB (%d MB)", maxTotal>>20)}
			}
			if err == io.EOF {
				break
			}
			if err != nil {
				return nil, nil, &archiveClientError{msg: fmt.Sprintf("corrupt tar: %v", err)}
			}
			switch h.Typeflag {
			case tar.TypeDir:
				if err := a.entry(h.Name, 0, nil, true); err != nil {
					return nil, nil, err
				}
			case tar.TypeReg, 0:
				if err := a.entry(h.Name, h.Size, tr, false); err != nil {
					if limited != nil && limited.N == 0 {
						return nil, nil, &archiveClientError{msg: fmt.Sprintf("archive unpacks to more than ONZOKU_UPLOAD_MAX_UNPACKED_MB (%d MB)", maxTotal>>20)}
					}
					return nil, nil, err
				}
				if limited != nil && limited.N == 0 {
					return nil, nil, &archiveClientError{msg: fmt.Sprintf("archive unpacks to more than ONZOKU_UPLOAD_MAX_UNPACKED_MB (%d MB)", maxTotal>>20)}
				}
			case tar.TypeSymlink, tar.TypeLink:
				a.entries++
				if a.entries > archiveMaxEntries {
					return nil, nil, &archiveClientError{msg: fmt.Sprintf("archive has too many entries (cap %d)", archiveMaxEntries)}
				}
				reason := "tar symlink (not followed)"
				if h.Typeflag == tar.TypeLink {
					reason = "tar hardlink (not followed)"
				}
				a.skipped = append(a.skipped, types.UploadSkipped{Name: h.Name, Reason: reason})
			default:
			}
		}
	}
	return a.audio, a.skipped, nil
}

func (s *Server) processArchiveUpload(ctx context.Context, dst, destDir string, target uploadTarget, taggerActive bool) ([]types.Upload, []types.UploadSkipped, []string, bool, int, string) {
	maxFile := int64(s.config.UploadMaxMB) << 20
	maxTotal := int64(s.config.UploadMaxUnpackedMB) << 20

	stageDir, err := os.MkdirTemp(destDir, ".upload-stage-*")
	if err != nil {
		_ = os.Remove(dst)
		return nil, nil, nil, false, subsonic.ErrGeneric, "cannot create archive staging folder: " + err.Error()
	}
	defer func() { _ = os.RemoveAll(stageDir) }()

	stagedAudio, skipped, err := s.extractArchive(dst, stageDir, maxFile, maxTotal)
	if err != nil {
		_ = os.Remove(dst)
		s.log.Warn("upload: archive extract", "path", dst, "err", err)
		var ce *archiveClientError
		if errors.As(err, &ce) {
			return nil, nil, nil, false, subsonic.ErrMissingParameter, "archive: " + ce.msg
		}
		return nil, nil, nil, false, subsonic.ErrGeneric, "archive I/O error: " + err.Error()
	}

	audioSet := make(map[string]bool, len(stagedAudio))
	for _, p := range stagedAudio {
		audioSet[p] = true
	}

	// Move companion files (art, lyrics, txt) to their clean relative destinations first.
	hasCompanion := false
	walkErr := filepath.WalkDir(stageDir, func(path string, d os.DirEntry, werr error) error {
		if werr != nil || d.IsDir() || audioSet[path] {
			return werr
		}
		rel, err := filepath.Rel(stageDir, path)
		if err != nil {
			return err
		}
		outDir := filepath.Join(destDir, filepath.Dir(rel))
		if err := os.MkdirAll(outDir, 0o755); err != nil {
			return err
		}
		cleanDst := filepath.Join(outDir, filepath.Base(rel))
		if err := os.Rename(path, cleanDst); err != nil {
			return err
		}
		hasCompanion = true
		return nil
	})
	if walkErr != nil {
		_ = os.Remove(dst)
		s.log.Warn("upload: move staged companion files", "path", dst, "err", walkErr)
		return nil, nil, nil, false, subsonic.ErrGeneric, "cannot finalize extracted archive files: " + walkErr.Error()
	}

	sort.Strings(stagedAudio)
	uploads := make([]types.Upload, 0, len(stagedAudio))
	finalAudio := make([]string, 0, len(stagedAudio))
	var firstFail string

	for _, sp := range stagedAudio {
		rel, err := filepath.Rel(stageDir, sp)
		if err != nil {
			if firstFail == "" {
				firstFail = filepath.Base(sp) + ": " + err.Error()
			}
			continue
		}
		outDir := filepath.Join(destDir, filepath.Dir(rel))
		if err := os.MkdirAll(outDir, 0o755); err != nil {
			if firstFail == "" {
				firstFail = filepath.Base(sp) + ": " + err.Error()
			}
			continue
		}
		baseName := filepath.Base(rel)

		if taggerActive {
			outPath, uerr := uniqueUploadPath(outDir, baseName)
			if uerr != nil {
				if firstFail == "" {
					firstFail = baseName + ": " + uerr.Error()
				}
				continue
			}
			if err := os.Rename(sp, outPath); err != nil {
				if firstFail == "" {
					firstFail = baseName + ": " + err.Error()
				}
				continue
			}
			var size int64
			if fi, serr := os.Stat(outPath); serr == nil {
				size = fi.Size()
			}
			ext := strings.TrimPrefix(strings.ToLower(filepath.Ext(baseName)), ".")
			uploads = append(uploads, parseUploadPreview(outPath, baseName, ext, size))
			finalAudio = append(finalAudio, outPath)
			continue
		}

		// Match while still in stageDir so re-uploading an existing track replaces
		// cleanDst in place without drifting to " (1)", " (2)".
		pf, ierr := s.ingestUploadedAudio(ctx, sp, target.dir, outDir, baseName, target.libID)
		if ierr != nil {
			_ = os.Remove(sp)
			s.log.Warn("upload: archive ingest", "path", sp, "err", ierr)
			if firstFail == "" {
				firstFail = baseName + ": " + ierr.Error()
			}
			continue
		}
		uploads = append(uploads, uploadEntryFromParsed(pf))
		finalAudio = append(finalAudio, pf.Path)
	}

	if firstFail != "" {
		return nil, nil, nil, false, subsonic.ErrGeneric, "ingest failed for " + firstFail + " — the archive and the ingested files are kept (rescan to pick up the rest)"
	}

	if err := os.Remove(dst); err != nil {
		s.log.Warn("upload: remove archive", "path", dst, "err", err)
	}

	return uploads, skipped, finalAudio, hasCompanion, 0, ""
}

func (s *Server) uploadError(w http.ResponseWriter, r *http.Request, code int, msg string) {
	e := subsonic.NewError(code)
	e.Message = msg
	s.respondError(w, r, e)
}

func (s *Server) invalidateIngested(pf *scanner.ParsedFile) {
	users, err := s.store.Users.GetAllUsers(context.Background())
	if err != nil || len(users) == 0 {
		return
	}
	artistIDs := map[string]bool{}
	for _, a := range pf.Artists {
		artistIDs[a.ID] = true
	}
	for _, a := range pf.Album.Artists {
		artistIDs[a.ID] = true
	}
	if pf.Album.AlbumArtist != "" {
		artistIDs[scanner.ArtistID(pf.Album.AlbumArtist)] = true
	}
	artistIDs[scanner.ArtistID("Various Artists")] = true
	libGen := s.libAccessGen()
	for _, u := range users {
		s.cache.Metadata.Delete(fmt.Sprintf("track:%s:%d:%s", u.ID, libGen, pf.Track.ID))
		s.cache.Metadata.Delete(fmt.Sprintf("album:%s:%d:%s", u.ID, libGen, pf.Album.ID))
		for id := range artistIDs {
			s.cache.Metadata.Delete(fmt.Sprintf("artist:%s:%d:%s", u.ID, libGen, id))
		}
	}
}

func (s *Server) onzokuUploadLibraryHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)
	action := r.Form.Get("action")
	if action == "" {
		action = "status"
	}
	var err error
	action, err = admin.Action(action, "status", "share", "unshare")
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		return
	}
	libID, err := s.store.Core.GetLibraryOwnedBy(ctx, user.ID)
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	if libID == 0 {
		if action == "status" {
			s.respondOK(w, r)
			return
		}
		s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
		return
	}
	switch action {
	case "share", "unshare":
		if err := s.setLibraryGlobal(ctx, libID, user.ID, action == "share"); err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
		s.clearAuthCache()
		s.respondOK(w, r)
	default:
		lib, err := s.store.Core.GetLibrary(ctx, libID)
		if err != nil || lib == nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
			return
		}
		accessCount, err := s.store.Users.CountLibraryAccess(ctx, libID)
		if err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
		users, err := s.store.Users.GetAllUsers(ctx)
		if err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
		resp := subsonic.NewResponse(nil)
		resp.OnzokuUploadLibrary = &types.OnzokuUploadLibrary{
			ID:          lib.ID,
			Name:        lib.Name,
			Path:        lib.Path,
			Owner:       user.Username,
			Shared:      len(users) > 0 && accessCount == len(users),
			Songs:       lib.TotalSongs,
			AccessCount: accessCount,
			UserCount:   len(users),
		}
		s.respond(w, r, resp)
	}
}

func (s *Server) setLibraryGlobal(ctx context.Context, libraryID int, ownerID string, global bool) error {
	if !global {
		if err := s.store.Users.RevokeLibraryAccessForAllExcept(ctx, libraryID, ownerID); err != nil {
			return err
		}
		if s.cache != nil {
			s.cache.ClearMetadata()
		}
		refs, err := s.store.Tracks.ListLibraryTrackRefs(ctx, libraryID)
		if err != nil {
			return err
		}
		users, err := s.store.Users.GetAllUsers(ctx)
		if err != nil {
			return err
		}
		libGen := s.libAccessGen()
		for _, u := range users {
			if u.ID == ownerID {
				continue
			}
			for _, ref := range refs {
				s.cache.Metadata.Delete(fmt.Sprintf("track:%s:%d:%s", u.ID, libGen, ref.TrackID))
				if ref.AlbumID != "" {
					s.cache.Metadata.Delete(fmt.Sprintf("album:%s:%d:%s", u.ID, libGen, ref.AlbumID))
				}
				if ref.ArtistID != "" {
					s.cache.Metadata.Delete(fmt.Sprintf("artist:%s:%d:%s", u.ID, libGen, ref.ArtistID))
				}
			}
			s.ensureSonicCache().InvalidateUser(u.ID)
		}
		return nil
	}
	users, err := s.store.Users.GetAllUsers(ctx)
	if err != nil {
		return err
	}
	for _, u := range users {
		if err := s.store.Users.GrantLibraryAccess(ctx, u.ID, libraryID); err != nil {
			return err
		}
		s.ensureSonicCache().InvalidateUser(u.ID)
	}
	return nil
}
