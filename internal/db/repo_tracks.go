package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

const (
	// Track Queries
	trackCols = `
		id, library_id, folder_id, path, size, suffix, birth_time,
		duration, bit_rate, sample_rate, channels, bit_depth, bpm,
		rg_album_gain, rg_album_peak, rg_track_gain, rg_track_peak, rg_base_gain, rg_fallback_gain,
		title, album, artist, artist_id, album_artist, album_id, genre, year,
		genres_json, artists_json, album_artists_json, contributors_json, moods_json, isrc_json,
		track_number, disc_number, order_title, sort_title, sort_name, lyrics, comment,
		mbz_recording_id, mbz_track_id, explicit_status,
		display_artist, display_album_artist, display_composer,
		created_at, updated_at, played_at
	`

	queryGetTrack  = "SELECT " + trackCols + " FROM media_file WHERE id = ?"
	queryGetTracks = "SELECT " + trackCols + " FROM media_file"

	queryCreateTrack = `
		INSERT INTO media_file (
			id, library_id, folder_id, path, size, suffix, birth_time,
			duration, bit_rate, sample_rate, channels, bit_depth, bpm,
			rg_album_gain, rg_album_peak, rg_track_gain, rg_track_peak, rg_base_gain, rg_fallback_gain,
			title, album, artist, artist_id, album_artist, album_id, genre, year,
			genres_json, artists_json, album_artists_json, contributors_json, moods_json, isrc_json,
			track_number, disc_number, order_title, sort_title, sort_name, lyrics, comment,
			mbz_recording_id, mbz_track_id, explicit_status,
			display_artist, display_album_artist, display_composer,
			created_at, updated_at, played_at
		) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
	`

	queryUpdateTrack = `
		UPDATE media_file SET
			library_id=?, folder_id=?, path=?, size=?, suffix=?, birth_time=?,
			duration=?, bit_rate=?, sample_rate=?, channels=?, bit_depth=?, bpm=?,
			rg_album_gain=?, rg_album_peak=?, rg_track_gain=?, rg_track_peak=?, rg_base_gain=?, rg_fallback_gain=?,
			title=?, album=?, artist=?, artist_id=?, album_artist=?, album_id=?, genre=?, year=?,
			genres_json=?, artists_json=?, album_artists_json=?, contributors_json=?, moods_json=?, isrc_json=?,
			track_number=?, disc_number=?, order_title=?, sort_title=?, sort_name=?, lyrics=?, comment=?,
			mbz_recording_id=?, mbz_track_id=?, explicit_status=?,
			display_artist=?, display_album_artist=?, display_composer=?,
			updated_at=?, played_at=?
		WHERE id = ?
	`
	queryDeleteTrack = `DELETE FROM media_file WHERE id = ?`

	// TrackArtists Queries
	queryAddTrackArtist    = `INSERT OR IGNORE INTO media_file_artists (media_file_id, artist_id, role) VALUES (?, ?, ?)`
	queryRemoveTrackArtist = `DELETE FROM media_file_artists WHERE media_file_id = ? AND artist_id = ? AND role = ?`
	queryGetTrackArtists   = `SELECT artist_id, role FROM media_file_artists WHERE media_file_id = ?`
)

type TrackRepo struct {
	db DBExecutor

	stmtGetTrack    *sql.Stmt
	stmtGetTracks   *sql.Stmt
	stmtCreateTrack *sql.Stmt
	stmtUpdateTrack *sql.Stmt
	stmtDeleteTrack *sql.Stmt

	stmtAddTrackArtist    *sql.Stmt
	stmtRemoveTrackArtist *sql.Stmt
	stmtGetTrackArtists   *sql.Stmt
}

