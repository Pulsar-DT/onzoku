package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// OutboxServiceTargetPrefix identifies a scrobble_outbox row targeting a specific
// user_scrobble_targets entry (e.g. "lbt:st-0123456789ab").
const OutboxServiceTargetPrefix = "lbt:"

// OutboxServiceForTarget returns the scrobble_outbox service key for a custom scrobble target ID.
func OutboxServiceForTarget(targetID string) string {
	return OutboxServiceTargetPrefix + targetID
}

// ParseOutboxTargetService extracts the target ID from a custom scrobble target outbox service key.
func ParseOutboxTargetService(service string) (string, bool) {
	if !strings.HasPrefix(service, OutboxServiceTargetPrefix) {
		return "", false
	}
	id := strings.TrimPrefix(service, OutboxServiceTargetPrefix)
	if id == "" {
		return "", false
	}
	return id, true
}

// ScrobbleTarget represents a per-user ListenBrainz-compatible scrobbling endpoint
// (e.g., official ListenBrainz, Maloja, Koito, Libre.fm LB-compat, or self-hosted LB).
type ScrobbleTarget struct {
	ID                string
	UserID            string
	Name              string
	BaseURL           string
	Token             string // Encrypted at rest (never raw plaintext).
	Username          string
	Enabled           bool
	ScrobbleEnabled   bool
	NowPlayingEnabled bool
	LoveEnabled       bool
	CreatedAt         time.Time
	UpdatedAt         time.Time
}

// ScrobbleTargetsRepo manages per-user ListenBrainz-compatible scrobble targets.
type ScrobbleTargetsRepo struct {
	db DBExecutor
}

func NewScrobbleTargetsRepo(db DBExecutor) (*ScrobbleTargetsRepo, error) {
	return &ScrobbleTargetsRepo{db: db}, nil
}

// Copy re-binds the repo to a transaction (Store.ExecTx).
func (r *ScrobbleTargetsRepo) Copy(tx DBExecutor) *ScrobbleTargetsRepo {
	return &ScrobbleTargetsRepo{db: tx}
}

func scanScrobbleTarget(row Scannable) (*ScrobbleTarget, error) {
	var t ScrobbleTarget
	err := row.Scan(
		&t.ID,
		&t.UserID,
		&t.Name,
		&t.BaseURL,
		&t.Token,
		&t.Username,
		&t.Enabled,
		&t.ScrobbleEnabled,
		&t.NowPlayingEnabled,
		&t.LoveEnabled,
		&t.CreatedAt,
		&t.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}
	return &t, nil
}

