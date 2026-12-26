package server

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/pulsar-dt/onzoku/internal/subsonic"
	"github.com/pulsar-dt/onzoku/internal/transcode"
)

const transcodeParamsTTL = 15 * time.Minute

// TranscodeParamsClaim is the signed payload of a getTranscodeStream token.
type TranscodeParamsClaim struct {
	UserID    string `json:"userId,omitempty"`
	MediaID   string `json:"mediaId"`
	MediaType string `json:"mediaType"`
	ProfileID string `json:"profileId,omitempty"`
	Format    string `json:"format,omitempty"`
	BitRate   int    `json:"bitrate,omitempty"`
	Exp       int64  `json:"exp"`
}

func transcodeParamsKey() []byte {
	h := sha256.New()
	h.Write(subsonic.MasterKey())
	h.Write([]byte("\x00onzoku:transcode-params:v1"))
	return h.Sum(nil)
}

// MintTranscodeParams signs an opaque getTranscodeStream token for the decided (user, media, profile) tuple.
func MintTranscodeParams(userID, mediaID, mediaType string, profile *transcode.Profile) (string, error) {
	return mintTranscodeParamsAt(userID, mediaID, mediaType, profile, time.Now())
}

func mintTranscodeParamsAt(userID, mediaID, mediaType string, profile *transcode.Profile, now time.Time) (string, error) {
	if mediaID == "" || (mediaType != "song" && mediaType != "podcast") {
		return "", errors.New("transcodeParams: media claim")
	}
	claim := TranscodeParamsClaim{
		UserID:    userID,
		MediaID:   mediaID,
		MediaType: mediaType,
		Exp:       now.Add(transcodeParamsTTL).Unix(),
	}
	if profile != nil {
		claim.ProfileID = profile.ID
		claim.Format = profile.Format
		claim.BitRate = profile.BitRate
	}
	raw, err := json.Marshal(claim)
	if err != nil {
		return "", err
	}
	payload := base64.RawURLEncoding.EncodeToString(raw)
	mac := hmac.New(sha256.New, transcodeParamsKey())
	mac.Write([]byte(payload))
	return payload + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil)), nil
}

// ParseTranscodeParams verifies the signature and TTL of a token and returns its claim.
func ParseTranscodeParams(tok string) (*TranscodeParamsClaim, error) {
	payload, b64mac, ok := strings.Cut(tok, ".")
	if !ok || payload == "" || b64mac == "" {
		return nil, errors.New("malformed transcodeParams")
	}
	want, err := base64.RawURLEncoding.DecodeString(b64mac)
	if err != nil {
		return nil, errors.New("malformed transcodeParams")
	}
	mac := hmac.New(sha256.New, transcodeParamsKey())
	mac.Write([]byte(payload))
	if !hmac.Equal(want, mac.Sum(nil)) {
		return nil, errors.New("transcodeParams signature mismatch")
	}
	raw, err := base64.RawURLEncoding.DecodeString(payload)
	if err != nil {
		return nil, errors.New("malformed transcodeParams")
	}
	var claim TranscodeParamsClaim
	if err := json.Unmarshal(raw, &claim); err != nil {
		return nil, errors.New("malformed transcodeParams")
	}
	if claim.MediaID == "" || (claim.MediaType != "song" && claim.MediaType != "podcast") {
		return nil, errors.New("transcodeParams claim")
	}
	if time.Now().Unix() > claim.Exp {
		return nil, errors.New("transcodeParams expired")
	}
	return &claim, nil
}
