package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// artistSortMap validates user input for orderby clauses.
// Key is the API parameter value, Value is the actual SQL column.
var artistSortMap = map[string]string{
	"name":    "sort_artist_name",
	"created": "created_at",
	"updated": "updated_at",
}

const (
	// artistCols defines the standard columns to select.
	// Includes a subquery for album_count to satisfy the API model.
	artistCols = `
		a.id, a.name, a.full_text, a.biography, a.small_image_url, a.medium_image_url, a.large_image_url, a.external_url,
		a.order_artist_name, a.sort_artist_name, a.mbz_artist_id, a.missing, a.similar_artists,
		a.external_info_updated_at, a.created_at, a.updated_at,
		(SELECT COUNT(*) FROM album WHERE album_artist_id = a.id) as album_count`

	queryGetArtist = `
		SELECT ` + artistCols + `, IFNULL(s.rating, 0), s.starred_at
		FROM artist a
		LEFT JOIN artist_stats s ON s.artist_id = a.id AND s.user_id = ?
		WHERE a.id = ?`

	// Used for getArtists endpoint with user-specific info (stars/ratings)
	queryGetArtistsWithStats = `
		SELECT ` + artistCols + `, IFNULL(s.rating, 0), s.starred_at
		FROM artist a
		LEFT JOIN artist_stats s ON s.artist_id = a.id AND s.user_id = ?`

	queryCreateArtist = `
		INSERT INTO artist (
			id, name, full_text, biography, small_image_url, medium_image_url, large_image_url, external_url,
			order_artist_name, sort_artist_name, mbz_artist_id, missing, similar_artists,
			external_info_updated_at, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`

	queryUpdateArtist = `
		UPDATE artist SET
			name = ?, full_text = ?, biography = ?, small_image_url = ?, medium_image_url = ?, large_image_url = ?, external_url = ?,
			order_artist_name = ?, sort_artist_name = ?, mbz_artist_id = ?, missing = ?, similar_artists = ?,
			external_info_updated_at = ?, updated_at = ?
		WHERE id = ?`

	queryDeleteArtist = `DELETE FROM artist WHERE id = ?`
)

type ArtistRepo struct {
	db DBExecutor

	stmtGetArtist    *sql.Stmt
	stmtCreateArtist *sql.Stmt
	stmtUpdateArtist *sql.Stmt
	stmtDeleteArtist *sql.Stmt
}

func NewArtistRepo(db DBExecutor) (*ArtistRepo, error) {
	r := &ArtistRepo{db: db}
	var err error

	if r.stmtGetArtist, err = db.PrepareContext(context.Background(), queryGetArtist); err != nil {
		return nil, fmt.Errorf("prepare get artist: %w", err)
	}
	if r.stmtCreateArtist, err = db.PrepareContext(context.Background(), queryCreateArtist); err != nil {
		return nil, fmt.Errorf("prepare create artist: %w", err)
	}
	if r.stmtUpdateArtist, err = db.PrepareContext(context.Background(), queryUpdateArtist); err != nil {
		return nil, fmt.Errorf("prepare update artist: %w", err)
	}
	if r.stmtDeleteArtist, err = db.PrepareContext(context.Background(), queryDeleteArtist); err != nil {
		return nil, fmt.Errorf("prepare delete artist: %w", err)
	}

	return r, nil
}

func (r *ArtistRepo) Copy(db DBExecutor) *ArtistRepo {
	return &ArtistRepo{
		db:               db,
		stmtGetArtist:    r.stmtGetArtist,
		stmtCreateArtist: r.stmtCreateArtist,
		stmtUpdateArtist: r.stmtUpdateArtist,
		stmtDeleteArtist: r.stmtDeleteArtist,
	}
}

func (r *ArtistRepo) scanArtist(row Scannable) (*ArtistModel, error) {
	a := &ArtistModel{}
	err := row.Scan(
		&a.ID, &a.Name, &a.FullText, &a.Biography, &a.SmallImageURL, &a.MediumImageURL, &a.LargeImageURL, &a.ExternalURL,
		&a.OrderArtistName, &a.SortArtistName, &a.MusicBrainzArtistID, &a.Missing, &a.SimilarArtists,
		&a.ExternalInfoUpdatedAt, &a.CreatedAt, &a.UpdatedAt, &a.AlbumCount, &a.UserRating, &a.StarredAt,
	)
	return a, err
}