// Create inserts a new scrobble target for a user.
func (r *ScrobbleTargetsRepo) Create(ctx context.Context, t *ScrobbleTarget) error {
	now := time.Now().UTC()
	if t.CreatedAt.IsZero() {
		t.CreatedAt = now
	}
	if t.UpdatedAt.IsZero() {
		t.UpdatedAt = now
	}
	_, err := r.db.ExecContext(ctx,
		`INSERT INTO user_scrobble_targets
		 (id, user_id, name, base_url, token, username, enabled, scrobble_enabled, now_playing_enabled, love_enabled, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		t.ID,
		t.UserID,
		t.Name,
		t.BaseURL,
		t.Token,
		t.Username,
		t.Enabled,
		t.ScrobbleEnabled,
		t.NowPlayingEnabled,
		t.LoveEnabled,
		t.CreatedAt,
		t.UpdatedAt,
	)
	if err != nil {
		return fmt.Errorf("create scrobble target: %w", err)
	}
	return nil
}

// Update updates an existing scrobble target scoped to its owner userID.
func (r *ScrobbleTargetsRepo) Update(ctx context.Context, t *ScrobbleTarget) error {
	t.UpdatedAt = time.Now().UTC()
	res, err := r.db.ExecContext(ctx,
		`UPDATE user_scrobble_targets
		 SET name = ?, base_url = ?, token = ?, username = ?,
		     enabled = ?, scrobble_enabled = ?, now_playing_enabled = ?, love_enabled = ?,
		     updated_at = ?
		 WHERE id = ? AND user_id = ?`,
		t.Name,
		t.BaseURL,
		t.Token,
		t.Username,
		t.Enabled,
		t.ScrobbleEnabled,
		t.NowPlayingEnabled,
		t.LoveEnabled,
		t.UpdatedAt,
		t.ID,
		t.UserID,
	)
	if err != nil {
		return fmt.Errorf("update scrobble target: %w", err)
	}
	if n, err := res.RowsAffected(); err == nil && n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

// Delete removes a scrobble target scoped to its owner userID.
func (r *ScrobbleTargetsRepo) Delete(ctx context.Context, userID, id string) error {
	res, err := r.db.ExecContext(ctx,
		`DELETE FROM user_scrobble_targets WHERE id = ? AND user_id = ?`,
		id, userID,
	)
	if err != nil {
		return fmt.Errorf("delete scrobble target: %w", err)
	}
	if n, err := res.RowsAffected(); err == nil && n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

// Get returns a single scrobble target owned by userID, or (nil, nil) if not found.
func (r *ScrobbleTargetsRepo) Get(ctx context.Context, userID, id string) (*ScrobbleTarget, error) {
	t, err := scanScrobbleTarget(r.db.QueryRowContext(ctx,
		`SELECT id, user_id, name, base_url, token, username, enabled, scrobble_enabled, now_playing_enabled, love_enabled, created_at, updated_at
		 FROM user_scrobble_targets
		 WHERE id = ? AND user_id = ?`,
		id, userID,
	))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get scrobble target: %w", err)
	}
	return t, nil
}

// GetByID returns a single scrobble target by ID regardless of user (used by background workers).
func (r *ScrobbleTargetsRepo) GetByID(ctx context.Context, id string) (*ScrobbleTarget, error) {
	t, err := scanScrobbleTarget(r.db.QueryRowContext(ctx,
		`SELECT id, user_id, name, base_url, token, username, enabled, scrobble_enabled, now_playing_enabled, love_enabled, created_at, updated_at
		 FROM user_scrobble_targets
		 WHERE id = ?`,
		id,
	))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get scrobble target by id: %w", err)
	}
	return t, nil
}

// ListByUser returns all scrobble targets configured for userID.
func (r *ScrobbleTargetsRepo) ListByUser(ctx context.Context, userID string) ([]*ScrobbleTarget, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT id, user_id, name, base_url, token, username, enabled, scrobble_enabled, now_playing_enabled, love_enabled, created_at, updated_at
		 FROM user_scrobble_targets
		 WHERE user_id = ?
		 ORDER BY created_at ASC, id ASC`,
		userID,
	)
	if err != nil {
		return nil, fmt.Errorf("list scrobble targets: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []*ScrobbleTarget
	for rows.Next() {
		t, err := scanScrobbleTarget(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// ListEnabledByUser returns all enabled scrobble targets configured for userID.
func (r *ScrobbleTargetsRepo) ListEnabledByUser(ctx context.Context, userID string) ([]*ScrobbleTarget, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT id, user_id, name, base_url, token, username, enabled, scrobble_enabled, now_playing_enabled, love_enabled, created_at, updated_at
		 FROM user_scrobble_targets
		 WHERE user_id = ? AND enabled = ?
		 ORDER BY created_at ASC, id ASC`,
		userID, true,
	)
	if err != nil {
		return nil, fmt.Errorf("list enabled scrobble targets: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []*ScrobbleTarget
	for rows.Next() {
		t, err := scanScrobbleTarget(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// HasEnabledForUser reports whether userID has at least one enabled custom scrobble target.
func (r *ScrobbleTargetsRepo) HasEnabledForUser(ctx context.Context, userID string) (bool, error) {
	var n int
	err := r.db.QueryRowContext(ctx,
		`SELECT 1 FROM user_scrobble_targets WHERE user_id = ? AND enabled = ? LIMIT 1`,
		userID, true,
	).Scan(&n)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("has enabled scrobble targets: %w", err)
	}
	return true, nil
}

// EnqueueTargetOutboxRetry inserts a targeted scrobble_outbox retry row for a specific custom target
// after a failed fan-out delivery attempt.
func (r *ScrobbleTargetsRepo) EnqueueTargetOutboxRetry(ctx context.Context, row OutboxRow, targetID string, attempts int, nextAttempt time.Time) error {
	now := time.Now().UTC()
	eventTime := row.EventTime
	if eventTime.IsZero() {
		eventTime = now
	}
	_, err := r.db.ExecContext(ctx,
		`INSERT INTO scrobble_outbox (user_id, track_id, service, kind, attempts, event_time, next_attempt_at, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		row.UserID,
		row.TrackID,
		OutboxServiceForTarget(targetID),
		row.Kind,
		attempts,
		eventTime.UTC(),
		nextAttempt.UTC(),
		now,
	)
	if err != nil {
		return fmt.Errorf("enqueue target outbox retry: %w", err)
	}
	return nil
}
