package db

import (
	"context"
	"database/sql"
	"errors"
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
	ID                string
	LibraryID         int64
	Path              string
	Title             string
	Artist            string
	Album             string
	Year              int
	Duration          float64
	Size              int64
	BitRate           int
	Suffix            string
	HasCoverArt       bool
	HasReplayGain     bool
	HasSonicEmbedding bool
	FileHash          string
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

// ExplicitTaggerTrackRow holds the minimal track fields needed by the automatic explicit tagger.
type ExplicitTaggerTrackRow struct {
	ID             string
	LibraryID      sql.NullInt64
	AlbumID        sql.NullString
	Path           string
	Title          string
	Artist         string
	Album          string
	Duration       float64
	ExplicitStatus string
}

// ExplicitLibraryStats summarizes explicit tagging coverage across a library (or all libraries).
type ExplicitLibraryStats struct {
	Total    int `json:"total"`
	Explicit int `json:"explicit"`
	Clean    int `json:"clean"`
	Untagged int `json:"untagged"`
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
	return withTx(ctx, r.db, func(exec DBExecutor) error {
		if _, err := exec.ExecContext(ctx, `DELETE FROM media_chapters WHERE media_file_id = ?`, mediaFileID); err != nil {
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
			if _, err := exec.ExecContext(ctx,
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
	})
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

// ListTracksForExplicitTagging returns tracks eligible for automatic explicit tagging.
// When force is false, only tracks with empty explicit_status are returned.
// When libraryID > 0, results are restricted to that library.
func (r *TrackRepo) ListTracksForExplicitTagging(ctx context.Context, libraryID int, force bool, limit int) ([]ExplicitTaggerTrackRow, error) {
	var where []string
	var args []any
	where = append(where, "title != '' AND artist != ''")
	if !force {
		where = append(where, "(explicit_status IS NULL OR explicit_status = '')")
	}
	if libraryID > 0 {
		where = append(where, "library_id = ?")
		args = append(args, libraryID)
	}
	q := `
		SELECT id, library_id, album_id, path, title, artist, album, duration, explicit_status
		FROM media_file
		WHERE ` + strings.Join(where, " AND ") + `
		ORDER BY created_at DESC, id ASC`
	if limit > 0 {
		q += ` LIMIT ?`
		args = append(args, limit)
	}

	rows, err := r.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var out []ExplicitTaggerTrackRow
	for rows.Next() {
		var row ExplicitTaggerTrackRow
		if err := rows.Scan(
			&row.ID, &row.LibraryID, &row.AlbumID, &row.Path,
			&row.Title, &row.Artist, &row.Album, &row.Duration, &row.ExplicitStatus,
		); err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

// ListTracksByExplicitStatus returns paginated tracks matching status ("untagged", "explicit", or "clean")
// with an optional substring filter on title/artist/album, plus the total matching count.
func (r *TrackRepo) ListTracksByExplicitStatus(
	ctx context.Context,
	libraryID int,
	status string,
	query string,
	limit int,
	offset int,
) ([]ExplicitTaggerTrackRow, int, error) {
	var where []string
	var args []any

	switch strings.ToLower(strings.TrimSpace(status)) {
	case "explicit":
		where = append(where, "LOWER(explicit_status) = 'explicit'")
	case "clean":
		where = append(where, "LOWER(explicit_status) = 'clean'")
	default:
		where = append(where, "(explicit_status IS NULL OR explicit_status = '' OR LOWER(explicit_status) NOT IN ('explicit', 'clean'))")
	}

	if libraryID > 0 {
		where = append(where, "library_id = ?")
		args = append(args, libraryID)
	}

	if qStr := strings.TrimSpace(query); qStr != "" {
		pat := "%" + escapeLikePattern(strings.ToLower(qStr)) + "%"
		where = append(where, `(LOWER(title) LIKE ? ESCAPE '\' OR LOWER(artist) LIKE ? ESCAPE '\' OR LOWER(album) LIKE ? ESCAPE '\')`)
		args = append(args, pat, pat, pat)
	}

	whereSQL := strings.Join(where, " AND ")

	var total int
	countQ := `SELECT COUNT(*) FROM media_file WHERE ` + whereSQL
	if err := r.db.QueryRowContext(ctx, countQ, args...).Scan(&total); err != nil {
		return nil, 0, err
	}

	if limit <= 0 {
		limit = 100
	}
	if limit > 500 {
		limit = 500
	}
	if offset < 0 {
		offset = 0
	}

	listArgs := make([]any, 0, len(args)+2)
	listArgs = append(listArgs, args...)
	listArgs = append(listArgs, limit, offset)

	listQ := `
		SELECT id, library_id, album_id, path, title, artist, album, duration, explicit_status
		FROM media_file
		WHERE ` + whereSQL + `
		ORDER BY LOWER(artist) ASC, LOWER(album) ASC, LOWER(title) ASC, id ASC
		LIMIT ? OFFSET ?`

	rows, err := r.db.QueryContext(ctx, listQ, listArgs...)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = rows.Close() }()

	var out []ExplicitTaggerTrackRow
	for rows.Next() {
		var row ExplicitTaggerTrackRow
		if err := rows.Scan(
			&row.ID, &row.LibraryID, &row.AlbumID, &row.Path,
			&row.Title, &row.Artist, &row.Album, &row.Duration, &row.ExplicitStatus,
		); err != nil {
			return nil, 0, err
		}
		out = append(out, row)
	}
	return out, total, rows.Err()
}

// GetExplicitTaggerTrackByID fetches a single track's metadata for manual explicit status updates.
func (r *TrackRepo) GetExplicitTaggerTrackByID(ctx context.Context, trackID string) (*ExplicitTaggerTrackRow, error) {
	var row ExplicitTaggerTrackRow
	err := r.db.QueryRowContext(ctx, `
		SELECT id, library_id, album_id, path, title, artist, album, duration, explicit_status
		FROM media_file
		WHERE id = ?`, trackID,
	).Scan(
		&row.ID, &row.LibraryID, &row.AlbumID, &row.Path,
		&row.Title, &row.Artist, &row.Album, &row.Duration, &row.ExplicitStatus,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &row, nil
}

// CountExplicitStats returns explicit/clean/untagged track counts for a library (or all libraries if libraryID <= 0).
func (r *TrackRepo) CountExplicitStats(ctx context.Context, libraryID int) (ExplicitLibraryStats, error) {
	q := `
		SELECT
			COUNT(*) AS total,
			COALESCE(SUM(CASE WHEN LOWER(explicit_status) = 'explicit' THEN 1 ELSE 0 END), 0) AS explicit_cnt,
			COALESCE(SUM(CASE WHEN LOWER(explicit_status) = 'clean' THEN 1 ELSE 0 END), 0) AS clean_cnt
		FROM media_file`
	var args []any
	if libraryID > 0 {
		q += ` WHERE library_id = ?`
		args = append(args, libraryID)
	}
	var st ExplicitLibraryStats
	if err := r.db.QueryRowContext(ctx, q, args...).Scan(&st.Total, &st.Explicit, &st.Clean); err != nil {
		return ExplicitLibraryStats{}, err
	}
	st.Untagged = st.Total - st.Explicit - st.Clean
	if st.Untagged < 0 {
		st.Untagged = 0
	}
	return st, nil
}

// UpdateTrackExplicitStatus updates media_file.explicit_status for one track.
func (r *TrackRepo) UpdateTrackExplicitStatus(ctx context.Context, trackID, explicitStatus string) error {
	_, err := r.db.ExecContext(ctx,
		`UPDATE media_file SET explicit_status = ? WHERE id = ?`,
		explicitStatus, trackID,
	)
	return err
}

// RecomputeAlbumExplicitStatus recalculates album.explicit_status from its tracks:
// any "explicit" track marks the album "explicit"; else any "clean" marks it "clean"; else "".
func (r *TrackRepo) RecomputeAlbumExplicitStatus(ctx context.Context, albumID string) error {
	if strings.TrimSpace(albumID) == "" {
		return nil
	}
	rows, err := r.db.QueryContext(ctx,
		`SELECT DISTINCT LOWER(explicit_status) FROM media_file WHERE album_id = ? AND explicit_status != ''`,
		albumID,
	)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()

	status := ""
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			return err
		}
		switch strings.TrimSpace(v) {
		case "explicit":
			status = "explicit"
		case "clean":
			if status != "explicit" {
				status = "clean"
			}
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	_, err = r.db.ExecContext(ctx, `UPDATE album SET explicit_status = ? WHERE id = ?`, status, albumID)
	return err
}

// GetTrackDurationByID returns a track's duration in seconds.
func (r *TrackRepo) GetTrackDurationByID(ctx context.Context, id string) (float64, error) {
	var d float64
	err := r.db.QueryRowContext(ctx, `SELECT duration FROM media_file WHERE id = ?`, id).Scan(&d)
	return d, err
}
