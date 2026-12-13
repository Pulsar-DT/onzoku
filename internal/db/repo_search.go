package db

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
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
	for rows.Next() {
		var res SearchResultModel
		if err := rows.Scan(&res.ItemID, &res.ItemType); err != nil {
			return nil, err
		}
		results = append(results, res)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("fts5 search rows: %w", err)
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
	for rows.Next() {
		var id string
		var ignoredType string
		if err := rows.Scan(&id, &ignoredType); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("fts5 search by type rows (%s): %w", itemType, err)
	}

	return ids, nil
}
