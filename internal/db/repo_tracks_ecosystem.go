package db

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
)

// MediaChapterModel represents a chapter marker or CUE sheet track offset on a media_file.
type MediaChapterModel struct {
	MediaFileID  string `json:"mediaFileId,omitempty"`
	ChapterIndex int    `json:"index"`
	StartMs      int64  `json:"startMs"`
	EndMs        int64  `json:"endMs"`
	Title        string `json:"title"`
	Artist       string `json:"artist,omitempty"`
	Source       string `json:"source"`
}

// LibraryHealthTrackRow holds lightweight per-track metadata used by the Library Health audit API.
type LibraryHealthTrackRow struct {
	ID                 string
	LibraryID          int64
	Path               string
	Title              string
	Artist             string
	Album              string
	Year               int
	Duration           float64
	Size               int64
	BitRate            int
	Suffix             string
	HasCoverArt        bool
	HasReplayGain      bool
	HasSonicEmbedding  bool
	FileHash           string
}

// LyricsPrefetchTrackRow holds the minimal track fields needed by the background lyrics prefetcher.
type LyricsPrefetchTrackRow struct {
	ID       string
	Path     string
	Title    string
	Artist   string
	Album    string
	Duration float64
}

// ScrobbleMatchTrackRow holds lightweight metadata for matching imported scrobbles to visible tracks.
type ScrobbleMatchTrackRow struct {
	ID       string
	Title    string
	Artist   string
	Album    string
	Duration float64
}

// GetTrackChapters returns all chapters stored for a media_file ordered by chapter_index.
func (r *TrackRepo) GetTrackChapters(ctx context.Context, mediaFileID string) ([]MediaChapterModel, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT media_file_id, chapter_index, start_ms, end_ms, title, artist, source
		 FROM media_chapters
		 WHERE media_file_id = ?
		 ORDER BY chapter_index ASC`,
		mediaFileID,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var out []MediaChapterModel
	for rows.Next() {
		var c MediaChapterModel
		if err := rows.Scan(&c.MediaFileID, &c.ChapterIndex, &c.StartMs, &c.EndMs, &c.Title, &c.Artist, &c.Source); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// SetTrackChapters replaces all chapter entries for a media_file.
func (r *TrackRepo) SetTrackChapters(ctx context.Context, mediaFileID string, chapters []MediaChapterModel) error {
	if _, err := r.db.ExecContext(ctx, `DELETE FROM media_chapters WHERE media_file_id = ?`, mediaFileID); err != nil {
		return fmt.Errorf("clear media_chapters: %w", err)
	}
	for i, c := range chapters {
		idx := c.ChapterIndex
		if idx < 0 {
			idx = i
		}
		src := strings.TrimSpace(c.Source)
		if src == "" {
			src = "embedded"
		}
		if _, err := r.db.ExecContext(ctx,
			`INSERT INTO media_chapters (media_file_id, chapter_index, start_ms, end_ms, title, artist, source)
			 VALUES (?, ?, ?, ?, ?, ?, ?)
			 ON CONFLICT (media_file_id, chapter_index) DO UPDATE SET
				start_ms = excluded.start_ms,
				end_ms = excluded.end_ms,
				title = excluded.title,
				artist = excluded.artist,
				source = excluded.source`,
			mediaFileID, idx, c.StartMs, c.EndMs, c.Title, c.Artist, src,
		); err != nil {
			return fmt.Errorf("insert media_chapters: %w", err)
		}
	}
	return nil
}

// DeleteTrackChapters removes all chapter entries for a media_file.
func (r *TrackRepo) DeleteTrackChapters(ctx context.Context, mediaFileID string) error {
	_, err := r.db.ExecContext(ctx, `DELETE FROM media_chapters WHERE media_file_id = ?`, mediaFileID)
	return err
}

// ListLibraryHealthTracks scans all tracks across libraries with cover-art, ReplayGain, sonic embedding,
// and scan hash flags for the admin Library Health report.
func (r *TrackRepo) ListLibraryHealthTracks(ctx context.Context) ([]LibraryHealthTrackRow, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT
			t.id,
			COALESCE(t.library_id, 0),
			t.path,
			t.title,
			t.artist,
			t.album,
			t.year,
			t.duration,
			t.size,
			t.bit_rate,
			t.suffix,
			CASE WHEN t.embed_art_path != '' OR COALESCE(al.embed_art_path, '') != '' OR COALESCE(al.cover_source, '') != '' THEN 1 ELSE 0 END,
			CASE WHEN t.rg_track_gain IS NOT NULL OR t.rg_album_gain IS NOT NULL THEN 1 ELSE 0 END,
			CASE WHEN se.media_file_id IS NOT NULL THEN 1 ELSE 0 END,
			COALESCE(sf.hash, '')
		FROM media_file t
		LEFT JOIN album al ON al.id = t.album_id
		LEFT JOIN sonic_embedding se ON se.media_file_id = t.id
		LEFT JOIN scan_file sf ON sf.media_file_id = t.id
		ORDER BY t.id ASC`,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var out []LibraryHealthTrackRow
	seen := make(map[string]struct{})
	for rows.Next() {
		var row LibraryHealthTrackRow
		var hasCover, hasRG, hasSonic int
		if err := rows.Scan(
			&row.ID, &row.LibraryID, &row.Path, &row.Title, &row.Artist, &row.Album,
			&row.Year, &row.Duration, &row.Size, &row.BitRate, &row.Suffix,
			&hasCover, &hasRG, &hasSonic, &row.FileHash,
		); err != nil {
			return nil, err
		}
		if _, dup := seen[row.ID]; dup {
			continue
		}
		seen[row.ID] = struct{}{}
		row.HasCoverArt = hasCover != 0
		row.HasReplayGain = hasRG != 0
		row.HasSonicEmbedding = hasSonic != 0
		out = append(out, row)
	}
	return out, rows.Err()
}

