package db

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

const (
	// Radio Queries
	queryGetRadios   = `SELECT id, name, stream_url, homepage_url, created_at, updated_at FROM internet_radio`
	queryGetRadio    = `SELECT id, name, stream_url, homepage_url, created_at, updated_at FROM internet_radio WHERE id = ?`
	queryCreateRadio = `INSERT INTO internet_radio (id, name, stream_url, homepage_url, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?)`
	queryUpdateRadio = `UPDATE internet_radio SET name = ?, stream_url = ?, homepage_url = ?, updated_at = ? WHERE id = ?`
	queryDeleteRadio = `DELETE FROM internet_radio WHERE id = ?`

	// Podcast Channel Queries
	queryGetChannels   = `SELECT id, url, title, description, cover_art, original_image_url, status, error_message FROM podcast_channel`
	queryGetChannel    = `SELECT id, url, title, description, cover_art, original_image_url, status, error_message FROM podcast_channel WHERE id = ?`
	queryCreateChannel = `INSERT INTO podcast_channel (id, url, title, description, cover_art, original_image_url, status, error_message, added_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`
	queryUpdateChannel = `UPDATE podcast_channel SET title = ?, description = ?, cover_art = ?, original_image_url = ?, status = ?, error_message = ?, updated_at = ? WHERE id = ?`
	queryDeleteChannel = `DELETE FROM podcast_channel WHERE id = ?`

	// Podcast Episode Queries
	queryGetEpisodes   = `SELECT id, channel_id, media_file_id, stream_id, title, description, publish_date, status, duration, file_size FROM podcast_episode WHERE channel_id = ? ORDER BY publish_date DESC`
	queryGetEpisode    = `SELECT id, channel_id, media_file_id, stream_id, title, description, publish_date, status, duration, file_size FROM podcast_episode WHERE id = ?`
	queryCreateEpisode = `INSERT INTO podcast_episode (id, channel_id, media_file_id, stream_id, title, description, publish_date, status, duration, file_size, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`
	queryUpdateEpisode = `UPDATE podcast_episode SET media_file_id = ?, status = ?, duration = ?, file_size = ? WHERE id = ?`
	queryDeleteEpisode = `DELETE FROM podcast_episode WHERE id = ?`
)

type ExtrasRepo struct {
	db DBExecutor

	// Radio
	stmtGetRadios   *sql.Stmt
	stmtGetRadio    *sql.Stmt
	stmtCreateRadio *sql.Stmt
	stmtUpdateRadio *sql.Stmt
	stmtDeleteRadio *sql.Stmt

	// Podcasts
	stmtGetChannels   *sql.Stmt
	stmtGetChannel    *sql.Stmt
	stmtCreateChannel *sql.Stmt
	stmtUpdateChannel *sql.Stmt
	stmtDeleteChannel *sql.Stmt
	stmtGetEpisodes   *sql.Stmt
	stmtGetEpisode    *sql.Stmt
	stmtCreateEpisode *sql.Stmt
	stmtUpdateEpisode *sql.Stmt
	stmtDeleteEpisode *sql.Stmt
}

func NewExtrasRepo(db DBExecutor) (*ExtrasRepo, error) {
	r := &ExtrasRepo{db: db}
	var err error

	// Radio
	if r.stmtGetRadios, err = db.PrepareContext(context.Background(), queryGetRadios); err != nil {
		return nil, err
	}
	if r.stmtGetRadio, err = db.PrepareContext(context.Background(), queryGetRadio); err != nil {
		return nil, err
	}
	if r.stmtCreateRadio, err = db.PrepareContext(context.Background(), queryCreateRadio); err != nil {
		return nil, err
	}
	if r.stmtUpdateRadio, err = db.PrepareContext(context.Background(), queryUpdateRadio); err != nil {
		return nil, err
	}
	if r.stmtDeleteRadio, err = db.PrepareContext(context.Background(), queryDeleteRadio); err != nil {
		return nil, err
	}

	// Podcasts
	if r.stmtGetChannels, err = db.PrepareContext(context.Background(), queryGetChannels); err != nil {
		return nil, err
	}
	if r.stmtGetChannel, err = db.PrepareContext(context.Background(), queryGetChannel); err != nil {
		return nil, err
	}
	if r.stmtCreateChannel, err = db.PrepareContext(context.Background(), queryCreateChannel); err != nil {
		return nil, err
	}
	if r.stmtUpdateChannel, err = db.PrepareContext(context.Background(), queryUpdateChannel); err != nil {
		return nil, err
	}
	if r.stmtDeleteChannel, err = db.PrepareContext(context.Background(), queryDeleteChannel); err != nil {
		return nil, err
	}
	if r.stmtGetEpisodes, err = db.PrepareContext(context.Background(), queryGetEpisodes); err != nil {
		return nil, err
	}
	if r.stmtGetEpisode, err = db.PrepareContext(context.Background(), queryGetEpisode); err != nil {
		return nil, err
	}
	if r.stmtCreateEpisode, err = db.PrepareContext(context.Background(), queryCreateEpisode); err != nil {
		return nil, err
	}
	if r.stmtUpdateEpisode, err = db.PrepareContext(context.Background(), queryUpdateEpisode); err != nil {
		return nil, err
	}
	if r.stmtDeleteEpisode, err = db.PrepareContext(context.Background(), queryDeleteEpisode); err != nil {
		return nil, err
	}

	return r, nil
}

