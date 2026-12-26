package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/pulsar-dt/onzoku/internal/db"
	"github.com/pulsar-dt/onzoku/internal/subsonic"
)

const (
	statsDefaultLimit = 10
	statsMaxLimit     = 50
	statsCacheTTL     = 5 * time.Minute
)

type cachedListeningStats struct {
	scrobbleGen uint64
	sinceMin    int64
	cachedAt    time.Time
	stats       *db.ListeningStats
}

// statsNow is overridable in tests for deterministic time-range testing.
var statsNow = time.Now

func writeOnzokuJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeOnzokuError(w http.ResponseWriter, status int, msg string) {
	writeOnzokuJSON(w, status, map[string]any{
		"ok":    false,
		"error": msg,
	})
}

func parseStatsRange(raw string, now time.Time) (label string, sinceMS int64, ok bool) {
	r := strings.TrimSpace(strings.ToLower(raw))
	if r == "" {
		r = "30d"
	}
	switch r {
	case "7d":
		return "7d", now.AddDate(0, 0, -7).UnixMilli(), true
	case "30d":
		return "30d", now.AddDate(0, 0, -30).UnixMilli(), true
	case "90d":
		return "90d", now.AddDate(0, 0, -90).UnixMilli(), true
	case "1y":
		return "1y", now.AddDate(-1, 0, 0).UnixMilli(), true
	case "all":
		return "all", 0, true
	default:
		return "", 0, false
	}
}

func (s *Server) onzokuStatsHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeOnzokuError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)
	if user == nil {
		writeOnzokuError(w, http.StatusUnauthorized, "unauthorized")
		return
	}

	now := statsNow().UTC()
	rangeLabel, sinceMS, ok := parseStatsRange(r.Form.Get("range"), now)
	if !ok {
		writeOnzokuError(w, http.StatusBadRequest, "invalid range (want 7d, 30d, 90d, 1y, or all)")
		return
	}

	limit := statsDefaultLimit
	if rawLimit := strings.TrimSpace(r.Form.Get("limit")); rawLimit != "" {
		n, err := strconv.Atoi(rawLimit)
		if err != nil || n < 1 {
			writeOnzokuError(w, http.StatusBadRequest, "invalid limit")
			return
		}
		if n > statsMaxLimit {
			n = statsMaxLimit
		}
		limit = n
	}

	cacheKey := fmt.Sprintf("stats:%s:%d:%s:%d", user.ID, s.libAccessGen(), rangeLabel, limit)
	scrobbleGen := s.store.Interactions.ScrobbleGen()
	sinceMin := sinceMS / 60_000
	if s.cache != nil {
		if val, hit := s.cache.Metadata.Get(cacheKey); hit {
			if entry, ok := val.(*cachedListeningStats); ok && entry != nil &&
				entry.scrobbleGen == scrobbleGen &&
				entry.sinceMin == sinceMin &&
				now.Sub(entry.cachedAt) < statsCacheTTL &&
				!now.Before(entry.cachedAt) {
				writeOnzokuJSON(w, http.StatusOK, entry.stats)
				return
			}
		}
	}

	stats, err := s.store.Stats.GetListeningStats(ctx, user.ID, rangeLabel, sinceMS, limit)
	if err != nil {
		s.log.Error("listening stats query failed", "userId", user.ID, "range", rangeLabel, "err", err)
		writeOnzokuError(w, http.StatusInternalServerError, "failed to load listening stats")
		return
	}

	if s.cache != nil {
		s.cache.Metadata.Set(cacheKey, &cachedListeningStats{
			scrobbleGen: scrobbleGen,
			sinceMin:    sinceMin,
			cachedAt:    now,
			stats:       stats,
		})
	}

	writeOnzokuJSON(w, http.StatusOK, stats)
}
