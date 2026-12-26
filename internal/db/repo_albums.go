package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

var (
	ErrInvalidListType = errors.New("invalid album list type")

	// albumListSortMap translates API 'type' to SQL 'ORDER BY'.
	albumListSortMap = map[string]string{
		"random":               "RANDOM()",
		"newest":               "(al.release_date = '') ASC, al.release_date DESC, al.created_at DESC",
		"highest":              "IFNULL(s.rating, 0) DESC, al.sort_album_name ASC",
		"frequent":             "IFNULL(ps.play_count, 0) DESC, al.sort_album_name ASC",
		"recent":               "IFNULL(ps.last_play, '1970-01-01') DESC, al.sort_album_name ASC",
		"alphabeticalbyname":   "al.sort_album_name ASC",
		"alphabeticalbyartist": "al.sort_album_artist_name ASC, al.sort_album_name ASC",
		"starred":              "s.starred_at DESC",
		"byyear":               "(al.release_date = '') ASC, al.release_date ASC, al.sort_album_name ASC",
		"bygenre":              "al.genre ASC, al.sort_album_name ASC",
	}
)

const (
	albumCols = `
		al.id, al.library_id, al.name, al.version, al.mbz_album_id, al.mbz_release_group_id, 
		al.album_artist, al.album_artist_id, al.artists_json, al.display_artist,
		al.min_year, al.max_year, al.original_release_date, al.release_date, 
		al.created_at, al.updated_at, ps.last_play,
		al.embed_art_path, al.compilation, al.genre, al.genres_json, al.moods_json, al.record_labels_json, al.release_types_json, 
		al.description, al.small_image_url, al.medium_image_url, al.large_image_url, al.external_url,
		al.song_count, al.duration, al.size, IFNULL(ps.play_count, 0), IFNULL(s.rating, 0),
		al.order_album_name, al.order_album_artist_name, al.sort_album_name, al.sort_album_artist_name,
		al.explicit_status, al.disc_titles_json,
		al.enriched_release_type, al.enriched_release_type_source`

	albumColsNoPlayStats = `
		al.id, al.library_id, al.name, al.version, al.mbz_album_id, al.mbz_release_group_id, 
		al.album_artist, al.album_artist_id, al.artists_json, al.display_artist,
		al.min_year, al.max_year, al.original_release_date, al.release_date, 
		al.created_at, al.updated_at, NULL,
		al.embed_art_path, al.compilation, al.genre, al.genres_json, al.moods_json, al.record_labels_json, al.release_types_json, 
		al.description, al.small_image_url, al.medium_image_url, al.large_image_url, al.external_url,
		al.song_count, al.duration, al.size, 0, IFNULL(s.rating, 0),
		al.order_album_name, al.order_album_artist_name, al.sort_album_name, al.sort_album_artist_name,
		al.explicit_status, al.disc_titles_json,
		al.enriched_release_type, al.enriched_release_type_source`

	queryGetAlbumBase = `
		SELECT ` + albumColsNoPlayStats + `, s.starred_at
		FROM album al
		LEFT JOIN album_stats s ON s.album_id = al.id AND s.user_id = ?`

	queryGetAlbumBaseWithPlayStats = `
		SELECT ` + albumCols + `, s.starred_at
		FROM album al
		LEFT JOIN album_stats s ON s.album_id = al.id AND s.user_id = ?
		LEFT JOIN (
			SELECT m.album_id AS album_id,
				SUM(ts.play_count) AS play_count,
				MAX(ts.play_date) AS last_play
			FROM track_stats ts
			JOIN media_file m ON m.id = ts.media_file_id
			WHERE ts.user_id = ?
			GROUP BY m.album_id
		) ps ON ps.album_id = al.id`

	queryGetAlbumByID = `
		SELECT ` + albumCols + `, s.starred_at
		FROM album al
		LEFT JOIN album_stats s ON s.album_id = al.id AND s.user_id = ?
		LEFT JOIN (
			SELECT m.album_id AS album_id,
				SUM(ts.play_count) AS play_count,
				MAX(ts.play_date) AS last_play
			FROM track_stats ts
			JOIN media_file m ON m.id = ts.media_file_id
			WHERE ts.user_id = ? AND m.album_id = ?
			GROUP BY m.album_id
		) ps ON ps.album_id = al.id
		WHERE al.id = ? AND al.library_id` + userLibAccess

	queryGetAlbumRow = `
		SELECT
			al.id, al.library_id, al.name, al.version, al.mbz_album_id, al.mbz_release_group_id,
			al.album_artist, al.album_artist_id, al.artists_json, al.display_artist,
			al.min_year, al.max_year, al.original_release_date, al.release_date,
			al.created_at, al.updated_at, NULL,
			al.embed_art_path, al.compilation, al.genre, al.genres_json, al.moods_json, al.record_labels_json, al.release_types_json,
			al.description, al.small_image_url, al.medium_image_url, al.large_image_url, al.external_url,
			al.song_count, al.duration, al.size, 0, 0,
			al.order_album_name, al.order_album_artist_name, al.sort_album_name, al.sort_album_artist_name,
			al.explicit_status, al.disc_titles_json,
			al.enriched_release_type, al.enriched_release_type_source,
			NULL
		FROM album al
		WHERE al.id = ?`

	queryGetAlbumsByArtist = queryGetAlbumBaseWithPlayStats + ` 
		WHERE al.album_artist_id = ? AND al.library_id` + userLibAccess + `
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
	var playedAt any
	err := row.Scan(
		&al.ID, &al.LibraryID, &al.Name, &al.Version, &al.MusicBrainzAlbumID, &al.MusicBrainzReleaseGroupID,
		&al.AlbumArtist, &al.AlbumArtistID, &al.ArtistsJSON, &al.DisplayArtist,
		&al.MinYear, &al.MaxYear, &al.OriginalReleaseDate, &al.ReleaseDate,
		&al.CreatedAt, &al.UpdatedAt, &playedAt,
		&al.EmbedArtPath, &al.Compilation, &al.Genre, &al.GenresJSON, &al.MoodsJSON, &al.RecordLabelsJSON, &al.ReleaseTypesJSON,
		&al.Description, &al.SmallImageURL, &al.MediumImageURL, &al.LargeImageURL, &al.ExternalURL,
		&al.SongCount, &al.Duration, &al.Size, &al.PlayCount, &al.UserRating,
		&al.OrderAlbumName, &al.OrderAlbumArtistName, &al.SortAlbumName, &al.SortAlbumArtistName,
		&al.ExplicitStatus, &al.DiscTitlesJSON,
		&al.EnrichedReleaseType, &al.EnrichedReleaseTypeSource,
		&al.StarredAt,
	)
	al.PlayedAt = FlexTime(playedAt)
	return al, err
}

func (r *AlbumRepo) GetAlbum(ctx context.Context, userID, id string) (*AlbumModel, error) {
	stmt := ResolveStmt(r.db, r.stmtGetAlbumByID)
	al, err := r.scanAlbum(stmt.QueryRowContext(ctx, userID, userID, id, id, userID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return al, err
}

// GetAlbumsByIDs fetches albums visible to userID in chunked IN (...) batches of 500.
func (r *AlbumRepo) GetAlbumsByIDs(ctx context.Context, userID string, ids []string) (map[string]*AlbumModel, error) {
	unique := dedupeStrings(ids)
	out := make(map[string]*AlbumModel, len(unique))
	if len(unique) == 0 {
		return out, nil
	}
	const batchSize = idBatchSize / 2
	for start := 0; start < len(unique); start += batchSize {
		end := start + batchSize
		if end > len(unique) {
			end = len(unique)
		}
		chunk := unique[start:end]
		ph := strings.Repeat("?,", len(chunk)-1) + "?"
		args := make([]any, 0, len(chunk)*2+3)
		args = append(args, userID, userID)
		for _, id := range chunk {
			args = append(args, id)
		}
		for _, id := range chunk {
			args = append(args, id)
		}
		args = append(args, userID)

		query := `
		SELECT ` + albumCols + `, s.starred_at
		FROM album al
		LEFT JOIN album_stats s ON s.album_id = al.id AND s.user_id = ?
		LEFT JOIN (
			SELECT m.album_id AS album_id,
				SUM(ts.play_count) AS play_count,
				MAX(ts.play_date) AS last_play
			FROM track_stats ts
			JOIN media_file m ON m.id = ts.media_file_id
			WHERE ts.user_id = ? AND m.album_id IN (` + ph + `)
			GROUP BY m.album_id
		) ps ON ps.album_id = al.id
		WHERE al.id IN (` + ph + `) AND al.library_id` + userLibAccess

		rows, err := r.db.QueryContext(ctx, query, args...)
		if err != nil {
			return nil, fmt.Errorf("get albums by ids: %w", err)
		}
		for rows.Next() {
			al, scanErr := r.scanAlbum(rows)
			if scanErr != nil {
				_ = rows.Close()
				return nil, scanErr
			}
			out[al.ID] = al
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return nil, err
		}
		_ = rows.Close()
	}
	return out, nil
}

// GetAlbumRow fetches the album row by id without a user-visibility filter; (nil, nil) when absent.
func (r *AlbumRepo) GetAlbumRow(ctx context.Context, id string) (*AlbumModel, error) {
	row := r.db.QueryRowContext(ctx, queryGetAlbumRow, id)
	al, err := r.scanAlbum(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return al, err
}

func (r *AlbumRepo) GetAlbumsByArtist(ctx context.Context, userID, artistID string) ([]*AlbumModel, error) {
	stmt := ResolveStmt(r.db, r.stmtGetAlbumsByArtist)
	rows, err := stmt.QueryContext(ctx, userID, userID, artistID, userID)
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
	lt := strings.ToLower(strings.TrimSpace(listType))
	orderBy, ok := albumListSortMap[lt]
	if !ok {
		return nil, ErrInvalidListType
	}

	var query string
	var whereClauses []string
	var args []any
	if lt == "frequent" || lt == "recent" {
		query = queryGetAlbumBaseWithPlayStats
		args = append(args, userID, userID)
	} else {
		query = queryGetAlbumBase
		args = append(args, userID)
	}

	whereClauses = append(whereClauses, "al.library_id"+userLibAccess)
	args = append(args, userID)
	if lt == "starred" {
		whereClauses = append(whereClauses, "s.starred = 1")
	}

	if genre != "" {
		whereClauses = append(whereClauses, "al.genre = ?")
		args = append(args, genre)
	}

	reversed := lt == "byyear" && fromYear > toYear && toYear > 0
	lo, hi := fromYear, toYear
	if reversed {
		lo, hi = hi, lo
	}

	if lo > 0 {
		whereClauses = append(whereClauses, "al.max_year >= ?")
		args = append(args, lo)
	}

	if hi > 0 {
		whereClauses = append(whereClauses, "al.max_year <= ?")
		args = append(args, hi)
	}

	if libraryID > 0 {
		whereClauses = append(whereClauses, "al.library_id = ?")
		args = append(args, libraryID)
	}

	if len(whereClauses) > 0 {
		query += " WHERE " + strings.Join(whereClauses, " AND ")
	}

	order := orderBy
	if reversed {
		order = "(al.release_date = '') ASC, al.release_date DESC, al.sort_album_name ASC"
	}
	query += fmt.Sprintf(" ORDER BY %s LIMIT ? OFFSET ?", order)
	args = append(args, size, offset)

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

// ListAlbumsPendingInfo lists albums with no recorded MusicBrainz enrichment attempt yet.
func (r *AlbumRepo) ListAlbumsPendingInfo(ctx context.Context) ([]*AlbumModel, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT al.id, al.name, al.album_artist, al.mbz_album_id, al.mbz_release_group_id, al.description,
		        al.embed_art_path, al.small_image_url, al.medium_image_url, al.large_image_url
		 FROM album al
		 LEFT JOIN mb_album_info m ON m.album_id = al.id
		 WHERE m.album_id IS NULL ORDER BY al.name ASC`)
	if err != nil {
		return nil, err
	}
	defer func(rows *sql.Rows) {
		_ = rows.Close()
	}(rows)
	var out []*AlbumModel
	for rows.Next() {
		a := &AlbumModel{}
		if err := rows.Scan(&a.ID, &a.Name, &a.AlbumArtist, &a.MusicBrainzAlbumID, &a.MusicBrainzReleaseGroupID, &a.Description,
			&a.EmbedArtPath, &a.SmallImageURL, &a.MediumImageURL, &a.LargeImageURL); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, nil
}