func (r *ExtrasRepo) Copy(db DBExecutor) *ExtrasRepo {
	return &ExtrasRepo{
		db:                db,
		stmtGetRadios:     r.stmtGetRadios,
		stmtGetRadio:      r.stmtGetRadio,
		stmtCreateRadio:   r.stmtCreateRadio,
		stmtUpdateRadio:   r.stmtUpdateRadio,
		stmtDeleteRadio:   r.stmtDeleteRadio,
		stmtGetChannels:   r.stmtGetChannels,
		stmtGetChannel:    r.stmtGetChannel,
		stmtCreateChannel: r.stmtCreateChannel,
		stmtUpdateChannel: r.stmtUpdateChannel,
		stmtDeleteChannel: r.stmtDeleteChannel,
		stmtGetEpisodes:   r.stmtGetEpisodes,
		stmtGetEpisode:    r.stmtGetEpisode,
		stmtCreateEpisode: r.stmtCreateEpisode,
		stmtUpdateEpisode: r.stmtUpdateEpisode,
		stmtDeleteEpisode: r.stmtDeleteEpisode,
	}
}

type RadioStationModel struct {
	ID          string
	Name        string
	StreamURL   string
	HomepageURL string
}

func (r *ExtrasRepo) GetAllRadios(ctx context.Context) ([]RadioStationModel, error) {
	stmt := ResolveStmt(r.db, r.stmtGetRadios)
	rows, err := stmt.QueryContext(ctx)
	if err != nil {
		return nil, err
	}
	defer func(rows *sql.Rows) {
		_ = rows.Close()
	}(rows)

	var radios []RadioStationModel
	for rows.Next() {
		var s RadioStationModel
		// Scan dummy dates for now or ignore them
		var c, u time.Time
		if err := rows.Scan(&s.ID, &s.Name, &s.StreamURL, &s.HomepageURL, &c, &u); err != nil {
			return nil, err
		}
		radios = append(radios, s)
	}
	return radios, nil
}

func (r *ExtrasRepo) CreateRadio(ctx context.Context, radio *RadioStationModel) error {
	stmt := ResolveStmt(r.db, r.stmtCreateRadio)
	now := time.Now()
	_, err := stmt.ExecContext(ctx, radio.ID, radio.Name, radio.StreamURL, radio.HomepageURL, now, now)
	return err
}

func (r *ExtrasRepo) UpdateRadio(ctx context.Context, radio *RadioStationModel) error {
	stmt := ResolveStmt(r.db, r.stmtUpdateRadio)
	_, err := stmt.ExecContext(ctx, radio.Name, radio.StreamURL, radio.HomepageURL, time.Now(), radio.ID)
	return err
}

func (r *ExtrasRepo) DeleteRadio(ctx context.Context, id string) error {
	stmt := ResolveStmt(r.db, r.stmtDeleteRadio)
	_, err := stmt.ExecContext(ctx, id)
	return err
}

type PodcastChannelModel struct {
	ID               string
	URL              string
	Title            string
	Description      string
	CoverArt         string
	OriginalImageURL string
	Status           string
	ErrorMessage     string
}

type PodcastEpisodeModel struct {
	ID          string
	ChannelID   string
	MediaFileID sql.NullString
	StreamID    string
	Title       string
	Description string
	PublishDate sql.NullTime
	Status      string
	Duration    int
	FileSize    int64
}

func (r *ExtrasRepo) CreateChannel(ctx context.Context, c *PodcastChannelModel) error {
	stmt := ResolveStmt(r.db, r.stmtCreateChannel)
	now := time.Now()
	_, err := stmt.ExecContext(ctx, c.ID, c.URL, c.Title, c.Description, c.CoverArt, c.OriginalImageURL, c.Status, c.ErrorMessage, now, now)
	return err
}

