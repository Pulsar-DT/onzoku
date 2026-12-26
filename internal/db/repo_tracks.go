package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/pulsar-dt/onzoku/internal/types"
)

const (
	userLibAccess = " IN (SELECT library_id FROM user_library_access WHERE user_id = ?)"

	trackCols = `
		t.id, t.library_id, t.folder_id, t.path, t.embed_art_path, t.size, t.suffix, t.birth_time,
		t.duration, t.bit_rate, t.sample_rate, t.channels, t.bit_depth, t.bpm,
		t.rg_album_gain, t.rg_album_peak, t.rg_track_gain, t.rg_track_peak, t.rg_base_gain, t.rg_fallback_gain,
		t.title, t.album, t.artist, t.artist_id, t.album_artist, t.album_id, t.genre, t.year,
		t.release_date, t.original_release_date, t.version, t.mbz_release_group_id, t.label, t.release_type,
		t.genres_json, t.artists_json, t.album_artists_json, t.contributors_json, t.moods_json, t.isrc_json,
		t.track_number, t.disc_number, t.order_title, t.sort_title, t.sort_name, t.comment,
		t.mbz_recording_id, t.mbz_track_id, t.explicit_status,
		t.display_artist, t.display_album_artist, t.display_composer,
		t.groupings_json, t.work, t.mbz_work_id, t.movement_name, t.movement_number, t.movement_count,
		t.disc_subtitle, t.disc_art_path, t.disambiguation,
		t.created_at, t.updated_at, t.played_at`

	queryGetTrackBase = `
		SELECT ` + trackCols + `, IFNULL(lib.path, ''), IFNULL(s.rating, 0), IFNULL(s.play_count, 0), s.starred_at, s.play_date
		FROM media_file t
		LEFT JOIN library lib ON lib.id = t.library_id
		LEFT JOIN track_stats s ON s.media_file_id = t.id AND s.user_id = ?`
	queryGetGenreStats = `
		SELECT genre, COUNT(*) as song_count, COUNT(DISTINCT album_id) as album_count
		FROM media_file
		WHERE library_id` + userLibAccess + `
		  AND genre != ''
		GROUP BY genre
		ORDER BY genre`

	queryGetTrackByID      = queryGetTrackBase + ` WHERE t.id = ? AND t.library_id` + userLibAccess
	queryGetTrackLyrics    = `SELECT t.lyrics FROM media_file t WHERE t.id = ? AND t.library_id` + userLibAccess
	queryGetTracksByAlbum  = queryGetTrackBase + ` WHERE t.album_id = ? AND t.library_id` + userLibAccess + ` ORDER BY t.disc_number ASC, t.track_number ASC`
	queryGetTracksByFolder = queryGetTrackBase + ` WHERE t.folder_id = ? AND t.library_id` + userLibAccess + ` ORDER BY t.path ASC`

	queryGetTopSongs = queryGetTrackBase + `
		WHERE s.play_count > 0
		  AND t.library_id` + userLibAccess + `
		ORDER BY s.play_count DESC, s.play_date DESC`
	queryGetTopSongsByArtist = queryGetTrackBase + `
		WHERE s.play_count > 0
		  AND t.artist_id = ?
		  AND t.library_id` + userLibAccess + `
		ORDER BY s.play_count DESC, s.play_date DESC`

	queryTracksByArtistTitleBase = queryGetTrackBase + `
		WHERE t.artist = ?
		  AND t.library_id` + userLibAccess + `
`

	queryCreateTrack = `
		INSERT INTO media_file (
			id, library_id, folder_id, path, embed_art_path, size, suffix, birth_time,
			duration, bit_rate, sample_rate, channels, bit_depth, bpm,
			rg_album_gain, rg_album_peak, rg_track_gain, rg_track_peak, rg_base_gain, rg_fallback_gain,
			title, album, artist, artist_id, album_artist, album_id, genre, year,
			genres_json, artists_json, album_artists_json, contributors_json, moods_json, isrc_json,
			track_number, disc_number, order_title, sort_title, sort_name, lyrics, comment,
			mbz_recording_id, mbz_track_id, explicit_status,
			display_artist, display_album_artist, display_composer,
			created_at, updated_at, played_at
		) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`

	queryDeleteTrack = `DELETE FROM media_file WHERE id = ?`
)

type TrackRepo struct {
	db DBExecutor

	stmtGetGenreStats     *sql.Stmt
	stmtGetTrackByID      *sql.Stmt
	stmtGetTrackLyrics    *sql.Stmt
	stmtGetTracksByAlbum  *sql.Stmt
	stmtGetTracksByFolder *sql.Stmt
	stmtCreateTrack       *sql.Stmt
	stmtDeleteTrack       *sql.Stmt
}

