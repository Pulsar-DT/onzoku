package db

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"sync/atomic"
	"time"
)

const (
	queryUpsertTrackStar = `INSERT INTO track_stats (user_id, media_file_id, play_count, rating, starred, starred_at)
		VALUES (?, ?, 0, 0, ?, ?)
		ON CONFLICT (user_id, media_file_id) DO UPDATE SET
			starred = excluded.starred,
			starred_at = excluded.starred_at`
	queryUnstarTrack = `UPDATE track_stats SET starred = ?, starred_at = ? WHERE user_id = ? AND media_file_id = ?`

	queryUpsertAlbumStar = `INSERT INTO album_stats (user_id, album_id, rating, starred, starred_at)
		VALUES (?, ?, 0, ?, ?)
		ON CONFLICT (user_id, album_id) DO UPDATE SET
			starred = excluded.starred,
			starred_at = excluded.starred_at`
	queryUnstarAlbum = `UPDATE album_stats SET starred = ?, starred_at = ? WHERE user_id = ? AND album_id = ?`

	queryUpsertArtistStar = `INSERT INTO artist_stats (user_id, artist_id, rating, starred, starred_at)
		VALUES (?, ?, 0, ?, ?)
		ON CONFLICT (user_id, artist_id) DO UPDATE SET
			starred = excluded.starred,
			starred_at = excluded.starred_at`
	queryUnstarArtist = `UPDATE artist_stats SET starred = ?, starred_at = ? WHERE user_id = ? AND artist_id = ?`

	querySetTrackRating = `INSERT INTO track_stats (user_id, media_file_id, play_count, rating, starred)
		VALUES (?, ?, 0, ?, ?)
		ON CONFLICT (user_id, media_file_id) DO UPDATE SET
			rating = excluded.rating`

	querySetAlbumRating = `INSERT INTO album_stats (user_id, album_id, rating, starred)
		VALUES (?, ?, ?, ?)
		ON CONFLICT (user_id, album_id) DO UPDATE SET
			rating = excluded.rating`

	querySetArtistRating = `INSERT INTO artist_stats (user_id, artist_id, rating, starred)
		VALUES (?, ?, ?, ?)
		ON CONFLICT (user_id, artist_id) DO UPDATE SET
			rating = excluded.rating`

	queryIncrementTrackPlayCount = `INSERT INTO track_stats (user_id, media_file_id, play_count, play_date, rating, starred)
		VALUES (?, ?, 1, ?, 0, ?)
		ON CONFLICT (user_id, media_file_id) DO UPDATE SET
			play_count = COALESCE(track_stats.play_count, 0) + 1,
			play_date = excluded.play_date`

	queryGetStarredTracks  = `SELECT media_file_id FROM track_stats WHERE user_id = ? AND starred = 1 ORDER BY starred_at DESC`
	queryGetStarredAlbums  = `SELECT album_id FROM album_stats WHERE user_id = ? AND starred = 1 ORDER BY starred_at DESC`
	queryGetStarredArtists = `SELECT artist_id FROM artist_stats WHERE user_id = ? AND starred = 1 ORDER BY starred_at DESC`

	queryAddScrobble = `INSERT INTO scrobbles (user_id, media_file_id, submission_time) VALUES (?, ?, ?)`

	queryGetBookmarks   = `SELECT media_file_id, user_id, position, comment, created_at, updated_at FROM bookmark WHERE user_id = ? ORDER BY updated_at DESC`
	queryUpsertBookmark = `INSERT OR REPLACE INTO bookmark (user_id, media_file_id, position, comment, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?)`
	queryDeleteBookmark = `DELETE FROM bookmark WHERE user_id = ? AND media_file_id = ?`

	queryGetChatMessages = `SELECT c.id, c.user_id, u.user_name, c.time, c.message FROM chat_message c JOIN user u ON u.id = c.user_id WHERE c.time > ? ORDER BY c.time`
	queryAddChatMessage  = `INSERT INTO chat_message (user_id, time, message) VALUES (?, ?, ?)`

	queryGetShares     = `SELECT s.id, s.user_id, u.user_name, s.description, s.password, s.visit_count, s.expires, s.last_visited, s.created_at FROM share s JOIN user u ON u.id = s.user_id WHERE s.user_id = ?`
	queryGetShare      = `SELECT s.id, s.user_id, u.user_name, s.description, s.password, s.visit_count, s.expires, s.last_visited, s.created_at FROM share s JOIN user u ON u.id = s.user_id WHERE s.id = ?`
	queryCreateShare   = `INSERT INTO share (id, user_id, description, password, visit_count, expires, created_at) VALUES (?, ?, ?, ?, ?, ?, ?)`
	queryUpdateShare   = `UPDATE share SET description = ?, password = ?, expires = ? WHERE id = ?`
	queryDeleteShare   = `DELETE FROM share WHERE id = ?`
	queryAddShareFile  = `INSERT INTO share_file (share_id, media_file_id) VALUES (?, ?)`
	queryGetShareFiles = `SELECT media_file_id FROM share_file WHERE share_id = ?`

	queryGetTrackStatsModel = `SELECT play_count, play_date, rating, starred, starred_at FROM track_stats WHERE user_id = ? AND media_file_id = ?`
	querySetTrackStatsModel = `INSERT OR REPLACE INTO track_stats (user_id, media_file_id, play_count, play_date, rating, starred, starred_at) VALUES (?, ?, ?, ?, ?, ?, ?)`

	queryGetAlbumStatsModel = `SELECT rating, starred, starred_at FROM album_stats WHERE user_id = ? AND album_id = ?`
	querySetAlbumStatsModel = `INSERT OR REPLACE INTO album_stats (user_id, album_id, rating, starred, starred_at) VALUES (?, ?, ?, ?, ?)`

	queryGetArtistStatsModel = `SELECT rating, starred, starred_at FROM artist_stats WHERE user_id = ? AND artist_id = ?`
	querySetArtistStatsModel = `INSERT OR REPLACE INTO artist_stats (user_id, artist_id, rating, starred, starred_at) VALUES (?, ?, ?, ?, ?)`

	queryGetPlayQueue    = `SELECT current_id, current_index, position_ms, changed_by, entry_ids_json, changed_at FROM play_queue WHERE user_id = ?`
	queryUpsertPlayQueue = `INSERT OR REPLACE INTO play_queue (user_id, current_id, current_index, position_ms, changed_by, entry_ids_json, changed_at) VALUES (?, ?, ?, ?, ?, ?, ?)`
	queryDeletePlayQueue = `DELETE FROM play_queue WHERE user_id = ?`
)