func (r *ExtrasRepo) DeleteChannel(ctx context.Context, id string) error {
	stmt := ResolveStmt(r.db, r.stmtDeleteChannel)
	_, err := stmt.ExecContext(ctx, id)
	return err
}

func (r *ExtrasRepo) GetChannel(ctx context.Context, id string) (*PodcastChannelModel, error) {
	stmt := ResolveStmt(r.db, r.stmtGetChannel)
	c := &PodcastChannelModel{}
	err := stmt.QueryRowContext(ctx, id).Scan(
		&c.ID, &c.URL, &c.Title, &c.Description, &c.CoverArt, &c.OriginalImageURL, &c.Status, &c.ErrorMessage,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	return c, nil
}

func (r *ExtrasRepo) GetAllChannels(ctx context.Context) ([]PodcastChannelModel, error) {
	stmt := ResolveStmt(r.db, r.stmtGetChannels)
	rows, err := stmt.QueryContext(ctx)
	if err != nil {
		return nil, err
	}
	defer func(rows *sql.Rows) {
		_ = rows.Close()
	}(rows)

	var channels []PodcastChannelModel
	for rows.Next() {
		var c PodcastChannelModel
		if err := rows.Scan(&c.ID, &c.URL, &c.Title, &c.Description, &c.CoverArt, &c.OriginalImageURL, &c.Status, &c.ErrorMessage); err != nil {
			return nil, err
		}
		channels = append(channels, c)
	}
	return channels, nil
}

func (r *ExtrasRepo) UpdateChannel(ctx context.Context, c *PodcastChannelModel) error {
	stmt := ResolveStmt(r.db, r.stmtUpdateChannel)
	_, err := stmt.ExecContext(ctx,
		c.Title, c.Description, c.CoverArt, c.OriginalImageURL, c.Status, c.ErrorMessage, time.Now(),
		c.ID,
	)
	return err
}

func (r *ExtrasRepo) CreateEpisode(ctx context.Context, e *PodcastEpisodeModel) error {
	stmt := ResolveStmt(r.db, r.stmtCreateEpisode)
	_, err := stmt.ExecContext(ctx,
		e.ID, e.ChannelID, e.MediaFileID, e.StreamID, e.Title, e.Description, e.PublishDate, e.Status, e.Duration, e.FileSize, time.Now(),
	)
	return err
}

func (r *ExtrasRepo) GetEpisode(ctx context.Context, id string) (*PodcastEpisodeModel, error) {
	stmt := ResolveStmt(r.db, r.stmtGetEpisode)
	e := &PodcastEpisodeModel{}
	err := stmt.QueryRowContext(ctx, id).Scan(
		&e.ID, &e.ChannelID, &e.MediaFileID, &e.StreamID, &e.Title, &e.Description, &e.PublishDate, &e.Status, &e.Duration, &e.FileSize,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	return e, nil
}

func (r *ExtrasRepo) GetEpisodes(ctx context.Context, channelID string) ([]PodcastEpisodeModel, error) {
	stmt := ResolveStmt(r.db, r.stmtGetEpisodes)
	rows, err := stmt.QueryContext(ctx, channelID)
	if err != nil {
		return nil, err
	}
	defer func(rows *sql.Rows) {
		_ = rows.Close()
	}(rows)

	var episodes []PodcastEpisodeModel
	for rows.Next() {
		var e PodcastEpisodeModel
		if err := rows.Scan(
			&e.ID, &e.ChannelID, &e.MediaFileID, &e.StreamID, &e.Title, &e.Description, &e.PublishDate, &e.Status, &e.Duration, &e.FileSize,
		); err != nil {
			return nil, err
		}
		episodes = append(episodes, e)
	}
	return episodes, nil
}

func (r *ExtrasRepo) UpdateEpisode(ctx context.Context, e *PodcastEpisodeModel) error {
	stmt := ResolveStmt(r.db, r.stmtUpdateEpisode)
	_, err := stmt.ExecContext(ctx, e.MediaFileID, e.Status, e.Duration, e.FileSize, e.ID)
	return err
}

func (r *ExtrasRepo) DeleteEpisode(ctx context.Context, id string) error {
	stmt := ResolveStmt(r.db, r.stmtDeleteEpisode)
	_, err := stmt.ExecContext(ctx, id)
	return err
}
