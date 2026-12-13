package subsonic

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/md5"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
)

var (
	masterKey          []byte
	masterKeyEphemeral bool
)

// InitMasterKey resolves the AES key for password storage.
func InitMasterKey(key string) error {
	if key == "" {
		gen := make([]byte, 32)
		if _, err := io.ReadFull(rand.Reader, gen); err != nil {
			return fmt.Errorf("generating ephemeral master key: %w", err)
		}
		masterKey = gen
		masterKeyEphemeral = true
		return nil
	}
	switch len(key) {
	case 16, 24, 32:
		masterKey = []byte(key)
		masterKeyEphemeral = false
		return nil
	case 64:
		decoded, err := hex.DecodeString(key)
		if err != nil {
			return fmt.Errorf("master key must be 16, 24, or 32 bytes (or 64 hex chars): %w", err)
		}
		masterKey = decoded
		masterKeyEphemeral = false
		return nil
	default:
		return fmt.Errorf("master key must be 16, 24, or 32 bytes long (got %d)", len(key))
	}
}

// InitOrLoadMasterKey initializes the AES master key from configuredKey if set,
// otherwise loads or auto-generates a persistent 32-byte hex key at <dataDir>/master.key.
// It only falls back to an ephemeral key if persisting to dataDir fails.
func InitOrLoadMasterKey(configuredKey, dataDir string, log *slog.Logger) error {
	if configuredKey != "" {
		return InitMasterKey(configuredKey)
	}
	if dataDir == "" {
		return InitMasterKey("")
	}

	keyPath := filepath.Join(dataDir, "master.key")
	raw, err := os.ReadFile(keyPath)
	if err == nil {
		trimmed := strings.TrimSpace(string(raw))
		if trimmed != "" {
			return InitMasterKey(trimmed)
		}
	} else if !os.IsNotExist(err) {
		if log != nil {
			log.Warn("failed to read persistent master key; falling back to ephemeral key", "path", keyPath, "error", err)
		}
		return InitMasterKey("")
	}

	gen := make([]byte, 32)
	if _, err := io.ReadFull(rand.Reader, gen); err != nil {
		return fmt.Errorf("generating persistent master key: %w", err)
	}
	hexKey := hex.EncodeToString(gen)

	if err := writeMasterKeyAtomic(dataDir, keyPath, hexKey); err != nil {
		if log != nil {
			log.Warn("failed to persist master key; falling back to ephemeral key", "path", keyPath, "error", err)
		}
		return InitMasterKey("")
	}
	if err := InitMasterKey(hexKey); err != nil {
		return err
	}
	if log != nil {
		log.Info("generated persistent master key", "path", keyPath)
	}
	return nil
}

func writeMasterKeyAtomic(dataDir, keyPath, hexKey string) error {
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dataDir, "master.key.*.tmp")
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
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.WriteString(hexKey + "\n"); err != nil {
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
	if err := os.Rename(tmpPath, keyPath); err != nil {
		return err
	}
	cleanup = false
	return nil
}

// MasterKeyEphemeral reports whether the active key is a per-boot random one.
func MasterKeyEphemeral() bool {
	return masterKeyEphemeral
}

// MasterKey returns the active AES key.
func MasterKey() []byte {
	return masterKey
}

// EncryptPassword encrypts a plaintext password using AES-GCM.
func EncryptPassword(plaintext string) (string, error) {
	block, err := aes.NewCipher(masterKey)
	if err != nil {
		return "", err
	}

	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}

	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", err
	}

	ciphertext := gcm.Seal(nil, nonce, []byte(plaintext), nil)
	return base64.StdEncoding.EncodeToString(append(nonce, ciphertext...)), nil
}

// DecryptPassword decrypts the base64 string back to plaintext.
func DecryptPassword(encoded string) (string, error) {
	data, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return "", err
	}

	block, err := aes.NewCipher(masterKey)
	if err != nil {
		return "", err
	}

	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}

	nonceSize := gcm.NonceSize()
	if len(data) < nonceSize {
		return "", errors.New("ciphertext too short")
	}

	nonce, ciphertext := data[:nonceSize], data[nonceSize:]
	plaintext, err := gcm.Open(nil, nonce, ciphertext, nil)
	if err != nil {
		return "", err
	}

	return string(plaintext), nil
}

// DecodePasswordInput decodes a password in the client wire format: clear text, or hex-encoded behind the `enc:` prefix.
func DecodePasswordInput(input string) (string, error) {
	if strings.HasPrefix(input, "enc:") {
		decoded, err := hex.DecodeString(strings.TrimPrefix(input, "enc:"))
		if err != nil {
			return "", err
		}
		return string(decoded), nil
	}
	return input, nil
}

// ValidateCredentials checks if the provided request params match the stored encrypted password.
func ValidateCredentials(storedEncryptedPassword string, params *Params) bool {

	plaintext, err := DecryptPassword(storedEncryptedPassword)
	if err != nil {
		return false
	}

	if params.Token != "" && params.Salt != "" {
		hasher := md5.New()
		_, _ = io.WriteString(hasher, plaintext)
		_, _ = io.WriteString(hasher, params.Salt)
		expectedToken := hex.EncodeToString(hasher.Sum(nil))

		return subtle.ConstantTimeCompare([]byte(params.Token), []byte(expectedToken)) == 1
	}

	inputPass := params.Password

	if strings.HasPrefix(inputPass, "enc:") {
		hexStr := strings.TrimPrefix(inputPass, "enc:")
		var decodedBytes []byte
		decodedBytes, err = hex.DecodeString(hexStr)
		if err == nil {
			inputPass = string(decodedBytes)
		}
	}

	return subtle.ConstantTimeCompare([]byte(inputPass), []byte(plaintext)) == 1
}

// HashAPIKey generates a hash for an API key using SHA-256.
func HashAPIKey(apiKey string) string {
	hasher := sha256.New()
	hasher.Write([]byte(apiKey))
	return hex.EncodeToString(hasher.Sum(nil))
}
