package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/ctag07/Lyra/internal/types"
)

// ScannerRepo owns the M1 scanner's write path (docs/milestones/
// m1-scanner.md): the `scan` progress row, the `scan_file` manifest,
// and the scanner's upserts into library/folder/artist/album/media_file.
// The M0 read repos stay untouched; FTS5 is maintained by the 007
// triggers on artist/album/media_file changes.
//
// All upserts are idempotent by stable ID (sha256 of a namespaced key),
// so a rescan updates in place instead of delete+re-add.
const (
	// --- scan progress ---
	queryInsertScanRow      = `INSERT INTO scan (started_at, status, phase, total, processed, errors_json) VALUES (?, 'scanning', 'walk', 0, 0, '[]')`
	queryScanRow            = `SELECT id, started_at, finished_at, status, phase, total, processed, errors_json FROM scan WHERE id = ?`
	queryLatestScanRow      = `SELECT id, started_at, finished_at, status, phase, total, processed, errors_json FROM scan ORDER BY id DESC LIMIT 1`
	queryInterruptOrphans   = `UPDATE scan SET status = 'interrupted', finished_at = ? WHERE status = 'scanning'`
	queryInterruptScan      = `UPDATE scan SET status = 'interrupted', finished_at = ? WHERE id = ? AND status = 'scanning'`
	queryScanWalkDone       = `UPDATE scan SET phase = 'parse', total = ? WHERE id = ?`
	queryScanBumpProcessed  = `UPDATE scan SET processed = processed + ? WHERE id = ?`
	queryScanSetErrors      = `UPDATE scan SET errors_json = ? WHERE id = ?`
	queryScanComplete       = `UPDATE scan SET status = 'complete', phase = 'done', finished_at = ? WHERE id = ?`

	// --- scan_file manifest ---
	queryDeleteAllScanFiles = `DELETE FROM scan_file`
	queryScanFileUpsert     = `INSERT INTO scan_file (path, type, mtime, size) VALUES (?, ?, ?, ?) ON CONFLICT(path) DO UPDATE SET type = excluded.type, mtime = excluded.mtime, size = excluded.size`
	queryScanFileSetMedia   = `UPDATE scan_file SET media_file_id = ? WHERE path = ?`

	// --- library ---
	queryLibraryUpsert = `
		INSERT INTO library (name, path, created_at, updated_at) VALUES (?, ?, ?, ?)
		ON CONFLICT(path) DO UPDATE SET name = excluded.name, updated_at = excluded.updated_at
		RETURNING id`
	queryLibraryFlagScanning = `UPDATE library SET full_scan_in_progress = 1, updated_at = ? WHERE id = ?`
	queryLibraryResetFlags   = `UPDATE library SET full_scan_in_progress = 0, updated_at = ? WHERE full_scan_in_progress = 1`
	queryLibraryStatsSet = `
		UPDATE library SET last_scan_at = ?, full_scan_in_progress = ?,
		total_songs = ?, total_albums = ?, total_artists = ?, total_size = ?, total_duration = ?, updated_at = ?
		WHERE id = ?`

	// --- folder ---
	queryFolderUpsert = `
		INSERT INTO folder (id, library_id, parent_id, name, num_audio_files, modified_at, created_at)
		VALUES (?, ?, ?, ?, 0, ?, ?)
		ON CONFLICT(id) DO UPDATE SET num_audio_files = 0, modified_at = excluded.modified_at`
	queryFolderSetCount = `UPDATE folder SET num_audio_files = ?, modified_at = ? WHERE id = ?`

	// --- artist ---
	queryArtistUpsert = `
		INSERT INTO artist (
			id, name, full_text, biography, small_image_url, medium_image_url, large_image_url, external_url,
			order_artist_name, sort_artist_name, mbz_artist_id, missing, similar_artists,
			external_info_updated_at, created_at, updated_at
		) VALUES (?, ?, '', '', '', '', '', '', ?, ?, '', 0, '[]', NULL, ?, ?)
		ON CONFLICT(id) DO UPDATE SET sort_artist_name = excluded.sort_artist_name, updated_at = excluded.updated_at`

	// --- album ---
	queryAlbumCreate = `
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
		) VALUES (?, ?, ?, '', '', '', ?, NULL, '[]', '', 0, 0, '', '', ?, ?, NULL, '', 0, '', '[]', '[]', '[]', '[]', '', '', '', '', 0, 0, 0, 0, 0, '', ?, '', '', '', '[]')
		ON CONFLICT(id) DO NOTHING`
	queryAlbumFinalize = `
		UPDATE album SET
			name = ?, album_artist = ?, album_artist_id = ?, artists_json = ?, display_artist = ?,
			min_year = ?, max_year = ?, embed_art_path = ?, compilation = ?,
			genre = ?, genres_json = ?, moods_json = ?,
			song_count = ?, duration = ?, size = ?,
			order_album_name = ?, order_album_artist_name = ?, sort_album_name = ?, sort_album_artist_name = ?,
			updated_at = ?
		WHERE id = ?`

	// --- track ---
	queryTrackUpsert = `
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
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			library_id = excluded.library_id, folder_id = excluded.folder_id,
			embed_art_path = excluded.embed_art_path, size = excluded.size, suffix = excluded.suffix,
			birth_time = excluded.birth_time,
			duration = excluded.duration, bit_rate = excluded.bit_rate, sample_rate = excluded.sample_rate,
			channels = excluded.channels, bit_depth = excluded.bit_depth, bpm = excluded.bpm,
			rg_album_gain = excluded.rg_album_gain, rg_album_peak = excluded.rg_album_peak,
			rg_track_gain = excluded.rg_track_gain, rg_track_peak = excluded.rg_track_peak,
			rg_base_gain = excluded.rg_base_gain, rg_fallback_gain = excluded.rg_fallback_gain,
			title = excluded.title, album = excluded.album, artist = excluded.artist,
			artist_id = excluded.artist_id, album_artist = excluded.album_artist, album_id = excluded.album_id,
			genre = excluded.genre, year = excluded.year,
			genres_json = excluded.genres_json, artists_json = excluded.artists_json,
			album_artists_json = excluded.album_artists_json, contributors_json = excluded.contributors_json,
			moods_json = excluded.moods_json, isrc_json = excluded.isrc_json,
			track_number = excluded.track_number, disc_number = excluded.disc_number,
			order_title = excluded.order_title, sort_title = excluded.sort_title, sort_name = excluded.sort_name,
			lyrics = excluded.lyrics, comment = excluded.comment,
			mbz_recording_id = excluded.mbz_recording_id, mbz_track_id = excluded.mbz_track_id,
			explicit_status = excluded.explicit_status,
			display_artist = excluded.display_artist, display_album_artist = excluded.display_album_artist,
			display_composer = excluded.display_composer,
			updated_at = excluded.updated_at`
	queryMediaFileArtistsClear = `DELETE FROM media_file_artists WHERE media_file_id = ?`
	queryMediaFileArtistAdd    = `INSERT OR IGNORE INTO media_file_artists (media_file_id, artist_id, role) VALUES (?, ?, ?)`
	queryTrackPaths            = `SELECT id, path FROM media_file`
	queryTrackDelete           = `DELETE FROM media_file WHERE id = ?`

	// --- stats (finalize) ---
	queryMediaStats       = `SELECT COUNT(*), COALESCE(SUM(size), 0), COALESCE(SUM(duration), 0) FROM media_file`
	queryLibraryAlbums    = `SELECT COUNT(*) FROM album WHERE library_id = ?`
	queryLibraryArtists   = `SELECT COUNT(DISTINCT t.artist_id) FROM media_file t WHERE t.artist_id IS NOT NULL`
	queryCountMediaFiles  = `SELECT COUNT(*) FROM media_file`
	queryMaxLibraryScanAt = `SELECT MAX(last_scan_at) FROM library`

	// --- orphan cleanup (full-scan deletion, m1-scanner.md §3.4) ---
	queryDeleteOrphanAlbums = `
		DELETE FROM album WHERE id NOT IN (
			SELECT DISTINCT album_id FROM media_file WHERE album_id IS NOT NULL
		)`
	queryDeleteOrphanArtists = `
		DELETE FROM artist WHERE id NOT IN (
			SELECT DISTINCT artist_id FROM media_file WHERE artist_id IS NOT NULL
		) AND id NOT IN (SELECT artist_id FROM album_artists)
			AND id NOT IN (SELECT artist_id FROM media_file_artists)`

	// --- finalize (per-album aggregates) ---
	queryAlbumAgg = `
		SELECT album_id, COUNT(*), COALESCE(SUM(duration), 0), COALESCE(SUM(size), 0),
			MIN(CASE WHEN year > 0 THEN year END), MAX(CASE WHEN year > 0 THEN year END)
		FROM media_file WHERE album_id IS NOT NULL GROUP BY album_id`
	queryAlbumArtistModes = `
		SELECT album_id, album_artist, COUNT(*) AS c
		FROM media_file WHERE album_id IS NOT NULL AND album_artist != ''
		GROUP BY album_id, album_artist`
	// queryAlbumMainArtists lists the distinct main (role='') track artists
	// per album. An album with more than one of these is a compilation.
	queryAlbumMainArtists = `
		SELECT m.album_id, a.name, COUNT(*) AS c
		FROM media_file m
		JOIN media_file_artists mfa ON mfa.media_file_id = m.id AND mfa.role = ''
		JOIN artist a ON a.id = mfa.artist_id
		WHERE m.album_id IS NOT NULL
		GROUP BY m.album_id, a.name`
	queryAlbumGenreModes = `
		SELECT album_id, genre, COUNT(*) AS c
		FROM media_file WHERE album_id IS NOT NULL AND genre != ''
		GROUP BY album_id, genre`
	queryAlbumMoods = `
		SELECT album_id, moods_json FROM media_file
		WHERE album_id IS NOT NULL AND moods_json != '[]'`
	queryAlbumArtTracks = `
		SELECT album_id, track_number, path, embed_art_path FROM media_file
		WHERE album_id IS NOT NULL AND embed_art_path != ''
		ORDER BY album_id, track_number, path`
	queryFirstArtByArtist = `
		SELECT embed_art_path FROM media_file
		WHERE artist_id = ? AND embed_art_path != ''
		ORDER BY path LIMIT 1`
	queryArtistSetCover = `UPDATE artist SET large_image_url = ?, updated_at = ? WHERE id = ?`
	queryListArtistIDs  = `SELECT id FROM artist`
)

