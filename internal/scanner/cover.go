package scanner

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/gif"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"sort"
	"strings"

	_ "golang.org/x/image/bmp"
	"golang.org/x/image/draw"
	_ "golang.org/x/image/webp"

	"github.com/pulsar-dt/onzoku/internal/db"
)

const (
	coverTierSmall  = 120
	coverTierMedium = 220
	coverTierLarge  = 384

	maxCoverBytes  = 25 << 20 // 25 MiB
	maxCoverDim    = 8192
	maxCoverPixels = 64_000_000
)

var errInvalidCover = errors.New("invalid cover image")

func validateCoverImage(data []byte) error {
	if len(data) == 0 {
		return fmt.Errorf("%w: empty", errInvalidCover)
	}
	if len(data) > maxCoverBytes {
		return fmt.Errorf("%w: %d bytes exceeds max %d", errInvalidCover, len(data), maxCoverBytes)
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return fmt.Errorf("%w: %v", errInvalidCover, err)
	}
	if cfg.Width <= 0 || cfg.Height <= 0 {
		return fmt.Errorf("%w: invalid dimensions %dx%d", errInvalidCover, cfg.Width, cfg.Height)
	}
	if cfg.Width > maxCoverDim || cfg.Height > maxCoverDim || int64(cfg.Width)*int64(cfg.Height) > maxCoverPixels {
		return fmt.Errorf("%w: dimensions %dx%d exceed limit", errInvalidCover, cfg.Width, cfg.Height)
	}
	return nil
}

func isCoverName(name string) bool {
	b := strings.ToLower(strings.TrimSuffix(name, filepath.Ext(name)))
	return strings.HasPrefix(b, "cover") || strings.HasPrefix(b, "folder") || strings.HasPrefix(b, "front")
}

func fileExists(path string) bool {
	if path == "" {
		return false
	}
	fi, err := os.Stat(path)
	return err == nil && fi.Mode().IsRegular()
}

func (e *Engine) coversPhase(ctx context.Context, scanID int, dirtyAlbums map[string]bool, hasDeletes bool) bool {
	var ids []string
	if dirtyAlbums == nil {
		var err error
		ids, err = e.store.Scanner.ListAlbumIDs(ctx)
		if err != nil {
			e.log.Error("covers: list albums", "err", err)
			return false
		}
	} else {
		ids = make([]string, 0, len(dirtyAlbums))
		for id := range dirtyAlbums {
			ids = append(ids, id)
		}
		sort.Strings(ids)
	}
	for _, id := range ids {
		if e.pauseTripped(scanID) {
			return true
		}
		if err := e.resolveAlbumCover(ctx, id); err != nil {
			e.log.Warn("covers: album", "album", id, "err", err)
		}
	}
	if dirtyAlbums == nil {
		e.cleanupOrphans(ctx)
		e.setArtistCovers(ctx)
	} else if len(ids) > 0 || hasDeletes {
		if hasDeletes || len(ids) > dirtyAlbumFinalizeThreshold {
			e.cleanupOrphans(ctx)
		}
		if len(ids) <= dirtyAlbumFinalizeThreshold {
			e.setArtistCoversForAlbums(ctx, ids)
		} else {
			e.setArtistCovers(ctx)
		}
	}
	return false
}

func (e *Engine) findFolderArt(ctx context.Context, albumID string) string {
	dirs, err := e.store.Scanner.AlbumDirs(ctx, albumID)
	if err != nil || len(dirs) == 0 {
		return ""
	}
	sort.Strings(dirs)
	for _, dir := range dirs {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		var cands []string
		for _, en := range entries {
			if en.IsDir() {
				continue
			}
			if !artExts[strings.TrimPrefix(strings.ToLower(filepath.Ext(en.Name())), ".")] {
				continue
			}
			if isCoverName(en.Name()) {
				cands = append(cands, en.Name())
			}
		}
		if len(cands) > 0 {
			sort.Strings(cands)
			return filepath.Join(dir, cands[0])
		}
	}
	return ""
}

