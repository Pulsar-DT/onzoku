package sqlite

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

func listSnapshots(t *testing.T, dbPath string) []string {
	t.Helper()
	dir := filepath.Dir(dbPath)
	prefix := filepath.Base(dbPath) + preMigrationSnapshotMarker
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("readdir %s: %v", dir, err)
	}
	var out []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasPrefix(e.Name(), prefix) && strings.HasSuffix(e.Name(), preMigrationSnapshotSuffix) {
			out = append(out, filepath.Join(dir, e.Name()))
		}
	}
	sort.Strings(out)
	return out
}

func TestApplySkipsSnapshotForMemoryAndBrandNewDB(t *testing.T) {
	t.Run("memory", func(t *testing.T) {
		db, err := Open(":memory:")
		if err != nil {
			t.Fatalf("Open memory: %v", err)
		}
		defer func() { _ = db.Close() }()

		if err := Apply(db, slog.Default()); err != nil {
			t.Fatalf("Apply memory: %v", err)
		}
		p, err := mainDBPath(db)
		if err != nil {
			t.Fatalf("mainDBPath: %v", err)
		}
		if p != "" {
			t.Fatalf("expected empty mainDBPath for :memory:, got %q", p)
		}
	})

	t.Run("brand_new_file_db", func(t *testing.T) {
		dbPath := filepath.Join(t.TempDir(), "fresh.db")
		db, err := Open(dbPath)
		if err != nil {
			t.Fatalf("Open: %v", err)
		}
		defer func() { _ = db.Close() }()

		if err := Apply(db, slog.Default()); err != nil {
			t.Fatalf("first Apply: %v", err)
		}
		if snaps := listSnapshots(t, dbPath); len(snaps) != 0 {
			t.Fatalf("expected 0 snapshots on brand-new DB, got %v", snaps)
		}

		// Re-applying with no pending migrations must also skip snapshotting.
		if err := Apply(db, slog.Default()); err != nil {
			t.Fatalf("second Apply: %v", err)
		}
		if snaps := listSnapshots(t, dbPath); len(snaps) != 0 {
			t.Fatalf("expected 0 snapshots when no migrations are pending, got %v", snaps)
		}
	})
}

func TestApplyCreatesPreMigrationSnapshotOnExistingDB(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "existing.db")
	db, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = db.Close() }()

	if err := Apply(db, slog.Default()); err != nil {
		t.Fatalf("initial Apply: %v", err)
	}

	// Insert sentinel data so we can verify the VACUUM INTO snapshot captured it.
	if _, err := db.Exec(`INSERT INTO library (name, path) VALUES ('SnapshotLib', '/music/snap')`); err != nil {
		t.Fatalf("insert library: %v", err)
	}

	// Simulate a pending migration by removing the latest migration record
	// (029_scrobbles_track_index.sql uses CREATE INDEX IF NOT EXISTS, so re-running is safe).
	var latest string
	// Pick an idempotent migration (CREATE INDEX IF NOT EXISTS) to re-apply so
	// future non-idempotent ALTER TABLE migrations never break this test.
	latest = "029_scrobbles_track_index.sql"
	if _, err := db.Exec(`DELETE FROM schema_migrations WHERE filename = ?`, latest); err != nil {
		t.Fatalf("delete migration record %s: %v", latest, err)
	}

	if err := Apply(db, slog.Default()); err != nil {
		t.Fatalf("Apply with pending migration: %v", err)
	}

	snaps := listSnapshots(t, dbPath)
	if len(snaps) != 1 {
		t.Fatalf("expected 1 pre-migration snapshot, got %d (%v)", len(snaps), snaps)
	}

	// Verify the snapshot is a consistent, readable SQLite DB containing pre-migration state.
	snapDB, err := sql.Open("sqlite3", snaps[0])
	if err != nil {
		t.Fatalf("open snapshot: %v", err)
	}
	defer func() { _ = snapDB.Close() }()

	if err := QuickCheck(context.Background(), snapDB); err != nil {
		t.Fatalf("snapshot QuickCheck: %v", err)
	}
	var libName string
	if err := snapDB.QueryRow(`SELECT name FROM library WHERE path = '/music/snap'`).Scan(&libName); err != nil {
		t.Fatalf("query sentinel data in snapshot: %v", err)
	}
	if libName != "SnapshotLib" {
		t.Fatalf("snapshot library name = %q, want SnapshotLib", libName)
	}
	// Latest migration should NOT be recorded in the pre-migration snapshot.
	var count int
	if err := snapDB.QueryRow(`SELECT COUNT(*) FROM schema_migrations WHERE filename = ?`, latest).Scan(&count); err != nil {
		t.Fatalf("query schema_migrations in snapshot: %v", err)
	}
	if count != 0 {
		t.Fatalf("expected latest migration %q to be absent from pre-migration snapshot", latest)
	}
}

func TestPreMigrationSnapshotRetentionPruning(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "rotate.db")
	db, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = db.Close() }()

	if err := Apply(db, slog.Default()); err != nil {
		t.Fatalf("Apply: %v", err)
	}

	var created []string
	for i := 0; i < 5; i++ {
		snap, err := CreatePreMigrationSnapshot(db, dbPath, DefaultPreMigrationSnapshotRetention, slog.Default())
		if err != nil {
			t.Fatalf("CreatePreMigrationSnapshot[%d]: %v", i, err)
		}
		if snap == "" {
			t.Fatalf("CreatePreMigrationSnapshot[%d] returned empty path", i)
		}
		created = append(created, snap)
		time.Sleep(2 * time.Millisecond)
	}

	remaining := listSnapshots(t, dbPath)
	if len(remaining) != DefaultPreMigrationSnapshotRetention {
		t.Fatalf("remaining snapshots = %d, want %d (%v)", len(remaining), DefaultPreMigrationSnapshotRetention, remaining)
	}

	// Verify the newest 3 snapshots were retained and the oldest 2 were pruned.
	want := created[len(created)-DefaultPreMigrationSnapshotRetention:]
	for i := range want {
		if remaining[i] != want[i] {
			t.Errorf("remaining[%d] = %s, want %s", i, remaining[i], want[i])
		}
	}
}

