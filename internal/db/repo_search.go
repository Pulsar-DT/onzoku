package db

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	maxFallbackOffset = 10000
	maxPreallocCap    = 1024
)

const (
	querySearch = `
		SELECT item_id, item_type 
		FROM search_index 
		WHERE text_content MATCH ? 
		ORDER BY rank 
		LIMIT ? OFFSET ?`

	querySearchByType = `
		SELECT item_id, item_type 
		FROM search_index 
		WHERE text_content MATCH ? AND item_type = ?
		ORDER BY rank 
		LIMIT ? OFFSET ?`
)

type SearchRepo struct {
	db DBExecutor

	stmtSearch       *sql.Stmt
	stmtSearchByType *sql.Stmt
	hasTrigram       bool
}

func NewSearchRepo(db DBExecutor) (*SearchRepo, error) {
	r := &SearchRepo{db: db}
	var err error

	stmts := []struct {
		ptr **sql.Stmt
		sql string
	}{
		{&r.stmtSearch, querySearch},
		{&r.stmtSearchByType, querySearchByType},
	}

	for _, s := range stmts {
		if *s.ptr, err = db.PrepareContext(context.Background(), s.sql); err != nil {
			return nil, fmt.Errorf("prepare search statement (%s): %w", s.sql, err)
		}
	}

	// Probe whether the SQLite FTS5 trigram virtual table is available.
	// On Postgres (which uses pg_trgm GIN indexes on search_index directly)
	// or pre-030 SQLite DBs, this safely leaves hasTrigram=false.
	if probe, pErr := db.PrepareContext(context.Background(), `SELECT item_id, item_type FROM search_trigram WHERE text_content MATCH ? LIMIT ? OFFSET ?`); pErr == nil {
		_ = probe.Close()
		r.hasTrigram = true
	}

	return r, nil
}

func (r *SearchRepo) Copy(db DBExecutor) *SearchRepo {
	return &SearchRepo{
		db:               db,
		stmtSearch:       r.stmtSearch,
		stmtSearchByType: r.stmtSearchByType,
		hasTrigram:       r.hasTrigram,
	}
}

// formatFTSQuery sanitizes user input into a safe SQLite FTS5 prefix query.
// Each whitespace-delimited token has double quotes, wildcards, and NUL bytes
// stripped and is wrapped as `"token"*` so special characters (e.g. `/`, `-`,
// `:`, `"`) and FTS5 operators never trigger syntax errors.
func formatFTSQuery(query string) string {
	fields := strings.Fields(query)
	if len(fields) == 0 {
		return ""
	}
	tokens := make([]string, 0, len(fields))
	for _, f := range fields {
		cleaned := strings.Map(func(r rune) rune {
			if r == '"' || r == '*' || r == 0 {
				return -1
			}
			return r
		}, f)
		if cleaned == "" {
			continue
		}
		tokens = append(tokens, `"`+cleaned+`"*`)
	}
	return strings.Join(tokens, " ")
}

func escapeLikePattern(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return r.Replace(s)
}

func cleanSearchTokens(query string) []string {
	fields := strings.Fields(query)
	if len(fields) == 0 {
		return nil
	}
	tokens := make([]string, 0, len(fields))
	for _, f := range fields {
		cleaned := strings.Map(func(r rune) rune {
			if r == '"' || r == '*' || r == 0 {
				return -1
			}
			return r
		}, f)
		if cleaned != "" {
			tokens = append(tokens, cleaned)
		}
	}
	return tokens
}

// tokenCaseVariants returns distinct case variants (original, lower, title-cased)
// so SQLite's ASCII-only LIKE still matches non-ASCII scripts (Cyrillic, Greek,
// accented Latin) regardless of capitalization.
func tokenCaseVariants(tok string) []string {
	seen := make(map[string]struct{}, 3)
	out := make([]string, 0, 3)
	add := func(v string) {
		if v == "" {
			return
		}
		if _, ok := seen[v]; !ok {
			seen[v] = struct{}{}
			out = append(out, v)
		}
	}
	add(tok)
	low := strings.ToLower(tok)
	add(low)
	if r, size := utf8.DecodeRuneInString(low); r != utf8.RuneError && size > 0 {
		titled := string(unicode.ToTitle(r)) + low[size:]
		add(titled)
	}
	return out
}