func (e *Engine) resolveAlbumCover(ctx context.Context, albumID string) error {
	info, err := e.store.Scanner.AlbumCoverInfo(ctx, albumID)
	if err != nil {
		return err
	}
	if info == nil {
		return nil
	}

	emb, err := e.store.Scanner.AlbumFirstArt(ctx, albumID)
	if err != nil {
		return err
	}
	if emb != "" && !fileExists(emb) {
		emb = ""
	}
	folder := e.findFolderArt(ctx, albumID)

	var source, srcPath string
	switch info.CoverSource {
	case "":
		switch {
		case emb != "":
			source, srcPath = "embedded", emb
		case folder != "":
			source, srcPath = "folder", folder
		default:
			return nil
		}
	default:
		switch {
		case emb != "":
			source, srcPath = "embedded", emb
		case folder != "":
			source, srcPath = "folder", folder
		case info.CoverSource != "embedded" && info.CoverSource != "folder" && fileExists(info.EmbedArtPath):
			source, srcPath = info.CoverSource, info.EmbedArtPath
		default:
			e.removeAlbumArtFiles(info)
			return e.clearAlbumCover(ctx, albumID)
		}
	}

	if coverUnchanged(source, srcPath, info) {
		return nil
	}
	canonical, small, medium, large, err := e.materializeCover(albumID, srcPath)
	if err != nil {
		return err
	}
	e.writeMu.Lock()
	err = e.store.Scanner.SetAlbumCover(ctx, albumID, small, medium, large, canonical, source)
	e.writeMu.Unlock()
	return err
}

func canonicalCoverExt(srcPath string) string {
	ext := strings.TrimPrefix(strings.ToLower(filepath.Ext(srcPath)), ".")
	switch ext {
	case "jpg", "jpeg", "png", "gif", "webp", "bmp":
	default:
		ext = "jpg"
	}
	if ext == "jpeg" {
		ext = "jpg"
	}
	return ext
}

// coverUnchanged reports whether an album's cover source and materialized
// canonical + tier files are already up to date with srcPath, avoiding
// redundant image decode/resize/re-encode work.
func coverUnchanged(source, srcPath string, info *db.AlbumCoverInfo) bool {
	if info == nil || source != info.CoverSource {
		return false
	}
	if !fileExists(info.EmbedArtPath) ||
		!fileExists(info.SmallURL) ||
		!fileExists(info.MediumURL) ||
		!fileExists(info.LargeURL) {
		return false
	}
	if srcPath == info.EmbedArtPath {
		return true
	}
	canonExt := strings.TrimPrefix(strings.ToLower(filepath.Ext(info.EmbedArtPath)), ".")
	if canonicalCoverExt(srcPath) != canonExt {
		return false
	}
	srcFi, err := os.Stat(srcPath)
	if err != nil {
		return false
	}
	canonFi, err := os.Stat(info.EmbedArtPath)
	if err != nil {
		return false
	}
	if srcFi.Size() != canonFi.Size() {
		return false
	}
	srcData, err := os.ReadFile(srcPath)
	if err != nil {
		return false
	}
	canonData, err := os.ReadFile(info.EmbedArtPath)
	if err != nil {
		return false
	}
	return bytes.Equal(srcData, canonData)
}

func (e *Engine) removeAlbumArtFiles(info *db.AlbumCoverInfo) {
	if info == nil || e.dataDir == "" {
		return
	}
	albumDir := filepath.Join(e.dataDir, artDirName, "album")
	for _, p := range []string{info.EmbedArtPath, info.SmallURL, info.MediumURL, info.LargeURL} {
		if p != "" && underRoot(p, albumDir) {
			_ = os.Remove(p)
		}
	}
}

