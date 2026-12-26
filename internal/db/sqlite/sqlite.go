package sqlite

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"runtime"
	"strings"
	"sync"
	"time"

	sqlite3 "github.com/mattn/go-sqlite3"
)

// BatchDefault is the scanner's per-commit write batch on SQLite.
const BatchDefault = 200

// DefaultMaintenanceInterval is how often background WAL checkpoint + PRAGMA optimize runs.
const DefaultMaintenanceInterval = 30 * time.Minute

const onzokuDriverName = "sqlite3_onzoku"

var registerDriverOnce sync.Once

// ensureDriver registers a custom sqlite3 driver with a ConnectHook so that
// per-connection PRAGMAs (temp_store, mmap_size, cache_size, busy_timeout) are
// applied to every connection opened in any pool, not just the first connection.
func ensureDriver() {
	registerDriverOnce.Do(func() {
		sql.Register(onzokuDriverName, &sqlite3.SQLiteDriver{
			ConnectHook: func(conn *sqlite3.SQLiteConn) error {
				for _, p := range []string{
					"PRAGMA cache_size = -64000;",
					"PRAGMA temp_store = MEMORY;",
					"PRAGMA mmap_size = 268435456;",
					"PRAGMA busy_timeout = 10000;",
				} {
					if _, err := conn.Exec(p, nil); err != nil {
						return fmt.Errorf("sqlite connect hook pragma %q: %w", p, err)
					}
				}
				return nil
			},
		})
	})
}

// Open opens the SQLite database at path with WAL journaling on a single write connection.
func Open(path string) (*sql.DB, error) {
	ensureDriver()
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	db, err := sql.Open(onzokuDriverName, path+sep+"_journal_mode=WAL&_foreign_keys=1&_synchronous=NORMAL&_busy_timeout=10000&_txlock=immediate")
	if err != nil {
		return nil, fmt.Errorf("open sqlite %s: %w", path, err)
	}
	// Single connection serializes writers in WAL mode and avoids SQLITE_BUSY under concurrent write load.
	db.SetMaxOpenConns(1)
	if err := applyPragmas(db, path, []string{
		"PRAGMA synchronous = NORMAL;",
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
	readDB, err = sql.Open(onzokuDriverName, readDSN)
	if err != nil {
		_ = writeDB.Close()
		return nil, nil, fmt.Errorf("open sqlite read pool %s: %w", path, err)
	}

	maxRead := max(4, runtime.NumCPU())
	readDB.SetMaxOpenConns(maxRead)
	readDB.SetMaxIdleConns(maxRead)

	if err := applyPragmas(readDB, path, []string{
		"PRAGMA query_only = ON;",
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

// RunMaintenance performs a non-blocking passive WAL checkpoint and query planner optimization.
func RunMaintenance(ctx context.Context, db *sql.DB) error {
	if db == nil {
		return nil
	}
	if _, err := db.ExecContext(ctx, "PRAGMA wal_checkpoint(PASSIVE);"); err != nil {
		return fmt.Errorf("sqlite wal_checkpoint: %w", err)
	}
	if _, err := db.ExecContext(ctx, "PRAGMA optimize;"); err != nil {
		return fmt.Errorf("sqlite optimize: %w", err)
	}
	return nil
}

// StartMaintenance launches a periodic background ticker that runs RunMaintenance on db
// until the returned stop function is called. Safe to call stop multiple times.
func StartMaintenance(db *sql.DB, interval time.Duration, log *slog.Logger) func() {
	if db == nil || interval <= 0 {
		return func() {}
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				mCtx, mCancel := context.WithTimeout(ctx, 30*time.Second)
				err := RunMaintenance(mCtx, db)
				mCancel()
				if err != nil && ctx.Err() == nil && log != nil {
					log.Warn("sqlite maintenance failed", "err", err)
				}
			}
		}
	}()
	var once sync.Once
	return func() {
		once.Do(func() {
			cancel()
			<-done
		})
	}
}
