package main

import (
	"bytes"
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"

	_ "github.com/mattn/go-sqlite3"

	"github.com/pulsar-dt/onzoku/internal/backup"
)

func TestRunRestoreCLI(t *testing.T) {
	srcDir := t.TempDir()
	srcDBPath := filepath.Join(srcDir, "onzoku.db")
	db, err := sql.Open("sqlite3", srcDBPath)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if _, err := db.Exec(`CREATE TABLE schema_migrations (filename TEXT PRIMARY KEY); INSERT INTO schema_migrations VALUES ('029_test.sql'); CREATE TABLE items (name TEXT); INSERT INTO items VALUES ('hello');`); err != nil {
		t.Fatalf("seed db: %v", err)
	}
	defer func() { _ = db.Close() }()

	masterKey := "0123456789abcdef0123456789abcdef"
	bundlePath := filepath.Join(t.TempDir(), "test-bundle.tar.gz")
	if _, err := backup.CreateBundleFile(context.Background(), db, bundlePath, backup.CreateOptions{
		MasterKey: []byte(masterKey),
	}); err != nil {
		t.Fatalf("CreateBundleFile: %v", err)
	}

	targetDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(targetDir, "master.key"), []byte(masterKey+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// 1. --verify-only with positional arg first (matches documented CLI syntax).
	var out, errOut bytes.Buffer
	code := runRestoreCLI([]string{bundlePath, "--data-dir", targetDir, "--verify-only"}, &out, &errOut)
	if code != 0 {
		t.Fatalf("verify-only exit=%d, stderr=%s", code, errOut.String())
	}
	if !strings.Contains(out.String(), "Verified backup bundle") || !strings.Contains(out.String(), "master_key=match") {
		t.Fatalf("unexpected verify-only stdout: %q", out.String())
	}
	if _, err := os.Stat(filepath.Join(targetDir, "onzoku.db")); !os.IsNotExist(err) {
		t.Fatalf("verify-only should not write onzoku.db")
	}

	// 2. Full restore.
	out.Reset()
	errOut.Reset()
	code = runRestoreCLI([]string{bundlePath, "--data-dir", targetDir}, &out, &errOut)
	if code != 0 {
		t.Fatalf("restore exit=%d, stderr=%s", code, errOut.String())
	}
	if !strings.Contains(out.String(), "Restored ") {
		t.Fatalf("unexpected restore stdout: %q", out.String())
	}

	restoredDB, err := sql.Open("sqlite3", filepath.Join(targetDir, "onzoku.db")+"?mode=ro")
	if err != nil {
		t.Fatalf("open restored db: %v", err)
	}
	defer func() { _ = restoredDB.Close() }()
	var name string
	if err := restoredDB.QueryRow(`SELECT name FROM items`).Scan(&name); err != nil || name != "hello" {
		t.Fatalf("restored row = (%q, %v), want ('hello', nil)", name, err)
	}

	// 3. Mismatched master key refused by default with warning.
	wrongDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(wrongDir, "master.key"), []byte("fedcba9876543210fedcba9876543210\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errOut.Reset()
	code = runRestoreCLI([]string{bundlePath, "--data-dir", wrongDir}, &out, &errOut)
	if code == 0 {
		t.Fatalf("expected non-zero exit on master key mismatch")
	}
	if !strings.Contains(errOut.String(), "WARNING:") {
		t.Fatalf("expected WARNING on stderr, got: %q", errOut.String())
	}
}
