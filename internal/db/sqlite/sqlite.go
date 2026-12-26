package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"os"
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

// DefaultWALTruncateThresholdBytes is the WAL file size (128 MiB) at which
// periodic maintenance escalates from PASSIVE to TRUNCATE checkpointing.
const DefaultWALTruncateThresholdBytes int64 = 128 * 1024 * 1024

// DefaultQuickCheckInterval is how often periodic PRAGMA quick_check(1) runs
// after the initial startup check.
const DefaultQuickCheckInterval = 24 * time.Hour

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

// mainDBPath returns the filesystem path of the "main" SQLite database, or ""
// for in-memory / temporary databases.
func mainDBPath(db *sql.DB) (string, error) {
	rows, err := db.Query("PRAGMA database_list;")
	if err != nil {
		return "", err
	}
	defer func() { _ = rows.Close() }()

	for rows.Next() {
		var (
			seq  int
			name string
			file string
		)
		if err := rows.Scan(&seq, &name, &file); err != nil {
			return "", err
		}
		if name == "main" {
			return strings.TrimSpace(file), nil
		}
	}
	return "", rows.Err()
}

// WALSizeBytes returns the current size in bytes of the SQLite WAL file
// associated with db, or 0 for in-memory databases or when no WAL file exists.
func WALSizeBytes(db *sql.DB) (int64, error) {
	if db == nil {
		return 0, nil
	}
	dbPath, err := mainDBPath(db)
	if err != nil {
		return 0, err
	}
	if dbPath == "" || isMemoryPath(dbPath) {
		return 0, nil
	}
	fi, err := os.Stat(dbPath + "-wal")
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 0, nil
		}
		return 0, err
	}
	return fi.Size(), nil
}

// QuickCheck runs PRAGMA quick_check(1) to verify database structural integrity.
// Returns nil when SQLite reports "ok", or an error describing any detected corruption.
func QuickCheck(ctx context.Context, db *sql.DB) error {
	if db == nil {
		return nil
	}
	var result string
	if err := db.QueryRowContext(ctx, "PRAGMA quick_check(1);").Scan(&result); err != nil {
		return fmt.Errorf("sqlite quick_check: %w", err)
	}
	if !strings.EqualFold(strings.TrimSpace(result), "ok") {
		return fmt.Errorf("sqlite quick_check failed: %s", result)
	}
	return nil
}

// CheckpointTruncate runs PRAGMA wal_checkpoint(TRUNCATE) to fold WAL frames
// back into the main database file and truncate the WAL file to 0 bytes.
func CheckpointTruncate(ctx context.Context, db *sql.DB) error {
	if db == nil {
		return nil
	}
	var busy, logFrames, checkpointed int
	if err := db.QueryRowContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE);").Scan(&busy, &logFrames, &checkpointed); err != nil {
		return fmt.Errorf("sqlite wal_checkpoint(TRUNCATE): %w", err)
	}
	return nil
}

// RunMaintenance performs a WAL checkpoint (escalating to TRUNCATE when the WAL
// file exceeds DefaultWALTruncateThresholdBytes, otherwise PASSIVE) followed by
// PRAGMA optimize.
func RunMaintenance(ctx context.Context, db *sql.DB) error {
	return runMaintenanceWithThreshold(ctx, db, DefaultWALTruncateThresholdBytes)
}

func runMaintenanceWithThreshold(ctx context.Context, db *sql.DB, walTruncateThreshold int64) error {
	if db == nil {
		return nil
	}
	if _, err := db.ExecContext(ctx, "PRAGMA optimize;"); err != nil {
		return fmt.Errorf("sqlite optimize: %w", err)
	}
	walSize, _ := WALSizeBytes(db)
	if walTruncateThreshold > 0 && walSize >= walTruncateThreshold {
		if err := CheckpointTruncate(ctx, db); err != nil {
			return err
		}
	} else {
		if _, err := db.ExecContext(ctx, "PRAGMA wal_checkpoint(PASSIVE);"); err != nil {
			return fmt.Errorf("sqlite wal_checkpoint: %w", err)
		}
	}
	return nil
}

// RunShutdownMaintenance performs PRAGMA optimize followed by a clean TRUNCATE
// WAL checkpoint before closing the database.
func RunShutdownMaintenance(ctx context.Context, db *sql.DB) error {
	if db == nil {
		return nil
	}
	if _, err := db.ExecContext(ctx, "PRAGMA optimize;"); err != nil {
		return fmt.Errorf("sqlite optimize: %w", err)
	}
	if err := CheckpointTruncate(ctx, db); err != nil {
		return err
	}
	return nil
}

// StartMaintenance runs an immediate startup PRAGMA quick_check(1), then launches
// a periodic background ticker that runs RunMaintenance (and daily quick_check)
// until the returned stop function is called. Calling stop waits for the
// background goroutine to exit and runs a final TRUNCATE WAL checkpoint and
// PRAGMA optimize. Safe to call stop multiple times.
func StartMaintenance(db *sql.DB, interval time.Duration, log *slog.Logger) func() {
	if db == nil {
		return func() {}
	}

	// Startup integrity check.
	startupCtx, startupCancel := context.WithTimeout(context.Background(), 30*time.Second)
	if err := QuickCheck(startupCtx, db); err != nil {
		if log != nil {
			log.Error("sqlite startup integrity check failed", "err", err)
		}
	} else if log != nil {
		log.Debug("sqlite startup integrity check passed")
	}
	startupCancel()

	var (
		ctx    context.Context
		cancel context.CancelFunc
		done   chan struct{}
	)
	if interval > 0 {
		ctx, cancel = context.WithCancel(context.Background())
		done = make(chan struct{})
		go func() {
			defer close(done)
			ticker := time.NewTicker(interval)
			defer ticker.Stop()
			lastQuickCheck := time.Now()
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
					mCtx, mCancel := context.WithTimeout(ctx, 30*time.Second)
					err := RunMaintenance(mCtx, db)
					if err != nil && ctx.Err() == nil && log != nil {
						log.Warn("sqlite maintenance failed", "err", err)
					}
					if ctx.Err() == nil && time.Since(lastQuickCheck) >= DefaultQuickCheckInterval {
						if qcErr := QuickCheck(mCtx, db); qcErr != nil && ctx.Err() == nil && log != nil {
							log.Error("sqlite periodic integrity check failed", "err", qcErr)
						}
						lastQuickCheck = time.Now()
					}
					mCancel()
				}
			}
		}()
	}

	var once sync.Once
	return func() {
		once.Do(func() {
			if cancel != nil {
				cancel()
				<-done
			}
			sCtx, sCancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer sCancel()
			if err := RunShutdownMaintenance(sCtx, db); err != nil && !errors.Is(err, sql.ErrConnDone) && log != nil {
				log.Warn("sqlite shutdown maintenance failed", "err", err)
			}
		})
	}
}
