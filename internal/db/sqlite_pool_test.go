package db

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"runtime"
	"sync"
	"testing"

	dbsqlite "github.com/pulsar-dt/onzoku/internal/db/sqlite"
)

func TestSQLiteOpenPoolsAndStoreSplit(t *testing.T) {
	ctx := context.Background()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	path := filepath.Join(t.TempDir(), "pools.db")

	writeDB, readDB, err := dbsqlite.OpenPools(path)
	if err != nil {
		t.Fatalf("OpenPools: %v", err)
	}
	if writeDB == readDB {
		t.Fatal("expected distinct write and read pools for file-backed SQLite")
	}
	if got := writeDB.Stats().MaxOpenConnections; got != 1 {
		t.Fatalf("writeDB MaxOpenConnections = %d, want 1", got)
	}
	wantRead := max(4, runtime.NumCPU())
	if got := readDB.Stats().MaxOpenConnections; got != wantRead {
		t.Fatalf("readDB MaxOpenConnections = %d, want %d", got, wantRead)
	}

	if err := dbsqlite.Apply(writeDB, log); err != nil {
		t.Fatalf("Apply: %v", err)
	}

	// Read pool must enforce read-only mode.
	if _, err := readDB.ExecContext(ctx, `INSERT INTO artist (id, name, sort_name) VALUES ('ro-a1', 'RO', 'RO')`); err == nil {
		t.Fatal("expected write on readDB to fail")
	}

	store, err := NewStoreWithReadPool(writeDB, readDB)
	if err != nil {
		t.Fatalf("NewStoreWithReadPool: %v", err)
	}
	if store.DB() != writeDB || store.ReadDB() != readDB {
		t.Fatal("unexpected Store DB/ReadDB pointers")
	}

	libID, err := store.Scanner.UpsertLibrary(ctx, "Main", "/music")
	if err != nil {
		t.Fatalf("UpsertLibrary: %v", err)
	}
	if err := store.Users.CreateUser(ctx, &UserModel{ID: "u-pool", UserName: "pooluser", Password: "pw"}); err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	if err := store.Users.GrantLibraryAccess(ctx, "u-pool", libID); err != nil {
		t.Fatalf("GrantLibraryAccess: %v", err)
	}

	// ExecTx must prepare/run statements against writeDB without Tx.Stmt mismatch.
	if err := store.ExecTx(ctx, func(tx *Store) error {
		if err := tx.Scanner.UpsertArtist(ctx, "ar-pool", "Pool Artist", "Pool Artist"); err != nil {
			return err
		}
		if err := tx.Scanner.CreateAlbum(ctx, "al-pool", libID, "Pool Album", "Pool Artist"); err != nil {
			return err
		}
		return tx.Interactions.AddScrobble(ctx, "u-pool", "tr-missing-fk-check")
	}); err == nil {
		t.Fatal("expected FK failure on nonexistent track scrobble inside tx")
	}

	if err := store.ExecTx(ctx, func(tx *Store) error {
		if err := tx.Scanner.UpsertArtist(ctx, "ar-pool", "Pool Artist", "Pool Artist"); err != nil {
			return err
		}
		return tx.Scanner.CreateAlbum(ctx, "al-pool", libID, "Pool Album", "Pool Artist")
	}); err != nil {
		t.Fatalf("ExecTx: %v", err)
	}

	// Reads hit the read pool concurrently without contention errors.
	var wg sync.WaitGroup
	errs := make(chan error, 16)
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 10; i++ {
				al, err := store.Albums.GetAlbum(ctx, "u-pool", "al-pool")
				if err != nil {
					errs <- err
					return
				}
				if al == nil {
					errs <- context.Canceled
					return
				}
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent read error: %v", err)
	}

	if err := store.Close(); err != nil {
		t.Fatalf("Store.Close: %v", err)
	}
	if err := writeDB.Ping(); err == nil {
		t.Fatal("expected writeDB to be closed after Store.Close")
	}
	if err := readDB.Ping(); err == nil {
		t.Fatal("expected readDB to be closed after Store.Close")
	}
}

func TestSQLiteOpenPoolsMemorySharesSinglePool(t *testing.T) {
	for _, dsn := range []string{":memory:", "file::memory:?cache=shared"} {
		w, r, err := dbsqlite.OpenPools(dsn)
		if err != nil {
			t.Fatalf("OpenPools(%q): %v", dsn, err)
		}
		if w != r {
			t.Fatalf("OpenPools(%q): expected writeDB == readDB for in-memory database", dsn)
		}
		_ = w.Close()
	}
}
