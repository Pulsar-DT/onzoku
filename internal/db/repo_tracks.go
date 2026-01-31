package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/ctag07/Lyra/internal/types"
)

const (
	trackCols = `
		t.id, t.library_id, t.folder_id, t.path, t.embed_art_path, t.size, t.suffix, t.birth_time,
		t.duration, t.bit_rate, t.sample_rate, t.channels, t.bit_depth, t.bpm,
		t.rg_album_gain, t.rg_album_peak, t.rg_track_gain, t.rg_track_peak, t.rg_base_gain, t.rg_fallback_gain,
		t.title, t.album, t.artist, t.artist_id, t.album_artist, t.album_id, t.genre, t.year,
		t.genres_json, t.artists_json, t.album_artists_json, t.contributors_json, t.moods_json, t.isrc_json,
		t.track_number, t.disc_number, t.order_title, t.sort_title, t.sort_name, t.lyrics, t.comment,
		t.mbz_recording_id, t.mbz_track_id, t.explicit_status,
		t.display_artist, t.display_album_artist, t.display_composer,
		t.created_at, t.updated_at, t.played_at`

	queryGetTrackBase = `
		SELECT ` + trackCols + `, IFNULL(s.rating, 0), s.starred_at
		FROM media_file t
		LEFT JOIN track_stats s ON s.media_file_id = t.id AND s.user_id = ?`
	queryGetGenreStats = `
		SELECT genre, COUNT(*) as song_count, COUNT(DISTINCT album_id) as album_count
		FROM media_file
		WHERE library_id IN (SELECT library_id FROM user_library_access WHERE user_id = ?)
		  AND genre != ''
		GROUP BY genre
		ORDER BY genre`

	queryGetTrackByID      = queryGetTrackBase + ` WHERE t.id = ?`
	queryGetTracksByAlbum  = queryGetTrackBase + ` WHERE t.album_id = ? ORDER BY t.disc_number ASC, t.track_number ASC`
	queryGetTracksByFolder = queryGetTrackBase + ` WHERE t.folder_id = ? ORDER BY t.path ASC`

	queryCreateTrack = `
		INSERT INTO media_file (
			id, library_id, folder_id, path, embed_art_path, size, suffix, birth_time,
			duration, bit_rate, sample_rate, channels, bit_depth, bpm,
			rg_album_gain, rg_album_peak, rg_track_gain, rg_track_peak, rg_base_gain, rg_fallback_gain,
			title, album, artist, artist_id, album_artist, album_id, genre, year,
			genres_json, artists_json, album_artists_json, contributors_json, moods_json, isrc_json,
			track_number, disc_number, order_title, sort_title, sort_name, lyrics, comment,
			mbz_recording_id, mbz_track_id, explicit_status,
			display_artist, display_album_artist, display_composer,
			created_at, updated_at, played_at
		) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`

	queryDeleteTrack = `DELETE FROM media_file WHERE id = ?`
)

type TrackRepo struct {
	db DBExecutor

	stmtGetGenreStats     *sql.Stmt
	stmtGetTrackByID      *sql.Stmt
	stmtGetTracksByAlbum  *sql.Stmt
	stmtGetTracksByFolder *sql.Stmt
	stmtCreateTrack       *sql.Stmt
	stmtDeleteTrack       *sql.Stmt
}

func NewTrackRepo(db DBExecutor) (*TrackRepo, error) {
	r := &TrackRepo{db: db}
	var err error

	if r.stmtGetGenreStats, err = db.PrepareContext(context.Background(), queryGetGenreStats); err != nil {
		return nil, fmt.Errorf("prepare get genre stats: %w", err)
	}
	if r.stmtGetTrackByID, err = db.PrepareContext(context.Background(), queryGetTrackByID); err != nil {
		return nil, fmt.Errorf("prepare get track by id: %w", err)
	}
	if r.stmtGetTracksByAlbum, err = db.PrepareContext(context.Background(), queryGetTracksByAlbum); err != nil {
		return nil, fmt.Errorf("prepare get tracks by album: %w", err)
	}
	if r.stmtGetTracksByFolder, err = db.PrepareContext(context.Background(), queryGetTracksByFolder); err != nil {
		return nil, fmt.Errorf("prepare get tracks by folder: %w", err)
	}
	if r.stmtCreateTrack, err = db.PrepareContext(context.Background(), queryCreateTrack); err != nil {
		return nil, fmt.Errorf("prepare create track: %w", err)
	}
	if r.stmtDeleteTrack, err = db.PrepareContext(context.Background(), queryDeleteTrack); err != nil {
		return nil, fmt.Errorf("prepare delete track: %w", err)
	}

	return r, nil
}

