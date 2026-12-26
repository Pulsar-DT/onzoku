package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/image/draw"
	_ "golang.org/x/image/webp"
	"golang.org/x/sync/singleflight"

	"github.com/pulsar-dt/onzoku/internal/db"
	"github.com/pulsar-dt/onzoku/internal/subsonic"
	"github.com/pulsar-dt/onzoku/internal/transcode"
	"github.com/pulsar-dt/onzoku/internal/types"
)

const (
	minCoverSize              = 16
	maxCoverSize              = 2048
	defaultPlaylistCoverSize  = 384
	maxCoverDecodeDim         = 8192
	maxCoverDecodePixels      = 64_000_000
	coverThumbnailBiLinearMax = 300
	coverCacheControl         = "public, max-age=86400"
)

// allowPrivateURLs is an internal test hook allowing loopback/private IPs in unit tests.
var allowPrivateURLs = false

// coverResizeTestHook is an optional test hook invoked while holding a cover resize semaphore slot.
var coverResizeTestHook func()

var (
	discCoverID     = regexp.MustCompile(`^(al-.+)-d([0-9]+)$`)
	customCoverExts = []string{".jpg", ".jpeg", ".png", ".webp"}
	avatarExts        = []string{".png", ".jpg", ".jpeg", ".webp"}

	ssrfBlockedPrefixes = []netip.Prefix{
		netip.MustParsePrefix("0.0.0.0/8"),
		netip.MustParsePrefix("10.0.0.0/8"),
		netip.MustParsePrefix("100.64.0.0/10"),
		netip.MustParsePrefix("127.0.0.0/8"),
		netip.MustParsePrefix("169.254.0.0/16"),
		netip.MustParsePrefix("172.16.0.0/12"),
		netip.MustParsePrefix("192.0.0.0/24"),
		netip.MustParsePrefix("192.0.2.0/24"),
		netip.MustParsePrefix("192.168.0.0/16"),
		netip.MustParsePrefix("198.18.0.0/15"),
		netip.MustParsePrefix("198.51.100.0/24"),
		netip.MustParsePrefix("203.0.113.0/24"),
		netip.MustParsePrefix("224.0.0.0/4"),
		netip.MustParsePrefix("240.0.0.0/4"),
		netip.MustParsePrefix("::/128"),
		netip.MustParsePrefix("::1/128"),
		netip.MustParsePrefix("::/96"),
		netip.MustParsePrefix("::ffff:0:0:0/96"),
		netip.MustParsePrefix("64:ff9b::/96"),
		netip.MustParsePrefix("64:ff9b:1::/48"),
		netip.MustParsePrefix("100::/64"),
		netip.MustParsePrefix("2001::/32"),
		netip.MustParsePrefix("2001:db8::/32"),
		netip.MustParsePrefix("2002::/16"),
		netip.MustParsePrefix("fc00::/7"),
		netip.MustParsePrefix("fe80::/10"),
		netip.MustParsePrefix("fec0::/10"),
		netip.MustParsePrefix("ff00::/8"),
	}

	radioHTTPClientOnce sync.Once
	radioHTTPClient     *http.Client

	radioCoverHTTPClientOnce sync.Once
	radioCoverHTTPClient     *http.Client

	coverArtFlight singleflight.Group

	coverResizeSemOnce sync.Once
	coverResizeSem     chan struct{}
)

type cachedCoverMeta struct {
	path         string
	fp           string
	libraryID    int
	public       bool
	scopedUserID string
}

func getCoverResizeSem() chan struct{} {
	coverResizeSemOnce.Do(func() {
		n := runtime.NumCPU()
		if n > 4 {
			n = 4
		}
		if n < 2 {
			n = 2
		}
		coverResizeSem = make(chan struct{}, n)
	})
	return coverResizeSem
}

func acquireCoverResizeSlot() func() {
	sem := getCoverResizeSem()
	sem <- struct{}{}
	return func() { <-sem }
}

func coverScaler(targetSize int) draw.Scaler {
	if targetSize > 0 && targetSize <= coverThumbnailBiLinearMax {
		return draw.BiLinear
	}
	return draw.CatmullRom
}

func userHasLibraryAccess(user *types.User, libraryID int) bool {
	if user == nil || libraryID <= 0 {
		return false
	}
	for _, fid := range user.Folder {
		if fid == libraryID {
			return true
		}
	}
	return false
}

func coverMetaCacheKey(id, sizeKey string, libAccessGen uint64, userID string) string {
	if strings.HasPrefix(id, "ar-") {
		return fmt.Sprintf("covermeta:%s:%s:%d:u:%s", id, sizeKey, libAccessGen, userID)
	}
	return fmt.Sprintf("covermeta:%s:%s:%d", id, sizeKey, libAccessGen)
}

func coverETag(key string) string {
	sum := sha256.Sum256([]byte(key))
	return `"` + hex.EncodeToString(sum[:16]) + `"`
}

func coverBytesETag(data []byte) string {
	sum := sha256.Sum256(data)
	return `"` + hex.EncodeToString(sum[:16]) + `"`
}