func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, ".cover-*")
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
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Chmod(perm); err != nil {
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

func coverHasAlpha(img image.Image) bool {
	type opaquer interface {
		Opaque() bool
	}
	if o, ok := img.(opaquer); ok {
		return !o.Opaque()
	}
	return false
}

func (e *Engine) materializeCover(albumID, srcPath string) (canonical, small, medium, large string, err error) {
	ext := canonicalCoverExt(srcPath)
	fi, err := os.Stat(srcPath)
	if err != nil {
		return "", "", "", "", fmt.Errorf("stat %q: %w", srcPath, err)
	}
	if fi.Size() > maxCoverBytes {
		return "", "", "", "", fmt.Errorf("%w: %q size %d exceeds max %d", errInvalidCover, srcPath, fi.Size(), maxCoverBytes)
	}
	data, err := os.ReadFile(srcPath)
	if err != nil {
		return "", "", "", "", fmt.Errorf("read %q: %w", srcPath, err)
	}
	if err := validateCoverImage(data); err != nil {
		return "", "", "", "", fmt.Errorf("validate %q: %w", srcPath, err)
	}

	img, format, derr := image.Decode(bytes.NewReader(data))
	if derr != nil || img == nil {
		if derr == nil {
			derr = errInvalidCover
		}
		return "", "", "", "", fmt.Errorf("decode %q: %w", srcPath, derr)
	}

	dir := filepath.Join(e.dataDir, artDirName, "album")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", "", "", "", err
	}
	canonical = filepath.Join(dir, albumID+"."+ext)
	if err := writeFileAtomic(canonical, data, 0o644); err != nil {
		return "", "", "", "", err
	}

	var tierExt string
	usePNGForOther := false
	switch format {
	case "jpeg":
		tierExt = "jpg"
	case "png":
		tierExt = "png"
	case "gif":
		tierExt = "gif"
	default:
		if coverHasAlpha(img) {
			usePNGForOther = true
			tierExt = "png"
		} else {
			tierExt = "jpg"
		}
	}

	// Cascade downscaling largest-to-smallest (orig -> 384 -> 220 -> 120) so we
	// only resample from the full-resolution source once.
	tiers := [3]struct {
		idx  int
		size int
	}{
		{idx: 2, size: coverTierLarge},
		{idx: 1, size: coverTierMedium},
		{idx: 0, size: coverTierSmall},
	}
	out := make([]string, 3)
	src := img
	for _, tier := range tiers {
		tp := filepath.Join(dir, fmt.Sprintf("%s.%d.%s", albumID, tier.size, tierExt))
		out[tier.idx] = tp
		resized := resizeSquare(src, tier.size)
		src = resized
		var encoded []byte
		var eerr error
		switch format {
		case "jpeg":
			encoded, eerr = jpegBytes(resized, 90)
		case "png":
			encoded, eerr = pngBytes(resized)
		case "gif":
			encoded, eerr = gifBytes(resized)
		default:
			if usePNGForOther {
				encoded, eerr = pngBytes(resized)
			} else {
				encoded, eerr = jpegBytes(resized, 90)
			}
		}
		if eerr != nil {
			return "", "", "", "", fmt.Errorf("encode tier %d: %w", tier.size, eerr)
		}
		if werr := writeFileAtomic(tp, encoded, 0o644); werr != nil {
			return "", "", "", "", werr
		}
	}
	return canonical, out[0], out[1], out[2], nil
}

