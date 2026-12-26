package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/pulsar-dt/onzoku/internal/backup"
	"github.com/pulsar-dt/onzoku/internal/config"
	"github.com/pulsar-dt/onzoku/internal/subsonic"
	"github.com/pulsar-dt/onzoku/internal/types"
)

const opsCheckTimeout = 2 * time.Second

func writeOpsJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func (s *Server) healthzHandler(w http.ResponseWriter, _ *http.Request) {
	writeOpsJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) readyzHandler(w http.ResponseWriter, r *http.Request) {
	if s == nil || s.store == nil || s.store.DB() == nil {
		writeOpsJSON(w, http.StatusServiceUnavailable, map[string]string{
			"status": "unavailable",
			"error":  "database not initialized",
		})
		return
	}
	if s.bgCtx != nil && s.bgCtx.Err() != nil {
		writeOpsJSON(w, http.StatusServiceUnavailable, map[string]string{
			"status": "unavailable",
			"error":  "server shutting down",
		})
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), opsCheckTimeout)
	defer cancel()

	if err := s.store.DB().PingContext(ctx); err != nil {
		writeOpsJSON(w, http.StatusServiceUnavailable, map[string]string{
			"status": "unavailable",
			"error":  "database ping failed",
		})
		return
	}
	if readDB := s.store.ReadDB(); readDB != nil && readDB != s.store.DB() {
		if err := readDB.PingContext(ctx); err != nil {
			writeOpsJSON(w, http.StatusServiceUnavailable, map[string]string{
				"status": "unavailable",
				"error":  "read database ping failed",
			})
			return
		}
	}

	writeOpsJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) metricsHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")

	if s == nil {
		w.WriteHeader(http.StatusOK)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), opsCheckTimeout)
	defer cancel()

	var (
		activeStreams           = s.activeStreams.Load()
		tcHits, tcMisses, tcSz  int64
		tracks, albums, artists int64
		scanActive              int
		scanCount               int64
		sonicRunning            int
		sonicAnalyzed           int
		sonicTotal              int
	)

	if s.transcoder != nil {
		tcHits, tcMisses, tcSz = s.transcoder.stats()
	}
	if s.store != nil && s.store.Stats != nil {
		if t, al, ar, err := s.store.Stats.GetLibraryCounts(ctx); err == nil {
			tracks, albums, artists = t, al, ar
		}
	}
	if s.scanner != nil {
		if st, err := s.scanner.Status(ctx); err == nil && st != nil {
			if st.Scanning {
				scanActive = 1
			}
			scanCount = int64(st.Count)
		}
	}
	if s.sonic != nil {
		st := s.sonic.Status(ctx)
		if st.Running {
			sonicRunning = 1
		}
		sonicAnalyzed = st.Analyzed
		sonicTotal = st.Total
	}
	scHits, scMisses, scScopes := s.ensureSonicCache().Stats()

	var outboxPending int64
	if s.store != nil && s.store.Integrations != nil {
		if n, err := s.store.Integrations.CountPendingOutbox(ctx); err == nil {
			outboxPending = n
		}
	}

	uptime := 0.0
	if !s.startedAt.IsZero() {
		if d := time.Since(s.startedAt).Seconds(); d > 0 {
			uptime = d
		}
	}

	var b strings.Builder
	writeGauge := func(name, help string, val any) {
		fmt.Fprintf(&b, "# HELP %s %s\n# TYPE %s gauge\n%s %v\n", name, help, name, name, val)
	}
	writeCounter := func(name, help string, val any) {
		fmt.Fprintf(&b, "# HELP %s %s\n# TYPE %s counter\n%s %v\n", name, help, name, name, val)
	}

	writeGauge("onzoku_active_streams", "Number of active audio stream requests.", activeStreams)
	writeCounter("onzoku_transcode_cache_hits_total", "Total transcode cache hits.", tcHits)
	writeCounter("onzoku_transcode_cache_misses_total", "Total transcode cache misses.", tcMisses)
	writeGauge("onzoku_transcode_cache_bytes", "Approximate size of the disk transcode cache in bytes.", tcSz)
	writeGauge("onzoku_library_tracks", "Total indexed tracks in the library.", tracks)
	writeGauge("onzoku_library_albums", "Total indexed albums in the library.", albums)
	writeGauge("onzoku_library_artists", "Total indexed artists in the library.", artists)
	writeGauge("onzoku_scan_active", "Whether a media library scan is currently running (1 or 0).", scanActive)
	writeGauge("onzoku_scan_count", "Media items processed in the current or last scan.", scanCount)
	writeGauge("onzoku_sonic_running", "Whether sonic acoustic analysis is currently running (1 or 0).", sonicRunning)
	writeGauge("onzoku_sonic_analyzed_tracks", "Number of tracks with sonic embeddings.", sonicAnalyzed)
	writeGauge("onzoku_sonic_total_tracks", "Total tracks eligible for sonic analysis.", sonicTotal)
	writeCounter("onzoku_sonic_cache_hits_total", "Total in-memory sonic corpus cache hits.", scHits)
	writeCounter("onzoku_sonic_cache_misses_total", "Total in-memory sonic corpus cache misses.", scMisses)
	writeGauge("onzoku_sonic_cache_scopes", "Number of cached user/global sonic corpus scopes.", scScopes)
	writeGauge("onzoku_scrobble_outbox_pending", "Number of pending scrobble outbox items awaiting delivery.", outboxPending)
	writeGauge("onzoku_uptime_seconds", "Server uptime in seconds.", fmt.Sprintf("%.3f", uptime))

	// Otter in-memory cache statistics.
	if s.cache != nil {
		type cacheSnapshot struct {
			name      string
			hits      int64
			misses    int64
			evictions int64
			ratio     float64
			size      int
		}
		authSt := s.cache.Auth.Stats()
		metaSt := s.cache.Metadata.Stats()
		imgSt := s.cache.Images.Stats()
		caches := []cacheSnapshot{
			{"auth", authSt.Hits(), authSt.Misses(), authSt.EvictedCount(), authSt.Ratio(), s.cache.Auth.Size()},
			{"metadata", metaSt.Hits(), metaSt.Misses(), metaSt.EvictedCount(), metaSt.Ratio(), s.cache.Metadata.Size()},
			{"images", imgSt.Hits(), imgSt.Misses(), imgSt.EvictedCount(), imgSt.Ratio(), s.cache.Images.Size()},
		}
		fmt.Fprintf(&b, "# HELP onzoku_cache_hits_total Total in-memory Otter cache hits.\n# TYPE onzoku_cache_hits_total counter\n")
		for _, c := range caches {
			fmt.Fprintf(&b, "onzoku_cache_hits_total{cache=%q} %d\n", c.name, c.hits)
		}
		fmt.Fprintf(&b, "# HELP onzoku_cache_misses_total Total in-memory Otter cache misses.\n# TYPE onzoku_cache_misses_total counter\n")
		for _, c := range caches {
			fmt.Fprintf(&b, "onzoku_cache_misses_total{cache=%q} %d\n", c.name, c.misses)
		}
		fmt.Fprintf(&b, "# HELP onzoku_cache_evictions_total Total in-memory Otter cache evictions.\n# TYPE onzoku_cache_evictions_total counter\n")
		for _, c := range caches {
			fmt.Fprintf(&b, "onzoku_cache_evictions_total{cache=%q} %d\n", c.name, c.evictions)
		}
		fmt.Fprintf(&b, "# HELP onzoku_cache_hit_ratio In-memory Otter cache hit ratio.\n# TYPE onzoku_cache_hit_ratio gauge\n")
		for _, c := range caches {
			fmt.Fprintf(&b, "onzoku_cache_hit_ratio{cache=%q} %.6f\n", c.name, c.ratio)
		}
		fmt.Fprintf(&b, "# HELP onzoku_cache_size Current number of entries in the in-memory Otter cache.\n# TYPE onzoku_cache_size gauge\n")
		for _, c := range caches {
			fmt.Fprintf(&b, "onzoku_cache_size{cache=%q} %d\n", c.name, c.size)
		}
	}

	// HTTP request counters and latency histogram.
	httpTotal := s.httpMetrics.requestsTotal.Load()
	httpDurSec := float64(s.httpMetrics.durationNanosSum.Load()) / float64(time.Second)
	writeCounter("onzoku_http_requests_total", "Total HTTP requests served.", httpTotal)
	fmt.Fprintf(&b, "# HELP onzoku_http_requests_by_status_total Total HTTP requests by status class.\n# TYPE onzoku_http_requests_by_status_total counter\n")
	fmt.Fprintf(&b, "onzoku_http_requests_by_status_total{status_class=\"2xx\"} %d\n", s.httpMetrics.requests2xx.Load())
	fmt.Fprintf(&b, "onzoku_http_requests_by_status_total{status_class=\"3xx\"} %d\n", s.httpMetrics.requests3xx.Load())
	fmt.Fprintf(&b, "onzoku_http_requests_by_status_total{status_class=\"4xx\"} %d\n", s.httpMetrics.requests4xx.Load())
	fmt.Fprintf(&b, "onzoku_http_requests_by_status_total{status_class=\"5xx\"} %d\n", s.httpMetrics.requests5xx.Load())
	fmt.Fprintf(&b, "# HELP onzoku_http_request_duration_seconds HTTP request latency in seconds.\n# TYPE onzoku_http_request_duration_seconds histogram\n")
	fmt.Fprintf(&b, "onzoku_http_request_duration_seconds_bucket{le=\"0.01\"} %d\n", s.httpMetrics.bucket10ms.Load())
	fmt.Fprintf(&b, "onzoku_http_request_duration_seconds_bucket{le=\"0.05\"} %d\n", s.httpMetrics.bucket50ms.Load())
	fmt.Fprintf(&b, "onzoku_http_request_duration_seconds_bucket{le=\"0.25\"} %d\n", s.httpMetrics.bucket250ms.Load())
	fmt.Fprintf(&b, "onzoku_http_request_duration_seconds_bucket{le=\"1\"} %d\n", s.httpMetrics.bucket1s.Load())
	fmt.Fprintf(&b, "onzoku_http_request_duration_seconds_bucket{le=\"5\"} %d\n", s.httpMetrics.bucket5s.Load())
	fmt.Fprintf(&b, "onzoku_http_request_duration_seconds_bucket{le=\"+Inf\"} %d\n", httpTotal)
	fmt.Fprintf(&b, "onzoku_http_request_duration_seconds_sum %.6f\n", httpDurSec)
	fmt.Fprintf(&b, "onzoku_http_request_duration_seconds_count %d\n", httpTotal)

	// Database pool statistics (write pool and read pool).
	if s.store != nil && s.store.DB() != nil {
		type poolStat struct {
			name  string
			stats sql.DBStats
		}
		pools := []poolStat{{name: "write", stats: s.store.DB().Stats()}}
		if readDB := s.store.ReadDB(); readDB != nil {
			pools = append(pools, poolStat{name: "read", stats: readDB.Stats()})
		}
		fmt.Fprintf(&b, "# HELP onzoku_db_open_connections Number of established database connections.\n# TYPE onzoku_db_open_connections gauge\n")
		for _, p := range pools {
			fmt.Fprintf(&b, "onzoku_db_open_connections{pool=%q} %d\n", p.name, p.stats.OpenConnections)
		}
		fmt.Fprintf(&b, "# HELP onzoku_db_in_use_connections Number of database connections currently in use.\n# TYPE onzoku_db_in_use_connections gauge\n")
		for _, p := range pools {
			fmt.Fprintf(&b, "onzoku_db_in_use_connections{pool=%q} %d\n", p.name, p.stats.InUse)
		}
		fmt.Fprintf(&b, "# HELP onzoku_db_idle_connections Number of idle database connections.\n# TYPE onzoku_db_idle_connections gauge\n")
		for _, p := range pools {
			fmt.Fprintf(&b, "onzoku_db_idle_connections{pool=%q} %d\n", p.name, p.stats.Idle)
		}
		fmt.Fprintf(&b, "# HELP onzoku_db_wait_count_total Total number of database connections waited for.\n# TYPE onzoku_db_wait_count_total counter\n")
		for _, p := range pools {
			fmt.Fprintf(&b, "onzoku_db_wait_count_total{pool=%q} %d\n", p.name, p.stats.WaitCount)
		}
		fmt.Fprintf(&b, "# HELP onzoku_db_wait_duration_seconds_total Total time blocked waiting for a database connection.\n# TYPE onzoku_db_wait_duration_seconds_total counter\n")
		for _, p := range pools {
			fmt.Fprintf(&b, "onzoku_db_wait_duration_seconds_total{pool=%q} %.6f\n", p.name, p.stats.WaitDuration.Seconds())
		}
	}

	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(b.String()))
}

