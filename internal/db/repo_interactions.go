package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

const (
	// --- Stats (Stars/Ratings) ---
	queryUpsertTrackStats = `INSERT OR REPLACE INTO track_stats (user_id, media_file_id, play_count, play_date, rating, starred, starred_at) 
		VALUES (?, ?, (SELECT play_count FROM track_stats WHERE user_id = ? AND media_file_id = ?), (SELECT play_date FROM track_stats WHERE user_id = ? AND media_file_id = ?), ?, ?, ?)`

	queryUpsertAlbumStats = `INSERT OR REPLACE INTO album_stats (user_id, album_id, rating, starred, starred_at) 
		VALUES (?, ?, (SELECT rating FROM album_stats WHERE user_id = ? AND album_id = ?), ?, ?)`

	queryUpsertArtistStats = `INSERT OR REPLACE INTO artist_stats (user_id, artist_id, rating, starred, starred_at) 
		VALUES (?, ?, (SELECT rating FROM artist_stats WHERE user_id = ? AND artist_id = ?), ?, ?)`

	// --- Starred Lists (IDs only, to be hydrated by specific Repos) ---
	queryGetStarredTracks  = `SELECT media_file_id FROM track_stats WHERE user_id = ? AND starred = 1 ORDER BY starred_at DESC`
	queryGetStarredAlbums  = `SELECT album_id FROM album_stats WHERE user_id = ? AND starred = 1 ORDER BY starred_at DESC`
	queryGetStarredArtists = `SELECT artist_id FROM artist_stats WHERE user_id = ? AND starred = 1 ORDER BY starred_at DESC`

	// --- Scrobbles ---
	queryAddScrobble = `INSERT INTO scrobbles (user_id, media_file_id, submission_time) VALUES (?, ?, ?)`

	// --- Bookmarks ---
	queryGetBookmarks   = `SELECT media_file_id, user_id, position, comment, created_at, updated_at FROM bookmark WHERE user_id = ? ORDER BY updated_at DESC`
	queryUpsertBookmark = `INSERT OR REPLACE INTO bookmark (user_id, media_file_id, position, comment, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?)`
	queryDeleteBookmark = `DELETE FROM bookmark WHERE user_id = ? AND media_file_id = ?`

	// --- Chat ---
	queryGetChatMessages = `SELECT c.id, c.user_id, u.user_name, c.time, c.message FROM chat_message c JOIN user u ON u.id = c.user_id WHERE c.time > ? ORDER BY c.time`
	queryAddChatMessage  = `INSERT INTO chat_message (user_id, time, message) VALUES (?, ?, ?)`

	// --- Sharing ---
	queryGetShares     = `SELECT s.id, s.user_id, u.user_name, s.description, s.visit_count, s.expires, s.last_visited, s.created_at FROM share s JOIN user u ON u.id = s.user_id WHERE s.user_id = ?`
	queryGetShare      = `SELECT s.id, s.user_id, u.user_name, s.description, s.visit_count, s.expires, s.last_visited, s.created_at FROM share s JOIN user u ON u.id = s.user_id WHERE s.id = ?`
	queryCreateShare   = `INSERT INTO share (id, user_id, description, visit_count, expires, created_at) VALUES (?, ?, ?, ?, ?, ?)`
	queryUpdateShare   = `UPDATE share SET description = ?, expires = ? WHERE id = ?`
	queryDeleteShare   = `DELETE FROM share WHERE id = ?`
	queryAddShareFile  = `INSERT INTO share_file (share_id, media_file_id) VALUES (?, ?)`
	queryGetShareFiles = `SELECT media_file_id FROM share_file WHERE share_id = ?`

	// --- Stats ---
	queryGetTrackStatsModel = `SELECT play_count, play_date, rating, starred, starred_at FROM track_stats WHERE user_id = ? AND media_file_id = ?`
	querySetTrackStatsModel = `INSERT OR REPLACE INTO track_stats (user_id, media_file_id, play_count, play_date, rating, starred, starred_at) VALUES (?, ?, ?, ?, ?, ?, ?)`

	queryGetAlbumStatsModel = `SELECT rating, starred, starred_at FROM album_stats WHERE user_id = ? AND album_id = ?`
	querySetAlbumStatsModel = `INSERT OR REPLACE INTO album_stats (user_id, album_id, rating, starred, starred_at) VALUES (?, ?, ?, ?, ?)`

	queryGetArtistStatsModel = `SELECT rating, starred, starred_at FROM artist_stats WHERE user_id = ? AND artist_id = ?`
	querySetArtistStatsModel = `INSERT OR REPLACE INTO artist_stats (user_id, artist_id, rating, starred, starred_at) VALUES (?, ?, ?, ?, ?)`
)