// ifNoneMatchMatches implements RFC 9110 §13.1.2 weak entity-tag comparison for If-None-Match.
func ifNoneMatchMatches(headerVal, etag string) bool {
	headerVal = strings.TrimSpace(headerVal)
	etag = strings.TrimSpace(etag)
	if headerVal == "" || etag == "" {
		return false
	}
	if headerVal == "*" {
		return true
	}
	target := strings.TrimPrefix(etag, "W/")
	for _, part := range strings.Split(headerVal, ",") {
		cand := strings.TrimSpace(part)
		if cand == "" {
			continue
		}
		if cand == "*" {
			return true
		}
		cand = strings.TrimPrefix(cand, "W/")
		if cand == target {
			return true
		}
	}
	return false
}

func writeCoverNotModified(w http.ResponseWriter, etag, cacheControl, cacheStatus string) {
	if etag != "" {
		w.Header().Set("ETag", etag)
	}
	w.Header().Set("Content-Security-Policy", "sandbox")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if cacheControl != "" {
		w.Header().Set("Cache-Control", cacheControl)
	}
	if cacheStatus != "" {
		w.Header().Set("X-Cache", cacheStatus)
	}
	w.WriteHeader(http.StatusNotModified)
}

func isPrivateOrBlockedAddr(addr netip.Addr) bool {
	if !addr.IsValid() {
		return true
	}
	addr = addr.WithZone("").Unmap()
	if !addr.IsValid() || addr.IsLoopback() || addr.IsPrivate() || addr.IsLinkLocalUnicast() ||
		addr.IsLinkLocalMulticast() || addr.IsUnspecified() || addr.IsMulticast() {
		return true
	}
	for _, p := range ssrfBlockedPrefixes {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}

func isPrivateOrBlockedIP(ip net.IP) bool {
	addr, ok := netip.AddrFromSlice(ip)
	if !ok {
		return true
	}
	return isPrivateOrBlockedAddr(addr)
}

func safeDialContext(dialer *net.Dialer) func(ctx context.Context, network, addr string) (net.Conn, error) {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		if allowPrivateURLs {
			return dialer.DialContext(ctx, network, addr)
		}
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, fmt.Errorf("ssrf: invalid address %q: %w", addr, err)
		}
		if ipAddr, err := netip.ParseAddr(host); err == nil {
			if isPrivateOrBlockedAddr(ipAddr) {
				return nil, fmt.Errorf("ssrf: blocked private/local IP %s", ipAddr)
			}
			return dialer.DialContext(ctx, network, net.JoinHostPort(ipAddr.String(), port))
		}
		ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
		if err != nil {
			return nil, err
		}
		if len(ips) == 0 {
			return nil, fmt.Errorf("ssrf: host %q resolved to no addresses", host)
		}
		for _, ipAddr := range ips {
			if isPrivateOrBlockedIP(ipAddr.IP) {
				return nil, fmt.Errorf("ssrf: host %q resolved to blocked IP %s", host, ipAddr.IP)
			}
		}
		var lastErr error
		for _, ipAddr := range ips {
			conn, derr := dialer.DialContext(ctx, network, net.JoinHostPort(ipAddr.IP.String(), port))
			if derr == nil {
				return conn, nil
			}
			lastErr = derr
		}
		return nil, lastErr
	}
}

func safeCheckRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return errors.New("stopped after 10 redirects")
	}
	if req.URL.Scheme != "http" && req.URL.Scheme != "https" {
		return fmt.Errorf("ssrf: disallowed redirect scheme %q", req.URL.Scheme)
	}
	if !allowPrivateURLs {
		host := req.URL.Hostname()
		if ipAddr, err := netip.ParseAddr(host); err == nil && isPrivateOrBlockedAddr(ipAddr) {
			return fmt.Errorf("ssrf: blocked redirect to private IP %s", ipAddr)
		}
	}
	return nil
}

func getRadioHTTPClient() *http.Client {
	radioHTTPClientOnce.Do(func() {
		radioHTTPClient = &http.Client{
			CheckRedirect: safeCheckRedirect,
			Transport: &http.Transport{
				Proxy:                 nil,
				DialContext:           safeDialContext(&net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}),
				ResponseHeaderTimeout: 15 * time.Second,
				MaxIdleConns:          32,
				IdleConnTimeout:       90 * time.Second,
				TLSHandshakeTimeout:   10 * time.Second,
				ExpectContinueTimeout: 1 * time.Second,
			},
		}
	})
	return radioHTTPClient
}

func getRadioCoverHTTPClient() *http.Client {
	radioCoverHTTPClientOnce.Do(func() {
		radioCoverHTTPClient = &http.Client{
			Timeout:       15 * time.Second,
			CheckRedirect: safeCheckRedirect,
			Transport: &http.Transport{
				Proxy:                 nil,
				DialContext:           safeDialContext(&net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}),
				ResponseHeaderTimeout: 15 * time.Second,
				MaxIdleConns:          16,
				IdleConnTimeout:       90 * time.Second,
				TLSHandshakeTimeout:   10 * time.Second,
				ExpectContinueTimeout: 1 * time.Second,
			},
		}
	})
	return radioCoverHTTPClient
}

