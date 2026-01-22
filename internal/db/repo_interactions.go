package db

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/ctag07/Lyra/internal/types"
)

const (
	// Track Stats Queries
	queryGetTrackStats = `
		SELECT play_count, play_date, rating, starred, starred_at
		FROM track_stats WHERE user_id = ? AND media_file_id = ?
	`
	querySetTrackStats = `
		INSERT OR REPLACE INTO track_stats (user_id, media_file_id, play_count, play_date, rating, starred, starred_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)
	`
	queryDeleteTrackStats = `DELETE FROM track_stats WHERE user_id = ? AND media_file_id = ?`

	// Album Stats Queries
	queryGetAlbumStats = `
		SELECT rating, starred, starred_at
		FROM album_stats WHERE user_id = ? AND album_id = ?
	`
	querySetAlbumStats = `
		INSERT OR REPLACE INTO album_stats (user_id, album_id, rating, starred, starred_at)
		VALUES (?, ?, ?, ?, ?)
	`
	queryDeleteAlbumStats = `DELETE FROM album_stats WHERE user_id = ? AND album_id = ?`

	// Artist Stats Queries
	queryGetArtistStats = `
		SELECT rating, starred, starred_at
		FROM artist_stats WHERE user_id = ? AND artist_id = ?
	`
	querySetArtistStats = `
		INSERT OR REPLACE INTO artist_stats (user_id, artist_id, rating, starred, starred_at)
		VALUES (?, ?, ?, ?, ?)
	`
	queryDeleteArtistStats = `DELETE FROM artist_stats WHERE user_id = ? AND artist_id = ?`

	// Scrobbles Queries
	queryAddScrobble  = `INSERT INTO scrobbles (user_id, media_file_id, submission_time) VALUES (?, ?, ?)`
	queryGetScrobbles = `SELECT user_id, media_file_id, submission_time FROM scrobbles WHERE user_id = ? ORDER BY submission_time DESC LIMIT ?`

	// Bookmark Queries
	queryGetBookmarks   = `SELECT media_file_id, position, comment, created_at, updated_at FROM bookmark WHERE user_id = ? ORDER BY updated_at DESC`
	querySetBookmark    = `INSERT OR REPLACE INTO bookmark (user_id, media_file_id, position, comment, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?)`
	queryDeleteBookmark = `DELETE FROM bookmark WHERE user_id = ? AND media_file_id = ?`

	// Chat Queries
	queryAddChatMessage  = `INSERT INTO chat_message (user_id, time, message) VALUES (?, ?, ?)`
	queryGetChatMessages = `SELECT user_id, time, message FROM chat_message WHERE time > ? ORDER BY time ASC`

	// Share Queries
	queryGetShares     = `SELECT id, user_id, description, expires, last_visited, visit_count, created_at FROM share WHERE user_id = ?`
	queryGetShare      = `SELECT id, user_id, description, expires, last_visited, visit_count, created_at FROM share WHERE id = ?`
	queryCreateShare   = `INSERT INTO share (id, user_id, description, expires, visit_count, created_at) VALUES (?, ?, ?, ?, 0, ?)`
	queryUpdateShare   = `UPDATE share SET description = ?, expires = ? WHERE id = ?`
	queryDeleteShare   = `DELETE FROM share WHERE id = ?`
	queryAddShareFile  = `INSERT INTO share_file (share_id, media_file_id) VALUES (?, ?)`
	queryGetShareFiles = `SELECT media_file_id FROM share_file WHERE share_id = ?`
)

type InteractionRepo struct {
	db DBExecutor

	// Track Stats
	stmtGetTrackStats    *sql.Stmt
	stmtSetTrackStats    *sql.Stmt
	stmtDeleteTrackStats *sql.Stmt

	// Album Stats
	stmtGetAlbumStats    *sql.Stmt
	stmtSetAlbumStats    *sql.Stmt
	stmtDeleteAlbumStats *sql.Stmt

	// Artist Stats
	stmtGetArtistStats    *sql.Stmt
	stmtSetArtistStats    *sql.Stmt
	stmtDeleteArtistStats *sql.Stmt

	// Scrobbles
	stmtAddScrobble  *sql.Stmt
	stmtGetScrobbles *sql.Stmt

	// Bookmarks
	stmtGetBookmarks   *sql.Stmt
	stmtSetBookmark    *sql.Stmt
	stmtDeleteBookmark *sql.Stmt

	// Chat
	stmtAddChatMessage  *sql.Stmt
	stmtGetChatMessages *sql.Stmt

	// Shares
	stmtGetShares     *sql.Stmt
	stmtGetShare      *sql.Stmt
	stmtCreateShare   *sql.Stmt
	stmtUpdateShare   *sql.Stmt
	stmtDeleteShare   *sql.Stmt
	stmtAddShareFile  *sql.Stmt
	stmtGetShareFiles *sql.Stmt
}

