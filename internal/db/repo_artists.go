package db

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

const (
	artistCols = `
		id, name, full_text, biography, small_image_url, medium_image_url, large_image_url, external_url,
		order_artist_name, sort_artist_name, mbz_artist_id, missing, similar_artists,
		external_info_updated_at, created_at, updated_at
	`

	queryGetArtist    = "SELECT " + artistCols + " FROM artist WHERE id = ?"
	queryGetArtists   = "SELECT " + artistCols + " FROM artist"
	queryCreateArtist = `
		INSERT INTO artist (
			id, name, full_text, biography, small_image_url, medium_image_url, large_image_url, external_url,
			order_artist_name, sort_artist_name, mbz_artist_id, missing, similar_artists,
			external_info_updated_at, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`
	queryUpdateArtist = `
		UPDATE artist SET
			name = ?, full_text = ?, biography = ?, small_image_url = ?, medium_image_url = ?, large_image_url = ?, external_url = ?,
			order_artist_name = ?, sort_artist_name = ?, mbz_artist_id = ?, missing = ?, similar_artists = ?,
			external_info_updated_at = ?, updated_at = ?
		WHERE id = ?
	`
	queryDeleteArtist          = `DELETE FROM artist WHERE id = ?`
	queryUpdateArtistTimestamp = `UPDATE artist SET updated_at = ? WHERE id = ?`

	// LibraryArtist Queries
	queryLinkArtistToLibrary     = `INSERT OR IGNORE INTO library_artist (library_id, artist_id, stats) VALUES (?, ?, ?)`
	queryUnlinkArtistFromLibrary = `DELETE FROM library_artist WHERE library_id = ? AND artist_id = ?`
	queryGetArtistLibraries      = `SELECT library_id, stats FROM library_artist WHERE artist_id = ?`
)

type ArtistRepo struct {
	db DBExecutor

	stmtGetArtist             *sql.Stmt
	stmtGetArtists            *sql.Stmt
	stmtCreateArtist          *sql.Stmt
	stmtUpdateArtist          *sql.Stmt
	stmtDeleteArtist          *sql.Stmt
	stmtUpdateArtistTimestamp *sql.Stmt

	stmtLinkArtistToLibrary     *sql.Stmt
	stmtUnlinkArtistFromLibrary *sql.Stmt
	stmtGetArtistLibraries      *sql.Stmt
}

func NewArtistRepo(db DBExecutor) (*ArtistRepo, error) {
	r := &ArtistRepo{db: db}
	var err error

	if r.stmtGetArtist, err = db.PrepareContext(context.Background(), queryGetArtist); err != nil {
		return nil, fmt.Errorf("prepare get artist: %w", err)
	}
	if r.stmtGetArtists, err = db.PrepareContext(context.Background(), queryGetArtists); err != nil {
		return nil, fmt.Errorf("prepare get artists: %w", err)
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
	if r.stmtUpdateArtistTimestamp, err = db.PrepareContext(context.Background(), queryUpdateArtistTimestamp); err != nil {
		return nil, fmt.Errorf("prepare update artist timestamp: %w", err)
	}

	if r.stmtLinkArtistToLibrary, err = db.PrepareContext(context.Background(), queryLinkArtistToLibrary); err != nil {
		return nil, fmt.Errorf("prepare link artist to library: %w", err)
	}
	if r.stmtUnlinkArtistFromLibrary, err = db.PrepareContext(context.Background(), queryUnlinkArtistFromLibrary); err != nil {
		return nil, fmt.Errorf("prepare unlink artist from library: %w", err)
	}
	if r.stmtGetArtistLibraries, err = db.PrepareContext(context.Background(), queryGetArtistLibraries); err != nil {
		return nil, fmt.Errorf("prepare get artist libraries: %w", err)
	}

	return r, nil
}

func (r *ArtistRepo) Copy(db DBExecutor) *ArtistRepo {
	return &ArtistRepo{
		db:                          db,
		stmtGetArtist:               r.stmtGetArtist,
		stmtGetArtists:              r.stmtGetArtists,
		stmtCreateArtist:            r.stmtCreateArtist,
		stmtUpdateArtist:            r.stmtUpdateArtist,
		stmtDeleteArtist:            r.stmtDeleteArtist,
		stmtUpdateArtistTimestamp:   r.stmtUpdateArtistTimestamp,
		stmtLinkArtistToLibrary:     r.stmtLinkArtistToLibrary,
		stmtUnlinkArtistFromLibrary: r.stmtUnlinkArtistFromLibrary,
		stmtGetArtistLibraries:      r.stmtGetArtistLibraries,
	}
}

func (r *ArtistRepo) scanArtist(row Scannable) (*ArtistModel, error) {
	a := &ArtistModel{}
	err := row.Scan(
		&a.ID, &a.Name, &a.FullText, &a.Biography, &a.SmallImageURL, &a.MediumImageURL, &a.LargeImageURL, &a.ExternalURL,
		&a.OrderArtistName, &a.SortArtistName, &a.MusicBrainzArtistID, &a.Missing, &a.SimilarArtists,
		&a.ExternalInfoUpdatedAt, &a.CreatedAt, &a.UpdatedAt,
	)
	return a, err
}

func (r *ArtistRepo) GetArtist(ctx context.Context, id string) (*ArtistModel, error) {
	stmt := ResolveStmt(r.db, r.stmtGetArtist)
	a, err := r.scanArtist(stmt.QueryRowContext(ctx, id))
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		return nil, err
	}
	return a, nil
}