func (s *Server) streamHandler(w http.ResponseWriter, r *http.Request) {
	s.activeStreams.Add(1)
	defer s.activeStreams.Add(-1)

	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)
	id := r.Form.Get("id")
	if id == "" {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		return
	}

	if localSessionID, remoteTrackID, ok := parseFederatedTrackID(id); ok {
		if s.federatedSessions == nil || !s.sharedSessions.IsUserInSession(localSessionID, user.Username) {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrForbidden))
			return
		}
		if localTrack, _, isLocal := s.resolveLocalContributedTrack(ctx, localSessionID, remoteTrackID); isLocal {
			s.serveMedia(w, r, ctx, user, localTrack, false)
			return
		}
		localPath, err := s.federatedSessions.EnsureTrackFile(ctx, localSessionID, remoteTrackID)
		if err != nil {
			if errors.Is(err, errSessionForbidden) {
				s.respondError(w, r, subsonic.NewError(subsonic.ErrForbidden))
			} else {
				s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
			}
			return
		}
		meta, _ := s.federatedSessions.ResolveTrack(ctx, localSessionID, remoteTrackID)
		track := buildFederatedTrackModel(id, localPath, meta)
		s.serveMedia(w, r, ctx, user, track, false)
		return
	}

	track, err := s.store.Tracks.GetTrack(ctx, user.ID, id)
	if err != nil {
		s.log.Warn("stream: get track", "id", id, "err", err)
	} else if track == nil {
		s.log.Debug("stream: get track (DBG no row)", "id", id, "user", user.ID)
	}
	if err == nil && track != nil {
		s.serveMedia(w, r, ctx, user, track, false)
		return
	}
	if fallbackTrack, _ := s.resolveSessionTrackFallback(ctx, user.Username, id); fallbackTrack != nil {
		s.serveMedia(w, r, ctx, user, fallbackTrack, false)
		return
	}

	st, rerr := s.store.Extras.GetRadio(ctx, id)
	if rerr == nil && st != nil && st.StreamURL != "" {
		s.proxyRadioStream(w, r, ctx, st)
		return
	}
	s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
}

func sanitizeRadioContentType(raw string) string {
	media := strings.TrimSpace(strings.ToLower(raw))
	if i := strings.IndexByte(media, ';'); i >= 0 {
		media = strings.TrimSpace(media[:i])
	}
	if strings.HasPrefix(media, "audio/") || media == "application/ogg" || media == "application/octet-stream" {
		return media
	}
	return "application/octet-stream"
}

func (s *Server) proxyRadioStream(w http.ResponseWriter, r *http.Request, ctx context.Context, st *db.RadioStationModel) {
	u, err := url.Parse(st.StreamURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, st.StreamURL, nil)
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	up, err := getRadioHTTPClient().Do(req)
	if err != nil {
		s.log.Warn("radio stream: upstream", "station", st.ID, "err", err)
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	defer func() { _ = up.Body.Close() }()
	if up.StatusCode < 200 || up.StatusCode >= 300 {
		s.log.Warn("radio stream: upstream status", "station", st.ID, "status", up.StatusCode)
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	w.Header().Set("Content-Type", sanitizeRadioContentType(up.Header.Get("Content-Type")))
	w.Header().Set("Content-Security-Policy", "sandbox")
	if r.Method == http.MethodHead {
		w.WriteHeader(http.StatusOK)
		return
	}
	if _, err := io.Copy(w, up.Body); err != nil {
		s.log.Debug("radio stream: copy", "station", st.ID, "err", err)
	}
}

func (s *Server) downloadHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)
	id := r.Form.Get("id")
	if id == "" {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		return
	}

	track, err := s.store.Tracks.GetTrack(ctx, user.ID, id)
	if err != nil {
		s.log.Warn("download: get track", "id", id, "err", err)
	}
	if err != nil || track == nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
		return
	}

	s.serveFile(w, r, track.Path, filepath.Base(track.Path))
}

func (s *Server) serveMedia(w http.ResponseWriter, r *http.Request, ctx context.Context, user *types.User, track *db.TrackModel, download bool) {
	dec, err := s.resolveDecision(ctx, user, r, track)
	if err != nil {
		s.log.Warn("stream: resolve", "id", track.ID, "err", err)
		s.respondError(w, r, err)
		return
	}
	if dec.Raw {
		filename := ""
		if download {
			filename = filepath.Base(track.Path)
		}
		s.log.Debug("stream: raw", "id", track.ID, "reason", dec.Reason)
		s.serveFile(w, r, track.Path, filename)
		return
	}

	_, _, suffix, _ := transcode.ContainerFor(dec.Profile.Format)
	if download {
		base := strings.TrimSuffix(filepath.Base(track.Path), filepath.Ext(track.Path))
		w.Header().Set("Content-Disposition", formatAttachmentDisposition(base+suffix))
	}

	s.log.Info("stream: transcode", "id", track.ID, "profile", dec.Profile.ID, "reason", dec.Reason)
	if err := s.serveTranscoded(w, r, track, dec.Profile); err != nil {
		s.log.Warn("stream: transcode failed", "id", track.ID, "profile", dec.Profile.ID, "err", err)
		if errors.Is(err, context.Canceled) || isStreamCommitted(err) {
			return
		}
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
	}
}

func parseCoverSize(raw string) (int, string) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, ""
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n <= 0 {
		return 0, ""
	}
	if n < minCoverSize {
		n = minCoverSize
	} else if n > maxCoverSize {
		n = maxCoverSize
	}
	return n, strconv.Itoa(n)
}

func isSafeCoverDimensions(data []byte) bool {
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return false
	}
	if cfg.Width <= 0 || cfg.Height <= 0 {
		return false
	}
	if cfg.Width > maxCoverDecodeDim || cfg.Height > maxCoverDecodeDim {
		return false
	}
	if int64(cfg.Width)*int64(cfg.Height) > maxCoverDecodePixels {
		return false
	}
	return true
}

