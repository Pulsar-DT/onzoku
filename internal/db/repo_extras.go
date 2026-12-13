package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

const (
	queryGetRadios   = `SELECT id, name, stream_url, homepage_url, cover_art, created_at, updated_at FROM internet_radio ORDER BY name`
	queryGetRadio    = `SELECT id, name, stream_url, homepage_url, cover_art, created_at, updated_at FROM internet_radio WHERE id = ?`
	queryCreateRadio = `INSERT INTO internet_radio (id, name, stream_url, homepage_url, cover_art, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?)`
	queryUpdateRadio = `UPDATE internet_radio SET name = ?, stream_url = ?, homepage_url = ?, cover_art = ?, updated_at = ? WHERE id = ?`
	queryDeleteRadio = `DELETE FROM internet_radio WHERE id = ?`

	queryGetChannels   = `SELECT id, url, title, description, cover_art, original_image_url, status, error_message, added_at, updated_at FROM podcast_channel ORDER BY title`
	queryGetChannel    = `SELECT id, url, title, description, cover_art, original_image_url, status, error_message, added_at, updated_at FROM podcast_channel WHERE id = ?`
	queryCreateChannel = `INSERT INTO podcast_channel (id, url, title, description, cover_art, original_image_url, status, error_message, added_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`
	queryUpdateChannel = `UPDATE podcast_channel SET title = ?, description = ?, cover_art = ?, original_image_url = ?, status = ?, error_message = ?, updated_at = ? WHERE id = ?`
	queryDeleteChannel = `DELETE FROM podcast_channel WHERE id = ?`

	queryGetEpisode            = `SELECT id, channel_id, media_file_id, stream_id, title, description, publish_date, status, duration, file_size, created_at, enclosure FROM podcast_episode WHERE id = ?`
	queryGetEpisodesByChan     = `SELECT id, channel_id, media_file_id, stream_id, title, description, publish_date, status, duration, file_size, created_at, enclosure FROM podcast_episode WHERE channel_id = ? ORDER BY publish_date DESC, id`
	queryGetNewestEpisodes     = `SELECT id, channel_id, media_file_id, stream_id, title, description, publish_date, status, duration, file_size, created_at, enclosure FROM podcast_episode ORDER BY publish_date DESC, id LIMIT ?`
	queryUpsertEpisode         = `INSERT INTO podcast_episode (id, channel_id, enclosure, media_file_id, stream_id, title, description, publish_date, status, duration, file_size, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT (id) DO UPDATE SET title = excluded.title, description = excluded.description, publish_date = excluded.publish_date, duration = excluded.duration, file_size = excluded.file_size, enclosure = excluded.enclosure`
	querySetEpisodeStatus      = `UPDATE podcast_episode SET status = ? WHERE id = ?`
	queryUpdateEpisodeDownload = `UPDATE podcast_episode SET status = ?, media_file_id = ?, stream_id = ?, file_size = ? WHERE id = ?`
	queryGetDownloadingEpisode = `SELECT id, channel_id, media_file_id, stream_id, title, description, publish_date, status, duration, file_size, created_at, enclosure FROM podcast_episode WHERE status = 'downloading' ORDER BY id LIMIT 1`
	queryDeleteEpisode         = `DELETE FROM podcast_episode WHERE id = ?`
)

type ExtrasRepo struct {
	db DBExecutor

	stmtGetRadios   *sql.Stmt
	stmtGetRadio    *sql.Stmt
	stmtUpdateRadio *sql.Stmt
	stmtDeleteRadio *sql.Stmt

	stmtGetChannels   *sql.Stmt
	stmtGetChannel    *sql.Stmt
	stmtUpdateChannel *sql.Stmt
	stmtDeleteChannel *sql.Stmt

	stmtGetEpisode        *sql.Stmt
	stmtGetEpisodesByChan *sql.Stmt
	stmtGetNewestEpisodes *sql.Stmt
	stmtDeleteEpisode     *sql.Stmt
}

func NewExtrasRepo(db DBExecutor) (*ExtrasRepo, error) {
	r := &ExtrasRepo{db: db}
	var err error

	stmts := []struct {
		ptr **sql.Stmt
		sql string
	}{
		{&r.stmtGetRadios, queryGetRadios},
		{&r.stmtGetRadio, queryGetRadio},
		{&r.stmtUpdateRadio, queryUpdateRadio},
		{&r.stmtDeleteRadio, queryDeleteRadio},
		{&r.stmtGetChannels, queryGetChannels},
		{&r.stmtGetChannel, queryGetChannel},
		{&r.stmtUpdateChannel, queryUpdateChannel},
		{&r.stmtDeleteChannel, queryDeleteChannel},
		{&r.stmtGetEpisode, queryGetEpisode},
		{&r.stmtGetEpisodesByChan, queryGetEpisodesByChan},
		{&r.stmtGetNewestEpisodes, queryGetNewestEpisodes},
		{&r.stmtDeleteEpisode, queryDeleteEpisode},
	}

	for _, s := range stmts {
		if *s.ptr, err = db.PrepareContext(context.Background(), s.sql); err != nil {
			return nil, fmt.Errorf("prepare extras statement (%s): %w", s.sql, err)
		}
	}

	return r, nil
}

