package server

import (
	"archive/tar"
	"archive/zip"
	"compress/bzip2"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/rapidfuge/onzoku/internal/admin"
	"github.com/rapidfuge/onzoku/internal/db"
	"github.com/rapidfuge/onzoku/internal/scanner"
	"github.com/rapidfuge/onzoku/internal/subsonic"
	"github.com/rapidfuge/onzoku/internal/types"
)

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

func uniqueUploadPath(dir, name string) string {
	base, ext := name[:len(name)-len(filepath.Ext(name))], filepath.Ext(name)
	candidate := filepath.Join(dir, name)
	for n := 1; ; n++ {
		if _, err := os.Stat(candidate); os.IsNotExist(err) {
			return candidate
		}
		candidate = filepath.Join(dir, fmt.Sprintf("%s (%d)%s", base, n, ext))
	}
}

func (s *Server) resolveUploadFolder(ctx context.Context, user *types.User, sid string) (string, int, error) {
	if sid != "" {
		f, err := s.store.Core.GetFolder(ctx, user.ID, sid)
		if err != nil {
			return "", 0, err
		}
		if f == nil {
			// A client that only knows getMusicFolders has library ids, not
			// folder ids. Resolve a numeric sid as that library's root.
			if id, aerr := strconv.Atoi(sid); aerr == nil && id > 0 && hasLibraryAccess(user, id) {
				lib, lerr := s.store.Core.GetLibrary(ctx, id)
				if lerr != nil {
					return "", 0, lerr
				}
				if lib != nil {
					return s.uploadLibraryRoot(ctx, user, lib)
				}
			}
			return "", 0, fmt.Errorf("unknown folder %q", sid)
		}
		lib, err := s.store.Core.GetLibrary(ctx, f.LibraryID)
		if err != nil || lib == nil {
			return "", 0, fmt.Errorf("unknown library %d", f.LibraryID)
		}
		if f.ID == lib.Path {
			return s.uploadLibraryRoot(ctx, user, lib)
		}
		return f.ID, f.LibraryID, nil
	}

	libID, err := s.ensureUserUploadLibrary(ctx, user)
	if err != nil {
		return "", 0, err
	}
	lib, err := s.store.Core.GetLibrary(ctx, libID)
	if err != nil || lib == nil {
		return "", 0, fmt.Errorf("upload library %d vanished", libID)
	}
	return lib.Path, libID, nil
}

// uploadLibraryRoot is the destination for an upload aimed at a library
// root: a user-owned library keeps its root, a shared library uses the
// per-user subfolder so uploaders never collide.
func (s *Server) uploadLibraryRoot(ctx context.Context, user *types.User, lib *db.LibraryModel) (string, int, error) {
	if lib.UserID != "" {
		return lib.Path, lib.ID, nil
	}
	folderPath := filepath.Join(lib.Path, s.config.UploadFolder, user.Username)
	if err := s.ensureUploadSubfolder(ctx, lib.ID, lib.Path, folderPath); err != nil {
		return "", 0, err
	}
	return folderPath, lib.ID, nil
}

func (s *Server) ensureUploadSubfolder(ctx context.Context, libID int, root, abs string) error {
	if err := os.MkdirAll(abs, 0o755); err != nil {
		return err
	}
	for dir := abs; ; dir = filepath.Dir(dir) {
		if err := s.store.Scanner.UpsertFolder(ctx, dir, libID, filepath.Dir(dir), filepath.Base(dir)); err != nil {
			return err
		}
		if filepath.Dir(dir) == root {
			return nil
		}
	}
}

func (s *Server) ensureUserUploadLibrary(ctx context.Context, user *types.User) (int, error) {
	if id, err := s.store.Core.GetLibraryOwnedBy(ctx, user.ID); err != nil {
		return 0, err
	} else if id > 0 {
		return id, nil
	}
	path := filepath.Join(s.config.DataDir, "users", user.Username)
	abs, err := filepath.Abs(path)
	if err != nil {
		return 0, err
	}
	if id, err := s.store.Scanner.LibraryIDByPath(ctx, abs); err != nil {
		return 0, err
	} else if id > 0 {
		if err := s.store.Users.GrantLibraryAccess(ctx, user.ID, id); err != nil {
			return 0, err
		}
		return id, nil
	}
	if err := os.MkdirAll(abs, 0o755); err != nil {
		return 0, err
	}
	id, err := s.store.Scanner.UpsertLibraryOwned(ctx, user.Username+"'s uploads", abs, user.ID)
	if err != nil {
		return 0, err
	}
	if err := s.store.Users.GrantLibraryAccess(ctx, user.ID, id); err != nil {
		return 0, err
	}
	return id, nil
}

