package db

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

const (
	// Album Queries
	albumCols = `
		id, library_id, name, version, mbz_album_id, mbz_release_group_id, 
		album_artist, album_artist_id, artists_json, display_artist,
		min_year, max_year, original_release_date, release_date, 
		created_at, updated_at, played_at,
		embed_art_path, compilation, genre, genres_json, moods_json, record_labels_json, release_types_json, 
		description, small_image_url, medium_image_url, large_image_url,
		song_count, duration, size, play_count, user_rating,
		order_album_name, order_album_artist_name, sort_album_name, sort_album_artist_name,
		explicit_status, disc_titles_json
	`

	queryGetAlbum  = "SELECT " + albumCols + " FROM album WHERE id = ?"
	queryGetAlbums = "SELECT " + albumCols + " FROM album"

	queryCreateAlbum = `
		INSERT INTO album (
			id, library_id, name, version, mbz_album_id, mbz_release_group_id, 
			album_artist, album_artist_id, artists_json, display_artist,
			min_year, max_year, original_release_date, release_date, 
			created_at, updated_at, played_at,
			embed_art_path, compilation, genre, genres_json, moods_json, record_labels_json, release_types_json, 
			description, small_image_url, medium_image_url, large_image_url,
			song_count, duration, size, play_count, user_rating,
			order_album_name, order_album_artist_name, sort_album_name, sort_album_artist_name,
			explicit_status, disc_titles_json
		) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
	`

	queryUpdateAlbum = `
		UPDATE album SET
			library_id=?, name=?, version=?, mbz_album_id=?, mbz_release_group_id=?, 
			album_artist=?, album_artist_id=?, artists_json=?, display_artist=?,
			min_year=?, max_year=?, original_release_date=?, release_date=?, 
			updated_at=?, played_at=?,
			embed_art_path=?, compilation=?, genre=?, genres_json=?, moods_json=?, record_labels_json=?, release_types_json=?, 
			description=?, small_image_url=?, medium_image_url=?, large_image_url=?,
			song_count=?, duration=?, size=?, play_count=?, user_rating=?,
			order_album_name=?, order_album_artist_name=?, sort_album_name=?, sort_album_artist_name=?,
			explicit_status=?, disc_titles_json=?
		WHERE id = ?
	`
	queryDeleteAlbum = `DELETE FROM album WHERE id = ?`

	// AlbumArtists Queries
	queryAddAlbumArtist    = `INSERT OR IGNORE INTO album_artists (album_id, artist_id, role) VALUES (?, ?, ?)`
	queryRemoveAlbumArtist = `DELETE FROM album_artists WHERE album_id = ? AND artist_id = ? AND role = ?`
	queryGetAlbumArtists   = `SELECT artist_id, role FROM album_artists WHERE album_id = ?`
)

type AlbumRepo struct {
	db DBExecutor

	stmtGetAlbum    *sql.Stmt
	stmtGetAlbums   *sql.Stmt
	stmtCreateAlbum *sql.Stmt
	stmtUpdateAlbum *sql.Stmt
	stmtDeleteAlbum *sql.Stmt

	stmtAddAlbumArtist    *sql.Stmt
	stmtRemoveAlbumArtist *sql.Stmt
	stmtGetAlbumArtists   *sql.Stmt
}

func NewAlbumRepo(db DBExecutor) (*AlbumRepo, error) {
	r := &AlbumRepo{db: db}
	var err error

	if r.stmtGetAlbum, err = db.PrepareContext(context.Background(), queryGetAlbum); err != nil {
		return nil, fmt.Errorf("prepare get album: %w", err)
	}
	if r.stmtGetAlbums, err = db.PrepareContext(context.Background(), queryGetAlbums); err != nil {
		return nil, fmt.Errorf("prepare get albums: %w", err)
	}
	if r.stmtCreateAlbum, err = db.PrepareContext(context.Background(), queryCreateAlbum); err != nil {
		return nil, fmt.Errorf("prepare create album: %w", err)
	}
	if r.stmtUpdateAlbum, err = db.PrepareContext(context.Background(), queryUpdateAlbum); err != nil {
		return nil, fmt.Errorf("prepare update album: %w", err)
	}
	if r.stmtDeleteAlbum, err = db.PrepareContext(context.Background(), queryDeleteAlbum); err != nil {
		return nil, fmt.Errorf("prepare delete album: %w", err)
	}

	if r.stmtAddAlbumArtist, err = db.PrepareContext(context.Background(), queryAddAlbumArtist); err != nil {
		return nil, fmt.Errorf("prepare add album artist: %w", err)
	}
	if r.stmtRemoveAlbumArtist, err = db.PrepareContext(context.Background(), queryRemoveAlbumArtist); err != nil {
		return nil, fmt.Errorf("prepare remove album artist: %w", err)
	}
	if r.stmtGetAlbumArtists, err = db.PrepareContext(context.Background(), queryGetAlbumArtists); err != nil {
		return nil, fmt.Errorf("prepare get album artists: %w", err)
	}

	return r, nil
}

