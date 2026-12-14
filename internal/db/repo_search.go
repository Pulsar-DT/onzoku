package db

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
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

	return r, nil
}

func (r *SearchRepo) Copy(db DBExecutor) *SearchRepo {
	return &SearchRepo{
		db:               db,
		stmtSearch:       r.stmtSearch,
		stmtSearchByType: r.stmtSearchByType,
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

// buildSubstringSearchQuery builds a parameterized LIKE fallback query over
// search_index so CJK (Japanese/Chinese/Korean) substrings and non-English
// scripts match cleanly in SQLite without requiring whitespace word boundaries.
func buildSubstringSearchQuery(tokens []string, itemType string, limit, offset int) (string, []any) {
	var b strings.Builder
	args := make([]any, 0, len(tokens)*2+3)
	b.WriteString("SELECT item_id, item_type FROM search_index WHERE ")
	first := true
	if itemType != "" {
		b.WriteString("item_type = ?")
		args = append(args, itemType)
		first = false
	}
	for _, tok := range tokens {
		if !first {
			b.WriteString(" AND ")
		}
		first = false
		variants := tokenCaseVariants(tok)
		if len(variants) == 1 {
			b.WriteString(`text_content LIKE ? ESCAPE '\'`)
			args = append(args, "%"+escapeLikePattern(variants[0])+"%")
		} else {
			b.WriteByte('(')
			for i, v := range variants {
				if i > 0 {
					b.WriteString(" OR ")
				}
				b.WriteString(`text_content LIKE ? ESCAPE '\'`)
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
	formattedQuery := formatFTSQuery(query)
	if formattedQuery == "" {
		return nil, nil
	}

	stmt := ResolveStmt(r.db, r.stmtSearch)

	rows, err := stmt.QueryContext(ctx, formattedQuery, limit, offset)
	if err != nil {
		return nil, fmt.Errorf("fts5 search: %w", err)
	}
	defer func(rows *sql.Rows) {
		_ = rows.Close()
	}(rows)

	var results []SearchResultModel
	seen := make(map[string]struct{}, limit)
	for rows.Next() {
		var res SearchResultModel
		if err := rows.Scan(&res.ItemID, &res.ItemType); err != nil {
			return nil, err
		}
		results = append(results, res)
		seen[res.ItemType+":"+res.ItemID] = struct{}{}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("fts5 search rows: %w", err)
	}

	// Fall back to substring LIKE matching and then Unicode fuzzy matching when
	// FTS5 yields fewer than `limit` hits (essential for CJK, cross-script, and typos).
	if len(results) < limit {
		tokens := cleanSearchTokens(query)
		if len(tokens) > 0 {
			fetchLimit := limit + offset + len(results)
			subSQL, subArgs := buildSubstringSearchQuery(tokens, "", fetchLimit, 0)
			subRows, subErr := r.db.QueryContext(ctx, subSQL, subArgs...)
			skipped := 0
			if subErr == nil {
				defer func(sr *sql.Rows) { _ = sr.Close() }(subRows)
				for subRows.Next() && len(results) < limit {
					var res SearchResultModel
					if err := subRows.Scan(&res.ItemID, &res.ItemType); err != nil {
						return nil, err
					}
					key := res.ItemType + ":" + res.ItemID
					if _, exists := seen[key]; exists {
						continue
					}
					if len(results) == 0 && skipped < offset {
						skipped++
						continue
					}
					seen[key] = struct{}{}
					results = append(results, res)
				}
			}
			if len(results) < limit {
				remOffset := 0
				if len(results) == 0 && offset > skipped {
					remOffset = offset - skipped
				}
				if fuzzyHits, fErr := r.fuzzySearch(ctx, tokens, "", seen, limit-len(results), remOffset); fErr == nil {
					for _, h := range fuzzyHits {
						seen[h.ItemType+":"+h.ItemID] = struct{}{}
						results = append(results, h)
					}
				}
			}
		}
	}

	return results, nil
}

// SearchByType allows the caller to restrict results to a specific category (artist/album/track).
func (r *SearchRepo) SearchByType(ctx context.Context, query string, itemType string, limit, offset int) ([]string, error) {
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

	stmt := ResolveStmt(r.db, r.stmtSearchByType)

	rows, err := stmt.QueryContext(ctx, formattedQuery, itemType, limit, offset)
	if err != nil {
		return nil, fmt.Errorf("fts5 search by type (%s): %w", itemType, err)
	}
	defer func(rows *sql.Rows) {
		_ = rows.Close()
	}(rows)

	var ids []string
	seen := make(map[string]struct{}, limit)
	for rows.Next() {
		var id string
		var ignoredType string
		if err := rows.Scan(&id, &ignoredType); err != nil {
			return nil, err
		}
		ids = append(ids, id)
		seen[id] = struct{}{}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("fts5 search by type rows (%s): %w", itemType, err)
	}

	if len(ids) < limit {
		tokens := cleanSearchTokens(query)
		if len(tokens) > 0 {
			fetchLimit := limit + offset + len(ids)
			subSQL, subArgs := buildSubstringSearchQuery(tokens, itemType, fetchLimit, 0)
			subRows, subErr := r.db.QueryContext(ctx, subSQL, subArgs...)
			skipped := 0
			if subErr == nil {
				defer func(sr *sql.Rows) { _ = sr.Close() }(subRows)
				for subRows.Next() && len(ids) < limit {
					var id string
					var ignoredType string
					if err := subRows.Scan(&id, &ignoredType); err != nil {
						return nil, err
					}
					if _, exists := seen[id]; exists {
						continue
					}
					if len(ids) == 0 && skipped < offset {
						skipped++
						continue
					}
					seen[id] = struct{}{}
					ids = append(ids, id)
				}
			}
			if len(ids) < limit {
				remOffset := 0
				if len(ids) == 0 && offset > skipped {
					remOffset = offset - skipped
				}
				if fuzzyHits, fErr := r.fuzzySearch(ctx, tokens, itemType, seen, limit-len(ids), remOffset); fErr == nil {
					for _, h := range fuzzyHits {
						seen[h.ItemID] = struct{}{}
						ids = append(ids, h.ItemID)
					}
				}
			}
		}
	}

	return ids, nil
}
