package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

var artistSortMap = map[string]string{
	"name":    "sort_artist_name",
	"created": "created_at",
	"updated": "updated_at",
}

const (
	artistCols = `
		a.id, a.name, a.full_text, a.biography, a.small_image_url, a.medium_image_url, a.large_image_url, a.external_url,
		a.order_artist_name, a.sort_artist_name, a.mbz_artist_id, a.disambiguation, a.missing, a.similar_artists,
		a.external_info_updated_at, a.created_at, a.updated_at,
		(SELECT COUNT(*) FROM album WHERE album_artist_id = a.id) as album_count`

	artistVisible = `(EXISTS (SELECT 1 FROM library_artist la WHERE la.artist_id = a.id AND la.library_id` + userLibAccess + `) OR EXISTS (SELECT 1 FROM album al WHERE al.album_artist_id = a.id AND al.library_id` + userLibAccess + `) OR EXISTS (SELECT 1 FROM media_file_artists mfa JOIN media_file mf ON mf.id = mfa.media_file_id WHERE mfa.artist_id = a.id AND mf.library_id` + userLibAccess + `))`

	artistVisibleInLibrary = `EXISTS (SELECT 1 FROM user_library_access ula WHERE ula.user_id = ? AND ula.library_id = ?) AND (EXISTS (SELECT 1 FROM library_artist la WHERE la.artist_id = a.id AND la.library_id = ?) OR EXISTS (SELECT 1 FROM album al WHERE al.album_artist_id = a.id AND al.library_id = ?) OR EXISTS (SELECT 1 FROM media_file_artists mfa JOIN media_file mf ON mf.id = mfa.media_file_id WHERE mfa.artist_id = a.id AND mf.library_id = ?))`

	queryGetArtist = `
		SELECT ` + artistCols + `, IFNULL(s.rating, 0), s.starred_at
		FROM artist a
		LEFT JOIN artist_stats s ON s.artist_id = a.id AND s.user_id = ?
		WHERE a.id = ? AND ` + artistVisible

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
		&a.OrderArtistName, &a.SortArtistName, &a.MusicBrainzArtistID, &a.Disambiguation, &a.Missing, &a.SimilarArtists,
		&a.ExternalInfoUpdatedAt, &a.CreatedAt, &a.UpdatedAt, &a.AlbumCount, &a.UserRating, &a.StarredAt,
	)
	return a, err
}