// ScanRecord is one row of the `scan` progress table.
type ScanRecord struct {
	ID         int
	StartedAt  time.Time
	FinishedAt sql.NullTime
	Status     string
	Phase      string
	Total      int
	Processed  int
	ErrorsJSON []byte
}

// ScanFileRow is one manifest row.
type ScanFileRow struct {
	Path  string
	Type  string
	Mtime int64
	Size  int64
}

// ArtistRole is one media_file_artists / album_artists row.
type ArtistRole struct {
	ArtistID string
	Role     string // '' = main artist
}

type ScannerRepo struct {
	db DBExecutor

	stmtInsertScanRow      *sql.Stmt
	stmtScanRow            *sql.Stmt
	stmtLatestScanRow      *sql.Stmt
	stmtInterruptOrphans   *sql.Stmt
	stmtInterruptScan      *sql.Stmt
	stmtScanWalkDone       *sql.Stmt
	stmtScanBumpProcessed  *sql.Stmt
	stmtScanSetErrors      *sql.Stmt
	stmtScanComplete       *sql.Stmt
	stmtDeleteAllScanFiles *sql.Stmt
	stmtScanFileUpsert     *sql.Stmt
	stmtScanFileSetMedia   *sql.Stmt
	stmtLibraryUpsert      *sql.Stmt
	stmtLibraryFlag        *sql.Stmt
	stmtLibraryResetFlags  *sql.Stmt
	stmtLibraryStatsSet    *sql.Stmt
	stmtFolderUpsert       *sql.Stmt
	stmtFolderSetCount     *sql.Stmt
	stmtArtistUpsert       *sql.Stmt
	stmtAlbumCreate        *sql.Stmt
	stmtAlbumFinalize      *sql.Stmt
	stmtTrackUpsert        *sql.Stmt
	stmtMFArtistsClear     *sql.Stmt
	stmtMFArtistAdd        *sql.Stmt
	stmtTrackPaths         *sql.Stmt
	stmtTrackDelete        *sql.Stmt
	stmtMediaStats         *sql.Stmt
	stmtLibraryAlbums      *sql.Stmt
	stmtLibraryArtists     *sql.Stmt
	stmtCountMediaFiles    *sql.Stmt

	stmtDeleteOrphanAlbums  *sql.Stmt
	stmtDeleteOrphanArtists *sql.Stmt
	stmtAlbumAgg            *sql.Stmt
	stmtAlbumArtistModes    *sql.Stmt
	stmtAlbumMainArtists    *sql.Stmt
	stmtAlbumGenreModes     *sql.Stmt
	stmtAlbumMoods          *sql.Stmt
	stmtAlbumArtTracks      *sql.Stmt
	stmtFirstArtByArtist    *sql.Stmt
	stmtMaxLibraryScanAt    *sql.Stmt
	stmtArtistSetCover      *sql.Stmt
	stmtListArtistIDs       *sql.Stmt
}

