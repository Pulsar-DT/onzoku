package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

const (
	ScrobbleDedupeWindow = 30 * time.Minute

	// OutboxMaxAttempts: rows with this many failed attempts are dropped by the worker.
	OutboxMaxAttempts = 5

	// Outbox services and kinds.
	OutboxServiceListenBrainz = "listenbrainz"
	OutboxKindScrobble        = "scrobble"
	OutboxKindNowPlaying      = "nowplaying"
	OutboxKindLove            = "love"
	OutboxKindUnlove          = "unlove"
)

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}

// Scrobble is one scrobbles row as returned by GetScrobbles.
type Scrobble struct {
	MediaFileID    string
	SubmissionTime time.Time
}

// ListenBrainzLink is one user_listenbrainz row.
type ListenBrainzLink struct {
	UserID   string
	Token    string
	Username string
	LinkedAt time.Time
}

// OutboxRow is one scrobble_outbox row.
type OutboxRow struct {
	ID        int64
	UserID    string
	TrackID   string
	Service   string
	Kind      string
	Attempts  int
	EventTime time.Time
	CreatedAt time.Time
}

type IntegrationsRepo struct {
	db DBExecutor
}

func NewIntegrationsRepo(db DBExecutor) (*IntegrationsRepo, error) {
	return &IntegrationsRepo{db: db}, nil
}

// Copy re-binds the repo to a transaction (Store.ExecTx).
func (r *IntegrationsRepo) Copy(tx DBExecutor) *IntegrationsRepo {
	return &IntegrationsRepo{db: tx}
}

