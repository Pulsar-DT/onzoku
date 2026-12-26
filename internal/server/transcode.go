package server

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"log/slog"

	"github.com/pulsar-dt/onzoku/internal/transcode"
)

type transcoder struct {
	ffmpeg string
	dir    string
	budget int64
	log    *slog.Logger
	sem    chan struct{}

	ffmpegOnce  sync.Once
	ffmpegFound bool

	evictMu     sync.Mutex
	approxBytes atomic.Int64
	cacheHits   atomic.Int64
	cacheMisses atomic.Int64

	bgCtx context.Context
	bgWG  *sync.WaitGroup

	mu           sync.Mutex
	inFlight     map[string]chan struct{}
	inFlightWait time.Duration
	evicting     bool
	evictAgain   bool
}

const (
	defaultInFlightWait  = 3 * time.Second
	transcodeTouchWindow = 5 * time.Minute
	transcodeTmpBufSize  = 128 * 1024
)

func newTranscoder(ffmpegPath, dir string, budgetMB int64, workers int, log *slog.Logger) *transcoder {
	if workers < 1 {
		workers = runtime.NumCPU()
	}
	t := &transcoder{
		ffmpeg:       ffmpegPath,
		dir:          dir,
		budget:       budgetMB * 1024 * 1024,
		log:          log,
		sem:          make(chan struct{}, workers),
		inFlight:     map[string]chan struct{}{},
		inFlightWait: defaultInFlightWait,
	}
	t.sweepStaleTmp(time.Hour)
	return t
}

func (t *transcoder) sweepStaleTmp(maxAge time.Duration) {
	if t.dir == "" {
		return
	}
	entries, err := os.ReadDir(t.dir)
	if err != nil {
		return
	}
	cutoff := time.Now().Add(-maxAge)
	var total int64
	for _, e := range entries {
		if e.IsDir() {
			if e.Name() == "hls" {
				hlsRoot := filepath.Join(t.dir, "hls")
				if hlsEntries, herr := os.ReadDir(hlsRoot); herr == nil {
					for _, he := range hlsEntries {
						if !he.IsDir() {
							continue
						}
						hName := he.Name()
						hPath := filepath.Join(hlsRoot, hName)
						if strings.HasPrefix(hName, ".tmp-") {
							if info, ierr := he.Info(); ierr == nil && info.ModTime().Before(cutoff) {
								if err := os.RemoveAll(hPath); err == nil && t.log != nil {
									t.log.Debug("transcode cache: removed stale hls tmp", "name", hName)
								}
							}
							continue
						}
						total += dirTotalBytes(hPath)
					}
				}
			}
			continue
		}
		name := e.Name()
		info, err := e.Info()
		if err != nil {
			continue
		}
		if strings.HasPrefix(name, "t-") && strings.HasSuffix(name, ".tmp") {
			if info.ModTime().Before(cutoff) {
				if err := os.Remove(filepath.Join(t.dir, name)); err == nil && t.log != nil {
					t.log.Debug("transcode cache: removed stale tmp", "name", name)
				}
			}
			continue
		}
		if !strings.HasSuffix(name, ".tmp") {
			total += info.Size()
		}
	}
	t.approxBytes.Store(total)
}

func (t *transcoder) ffmpegReady() bool {
	t.ffmpegOnce.Do(func() {
		_, err := exec.LookPath(t.ffmpeg)
		t.ffmpegFound = err == nil
	})
	return t.ffmpegFound
}

func trackCacheTag(trackID string) string {
	sum := sha256.Sum256([]byte(trackID))
	return hex.EncodeToString(sum[:])[:16]
}

func entryName(trackID string, mtime int64, profileID, suffix string) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s\x00%d\x00%s", trackID, mtime, profileID)))
	return fmt.Sprintf("t-%s-%s%s", trackCacheTag(trackID), hex.EncodeToString(sum[:])[:16], suffix)
}

