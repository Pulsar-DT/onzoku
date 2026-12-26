package backup

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "github.com/mattn/go-sqlite3"
)

func createTestSQLiteDB(t *testing.T, dbPath string, rows map[string]string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatalf("open sqlite db: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	stmts := []string{
		`PRAGMA journal_mode = WAL;`,
		`CREATE TABLE schema_migrations (filename TEXT PRIMARY KEY, applied_at DATETIME DEFAULT CURRENT_TIMESTAMP);`,
		`INSERT INTO schema_migrations (filename) VALUES ('000_core.sql'), ('029_scrobbles_track_index.sql');`,
		`CREATE TABLE kv (k TEXT PRIMARY KEY, v TEXT NOT NULL);`,
	}
	for _, s := range stmts {
		if _, err := db.Exec(s); err != nil {
			t.Fatalf("exec %q: %v", s, err)
		}
	}
	for k, v := range rows {
		if _, err := db.Exec(`INSERT INTO kv (k, v) VALUES (?, ?)`, k, v); err != nil {
			t.Fatalf("insert kv (%q,%q): %v", k, v, err)
		}
	}
	return db
}

func readTarEntries(t *testing.T, bundlePath string) map[string][]byte {
	t.Helper()
	f, err := os.Open(bundlePath)
	if err != nil {
		t.Fatalf("open bundle: %v", err)
	}
	defer func() { _ = f.Close() }()

	gzr, err := gzip.NewReader(f)
	if err != nil {
		t.Fatalf("gzip reader: %v", err)
	}
	defer func() { _ = gzr.Close() }()

	tr := tar.NewReader(gzr)
	out := make(map[string][]byte)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("tar next: %v", err)
		}
		data, err := io.ReadAll(tr)
		if err != nil {
			t.Fatalf("read %s: %v", hdr.Name, err)
		}
		out[hdr.Name] = data
	}
	return out
}