// CountPendingOutbox returns the number of scrobble_outbox rows eligible for delivery.
func (r *IntegrationsRepo) CountPendingOutbox(ctx context.Context) (int64, error) {
	var n int64
	if err := r.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM scrobble_outbox WHERE attempts < ?`,
		OutboxMaxAttempts,
	).Scan(&n); err != nil {
		return 0, fmt.Errorf("count pending outbox: %w", err)
	}
	return n, nil
}

func withinScrobbleWindow(last, now time.Time) bool {
	return now.Sub(last) < ScrobbleDedupeWindow
}

// RecordScrobble records a play of (userID, trackID) at time `when`.
func (r *IntegrationsRepo) RecordScrobble(ctx context.Context, userID, trackID string, when, now time.Time) (bool, error) {
	var last sql.NullInt64
	err := r.db.QueryRowContext(ctx,
		`SELECT submission_time FROM scrobbles
		 WHERE user_id = ? AND media_file_id = ?
		 ORDER BY submission_time DESC LIMIT 1`,
		userID, trackID).Scan(&last)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, fmt.Errorf("get last scrobble: %w", err)
	}
	if last.Valid && withinScrobbleWindow(time.UnixMilli(last.Int64), now) {
		res, err := r.db.ExecContext(ctx,
			`UPDATE scrobbles SET submission_time = ?
			 WHERE user_id = ? AND media_file_id = ? AND submission_time = ?`,
			when.UnixMilli(), userID, trackID, last.Int64)
		if err != nil {
			return false, fmt.Errorf("update scrobble: %w", err)
		}
		if n, _ := res.RowsAffected(); n > 0 {
			return true, nil
		}
	}
	if _, err := r.db.ExecContext(ctx,
		`INSERT INTO scrobbles (user_id, media_file_id, submission_time) VALUES (?, ?, ?)`,
		userID, trackID, when.UnixMilli()); err != nil {
		return false, fmt.Errorf("insert scrobble: %w", err)
	}
	return false, nil
}

func (r *IntegrationsRepo) GetScrobbles(ctx context.Context, userID string, from, to time.Time, trackID string, limit int) ([]Scrobble, error) {
	q := `SELECT media_file_id, submission_time FROM scrobbles WHERE user_id = ?`
	args := []any{userID}
	if trackID != "" {
		q += ` AND media_file_id = ?`
		args = append(args, trackID)
	}
	if !from.IsZero() {
		q += ` AND submission_time >= ?`
		args = append(args, from.UnixMilli())
	}
	if !to.IsZero() {
		q += ` AND submission_time <= ?`
		args = append(args, to.UnixMilli())
	}
	q += ` ORDER BY submission_time ASC, media_file_id LIMIT ?`
	args = append(args, limit)

	rows, err := r.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("get scrobbles: %w", err)
	}
	defer func(rows *sql.Rows) {
		_ = rows.Close()
	}(rows)

	var out []Scrobble
	for rows.Next() {
		var s Scrobble
		var t int64
		if err := rows.Scan(&s.MediaFileID, &t); err != nil {
			return nil, err
		}
		s.SubmissionTime = time.UnixMilli(t)
		out = append(out, s)
	}
	return out, rows.Err()
}

func (r *IntegrationsRepo) GetListenBrainzLink(ctx context.Context, userID string) (*ListenBrainzLink, error) {
	var l ListenBrainzLink
	err := r.db.QueryRowContext(ctx,
		`SELECT user_id, token, username, linked_at FROM user_listenbrainz WHERE user_id = ?`,
		userID).Scan(&l.UserID, &l.Token, &l.Username, &l.LinkedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get listenbrainz link: %w", err)
	}
	return &l, nil
}

func (r *IntegrationsRepo) SetListenBrainzLink(ctx context.Context, l *ListenBrainzLink) error {
	if l.LinkedAt.IsZero() {
		l.LinkedAt = time.Now()
	}
	_, err := r.db.ExecContext(ctx,
		`INSERT INTO user_listenbrainz (user_id, token, username, linked_at)
		 VALUES (?, ?, ?, ?)
		 ON CONFLICT(user_id) DO UPDATE SET
			token = excluded.token,
			username = excluded.username,
			linked_at = excluded.linked_at`,
		l.UserID, l.Token, l.Username, l.LinkedAt)
	if err != nil {
		return fmt.Errorf("set listenbrainz link: %w", err)
	}
	return nil
}

func (r *IntegrationsRepo) DeleteListenBrainzLink(ctx context.Context, userID string) error {
	if _, err := r.db.ExecContext(ctx,
		`DELETE FROM user_listenbrainz WHERE user_id = ?`, userID); err != nil {
		return fmt.Errorf("delete listenbrainz link: %w", err)
	}
	return nil
}

// EnqueueOutbox inserts one row per event; next_attempt_at is set to now so a just-enqueued row is due immediately.
func (r *IntegrationsRepo) EnqueueOutbox(ctx context.Context, rows []OutboxRow) error {
	now := time.Now()
	for _, row := range rows {
		if row.EventTime.IsZero() {
			row.EventTime = now
		}
		row.EventTime = row.EventTime.UTC()
		_, err := r.db.ExecContext(ctx,
			`INSERT INTO scrobble_outbox (user_id, track_id, service, kind, event_time, next_attempt_at, created_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?)`,
			row.UserID, row.TrackID, row.Service, row.Kind, row.EventTime, now, now)
		if err != nil {
			return fmt.Errorf("enqueue outbox: %w", err)
		}
	}
	return nil
}

// ClaimOutbox returns due rows (next_attempt_at <= now, attempts < OutboxMaxAttempts), oldest first, up to limit.
func (r *IntegrationsRepo) ClaimOutbox(ctx context.Context, now time.Time, limit int) ([]OutboxRow, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT id, user_id, track_id, service, kind, attempts, event_time, created_at
		 FROM scrobble_outbox
		 WHERE next_attempt_at <= ? AND attempts < ?
		 ORDER BY created_at, id
		 LIMIT ?`,
		now, OutboxMaxAttempts, limit)
	if err != nil {
		return nil, fmt.Errorf("claim outbox: %w", err)
	}
	defer func(rows *sql.Rows) {
		_ = rows.Close()
	}(rows)

	var out []OutboxRow
	for rows.Next() {
		var row OutboxRow
		if err := rows.Scan(&row.ID, &row.UserID, &row.TrackID, &row.Service, &row.Kind, &row.Attempts, &row.EventTime, &row.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

// OutboxDone deletes rows that submitted successfully.
func (r *IntegrationsRepo) OutboxDone(ctx context.Context, ids []int64) error {
	q, args := outboxIDQuery("DELETE FROM scrobble_outbox WHERE id IN", ids)
	if _, err := r.db.ExecContext(ctx, q, args...); err != nil {
		return fmt.Errorf("outbox done: %w", err)
	}
	return nil
}

// OutboxRetry records one failed attempt on each row and pushes next_attempt_at to `next`.
func (r *IntegrationsRepo) OutboxRetry(ctx context.Context, ids []int64, next time.Time) error {
	q, _ := outboxIDQuery("UPDATE scrobble_outbox SET attempts = attempts + 1, next_attempt_at = ? WHERE id IN", ids)
	if _, err := r.db.ExecContext(ctx, q, append([]any{next}, toAny(ids)...)...); err != nil {
		return fmt.Errorf("outbox retry: %w", err)
	}
	return nil
}

// DropOutboxService removes a user's pending rows for one service and returns the dropped count.
func (r *IntegrationsRepo) DropOutboxService(ctx context.Context, userID, service string) (int64, error) {
	res, err := r.db.ExecContext(ctx,
		`DELETE FROM scrobble_outbox WHERE user_id = ? AND service = ?`, userID, service)
	if err != nil {
		return 0, fmt.Errorf("drop outbox service: %w", err)
	}
	n, _ := res.RowsAffected()
	return n, nil
}

func outboxIDQuery(prefix string, ids []int64) (string, []any) {
	return fmt.Sprintf("%s (%s)", prefix, strings.Repeat("?,", len(ids)-1)+"?"), toAny(ids)
}

func toAny(ids []int64) []any {
	out := make([]any, len(ids))
	for i, id := range ids {
		out[i] = id
	}
	return out
}

// ListenBrainzSyncState is one listenbrainz_sync row: the linked user's feedback sweep progress + status.
type ListenBrainzSyncState struct {
	UserID       string
	NextOffset   int
	Total        int
	Syncing      bool
	FirstSynced  sql.NullTime
	LastSyncedAt sql.NullTime
}

// UpsertListenBrainzSync inserts or updates the progress row.
func (r *IntegrationsRepo) UpsertListenBrainzSync(ctx context.Context, st *ListenBrainzSyncState) error {
	_, err := r.db.ExecContext(ctx,
		`INSERT INTO listenbrainz_sync (user_id, next_offset, total, syncing, first_synced_at, last_synced_at)
		 VALUES (?, ?, ?, ?, ?, ?)
		 ON CONFLICT(user_id) DO UPDATE SET
			next_offset = excluded.next_offset,
			total = excluded.total,
			syncing = excluded.syncing,
			first_synced_at = excluded.first_synced_at,
			last_synced_at = excluded.last_synced_at`,
		st.UserID, st.NextOffset, st.Total, btoi(st.Syncing), st.FirstSynced, st.LastSyncedAt)
	if err != nil {
		return fmt.Errorf("upsert listenbrainz sync: %w", err)
	}
	return nil
}

func (r *IntegrationsRepo) GetListenBrainzSync(ctx context.Context, userID string) (*ListenBrainzSyncState, error) {
	var st ListenBrainzSyncState
	var syncing int
	err := r.db.QueryRowContext(ctx,
		`SELECT user_id, next_offset, total, syncing, first_synced_at, last_synced_at
		 FROM listenbrainz_sync WHERE user_id = ?`, userID).
		Scan(&st.UserID, &st.NextOffset, &st.Total, &syncing, &st.FirstSynced, &st.LastSyncedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get listenbrainz sync: %w", err)
	}
	st.Syncing = syncing != 0
	return &st, nil
}

// DeleteListenBrainzSync drops the progress row + the sync set (unlink).
func (r *IntegrationsRepo) DeleteListenBrainzSync(ctx context.Context, userID string) error {
	if _, err := r.db.ExecContext(ctx, `DELETE FROM listenbrainz_sync WHERE user_id = ?`, userID); err != nil {
		return fmt.Errorf("delete listenbrainz sync: %w", err)
	}
	if _, err := r.db.ExecContext(ctx, `DELETE FROM listenbrainz_sync_track WHERE user_id = ?`, userID); err != nil {
		return fmt.Errorf("delete listenbrainz sync set: %w", err)
	}
	return nil
}

// AddListenBrainzSyncTrack records a track in the sync set (idempotent).
func (r *IntegrationsRepo) AddListenBrainzSyncTrack(ctx context.Context, userID, trackID string) error {
	_, err := r.db.ExecContext(ctx,
		`INSERT INTO listenbrainz_sync_track (user_id, track_id) VALUES (?, ?)
		 ON CONFLICT(user_id, track_id) DO NOTHING`, userID, trackID)
	if err != nil {
		return fmt.Errorf("add listenbrainz sync track: %w", err)
	}
	return nil
}

func (r *IntegrationsRepo) ListListenBrainzSyncTracks(ctx context.Context, userID string) ([]string, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT track_id FROM listenbrainz_sync_track WHERE user_id = ? ORDER BY track_id`, userID)
	if err != nil {
		return nil, fmt.Errorf("list listenbrainz sync tracks: %w", err)
	}
	defer func(rows *sql.Rows) { _ = rows.Close() }(rows)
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

// RemoveListenBrainzSyncTracks drops tracks from the sync set.
func (r *IntegrationsRepo) RemoveListenBrainzSyncTracks(ctx context.Context, userID string, trackIDs []string) error {
	if len(trackIDs) == 0 {
		return nil
	}
	run := func(exec DBExecutor) error {
		for start := 0; start < len(trackIDs); start += idBatchSize {
			end := start + idBatchSize
			if end > len(trackIDs) {
				end = len(trackIDs)
			}
			chunk := trackIDs[start:end]
			ph := strings.Repeat("?,", len(chunk)-1) + "?"
			args := append([]any{userID}, toAnyStrings(chunk)...)
			if _, err := exec.ExecContext(ctx,
				fmt.Sprintf(`DELETE FROM listenbrainz_sync_track WHERE user_id = ? AND track_id IN (%s)`, ph), args...); err != nil {
				return fmt.Errorf("remove listenbrainz sync tracks: %w", err)
			}
		}
		return nil
	}

	sqlDB, ok := r.db.(*sql.DB)
	if !ok {
		return run(r.db)
	}
	tx, err := sqlDB.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin remove listenbrainz sync tracks: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback()
		}
	}()
	if err := run(tx); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit remove listenbrainz sync tracks: %w", err)
	}
	committed = true
	return nil
}

func toAnyStrings(ids []string) []any {
	out := make([]any, len(ids))
	for i, id := range ids {
		out[i] = id
	}
	return out
}

// ListListenBrainzLinks lists every user's ListenBrainz link (after-scan sync hook).
func (r *IntegrationsRepo) ListListenBrainzLinks(ctx context.Context) ([]*ListenBrainzLink, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT user_id, token, username, linked_at FROM user_listenbrainz ORDER BY user_id`)
	if err != nil {
		return nil, fmt.Errorf("list listenbrainz links: %w", err)
	}
	defer func(rows *sql.Rows) { _ = rows.Close() }(rows)
	var out []*ListenBrainzLink
	for rows.Next() {
		var l ListenBrainzLink
		if err := rows.Scan(&l.UserID, &l.Token, &l.Username, &l.LinkedAt); err != nil {
			return nil, err
		}
		out = append(out, &l)
	}
	return out, nil
}

// MarkMBArtistInfo records the outcome of an enrichment attempt for one artist.
func (r *IntegrationsRepo) MarkMBArtistInfo(ctx context.Context, artistID, status string) error {
	if _, err := r.db.ExecContext(ctx,
		`INSERT INTO mb_artist_info (artist_id, status, updated_at) VALUES (?, ?, ?)
		 ON CONFLICT(artist_id) DO UPDATE SET
			status = excluded.status, updated_at = excluded.updated_at`,
		artistID, status, time.Now()); err != nil {
		return fmt.Errorf("mark mb artist info: %w", err)
	}
	return nil
}

// GetMBArtistInfo returns the recorded status for one artist ("ok" / "missing.
func (r *IntegrationsRepo) GetMBArtistInfo(ctx context.Context, artistID string) (string, error) {
	var status string
	err := r.db.QueryRowContext(ctx,
		`SELECT status FROM mb_artist_info WHERE artist_id = ?`, artistID).Scan(&status)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("get mb artist info: %w", err)
	}
	return status, nil
}