func (t *transcoder) cachePathFor(trackID string, mtime int64, profileID, suffix string) (string, error) {
	if t.dir == "" {
		return "", errors.New("transcode cache dir not configured")
	}
	baseDir := filepath.Clean(t.dir)
	name := entryName(trackID, mtime, profileID, suffix)
	p := filepath.Clean(filepath.Join(baseDir, name))
	if err := assertPathInDir(baseDir, p); err != nil {
		return "", err
	}
	return p, nil
}

func assertPathInDir(baseDir, targetPath string) error {
	base := filepath.Clean(baseDir)
	target := filepath.Clean(targetPath)
	rel, err := filepath.Rel(base, target)
	if err != nil || rel == "." || rel == ".." ||
		strings.HasPrefix(rel, ".."+string(filepath.Separator)) ||
		filepath.IsAbs(rel) || strings.ContainsAny(rel, "/\\") {
		return fmt.Errorf("transcode cache path %q escapes dir %q", targetPath, baseDir)
	}
	return nil
}

// InvalidateTracks drops every cache entry for the given track ids (scanner re-parse hook).
func (t *transcoder) InvalidateTracks(trackIDs []string) {
	if len(trackIDs) == 0 || t.dir == "" {
		return
	}
	entries, err := os.ReadDir(t.dir)
	if err != nil {
		return
	}
	ids := make(map[string]struct{}, len(trackIDs)*2)
	for _, id := range trackIDs {
		ids[trackCacheTag(id)] = struct{}{}
		ids[id] = struct{}{}
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		rest, ok := strings.CutPrefix(e.Name(), "t-")
		if !ok {
			continue
		}
		idx := strings.LastIndexByte(rest, '-')
		if idx <= 0 {
			continue
		}
		if _, ok := ids[rest[:idx]]; !ok {
			continue
		}
		path := filepath.Join(t.dir, e.Name())
		var size int64
		if info, ierr := e.Info(); ierr == nil {
			size = info.Size()
		}
		if err := os.Remove(path); err != nil {
			if !os.IsNotExist(err) && t.log != nil {
				t.log.Warn("transcode cache: remove", "path", path, "err", err)
			}
		} else if size > 0 {
			t.approxBytes.Add(-size)
		}
	}
	t.invalidateHLSTracks(ids)
}

func (t *transcoder) invalidateHLSTracks(ids map[string]struct{}) {
	hlsRoot := filepath.Join(t.dir, "hls")
	entries, err := os.ReadDir(hlsRoot)
	if err != nil {
		return
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		name := e.Name()
		tag, _, ok := strings.Cut(name, "-")
		if !ok {
			continue
		}
		if _, match := ids[tag]; !match {
			continue
		}
		dirPath := filepath.Join(hlsRoot, name)
		sz := dirTotalBytes(dirPath)
		if err := os.RemoveAll(dirPath); err == nil && sz > 0 {
			t.approxBytes.Add(-sz)
		}
	}
}

func dirTotalBytes(dir string) int64 {
	var total int64
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		if info, err := e.Info(); err == nil {
			total += info.Size()
		}
	}
	return total
}

func (t *transcoder) stats() (hits, misses, approxBytes int64) {
	if t == nil {
		return 0, 0, 0
	}
	return t.cacheHits.Load(), t.cacheMisses.Load(), t.approxBytes.Load()
}

func (t *transcoder) evictAsync() {
	if t.dir == "" || t.approxBytes.Load() <= t.budget {
		return
	}
	if t.bgCtx != nil && t.bgCtx.Err() != nil {
		return
	}
	t.mu.Lock()
	if t.bgCtx != nil && t.bgCtx.Err() != nil {
		t.mu.Unlock()
		return
	}
	if t.evicting {
		t.evictAgain = true
		t.mu.Unlock()
		return
	}
	t.evicting = true
	bgWG := t.bgWG
	if bgWG != nil {
		bgWG.Add(1)
	}
	t.mu.Unlock()

	go func() {
		if bgWG != nil {
			defer bgWG.Done()
		}
		for {
			t.evict()
			t.mu.Lock()
			if !t.evictAgain || (t.bgCtx != nil && t.bgCtx.Err() != nil) {
				t.evicting = false
				t.evictAgain = false
				t.mu.Unlock()
				return
			}
			t.evictAgain = false
			t.mu.Unlock()
		}
	}()
}