func (r *AlbumRepo) Copy(db DBExecutor) *AlbumRepo {
	return &AlbumRepo{
		db:                    db,
		stmtGetAlbum:          r.stmtGetAlbum,
		stmtGetAlbums:         r.stmtGetAlbums,
		stmtCreateAlbum:       r.stmtCreateAlbum,
		stmtUpdateAlbum:       r.stmtUpdateAlbum,
		stmtDeleteAlbum:       r.stmtDeleteAlbum,
		stmtAddAlbumArtist:    r.stmtAddAlbumArtist,
		stmtRemoveAlbumArtist: r.stmtRemoveAlbumArtist,
		stmtGetAlbumArtists:   r.stmtGetAlbumArtists,
	}
}

// scanAlbum maps sql rows to AlbumModel.
// Note: order must match albumCols exactly.
func (r *AlbumRepo) scanAlbum(row Scannable) (*AlbumModel, error) {
	a := &AlbumModel{}
	err := row.Scan(
		&a.ID, &a.LibraryID, &a.Name, &a.Version, &a.MusicBrainzAlbumID, &a.MusicBrainzReleaseGroupID,
		&a.AlbumArtist, &a.AlbumArtistID, &a.ArtistsJSON, &a.DisplayArtist,
		&a.MinYear, &a.MaxYear, &a.OriginalReleaseDate, &a.ReleaseDate,
		&a.CreatedAt, &a.UpdatedAt, &a.PlayedAt,
		&a.EmbedArtPath, &a.Compilation, &a.Genre, &a.GenresJSON, &a.MoodsJSON, &a.RecordLabelsJSON, &a.ReleaseTypesJSON,
		&a.Description, &a.SmallImageURL, &a.MediumImageURL, &a.LargeImageURL,
		&a.SongCount, &a.Duration, &a.Size, &a.PlayCount, &a.UserRating,
		&a.OrderAlbumName, &a.OrderAlbumArtistName, &a.SortAlbumName, &a.SortAlbumArtistName,
		&a.ExplicitStatus, &a.DiscTitlesJSON,
	)
	return a, err
}

func (r *AlbumRepo) GetAlbum(ctx context.Context, id string) (*AlbumModel, error) {
	stmt := ResolveStmt(r.db, r.stmtGetAlbum)
	a, err := r.scanAlbum(stmt.QueryRowContext(ctx, id))
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		return nil, err
	}
	return a, nil
}

func (r *AlbumRepo) GetAllAlbums(ctx context.Context) ([]*AlbumModel, error) {
	stmt := ResolveStmt(r.db, r.stmtGetAlbums)
	rows, err := stmt.QueryContext(ctx)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var albums []*AlbumModel
	for rows.Next() {
		a, err := r.scanAlbum(rows)
		if err != nil {
			return nil, err
		}
		albums = append(albums, a)
	}
	return albums, nil
}

