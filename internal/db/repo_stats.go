package db

import (
	"context"
	"database/sql"
	"fmt"
	"math"
)

// ListeningStats is the aggregated listening recap for a user over a time range.
type ListeningStats struct {
	Range            string            `json:"range"`
	TotalPlays       int64             `json:"totalPlays"`
	TotalDurationSec int64             `json:"totalDurationSec"`
	UniqueTracks     int64             `json:"uniqueTracks"`
	UniqueArtists    int64             `json:"uniqueArtists"`
	UniqueAlbums     int64             `json:"uniqueAlbums"`
	TopArtists       []TopArtistStat   `json:"topArtists"`
	TopAlbums        []TopAlbumStat    `json:"topAlbums"`
	TopTracks        []TopTrackStat    `json:"topTracks"`
	TopGenres        []TopGenreStat    `json:"topGenres"`
}

// TopArtistStat represents an artist entry in the listening stats recap.
type TopArtistStat struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	PlayCount   int64  `json:"playCount"`
	DurationSec int64  `json:"durationSec"`
	CoverArt    string `json:"coverArt,omitempty"`
}

// TopAlbumStat represents an album entry in the listening stats recap.
type TopAlbumStat struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Artist      string `json:"artist"`
	PlayCount   int64  `json:"playCount"`
	DurationSec int64  `json:"durationSec"`
	CoverArt    string `json:"coverArt,omitempty"`
}

// TopTrackStat represents a track entry in the listening stats recap.
type TopTrackStat struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	Artist      string `json:"artist"`
	Album       string `json:"album"`
	PlayCount   int64  `json:"playCount"`
	DurationSec int64  `json:"durationSec"`
	CoverArt    string `json:"coverArt,omitempty"`
}

// TopGenreStat represents a genre entry in the listening stats recap.
type TopGenreStat struct {
	Genre     string `json:"genre"`
	PlayCount int64  `json:"playCount"`
}

// StatsRepo queries aggregated listening statistics from scrobbles and library metadata.
type StatsRepo struct {
	db DBExecutor
}

// NewStatsRepo creates a StatsRepo backed by db.
func NewStatsRepo(db DBExecutor) (*StatsRepo, error) {
	return &StatsRepo{db: db}, nil
}

// Copy returns a transaction-scoped copy of StatsRepo.
func (r *StatsRepo) Copy(db DBExecutor) *StatsRepo {
	return &StatsRepo{db: db}
}

const (
	queryStatsSummary = `
		SELECT
			COUNT(*) AS total_plays,
			COALESCE(SUM(t.duration), 0) AS total_duration_sec,
			COUNT(DISTINCT t.id) AS unique_tracks,
			COUNT(DISTINCT CASE WHEN t.artist_id IS NOT NULL AND t.artist_id != '' THEN t.artist_id END) AS unique_artists,
			COUNT(DISTINCT CASE WHEN t.album_id IS NOT NULL AND t.album_id != '' THEN t.album_id END) AS unique_albums
		FROM scrobbles sc
		JOIN media_file t ON t.id = sc.media_file_id
		WHERE sc.user_id = ?
		  AND sc.submission_time >= ?
		  AND t.library_id` + userLibAccess

	queryStatsTopArtists = `
		SELECT
			t.artist_id,
			COALESCE(NULLIF(a.name, ''), t.artist) AS artist_name,
			COUNT(*) AS play_count,
			COALESCE(SUM(t.duration), 0) AS duration_sec
		FROM scrobbles sc
		JOIN media_file t ON t.id = sc.media_file_id
		LEFT JOIN artist a ON a.id = t.artist_id
		WHERE sc.user_id = ?
		  AND sc.submission_time >= ?
		  AND t.library_id` + userLibAccess + `
		  AND t.artist_id IS NOT NULL
		  AND t.artist_id != ''
		GROUP BY t.artist_id, COALESCE(NULLIF(a.name, ''), t.artist)
		ORDER BY play_count DESC, duration_sec DESC, artist_name ASC
		LIMIT ?`

	queryStatsTopAlbums = `
		SELECT
			t.album_id,
			COALESCE(NULLIF(al.name, ''), t.album) AS album_name,
			COALESCE(NULLIF(al.album_artist, ''), t.artist) AS artist_name,
			COUNT(*) AS play_count,
			COALESCE(SUM(t.duration), 0) AS duration_sec
		FROM scrobbles sc
		JOIN media_file t ON t.id = sc.media_file_id
		LEFT JOIN album al ON al.id = t.album_id
		WHERE sc.user_id = ?
		  AND sc.submission_time >= ?
		  AND t.library_id` + userLibAccess + `
		  AND t.album_id IS NOT NULL
		  AND t.album_id != ''
		GROUP BY t.album_id, COALESCE(NULLIF(al.name, ''), t.album), COALESCE(NULLIF(al.album_artist, ''), t.artist)
		ORDER BY play_count DESC, duration_sec DESC, album_name ASC
		LIMIT ?`

	queryStatsTopTracks = `
		SELECT
			t.id,
			t.title,
			t.artist,
			t.album,
			COUNT(*) AS play_count,
			COALESCE(SUM(t.duration), 0) AS duration_sec
		FROM scrobbles sc
		JOIN media_file t ON t.id = sc.media_file_id
		WHERE sc.user_id = ?
		  AND sc.submission_time >= ?
		  AND t.library_id` + userLibAccess + `
		GROUP BY t.id, t.title, t.artist, t.album
		ORDER BY play_count DESC, duration_sec DESC, t.title ASC
		LIMIT ?`

	queryStatsTopGenres = `
		SELECT
			t.genre,
			COUNT(*) AS play_count
		FROM scrobbles sc
		JOIN media_file t ON t.id = sc.media_file_id
		WHERE sc.user_id = ?
		  AND sc.submission_time >= ?
		  AND t.library_id` + userLibAccess + `
		  AND t.genre != ''
		GROUP BY t.genre
		ORDER BY play_count DESC, t.genre ASC
		LIMIT ?`
)