func NewInteractionRepo(db DBExecutor) (*InteractionRepo, error) {
	r := &InteractionRepo{db: db}
	var err error

	// Track Stats
	if r.stmtGetTrackStats, err = db.PrepareContext(context.Background(), queryGetTrackStats); err != nil {
		return nil, fmt.Errorf("prepare get track stats: %w", err)
	}
	if r.stmtSetTrackStats, err = db.PrepareContext(context.Background(), querySetTrackStats); err != nil {
		return nil, fmt.Errorf("prepare set track stats: %w", err)
	}
	if r.stmtDeleteTrackStats, err = db.PrepareContext(context.Background(), queryDeleteTrackStats); err != nil {
		return nil, fmt.Errorf("prepare delete track stats: %w", err)
	}

	// Album Stats
	if r.stmtGetAlbumStats, err = db.PrepareContext(context.Background(), queryGetAlbumStats); err != nil {
		return nil, fmt.Errorf("prepare get album stats: %w", err)
	}
	if r.stmtSetAlbumStats, err = db.PrepareContext(context.Background(), querySetAlbumStats); err != nil {
		return nil, fmt.Errorf("prepare set album stats: %w", err)
	}
	if r.stmtDeleteAlbumStats, err = db.PrepareContext(context.Background(), queryDeleteAlbumStats); err != nil {
		return nil, fmt.Errorf("prepare delete album stats: %w", err)
	}

	// Artist Stats
	if r.stmtGetArtistStats, err = db.PrepareContext(context.Background(), queryGetArtistStats); err != nil {
		return nil, fmt.Errorf("prepare get artist stats: %w", err)
	}
	if r.stmtSetArtistStats, err = db.PrepareContext(context.Background(), querySetArtistStats); err != nil {
		return nil, fmt.Errorf("prepare set artist stats: %w", err)
	}
	if r.stmtDeleteArtistStats, err = db.PrepareContext(context.Background(), queryDeleteArtistStats); err != nil {
		return nil, fmt.Errorf("prepare delete artist stats: %w", err)
	}

	// Scrobbles
	if r.stmtAddScrobble, err = db.PrepareContext(context.Background(), queryAddScrobble); err != nil {
		return nil, fmt.Errorf("prepare add scrobble: %w", err)
	}
	if r.stmtGetScrobbles, err = db.PrepareContext(context.Background(), queryGetScrobbles); err != nil {
		return nil, fmt.Errorf("prepare get scrobbles: %w", err)
	}

	// Bookmarks
	if r.stmtGetBookmarks, err = db.PrepareContext(context.Background(), queryGetBookmarks); err != nil {
		return nil, fmt.Errorf("prepare get bookmarks: %w", err)
	}
	if r.stmtSetBookmark, err = db.PrepareContext(context.Background(), querySetBookmark); err != nil {
		return nil, fmt.Errorf("prepare set bookmark: %w", err)
	}
	if r.stmtDeleteBookmark, err = db.PrepareContext(context.Background(), queryDeleteBookmark); err != nil {
		return nil, fmt.Errorf("prepare delete bookmark: %w", err)
	}

	// Chat
	if r.stmtAddChatMessage, err = db.PrepareContext(context.Background(), queryAddChatMessage); err != nil {
		return nil, fmt.Errorf("prepare add chat: %w", err)
	}
	if r.stmtGetChatMessages, err = db.PrepareContext(context.Background(), queryGetChatMessages); err != nil {
		return nil, fmt.Errorf("prepare get chat: %w", err)
	}

	// Shares
	if r.stmtGetShares, err = db.PrepareContext(context.Background(), queryGetShares); err != nil {
		return nil, fmt.Errorf("prepare get shares: %w", err)
	}
	if r.stmtGetShare, err = db.PrepareContext(context.Background(), queryGetShare); err != nil {
		return nil, fmt.Errorf("prepare get share: %w", err)
	}
	if r.stmtCreateShare, err = db.PrepareContext(context.Background(), queryCreateShare); err != nil {
		return nil, fmt.Errorf("prepare create share: %w", err)
	}
	if r.stmtUpdateShare, err = db.PrepareContext(context.Background(), queryUpdateShare); err != nil {
		return nil, fmt.Errorf("prepare update share: %w", err)
	}
	if r.stmtDeleteShare, err = db.PrepareContext(context.Background(), queryDeleteShare); err != nil {
		return nil, fmt.Errorf("prepare delete share: %w", err)
	}
	if r.stmtAddShareFile, err = db.PrepareContext(context.Background(), queryAddShareFile); err != nil {
		return nil, fmt.Errorf("prepare add share file: %w", err)
	}
	if r.stmtGetShareFiles, err = db.PrepareContext(context.Background(), queryGetShareFiles); err != nil {
		return nil, fmt.Errorf("prepare get share files: %w", err)
	}

	return r, nil
}