func resizeCoverImage(data []byte, targetSize int) []byte {
	if targetSize <= 0 {
		return data
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return data
	}
	if cfg.Width <= 0 || cfg.Height <= 0 ||
		cfg.Width > maxCoverDecodeDim || cfg.Height > maxCoverDecodeDim ||
		int64(cfg.Width)*int64(cfg.Height) > maxCoverDecodePixels {
		return data
	}
	if max(cfg.Width, cfg.Height) == targetSize {
		return data
	}

	release := acquireCoverResizeSlot()
	defer release()
	if coverResizeTestHook != nil {
		coverResizeTestHook()
	}

	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil || img == nil {
		return data
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 {
		return data
	}
	maxDim := w
	if h > maxDim {
		maxDim = h
	}
	if maxDim == targetSize {
		return data
	}
	var newW, newH int
	if w >= h {
		newW = targetSize
		newH = max(1, (h*targetSize+w/2)/w)
	} else {
		newH = targetSize
		newW = max(1, (w*targetSize+h/2)/h)
	}
	dst := image.NewRGBA(image.Rect(0, 0, newW, newH))
	coverScaler(targetSize).Scale(dst, dst.Bounds(), img, b, draw.Src, nil)

	var buf bytes.Buffer
	if imageHasAlpha(img) {
		if err := png.Encode(&buf, dst); err != nil {
			return data
		}
	} else {
		if err := jpeg.Encode(&buf, dst, &jpeg.Options{Quality: 90}); err != nil {
			return data
		}
	}
	return buf.Bytes()
}

func imageHasAlpha(img image.Image) bool {
	type opaquer interface {
		Opaque() bool
	}
	if o, ok := img.(opaquer); ok {
		return !o.Opaque()
	}
	return false
}

func safeCoverContentType(data []byte) string {
	ct := http.DetectContentType(data)
	switch ct {
	case "image/jpeg", "image/png", "image/gif", "image/webp", "image/bmp":
		return ct
	default:
		return "application/octet-stream"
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

func coverFileFingerprint(path string) (string, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%d:%d", fi.ModTime().UnixNano(), fi.Size()), nil
}

func writeCoverBytes(w http.ResponseWriter, r *http.Request, data []byte, cacheStatus string) {
	writeCoverBytesWithETag(w, r, data, cacheStatus, "")
}

func writeCoverBytesWithETag(w http.ResponseWriter, r *http.Request, data []byte, cacheStatus, etag string) {
	if etag == "" && len(data) > 0 {
		etag = coverBytesETag(data)
	}
	if etag != "" {
		w.Header().Set("ETag", etag)
		if r != nil && (r.Method == http.MethodGet || r.Method == http.MethodHead) &&
			ifNoneMatchMatches(r.Header.Get("If-None-Match"), etag) {
			writeCoverNotModified(w, etag, coverCacheControl, cacheStatus)
			return
		}
	}
	w.Header().Set("Content-Type", safeCoverContentType(data))
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.Header().Set("Content-Security-Policy", "sandbox")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", coverCacheControl)
	w.Header().Set("X-Cache", cacheStatus)
	if r != nil && r.Method == http.MethodHead {
		w.WriteHeader(http.StatusOK)
		return
	}
	_, _ = w.Write(data)
}

func (s *Server) getCoverArtHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)
	id := r.Form.Get("id")
	reqSize, sizeKey := parseCoverSize(r.Form.Get("size"))

	if id == "" {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		return
	}

	if localSessionID, remoteTrackID, ok := parseFederatedTrackID(id); ok {
		if s.federatedSessions == nil || !s.sharedSessions.IsUserInSession(localSessionID, user.Username) {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrForbidden))
			return
		}
		if localTrack, ownerID, isLocal := s.resolveLocalContributedTrack(ctx, localSessionID, remoteTrackID); isLocal {
			path := s.resolveTrackCoverPath(r, ownerID, localTrack, sizeKey)
			if path == "" {
				s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
				return
			}
			var etag string
			if fp, statErr := coverFileFingerprint(path); statErr == nil {
				etag = coverETag(fmt.Sprintf("art:%s:%s:%s", id, sizeKey, fp))
				if (r.Method == http.MethodGet || r.Method == http.MethodHead) &&
					ifNoneMatchMatches(r.Header.Get("If-None-Match"), etag) {
					writeCoverNotModified(w, etag, coverCacheControl, "HIT")
					return
				}
			}
			imgData, readErr := os.ReadFile(path)
			if readErr != nil {
				s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
				return
			}
			if reqSize > 0 {
				imgData = resizeCoverImage(imgData, reqSize)
			}
			writeCoverBytesWithETag(w, r, imgData, "MISS", etag)
			return
		}
		imgData, contentType, err := s.federatedSessions.EnsureCoverArt(ctx, localSessionID, remoteTrackID, reqSize)
		if err != nil {
			if errors.Is(err, errSessionForbidden) {
				s.respondError(w, r, subsonic.NewError(subsonic.ErrForbidden))
			} else {
				s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
			}
			return
		}
		etag := coverBytesETag(imgData)
		if (r.Method == http.MethodGet || r.Method == http.MethodHead) &&
			ifNoneMatchMatches(r.Header.Get("If-None-Match"), etag) {
			writeCoverNotModified(w, etag, guestCoverCacheControl, "HIT")
			return
		}
		if contentType == "" {
			contentType = safeCoverContentType(imgData)
		}
		w.Header().Set("ETag", etag)
		w.Header().Set("Content-Type", contentType)
		w.Header().Set("Content-Length", strconv.Itoa(len(imgData)))
		w.Header().Set("Content-Security-Policy", "sandbox")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", guestCoverCacheControl)
		if r.Method == http.MethodHead {
			w.WriteHeader(http.StatusOK)
			return
		}
		_, _ = w.Write(imgData)
		return
	}

	if strings.HasPrefix(id, "pl-") {
		s.servePlaylistCover(w, r, ctx, user, strings.TrimPrefix(id, "pl-"), reqSize, sizeKey)
		return
	}

	// Zero-DB-query fast-path: check cached cover metadata + in-memory library access.
	var path, fp string
	var metaKey string
	if s.cache != nil && s.store != nil && s.store.Users != nil {
		libAccessGen := s.store.Users.LibAccessGen()
		metaKey = coverMetaCacheKey(id, sizeKey, libAccessGen, user.ID)
		if raw, ok := s.cache.Metadata.Get(metaKey); ok {
			if meta, ok := raw.(*cachedCoverMeta); ok && meta != nil && meta.path != "" {
				authorized := meta.public ||
					(meta.scopedUserID != "" && meta.scopedUserID == user.ID) ||
					(meta.libraryID > 0 && userHasLibraryAccess(user, meta.libraryID))
				if authorized {
					if curFP, statErr := coverFileFingerprint(meta.path); statErr == nil && curFP == meta.fp {
						path = meta.path
						fp = curFP
					} else {
						s.cache.Metadata.Delete(metaKey)
					}
				}
			}
		}
	}

	if path == "" {
		var meta *cachedCoverMeta
		path, meta = s.resolveCoverPathWithMeta(ctx, user.ID, id, sizeKey)
		if path == "" {
			if fallbackTrack, ownerID := s.resolveSessionTrackFallback(ctx, user.Username, id); fallbackTrack != nil {
				path = s.resolveTrackCoverPath(r, ownerID, fallbackTrack, sizeKey)
			}
		}
		if path == "" {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
			return
		}

		var statErr error
		fp, statErr = coverFileFingerprint(path)
		if statErr != nil {
			if os.IsNotExist(statErr) {
				s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
				return
			}
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}

		if meta != nil && metaKey != "" && s.cache != nil {
			meta.fp = fp
			s.cache.Metadata.Set(metaKey, meta)
		}
	}

	cacheKey := fmt.Sprintf("art:%s:%s:%s", id, sizeKey, fp)
	etag := coverETag(cacheKey)
	if (r.Method == http.MethodGet || r.Method == http.MethodHead) &&
		ifNoneMatchMatches(r.Header.Get("If-None-Match"), etag) {
		writeCoverNotModified(w, etag, coverCacheControl, "HIT")
		return
	}

	if imgData, ok := s.cache.Images.Get(cacheKey); ok {
		writeCoverBytesWithETag(w, r, imgData, "HIT", etag)
		return
	}

	flightKey := fmt.Sprintf("%p:%s:%s", s, cacheKey, path)
	v, err, _ := coverArtFlight.Do(flightKey, func() (any, error) {
		if imgData, ok := s.cache.Images.Get(cacheKey); ok {
			return imgData, nil
		}
		imgData, readErr := os.ReadFile(path)
		if readErr != nil {
			return nil, readErr
		}
		if len(imgData) == 0 {
			return nil, os.ErrNotExist
		}
		if reqSize > 0 {
			imgData = resizeCoverImage(imgData, reqSize)
		}
		if len(imgData) == 0 {
			return nil, os.ErrNotExist
		}
		s.cache.Images.Set(cacheKey, imgData)
		return imgData, nil
	})
	if err != nil {
		if os.IsNotExist(err) {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
			return
		}
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}

	imgData, _ := v.([]byte)
	writeCoverBytesWithETag(w, r, imgData, "MISS", etag)
}