type InteractionRepo struct {
	db DBExecutor

	stmtUpsertTrackStats  *sql.Stmt
	stmtUpsertAlbumStats  *sql.Stmt
	stmtUpsertArtistStats *sql.Stmt

	stmtGetStarredTracks  *sql.Stmt
	stmtGetStarredAlbums  *sql.Stmt
	stmtGetStarredArtists *sql.Stmt

	stmtAddScrobble     *sql.Stmt
	stmtGetBookmarks    *sql.Stmt
	stmtUpsertBookmark  *sql.Stmt
	stmtDeleteBookmark  *sql.Stmt
	stmtGetChatMessages *sql.Stmt
	stmtAddChatMessage  *sql.Stmt
	stmtGetShares       *sql.Stmt
	stmtGetShare        *sql.Stmt
	stmtUpdateShare     *sql.Stmt
	stmtDeleteShare     *sql.Stmt
	stmtAddShareFile    *sql.Stmt
	stmtGetShareFiles   *sql.Stmt

	stmtGetTrackStats  *sql.Stmt
	stmtSetTrackStats  *sql.Stmt
	stmtGetAlbumStats  *sql.Stmt
	stmtSetAlbumStats  *sql.Stmt
	stmtGetArtistStats *sql.Stmt
	stmtSetArtistStats *sql.Stmt
}

func NewInteractionRepo(db DBExecutor) (*InteractionRepo, error) {
	r := &InteractionRepo{db: db}
	var err error

	stmts := []struct {
		ptr **sql.Stmt
		sql string
	}{
		{&r.stmtUpsertTrackStats, queryUpsertTrackStats},
		{&r.stmtUpsertAlbumStats, queryUpsertAlbumStats},
		{&r.stmtUpsertArtistStats, queryUpsertArtistStats},
		{&r.stmtGetStarredTracks, queryGetStarredTracks},
		{&r.stmtGetStarredAlbums, queryGetStarredAlbums},
		{&r.stmtGetStarredArtists, queryGetStarredArtists},
		{&r.stmtAddScrobble, queryAddScrobble},
		{&r.stmtGetBookmarks, queryGetBookmarks},
		{&r.stmtUpsertBookmark, queryUpsertBookmark},
		{&r.stmtDeleteBookmark, queryDeleteBookmark},
		{&r.stmtGetChatMessages, queryGetChatMessages},
		{&r.stmtAddChatMessage, queryAddChatMessage},
		{&r.stmtGetShares, queryGetShares},
		{&r.stmtGetShare, queryGetShare},
		{&r.stmtUpdateShare, queryUpdateShare},
		{&r.stmtDeleteShare, queryDeleteShare},
		{&r.stmtAddShareFile, queryAddShareFile},
		{&r.stmtGetShareFiles, queryGetShareFiles},
		{&r.stmtGetTrackStats, queryGetTrackStatsModel},
		{&r.stmtSetTrackStats, querySetTrackStatsModel},
		{&r.stmtGetAlbumStats, queryGetAlbumStatsModel},
		{&r.stmtSetAlbumStats, querySetAlbumStatsModel},
		{&r.stmtGetArtistStats, queryGetArtistStatsModel},
		{&r.stmtSetArtistStats, querySetArtistStatsModel},
	}

	for _, s := range stmts {
		if *s.ptr, err = db.PrepareContext(context.Background(), s.sql); err != nil {
			return nil, fmt.Errorf("prepare interaction statement (%s): %w", s.sql, err)
		}
	}

	return r, nil
}