// GetListeningStats returns listening stats for userID since sinceMS (Unix ms; 0 = all time),
// capping each top-N list at limit.
func (r *StatsRepo) GetListeningStats(ctx context.Context, userID, rangeLabel string, sinceMS int64, limit int) (*ListeningStats, error) {
	if limit <= 0 {
		limit = 10
	}
	out := &ListeningStats{
		Range:      rangeLabel,
		TopArtists: []TopArtistStat{},
		TopAlbums:  []TopAlbumStat{},
		TopTracks:  []TopTrackStat{},
		TopGenres:  []TopGenreStat{},
	}

	var totalDur float64
	if err := r.db.QueryRowContext(ctx, queryStatsSummary, userID, sinceMS, userID).Scan(
		&out.TotalPlays,
		&totalDur,
		&out.UniqueTracks,
		&out.UniqueArtists,
		&out.UniqueAlbums,
	); err != nil {
		return nil, fmt.Errorf("stats summary: %w", err)
	}
	out.TotalDurationSec = int64(math.Round(totalDur))

	// Top artists
	rows, err := r.db.QueryContext(ctx, queryStatsTopArtists, userID, sinceMS, userID, limit)
	if err != nil {
		return nil, fmt.Errorf("stats top artists: %w", err)
	}
	defer func(rows *sql.Rows) { _ = rows.Close() }(rows)
	for rows.Next() {
		var a TopArtistStat
		var dur float64
		if err := rows.Scan(&a.ID, &a.Name, &a.PlayCount, &dur); err != nil {
			return nil, fmt.Errorf("scan top artist: %w", err)
		}
		a.DurationSec = int64(math.Round(dur))
		if a.ID != "" {
			a.CoverArt = "ar-" + a.ID
		}
		out.TopArtists = append(out.TopArtists, a)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	// Top albums
	albumRows, err := r.db.QueryContext(ctx, queryStatsTopAlbums, userID, sinceMS, userID, limit)
	if err != nil {
		return nil, fmt.Errorf("stats top albums: %w", err)
	}
	defer func(rows *sql.Rows) { _ = rows.Close() }(albumRows)
	for albumRows.Next() {
		var al TopAlbumStat
		var dur float64
		if err := albumRows.Scan(&al.ID, &al.Name, &al.Artist, &al.PlayCount, &dur); err != nil {
			return nil, fmt.Errorf("scan top album: %w", err)
		}
		al.DurationSec = int64(math.Round(dur))
		if al.ID != "" {
			al.CoverArt = "al-" + al.ID
		}
		out.TopAlbums = append(out.TopAlbums, al)
	}
	if err := albumRows.Err(); err != nil {
		return nil, err
	}

	// Top tracks
	trackRows, err := r.db.QueryContext(ctx, queryStatsTopTracks, userID, sinceMS, userID, limit)
	if err != nil {
		return nil, fmt.Errorf("stats top tracks: %w", err)
	}
	defer func(rows *sql.Rows) { _ = rows.Close() }(trackRows)
	for trackRows.Next() {
		var tr TopTrackStat
		var dur float64
		if err := trackRows.Scan(&tr.ID, &tr.Title, &tr.Artist, &tr.Album, &tr.PlayCount, &dur); err != nil {
			return nil, fmt.Errorf("scan top track: %w", err)
		}
		tr.DurationSec = int64(math.Round(dur))
		if tr.ID != "" {
			tr.CoverArt = "mf-" + tr.ID
		}
		out.TopTracks = append(out.TopTracks, tr)
	}
	if err := trackRows.Err(); err != nil {
		return nil, err
	}

	// Top genres
	genreRows, err := r.db.QueryContext(ctx, queryStatsTopGenres, userID, sinceMS, userID, limit)
	if err != nil {
		return nil, fmt.Errorf("stats top genres: %w", err)
	}
	defer func(rows *sql.Rows) { _ = rows.Close() }(genreRows)
	for genreRows.Next() {
		var g TopGenreStat
		if err := genreRows.Scan(&g.Genre, &g.PlayCount); err != nil {
			return nil, fmt.Errorf("scan top genre: %w", err)
		}
		out.TopGenres = append(out.TopGenres, g)
	}
	if err := genreRows.Err(); err != nil {
		return nil, err
	}

	return out, nil
}

const queryLibraryCounts = `SELECT
	(SELECT COUNT(*) FROM media_file),
	(SELECT COUNT(*) FROM album),
	(SELECT COUNT(*) FROM artist)`

// GetLibraryCounts returns total indexed track, album, and artist counts.
func (r *StatsRepo) GetLibraryCounts(ctx context.Context) (tracks, albums, artists int64, err error) {
	if err = r.db.QueryRowContext(ctx, queryLibraryCounts).Scan(&tracks, &albums, &artists); err != nil {
		return 0, 0, 0, fmt.Errorf("library counts: %w", err)
	}
	return tracks, albums, artists, nil
}