func (s *Server) resolveCoverPath(ctx context.Context, userID, id, size string) string {
	path, _ := s.resolveCoverPathWithMeta(ctx, userID, id, size)
	return path
}

func (s *Server) resolveCoverPathWithMeta(ctx context.Context, userID, id, size string) (string, *cachedCoverMeta) {
	var path string
	var meta *cachedCoverMeta

	if strings.HasPrefix(id, "mf-") {
		tid := strings.TrimPrefix(id, "mf-")
		if idx := strings.Index(tid, "_"); idx != -1 {
			tid = tid[:idx]
		}
		track, _ := s.store.Tracks.GetTrack(ctx, userID, tid)
		if track != nil {
			path = track.EmbedArtPath
			if path != "" && track.LibraryID.Valid && track.LibraryID.Int64 > 0 {
				meta = &cachedCoverMeta{path: path, libraryID: int(track.LibraryID.Int64)}
			}
		}
	} else if m := discCoverID.FindStringSubmatch(id); m != nil {
		aid := strings.TrimPrefix(m[1], "al-")
		disc, _ := strconv.Atoi(m[2])
		if album, _ := s.store.Albums.GetAlbum(ctx, userID, aid); album != nil {
			path, _ = s.store.Tracks.GetDiscArtPath(ctx, aid, disc)
			if path != "" && album.LibraryID > 0 {
				meta = &cachedCoverMeta{path: path, libraryID: album.LibraryID}
			}
		}
	} else if strings.HasPrefix(id, "al-") {
		aid := strings.TrimPrefix(id, "al-")
		if idx := strings.Index(aid, "_"); idx != -1 {
			aid = aid[:idx]
		}
		album, _ := s.store.Albums.GetAlbum(ctx, userID, aid)
		if album != nil {
			if custom := s.customEntityCoverPath("albums", "al-", aid); custom != "" {
				path = custom
			} else {
				path = pickAlbumCover(album, size)
			}
			if path != "" && album.LibraryID > 0 {
				meta = &cachedCoverMeta{path: path, libraryID: album.LibraryID}
			}
		}
	} else if strings.HasPrefix(id, "ar-") {
		arid := strings.TrimPrefix(id, "ar-")
		if idx := strings.Index(arid, "_"); idx != -1 {
			arid = arid[:idx]
		}
		artist, _ := s.store.Artists.GetArtist(ctx, userID, arid)
		if artist != nil {
			if custom := s.customEntityCoverPath("artists", "ar-", arid); custom != "" {
				path = custom
			} else {
				path = artist.LargeImageURL
			}
			if path != "" {
				meta = &cachedCoverMeta{path: path, scopedUserID: userID}
			}
		}
	} else if strings.HasPrefix(id, "ir-") {
		rid := strings.TrimPrefix(id, "ir-")
		st, _ := s.store.Extras.GetRadio(ctx, rid)
		if st != nil {
			path = st.CoverArtPath
			if path != "" {
				meta = &cachedCoverMeta{path: path, public: true}
			}
		}
	} else if strings.HasPrefix(id, "pl-") {
		plID := strings.TrimPrefix(id, "pl-")
		if isValidPlaylistCoverID(plID) {
			pl, _ := s.store.Playlists.GetPlaylist(ctx, plID)
			if pl != nil {
				allowed := pl.Public || pl.OwnerID == userID
				if !allowed {
					allowed, _ = s.store.Playlists.IsAllowedUser(ctx, pl.ID, userID)
				}
				if allowed {
					if custom := s.customPlaylistCoverPath(plID); custom != "" {
						path = custom
					} else if paths := s.gatherPlaylistCoverPaths(ctx, userID, plID, size); len(paths) > 0 {
						path = paths[0]
					}
				}
			}
		}
	}
	return path, meta
}