// CountMBArtistInfo counts recorded outcomes by status.
func (r *IntegrationsRepo) CountMBArtistInfo(ctx context.Context) (ok, missing int, err error) {
	if err := r.db.QueryRowContext(ctx,
		`SELECT
			COALESCE(SUM(CASE WHEN status = 'ok' THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN status = 'missing' THEN 1 ELSE 0 END), 0)
		 FROM mb_artist_info`).Scan(&ok, &missing); err != nil {
		return 0, 0, fmt.Errorf("count mb artist info: %w", err)
	}
	return ok, missing, nil
}

// CountMBArtistInfoForLibraries counts recorded artist enrichment outcomes for artists in the given libraries.
func (r *IntegrationsRepo) CountMBArtistInfoForLibraries(ctx context.Context, libraryIDs []int) (ok, missing int, err error) {
	unique := dedupeLibraryIDs(libraryIDs)
	if len(unique) == 0 {
		return 0, 0, nil
	}
	clause, args := artistInLibrariesClause("a", unique)
	if err := r.db.QueryRowContext(ctx,
		`SELECT
			COALESCE(SUM(CASE WHEN m.status = 'ok' THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN m.status = 'missing' THEN 1 ELSE 0 END), 0)
		 FROM mb_artist_info m
		 JOIN artist a ON a.id = m.artist_id
		 WHERE `+clause, args...).Scan(&ok, &missing); err != nil {
		return 0, 0, fmt.Errorf("count mb artist info for libraries: %w", err)
	}
	return ok, missing, nil
}

