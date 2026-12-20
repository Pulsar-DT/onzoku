package db_test

import (
	"context"
	"database/sql"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"github.com/pulsar-dt/onzoku/internal/db"
	"github.com/pulsar-dt/onzoku/internal/db/sqlite"
)

func TestNewStoreWithReadPoolSharesLibAccessGen(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "pool.db")

	writeDB, readDB, err := sqlite.OpenPools(dbPath)
	if err != nil {
		t.Fatalf("OpenPools: %v", err)
	}
	if err := sqlite.Apply(writeDB, slog.Default()); err != nil {
		t.Fatalf("Apply migrations: %v", err)
	}
	store, err := db.NewStoreWithReadPool(writeDB, readDB)
	if err != nil {
		t.Fatalf("NewStoreWithReadPool: %v", err)
	}
	defer func() { _ = store.Close() }()

	if err := store.Users.CreateUser(ctx, &db.UserModel{
		ID:       "u-gen",
		UserName: "genuser",
		Name:     "Gen User",
		Password: "pw",
	}); err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	libID, err := store.Scanner.UpsertLibrary(ctx, "LibA", filepath.Join(t.TempDir(), "libA"))
	if err != nil {
		t.Fatalf("UpsertLibrary: %v", err)
	}

	before := store.Users.LibAccessGen()
	if err := store.ExecTx(ctx, func(ts *db.Store) error {
		return ts.Users.SetUserLibraryAccess(ctx, "u-gen", []int{libID})
	}); err != nil {
		t.Fatalf("ExecTx SetUserLibraryAccess: %v", err)
	}
	after := store.Users.LibAccessGen()
	if after <= before {
		t.Fatalf("expected ExecTx SetUserLibraryAccess to bump store.Users.LibAccessGen() (before=%d, after=%d)", before, after)
	}
}

func TestSQLiteMaintenanceRunsAndStopsCleanly(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "maint.db")

	writeDB, readDB, err := sqlite.OpenPools(dbPath)
	if err != nil {
		t.Fatalf("OpenPools: %v", err)
	}
	if err := sqlite.Apply(writeDB, slog.Default()); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	store, err := db.NewStoreWithReadPool(writeDB, readDB)
	if err != nil {
		t.Fatalf("NewStoreWithReadPool: %v", err)
	}

	if err := sqlite.RunMaintenance(ctx, writeDB); err != nil {
		t.Fatalf("RunMaintenance: %v", err)
	}

	stop := sqlite.StartMaintenance(writeDB, 15*time.Millisecond, nil)
	store.SetMaintenanceStop(stop)
	time.Sleep(45 * time.Millisecond)

	if err := store.Close(); err != nil {
		t.Fatalf("Store.Close: %v", err)
	}
	// Calling stop again after Close must be a safe no-op.
	stop()
}

func TestCountPendingOutbox(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "outbox.db")
	conn, err := sqlite.Open(dbPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if err := sqlite.Apply(conn, slog.Default()); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	store, err := db.NewStore(conn)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	defer func() { _ = store.Close() }()

	if err := store.Users.CreateUser(ctx, &db.UserModel{
		ID:       "u-ob",
		UserName: "obuser",
		Name:     "OB User",
		Password: "pw",
	}); err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	libID, err := store.Scanner.UpsertLibrary(ctx, "LibOB", filepath.Join(t.TempDir(), "libOB"))
	if err != nil {
		t.Fatalf("UpsertLibrary: %v", err)
	}
	if err := store.Tracks.CreateTrack(ctx, &db.TrackModel{
		ID:        "tr-ob-1",
		LibraryID: sql.NullInt64{Int64: int64(libID), Valid: true},
		Path:      "/tmp/ob1.mp3",
		Title:     "Song 1",
		Artist:    "Artist 1",
		Suffix:    "mp3",
		Lyrics:    []byte("[]"),
	}); err != nil {
		t.Fatalf("CreateTrack: %v", err)
	}

	if err := store.Integrations.EnqueueOutbox(ctx, []db.OutboxRow{
		{UserID: "u-ob", TrackID: "tr-ob-1", Service: db.OutboxServiceListenBrainz, Kind: db.OutboxKindScrobble, EventTime: time.Now()},
		{UserID: "u-ob", TrackID: "tr-ob-1", Service: db.OutboxServiceListenBrainz, Kind: db.OutboxKindLove, EventTime: time.Now()},
	}); err != nil {
		t.Fatalf("EnqueueOutbox: %v", err)
	}

	// Mark one row as exhausted (>= OutboxMaxAttempts).
	if _, err := conn.ExecContext(ctx,
		`UPDATE scrobble_outbox SET attempts = ? WHERE id = (SELECT MIN(id) FROM scrobble_outbox)`,
		db.OutboxMaxAttempts,
	); err != nil {
		t.Fatalf("exhaust outbox row: %v", err)
	}

	pending, err := store.Integrations.CountPendingOutbox(ctx)
	if err != nil {
		t.Fatalf("CountPendingOutbox: %v", err)
	}
	if pending != 1 {
		t.Fatalf("CountPendingOutbox = %d, want 1", pending)
	}
}
