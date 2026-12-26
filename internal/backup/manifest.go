// Package backup creates, verifies, and atomically restores master-key-aware
// Onzoku backup bundles (.tar.gz containing a consistent SQLite snapshot and a
// SHA-256 manifest.json).
package backup

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	"golang.org/x/crypto/scrypt"
)

const (
	// FormatVersion is the current backup bundle manifest schema version.
	FormatVersion = 1

	// ManifestFileName is the canonical name of the manifest inside a bundle.
	ManifestFileName = "manifest.json"

	// DefaultDBFileName is the canonical SQLite snapshot filename inside a bundle.
	DefaultDBFileName = "backup.db"

	// EncryptedMasterKeyFileName is the optional passphrase-encrypted master key file.
	EncryptedMasterKeyFileName = "master.key.enc"

	masterKeyFingerprintDomain = "onzoku:backup:master-key-fingerprint:v1"
	masterKeyFingerprintPrefix = "hmac-sha256:"
)

// FileChecksum records the SHA-256 digest and byte size of an archived file.
type FileChecksum struct {
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

// Manifest describes the contents and integrity metadata of an Onzoku backup bundle.
type Manifest struct {
	FormatVersion        int                     `json:"formatVersion"`
	CreatedAt            time.Time               `json:"createdAt"`
	DBEngine             string                  `json:"dbEngine"`
	SchemaVersion        string                  `json:"schemaVersion"`
	DBFile               string                  `json:"dbFile"`
	DBSHA256             string                  `json:"dbSha256"`
	MasterKeyFingerprint string                  `json:"masterKeyFingerprint,omitempty"`
	MasterKeyEncrypted   bool                    `json:"masterKeyEncrypted,omitempty"`
	Files                map[string]FileChecksum `json:"files"`
}

// MasterKeyFingerprint computes a non-reversible HMAC-SHA256 fingerprint of a
// fixed domain string keyed by masterKey. It returns "" when masterKey is empty.
// Raw key material is never embedded in or recoverable from the fingerprint.
func MasterKeyFingerprint(masterKey []byte) string {
	if len(masterKey) == 0 {
		return ""
	}
	mac := hmac.New(sha256.New, masterKey)
	_, _ = mac.Write([]byte(masterKeyFingerprintDomain))
	return masterKeyFingerprintPrefix + hex.EncodeToString(mac.Sum(nil))
}

// FingerprintsMatch compares two non-empty master-key fingerprints in constant time.
func FingerprintsMatch(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

type encryptedKeyEnvelope struct {
	Version    int    `json:"version"`
	KDF        string `json:"kdf"`
	N          int    `json:"n"`
	R          int    `json:"r"`
	P          int    `json:"p"`
	Salt       string `json:"salt"`
	Nonce      string `json:"nonce"`
	Ciphertext string `json:"ciphertext"`
}

const (
	scryptN = 1 << 15
	scryptR = 8
	scryptP = 1
)

// EncryptMasterKey wraps rawKey using scrypt + AES-256-GCM with passphrase.
// It is only invoked when an operator explicitly opts into bundling an
// encrypted copy of the master key.
func EncryptMasterKey(rawKey []byte, passphrase string) ([]byte, error) {
	if len(rawKey) == 0 {
		return nil, errors.New("master key is empty")
	}
	if passphrase == "" {
		return nil, errors.New("passphrase is required to encrypt master key")
	}

	salt := make([]byte, 16)
	if _, err := io.ReadFull(rand.Reader, salt); err != nil {
		return nil, fmt.Errorf("generate salt: %w", err)
	}
	derived, err := scrypt.Key([]byte(passphrase), salt, scryptN, scryptR, scryptP, 32)
	if err != nil {
		return nil, fmt.Errorf("derive key: %w", err)
	}
	block, err := aes.NewCipher(derived)
	if err != nil {
		return nil, fmt.Errorf("init cipher: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("init gcm: %w", err)
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return nil, fmt.Errorf("generate nonce: %w", err)
	}
	ct := gcm.Seal(nil, nonce, rawKey, []byte(masterKeyFingerprintDomain))
	env := encryptedKeyEnvelope{
		Version:    1,
		KDF:        "scrypt",
		N:          scryptN,
		R:          scryptR,
		P:          scryptP,
		Salt:       base64.StdEncoding.EncodeToString(salt),
		Nonce:      base64.StdEncoding.EncodeToString(nonce),
		Ciphertext: base64.StdEncoding.EncodeToString(ct),
	}
	return json.MarshalIndent(env, "", "  ")
}

// DecryptMasterKey unwraps a master.key.enc payload created by EncryptMasterKey.
func DecryptMasterKey(payload []byte, passphrase string) ([]byte, error) {
	if passphrase == "" {
		return nil, errors.New("passphrase is required to decrypt master key")
	}
	var env encryptedKeyEnvelope
	if err := json.Unmarshal(payload, &env); err != nil {
		return nil, fmt.Errorf("decode encrypted master key: %w", err)
	}
	if env.Version != 1 || env.KDF != "scrypt" {
		return nil, fmt.Errorf("unsupported encrypted master key format (version=%d kdf=%q)", env.Version, env.KDF)
	}
	if env.N < 1<<14 || env.N > 1<<20 || env.R < 1 || env.R > 32 || env.P < 1 || env.P > 16 {
		return nil, errors.New("invalid scrypt parameters in encrypted master key")
	}
	salt, err := base64.StdEncoding.DecodeString(env.Salt)
	if err != nil {
		return nil, fmt.Errorf("decode salt: %w", err)
	}
	nonce, err := base64.StdEncoding.DecodeString(env.Nonce)
	if err != nil {
		return nil, fmt.Errorf("decode nonce: %w", err)
	}
	ct, err := base64.StdEncoding.DecodeString(env.Ciphertext)
	if err != nil {
		return nil, fmt.Errorf("decode ciphertext: %w", err)
	}
	derived, err := scrypt.Key([]byte(passphrase), salt, env.N, env.R, env.P, 32)
	if err != nil {
		return nil, fmt.Errorf("derive key: %w", err)
	}
	block, err := aes.NewCipher(derived)
	if err != nil {
		return nil, fmt.Errorf("init cipher: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("init gcm: %w", err)
	}
	if len(nonce) != gcm.NonceSize() {
		return nil, errors.New("invalid nonce size")
	}
	raw, err := gcm.Open(nil, nonce, ct, []byte(masterKeyFingerprintDomain))
	if err != nil {
		return nil, fmt.Errorf("decrypt master key: %w", err)
	}
	return raw, nil
}