func (r *InteractionRepo) Copy(db DBExecutor) *InteractionRepo {
	return &InteractionRepo{
		db:                    db,
		stmtGetTrackStats:     r.stmtGetTrackStats,
		stmtSetTrackStats:     r.stmtSetTrackStats,
		stmtDeleteTrackStats:  r.stmtDeleteTrackStats,
		stmtGetAlbumStats:     r.stmtGetAlbumStats,
		stmtSetAlbumStats:     r.stmtSetAlbumStats,
		stmtDeleteAlbumStats:  r.stmtDeleteAlbumStats,
		stmtGetArtistStats:    r.stmtGetArtistStats,
		stmtSetArtistStats:    r.stmtSetArtistStats,
		stmtDeleteArtistStats: r.stmtDeleteArtistStats,
		stmtAddScrobble:       r.stmtAddScrobble,
		stmtGetScrobbles:      r.stmtGetScrobbles,
		stmtGetBookmarks:      r.stmtGetBookmarks,
		stmtSetBookmark:       r.stmtSetBookmark,
		stmtDeleteBookmark:    r.stmtDeleteBookmark,
		stmtAddChatMessage:    r.stmtAddChatMessage,
		stmtGetChatMessages:   r.stmtGetChatMessages,
		stmtGetShares:         r.stmtGetShares,
		stmtGetShare:          r.stmtGetShare,
		stmtCreateShare:       r.stmtCreateShare,
		stmtUpdateShare:       r.stmtUpdateShare,
		stmtDeleteShare:       r.stmtDeleteShare,
		stmtAddShareFile:      r.stmtAddShareFile,
		stmtGetShareFiles:     r.stmtGetShareFiles,
	}
}

type TrackStats struct {
	PlayCount int          `json:"playCount"`
	PlayDate  sql.NullTime `json:"playDate"`
	Rating    int          `json:"rating"`
	Starred   bool         `json:"starred"`
	StarredAt sql.NullTime `json:"starredAt"`
}

func (r *InteractionRepo) GetTrackStats(ctx context.Context, userID, mediaFileID string) (*TrackStats, error) {
	stmt := ResolveStmt(r.db, r.stmtGetTrackStats)
	s := &TrackStats{}
	err := stmt.QueryRowContext(ctx, userID, mediaFileID).Scan(
		&s.PlayCount, &s.PlayDate, &s.Rating, &s.Starred, &s.StarredAt,
	)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		return nil, err
	}
	return s, nil
}

func (r *InteractionRepo) SetTrackStats(ctx context.Context, userID, mediaFileID string, stats *TrackStats) error {
	stmt := ResolveStmt(r.db, r.stmtSetTrackStats)
	_, err := stmt.ExecContext(ctx, userID, mediaFileID, stats.PlayCount, stats.PlayDate, stats.Rating, stats.Starred, stats.StarredAt)
	return err
}

func (r *InteractionRepo) DeleteTrackStats(ctx context.Context, userID, mediaFileID string) error {
	stmt := ResolveStmt(r.db, r.stmtDeleteTrackStats)
	_, err := stmt.ExecContext(ctx, userID, mediaFileID)
	return err
}

type AlbumStats struct {
	Rating    int          `json:"rating"`
	Starred   bool         `json:"starred"`
	StarredAt sql.NullTime `json:"starredAt"`
}

