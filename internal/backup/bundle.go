package backup

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"time"
)

// CreateOptions configures backup bundle creation.
type CreateOptions struct {
	// MasterKey is the active AES master key used to compute the non-reversible
	// HMAC fingerprint in manifest.json. Raw key bytes are never written to the
	// archive unless MasterKeyPassphrase is also set.
	MasterKey []byte

	// MasterKeyPassphrase, when non-empty alongside MasterKey, includes an
	// additional passphrase-encrypted master.key.enc entry in the bundle.
	MasterKeyPassphrase string

	// Now overrides the manifest timestamp (defaults to time.Now().UTC()).
	Now func() time.Time
}

// CreateResult summarizes a newly created backup bundle.
type CreateResult struct {
	Manifest Manifest
	Size     int64
}

// CreateBundleFile atomically creates a verified .tar.gz backup bundle at outPath.
// It snapshots the SQLite database with VACUUM INTO inside a private 0700 temp
// directory, computes SHA-256 digests and manifest.json, writes the archive to a
// temporary file in the destination directory, syncs it, and renames it into place.
func CreateBundleFile(ctx context.Context, db *sql.DB, outPath string, opts CreateOptions) (*CreateResult, error) {
	if db == nil {
		return nil, errors.New("database handle is nil")
	}
	if outPath == "" {
		return nil, errors.New("output path is required")
	}

	destDir := filepath.Dir(outPath)
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		return nil, fmt.Errorf("create destination directory: %w", err)
	}

	tmpOut, err := os.CreateTemp(destDir, ".onzoku-bundle-*.tar.gz.tmp")
	if err != nil {
		return nil, fmt.Errorf("create temp bundle file: %w", err)
	}
	tmpOutPath := tmpOut.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = tmpOut.Close()
			_ = os.Remove(tmpOutPath)
		}
	}()

	if err := tmpOut.Chmod(0o600); err != nil {
		return nil, fmt.Errorf("chmod temp bundle file: %w", err)
	}

	res, err := CreateBundle(ctx, db, tmpOut, opts)
	if err != nil {
		return nil, err
	}
	if err := tmpOut.Sync(); err != nil {
		return nil, fmt.Errorf("sync bundle file: %w", err)
	}
	info, err := tmpOut.Stat()
	if err != nil {
		return nil, fmt.Errorf("stat bundle file: %w", err)
	}
	res.Size = info.Size()

	if err := tmpOut.Close(); err != nil {
		return nil, fmt.Errorf("close bundle file: %w", err)
	}
	if err := os.Rename(tmpOutPath, outPath); err != nil {
		return nil, fmt.Errorf("atomic rename bundle: %w", err)
	}
	cleanup = false
	return res, nil
}