func jpegBytes(img image.Image, quality int) ([]byte, error) {
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: quality}); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func pngBytes(img image.Image) ([]byte, error) {
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func gifBytes(img image.Image) ([]byte, error) {
	var buf bytes.Buffer
	if err := gif.Encode(&buf, img, nil); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func resizeSquare(img image.Image, size int) *image.RGBA {
	b := img.Bounds()
	side := b.Dx()
	if b.Dy() < side {
		side = b.Dy()
	}
	if side <= 0 {
		return image.NewRGBA(image.Rect(0, 0, size, size))
	}
	x0 := b.Min.X + (b.Dx()-side)/2
	y0 := b.Min.Y + (b.Dy()-side)/2
	crop := b.Intersect(image.Rect(x0, y0, x0+side, y0+side))
	dst := image.NewRGBA(image.Rect(0, 0, size, size))
	draw.CatmullRom.Scale(dst, dst.Bounds(), img, crop, draw.Over, nil)
	return dst
}

func (e *Engine) clearAlbumCover(ctx context.Context, albumID string) error {
	e.writeMu.Lock()
	err := e.store.Scanner.SetAlbumCover(ctx, albumID, "", "", "", "", "")
	e.writeMu.Unlock()
	return err
}

func (e *Engine) activeScanCount() int {
	e.mu.Lock()
	n := len(e.active)
	e.mu.Unlock()
	return n
}

func (e *Engine) cleanupOrphans(ctx context.Context) {
	// Skip global art garbage collection while another library scan or single-file
	// ingest is concurrently active so we never delete in-flight temp files or
	// uncommitted embedded art.
	if e.activeScanCount() > 1 || e.ingestInFlight.Load() > 0 {
		return
	}
	artDir := filepath.Join(e.dataDir, artDirName)
	albumIDs, err := e.store.Scanner.ListAlbumIDs(ctx)
	if err != nil {
		return
	}
	albumSet := make(map[string]bool, len(albumIDs))
	for _, id := range albumIDs {
		albumSet[id] = true
	}
	keep, err := e.store.Scanner.MediaEmbedArtPaths(ctx)
	if err != nil {
		return
	}

	if entries, err := os.ReadDir(artDir); err == nil {
		for _, en := range entries {
			if en.IsDir() || strings.HasPrefix(en.Name(), ".cover-") {
				continue
			}
			if !keep[filepath.Join(artDir, en.Name())] {
				_ = os.Remove(filepath.Join(artDir, en.Name()))
			}
		}
	}
	albumDir := filepath.Join(artDir, "album")
	if entries, err := os.ReadDir(albumDir); err == nil {
		for _, en := range entries {
			if en.IsDir() || strings.HasPrefix(en.Name(), ".cover-") || strings.Contains(en.Name(), ".src.") {
				continue
			}
			if id, ok := albumFileID(en.Name()); !ok || !albumSet[id] {
				_ = os.Remove(filepath.Join(albumDir, en.Name()))
			}
		}
	}
	for _, id := range albumIDs {
		info, err := e.store.Scanner.AlbumCoverInfo(ctx, id)
		if err != nil || info == nil || info.CoverSource == "" {
			continue
		}
		if !fileExists(info.EmbedArtPath) {
			_ = e.clearAlbumCover(ctx, id)
		}
	}
}

func albumFileID(name string) (string, bool) {
	if len(name) < 65 || name[64] != '.' {
		return "", false
	}
	return name[:64], true
}

func (e *Engine) setArtistCovers(ctx context.Context) {
	rows, err := e.store.Scanner.ArtistCoverModes(ctx)
	if err != nil {
		return
	}
	best := map[string]string{}
	for _, r := range rows {
		if _, ok := best[r.ArtistID]; !ok {
			best[r.ArtistID] = r.Cover
		}
	}
	type coverUpdate struct {
		id    string
		cover string
	}
	var updates []coverUpdate
	for id, cover := range best {
		if fileExists(cover) {
			updates = append(updates, coverUpdate{id: id, cover: cover})
		}
	}
	if len(updates) == 0 {
		return
	}
	for start := 0; start < len(updates); start += finalizeBatchSize {
		end := start + finalizeBatchSize
		if end > len(updates) {
			end = len(updates)
		}
		chunk := updates[start:end]
		e.writeMu.Lock()
		_ = e.store.ExecTx(ctx, func(ts *db.Store) error {
			for _, u := range chunk {
				_ = ts.Scanner.SetArtistCover(ctx, u.id, u.cover)
			}
			return nil
		})
		e.writeMu.Unlock()
	}
}

func (e *Engine) setArtistCoversForAlbums(ctx context.Context, albumIDs []string) {
	best := map[string]string{}
	for _, albumID := range albumIDs {
		rows, err := e.store.Scanner.ArtistCoverModesForAlbum(ctx, albumID)
		if err != nil {
			continue
		}
		for _, r := range rows {
			if _, ok := best[r.ArtistID]; !ok {
				best[r.ArtistID] = r.Cover
			}
		}
	}
	type coverUpdate struct {
		id    string
		cover string
	}
	var updates []coverUpdate
	for id, cover := range best {
		if fileExists(cover) {
			updates = append(updates, coverUpdate{id: id, cover: cover})
		}
	}
	if len(updates) == 0 {
		return
	}
	for start := 0; start < len(updates); start += finalizeBatchSize {
		end := start + finalizeBatchSize
		if end > len(updates) {
			end = len(updates)
		}
		chunk := updates[start:end]
		e.writeMu.Lock()
		_ = e.store.ExecTx(ctx, func(ts *db.Store) error {
			for _, u := range chunk {
				_ = ts.Scanner.SetArtistCover(ctx, u.id, u.cover)
			}
			return nil
		})
		e.writeMu.Unlock()
	}
}
