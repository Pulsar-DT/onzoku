package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"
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
	writeGauge("onzoku_uptime_seconds", "Server uptime in seconds.", fmt.Sprintf("%.3f", uptime))

	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(b.String()))
}