func copyLimited(dst io.Writer, src io.Reader, limit int64) (int64, bool, error) {
	n, err := io.Copy(io.Discard, io.LimitReader(io.TeeReader(src, dst), limit+1))
	if err != nil {
		return n, false, err
	}
	return n, n > limit, nil
}

func (s *Server) uploadHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)

	fh, hdr, err := r.FormFile("file")
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		return
	}
	defer fh.Close()

	name := sanitizeUploadName(hdr.Filename)
	ext := strings.TrimPrefix(strings.ToLower(filepath.Ext(name)), ".")
	archive := archiveExts[ext]
	if name == "" || (!scanner.IsAudioExt(ext) && !archive) {
		s.uploadError(w, r, subsonic.ErrMissingParameter, "not a supported upload (audio: .flac .mp3 .ogg .opus .m4a .aac .wav .aiff .ape .wv .dsf · archives: .zip .tar .tgz .tbz2)")
		return
	}
	if ext == "txz" {
		s.uploadError(w, r, subsonic.ErrMissingParameter, ".txz (xz) archives are not supported in this build — repack as .tgz or .tbz2")
		return
	}

	folderPath, libID, err := s.resolveUploadFolder(ctx, user, r.Form.Get("sid"))
	if err != nil {
		s.log.Warn("upload: resolve folder", "err", err)
		s.uploadError(w, r, subsonic.ErrGeneric, "no uploadable library (register a library with an existing path)")
		return
	}

	tmpOut, err := os.CreateTemp(folderPath, ".upload-*."+ext)
	if err != nil {
		s.uploadError(w, r, subsonic.ErrGeneric, "cannot write to the upload folder")
		return
	}
	tmp := tmpOut.Name()
	maxBytes := int64(s.config.UploadMaxMB) << 20
	n, overflow, err := copyLimited(tmpOut, fh, maxBytes)
	closeErr := tmpOut.Close()
	if err == nil {
		err = closeErr
	}
	if err != nil || overflow {
		os.Remove(tmp)
		s.uploadError(w, r, subsonic.ErrMissingParameter, fmt.Sprintf("file exceeds ONZOKU_UPLOAD_MAX_MB (%d MB)", s.config.UploadMaxMB))
		return
	}
	_ = n

	if archive {
		dst := uniqueUploadPath(folderPath, name)
		if err := os.Rename(tmp, dst); err != nil {
			os.Remove(tmp)
			s.uploadError(w, r, subsonic.ErrGeneric, "cannot finalize the uploaded file")
			return
		}
		s.finishArchiveUpload(w, r, ctx, dst, folderPath, libID)
		return
	}

	pf, err := s.ingestUploadedAudio(ctx, tmp, folderPath, name, libID)
	if err != nil {
		os.Remove(tmp)
		s.log.Warn("upload: ingest", "name", name, "err", err)
		s.uploadError(w, r, subsonic.ErrGeneric, "ingest failed: "+err.Error())
		return
	}

	resp := subsonic.NewResponse(nil)
	resp.Upload = &types.UploadResult{Uploads: []types.Upload{uploadEntryFromParsed(pf)}}
	s.respond(w, r, resp)
}

