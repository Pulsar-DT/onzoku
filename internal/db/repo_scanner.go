package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"time"

	"github.com/pulsar-dt/onzoku/internal/types"
)

const (
	queryInsertScanRow    = `INSERT INTO scan (started_at, status, phase, total, processed, errors_json, library_id) VALUES (?, 'scanning', 'walk', 0, 0, '[]', ?)`
	queryScanRow          = `SELECT id, started_at, finished_at, status, phase, total, processed, errors_json, library_id FROM scan WHERE id = ?`
	queryLatestScanRow    = `SELECT id, started_at, finished_at, status, phase, total, processed, errors_json, library_id FROM scan ORDER BY id DESC LIMIT 1`
	queryActiveScans      = `SELECT id, started_at, finished_at, status, phase, total, processed, errors_json, library_id FROM scan WHERE status = 'scanning' ORDER BY id`
	queryLatestPerLibrary = `
		SELECT s.id, s.started_at, s.finished_at, s.status, s.phase, s.total, s.processed, s.errors_json, s.library_id
		FROM scan s
		JOIN (SELECT library_id, MAX(id) AS max_id FROM scan GROUP BY library_id) t
		  ON s.library_id = t.library_id AND s.id = t.max_id
		ORDER BY s.id`
	queryInterruptOrphans  = `UPDATE scan SET status = 'interrupted', finished_at = ? WHERE status = 'scanning'`
	queryInterruptScan     = `UPDATE scan SET status = 'interrupted', finished_at = ? WHERE id = ? AND status IN ('scanning','paused')`
	queryScanWalkDone      = `UPDATE scan SET phase = 'parse', total = ? WHERE id = ?`
	queryScanBumpProcessed = `UPDATE scan SET processed = processed + ? WHERE id = ?`
	queryScanSetErrors     = `UPDATE scan SET errors_json = ? WHERE id = ?`
	queryScanComplete      = `UPDATE scan SET status = 'complete', phase = 'done', finished_at = ? WHERE id = ?`

	queryDeleteAllScanFiles = `DELETE FROM scan_file`
	queryScanFileUpsert     = `INSERT INTO scan_file (path, type, mtime, size) VALUES (?, ?, ?, ?) ON CONFLICT(path) DO UPDATE SET type = excluded.type, mtime = excluded.mtime, size = excluded.size`
	queryScanFileSetMedia   = `UPDATE scan_file SET media_file_id = ? WHERE path = ?`
	queryScanFileMtime      = `SELECT mtime FROM scan_file WHERE path = ?`

	queryScanFileList           = `SELECT path, type, mtime, size, hash, media_file_id FROM scan_file`
	queryScanFileSetHash        = `UPDATE scan_file SET hash = ? WHERE path = ?`
	queryScanFileDeleteByPrefix = `DELETE FROM scan_file WHERE path LIKE ? ESCAPE '\'`
	queryMediaFiles             = `SELECT path, id, album_id, artist_id FROM media_file`
	queryTrackMove              = `UPDATE media_file SET path = ?, folder_id = ?, updated_at = ? WHERE id = ?`
	queryTrackGetLyrics         = `SELECT lyrics FROM media_file WHERE id = ?`
	queryTrackSetLyrics         = `UPDATE media_file SET lyrics = ?, updated_at = ? WHERE id = ?`
	queryActiveScanForLibrary   = `SELECT id FROM scan WHERE library_id = ? AND status IN ('scanning','paused') ORDER BY id DESC LIMIT 1`

	queryAlbumsForFolder       = `SELECT DISTINCT album_id FROM media_file WHERE folder_id = ? AND album_id IS NOT NULL`
	queryAlbumDirs             = `SELECT DISTINCT folder_id FROM media_file WHERE album_id = ?`
	queryAlbumCoverInfo        = `SELECT mbz_album_id, cover_source, embed_art_path, small_image_url, medium_image_url, large_image_url FROM album WHERE id = ?`
	queryAlbumFirstArt         = `SELECT embed_art_path FROM media_file WHERE album_id = ? AND embed_art_path != '' ORDER BY track_number, path LIMIT 1`
	queryAlbumSetCover         = `UPDATE album SET small_image_url = ?, medium_image_url = ?, large_image_url = ?, embed_art_path = ?, cover_source = ?, updated_at = ? WHERE id = ?`
	queryAlbumsNeedingCAA      = `SELECT id, mbz_album_id, mbz_release_group_id FROM album WHERE cover_source = '' AND (mbz_album_id != '' OR mbz_release_group_id != '')`
	queryReleaseTypeCandidates = `
		SELECT id, name, album_artist, release_types_json, mbz_release_group_id,
			song_count, duration, enriched_release_type, enriched_release_type_source
		FROM album
		WHERE song_count > 0
		  AND (enriched_release_type_source IN ('', 'heuristic')
			OR release_types_json <> '[]')`
	queryAlbumSetEnrichedReleaseType = `UPDATE album SET enriched_release_type = ?, enriched_release_type_source = ?, updated_at = ? WHERE id = ?`
	queryAlbumReleaseIDs             = `
		SELECT album_id, mbz_album_release_id, COUNT(*) AS c
		FROM media_file
		WHERE album_id IS NOT NULL AND mbz_album_release_id != ''
		GROUP BY album_id, mbz_album_release_id
		ORDER BY album_id, c DESC, mbz_album_release_id`
	queryAlbumReleaseIDModesForAlbum = `
		SELECT album_id, mbz_album_release_id, COUNT(*) AS c
		FROM media_file
		WHERE album_id = ? AND mbz_album_release_id != ''
		GROUP BY album_id, mbz_album_release_id
		ORDER BY c DESC, mbz_album_release_id`
	queryAlbumDiscSubtitles = `
		SELECT album_id, disc_number, disc_subtitle
		FROM media_file
		WHERE album_id IS NOT NULL AND disc_subtitle != ''
		GROUP BY album_id, disc_number, disc_subtitle
		ORDER BY album_id, disc_number, COUNT(*) DESC, disc_subtitle ASC`
	queryAlbumDiscSubtitlesForAlbum = `
		SELECT album_id, disc_number, disc_subtitle
		FROM media_file
		WHERE album_id = ? AND disc_subtitle != ''
		GROUP BY album_id, disc_number, disc_subtitle
		ORDER BY disc_number, COUNT(*) DESC, disc_subtitle ASC`
	queryAlbumDiscArt = `
		SELECT album_id, disc_number, disc_art_path FROM media_file
		WHERE album_id IS NOT NULL AND disc_art_path != ''
		ORDER BY album_id, disc_number, track_number, path`
	queryAlbumDiscArtForAlbum = `
		SELECT album_id, disc_number, disc_art_path FROM media_file
		WHERE album_id = ? AND disc_art_path != ''
		ORDER BY disc_number, track_number, path`
	queryArtistDisambiguation = `
		SELECT artist_id, disambiguation, COUNT(*) AS c
		FROM media_file
		WHERE artist_id IS NOT NULL AND disambiguation != ''
		GROUP BY artist_id, disambiguation
		ORDER BY artist_id, c DESC, disambiguation ASC`
	queryArtistDisambiguationForAlbum = `
		SELECT artist_id, disambiguation, COUNT(*) AS c
		FROM media_file
		WHERE album_id = ? AND artist_id IS NOT NULL AND disambiguation != ''
		GROUP BY artist_id, disambiguation
		ORDER BY artist_id, c DESC, disambiguation ASC`
	queryArtistSetDisambiguation = `UPDATE artist SET disambiguation = ?, updated_at = ? WHERE id = ?`
	queryArtistCoverModes        = `
		SELECT mfa.artist_id, a.embed_art_path, COUNT(*) AS c
		FROM media_file m
		JOIN media_file_artists mfa ON mfa.media_file_id = m.id AND mfa.role = ''
		JOIN album a ON a.id = m.album_id
		WHERE a.embed_art_path != ''
		GROUP BY mfa.artist_id, a.embed_art_path
		ORDER BY mfa.artist_id, c DESC, a.embed_art_path`
	queryArtistCoverModesForAlbum = `
		SELECT mfa.artist_id, a.embed_art_path, COUNT(*) AS c
		FROM media_file m
		JOIN media_file_artists mfa ON mfa.media_file_id = m.id AND mfa.role = ''
		JOIN album a ON a.id = m.album_id
		WHERE m.album_id = ? AND a.embed_art_path != ''
		GROUP BY mfa.artist_id, a.embed_art_path
		ORDER BY c DESC, a.embed_art_path`
	queryListAlbumIDs       = `SELECT id FROM album`
	queryMediaEmbedArtPaths = `
		SELECT embed_art_path FROM media_file WHERE embed_art_path != ''
		UNION
		SELECT disc_art_path FROM media_file WHERE disc_art_path != ''`

	queryLibraryArtistsForLibrary = `SELECT COUNT(DISTINCT artist_id) FROM media_file WHERE artist_id IS NOT NULL AND library_id = ?`
	queryMediaStatsForLibrary     = `SELECT COUNT(*), COALESCE(SUM(size), 0), COALESCE(SUM(duration), 0) FROM media_file WHERE library_id = ?`

	queryLibraryGetByPath     = `SELECT id FROM library WHERE path = ?`
	queryLibraryGetByPathInfo = `SELECT id, name, user_id FROM library WHERE path = ?`
	queryMediaPathRename      = `UPDATE media_file SET path = ?, folder_id = ? WHERE id = ?`
	queryScanFilePathRename   = `UPDATE scan_file SET path = ? WHERE path = ?`
	queryLibraryInsert        = `INSERT INTO library (name, path, user_id, created_at, updated_at) VALUES (?, ?, ?, ?, ?) ON CONFLICT(path) DO NOTHING RETURNING id`
	queryLibraryTouch         = `UPDATE library SET name = ?, updated_at = ? WHERE path = ?`
	queryLibraryList          = `SELECT id, name, path FROM library ORDER BY id`
	queryLibraryFlagScanning  = `UPDATE library SET full_scan_in_progress = 1, updated_at = ? WHERE id = ?`
	queryLibraryResetFlags    = `UPDATE library SET full_scan_in_progress = 0, updated_at = ? WHERE full_scan_in_progress = 1`
	queryLibraryStatsSet      = `
		UPDATE library SET last_scan_at = ?, full_scan_in_progress = ?,
		total_songs = ?, total_albums = ?, total_artists = ?, total_size = ?, total_duration = ?, updated_at = ?
		WHERE id = ?`
	queryLibraryTotalsSet = `
		UPDATE library SET total_songs = ?, total_albums = ?, total_artists = ?,
		total_size = ?, total_duration = ?, updated_at = ?
		WHERE id = ?`

	queryFolderUpsert = `
		INSERT INTO folder (id, library_id, parent_id, name, num_audio_files, modified_at, created_at)
		VALUES (?, ?, ?, ?, 0, ?, ?)
		ON CONFLICT(id) DO UPDATE SET num_audio_files = 0, modified_at = excluded.modified_at`
	queryFolderSetCount      = `UPDATE folder SET num_audio_files = ?, modified_at = ? WHERE id = ?`
	queryMediaCountForFolder = `SELECT COUNT(*) FROM media_file WHERE folder_id = ?`
	queryFolderList          = `SELECT id FROM folder`

	queryArtistUpsert = `
		INSERT INTO artist (
			id, name, full_text, biography, small_image_url, medium_image_url, large_image_url, external_url,
			order_artist_name, sort_artist_name, mbz_artist_id, missing, similar_artists,
			external_info_updated_at, created_at, updated_at
		) VALUES (?, ?, '', '', '', '', '', '', ?, ?, '', FALSE, '[]', NULL, ?, ?)
		ON CONFLICT(id) DO UPDATE SET sort_artist_name = excluded.sort_artist_name, updated_at = excluded.updated_at`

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
			mbz_album_id = ?,
			min_year = ?, max_year = ?,
			embed_art_path = CASE WHEN cover_source = '' THEN ? ELSE embed_art_path END,
			compilation = ?,
			genre = ?, genres_json = ?, moods_json = ?,
			original_release_date = ?, release_date = ?, version = ?, mbz_release_group_id = ?,
			record_labels_json = ?, release_types_json = ?, explicit_status = ?,
			song_count = ?, duration = ?, size = ?,
			order_album_name = ?, order_album_artist_name = ?, sort_album_name = ?, sort_album_artist_name = ?,
			disc_titles_json = ?,
			updated_at = ?
		WHERE id = ?`

	queryTrackUpsert = `
		INSERT INTO media_file (
			id, library_id, folder_id, path, embed_art_path, size, suffix, birth_time,
			duration, bit_rate, sample_rate, channels, bit_depth, bpm,
		 rg_album_gain, rg_album_peak, rg_track_gain, rg_track_peak, rg_base_gain, rg_fallback_gain,
			title, album, artist, artist_id, album_artist, album_id, genre, year,
			release_date, original_release_date, version, mbz_release_group_id, label, release_type,
			genres_json, artists_json, album_artists_json, contributors_json, moods_json, isrc_json,
			track_number, disc_number, order_title, sort_title, sort_name, lyrics, comment,
			mbz_recording_id, mbz_track_id, mbz_album_release_id, explicit_status,
			display_artist, display_album_artist, display_composer,
			groupings_json, work, mbz_work_id, movement_name, movement_number, movement_count,
			disc_subtitle, disc_art_path, disambiguation,
			created_at, updated_at, played_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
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
			release_date = excluded.release_date, original_release_date = excluded.original_release_date,
			version = excluded.version, mbz_release_group_id = excluded.mbz_release_group_id,
			label = excluded.label, release_type = excluded.release_type,
			genres_json = excluded.genres_json, artists_json = excluded.artists_json,
			album_artists_json = excluded.album_artists_json, contributors_json = excluded.contributors_json,
			moods_json = excluded.moods_json, isrc_json = excluded.isrc_json,
			track_number = excluded.track_number, disc_number = excluded.disc_number,
			order_title = excluded.order_title, sort_title = excluded.sort_title, sort_name = excluded.sort_name,
			lyrics = excluded.lyrics, comment = excluded.comment,
			mbz_recording_id = excluded.mbz_recording_id, mbz_track_id = excluded.mbz_track_id,
			mbz_album_release_id = excluded.mbz_album_release_id,
			explicit_status = excluded.explicit_status,
			display_artist = excluded.display_artist, display_album_artist = excluded.display_album_artist,
			display_composer = excluded.display_composer,
			groupings_json = excluded.groupings_json, work = excluded.work,
			mbz_work_id = excluded.mbz_work_id, movement_name = excluded.movement_name,
			movement_number = excluded.movement_number, movement_count = excluded.movement_count,
			disc_subtitle = excluded.disc_subtitle, disc_art_path = excluded.disc_art_path,
			disambiguation = excluded.disambiguation,
			updated_at = excluded.updated_at`
	queryMediaFileArtistsClear = `DELETE FROM media_file_artists WHERE media_file_id = ?`
	queryMediaFileArtistAdd    = `INSERT OR IGNORE INTO media_file_artists (media_file_id, artist_id, role) VALUES (?, ?, ?)`
	queryTrackPaths            = `SELECT id, path FROM media_file`
	queryTrackDelete           = `DELETE FROM media_file WHERE id = ?`

	queryMediaStats       = `SELECT COUNT(*), COALESCE(SUM(size), 0), COALESCE(SUM(duration), 0) FROM media_file`
	queryLibraryAlbums    = `SELECT COUNT(*) FROM album WHERE library_id = ?`
	queryLibraryArtists   = `SELECT COUNT(DISTINCT t.artist_id) FROM media_file t WHERE t.artist_id IS NOT NULL`
	queryCountMediaFiles  = `SELECT COUNT(*) FROM media_file`
	queryMaxLibraryScanAt = `SELECT MAX(last_scan_at) FROM library`

	queryDeleteOrphanAlbums = `
		DELETE FROM album WHERE id NOT IN (
			SELECT DISTINCT album_id FROM media_file WHERE album_id IS NOT NULL
		)`
	queryDeleteOrphanArtists = `
		DELETE FROM artist WHERE id NOT IN (
			SELECT DISTINCT artist_id FROM media_file WHERE artist_id IS NOT NULL
		) AND id NOT IN (SELECT artist_id FROM album_artists)
			AND id NOT IN (SELECT artist_id FROM media_file_artists)`

	queryAlbumAgg = `
		SELECT m.album_id, COUNT(*), COALESCE(SUM(m.duration), 0), COALESCE(SUM(m.size), 0),
			MIN(CASE WHEN m.year > 0 THEN m.year END), MAX(CASE WHEN m.year > 0 THEN m.year END),
			a.name
		FROM media_file m
		LEFT JOIN album a ON a.id = m.album_id
		WHERE m.album_id IS NOT NULL GROUP BY m.album_id, a.name`
	queryAlbumAggForAlbum = `
		SELECT m.album_id, COUNT(*), COALESCE(SUM(m.duration), 0), COALESCE(SUM(m.size), 0),
			MIN(CASE WHEN m.year > 0 THEN m.year END), MAX(CASE WHEN m.year > 0 THEN m.year END),
			a.name
		FROM media_file m
		LEFT JOIN album a ON a.id = m.album_id
		WHERE m.album_id = ?
		GROUP BY m.album_id, a.name`
	queryAlbumArtistModes = `
		SELECT album_id, album_artist, COUNT(*) AS c
		FROM media_file WHERE album_id IS NOT NULL AND album_artist != ''
		GROUP BY album_id, album_artist`
	queryAlbumArtistModesForAlbum = `
		SELECT album_id, album_artist, COUNT(*) AS c
		FROM media_file WHERE album_id = ? AND album_artist != ''
		GROUP BY album_id, album_artist`
	queryAlbumMainArtists = `
		SELECT m.album_id, a.name, COUNT(*) AS c
		FROM media_file m
		JOIN media_file_artists mfa ON mfa.media_file_id = m.id AND mfa.role = ''
		JOIN artist a ON a.id = mfa.artist_id
		WHERE m.album_id IS NOT NULL
		GROUP BY m.album_id, a.name`
	queryAlbumMainArtistsForAlbum = `
		SELECT m.album_id, a.name, COUNT(*) AS c
		FROM media_file m
		JOIN media_file_artists mfa ON mfa.media_file_id = m.id AND mfa.role = ''
		JOIN artist a ON a.id = mfa.artist_id
		WHERE m.album_id = ?
		GROUP BY m.album_id, a.name`
	queryAlbumGenreModes = `
		SELECT album_id, genre, COUNT(*) AS c
		FROM media_file WHERE album_id IS NOT NULL AND genre != ''
		GROUP BY album_id, genre`
	queryAlbumGenreModesForAlbum = `
		SELECT album_id, genre, COUNT(*) AS c
		FROM media_file WHERE album_id = ? AND genre != ''
		GROUP BY album_id, genre`
	queryAlbumReleaseDates = `
		SELECT album_id, release_date, COUNT(*) AS c
		FROM media_file WHERE album_id IS NOT NULL AND release_date != ''
		GROUP BY album_id, release_date`
	queryAlbumReleaseDatesForAlbum = `
		SELECT album_id, release_date, COUNT(*) AS c
		FROM media_file WHERE album_id = ? AND release_date != ''
		GROUP BY album_id, release_date`
	queryAlbumOriginalDates = `
		SELECT album_id, original_release_date, COUNT(*) AS c
		FROM media_file WHERE album_id IS NOT NULL AND original_release_date != ''
		GROUP BY album_id, original_release_date`
	queryAlbumOriginalDatesForAlbum = `
		SELECT album_id, original_release_date, COUNT(*) AS c
		FROM media_file WHERE album_id = ? AND original_release_date != ''
		GROUP BY album_id, original_release_date`
	queryAlbumVersions = `
		SELECT album_id, version, COUNT(*) AS c
		FROM media_file WHERE album_id IS NOT NULL AND version != ''
		GROUP BY album_id, version`
	queryAlbumVersionsForAlbum = `
		SELECT album_id, version, COUNT(*) AS c
		FROM media_file WHERE album_id = ? AND version != ''
		GROUP BY album_id, version`
	queryAlbumReleaseGroupIDs = `
		SELECT album_id, mbz_release_group_id, COUNT(*) AS c
		FROM media_file WHERE album_id IS NOT NULL AND mbz_release_group_id != ''
		GROUP BY album_id, mbz_release_group_id`
	queryAlbumReleaseGroupIDsForAlbum = `
		SELECT album_id, mbz_release_group_id, COUNT(*) AS c
		FROM media_file WHERE album_id = ? AND mbz_release_group_id != ''
		GROUP BY album_id, mbz_release_group_id`
	queryAlbumExplicitModes = `
		SELECT album_id, explicit_status, COUNT(*) AS c
		FROM media_file WHERE album_id IS NOT NULL AND explicit_status != ''
		GROUP BY album_id, explicit_status`
	queryAlbumExplicitModesForAlbum = `
		SELECT album_id, explicit_status, COUNT(*) AS c
		FROM media_file WHERE album_id = ? AND explicit_status != ''
		GROUP BY album_id, explicit_status`
	queryAlbumLabels = `
		SELECT DISTINCT album_id, label FROM media_file
		WHERE album_id IS NOT NULL AND label != '' ORDER BY album_id, label`
	queryAlbumLabelsForAlbum = `
		SELECT DISTINCT label FROM media_file
		WHERE album_id = ? AND label != '' ORDER BY label`
	queryAlbumReleaseTypes = `
		SELECT DISTINCT album_id, release_type FROM media_file
		WHERE album_id IS NOT NULL AND release_type != '' ORDER BY album_id, release_type`
	queryAlbumReleaseTypesForAlbum = `
		SELECT DISTINCT release_type FROM media_file
		WHERE album_id = ? AND release_type != '' ORDER BY release_type`
	queryAlbumMoods = `
		SELECT album_id, moods_json FROM media_file
		WHERE album_id IS NOT NULL AND moods_json != '[]'`
	queryAlbumMoodsForAlbum = `
		SELECT moods_json FROM media_file
		WHERE album_id = ? AND moods_json != '[]'`
	queryMoodEnrichRows = `
		SELECT id, artist, title, album_id, moods_json FROM media_file`
	querySetTrackMoods  = `UPDATE media_file SET moods_json = ? WHERE id = ?`
	querySetAlbumMoods  = `UPDATE album SET moods_json = ? WHERE id = ?`
	queryAlbumArtTracks = `
		SELECT album_id, track_number, path, embed_art_path FROM media_file
		WHERE album_id IS NOT NULL AND embed_art_path != ''
		ORDER BY album_id, track_number, path`
	queryAlbumArtTracksForAlbum = `
		SELECT album_id, track_number, path, embed_art_path FROM media_file
		WHERE album_id = ? AND embed_art_path != ''
		ORDER BY track_number, path`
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
	LibraryID  int
}

// ScanFileRow is one manifest row.
type ScanFileRow struct {
	Path        string
	Type        string
	Mtime       int64
	Size        int64
	Hash        string
	MediaFileID string
}

// TrackRef is the media_file row triple for one path.
type TrackRef struct {
	Path     string
	ID       string
	AlbumID  sql.NullString
	ArtistID sql.NullString
}

// AlbumCoverInfo is the per-album cover state of record, including the materialized tier paths.
type AlbumCoverInfo struct {
	MbzAlbumID   string
	CoverSource  string
	EmbedArtPath string
	SmallURL     string
	MediumURL    string
	LargeURL     string
}

// CAACandidate is an album eligible for Cover Art Archive fill.
type CAACandidate struct {
	AlbumID           string
	MbzAlbumID        string
	MbzReleaseGroupID string
}

// ReleaseTypeCandidate — one album row for the release-type enrichment pass (021).
type ReleaseTypeCandidate struct {
	AlbumID                   string
	Name                      string
	AlbumArtist               string
	ReleaseTypesJSON          string
	MbzReleaseGroupID         string
	SongCount                 int
	Duration                  float64
	EnrichedReleaseType       string
	EnrichedReleaseTypeSource string
}

// ArtistCoverCount is one (artist, album cover, album count) mode row.
type ArtistCoverCount struct {
	ArtistID string
	Cover    string
	Count    int
}

// ArtistRole is one media_file_artists / album_artists row.
type ArtistRole struct {
	ArtistID string
	Role     string
}

type ScannerRepo struct {
	db   DBExecutor
	base txBeginner

	stmtInsertScanRow       *sql.Stmt
	stmtScanRow             *sql.Stmt
	stmtLatestScanRow       *sql.Stmt
	stmtActiveScans         *sql.Stmt
	stmtLatestPerLibrary    *sql.Stmt
	stmtInterruptOrphans    *sql.Stmt
	stmtInterruptScan       *sql.Stmt
	stmtScanWalkDone        *sql.Stmt
	stmtScanBumpProcessed   *sql.Stmt
	stmtScanSetErrors       *sql.Stmt
	stmtScanComplete        *sql.Stmt
	stmtDeleteAllScanFiles  *sql.Stmt
	stmtScanFileUpsert      *sql.Stmt
	stmtScanFileSetMedia    *sql.Stmt
	stmtScanFileMtime       *sql.Stmt
	stmtLibraryFlag         *sql.Stmt
	stmtLibraryResetFlags   *sql.Stmt
	stmtLibraryStatsSet     *sql.Stmt
	stmtLibraryTotalsSet    *sql.Stmt
	stmtFolderUpsert        *sql.Stmt
	stmtFolderSetCount      *sql.Stmt
	stmtMediaCountForFolder *sql.Stmt
	stmtFolderList          *sql.Stmt
	stmtLibraryList         *sql.Stmt
	stmtArtistUpsert        *sql.Stmt
	stmtAlbumCreate         *sql.Stmt
	stmtAlbumFinalize       *sql.Stmt
	stmtTrackUpsert         *sql.Stmt
	stmtMFArtistsClear      *sql.Stmt
	stmtMFArtistAdd         *sql.Stmt
	stmtTrackPaths          *sql.Stmt
	stmtTrackDelete         *sql.Stmt
	stmtMediaStats          *sql.Stmt
	stmtLibraryAlbums       *sql.Stmt
	stmtLibraryArtists      *sql.Stmt
	stmtCountMediaFiles     *sql.Stmt

	stmtDeleteOrphanAlbums           *sql.Stmt
	stmtDeleteOrphanArtists          *sql.Stmt
	stmtAlbumAgg                     *sql.Stmt
	stmtAlbumArtistModes             *sql.Stmt
	stmtAlbumMainArtists             *sql.Stmt
	stmtAlbumGenreModes              *sql.Stmt
	stmtAlbumReleaseDates            *sql.Stmt
	stmtAlbumOriginalDates           *sql.Stmt
	stmtAlbumVersions                *sql.Stmt
	stmtAlbumReleaseGroupIDs         *sql.Stmt
	stmtAlbumExplicitModes           *sql.Stmt
	stmtAlbumLabels                  *sql.Stmt
	stmtAlbumReleaseTypes            *sql.Stmt
	stmtAlbumMoods                   *sql.Stmt
	stmtAlbumArtTracks               *sql.Stmt
	stmtAlbumAggForAlbum             *sql.Stmt
	stmtAlbumArtistModesForAlbum     *sql.Stmt
	stmtAlbumMainArtistsForAlbum     *sql.Stmt
	stmtAlbumGenreModesForAlbum      *sql.Stmt
	stmtAlbumReleaseDatesForAlbum    *sql.Stmt
	stmtAlbumOriginalDatesForAlbum   *sql.Stmt
	stmtAlbumVersionsForAlbum        *sql.Stmt
	stmtAlbumReleaseGroupIDsForAlbum *sql.Stmt
	stmtAlbumExplicitModesForAlbum   *sql.Stmt
	stmtAlbumLabelsForAlbum          *sql.Stmt
	stmtAlbumReleaseTypesForAlbum    *sql.Stmt
	stmtAlbumMoodsForAlbum           *sql.Stmt
	stmtAlbumArtTracksForAlbum       *sql.Stmt
	stmtFirstArtByArtist             *sql.Stmt
	stmtMaxLibraryScanAt             *sql.Stmt
	stmtArtistSetCover               *sql.Stmt
	stmtListArtistIDs                *sql.Stmt
	stmtMoodEnrichRows               *sql.Stmt
	stmtSetTrackMoods                *sql.Stmt
	stmtSetAlbumMoods                *sql.Stmt

	stmtScanFileList                 *sql.Stmt
	stmtScanFileSetHash              *sql.Stmt
	stmtScanFileDeleteByPrefix       *sql.Stmt
	stmtMediaFiles                   *sql.Stmt
	stmtTrackMove                    *sql.Stmt
	stmtTrackGetLyrics               *sql.Stmt
	stmtTrackSetLyrics               *sql.Stmt
	stmtActiveScanForLibrary         *sql.Stmt
	stmtAlbumsForFolder              *sql.Stmt
	stmtAlbumDirs                    *sql.Stmt
	stmtAlbumCoverInfo               *sql.Stmt
	stmtAlbumFirstArt                *sql.Stmt
	stmtAlbumSetCover                *sql.Stmt
	stmtAlbumsNeedingCAA             *sql.Stmt
	stmtReleaseTypeCandidates        *sql.Stmt
	stmtAlbumSetEnrichedReleaseType  *sql.Stmt
	stmtArtistCoverModes             *sql.Stmt
	stmtAlbumReleaseIDs              *sql.Stmt
	stmtAlbumDiscSubtitles           *sql.Stmt
	stmtAlbumDiscArt                 *sql.Stmt
	stmtArtistDisambiguation         *sql.Stmt
	stmtArtistSetDisambiguation      *sql.Stmt
	stmtListAlbumIDs                 *sql.Stmt
	stmtMediaEmbedArtPaths           *sql.Stmt
	stmtLibraryArtistsForLibrary     *sql.Stmt
	stmtMediaStatsForLibrary         *sql.Stmt
	stmtAlbumReleaseIDModesForAlbum  *sql.Stmt
	stmtAlbumDiscSubtitlesForAlbum   *sql.Stmt
	stmtAlbumDiscArtForAlbum         *sql.Stmt
	stmtArtistDisambiguationForAlbum *sql.Stmt
	stmtArtistCoverModesForAlbum     *sql.Stmt
}

func NewScannerRepo(db DBExecutor) (*ScannerRepo, error) {
	base, _ := db.(txBeginner)
	r := &ScannerRepo{db: db, base: base}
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
	if r.stmtActiveScans, err = prep(queryActiveScans); err != nil {
		return nil, fmt.Errorf("prepare active scans: %w", err)
	}
	if r.stmtLatestPerLibrary, err = prep(queryLatestPerLibrary); err != nil {
		return nil, fmt.Errorf("prepare latest per library: %w", err)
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
	if r.stmtScanFileMtime, err = prep(queryScanFileMtime); err != nil {
		return nil, fmt.Errorf("prepare scan file mtime: %w", err)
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
	if r.stmtLibraryTotalsSet, err = prep(queryLibraryTotalsSet); err != nil {
		return nil, fmt.Errorf("prepare library totals set: %w", err)
	}
	if r.stmtFolderUpsert, err = prep(queryFolderUpsert); err != nil {
		return nil, fmt.Errorf("prepare folder upsert: %w", err)
	}
	if r.stmtFolderSetCount, err = prep(queryFolderSetCount); err != nil {
		return nil, fmt.Errorf("prepare folder set count: %w", err)
	}
	if r.stmtMediaCountForFolder, err = prep(queryMediaCountForFolder); err != nil {
		return nil, fmt.Errorf("prepare media count for folder: %w", err)
	}
	if r.stmtFolderList, err = prep(queryFolderList); err != nil {
		return nil, fmt.Errorf("prepare folder list: %w", err)
	}
	if r.stmtLibraryList, err = prep(queryLibraryList); err != nil {
		return nil, fmt.Errorf("prepare library list: %w", err)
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
	if r.stmtAlbumAggForAlbum, err = prep(queryAlbumAggForAlbum); err != nil {
		return nil, fmt.Errorf("prepare album agg for album: %w", err)
	}
	if r.stmtAlbumArtistModes, err = prep(queryAlbumArtistModes); err != nil {
		return nil, fmt.Errorf("prepare album artist modes: %w", err)
	}
	if r.stmtAlbumArtistModesForAlbum, err = prep(queryAlbumArtistModesForAlbum); err != nil {
		return nil, fmt.Errorf("prepare album artist modes for album: %w", err)
	}
	if r.stmtAlbumMainArtists, err = prep(queryAlbumMainArtists); err != nil {
		return nil, fmt.Errorf("prepare album main artists: %w", err)
	}
	if r.stmtAlbumMainArtistsForAlbum, err = prep(queryAlbumMainArtistsForAlbum); err != nil {
		return nil, fmt.Errorf("prepare album main artists for album: %w", err)
	}
	if r.stmtAlbumGenreModes, err = prep(queryAlbumGenreModes); err != nil {
		return nil, fmt.Errorf("prepare album genre modes: %w", err)
	}
	if r.stmtAlbumGenreModesForAlbum, err = prep(queryAlbumGenreModesForAlbum); err != nil {
		return nil, fmt.Errorf("prepare album genre modes for album: %w", err)
	}
	if r.stmtAlbumReleaseDates, err = prep(queryAlbumReleaseDates); err != nil {
		return nil, fmt.Errorf("prepare album release dates: %w", err)
	}
	if r.stmtAlbumReleaseDatesForAlbum, err = prep(queryAlbumReleaseDatesForAlbum); err != nil {
		return nil, fmt.Errorf("prepare album release dates for album: %w", err)
	}
	if r.stmtAlbumOriginalDates, err = prep(queryAlbumOriginalDates); err != nil {
		return nil, fmt.Errorf("prepare album original dates: %w", err)
	}
	if r.stmtAlbumOriginalDatesForAlbum, err = prep(queryAlbumOriginalDatesForAlbum); err != nil {
		return nil, fmt.Errorf("prepare album original dates for album: %w", err)
	}
	if r.stmtAlbumVersions, err = prep(queryAlbumVersions); err != nil {
		return nil, fmt.Errorf("prepare album versions: %w", err)
	}
	if r.stmtAlbumVersionsForAlbum, err = prep(queryAlbumVersionsForAlbum); err != nil {
		return nil, fmt.Errorf("prepare album versions for album: %w", err)
	}
	if r.stmtAlbumReleaseGroupIDs, err = prep(queryAlbumReleaseGroupIDs); err != nil {
		return nil, fmt.Errorf("prepare album release group ids: %w", err)
	}
	if r.stmtAlbumReleaseGroupIDsForAlbum, err = prep(queryAlbumReleaseGroupIDsForAlbum); err != nil {
		return nil, fmt.Errorf("prepare album release group ids for album: %w", err)
	}
	if r.stmtAlbumExplicitModes, err = prep(queryAlbumExplicitModes); err != nil {
		return nil, fmt.Errorf("prepare album explicit modes: %w", err)
	}
	if r.stmtAlbumExplicitModesForAlbum, err = prep(queryAlbumExplicitModesForAlbum); err != nil {
		return nil, fmt.Errorf("prepare album explicit modes for album: %w", err)
	}
	if r.stmtAlbumLabels, err = prep(queryAlbumLabels); err != nil {
		return nil, fmt.Errorf("prepare album labels: %w", err)
	}
	if r.stmtAlbumLabelsForAlbum, err = prep(queryAlbumLabelsForAlbum); err != nil {
		return nil, fmt.Errorf("prepare album labels for album: %w", err)
	}
	if r.stmtAlbumReleaseTypes, err = prep(queryAlbumReleaseTypes); err != nil {
		return nil, fmt.Errorf("prepare album release types: %w", err)
	}
	if r.stmtAlbumReleaseTypesForAlbum, err = prep(queryAlbumReleaseTypesForAlbum); err != nil {
		return nil, fmt.Errorf("prepare album release types for album: %w", err)
	}
	if r.stmtAlbumMoods, err = prep(queryAlbumMoods); err != nil {
		return nil, fmt.Errorf("prepare album moods: %w", err)
	}
	if r.stmtAlbumMoodsForAlbum, err = prep(queryAlbumMoodsForAlbum); err != nil {
		return nil, fmt.Errorf("prepare album moods for album: %w", err)
	}
	if r.stmtAlbumArtTracks, err = prep(queryAlbumArtTracks); err != nil {
		return nil, fmt.Errorf("prepare album art tracks: %w", err)
	}
	if r.stmtAlbumArtTracksForAlbum, err = prep(queryAlbumArtTracksForAlbum); err != nil {
		return nil, fmt.Errorf("prepare album art tracks for album: %w", err)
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
	if r.stmtMoodEnrichRows, err = prep(queryMoodEnrichRows); err != nil {
		return nil, fmt.Errorf("prepare mood enrich rows: %w", err)
	}
	if r.stmtSetTrackMoods, err = prep(querySetTrackMoods); err != nil {
		return nil, fmt.Errorf("prepare set track moods: %w", err)
	}
	if r.stmtSetAlbumMoods, err = prep(querySetAlbumMoods); err != nil {
		return nil, fmt.Errorf("prepare set album moods: %w", err)
	}
	if r.stmtScanFileList, err = prep(queryScanFileList); err != nil {
		return nil, fmt.Errorf("prepare scan file list: %w", err)
	}
	if r.stmtScanFileSetHash, err = prep(queryScanFileSetHash); err != nil {
		return nil, fmt.Errorf("prepare scan file set hash: %w", err)
	}
	if r.stmtScanFileDeleteByPrefix, err = prep(queryScanFileDeleteByPrefix); err != nil {
		return nil, fmt.Errorf("prepare scan file delete by prefix: %w", err)
	}
	if r.stmtMediaFiles, err = prep(queryMediaFiles); err != nil {
		return nil, fmt.Errorf("prepare media files: %w", err)
	}
	if r.stmtTrackMove, err = prep(queryTrackMove); err != nil {
		return nil, fmt.Errorf("prepare track move: %w", err)
	}
	if r.stmtTrackGetLyrics, err = prep(queryTrackGetLyrics); err != nil {
		return nil, fmt.Errorf("prepare track get lyrics: %w", err)
	}
	if r.stmtTrackSetLyrics, err = prep(queryTrackSetLyrics); err != nil {
		return nil, fmt.Errorf("prepare track set lyrics: %w", err)
	}
	if r.stmtActiveScanForLibrary, err = prep(queryActiveScanForLibrary); err != nil {
		return nil, fmt.Errorf("prepare active scan for library: %w", err)
	}
	if r.stmtAlbumsForFolder, err = prep(queryAlbumsForFolder); err != nil {
		return nil, fmt.Errorf("prepare albums for folder: %w", err)
	}
	if r.stmtAlbumDirs, err = prep(queryAlbumDirs); err != nil {
		return nil, fmt.Errorf("prepare album dirs: %w", err)
	}
	if r.stmtAlbumCoverInfo, err = prep(queryAlbumCoverInfo); err != nil {
		return nil, fmt.Errorf("prepare album cover info: %w", err)
	}
	if r.stmtAlbumFirstArt, err = prep(queryAlbumFirstArt); err != nil {
		return nil, fmt.Errorf("prepare album first art: %w", err)
	}
	if r.stmtAlbumSetCover, err = prep(queryAlbumSetCover); err != nil {
		return nil, fmt.Errorf("prepare album set cover: %w", err)
	}
	if r.stmtAlbumsNeedingCAA, err = prep(queryAlbumsNeedingCAA); err != nil {
		return nil, fmt.Errorf("prepare albums needing caa: %w", err)
	}
	if r.stmtReleaseTypeCandidates, err = prep(queryReleaseTypeCandidates); err != nil {
		return nil, fmt.Errorf("prepare release type candidates: %w", err)
	}
	if r.stmtAlbumSetEnrichedReleaseType, err = prep(queryAlbumSetEnrichedReleaseType); err != nil {
		return nil, fmt.Errorf("prepare set enriched release type: %w", err)
	}
	if r.stmtArtistCoverModes, err = prep(queryArtistCoverModes); err != nil {
		return nil, fmt.Errorf("prepare artist cover modes: %w", err)
	}
	if r.stmtArtistCoverModesForAlbum, err = prep(queryArtistCoverModesForAlbum); err != nil {
		return nil, fmt.Errorf("prepare artist cover modes for album: %w", err)
	}
	if r.stmtAlbumReleaseIDs, err = prep(queryAlbumReleaseIDs); err != nil {
		return nil, fmt.Errorf("prepare album release ids: %w", err)
	}
	if r.stmtAlbumReleaseIDModesForAlbum, err = prep(queryAlbumReleaseIDModesForAlbum); err != nil {
		return nil, fmt.Errorf("prepare album release id modes for album: %w", err)
	}
	if r.stmtAlbumDiscSubtitles, err = prep(queryAlbumDiscSubtitles); err != nil {
		return nil, fmt.Errorf("prepare album disc subtitles: %w", err)
	}
	if r.stmtAlbumDiscSubtitlesForAlbum, err = prep(queryAlbumDiscSubtitlesForAlbum); err != nil {
		return nil, fmt.Errorf("prepare album disc subtitles for album: %w", err)
	}
	if r.stmtAlbumDiscArt, err = prep(queryAlbumDiscArt); err != nil {
		return nil, fmt.Errorf("prepare album disc art: %w", err)
	}
	if r.stmtAlbumDiscArtForAlbum, err = prep(queryAlbumDiscArtForAlbum); err != nil {
		return nil, fmt.Errorf("prepare album disc art for album: %w", err)
	}
	if r.stmtArtistDisambiguation, err = prep(queryArtistDisambiguation); err != nil {
		return nil, fmt.Errorf("prepare artist disambiguation: %w", err)
	}
	if r.stmtArtistDisambiguationForAlbum, err = prep(queryArtistDisambiguationForAlbum); err != nil {
		return nil, fmt.Errorf("prepare artist disambiguation for album: %w", err)
	}
	if r.stmtArtistSetDisambiguation, err = prep(queryArtistSetDisambiguation); err != nil {
		return nil, fmt.Errorf("prepare artist set disambiguation: %w", err)
	}
	if r.stmtListAlbumIDs, err = prep(queryListAlbumIDs); err != nil {
		return nil, fmt.Errorf("prepare list album ids: %w", err)
	}
	if r.stmtMediaEmbedArtPaths, err = prep(queryMediaEmbedArtPaths); err != nil {
		return nil, fmt.Errorf("prepare media embed art paths: %w", err)
	}
	if r.stmtLibraryArtistsForLibrary, err = prep(queryLibraryArtistsForLibrary); err != nil {
		return nil, fmt.Errorf("prepare library artists for library: %w", err)
	}
	if r.stmtMediaStatsForLibrary, err = prep(queryMediaStatsForLibrary); err != nil {
		return nil, fmt.Errorf("prepare media stats for library: %w", err)
	}

	return r, nil
}

func (r *ScannerRepo) Copy(db DBExecutor) *ScannerRepo {
	return &ScannerRepo{
		db:                               db,
		base:                             r.base,
		stmtInsertScanRow:                r.stmtInsertScanRow,
		stmtScanRow:                      r.stmtScanRow,
		stmtLatestScanRow:                r.stmtLatestScanRow,
		stmtActiveScans:                  r.stmtActiveScans,
		stmtLatestPerLibrary:             r.stmtLatestPerLibrary,
		stmtInterruptOrphans:             r.stmtInterruptOrphans,
		stmtInterruptScan:                r.stmtInterruptScan,
		stmtScanWalkDone:                 r.stmtScanWalkDone,
		stmtScanBumpProcessed:            r.stmtScanBumpProcessed,
		stmtScanSetErrors:                r.stmtScanSetErrors,
		stmtScanComplete:                 r.stmtScanComplete,
		stmtDeleteAllScanFiles:           r.stmtDeleteAllScanFiles,
		stmtScanFileUpsert:               r.stmtScanFileUpsert,
		stmtScanFileSetMedia:             r.stmtScanFileSetMedia,
		stmtScanFileMtime:                r.stmtScanFileMtime,
		stmtLibraryFlag:                  r.stmtLibraryFlag,
		stmtLibraryResetFlags:            r.stmtLibraryResetFlags,
		stmtLibraryStatsSet:              r.stmtLibraryStatsSet,
		stmtLibraryTotalsSet:             r.stmtLibraryTotalsSet,
		stmtFolderUpsert:                 r.stmtFolderUpsert,
		stmtFolderSetCount:               r.stmtFolderSetCount,
		stmtMediaCountForFolder:          r.stmtMediaCountForFolder,
		stmtFolderList:                   r.stmtFolderList,
		stmtLibraryList:                  r.stmtLibraryList,
		stmtArtistUpsert:                 r.stmtArtistUpsert,
		stmtAlbumCreate:                  r.stmtAlbumCreate,
		stmtAlbumFinalize:                r.stmtAlbumFinalize,
		stmtTrackUpsert:                  r.stmtTrackUpsert,
		stmtMFArtistsClear:               r.stmtMFArtistsClear,
		stmtMFArtistAdd:                  r.stmtMFArtistAdd,
		stmtTrackPaths:                   r.stmtTrackPaths,
		stmtTrackDelete:                  r.stmtTrackDelete,
		stmtMediaStats:                   r.stmtMediaStats,
		stmtLibraryAlbums:                r.stmtLibraryAlbums,
		stmtLibraryArtists:               r.stmtLibraryArtists,
		stmtCountMediaFiles:              r.stmtCountMediaFiles,
		stmtDeleteOrphanAlbums:           r.stmtDeleteOrphanAlbums,
		stmtDeleteOrphanArtists:          r.stmtDeleteOrphanArtists,
		stmtAlbumAgg:                     r.stmtAlbumAgg,
		stmtAlbumAggForAlbum:             r.stmtAlbumAggForAlbum,
		stmtAlbumArtistModes:             r.stmtAlbumArtistModes,
		stmtAlbumArtistModesForAlbum:     r.stmtAlbumArtistModesForAlbum,
		stmtAlbumMainArtists:             r.stmtAlbumMainArtists,
		stmtAlbumMainArtistsForAlbum:     r.stmtAlbumMainArtistsForAlbum,
		stmtAlbumGenreModes:              r.stmtAlbumGenreModes,
		stmtAlbumGenreModesForAlbum:      r.stmtAlbumGenreModesForAlbum,
		stmtAlbumReleaseDates:            r.stmtAlbumReleaseDates,
		stmtAlbumReleaseDatesForAlbum:    r.stmtAlbumReleaseDatesForAlbum,
		stmtAlbumOriginalDates:           r.stmtAlbumOriginalDates,
		stmtAlbumOriginalDatesForAlbum:   r.stmtAlbumOriginalDatesForAlbum,
		stmtAlbumVersions:                r.stmtAlbumVersions,
		stmtAlbumVersionsForAlbum:        r.stmtAlbumVersionsForAlbum,
		stmtAlbumReleaseGroupIDs:         r.stmtAlbumReleaseGroupIDs,
		stmtAlbumReleaseGroupIDsForAlbum: r.stmtAlbumReleaseGroupIDsForAlbum,
		stmtAlbumExplicitModes:           r.stmtAlbumExplicitModes,
		stmtAlbumExplicitModesForAlbum:   r.stmtAlbumExplicitModesForAlbum,
		stmtAlbumLabels:                  r.stmtAlbumLabels,
		stmtAlbumLabelsForAlbum:          r.stmtAlbumLabelsForAlbum,
		stmtAlbumReleaseTypes:            r.stmtAlbumReleaseTypes,
		stmtAlbumReleaseTypesForAlbum:    r.stmtAlbumReleaseTypesForAlbum,
		stmtAlbumMoods:                   r.stmtAlbumMoods,
		stmtAlbumMoodsForAlbum:           r.stmtAlbumMoodsForAlbum,
		stmtAlbumArtTracks:               r.stmtAlbumArtTracks,
		stmtAlbumArtTracksForAlbum:       r.stmtAlbumArtTracksForAlbum,
		stmtFirstArtByArtist:             r.stmtFirstArtByArtist,
		stmtMaxLibraryScanAt:             r.stmtMaxLibraryScanAt,
		stmtArtistSetCover:               r.stmtArtistSetCover,
		stmtListArtistIDs:                r.stmtListArtistIDs,
		stmtMoodEnrichRows:               r.stmtMoodEnrichRows,
		stmtSetTrackMoods:                r.stmtSetTrackMoods,
		stmtSetAlbumMoods:                r.stmtSetAlbumMoods,
		stmtScanFileList:                 r.stmtScanFileList,
		stmtScanFileSetHash:              r.stmtScanFileSetHash,
		stmtScanFileDeleteByPrefix:       r.stmtScanFileDeleteByPrefix,
		stmtMediaFiles:                   r.stmtMediaFiles,
		stmtTrackMove:                    r.stmtTrackMove,
		stmtTrackGetLyrics:               r.stmtTrackGetLyrics,
		stmtTrackSetLyrics:               r.stmtTrackSetLyrics,
		stmtActiveScanForLibrary:         r.stmtActiveScanForLibrary,
		stmtAlbumsForFolder:              r.stmtAlbumsForFolder,
		stmtAlbumDirs:                    r.stmtAlbumDirs,
		stmtAlbumCoverInfo:               r.stmtAlbumCoverInfo,
		stmtAlbumFirstArt:                r.stmtAlbumFirstArt,
		stmtAlbumSetCover:                r.stmtAlbumSetCover,
		stmtAlbumsNeedingCAA:             r.stmtAlbumsNeedingCAA,
		stmtReleaseTypeCandidates:        r.stmtReleaseTypeCandidates,
		stmtAlbumSetEnrichedReleaseType:  r.stmtAlbumSetEnrichedReleaseType,
		stmtArtistCoverModes:             r.stmtArtistCoverModes,
		stmtArtistCoverModesForAlbum:     r.stmtArtistCoverModesForAlbum,
		stmtAlbumReleaseIDs:              r.stmtAlbumReleaseIDs,
		stmtAlbumReleaseIDModesForAlbum:  r.stmtAlbumReleaseIDModesForAlbum,
		stmtAlbumDiscSubtitles:           r.stmtAlbumDiscSubtitles,
		stmtAlbumDiscSubtitlesForAlbum:   r.stmtAlbumDiscSubtitlesForAlbum,
		stmtAlbumDiscArt:                 r.stmtAlbumDiscArt,
		stmtAlbumDiscArtForAlbum:         r.stmtAlbumDiscArtForAlbum,
		stmtArtistDisambiguation:         r.stmtArtistDisambiguation,
		stmtArtistDisambiguationForAlbum: r.stmtArtistDisambiguationForAlbum,
		stmtArtistSetDisambiguation:      r.stmtArtistSetDisambiguation,
		stmtListAlbumIDs:                 r.stmtListAlbumIDs,
		stmtMediaEmbedArtPaths:           r.stmtMediaEmbedArtPaths,
		stmtLibraryArtistsForLibrary:     r.stmtLibraryArtistsForLibrary,
		stmtMediaStatsForLibrary:         r.stmtMediaStatsForLibrary,
	}
}

// InsertScanRow inserts one scan row for a library.
func (r *ScannerRepo) InsertScanRow(ctx context.Context, startedAt time.Time, libraryID int) (int, error) {
	stmt := ResolveStmt(r.db, r.stmtInsertScanRow)
	res, err := stmt.ExecContext(ctx, startedAt, libraryID)
	if err != nil {
		return 0, err
	}
	id, err := res.LastInsertId()
	return int(id), err
}

func (r *ScannerRepo) scanRecord(row Scannable) (*ScanRecord, error) {
	rec := &ScanRecord{}
	err := row.Scan(&rec.ID, &rec.StartedAt, &rec.FinishedAt, &rec.Status, &rec.Phase, &rec.Total, &rec.Processed, &rec.ErrorsJSON, &rec.LibraryID)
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

// GetScanRow returns one scan row by id.
func (r *ScannerRepo) GetScanRow(ctx context.Context, id int) (*ScanRecord, error) {
	stmt := ResolveStmt(r.db, r.stmtScanRow)
	rec, err := r.scanRecord(stmt.QueryRowContext(ctx, id))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	return rec, nil
}

// ListActiveScans returns every scan row still 'scanning'.
func (r *ScannerRepo) ListActiveScans(ctx context.Context) ([]ScanRecord, error) {
	stmt := ResolveStmt(r.db, r.stmtActiveScans)
	rows, err := stmt.QueryContext(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []ScanRecord
	for rows.Next() {
		var rec ScanRecord
		if err := rows.Scan(&rec.ID, &rec.StartedAt, &rec.FinishedAt, &rec.Status, &rec.Phase, &rec.Total, &rec.Processed, &rec.ErrorsJSON, &rec.LibraryID); err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	return out, nil
}

// LatestPerLibrary returns the newest scan row per library.
func (r *ScannerRepo) LatestPerLibrary(ctx context.Context) ([]ScanRecord, error) {
	stmt := ResolveStmt(r.db, r.stmtLatestPerLibrary)
	rows, err := stmt.QueryContext(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []ScanRecord
	for rows.Next() {
		var rec ScanRecord
		if err := rows.Scan(&rec.ID, &rec.StartedAt, &rec.FinishedAt, &rec.Status, &rec.Phase, &rec.Total, &rec.Processed, &rec.ErrorsJSON, &rec.LibraryID); err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	return out, nil
}

func (r *ScannerRepo) ActiveScanForLibrary(ctx context.Context, libraryID int) (int, error) {
	stmt := ResolveStmt(r.db, r.stmtActiveScanForLibrary)
	var id int
	err := stmt.QueryRowContext(ctx, libraryID).Scan(&id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return 0, nil
		}
		return 0, err
	}
	return id, nil
}

// InterruptOrphans marks every stale 'scanning' row as interrupted.
func (r *ScannerRepo) InterruptOrphans(ctx context.Context, now time.Time) (int64, error) {
	stmt := ResolveStmt(r.db, r.stmtInterruptOrphans)
	res, err := stmt.ExecContext(ctx, now)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// InterruptScan marks one in-flight (or paused) scan interrupted (graceful stop, boot cleanup).
func (r *ScannerRepo) InterruptScan(ctx context.Context, id int, now time.Time) error {
	stmt := ResolveStmt(r.db, r.stmtInterruptScan)
	_, err := stmt.ExecContext(ctx, now, id)
	return err
}

// PauseScan marks a 'scanning' row paused at a pause gate.
func (r *ScannerRepo) PauseScan(ctx context.Context, id int) error {
	_, err := r.db.ExecContext(ctx,
		`UPDATE scan SET status = 'paused', phase = 'paused' WHERE id = ? AND status = 'scanning'`, id)
	return err
}

// ResumeScan transitions a 'paused' scan row back to 'scanning' in the 'walk' phase.
func (r *ScannerRepo) ResumeScan(ctx context.Context, id int) error {
	_, err := r.db.ExecContext(ctx,
		`UPDATE scan SET status = 'scanning', phase = 'walk' WHERE id = ? AND status = 'paused'`, id)
	return err
}

// ListPausedScans returns every 'paused' row.
func (r *ScannerRepo) ListPausedScans(ctx context.Context) ([]ScanRecord, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT id, started_at, finished_at, status, phase, total, processed, errors_json, library_id FROM scan WHERE status = 'paused' ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []ScanRecord
	for rows.Next() {
		var rec ScanRecord
		if err := rows.Scan(&rec.ID, &rec.StartedAt, &rec.FinishedAt, &rec.Status, &rec.Phase, &rec.Total, &rec.Processed, &rec.ErrorsJSON, &rec.LibraryID); err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	return out, nil
}

// ClearLibraryManifest deletes the root's manifest rows.
func (r *ScannerRepo) ClearLibraryManifest(ctx context.Context, root string) (int64, error) {
	like, args, havePfx := prefixLike("path", root)
	q := "DELETE FROM scan_file"
	if havePfx {
		q += " WHERE " + like
	}
	res, err := r.db.ExecContext(ctx, q, args...)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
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

// GetFileMtime returns the mtime (unix seconds) the scanner last saw for path; 0 when unknown.
func (r *ScannerRepo) GetFileMtime(ctx context.Context, path string) (int64, error) {
	var m int64
	err := ResolveStmt(r.db, r.stmtScanFileMtime).QueryRowContext(ctx, path).Scan(&m)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return m, err
}

// UpsertLibrary creates the library for path (or returns the existing id) and is safe to call on every scan.
func (r *ScannerRepo) UpsertLibrary(ctx context.Context, name, path string) (int, error) {
	return r.upsertLibrary(ctx, name, path, "")
}

// UpsertLibraryOwned is UpsertLibrary for a private upload library: the new row is owned by ownerUserID.
func (r *ScannerRepo) UpsertLibraryOwned(ctx context.Context, name, path, ownerUserID string) (int, error) {
	return r.upsertLibrary(ctx, name, path, ownerUserID)
}

func (r *ScannerRepo) upsertLibrary(ctx context.Context, name, path, ownerUserID string) (int, error) {
	now := time.Now()
	var id int
	var existName, existUser string
	err := r.db.QueryRowContext(ctx, queryLibraryGetByPathInfo, path).Scan(&id, &existName, &existUser)
	if err == nil {
		if existUser == "" && existName != name {
			if _, uerr := r.db.ExecContext(ctx, queryLibraryTouch, name, now, path); uerr != nil {
				return 0, uerr
			}
		}
		return id, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return 0, err
	}
	err = r.db.QueryRowContext(ctx, queryLibraryInsert, name, path, ownerUserID, now, now).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		// Lost a race on the insert; the row exists now.
		err = r.db.QueryRowContext(ctx, queryLibraryGetByPath, path).Scan(&id)
	}
	return id, err
}

// LibraryIDByPath returns the id of the library registered at the exact path, or 0 when none.
func (r *ScannerRepo) LibraryIDByPath(ctx context.Context, path string) (int, error) {
	var id int
	err := r.db.QueryRowContext(ctx, queryLibraryGetByPath, path).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return id, err
}

// RenameMediaPath rewrites a media row's file path and folder key in place (id is the primary key).
func (r *ScannerRepo) RenameMediaPath(ctx context.Context, trackID, path, folderID string) error {
	_, err := r.db.ExecContext(ctx, queryMediaPathRename, path, folderID, trackID)
	return err
}

// RenameScanFilePath rewrites a manifest row's path in place (path is unique).
func (r *ScannerRepo) RenameScanFilePath(ctx context.Context, oldPath, newPath string) error {
	_, err := r.db.ExecContext(ctx, queryScanFilePathRename, newPath, oldPath)
	return err
}

func (r *ScannerRepo) FlagLibraryScanning(ctx context.Context, id int) error {
	stmt := ResolveStmt(r.db, r.stmtLibraryFlag)
	_, err := stmt.ExecContext(ctx, time.Now(), id)
	return err
}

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

// SetLibraryTotals refreshes a library's aggregate totals WITHOUT touching last_scan_at or full_scan_in_progress.
func (r *ScannerRepo) SetLibraryTotals(ctx context.Context, id int, songs, albums, artists int, size int64, duration float64) error {
	stmt := ResolveStmt(r.db, r.stmtLibraryTotalsSet)
	_, err := stmt.ExecContext(ctx, songs, albums, artists, size, duration, time.Now(), id)
	return err
}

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

// MediaCountForFolder returns the number of committed media_file rows whose folder_id is id.
func (r *ScannerRepo) MediaCountForFolder(ctx context.Context, folderID string) (int, error) {
	stmt := ResolveStmt(r.db, r.stmtMediaCountForFolder)
	var n int
	err := stmt.QueryRowContext(ctx, folderID).Scan(&n)
	return n, err
}

// ListFolderIDs returns every folder row id (path).
func (r *ScannerRepo) ListFolderIDs(ctx context.Context) ([]string, error) {
	stmt := ResolveStmt(r.db, r.stmtFolderList)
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

// LibraryRow is one configured library.
type LibraryRow struct {
	ID   int
	Name string
	Path string
}

// ListLibraries returns every library row.
func (r *ScannerRepo) ListLibraries(ctx context.Context) ([]LibraryRow, error) {
	stmt := ResolveStmt(r.db, r.stmtLibraryList)
	rows, err := stmt.QueryContext(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []LibraryRow
	for rows.Next() {
		var l LibraryRow
		if err := rows.Scan(&l.ID, &l.Name, &l.Path); err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, nil
}

func (r *ScannerRepo) UpsertArtist(ctx context.Context, id, name, sortName string) error {
	stmt := ResolveStmt(r.db, r.stmtArtistUpsert)
	now := time.Now()
	_, err := stmt.ExecContext(ctx, id, name, name, sortName, now, now)
	return err
}

// SetArtistMBIDIfEmpty writes a tag-derived MusicBrainz artist id when the artist row currently lacks one.
func (r *ScannerRepo) SetArtistMBIDIfEmpty(ctx context.Context, id, mbid string) error {
	if mbid == "" {
		return nil
	}
	_, err := r.db.ExecContext(ctx,
		`UPDATE artist SET mbz_artist_id = ?, updated_at = ? WHERE id = ? AND mbz_artist_id = ''`,
		mbid, time.Now(), id)
	return err
}

type TrackMatchCandidate struct {
	ID             string
	Path           string
	FolderID       string
	Album          string
	DiscNumber     int
	TrackNumber    int
	ISRC           JSONSlice[string]
	MBZRecordingID string
	MBZTrackID     string
}

// ListLibraryTrackMatchCandidates returns matchable track fields for one library.
func (r *ScannerRepo) ListLibraryTrackMatchCandidates(ctx context.Context, libID int) ([]TrackMatchCandidate, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT id, path, COALESCE(folder_id, ''), album, disc_number, track_number,
		       isrc_json, mbz_recording_id, mbz_track_id
		FROM media_file
		WHERE library_id = ?`, libID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []TrackMatchCandidate
	for rows.Next() {
		var c TrackMatchCandidate
		if err := rows.Scan(&c.ID, &c.Path, &c.FolderID, &c.Album, &c.DiscNumber, &c.TrackNumber,
			&c.ISRC, &c.MBZRecordingID, &c.MBZTrackID); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// DeleteScanFileByPath removes a single manifest row when a file is replaced under a new name.
func (r *ScannerRepo) DeleteScanFileByPath(ctx context.Context, path string) error {
	_, err := r.db.ExecContext(ctx, `DELETE FROM scan_file WHERE path = ?`, path)
	return err
}

func (r *ScannerRepo) CreateAlbum(ctx context.Context, id string, libraryID int, name, sortName string) error {
	stmt := ResolveStmt(r.db, r.stmtAlbumCreate)
	now := time.Now()
	_, err := stmt.ExecContext(ctx, id, libraryID, name, name, now, now, sortName)
	return err
}

// AlbumAgg is the end-of-scan aggregate for one album, computed by the scanner engine from the raw per-album queries.
type AlbumAgg struct {
	ID                  string
	Name                string
	AlbumArtist         string
	AlbumArtistID       string
	ArtistsJSON         JSONSlice[types.ArtistID3]
	DisplayArtist       string
	MBZAlbumID          string
	Compilation         bool
	Genre               string
	GenresJSON          JSONSlice[types.ItemGenre]
	MoodsJSON           JSONSlice[string]
	SongCount           int
	Duration            float64
	Size                int64
	MinYear             int
	MaxYear             int
	EmbedArtPath        string
	ReleaseDate         string
	OriginalReleaseDate string
	Version             string
	MBZReleaseGroupID   string
	ExplicitStatus      string
	LabelsJSON          JSONSlice[types.RecordLabel]
	ReleaseTypesJSON    JSONSlice[string]
	DiscTitlesJSON      JSONSlice[types.DiscTitle]
	OrderAlbumName      string
	OrderArtistName     string
	SortAlbumName       string
	SortArtistName      string
}

// FinalizeAlbum writes the aggregated album data at the end of a scan.
func (r *ScannerRepo) FinalizeAlbum(ctx context.Context, a *AlbumAgg) error {
	stmt := ResolveStmt(r.db, r.stmtAlbumFinalize)
	if a.DiscTitlesJSON == nil {
		a.DiscTitlesJSON = JSONSlice[types.DiscTitle]{}
	}
	if a.LabelsJSON == nil {
		a.LabelsJSON = JSONSlice[types.RecordLabel]{}
	}
	if a.ReleaseTypesJSON == nil {
		a.ReleaseTypesJSON = JSONSlice[string]{}
	}
	_, err := stmt.ExecContext(ctx,
		a.Name, a.AlbumArtist, a.AlbumArtistID, a.ArtistsJSON, a.DisplayArtist,
		a.MBZAlbumID,
		a.MinYear, a.MaxYear, a.EmbedArtPath, a.Compilation,
		a.Genre, a.GenresJSON, a.MoodsJSON,
		a.OriginalReleaseDate, a.ReleaseDate, a.Version, a.MBZReleaseGroupID,
		a.LabelsJSON, a.ReleaseTypesJSON, a.ExplicitStatus,
		a.SongCount, a.Duration, a.Size,
		a.OrderAlbumName, a.OrderArtistName, a.SortAlbumName, a.SortArtistName,
		a.DiscTitlesJSON,
		time.Now(),
		a.ID,
	)
	return err
}

func (r *ScannerRepo) UpsertTrack(ctx context.Context, t *TrackModel) error {
	stmt := ResolveStmt(r.db, r.stmtTrackUpsert)
	now := time.Now()
	createdAt := t.CreatedAt
	if !createdAt.Valid {
		createdAt = sql.NullTime{Time: now, Valid: true}
	}
	lyrics := t.Lyrics
	if len(lyrics) == 0 {
		lyrics = []byte("[]")
	}
	_, err := stmt.ExecContext(ctx,
		t.ID, t.LibraryID, t.FolderID, t.Path, t.EmbedArtPath, t.Size, t.Suffix, t.BirthTime,
		t.Duration, t.BitRate, t.SampleRate, t.Channels, t.BitDepth, t.BPM,
		t.RGAlbumGain, t.RGAlbumPeak, t.RGTrackGain, t.RGTrackPeak, t.RGBaseGain, t.RGFallbackGain,
		t.Title, t.Album, t.Artist, t.ArtistID, t.AlbumArtist, t.AlbumID, t.Genre, t.Year,
		t.ReleaseDate, t.OriginalReleaseDate, t.Version, t.MBZReleaseGroupID, t.Label, t.ReleaseType,
		t.GenresJSON, t.ArtistsJSON, t.AlbumArtistsJSON, t.ContributorsJSON, t.MoodsJSON, t.ISRCJSON,
		t.TrackNumber, t.DiscNumber, t.OrderTitle, t.SortTitle, t.SortName, lyrics, t.Comment,
		t.MusicBrainzRecordingID, t.MusicBrainzTrackID, t.MBZAlbumReleaseID, t.ExplicitStatus,
		t.DisplayArtist, t.DisplayAlbumArtist, t.DisplayComposer,
		t.GroupingsJSON, t.Work, t.MBZWorkID, t.MovementName, t.MovementNumber, t.MovementCount,
		t.DiscSubtitle, t.DiscArtPath, t.Disambiguation,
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
func (r *ScannerRepo) ListTrackPaths(ctx context.Context) (map[string]string, error) {
	stmt := ResolveStmt(r.db, r.stmtTrackPaths)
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

// GetTrackPath returns the filesystem path for a single media_file row, or "" if not found.
func (r *ScannerRepo) GetTrackPath(ctx context.Context, id string) (string, error) {
	var path string
	err := r.db.QueryRowContext(ctx, `SELECT path FROM media_file WHERE id = ?`, id).Scan(&path)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return path, err
}

func (r *ScannerRepo) DeleteTrack(ctx context.Context, id string) error {
	stmt := ResolveStmt(r.db, r.stmtTrackDelete)
	_, err := stmt.ExecContext(ctx, id)
	return err
}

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
	var raw any
	err := stmt.QueryRowContext(ctx).Scan(&raw)
	return FlexTime(raw), err
}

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

var keepSeq uint64

func (r *ScannerRepo) deleteWhereNotInKeep(ctx context.Context, table, col, prefix string, keep map[string]bool) (int64, error) {
	like, likeArgs, havePfx := prefixLike(col, prefix)
	suffix := ""
	var args []any
	if havePfx {
		suffix = " AND " + like
		args = likeArgs
	}
	if len(keep) == 0 {
		q := "DELETE FROM " + table
		if havePfx {
			q += " WHERE " + like
		}
		res, err := r.db.ExecContext(ctx, q, args...)
		if err != nil {
			return 0, err
		}
		return res.RowsAffected()
	}
	ex, ownTx := r.db, false
	if _, isTx := r.db.(*sql.Tx); !isTx && r.base != nil {
		tx, err := r.base.BeginTx(ctx, nil)
		if err != nil {
			return 0, err
		}
		defer func() { _ = tx.Rollback() }()
		ex, ownTx = tx, true
	}
	name := fmt.Sprintf("onzoku_keep_%d", atomic.AddUint64(&keepSeq, 1))
	if _, err := ex.ExecContext(ctx, "CREATE TEMP TABLE "+name+" (v TEXT PRIMARY KEY)"); err != nil {
		return 0, err
	}
	ins, err := ex.PrepareContext(ctx, "INSERT INTO "+name+" (v) VALUES (?) ON CONFLICT (v) DO NOTHING")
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
	res, err := ex.ExecContext(ctx, "DELETE FROM "+table+
		" WHERE "+col+" NOT IN (SELECT v FROM "+name+")"+suffix, args...)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	if _, err := ex.ExecContext(ctx, `DROP TABLE `+name); err != nil {
		return 0, err
	}
	if ownTx {
		if err := ex.(*sql.Tx).Commit(); err != nil {
			return 0, err
		}
	}
	return n, nil
}

func prefixLike(col, prefix string) (string, []any, bool) {
	if prefix == "" {
		return "", nil, false
	}
	escaped := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(prefix + "/")
	return col + " LIKE ? ESCAPE '\\'", []any{escaped + "%"}, true
}

// DeleteScanFilesNotIn removes this root's manifest rows for files the walk did not reach.
func (r *ScannerRepo) DeleteScanFilesNotIn(ctx context.Context, root string, keep map[string]bool) (int64, error) {
	return r.deleteWhereNotInKeep(ctx, "scan_file", "path", root, keep)
}

// DeleteFoldersNotIn removes folder rows under root whose id is not in keep (keep is the walked directory set).
func (r *ScannerRepo) DeleteFoldersNotIn(ctx context.Context, root string, keep map[string]bool) (int64, error) {
	return r.deleteWhereNotInKeep(ctx, "folder", "id", root, keep)
}

// AlbumAggRow is one row of queryAlbumAgg.
type AlbumAggRow struct {
	AlbumID  string
	Count    int
	Duration float64
	Size     int64
	MinYear  int
	MaxYear  int
	Name     string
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
		var name sql.NullString
		if err := rows.Scan(&a.AlbumID, &a.Count, &a.Duration, &a.Size, &minYear, &maxYear, &name); err != nil {
			return nil, err
		}
		a.MinYear = int(minYear.Int64)
		a.MaxYear = int(maxYear.Int64)
		a.Name = name.String
		out = append(out, a)
	}
	return out, nil
}

// AlbumAggForAlbum returns the aggregate row for one album.
func (r *ScannerRepo) AlbumAggForAlbum(ctx context.Context, albumID string) ([]AlbumAggRow, error) {
	stmt := ResolveStmt(r.db, r.stmtAlbumAggForAlbum)
	rows, err := stmt.QueryContext(ctx, albumID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []AlbumAggRow
	for rows.Next() {
		var a AlbumAggRow
		var minYear, maxYear sql.NullInt64
		var name sql.NullString
		if err := rows.Scan(&a.AlbumID, &a.Count, &a.Duration, &a.Size, &minYear, &maxYear, &name); err != nil {
			return nil, err
		}
		a.MinYear = int(minYear.Int64)
		a.MaxYear = int(maxYear.Int64)
		a.Name = name.String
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

// AlbumMainArtists returns the distinct main (role=”) track artists per album, as (album_id, name, count) rows.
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

func (r *ScannerRepo) nameCountsWithArgs(ctx context.Context, stmt *sql.Stmt, what string, args ...any) ([]NameCount, error) {
	s := ResolveStmt(r.db, stmt)
	rows, err := s.QueryContext(ctx, args...)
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

// AlbumArtistModesForAlbum returns the album_artist mode rows for one album.
func (r *ScannerRepo) AlbumArtistModesForAlbum(ctx context.Context, albumID string) ([]NameCount, error) {
	return r.nameCountsWithArgs(ctx, r.stmtAlbumArtistModesForAlbum, "album artist modes for album", albumID)
}

// AlbumMainArtistsForAlbum returns the distinct main (role=”) track artists of one album.
func (r *ScannerRepo) AlbumMainArtistsForAlbum(ctx context.Context, albumID string) ([]NameCount, error) {
	return r.nameCountsWithArgs(ctx, r.stmtAlbumMainArtistsForAlbum, "album main artists for album", albumID)
}

// AlbumGenreModesForAlbum returns the genre mode rows for one album.
func (r *ScannerRepo) AlbumGenreModesForAlbum(ctx context.Context, albumID string) ([]NameCount, error) {
	return r.nameCountsWithArgs(ctx, r.stmtAlbumGenreModesForAlbum, "album genre modes for album", albumID)
}

// AlbumReleaseDateModes returns the release_date (DATE tag, full precision) mode rows per album.
func (r *ScannerRepo) AlbumReleaseDateModes(ctx context.Context) ([]NameCount, error) {
	return r.nameCounts(ctx, r.stmtAlbumReleaseDates, "album release dates")
}

// AlbumReleaseDateModesForAlbum is the one-album twin (single-file ingest).
func (r *ScannerRepo) AlbumReleaseDateModesForAlbum(ctx context.Context, albumID string) ([]NameCount, error) {
	return r.nameCountsWithArgs(ctx, r.stmtAlbumReleaseDatesForAlbum, "album release dates for album", albumID)
}

// AlbumOriginalDateModes returns the original_release_date (ORIGINALDATE tag) mode rows per album.
func (r *ScannerRepo) AlbumOriginalDateModes(ctx context.Context) ([]NameCount, error) {
	return r.nameCounts(ctx, r.stmtAlbumOriginalDates, "album original dates")
}

// AlbumOriginalDateModesForAlbum is the one-album twin.
func (r *ScannerRepo) AlbumOriginalDateModesForAlbum(ctx context.Context, albumID string) ([]NameCount, error) {
	return r.nameCountsWithArgs(ctx, r.stmtAlbumOriginalDatesForAlbum, "album original dates for album", albumID)
}

// AlbumVersionModes returns the version (VERSION tag) mode rows per album.
func (r *ScannerRepo) AlbumVersionModes(ctx context.Context) ([]NameCount, error) {
	return r.nameCounts(ctx, r.stmtAlbumVersions, "album versions")
}

// AlbumVersionModesForAlbum is the one-album twin.
func (r *ScannerRepo) AlbumVersionModesForAlbum(ctx context.Context, albumID string) ([]NameCount, error) {
	return r.nameCountsWithArgs(ctx, r.stmtAlbumVersionsForAlbum, "album versions for album", albumID)
}

// AlbumReleaseGroupIDModes returns the MusicBrainz release group id mode rows per album.
func (r *ScannerRepo) AlbumReleaseGroupIDModes(ctx context.Context) ([]NameCount, error) {
	return r.nameCounts(ctx, r.stmtAlbumReleaseGroupIDs, "album release group ids")
}

// AlbumReleaseGroupIDModesForAlbum is the one-album twin.
func (r *ScannerRepo) AlbumReleaseGroupIDModesForAlbum(ctx context.Context, albumID string) ([]NameCount, error) {
	return r.nameCountsWithArgs(ctx, r.stmtAlbumReleaseGroupIDsForAlbum, "album release group ids for album", albumID)
}

// AlbumExplicitModes returns the explicit_status mode rows per album.
func (r *ScannerRepo) AlbumExplicitModes(ctx context.Context) ([]NameCount, error) {
	return r.nameCounts(ctx, r.stmtAlbumExplicitModes, "album explicit modes")
}

// AlbumExplicitModesForAlbum is the one-album twin.
func (r *ScannerRepo) AlbumExplicitModesForAlbum(ctx context.Context, albumID string) ([]NameCount, error) {
	return r.nameCountsWithArgs(ctx, r.stmtAlbumExplicitModesForAlbum, "album explicit modes for album", albumID)
}

// AlbumLabelRows returns the distinct LABEL tag values per album (record labels; deterministic order for stable output).
func (r *ScannerRepo) AlbumLabelRows(ctx context.Context) (map[string][]string, error) {
	stmt := ResolveStmt(r.db, r.stmtAlbumLabels)
	rows, err := stmt.QueryContext(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[string][]string{}
	for rows.Next() {
		var albumID, label string
		if err := rows.Scan(&albumID, &label); err != nil {
			return nil, err
		}
		out[albumID] = append(out[albumID], label)
	}
	return out, nil
}

// AlbumLabelRowsForAlbum returns the distinct LABEL values for one album.
func (r *ScannerRepo) AlbumLabelRowsForAlbum(ctx context.Context, albumID string) ([]string, error) {
	stmt := ResolveStmt(r.db, r.stmtAlbumLabelsForAlbum)
	rows, err := stmt.QueryContext(ctx, albumID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var label string
		if err := rows.Scan(&label); err != nil {
			return nil, err
		}
		out = append(out, label)
	}
	return out, nil
}

// AlbumReleaseTypeRows returns the distinct RELEASETYPE tag values per album.
func (r *ScannerRepo) AlbumReleaseTypeRows(ctx context.Context) (map[string][]string, error) {
	stmt := ResolveStmt(r.db, r.stmtAlbumReleaseTypes)
	rows, err := stmt.QueryContext(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[string][]string{}
	for rows.Next() {
		var albumID, releaseType string
		if err := rows.Scan(&albumID, &releaseType); err != nil {
			return nil, err
		}
		out[albumID] = append(out[albumID], releaseType)
	}
	return out, nil
}

// AlbumReleaseTypeRowsForAlbum returns the distinct RELEASETYPE values for one album.
func (r *ScannerRepo) AlbumReleaseTypeRowsForAlbum(ctx context.Context, albumID string) ([]string, error) {
	stmt := ResolveStmt(r.db, r.stmtAlbumReleaseTypesForAlbum)
	rows, err := stmt.QueryContext(ctx, albumID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var releaseType string
		if err := rows.Scan(&releaseType); err != nil {
			return nil, err
		}
		out = append(out, releaseType)
	}
	return out, nil
}

// AlbumReleaseIDModesForAlbum returns the ALBUMRELEASEID mode rows for one album.
func (r *ScannerRepo) AlbumReleaseIDModesForAlbum(ctx context.Context, albumID string) ([]NameCount, error) {
	return r.nameCountsWithArgs(ctx, r.stmtAlbumReleaseIDModesForAlbum, "album release id modes for album", albumID)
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

// AlbumMoodsForAlbum returns the mood list for one album.
func (r *ScannerRepo) AlbumMoodsForAlbum(ctx context.Context, albumID string) (JSONSlice[string], error) {
	stmt := ResolveStmt(r.db, r.stmtAlbumMoodsForAlbum)
	rows, err := stmt.QueryContext(ctx, albumID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out JSONSlice[string]
	for rows.Next() {
		var moods JSONSlice[string]
		if err := rows.Scan(&moods); err != nil {
			return nil, err
		}
		out = append(out, moods...)
	}
	return out, nil
}

// MoodEnrichRow is one track row for the mood enrichment pass.
type MoodEnrichRow struct {
	ID      string
	Artist  string
	Title   string
	AlbumID string
	Moods   JSONSlice[string]
}

// MoodEnrichRows lists every track's id / artist / title / album / current moods.
func (r *ScannerRepo) MoodEnrichRows(ctx context.Context) ([]MoodEnrichRow, error) {
	stmt := ResolveStmt(r.db, r.stmtMoodEnrichRows)
	rows, err := stmt.QueryContext(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []MoodEnrichRow
	for rows.Next() {
		var (
			row MoodEnrichRow
			alb sql.NullString
		)
		if err := rows.Scan(&row.ID, &row.Artist, &row.Title, &alb, &row.Moods); err != nil {
			return nil, err
		}
		row.AlbumID = alb.String
		out = append(out, row)
	}
	return out, nil
}

// SetTrackMoods overwrites one track's moods_json.
func (r *ScannerRepo) SetTrackMoods(ctx context.Context, trackID string, moods JSONSlice[string]) error {
	_, err := ResolveStmt(r.db, r.stmtSetTrackMoods).ExecContext(ctx, moods, trackID)
	return err
}

func (r *ScannerRepo) SetAlbumMoods(ctx context.Context, albumID string, moods JSONSlice[string]) error {
	_, err := ResolveStmt(r.db, r.stmtSetAlbumMoods).ExecContext(ctx, moods, albumID)
	return err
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

// AlbumArtTracksForAlbum returns the embedded-art tracks of one album, ordered by track_number, path.
func (r *ScannerRepo) AlbumArtTracksForAlbum(ctx context.Context, albumID string) ([]AlbumArtTrack, error) {
	stmt := ResolveStmt(r.db, r.stmtAlbumArtTracksForAlbum)
	rows, err := stmt.QueryContext(ctx, albumID)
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

// FirstArtByArtist returns the embedded-art file of the first track by an artist (artist cover fallback), or "" when none.
func (r *ScannerRepo) FirstArtByArtist(ctx context.Context, artistID string) (string, error) {
	stmt := ResolveStmt(r.db, r.stmtFirstArtByArtist)
	var p string
	err := stmt.QueryRowContext(ctx, artistID).Scan(&p)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return p, err
}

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

// ListScanFiles snapshots the whole manifest (the diff's old-side input; taken BEFORE the walk overwrites rows,).
func (r *ScannerRepo) ListScanFiles(ctx context.Context) ([]ScanFileRow, error) {
	stmt := ResolveStmt(r.db, r.stmtScanFileList)
	rows, err := stmt.QueryContext(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []ScanFileRow
	for rows.Next() {
		var f ScanFileRow
		var hash sql.NullString
		var mfID sql.NullString
		if err := rows.Scan(&f.Path, &f.Type, &f.Mtime, &f.Size, &hash, &mfID); err != nil {
			return nil, err
		}
		f.Hash = hash.String
		f.MediaFileID = mfID.String
		out = append(out, f)
	}
	return out, nil
}

// SetScanFileHash persists a lazily computed content hash.
func (r *ScannerRepo) SetScanFileHash(ctx context.Context, path, hash string) error {
	stmt := ResolveStmt(r.db, r.stmtScanFileSetHash)
	_, err := stmt.ExecContext(ctx, hash, path)
	return err
}

// DeleteScanFilesByPrefix removes a library's manifest rows (per-library force-rescan,).
func (r *ScannerRepo) DeleteScanFilesByPrefix(ctx context.Context, prefix string) (int64, error) {
	stmt := ResolveStmt(r.db, r.stmtScanFileDeleteByPrefix)
	p := strings.TrimRight(prefix, "/") + "/"
	pat := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(p) + `%`
	res, err := stmt.ExecContext(ctx, pat)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// ListMediaFiles returns (path → row) for every media_file row: the diff's third input.
func (r *ScannerRepo) ListMediaFiles(ctx context.Context) (map[string]TrackRef, error) {
	stmt := ResolveStmt(r.db, r.stmtMediaFiles)
	rows, err := stmt.QueryContext(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[string]TrackRef{}
	for rows.Next() {
		var t TrackRef
		if err := rows.Scan(&t.Path, &t.ID, &t.AlbumID, &t.ArtistID); err != nil {
			return nil, err
		}
		out[t.Path] = t
	}
	return out, nil
}

// AlbumReleaseIDModes returns (album_id, release id, count) rows sorted by album, count desc, id asc.
func (r *ScannerRepo) AlbumReleaseIDModes(ctx context.Context) ([]NameCount, error) {
	return r.nameCounts(ctx, r.stmtAlbumReleaseIDs, "album release id modes")
}

// AlbumDiscValue is one (album, disc) aggregate: the disc subtitle mode or the first disc-art path.
type AlbumDiscValue struct {
	AlbumID    string
	DiscNumber int
	Value      string
}

// AlbumDiscSubtitles returns (album, disc, subtitle mode) rows sorted by album, disc, count desc, subtitle asc.
func (r *ScannerRepo) AlbumDiscSubtitles(ctx context.Context) ([]AlbumDiscValue, error) {
	return r.albumDiscValues(ctx, r.stmtAlbumDiscSubtitles, "album disc subtitles")
}

// AlbumDiscArt returns (album, disc, first disc-art path) rows ordered by album, disc, track_number, path.
func (r *ScannerRepo) AlbumDiscArt(ctx context.Context) ([]AlbumDiscValue, error) {
	return r.albumDiscValues(ctx, r.stmtAlbumDiscArt, "album disc art")
}

func (r *ScannerRepo) albumDiscValues(ctx context.Context, stmt *sql.Stmt, what string) ([]AlbumDiscValue, error) {
	rows, err := ResolveStmt(r.db, stmt).QueryContext(ctx)
	if err != nil {
		return nil, fmt.Errorf("query %s: %w", what, err)
	}
	defer func() { _ = rows.Close() }()
	var out []AlbumDiscValue
	for rows.Next() {
		var v AlbumDiscValue
		if err := rows.Scan(&v.AlbumID, &v.DiscNumber, &v.Value); err != nil {
			return nil, fmt.Errorf("scan %s: %w", what, err)
		}
		out = append(out, v)
	}
	return out, nil
}

func (r *ScannerRepo) albumDiscValuesWithArgs(ctx context.Context, stmt *sql.Stmt, what string, args ...any) ([]AlbumDiscValue, error) {
	rows, err := ResolveStmt(r.db, stmt).QueryContext(ctx, args...)
	if err != nil {
		return nil, fmt.Errorf("query %s: %w", what, err)
	}
	defer func() { _ = rows.Close() }()
	var out []AlbumDiscValue
	for rows.Next() {
		var v AlbumDiscValue
		if err := rows.Scan(&v.AlbumID, &v.DiscNumber, &v.Value); err != nil {
			return nil, fmt.Errorf("scan %s: %w", what, err)
		}
		out = append(out, v)
	}
	return out, nil
}

// AlbumDiscSubtitlesForAlbum returns the per-disc subtitle modes of one album.
func (r *ScannerRepo) AlbumDiscSubtitlesForAlbum(ctx context.Context, albumID string) ([]AlbumDiscValue, error) {
	return r.albumDiscValuesWithArgs(ctx, r.stmtAlbumDiscSubtitlesForAlbum, "album disc subtitles for album", albumID)
}

// AlbumDiscArtForAlbum returns the per-disc first disc-art paths of one album.
func (r *ScannerRepo) AlbumDiscArtForAlbum(ctx context.Context, albumID string) ([]AlbumDiscValue, error) {
	return r.albumDiscValuesWithArgs(ctx, r.stmtAlbumDiscArtForAlbum, "album disc art for album", albumID)
}

// ArtistDisambiguationMode is one (artist, disambiguation) mode row.
type ArtistDisambiguationMode struct {
	ArtistID string
	Value    string
}

// ArtistDisambiguationModes returns (artist_id, disambiguation, count) rows sorted by artist, count desc, value asc.
func (r *ScannerRepo) ArtistDisambiguationModes(ctx context.Context) ([]ArtistDisambiguationMode, error) {
	rows, err := ResolveStmt(r.db, r.stmtArtistDisambiguation).QueryContext(ctx)
	if err != nil {
		return nil, fmt.Errorf("query artist disambiguation: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []ArtistDisambiguationMode
	for rows.Next() {
		var v ArtistDisambiguationMode
		var c int
		if err := rows.Scan(&v.ArtistID, &v.Value, &c); err != nil {
			return nil, fmt.Errorf("scan artist disambiguation: %w", err)
		}
		out = append(out, v)
	}
	return out, nil
}

// ArtistDisambiguationModesForAlbum returns the disambiguation mode rows for artists with tracks in one album.
func (r *ScannerRepo) ArtistDisambiguationModesForAlbum(ctx context.Context, albumID string) ([]ArtistDisambiguationMode, error) {
	rows, err := ResolveStmt(r.db, r.stmtArtistDisambiguationForAlbum).QueryContext(ctx, albumID)
	if err != nil {
		return nil, fmt.Errorf("query artist disambiguation for album: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []ArtistDisambiguationMode
	for rows.Next() {
		var v ArtistDisambiguationMode
		var c int
		if err := rows.Scan(&v.ArtistID, &v.Value, &c); err != nil {
			return nil, fmt.Errorf("scan artist disambiguation for album: %w", err)
		}
		out = append(out, v)
	}
	return out, nil
}

// SetArtistDisambiguation stores the mode disambiguation on the artist row.
func (r *ScannerRepo) SetArtistDisambiguation(ctx context.Context, artistID, d string) error {
	_, err := ResolveStmt(r.db, r.stmtArtistSetDisambiguation).ExecContext(ctx, d, time.Now(), artistID)
	return err
}

// MoveTrack re-links a media_file row to a new path/folder (move detection,: track ID and all history preserved).
func (r *ScannerRepo) MoveTrack(ctx context.Context, id, newPath, newFolderID string) error {
	stmt := ResolveStmt(r.db, r.stmtTrackMove)
	_, err := stmt.ExecContext(ctx, newPath, newFolderID, time.Now(), id)
	return err
}

// GetLyrics returns the stored lyrics JSON list for a track.
func (r *ScannerRepo) GetLyrics(ctx context.Context, trackID string) ([]byte, error) {
	stmt := ResolveStmt(r.db, r.stmtTrackGetLyrics)
	var lyrics []byte
	err := stmt.QueryRowContext(ctx, trackID).Scan(&lyrics)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return lyrics, err
}

// SetLyrics replaces the stored lyrics JSON list for a track.
func (r *ScannerRepo) SetLyrics(ctx context.Context, trackID string, lyrics []byte) error {
	if len(lyrics) == 0 {
		lyrics = []byte("[]")
	}
	stmt := ResolveStmt(r.db, r.stmtTrackSetLyrics)
	_, err := stmt.ExecContext(ctx, string(lyrics), time.Now(), trackID)
	return err
}

// AlbumsForFolder lists the distinct albums with tracks in a folder.
func (r *ScannerRepo) AlbumsForFolder(ctx context.Context, folderID string) ([]string, error) {
	stmt := ResolveStmt(r.db, r.stmtAlbumsForFolder)
	rows, err := stmt.QueryContext(ctx, folderID)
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

// AlbumDirs lists the distinct track folders of an album.
func (r *ScannerRepo) AlbumDirs(ctx context.Context, albumID string) ([]string, error) {
	stmt := ResolveStmt(r.db, r.stmtAlbumDirs)
	rows, err := stmt.QueryContext(ctx, albumID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var d string
		if err := rows.Scan(&d); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, nil
}

// AlbumCoverInfo returns an album's cover state of record.
func (r *ScannerRepo) AlbumCoverInfo(ctx context.Context, albumID string) (*AlbumCoverInfo, error) {
	stmt := ResolveStmt(r.db, r.stmtAlbumCoverInfo)
	var c AlbumCoverInfo
	err := stmt.QueryRowContext(ctx, albumID).Scan(&c.MbzAlbumID, &c.CoverSource, &c.EmbedArtPath, &c.SmallURL, &c.MediumURL, &c.LargeURL)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &c, nil
}

// AlbumFirstArt returns the first track's embedded-art file for an album (the chain's 'embedded' source), or "" when none.
func (r *ScannerRepo) AlbumFirstArt(ctx context.Context, albumID string) (string, error) {
	stmt := ResolveStmt(r.db, r.stmtAlbumFirstArt)
	var p string
	err := stmt.QueryRowContext(ctx, albumID).Scan(&p)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return p, err
}

// SetAlbumCover stores the resolved cover: the canonical path in embed_art_path, the tier URLs, and the source of record.
func (r *ScannerRepo) SetAlbumCover(ctx context.Context, albumID, smallURL, mediumURL, largeURL, canonical, source string) error {
	stmt := ResolveStmt(r.db, r.stmtAlbumSetCover)
	_, err := stmt.ExecContext(ctx, smallURL, mediumURL, largeURL, canonical, source, time.Now(), albumID)
	return err
}

func (r *ScannerRepo) AlbumsNeedingCAA(ctx context.Context) ([]CAACandidate, error) {
	stmt := ResolveStmt(r.db, r.stmtAlbumsNeedingCAA)
	rows, err := stmt.QueryContext(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []CAACandidate
	for rows.Next() {
		var c CAACandidate
		if err := rows.Scan(&c.AlbumID, &c.MbzAlbumID, &c.MbzReleaseGroupID); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, nil
}

func (r *ScannerRepo) ReleaseTypeCandidates(ctx context.Context) ([]ReleaseTypeCandidate, error) {
	stmt := ResolveStmt(r.db, r.stmtReleaseTypeCandidates)
	rows, err := stmt.QueryContext(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []ReleaseTypeCandidate
	for rows.Next() {
		var c ReleaseTypeCandidate
		if err := rows.Scan(
			&c.AlbumID, &c.Name, &c.AlbumArtist, &c.ReleaseTypesJSON,
			&c.MbzReleaseGroupID, &c.SongCount, &c.Duration,
			&c.EnrichedReleaseType, &c.EnrichedReleaseTypeSource,
		); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, nil
}

// SetAlbumEnrichedReleaseType writes the enrichment result for one album (the pass is the only writer of the two columns).
func (r *ScannerRepo) SetAlbumEnrichedReleaseType(ctx context.Context, albumID, releaseType, source string) error {
	stmt := ResolveStmt(r.db, r.stmtAlbumSetEnrichedReleaseType)
	_, err := stmt.ExecContext(ctx, releaseType, source, time.Now(), albumID)
	return err
}

// ArtistCoverModes returns (artist, album cover, album count) rows sorted by artist, count desc, cover path asc.
func (r *ScannerRepo) ArtistCoverModes(ctx context.Context) ([]ArtistCoverCount, error) {
	stmt := ResolveStmt(r.db, r.stmtArtistCoverModes)
	rows, err := stmt.QueryContext(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []ArtistCoverCount
	for rows.Next() {
		var c ArtistCoverCount
		if err := rows.Scan(&c.ArtistID, &c.Cover, &c.Count); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, nil
}

// ArtistCoverModesForAlbum returns (artist, album cover, album count) rows restricted to one album.
func (r *ScannerRepo) ArtistCoverModesForAlbum(ctx context.Context, albumID string) ([]ArtistCoverCount, error) {
	stmt := ResolveStmt(r.db, r.stmtArtistCoverModesForAlbum)
	rows, err := stmt.QueryContext(ctx, albumID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []ArtistCoverCount
	for rows.Next() {
		var c ArtistCoverCount
		if err := rows.Scan(&c.ArtistID, &c.Cover, &c.Count); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, nil
}

// ListAlbumIDs returns every album id (covers phase iteration).
func (r *ScannerRepo) ListAlbumIDs(ctx context.Context) ([]string, error) {
	stmt := ResolveStmt(r.db, r.stmtListAlbumIDs)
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

// MediaEmbedArtPaths returns the distinct embedded-art files referenced by track rows (orphan-cleanup keep set,).
func (r *ScannerRepo) MediaEmbedArtPaths(ctx context.Context) (map[string]bool, error) {
	stmt := ResolveStmt(r.db, r.stmtMediaEmbedArtPaths)
	rows, err := stmt.QueryContext(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[string]bool{}
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return nil, err
		}
		out[p] = true
	}
	return out, nil
}

// LibraryArtistCount counts distinct referenced artists in one library.
func (r *ScannerRepo) LibraryArtistCount(ctx context.Context, libraryID int) (int, error) {
	stmt := ResolveStmt(r.db, r.stmtLibraryArtistsForLibrary)
	var n int
	err := stmt.QueryRowContext(ctx, libraryID).Scan(&n)
	return n, err
}

// LibraryMediaStats returns (count, size, duration) for one library.
func (r *ScannerRepo) LibraryMediaStats(ctx context.Context, libraryID int) (int, int64, float64, error) {
	stmt := ResolveStmt(r.db, r.stmtMediaStatsForLibrary)
	var n int
	var size, dur float64
	err := stmt.QueryRowContext(ctx, libraryID).Scan(&n, &size, &dur)
	return n, int64(size), dur, err
}