func (r *AlbumRepo) CreateAlbum(ctx context.Context, album *AlbumModel) error {
	stmt := ResolveStmt(r.db, r.stmtCreateAlbum)
	now := time.Now()
	if !album.CreatedAt.Valid {
		album.CreatedAt = sql.NullTime{Time: now, Valid: true}
	}
	if !album.UpdatedAt.Valid {
		album.UpdatedAt = sql.NullTime{Time: now, Valid: true}
	}

	// Value() call on JSONSlice types happens automatically via sql/driver
	_, err := stmt.ExecContext(ctx,
		album.ID, album.LibraryID, album.Name, album.Version, album.MusicBrainzAlbumID, album.MusicBrainzReleaseGroupID,
		album.AlbumArtist, album.AlbumArtistID, album.ArtistsJSON, album.DisplayArtist,
		album.MinYear, album.MaxYear, album.OriginalReleaseDate, album.ReleaseDate,
		album.CreatedAt, album.UpdatedAt, album.PlayedAt,
		album.EmbedArtPath, album.Compilation, album.Genre, album.GenresJSON, album.MoodsJSON, album.RecordLabelsJSON, album.ReleaseTypesJSON,
		album.Description, album.SmallImageURL, album.MediumImageURL, album.LargeImageURL,
		album.SongCount, album.Duration, album.Size, album.PlayCount, album.UserRating,
		album.OrderAlbumName, album.OrderAlbumArtistName, album.SortAlbumName, album.SortAlbumArtistName,
		album.ExplicitStatus, album.DiscTitlesJSON,
	)
	return err
}

func (r *AlbumRepo) UpdateAlbum(ctx context.Context, album *AlbumModel) error {
	stmt := ResolveStmt(r.db, r.stmtUpdateAlbum)
	album.UpdatedAt = sql.NullTime{Time: time.Now(), Valid: true}
	_, err := stmt.ExecContext(ctx,
		album.LibraryID, album.Name, album.Version, album.MusicBrainzAlbumID, album.MusicBrainzReleaseGroupID,
		album.AlbumArtist, album.AlbumArtistID, album.ArtistsJSON, album.DisplayArtist,
		album.MinYear, album.MaxYear, album.OriginalReleaseDate, album.ReleaseDate,
		album.UpdatedAt, album.PlayedAt,
		album.EmbedArtPath, album.Compilation, album.Genre, album.GenresJSON, album.MoodsJSON, album.RecordLabelsJSON, album.ReleaseTypesJSON,
		album.Description, album.SmallImageURL, album.MediumImageURL, album.LargeImageURL,
		album.SongCount, album.Duration, album.Size, album.PlayCount, album.UserRating,
		album.OrderAlbumName, album.OrderAlbumArtistName, album.SortAlbumName, album.SortAlbumArtistName,
		album.ExplicitStatus, album.DiscTitlesJSON,
		album.ID,
	)
	return err
}

func (r *AlbumRepo) DeleteAlbum(ctx context.Context, id string) error {
	stmt := ResolveStmt(r.db, r.stmtDeleteAlbum)
	_, err := stmt.ExecContext(ctx, id)
	return err
}

func (r *AlbumRepo) AddAlbumArtist(ctx context.Context, albumID, artistID, role string) error {
	stmt := ResolveStmt(r.db, r.stmtAddAlbumArtist)
	_, err := stmt.ExecContext(ctx, albumID, artistID, role)
	return err
}

func (r *AlbumRepo) RemoveAlbumArtist(ctx context.Context, albumID, artistID, role string) error {
	stmt := ResolveStmt(r.db, r.stmtRemoveAlbumArtist)
	_, err := stmt.ExecContext(ctx, albumID, artistID, role)
	return err
}

type AlbumArtistLink struct {
	ArtistID string
	Role     string
}

func (r *AlbumRepo) GetAlbumArtists(ctx context.Context, albumID string) ([]AlbumArtistLink, error) {
	stmt := ResolveStmt(r.db, r.stmtGetAlbumArtists)
	rows, err := stmt.QueryContext(ctx, albumID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var links []AlbumArtistLink
	for rows.Next() {
		var l AlbumArtistLink
		if err := rows.Scan(&l.ArtistID, &l.Role); err != nil {
			return nil, err
		}
		links = append(links, l)
	}
	return links, nil
}

// Scannable is an interface to allow scanning from both Rows and Row
type Scannable interface {
	Scan(dest ...interface{}) error
}

// IsAlbumID checks if a given ID corresponds to an album in the database
func (r *AlbumRepo) IsAlbumID(ctx context.Context, id string) (bool, error) {
	stmt := ResolveStmt(r.db, r.stmtGetAlbum)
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