type InteractionRepo struct {
	db DBExecutor

	scrobbleGen *atomic.Uint64

	stmtUpsertTrackStar         *sql.Stmt
	stmtUnstarTrack             *sql.Stmt
	stmtUpsertAlbumStar         *sql.Stmt
	stmtUnstarAlbum             *sql.Stmt
	stmtUpsertArtistStar        *sql.Stmt
	stmtUnstarArtist            *sql.Stmt
	stmtSetTrackRating          *sql.Stmt
	stmtSetAlbumRating          *sql.Stmt
	stmtSetArtistRating         *sql.Stmt
	stmtIncrementTrackPlayCount *sql.Stmt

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

	stmtGetPlayQueue    *sql.Stmt
	stmtUpsertPlayQueue *sql.Stmt
	stmtDeletePlayQueue *sql.Stmt
}

func NewInteractionRepo(db DBExecutor) (*InteractionRepo, error) {
	r := &InteractionRepo{db: db, scrobbleGen: &atomic.Uint64{}}
	var err error

	stmts := []struct {
		ptr **sql.Stmt
		sql string
	}{
		{&r.stmtUpsertTrackStar, queryUpsertTrackStar},
		{&r.stmtUnstarTrack, queryUnstarTrack},
		{&r.stmtUpsertAlbumStar, queryUpsertAlbumStar},
		{&r.stmtUnstarAlbum, queryUnstarAlbum},
		{&r.stmtUpsertArtistStar, queryUpsertArtistStar},
		{&r.stmtUnstarArtist, queryUnstarArtist},
		{&r.stmtSetTrackRating, querySetTrackRating},
		{&r.stmtSetAlbumRating, querySetAlbumRating},
		{&r.stmtSetArtistRating, querySetArtistRating},
		{&r.stmtIncrementTrackPlayCount, queryIncrementTrackPlayCount},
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
		{&r.stmtGetPlayQueue, queryGetPlayQueue},
		{&r.stmtUpsertPlayQueue, queryUpsertPlayQueue},
		{&r.stmtDeletePlayQueue, queryDeletePlayQueue},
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
		db:          db,
		scrobbleGen: r.scrobbleGen,
		stmtUpsertTrackStar: r.stmtUpsertTrackStar, stmtUnstarTrack: r.stmtUnstarTrack,
		stmtUpsertAlbumStar: r.stmtUpsertAlbumStar, stmtUnstarAlbum: r.stmtUnstarAlbum,
		stmtUpsertArtistStar: r.stmtUpsertArtistStar, stmtUnstarArtist: r.stmtUnstarArtist,
		stmtSetTrackRating: r.stmtSetTrackRating, stmtSetAlbumRating: r.stmtSetAlbumRating,
		stmtSetArtistRating: r.stmtSetArtistRating, stmtIncrementTrackPlayCount: r.stmtIncrementTrackPlayCount,
		stmtGetStarredTracks: r.stmtGetStarredTracks, stmtGetStarredAlbums: r.stmtGetStarredAlbums, stmtGetStarredArtists: r.stmtGetStarredArtists,
		stmtAddScrobble: r.stmtAddScrobble, stmtGetBookmarks: r.stmtGetBookmarks, stmtUpsertBookmark: r.stmtUpsertBookmark,
		stmtDeleteBookmark: r.stmtDeleteBookmark, stmtGetChatMessages: r.stmtGetChatMessages, stmtAddChatMessage: r.stmtAddChatMessage,
		stmtGetShares: r.stmtGetShares, stmtGetShare: r.stmtGetShare, stmtUpdateShare: r.stmtUpdateShare, stmtDeleteShare: r.stmtDeleteShare,
		stmtAddShareFile: r.stmtAddShareFile, stmtGetShareFiles: r.stmtGetShareFiles,
		stmtGetTrackStats: r.stmtGetTrackStats, stmtSetTrackStats: r.stmtSetTrackStats,
		stmtGetAlbumStats: r.stmtGetAlbumStats, stmtSetAlbumStats: r.stmtSetAlbumStats,
		stmtGetArtistStats: r.stmtGetArtistStats, stmtSetArtistStats: r.stmtSetArtistStats,
		stmtGetPlayQueue: r.stmtGetPlayQueue, stmtUpsertPlayQueue: r.stmtUpsertPlayQueue, stmtDeletePlayQueue: r.stmtDeletePlayQueue,
	}
}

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