func (r *InteractionRepo) GetAlbumStats(ctx context.Context, userID, albumID string) (*AlbumStats, error) {
	stmt := ResolveStmt(r.db, r.stmtGetAlbumStats)
	s := &AlbumStats{}
	err := stmt.QueryRowContext(ctx, userID, albumID).Scan(
		&s.Rating, &s.Starred, &s.StarredAt,
	)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		return nil, err
	}
	return s, nil
}

func (r *InteractionRepo) SetAlbumStats(ctx context.Context, userID, albumID string, stats *AlbumStats) error {
	stmt := ResolveStmt(r.db, r.stmtSetAlbumStats)
	_, err := stmt.ExecContext(ctx, userID, albumID, stats.Rating, stats.Starred, stats.StarredAt)
	return err
}

func (r *InteractionRepo) DeleteAlbumStats(ctx context.Context, userID, albumID string) error {
	stmt := ResolveStmt(r.db, r.stmtDeleteAlbumStats)
	_, err := stmt.ExecContext(ctx, userID, albumID)
	return err
}

type ArtistStats struct {
	Rating    int          `json:"rating"`
	Starred   bool         `json:"starred"`
	StarredAt sql.NullTime `json:"starredAt"`
}

func (r *InteractionRepo) GetArtistStats(ctx context.Context, userID, artistID string) (*ArtistStats, error) {
	stmt := ResolveStmt(r.db, r.stmtGetArtistStats)
	s := &ArtistStats{}
	err := stmt.QueryRowContext(ctx, userID, artistID).Scan(
		&s.Rating, &s.Starred, &s.StarredAt,
	)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		return nil, err
	}
	return s, nil
}

func (r *InteractionRepo) SetArtistStats(ctx context.Context, userID, artistID string, stats *ArtistStats) error {
	stmt := ResolveStmt(r.db, r.stmtSetArtistStats)
	_, err := stmt.ExecContext(ctx, userID, artistID, stats.Rating, stats.Starred, stats.StarredAt)
	return err
}

func (r *InteractionRepo) DeleteArtistStats(ctx context.Context, userID, artistID string) error {
	stmt := ResolveStmt(r.db, r.stmtDeleteArtistStats)
	_, err := stmt.ExecContext(ctx, userID, artistID)
	return err
}

type Scrobble struct {
	UserID         string
	MediaFileID    string
	SubmissionTime int64
}

func (r *InteractionRepo) AddScrobble(ctx context.Context, userID, mediaFileID string, submissionTime int64) error {
	stmt := ResolveStmt(r.db, r.stmtAddScrobble)
	_, err := stmt.ExecContext(ctx, userID, mediaFileID, submissionTime)
	return err
}