func NewTrackRepo(db DBExecutor) (*TrackRepo, error) {
	r := &TrackRepo{db: db}
	var err error

	if r.stmtGetTrack, err = db.PrepareContext(context.Background(), queryGetTrack); err != nil {
		return nil, fmt.Errorf("prepare get track: %w", err)
	}
	if r.stmtGetTracks, err = db.PrepareContext(context.Background(), queryGetTracks); err != nil {
		return nil, fmt.Errorf("prepare get tracks: %w", err)
	}
	if r.stmtCreateTrack, err = db.PrepareContext(context.Background(), queryCreateTrack); err != nil {
		return nil, fmt.Errorf("prepare create track: %w", err)
	}
	if r.stmtUpdateTrack, err = db.PrepareContext(context.Background(), queryUpdateTrack); err != nil {
		return nil, fmt.Errorf("prepare update track: %w", err)
	}
	if r.stmtDeleteTrack, err = db.PrepareContext(context.Background(), queryDeleteTrack); err != nil {
		return nil, fmt.Errorf("prepare delete track: %w", err)
	}

	if r.stmtAddTrackArtist, err = db.PrepareContext(context.Background(), queryAddTrackArtist); err != nil {
		return nil, fmt.Errorf("prepare add track artist: %w", err)
	}
	if r.stmtRemoveTrackArtist, err = db.PrepareContext(context.Background(), queryRemoveTrackArtist); err != nil {
		return nil, fmt.Errorf("prepare remove track artist: %w", err)
	}
	if r.stmtGetTrackArtists, err = db.PrepareContext(context.Background(), queryGetTrackArtists); err != nil {
		return nil, fmt.Errorf("prepare get track artists: %w", err)
	}

	return r, nil
}

func (r *TrackRepo) Copy(db DBExecutor) *TrackRepo {
	return &TrackRepo{
		db:                    db,
		stmtGetTrack:          r.stmtGetTrack,
		stmtGetTracks:         r.stmtGetTracks,
		stmtCreateTrack:       r.stmtCreateTrack,
		stmtUpdateTrack:       r.stmtUpdateTrack,
		stmtDeleteTrack:       r.stmtDeleteTrack,
		stmtAddTrackArtist:    r.stmtAddTrackArtist,
		stmtRemoveTrackArtist: r.stmtRemoveTrackArtist,
		stmtGetTrackArtists:   r.stmtGetTrackArtists,
	}
}

func (r *TrackRepo) scanTrack(row Scannable) (*TrackModel, error) {
	t := &TrackModel{}
	err := row.Scan(
		&t.ID, &t.LibraryID, &t.FolderID, &t.Path, &t.Size, &t.Suffix, &t.BirthTime,
		&t.Duration, &t.BitRate, &t.SampleRate, &t.Channels, &t.BitDepth, &t.BPM,
		&t.RGAlbumGain, &t.RGAlbumPeak, &t.RGTrackGain, &t.RGTrackPeak, &t.RGBaseGain, &t.RGFallbackGain,
		&t.Title, &t.Album, &t.Artist, &t.ArtistID, &t.AlbumArtist, &t.AlbumID, &t.Genre, &t.Year,
		&t.GenresJSON, &t.ArtistsJSON, &t.AlbumArtistsJSON, &t.ContributorsJSON, &t.MoodsJSON, &t.ISRCJSON,
		&t.TrackNumber, &t.DiscNumber, &t.OrderTitle, &t.SortTitle, &t.SortName, &t.Lyrics, &t.Comment,
		&t.MusicBrainzRecordingID, &t.MusicBrainzTrackID, &t.ExplicitStatus,
		&t.DisplayArtist, &t.DisplayAlbumArtist, &t.DisplayComposer,
		&t.CreatedAt, &t.UpdatedAt, &t.PlayedAt,
	)
	return t, err
}

func (r *TrackRepo) GetTrack(ctx context.Context, id string) (*TrackModel, error) {
	stmt := ResolveStmt(r.db, r.stmtGetTrack)
	t, err := r.scanTrack(stmt.QueryRowContext(ctx, id))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	return t, nil
}

