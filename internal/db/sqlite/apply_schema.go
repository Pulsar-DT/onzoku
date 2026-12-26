package sqlite

import (
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

//go:embed *.sql
var migrationFS embed.FS

// DefaultPreMigrationSnapshotRetention is the number of pre-migration safety
// snapshots retained alongside the SQLite database file.
const DefaultPreMigrationSnapshotRetention = 3

const (
	preMigrationSnapshotMarker = ".pre-migration-"
	preMigrationSnapshotSuffix = ".bak"
)

// Apply runs the numbered schema migrations (idempotent, tracked in schema_migrations).
// When pending migrations exist on an existing, non-empty, file-backed database,
// Apply creates a consistent VACUUM INTO safety snapshot beforehand and rotates
// older snapshots to retain only the most recent DefaultPreMigrationSnapshotRetention.
func Apply(db *sql.DB, log *slog.Logger) error {
	if log == nil {
		log = slog.Default()
	}

	if _, err := db.Exec("PRAGMA foreign_keys = ON"); err != nil {
		return fmt.Errorf("failed to enable foreign keys: %w", err)
	}

	query := `CREATE TABLE IF NOT EXISTS schema_migrations (
	    filename TEXT PRIMARY KEY,
	    applied_at DATETIME DEFAULT CURRENT_TIMESTAMP
 	);`
	if _, err := db.Exec(query); err != nil {
		return fmt.Errorf("failed to create schema migrations table: %w", err)
	}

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

	pending, err := pendingMigrations(db, migrationFiles)
	if err != nil {
		return err
	}
	if len(pending) == 0 {
		return nil
	}

	if err := maybeCreatePreMigrationSnapshot(db, len(pending), log); err != nil {
		return err
	}

	for _, migrationFile := range pending {
		if err := applyMigration(db, migrationFile, log); err != nil {
			return err
		}
	}

	return nil
}

func pendingMigrations(db *sql.DB, migrationFiles []string) ([]string, error) {
	rows, err := db.Query("SELECT filename FROM schema_migrations")
	if err != nil {
		return nil, fmt.Errorf("failed to query applied migrations: %w", err)
	}
	defer func() { _ = rows.Close() }()

	applied := make(map[string]struct{}, len(migrationFiles))
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, fmt.Errorf("failed to scan applied migration: %w", err)
		}
		applied[name] = struct{}{}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("failed to iterate applied migrations: %w", err)
	}

	var pending []string
	for _, f := range migrationFiles {
		if _, ok := applied[f]; !ok {
			pending = append(pending, f)
		}
	}
	return pending, nil
}

func maybeCreatePreMigrationSnapshot(db *sql.DB, pendingCount int, log *slog.Logger) error {
	dbPath, err := mainDBPath(db)
	if err != nil {
		return fmt.Errorf("failed to determine sqlite database path: %w", err)
	}
	if dbPath == "" || isMemoryPath(dbPath) {
		return nil
	}

	nonEmpty, err := hasExistingSchema(db)
	if err != nil {
		return fmt.Errorf("failed to inspect existing schema before snapshot: %w", err)
	}
	if !nonEmpty {
		return nil
	}

	snapshotPath, err := CreatePreMigrationSnapshot(db, dbPath, DefaultPreMigrationSnapshotRetention, log)
	if err != nil {
		return err
	}
	if snapshotPath != "" {
		log.Info("created pre-migration safety snapshot",
			"path", snapshotPath,
			"pending_migrations", pendingCount,
		)
	}
	return nil
}

// hasExistingSchema reports whether the database already contains applied
// migrations or user tables (i.e. is not a brand-new empty database).
func hasExistingSchema(db *sql.DB) (bool, error) {
	var appliedCount int
	if err := db.QueryRow("SELECT COUNT(*) FROM schema_migrations").Scan(&appliedCount); err != nil {
		return false, err
	}
	if appliedCount > 0 {
		return true, nil
	}
	var otherTables int
	if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%' AND name != 'schema_migrations'`).Scan(&otherTables); err != nil {
		return false, err
	}
	return otherTables > 0, nil
}

// CreatePreMigrationSnapshot writes a consistent SQLite snapshot of db via
// VACUUM INTO '<dbPath>.pre-migration-<timestamp>.bak' and prunes older
// snapshots beyond retention (when retention > 0).
func CreatePreMigrationSnapshot(db *sql.DB, dbPath string, retention int, log *slog.Logger) (string, error) {
	if db == nil || dbPath == "" || isMemoryPath(dbPath) {
		return "", nil
	}
	if _, err := os.Stat(dbPath); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", nil
		}
		return "", fmt.Errorf("stat sqlite database %s: %w", dbPath, err)
	}

	snapshotPath := nextPreMigrationSnapshotPath(dbPath, time.Now().UTC())
	if _, err := db.Exec("VACUUM INTO ?", snapshotPath); err != nil {
		return "", fmt.Errorf("pre-migration VACUUM INTO %s: %w", snapshotPath, err)
	}

	if retention > 0 {
		if err := PrunePreMigrationSnapshots(dbPath, retention); err != nil && log != nil {
			log.Warn("failed to prune old pre-migration snapshots", "db", dbPath, "err", err)
		}
	}
	return snapshotPath, nil
}

func nextPreMigrationSnapshotPath(dbPath string, now time.Time) string {
	ts := now.UTC().Format("20060102T150405.000000000Z")
	base := fmt.Sprintf("%s%s%s", dbPath, preMigrationSnapshotMarker, ts)
	candidate := base + preMigrationSnapshotSuffix
	for i := 1; ; i++ {
		if _, err := os.Stat(candidate); errors.Is(err, os.ErrNotExist) {
			return candidate
		}
		candidate = fmt.Sprintf("%s-%d%s", base, i, preMigrationSnapshotSuffix)
	}
}

// PrunePreMigrationSnapshots deletes the oldest pre-migration snapshots for dbPath
// so that at most keep snapshots remain on disk.
func PrunePreMigrationSnapshots(dbPath string, keep int) error {
	if keep <= 0 || dbPath == "" || isMemoryPath(dbPath) {
		return nil
	}
	dir := filepath.Dir(dbPath)
	prefix := filepath.Base(dbPath) + preMigrationSnapshotMarker

	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("read snapshot dir %s: %w", dir, err)
	}

	var matches []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if strings.HasPrefix(name, prefix) && strings.HasSuffix(name, preMigrationSnapshotSuffix) {
			matches = append(matches, name)
		}
	}
	if len(matches) <= keep {
		return nil
	}

	sort.Strings(matches)
	toDelete := matches[:len(matches)-keep]
	var firstErr error
	for _, name := range toDelete {
		if err := os.Remove(filepath.Join(dir, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			if firstErr == nil {
				firstErr = err
			}
		}
	}
	return firstErr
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

	content, err := migrationFS.ReadFile(filename)
	if err != nil {
		return fmt.Errorf("failed to read migration content for %s: %w", filename, err)
	}

	tx, err := db.Begin()
	if err != nil {
		return fmt.Errorf("failed to start transaction: %w", err)
	}

	defer func() { _ = tx.Rollback() }()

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
