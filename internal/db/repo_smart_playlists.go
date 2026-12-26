package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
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

// SmartPlaylistRules defines the match mode, conditions, and optional nested rule groups.
type SmartPlaylistRules struct {
	Match      string                   `json:"match"` // "all" | "any"
	Conditions []SmartPlaylistCondition `json:"conditions"`
	Groups     []SmartPlaylistRules     `json:"groups,omitempty"`
}

const (
	maxSmartRuleDepth      = 8
	maxSmartRuleGroups     = 32
	maxSmartRuleConditions = 64
)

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
	"bpm_asc":         "COALESCE(NULLIF(se.bpm, 0), t.bpm) ASC, t.id ASC",
	"bpm_desc":        "COALESCE(NULLIF(se.bpm, 0), t.bpm) DESC, t.id ASC",
	"energy_desc":     "COALESCE(se.energy, 0) DESC, t.id ASC",
	"duration_asc":    "t.duration ASC, t.id ASC",
	"duration_desc":   "t.duration DESC, t.id ASC",
}

type smartRuleCounts struct {
	groups     int
	conditions int
}

func validateSmartRuleGroup(rules *SmartPlaylistRules, depth int, counts *smartRuleCounts) error {
	if depth > maxSmartRuleDepth {
		return fmt.Errorf("rule nesting depth exceeds %d", maxSmartRuleDepth)
	}
	counts.groups++
	if counts.groups > maxSmartRuleGroups {
		return fmt.Errorf("rule group count exceeds %d", maxSmartRuleGroups)
	}
	if rules.Match == "" {
		rules.Match = "all"
	}
	if rules.Match != "all" && rules.Match != "any" {
		return fmt.Errorf("invalid match mode %q (want all or any)", rules.Match)
	}
	if rules.Conditions == nil {
		rules.Conditions = []SmartPlaylistCondition{}
	}
	counts.conditions += len(rules.Conditions)
	if counts.conditions > maxSmartRuleConditions {
		return fmt.Errorf("rule condition count exceeds %d", maxSmartRuleConditions)
	}
	for i, c := range rules.Conditions {
		if _, _, err := buildSmartConditionSQL("", c, time.Now()); err != nil {
			return fmt.Errorf("condition[%d]: %w", i, err)
		}
	}
	for i := range rules.Groups {
		if err := validateSmartRuleGroup(&rules.Groups[i], depth+1, counts); err != nil {
			return fmt.Errorf("group[%d]: %w", i, err)
		}
	}
	return nil
}