func NewTrackRepo(db DBExecutor) (*TrackRepo, error) {
	r := &TrackRepo{db: db}
	var err error

	if r.stmtGetGenreStats, err = db.PrepareContext(context.Background(), queryGetGenreStats); err != nil {
		return nil, fmt.Errorf("prepare get genre stats: %w", err)
	}
	if r.stmtGetTrackByID, err = db.PrepareContext(context.Background(), queryGetTrackByID); err != nil {
		return nil, fmt.Errorf("prepare get track by id: %w", err)
	}
	if r.stmtGetTrackLyrics, err = db.PrepareContext(context.Background(), queryGetTrackLyrics); err != nil {
		return nil, fmt.Errorf("prepare get track lyrics: %w", err)
	}
	if r.stmtGetTracksByAlbum, err = db.PrepareContext(context.Background(), queryGetTracksByAlbum); err != nil {
		return nil, fmt.Errorf("prepare get tracks by album: %w", err)
	}
	if r.stmtGetTracksByFolder, err = db.PrepareContext(context.Background(), queryGetTracksByFolder); err != nil {
		return nil, fmt.Errorf("prepare get tracks by folder: %w", err)
	}
	if r.stmtCreateTrack, err = db.PrepareContext(context.Background(), queryCreateTrack); err != nil {
		return nil, fmt.Errorf("prepare create track: %w", err)
	}
	if r.stmtDeleteTrack, err = db.PrepareContext(context.Background(), queryDeleteTrack); err != nil {
		return nil, fmt.Errorf("prepare delete track: %w", err)
	}

	return r, nil
}

func (r *TrackRepo) Copy(db DBExecutor) *TrackRepo {
	return &TrackRepo{
		db:                    db,
		stmtGetGenreStats:     r.stmtGetGenreStats,
		stmtGetTrackByID:      r.stmtGetTrackByID,
		stmtGetTrackLyrics:    r.stmtGetTrackLyrics,
		stmtGetTracksByAlbum:  r.stmtGetTracksByAlbum,
		stmtGetTracksByFolder: r.stmtGetTracksByFolder,
		stmtCreateTrack:       r.stmtCreateTrack,
		stmtDeleteTrack:       r.stmtDeleteTrack,
	}
}

func (r *TrackRepo) GetTracksByFolder(ctx context.Context, userID, folderID string) ([]*TrackModel, error) {
	stmt := ResolveStmt(r.db, r.stmtGetTracksByFolder)
	rows, err := stmt.QueryContext(ctx, userID, folderID, userID)
	if err != nil {
		return nil, fmt.Errorf("query tracks by folder: %w", err)
	}
	defer func(rows *sql.Rows) {
		_ = rows.Close()
	}(rows)

	var tracks []*TrackModel
	for rows.Next() {
		var t *TrackModel
		t, err = r.scanTrack(rows)
		if err != nil {
			return nil, err
		}
		tracks = append(tracks, t)
	}
	return tracks, nil
}

