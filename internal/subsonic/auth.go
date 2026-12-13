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
	default:
		return fmt.Errorf("master key must be 16, 24, or 32 bytes long (got %d)", len(key))
	}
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