func TestQuickCheckHealthyAndCorrupted(t *testing.T) {
	ctx := context.Background()

	t.Run("healthy", func(t *testing.T) {
		dbPath := filepath.Join(t.TempDir(), "healthy.db")
		db, err := Open(dbPath)
		if err != nil {
			t.Fatalf("Open: %v", err)
		}
		defer func() { _ = db.Close() }()

		if err := Apply(db, slog.Default()); err != nil {
			t.Fatalf("Apply: %v", err)
		}
		if err := QuickCheck(ctx, db); err != nil {
			t.Fatalf("QuickCheck on healthy DB: %v", err)
		}
	})

	t.Run("corrupted_logs_error_on_startup", func(t *testing.T) {
		dbPath := filepath.Join(t.TempDir(), "corrupt.db")
		db, err := Open(dbPath)
		if err != nil {
			t.Fatalf("Open: %v", err)
		}
		if err := Apply(db, slog.Default()); err != nil {
			_ = db.Close()
			t.Fatalf("Apply: %v", err)
		}
		// Write enough rows to allocate multiple B-tree pages, then checkpoint and close.
		for i := 0; i < 50; i++ {
			if _, err := db.Exec(`INSERT INTO library (name, path) VALUES (?, ?)`,
				fmt.Sprintf("%s-%d", strings.Repeat("L", 128), i),
				filepath.Join("/music", strings.Repeat("a", 64), fmt.Sprintf("lib-%d", i))); err != nil {
				_ = db.Close()
				t.Fatalf("insert: %v", err)
			}
		}
		if err := CheckpointTruncate(ctx, db); err != nil {
			_ = db.Close()
			t.Fatalf("CheckpointTruncate: %v", err)
		}
		if err := db.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}

		// Corrupt a non-header data page in the SQLite file so it still opens
		// but PRAGMA quick_check(1) detects corruption.
		raw, err := os.ReadFile(dbPath)
		if err != nil {
			t.Fatalf("read db file: %v", err)
		}
		if len(raw) < 8192 {
			t.Fatalf("expected db file >= 8192 bytes, got %d", len(raw))
		}
		for i := 4096; i < 8192; i++ {
			raw[i] ^= 0xFF
		}
		if err := os.WriteFile(dbPath, raw, 0o600); err != nil {
			t.Fatalf("write corrupted db file: %v", err)
		}

		corruptDB, err := sql.Open("sqlite3", dbPath)
		if err != nil {
			t.Fatalf("reopen corrupted db: %v", err)
		}
		defer func() { _ = corruptDB.Close() }()

		if err := QuickCheck(ctx, corruptDB); err == nil {
			t.Fatalf("expected QuickCheck to fail on corrupted DB, got nil")
		}

		var buf bytes.Buffer
		logger := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelWarn}))
		stop := StartMaintenance(corruptDB, 0, logger)
		stop()

		if !strings.Contains(buf.String(), "sqlite startup integrity check failed") {
			t.Fatalf("expected startup integrity check failure to be logged, got: %s", buf.String())
		}
	})
}

func TestWALCheckpointTruncateAndCleanMaintenanceClose(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "wal.db")
	db, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = db.Close() }()

	if err := Apply(db, slog.Default()); err != nil {
		t.Fatalf("Apply: %v", err)
	}

	// Write rows to populate the WAL file.
	for i := 0; i < 30; i++ {
		if _, err := db.Exec(`INSERT INTO library (name, path) VALUES (?, ?)`,
			fmt.Sprintf("WalLib-%d", i),
			filepath.Join("/wal", strings.Repeat("x", 100), fmt.Sprintf("dir-%d", i))); err != nil {
			t.Fatalf("insert: %v", err)
		}
	}

	beforeSize, err := WALSizeBytes(db)
	if err != nil {
		t.Fatalf("WALSizeBytes before: %v", err)
	}
	if beforeSize == 0 {
		t.Fatalf("expected non-zero WAL size after writes")
	}

	// Escalating maintenance with a 1-byte threshold must run TRUNCATE and shrink WAL to 0.
	if err := runMaintenanceWithThreshold(ctx, db, 1); err != nil {
		t.Fatalf("runMaintenanceWithThreshold: %v", err)
	}
	afterSize, err := WALSizeBytes(db)
	if err != nil {
		t.Fatalf("WALSizeBytes after: %v", err)
	}
	if afterSize != 0 {
		t.Fatalf("expected WAL size 0 after TRUNCATE checkpoint, got %d", afterSize)
	}

	// Write again, run background maintenance ticker, then stop cleanly (triggers shutdown TRUNCATE + optimize).
	if _, err := db.Exec(`INSERT INTO library (name, path) VALUES ('WalLib2', '/wal/final')`); err != nil {
		t.Fatalf("insert 2: %v", err)
	}

	stop := StartMaintenance(db, 10*time.Millisecond, slog.Default())
	time.Sleep(35 * time.Millisecond)
	stop()
	// Calling stop a second time must be a safe no-op.
	stop()

	finalSize, err := WALSizeBytes(db)
	if err != nil {
		t.Fatalf("WALSizeBytes final: %v", err)
	}
	if finalSize != 0 {
		t.Fatalf("expected WAL size 0 after maintenance stop, got %d", finalSize)
	}
}
