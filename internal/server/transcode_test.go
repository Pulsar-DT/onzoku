package server

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/rapidfuge/onzoku/internal/transcode"
)

var v135Profile = &transcode.Profile{ID: "mp3-320", Format: "mp3", BitRate: 320}

func TestTranscodeParamsRoundTrip(t *testing.T) {
	tok, err := MintTranscodeParams("track-1", "song", v135Profile)
	if err != nil {
		t.Fatal(err)
	}
	claim, err := ParseTranscodeParams(tok)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if claim.MediaID != "track-1" || claim.MediaType != "song" {
		t.Fatalf("media claim: %+v", claim)
	}
	if claim.ProfileID != "mp3-320" || claim.Format != "mp3" || claim.BitRate != 320 {
		t.Fatalf("profile claim: %+v", claim)
	}
	exp := time.Unix(claim.Exp, 0)
	if d := exp.Sub(time.Now()); d < 14*time.Minute || d > 16*time.Minute {
		t.Fatalf("exp not ~now+15m: %v", d)
	}
}

func TestTranscodeParamsPodcastMedia(t *testing.T) {
	tok, err := MintTranscodeParams("ep-1", "podcast", v135Profile)
	if err != nil {
		t.Fatal(err)
	}
	claim, err := ParseTranscodeParams(tok)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if claim.MediaType != "podcast" || claim.MediaID != "ep-1" {
		t.Fatalf("podcast claim: %+v", claim)
	}
}

func TestTranscodeParamsExpired(t *testing.T) {
	tok, err := mintTranscodeParamsAt("track-1", "song", v135Profile,
		time.Now().Add(-transcodeParamsTTL-time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ParseTranscodeParams(tok); err == nil {
		t.Fatal("expired token accepted")
	} else if !strings.Contains(err.Error(), "expired") {
		t.Fatalf("want expired, got: %v", err)
	}
	tok, err = mintTranscodeParamsAt("track-1", "song", v135Profile,
		time.Now().Add(-14*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ParseTranscodeParams(tok); err != nil {
		t.Fatalf("fresh token rejected: %v", err)
	}
}

func TestTranscodeParamsTampered(t *testing.T) {
	tok, err := MintTranscodeParams("track-1", "song", v135Profile)
	if err != nil {
		t.Fatal(err)
	}
	payload, mac, _ := strings.Cut(tok, ".")
	flip := func(s string, i int) string {
		c := s[i]
		if c == 'A' {
			c = 'B'
		} else {
			c = 'A'
		}
		return s[:i] + string(c) + s[i+1:]
	}
	cases := map[string]string{
		"flipped payload":   flip(payload, 1) + "." + mac,
		"flipped signature": payload + "." + flip(mac, 1),
		"no signature":      payload,
		"empty":             "",
		"garbage":           "!!!.!!!",
		"payload only dot":  "." + mac,
	}
	for name, in := range cases {
		if _, err := ParseTranscodeParams(in); err == nil {
			t.Fatalf("%s: accepted", name)
		}
	}
}

func signClaimV135(t *testing.T, claim TranscodeParamsClaim) string {
	t.Helper()
	raw, err := json.Marshal(claim)
	if err != nil {
		t.Fatal(err)
	}
	payload := base64.RawURLEncoding.EncodeToString(raw)
	mac := hmac.New(sha256.New, transcodeParamsKey())
	mac.Write([]byte(payload))
	return payload + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func TestTranscodeParamsBadClaim(t *testing.T) {
	base := TranscodeParamsClaim{
		MediaID:   "track-1",
		MediaType: "song",
		ProfileID: "mp3-320",
		Format:    "mp3",
		BitRate:   320,
		Exp:       time.Now().Add(transcodeParamsTTL).Unix(),
	}
	bad := []struct {
		name  string
		claim TranscodeParamsClaim
	}{
		{"empty mediaId", func() TranscodeParamsClaim { c := base; c.MediaID = ""; return c }()},
		{"unknown mediaType", func() TranscodeParamsClaim { c := base; c.MediaType = "video"; return c }()},
	}
	for _, tc := range bad {
		tok := signClaimV135(t, tc.claim)
		if _, err := ParseTranscodeParams(tok); err == nil {
			t.Fatalf("%s: accepted", tc.name)
		}
	}
}

func statusGetV135(t *testing.T, srv *Server, query string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, "http://localhost/rest/"+strings.TrimPrefix(query, "/rest/"), nil)
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	srv.Router().ServeHTTP(w, req)
	return w.Code, w.Body.String()
}

func TestGetTranscodeStreamTokenErrors(t *testing.T) {
	srv := newTestServer(t)
	_, apiKey, _ := seedLibraryUser(t, srv, "v135", true)
	q := "v=1.16.1&c=onzoku-test&f=json&apiKey=" + url.QueryEscape(apiKey)

	code, body := statusGetV135(t, srv, "/rest/getTranscodeStream?"+q)
	if code != http.StatusBadRequest || !strings.Contains(body, "malformed") {
		t.Fatalf("missing token: code=%d body=%q", code, body)
	}

	code, body = statusGetV135(t, srv, "/rest/getTranscodeStream?"+q+"&transcodeParams=garbage")
	if code != http.StatusBadRequest || !strings.Contains(body, "transcodeParams") {
		t.Fatalf("garbage token: code=%d body=%q", code, body)
	}

	expired, err := mintTranscodeParamsAt("whatever", "song", v135Profile,
		time.Now().Add(-transcodeParamsTTL-time.Second))
	if err != nil {
		t.Fatal(err)
	}
	code, body = statusGetV135(t, srv, "/rest/getTranscodeStream?"+q+"&transcodeParams="+url.QueryEscape(expired))
	if code != http.StatusGone || !strings.Contains(body, "expired") {
		t.Fatalf("expired token: code=%d body=%q", code, body)
	}

	tok, err := MintTranscodeParams("ep-42", "podcast", v135Profile)
	if err != nil {
		t.Fatal(err)
	}
	code, body = statusGetV135(t, srv, "/rest/getTranscodeStream?"+q+
		"&transcodeParams="+url.QueryEscape(tok)+"&mediaId=ep-42&mediaType=song")
	if code != http.StatusBadRequest || !strings.Contains(body, "mediaType") {
		t.Fatalf("mediaType mismatch: code=%d body=%q", code, body)
	}
	code, body = statusGetV135(t, srv, "/rest/getTranscodeStream?"+q+
		"&transcodeParams="+url.QueryEscape(tok)+"&mediaId=other&mediaType=podcast")
	if code != http.StatusBadRequest || !strings.Contains(body, "mediaId") {
		t.Fatalf("mediaId mismatch: code=%d body=%q", code, body)
	}
	code, body = statusGetV135(t, srv, "/rest/getTranscodeStream?"+q+
		"&transcodeParams="+url.QueryEscape(tok)+"&mediaId=ep-42&mediaType=podcast")
	if code != http.StatusNotFound || !strings.Contains(body, "not found") {
		t.Fatalf("missing media: code=%d body=%q", code, body)
	}
}
