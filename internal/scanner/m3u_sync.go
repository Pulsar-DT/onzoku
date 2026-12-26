package scanner

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// ParsedM3U holds the parsed title and resolved file paths from an .m3u/.m3u8 file.
type ParsedM3U struct {
	Title   string
	Entries []string
}

// ParseM3UFile parses an .m3u or .m3u8 playlist file on disk, resolving every non-comment
// entry relative to the playlist file's directory (handling `/` and `\` separators as well
// as URL-decoded `file://` URIs).
func ParseM3UFile(m3uPath string) (*ParsedM3U, error) {
	f, err := os.Open(m3uPath)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()

	baseDir := filepath.Dir(m3uPath)
	ext := filepath.Ext(m3uPath)
	defaultTitle := strings.TrimSuffix(filepath.Base(m3uPath), ext)
	res := &ParsedM3U{
		Title: defaultTitle,
	}

	sc := bufio.NewScanner(f)
	// Allow long lines (e.g. deeply nested paths or long #EXTINF comments).
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	firstLine := true
	for sc.Scan() {
		line := sc.Text()
		if firstLine {
			line = strings.TrimPrefix(line, "\uFEFF")
			firstLine = false
		}
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "#") {
			if len(line) >= 10 && strings.EqualFold(line[:10], "#PLAYLIST:") {
				if title := strings.TrimSpace(line[10:]); title != "" {
					res.Title = title
				}
			}
			continue
		}
		resolved, ok := resolveM3UEntry(baseDir, line)
		if ok {
			res.Entries = append(res.Entries, resolved)
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	return res, nil
}

func resolveM3UEntry(baseDir, raw string) (string, bool) {
	entry := strings.TrimSpace(raw)
	if entry == "" {
		return "", false
	}
	lower := strings.ToLower(entry)
	if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") {
		return "", false
	}

	if strings.HasPrefix(lower, "file://") {
		u, err := url.Parse(entry)
		if err != nil {
			return "", false
		}
		p := u.Path
		if unesc, uerr := url.PathUnescape(p); uerr == nil {
			p = unesc
		}
		if u.Host != "" && !strings.EqualFold(u.Host, "localhost") {
			p = "/" + u.Host + p
		}
		p = strings.ReplaceAll(p, "\\", "/")
		if p == "" {
			return "", false
		}
		return filepath.Clean(filepath.FromSlash(p)), true
	}

	// Normalize Windows-style backslashes to platform separators.
	normalized := strings.ReplaceAll(entry, "\\", "/")
	if unesc, err := url.PathUnescape(normalized); err == nil && strings.Contains(normalized, "%") {
		// Only adopt unescaped path if the raw path didn't exist literally on disk.
		rawCandidate := normalized
		if !filepath.IsAbs(rawCandidate) {
			rawCandidate = filepath.Join(baseDir, filepath.FromSlash(rawCandidate))
		}
		if _, statErr := os.Stat(rawCandidate); statErr != nil {
			normalized = unesc
		}
	}

	p := filepath.FromSlash(normalized)
	if !filepath.IsAbs(p) {
		p = filepath.Join(baseDir, p)
	}
	return filepath.Clean(p), true
}

func syncedPlaylistID(sourcePath string) string {
	sum := sha256.Sum256([]byte("m3u:" + filepath.Clean(sourcePath)))
	return "m3u-" + hex.EncodeToString(sum[:8])
}

func (e *Engine) resolveSyncedPlaylistOwner(ctx context.Context, libID int) (ownerID string, public bool, err error) {
	lib, err := e.store.Core.GetLibrary(ctx, libID)
	if err != nil {
		return "", false, err
	}
	if lib != nil && lib.UserID != "" {
		return lib.UserID, false, nil
	}
	users, err := e.store.Users.GetAllUsers(ctx)
	if err != nil {
		return "", false, err
	}
	for _, u := range users {
		if u.RoleAdmin {
			return u.ID, true, nil
		}
	}
	if len(users) > 0 {
		return users[0].ID, true, nil
	}
	return "", true, nil
}