func searchAccessFilter(itemType, userID string, libraryID int) (string, []any) {
	return searchAccessFilterForTable("search_index", itemType, userID, libraryID)
}

func searchAccessFilterForTable(table, itemType, userID string, libraryID int) (string, []any) {
	if userID == "" {
		return "", nil
	}
	col := table + ".item_id"
	switch itemType {
	case "track":
		if libraryID > 0 {
			return `EXISTS (SELECT 1 FROM media_file mf JOIN user_library_access ula ON ula.library_id = mf.library_id WHERE mf.id = ` + col + ` AND ula.user_id = ? AND mf.library_id = ?)`, []any{userID, libraryID}
		}
		return `EXISTS (SELECT 1 FROM media_file mf WHERE mf.id = ` + col + ` AND mf.library_id` + userLibAccess + `)`, []any{userID}
	case "album":
		if libraryID > 0 {
			return `EXISTS (SELECT 1 FROM album al JOIN user_library_access ula ON ula.library_id = al.library_id WHERE al.id = ` + col + ` AND ula.user_id = ? AND al.library_id = ?)`, []any{userID, libraryID}
		}
		return `EXISTS (SELECT 1 FROM album al WHERE al.id = ` + col + ` AND al.library_id` + userLibAccess + `)`, []any{userID}
	case "artist":
		if libraryID > 0 {
			return `(EXISTS (SELECT 1 FROM user_library_access ula WHERE ula.user_id = ? AND ula.library_id = ?) AND (EXISTS (SELECT 1 FROM library_artist la WHERE la.artist_id = ` + col + ` AND la.library_id = ?) OR EXISTS (SELECT 1 FROM album al WHERE al.album_artist_id = ` + col + ` AND al.library_id = ?) OR EXISTS (SELECT 1 FROM media_file_artists mfa JOIN media_file mf ON mf.id = mfa.media_file_id WHERE mfa.artist_id = ` + col + ` AND mf.library_id = ?)))`,
				[]any{userID, libraryID, libraryID, libraryID, libraryID}
		}
		return `(EXISTS (SELECT 1 FROM library_artist la WHERE la.artist_id = ` + col + ` AND la.library_id` + userLibAccess + `) OR EXISTS (SELECT 1 FROM album al WHERE al.album_artist_id = ` + col + ` AND al.library_id` + userLibAccess + `) OR EXISTS (SELECT 1 FROM media_file_artists mfa JOIN media_file mf ON mf.id = mfa.media_file_id WHERE mfa.artist_id = ` + col + ` AND mf.library_id` + userLibAccess + `))`,
			[]any{userID, userID, userID}
	default:
		return "", nil
	}
}

func splitTrigramTokens(tokens []string) (trigram, short []string) {
	for _, tok := range tokens {
		if utf8.RuneCountInString(tok) >= 3 {
			trigram = append(trigram, tok)
		} else if tok != "" {
			short = append(short, tok)
		}
	}
	return trigram, short
}

func formatTrigramFTSQuery(tokens []string) string {
	if len(tokens) == 0 {
		return ""
	}
	parts := make([]string, 0, len(tokens))
	for _, tok := range tokens {
		parts = append(parts, `"`+tok+`"`)
	}
	return strings.Join(parts, " ")
}

// buildTrigramSearchQuery builds a parameterized FTS5 trigram query over
// search_trigram for tokens with >= 3 runes, applying LIKE filters for any
// remaining 1-2 rune tokens in the same query.
func buildTrigramSearchQuery(trigramTokens, shortTokens []string, itemType, accessSQL string, accessArgs []any, limit, offset int) (string, []any) {
	var b strings.Builder
	args := make([]any, 0, 1+len(shortTokens)*3+len(accessArgs)+3)
	b.WriteString("SELECT item_id, item_type FROM search_trigram WHERE text_content MATCH ?")
	args = append(args, formatTrigramFTSQuery(trigramTokens))
	if itemType != "" {
		b.WriteString(" AND item_type = ?")
		args = append(args, itemType)
	}
	if accessSQL != "" {
		b.WriteString(" AND (")
		b.WriteString(accessSQL)
		b.WriteByte(')')
		args = append(args, accessArgs...)
	}
	for _, tok := range shortTokens {
		b.WriteString(" AND ")
		variants := tokenCaseVariants(tok)
		if len(variants) == 1 {
			b.WriteString(`LOWER(text_content) LIKE LOWER(?) ESCAPE '\'`)
			args = append(args, "%"+escapeLikePattern(variants[0])+"%")
		} else {
			b.WriteByte('(')
			for i, v := range variants {
				if i > 0 {
					b.WriteString(" OR ")
				}
				b.WriteString(`LOWER(text_content) LIKE LOWER(?) ESCAPE '\'`)
				args = append(args, "%"+escapeLikePattern(v)+"%")
			}
			b.WriteByte(')')
		}
	}
	b.WriteString(" ORDER BY rank LIMIT ? OFFSET ?")
	args = append(args, limit, offset)
	return b.String(), args
}

