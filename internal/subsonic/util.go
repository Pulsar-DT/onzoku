package subsonic

import (
	"crypto/rand"
	"encoding/hex"
)

// GenerateID creates a random hex string for use as a database ID.
func GenerateID() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return ""
	}
	return hex.EncodeToString(b)
}