// ListTracksMissingLyrics returns tracks that currently have no stored lyrics in media_file.
func (r *TrackRepo) ListTracksMissingLyrics(ctx context.Context, limit int) ([]LyricsPrefetchTrackRow, error) {
	q := `
		SELECT id, path, title, artist, album, duration
		FROM media_file
		WHERE (lyrics IS NULL OR CAST(lyrics AS TEXT) = '' OR CAST(lyrics AS TEXT) = '[]' OR CAST(lyrics AS TEXT) = 'null')
		  AND title != '' AND artist != ''
		ORDER BY created_at DESC, id ASC`
	var rows *sql.Rows
	var err error
	if limit > 0 {
		rows, err = r.db.QueryContext(ctx, q+` LIMIT ?`, limit)
	} else {
		rows, err = r.db.QueryContext(ctx, q)
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var out []LyricsPrefetchTrackRow
	for rows.Next() {
		var row LyricsPrefetchTrackRow
		if err := rows.Scan(&row.ID, &row.Path, &row.Title, &row.Artist, &row.Album, &row.Duration); err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

// ListVisibleTracksForScrobbleMatch returns all tracks visible to userID for matching scrobble imports.
func (r *TrackRepo) ListVisibleTracksForScrobbleMatch(ctx context.Context, userID string) ([]ScrobbleMatchTrackRow, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT t.id, t.title, t.artist, t.album, t.duration
		FROM media_file t
		WHERE t.library_id`+userLibAccess+`
		ORDER BY t.id ASC`,
		userID,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var out []ScrobbleMatchTrackRow
	for rows.Next() {
		var row ScrobbleMatchTrackRow
		if err := rows.Scan(&row.ID, &row.Title, &row.Artist, &row.Album, &row.Duration); err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

// GetTrackPathIndex returns a map of track path -> track ID (and lowercased path -> track ID)
// for all tracks belonging to libraryID (or all libraries if libraryID <= 0).
func (r *TrackRepo) GetTrackPathIndex(ctx context.Context, libraryID int64) (exact map[string]string, lower map[string]string, err error) {
	var rows *sql.Rows
	if libraryID > 0 {
		rows, err = r.db.QueryContext(ctx, `SELECT id, path FROM media_file WHERE library_id = ?`, libraryID)
	} else {
		rows, err = r.db.QueryContext(ctx, `SELECT id, path FROM media_file`)
	}
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = rows.Close() }()

	exact = make(map[string]string)
	lower = make(map[string]string)
	for rows.Next() {
		var id, path string
		if err := rows.Scan(&id, &path); err != nil {
			return nil, nil, err
		}
		exact[path] = id
		lower[strings.ToLower(path)] = id
	}
	return exact, lower, rows.Err()
}

// GetTrackDurationByID returns a track's duration in seconds.
func (r *TrackRepo) GetTrackDurationByID(ctx context.Context, id string) (float64, error) {
	var d float64
	err := r.db.QueryRowContext(ctx, `SELECT duration FROM media_file WHERE id = ?`, id).Scan(&d)
	return d, err
}
