package server

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/pulsar-dt/onzoku/internal/subsonic"
)

const maxScrobbleImportBytes = 16 << 20 // 16 MiB

type exportedScrobbleItem struct {
	PlayedAt      string `json:"playedAt"`
	TrackID       string `json:"trackId"`
	Title         string `json:"title"`
	Artist        string `json:"artist"`
	Album         string `json:"album"`
	Duration      int    `json:"duration"`
	MusicBrainzID string `json:"musicBrainzId,omitempty"`
}

// onzokuExportScrobblesHandler streams the authenticated user's scrobbles as JSON (default) or CSV.
// Mounted on GET /rest/onzokuExportScrobbles.view and GET /api/scrobbles/export.
func (s *Server) onzokuExportScrobblesHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeOnzokuError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)
	if user == nil {
		writeOnzokuError(w, http.StatusUnauthorized, "unauthorized")
		return
	}

	format := strings.ToLower(strings.TrimSpace(r.FormValue("format")))
	if format == "" {
		format = "json"
	}
	if format != "json" && format != "csv" {
		writeOnzokuError(w, http.StatusBadRequest, "format must be json or csv")
		return
	}

	rows, err := s.store.Interactions.ExportUserScrobbles(ctx, user.ID)
	if err != nil {
		writeOnzokuError(w, http.StatusInternalServerError, "failed to export scrobbles")
		return
	}

	if format == "csv" {
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		w.Header().Set("Content-Disposition", `attachment; filename="onzoku-scrobbles.csv"`)
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusOK)
		if r.Method == http.MethodHead {
			return
		}
		cw := csv.NewWriter(w)
		_ = cw.Write([]string{"playedAt", "trackId", "title", "artist", "album", "duration", "musicBrainzId"})
		for _, row := range rows {
			playedAt := time.UnixMilli(row.PlayedAtMs).UTC().Format(time.RFC3339)
			dur := strconv.Itoa(int(math.Round(row.Duration)))
			_ = cw.Write([]string{
				playedAt,
				row.TrackID,
				row.Title,
				row.Artist,
				row.Album,
				dur,
				row.MusicBrainzID,
			})
		}
		cw.Flush()
		return
	}

	items := make([]exportedScrobbleItem, 0, len(rows))
	for _, row := range rows {
		items = append(items, exportedScrobbleItem{
			PlayedAt:      time.UnixMilli(row.PlayedAtMs).UTC().Format(time.RFC3339),
			TrackID:       row.TrackID,
			Title:         row.Title,
			Artist:        row.Artist,
			Album:         row.Album,
			Duration:      int(math.Round(row.Duration)),
			MusicBrainzID: row.MusicBrainzID,
		})
	}

	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="onzoku-scrobbles.json"`)
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodHead {
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"version":    1,
		"exportedAt": time.Now().UTC().Format(time.RFC3339),
		"username":   user.Username,
		"count":      len(items),
		"scrobbles":  items,
	})
}

type importedScrobbleRow struct {
	TrackID   string
	Artist    string
	Title     string
	Album     string
	PlayedAt  int64 // Unix ms
	ValidTime bool
}

// onzokuImportScrobblesHandler imports scrobbles from JSON or CSV, matching against user-visible
// library tracks and deduplicating existing (user_id, media_file_id, played_at) rows.
// Mounted on POST /rest/onzokuImportScrobbles.view and POST /api/scrobbles/import.
func (s *Server) onzokuImportScrobblesHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeOnzokuError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)
	if user == nil {
		writeOnzokuError(w, http.StatusUnauthorized, "unauthorized")
		return
	}

	format := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("format")))
	rawBody, detectedFmt, err := readScrobbleImportPayload(r, format)
	if err != nil {
		writeOnzokuError(w, http.StatusBadRequest, err.Error())
		return
	}
	if format == "" {
		format = detectedFmt
	}
	if format != "json" && format != "csv" {
		writeOnzokuError(w, http.StatusBadRequest, "format must be json or csv")
		return
	}

	var entries []importedScrobbleRow
	if format == "json" {
		entries, err = parseImportedScrobblesJSON(rawBody)
	} else {
		entries, err = parseImportedScrobblesCSV(rawBody)
	}
	if err != nil {
		writeOnzokuError(w, http.StatusBadRequest, fmt.Sprintf("failed to parse %s scrobbles: %v", format, err))
		return
	}

	visibleTracks, err := s.store.Tracks.ListVisibleTracksForScrobbleMatch(ctx, user.ID)
	if err != nil {
		writeOnzokuError(w, http.StatusInternalServerError, "failed to load visible library tracks")
		return
	}

	byID := make(map[string]string, len(visibleTracks))
	byArtistAlbumTitle := make(map[string]string, len(visibleTracks))
	byArtistTitle := make(map[string]string, len(visibleTracks))
	for _, t := range visibleTracks {
		byID[t.ID] = t.ID
		na := normalizeScrobbleKey(t.Artist)
		nt := normalizeScrobbleKey(t.Title)
		nal := normalizeScrobbleKey(t.Album)
		if na != "" && nt != "" {
			if nal != "" {
				k := na + "\x00" + nal + "\x00" + nt
				if _, exists := byArtistAlbumTitle[k]; !exists {
					byArtistAlbumTitle[k] = t.ID
				}
			}
			k2 := na + "\x00" + nt
			if _, exists := byArtistTitle[k2]; !exists {
				byArtistTitle[k2] = t.ID
			}
		}
	}

	imported := 0
	skipped := 0
	unmatched := 0

	for _, e := range entries {
		if !e.ValidTime || e.PlayedAt <= 0 {
			unmatched++
			continue
		}
		var trackID string
		if e.TrackID != "" {
			if id, ok := byID[e.TrackID]; ok {
				trackID = id
			}
		}
		if trackID == "" {
			na := normalizeScrobbleKey(e.Artist)
			nt := normalizeScrobbleKey(e.Title)
			nal := normalizeScrobbleKey(e.Album)
			if na != "" && nt != "" {
				if nal != "" {
					trackID = byArtistAlbumTitle[na+"\x00"+nal+"\x00"+nt]
				}
				if trackID == "" {
					trackID = byArtistTitle[na+"\x00"+nt]
				}
			}
		}
		if trackID == "" {
			unmatched++
			continue
		}

		inserted, ierr := s.store.Interactions.ImportScrobbleIfNotExists(ctx, user.ID, trackID, e.PlayedAt)
		if ierr != nil {
			writeOnzokuError(w, http.StatusInternalServerError, "failed to import scrobble")
			return
		}
		if inserted {
			imported++
		} else {
			skipped++
		}
	}

	writeOnzokuJSON(w, http.StatusOK, map[string]any{
		"imported":  imported,
		"skipped":   skipped,
		"unmatched": unmatched,
	})
}

func readScrobbleImportPayload(r *http.Request, explicitFormat string) ([]byte, string, error) {
	ct := strings.ToLower(r.Header.Get("Content-Type"))
	if strings.HasPrefix(ct, "multipart/form-data") {
		if err := r.ParseMultipartForm(maxScrobbleImportBytes); err != nil {
			return nil, "", fmt.Errorf("invalid multipart form: %w", err)
		}
		if r.MultipartForm != nil {
			defer func() { _ = r.MultipartForm.RemoveAll() }()
		}
		if explicitFormat == "" {
			explicitFormat = strings.ToLower(strings.TrimSpace(r.FormValue("format")))
		}
		f, hdr, err := r.FormFile("file")
		if err != nil {
			return nil, "", fmt.Errorf("missing multipart file field: %w", err)
		}
		defer func() { _ = f.Close() }()
		data, err := io.ReadAll(io.LimitReader(f, maxScrobbleImportBytes+1))
		if err != nil {
			return nil, "", err
		}
		if len(data) > maxScrobbleImportBytes {
			return nil, "", fmt.Errorf("import payload exceeds maximum size")
		}
		fmtGuess := explicitFormat
		if fmtGuess == "" && hdr != nil {
			fn := strings.ToLower(hdr.Filename)
			if strings.HasSuffix(fn, ".csv") {
				fmtGuess = "csv"
			} else if strings.HasSuffix(fn, ".json") {
				fmtGuess = "json"
			}
		}
		if fmtGuess == "" {
			fmtGuess = sniffScrobbleFormat(data, ct)
		}
		return data, fmtGuess, nil
	}

	if r.Body == nil {
		return nil, "", fmt.Errorf("empty request body")
	}
	data, err := io.ReadAll(io.LimitReader(r.Body, maxScrobbleImportBytes+1))
	if err != nil {
		return nil, "", err
	}
	if len(data) > maxScrobbleImportBytes {
		return nil, "", fmt.Errorf("import payload exceeds maximum size")
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return nil, "", fmt.Errorf("empty request body")
	}
	fmtGuess := explicitFormat
	if fmtGuess == "" {
		fmtGuess = sniffScrobbleFormat(data, ct)
	}
	return data, fmtGuess, nil
}

func sniffScrobbleFormat(data []byte, contentType string) string {
	if strings.Contains(contentType, "csv") {
		return "csv"
	}
	if strings.Contains(contentType, "json") {
		return "json"
	}
	trimmed := bytes.TrimSpace(bytes.TrimPrefix(data, []byte("\xef\xbb\xbf")))
	if len(trimmed) > 0 && (trimmed[0] == '{' || trimmed[0] == '[') {
		return "json"
	}
	return "csv"
}

func normalizeScrobbleKey(s string) string {
	return strings.ToLower(strings.TrimSpace(s))
}

func parseScrobbleTimestamp(raw any) (int64, bool) {
	switch v := raw.(type) {
	case nil:
		return 0, false
	case float64:
		n := int64(v)
		return normalizeUnixTimestampMs(n)
	case int64:
		return normalizeUnixTimestampMs(v)
	case json.Number:
		if n, err := v.Int64(); err == nil {
			return normalizeUnixTimestampMs(n)
		}
		if f, err := v.Float64(); err == nil {
			return normalizeUnixTimestampMs(int64(f))
		}
		return 0, false
	case string:
		s := strings.TrimSpace(v)
		if s == "" {
			return 0, false
		}
		if n, err := strconv.ParseInt(s, 10, 64); err == nil {
			return normalizeUnixTimestampMs(n)
		}
		if f, err := strconv.ParseFloat(s, 64); err == nil {
			return normalizeUnixTimestampMs(int64(f))
		}
		for _, layout := range []string{
			time.RFC3339Nano,
			time.RFC3339,
			"2006-01-02 15:04:05",
			"2006-01-02 15:04:05Z07:00",
			"2006-01-02T15:04:05",
		} {
			if t, err := time.Parse(layout, s); err == nil {
				return t.UTC().UnixMilli(), true
			}
		}
		return 0, false
	default:
		return 0, false
	}
}

func normalizeUnixTimestampMs(n int64) (int64, bool) {
	if n <= 0 {
		return 0, false
	}
	// Values < 1e11 are Unix seconds; >= 1e11 are Unix milliseconds.
	if n < 100_000_000_000 {
		return n * 1000, true
	}
	return n, true
}

func parseImportedScrobblesJSON(raw []byte) ([]importedScrobbleRow, error) {
	raw = bytes.TrimSpace(bytes.TrimPrefix(raw, []byte("\xef\xbb\xbf")))
	var rawItems []map[string]any

	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()

	if len(raw) > 0 && raw[0] == '[' {
		if err := dec.Decode(&rawItems); err != nil {
			return nil, err
		}
	} else {
		var wrapper struct {
			Scrobbles []map[string]any `json:"scrobbles"`
			Items     []map[string]any `json:"items"`
			Listens   []map[string]any `json:"listens"`
		}
		if err := dec.Decode(&wrapper); err != nil {
			return nil, err
		}
		switch {
		case len(wrapper.Scrobbles) > 0:
			rawItems = wrapper.Scrobbles
		case len(wrapper.Items) > 0:
			rawItems = wrapper.Items
		case len(wrapper.Listens) > 0:
			rawItems = wrapper.Listens
		}
	}

	out := make([]importedScrobbleRow, 0, len(rawItems))
	for _, m := range rawItems {
		row := importedScrobbleRow{
			TrackID: firstJSONString(m, "trackId", "track_id", "mediaFileId"),
			Artist:  firstJSONString(m, "artist", "artistName", "artist_name"),
			Title:   firstJSONString(m, "title", "track", "trackName", "track_name"),
			Album:   firstJSONString(m, "album", "albumName", "album_name", "release_name"),
		}
		for _, k := range []string{"playedAt", "played_at", "timestamp", "uts", "listened_at", "date"} {
			if val, ok := m[k]; ok {
				if ms, valid := parseScrobbleTimestamp(val); valid {
					row.PlayedAt = ms
					row.ValidTime = true
					break
				}
			}
		}
		out = append(out, row)
	}
	return out, nil
}

func firstJSONString(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k]; ok {
			if s, ok := v.(string); ok {
				if s = strings.TrimSpace(s); s != "" {
					return s
				}
			}
		}
	}
	return ""
}

func parseImportedScrobblesCSV(raw []byte) ([]importedScrobbleRow, error) {
	raw = bytes.TrimPrefix(raw, []byte("\xef\xbb\xbf"))
	cr := csv.NewReader(bytes.NewReader(raw))
	cr.FieldsPerRecord = -1
	records, err := cr.ReadAll()
	if err != nil {
		return nil, err
	}
	if len(records) == 0 {
		return nil, nil
	}

	colIdx := map[string]int{
		"playedat": -1,
		"trackid":  -1,
		"artist":   -1,
		"title":    -1,
		"album":    -1,
	}

	startRow := 0
	headerMatched := false
	for i, col := range records[0] {
		h := strings.ToLower(strings.TrimSpace(col))
		switch h {
		case "playedat", "played_at", "timestamp", "uts", "date", "listened_at", "time":
			colIdx["playedat"] = i
			headerMatched = true
		case "trackid", "track_id", "mediafileid":
			colIdx["trackid"] = i
			headerMatched = true
		case "artist", "artist_name", "artistname":
			colIdx["artist"] = i
			headerMatched = true
		case "title", "track", "track_name", "trackname", "song":
			colIdx["title"] = i
			headerMatched = true
		case "album", "album_name", "albumname", "release":
			colIdx["album"] = i
			headerMatched = true
		}
	}

	if headerMatched {
		startRow = 1
	} else {
		// Standard positional fallback: artist,title,album,timestamp
		colIdx["artist"] = 0
		colIdx["title"] = 1
		colIdx["album"] = 2
		colIdx["playedat"] = 3
	}

	cell := func(rec []string, idx int) string {
		if idx < 0 || idx >= len(rec) {
			return ""
		}
		return strings.TrimSpace(rec[idx])
	}

	out := make([]importedScrobbleRow, 0, len(records)-startRow)
	for _, rec := range records[startRow:] {
		if len(rec) == 0 {
			continue
		}
		nonEmpty := false
		for _, v := range rec {
			if strings.TrimSpace(v) != "" {
				nonEmpty = true
				break
			}
		}
		if !nonEmpty {
			continue
		}
		tsRaw := cell(rec, colIdx["playedat"])
		ms, valid := parseScrobbleTimestamp(tsRaw)
		out = append(out, importedScrobbleRow{
			TrackID:   cell(rec, colIdx["trackid"]),
			Artist:    cell(rec, colIdx["artist"]),
			Title:     cell(rec, colIdx["title"]),
			Album:     cell(rec, colIdx["album"]),
			PlayedAt:  ms,
			ValidTime: valid,
		})
	}
	return out, nil
}