func (r *InteractionRepo) Copy(db DBExecutor) *InteractionRepo {
	return &InteractionRepo{
		db:                   db,
		stmtUpsertTrackStats: r.stmtUpsertTrackStats, stmtUpsertAlbumStats: r.stmtUpsertAlbumStats, stmtUpsertArtistStats: r.stmtUpsertArtistStats,
		stmtGetStarredTracks: r.stmtGetStarredTracks, stmtGetStarredAlbums: r.stmtGetStarredAlbums, stmtGetStarredArtists: r.stmtGetStarredArtists,
		stmtAddScrobble: r.stmtAddScrobble, stmtGetBookmarks: r.stmtGetBookmarks, stmtUpsertBookmark: r.stmtUpsertBookmark,
		stmtDeleteBookmark: r.stmtDeleteBookmark, stmtGetChatMessages: r.stmtGetChatMessages, stmtAddChatMessage: r.stmtAddChatMessage,
		stmtGetShares: r.stmtGetShares, stmtGetShare: r.stmtGetShare, stmtUpdateShare: r.stmtUpdateShare, stmtDeleteShare: r.stmtDeleteShare,
		stmtAddShareFile: r.stmtAddShareFile, stmtGetShareFiles: r.stmtGetShareFiles,
		stmtGetTrackStats: r.stmtGetTrackStats, stmtSetTrackStats: r.stmtSetTrackStats,
		stmtGetAlbumStats: r.stmtGetAlbumStats, stmtSetAlbumStats: r.stmtSetAlbumStats,
		stmtGetArtistStats: r.stmtGetArtistStats, stmtSetArtistStats: r.stmtSetArtistStats,
	}
}

// --- Starred Fetchers ---

func (r *InteractionRepo) GetStarredTrackIDs(ctx context.Context, userID string) ([]string, error) {
	stmt := ResolveStmt(r.db, r.stmtGetStarredTracks)
	rows, err := stmt.QueryContext(ctx, userID)
	if err != nil {
		return nil, err
	}
	defer func(rows *sql.Rows) {
		_ = rows.Close()
	}(rows)
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, nil
}

func (r *InteractionRepo) GetStarredAlbumIDs(ctx context.Context, userID string) ([]string, error) {
	stmt := ResolveStmt(r.db, r.stmtGetStarredAlbums)
	rows, err := stmt.QueryContext(ctx, userID)
	if err != nil {
		return nil, err
	}
	defer func(rows *sql.Rows) {
		_ = rows.Close()
	}(rows)
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, nil
}

func (r *InteractionRepo) GetStarredArtistIDs(ctx context.Context, userID string) ([]string, error) {
	stmt := ResolveStmt(r.db, r.stmtGetStarredArtists)
	rows, err := stmt.QueryContext(ctx, userID)
	if err != nil {
		return nil, err
	}
	defer func(rows *sql.Rows) {
		_ = rows.Close()
	}(rows)
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, nil
}

// --- Stats Upserts ---

func (r *InteractionRepo) SetTrackStarred(ctx context.Context, userID, trackID string, starred bool) error {
	stmt := ResolveStmt(r.db, r.stmtUpsertTrackStats)
	var starredAt sql.NullTime
	if starred {
		starredAt = NullTimePtr(time.Now())
	}
	// We use subqueries in the SQL to preserve existing play_count/date
	_, err := stmt.ExecContext(ctx, userID, trackID, userID, trackID, userID, trackID, 0, starred, starredAt)
	return err
}

func (r *InteractionRepo) SetAlbumStarred(ctx context.Context, userID, albumID string, starred bool) error {
	stmt := ResolveStmt(r.db, r.stmtUpsertAlbumStats)
	var starredAt sql.NullTime
	if starred {
		starredAt = NullTimePtr(time.Now())
	}
	_, err := stmt.ExecContext(ctx, userID, albumID, userID, albumID, starred, starredAt)
	return err
}

