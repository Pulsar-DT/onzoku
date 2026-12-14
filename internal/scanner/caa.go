package scanner

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/pulsar-dt/onzoku/internal/db"
)

const (
	caaWorkers = 4
	caaRate    = time.Second
	caaTimeout = 15 * time.Second
	caaFillMax = 30 * time.Minute
)

const defaultCAABaseURL = "https://coverartarchive.org/release/"

var errNoFrontCover = errors.New("caa: release has no front cover")

// StartCAAFill launches the background fill phase.
func (e *Engine) StartCAAFill() {
	baseCtx := e.baseCtx()
	if baseCtx.Err() != nil {
		return
	}
	e.caaMu.Lock()
	defer e.caaMu.Unlock()
	if e.caaRunning {
		return
	}
	e.caaRunning = true
	e.bgWG.Add(1)
	go e.caaFill(baseCtx)
}

func (e *Engine) caaFill(parent context.Context) {
	defer e.bgWG.Done()
	ctx, cancel := context.WithTimeout(parent, caaFillMax)
	defer cancel()
	defer func() {
		e.caaMu.Lock()
		e.caaRunning = false
		e.caaMu.Unlock()
	}()

	cands, err := e.store.Scanner.AlbumsNeedingCAA(ctx)
	if err != nil || len(cands) == 0 {
		return
	}
	e.log.Info("caa fill started", "albums", len(cands))

	client := &http.Client{Timeout: caaTimeout}
	var rlMu sync.Mutex
	var last time.Time
	throttle := func() bool {
		rlMu.Lock()
		now := time.Now()
		wait := last.Add(caaRate).Sub(now)
		if wait < 0 {
			wait = 0
		}
		last = now.Add(wait)
		rlMu.Unlock()
		if wait > 0 {
			timer := time.NewTimer(wait)
			defer timer.Stop()
			select {
			case <-timer.C:
			case <-ctx.Done():
				return false
			}
		}
		return ctx.Err() == nil
	}

	jobs := make(chan db.CAACandidate, caaWorkers)
	var (
		wg     sync.WaitGroup
		filled int
		fMu    sync.Mutex
	)
	for i := 0; i < caaWorkers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for c := range jobs {
				if !throttle() {
					return
				}
				if err := e.caaFetchAlbum(ctx, client, c); err != nil {
					if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
						return
					}
					if errors.Is(err, errNoFrontCover) {
						e.log.Debug("caa fill: no front cover", "album", c.AlbumID, "mbid", c.MbzAlbumID)
					} else {
						e.log.Warn("caa fill: album", "album", c.AlbumID, "mbid", c.MbzAlbumID, "err", err)
					}
					continue
				}
				fMu.Lock()
				filled++
				fMu.Unlock()
			}
		}()
	}
feedLoop:
	for _, c := range cands {
		select {
		case jobs <- c:
		case <-ctx.Done():
			break feedLoop
		}
	}
	close(jobs)
	wg.Wait()
	e.log.Info("caa fill complete", "albums", len(cands), "filled", filled)
}

func (e *Engine) caaFetchAlbum(ctx context.Context, client *http.Client, c db.CAACandidate) error {
	var urls []string
	base := strings.TrimSuffix(e.caaBase, "/")
	if base == "" {
		base = strings.TrimSuffix(defaultCAABaseURL, "/")
	}
	if c.MbzAlbumID != "" {
		urls = append(urls, base+"/"+c.MbzAlbumID+"/front")
	}
	if c.MbzReleaseGroupID != "" {
		var rgBase string
		switch {
		case strings.HasSuffix(base, "/release"):
			rgBase = strings.TrimSuffix(base, "/release") + "/release-group"
		case strings.HasSuffix(base, "/release-group"):
			rgBase = base
		default:
			rgBase = base + "/release-group"
		}
		urls = append(urls, rgBase+"/"+c.MbzReleaseGroupID+"/front")
	}
	if len(urls) == 0 {
		return errNoFrontCover
	}

	var data []byte
	var raw, mime string
	for _, u := range urls {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			return err
		}
		req.Header.Set("User-Agent", "onzoku (OpenSubsonic server; cover fill)")
		resp, err := client.Do(req)
		if err != nil {
			return err
		}
		if resp.StatusCode == http.StatusNotFound {
			_ = resp.Body.Close()
			continue
		}
		if resp.StatusCode != http.StatusOK {
			_ = resp.Body.Close()
			return fmt.Errorf("caa /front: http %d", resp.StatusCode)
		}
		mime = resp.Header.Get("Content-Type")
		if !strings.HasPrefix(mime, "image/") {
			_ = resp.Body.Close()
			return fmt.Errorf("caa /front: content type %q", mime)
		}
		d, err := io.ReadAll(io.LimitReader(resp.Body, 10<<20))
		_ = resp.Body.Close()
		if err != nil {
			return err
		}
		if len(d) > 0 {
			data = d
			raw = u
			break
		}
	}
	if len(data) == 0 {
		return fmt.Errorf("%s: %w", urls[len(urls)-1], errNoFrontCover)
	}

	ext := extFromMime(mime)
	if ext == "" {
		ext = extFromURL(raw)
	}
	albumDir := filepath.Join(e.dataDir, artDirName, "album")
	if err := os.MkdirAll(albumDir, 0o755); err != nil {
		return err
	}
	tmp := filepath.Join(albumDir, c.AlbumID+".src."+ext)
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp) }()

	canonical, small, medium, large, err := e.materializeCover(c.AlbumID, tmp)
	if err != nil {
		return err
	}
	info, err := e.store.Scanner.AlbumCoverInfo(ctx, c.AlbumID)
	if err != nil {
		return err
	}
	if info != nil && info.CoverSource != "" {
		return nil
	}
	e.writeMu.Lock()
	defer e.writeMu.Unlock()
	return e.store.Scanner.SetAlbumCover(ctx, c.AlbumID, small, medium, large, canonical, "caa")
}

func extFromMime(mime string) string {
	switch mime {
	case "image/jpeg":
		return "jpg"
	case "image/png":
		return "png"
	case "image/webp":
		return "webp"
	case "image/gif":
		return "gif"
	}
	return ""
}

func extFromURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return "jpg"
	}
	switch strings.TrimPrefix(strings.ToLower(filepath.Ext(u.Path)), ".") {
	case "png", "webp", "gif":
		return strings.TrimPrefix(strings.ToLower(filepath.Ext(u.Path)), ".")
	default:
		return "jpg"
	}
}
