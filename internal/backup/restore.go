package backup

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	_ "github.com/mattn/go-sqlite3"
)

const (
	maxManifestBytes = 1 << 20        // 1 MiB
	defaultMaxBytes  = 16 << 30       // 16 GiB safety cap against decompression bombs
	sqliteMagic      = "SQLite format 3\x00"
)

// Sentinel errors returned by VerifyBundle and RestoreBundle.
var (
	ErrPathTraversal        = errors.New("backup archive contains unsafe path")
	ErrSymlinkRejected      = errors.New("backup archive contains disallowed symlink or special file")
	ErrDuplicateEntry       = errors.New("backup archive contains duplicate entry")
	ErrMissingManifest      = errors.New("backup archive is missing manifest.json")
	ErrUnsupportedFormat    = errors.New("unsupported backup bundle format version")
	ErrChecksumMismatch     = errors.New("backup file SHA-256 checksum mismatch")
	ErrUntrackedFile        = errors.New("backup archive contains file not listed in manifest")
	ErrMissingFile          = errors.New("backup archive is missing file listed in manifest")
	ErrIntegrityCheckFailed = errors.New("sqlite integrity check failed")
	ErrMasterKeyMismatch    = errors.New("master key fingerprint does not match backup bundle")
)

// MasterKeyStatus describes the compatibility between the bundle's master-key
// fingerprint and the target environment's master key.
type MasterKeyStatus string

const (
	MasterKeyMatch      MasterKeyStatus = "match"
	MasterKeyMismatch   MasterKeyStatus = "mismatch"
	MasterKeyNoLocal    MasterKeyStatus = "no_local_key"
	MasterKeyNoBundle   MasterKeyStatus = "no_bundle_key"
	MasterKeyBothAbsent MasterKeyStatus = "both_absent"
)

// VerifyOptions configures bundle verification.
type VerifyOptions struct {
	// MasterKey is the local/target AES master key to check against the bundle's
	// manifest.MasterKeyFingerprint. May be empty if unknown.
	MasterKey []byte

	// SkipSQLiteCheck skips opening the extracted DB for PRAGMA integrity_check.
	SkipSQLiteCheck bool

	// MaxExtractedBytes caps the total extracted bytes (defaults to 16 GiB).
	MaxExtractedBytes int64
}

// VerifyResult contains the verified manifest and diagnostics for a bundle.
type VerifyResult struct {
	Manifest             Manifest
	MasterKeyStatus      MasterKeyStatus
	LocalKeyFingerprint  string
	VerifiedFiles        int
	SQLiteIntegrityOK    bool
	Warnings             []string
}

// RestoreOptions configures atomic bundle restoration.
type RestoreOptions struct {
	// DataDir is the target Onzoku data directory (contains onzoku.db).
	DataDir string

	// DBPath optionally overrides the destination SQLite file path.
	// Defaults to filepath.Join(DataDir, "onzoku.db").
	DBPath string

	// MasterKey is the target environment's AES master key for fingerprint verification.
	MasterKey []byte

	// VerifyOnly runs full verification without modifying DataDir or DBPath.
	VerifyOnly bool

	// AllowMasterKeyMismatch allows restore to proceed with a warning when the
	// local master key fingerprint differs from the bundle's fingerprint.
	AllowMasterKeyMismatch bool

	// MaxExtractedBytes caps the total extracted bytes (defaults to 16 GiB).
	MaxExtractedBytes int64

	// Now overrides the timestamp used for pre-restore backup naming.
	Now func() time.Time
}

// RestoreResult summarizes the outcome of a VerifyOnly or full restore operation.
type RestoreResult struct {
	VerifyResult
	Restored           bool
	TargetDBPath       string
	ExistingBackupPath string
}

