package schema

import (
	"database/sql"
	"log/slog"
	"testing"

	_ "github.com/mattn/go-sqlite3"
)

func TestApplyMigrationsIdempotent(t *testing.T) {
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	db.SetMaxOpenConns(1) // :memory: is per-connection

	if err := Apply(db, slog.Default()); err != nil {
		t.Fatalf("first apply: %v", err)
	}
	var n int
	if err := db.QueryRow("SELECT COUNT(*) FROM schema_migrations").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 10 {
		t.Errorf("migrations recorded = %d, want 10", n)
	}

	// Second apply is a no-op.
	if err := Apply(db, slog.Default()); err != nil {
		t.Fatalf("second apply: %v", err)
	}
	if err := db.QueryRow("SELECT COUNT(*) FROM schema_migrations").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 10 {
		t.Errorf("after re-apply = %d, want 10", n)
	}
}