func (r *InteractionRepo) GetScrobbles(ctx context.Context, userID string, limit int) ([]Scrobble, error) {
	stmt := ResolveStmt(r.db, r.stmtGetScrobbles)
	rows, err := stmt.QueryContext(ctx, userID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var scrobbles []Scrobble
	for rows.Next() {
		var s Scrobble
		if err := rows.Scan(&s.UserID, &s.MediaFileID, &s.SubmissionTime); err != nil {
			return nil, err
		}
		scrobbles = append(scrobbles, s)
	}
	return scrobbles, nil
}

type BookmarkModel struct {
	MediaFileID string
	Position    int64
	Comment     string
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

func (r *InteractionRepo) GetBookmarks(ctx context.Context, userID string) ([]BookmarkModel, error) {
	stmt := ResolveStmt(r.db, r.stmtGetBookmarks)
	rows, err := stmt.QueryContext(ctx, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var bookmarks []BookmarkModel
	for rows.Next() {
		var b BookmarkModel
		if err := rows.Scan(&b.MediaFileID, &b.Position, &b.Comment, &b.CreatedAt, &b.UpdatedAt); err != nil {
			return nil, err
		}
		bookmarks = append(bookmarks, b)
	}
	return bookmarks, nil
}

func (r *InteractionRepo) SetBookmark(ctx context.Context, userID string, b *BookmarkModel) error {
	stmt := ResolveStmt(r.db, r.stmtSetBookmark)
	now := time.Now()
	if b.CreatedAt.IsZero() {
		b.CreatedAt = now
	}
	b.UpdatedAt = now
	_, err := stmt.ExecContext(ctx, userID, b.MediaFileID, b.Position, b.Comment, b.CreatedAt, b.UpdatedAt)
	return err
}

func (r *InteractionRepo) DeleteBookmark(ctx context.Context, userID, mediaFileID string) error {
	stmt := ResolveStmt(r.db, r.stmtDeleteBookmark)
	_, err := stmt.ExecContext(ctx, userID, mediaFileID)
	return err
}

func (r *InteractionRepo) AddChatMessage(ctx context.Context, userID, message string) error {
	stmt := ResolveStmt(r.db, r.stmtAddChatMessage)
	_, err := stmt.ExecContext(ctx, userID, time.Now().UnixMilli(), message)
	return err
}

func (r *InteractionRepo) GetChatMessages(ctx context.Context, since int64) (*types.ChatMessages, error) {
	stmt := ResolveStmt(r.db, r.stmtGetChatMessages)
	rows, err := stmt.QueryContext(ctx, since)
	if err != nil {
		return nil, err
	}
	defer func(rows *sql.Rows) {
		_ = rows.Close()
	}(rows)

	var msgs types.ChatMessages
	for rows.Next() {
		var m types.ChatMessage
		if err = rows.Scan(&m.Username, &m.Time, &m.Message); err != nil {
			return nil, err
		}
		msgs.ChatMessage = append(msgs.ChatMessage, m)
	}
	return &msgs, nil
}

type ShareModel struct {
	ID          string       `json:"id"`
	UserID      string       `json:"userId"`
	Description string       `json:"description"`
	Expires     sql.NullTime `json:"expires"`
	LastVisited sql.NullTime `json:"lastVisited"`
	VisitCount  int          `json:"visitCount"`
	CreatedAt   time.Time    `json:"createdAt"`
}

func (r *InteractionRepo) GetShares(ctx context.Context, userID string) ([]ShareModel, error) {
	stmt := ResolveStmt(r.db, r.stmtGetShares)
	rows, err := stmt.QueryContext(ctx, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var shares []ShareModel
	for rows.Next() {
		var s ShareModel
		if err := rows.Scan(&s.ID, &s.UserID, &s.Description, &s.Expires, &s.LastVisited, &s.VisitCount, &s.CreatedAt); err != nil {
			return nil, err
		}
		shares = append(shares, s)
	}
	return shares, nil
}

func (r *InteractionRepo) GetShare(ctx context.Context, id string) (*ShareModel, error) {
	stmt := ResolveStmt(r.db, r.stmtGetShare)
	s := &ShareModel{}
	err := stmt.QueryRowContext(ctx, id).Scan(&s.ID, &s.UserID, &s.Description, &s.Expires, &s.LastVisited, &s.VisitCount, &s.CreatedAt)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		return nil, err
	}
	return s, nil
}

func (r *InteractionRepo) CreateShare(ctx context.Context, s *ShareModel) error {
	stmt := ResolveStmt(r.db, r.stmtCreateShare)
	if s.CreatedAt.IsZero() {
		s.CreatedAt = time.Now()
	}
	_, err := stmt.ExecContext(ctx, s.ID, s.UserID, s.Description, s.Expires, s.CreatedAt)
	return err
}

func (r *InteractionRepo) UpdateShare(ctx context.Context, id, description string, expires sql.NullTime) error {
	stmt := ResolveStmt(r.db, r.stmtUpdateShare)
	_, err := stmt.ExecContext(ctx, description, expires, id)
	return err
}

func (r *InteractionRepo) DeleteShare(ctx context.Context, id string) error {
	stmt := ResolveStmt(r.db, r.stmtDeleteShare)
	_, err := stmt.ExecContext(ctx, id)
	return err
}

func (r *InteractionRepo) AddShareFiles(ctx context.Context, shareID string, mediaFileIDs []string) error {
	stmt := ResolveStmt(r.db, r.stmtAddShareFile)
	for _, fid := range mediaFileIDs {
		if _, err := stmt.ExecContext(ctx, shareID, fid); err != nil {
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
	defer rows.Close()

	var fileIDs []string
	for rows.Next() {
		var fid string
		if err := rows.Scan(&fid); err != nil {
			return nil, err
		}
		fileIDs = append(fileIDs, fid)
	}
	return fileIDs, nil
}
