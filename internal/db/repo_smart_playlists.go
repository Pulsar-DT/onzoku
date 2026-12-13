package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// SmartPlaylistIDPrefix is prepended to smart playlist IDs when exposed through
// standard Subsonic getPlaylists / getPlaylist endpoints.
const SmartPlaylistIDPrefix = "smart:"

// RuleValue holds a condition value as a string while accepting JSON strings,
// numbers, or booleans during unmarshaling.
type RuleValue string

// UnmarshalJSON accepts JSON string, number, boolean, or null values.
func (v *RuleValue) UnmarshalJSON(data []byte) error {
	s := strings.TrimSpace(string(data))
	if s == "" || s == "null" {
		*v = ""
		return nil
	}
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		var str string
		if err := json.Unmarshal(data, &str); err != nil {
			return err
		}
		*v = RuleValue(str)
		return nil
	}
	*v = RuleValue(s)
	return nil
}

// SmartPlaylistCondition defines a single predicate against a track or user stat.
type SmartPlaylistCondition struct {
	Field string    `json:"field"`
	Op    string    `json:"op"`
	Value RuleValue `json:"value"`
}

// SmartPlaylistRules defines the match mode and condition list for a smart playlist.
type SmartPlaylistRules struct {
	Match      string                   `json:"match"` // "all" | "any"
	Conditions []SmartPlaylistCondition `json:"conditions"`
}

// SmartPlaylistModel represents a row in the smart_playlists table.
type SmartPlaylistModel struct {
	ID        string             `json:"id"`
	UserID    string             `json:"userId"`
	OwnerName string             `json:"owner"`
	Name      string             `json:"name"`
	Comment   string             `json:"comment"`
	Public    bool               `json:"public"`
	RulesJSON string             `json:"-"`
	Rules     SmartPlaylistRules `json:"rules"`
	SortBy    string             `json:"sortBy"`
	MaxItems  int                `json:"maxItems"`
	CreatedAt time.Time          `json:"createdAt"`
	UpdatedAt time.Time          `json:"updatedAt"`
}

var validSmartSortModes = map[string]string{
	"recently_added":  "t.created_at DESC, t.id ASC",
	"most_played":     "COALESCE(s.play_count, 0) DESC, s.play_date DESC, t.id ASC",
	"recently_played": "s.play_date DESC, t.id ASC",
	"random":          "RANDOM()",
	"title":           "LOWER(t.title) ASC, t.id ASC",
	"artist":          "LOWER(t.artist) ASC, LOWER(t.album) ASC, t.disc_number ASC, t.track_number ASC, t.id ASC",
	"year_desc":       "t.year DESC, LOWER(t.album) ASC, t.disc_number ASC, t.track_number ASC, t.id ASC",
	"year_asc":        "t.year ASC, LOWER(t.album) ASC, t.disc_number ASC, t.track_number ASC, t.id ASC",
}

// ValidateSmartPlaylist validates and normalizes rules, sortBy, and maxItems.
func ValidateSmartPlaylist(rules *SmartPlaylistRules, sortBy string, maxItems int) (string, int, error) {
	if rules.Match == "" {
		rules.Match = "all"
	}
	if rules.Match != "all" && rules.Match != "any" {
		return "", 0, fmt.Errorf("invalid match mode %q (want all or any)", rules.Match)
	}
	if rules.Conditions == nil {
		rules.Conditions = []SmartPlaylistCondition{}
	}
	for i, c := range rules.Conditions {
		if _, _, err := buildSmartConditionSQL(c, time.Now()); err != nil {
			return "", 0, fmt.Errorf("condition[%d]: %w", i, err)
		}
	}
	if sortBy == "" {
		sortBy = "recently_added"
	}
	if _, ok := validSmartSortModes[sortBy]; !ok {
		return "", 0, fmt.Errorf("invalid sortBy %q", sortBy)
	}
	if maxItems <= 0 {
		maxItems = 100
	}
	if maxItems > 1000 {
		maxItems = 1000
	}
	return sortBy, maxItems, nil
}