// VerifyBundle validates a .tar.gz backup bundle without modifying any target data.
func VerifyBundle(ctx context.Context, bundlePath string, opts VerifyOptions) (*VerifyResult, error) {
	tmpDir, err := os.MkdirTemp("", "onzoku-verify-*")
	if err != nil {
		return nil, fmt.Errorf("create temp dir: %w", err)
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()
	if err := os.Chmod(tmpDir, 0o700); err != nil {
		return nil, fmt.Errorf("chmod temp dir: %w", err)
	}

	res, _, err := extractAndVerify(ctx, bundlePath, tmpDir, opts)
	if err != nil {
		return nil, err
	}
	return res, nil
}

// RestoreBundle verifies a .tar.gz backup bundle and atomically restores its
// SQLite database into opts.DataDir (or opts.DBPath), backing up any existing
// database file first.
func RestoreBundle(ctx context.Context, bundlePath string, opts RestoreOptions) (*RestoreResult, error) {
	if !opts.VerifyOnly && opts.DataDir == "" && opts.DBPath == "" {
		return nil, errors.New("data directory or database path is required for restore")
	}

	tmpDir, err := os.MkdirTemp("", "onzoku-restore-*")
	if err != nil {
		return nil, fmt.Errorf("create temp dir: %w", err)
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()
	if err := os.Chmod(tmpDir, 0o700); err != nil {
		return nil, fmt.Errorf("chmod temp dir: %w", err)
	}

	verifyRes, extractedDBPath, err := extractAndVerify(ctx, bundlePath, tmpDir, VerifyOptions{
		MasterKey:         opts.MasterKey,
		MaxExtractedBytes: opts.MaxExtractedBytes,
	})
	if err != nil {
		return nil, err
	}

	targetDBPath := opts.DBPath
	if targetDBPath == "" && opts.DataDir != "" {
		targetDBPath = filepath.Join(opts.DataDir, "onzoku.db")
	}

	out := &RestoreResult{
		VerifyResult: *verifyRes,
		TargetDBPath: targetDBPath,
	}

	if opts.VerifyOnly {
		return out, nil
	}

	if verifyRes.MasterKeyStatus == MasterKeyMismatch && !opts.AllowMasterKeyMismatch {
		return out, fmt.Errorf("%w: bundle=%s local=%s (pass --allow-key-mismatch to override; stored encrypted passwords and integration tokens will be unreadable under a different master key)",
			ErrMasterKeyMismatch, verifyRes.Manifest.MasterKeyFingerprint, verifyRes.LocalKeyFingerprint)
	}

	targetDir := filepath.Dir(targetDBPath)
	if err := os.MkdirAll(targetDir, 0o755); err != nil {
		return out, fmt.Errorf("create target directory: %w", err)
	}

	// 1. Back up any existing database file before touching it.
	if _, statErr := os.Stat(targetDBPath); statErr == nil {
		nowFn := opts.Now
		if nowFn == nil {
			nowFn = func() time.Time { return time.Now().UTC() }
		}
		backupPath := nextPreRestoreBackupPath(targetDBPath, nowFn().UTC())
		if err := copyFileAtomic(targetDBPath, backupPath, 0o600); err != nil {
			return out, fmt.Errorf("backup existing database: %w", err)
		}
		out.ExistingBackupPath = backupPath
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return out, fmt.Errorf("stat target database: %w", statErr)
	}

	// 2. Stage the verified snapshot inside targetDir so os.Rename is atomic
	//    on the same filesystem.
	staged, err := os.CreateTemp(targetDir, ".onzoku.db.restore-*.tmp")
	if err != nil {
		return out, fmt.Errorf("create staged database file: %w", err)
	}
	stagedPath := staged.Name()
	cleanupStaged := true
	defer func() {
		if cleanupStaged {
			_ = os.Remove(stagedPath)
		}
	}()

	if err := staged.Chmod(0o600); err != nil {
		_ = staged.Close()
		return out, fmt.Errorf("chmod staged database: %w", err)
	}
	src, err := os.Open(extractedDBPath)
	if err != nil {
		_ = staged.Close()
		return out, fmt.Errorf("open extracted database: %w", err)
	}
	if _, err := io.Copy(staged, src); err != nil {
		_ = src.Close()
		_ = staged.Close()
		return out, fmt.Errorf("stage database: %w", err)
	}
	if err := src.Close(); err != nil {
		_ = staged.Close()
		return out, fmt.Errorf("close extracted database: %w", err)
	}
	if err := staged.Sync(); err != nil {
		_ = staged.Close()
		return out, fmt.Errorf("sync staged database: %w", err)
	}
	if err := staged.Close(); err != nil {
		return out, fmt.Errorf("close staged database: %w", err)
	}

	// 3. Remove stale WAL/SHM sidecar files before swapping so SQLite never
	//    replays old WAL frames onto the freshly restored database.
	for _, suffix := range []string{"-wal", "-shm"} {
		sidecar := targetDBPath + suffix
		if err := os.Remove(sidecar); err != nil && !errors.Is(err, os.ErrNotExist) {
			return out, fmt.Errorf("remove stale sidecar %s: %w", filepath.Base(sidecar), err)
		}
	}

	// 4. Atomic swap into place.
	if err := os.Rename(stagedPath, targetDBPath); err != nil {
		return out, fmt.Errorf("atomic rename restored database: %w", err)
	}
	cleanupStaged = false

	// Best-effort directory fsync for crash durability.
	if df, err := os.Open(targetDir); err == nil {
		_ = df.Sync()
		_ = df.Close()
	}

	out.Restored = true
	return out, nil
}

func extractAndVerify(ctx context.Context, bundlePath, tmpDir string, opts VerifyOptions) (*VerifyResult, string, error) {
	f, err := os.Open(bundlePath)
	if err != nil {
		return nil, "", fmt.Errorf("open backup bundle: %w", err)
	}
	defer func() { _ = f.Close() }()

	gzr, err := gzip.NewReader(f)
	if err != nil {
		return nil, "", fmt.Errorf("open gzip stream: %w", err)
	}
	defer func() { _ = gzr.Close() }()

	maxBytes := opts.MaxExtractedBytes
	if maxBytes <= 0 {
		maxBytes = defaultMaxBytes
	}

	tr := tar.NewReader(gzr)
	seen := make(map[string]struct{})
	extracted := make(map[string]FileChecksum)
	var (
		manifestRaw   []byte
		hasManifest   bool
		totalBytes    int64
	)

	for {
		if err := ctx.Err(); err != nil {
			return nil, "", err
		}
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, "", fmt.Errorf("read tar entry: %w", err)
		}

		// Reject symlinks, hardlinks, and special device/FIFO entries immediately.
		switch hdr.Typeflag {
		case tar.TypeReg, tar.TypeRegA:
			// allowed
		case tar.TypeDir:
			if _, err := sanitizeArchivePath(hdr.Name); err != nil {
				return nil, "", err
			}
			continue
		case tar.TypeSymlink, tar.TypeLink, tar.TypeChar, tar.TypeBlock, tar.TypeFifo:
			return nil, "", fmt.Errorf("%w: %q (type=%c)", ErrSymlinkRejected, hdr.Name, hdr.Typeflag)
		default:
			return nil, "", fmt.Errorf("%w: %q (type=%c)", ErrSymlinkRejected, hdr.Name, hdr.Typeflag)
		}

		cleanName, err := sanitizeArchivePath(hdr.Name)
		if err != nil {
			return nil, "", err
		}
		if _, dup := seen[cleanName]; dup {
			return nil, "", fmt.Errorf("%w: %q", ErrDuplicateEntry, cleanName)
		}
		seen[cleanName] = struct{}{}

		if hdr.Size < 0 {
			return nil, "", fmt.Errorf("invalid negative size for %q", cleanName)
		}
		if totalBytes+hdr.Size > maxBytes {
			return nil, "", fmt.Errorf("backup archive exceeds maximum allowed extracted size (%d bytes)", maxBytes)
		}

		if cleanName == ManifestFileName {
			if hdr.Size > maxManifestBytes {
				return nil, "", fmt.Errorf("manifest.json exceeds max size (%d bytes)", maxManifestBytes)
			}
			data, err := io.ReadAll(io.LimitReader(tr, maxManifestBytes+1))
			if err != nil {
				return nil, "", fmt.Errorf("read manifest.json: %w", err)
			}
			if int64(len(data)) > maxManifestBytes {
				return nil, "", fmt.Errorf("manifest.json exceeds max size (%d bytes)", maxManifestBytes)
			}
			totalBytes += int64(len(data))
			manifestRaw = data
			hasManifest = true
			continue
		}

		destPath, err := safeJoin(tmpDir, cleanName)
		if err != nil {
			return nil, "", err
		}
		if err := os.MkdirAll(filepath.Dir(destPath), 0o700); err != nil {
			return nil, "", fmt.Errorf("create extract subdir: %w", err)
		}

		outFile, err := os.OpenFile(destPath, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o600)
		if err != nil {
			return nil, "", fmt.Errorf("create extracted file %q: %w", cleanName, err)
		}

		hasher := sha256.New()
		mw := io.MultiWriter(outFile, hasher)
		remaining := maxBytes - totalBytes
		n, copyErr := io.Copy(mw, io.LimitReader(tr, remaining+1))
		closeErr := outFile.Close()
		if copyErr != nil {
			return nil, "", fmt.Errorf("extract %q: %w", cleanName, copyErr)
		}
		if closeErr != nil {
			return nil, "", fmt.Errorf("close extracted %q: %w", cleanName, closeErr)
		}
		if n > remaining {
			return nil, "", fmt.Errorf("backup archive exceeds maximum allowed extracted size (%d bytes)", maxBytes)
		}
		totalBytes += n

		extracted[cleanName] = FileChecksum{
			SHA256: hex.EncodeToString(hasher.Sum(nil)),
			Size:   n,
		}
	}

	if !hasManifest {
		return nil, "", ErrMissingManifest
	}

	var manifest Manifest
	if err := json.Unmarshal(manifestRaw, &manifest); err != nil {
		return nil, "", fmt.Errorf("parse manifest.json: %w", err)
	}
	if manifest.FormatVersion != FormatVersion {
		return nil, "", fmt.Errorf("%w: got %d, want %d", ErrUnsupportedFormat, manifest.FormatVersion, FormatVersion)
	}
	if manifest.DBFile == "" {
		return nil, "", errors.New("manifest.json missing dbFile")
	}
	dbFileName, err := sanitizeArchivePath(manifest.DBFile)
	if err != nil {
		return nil, "", fmt.Errorf("invalid dbFile in manifest: %w", err)
	}
	if len(manifest.Files) == 0 {
		return nil, "", errors.New("manifest.json has no file checksums")
	}

	// Verify every file listed in manifest exists and matches SHA-256 + size.
	for name, expected := range manifest.Files {
		cleanName, err := sanitizeArchivePath(name)
		if err != nil || cleanName != name {
			return nil, "", fmt.Errorf("%w: manifest file %q", ErrPathTraversal, name)
		}
		actual, ok := extracted[name]
		if !ok {
			return nil, "", fmt.Errorf("%w: %q", ErrMissingFile, name)
		}
		if expected.Size != actual.Size ||
			subtle.ConstantTimeCompare([]byte(strings.ToLower(expected.SHA256)), []byte(actual.SHA256)) != 1 {
			return nil, "", fmt.Errorf("%w: %q (expected sha256=%s size=%d, got sha256=%s size=%d)",
				ErrChecksumMismatch, name, expected.SHA256, expected.Size, actual.SHA256, actual.Size)
		}
	}

	// Reject any extra untracked files in the archive not listed in manifest.Files.
	for name := range extracted {
		if _, ok := manifest.Files[name]; !ok {
			return nil, "", fmt.Errorf("%w: %q", ErrUntrackedFile, name)
		}
	}

	dbEntry, ok := manifest.Files[dbFileName]
	if !ok {
		return nil, "", fmt.Errorf("%w: dbFile %q not listed in manifest.files", ErrMissingFile, dbFileName)
	}
	if manifest.DBSHA256 != "" &&
		subtle.ConstantTimeCompare([]byte(strings.ToLower(manifest.DBSHA256)), []byte(strings.ToLower(dbEntry.SHA256))) != 1 {
		return nil, "", fmt.Errorf("%w: manifest dbSha256 does not match files[%q]", ErrChecksumMismatch, dbFileName)
	}

	extractedDBPath, err := safeJoin(tmpDir, dbFileName)
	if err != nil {
		return nil, "", err
	}

	res := &VerifyResult{
		Manifest:      manifest,
		VerifiedFiles: len(manifest.Files),
	}

	// Verify SQLite integrity unless explicitly skipped.
	if !opts.SkipSQLiteCheck {
		if err := verifySQLiteIntegrity(ctx, extractedDBPath); err != nil {
			return nil, "", err
		}
		res.SQLiteIntegrityOK = true
	}

	// Compare master-key fingerprint.
	localFP := MasterKeyFingerprint(opts.MasterKey)
	res.LocalKeyFingerprint = localFP
	bundleFP := manifest.MasterKeyFingerprint

	switch {
	case bundleFP == "" && localFP == "":
		res.MasterKeyStatus = MasterKeyBothAbsent
		res.Warnings = append(res.Warnings, "neither backup manifest nor local environment has a master key fingerprint; password decryption compatibility could not be verified")
	case bundleFP == "":
		res.MasterKeyStatus = MasterKeyNoBundle
		res.Warnings = append(res.Warnings, "backup manifest has no master key fingerprint; password decryption compatibility could not be verified")
	case localFP == "":
		res.MasterKeyStatus = MasterKeyNoLocal
		res.Warnings = append(res.Warnings, "no local master key provided; unable to verify compatibility with bundle master key fingerprint "+bundleFP)
	case FingerprintsMatch(bundleFP, localFP):
		res.MasterKeyStatus = MasterKeyMatch
	default:
		res.MasterKeyStatus = MasterKeyMismatch
		res.Warnings = append(res.Warnings, fmt.Sprintf("master key fingerprint mismatch: bundle=%s local=%s — encrypted user passwords and integration tokens in the restored DB will not decrypt with the current master key", bundleFP, localFP))
	}

	return res, extractedDBPath, nil
}

// sanitizeArchivePath validates that an archive entry name is a strictly relative
// POSIX path containing no traversal segments, drive prefixes, backslashes, or NULs.
func sanitizeArchivePath(raw string) (string, error) {
	if raw == "" || strings.ContainsRune(raw, '\x00') {
		return "", fmt.Errorf("%w: empty or NUL path", ErrPathTraversal)
	}
	if strings.Contains(raw, `\`) {
		return "", fmt.Errorf("%w: backslash in %q", ErrPathTraversal, raw)
	}
	if strings.HasPrefix(raw, "/") || filepath.IsAbs(raw) {
		return "", fmt.Errorf("%w: absolute path %q", ErrPathTraversal, raw)
	}
	// Reject Windows drive letters like "C:foo" even on Linux.
	if len(raw) >= 2 && raw[1] == ':' {
		return "", fmt.Errorf("%w: drive prefix in %q", ErrPathTraversal, raw)
	}

	// Check raw segments before cleaning so "a/../b" or "../a" are both caught.
	trimmed := strings.TrimSuffix(raw, "/")
	for _, seg := range strings.Split(trimmed, "/") {
		if seg == ".." {
			return "", fmt.Errorf("%w: parent traversal in %q", ErrPathTraversal, raw)
		}
	}

	cleaned := path.Clean(trimmed)
	if cleaned == "." || cleaned == "" || cleaned == ".." || strings.HasPrefix(cleaned, "../") || strings.HasPrefix(cleaned, "/") {
		return "", fmt.Errorf("%w: unsafe cleaned path %q from %q", ErrPathTraversal, cleaned, raw)
	}
	return cleaned, nil
}

func safeJoin(baseDir, relPath string) (string, error) {
	dest := filepath.Join(baseDir, filepath.FromSlash(relPath))
	rel, err := filepath.Rel(baseDir, dest)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrPathTraversal, err)
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", fmt.Errorf("%w: escapes base dir: %q", ErrPathTraversal, relPath)
	}
	return dest, nil
}

func verifySQLiteIntegrity(ctx context.Context, dbPath string) error {
	f, err := os.Open(dbPath)
	if err != nil {
		return fmt.Errorf("%w: open db: %v", ErrIntegrityCheckFailed, err)
	}
	header := make([]byte, len(sqliteMagic))
	_, readErr := io.ReadFull(f, header)
	_ = f.Close()
	if readErr != nil || string(header) != sqliteMagic {
		return fmt.Errorf("%w: invalid SQLite file header", ErrIntegrityCheckFailed)
	}

	db, err := sql.Open("sqlite3", fmt.Sprintf("file:%s?mode=ro", dbPath))
	if err != nil {
		return fmt.Errorf("%w: open sqlite: %v", ErrIntegrityCheckFailed, err)
	}
	defer func() { _ = db.Close() }()

	rows, err := db.QueryContext(ctx, `PRAGMA integrity_check`)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrIntegrityCheckFailed, err)
	}
	defer func() { _ = rows.Close() }()

	var results []string
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			return fmt.Errorf("%w: scan: %v", ErrIntegrityCheckFailed, err)
		}
		results = append(results, line)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("%w: rows: %v", ErrIntegrityCheckFailed, err)
	}
	if len(results) != 1 || results[0] != "ok" {
		return fmt.Errorf("%w: %s", ErrIntegrityCheckFailed, strings.Join(results, "; "))
	}
	return nil
}

func nextPreRestoreBackupPath(dbPath string, now time.Time) string {
	ts := now.UTC().Format("20060102T150405.000000000Z")
	base := fmt.Sprintf("%s.pre-restore-%s", dbPath, ts)
	candidate := base + ".bak"
	for i := 1; ; i++ {
		if _, err := os.Stat(candidate); errors.Is(err, os.ErrNotExist) {
			return candidate
		}
		candidate = fmt.Sprintf("%s-%d.bak", base, i)
	}
}

func copyFileAtomic(srcPath, dstPath string, mode os.FileMode) error {
	src, err := os.Open(srcPath)
	if err != nil {
		return err
	}
	defer func() { _ = src.Close() }()

	dstDir := filepath.Dir(dstPath)
	tmp, err := os.CreateTemp(dstDir, ".onzoku-pre-restore-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := io.Copy(tmp, src); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, dstPath); err != nil {
		return err
	}
	cleanup = false
	return nil
}