func (r *ExtrasRepo) Copy(db DBExecutor) *ExtrasRepo {
	return &ExtrasRepo{
		db:            db,
		stmtGetRadios: r.stmtGetRadios, stmtGetRadio: r.stmtGetRadio, stmtUpdateRadio: r.stmtUpdateRadio,
		stmtDeleteRadio: r.stmtDeleteRadio, stmtGetChannels: r.stmtGetChannels, stmtGetChannel: r.stmtGetChannel,
		stmtUpdateChannel: r.stmtUpdateChannel, stmtDeleteChannel: r.stmtDeleteChannel, stmtGetEpisode: r.stmtGetEpisode,
		stmtGetEpisodesByChan: r.stmtGetEpisodesByChan, stmtGetNewestEpisodes: r.stmtGetNewestEpisodes, stmtDeleteEpisode: r.stmtDeleteEpisode,
	}
}

func (r *ExtrasRepo) GetAllRadios(ctx context.Context) ([]*RadioStationModel, error) {
	stmt := ResolveStmt(r.db, r.stmtGetRadios)
	rows, err := stmt.QueryContext(ctx)
	if err != nil {
		return nil, err
	}
	defer func(rows *sql.Rows) {
		_ = rows.Close()
	}(rows)
	var out []*RadioStationModel
	for rows.Next() {
		m := &RadioStationModel{}
		if err := rows.Scan(&m.ID, &m.Name, &m.StreamURL, &m.HomepageURL, &m.CoverArtPath, &m.CreatedAt, &m.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, nil
}

func (r *ExtrasRepo) CreateRadio(ctx context.Context, id, name, url, home, coverArt string) error {
	now := time.Now()
	_, err := r.db.ExecContext(ctx, queryCreateRadio, id, name, url, home, coverArt, now, now)
	return err
}

func (r *ExtrasRepo) GetRadio(ctx context.Context, id string) (*RadioStationModel, error) {
	stmt := ResolveStmt(r.db, r.stmtGetRadio)
	m := &RadioStationModel{}
	err := stmt.QueryRowContext(ctx, id).Scan(&m.ID, &m.Name, &m.StreamURL, &m.HomepageURL, &m.CoverArtPath, &m.CreatedAt, &m.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return m, err
}

func (r *ExtrasRepo) UpdateRadio(ctx context.Context, id, name, streamURL, homepageURL, coverArt string) error {
	stmt := ResolveStmt(r.db, r.stmtUpdateRadio)
	_, err := stmt.ExecContext(ctx, name, streamURL, homepageURL, coverArt, time.Now(), id)
	return err
}

func (r *ExtrasRepo) DeleteRadio(ctx context.Context, id string) error {
	stmt := ResolveStmt(r.db, r.stmtDeleteRadio)
	_, err := stmt.ExecContext(ctx, id)
	return err
}

func (r *ExtrasRepo) DeleteChannel(ctx context.Context, id string) error {
	stmt := ResolveStmt(r.db, r.stmtDeleteChannel)
	_, err := stmt.ExecContext(ctx, id)
	return err
}

func (r *ExtrasRepo) GetAllChannels(ctx context.Context) ([]*PodcastChannelModel, error) {
	stmt := ResolveStmt(r.db, r.stmtGetChannels)
	rows, err := stmt.QueryContext(ctx)
	if err != nil {
		return nil, err
	}
	defer func(rows *sql.Rows) {
		_ = rows.Close()
	}(rows)
	var out []*PodcastChannelModel
	for rows.Next() {
		m := &PodcastChannelModel{}
		if err := rows.Scan(&m.ID, &m.URL, &m.Title, &m.Description, &m.CoverArt, &m.OriginalImageURL, &m.Status, &m.ErrorMessage, &m.AddedAt, &m.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, nil
}

func (r *ExtrasRepo) GetChannel(ctx context.Context, id string) (*PodcastChannelModel, error) {
	stmt := ResolveStmt(r.db, r.stmtGetChannel)
	m := &PodcastChannelModel{}
	err := stmt.QueryRowContext(ctx, id).Scan(&m.ID, &m.URL, &m.Title, &m.Description, &m.CoverArt, &m.OriginalImageURL, &m.Status, &m.ErrorMessage, &m.AddedAt, &m.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return m, err
}

func (r *ExtrasRepo) CreateChannel(ctx context.Context, c *PodcastChannelModel) error {
	now := time.Now()
	_, err := r.db.ExecContext(ctx, queryCreateChannel, c.ID, c.URL, c.Title, c.Description, c.CoverArt, c.OriginalImageURL, c.Status, c.ErrorMessage, now, now)
	return err
}

func (r *ExtrasRepo) UpdateChannel(ctx context.Context, id, title, description, coverArt, originalImageURL, status, errorMessage string, updatedAt time.Time) error {
	stmt := ResolveStmt(r.db, r.stmtUpdateChannel)
	_, err := stmt.ExecContext(ctx, title, description, coverArt, originalImageURL, status, errorMessage, updatedAt, id)
	return err
}

func (r *ExtrasRepo) GetEpisode(ctx context.Context, id string) (*PodcastEpisodeModel, error) {
	stmt := ResolveStmt(r.db, r.stmtGetEpisode)
	m := &PodcastEpisodeModel{}
	err := stmt.QueryRowContext(ctx, id).Scan(&m.ID, &m.ChannelID, &m.MediaFileID, &m.StreamID, &m.Title, &m.Description, &m.PublishDate, &m.Status, &m.Duration, &m.FileSize, &m.CreatedAt, &m.Enclosure)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return m, err
}

func (r *ExtrasRepo) GetEpisodesByChannel(ctx context.Context, channelID string) ([]*PodcastEpisodeModel, error) {
	stmt := ResolveStmt(r.db, r.stmtGetEpisodesByChan)
	rows, err := stmt.QueryContext(ctx, channelID)
	if err != nil {
		return nil, err
	}
	defer func(rows *sql.Rows) {
		_ = rows.Close()
	}(rows)
	var out []*PodcastEpisodeModel
	for rows.Next() {
		m := &PodcastEpisodeModel{}
		if err := rows.Scan(&m.ID, &m.ChannelID, &m.MediaFileID, &m.StreamID, &m.Title, &m.Description, &m.PublishDate, &m.Status, &m.Duration, &m.FileSize, &m.CreatedAt, &m.Enclosure); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, nil
}

func (r *ExtrasRepo) GetNewestEpisodes(ctx context.Context, limit int) ([]*PodcastEpisodeModel, error) {
	stmt := ResolveStmt(r.db, r.stmtGetNewestEpisodes)
	rows, err := stmt.QueryContext(ctx, limit)
	if err != nil {
		return nil, err
	}
	defer func(rows *sql.Rows) {
		_ = rows.Close()
	}(rows)
	var out []*PodcastEpisodeModel
	for rows.Next() {
		m := &PodcastEpisodeModel{}
		if err := rows.Scan(&m.ID, &m.ChannelID, &m.MediaFileID, &m.StreamID, &m.Title, &m.Description, &m.PublishDate, &m.Status, &m.Duration, &m.FileSize, &m.CreatedAt, &m.Enclosure); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, nil
}

func (r *ExtrasRepo) UpsertEpisode(ctx context.Context, e *PodcastEpisodeModel) error {
	validStatus := false
	for _, s := range []string{"new", "downloading", "completed", "skipped", "error"} {
		if e.Status == s {
			validStatus = true
			break
		}
	}
	if !validStatus {
		e.Status = "error"
	}

	_, err := r.db.ExecContext(ctx, queryUpsertEpisode, e.ID, e.ChannelID, e.Enclosure, e.MediaFileID, e.StreamID, e.Title, e.Description, e.PublishDate, e.Status, e.Duration, e.FileSize, time.Now())
	return err
}

func (r *ExtrasRepo) SetEpisodeStatus(ctx context.Context, id, status string) error {
	_, err := r.db.ExecContext(ctx, querySetEpisodeStatus, status, id)
	return err
}

// UpdateEpisodeDownload records a finished download: status completed + media_file_id + stream_id + file size.
func (r *ExtrasRepo) UpdateEpisodeDownload(ctx context.Context, id, mediaFileID, streamID string, fileSize int64) error {
	_, err := r.db.ExecContext(ctx, queryUpdateEpisodeDownload, "completed", mediaFileID, streamID, fileSize, id)
	return err
}

// GetDownloadingEpisode returns one queued download, or nil.
func (r *ExtrasRepo) GetDownloadingEpisode(ctx context.Context) (*PodcastEpisodeModel, error) {
	m := &PodcastEpisodeModel{}
	err := r.db.QueryRowContext(ctx, queryGetDownloadingEpisode).Scan(&m.ID, &m.ChannelID, &m.MediaFileID, &m.StreamID, &m.Title, &m.Description, &m.PublishDate, &m.Status, &m.Duration, &m.FileSize, &m.CreatedAt, &m.Enclosure)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return m, nil
}

func (r *ExtrasRepo) DeleteEpisode(ctx context.Context, id string) error {
	stmt := ResolveStmt(r.db, r.stmtDeleteEpisode)
	_, err := stmt.ExecContext(ctx, id)
	return err
}
