package subsonic

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/md5"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
)

// masterKey is the AES key for password storage, resolved once at
// startup by InitMasterKey (env $LYRA_MASTER_KEY or ephemeral).
var (
	masterKey          []byte
	masterKeyEphemeral bool
)

// InitMasterKey resolves the AES key for password storage from
// $LYRA_MASTER_KEY. Unset -> 32 random bytes for this boot only (stored
// passwords will NOT survive a restart). Set -> must be exactly 16, 24,
// or 32 bytes, otherwise a clear error. Call once at startup (and in
// tests) before the first Encrypt/Decrypt.
func InitMasterKey() error {
	keyStr := os.Getenv("LYRA_MASTER_KEY")
	if keyStr == "" {
		key := make([]byte, 32)
		if _, err := io.ReadFull(rand.Reader, key); err != nil {
			return fmt.Errorf("generating ephemeral master key: %w", err)
		}
		masterKey = key
		masterKeyEphemeral = true
		return nil
	}
	switch len(keyStr) {
	case 16, 24, 32:
		masterKey = []byte(keyStr)
		masterKeyEphemeral = false
		return nil
	default:
		return fmt.Errorf("LYRA_MASTER_KEY must be 16, 24, or 32 bytes long (got %d)", len(keyStr))
	}
}

// MasterKeyEphemeral reports whether the active key is a per-boot random
// one (i.e. LYRA_MASTER_KEY was unset).
func MasterKeyEphemeral() bool {
	return masterKeyEphemeral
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

// ValidateCredentials checks if the provided request params match the stored encrypted password.
func ValidateCredentials(storedEncryptedPassword string, params *Params) bool {

	plaintext, err := DecryptPassword(storedEncryptedPassword)
	if err != nil {
		return false
	}

	// Token auth
	if params.Token != "" && params.Salt != "" {
		hasher := md5.New()
		_, _ = io.WriteString(hasher, plaintext)
		_, _ = io.WriteString(hasher, params.Salt)
		expectedToken := hex.EncodeToString(hasher.Sum(nil))

		return params.Token == expectedToken
	}

	// Password auth
	inputPass := params.Password

	if strings.HasPrefix(inputPass, "enc:") {
		hexStr := strings.TrimPrefix(inputPass, "enc:")
		var decodedBytes []byte
		decodedBytes, err = hex.DecodeString(hexStr)
		if err == nil {
			inputPass = string(decodedBytes)
		}
	}

	return inputPass == plaintext
}

// HashAPIKey generates a hash for an API key using SHA-256.
func HashAPIKey(apiKey string) string {
	hasher := sha256.New()
	hasher.Write([]byte(apiKey))
	return hex.EncodeToString(hasher.Sum(nil))
}