// syncM3UPlaylists synchronizes discovered .m3u/.m3u8 files under walk.root into the playlist table
// and cleans up previously synced playlists whose source .m3u/.m3u8 file was deleted.
func (e *Engine) syncM3UPlaylists(ctx context.Context, libID int, walk *walkResult) {
	if walk == nil {
		return
	}

	ownerID, isPublic, err := e.resolveSyncedPlaylistOwner(ctx, libID)
	if err != nil {
		e.log.Warn("m3u sync: resolve owner failed", "library", libID, "err", err)
		return
	}

	exactIndex, lowerIndex, err := e.store.Tracks.GetTrackPathIndex(ctx, int64(libID))
	if err != nil {
		e.log.Warn("m3u sync: load track path index failed", "library", libID, "err", err)
		return
	}

	// Also build root-relative lookup for playlists referencing paths from library root.
	cleanRoot := filepath.Clean(walk.root)
	keepPaths := make(map[string]bool, len(walk.m3uFiles))

	m3uPaths := append([]string(nil), walk.m3uFiles...)
	sort.Strings(m3uPaths)

	for _, m3uPath := range m3uPaths {
		if ctx.Err() != nil {
			return
		}
		cleanPath := filepath.Clean(m3uPath)
		keepPaths[cleanPath] = true
		if ownerID == "" {
			continue
		}

		parsed, perr := ParseM3UFile(cleanPath)
		if perr != nil {
			e.log.Warn("m3u sync: parse failed", "path", cleanPath, "err", perr)
			continue
		}

		trackIDs := make([]string, 0, len(parsed.Entries))
		for _, entryPath := range parsed.Entries {
			if tid, ok := exactIndex[entryPath]; ok {
				trackIDs = append(trackIDs, tid)
				continue
			}
			if tid, ok := lowerIndex[strings.ToLower(entryPath)]; ok {
				trackIDs = append(trackIDs, tid)
				continue
			}
			// Fallback: if entry was relative to library root instead of M3U subdir.
			if rel, rerr := filepath.Rel(filepath.Dir(cleanPath), entryPath); rerr == nil && !strings.HasPrefix(rel, "..") {
				alt := filepath.Clean(filepath.Join(cleanRoot, rel))
				if tid, ok := exactIndex[alt]; ok {
					trackIDs = append(trackIDs, tid)
					continue
				}
				if tid, ok := lowerIndex[strings.ToLower(alt)]; ok {
					trackIDs = append(trackIDs, tid)
					continue
				}
			}
		}

		title := strings.TrimSpace(parsed.Title)
		if title == "" {
			title = strings.TrimSuffix(filepath.Base(cleanPath), filepath.Ext(cleanPath))
		}
		id := syncedPlaylistID(cleanPath)
		comment := "Synced from " + filepath.Base(cleanPath)

		e.writeMu.Lock()
		_, uerr := e.store.Playlists.UpsertSyncedPlaylist(ctx, id, ownerID, title, comment, cleanPath, isPublic, trackIDs)
		e.writeMu.Unlock()
		if uerr != nil {
			e.log.Warn("m3u sync: upsert playlist failed", "path", cleanPath, "err", uerr)
		}
	}

	e.writeMu.Lock()
	var deleted int
	var derr error
	if len(walk.scopedDirs) > 0 {
		for _, sd := range walk.scopedDirs {
			n, err := e.store.Playlists.DeleteSyncedPlaylistsMissing(ctx, sd, keepPaths)
			deleted += n
			if err != nil && derr == nil {
				derr = err
			}
		}
	} else {
		deleted, derr = e.store.Playlists.DeleteSyncedPlaylistsMissing(ctx, cleanRoot, keepPaths)
	}
	e.writeMu.Unlock()
	if derr != nil {
		e.log.Warn("m3u sync: cleanup deleted playlists failed", "root", cleanRoot, "err", derr)
	} else if deleted > 0 {
		e.log.Info("m3u sync: removed stale synced playlists", "root", cleanRoot, "count", deleted)
	}
}