func NewScannerRepo(db DBExecutor) (*ScannerRepo, error) {
	r := &ScannerRepo{db: db}
	var err error

	prep := func(query string) (*sql.Stmt, error) {
		return db.PrepareContext(context.Background(), query)
	}

	if r.stmtInsertScanRow, err = prep(queryInsertScanRow); err != nil {
		return nil, fmt.Errorf("prepare insert scan row: %w", err)
	}
	if r.stmtScanRow, err = prep(queryScanRow); err != nil {
		return nil, fmt.Errorf("prepare scan row: %w", err)
	}
	if r.stmtLatestScanRow, err = prep(queryLatestScanRow); err != nil {
		return nil, fmt.Errorf("prepare latest scan row: %w", err)
	}
	if r.stmtInterruptOrphans, err = prep(queryInterruptOrphans); err != nil {
		return nil, fmt.Errorf("prepare interrupt orphans: %w", err)
	}
	if r.stmtInterruptScan, err = prep(queryInterruptScan); err != nil {
		return nil, fmt.Errorf("prepare interrupt scan: %w", err)
	}
	if r.stmtScanWalkDone, err = prep(queryScanWalkDone); err != nil {
		return nil, fmt.Errorf("prepare scan walk done: %w", err)
	}
	if r.stmtScanBumpProcessed, err = prep(queryScanBumpProcessed); err != nil {
		return nil, fmt.Errorf("prepare scan bump processed: %w", err)
	}
	if r.stmtScanSetErrors, err = prep(queryScanSetErrors); err != nil {
		return nil, fmt.Errorf("prepare scan set errors: %w", err)
	}
	if r.stmtScanComplete, err = prep(queryScanComplete); err != nil {
		return nil, fmt.Errorf("prepare scan complete: %w", err)
	}
	if r.stmtDeleteAllScanFiles, err = prep(queryDeleteAllScanFiles); err != nil {
		return nil, fmt.Errorf("prepare delete scan files: %w", err)
	}
	if r.stmtScanFileUpsert, err = prep(queryScanFileUpsert); err != nil {
		return nil, fmt.Errorf("prepare scan file upsert: %w", err)
	}
	if r.stmtScanFileSetMedia, err = prep(queryScanFileSetMedia); err != nil {
		return nil, fmt.Errorf("prepare scan file set media: %w", err)
	}
	if r.stmtLibraryUpsert, err = prep(queryLibraryUpsert); err != nil {
		return nil, fmt.Errorf("prepare library upsert: %w", err)
	}
	if r.stmtLibraryFlag, err = prep(queryLibraryFlagScanning); err != nil {
		return nil, fmt.Errorf("prepare library flag: %w", err)
	}
	if r.stmtLibraryResetFlags, err = prep(queryLibraryResetFlags); err != nil {
		return nil, fmt.Errorf("prepare library reset flags: %w", err)
	}
	if r.stmtLibraryStatsSet, err = prep(queryLibraryStatsSet); err != nil {
		return nil, fmt.Errorf("prepare library stats set: %w", err)
	}
	if r.stmtFolderUpsert, err = prep(queryFolderUpsert); err != nil {
		return nil, fmt.Errorf("prepare folder upsert: %w", err)
	}
	if r.stmtFolderSetCount, err = prep(queryFolderSetCount); err != nil {
		return nil, fmt.Errorf("prepare folder set count: %w", err)
	}
	if r.stmtArtistUpsert, err = prep(queryArtistUpsert); err != nil {
		return nil, fmt.Errorf("prepare artist upsert: %w", err)
	}
	if r.stmtAlbumCreate, err = prep(queryAlbumCreate); err != nil {
		return nil, fmt.Errorf("prepare album create: %w", err)
	}
	if r.stmtAlbumFinalize, err = prep(queryAlbumFinalize); err != nil {
		return nil, fmt.Errorf("prepare album finalize: %w", err)
	}
	if r.stmtTrackUpsert, err = prep(queryTrackUpsert); err != nil {
		return nil, fmt.Errorf("prepare track upsert: %w", err)
	}
	if r.stmtMFArtistsClear, err = prep(queryMediaFileArtistsClear); err != nil {
		return nil, fmt.Errorf("prepare mf artists clear: %w", err)
	}
	if r.stmtMFArtistAdd, err = prep(queryMediaFileArtistAdd); err != nil {
		return nil, fmt.Errorf("prepare mf artist add: %w", err)
	}
	if r.stmtTrackPaths, err = prep(queryTrackPaths); err != nil {
		return nil, fmt.Errorf("prepare track paths: %w", err)
	}
	if r.stmtTrackDelete, err = prep(queryTrackDelete); err != nil {
		return nil, fmt.Errorf("prepare track delete: %w", err)
	}
	if r.stmtMediaStats, err = prep(queryMediaStats); err != nil {
		return nil, fmt.Errorf("prepare media stats: %w", err)
	}
	if r.stmtLibraryAlbums, err = prep(queryLibraryAlbums); err != nil {
		return nil, fmt.Errorf("prepare library albums: %w", err)
	}
	if r.stmtLibraryArtists, err = prep(queryLibraryArtists); err != nil {
		return nil, fmt.Errorf("prepare library artists: %w", err)
	}
	if r.stmtCountMediaFiles, err = prep(queryCountMediaFiles); err != nil {
		return nil, fmt.Errorf("prepare count media files: %w", err)
	}
	if r.stmtDeleteOrphanAlbums, err = prep(queryDeleteOrphanAlbums); err != nil {
		return nil, fmt.Errorf("prepare delete orphan albums: %w", err)
	}
	if r.stmtDeleteOrphanArtists, err = prep(queryDeleteOrphanArtists); err != nil {
		return nil, fmt.Errorf("prepare delete orphan artists: %w", err)
	}
	if r.stmtAlbumAgg, err = prep(queryAlbumAgg); err != nil {
		return nil, fmt.Errorf("prepare album agg: %w", err)
	}
	if r.stmtAlbumArtistModes, err = prep(queryAlbumArtistModes); err != nil {
		return nil, fmt.Errorf("prepare album artist modes: %w", err)
	}
	if r.stmtAlbumMainArtists, err = prep(queryAlbumMainArtists); err != nil {
		return nil, fmt.Errorf("prepare album main artists: %w", err)
	}
	if r.stmtAlbumGenreModes, err = prep(queryAlbumGenreModes); err != nil {
		return nil, fmt.Errorf("prepare album genre modes: %w", err)
	}
	if r.stmtAlbumMoods, err = prep(queryAlbumMoods); err != nil {
		return nil, fmt.Errorf("prepare album moods: %w", err)
	}
	if r.stmtAlbumArtTracks, err = prep(queryAlbumArtTracks); err != nil {
		return nil, fmt.Errorf("prepare album art tracks: %w", err)
	}
	if r.stmtFirstArtByArtist, err = prep(queryFirstArtByArtist); err != nil {
		return nil, fmt.Errorf("prepare first art by artist: %w", err)
	}
	if r.stmtMaxLibraryScanAt, err = prep(queryMaxLibraryScanAt); err != nil {
		return nil, fmt.Errorf("prepare max library scan at: %w", err)
	}
	if r.stmtArtistSetCover, err = prep(queryArtistSetCover); err != nil {
		return nil, fmt.Errorf("prepare artist set cover: %w", err)
	}
	if r.stmtListArtistIDs, err = prep(queryListArtistIDs); err != nil {
		return nil, fmt.Errorf("prepare list artist ids: %w", err)
	}

	return r, nil
}

