package db

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// Scannable allows us to use the same scan logic for *sql.Row and *sql.Rows
type Scannable interface {
	Scan(dest ...interface{}) error
}

// ErrNoRows reports that a mutation matched no row (handlers map it to Subsonic error 70, data not found).
var ErrNoRows = errors.New("no rows affected")

// DBExecutor captures the common methods of *sql.DB and *sql.Tx
type DBExecutor interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	PrepareContext(ctx context.Context, query string) (*sql.Stmt, error)
}

// txBeginner is implemented by *sql.DB and *rwExecutor so multi-statement
// repository methods can open transactions on the write pool even when a
// read/write split executor is active.
type txBeginner interface {
	BeginTx(ctx context.Context, opts *sql.TxOptions) (*sql.Tx, error)
}

// withTx runs fn inside a transaction when exec supports BeginTx and is not
// already a *sql.Tx; otherwise it runs fn directly on exec.
func withTx(ctx context.Context, exec DBExecutor, fn func(DBExecutor) error) error {
	if _, isTx := exec.(*sql.Tx); isTx {
		return fn(exec)
	}
	b, ok := exec.(txBeginner)
	if !ok {
		return fn(exec)
	}
	tx, err := b.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback()
		}
	}()
	if err := fn(tx); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	committed = true
	return nil
}

var flexTimeFormats = []string{
	"2006-01-02 15:04:05.999999999-07:00",
	"2006-01-02T15:04:05.999999999-07:00",
	time.RFC3339Nano,
	time.RFC3339,
	"2006-01-02 15:04:05.999999999",
	"2006-01-02T15:04:05.999999999",
	"2006-01-02 15:04:05",
	"2006-01-02T15:04:05",
	"2006-01-02 15:04",
	"2006-01-02T15:04",
	"2006-01-02",
}

// FlexTime converts a raw scanned timestamp column into sql.NullTime.
func FlexTime(v any) sql.NullTime {
	switch t := v.(type) {
	case nil:
		return sql.NullTime{}
	case time.Time:
		if t.IsZero() {
			return sql.NullTime{}
		}
		return sql.NullTime{Time: t, Valid: true}
	case string:
		for _, layout := range flexTimeFormats {
			if parsed, err := time.Parse(layout, t); err == nil {
				return sql.NullTime{Time: parsed, Valid: true}
			}
		}
		return sql.NullTime{}
	case []byte:
		return FlexTime(string(t))
	}
	return sql.NullTime{}
}

// ResolveStmt ensures a prepared statement is valid for the current executor.
func ResolveStmt(ex DBExecutor, stmt *sql.Stmt) *sql.Stmt {
	if tx, ok := ex.(*sql.Tx); ok {
		return tx.Stmt(stmt)
	}
	return stmt
}

// NullTimePtr creates a pointer to sql.NullTime
func NullTimePtr(t time.Time) sql.NullTime {
	return sql.NullTime{Time: t, Valid: true}
}

// idBatchSize caps SQLite/Postgres IN (...) clause size per batch query.
const idBatchSize = 500

// dedupeStrings returns unique non-empty strings preserving first-seen order.
func dedupeStrings(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		if s == "" {
			continue
		}
		if _, ok := seen[s]; ok {
			continue
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	return out
}