func (t *transcoder) evict() {
	if t.dir == "" {
		return
	}
	t.evictMu.Lock()
	defer t.evictMu.Unlock()

	entries, err := os.ReadDir(t.dir)
	if err != nil {
		return
	}
	type ent struct {
		path  string
		at    time.Time
		size  int64
		isDir bool
	}
	var list []ent
	var total int64
	for _, e := range entries {
		if e.IsDir() {
			if e.Name() == "hls" {
				hlsRoot := filepath.Join(t.dir, "hls")
				if hlsEntries, herr := os.ReadDir(hlsRoot); herr == nil {
					for _, he := range hlsEntries {
						if !he.IsDir() || strings.HasPrefix(he.Name(), ".tmp-") {
							continue
						}
						info, ierr := he.Info()
						if ierr != nil {
							continue
						}
						p := filepath.Join(hlsRoot, he.Name())
						sz := dirTotalBytes(p)
						list = append(list, ent{path: p, at: info.ModTime(), size: sz, isDir: true})
						total += sz
					}
				}
			}
			continue
		}
		if strings.HasSuffix(e.Name(), ".tmp") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		list = append(list, ent{path: filepath.Join(t.dir, e.Name()), at: info.ModTime(), size: info.Size()})
		total += info.Size()
	}
	sort.Slice(list, func(i, j int) bool { return list[i].at.Before(list[j].at) })
	for _, e := range list {
		if total <= t.budget {
			break
		}
		var rmErr error
		if e.isDir {
			rmErr = os.RemoveAll(e.path)
		} else {
			rmErr = os.Remove(e.path)
		}
		if rmErr == nil {
			total -= e.size
			if t.log != nil {
				t.log.Debug("transcode cache: evicted", "path", e.path, "bytes", e.size)
			}
		}
	}
	t.approxBytes.Store(total)
}

func (t *transcoder) touch(path string) {
	now := time.Now()
	_ = os.Chtimes(path, now, now)
}

func (t *transcoder) touchIfStale(path string, modTime time.Time) {
	if time.Since(modTime) > transcodeTouchWindow {
		t.touch(path)
	}
}

func ffmpegArgs(src string, profileID, format string, bitrateKbps int, srcCodec string, seekSec float64) []string {
	return ffmpegArgsWithFilter(src, profileID, format, bitrateKbps, srcCodec, seekSec, "")
}

func ffmpegArgsWithFilter(src string, profileID, format string, bitrateKbps int, srcCodec string, seekSec float64, audioFilter string) []string {
	args := []string{"-hide_banner", "-nostdin", "-loglevel", "error", "-vn"}
	if seekSec > 0 {
		args = append(args, "-ss", strconv.FormatFloat(seekSec, 'f', 3, 64))
	}
	args = append(args, "-i", src, "-map_metadata", "0")
	if audioFilter != "" {
		args = append(args, "-af", audioFilter)
	}
	switch format {
	case "opus":
		args = append(args, "-c:a", "libopus", "-b:a", fmt.Sprintf("%dk", bitrateKbps))
	case "aac":
		args = append(args, "-c:a", "aac", "-b:a", fmt.Sprintf("%dk", bitrateKbps))
	case "mp3":
		args = append(args, "-c:a", "libmp3lame", "-b:a", fmt.Sprintf("%dk", bitrateKbps))
	case "ogg":
		args = append(args, "-c:a", "libvorbis", "-b:a", fmt.Sprintf("%dk", bitrateKbps))
	case "flac":
		if srcCodec == "flac" && audioFilter == "" {
			args = append(args, "-c:a", "copy")
		} else {
			args = append(args, "-c:a", "flac")
		}
	}
	container, _, _, _ := transcode.ContainerFor(format)
	switch container {
	case "mp4":
		// frag_keyframe only splits on video keyframes; because -vn strips video,
		// audio-only MP4 requires -frag_duration (microseconds) so FFmpeg emits
		// small ~1s moof+mdat fragments instead of buffering the whole track into
		// a single oversized moof that forces backward seeks in linear streams.
		args = append(args, "-movflags", "frag_keyframe+empty_moov+default_base_moof", "-frag_duration", "1000000")
	case "ogg":
		args = append(args, "-page_duration", "100000")
	}
	args = append(args, "-flush_packets", "1", "-f", container, "pipe:1")
	return args
}