// querySubstring runs the tier-2 substring search using the FTS5 trigram index
// when available and at least one token has >= 3 runes, otherwise falling back
// to parameterized LIKE on search_index (which Postgres accelerates via pg_trgm).
func (r *SearchRepo) querySubstring(ctx context.Context, tokens []string, itemType, userID string, libraryID int, accessSQL string, accessArgs []any, limit, offset int) (*sql.Rows, error) {
	if r.hasTrigram {
		if tri, short := splitTrigramTokens(tokens); len(tri) > 0 {
			triAccessSQL, triAccessArgs := searchAccessFilterForTable("search_trigram", itemType, userID, libraryID)
			q, args := buildTrigramSearchQuery(tri, short, itemType, triAccessSQL, triAccessArgs, limit, offset)
			return r.db.QueryContext(ctx, q, args...)
		}
	}
	subSQL, subArgs := buildSubstringSearchQuery(tokens, itemType, accessSQL, accessArgs, limit, offset)
	return r.db.QueryContext(ctx, subSQL, subArgs...)
}

// buildSubstringSearchQuery builds a parameterized LIKE fallback query over
// search_index so CJK (Japanese/Chinese/Korean) substrings and non-English
// scripts match cleanly in SQLite without requiring whitespace word boundaries.
func buildSubstringSearchQuery(tokens []string, itemType, accessSQL string, accessArgs []any, limit, offset int) (string, []any) {
	var b strings.Builder
	args := make([]any, 0, len(tokens)*2+len(accessArgs)+3)
	b.WriteString("SELECT item_id, item_type FROM search_index WHERE ")
	first := true
	if itemType != "" {
		b.WriteString("item_type = ?")
		args = append(args, itemType)
		first = false
	}
	if accessSQL != "" {
		if !first {
			b.WriteString(" AND ")
		}
		b.WriteByte('(')
		b.WriteString(accessSQL)
		b.WriteByte(')')
		args = append(args, accessArgs...)
		first = false
	}
	for _, tok := range tokens {
		if !first {
			b.WriteString(" AND ")
		}
		first = false
		variants := tokenCaseVariants(tok)
		if len(variants) == 1 {
			b.WriteString(`LOWER(text_content) LIKE LOWER(?) ESCAPE '\'`)
			args = append(args, "%"+escapeLikePattern(variants[0])+"%")
		} else {
			b.WriteByte('(')
			for i, v := range variants {
				if i > 0 {
					b.WriteString(" OR ")
				}
				b.WriteString(`LOWER(text_content) LIKE LOWER(?) ESCAPE '\'`)
				args = append(args, "%"+escapeLikePattern(v)+"%")
			}
			b.WriteByte(')')
		}
	}
	b.WriteString(" LIMIT ? OFFSET ?")
	args = append(args, limit, offset)
	return b.String(), args
}