func (s *Server) ingestUploadedAudio(ctx context.Context, tmpPath, folderPath, name string, libID int) (*scanner.ParsedFile, error) {
	parsed, err := scanner.ParseFile(tmpPath)
	if err != nil {
		return nil, err
	}
	cleanDst := filepath.Join(folderPath, name)
	parsed.Path = cleanDst
	parsed.Track.FolderID = folderPath

	matched := s.findUploadMatch(ctx, libID, folderPath, cleanDst, parsed)
	dst := cleanDst
	preserveID := ""
	if matched != nil {
		preserveID = matched.ID
		if matched.Path != cleanDst {
			_ = os.Remove(matched.Path)
			_ = s.store.Scanner.DeleteScanFileByPath(ctx, matched.Path)
			if merr := s.store.Scanner.MoveTrack(ctx, matched.ID, cleanDst, folderPath); merr != nil {
				return nil, merr
			}
		}
	} else {
		dst = uniqueUploadPath(folderPath, name)
	}
	if err := os.Rename(tmpPath, dst); err != nil {
		return nil, fmt.Errorf("finalize upload: %w", err)
	}
	pf, err := s.scanner.IngestOneWithID(ctx, dst, libID, preserveID)
	if err != nil {
		_ = os.Remove(dst)
		return nil, err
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
		return fmt.Errorf("archive has too many entries (cap %d)", archiveMaxEntries)
	}
	dest := filepath.Join(a.destDir, name)
	if dest != a.destDir && !strings.HasPrefix(dest, a.destDir+string(filepath.Separator)) {
		return fmt.Errorf("archive entry %q escapes the upload folder (zip-slip)", name)
	}
	if isDir || dest == a.destDir {
		if err := os.MkdirAll(dest, 0o755); err != nil {
			return err
		}
		return nil
	}
	a.files++
	if a.files > archiveMaxFiles {
		return fmt.Errorf("archive has too many files (cap %d)", archiveMaxFiles)
	}
	ext := strings.TrimPrefix(strings.ToLower(filepath.Ext(dest)), ".")
	cls := scanner.Classify(ext)
	if cls == "other" {
		reason := "not audio (kept: audio files, art, .lrc sidecars)"
		if archiveExts[ext] {
			reason = "nested archive (not unpacked)"
		}
		a.skipped = append(a.skipped, types.UploadSkipped{Name: name, Reason: reason})
		if size > 0 {
			_, _ = io.CopyN(io.Discard, r, size)
		}
		return nil
	}
	if size > a.maxFile {
		a.skipped = append(a.skipped, types.UploadSkipped{Name: name, Reason: fmt.Sprintf("exceeds ONZOKU_UPLOAD_MAX_MB (%d MB) per file", a.maxFile>>20)})
		if size > 0 {
			_, _ = io.CopyN(io.Discard, r, size)
		}
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	out, err := os.Create(dest)
	if err != nil {
		return err
	}
	written, overflow, err := copyLimited(out, r, a.maxFile)
	closeErr := out.Close()
	if err == nil {
		err = closeErr
	}
	if err != nil || overflow {
		os.Remove(dest)
		return fmt.Errorf("entry %q exceeds ONZOKU_UPLOAD_MAX_MB (%d MB) per file", name, a.maxFile>>20)
	}
	a.unpacked += written
	if a.unpacked > a.maxTotal {
		os.Remove(dest)
		return fmt.Errorf("archive unpacks to more than ONZOKU_UPLOAD_MAX_UNPACKED_MB (%d MB)", a.maxTotal>>20)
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
	defer f.Close()

	switch strings.TrimPrefix(strings.ToLower(filepath.Ext(dst)), ".") {
	case "zip":
		fi, err := f.Stat()
		if err != nil {
			return nil, nil, err
		}
		zr, err := zip.NewReader(f, fi.Size())
		if err != nil {
			return nil, nil, fmt.Errorf("corrupt zip: %w", err)
		}
		for _, h := range zr.File {
			var r io.Reader
			if !h.FileInfo().IsDir() {
				er, err := h.Open()
				if err != nil {
					return nil, nil, fmt.Errorf("corrupt zip entry %q: %w", h.Name, err)
				}
				defer er.Close()
				r = er
			}
			if err := a.entry(h.Name, int64(h.UncompressedSize64), r, h.FileInfo().IsDir()); err != nil {
				return nil, nil, err
			}
		}
	default:
		var zr io.Reader = f
		if strings.HasSuffix(strings.ToLower(dst), ".tgz") || strings.HasSuffix(strings.ToLower(dst), ".tar.gz") {
			gz, err := gzip.NewReader(f)
			if err != nil {
				return nil, nil, fmt.Errorf("corrupt gzip: %w", err)
			}
			defer gz.Close()
			zr = gz
		} else if strings.HasSuffix(strings.ToLower(dst), ".tbz2") || strings.HasSuffix(strings.ToLower(dst), ".tar.bz2") {
			zr = bzip2.NewReader(f)
		}
		tr := tar.NewReader(zr)
		for {
			h, err := tr.Next()
			if err == io.EOF {
				break
			}
			if err != nil {
				return nil, nil, fmt.Errorf("corrupt tar: %w", err)
			}
			switch h.Typeflag {
			case tar.TypeDir:
				if err := a.entry(h.Name, 0, nil, true); err != nil {
					return nil, nil, err
				}
			case tar.TypeReg, 0:
				if err := a.entry(h.Name, h.Size, tr, false); err != nil {
					return nil, nil, err
				}
			case tar.TypeSymlink, tar.TypeLink:
				a.entries++
				if a.entries > archiveMaxEntries {
					return nil, nil, fmt.Errorf("archive has too many entries (cap %d)", archiveMaxEntries)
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

func (s *Server) finishArchiveUpload(w http.ResponseWriter, r *http.Request, ctx context.Context, dst, folderPath string, libID int) {
	maxFile := int64(s.config.UploadMaxMB) << 20
	maxTotal := int64(s.config.UploadMaxUnpackedMB) << 20

	audio, skipped, err := s.extractArchive(dst, folderPath, maxFile, maxTotal)
	if err != nil {
		s.log.Warn("upload: archive extract", "path", dst, "err", err)
		s.uploadError(w, r, subsonic.ErrMissingParameter, "archive: "+err.Error())
		return
	}

	sort.Strings(audio)
	uploads := make([]types.Upload, 0, len(audio))
	var firstFail string
	for _, p := range audio {
		preserveID := ""
		if parsed, perr := scanner.ParseFile(p); perr == nil {
			if m := s.findUploadMatch(ctx, libID, folderPath, p, parsed); m != nil {
				preserveID = m.ID
				if m.Path != p {
					_ = os.Remove(m.Path)
					_ = s.store.Scanner.DeleteScanFileByPath(ctx, m.Path)
					_ = s.store.Scanner.MoveTrack(ctx, m.ID, p, filepath.Dir(p))
				}
			}
		}
		pf, ierr := s.scanner.IngestOneWithID(ctx, p, libID, preserveID)
		if ierr != nil {
			os.Remove(p)
			s.log.Warn("upload: archive ingest", "path", p, "err", ierr)
			if firstFail == "" {
				firstFail = filepath.Base(p) + ": " + ierr.Error()
			}
			continue
		}
		uploads = append(uploads, uploadEntryFromParsed(pf))
	}
	if firstFail != "" {
		s.uploadError(w, r, subsonic.ErrGeneric, "ingest failed for "+firstFail+" — the archive and the ingested files are kept (rescan to pick up the rest)")
		return
	}

	if err := os.Remove(dst); err != nil {
		s.log.Warn("upload: remove archive", "path", dst, "err", err)
	}

	resp := subsonic.NewResponse(nil)
	resp.Upload = &types.UploadResult{Uploads: uploads, Skipped: skipped}
	s.respond(w, r, resp)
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
	for _, u := range users {
		s.cache.Metadata.Delete(fmt.Sprintf("track:%s:%s", u.ID, pf.Track.ID))
		s.cache.Metadata.Delete(fmt.Sprintf("album:%s:%s", u.ID, pf.Album.ID))
		for id := range artistIDs {
			s.cache.Metadata.Delete(fmt.Sprintf("artist:%s:%s", u.ID, id))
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
		s.respondError(w, r, subsonic.NewError(subsonic.ErrUnauthorized))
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
			s.respondError(w, r, subsonic.NewError(subsonic.ErrUnauthorized))
			return
		}
		s.respondOK(w, r)
	default:
		lib, err := s.store.Core.GetLibrary(ctx, libID)
		if err != nil || lib == nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
			return
		}
		accessCount, err := s.store.Users.CountLibraryAccess(ctx, libID)
		if err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrUnauthorized))
			return
		}
		users, err := s.store.Users.GetAllUsers(ctx)
		if err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrUnauthorized))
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
		refs, err := s.store.Tracks.ListLibraryTrackRefs(ctx, libraryID)
		if err != nil {
			return err
		}
		users, err := s.store.Users.GetAllUsers(ctx)
		if err != nil {
			return err
		}
		for _, u := range users {
			if u.ID == ownerID {
				continue
			}
			for _, ref := range refs {
				s.cache.Metadata.Delete(fmt.Sprintf("track:%s:%s", u.ID, ref.TrackID))
				if ref.AlbumID != "" {
					s.cache.Metadata.Delete(fmt.Sprintf("album:%s:%s", u.ID, ref.AlbumID))
				}
				if ref.ArtistID != "" {
					s.cache.Metadata.Delete(fmt.Sprintf("artist:%s:%s", u.ID, ref.ArtistID))
				}
			}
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
	}
	return nil
}