// ValidateSmartPlaylist validates and normalizes rules, sortBy, and maxItems.
func ValidateSmartPlaylist(rules *SmartPlaylistRules, sortBy string, maxItems int) (string, int, error) {
	if err := validateSmartRuleGroup(rules, 0, &smartRuleCounts{}); err != nil {
		return "", 0, err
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

func buildSmartRuleGroupSQL(userID string, group SmartPlaylistRules, now time.Time, depth int) (string, []any, error) {
	if depth > maxSmartRuleDepth {
		return "", nil, fmt.Errorf("rule nesting depth exceeds %d", maxSmartRuleDepth)
	}
	match := group.Match
	if match == "" {
		match = "all"
	}
	if match != "all" && match != "any" {
		return "", nil, fmt.Errorf("invalid match mode %q", match)
	}

	clauses := make([]string, 0, len(group.Conditions)+len(group.Groups))
	var args []any

	for _, c := range group.Conditions {
		clause, cArgs, err := buildSmartConditionSQL(userID, c, now)
		if err != nil {
			return "", nil, err
		}
		clauses = append(clauses, "("+clause+")")
		args = append(args, cArgs...)
	}
	for _, sub := range group.Groups {
		subClause, subArgs, err := buildSmartRuleGroupSQL(userID, sub, now, depth+1)
		if err != nil {
			return "", nil, err
		}
		if subClause != "" {
			clauses = append(clauses, "("+subClause+")")
			args = append(args, subArgs...)
		}
	}
	if len(clauses) == 0 {
		return "", nil, nil
	}
	joiner := " AND "
	if match == "any" {
		joiner = " OR "
	}
	return strings.Join(clauses, joiner), args, nil
}

func buildSmartPlaylistQueryParts(userID string, sp *SmartPlaylistModel, now time.Time) (whereSQL, orderBy string, args []any, err error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	args = []any{userID, userID}
	where := []string{"t.library_id" + userLibAccess}

	groupSQL, groupArgs, gErr := buildSmartRuleGroupSQL(userID, sp.Rules, now, 0)
	if gErr != nil {
		return "", "", nil, fmt.Errorf("smart playlist %s rule error: %w", sp.ID, gErr)
	}
	if groupSQL != "" {
		where = append(where, "("+groupSQL+")")
		args = append(args, groupArgs...)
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
		` LEFT JOIN sonic_embedding se ON se.media_file_id = t.id` +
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

// EvaluatePreview counts all tracks matching sp.Rules and returns up to sampleLimit sample tracks.
func (r *SmartPlaylistRepo) EvaluatePreview(ctx context.Context, userID string, sp *SmartPlaylistModel, sampleLimit int, now time.Time) (int, []*TrackModel, error) {
	whereSQL, orderBy, args, err := buildSmartPlaylistQueryParts(userID, sp, now)
	if err != nil {
		return 0, nil, err
	}
	if sampleLimit <= 0 {
		sampleLimit = 20
	}
	if sampleLimit > 100 {
		sampleLimit = 100
	}
	filterArgs := args[:len(args)-1]

	countQuery := `SELECT COUNT(*) FROM media_file t` +
		` LEFT JOIN track_stats s ON s.media_file_id = t.id AND s.user_id = ?` +
		` LEFT JOIN sonic_embedding se ON se.media_file_id = t.id` +
		` WHERE ` + whereSQL

	var totalCount int
	if err := r.db.QueryRowContext(ctx, countQuery, filterArgs...).Scan(&totalCount); err != nil {
		return 0, nil, fmt.Errorf("evaluate smart playlist preview count: %w", err)
	}

	sampleQuery := queryGetTrackBase +
		` LEFT JOIN sonic_embedding se ON se.media_file_id = t.id` +
		` WHERE ` + whereSQL +
		` ORDER BY ` + orderBy +
		` LIMIT ?`
	sampleArgs := make([]any, 0, len(filterArgs)+1)
	sampleArgs = append(sampleArgs, filterArgs...)
	sampleArgs = append(sampleArgs, sampleLimit)

	rows, err := r.db.QueryContext(ctx, sampleQuery, sampleArgs...)
	if err != nil {
		return 0, nil, fmt.Errorf("evaluate smart playlist preview tracks: %w", err)
	}
	defer func(rows *sql.Rows) { _ = rows.Close() }(rows)

	tr := &TrackRepo{db: r.db}
	var tracks []*TrackModel
	for rows.Next() {
		t, scanErr := tr.scanTrack(rows)
		if scanErr != nil {
			return 0, nil, fmt.Errorf("scan smart playlist preview track: %w", scanErr)
		}
		tracks = append(tracks, t)
	}
	return totalCount, tracks, rows.Err()
}

// Evaluate executes a smart playlist's rules for userID and returns matching tracks.
func (r *SmartPlaylistRepo) Evaluate(ctx context.Context, userID string, sp *SmartPlaylistModel, now time.Time) ([]*TrackModel, error) {
	whereSQL, orderBy, args, err := buildSmartPlaylistQueryParts(userID, sp, now)
	if err != nil {
		return nil, err
	}

	query := queryGetTrackBase +
		" LEFT JOIN sonic_embedding se ON se.media_file_id = t.id" +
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

func buildSmartConditionSQL(userID string, c SmartPlaylistCondition, now time.Time) (string, []any, error) {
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
	case "label":
		return buildStringCondition("t.label", op, val)
	case "explicitStatus":
		return buildStringCondition("t.explicit_status", op, val)
	case "mood":
		return buildStringCondition("COALESCE(se.mood, '')", op, val)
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
	case "sampleRate":
		return buildIntCondition("t.sample_rate", op, val)
	case "bitDepth":
		return buildIntCondition("t.bit_depth", op, val)
	case "libraryId":
		return buildIntCondition("COALESCE(t.library_id, 0)", op, val)
	case "duration":
		return buildFloatCondition("t.duration", op, val)
	case "bpm":
		return buildFloatCondition("COALESCE(NULLIF(se.bpm, 0), t.bpm)", op, val)
	case "energy":
		return buildFloatCondition("se.energy", op, val)
	case "brightness":
		return buildFloatCondition("se.brightness", op, val)
	case "lossless":
		b, err := parseRuleBool(val)
		if err != nil {
			return "", nil, fmt.Errorf("lossless: %w", err)
		}
		if op == "" {
			op = "is"
		}
		if op != "is" && op != "isNot" {
			return "", nil, fmt.Errorf("lossless: unsupported op %q", op)
		}
		wantTrue := b
		if op == "isNot" {
			wantTrue = !wantTrue
		}
		pred := `(LOWER(t.suffix) IN ('flac', 'wav', 'aiff', 'alac', 'ape', 'wv', 'dsf') OR (LOWER(t.suffix) IN ('m4a', 'mp4') AND t.bit_depth > 0))`
		if wantTrue {
			return pred, nil, nil
		}
		return "NOT " + pred, nil, nil
	case "hasLyrics":
		b, err := parseRuleBool(val)
		if err != nil {
			return "", nil, fmt.Errorf("hasLyrics: %w", err)
		}
		if op == "" {
			op = "is"
		}
		if op != "is" && op != "isNot" {
			return "", nil, fmt.Errorf("hasLyrics: unsupported op %q", op)
		}
		wantTrue := b
		if op == "isNot" {
			wantTrue = !wantTrue
		}
		pred := `(t.lyrics IS NOT NULL AND TRIM(CAST(t.lyrics AS TEXT)) NOT IN ('', '[]', 'null'))`
		if wantTrue {
			return pred, nil, nil
		}
		return "NOT " + pred, nil, nil
	case "inPlaylist", "notInPlaylist":
		if val == "" {
			return "", nil, fmt.Errorf("%s: playlist id is required", c.Field)
		}
		if strings.HasPrefix(val, SmartPlaylistIDPrefix) {
			return "", nil, fmt.Errorf("%s: smart playlists cannot be referenced", c.Field)
		}
		if op == "" {
			op = "is"
		}
		if op != "is" && op != "isNot" {
			return "", nil, fmt.Errorf("%s: unsupported op %q", c.Field, op)
		}
		wantIn := c.Field == "inPlaylist"
		if op == "isNot" {
			wantIn = !wantIn
		}
		sub := `EXISTS (SELECT 1 FROM playlist_tracks pt JOIN playlist p ON p.id = pt.playlist_id WHERE pt.media_file_id = t.id AND pt.playlist_id = ? AND (p.public = TRUE OR p.owner_id = ? OR EXISTS (SELECT 1 FROM playlist_allowed_user pau WHERE pau.playlist_id = p.id AND pau.user_id = ?)))`
		if wantIn {
			return sub, []any{val, userID, userID}, nil
		}
		return "NOT " + sub, []any{val, userID, userID}, nil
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
	case "notContains":
		escaped := escapeLike(val)
		return fmt.Sprintf(`LOWER(%s) NOT LIKE LOWER(?) ESCAPE '\'`, col), []any{"%" + escaped + "%"}, nil
	case "startsWith":
		escaped := escapeLike(val)
		return fmt.Sprintf(`LOWER(%s) LIKE LOWER(?) ESCAPE '\'`, col), []any{escaped + "%"}, nil
	case "endsWith":
		escaped := escapeLike(val)
		return fmt.Sprintf(`LOWER(%s) LIKE LOWER(?) ESCAPE '\'`, col), []any{"%" + escaped}, nil
	default:
		return "", nil, fmt.Errorf("unsupported string op %q for %s", op, col)
	}
}

func buildFloatCondition(col, op, val string) (string, []any, error) {
	f, err := strconv.ParseFloat(val, 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		return "", nil, fmt.Errorf("invalid number %q for %s", val, col)
	}
	return buildNumericOpSQL(col, op, f)
}

func buildIntCondition(col, op, val string) (string, []any, error) {
	n, err := strconv.Atoi(val)
	if err != nil {
		return "", nil, fmt.Errorf("invalid integer %q for %s", val, col)
	}
	return buildNumericOpSQL(col, op, n)
}

func buildNumericOpSQL(col, op string, v any) (string, []any, error) {
	switch op {
	case "is":
		return fmt.Sprintf("%s = ?", col), []any{v}, nil
	case "isNot":
		return fmt.Sprintf("%s != ?", col), []any{v}, nil
	case "gt":
		return fmt.Sprintf("%s > ?", col), []any{v}, nil
	case "gte":
		return fmt.Sprintf("%s >= ?", col), []any{v}, nil
	case "lt":
		return fmt.Sprintf("%s < ?", col), []any{v}, nil
	case "lte":
		return fmt.Sprintf("%s <= ?", col), []any{v}, nil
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