func (r *ArtistRepo) GetAllArtists(ctx context.Context) ([]*ArtistModel, error) {
	stmt := ResolveStmt(r.db, r.stmtGetArtists)
	rows, err := stmt.QueryContext(ctx)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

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

func (r *ArtistRepo) CreateArtist(ctx context.Context, artist *ArtistModel) error {
	stmt := ResolveStmt(r.db, r.stmtCreateArtist)
	now := time.Now()
	if !artist.CreatedAt.Valid {
		artist.CreatedAt = sql.NullTime{Time: now, Valid: true}
	}
	if !artist.UpdatedAt.Valid {
		artist.UpdatedAt = sql.NullTime{Time: now, Valid: true}
	}

	_, err := stmt.ExecContext(ctx,
		artist.ID, artist.Name, artist.FullText, artist.Biography, artist.SmallImageURL, artist.MediumImageURL, artist.LargeImageURL, artist.ExternalURL,
		artist.OrderArtistName, artist.SortArtistName, artist.MusicBrainzArtistID, artist.Missing, artist.SimilarArtists,
		artist.ExternalInfoUpdatedAt, artist.CreatedAt, artist.UpdatedAt,
	)
	return err
}

func (r *ArtistRepo) UpdateArtist(ctx context.Context, artist *ArtistModel) error {
	stmt := ResolveStmt(r.db, r.stmtUpdateArtist)
	artist.UpdatedAt = sql.NullTime{Time: time.Now(), Valid: true}

	_, err := stmt.ExecContext(ctx,
		artist.Name, artist.FullText, artist.Biography, artist.SmallImageURL, artist.MediumImageURL, artist.LargeImageURL, artist.ExternalURL,
		artist.OrderArtistName, artist.SortArtistName, artist.MusicBrainzArtistID, artist.Missing, artist.SimilarArtists,
		artist.ExternalInfoUpdatedAt, artist.UpdatedAt,
		artist.ID,
	)
	return err
}

func (r *ArtistRepo) DeleteArtist(ctx context.Context, id string) error {
	stmt := ResolveStmt(r.db, r.stmtDeleteArtist)
	_, err := stmt.ExecContext(ctx, id)
	return err
}

func (r *ArtistRepo) LinkArtistToLibrary(ctx context.Context, libraryID int, artistID string, stats string) error {
	stmt := ResolveStmt(r.db, r.stmtLinkArtistToLibrary)
	_, err := stmt.ExecContext(ctx, libraryID, artistID, stats)
	return err
}

func (r *ArtistRepo) UnlinkArtistFromLibrary(ctx context.Context, libraryID int, artistID string) error {
	stmt := ResolveStmt(r.db, r.stmtUnlinkArtistFromLibrary)
	_, err := stmt.ExecContext(ctx, libraryID, artistID)
	return err
}

type ArtistLibraryLink struct {
	LibraryID int
	Stats     string
}

func (r *ArtistRepo) GetArtistLibraries(ctx context.Context, artistID string) ([]ArtistLibraryLink, error) {
	stmt := ResolveStmt(r.db, r.stmtGetArtistLibraries)
	rows, err := stmt.QueryContext(ctx, artistID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var links []ArtistLibraryLink
	for rows.Next() {
		var l ArtistLibraryLink
		if err := rows.Scan(&l.LibraryID, &l.Stats); err != nil {
			return nil, err
		}
		links = append(links, l)
	}
	return links, nil
}

// IsArtistID checks if a given ID corresponds to an artist in the database
func (r *ArtistRepo) IsArtistID(ctx context.Context, id string) (bool, error) {
	stmt := ResolveStmt(r.db, r.stmtGetArtist)
	var dummyID string
	err := stmt.QueryRowContext(ctx, id).Scan(&dummyID)
	if err != nil {
		if err == sql.ErrNoRows {
			return false, nil
		}
		return false, err
	}
	return true, nil
}