func isValidPlaylistCoverID(plID string) bool {
	if plID == "" || plID == "." || plID == ".." {
		return false
	}
	if strings.ContainsAny(plID, "/\\") || strings.Contains(plID, "..") || strings.ContainsRune(plID, 0) {
		return false
	}
	return true
}

func (s *Server) customEntityCoverPath(subdir, prefix, entityID string) string {
	if !isValidPlaylistCoverID(entityID) || s.config == nil || s.config.DataDir == "" {
		return ""
	}
	dir := filepath.Clean(filepath.Join(s.config.DataDir, "covers", subdir))
	for _, ext := range customCoverExts {
		p := filepath.Clean(filepath.Join(dir, prefix+entityID+ext))
		rel, err := filepath.Rel(dir, p)
		if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
			continue
		}
		if s.fileExists(p) {
			return p
		}
	}
	return ""
}

func (s *Server) customPlaylistCoverPath(plID string) string {
	return s.customEntityCoverPath("playlists", "pl-", plID)
}

func (s *Server) customAvatarPath(username string) string {
	if !isValidAvatarUsername(username) || s.config == nil || s.config.DataDir == "" {
		return ""
	}
	avatarsDir := filepath.Clean(filepath.Join(s.config.DataDir, "avatars"))
	for _, ext := range avatarExts {
		p := filepath.Clean(filepath.Join(avatarsDir, username+ext))
		rel, err := filepath.Rel(avatarsDir, p)
		if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
			continue
		}
		if s.fileExists(p) {
			return p
		}
	}
	return ""
}

func (s *Server) invalidateCoverCachePrefix(coverID string) {
	if s.cache == nil || coverID == "" {
		return
	}
	prefix := "art:" + coverID + ":"
	s.cache.Images.DeleteByFunc(func(key string, _ []byte) bool {
		return strings.HasPrefix(key, prefix)
	})
	metaPrefix := "covermeta:" + coverID + ":"
	metaDiscPrefix := "covermeta:" + coverID + "-d"
	metaSuffixPrefix := "covermeta:" + coverID + "_"
	s.cache.Metadata.DeleteByFunc(func(key string, _ any) bool {
		return strings.HasPrefix(key, metaPrefix) ||
			strings.HasPrefix(key, metaDiscPrefix) ||
			strings.HasPrefix(key, metaSuffixPrefix)
	})
}

func (s *Server) invalidatePlaylistCoverCache(playlistID string) {
	s.invalidateCoverCachePrefix("pl-" + playlistID)
}

func (s *Server) existingAlbumCoverPath(a *db.AlbumModel, size string) string {
	if a == nil {
		return ""
	}
	if custom := s.customEntityCoverPath("albums", "al-", a.ID); custom != "" {
		return custom
	}
	if p := pickAlbumCover(a, size); p != "" && s.fileExists(p) {
		return p
	}
	for _, c := range []string{a.EmbedArtPath, a.LargeImageURL, a.MediumImageURL, a.SmallImageURL} {
		if c != "" && s.fileExists(c) {
			return c
		}
	}
	return ""
}