func (r *ArtistRepo) GetArtist(ctx context.Context, userID, id string) (*ArtistModel, error) {
	stmt := ResolveStmt(r.db, r.stmtGetArtist)
	a, err := r.scanArtist(stmt.QueryRowContext(ctx, userID, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return a, err
}

// GetArtists retrieves all artists for a user, optionally filtered by library (Music Folder).
func (r *ArtistRepo) GetArtists(ctx context.Context, userID string, libraryID int, sortBy string) ([]*ArtistModel, error) {
	// Validate sorting input
	sortCol, ok := artistSortMap[sortBy]
	if !ok {
		sortCol = "sort_artist_name" // Default safe fallback
	}

	query := queryGetArtistsWithStats
	var args []any
	args = append(args, userID)

	// Add library filter if provided
	if libraryID > 0 {
		query += ` JOIN library_artist la ON la.artist_id = a.id WHERE la.library_id = ?`
		args = append(args, libraryID)
	}

	query += fmt.Sprintf(" ORDER BY a.%s ASC", sortCol)

	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func(rows *sql.Rows) {
		_ = rows.Close()
	}(rows)

	var artists []*ArtistModel
	for rows.Next() {
		a, err := r.scanArtist(rows)
		if err != nil {
			return nil, err
		}
		artists = append(artists, a)
	}
	return artists, nil
}

// GetStarredArtists returns all artists starred by a specific user.
func (r *ArtistRepo) GetStarredArtists(ctx context.Context, userID string) ([]*ArtistModel, error) {
	query := queryGetArtistsWithStats + ` WHERE s.starred = 1 ORDER BY a.sort_artist_name ASC`

	rows, err := r.db.QueryContext(ctx, query, userID)
	if err != nil {
		return nil, err
	}
	defer func(rows *sql.Rows) {
		_ = rows.Close()
	}(rows)

	var artists []*ArtistModel
	for rows.Next() {
		a, err := r.scanArtist(rows)
		if err != nil {
			return nil, err
		}
		artists = append(artists, a)
	}
	return artists, nil
}

func (r *ArtistRepo) CreateArtist(ctx context.Context, a *ArtistModel) error {
	stmt := ResolveStmt(r.db, r.stmtCreateArtist)
	now := time.Now()
	if !a.CreatedAt.Valid {
		a.CreatedAt = sql.NullTime{Time: now, Valid: true}
	}
	if !a.UpdatedAt.Valid {
		a.UpdatedAt = sql.NullTime{Time: now, Valid: true}
	}
	_, err := stmt.ExecContext(ctx,
		a.ID, a.Name, a.FullText, a.Biography, a.SmallImageURL, a.MediumImageURL, a.LargeImageURL, a.ExternalURL,
		a.OrderArtistName, a.SortArtistName, a.MusicBrainzArtistID, a.Missing, a.SimilarArtists,
		a.ExternalInfoUpdatedAt, a.CreatedAt, a.UpdatedAt,
	)
	return err
}

func (r *ArtistRepo) UpdateArtist(ctx context.Context, a *ArtistModel) error {
	stmt := ResolveStmt(r.db, r.stmtUpdateArtist)
	a.UpdatedAt = sql.NullTime{Time: time.Now(), Valid: true}
	_, err := stmt.ExecContext(ctx,
		a.Name, a.FullText, a.Biography, a.SmallImageURL, a.MediumImageURL, a.LargeImageURL, a.ExternalURL,
		a.OrderArtistName, a.SortArtistName, a.MusicBrainzArtistID, a.Missing, a.SimilarArtists,
		a.ExternalInfoUpdatedAt, a.UpdatedAt,
		a.ID,
	)
	return err
}

func (r *ArtistRepo) DeleteArtist(ctx context.Context, id string) error {
	stmt := ResolveStmt(r.db, r.stmtDeleteArtist)
	_, err := stmt.ExecContext(ctx, id)
	return err
}

// IsArtistID is a fast check for ID existence.
func (r *ArtistRepo) IsArtistID(ctx context.Context, id string) (bool, error) {
	var dummy int
	err := r.db.QueryRowContext(ctx, "SELECT 1 FROM artist WHERE id = ?", id).Scan(&dummy)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}
