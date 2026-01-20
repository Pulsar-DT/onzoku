package db

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

const (
	// Playlist Queries
	queryGetPlaylist = `
		SELECT id, owner_id, name, comment, public, path, sync,
		       duration, song_count, size, created_at, updated_at
		FROM playlist WHERE id = ?
	`
	queryGetPlaylists = `
		SELECT id, owner_id, name, comment, public, path, sync,
		       duration, song_count, size, created_at, updated_at
		FROM playlist
	`
	queryGetPlaylistsByUser = `
		SELECT id, owner_id, name, comment, public, path, sync,
		       duration, song_count, size, created_at, updated_at
		FROM playlist WHERE owner_id = ?
	`
	queryCreatePlaylist = `
		INSERT INTO playlist (
			id, owner_id, name, comment, public, path, sync,
			duration, song_count, size, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`
	queryUpdatePlaylist = `
		UPDATE playlist SET
			owner_id = ?, name = ?, comment = ?, public = ?, path = ?, sync = ?,
			duration = ?, song_count = ?, size = ?, updated_at = ?
		WHERE id = ?
	`
	queryDeletePlaylist = `DELETE FROM playlist WHERE id = ?`

	// PlaylistTracks Queries
	queryAddPlaylistTrack    = `INSERT INTO playlist_tracks (id, playlist_id, media_file_id) VALUES (?, ?, ?)`
	queryRemovePlaylistTrack = `DELETE FROM playlist_tracks WHERE playlist_id = ? AND media_file_id = ?`
	queryGetPlaylistTracks   = `SELECT id, media_file_id FROM playlist_tracks WHERE playlist_id = ? ORDER BY id ASC`
	queryClearPlaylistTracks = `DELETE FROM playlist_tracks WHERE playlist_id = ?`
)

type PlaylistRepo struct {
	db DBExecutor

	// Playlist statements
	stmtGetPlaylist        *sql.Stmt
	stmtGetPlaylists       *sql.Stmt
	stmtGetPlaylistsByUser *sql.Stmt
	stmtCreatePlaylist     *sql.Stmt
	stmtUpdatePlaylist     *sql.Stmt
	stmtDeletePlaylist     *sql.Stmt

	// PlaylistTracks statements
	stmtAddPlaylistTrack    *sql.Stmt
	stmtRemovePlaylistTrack *sql.Stmt
	stmtGetPlaylistTracks   *sql.Stmt
	stmtClearPlaylistTracks *sql.Stmt
}

func NewPlaylistRepo(db DBExecutor) (*PlaylistRepo, error) {
	r := &PlaylistRepo{db: db}
	var err error

	// Playlist
	if r.stmtGetPlaylist, err = db.PrepareContext(context.Background(), queryGetPlaylist); err != nil {
		return nil, fmt.Errorf("prepare get playlist: %w", err)
	}
	if r.stmtGetPlaylists, err = db.PrepareContext(context.Background(), queryGetPlaylists); err != nil {
		return nil, fmt.Errorf("prepare get playlists: %w", err)
	}
	if r.stmtGetPlaylistsByUser, err = db.PrepareContext(context.Background(), queryGetPlaylistsByUser); err != nil {
		return nil, fmt.Errorf("prepare get playlists by user: %w", err)
	}
	if r.stmtCreatePlaylist, err = db.PrepareContext(context.Background(), queryCreatePlaylist); err != nil {
		return nil, fmt.Errorf("prepare create playlist: %w", err)
	}
	if r.stmtUpdatePlaylist, err = db.PrepareContext(context.Background(), queryUpdatePlaylist); err != nil {
		return nil, fmt.Errorf("prepare update playlist: %w", err)
	}
	if r.stmtDeletePlaylist, err = db.PrepareContext(context.Background(), queryDeletePlaylist); err != nil {
		return nil, fmt.Errorf("prepare delete playlist: %w", err)
	}

	// Playlist Tracks
	if r.stmtAddPlaylistTrack, err = db.PrepareContext(context.Background(), queryAddPlaylistTrack); err != nil {
		return nil, fmt.Errorf("prepare add playlist track: %w", err)
	}
	if r.stmtRemovePlaylistTrack, err = db.PrepareContext(context.Background(), queryRemovePlaylistTrack); err != nil {
		return nil, fmt.Errorf("prepare remove playlist track: %w", err)
	}
	if r.stmtGetPlaylistTracks, err = db.PrepareContext(context.Background(), queryGetPlaylistTracks); err != nil {
		return nil, fmt.Errorf("prepare get playlist tracks: %w", err)
	}
	if r.stmtClearPlaylistTracks, err = db.PrepareContext(context.Background(), queryClearPlaylistTracks); err != nil {
		return nil, fmt.Errorf("prepare clear playlist tracks: %w", err)
	}

	return r, nil
}

func (r *PlaylistRepo) Copy(db DBExecutor) *PlaylistRepo {
	return &PlaylistRepo{
		db:                      db,
		stmtGetPlaylist:         r.stmtGetPlaylist,
		stmtGetPlaylists:        r.stmtGetPlaylists,
		stmtGetPlaylistsByUser:  r.stmtGetPlaylistsByUser,
		stmtCreatePlaylist:      r.stmtCreatePlaylist,
		stmtUpdatePlaylist:      r.stmtUpdatePlaylist,
		stmtDeletePlaylist:      r.stmtDeletePlaylist,
		stmtAddPlaylistTrack:    r.stmtAddPlaylistTrack,
		stmtRemovePlaylistTrack: r.stmtRemovePlaylistTrack,
		stmtGetPlaylistTracks:   r.stmtGetPlaylistTracks,
		stmtClearPlaylistTracks: r.stmtClearPlaylistTracks,
	}
}