func writeCustomBundle(t *testing.T, path string, entries []struct {
	hdr  tar.Header
	body []byte
}) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatalf("create custom bundle: %v", err)
	}
	gzw := gzip.NewWriter(f)
	tw := tar.NewWriter(gzw)
	for _, e := range entries {
		hdr := e.hdr
		if hdr.Typeflag == 0 {
			hdr.Typeflag = tar.TypeReg
		}
		if hdr.Typeflag == tar.TypeReg && hdr.Size == 0 && len(e.body) > 0 {
			hdr.Size = int64(len(e.body))
		}
		if hdr.Mode == 0 {
			hdr.Mode = 0o600
		}
		if err := tw.WriteHeader(&hdr); err != nil {
			t.Fatalf("write tar header %q: %v", hdr.Name, err)
		}
		if len(e.body) > 0 {
			if _, err := tw.Write(e.body); err != nil {
				t.Fatalf("write tar body %q: %v", hdr.Name, err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("close tar: %v", err)
	}
	if err := gzw.Close(); err != nil {
		t.Fatalf("close gzip: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("close file: %v", err)
	}
}

func TestMasterKeyFingerprintProperties(t *testing.T) {
	if fp := MasterKeyFingerprint(nil); fp != "" {
		t.Fatalf("empty key fingerprint = %q, want empty", fp)
	}

	keyA := []byte("0123456789abcdef0123456789abcdef")
	keyB := []byte("fedcba9876543210fedcba9876543210")

	fpA1 := MasterKeyFingerprint(keyA)
	fpA2 := MasterKeyFingerprint(keyA)
	fpB := MasterKeyFingerprint(keyB)

	if fpA1 == "" || fpA1 != fpA2 {
		t.Fatalf("fingerprint not deterministic: %q vs %q", fpA1, fpA2)
	}
	if !strings.HasPrefix(fpA1, masterKeyFingerprintPrefix) {
		t.Fatalf("fingerprint %q missing prefix %q", fpA1, masterKeyFingerprintPrefix)
	}
	if strings.Contains(fpA1, string(keyA)) {
		t.Fatalf("fingerprint leaked raw key material: %q", fpA1)
	}
	if !FingerprintsMatch(fpA1, fpA2) {
		t.Fatalf("FingerprintsMatch returned false for identical fingerprints")
	}
	if FingerprintsMatch(fpA1, fpB) {
		t.Fatalf("FingerprintsMatch returned true for different keys")
	}
	if FingerprintsMatch("", "") {
		t.Fatalf("FingerprintsMatch returned true for empty fingerprints")
	}
}

func TestCreateVerifyAndRestoreRoundTrip(t *testing.T) {
	ctx := context.Background()
	srcDir := t.TempDir()
	srcDBPath := filepath.Join(srcDir, "onzoku.db")
	db := createTestSQLiteDB(t, srcDBPath, map[string]string{
		"artist": "Boards of Canada",
		"album":  "Music Has the Right to Children",
	})

	masterKey := []byte("super-secret-32-byte-master-key!")
	fixedNow := time.Date(2026, 12, 26, 3, 45, 0, 0, time.UTC)
	bundlePath := filepath.Join(t.TempDir(), "onzoku-backup.tar.gz")

	createRes, err := CreateBundleFile(ctx, db, bundlePath, CreateOptions{
		MasterKey: masterKey,
		Now:       func() time.Time { return fixedNow },
	})
	if err != nil {
		t.Fatalf("CreateBundleFile: %v", err)
	}
	if createRes.Size <= 0 {
		t.Fatalf("bundle size = %d, want > 0", createRes.Size)
	}
	if createRes.Manifest.FormatVersion != FormatVersion {
		t.Fatalf("FormatVersion = %d, want %d", createRes.Manifest.FormatVersion, FormatVersion)
	}
	if createRes.Manifest.SchemaVersion != "029_scrobbles_track_index.sql" {
		t.Fatalf("SchemaVersion = %q, want 029_scrobbles_track_index.sql", createRes.Manifest.SchemaVersion)
	}
	if !createRes.Manifest.CreatedAt.Equal(fixedNow) {
		t.Fatalf("CreatedAt = %v, want %v", createRes.Manifest.CreatedAt, fixedNow)
	}
	if createRes.Manifest.MasterKeyFingerprint != MasterKeyFingerprint(masterKey) {
		t.Fatalf("MasterKeyFingerprint mismatch: got %q", createRes.Manifest.MasterKeyFingerprint)
	}

	// Ensure raw master key bytes do NOT appear anywhere in the archive entries.
	entries := readTarEntries(t, bundlePath)
	if _, ok := entries[EncryptedMasterKeyFileName]; ok {
		t.Fatalf("unexpected %s in archive when passphrase not requested", EncryptedMasterKeyFileName)
	}
	for name, content := range entries {
		if bytes.Contains(content, masterKey) {
			t.Fatalf("raw master key leaked inside archive entry %q", name)
		}
	}

	// Verify bundle with matching master key.
	verifyRes, err := VerifyBundle(ctx, bundlePath, VerifyOptions{MasterKey: masterKey})
	if err != nil {
		t.Fatalf("VerifyBundle: %v", err)
	}
	if verifyRes.MasterKeyStatus != MasterKeyMatch {
		t.Fatalf("MasterKeyStatus = %q, want %q", verifyRes.MasterKeyStatus, MasterKeyMatch)
	}
	if !verifyRes.SQLiteIntegrityOK {
		t.Fatalf("SQLiteIntegrityOK = false, want true")
	}
	if len(verifyRes.Warnings) != 0 {
		t.Fatalf("unexpected warnings: %v", verifyRes.Warnings)
	}

	// Verify-only restore must not create target DB.
	targetDir := t.TempDir()
	dryRes, err := RestoreBundle(ctx, bundlePath, RestoreOptions{
		DataDir:    targetDir,
		MasterKey:  masterKey,
		VerifyOnly: true,
	})
	if err != nil {
		t.Fatalf("RestoreBundle(VerifyOnly): %v", err)
	}
	if dryRes.Restored {
		t.Fatalf("VerifyOnly returned Restored=true")
	}
	if _, err := os.Stat(filepath.Join(targetDir, "onzoku.db")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("VerifyOnly unexpectedly created onzoku.db (err=%v)", err)
	}

	// Seed an existing DB + stale WAL/SHM files in targetDir to verify backup + atomic swap + cleanup.
	existingDBPath := filepath.Join(targetDir, "onzoku.db")
	existingDB := createTestSQLiteDB(t, existingDBPath, map[string]string{
		"artist": "Old Artist",
	})
	_ = existingDB.Close()
	if err := os.WriteFile(existingDBPath+"-wal", []byte("stale-wal"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(existingDBPath+"-shm", []byte("stale-shm"), 0o600); err != nil {
		t.Fatal(err)
	}

	restoreRes, err := RestoreBundle(ctx, bundlePath, RestoreOptions{
		DataDir:   targetDir,
		MasterKey: masterKey,
		Now:       func() time.Time { return fixedNow },
	})
	if err != nil {
		t.Fatalf("RestoreBundle: %v", err)
	}
	if !restoreRes.Restored {
		t.Fatalf("Restored = false, want true")
	}
	if restoreRes.ExistingBackupPath == "" {
		t.Fatalf("ExistingBackupPath is empty; expected pre-restore backup of existing DB")
	}
	if _, err := os.Stat(restoreRes.ExistingBackupPath); err != nil {
		t.Fatalf("pre-restore backup file missing at %s: %v", restoreRes.ExistingBackupPath, err)
	}

	// Stale WAL/SHM sidecars must be gone.
	for _, suffix := range []string{"-wal", "-shm"} {
		if _, err := os.Stat(existingDBPath + suffix); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("stale sidecar %s still exists after restore", existingDBPath+suffix)
		}
	}

	// Restored DB must contain the snapshot rows, not the old rows.
	restoredDB, err := sql.Open("sqlite3", existingDBPath+"?mode=ro")
	if err != nil {
		t.Fatalf("open restored db: %v", err)
	}
	defer func() { _ = restoredDB.Close() }()

	var artist string
	if err := restoredDB.QueryRow(`SELECT v FROM kv WHERE k = 'artist'`).Scan(&artist); err != nil {
		t.Fatalf("query restored db: %v", err)
	}
	if artist != "Boards of Canada" {
		t.Fatalf("restored artist = %q, want %q", artist, "Boards of Canada")
	}
}

func TestTamperDetection(t *testing.T) {
	ctx := context.Background()
	db := createTestSQLiteDB(t, filepath.Join(t.TempDir(), "src.db"), map[string]string{"k": "v"})
	masterKey := []byte("0123456789abcdef0123456789abcdef")

	origPath := filepath.Join(t.TempDir(), "orig.tar.gz")
	if _, err := CreateBundleFile(ctx, db, origPath, CreateOptions{MasterKey: masterKey}); err != nil {
		t.Fatalf("CreateBundleFile: %v", err)
	}
	origEntries := readTarEntries(t, origPath)

	t.Run("tampered backup.db bytes", func(t *testing.T) {
		tamperedDB := append([]byte(nil), origEntries[DefaultDBFileName]...)
		tamperedDB[len(tamperedDB)-1] ^= 0xff

		tamperedPath := filepath.Join(t.TempDir(), "tampered-db.tar.gz")
		writeCustomBundle(t, tamperedPath, []struct {
			hdr  tar.Header
			body []byte
		}{
			{hdr: tar.Header{Name: ManifestFileName}, body: origEntries[ManifestFileName]},
			{hdr: tar.Header{Name: DefaultDBFileName}, body: tamperedDB},
		})

		_, err := VerifyBundle(ctx, tamperedPath, VerifyOptions{MasterKey: masterKey})
		if !errors.Is(err, ErrChecksumMismatch) {
			t.Fatalf("got err=%v, want ErrChecksumMismatch", err)
		}
	})

	t.Run("extra untracked file in archive", func(t *testing.T) {
		extraPath := filepath.Join(t.TempDir(), "extra.tar.gz")
		writeCustomBundle(t, extraPath, []struct {
			hdr  tar.Header
			body []byte
		}{
			{hdr: tar.Header{Name: ManifestFileName}, body: origEntries[ManifestFileName]},
			{hdr: tar.Header{Name: DefaultDBFileName}, body: origEntries[DefaultDBFileName]},
			{hdr: tar.Header{Name: "sneaky.txt"}, body: []byte("injected")},
		})

		_, err := VerifyBundle(ctx, extraPath, VerifyOptions{MasterKey: masterKey})
		if !errors.Is(err, ErrUntrackedFile) {
			t.Fatalf("got err=%v, want ErrUntrackedFile", err)
		}
	})

	t.Run("missing manifest.json", func(t *testing.T) {
		noManifest := filepath.Join(t.TempDir(), "no-manifest.tar.gz")
		writeCustomBundle(t, noManifest, []struct {
			hdr  tar.Header
			body []byte
		}{
			{hdr: tar.Header{Name: DefaultDBFileName}, body: origEntries[DefaultDBFileName]},
		})

		_, err := VerifyBundle(ctx, noManifest, VerifyOptions{MasterKey: masterKey})
		if !errors.Is(err, ErrMissingManifest) {
			t.Fatalf("got err=%v, want ErrMissingManifest", err)
		}
	})

	t.Run("corrupted sqlite with valid checksum", func(t *testing.T) {
		fakeDB := []byte("definitely not a sqlite database")
		fakeFile := filepath.Join(t.TempDir(), "fake.db")
		if err := os.WriteFile(fakeFile, fakeDB, 0o600); err != nil {
			t.Fatal(err)
		}
		cs, err := hashFile(fakeFile)
		if err != nil {
			t.Fatal(err)
		}
		m := Manifest{
			FormatVersion: FormatVersion,
			CreatedAt:     time.Now().UTC(),
			DBEngine:      "sqlite",
			SchemaVersion: "029_scrobbles_track_index.sql",
			DBFile:        DefaultDBFileName,
			DBSHA256:      cs.SHA256,
			Files:         map[string]FileChecksum{DefaultDBFileName: cs},
		}
		mBytes, _ := json.Marshal(m)

		badSQLitePath := filepath.Join(t.TempDir(), "bad-sqlite.tar.gz")
		writeCustomBundle(t, badSQLitePath, []struct {
			hdr  tar.Header
			body []byte
		}{
			{hdr: tar.Header{Name: ManifestFileName}, body: mBytes},
			{hdr: tar.Header{Name: DefaultDBFileName}, body: fakeDB},
		})

		_, err = VerifyBundle(ctx, badSQLitePath, VerifyOptions{})
		if !errors.Is(err, ErrIntegrityCheckFailed) {
			t.Fatalf("got err=%v, want ErrIntegrityCheckFailed", err)
		}
	})
}

func TestPathTraversalAndArchiveSafetyRejection(t *testing.T) {
	ctx := context.Background()

	cases := []struct {
		name    string
		entries []struct {
			hdr  tar.Header
			body []byte
		}
		wantErr error
	}{
		{
			name: "parent traversal ..",
			entries: []struct {
				hdr  tar.Header
				body []byte
			}{
				{hdr: tar.Header{Name: "../evil.db"}, body: []byte("x")},
			},
			wantErr: ErrPathTraversal,
		},
		{
			name: "nested parent traversal",
			entries: []struct {
				hdr  tar.Header
				body []byte
			}{
				{hdr: tar.Header{Name: "sub/../../evil.db"}, body: []byte("x")},
			},
			wantErr: ErrPathTraversal,
		},
		{
			name: "absolute path",
			entries: []struct {
				hdr  tar.Header
				body []byte
			}{
				{hdr: tar.Header{Name: "/etc/passwd"}, body: []byte("x")},
			},
			wantErr: ErrPathTraversal,
		},
		{
			name: "windows backslash traversal",
			entries: []struct {
				hdr  tar.Header
				body []byte
			}{
				{hdr: tar.Header{Name: `..\evil.db`}, body: []byte("x")},
			},
			wantErr: ErrPathTraversal,
		},
		{
			name: "symlink entry rejected",
			entries: []struct {
				hdr  tar.Header
				body []byte
			}{
				{hdr: tar.Header{Name: "link.db", Typeflag: tar.TypeSymlink, Linkname: "/etc/passwd"}},
			},
			wantErr: ErrSymlinkRejected,
		},
		{
			name: "hardlink entry rejected",
			entries: []struct {
				hdr  tar.Header
				body []byte
			}{
				{hdr: tar.Header{Name: "hard.db", Typeflag: tar.TypeLink, Linkname: "backup.db"}},
			},
			wantErr: ErrSymlinkRejected,
		},
		{
			name: "duplicate entry rejected",
			entries: []struct {
				hdr  tar.Header
				body []byte
			}{
				{hdr: tar.Header{Name: ManifestFileName}, body: []byte("{}")},
				{hdr: tar.Header{Name: ManifestFileName}, body: []byte("{}")},
			},
			wantErr: ErrDuplicateEntry,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "malicious.tar.gz")
			writeCustomBundle(t, p, tc.entries)
			_, err := VerifyBundle(ctx, p, VerifyOptions{})
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("got err=%v, want %v", err, tc.wantErr)
			}
		})
	}
}

func TestMasterKeyMismatchHandling(t *testing.T) {
	ctx := context.Background()
	db := createTestSQLiteDB(t, filepath.Join(t.TempDir(), "src.db"), map[string]string{"k": "v"})

	keyA := []byte("aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
	keyB := []byte("bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb")

	bundlePath := filepath.Join(t.TempDir(), "bundle.tar.gz")
	if _, err := CreateBundleFile(ctx, db, bundlePath, CreateOptions{MasterKey: keyA}); err != nil {
		t.Fatalf("CreateBundleFile: %v", err)
	}

	// Verify reports MasterKeyMismatch + warning.
	vRes, err := VerifyBundle(ctx, bundlePath, VerifyOptions{MasterKey: keyB})
	if err != nil {
		t.Fatalf("VerifyBundle: %v", err)
	}
	if vRes.MasterKeyStatus != MasterKeyMismatch {
		t.Fatalf("MasterKeyStatus = %q, want %q", vRes.MasterKeyStatus, MasterKeyMismatch)
	}
	if len(vRes.Warnings) == 0 {
		t.Fatalf("expected master-key mismatch warning")
	}

	// Restore without AllowMasterKeyMismatch must fail and leave targetDir untouched.
	targetDir := t.TempDir()
	rRes, err := RestoreBundle(ctx, bundlePath, RestoreOptions{
		DataDir:   targetDir,
		MasterKey: keyB,
	})
	if !errors.Is(err, ErrMasterKeyMismatch) {
		t.Fatalf("RestoreBundle(mismatch) err = %v, want ErrMasterKeyMismatch", err)
	}
	if rRes == nil || rRes.Restored {
		t.Fatalf("expected Restored=false on mismatch refusal")
	}
	if _, statErr := os.Stat(filepath.Join(targetDir, "onzoku.db")); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("target DB should not be created when mismatch is refused")
	}

	// Restore with AllowMasterKeyMismatch succeeds and still emits warning.
	rRes2, err := RestoreBundle(ctx, bundlePath, RestoreOptions{
		DataDir:                targetDir,
		MasterKey:              keyB,
		AllowMasterKeyMismatch: true,
	})
	if err != nil {
		t.Fatalf("RestoreBundle(AllowMasterKeyMismatch=true): %v", err)
	}
	if !rRes2.Restored {
		t.Fatalf("expected Restored=true")
	}
	if len(rRes2.Warnings) == 0 {
		t.Fatalf("expected mismatch warning even when allowed")
	}
}

func TestOptionalEncryptedMasterKeyRoundTrip(t *testing.T) {
	ctx := context.Background()
	db := createTestSQLiteDB(t, filepath.Join(t.TempDir(), "src.db"), map[string]string{"k": "v"})

	masterKey := []byte("0123456789abcdef0123456789abcdef")
	passphrase := "correct-horse-battery-staple"
	bundlePath := filepath.Join(t.TempDir(), "with-enc-key.tar.gz")

	res, err := CreateBundleFile(ctx, db, bundlePath, CreateOptions{
		MasterKey:           masterKey,
		MasterKeyPassphrase: passphrase,
	})
	if err != nil {
		t.Fatalf("CreateBundleFile: %v", err)
	}
	if !res.Manifest.MasterKeyEncrypted {
		t.Fatalf("MasterKeyEncrypted = false, want true")
	}

	entries := readTarEntries(t, bundlePath)
	encPayload, ok := entries[EncryptedMasterKeyFileName]
	if !ok {
		t.Fatalf("missing %s in bundle", EncryptedMasterKeyFileName)
	}
	if bytes.Contains(encPayload, masterKey) {
		t.Fatalf("encrypted master key payload contains raw key bytes")
	}

	// Bundle verifies cleanly (SHA-256 of master.key.enc is tracked in manifest.json).
	if _, err := VerifyBundle(ctx, bundlePath, VerifyOptions{MasterKey: masterKey}); err != nil {
		t.Fatalf("VerifyBundle: %v", err)
	}

	// Decrypt with right passphrase succeeds; wrong passphrase fails.
	recovered, err := DecryptMasterKey(encPayload, passphrase)
	if err != nil {
		t.Fatalf("DecryptMasterKey(correct): %v", err)
	}
	if !bytes.Equal(recovered, masterKey) {
		t.Fatalf("recovered key mismatch")
	}
	if _, err := DecryptMasterKey(encPayload, "wrong-passphrase"); err == nil {
		t.Fatalf("DecryptMasterKey(wrong) unexpectedly succeeded")
	}
}
