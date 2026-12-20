package server

import (
	"math"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/pulsar-dt/onzoku/internal/db"
)

const (
	defaultLibraryHealthLimit = 100
	maxLibraryHealthLimit     = 500
)

type libraryHealthSummary struct {
	TotalTracks            int `json:"totalTracks"`
	MissingFiles           int `json:"missingFiles"`
	DuplicateGroups        int `json:"duplicateGroups"`
	MissingCoverArt        int `json:"missingCoverArt"`
	MissingReplayGain      int `json:"missingReplayGain"`
	MissingSonicEmbeddings int `json:"missingSonicEmbeddings"`
	MissingEssentialTags   int `json:"missingEssentialTags"`
}

type libraryHealthTrackItem struct {
	ID       string  `json:"id"`
	Path     string  `json:"path"`
	Title    string  `json:"title"`
	Artist   string  `json:"artist"`
	Album    string  `json:"album"`
	Year     int     `json:"year,omitempty"`
	Duration float64 `json:"duration"`
	Size     int64   `json:"size,omitempty"`
	BitRate  int     `json:"bitRate,omitempty"`
	Suffix   string  `json:"suffix,omitempty"`
}

type libraryHealthDuplicateGroup struct {
	Key    string                   `json:"key"`
	Reason string                   `json:"reason"`
	Tracks []libraryHealthTrackItem `json:"tracks"`
}

type libraryHealthIncompleteTrack struct {
	ID            string   `json:"id"`
	Path          string   `json:"path"`
	Title         string   `json:"title"`
	Artist        string   `json:"artist"`
	Album         string   `json:"album"`
	Year          int      `json:"year"`
	MissingFields []string `json:"missingFields"`
}

type libraryHealthReport struct {
	GeneratedAt        string                         `json:"generatedAt"`
	Limit              int                            `json:"limit"`
	Summary            libraryHealthSummary           `json:"summary"`
	Duplicates         []libraryHealthDuplicateGroup  `json:"duplicates"`
	MissingFiles       []libraryHealthTrackItem       `json:"missingFiles"`
	IncompleteMetadata []libraryHealthIncompleteTrack `json:"incompleteMetadata"`
}

func (s *Server) onzokuLibraryHealthHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeOnzokuError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	limit := defaultLibraryHealthLimit
	if raw := strings.TrimSpace(r.FormValue("limit")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 {
			writeOnzokuError(w, http.StatusBadRequest, "limit must be a positive integer")
			return
		}
		if n > maxLibraryHealthLimit {
			n = maxLibraryHealthLimit
		}
		limit = n
	}

	tracks, err := s.store.Tracks.ListLibraryHealthTracks(r.Context())
	if err != nil {
		writeOnzokuError(w, http.StatusInternalServerError, "failed to audit library health")
		return
	}

	report := buildLibraryHealthReport(tracks, limit)
	writeOnzokuJSON(w, http.StatusOK, report)
}

func toHealthTrackItem(t db.LibraryHealthTrackRow) libraryHealthTrackItem {
	return libraryHealthTrackItem{
		ID:       t.ID,
		Path:     t.Path,
		Title:    t.Title,
		Artist:   t.Artist,
		Album:    t.Album,
		Year:     t.Year,
		Duration: t.Duration,
		Size:     t.Size,
		BitRate:  t.BitRate,
		Suffix:   t.Suffix,
	}
}