type PlaylistModel struct {
	ID        string       `json:"id"`
	OwnerID   string       `json:"ownerId"`
	Name      string       `json:"name"`
	Comment   string       `json:"comment"`
	Public    bool         `json:"public"`
	Path      string       `json:"path"`
	Sync      bool         `json:"sync"`
	Duration  float64      `json:"duration"`
	SongCount int          `json:"songCount"`
	Size      int64        `json:"size"`
	CreatedAt sql.NullTime `json:"createdAt"`
	UpdatedAt sql.NullTime `json:"updatedAt"`
}

func (r *PlaylistRepo) GetPlaylist(ctx context.Context, id string) (*PlaylistModel, error) {
	stmt := ResolveStmt(r.db, r.stmtGetPlaylist)
	p := &PlaylistModel{}
	err := stmt.QueryRowContext(ctx, id).Scan(
		&p.ID, &p.OwnerID, &p.Name, &p.Comment, &p.Public, &p.Path, &p.Sync,
		&p.Duration, &p.SongCount, &p.Size, &p.CreatedAt, &p.UpdatedAt,
	)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		return nil, err
	}
	return p, nil
}

func (r *PlaylistRepo) GetAllPlaylists(ctx context.Context) ([]*PlaylistModel, error) {
	stmt := ResolveStmt(r.db, r.stmtGetPlaylists)
	rows, err := stmt.QueryContext(ctx)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var playlists []*PlaylistModel
	for rows.Next() {
		p := &PlaylistModel{}
		if err := rows.Scan(
			&p.ID, &p.OwnerID, &p.Name, &p.Comment, &p.Public, &p.Path, &p.Sync,
			&p.Duration, &p.SongCount, &p.Size, &p.CreatedAt, &p.UpdatedAt,
		); err != nil {
			return nil, err
		}
		playlists = append(playlists, p)
	}
	return playlists, nil
}

func (r *PlaylistRepo) GetPlaylistsByUser(ctx context.Context, ownerID string) ([]*PlaylistModel, error) {
	stmt := ResolveStmt(r.db, r.stmtGetPlaylistsByUser)
	rows, err := stmt.QueryContext(ctx, ownerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var playlists []*PlaylistModel
	for rows.Next() {
		p := &PlaylistModel{}
		if err := rows.Scan(
			&p.ID, &p.OwnerID, &p.Name, &p.Comment, &p.Public, &p.Path, &p.Sync,
			&p.Duration, &p.SongCount, &p.Size, &p.CreatedAt, &p.UpdatedAt,
		); err != nil {
			return nil, err
		}
		playlists = append(playlists, p)
	}
	return playlists, nil
}

func (r *PlaylistRepo) CreatePlaylist(ctx context.Context, playlist *PlaylistModel) error {
	stmt := ResolveStmt(r.db, r.stmtCreatePlaylist)
	now := time.Now()
	if !playlist.CreatedAt.Valid {
		playlist.CreatedAt = sql.NullTime{Time: now, Valid: true}
	}
	if !playlist.UpdatedAt.Valid {
		playlist.UpdatedAt = sql.NullTime{Time: now, Valid: true}
	}
	_, err := stmt.ExecContext(ctx,
		playlist.ID, playlist.OwnerID, playlist.Name, playlist.Comment, playlist.Public, playlist.Path, playlist.Sync,
		playlist.Duration, playlist.SongCount, playlist.Size, playlist.CreatedAt, playlist.UpdatedAt,
	)
	return err
}

func (r *PlaylistRepo) UpdatePlaylist(ctx context.Context, playlist *PlaylistModel) error {
	stmt := ResolveStmt(r.db, r.stmtUpdatePlaylist)
	playlist.UpdatedAt = sql.NullTime{Time: time.Now(), Valid: true}
	_, err := stmt.ExecContext(ctx,
		playlist.OwnerID, playlist.Name, playlist.Comment, playlist.Public, playlist.Path, playlist.Sync,
		playlist.Duration, playlist.SongCount, playlist.Size, playlist.UpdatedAt,
		playlist.ID,
	)
	return err
}

func (r *PlaylistRepo) DeletePlaylist(ctx context.Context, id string) error {
	stmt := ResolveStmt(r.db, r.stmtDeletePlaylist)
	_, err := stmt.ExecContext(ctx, id)
	return err
}

func (r *PlaylistRepo) AddPlaylistTrack(ctx context.Context, playlistID string, mediaFileID string, position int) error {
	stmt := ResolveStmt(r.db, r.stmtAddPlaylistTrack)
	_, err := stmt.ExecContext(ctx, position, playlistID, mediaFileID)
	return err
}

func (r *PlaylistRepo) RemovePlaylistTrack(ctx context.Context, playlistID string, mediaFileID string) error {
	stmt := ResolveStmt(r.db, r.stmtRemovePlaylistTrack)
	_, err := stmt.ExecContext(ctx, playlistID, mediaFileID)
	return err
}

func (r *PlaylistRepo) ClearPlaylistTracks(ctx context.Context, playlistID string) error {
	stmt := ResolveStmt(r.db, r.stmtClearPlaylistTracks)
	_, err := stmt.ExecContext(ctx, playlistID)
	return err
}

type PlaylistTrackLink struct {
	ID          int
	MediaFileID string
}

func (r *PlaylistRepo) GetPlaylistTracks(ctx context.Context, playlistID string) ([]PlaylistTrackLink, error) {
	stmt := ResolveStmt(r.db, r.stmtGetPlaylistTracks)
	rows, err := stmt.QueryContext(ctx, playlistID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var links []PlaylistTrackLink
	for rows.Next() {
		var l PlaylistTrackLink
		if err := rows.Scan(&l.ID, &l.MediaFileID); err != nil {
			return nil, err
		}
		links = append(links, l)
	}
	return links, nil
}
