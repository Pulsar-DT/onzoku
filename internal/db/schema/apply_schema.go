package schema

import (
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
)

//go:embed *.sql
var migrationFS embed.FS

func Apply(db *sql.DB, log *slog.Logger) error {
	// Ensure foreign keys are enabled
	if _, err := db.Exec("PRAGMA foreign_keys = ON"); err != nil {
		return fmt.Errorf("failed to enable foreign keys: %w", err)
	}

	// Create table to keep track of schema migrations
	query := `CREATE TABLE IF NOT EXISTS schema_migrations (
	    filename TEXT PRIMARY KEY,
	    applied_at DATETIME DEFAULT CURRENT_TIMESTAMP
 	);`
	if _, err := db.Exec(query); err != nil {
		return fmt.Errorf("failed to create schema migrations table: %w", err)
	}

	// Work through migrations
	entries, err := migrationFS.ReadDir(".")
	if err != nil {
		return fmt.Errorf("failed to read schema dir: %w", err)
	}

	var migrationFiles []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".sql") {
			migrationFiles = append(migrationFiles, e.Name())
		}
	}
	sort.Strings(migrationFiles)

	for _, migrationFile := range migrationFiles {
		if err := applyMigration(db, migrationFile, log); err != nil {
			return err
		}
	}

	return nil
}

func applyMigration(db *sql.DB, filename string, log *slog.Logger) error {
	var exists int
	err := db.QueryRow("SELECT 1 FROM schema_migrations WHERE filename = ?", filename).Scan(&exists)
	if err == nil {
		return nil
	} else if !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("failed to check migration status for %s: %w", filename, err)
	}

	log.Info("applying migration", "file", filename)

	// Read migration
	content, err := migrationFS.ReadFile(filename)
	if err != nil {
		return fmt.Errorf("failed to read migration content for %s: %w", filename, err)
	}

	tx, err := db.Begin()
	if err != nil {
		return fmt.Errorf("failed to start transaction: %w", err)
	}

	defer func() { _ = tx.Rollback() }()

	// Apply migration
	if _, err = tx.Exec(string(content)); err != nil {
		return fmt.Errorf("failed to apply migration content in %s: %w", filename, err)
	}

	if _, err := tx.Exec("INSERT INTO schema_migrations (filename) VALUES (?)", filename); err != nil {
		return fmt.Errorf("failed to record migration %s: %w", filename, err)
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("failed to commit transaction: %w", err)
	}

	return nil
}
