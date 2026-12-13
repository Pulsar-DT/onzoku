package admin

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strconv"
	"time"

	"github.com/rapidfuge/onzoku/internal/transcode"
)

func GenerateKey() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

// ParseExpiry parses an optional RFC3339 expiry: "" → no expiry.
func ParseExpiry(s string) (time.Time, bool, error) {
	if s == "" {
		return time.Time{}, false, nil
	}
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return time.Time{}, false, InvalidParam{"expires"}
	}
	return t, true, nil
}

// ValidFormat reports whether format is a known profile format (the transcode package's muxer table).
func ValidFormat(format string) bool {
	_, _, _, ok := transcode.ContainerFor(format)
	return ok
}

func ProfileID(format string, bitRate int) string {
	if bitRate == 0 {
		return format + "-copy"
	}
	return fmt.Sprintf("%s-%s", format, strconv.Itoa(bitRate))
}
