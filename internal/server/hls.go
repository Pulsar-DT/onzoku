package server

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/pulsar-dt/onzoku/internal/subsonic"
)

const (
	hlsDefaultBitRate     = 192
	hlsSegmentDurationSec = 6
	hlsEncodeTimeout      = 5 * time.Minute
	hlsContentTypeM3U8    = "application/vnd.apple.mpegurl"
	hlsContentTypeTS      = "video/mp2t"
)

var (
	hlsKeyRe = regexp.MustCompile(`^[a-f0-9]{16}-[a-f0-9]{16}$`)
	hlsSegRe = regexp.MustCompile(`^seg_[0-9]{5}\.ts$`)
)

func hlsCacheKey(trackID string, mtime int64, bitRate int, rgFilter string) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s\x00%d\x00%d\x00%s", trackID, mtime, bitRate, rgFilter)))
	return fmt.Sprintf("%s-%s", trackCacheTag(trackID), hex.EncodeToString(sum[:])[:16])
}

func parseHLSBitRates(rawValues []string, userMaxBitRate int) ([]int, error) {
	if len(rawValues) == 0 {
		br := hlsDefaultBitRate
		if userMaxBitRate > 0 && br > userMaxBitRate {
			br = userMaxBitRate
		}
		return []int{br}, nil
	}
	seen := make(map[int]struct{}, len(rawValues))
	out := make([]int, 0, len(rawValues))
	for _, raw := range rawValues {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		if brPart, _, ok := strings.Cut(trimmed, "@"); ok {
			trimmed = strings.TrimSpace(brPart)
		}
		n, err := strconv.Atoi(trimmed)
		if err != nil || n <= 0 {
			return nil, fmt.Errorf("invalid bitRate %q", raw)
		}
		if n < 32 {
			n = 32
		} else if n > 512 {
			n = 512
		}
		if userMaxBitRate > 0 && n > userMaxBitRate {
			n = userMaxBitRate
		}
		if _, dup := seen[n]; dup {
			continue
		}
		seen[n] = struct{}{}
		out = append(out, n)
	}
	if len(out) == 0 {
		br := hlsDefaultBitRate
		if userMaxBitRate > 0 && br > userMaxBitRate {
			br = userMaxBitRate
		}
		return []int{br}, nil
	}
	return out, nil
}

func hlsPreservedParams(r *http.Request) url.Values {
	q := url.Values{}
	if r == nil {
		return q
	}
	keys := []string{"apiKey", "u", "p", "t", "s", "v", "c", "replayGain"}
	for _, k := range keys {
		if v := r.Form.Get(k); v != "" {
			q.Set(k, v)
		}
	}
	return q
}

func buildHLSMasterPlaylist(r *http.Request, trackID string, bitRates []int) string {
	var b strings.Builder
	b.WriteString("#EXTM3U\n")
	b.WriteString("#EXT-X-VERSION:3\n")
	baseParams := hlsPreservedParams(r)
	for _, br := range bitRates {
		q := url.Values{}
		for k, vs := range baseParams {
			q[k] = append([]string(nil), vs...)
		}
		q.Set("id", trackID)
		q.Set("bitRate", strconv.Itoa(br))
		fmt.Fprintf(&b, "#EXT-X-STREAM-INF:BANDWIDTH=%d,CODECS=\"mp4a.40.2\"\n", br*1000)
		fmt.Fprintf(&b, "/rest/hls.m3u8?%s\n", q.Encode())
	}
	return b.String()
}

func rewriteHLSMediaPlaylist(rawPlaylist string, r *http.Request, trackID, key string) string {
	baseParams := hlsPreservedParams(r)
	var b strings.Builder
	sc := bufio.NewScanner(strings.NewReader(rawPlaylist))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "#") {
			b.WriteString(line)
			b.WriteByte('\n')
			continue
		}
		segName := filepath.Base(line)
		if !hlsSegRe.MatchString(segName) {
			continue
		}
		q := url.Values{}
		for k, vs := range baseParams {
			q[k] = append([]string(nil), vs...)
		}
		q.Set("id", trackID)
		q.Set("key", key)
		q.Set("seg", segName)
		fmt.Fprintf(&b, "/rest/hlsSegment.view?%s\n", q.Encode())
	}
	return b.String()
}

func hlsFFmpegArgs(src, segPattern, playlistPath string, bitRate int, rgFilter string) []string {
	args := []string{"-hide_banner", "-nostdin", "-loglevel", "error", "-vn", "-i", src}
	if rgFilter != "" {
		args = append(args, "-af", rgFilter)
	}
	args = append(args,
		"-c:a", "aac",
		"-b:a", fmt.Sprintf("%dk", bitRate),
		"-ac", "2",
		"-f", "hls",
		"-hls_time", strconv.Itoa(hlsSegmentDurationSec),
		"-hls_playlist_type", "vod",
		"-hls_segment_filename", segPattern,
		playlistPath,
	)
	return args
}