func (r *TrackRepo) topSongs(ctx context.Context, userID, artistID string, limit int) ([]*TrackModel, error) {
	query := queryGetTopSongs
	args := []any{userID, userID}
	if artistID != "" {
		query = queryGetTopSongsByArtist
		args = append(args[:1], artistID)
		args = append(args, userID)
	}
	query += " LIMIT ?"
	args = append(args, limit)

	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("query top songs: %w", err)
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

func (r *TrackRepo) GetTopSongs(ctx context.Context, userID string, limit int) ([]*TrackModel, error) {
	return r.topSongs(ctx, userID, "", limit)
}

// GetTopSongsByArtist is GetTopSongs restricted to one artist.
func (r *TrackRepo) GetTopSongsByArtist(ctx context.Context, userID, artistID string, limit int) ([]*TrackModel, error) {
	return r.topSongs(ctx, userID, artistID, limit)
}

func (r *TrackRepo) GetGenreStats(ctx context.Context, userID string) ([]types.Genre, error) {
	stmt := ResolveStmt(r.db, r.stmtGetGenreStats)
	rows, err := stmt.QueryContext(ctx, userID)
	if err != nil {
		return nil, err
	}
	defer func(rows *sql.Rows) {
		_ = rows.Close()
	}(rows)

	var stats []types.Genre
	for rows.Next() {
		var g types.Genre
		if err = rows.Scan(&g.Value, &g.SongCount, &g.AlbumCount); err != nil {
			return nil, err
		}
		stats = append(stats, g)
	}
	return stats, nil
}

func (r *TrackRepo) scanTrack(row Scannable) (*TrackModel, error) {
	t := &TrackModel{}
	err := row.Scan(
		&t.ID, &t.LibraryID, &t.FolderID, &t.Path, &t.EmbedArtPath, &t.Size, &t.Suffix, &t.BirthTime,
		&t.Duration, &t.BitRate, &t.SampleRate, &t.Channels, &t.BitDepth, &t.BPM,
		&t.RGAlbumGain, &t.RGAlbumPeak, &t.RGTrackGain, &t.RGTrackPeak, &t.RGBaseGain, &t.RGFallbackGain,
		&t.Title, &t.Album, &t.Artist, &t.ArtistID, &t.AlbumArtist, &t.AlbumID, &t.Genre, &t.Year,
		&t.ReleaseDate, &t.OriginalReleaseDate, &t.Version, &t.MBZReleaseGroupID, &t.Label, &t.ReleaseType,
		&t.GenresJSON, &t.ArtistsJSON, &t.AlbumArtistsJSON, &t.ContributorsJSON, &t.MoodsJSON, &t.ISRCJSON,
		&t.TrackNumber, &t.DiscNumber, &t.OrderTitle, &t.SortTitle, &t.SortName, &t.Comment,
		&t.MusicBrainzRecordingID, &t.MusicBrainzTrackID, &t.ExplicitStatus,
		&t.DisplayArtist, &t.DisplayAlbumArtist, &t.DisplayComposer,
		&t.GroupingsJSON, &t.Work, &t.MBZWorkID, &t.MovementName, &t.MovementNumber, &t.MovementCount,
		&t.DiscSubtitle, &t.DiscArtPath, &t.Disambiguation,
		&t.CreatedAt, &t.UpdatedAt, &t.PlayedAt,
		&t.LibraryPath,
		&t.UserRating, &t.PlayCount, &t.StarredAt, &t.PlayDate,
	)
	return t, err
}

func (r *TrackRepo) GetTrack(ctx context.Context, userID, id string) (*TrackModel, error) {
	stmt := ResolveStmt(r.db, r.stmtGetTrackByID)
	t, err := r.scanTrack(stmt.QueryRowContext(ctx, userID, id, userID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return t, err
}

// GetTrackLyrics fetches the stored lyrics JSON blob for a single track visible to userID.
// List and general lookup queries omit t.lyrics to avoid reading large blobs from disk.
func (r *TrackRepo) GetTrackLyrics(ctx context.Context, userID, trackID string) ([]byte, error) {
	stmt := ResolveStmt(r.db, r.stmtGetTrackLyrics)
	var lyrics []byte
	err := stmt.QueryRowContext(ctx, trackID, userID).Scan(&lyrics)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return lyrics, err
}

// GetTracksByIDs fetches tracks visible to userID in chunked IN (...) batches of 500.
func (r *TrackRepo) GetTracksByIDs(ctx context.Context, userID string, ids []string) (map[string]*TrackModel, error) {
	return r.GetTracksByIDsInLibrary(ctx, userID, ids, 0)
}

// GetTracksByIDsInLibrary fetches tracks visible to userID (optionally restricted to libraryID) in chunked batches.
func (r *TrackRepo) GetTracksByIDsInLibrary(ctx context.Context, userID string, ids []string, libraryID int) (map[string]*TrackModel, error) {
	unique := dedupeStrings(ids)
	out := make(map[string]*TrackModel, len(unique))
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
		args := make([]any, 0, len(chunk)+3)
		args = append(args, userID)
		for _, id := range chunk {
			args = append(args, id)
		}
		args = append(args, userID)

		query := queryGetTrackBase + ` WHERE t.id IN (` + ph + `) AND t.library_id` + userLibAccess
		if libraryID > 0 {
			query += ` AND t.library_id = ?`
			args = append(args, libraryID)
		}
		tracks, err := r.scanTracks(ctx, query, args...)
		if err != nil {
			return nil, fmt.Errorf("get tracks by ids: %w", err)
		}
		for _, t := range tracks {
			out[t.ID] = t
		}
	}
	return out, nil
}

// LibraryTrackRef names one track row of a library with its album and primary artist ids.
type LibraryTrackRef struct {
	TrackID  string
	AlbumID  string
	ArtistID string
}

// ListLibraryTrackRefs returns every track row in the library, regardless of any user's access.
func (r *TrackRepo) ListLibraryTrackRefs(ctx context.Context, libraryID int) ([]LibraryTrackRef, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT id, album_id, artist_id FROM media_file WHERE library_id = ?`, libraryID)
	if err != nil {
		return nil, err
	}
	defer func(rows *sql.Rows) { _ = rows.Close() }(rows)
	var refs []LibraryTrackRef
	for rows.Next() {
		var ref LibraryTrackRef
		var albumID, artistID sql.NullString
		if err := rows.Scan(&ref.TrackID, &albumID, &artistID); err != nil {
			return nil, err
		}
		ref.AlbumID = albumID.String
		ref.ArtistID = artistID.String
		refs = append(refs, ref)
	}
	return refs, nil
}

// GetDiscArtPath returns the first non-empty disc-art file for an album disc, or "" when none.
func (r *TrackRepo) GetDiscArtPath(ctx context.Context, albumID string, disc int) (string, error) {
	var p string
	err := r.db.QueryRowContext(ctx,
		`SELECT disc_art_path FROM media_file
		 WHERE album_id = ? AND disc_number = ? AND disc_art_path != ''
		 ORDER BY track_number, path LIMIT 1`, albumID, disc).Scan(&p)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return p, err
}

func (r *TrackRepo) GetTracksByArtistTitle(ctx context.Context, userID, artist, title string) ([]*TrackModel, error) {
	query := queryTracksByArtistTitleBase
	args := []any{userID, artist, userID}
	if title != "" {
		query += " AND t.title = ?"
		args = append(args, title)
	}
	query += " ORDER BY t.path ASC LIMIT 100"

	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("query tracks by artist/title: %w", err)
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

func (r *TrackRepo) GetTracksByAlbum(ctx context.Context, userID, albumID string) ([]*TrackModel, error) {
	stmt := ResolveStmt(r.db, r.stmtGetTracksByAlbum)
	rows, err := stmt.QueryContext(ctx, userID, albumID, userID)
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

func (r *TrackRepo) GetRandomSongs(ctx context.Context, userID string, size int, genre string, fromYear, toYear int, libraryID int) ([]*TrackModel, error) {
	query := queryGetTrackBase
	whereClauses := []string{"t.library_id" + userLibAccess}
	args := []any{userID, userID}

	if genre != "" {
		whereClauses = append(whereClauses, "t.genre = ?")
		args = append(args, genre)
	}
	if fromYear > 0 {
		whereClauses = append(whereClauses, "t.year >= ?")
		args = append(args, fromYear)
	}
	if toYear > 0 {
		whereClauses = append(whereClauses, "t.year <= ?")
		args = append(args, toYear)
	}
	if libraryID > 0 {
		whereClauses = append(whereClauses, "t.library_id = ?")
		args = append(args, libraryID)
	}

	query += " WHERE " + strings.Join(whereClauses, " AND ")
	query += " ORDER BY RANDOM() LIMIT ?"
	args = append(args, size)

	rows, err := r.db.QueryContext(ctx, query, args...)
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

func (r *TrackRepo) GetSongsByGenre(ctx context.Context, userID string, genre string, count, offset int) ([]*TrackModel, error) {
	return r.GetSongsByGenreInLibrary(ctx, userID, genre, count, offset, 0)
}

func (r *TrackRepo) GetSongsByGenreInLibrary(ctx context.Context, userID string, genre string, count, offset, libraryID int) ([]*TrackModel, error) {
	if offset < 0 {
		offset = 0
	}
	query := queryGetTrackBase + ` WHERE t.genre = ? AND t.library_id` + userLibAccess
	args := []any{userID, genre, userID}
	if libraryID > 0 {
		query += ` AND t.library_id = ?`
		args = append(args, libraryID)
	}
	query += ` ORDER BY t.sort_title ASC, t.id ASC LIMIT ? OFFSET ?`
	args = append(args, count, offset)

	rows, err := r.db.QueryContext(ctx, query, args...)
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

func (r *TrackRepo) scanTracks(ctx context.Context, query string, args ...any) ([]*TrackModel, error) {
	rows, err := r.db.QueryContext(ctx, query, args...)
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

func (r *TrackRepo) GetTracksByArtist(ctx context.Context, userID, artistID string, limit int) ([]*TrackModel, error) {
	query := queryGetTrackBase + ` WHERE t.artist_id = ? AND t.library_id` + userLibAccess + ` ORDER BY t.sort_title ASC, t.id ASC`
	args := []any{userID, artistID, userID}
	if limit > 0 {
		query += " LIMIT ?"
		args = append(args, limit)
	}
	return r.scanTracks(ctx, query, args...)
}

func (r *TrackRepo) GetArtistTracksAlbumOrder(ctx context.Context, userID, artistID string, limit int) ([]*TrackModel, error) {
	query := queryGetTrackBase + ` WHERE t.artist_id = ? AND t.library_id` + userLibAccess +
		` ORDER BY t.album ASC, t.disc_number ASC, t.track_number ASC, t.id ASC`
	args := []any{userID, artistID, userID}
	if limit > 0 {
		query += " LIMIT ?"
		args = append(args, limit)
	}
	return r.scanTracks(ctx, query, args...)
}

// GetTracksAssociatedWithArtist returns all visible tracks associated with an artist via
// primary artist_id, media_file_artists co-artist rows, album.album_artist_id, or album_artist text.
func (r *TrackRepo) GetTracksAssociatedWithArtist(ctx context.Context, userID, artistID, artistName string) ([]*TrackModel, error) {
	where := `(t.artist_id = ? OR EXISTS (SELECT 1 FROM media_file_artists mfa WHERE mfa.media_file_id = t.id AND mfa.artist_id = ?) OR EXISTS (SELECT 1 FROM album al WHERE al.id = t.album_id AND al.album_artist_id = ?)`
	args := []any{userID, artistID, artistID, artistID}
	if trimmed := strings.TrimSpace(artistName); trimmed != "" {
		where += ` OR LOWER(t.album_artist) LIKE ? ESCAPE '\'`
		args = append(args, "%"+escapeLikePattern(strings.ToLower(trimmed))+"%")
	}
	where += `) AND t.library_id` + userLibAccess
	args = append(args, userID)

	query := queryGetTrackBase + ` WHERE ` + where + ` ORDER BY t.album ASC, t.disc_number ASC, t.track_number ASC, t.id ASC`
	return r.scanTracks(ctx, query, args...)
}

// GetVisibleTracks lists every track the user can see, deterministic sort_title order, no cap.
func (r *TrackRepo) GetVisibleTracks(ctx context.Context, userID string) ([]*TrackModel, error) {
	query := queryGetTrackBase + ` WHERE t.library_id` + userLibAccess + ` ORDER BY t.sort_title ASC, t.id ASC`
	return r.scanTracks(ctx, query, userID, userID)
}

// GetVisibleTracksPage returns a SQL-paginated slice of tracks visible to the user,
// ordered deterministically by sort_title, id.
func (r *TrackRepo) GetVisibleTracksPage(ctx context.Context, userID string, limit, offset int) ([]*TrackModel, error) {
	return r.GetVisibleTracksPageInLibrary(ctx, userID, 0, limit, offset)
}

// GetVisibleTracksPageInLibrary returns a SQL-paginated slice of tracks visible to the user,
// optionally restricted to libraryID, ordered deterministically by sort_title, id.
func (r *TrackRepo) GetVisibleTracksPageInLibrary(ctx context.Context, userID string, libraryID, limit, offset int) ([]*TrackModel, error) {
	if limit <= 0 {
		return nil, nil
	}
	if offset < 0 {
		offset = 0
	}
	query := queryGetTrackBase + ` WHERE t.library_id` + userLibAccess
	args := []any{userID, userID}
	if libraryID > 0 {
		query += ` AND t.library_id = ?`
		args = append(args, libraryID)
	}
	query += ` ORDER BY t.sort_title ASC, t.id ASC LIMIT ? OFFSET ?`
	args = append(args, limit, offset)
	return r.scanTracks(ctx, query, args...)
}

func (r *TrackRepo) GetTracksByGenresExcludingArtist(ctx context.Context, userID string, genres []string, artistID string, limit int) ([]*TrackModel, error) {
	if len(genres) == 0 {
		return nil, nil
	}
	seen := make(map[string]struct{}, len(genres))
	uniq := make([]string, 0, len(genres))
	for _, g := range genres {
		if _, ok := seen[g]; !ok {
			seen[g] = struct{}{}
			uniq = append(uniq, g)
		}
	}
	var out []*TrackModel
	for start := 0; start < len(uniq); start += idBatchSize {
		end := min(start+idBatchSize, len(uniq))
		chunk := uniq[start:end]
		ph := make([]string, len(chunk))
		args := make([]any, 0, len(chunk)+4)
		args = append(args, userID)
		for i, g := range chunk {
			ph[i] = "?"
			args = append(args, g)
		}
		query := queryGetTrackBase + ` WHERE t.genre IN (` + strings.Join(ph, ",") + `) AND t.artist_id <> ? AND t.library_id` + userLibAccess + ` ORDER BY t.sort_title ASC, t.id ASC`
		args = append(args, artistID, userID)
		if limit > 0 {
			query += " LIMIT ?"
			args = append(args, limit)
		}
		batch, err := r.scanTracks(ctx, query, args...)
		if err != nil {
			return nil, err
		}
		out = append(out, batch...)
	}
	if len(uniq) > idBatchSize {
		sort.Slice(out, func(i, j int) bool {
			if out[i].SortTitle != out[j].SortTitle {
				return out[i].SortTitle < out[j].SortTitle
			}
			return out[i].ID < out[j].ID
		})
		if limit > 0 && len(out) > limit {
			out = out[:limit]
		}
	}
	return out, nil
}

func (r *TrackRepo) CreateTrack(ctx context.Context, t *TrackModel) error {
	stmt := ResolveStmt(r.db, r.stmtCreateTrack)
	now := time.Now()
	if !t.CreatedAt.Valid {
		t.CreatedAt = sql.NullTime{Time: now, Valid: true}
	}
	t.UpdatedAt = sql.NullTime{Time: now, Valid: true}
	lyrics := t.Lyrics
	if len(lyrics) == 0 {
		lyrics = []byte("[]")
	}

	_, err := stmt.ExecContext(ctx,
		t.ID, t.LibraryID, t.FolderID, t.Path, t.EmbedArtPath, t.Size, t.Suffix, t.BirthTime,
		t.Duration, t.BitRate, t.SampleRate, t.Channels, t.BitDepth, t.BPM,
		t.RGAlbumGain, t.RGAlbumPeak, t.RGTrackGain, t.RGTrackPeak, t.RGBaseGain, t.RGFallbackGain,
		t.Title, t.Album, t.Artist, t.ArtistID, t.AlbumArtist, t.AlbumID, t.Genre, t.Year,
		t.GenresJSON, t.ArtistsJSON, t.AlbumArtistsJSON, t.ContributorsJSON, t.MoodsJSON, t.ISRCJSON,
		t.TrackNumber, t.DiscNumber, t.OrderTitle, t.SortTitle, t.SortName, lyrics, t.Comment,
		t.MusicBrainzRecordingID, t.MusicBrainzTrackID, t.ExplicitStatus,
		t.DisplayArtist, t.DisplayAlbumArtist, t.DisplayComposer,
		t.CreatedAt, t.UpdatedAt, t.PlayedAt,
	)
	return err
}

func (r *TrackRepo) IsTrackID(ctx context.Context, id string) (bool, error) {
	var dummy int
	err := r.db.QueryRowContext(ctx, "SELECT 1 FROM media_file WHERE id = ?", id).Scan(&dummy)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// PlaylistTrackCandidate holds lightweight fields used to match external playlist entries.
type PlaylistTrackCandidate struct {
	ID          string
	Path        string
	LibraryPath string
	Artist      string
	Title       string
}

// ListPlaylistTrackCandidates lists tracks accessible to userID ordered deterministically by path and id.
func (r *TrackRepo) ListPlaylistTrackCandidates(ctx context.Context, userID string) ([]PlaylistTrackCandidate, error) {
	const query = `
		SELECT t.id, t.path, COALESCE(lib.path, ''), t.artist, t.title
		FROM media_file t
		LEFT JOIN library lib ON lib.id = t.library_id
		WHERE t.library_id` + userLibAccess + `
		ORDER BY t.path ASC, t.id ASC`

	rows, err := r.db.QueryContext(ctx, query, userID)
	if err != nil {
		return nil, fmt.Errorf("list playlist track candidates: %w", err)
	}
	defer func() {
		_ = rows.Close()
	}()

	var out []PlaylistTrackCandidate
	for rows.Next() {
		var c PlaylistTrackCandidate
		if err := rows.Scan(&c.ID, &c.Path, &c.LibraryPath, &c.Artist, &c.Title); err != nil {
			return nil, fmt.Errorf("scan playlist track candidate: %w", err)
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// DecadeStat holds a decade (e.g. 1990, 2000) and the number of visible tracks in that decade.
type DecadeStat struct {
	Decade int
	Count  int
}

// CountVisibleTracks returns the total number of tracks visible to userID.
func (r *TrackRepo) CountVisibleTracks(ctx context.Context, userID string) (int, error) {
	var total int
	err := r.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM media_file WHERE library_id`+userLibAccess,
		userID,
	).Scan(&total)
	if err != nil {
		return 0, fmt.Errorf("count visible tracks: %w", err)
	}
	return total, nil
}

// GetTracksByRecordingMBIDs returns visible tracks whose MusicBrainz recording ID is in mbids.
func (r *TrackRepo) GetTracksByRecordingMBIDs(ctx context.Context, userID string, mbids []string) ([]*TrackModel, error) {
	if len(mbids) == 0 {
		return nil, nil
	}
	seen := make(map[string]struct{}, len(mbids))
	uniq := make([]string, 0, len(mbids))
	for _, id := range mbids {
		if id = strings.TrimSpace(id); id != "" {
			if _, ok := seen[id]; !ok {
				seen[id] = struct{}{}
				uniq = append(uniq, id)
			}
		}
	}
	if len(uniq) == 0 {
		return nil, nil
	}
	var out []*TrackModel
	for start := 0; start < len(uniq); start += idBatchSize {
		end := min(start+idBatchSize, len(uniq))
		chunk := uniq[start:end]
		ph := make([]string, len(chunk))
		args := make([]any, 0, len(chunk)+2)
		args = append(args, userID)
		for i, id := range chunk {
			ph[i] = "?"
			args = append(args, id)
		}
		args = append(args, userID)
		query := queryGetTrackBase + ` WHERE t.mbz_recording_id IN (` + strings.Join(ph, ",") + `) AND t.library_id` + userLibAccess + ` ORDER BY t.id ASC`
		batch, err := r.scanTracks(ctx, query, args...)
		if err != nil {
			return nil, err
		}
		out = append(out, batch...)
	}
	if len(uniq) > idBatchSize && len(out) > 1 {
		sort.Slice(out, func(i, j int) bool {
			return out[i].ID < out[j].ID
		})
	}
	return out, nil
}

// GetTracksByLowerTitles returns visible tracks matching any lowercase title in lowerTitles.
func (r *TrackRepo) GetTracksByLowerTitles(ctx context.Context, userID string, lowerTitles []string, limit int) ([]*TrackModel, error) {
	if len(lowerTitles) == 0 {
		return nil, nil
	}
	seen := make(map[string]struct{}, len(lowerTitles))
	uniq := make([]string, 0, len(lowerTitles))
	for _, title := range lowerTitles {
		if title = strings.ToLower(strings.TrimSpace(title)); title != "" {
			if _, ok := seen[title]; !ok {
				seen[title] = struct{}{}
				uniq = append(uniq, title)
			}
		}
	}
	if len(uniq) == 0 {
		return nil, nil
	}
	if len(uniq) > 200 {
		uniq = uniq[:200]
	}
	ph := make([]string, len(uniq))
	args := make([]any, 0, len(uniq)+3)
	args = append(args, userID)
	for i, title := range uniq {
		ph[i] = "?"
		args = append(args, title)
	}
	args = append(args, userID)
	query := queryGetTrackBase + ` WHERE LOWER(t.title) IN (` + strings.Join(ph, ",") + `) AND t.library_id` + userLibAccess + ` ORDER BY t.id ASC`
	if limit > 0 {
		query += ` LIMIT ?`
		args = append(args, limit)
	}
	return r.scanTracks(ctx, query, args...)
}

// GetSimilarTrackCandidates fetches a bounded candidate pool of visible tracks sharing at least
// one similarity signal (genre, artist, album, BPM window, year window, or user interaction)
// with anchor, avoiding a full-catalog scan.
func (r *TrackRepo) GetSimilarTrackCandidates(ctx context.Context, userID string, anchor *TrackModel, limit int) ([]*TrackModel, error) {
	if anchor == nil || limit <= 0 {
		return nil, nil
	}
	var conds []string
	args := []any{userID, anchor.ID, userID}

	if g := strings.TrimSpace(anchor.Genre); g != "" {
		conds = append(conds, `LOWER(t.genre) = ?`)
		args = append(args, strings.ToLower(g))
	}
	if anchor.ArtistID.Valid && anchor.ArtistID.String != "" {
		conds = append(conds, `t.artist_id = ?`)
		args = append(args, anchor.ArtistID.String)
	}
	if anchor.AlbumID.Valid && anchor.AlbumID.String != "" {
		conds = append(conds, `t.album_id = ?`)
		args = append(args, anchor.AlbumID.String)
	}
	if anchor.BPM > 0 {
		conds = append(conds, `(t.bpm BETWEEN ? AND ?)`)
		args = append(args, anchor.BPM-20, anchor.BPM+20)
	}
	if anchor.Year > 0 {
		conds = append(conds, `(t.year BETWEEN ? AND ?)`)
		args = append(args, anchor.Year-15, anchor.Year+15)
	}
	if anchor.StarredAt.Valid {
		conds = append(conds, `s.starred_at IS NOT NULL`)
	}
	if anchor.UserRating > 0 {
		minR := anchor.UserRating - 2
		if minR < 1 {
			minR = 1
		}
		maxR := anchor.UserRating + 2
		if maxR > 5 {
			maxR = 5
		}
		conds = append(conds, `(s.rating BETWEEN ? AND ?)`)
		args = append(args, minR, maxR)
	}
	if anchor.PlayCount > 0 {
		conds = append(conds, `s.play_count > 0`)
	}

	query := queryGetTrackBase + ` WHERE t.id <> ? AND t.library_id` + userLibAccess
	if len(conds) > 0 {
		query += ` AND (` + strings.Join(conds, ` OR `) + `)`
	}
	query += ` ORDER BY t.sort_title ASC, t.id ASC LIMIT ?`
	args = append(args, limit)
	return r.scanTracks(ctx, query, args...)
}

// GetStarredTracksBounded returns up to limit starred visible tracks ordered by starred_at DESC, id ASC.
func (r *TrackRepo) GetStarredTracksBounded(ctx context.Context, userID string, limit int) ([]*TrackModel, error) {
	if limit <= 0 {
		return nil, nil
	}
	query := queryGetTrackBase + `
		WHERE s.starred_at IS NOT NULL
		  AND t.library_id` + userLibAccess + `
		ORDER BY s.starred_at DESC, t.id ASC
		LIMIT ?`
	return r.scanTracks(ctx, query, userID, userID, limit)
}

// GetRecentlyPlayedTracks returns up to limit visible tracks with a play_date, newest first.
func (r *TrackRepo) GetRecentlyPlayedTracks(ctx context.Context, userID string, limit int) ([]*TrackModel, error) {
	if limit <= 0 {
		return nil, nil
	}
	query := queryGetTrackBase + `
		WHERE s.play_date IS NOT NULL
		  AND t.library_id` + userLibAccess + `
		ORDER BY s.play_date DESC, t.id ASC
		LIMIT ?`
	return r.scanTracks(ctx, query, userID, userID, limit)
}

// GetForgottenFavoriteTracks returns visible tracks played before cutoff that the user liked or played repeatedly.
func (r *TrackRepo) GetForgottenFavoriteTracks(ctx context.Context, userID string, cutoff time.Time, limit int) ([]*TrackModel, error) {
	if limit <= 0 {
		return nil, nil
	}
	query := queryGetTrackBase + `
		WHERE s.play_date IS NOT NULL
		  AND s.play_date < ?
		  AND (IFNULL(s.play_count, 0) >= 2 OR s.starred_at IS NOT NULL OR IFNULL(s.rating, 0) >= 4)
		  AND t.library_id` + userLibAccess + `
		ORDER BY s.play_date ASC, s.play_count DESC, t.id ASC
		LIMIT ?`
	return r.scanTracks(ctx, query, userID, cutoff, userID, limit)
}

// GetUnplayedTracks returns up to limit visible tracks that userID has never played.
func (r *TrackRepo) GetUnplayedTracks(ctx context.Context, userID string, limit int) ([]*TrackModel, error) {
	if limit <= 0 {
		return nil, nil
	}
	query := queryGetTrackBase + `
		WHERE (s.play_count IS NULL OR s.play_count = 0)
		  AND t.library_id` + userLibAccess + `
		ORDER BY t.sort_title ASC, t.id ASC
		LIMIT ?`
	return r.scanTracks(ctx, query, userID, userID, limit)
}

// GetRecentlyAddedTracks returns up to limit newest visible tracks by created_at DESC, id ASC.
func (r *TrackRepo) GetRecentlyAddedTracks(ctx context.Context, userID string, limit int) ([]*TrackModel, error) {
	if limit <= 0 {
		return nil, nil
	}
	query := queryGetTrackBase + `
		WHERE t.created_at IS NOT NULL
		  AND t.library_id` + userLibAccess + `
		ORDER BY t.created_at DESC, t.id ASC
		LIMIT ?`
	return r.scanTracks(ctx, query, userID, userID, limit)
}

// GetDecadeStats returns visible track counts grouped by decade between 1900 and maxYear.
func (r *TrackRepo) GetDecadeStats(ctx context.Context, userID string, maxYear int) ([]DecadeStat, error) {
	query := `
		SELECT (year / 10) * 10, COUNT(*)
		FROM media_file
		WHERE library_id` + userLibAccess + `
		  AND year >= 1900 AND year <= ?
		GROUP BY (year / 10) * 10
		ORDER BY (year / 10) * 10 ASC`
	rows, err := r.db.QueryContext(ctx, query, userID, maxYear)
	if err != nil {
		return nil, fmt.Errorf("get decade stats: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []DecadeStat
	for rows.Next() {
		var d DecadeStat
		if err := rows.Scan(&d.Decade, &d.Count); err != nil {
			return nil, fmt.Errorf("scan decade stat: %w", err)
		}
		out = append(out, d)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// GetTracksByYearRange returns up to limit visible tracks with minYear <= year <= maxYear.
func (r *TrackRepo) GetTracksByYearRange(ctx context.Context, userID string, minYear, maxYear, limit int) ([]*TrackModel, error) {
	if limit <= 0 {
		return nil, nil
	}
	query := queryGetTrackBase + `
		WHERE t.year >= ? AND t.year <= ?
		  AND t.library_id` + userLibAccess + `
		ORDER BY t.sort_title ASC, t.id ASC
		LIMIT ?`
	return r.scanTracks(ctx, query, userID, minYear, maxYear, userID, limit)
}

// GetTracksWithMoods returns up to limit visible tracks that have at least one mood tag.
func (r *TrackRepo) GetTracksWithMoods(ctx context.Context, userID string, limit int) ([]*TrackModel, error) {
	if limit <= 0 {
		return nil, nil
	}
	query := queryGetTrackBase + `
		WHERE t.moods_json IS NOT NULL
		  AND TRIM(CAST(t.moods_json AS TEXT)) NOT IN ('', '[]', 'null')
		  AND t.library_id` + userLibAccess + `
		ORDER BY t.sort_title ASC, t.id ASC
		LIMIT ?`
	return r.scanTracks(ctx, query, userID, userID, limit)
}