// Search executes a full-text search across all indexed music entities.
func (r *SearchRepo) Search(ctx context.Context, query string, limit, offset int) ([]SearchResultModel, error) {
	if limit <= 0 {
		return nil, nil
	}
	if offset < 0 {
		offset = 0
	}
	formattedQuery := formatFTSQuery(query)
	if formattedQuery == "" {
		return nil, nil
	}

	stmt := ResolveStmt(r.db, r.stmtSearch)

	rows, err := stmt.QueryContext(ctx, formattedQuery, limit, offset)
	if err != nil {
		return nil, fmt.Errorf("fts5 search: %w", err)
	}

	var results []SearchResultModel
	seen := make(map[string]struct{}, min(limit, maxPreallocCap))
	for rows.Next() {
		var res SearchResultModel
		if err := rows.Scan(&res.ItemID, &res.ItemType); err != nil {
			_ = rows.Close()
			return nil, err
		}
		results = append(results, res)
		seen[res.ItemType+":"+res.ItemID] = struct{}{}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, fmt.Errorf("fts5 search rows: %w", err)
	}
	_ = rows.Close()

	if len(results) >= limit {
		return results, nil
	}

	// Fall back to substring LIKE matching and then Unicode fuzzy matching when
	// FTS5 yields fewer than `limit` hits (essential for CJK, cross-script, and typos).
	// When offset > 0, build the full deduplicated list up to offset+limit across
	// all tiers before slicing so earlier FTS5 hits are never duplicated on later pages.
	tokens := cleanSearchTokens(query)
	if len(tokens) == 0 {
		return results, nil
	}

	if offset > maxFallbackOffset || offset > math.MaxInt-limit {
		return results, nil
	}
	target := offset + limit
	initCap := min(target, maxPreallocCap)
	var all []SearchResultModel
	if offset > 0 {
		all = make([]SearchResultModel, 0, initCap)
		seen = make(map[string]struct{}, initCap)
		ftsRows, ftsErr := stmt.QueryContext(ctx, formattedQuery, target, 0)
		if ftsErr != nil {
			return nil, fmt.Errorf("fts5 search prefix: %w", ftsErr)
		}
		for ftsRows.Next() {
			var res SearchResultModel
			if err := ftsRows.Scan(&res.ItemID, &res.ItemType); err != nil {
				_ = ftsRows.Close()
				return nil, err
			}
			key := res.ItemType + ":" + res.ItemID
			if _, exists := seen[key]; exists {
				continue
			}
			seen[key] = struct{}{}
			all = append(all, res)
		}
		if err := ftsRows.Err(); err != nil {
			_ = ftsRows.Close()
			return nil, fmt.Errorf("fts5 search prefix rows: %w", err)
		}
		_ = ftsRows.Close()
	} else {
		all = results
	}

	if len(all) < target {
		fetchLimit := target + len(all)
		subRows, subErr := r.querySubstring(ctx, tokens, "", "", 0, "", nil, fetchLimit, 0)
		if subErr == nil {
			for subRows.Next() && len(all) < target {
				var res SearchResultModel
				if err := subRows.Scan(&res.ItemID, &res.ItemType); err != nil {
					_ = subRows.Close()
					return nil, err
				}
				key := res.ItemType + ":" + res.ItemID
				if _, exists := seen[key]; exists {
					continue
				}
				seen[key] = struct{}{}
				all = append(all, res)
			}
			_ = subRows.Close()
		}
	}

	if len(all) < target {
		if fuzzyHits, fErr := r.fuzzySearch(ctx, tokens, "", "", nil, seen, target-len(all), 0); fErr == nil {
			for _, h := range fuzzyHits {
				key := h.ItemType + ":" + h.ItemID
				if _, exists := seen[key]; exists {
					continue
				}
				seen[key] = struct{}{}
				all = append(all, h)
			}
		}
	}

	if offset >= len(all) {
		return nil, nil
	}
	end := offset + limit
	if end > len(all) {
		end = len(all)
	}
	return all[offset:end], nil
}

// SearchByType allows the caller to restrict results to a specific category (artist/album/track).
func (r *SearchRepo) SearchByType(ctx context.Context, query string, itemType string, limit, offset int) ([]string, error) {
	return r.searchByType(ctx, query, itemType, "", 0, limit, offset)
}

// SearchByTypeForUser restricts results to a specific category and filters by
// user library access (and optional libraryID) in SQL prior to LIMIT/OFFSET pagination.
func (r *SearchRepo) SearchByTypeForUser(ctx context.Context, query string, itemType string, userID string, libraryID int, limit, offset int) ([]string, error) {
	return r.searchByType(ctx, query, itemType, userID, libraryID, limit, offset)
}

func (r *SearchRepo) queryFTSByType(ctx context.Context, formattedQuery, itemType, accessSQL string, accessArgs []any, limit, offset int) (*sql.Rows, error) {
	if accessSQL == "" {
		stmt := ResolveStmt(r.db, r.stmtSearchByType)
		return stmt.QueryContext(ctx, formattedQuery, itemType, limit, offset)
	}
	q := `SELECT item_id, item_type FROM search_index WHERE text_content MATCH ? AND item_type = ? AND (` + accessSQL + `) ORDER BY rank LIMIT ? OFFSET ?`
	args := make([]any, 0, len(accessArgs)+4)
	args = append(args, formattedQuery, itemType)
	args = append(args, accessArgs...)
	args = append(args, limit, offset)
	return r.db.QueryContext(ctx, q, args...)
}