func (s *Server) ensureHLSCache(ctx context.Context, srcPath, key string, bitRate int, rgFilter string) (string, error) {
	if s.transcoder == nil || s.transcoder.dir == "" {
		return "", errors.New("transcode cache dir not configured")
	}

	hlsRoot := filepath.Clean(filepath.Join(s.transcoder.dir, "hls"))
	if err := os.MkdirAll(hlsRoot, 0o755); err != nil {
		return "", fmt.Errorf("create hls cache dir: %w", err)
	}
	targetDir := filepath.Clean(filepath.Join(hlsRoot, key))
	if err := assertPathInDir(hlsRoot, targetDir); err != nil {
		return "", err
	}
	playlistPath := filepath.Join(targetDir, "index.m3u8")

	if fi, err := os.Stat(playlistPath); err == nil && fi.Size() > 0 {
		if dirInfo, derr := os.Stat(targetDir); derr == nil {
			s.transcoder.touchIfStale(targetDir, dirInfo.ModTime())
		} else {
			s.transcoder.touchIfStale(targetDir, fi.ModTime())
		}
		return playlistPath, nil
	}

	if !s.transcoder.ffmpegReady() {
		return "", errors.New("ffmpeg not found: " + s.transcoder.ffmpeg)
	}

	encParent := s.bgCtx
	if encParent == nil {
		encParent = context.Background()
	}

	ch := s.hlsFlight.DoChan(key, func() (any, error) {
		if fi, err := os.Stat(playlistPath); err == nil && fi.Size() > 0 {
			if dirInfo, derr := os.Stat(targetDir); derr == nil {
				s.transcoder.touchIfStale(targetDir, dirInfo.ModTime())
			} else {
				s.transcoder.touchIfStale(targetDir, fi.ModTime())
			}
			return playlistPath, nil
		}

		select {
		case s.transcoder.sem <- struct{}{}:
		case <-encParent.Done():
			return "", encParent.Err()
		}
		defer func() { <-s.transcoder.sem }()

		tmpDir, err := os.MkdirTemp(hlsRoot, ".tmp-"+key+"-")
		if err != nil {
			return "", fmt.Errorf("create hls temp dir: %w", err)
		}
		cleanup := true
		defer func() {
			if cleanup {
				_ = os.RemoveAll(tmpDir)
			}
		}()

		encCtx, cancel := context.WithTimeout(encParent, hlsEncodeTimeout)
		defer cancel()

		segPattern := filepath.Join(tmpDir, "seg_%05d.ts")
		tmpPlaylist := filepath.Join(tmpDir, "index.m3u8")
		args := hlsFFmpegArgs(srcPath, segPattern, tmpPlaylist, bitRate, rgFilter)
		cmd := exec.CommandContext(encCtx, s.transcoder.ffmpeg, args...)
		cmd.WaitDelay = 2 * time.Second
		stderr := &errBuf{}
		cmd.Stderr = stderr

		if err := cmd.Run(); err != nil {
			if encParent.Err() != nil {
				return "", encParent.Err()
			}
			return "", fmt.Errorf("ffmpeg hls: %v: %s", err, stderr.Tail())
		}

		if fi, err := os.Stat(tmpPlaylist); err != nil || fi.Size() == 0 {
			return "", errors.New("ffmpeg hls produced empty playlist")
		}

		if err := os.Rename(tmpDir, targetDir); err != nil {
			// Another worker may have populated targetDir concurrently.
			if fi, serr := os.Stat(playlistPath); serr == nil && fi.Size() > 0 {
				return playlistPath, nil
			}
			return "", fmt.Errorf("finalize hls cache: %w", err)
		}
		cleanup = false
		if sz := dirTotalBytes(targetDir); sz > 0 {
			s.transcoder.approxBytes.Add(sz)
		}
		s.transcoder.touch(targetDir)
		s.transcoder.evictAsync()
		return playlistPath, nil
	})

	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case res := <-ch:
		if res.Err != nil {
			return "", res.Err
		}
		return res.Val.(string), nil
	}
}

