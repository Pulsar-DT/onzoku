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
		WHERE search_index MATCH ?
		ORDER BY rank
		LIMIT ?
	`
)

type SearchRepo struct {
	db DBExecutor

	// Search statements
	stmtSearch *sql.Stmt
}

func NewSearchRepo(db DBExecutor) (*SearchRepo, error) {
	r := &SearchRepo{db: db}
	var err error

	// Search
	if r.stmtSearch, err = db.PrepareContext(context.Background(), querySearch); err != nil {
		return nil, fmt.Errorf("prepare search: %w", err)
	}

	return r, nil
}

func (r *SearchRepo) Copy(db DBExecutor) *SearchRepo {
	return &SearchRepo{
		db:         db,
		stmtSearch: r.stmtSearch,
	}
}

type SearchResult struct {
	ItemID   string `json:"itemId"`
	ItemType string `json:"itemType"`
}

func (r *SearchRepo) Search(ctx context.Context, query string, limit int) ([]SearchResult, error) {
	stmt := ResolveStmt(r.db, r.stmtSearch)
	rows, err := stmt.QueryContext(ctx, query, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var results []SearchResult
	for rows.Next() {
		var s SearchResult
		if err := rows.Scan(&s.ItemID, &s.ItemType); err != nil {
			return nil, err
		}
		results = append(results, s)
	}
	return results, nil
}