func (r *SearchRepo) searchByType(ctx context.Context, query string, itemType string, userID string, libraryID int, limit, offset int) ([]string, error) {
	if limit <= 0 {
		return nil, nil
	}
	if offset < 0 {
		offset = 0
	}
	formattedQuery := formatFTSQuery(query)
	if formattedQuery == "" {
		return nil, nil
	}

	validType := false
	for _, t := range []string{"artist", "album", "track"} {
		if itemType == t {
			validType = true
			break
		}
	}
	if !validType {
		return nil, fmt.Errorf("invalid search type: %s", itemType)
	}

	accessSQL, accessArgs := searchAccessFilter(itemType, userID, libraryID)
	rows, err := r.queryFTSByType(ctx, formattedQuery, itemType, accessSQL, accessArgs, limit, offset)
	if err != nil {
		return nil, fmt.Errorf("fts5 search by type (%s): %w", itemType, err)
	}

	var ids []string
	seen := make(map[string]struct{}, min(limit, maxPreallocCap))
	for rows.Next() {
		var id string
		var ignoredType string
		if err := rows.Scan(&id, &ignoredType); err != nil {
			_ = rows.Close()
			return nil, err
		}
		ids = append(ids, id)
		seen[id] = struct{}{}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, fmt.Errorf("fts5 search by type rows (%s): %w", itemType, err)
	}
	_ = rows.Close()

	if len(ids) >= limit {
		return ids, nil
	}

	tokens := cleanSearchTokens(query)
	if len(tokens) == 0 {
		return ids, nil
	}

	if offset > maxFallbackOffset || offset > math.MaxInt-limit {
		return ids, nil
	}
	target := offset + limit
	initCap := min(target, maxPreallocCap)
	var all []string
	if offset > 0 {
		all = make([]string, 0, initCap)
		seen = make(map[string]struct{}, initCap)
		ftsRows, ftsErr := r.queryFTSByType(ctx, formattedQuery, itemType, accessSQL, accessArgs, target, 0)
		if ftsErr != nil {
			return nil, fmt.Errorf("fts5 search by type prefix (%s): %w", itemType, ftsErr)
		}
		for ftsRows.Next() {
			var id string
			var ignoredType string
			if err := ftsRows.Scan(&id, &ignoredType); err != nil {
				_ = ftsRows.Close()
				return nil, err
			}
			if _, exists := seen[id]; exists {
				continue
			}
			seen[id] = struct{}{}
			all = append(all, id)
		}
		if err := ftsRows.Err(); err != nil {
			_ = ftsRows.Close()
			return nil, fmt.Errorf("fts5 search by type prefix rows (%s): %w", itemType, err)
		}
		_ = ftsRows.Close()
	} else {
		all = ids
	}

	if len(all) < target {
		fetchLimit := target + len(all)
		subRows, subErr := r.querySubstring(ctx, tokens, itemType, userID, libraryID, accessSQL, accessArgs, fetchLimit, 0)
		if subErr == nil {
			for subRows.Next() && len(all) < target {
				var id string
				var ignoredType string
				if err := subRows.Scan(&id, &ignoredType); err != nil {
					_ = subRows.Close()
					return nil, err
				}
				if _, exists := seen[id]; exists {
					continue
				}
				seen[id] = struct{}{}
				all = append(all, id)
			}
			_ = subRows.Close()
		}
	}

	if len(all) < target {
		if fuzzyHits, fErr := r.fuzzySearch(ctx, tokens, itemType, accessSQL, accessArgs, seen, target-len(all), 0); fErr == nil {
			for _, h := range fuzzyHits {
				if _, exists := seen[h.ItemID]; exists {
					continue
				}
				seen[h.ItemID] = struct{}{}
				all = append(all, h.ItemID)
			}
		}
	}

	if offset >= len(all) {
		return nil, nil
	}
	end := offset + limit
	if end > len(all) {
		end = len(all)
	}
	return all[offset:end], nil
}