func (r *ScannerRepo) Copy(db DBExecutor) *ScannerRepo {
	return &ScannerRepo{
		db:                    db,
		stmtInsertScanRow:     r.stmtInsertScanRow,
		stmtScanRow:           r.stmtScanRow,
		stmtLatestScanRow:     r.stmtLatestScanRow,
		stmtInterruptOrphans:  r.stmtInterruptOrphans,
		stmtInterruptScan:     r.stmtInterruptScan,
		stmtScanWalkDone:      r.stmtScanWalkDone,
		stmtScanBumpProcessed: r.stmtScanBumpProcessed,
		stmtScanSetErrors:     r.stmtScanSetErrors,
		stmtScanComplete:      r.stmtScanComplete,
		stmtDeleteAllScanFiles: r.stmtDeleteAllScanFiles,
		stmtScanFileUpsert:    r.stmtScanFileUpsert,
		stmtScanFileSetMedia:  r.stmtScanFileSetMedia,
		stmtLibraryUpsert:     r.stmtLibraryUpsert,
		stmtLibraryFlag:       r.stmtLibraryFlag,
		stmtLibraryResetFlags: r.stmtLibraryResetFlags,
		stmtLibraryStatsSet:   r.stmtLibraryStatsSet,
		stmtFolderUpsert:      r.stmtFolderUpsert,
		stmtFolderSetCount:    r.stmtFolderSetCount,
		stmtArtistUpsert:      r.stmtArtistUpsert,
		stmtAlbumCreate:       r.stmtAlbumCreate,
		stmtAlbumFinalize:     r.stmtAlbumFinalize,
		stmtTrackUpsert:       r.stmtTrackUpsert,
		stmtMFArtistsClear:    r.stmtMFArtistsClear,
		stmtMFArtistAdd:       r.stmtMFArtistAdd,
		stmtTrackPaths:        r.stmtTrackPaths,
		stmtTrackDelete:       r.stmtTrackDelete,
		stmtMediaStats:            r.stmtMediaStats,
		stmtLibraryAlbums:         r.stmtLibraryAlbums,
		stmtLibraryArtists:        r.stmtLibraryArtists,
		stmtCountMediaFiles:       r.stmtCountMediaFiles,
		stmtDeleteOrphanAlbums:    r.stmtDeleteOrphanAlbums,
		stmtDeleteOrphanArtists:   r.stmtDeleteOrphanArtists,
		stmtAlbumAgg:              r.stmtAlbumAgg,
		stmtAlbumArtistModes:      r.stmtAlbumArtistModes,
		stmtAlbumMainArtists:      r.stmtAlbumMainArtists,
		stmtAlbumGenreModes:       r.stmtAlbumGenreModes,
		stmtAlbumMoods:            r.stmtAlbumMoods,
		stmtAlbumArtTracks:        r.stmtAlbumArtTracks,
		stmtFirstArtByArtist:      r.stmtFirstArtByArtist,
		stmtMaxLibraryScanAt:      r.stmtMaxLibraryScanAt,
		stmtArtistSetCover:        r.stmtArtistSetCover,
		stmtListArtistIDs:         r.stmtListArtistIDs,
	}
}

