package db

import (
	"context"
	"database/sql"
	"fmt"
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

// Search executes a full-text search across all indexed music entities.
func (r *SearchRepo) Search(ctx context.Context, query string, limit, offset int) ([]SearchResultModel, error) {
	if query == "" {
		return nil, nil
	}

	stmt := ResolveStmt(r.db, r.stmtSearch)

	// SQLite FTS5 MATCH requires a specific format for prefix searching.
	formattedQuery := fmt.Sprintf("%s*", query)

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

	return results, nil
}

// SearchByType allows the caller to restrict results to a specific category (artist/album/track).
func (r *SearchRepo) SearchByType(ctx context.Context, query string, itemType string, limit, offset int) ([]string, error) {
	if query == "" {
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
	formattedQuery := fmt.Sprintf("%s*", query)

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

	return ids, nil
}