func (s *Server) gatherPlaylistCoverPaths(ctx context.Context, userID, plID, size string) []string {
	tracks, err := s.store.Playlists.GetPlaylistTracks(ctx, userID, plID)
	if err != nil || len(tracks) == 0 {
		return nil
	}
	paths := make([]string, 0, 4)
	seenAlbums := make(map[string]struct{}, 4)
	seenPaths := make(map[string]struct{}, 4)

	for _, t := range tracks {
		var p string
		if t.AlbumID.Valid && t.AlbumID.String != "" {
			aid := t.AlbumID.String
			if _, ok := seenAlbums[aid]; ok {
				continue
			}
			seenAlbums[aid] = struct{}{}
			if album, _ := s.store.Albums.GetAlbum(ctx, userID, aid); album != nil {
				p = s.existingAlbumCoverPath(album, size)
			}
		}
		if p == "" {
			if fullTrack, _ := s.store.Tracks.GetTrack(ctx, userID, t.ID); fullTrack != nil && fullTrack.EmbedArtPath != "" && s.fileExists(fullTrack.EmbedArtPath) {
				p = fullTrack.EmbedArtPath
			}
		}
		if p == "" {
			continue
		}
		if _, ok := seenPaths[p]; ok {
			continue
		}
		seenPaths[p] = struct{}{}
		paths = append(paths, p)
		if len(paths) == 4 {
			break
		}
	}
	return paths
}

func hashCoverPaths(paths []string) string {
	h := sha256.New()
	for _, p := range paths {
		_, _ = h.Write([]byte(p))
		if fp, err := coverFileFingerprint(p); err == nil {
			_, _ = h.Write([]byte{':'})
			_, _ = h.Write([]byte(fp))
		}
		_, _ = h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil)[:8])
}

func (s *Server) servePlaylistCover(w http.ResponseWriter, r *http.Request, ctx context.Context, user *types.User, plID string, reqSize int, sizeKey string) {
	if !isValidPlaylistCoverID(plID) {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
		return
	}

	pl, err := s.store.Playlists.GetPlaylist(ctx, plID)
	if err != nil || pl == nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
		return
	}

	canRead, rErr := s.canReadPlaylist(ctx, user, pl)
	if rErr != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	if !canRead {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrUnauthorized))
		return
	}

	if customPath := s.customPlaylistCoverPath(plID); customPath != "" {
		fp := filepath.Base(customPath)
		if info, statErr := os.Stat(customPath); statErr == nil {
			fp = fmt.Sprintf("%s:%d:%d", fp, info.ModTime().UnixNano(), info.Size())
		}
		cacheKey := fmt.Sprintf("art:pl-%s:%s:c:%s", plID, sizeKey, fp)
		etag := coverETag(cacheKey)
		if (r.Method == http.MethodGet || r.Method == http.MethodHead) &&
			ifNoneMatchMatches(r.Header.Get("If-None-Match"), etag) {
			writeCoverNotModified(w, etag, coverCacheControl, "HIT")
			return
		}
		if imgData, ok := s.cache.Images.Get(cacheKey); ok {
			writeCoverBytesWithETag(w, r, imgData, "HIT", etag)
			return
		}
		imgData, readErr := os.ReadFile(customPath)
		if readErr != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
		if len(imgData) == 0 {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
			return
		}
		if reqSize > 0 {
			imgData = resizeCoverImage(imgData, reqSize)
		}
		s.cache.Images.Set(cacheKey, imgData)
		writeCoverBytesWithETag(w, r, imgData, "MISS", etag)
		return
	}

	paths := s.gatherPlaylistCoverPaths(ctx, user.ID, plID, sizeKey)
	if len(paths) == 0 {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
		return
	}

	cacheKey := fmt.Sprintf("art:pl-%s:%s:%s", plID, sizeKey, hashCoverPaths(paths))
	etag := coverETag(cacheKey)
	if (r.Method == http.MethodGet || r.Method == http.MethodHead) &&
		ifNoneMatchMatches(r.Header.Get("If-None-Match"), etag) {
		writeCoverNotModified(w, etag, coverCacheControl, "HIT")
		return
	}
	if imgData, ok := s.cache.Images.Get(cacheKey); ok {
		writeCoverBytesWithETag(w, r, imgData, "HIT", etag)
		return
	}

	if len(paths) == 1 {
		imgData, readErr := os.ReadFile(paths[0])
		if readErr != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
		if len(imgData) == 0 {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
			return
		}
		if reqSize > 0 {
			imgData = resizeCoverImage(imgData, reqSize)
		}
		s.cache.Images.Set(cacheKey, imgData)
		writeCoverBytesWithETag(w, r, imgData, "MISS", etag)
		return
	}

	collageSize := reqSize
	if collageSize <= 0 {
		collageSize = defaultPlaylistCoverSize
	}

	release := acquireCoverResizeSlot()
	imgs := make([]image.Image, 0, len(paths))
	var firstValidRaw []byte
	for _, p := range paths {
		raw, readErr := os.ReadFile(p)
		if readErr != nil || len(raw) == 0 {
			continue
		}
		if !isSafeCoverDimensions(raw) {
			continue
		}
		img, _, decErr := image.Decode(bytes.NewReader(raw))
		if decErr != nil || img == nil {
			continue
		}
		if len(imgs) == 0 {
			firstValidRaw = raw
		}
		imgs = append(imgs, img)
	}

	if len(imgs) == 0 {
		release()
		s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
		return
	}
	if len(imgs) == 1 {
		release()
		imgData := firstValidRaw
		if reqSize > 0 {
			imgData = resizeCoverImage(imgData, reqSize)
		}
		s.cache.Images.Set(cacheKey, imgData)
		writeCoverBytesWithETag(w, r, imgData, "MISS", etag)
		return
	}

	collageBytes, err := composePlaylistCollage(imgs, collageSize)
	release()
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}

	s.cache.Images.Set(cacheKey, collageBytes)
	writeCoverBytesWithETag(w, r, collageBytes, "MISS", etag)
}

