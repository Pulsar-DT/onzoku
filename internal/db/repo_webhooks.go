package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// WebhookModel represents a configured outbound webhook subscription.
type WebhookModel struct {
	ID        string    `json:"id"`
	URL       string    `json:"url"`
	Secret    string    `json:"-"`
	Events    []string  `json:"events"`
	Enabled   bool      `json:"enabled"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// HasEvent reports whether the webhook subscribes to the given event name (or "*" wildcard).
func (w *WebhookModel) HasEvent(event string) bool {
	if w == nil || !w.Enabled {
		return false
	}
	if len(w.Events) == 0 {
		return true
	}
	for _, e := range w.Events {
		e = strings.TrimSpace(e)
		if e == "*" || strings.EqualFold(e, event) {
			return true
		}
	}
	return false
}

// WebhooksRepo manages outbound webhook configurations.
type WebhooksRepo struct {
	db DBExecutor
}

func NewWebhooksRepo(db DBExecutor) (*WebhooksRepo, error) {
	return &WebhooksRepo{db: db}, nil
}

func (r *WebhooksRepo) Copy(db DBExecutor) *WebhooksRepo {
	return &WebhooksRepo{db: db}
}

func encodeWebhookEvents(events []string) string {
	clean := make([]string, 0, len(events))
	seen := make(map[string]struct{}, len(events))
	for _, ev := range events {
		ev = strings.TrimSpace(ev)
		if ev == "" {
			continue
		}
		if _, ok := seen[ev]; ok {
			continue
		}
		seen[ev] = struct{}{}
		clean = append(clean, ev)
	}
	raw, err := json.Marshal(clean)
	if err != nil {
		return "[]"
	}
	return string(raw)
}

func decodeWebhookEvents(raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	if strings.HasPrefix(raw, "[") {
		var list []string
		if err := json.Unmarshal([]byte(raw), &list); err == nil {
			return list
		}
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func scanWebhook(row Scannable) (*WebhookModel, error) {
	var m WebhookModel
	var eventsRaw string
	err := row.Scan(&m.ID, &m.URL, &m.Secret, &eventsRaw, &m.Enabled, &m.CreatedAt, &m.UpdatedAt)
	if err != nil {
		return nil, err
	}
	m.Events = decodeWebhookEvents(eventsRaw)
	return &m, nil
}

func (r *WebhooksRepo) Create(ctx context.Context, m *WebhookModel) error {
	now := time.Now().UTC()
	if m.CreatedAt.IsZero() {
		m.CreatedAt = now
	}
	if m.UpdatedAt.IsZero() {
		m.UpdatedAt = now
	}
	_, err := r.db.ExecContext(ctx,
		`INSERT INTO webhooks (id, url, secret, events, enabled, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`,
		m.ID, m.URL, m.Secret, encodeWebhookEvents(m.Events), m.Enabled, m.CreatedAt, m.UpdatedAt,
	)
	return err
}

func (r *WebhooksRepo) Update(ctx context.Context, m *WebhookModel) error {
	m.UpdatedAt = time.Now().UTC()
	res, err := r.db.ExecContext(ctx,
		`UPDATE webhooks SET url = ?, secret = ?, events = ?, enabled = ?, updated_at = ?
		 WHERE id = ?`,
		m.URL, m.Secret, encodeWebhookEvents(m.Events), m.Enabled, m.UpdatedAt, m.ID,
	)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err == nil && n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

func (r *WebhooksRepo) Delete(ctx context.Context, id string) error {
	res, err := r.db.ExecContext(ctx, `DELETE FROM webhooks WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err == nil && n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

func (r *WebhooksRepo) Get(ctx context.Context, id string) (*WebhookModel, error) {
	m, err := scanWebhook(r.db.QueryRowContext(ctx,
		`SELECT id, url, secret, events, enabled, created_at, updated_at FROM webhooks WHERE id = ?`, id,
	))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return m, err
}

func (r *WebhooksRepo) List(ctx context.Context) ([]*WebhookModel, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT id, url, secret, events, enabled, created_at, updated_at
		 FROM webhooks ORDER BY created_at ASC, id ASC`,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var out []*WebhookModel
	for rows.Next() {
		m, err := scanWebhook(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func (r *WebhooksRepo) ListEnabled(ctx context.Context) ([]*WebhookModel, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT id, url, secret, events, enabled, created_at, updated_at
		 FROM webhooks WHERE enabled = ? ORDER BY created_at ASC, id ASC`,
		true,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var out []*WebhookModel
	for rows.Next() {
		m, err := scanWebhook(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}