// ListAlbumsPendingInfoForLibraries lists albums in the given libraries with no recorded MusicBrainz enrichment attempt yet.
func (r *AlbumRepo) ListAlbumsPendingInfoForLibraries(ctx context.Context, libraryIDs []int) ([]*AlbumModel, error) {
	unique := dedupeLibraryIDs(libraryIDs)
	if len(unique) == 0 {
		return nil, nil
	}
	ph := strings.Repeat("?,", len(unique)-1) + "?"
	args := make([]any, len(unique))
	for i, id := range unique {
		args[i] = id
	}
	rows, err := r.db.QueryContext(ctx,
		`SELECT al.id, al.name, al.album_artist, al.mbz_album_id, al.mbz_release_group_id, al.description,
		        al.embed_art_path, al.small_image_url, al.medium_image_url, al.large_image_url
		 FROM album al
		 LEFT JOIN mb_album_info m ON m.album_id = al.id
		 WHERE m.album_id IS NULL AND al.library_id IN (`+ph+`) ORDER BY al.name ASC`, args...)
	if err != nil {
		return nil, err
	}
	defer func(rows *sql.Rows) {
		_ = rows.Close()
	}(rows)
	var out []*AlbumModel
	for rows.Next() {
		a := &AlbumModel{}
		if err := rows.Scan(&a.ID, &a.Name, &a.AlbumArtist, &a.MusicBrainzAlbumID, &a.MusicBrainzReleaseGroupID, &a.Description,
			&a.EmbedArtPath, &a.SmallImageURL, &a.MediumImageURL, &a.LargeImageURL); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, nil
}

// CountAlbums is the library-wide album row count.
func (r *AlbumRepo) CountAlbums(ctx context.Context) (int, error) {
	var n int
	err := r.db.QueryRowContext(ctx, `SELECT count(*) FROM album`).Scan(&n)
	return n, err
}

// CountAlbumsForLibraries counts albums belonging to the given libraries.
func (r *AlbumRepo) CountAlbumsForLibraries(ctx context.Context, libraryIDs []int) (int, error) {
	unique := dedupeLibraryIDs(libraryIDs)
	if len(unique) == 0 {
		return 0, nil
	}
	ph := strings.Repeat("?,", len(unique)-1) + "?"
	args := make([]any, len(unique))
	for i, id := range unique {
		args[i] = id
	}
	var n int
	err := r.db.QueryRowContext(ctx, `SELECT count(*) FROM album WHERE library_id IN (`+ph+`)`, args...).Scan(&n)
	return n, err
}

// GetAlbumByName resolves an album by exact name within a user's visible libraries; (nil, nil) when no album matches.
func (r *AlbumRepo) GetAlbumByName(ctx context.Context, userID, name string) (*AlbumModel, error) {
	row := r.db.QueryRowContext(ctx, queryGetAlbumBase+
		` WHERE al.name = ? AND al.library_id`+userLibAccess+` LIMIT 1`,
		userID, name, userID)
	al, err := r.scanAlbum(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return al, err
}

// SetAlbumExternalInfo writes MusicBrainz album-info enrichment onto the album row.
func (r *AlbumRepo) SetAlbumExternalInfo(ctx context.Context, id, notes, externalURL, mbid, rgid string) error {
	now := time.Now()
	_, err := r.db.ExecContext(ctx, `
		UPDATE album SET
			description = CASE WHEN description = '' THEN ? ELSE description END,
			external_url = ?,
			mbz_album_id = CASE WHEN mbz_album_id = '' THEN ? ELSE mbz_album_id END,
			mbz_release_group_id = CASE WHEN mbz_release_group_id = '' THEN ? ELSE mbz_release_group_id END,
			updated_at = ?
		WHERE id = ?`, notes, externalURL, mbid, rgid, now, id)
	return err
}