func centerCropRect(srcBounds, dstRect image.Rectangle) image.Rectangle {
	sw, sh := srcBounds.Dx(), srcBounds.Dy()
	dw, dh := dstRect.Dx(), dstRect.Dy()
	if sw <= 0 || sh <= 0 || dw <= 0 || dh <= 0 {
		return srcBounds
	}
	if sw*dh > dw*sh {
		cropW := max(1, (sh*dw)/dh)
		x0 := srcBounds.Min.X + (sw-cropW)/2
		return image.Rect(x0, srcBounds.Min.Y, x0+cropW, srcBounds.Max.Y)
	}
	if sw*dh < dw*sh {
		cropH := max(1, (sw*dh)/dw)
		y0 := srcBounds.Min.Y + (sh-cropH)/2
		return image.Rect(srcBounds.Min.X, y0, srcBounds.Max.X, y0+cropH)
	}
	return srcBounds
}

func composePlaylistCollage(imgs []image.Image, size int) ([]byte, error) {
	if size < minCoverSize {
		size = minCoverSize
	} else if size > maxCoverSize {
		size = maxCoverSize
	}

	dst := image.NewRGBA(image.Rect(0, 0, size, size))
	halfX := size / 2
	halfY := size / 2

	type tile struct {
		rect image.Rectangle
		img  image.Image
	}

	var tiles []tile
	switch len(imgs) {
	case 2:
		tiles = []tile{
			{image.Rect(0, 0, halfX, size), imgs[0]},
			{image.Rect(halfX, 0, size, size), imgs[1]},
		}
	case 3:
		tiles = []tile{
			{image.Rect(0, 0, halfX, halfY), imgs[0]},
			{image.Rect(halfX, 0, size, halfY), imgs[1]},
			{image.Rect(0, halfY, halfX, size), imgs[2]},
			{image.Rect(halfX, halfY, size, size), imgs[0]},
		}
	default:
		tiles = []tile{
			{image.Rect(0, 0, halfX, halfY), imgs[0]},
			{image.Rect(halfX, 0, size, halfY), imgs[1]},
			{image.Rect(0, halfY, halfX, size), imgs[2]},
			{image.Rect(halfX, halfY, size, size), imgs[3]},
		}
	}

	scaler := coverScaler(size)
	for _, t := range tiles {
		srcRect := centerCropRect(t.img.Bounds(), t.rect)
		scaler.Scale(dst, t.rect, t.img, srcRect, draw.Src, nil)
	}

	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, dst, &jpeg.Options{Quality: 90}); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func pickAlbumCover(a *db.AlbumModel, size string) string {
	n, err := strconv.Atoi(size)
	if err != nil || n <= 0 {
		return a.EmbedArtPath
	}
	var cands []string
	switch {
	case n <= 120:
		cands = []string{a.SmallImageURL, a.MediumImageURL, a.LargeImageURL}
	case n <= 220:
		cands = []string{a.MediumImageURL, a.LargeImageURL, a.EmbedArtPath, a.SmallImageURL}
	case n <= 384:
		cands = []string{a.LargeImageURL, a.EmbedArtPath, a.MediumImageURL, a.SmallImageURL}
	default:
		cands = []string{a.EmbedArtPath, a.LargeImageURL, a.MediumImageURL, a.SmallImageURL}
	}
	for _, c := range cands {
		if c != "" {
			return c
		}
	}
	return a.EmbedArtPath
}

func isValidAvatarUsername(username string) bool {
	if username == "" || username == "." || username == ".." {
		return false
	}
	if strings.ContainsAny(username, "/\\") || strings.Contains(username, "..") || strings.ContainsRune(username, 0) {
		return false
	}
	return true
}

func (s *Server) getAvatarHandler(w http.ResponseWriter, r *http.Request) {
	username := r.Form.Get("username")
	if username == "" {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		return
	}
	if !isValidAvatarUsername(username) {
		w.WriteHeader(http.StatusBadRequest)
		return
	}

	avatarPath := s.customAvatarPath(username)
	if avatarPath == "" {
		w.WriteHeader(http.StatusNotFound)
		return
	}

	if fp, err := coverFileFingerprint(avatarPath); err == nil {
		w.Header().Set("ETag", coverETag("avatar:"+username+":"+fp))
	}
	w.Header().Set("Cache-Control", coverCacheControl)
	w.Header().Set("Content-Security-Policy", "sandbox")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	s.serveFile(w, r, avatarPath, "")
}

func (s *Server) getCaptionsHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id := r.Form.Get("id")
	if id == "" {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		return
	}
	if format := r.Form.Get("format"); format != "" && format != "srt" && format != "vtt" {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		return
	}
	isTrack, err := s.store.Tracks.IsTrackID(ctx, id)
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	if !isTrack {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
		return
	}
	e := subsonic.NewError(subsonic.ErrDataNotFound)
	e.Message = "no captions found for this video"
	s.respondError(w, r, e)
}

func (s *Server) fileExists(path string) bool {
	info, err := os.Stat(path)
	if err != nil {
		return false
	}
	return !info.IsDir()
}