// --- scan progress ---

func (r *ScannerRepo) InsertScanRow(ctx context.Context, startedAt time.Time) (int, error) {
	stmt := ResolveStmt(r.db, r.stmtInsertScanRow)
	res, err := stmt.ExecContext(ctx, startedAt)
	if err != nil {
		return 0, err
	}
	id, err := res.LastInsertId()
	return int(id), err
}

func (r *ScannerRepo) scanRecord(row Scannable) (*ScanRecord, error) {
	rec := &ScanRecord{}
	err := row.Scan(&rec.ID, &rec.StartedAt, &rec.FinishedAt, &rec.Status, &rec.Phase, &rec.Total, &rec.Processed, &rec.ErrorsJSON)
	return rec, err
}

func (r *ScannerRepo) GetLatestScan(ctx context.Context) (*ScanRecord, error) {
	stmt := ResolveStmt(r.db, r.stmtLatestScanRow)
	rec, err := r.scanRecord(stmt.QueryRowContext(ctx))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	return rec, nil
}

// InterruptOrphans marks every stale 'scanning' row as interrupted.
// Called on boot; a process death mid-scan leaves the row 'scanning'
// (M1 does not resume — that is M2).
func (r *ScannerRepo) InterruptOrphans(ctx context.Context, now time.Time) (int64, error) {
	stmt := ResolveStmt(r.db, r.stmtInterruptOrphans)
	res, err := stmt.ExecContext(ctx, now)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// InterruptScan marks one in-flight scan interrupted (graceful stop).
func (r *ScannerRepo) InterruptScan(ctx context.Context, id int, now time.Time) error {
	stmt := ResolveStmt(r.db, r.stmtInterruptScan)
	_, err := stmt.ExecContext(ctx, now, id)
	return err
}

func (r *ScannerRepo) MarkWalkDone(ctx context.Context, id, total int) error {
	stmt := ResolveStmt(r.db, r.stmtScanWalkDone)
	_, err := stmt.ExecContext(ctx, total, id)
	return err
}

func (r *ScannerRepo) BumpProcessed(ctx context.Context, id, n int) error {
	stmt := ResolveStmt(r.db, r.stmtScanBumpProcessed)
	_, err := stmt.ExecContext(ctx, n, id)
	return err
}

func (r *ScannerRepo) SetErrors(ctx context.Context, id int, errorsJSON []byte) error {
	stmt := ResolveStmt(r.db, r.stmtScanSetErrors)
	_, err := stmt.ExecContext(ctx, string(errorsJSON), id)
	return err
}

func (r *ScannerRepo) Complete(ctx context.Context, id int, finishedAt time.Time) error {
	stmt := ResolveStmt(r.db, r.stmtScanComplete)
	_, err := stmt.ExecContext(ctx, finishedAt, id)
	return err
}

// --- scan_file manifest ---

func (r *ScannerRepo) ClearScanFiles(ctx context.Context) error {
	stmt := ResolveStmt(r.db, r.stmtDeleteAllScanFiles)
	_, err := stmt.ExecContext(ctx)
	return err
}

func (r *ScannerRepo) UpsertScanFile(ctx context.Context, row ScanFileRow) error {
	stmt := ResolveStmt(r.db, r.stmtScanFileUpsert)
	_, err := stmt.ExecContext(ctx, row.Path, row.Type, row.Mtime, row.Size)
	return err
}

func (r *ScannerRepo) SetScanFileMedia(ctx context.Context, path, mediaFileID string) error {
	stmt := ResolveStmt(r.db, r.stmtScanFileSetMedia)
	_, err := stmt.ExecContext(ctx, mediaFileID, path)
	return err
}

// --- library ---

func (r *ScannerRepo) UpsertLibrary(ctx context.Context, name, path string) (int, error) {
	stmt := ResolveStmt(r.db, r.stmtLibraryUpsert)
	now := time.Now()
	var id int
	err := stmt.QueryRowContext(ctx, name, path, now, now).Scan(&id)
	return id, err
}

func (r *ScannerRepo) FlagLibraryScanning(ctx context.Context, id int) error {
	stmt := ResolveStmt(r.db, r.stmtLibraryFlag)
	_, err := stmt.ExecContext(ctx, time.Now(), id)
	return err
}

// ResetLibraryFlags clears full_scan_in_progress on every library (boot
// recovery: the process that set the flag is gone, so no scan is really
// in progress).
func (r *ScannerRepo) ResetLibraryFlags(ctx context.Context) error {
	stmt := ResolveStmt(r.db, r.stmtLibraryResetFlags)
	_, err := stmt.ExecContext(ctx, time.Now())
	return err
}

func (r *ScannerRepo) SetLibraryStats(ctx context.Context, id int, lastScan time.Time, inProgress bool, songs, albums, artists int, size int64, duration float64) error {
	stmt := ResolveStmt(r.db, r.stmtLibraryStatsSet)
	_, err := stmt.ExecContext(ctx, lastScan, inProgress, songs, albums, artists, size, duration, time.Now(), id)
	return err
}

// --- folder ---

func (r *ScannerRepo) UpsertFolder(ctx context.Context, id string, libraryID int, parentID, name string) error {
	stmt := ResolveStmt(r.db, r.stmtFolderUpsert)
	now := time.Now()
	_, err := stmt.ExecContext(ctx, id, libraryID, parentID, name, now, now)
	return err
}

func (r *ScannerRepo) SetFolderCount(ctx context.Context, id string, n int) error {
	stmt := ResolveStmt(r.db, r.stmtFolderSetCount)
	_, err := stmt.ExecContext(ctx, n, time.Now(), id)
	return err
}

// --- artist / album ---

func (r *ScannerRepo) UpsertArtist(ctx context.Context, id, name, sortName string) error {
	stmt := ResolveStmt(r.db, r.stmtArtistUpsert)
	now := time.Now()
	_, err := stmt.ExecContext(ctx, id, name, name, sortName, now, now)
	return err
}

// CreateAlbum inserts the album row on first sight (ON CONFLICT DO
// NOTHING); aggregates are written once by FinalizeAlbum at scan end.
func (r *ScannerRepo) CreateAlbum(ctx context.Context, id string, libraryID int, name, sortName string) error {
	stmt := ResolveStmt(r.db, r.stmtAlbumCreate)
	now := time.Now()
	_, err := stmt.ExecContext(ctx, id, libraryID, name, name, now, now, sortName)
	return err
}

// AlbumAgg is the end-of-scan aggregate for one album, computed by the
// scanner engine from the raw per-album queries.
type AlbumAgg struct {
	ID               string
	Name             string
	AlbumArtist      string // mode album artist, or "Various Artists" if compilation
	AlbumArtistID    string
	ArtistsJSON      JSONSlice[types.ArtistID3]
	DisplayArtist    string
	Compilation      bool
	Genre            string
	GenresJSON       JSONSlice[types.ItemGenre]
	MoodsJSON        JSONSlice[string]
	SongCount        int
	Duration         float64
	Size             int64
	MinYear          int
	MaxYear          int
	EmbedArtPath     string
	OrderAlbumName   string
	OrderArtistName  string
	SortAlbumName    string
	SortArtistName   string
}

// FinalizeAlbum writes the aggregated album data at the end of a scan.
func (r *ScannerRepo) FinalizeAlbum(ctx context.Context, a *AlbumAgg) error {
	stmt := ResolveStmt(r.db, r.stmtAlbumFinalize)
	_, err := stmt.ExecContext(ctx,
		a.Name, a.AlbumArtist, a.AlbumArtistID, a.ArtistsJSON, a.DisplayArtist,
		a.MinYear, a.MaxYear, a.EmbedArtPath, a.Compilation,
		a.Genre, a.GenresJSON, a.MoodsJSON,
		a.SongCount, a.Duration, a.Size,
		a.OrderAlbumName, a.OrderArtistName, a.SortAlbumName, a.SortArtistName,
		time.Now(),
		a.ID,
	)
	return err
}

// --- track ---

func (r *ScannerRepo) UpsertTrack(ctx context.Context, t *TrackModel) error {
	stmt := ResolveStmt(r.db, r.stmtTrackUpsert)
	now := time.Now()
	createdAt := t.CreatedAt
	if !createdAt.Valid {
		createdAt = sql.NullTime{Time: now, Valid: true}
	}
	_, err := stmt.ExecContext(ctx,
		t.ID, t.LibraryID, t.FolderID, t.Path, t.EmbedArtPath, t.Size, t.Suffix, t.BirthTime,
		t.Duration, t.BitRate, t.SampleRate, t.Channels, t.BitDepth, t.BPM,
		t.RGAlbumGain, t.RGAlbumPeak, t.RGTrackGain, t.RGTrackPeak, t.RGBaseGain, t.RGFallbackGain,
		t.Title, t.Album, t.Artist, t.ArtistID, t.AlbumArtist, t.AlbumID, t.Genre, t.Year,
		t.GenresJSON, t.ArtistsJSON, t.AlbumArtistsJSON, t.ContributorsJSON, t.MoodsJSON, t.ISRCJSON,
		t.TrackNumber, t.DiscNumber, t.OrderTitle, t.SortTitle, t.SortName, t.Lyrics, t.Comment,
		t.MusicBrainzRecordingID, t.MusicBrainzTrackID, t.ExplicitStatus,
		t.DisplayArtist, t.DisplayAlbumArtist, t.DisplayComposer,
		createdAt, now, t.PlayedAt,
	)
	return err
}

func (r *ScannerRepo) SetTrackArtists(ctx context.Context, mediaFileID string, rows []ArtistRole) error {
	if _, err := ResolveStmt(r.db, r.stmtMFArtistsClear).ExecContext(ctx, mediaFileID); err != nil {
		return err
	}
	add := ResolveStmt(r.db, r.stmtMFArtistAdd)
	for _, row := range rows {
		if _, err := add.ExecContext(ctx, mediaFileID, row.ArtistID, row.Role); err != nil {
			return err
		}
	}
	return nil
}

// ListTrackPaths returns all media_file rows' (id, path).
func (r *ScannerRepo) ListTrackPaths(ctx context.Context) (map[string]string, error) {	stmt := ResolveStmt(r.db, r.stmtTrackPaths)
	rows, err := stmt.QueryContext(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	paths := make(map[string]string)
	for rows.Next() {
		var id, path string
		if err := rows.Scan(&id, &path); err != nil {
			return nil, err
		}
		paths[id] = path
	}
	return paths, nil
}

func (r *ScannerRepo) DeleteTrack(ctx context.Context, id string) error {
	stmt := ResolveStmt(r.db, r.stmtTrackDelete)
	_, err := stmt.ExecContext(ctx, id)
	return err
}

// --- stats (finalize) ---

// MediaStats returns (count, total size, total duration) over media_file.
func (r *ScannerRepo) MediaStats(ctx context.Context) (int, int64, float64, error) {
	stmt := ResolveStmt(r.db, r.stmtMediaStats)
	var count int
	var size int64
	var dur float64
	err := stmt.QueryRowContext(ctx).Scan(&count, &size, &dur)
	return count, size, dur, err
}

func (r *ScannerRepo) CountAlbumsForLibrary(ctx context.Context, libraryID int) (int, error) {
	stmt := ResolveStmt(r.db, r.stmtLibraryAlbums)
	var n int
	err := stmt.QueryRowContext(ctx, libraryID).Scan(&n)
	return n, err
}

func (r *ScannerRepo) CountArtistsReferenced(ctx context.Context) (int, error) {
	stmt := ResolveStmt(r.db, r.stmtLibraryArtists)
	var n int
	err := stmt.QueryRowContext(ctx).Scan(&n)
	return n, err
}

func (r *ScannerRepo) CountMediaFiles(ctx context.Context) (int, error) {
	stmt := ResolveStmt(r.db, r.stmtCountMediaFiles)
	var n int
	err := stmt.QueryRowContext(ctx).Scan(&n)
	return n, err
}

// MaxLibraryScanAt returns the newest last_scan_at across libraries.
func (r *ScannerRepo) MaxLibraryScanAt(ctx context.Context) (sql.NullTime, error) {
	stmt := ResolveStmt(r.db, r.stmtMaxLibraryScanAt)
	var t sql.NullTime
	err := stmt.QueryRowContext(ctx).Scan(&t)
	return t, err
}

// --- orphan cleanup (full-scan deletion, m1-scanner.md §3.4) ---

func (r *ScannerRepo) DeleteOrphanAlbums(ctx context.Context) (int64, error) {
	stmt := ResolveStmt(r.db, r.stmtDeleteOrphanAlbums)
	res, err := stmt.ExecContext(ctx)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

func (r *ScannerRepo) DeleteOrphanArtists(ctx context.Context) (int64, error) {
	stmt := ResolveStmt(r.db, r.stmtDeleteOrphanArtists)
	res, err := stmt.ExecContext(ctx)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// deleteWhereNotInKeep removes rows of table whose col is not in keep.
// The keep set goes through a temp table on the current connection so
// it works at any size (a single NOT IN list would hit SQLite's variable
// limit; chunked NOT IN lists would delete keep rows from other chunks).
// Call with a tx-scoped repo so the temp table stays on one connection.
func (r *ScannerRepo) deleteWhereNotInKeep(ctx context.Context, table, col string, keep map[string]bool) (int64, error) {
	if len(keep) == 0 {
		res, err := r.db.ExecContext(ctx, "DELETE FROM "+table)
		if err != nil {
			return 0, err
		}
		return res.RowsAffected()
	}
	const tmp = `CREATE TEMP TABLE lyra_keep (v TEXT PRIMARY KEY)`
	if _, err := r.db.ExecContext(ctx, tmp); err != nil {
		return 0, err
	}
	ins, err := r.db.PrepareContext(ctx, `INSERT OR IGNORE INTO lyra_keep (v) VALUES (?)`)
	if err != nil {
		return 0, err
	}
	for v := range keep {
		if _, err := ins.ExecContext(ctx, v); err != nil {
			_ = ins.Close()
			return 0, err
		}
	}
	_ = ins.Close()
	res, err := r.db.ExecContext(ctx, "DELETE FROM "+table+
		" WHERE "+col+" NOT IN (SELECT v FROM lyra_keep)")
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	if _, err := r.db.ExecContext(ctx, `DROP TABLE lyra_keep`); err != nil {
		return 0, err
	}
	return n, nil
}

// DeleteScanFilesNotIn removes manifest rows for files the walk did not
// reach (deleted files; m1-scanner.md §3.4).
func (r *ScannerRepo) DeleteScanFilesNotIn(ctx context.Context, keep map[string]bool) (int64, error) {
	return r.deleteWhereNotInKeep(ctx, "scan_file", "path", keep)
}

// DeleteFoldersNotIn removes folder rows whose id is not in keep
// (keep is the walked directory set).
func (r *ScannerRepo) DeleteFoldersNotIn(ctx context.Context, keep map[string]bool) (int64, error) {
	return r.deleteWhereNotInKeep(ctx, "folder", "id", keep)
}

// --- finalize (per-album aggregates) ---

// AlbumAggRow is one row of queryAlbumAgg.
type AlbumAggRow struct {
	AlbumID  string
	Count    int
	Duration float64
	Size     int64
	MinYear  int
	MaxYear  int
}

func (r *ScannerRepo) AlbumAggRows(ctx context.Context) ([]AlbumAggRow, error) {
	stmt := ResolveStmt(r.db, r.stmtAlbumAgg)
	rows, err := stmt.QueryContext(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []AlbumAggRow
	for rows.Next() {
		var a AlbumAggRow
		var minYear, maxYear sql.NullInt64
		if err := rows.Scan(&a.AlbumID, &a.Count, &a.Duration, &a.Size, &minYear, &maxYear); err != nil {
			return nil, err
		}
		a.MinYear = int(minYear.Int64)
		a.MaxYear = int(maxYear.Int64)
		out = append(out, a)
	}
	return out, nil
}

// NameCount is one (album_id, value, count) mode row.
type NameCount struct {
	AlbumID string
	Name    string
	Count   int
}

func (r *ScannerRepo) AlbumArtistModes(ctx context.Context) ([]NameCount, error) {
	return r.nameCounts(ctx, r.stmtAlbumArtistModes, "album artist modes")
}

// AlbumMainArtists returns the distinct main (role='') track artists per
// album, as (album_id, name, count) rows.
func (r *ScannerRepo) AlbumMainArtists(ctx context.Context) ([]NameCount, error) {
	return r.nameCounts(ctx, r.stmtAlbumMainArtists, "album main artists")
}

func (r *ScannerRepo) AlbumGenreModes(ctx context.Context) ([]NameCount, error) {
	return r.nameCounts(ctx, r.stmtAlbumGenreModes, "album genre modes")
}

func (r *ScannerRepo) nameCounts(ctx context.Context, stmt *sql.Stmt, what string) ([]NameCount, error) {
	s := ResolveStmt(r.db, stmt)
	rows, err := s.QueryContext(ctx)
	if err != nil {
		return nil, fmt.Errorf("query %s: %w", what, err)
	}
	defer func() { _ = rows.Close() }()
	var out []NameCount
	for rows.Next() {
		var nc NameCount
		if err := rows.Scan(&nc.AlbumID, &nc.Name, &nc.Count); err != nil {
			return nil, err
		}
		out = append(out, nc)
	}
	return out, nil
}

// AlbumMoodsRows returns (album_id, moods_json) for tracks with moods.
func (r *ScannerRepo) AlbumMoodsRows(ctx context.Context) (map[string]JSONSlice[string], error) {
	stmt := ResolveStmt(r.db, r.stmtAlbumMoods)
	rows, err := stmt.QueryContext(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[string]JSONSlice[string]{}
	for rows.Next() {
		var albumID string
		var moods JSONSlice[string]
		if err := rows.Scan(&albumID, &moods); err != nil {
			return nil, err
		}
		out[albumID] = append(out[albumID], moods...)
	}
	return out, nil
}

// AlbumArtTrack is a track that carries embedded art.
type AlbumArtTrack struct {
	AlbumID      string
	TrackNumber  int
	Path         string
	EmbedArtPath string
}

func (r *ScannerRepo) AlbumArtTracks(ctx context.Context) ([]AlbumArtTrack, error) {
	stmt := ResolveStmt(r.db, r.stmtAlbumArtTracks)
	rows, err := stmt.QueryContext(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []AlbumArtTrack
	for rows.Next() {
		var t AlbumArtTrack
		if err := rows.Scan(&t.AlbumID, &t.TrackNumber, &t.Path, &t.EmbedArtPath); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, nil
}

// FirstArtByArtist returns the embedded-art file of the first track by
// an artist (artist cover fallback), or "" when none.
func (r *ScannerRepo) FirstArtByArtist(ctx context.Context, artistID string) (string, error) {
	stmt := ResolveStmt(r.db, r.stmtFirstArtByArtist)
	var p string
	err := stmt.QueryRowContext(ctx, artistID).Scan(&p)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return p, err
}

// SetArtistCover stores the first embedded-art file as the artist's cover
// (fallback for getCoverArt ar-<id> when no dedicated artist image exists).
func (r *ScannerRepo) SetArtistCover(ctx context.Context, artistID, path string) error {
	stmt := ResolveStmt(r.db, r.stmtArtistSetCover)
	_, err := stmt.ExecContext(ctx, path, time.Now(), artistID)
	return err
}

// ListArtistIDs returns every artist id in the library (finalize pass).
func (r *ScannerRepo) ListArtistIDs(ctx context.Context) ([]string, error) {
	stmt := ResolveStmt(r.db, r.stmtListArtistIDs)
	rows, err := stmt.QueryContext(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, nil
}