func (s *Server) hlsHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)
	id := r.Form.Get("id")
	if id == "" {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		return
	}

	track, err := s.store.Tracks.GetTrack(ctx, user.ID, id)
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	if track == nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
		return
	}

	bitRates, err := parseHLSBitRates(r.Form["bitRate"], user.MaxBitRate)
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		return
	}

	// Multiple bitRate params -> emit an HLS master playlist referencing single-bitrate variants.
	if len(bitRates) > 1 {
		body := buildHLSMasterPlaylist(r, track.ID, bitRates)
		w.Header().Set("Content-Type", hlsContentTypeM3U8)
		w.Header().Set("Cache-Control", "no-cache")
		if r.Method == http.MethodHead {
			w.WriteHeader(http.StatusOK)
			return
		}
		_, _ = w.Write([]byte(body))
		return
	}

	if s.transcoder == nil {
		e := subsonic.NewError(subsonic.ErrGeneric)
		e.Message = "HLS transcoding requires ffmpeg"
		s.respondError(w, r, e)
		return
	}

	br := bitRates[0]
	rgFilter := s.resolveReplayGainFilter(r, track)
	mtime, _ := s.store.Scanner.GetFileMtime(ctx, track.Path)
	key := hlsCacheKey(track.ID, mtime, br, rgFilter)

	if r.Method == http.MethodHead {
		if s.transcoder.dir != "" {
			hlsRoot := filepath.Clean(filepath.Join(s.transcoder.dir, "hls"))
			targetDir := filepath.Clean(filepath.Join(hlsRoot, key))
			if assertPathInDir(hlsRoot, targetDir) == nil {
				playlistPath := filepath.Join(targetDir, "index.m3u8")
				if fi, statErr := os.Stat(playlistPath); statErr == nil && fi.Size() > 0 {
					if dirInfo, derr := os.Stat(targetDir); derr == nil {
						s.transcoder.touchIfStale(targetDir, dirInfo.ModTime())
					}
					w.Header().Set("Content-Type", hlsContentTypeM3U8)
					w.Header().Set("Cache-Control", "no-cache")
					w.WriteHeader(http.StatusOK)
					return
				}
			}
		}
		if !s.transcoder.ffmpegReady() {
			e := subsonic.NewError(subsonic.ErrGeneric)
			e.Message = "HLS transcoding requires ffmpeg"
			s.respondError(w, r, e)
			return
		}
		w.Header().Set("Content-Type", hlsContentTypeM3U8)
		w.Header().Set("Cache-Control", "no-cache")
		w.WriteHeader(http.StatusOK)
		return
	}

	playlistPath, err := s.ensureHLSCache(ctx, track.Path, key, br, rgFilter)
	if err != nil {
		s.log.Warn("hls: generate playlist failed", "id", track.ID, "bitRate", br, "err", err)
		e := subsonic.NewError(subsonic.ErrGeneric)
		if strings.Contains(err.Error(), "ffmpeg not found") {
			e.Message = "HLS transcoding requires ffmpeg"
		} else {
			e.Message = "HLS transcoding failed"
		}
		s.respondError(w, r, e)
		return
	}

	raw, err := os.ReadFile(playlistPath)
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}

	rewritten := rewriteHLSMediaPlaylist(string(raw), r, track.ID, key)
	w.Header().Set("Content-Type", hlsContentTypeM3U8)
	w.Header().Set("Cache-Control", "no-cache")
	if r.Method == http.MethodHead {
		w.WriteHeader(http.StatusOK)
		return
	}
	_, _ = w.Write([]byte(rewritten))
}

func (s *Server) hlsSegmentHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)
	id := r.Form.Get("id")
	key := r.Form.Get("key")
	seg := r.Form.Get("seg")

	if id == "" || key == "" || seg == "" {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		return
	}
	if !hlsKeyRe.MatchString(key) || !hlsSegRe.MatchString(seg) {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
		return
	}
	if !strings.HasPrefix(key, trackCacheTag(id)+"-") {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
		return
	}

	track, err := s.store.Tracks.GetTrack(ctx, user.ID, id)
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	if track == nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
		return
	}

	if s.transcoder == nil || s.transcoder.dir == "" {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
		return
	}
	hlsRoot := filepath.Clean(filepath.Join(s.transcoder.dir, "hls"))
	segDir := filepath.Clean(filepath.Join(hlsRoot, key))
	if err := assertPathInDir(hlsRoot, segDir); err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
		return
	}
	segPath := filepath.Clean(filepath.Join(segDir, seg))
	if err := assertPathInDir(segDir, segPath); err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
		return
	}
	if !s.fileExists(segPath) {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
		return
	}
	if dirInfo, derr := os.Stat(segDir); derr == nil {
		s.transcoder.touchIfStale(segDir, dirInfo.ModTime())
	}

	w.Header().Set("Content-Type", hlsContentTypeTS)
	w.Header().Set("Cache-Control", "private, max-age=3600")
	http.ServeFile(w, r, segPath)
}