func (t *transcoder) encode(ctx context.Context, src string, profile *transcode.Profile, seekSec float64, cachePath string, w io.Writer) error {
	return t.encodeWithFilter(ctx, src, profile, seekSec, "", cachePath, w)
}

func (t *transcoder) encodeWithFilter(ctx context.Context, src string, profile *transcode.Profile, seekSec float64, audioFilter string, cachePath string, w io.Writer) error {
	args := ffmpegArgsWithFilter(src, profile.ID, profile.Format, profile.BitRate, srcCodecFor(src), seekSec, audioFilter)
	cmd := exec.CommandContext(ctx, t.ffmpeg, args...)
	cmd.WaitDelay = 2 * time.Second
	stderr := &errBuf{}
	cmd.Stderr = stderr

	var tmp *os.File
	var tmpBuf *bufio.Writer
	if cachePath != "" {
		if err := assertPathInDir(t.dir, cachePath); err != nil {
			return err
		}
		var err error
		tmp, err = os.CreateTemp(t.dir, "t-*.tmp")
		if err != nil {
			return fmt.Errorf("transcode cache tmp: %w", err)
		}
		defer func() { _ = tmp.Close() }()
		tmpBuf = bufio.NewWriterSize(tmp, transcodeTmpBufSize)
		w = io.MultiWriter(w, tmpBuf)
	}

	cmd.Stdout = w
	if err := cmd.Start(); err != nil {
		if cachePath != "" {
			_ = os.Remove(tmp.Name())
		}
		return fmt.Errorf("start ffmpeg: %w", err)
	}

	waitErr := cmd.Wait()
	if waitErr != nil {
		if cachePath != "" {
			_ = os.Remove(tmp.Name())
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("ffmpeg: %v: %s", waitErr, stderr.Tail())
	}
	if cachePath != "" {
		if err := tmpBuf.Flush(); err != nil {
			_ = os.Remove(tmp.Name())
			return fmt.Errorf("cache finalize: %w", err)
		}
		var written int64
		if fi, err := tmp.Stat(); err == nil {
			written = fi.Size()
		}
		if err := tmp.Close(); err != nil {
			_ = os.Remove(tmp.Name())
			return fmt.Errorf("cache finalize: %w", err)
		}
		if err := os.Rename(tmp.Name(), cachePath); err != nil {
			_ = os.Remove(tmp.Name())
			return fmt.Errorf("cache finalize: %w", err)
		}
		t.approxBytes.Add(written)
		t.touch(cachePath)
	}
	return nil
}

func srcCodecFor(path string) string {
	return transcode.CodecForSuffix(strings.ToLower(strings.TrimPrefix(filepath.Ext(path), ".")))
}

type errBuf struct {
	mu   sync.Mutex
	data []byte
}

const errBufMax = 4096

func (b *errBuf) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.data = append(b.data, p...)
	if len(b.data) > errBufMax {
		b.data = b.data[len(b.data)-errBufMax:]
	}
	return len(p), nil
}

func (b *errBuf) Tail() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return strings.TrimSpace(string(b.data))
}
