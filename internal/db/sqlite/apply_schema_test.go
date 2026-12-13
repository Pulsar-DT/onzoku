package sqlite

import (
	"database/sql"
	"log/slog"
	"strings"
	"testing"

	_ "github.com/mattn/go-sqlite3"
)

func TestApplyMigrationsIdempotent(t *testing.T) {
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	db.SetMaxOpenConns(1)

	if err := Apply(db, slog.Default()); err != nil {
		t.Fatalf("first apply: %v", err)
	}
	var n int
	if err := db.QueryRow("SELECT COUNT(*) FROM schema_migrations").Scan(&n); err != nil {
		t.Fatal(err)
	}
	entries, err := migrationFS.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	want := 0
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".sql") {
			want++
		}
	}

	if n != want {
		t.Errorf("migrations recorded = %d, want %d (embedded .sql files)", n, want)
	}

	if err := Apply(db, slog.Default()); err != nil {
		t.Fatalf("second apply: %v", err)
	}
	if err := db.QueryRow("SELECT COUNT(*) FROM schema_migrations").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != want {
		t.Errorf("after re-apply = %d, want %d", n, want)
	}
}
