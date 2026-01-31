package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

var (
	ErrInvalidListType = errors.New("invalid album list type")

	// albumListSortMap translates API 'type' to SQL 'ORDER BY'
	albumListSortMap = map[string]string{
		"random":               "RANDOM()",
		"newest":               "al.created_at DESC",
		"highest":              "al.user_rating DESC",
		"frequent":             "al.play_count DESC",
		"recent":               "al.played_at DESC",
		"alphabeticalbyname":   "al.sort_album_name ASC",
		"alphabeticalbyartist": "al.sort_album_artist_name ASC, al.sort_album_name ASC",
		"starred":              "s.starred_at DESC",
	}
)

const (
	albumCols = `
		al.id, al.library_id, al.name, al.version, al.mbz_album_id, al.mbz_release_group_id, 
		al.album_artist, al.album_artist_id, al.artists_json, al.display_artist,
		al.min_year, al.max_year, al.original_release_date, al.release_date, 
		al.created_at, al.updated_at, al.played_at,
		al.embed_art_path, al.compilation, al.genre, al.genres_json, al.moods_json, al.record_labels_json, al.release_types_json, 
		al.description, al.small_image_url, al.medium_image_url, al.large_image_url,
		al.song_count, al.duration, al.size, al.play_count, IFNULL(s.rating, 0),
		al.order_album_name, al.order_album_artist_name, al.sort_album_name, al.sort_album_artist_name,
		al.explicit_status, al.disc_titles_json`

	queryGetAlbumBase = `
		SELECT ` + albumCols + `, s.starred_at
		FROM album al
		LEFT JOIN album_stats s ON s.album_id = al.id AND s.user_id = ?`

	queryGetAlbumByID = queryGetAlbumBase + ` WHERE al.id = ?`

	queryGetAlbumsByArtist = queryGetAlbumBase + ` 
		WHERE al.album_artist_id = ? 
		ORDER BY al.max_year DESC, al.sort_album_name ASC`
)

type AlbumRepo struct {
	db DBExecutor

	stmtGetAlbumByID      *sql.Stmt
	stmtGetAlbumsByArtist *sql.Stmt
}

func NewAlbumRepo(db DBExecutor) (*AlbumRepo, error) {
	r := &AlbumRepo{db: db}
	var err error

	if r.stmtGetAlbumByID, err = db.PrepareContext(context.Background(), queryGetAlbumByID); err != nil {
		return nil, fmt.Errorf("prepare get album by id: %w", err)
	}
	if r.stmtGetAlbumsByArtist, err = db.PrepareContext(context.Background(), queryGetAlbumsByArtist); err != nil {
		return nil, fmt.Errorf("prepare get albums by artist: %w", err)
	}

	return r, nil
}

func (r *AlbumRepo) Copy(db DBExecutor) *AlbumRepo {
	return &AlbumRepo{
		db:                    db,
		stmtGetAlbumByID:      r.stmtGetAlbumByID,
		stmtGetAlbumsByArtist: r.stmtGetAlbumsByArtist,
	}
}

func (r *AlbumRepo) scanAlbum(row Scannable) (*AlbumModel, error) {
	al := &AlbumModel{}
	err := row.Scan(
		&al.ID, &al.LibraryID, &al.Name, &al.Version, &al.MusicBrainzAlbumID, &al.MusicBrainzReleaseGroupID,
		&al.AlbumArtist, &al.AlbumArtistID, &al.ArtistsJSON, &al.DisplayArtist,
		&al.MinYear, &al.MaxYear, &al.OriginalReleaseDate, &al.ReleaseDate,
		&al.CreatedAt, &al.UpdatedAt, &al.PlayedAt,
		&al.EmbedArtPath, &al.Compilation, &al.Genre, &al.GenresJSON, &al.MoodsJSON, &al.RecordLabelsJSON, &al.ReleaseTypesJSON,
		&al.Description, &al.SmallImageURL, &al.MediumImageURL, &al.LargeImageURL,
		&al.SongCount, &al.Duration, &al.Size, &al.PlayCount, &al.UserRating,
		&al.OrderAlbumName, &al.OrderAlbumArtistName, &al.SortAlbumName, &al.SortAlbumArtistName,
		&al.ExplicitStatus, &al.DiscTitlesJSON, &al.StarredAt,
	)
	return al, err
}

func (r *AlbumRepo) GetAlbum(ctx context.Context, userID, id string) (*AlbumModel, error) {
	stmt := ResolveStmt(r.db, r.stmtGetAlbumByID)
	al, err := r.scanAlbum(stmt.QueryRowContext(ctx, userID, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return al, err
}

func (r *AlbumRepo) GetAlbumsByArtist(ctx context.Context, userID, artistID string) ([]*AlbumModel, error) {
	stmt := ResolveStmt(r.db, r.stmtGetAlbumsByArtist)
	rows, err := stmt.QueryContext(ctx, userID, artistID)
	if err != nil {
		return nil, err
	}
	defer func(rows *sql.Rows) {
		_ = rows.Close()
	}(rows)

	var albums []*AlbumModel
	for rows.Next() {
		al, err := r.scanAlbum(rows)
		if err != nil {
			return nil, err
		}
		albums = append(albums, al)
	}
	return albums, nil
}

// GetAlbumList implements the logic for getAlbumList/getAlbumList2 with filters and pagination.
func (r *AlbumRepo) GetAlbumList(ctx context.Context, userID string, listType string, size, offset int, fromYear, toYear int, genre string, libraryID int) ([]*AlbumModel, error) {
	// 1. Validate OrderBy
	orderBy, ok := albumListSortMap[strings.ToLower(listType)]
	if !ok {
		return nil, ErrInvalidListType
	}

	// 2. Build Dynamic Query Parts
	query := queryGetAlbumBase
	var whereClauses []string
	var args []any
	args = append(args, userID) // For queryGetAlbumBase statistics join

	if listType == "starred" {
		whereClauses = append(whereClauses, "s.starred = 1")
	}

	if genre != "" {
		whereClauses = append(whereClauses, "al.genre = ?")
		args = append(args, genre)
	}

	if fromYear > 0 {
		whereClauses = append(whereClauses, "al.max_year >= ?")
		args = append(args, fromYear)
	}

	if toYear > 0 {
		whereClauses = append(whereClauses, "al.max_year <= ?")
		args = append(args, toYear)
	}

	if libraryID > 0 {
		whereClauses = append(whereClauses, "al.library_id = ?")
		args = append(args, libraryID)
	}

	// Assemble WHERE
	if len(whereClauses) > 0 {
		query += " WHERE " + strings.Join(whereClauses, " AND ")
	}

	// Add ORDER, LIMIT, OFFSET
	query += fmt.Sprintf(" ORDER BY %s LIMIT ? OFFSET ?", orderBy)
	args = append(args, size, offset)

	// 3. Execute
	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("query album list (%s): %w", listType, err)
	}
	defer func(rows *sql.Rows) {
		_ = rows.Close()
	}(rows)

	var albums []*AlbumModel
	for rows.Next() {
		al, err := r.scanAlbum(rows)
		if err != nil {
			return nil, err
		}
		albums = append(albums, al)
	}
	return albums, nil
}

// IsAlbumID is a fast check for ID existence.
func (r *AlbumRepo) IsAlbumID(ctx context.Context, id string) (bool, error) {
	var dummy int
	err := r.db.QueryRowContext(ctx, "SELECT 1 FROM album WHERE id = ?", id).Scan(&dummy)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}