func (r *TrackRepo) GetAllTracks(ctx context.Context) ([]*TrackModel, error) {
	stmt := ResolveStmt(r.db, r.stmtGetTracks)
	rows, err := stmt.QueryContext(ctx)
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

func (r *TrackRepo) CreateTrack(ctx context.Context, track *TrackModel) error {
	stmt := ResolveStmt(r.db, r.stmtCreateTrack)
	now := time.Now()
	if !track.CreatedAt.Valid {
		track.CreatedAt = sql.NullTime{Time: now, Valid: true}
	}
	if !track.UpdatedAt.Valid {
		track.UpdatedAt = sql.NullTime{Time: now, Valid: true}
	}
	_, err := stmt.ExecContext(ctx,
		track.ID, track.LibraryID, track.FolderID, track.Path, track.Size, track.Suffix, track.BirthTime,
		track.Duration, track.BitRate, track.SampleRate, track.Channels, track.BitDepth, track.BPM,
		track.RGAlbumGain, track.RGAlbumPeak, track.RGTrackGain, track.RGTrackPeak, track.RGBaseGain, track.RGFallbackGain,
		track.Title, track.Album, track.Artist, track.ArtistID, track.AlbumArtist, track.AlbumID, track.Genre, track.Year,
		track.GenresJSON, track.ArtistsJSON, track.AlbumArtistsJSON, track.ContributorsJSON, track.MoodsJSON, track.ISRCJSON,
		track.TrackNumber, track.DiscNumber, track.OrderTitle, track.SortTitle, track.SortName, track.Lyrics, track.Comment,
		track.MusicBrainzRecordingID, track.MusicBrainzTrackID, track.ExplicitStatus,
		track.DisplayArtist, track.DisplayAlbumArtist, track.DisplayComposer,
		track.CreatedAt, track.UpdatedAt, track.PlayedAt,
	)
	return err
}

func (r *TrackRepo) UpdateTrack(ctx context.Context, track *TrackModel) error {
	stmt := ResolveStmt(r.db, r.stmtUpdateTrack)
	track.UpdatedAt = sql.NullTime{Time: time.Now(), Valid: true}
	_, err := stmt.ExecContext(ctx,
		track.LibraryID, track.FolderID, track.Path, track.Size, track.Suffix, track.BirthTime,
		track.Duration, track.BitRate, track.SampleRate, track.Channels, track.BitDepth, track.BPM,
		track.RGAlbumGain, track.RGAlbumPeak, track.RGTrackGain, track.RGTrackPeak, track.RGBaseGain, track.RGFallbackGain,
		track.Title, track.Album, track.Artist, track.ArtistID, track.AlbumArtist, track.AlbumID, track.Genre, track.Year,
		track.GenresJSON, track.ArtistsJSON, track.AlbumArtistsJSON, track.ContributorsJSON, track.MoodsJSON, track.ISRCJSON,
		track.TrackNumber, track.DiscNumber, track.OrderTitle, track.SortTitle, track.SortName, track.Lyrics, track.Comment,
		track.MusicBrainzRecordingID, track.MusicBrainzTrackID, track.ExplicitStatus,
		track.DisplayArtist, track.DisplayAlbumArtist, track.DisplayComposer,
		track.UpdatedAt, track.PlayedAt,
		track.ID,
	)
	return err
}

func (r *TrackRepo) DeleteTrack(ctx context.Context, id string) error {
	stmt := ResolveStmt(r.db, r.stmtDeleteTrack)
	_, err := stmt.ExecContext(ctx, id)
	return err
}

func (r *TrackRepo) AddTrackArtist(ctx context.Context, trackID, artistID, role string) error {
	stmt := ResolveStmt(r.db, r.stmtAddTrackArtist)
	_, err := stmt.ExecContext(ctx, trackID, artistID, role)
	return err
}

func (r *TrackRepo) RemoveTrackArtist(ctx context.Context, trackID, artistID, role string) error {
	stmt := ResolveStmt(r.db, r.stmtRemoveTrackArtist)
	_, err := stmt.ExecContext(ctx, trackID, artistID, role)
	return err
}

type TrackArtistLink struct {
	ArtistID string
	Role     string
}

func (r *TrackRepo) GetTrackArtists(ctx context.Context, trackID string) ([]TrackArtistLink, error) {
	stmt := ResolveStmt(r.db, r.stmtGetTrackArtists)
	rows, err := stmt.QueryContext(ctx, trackID)
	if err != nil {
		return nil, err
	}
	defer func(rows *sql.Rows) {
		_ = rows.Close()
	}(rows)

	var links []TrackArtistLink
	for rows.Next() {
		var l TrackArtistLink
		if err := rows.Scan(&l.ArtistID, &l.Role); err != nil {
			return nil, err
		}
		links = append(links, l)
	}
	return links, nil
}

func (r *TrackRepo) IsTrackID(ctx context.Context, id string) (bool, error) {
	stmt := ResolveStmt(r.db, r.stmtGetTrack)
	var dummyID string
	err := stmt.QueryRowContext(ctx, id).Scan(&dummyID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}