// SmartPlaylistRepo handles CRUD and dynamic track evaluation for smart playlists.
type SmartPlaylistRepo struct {
	db DBExecutor
}

// NewSmartPlaylistRepo creates a SmartPlaylistRepo backed by db.
func NewSmartPlaylistRepo(db DBExecutor) (*SmartPlaylistRepo, error) {
	return &SmartPlaylistRepo{db: db}, nil
}

// Copy returns a transaction-scoped copy of SmartPlaylistRepo.
func (r *SmartPlaylistRepo) Copy(db DBExecutor) *SmartPlaylistRepo {
	return &SmartPlaylistRepo{db: db}
}

const (
	smartPlaylistCols = `sp.id, sp.user_id, u.user_name, sp.name, sp.comment, sp.public, sp.rules_json, sp.sort_by, sp.max_items, sp.created_at, sp.updated_at`

	queryGetSmartPlaylist = `
		SELECT ` + smartPlaylistCols + `
		FROM smart_playlists sp
		JOIN user u ON u.id = sp.user_id
		WHERE sp.id = ?`

	queryListVisibleSmartPlaylists = `
		SELECT ` + smartPlaylistCols + `
		FROM smart_playlists sp
		JOIN user u ON u.id = sp.user_id
		WHERE sp.user_id = ? OR sp.public = TRUE
		ORDER BY sp.name ASC, sp.id ASC`

	queryListSmartPlaylistsByUser = `
		SELECT ` + smartPlaylistCols + `
		FROM smart_playlists sp
		JOIN user u ON u.id = sp.user_id
		WHERE sp.user_id = ?
		ORDER BY sp.name ASC, sp.id ASC`

	queryCreateSmartPlaylist = `
		INSERT INTO smart_playlists (
			id, user_id, name, comment, public, rules_json, sort_by, max_items, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`

	queryUpdateSmartPlaylist = `
		UPDATE smart_playlists
		SET name = ?, comment = ?, public = ?, rules_json = ?, sort_by = ?, max_items = ?, updated_at = ?
		WHERE id = ?`

	queryDeleteSmartPlaylist = `DELETE FROM smart_playlists WHERE id = ?`
)

func scanSmartPlaylist(row Scannable) (*SmartPlaylistModel, error) {
	m := &SmartPlaylistModel{}
	if err := row.Scan(
		&m.ID, &m.UserID, &m.OwnerName, &m.Name, &m.Comment, &m.Public,
		&m.RulesJSON, &m.SortBy, &m.MaxItems, &m.CreatedAt, &m.UpdatedAt,
	); err != nil {
		return nil, err
	}
	if m.RulesJSON != "" {
		if err := json.Unmarshal([]byte(m.RulesJSON), &m.Rules); err != nil {
			m.Rules = SmartPlaylistRules{Match: "all", Conditions: []SmartPlaylistCondition{}}
		}
	}
	if m.Rules.Match == "" {
		m.Rules.Match = "all"
	}
	if m.Rules.Conditions == nil {
		m.Rules.Conditions = []SmartPlaylistCondition{}
	}
	return m, nil
}

// Create inserts a new smart playlist row.
func (r *SmartPlaylistRepo) Create(ctx context.Context, m *SmartPlaylistModel) error {
	now := time.Now().UTC()
	if m.CreatedAt.IsZero() {
		m.CreatedAt = now
	}
	m.UpdatedAt = now
	if m.RulesJSON == "" {
		raw, err := json.Marshal(m.Rules)
		if err != nil {
			return fmt.Errorf("marshal smart playlist rules: %w", err)
		}
		m.RulesJSON = string(raw)
	}
	_, err := r.db.ExecContext(ctx, queryCreateSmartPlaylist,
		m.ID, m.UserID, m.Name, m.Comment, m.Public, m.RulesJSON, m.SortBy, m.MaxItems, m.CreatedAt, m.UpdatedAt,
	)
	if err != nil {
		return fmt.Errorf("create smart playlist: %w", err)
	}
	return nil
}