func (r *TrackRepo) Copy(db DBExecutor) *TrackRepo {
	return &TrackRepo{
		db:                    db,
		stmtGetGenreStats:     r.stmtGetGenreStats,
		stmtGetTrackByID:      r.stmtGetTrackByID,
		stmtGetTracksByAlbum:  r.stmtGetTracksByAlbum,
		stmtGetTracksByFolder: r.stmtGetTracksByFolder,
		stmtCreateTrack:       r.stmtCreateTrack,
		stmtDeleteTrack:       r.stmtDeleteTrack,
	}
}

func (r *TrackRepo) GetTracksByFolder(ctx context.Context, userID, folderID string) ([]*TrackModel, error) {
	stmt := ResolveStmt(r.db, r.stmtGetTracksByFolder)
	rows, err := stmt.QueryContext(ctx, userID, folderID)
	if err != nil {
		return nil, fmt.Errorf("query tracks by folder: %w", err)
	}
	defer func(rows *sql.Rows) {
		_ = rows.Close()
	}(rows)

	var tracks []*TrackModel
	for rows.Next() {
		var t *TrackModel
		t, err = r.scanTrack(rows)
		if err != nil {
			return nil, err
		}
		tracks = append(tracks, t)
	}
	return tracks, nil
}

func (r *TrackRepo) GetGenreStats(ctx context.Context, userID string) ([]types.Genre, error) {
	stmt := ResolveStmt(r.db, r.stmtGetGenreStats)
	rows, err := stmt.QueryContext(ctx, userID)
	if err != nil {
		return nil, err
	}
	defer func(rows *sql.Rows) {
		_ = rows.Close()
	}(rows)

	var stats []types.Genre
	for rows.Next() {
		var g types.Genre
		if err = rows.Scan(&g.Value, &g.SongCount, &g.AlbumCount); err != nil {
			return nil, err
		}
		stats = append(stats, g)
	}
	return stats, nil
}

func (r *TrackRepo) scanTrack(row Scannable) (*TrackModel, error) {
	t := &TrackModel{}
	err := row.Scan(
		&t.ID, &t.LibraryID, &t.FolderID, &t.Path, &t.EmbedArtPath, &t.Size, &t.Suffix, &t.BirthTime,
		&t.Duration, &t.BitRate, &t.SampleRate, &t.Channels, &t.BitDepth, &t.BPM,
		&t.RGAlbumGain, &t.RGAlbumPeak, &t.RGTrackGain, &t.RGTrackPeak, &t.RGBaseGain, &t.RGFallbackGain,
		&t.Title, &t.Album, &t.Artist, &t.ArtistID, &t.AlbumArtist, &t.AlbumID, &t.Genre, &t.Year,
		&t.GenresJSON, &t.ArtistsJSON, &t.AlbumArtistsJSON, &t.ContributorsJSON, &t.MoodsJSON, &t.ISRCJSON,
		&t.TrackNumber, &t.DiscNumber, &t.OrderTitle, &t.SortTitle, &t.SortName, &t.Lyrics, &t.Comment,
		&t.MusicBrainzRecordingID, &t.MusicBrainzTrackID, &t.ExplicitStatus,
		&t.DisplayArtist, &t.DisplayAlbumArtist, &t.DisplayComposer,
		&t.CreatedAt, &t.UpdatedAt, &t.PlayedAt,
		&t.UserRating, &t.StarredAt,
	)
	return t, err
}