func (r *InteractionRepo) SetTrackStarred(ctx context.Context, userID, trackID string, starred bool) error {
	if !starred {
		_, err := r.UnstarTrack(ctx, userID, trackID)
		return err
	}
	stmt := ResolveStmt(r.db, r.stmtUpsertTrackStar)
	_, err := stmt.ExecContext(ctx, userID, trackID, true, NullTimePtr(time.Now()))
	return err
}

func (r *InteractionRepo) UnstarTrack(ctx context.Context, userID, trackID string) (bool, error) {
	stmt := ResolveStmt(r.db, r.stmtUnstarTrack)
	res, err := stmt.ExecContext(ctx, false, sql.NullTime{}, userID, trackID)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

func (r *InteractionRepo) SetAlbumStarred(ctx context.Context, userID, albumID string, starred bool) error {
	if !starred {
		_, err := r.UnstarAlbum(ctx, userID, albumID)
		return err
	}
	stmt := ResolveStmt(r.db, r.stmtUpsertAlbumStar)
	_, err := stmt.ExecContext(ctx, userID, albumID, true, NullTimePtr(time.Now()))
	return err
}

func (r *InteractionRepo) UnstarAlbum(ctx context.Context, userID, albumID string) (bool, error) {
	stmt := ResolveStmt(r.db, r.stmtUnstarAlbum)
	res, err := stmt.ExecContext(ctx, false, sql.NullTime{}, userID, albumID)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

func (r *InteractionRepo) SetArtistStarred(ctx context.Context, userID, artistID string, starred bool) error {
	if !starred {
		_, err := r.UnstarArtist(ctx, userID, artistID)
		return err
	}
	stmt := ResolveStmt(r.db, r.stmtUpsertArtistStar)
	_, err := stmt.ExecContext(ctx, userID, artistID, true, NullTimePtr(time.Now()))
	return err
}

func (r *InteractionRepo) UnstarArtist(ctx context.Context, userID, artistID string) (bool, error) {
	stmt := ResolveStmt(r.db, r.stmtUnstarArtist)
	res, err := stmt.ExecContext(ctx, false, sql.NullTime{}, userID, artistID)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

func (r *InteractionRepo) SetTrackRating(ctx context.Context, userID, trackID string, rating int) error {
	stmt := ResolveStmt(r.db, r.stmtSetTrackRating)
	_, err := stmt.ExecContext(ctx, userID, trackID, rating, false)
	return err
}

func (r *InteractionRepo) SetAlbumRating(ctx context.Context, userID, albumID string, rating int) error {
	stmt := ResolveStmt(r.db, r.stmtSetAlbumRating)
	_, err := stmt.ExecContext(ctx, userID, albumID, rating, false)
	return err
}

func (r *InteractionRepo) SetArtistRating(ctx context.Context, userID, artistID string, rating int) error {
	stmt := ResolveStmt(r.db, r.stmtSetArtistRating)
	_, err := stmt.ExecContext(ctx, userID, artistID, rating, false)
	return err
}

func (r *InteractionRepo) IncrementTrackPlayCount(ctx context.Context, userID, trackID string, playedAt time.Time) error {
	stmt := ResolveStmt(r.db, r.stmtIncrementTrackPlayCount)
	_, err := stmt.ExecContext(ctx, userID, trackID, NullTimePtr(playedAt), false)
	return err
}

// ScrobbleGen returns a monotonically increasing counter bumped whenever a scrobble is recorded.
func (r *InteractionRepo) ScrobbleGen() uint64 {
	if r.scrobbleGen == nil {
		return 0
	}
	return r.scrobbleGen.Load()
}

func (r *InteractionRepo) AddScrobble(ctx context.Context, userID, trackID string) error {
	stmt := ResolveStmt(r.db, r.stmtAddScrobble)
	_, err := stmt.ExecContext(ctx, userID, trackID, time.Now().UnixMilli())
	if err == nil && r.scrobbleGen != nil {
		r.scrobbleGen.Add(1)
	}
	return err
}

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
		if err := rows.Scan(&s.ID, &s.UserID, &s.UserName, &s.Description, &s.Password, &s.VisitCount, &s.Expires, &s.LastVisited, &s.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, nil
}

func (r *InteractionRepo) GetShare(ctx context.Context, id string) (*ShareModel, error) {
	stmt := ResolveStmt(r.db, r.stmtGetShare)
	s := &ShareModel{}
	err := stmt.QueryRowContext(ctx, id).Scan(&s.ID, &s.UserID, &s.UserName, &s.Description, &s.Password, &s.VisitCount, &s.Expires, &s.LastVisited, &s.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return s, err
}

func (r *InteractionRepo) CreateShare(ctx context.Context, userID, shareID, description, passwordHash string, expires *time.Time, trackIDs []string) error {
	var exp sql.NullTime
	if expires != nil {
		exp = NullTimePtr(*expires)
	}
	now := time.Now()
	return withTx(ctx, r.db, func(exec DBExecutor) error {
		if _, err := exec.ExecContext(ctx, queryCreateShare, shareID, userID, description, passwordHash, 0, exp, now); err != nil {
			return err
		}
		for _, tid := range trackIDs {
			if _, err := exec.ExecContext(ctx, queryAddShareFile, shareID, tid); err != nil {
				return err
			}
		}
		return nil
	})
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

func (r *InteractionRepo) UpdateShare(ctx context.Context, id, description string, passwordHash *string, expires *time.Time) error {
	var exp sql.NullTime
	if expires != nil {
		exp = NullTimePtr(*expires)
	}
	if passwordHash == nil {
		_, err := r.db.ExecContext(ctx, `UPDATE share SET description = ?, expires = ? WHERE id = ?`, description, exp, id)
		return err
	}
	_, err := r.db.ExecContext(ctx, queryUpdateShare, description, *passwordHash, exp, id)
	return err
}

func (r *InteractionRepo) DeleteShare(ctx context.Context, id string) error {
	stmt := ResolveStmt(r.db, r.stmtDeleteShare)
	_, err := stmt.ExecContext(ctx, id)
	return err
}

// TouchShareVisit increments the share's visit counter and stamps last_visited.
func (r *InteractionRepo) TouchShareVisit(ctx context.Context, id string, at time.Time) error {
	_, err := r.db.ExecContext(ctx,
		`UPDATE share SET visit_count = visit_count + 1, last_visited = ? WHERE id = ?`, at, id)
	return err
}

// CoverShare maps a cover ID.
type CoverShare struct {
	CoverID string
	Token   string
	UserID  string
}

// GetOrCreateCoverShare returns the existing public cover token for coverID or inserts a new random token.
func (r *InteractionRepo) GetOrCreateCoverShare(ctx context.Context, coverID, userID string) (string, error) {
	var tok string
	err := r.db.QueryRowContext(ctx, `SELECT token FROM cover_share WHERE cover_id = ?`, coverID).Scan(&tok)
	if err == nil && tok != "" {
		return tok, nil
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	var b [16]byte
	if _, rerr := rand.Read(b[:]); rerr != nil {
		return "", rerr
	}
	cand := hex.EncodeToString(b[:])
	_, err = r.db.ExecContext(ctx,
		`INSERT INTO cover_share (cover_id, token, user_id, created_at) VALUES (?, ?, ?, ?)
		 ON CONFLICT(cover_id) DO NOTHING`,
		coverID, cand, userID, time.Now())
	if err != nil {
		return "", err
	}
	if err := r.db.QueryRowContext(ctx, `SELECT token FROM cover_share WHERE cover_id = ?`, coverID).Scan(&tok); err != nil {
		return "", err
	}
	return tok, nil
}

// GetCoverShareByToken returns the cover share for a public token, or nil if unknown.
func (r *InteractionRepo) GetCoverShareByToken(ctx context.Context, token string) (*CoverShare, error) {
	var cs CoverShare
	err := r.db.QueryRowContext(ctx,
		`SELECT cover_id, token, user_id FROM cover_share WHERE token = ?`, token).
		Scan(&cs.CoverID, &cs.Token, &cs.UserID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &cs, nil
}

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

type PlayQueueModel struct {
	UserID       string
	CurrentID    string
	CurrentIndex int
	PositionMs   int64
	ChangedBy    string
	EntryIDsJSON string
	ChangedAt    time.Time
}

func (r *InteractionRepo) GetPlayQueue(ctx context.Context, userID string) (*PlayQueueModel, error) {
	stmt := ResolveStmt(r.db, r.stmtGetPlayQueue)
	m := &PlayQueueModel{UserID: userID}
	err := stmt.QueryRowContext(ctx, userID).Scan(
		&m.CurrentID,
		&m.CurrentIndex,
		&m.PositionMs,
		&m.ChangedBy,
		&m.EntryIDsJSON,
		&m.ChangedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return m, nil
}

func (r *InteractionRepo) UpsertPlayQueue(ctx context.Context, m *PlayQueueModel) error {
	stmt := ResolveStmt(r.db, r.stmtUpsertPlayQueue)
	_, err := stmt.ExecContext(ctx,
		m.UserID,
		m.CurrentID,
		m.CurrentIndex,
		m.PositionMs,
		m.ChangedBy,
		m.EntryIDsJSON,
		m.ChangedAt,
	)
	return err
}

func (r *InteractionRepo) DeletePlayQueue(ctx context.Context, userID string) error {
	stmt := ResolveStmt(r.db, r.stmtDeletePlayQueue)
	_, err := stmt.ExecContext(ctx, userID)
	return err
}

// ScrobbleExportRow represents one exported scrobble enriched with track metadata.
type ScrobbleExportRow struct {
	PlayedAtMs    int64
	TrackID       string
	Title         string
	Artist        string
	Album         string
	Duration      float64
	MusicBrainzID string
}

// ExportUserScrobbles returns all scrobbles for userID ordered chronologically (oldest first).
func (r *InteractionRepo) ExportUserScrobbles(ctx context.Context, userID string) ([]ScrobbleExportRow, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT
			s.submission_time,
			s.media_file_id,
			COALESCE(t.title, ''),
			COALESCE(t.artist, ''),
			COALESCE(t.album, ''),
			COALESCE(t.duration, 0),
			COALESCE(t.mbz_recording_id, '')
		FROM scrobbles s
		LEFT JOIN media_file t ON t.id = s.media_file_id
		WHERE s.user_id = ?
		ORDER BY s.submission_time ASC, s.media_file_id ASC`,
		userID,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var out []ScrobbleExportRow
	for rows.Next() {
		var row ScrobbleExportRow
		if err := rows.Scan(
			&row.PlayedAtMs,
			&row.TrackID,
			&row.Title,
			&row.Artist,
			&row.Album,
			&row.Duration,
			&row.MusicBrainzID,
		); err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

// ImportScrobbleIfNotExists inserts a scrobble at submissionTimeMs if an identical
// (user_id, media_file_id, submission_time) row does not already exist, returning true if inserted.
func (r *InteractionRepo) ImportScrobbleIfNotExists(ctx context.Context, userID, trackID string, submissionTimeMs int64) (bool, error) {
	inserted := false
	err := withTx(ctx, r.db, func(exec DBExecutor) error {
		txRepo := r.Copy(exec)
		var exists int
		err := exec.QueryRowContext(ctx,
			`SELECT 1 FROM scrobbles WHERE user_id = ? AND media_file_id = ? AND submission_time = ? LIMIT 1`,
			userID, trackID, submissionTimeMs,
		).Scan(&exists)
		if err == nil {
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}

		stmt := ResolveStmt(exec, r.stmtAddScrobble)
		if _, err := stmt.ExecContext(ctx, userID, trackID, submissionTimeMs); err != nil {
			return err
		}
		playedAt := time.UnixMilli(submissionTimeMs).UTC()
		if err := txRepo.IncrementTrackPlayCount(ctx, userID, trackID, playedAt); err != nil {
			return err
		}
		inserted = true
		return nil
	})
	if err != nil {
		return false, err
	}
	if inserted && r.scrobbleGen != nil {
		r.scrobbleGen.Add(1)
	}
	return inserted, nil
}