// MarkMBAlbumInfo records the outcome of one album's MusicBrainz lookup.
func (r *IntegrationsRepo) MarkMBAlbumInfo(ctx context.Context, albumID, status string) error {
	if _, err := r.db.ExecContext(ctx,
		`INSERT INTO mb_album_info (album_id, status, updated_at) VALUES (?, ?, ?)
		 ON CONFLICT(album_id) DO UPDATE SET
			status = excluded.status, updated_at = excluded.updated_at`,
		albumID, status, time.Now()); err != nil {
		return fmt.Errorf("mark mb album info: %w", err)
	}
	return nil
}

// GetMBAlbumInfo returns the recorded status for one album ("ok" / "missing.
func (r *IntegrationsRepo) GetMBAlbumInfo(ctx context.Context, albumID string) (string, error) {
	var status string
	err := r.db.QueryRowContext(ctx,
		`SELECT status FROM mb_album_info WHERE album_id = ?`, albumID).Scan(&status)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("get mb album info: %w", err)
	}
	return status, nil
}

// CountMBAlbumInfo counts recorded outcomes by status.
func (r *IntegrationsRepo) CountMBAlbumInfo(ctx context.Context) (ok, missing int, err error) {
	if err := r.db.QueryRowContext(ctx,
		`SELECT
			COALESCE(SUM(CASE WHEN status = 'ok' THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN status = 'missing' THEN 1 ELSE 0 END), 0)
		 FROM mb_album_info`).Scan(&ok, &missing); err != nil {
		return 0, 0, fmt.Errorf("count mb album info: %w", err)
	}
	return ok, missing, nil
}

// CountMBAlbumInfoForLibraries counts recorded album enrichment outcomes for albums in the given libraries.
func (r *IntegrationsRepo) CountMBAlbumInfoForLibraries(ctx context.Context, libraryIDs []int) (ok, missing int, err error) {
	unique := dedupeLibraryIDs(libraryIDs)
	if len(unique) == 0 {
		return 0, 0, nil
	}
	ph := strings.Repeat("?,", len(unique)-1) + "?"
	args := make([]any, len(unique))
	for i, id := range unique {
		args[i] = id
	}
	if err := r.db.QueryRowContext(ctx,
		`SELECT
			COALESCE(SUM(CASE WHEN m.status = 'ok' THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN m.status = 'missing' THEN 1 ELSE 0 END), 0)
		 FROM mb_album_info m
		 JOIN album al ON al.id = m.album_id
		 WHERE al.library_id IN (`+ph+`)`, args...).Scan(&ok, &missing); err != nil {
		return 0, 0, fmt.Errorf("count mb album info for libraries: %w", err)
	}
	return ok, missing, nil
}