func (r *TrackRepo) GetTrack(ctx context.Context, userID, id string) (*TrackModel, error) {
	stmt := ResolveStmt(r.db, r.stmtGetTrackByID)
	t, err := r.scanTrack(stmt.QueryRowContext(ctx, userID, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return t, err
}

func (r *TrackRepo) GetTracksByAlbum(ctx context.Context, userID, albumID string) ([]*TrackModel, error) {
	stmt := ResolveStmt(r.db, r.stmtGetTracksByAlbum)
	rows, err := stmt.QueryContext(ctx, userID, albumID)
	if err != nil {
		return nil, err
	}
	defer func(rows *sql.Rows) {
		_ = rows.Close()
	}(rows)

	var tracks []*TrackModel
	for rows.Next() {
		t, err := r.scanTrack(rows)
		if err != nil {
			return nil, err
		}
		tracks = append(tracks, t)
	}
	return tracks, nil
}

func (r *TrackRepo) GetRandomSongs(ctx context.Context, userID string, size int, genre string, fromYear, toYear int, libraryID int) ([]*TrackModel, error) {
	query := queryGetTrackBase
	var whereClauses []string
	var args []any
	args = append(args, userID)

	if genre != "" {
		whereClauses = append(whereClauses, "t.genre = ?")
		args = append(args, genre)
	}
	if fromYear > 0 {
		whereClauses = append(whereClauses, "t.year >= ?")
		args = append(args, fromYear)
	}
	if toYear > 0 {
		whereClauses = append(whereClauses, "t.year <= ?")
		args = append(args, toYear)
	}
	if libraryID > 0 {
		whereClauses = append(whereClauses, "t.library_id = ?")
		args = append(args, libraryID)
	}

	if len(whereClauses) > 0 {
		query += " WHERE " + strings.Join(whereClauses, " AND ")
	}

	query += " ORDER BY RANDOM() LIMIT ?"
	args = append(args, size)

	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func(rows *sql.Rows) {
		_ = rows.Close()
	}(rows)

	var tracks []*TrackModel
	for rows.Next() {
		t, err := r.scanTrack(rows)
		if err != nil {
			return nil, err
		}
		tracks = append(tracks, t)
	}
	return tracks, nil
}

func (r *TrackRepo) GetSongsByGenre(ctx context.Context, userID string, genre string, count, offset int) ([]*TrackModel, error) {
	query := queryGetTrackBase + ` WHERE t.genre = ? ORDER BY t.sort_title ASC LIMIT ? OFFSET ?`

	rows, err := r.db.QueryContext(ctx, query, userID, genre, count, offset)
	if err != nil {
		return nil, err
	}
	defer func(rows *sql.Rows) {
		_ = rows.Close()
	}(rows)

	var tracks []*TrackModel
	for rows.Next() {
		t, err := r.scanTrack(rows)
		if err != nil {
			return nil, err
		}
		tracks = append(tracks, t)
	}
	return tracks, nil
}

func (r *TrackRepo) CreateTrack(ctx context.Context, t *TrackModel) error {
	stmt := ResolveStmt(r.db, r.stmtCreateTrack)
	now := time.Now()
	if !t.CreatedAt.Valid {
		t.CreatedAt = sql.NullTime{Time: now, Valid: true}
	}
	t.UpdatedAt = sql.NullTime{Time: now, Valid: true}

	_, err := stmt.ExecContext(ctx,
		t.ID, t.LibraryID, t.FolderID, t.Path, t.Size, t.Suffix, t.BirthTime,
		t.Duration, t.BitRate, t.SampleRate, t.Channels, t.BitDepth, t.BPM,
		t.RGAlbumGain, t.RGAlbumPeak, t.RGTrackGain, t.RGTrackPeak, t.RGBaseGain, t.RGFallbackGain,
		t.Title, t.Album, t.Artist, t.ArtistID, t.AlbumArtist, t.AlbumID, t.Genre, t.Year,
		t.GenresJSON, t.ArtistsJSON, t.AlbumArtistsJSON, t.ContributorsJSON, t.MoodsJSON, t.ISRCJSON,
		t.TrackNumber, t.DiscNumber, t.OrderTitle, t.SortTitle, t.SortName, t.Lyrics, t.Comment,
		t.MusicBrainzRecordingID, t.MusicBrainzTrackID, t.ExplicitStatus,
		t.DisplayArtist, t.DisplayAlbumArtist, t.DisplayComposer,
		t.CreatedAt, t.UpdatedAt, t.PlayedAt,
	)
	return err
}

func (r *TrackRepo) IsTrackID(ctx context.Context, id string) (bool, error) {
	var dummy int
	err := r.db.QueryRowContext(ctx, "SELECT 1 FROM media_file WHERE id = ?", id).Scan(&dummy)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}