func (s *Server) onzokuAdminBackupHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	q := r.URL.Query()
	if strings.EqualFold(q.Get("format"), "bundle") || strings.EqualFold(q.Get("bundle"), "true") || q.Get("bundle") == "1" {
		s.onzokuAdminBackupBundleHandler(w, r)
		return
	}
	if s == nil || s.store == nil || s.store.DB() == nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	if s.config != nil && s.config.DBEngine == config.DBPostgres {
		s.respondError(w, r, &types.Error{
			Code:    subsonic.ErrGeneric,
			Message: "Hot SQLite backup is only available when running with the SQLite database engine.",
			HelpURL: subsonic.HelpURL,
		})
		return
	}

	// Create a private 0700 temporary directory so VACUUM INTO writes into a
	// non-existent path inside a directory inaccessible to other local users
	// (avoiding both TOCTOU symlink races and world-readable /tmp dumps).
	tmpDir, err := os.MkdirTemp("", "onzoku-backup-*")
	if err != nil {
		s.log.Warn("admin backup: create temp dir", "err", err)
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	defer func() {
		_ = os.RemoveAll(tmpDir)
	}()
	if err := os.Chmod(tmpDir, 0o700); err != nil {
		s.log.Warn("admin backup: chmod temp dir", "err", err)
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	tmpPath := filepath.Join(tmpDir, "backup.db")

	if _, err := s.store.DB().ExecContext(r.Context(), `VACUUM INTO ?`, tmpPath); err != nil {
		s.log.Warn("admin backup: vacuum into failed", "err", err)
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}

	f, err := os.Open(tmpPath)
	if err != nil {
		s.log.Warn("admin backup: open snapshot", "err", err)
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	defer func() { _ = f.Close() }()

	filename := fmt.Sprintf("onzoku-backup-%s.db", time.Now().UTC().Format("20060102-150405"))
	w.Header().Set("Content-Type", "application/x-sqlite3")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename=%q`, filename))
	w.Header().Set("Cache-Control", "no-store")
	if info, err := f.Stat(); err == nil {
		w.Header().Set("Content-Length", strconv.FormatInt(info.Size(), 10))
	}
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(w, f)
}

// onzokuAdminBackupBundleHandler streams a verified master-key-aware .tar.gz
// backup bundle containing a consistent VACUUM INTO SQLite snapshot and
// manifest.json (with SHA-256 checksums and non-reversible master-key fingerprint).
func (s *Server) onzokuAdminBackupBundleHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if s == nil || s.store == nil || s.store.DB() == nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	if s.config != nil && s.config.DBEngine == config.DBPostgres {
		s.respondError(w, r, &types.Error{
			Code:    subsonic.ErrGeneric,
			Message: "Hot SQLite backup bundle is only available when running with the SQLite database engine.",
			HelpURL: subsonic.HelpURL,
		})
		return
	}

	tmpDir, err := os.MkdirTemp("", "onzoku-backup-dl-*")
	if err != nil {
		s.log.Warn("admin backup bundle: create temp dir", "err", err)
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	defer func() {
		_ = os.RemoveAll(tmpDir)
	}()
	if err := os.Chmod(tmpDir, 0o700); err != nil {
		s.log.Warn("admin backup bundle: chmod temp dir", "err", err)
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}

	bundlePath := filepath.Join(tmpDir, "bundle.tar.gz")
	res, err := backup.CreateBundleFile(r.Context(), s.store.DB(), bundlePath, backup.CreateOptions{
		MasterKey: subsonic.MasterKey(),
	})
	if err != nil {
		s.log.Warn("admin backup bundle: create failed", "err", err)
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}

	f, err := os.Open(bundlePath)
	if err != nil {
		s.log.Warn("admin backup bundle: open archive", "err", err)
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	defer func() { _ = f.Close() }()

	filename := fmt.Sprintf("onzoku-backup-%s.tar.gz", time.Now().UTC().Format("20060102-150405"))
	w.Header().Set("Content-Type", "application/gzip")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename=%q`, filename))
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Onzoku-Backup-Format-Version", strconv.Itoa(res.Manifest.FormatVersion))
	if res.Manifest.MasterKeyFingerprint != "" {
		w.Header().Set("X-Onzoku-Master-Key-Fingerprint", res.Manifest.MasterKeyFingerprint)
	}
	if info, err := f.Stat(); err == nil {
		w.Header().Set("Content-Length", strconv.FormatInt(info.Size(), 10))
	}
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(w, f)
}