func (r *ArtistRepo) GetArtist(ctx context.Context, userID, id string) (*ArtistModel, error) {
	stmt := ResolveStmt(r.db, r.stmtGetArtist)
	a, err := r.scanArtist(stmt.QueryRowContext(ctx, userID, id, userID, userID, userID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return a, err
}

// GetArtistsByIDs fetches artists visible to userID in chunked IN (...) batches of 500.
func (r *ArtistRepo) GetArtistsByIDs(ctx context.Context, userID string, ids []string) (map[string]*ArtistModel, error) {
	return r.GetArtistsByIDsInLibrary(ctx, userID, ids, 0)
}

// GetArtistsByIDsInLibrary fetches artists visible to userID (optionally restricted to libraryID) in chunked batches.
func (r *ArtistRepo) GetArtistsByIDsInLibrary(ctx context.Context, userID string, ids []string, libraryID int) (map[string]*ArtistModel, error) {
	unique := dedupeStrings(ids)
	out := make(map[string]*ArtistModel, len(unique))
	if len(unique) == 0 {
		return out, nil
	}
	for start := 0; start < len(unique); start += idBatchSize {
		end := start + idBatchSize
		if end > len(unique) {
			end = len(unique)
		}
		chunk := unique[start:end]
		ph := strings.Repeat("?,", len(chunk)-1) + "?"
		args := make([]any, 0, len(chunk)+6)
		args = append(args, userID)
		for _, id := range chunk {
			args = append(args, id)
		}

		var query string
		if libraryID > 0 {
			query = queryGetArtistsWithStats + ` WHERE a.id IN (` + ph + `) AND ` + artistVisibleInLibrary
			args = append(args, userID, libraryID, libraryID, libraryID, libraryID)
		} else {
			query = queryGetArtistsWithStats + ` WHERE a.id IN (` + ph + `) AND ` + artistVisible
			args = append(args, userID, userID, userID)
		}
		rows, err := r.db.QueryContext(ctx, query, args...)
		if err != nil {
			return nil, fmt.Errorf("get artists by ids: %w", err)
		}
		for rows.Next() {
			a, scanErr := r.scanArtist(rows)
			if scanErr != nil {
				_ = rows.Close()
				return nil, scanErr
			}
			out[a.ID] = a
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return nil, err
		}
		_ = rows.Close()
	}
	return out, nil
}

// GetArtistByName resolves an exact artist name to its row, limited to artists visible to the caller.
func (r *ArtistRepo) GetArtistByName(ctx context.Context, userID, name string) (*ArtistModel, error) {
	query := queryGetArtistsWithStats + ` WHERE a.name = ? AND ` + artistVisible + ` LIMIT 1`
	row := r.db.QueryRowContext(ctx, query, userID, name, userID, userID, userID)
	a, err := r.scanArtist(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return a, err
}

// GetArtists retrieves all artists for a user, optionally filtered by library (Music Folder).
func (r *ArtistRepo) GetArtists(ctx context.Context, userID string, libraryID int, sortBy string) ([]*ArtistModel, error) {
	sortCol, ok := artistSortMap[sortBy]
	if !ok {
		sortCol = "sort_artist_name"
	}

	query := queryGetArtistsWithStats
	var args []any
	args = append(args, userID)

	if libraryID > 0 {
		query += ` WHERE ` + artistVisibleInLibrary
		args = append(args, userID, libraryID, libraryID, libraryID, libraryID)
	} else {
		query += ` WHERE ` + artistVisible
		args = append(args, userID, userID, userID)
	}

	query += fmt.Sprintf(" ORDER BY a.%s ASC", sortCol)

	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func(rows *sql.Rows) {
		_ = rows.Close()
	}(rows)

	seen := map[string]bool{}
	var artists []*ArtistModel
	for rows.Next() {
		a, err := r.scanArtist(rows)
		if err != nil {
			return nil, err
		}
		if seen[a.ID] {
			continue
		}
		seen[a.ID] = true
		artists = append(artists, a)
	}
	return artists, nil
}

// GetArtistsPage returns a SQL-paginated slice of artists visible to the user,
// optionally filtered by libraryID, ordered deterministically by sort_artist_name, id.
func (r *ArtistRepo) GetArtistsPage(ctx context.Context, userID string, libraryID int64, limit, offset int) ([]*ArtistModel, error) {
	if limit <= 0 {
		return nil, nil
	}
	if offset < 0 {
		offset = 0
	}

	query := queryGetArtistsWithStats
	args := []any{userID}
	if libraryID > 0 {
		query += ` WHERE ` + artistVisibleInLibrary
		args = append(args, userID, libraryID, libraryID, libraryID, libraryID)
	} else {
		query += ` WHERE ` + artistVisible
		args = append(args, userID, userID, userID)
	}
	query += ` ORDER BY a.sort_artist_name ASC, a.id ASC LIMIT ? OFFSET ?`
	args = append(args, limit, offset)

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
	return artists, rows.Err()
}

// GetStarredArtists returns all artists starred by a specific user.
func (r *ArtistRepo) GetStarredArtists(ctx context.Context, userID string) ([]*ArtistModel, error) {
	query := queryGetArtistsWithStats + ` WHERE s.starred = 1 AND ` + artistVisible + ` ORDER BY a.sort_artist_name ASC`

	rows, err := r.db.QueryContext(ctx, query, userID, userID, userID, userID)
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

// GetArtistByID returns the artist row without the per-user visibility filter.
func (r *ArtistRepo) GetArtistByID(ctx context.Context, id string) (*ArtistModel, error) {
	row := r.db.QueryRowContext(ctx,
		`SELECT `+artistCols+`, 0, NULL FROM artist a WHERE a.id = ?`, id)
	a, err := r.scanArtist(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return a, err
}

func (r *ArtistRepo) SetArtistExternalInfo(ctx context.Context, id, bio, externalURL, mbid string, similar JSONSlice[string], largeImageURL string) error {
	now := time.Now()
	_, err := r.db.ExecContext(ctx, `
		UPDATE artist SET
			biography = CASE WHEN biography = '' THEN ? ELSE biography END,
			external_url = ?,
			mbz_artist_id = CASE WHEN mbz_artist_id = '' THEN ? ELSE mbz_artist_id END,
			similar_artists = ?,
			large_image_url = ?, external_info_updated_at = ?, updated_at = ?
		WHERE id = ?`, bio, externalURL, mbid, similar, largeImageURL, now, now, id)
	return err
}

func artistInLibrariesClause(alias string, unique []int) (string, []any) {
	ph := strings.Repeat("?,", len(unique)-1) + "?"
	clause := `(EXISTS (SELECT 1 FROM library_artist la WHERE la.artist_id = ` + alias + `.id AND la.library_id IN (` + ph + `))` +
		` OR EXISTS (SELECT 1 FROM album al WHERE al.album_artist_id = ` + alias + `.id AND al.library_id IN (` + ph + `))` +
		` OR EXISTS (SELECT 1 FROM media_file mf WHERE mf.artist_id = ` + alias + `.id AND mf.library_id IN (` + ph + `))` +
		` OR EXISTS (SELECT 1 FROM media_file_artists mfa JOIN media_file mf ON mf.id = mfa.media_file_id WHERE mfa.artist_id = ` + alias + `.id AND mf.library_id IN (` + ph + `)))`
	args := make([]any, 0, len(unique)*4)
	for range 4 {
		for _, id := range unique {
			args = append(args, id)
		}
	}
	return clause, args
}

// ListArtistsPendingInfo lists artists with no recorded MusicBrainz enrichment attempt yet.
func (r *ArtistRepo) ListArtistsPendingInfo(ctx context.Context) ([]*ArtistModel, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT a.id, a.name, a.mbz_artist_id, a.similar_artists, a.large_image_url
		 FROM artist a
		 LEFT JOIN mb_artist_info m ON m.artist_id = a.id
		 WHERE m.artist_id IS NULL ORDER BY a.name ASC`)
	if err != nil {
		return nil, err
	}
	defer func(rows *sql.Rows) {
		_ = rows.Close()
	}(rows)
	var out []*ArtistModel
	for rows.Next() {
		a := &ArtistModel{}
		if err := rows.Scan(&a.ID, &a.Name, &a.MusicBrainzArtistID, &a.SimilarArtists, &a.LargeImageURL); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, nil
}

// ListArtistsPendingInfoForLibraries lists artists in the given libraries with no recorded MusicBrainz enrichment attempt yet.
func (r *ArtistRepo) ListArtistsPendingInfoForLibraries(ctx context.Context, libraryIDs []int) ([]*ArtistModel, error) {
	unique := dedupeLibraryIDs(libraryIDs)
	if len(unique) == 0 {
		return nil, nil
	}
	clause, args := artistInLibrariesClause("a", unique)
	rows, err := r.db.QueryContext(ctx,
		`SELECT a.id, a.name, a.mbz_artist_id, a.similar_artists, a.large_image_url
		 FROM artist a
		 LEFT JOIN mb_artist_info m ON m.artist_id = a.id
		 WHERE m.artist_id IS NULL AND `+clause+` ORDER BY a.name ASC`, args...)
	if err != nil {
		return nil, err
	}
	defer func(rows *sql.Rows) {
		_ = rows.Close()
	}(rows)
	var out []*ArtistModel
	for rows.Next() {
		a := &ArtistModel{}
		if err := rows.Scan(&a.ID, &a.Name, &a.MusicBrainzArtistID, &a.SimilarArtists, &a.LargeImageURL); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, nil
}

// CountArtists is the library-wide artist row count.
func (r *ArtistRepo) CountArtists(ctx context.Context) (int, error) {
	var n int
	err := r.db.QueryRowContext(ctx, `SELECT count(*) FROM artist`).Scan(&n)
	return n, err
}

// CountArtistsForLibraries counts artists associated with the given libraries.
func (r *ArtistRepo) CountArtistsForLibraries(ctx context.Context, libraryIDs []int) (int, error) {
	unique := dedupeLibraryIDs(libraryIDs)
	if len(unique) == 0 {
		return 0, nil
	}
	clause, args := artistInLibrariesClause("a", unique)
	var n int
	err := r.db.QueryRowContext(ctx, `SELECT count(*) FROM artist a WHERE `+clause, args...).Scan(&n)
	return n, err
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