// CreateBundle writes a .tar.gz backup bundle to w.
func CreateBundle(ctx context.Context, db *sql.DB, w io.Writer, opts CreateOptions) (*CreateResult, error) {
	if db == nil {
		return nil, errors.New("database handle is nil")
	}
	if w == nil {
		return nil, errors.New("output writer is nil")
	}

	nowFn := opts.Now
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	createdAt := nowFn().UTC()

	// Create a private 0700 temporary directory so VACUUM INTO writes into a
	// non-existent path inaccessible to other local users.
	tmpDir, err := os.MkdirTemp("", "onzoku-backup-bundle-*")
	if err != nil {
		return nil, fmt.Errorf("create temp dir: %w", err)
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()
	if err := os.Chmod(tmpDir, 0o700); err != nil {
		return nil, fmt.Errorf("chmod temp dir: %w", err)
	}

	snapPath := filepath.Join(tmpDir, DefaultDBFileName)
	if _, err := db.ExecContext(ctx, `VACUUM INTO ?`, snapPath); err != nil {
		return nil, fmt.Errorf("sqlite VACUUM INTO: %w", err)
	}
	if err := os.Chmod(snapPath, 0o600); err != nil {
		return nil, fmt.Errorf("chmod snapshot: %w", err)
	}

	schemaVer := querySchemaVersion(ctx, db)

	dbChecksum, err := hashFile(snapPath)
	if err != nil {
		return nil, fmt.Errorf("hash snapshot: %w", err)
	}

	manifest := Manifest{
		FormatVersion:        FormatVersion,
		CreatedAt:            createdAt,
		DBEngine:             "sqlite",
		SchemaVersion:        schemaVer,
		DBFile:               DefaultDBFileName,
		DBSHA256:             dbChecksum.SHA256,
		MasterKeyFingerprint: MasterKeyFingerprint(opts.MasterKey),
		Files: map[string]FileChecksum{
			DefaultDBFileName: dbChecksum,
		},
	}

	type memFile struct {
		name string
		data []byte
	}
	var extraFiles []memFile

	if opts.MasterKeyPassphrase != "" && len(opts.MasterKey) > 0 {
		encBytes, err := EncryptMasterKey(opts.MasterKey, opts.MasterKeyPassphrase)
		if err != nil {
			return nil, fmt.Errorf("encrypt master key: %w", err)
		}
		sum := sha256.Sum256(encBytes)
		manifest.MasterKeyEncrypted = true
		manifest.Files[EncryptedMasterKeyFileName] = FileChecksum{
			SHA256: hex.EncodeToString(sum[:]),
			Size:   int64(len(encBytes)),
		}
		extraFiles = append(extraFiles, memFile{
			name: EncryptedMasterKeyFileName,
			data: encBytes,
		})
	}

	manifestBytes, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("marshal manifest: %w", err)
	}
	manifestBytes = append(manifestBytes, '\n')

	cw := &countingWriter{w: w}
	gzw := gzip.NewWriter(cw)
	gzw.Name = "onzoku-backup.tar"
	gzw.ModTime = createdAt
	tw := tar.NewWriter(gzw)

	// 1. Write manifest.json first so streaming readers can inspect it early.
	if err := writeTarBytes(tw, ManifestFileName, manifestBytes, createdAt, 0o600); err != nil {
		_ = tw.Close()
		_ = gzw.Close()
		return nil, fmt.Errorf("write manifest to archive: %w", err)
	}

	// 2. Write backup.db.
	if err := writeTarFile(tw, DefaultDBFileName, snapPath, dbChecksum.Size, createdAt, 0o600); err != nil {
		_ = tw.Close()
		_ = gzw.Close()
		return nil, fmt.Errorf("write snapshot to archive: %w", err)
	}

	// 3. Write any extra files in deterministic order.
	sort.Slice(extraFiles, func(i, j int) bool { return extraFiles[i].name < extraFiles[j].name })
	for _, ef := range extraFiles {
		if err := writeTarBytes(tw, ef.name, ef.data, createdAt, 0o600); err != nil {
			_ = tw.Close()
			_ = gzw.Close()
			return nil, fmt.Errorf("write %s to archive: %w", ef.name, err)
		}
	}

	if err := tw.Close(); err != nil {
		_ = gzw.Close()
		return nil, fmt.Errorf("close tar writer: %w", err)
	}
	if err := gzw.Close(); err != nil {
		return nil, fmt.Errorf("close gzip writer: %w", err)
	}

	return &CreateResult{
		Manifest: manifest,
		Size:     cw.n,
	}, nil
}

func querySchemaVersion(ctx context.Context, db *sql.DB) string {
	var latest sql.NullString
	err := db.QueryRowContext(ctx, `SELECT MAX(filename) FROM schema_migrations`).Scan(&latest)
	if err == nil && latest.Valid && latest.String != "" {
		return latest.String
	}
	return "unknown"
}

func hashFile(path string) (FileChecksum, error) {
	f, err := os.Open(path)
	if err != nil {
		return FileChecksum{}, err
	}
	defer func() { _ = f.Close() }()

	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return FileChecksum{}, err
	}
	return FileChecksum{
		SHA256: hex.EncodeToString(h.Sum(nil)),
		Size:   n,
	}, nil
}

func writeTarBytes(tw *tar.Writer, name string, data []byte, modTime time.Time, mode int64) error {
	hdr := &tar.Header{
		Name:     name,
		Mode:     mode,
		Size:     int64(len(data)),
		ModTime:  modTime,
		Typeflag: tar.TypeReg,
	}
	if err := tw.WriteHeader(hdr); err != nil {
		return err
	}
	_, err := tw.Write(data)
	return err
}

func writeTarFile(tw *tar.Writer, name, path string, size int64, modTime time.Time, mode int64) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()

	hdr := &tar.Header{
		Name:     name,
		Mode:     mode,
		Size:     size,
		ModTime:  modTime,
		Typeflag: tar.TypeReg,
	}
	if err := tw.WriteHeader(hdr); err != nil {
		return err
	}
	written, err := io.Copy(tw, io.LimitReader(f, size))
	if err != nil {
		return err
	}
	if written != size {
		return fmt.Errorf("short write for %s: wrote %d of %d bytes", name, written, size)
	}
	return nil
}

type countingWriter struct {
	w io.Writer
	n int64
}

func (c *countingWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}
