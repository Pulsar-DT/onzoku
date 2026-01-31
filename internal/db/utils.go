package db

import (
	"context"
	"database/sql"
	"time"
)

// Scannable allows us to use the same scan logic for *sql.Row and *sql.Rows
type Scannable interface {
	Scan(dest ...interface{}) error
}

// DBExecutor captures the common methods of *sql.DB and *sql.Tx
type DBExecutor interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	PrepareContext(ctx context.Context, query string) (*sql.Stmt, error)
}

// ResolveStmt ensures a prepared statement is valid for the current executor.
// If the executor is a Transaction, it re-binds the global statement to the Tx.
// If the executor is the DB (no tx), it returns the global statement as is.
func ResolveStmt(ex DBExecutor, stmt *sql.Stmt) *sql.Stmt {
	if tx, ok := ex.(*sql.Tx); ok {
		// tx.Stmt returns a statement specific to this transaction.
		// It closes automatically when the transaction commits/rollbacks.
		return tx.Stmt(stmt)
	}
	return stmt
}

// NullTimePtr creates a pointer to sql.NullTime
func NullTimePtr(t time.Time) sql.NullTime {
	return sql.NullTime{Time: t, Valid: true}
}