func buildLibraryHealthReport(tracks []db.LibraryHealthTrackRow, limit int) libraryHealthReport {
	summary := libraryHealthSummary{
		TotalTracks: len(tracks),
	}

	missingFiles := make([]libraryHealthTrackItem, 0)
	incomplete := make([]libraryHealthIncompleteTrack, 0)

	hashBuckets := make(map[string][]db.LibraryHealthTrackRow)
	metaBuckets := make(map[string][]db.LibraryHealthTrackRow)

	for _, t := range tracks {
		if !t.HasCoverArt {
			summary.MissingCoverArt++
		}
		if !t.HasReplayGain {
			summary.MissingReplayGain++
		}
		if !t.HasSonicEmbedding {
			summary.MissingSonicEmbeddings++
		}

		// Missing file check on disk.
		if t.Path == "" {
			summary.MissingFiles++
			if len(missingFiles) < limit {
				missingFiles = append(missingFiles, toHealthTrackItem(t))
			}
		} else if _, err := os.Stat(t.Path); err != nil {
			summary.MissingFiles++
			if len(missingFiles) < limit {
				missingFiles = append(missingFiles, toHealthTrackItem(t))
			}
		}

		// Missing essential tags check.
		var missingFields []string
		if strings.TrimSpace(t.Title) == "" {
			missingFields = append(missingFields, "title")
		}
		if strings.TrimSpace(t.Artist) == "" {
			missingFields = append(missingFields, "artist")
		}
		if strings.TrimSpace(t.Album) == "" {
			missingFields = append(missingFields, "album")
		}
		if t.Year <= 0 {
			missingFields = append(missingFields, "year")
		}
		if len(missingFields) > 0 {
			summary.MissingEssentialTags++
			if len(incomplete) < limit {
				incomplete = append(incomplete, libraryHealthIncompleteTrack{
					ID:            t.ID,
					Path:          t.Path,
					Title:         t.Title,
					Artist:        t.Artist,
					Album:         t.Album,
					Year:          t.Year,
					MissingFields: missingFields,
				})
			}
		}

		if h := strings.TrimSpace(t.FileHash); h != "" {
			hashBuckets[h] = append(hashBuckets[h], t)
		}

		normArtist := strings.ToLower(strings.TrimSpace(t.Artist))
		normAlbum := strings.ToLower(strings.TrimSpace(t.Album))
		normTitle := strings.ToLower(strings.TrimSpace(t.Title))
		if normArtist != "" && normTitle != "" {
			key := normArtist + " | " + normAlbum + " | " + normTitle
			metaBuckets[key] = append(metaBuckets[key], t)
		}
	}

	// Build duplicate groups: first exact file hash matches, then normalized metadata + duration within 2s.
	allGroups := make([]libraryHealthDuplicateGroup, 0)
	groupedByHash := make(map[string]bool)

	hashKeys := make([]string, 0, len(hashBuckets))
	for h, list := range hashBuckets {
		if len(list) >= 2 {
			hashKeys = append(hashKeys, h)
		}
	}
	sort.Strings(hashKeys)
	for _, h := range hashKeys {
		list := hashBuckets[h]
		items := make([]libraryHealthTrackItem, 0, len(list))
		for _, t := range list {
			groupedByHash[t.ID] = true
			items = append(items, toHealthTrackItem(t))
		}
		allGroups = append(allGroups, libraryHealthDuplicateGroup{
			Key:    "hash:" + h,
			Reason: "file_hash",
			Tracks: items,
		})
	}

	metaKeys := make([]string, 0, len(metaBuckets))
	for k, list := range metaBuckets {
		if len(list) >= 2 {
			metaKeys = append(metaKeys, k)
		}
	}
	sort.Strings(metaKeys)
	for _, k := range metaKeys {
		list := append([]db.LibraryHealthTrackRow(nil), metaBuckets[k]...)
		sort.Slice(list, func(i, j int) bool {
			if list[i].Duration != list[j].Duration {
				return list[i].Duration < list[j].Duration
			}
			return list[i].ID < list[j].ID
		})
		// Cluster tracks whose durations are within 2 seconds of the cluster anchor.
		i := 0
		for i < len(list) {
			j := i + 1
			for j < len(list) && math.Abs(list[j].Duration-list[i].Duration) <= 2.0 {
				j++
			}
			cluster := list[i:j]
			if len(cluster) >= 2 {
				// Avoid emitting a duplicate group if all tracks in this cluster are already identical-hash duplicates.
				allInHash := true
				for _, t := range cluster {
					if !groupedByHash[t.ID] {
						allInHash = false
						break
					}
				}
				if !allInHash {
					items := make([]libraryHealthTrackItem, 0, len(cluster))
					for _, t := range cluster {
						items = append(items, toHealthTrackItem(t))
					}
					allGroups = append(allGroups, libraryHealthDuplicateGroup{
						Key:    k,
						Reason: "metadata_duration",
						Tracks: items,
					})
				}
			}
			i = j
		}
	}

	summary.DuplicateGroups = len(allGroups)
	duplicates := allGroups
	if len(duplicates) > limit {
		duplicates = duplicates[:limit]
	}

	return libraryHealthReport{
		GeneratedAt:        time.Now().UTC().Format(time.RFC3339),
		Limit:              limit,
		Summary:            summary,
		Duplicates:         duplicates,
		MissingFiles:       missingFiles,
		IncompleteMetadata: incomplete,
	}
}