// Update updates an existing smart playlist row.
func (r *SmartPlaylistRepo) Update(ctx context.Context, m *SmartPlaylistModel) error {
	m.UpdatedAt = time.Now().UTC()
	raw, err := json.Marshal(m.Rules)
	if err != nil {
		return fmt.Errorf("marshal smart playlist rules: %w", err)
	}
	m.RulesJSON = string(raw)
	_, err = r.db.ExecContext(ctx, queryUpdateSmartPlaylist,
		m.Name, m.Comment, m.Public, m.RulesJSON, m.SortBy, m.MaxItems, m.UpdatedAt, m.ID,
	)
	if err != nil {
		return fmt.Errorf("update smart playlist: %w", err)
	}
	return nil
}

// Delete removes a smart playlist by ID.
func (r *SmartPlaylistRepo) Delete(ctx context.Context, id string) error {
	if _, err := r.db.ExecContext(ctx, queryDeleteSmartPlaylist, id); err != nil {
		return fmt.Errorf("delete smart playlist: %w", err)
	}
	return nil
}

// Get returns a smart playlist by ID, or nil if not found.
func (r *SmartPlaylistRepo) Get(ctx context.Context, id string) (*SmartPlaylistModel, error) {
	m, err := scanSmartPlaylist(r.db.QueryRowContext(ctx, queryGetSmartPlaylist, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get smart playlist: %w", err)
	}
	return m, nil
}

// ListVisible returns all smart playlists owned by userID or marked public.
func (r *SmartPlaylistRepo) ListVisible(ctx context.Context, userID string) ([]*SmartPlaylistModel, error) {
	return r.listQuery(ctx, queryListVisibleSmartPlaylists, userID)
}

// ListByUser returns all smart playlists owned by userID.
func (r *SmartPlaylistRepo) ListByUser(ctx context.Context, userID string) ([]*SmartPlaylistModel, error) {
	return r.listQuery(ctx, queryListSmartPlaylistsByUser, userID)
}

func (r *SmartPlaylistRepo) listQuery(ctx context.Context, query string, args ...any) ([]*SmartPlaylistModel, error) {
	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list smart playlists: %w", err)
	}
	defer func(rows *sql.Rows) { _ = rows.Close() }(rows)

	out := []*SmartPlaylistModel{}
	for rows.Next() {
		m, err := scanSmartPlaylist(rows)
		if err != nil {
			return nil, fmt.Errorf("scan smart playlist: %w", err)
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// SmartPlaylistSummary holds lightweight aggregate metadata for a smart playlist
// without hydrating full 65-column TrackModel rows.
type SmartPlaylistSummary struct {
	SongCount     int
	TotalDuration int
	FirstTrackID  string
}

func buildSmartPlaylistQueryParts(userID string, sp *SmartPlaylistModel, now time.Time) (whereSQL, orderBy string, args []any, err error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	args = []any{userID, userID}
	where := []string{"t.library_id" + userLibAccess}

	if len(sp.Rules.Conditions) > 0 {
		condClauses := make([]string, 0, len(sp.Rules.Conditions))
		for _, c := range sp.Rules.Conditions {
			clause, cArgs, cErr := buildSmartConditionSQL(c, now)
			if cErr != nil {
				return "", "", nil, fmt.Errorf("smart playlist %s rule error: %w", sp.ID, cErr)
			}
			condClauses = append(condClauses, "("+clause+")")
			args = append(args, cArgs...)
		}
		joiner := " AND "
		if sp.Rules.Match == "any" {
			joiner = " OR "
		}
		where = append(where, "("+strings.Join(condClauses, joiner)+")")
	}

	orderBy, ok := validSmartSortModes[sp.SortBy]
	if !ok {
		orderBy = validSmartSortModes["recently_added"]
	}

	limit := sp.MaxItems
	if limit <= 0 {
		limit = 100
	}
	if limit > 1000 {
		limit = 1000
	}
	args = append(args, limit)
	return strings.Join(where, " AND "), orderBy, args, nil
}

// EvaluateSummary computes song count, total duration, and first track ID for a smart playlist
// without hydrating full TrackModel rows.
func (r *SmartPlaylistRepo) EvaluateSummary(ctx context.Context, userID string, sp *SmartPlaylistModel, now time.Time) (*SmartPlaylistSummary, error) {
	whereSQL, orderBy, args, err := buildSmartPlaylistQueryParts(userID, sp, now)
	if err != nil {
		return nil, err
	}

	query := `SELECT t.id, t.duration FROM media_file t` +
		` LEFT JOIN track_stats s ON s.media_file_id = t.id AND s.user_id = ?` +
		` WHERE ` + whereSQL +
		` ORDER BY ` + orderBy +
		` LIMIT ?`

	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("evaluate smart playlist summary: %w", err)
	}
	defer func(rows *sql.Rows) { _ = rows.Close() }(rows)

	summary := &SmartPlaylistSummary{}
	for rows.Next() {
		var id string
		var dur float64
		if err := rows.Scan(&id, &dur); err != nil {
			return nil, fmt.Errorf("scan smart playlist summary: %w", err)
		}
		if summary.SongCount == 0 {
			summary.FirstTrackID = id
		}
		summary.SongCount++
		summary.TotalDuration += int(dur)
	}
	return summary, rows.Err()
}

// Evaluate executes a smart playlist's rules for userID and returns matching tracks.
func (r *SmartPlaylistRepo) Evaluate(ctx context.Context, userID string, sp *SmartPlaylistModel, now time.Time) ([]*TrackModel, error) {
	whereSQL, orderBy, args, err := buildSmartPlaylistQueryParts(userID, sp, now)
	if err != nil {
		return nil, err
	}

	query := queryGetTrackBase +
		" WHERE " + whereSQL +
		" ORDER BY " + orderBy +
		" LIMIT ?"

	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("evaluate smart playlist: %w", err)
	}
	defer func(rows *sql.Rows) { _ = rows.Close() }(rows)

	tr := &TrackRepo{db: r.db}
	var tracks []*TrackModel
	for rows.Next() {
		t, err := tr.scanTrack(rows)
		if err != nil {
			return nil, fmt.Errorf("scan smart playlist track: %w", err)
		}
		tracks = append(tracks, t)
	}
	return tracks, rows.Err()
}

func buildSmartConditionSQL(c SmartPlaylistCondition, now time.Time) (string, []any, error) {
	val := strings.TrimSpace(string(c.Value))
	op := c.Op

	switch c.Field {
	case "genre":
		return buildStringCondition("t.genre", op, val)
	case "artist":
		return buildStringCondition("t.artist", op, val)
	case "album":
		return buildStringCondition("t.album", op, val)
	case "title":
		return buildStringCondition("t.title", op, val)
	case "format":
		return buildStringCondition("t.suffix", op, strings.TrimPrefix(val, "."))
	case "year":
		return buildIntCondition("t.year", op, val)
	case "playCount":
		return buildIntCondition("COALESCE(s.play_count, 0)", op, val)
	case "rating":
		return buildIntCondition("COALESCE(s.rating, 0)", op, val)
	case "bitrate":
		return buildIntCondition("t.bit_rate", op, val)
	case "starred":
		b, err := parseRuleBool(val)
		if err != nil {
			return "", nil, fmt.Errorf("starred: %w", err)
		}
		if op == "" {
			op = "is"
		}
		if op != "is" && op != "isNot" {
			return "", nil, fmt.Errorf("starred: unsupported op %q", op)
		}
		wantTrue := b
		if op == "isNot" {
			wantTrue = !wantTrue
		}
		if wantTrue {
			return "s.starred = 1", nil, nil
		}
		return "s.starred IS NULL OR s.starred = 0", nil, nil
	case "neverPlayed":
		b := true
		if val != "" {
			var err error
			b, err = parseRuleBool(val)
			if err != nil {
				return "", nil, fmt.Errorf("neverPlayed: %w", err)
			}
		}
		if op == "" {
			op = "is"
		}
		if op != "is" && op != "isNot" {
			return "", nil, fmt.Errorf("neverPlayed: unsupported op %q", op)
		}
		wantNever := b
		if op == "isNot" {
			wantNever = !wantNever
		}
		if wantNever {
			return "COALESCE(s.play_count, 0) = 0", nil, nil
		}
		return "COALESCE(s.play_count, 0) > 0", nil, nil
	case "addedWithinDays":
		days, err := strconv.Atoi(val)
		if err != nil || days < 0 {
			return "", nil, fmt.Errorf("addedWithinDays: invalid days %q", val)
		}
		cutoff := now.AddDate(0, 0, -days)
		if op == "" {
			op = "lte"
		}
		switch op {
		case "is", "lte", "lt":
			return "t.created_at IS NOT NULL AND t.created_at >= ?", []any{cutoff}, nil
		case "isNot", "gt", "gte":
			return "t.created_at IS NULL OR t.created_at < ?", []any{cutoff}, nil
		default:
			return "", nil, fmt.Errorf("addedWithinDays: unsupported op %q", op)
		}
	case "playedWithinDays":
		days, err := strconv.Atoi(val)
		if err != nil || days < 0 {
			return "", nil, fmt.Errorf("playedWithinDays: invalid days %q", val)
		}
		cutoff := now.AddDate(0, 0, -days)
		if op == "" {
			op = "lte"
		}
		switch op {
		case "is", "lte", "lt":
			return "s.play_date IS NOT NULL AND s.play_date >= ?", []any{cutoff}, nil
		case "isNot", "gt", "gte":
			return "s.play_date IS NULL OR s.play_date < ?", []any{cutoff}, nil
		default:
			return "", nil, fmt.Errorf("playedWithinDays: unsupported op %q", op)
		}
	default:
		return "", nil, fmt.Errorf("unsupported field %q", c.Field)
	}
}

func buildStringCondition(col, op, val string) (string, []any, error) {
	switch op {
	case "is":
		return fmt.Sprintf("LOWER(%s) = LOWER(?)", col), []any{val}, nil
	case "isNot":
		return fmt.Sprintf("LOWER(%s) != LOWER(?)", col), []any{val}, nil
	case "contains":
		escaped := escapeLike(val)
		return fmt.Sprintf(`LOWER(%s) LIKE LOWER(?) ESCAPE '\'`, col), []any{"%" + escaped + "%"}, nil
	default:
		return "", nil, fmt.Errorf("unsupported string op %q for %s", op, col)
	}
}

func buildIntCondition(col, op, val string) (string, []any, error) {
	n, err := strconv.Atoi(val)
	if err != nil {
		return "", nil, fmt.Errorf("invalid integer %q for %s", val, col)
	}
	switch op {
	case "is":
		return fmt.Sprintf("%s = ?", col), []any{n}, nil
	case "isNot":
		return fmt.Sprintf("%s != ?", col), []any{n}, nil
	case "gt":
		return fmt.Sprintf("%s > ?", col), []any{n}, nil
	case "gte":
		return fmt.Sprintf("%s >= ?", col), []any{n}, nil
	case "lt":
		return fmt.Sprintf("%s < ?", col), []any{n}, nil
	case "lte":
		return fmt.Sprintf("%s <= ?", col), []any{n}, nil
	default:
		return "", nil, fmt.Errorf("unsupported numeric op %q for %s", op, col)
	}
}

func parseRuleBool(v string) (bool, error) {
	switch strings.ToLower(v) {
	case "true", "1", "yes":
		return true, nil
	case "false", "0", "no":
		return false, nil
	default:
		return false, fmt.Errorf("invalid boolean %q", v)
	}
}

func escapeLike(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return r.Replace(s)
}
