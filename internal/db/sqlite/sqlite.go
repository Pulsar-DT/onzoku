package sqlite

import (
	"database/sql"
	"fmt"
	"runtime"
	"strings"

	_ "github.com/mattn/go-sqlite3"
)

// BatchDefault is the scanner's per-commit write batch on SQLite.
const BatchDefault = 200

// Open opens the SQLite database at path with WAL journaling on a single write connection.
func Open(path string) (*sql.DB, error) {
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	db, err := sql.Open("sqlite3", path+sep+"_journal_mode=WAL&_foreign_keys=1&_synchronous=NORMAL&_busy_timeout=10000&_txlock=immediate")
	if err != nil {
		return nil, fmt.Errorf("open sqlite %s: %w", path, err)
	}
	// Single connection serializes writers in WAL mode and avoids SQLITE_BUSY under concurrent write load.
	db.SetMaxOpenConns(1)
	if err := applyPragmas(db, path, []string{
		"PRAGMA synchronous = NORMAL;",
		"PRAGMA cache_size = -64000;",
		"PRAGMA temp_store = MEMORY;",
		"PRAGMA mmap_size = 268435456;",
		"PRAGMA busy_timeout = 10000;",
	}); err != nil {
		_ = db.Close()
		return nil, err
	}
	return db, nil
}

// OpenPools opens a single-connection WAL write pool and a concurrent read-only pool
// (?mode=ro) for file-backed SQLite databases. In-memory databases share the single
// connection across both pools because SQLite :memory: instances are per-connection.
func OpenPools(path string) (writeDB, readDB *sql.DB, err error) {
	writeDB, err = Open(path)
	if err != nil {
		return nil, nil, err
	}
	if isMemoryPath(path) {
		return writeDB, writeDB, nil
	}

	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	readDSN := path + sep + "mode=ro&_foreign_keys=1&_busy_timeout=10000&_query_only=1&_cache_size=-64000"
	readDB, err = sql.Open("sqlite3", readDSN)
	if err != nil {
		_ = writeDB.Close()
		return nil, nil, fmt.Errorf("open sqlite read pool %s: %w", path, err)
	}

	maxRead := max(4, runtime.NumCPU())
	readDB.SetMaxOpenConns(maxRead)
	readDB.SetMaxIdleConns(maxRead)

	if err := applyPragmas(readDB, path, []string{
		"PRAGMA query_only = ON;",
		"PRAGMA cache_size = -64000;",
		"PRAGMA temp_store = MEMORY;",
		"PRAGMA mmap_size = 268435456;",
		"PRAGMA busy_timeout = 10000;",
	}); err != nil {
		_ = readDB.Close()
		_ = writeDB.Close()
		return nil, nil, err
	}
	return writeDB, readDB, nil
}

func applyPragmas(db *sql.DB, path string, pragmas []string) error {
	for _, p := range pragmas {
		if _, err := db.Exec(p); err != nil {
			return fmt.Errorf("sqlite pragma %q on %s: %w", p, path, err)
		}
	}
	return nil
}

func isMemoryPath(path string) bool {
	lower := strings.ToLower(strings.TrimSpace(path))
	return lower == "" ||
		lower == ":memory:" ||
		strings.HasPrefix(lower, "file::memory:") ||
		strings.Contains(lower, "mode=memory")
}