func (r *InteractionRepo) SetArtistStarred(ctx context.Context, userID, artistID string, starred bool) error {
	stmt := ResolveStmt(r.db, r.stmtUpsertArtistStats)
	var starredAt sql.NullTime
	if starred {
		starredAt = NullTimePtr(time.Now())
	}
	_, err := stmt.ExecContext(ctx, userID, artistID, userID, artistID, starred, starredAt)
	return err
}

// --- Scrobbles ---

func (r *InteractionRepo) AddScrobble(ctx context.Context, userID, trackID string) error {
	stmt := ResolveStmt(r.db, r.stmtAddScrobble)
	_, err := stmt.ExecContext(ctx, userID, trackID, time.Now().UnixMilli())
	return err
}

// --- Bookmarks ---

func (r *InteractionRepo) GetBookmarks(ctx context.Context, userID string) ([]*BookmarkModel, error) {
	stmt := ResolveStmt(r.db, r.stmtGetBookmarks)
	rows, err := stmt.QueryContext(ctx, userID)
	if err != nil {
		return nil, err
	}
	defer func(rows *sql.Rows) {
		_ = rows.Close()
	}(rows)
	var out []*BookmarkModel
	for rows.Next() {
		b := &BookmarkModel{}
		if err := rows.Scan(&b.MediaFileID, &b.UserID, &b.Position, &b.Comment, &b.CreatedAt, &b.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, nil
}

func (r *InteractionRepo) SetBookmark(ctx context.Context, userID, trackID string, position float64, comment string) error {
	stmt := ResolveStmt(r.db, r.stmtUpsertBookmark)
	now := time.Now()
	_, err := stmt.ExecContext(ctx, userID, trackID, position, comment, now, now)
	return err
}

func (r *InteractionRepo) DeleteBookmark(ctx context.Context, userID, trackID string) error {
	stmt := ResolveStmt(r.db, r.stmtDeleteBookmark)
	_, err := stmt.ExecContext(ctx, userID, trackID)
	return err
}

// --- Chat ---

func (r *InteractionRepo) GetChatMessages(ctx context.Context, since int64) ([]*ChatMessageModel, error) {
	stmt := ResolveStmt(r.db, r.stmtGetChatMessages)
	rows, err := stmt.QueryContext(ctx, since)
	if err != nil {
		return nil, err
	}
	defer func(rows *sql.Rows) {
		_ = rows.Close()
	}(rows)
	var out []*ChatMessageModel
	for rows.Next() {
		m := &ChatMessageModel{}
		if err := rows.Scan(&m.ID, &m.UserID, &m.UserName, &m.Time, &m.Message); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, nil
}

func (r *InteractionRepo) AddChatMessage(ctx context.Context, userID, message string) error {
	stmt := ResolveStmt(r.db, r.stmtAddChatMessage)
	_, err := stmt.ExecContext(ctx, userID, time.Now().UnixMilli(), message)
	return err
}

// --- Sharing ---

func (r *InteractionRepo) GetShares(ctx context.Context, userID string) ([]*ShareModel, error) {
	stmt := ResolveStmt(r.db, r.stmtGetShares)
	rows, err := stmt.QueryContext(ctx, userID)
	if err != nil {
		return nil, err
	}
	defer func(rows *sql.Rows) {
		_ = rows.Close()
	}(rows)
	var out []*ShareModel
	for rows.Next() {
		s := &ShareModel{}
		if err := rows.Scan(&s.ID, &s.UserID, &s.UserName, &s.Description, &s.VisitCount, &s.Expires, &s.LastVisited, &s.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, nil
}

func (r *InteractionRepo) GetShare(ctx context.Context, id string) (*ShareModel, error) {
	stmt := ResolveStmt(r.db, r.stmtGetShare)
	s := &ShareModel{}
	err := stmt.QueryRowContext(ctx, id).Scan(&s.ID, &s.UserID, &s.UserName, &s.Description, &s.VisitCount, &s.Expires, &s.LastVisited, &s.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return s, err
}

func (r *InteractionRepo) CreateShare(ctx context.Context, userID, shareID, description string, expires *time.Time, trackIDs []string) error {
	var exp sql.NullTime
	if expires != nil {
		exp = NullTimePtr(*expires)
	}
	_, err := r.db.ExecContext(ctx, queryCreateShare, shareID, userID, description, 0, exp, time.Now())
	if err != nil {
		return err
	}
	for _, tid := range trackIDs {
		_, err = r.db.ExecContext(ctx, queryAddShareFile, shareID, tid)
		if err != nil {
			return err
		}
	}
	return nil
}

func (r *InteractionRepo) GetShareFiles(ctx context.Context, shareID string) ([]string, error) {
	stmt := ResolveStmt(r.db, r.stmtGetShareFiles)
	rows, err := stmt.QueryContext(ctx, shareID)
	if err != nil {
		return nil, err
	}
	defer func(rows *sql.Rows) {
		_ = rows.Close()
	}(rows)
	var out []string
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, nil
}

func (r *InteractionRepo) UpdateShare(ctx context.Context, id, description string, expires *time.Time) error {
	var exp sql.NullTime
	if expires != nil {
		exp = NullTimePtr(*expires)
	}
	// Note: 0 in visit_count means we don't reset it on update
	_, err := r.db.ExecContext(ctx, "", description, exp, id)
	return err
}

func (r *InteractionRepo) DeleteShare(ctx context.Context, id string) error {
	stmt := ResolveStmt(r.db, r.stmtDeleteShare)
	_, err := stmt.ExecContext(ctx, id)
	return err
}

// --- Stats

func (r *InteractionRepo) GetTrackStats(ctx context.Context, userID, trackID string) (*TrackStatsModel, error) {
	stmt := ResolveStmt(r.db, r.stmtGetTrackStats)
	s := &TrackStatsModel{UserID: userID, MediaFileID: trackID}
	err := stmt.QueryRowContext(ctx, userID, trackID).Scan(&s.PlayCount, &s.PlayDate, &s.Rating, &s.Starred, &s.StarredAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return s, err
}

func (r *InteractionRepo) SetTrackStats(ctx context.Context, userID, trackID string, s *TrackStatsModel) error {
	stmt := ResolveStmt(r.db, r.stmtSetTrackStats)
	_, err := stmt.ExecContext(ctx, userID, trackID, s.PlayCount, s.PlayDate, s.Rating, s.Starred, s.StarredAt)
	return err
}

func (r *InteractionRepo) GetAlbumStats(ctx context.Context, userID, albumID string) (*AlbumStatsModel, error) {
	stmt := ResolveStmt(r.db, r.stmtGetAlbumStats)
	s := &AlbumStatsModel{UserID: userID, AlbumID: albumID}
	err := stmt.QueryRowContext(ctx, userID, albumID).Scan(&s.Rating, &s.Starred, &s.StarredAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return s, err
}

func (r *InteractionRepo) SetAlbumStats(ctx context.Context, userID, albumID string, s *AlbumStatsModel) error {
	stmt := ResolveStmt(r.db, r.stmtSetAlbumStats)
	_, err := stmt.ExecContext(ctx, userID, albumID, s.Rating, s.Starred, s.StarredAt)
	return err
}

func (r *InteractionRepo) GetArtistStats(ctx context.Context, userID, artistID string) (*ArtistStatsModel, error) {
	stmt := ResolveStmt(r.db, r.stmtGetArtistStats)
	s := &ArtistStatsModel{UserID: userID, ArtistID: artistID}
	err := stmt.QueryRowContext(ctx, userID, artistID).Scan(&s.Rating, &s.Starred, &s.StarredAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return s, err
}

func (r *InteractionRepo) SetArtistStats(ctx context.Context, userID, artistID string, s *ArtistStatsModel) error {
	stmt := ResolveStmt(r.db, r.stmtSetArtistStats)
	_, err := stmt.ExecContext(ctx, userID, artistID, s.Rating, s.Starred, s.StarredAt)
	return err
}
