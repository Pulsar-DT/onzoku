package server

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/pulsar-dt/onzoku/internal/db"
	"github.com/pulsar-dt/onzoku/internal/transcode"
)

var v135Profile = &transcode.Profile{ID: "mp3-320", Format: "mp3", BitRate: 320}

func TestTranscodeParamsRoundTrip(t *testing.T) {
	tok, err := MintTranscodeParams("user-1", "track-1", "song", v135Profile)
	if err != nil {
		t.Fatal(err)
	}
	claim, err := ParseTranscodeParams(tok)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if claim.UserID != "user-1" || claim.MediaID != "track-1" || claim.MediaType != "song" {
		t.Fatalf("media claim: %+v", claim)
	}
	if claim.ProfileID != "mp3-320" || claim.Format != "mp3" || claim.BitRate != 320 {
		t.Fatalf("profile claim: %+v", claim)
	}
	exp := time.Unix(claim.Exp, 0)
	if d := time.Until(exp); d < 14*time.Minute || d > 16*time.Minute {
		t.Fatalf("exp not ~now+15m: %v", d)
	}
}

func TestTranscodeParamsPodcastMedia(t *testing.T) {
	tok, err := MintTranscodeParams("user-1", "ep-1", "podcast", v135Profile)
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
	tok, err := mintTranscodeParamsAt("user-1", "track-1", "song", v135Profile,
		time.Now().Add(-transcodeParamsTTL-time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ParseTranscodeParams(tok); err == nil {
		t.Fatal("expired token accepted")
	} else if !strings.Contains(err.Error(), "expired") {
		t.Fatalf("want expired, got: %v", err)
	}
	tok, err = mintTranscodeParamsAt("user-1", "track-1", "song", v135Profile,
		time.Now().Add(-14*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ParseTranscodeParams(tok); err != nil {
		t.Fatalf("fresh token rejected: %v", err)
	}
}

func TestTranscodeParamsTampered(t *testing.T) {
	tok, err := MintTranscodeParams("user-1", "track-1", "song", v135Profile)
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
	uid, apiKey, _ := seedLibraryUser(t, srv, "v135", true)
	q := "v=1.16.1&c=onzoku-test&f=json&apiKey=" + url.QueryEscape(apiKey)

	code, body := statusGetV135(t, srv, "/rest/getTranscodeStream?"+q)
	if code != http.StatusBadRequest || !strings.Contains(body, "malformed") {
		t.Fatalf("missing token: code=%d body=%q", code, body)
	}

	code, body = statusGetV135(t, srv, "/rest/getTranscodeStream?"+q+"&transcodeParams=garbage")
	if code != http.StatusBadRequest || !strings.Contains(body, "transcodeParams") {
		t.Fatalf("garbage token: code=%d body=%q", code, body)
	}

	expired, err := mintTranscodeParamsAt(uid, "whatever", "song", v135Profile,
		time.Now().Add(-transcodeParamsTTL-time.Second))
	if err != nil {
		t.Fatal(err)
	}
	code, body = statusGetV135(t, srv, "/rest/getTranscodeStream?"+q+"&transcodeParams="+url.QueryEscape(expired))
	if code != http.StatusGone || !strings.Contains(body, "expired") {
		t.Fatalf("expired token: code=%d body=%q", code, body)
	}

	// Token bound to another user or missing userId must be rejected with 403.
	otherTok, err := MintTranscodeParams("other-user", "ep-42", "podcast", v135Profile)
	if err != nil {
		t.Fatal(err)
	}
	code, body = statusGetV135(t, srv, "/rest/getTranscodeStream?"+q+"&transcodeParams="+url.QueryEscape(otherTok))
	if code != http.StatusForbidden || !strings.Contains(body, "user mismatch") {
		t.Fatalf("other user token: code=%d body=%q", code, body)
	}

	unboundTok, err := MintTranscodeParams("", "ep-42", "podcast", v135Profile)
	if err != nil {
		t.Fatal(err)
	}
	code, body = statusGetV135(t, srv, "/rest/getTranscodeStream?"+q+"&transcodeParams="+url.QueryEscape(unboundTok))
	if code != http.StatusForbidden || !strings.Contains(body, "user mismatch") {
		t.Fatalf("unbound token: code=%d body=%q", code, body)
	}

	tok, err := MintTranscodeParams(uid, "ep-42", "podcast", v135Profile)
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

func makeFakeFFmpeg(t *testing.T, payload string) string {
	t.Helper()
	script := filepath.Join(t.TempDir(), "fake-ffmpeg.sh")
	content := "#!/bin/sh\nprintf '%s' '" + payload + "'\n"
	if err := os.WriteFile(script, []byte(content), 0o755); err != nil {
		t.Fatalf("write fake ffmpeg: %v", err)
	}
	return script
}

func TestServeTranscodedLiveDisablesRangeAndCachedSupportsRange(t *testing.T) {
	srv := newTestServer(t)
	payload := strings.Repeat("OggS-audio-frame-", 64)
	fakeFFmpeg := makeFakeFFmpeg(t, payload)
	cacheDir := t.TempDir()
	srv.transcoder = newTranscoder(fakeFFmpeg, cacheDir, 64, 4, srv.log)

	track := &db.TrackModel{
		ID:       "track-live-1",
		Path:     filepath.Join(t.TempDir(), "song.flac"),
		Duration: 180,
		BitRate:  1000,
		Suffix:   "flac",
	}
	profile := &transcode.Profile{ID: "opus-128", Format: "opus", BitRate: 128}

	// 1. Live uncached transcode with an incoming Range header must return 200 OK
	// and Accept-Ranges: none (no synthetic 206).
	req := httptest.NewRequest(http.MethodGet, "http://localhost/rest/stream", nil)
	req.Form = url.Values{}
	req.Header.Set("Range", "bytes=10-50")
	w := httptest.NewRecorder()
	if err := srv.serveTranscoded(w, req, track, profile); err != nil {
		t.Fatalf("serveTranscoded live: %v", err)
	}
	if w.Code != http.StatusOK {
		t.Fatalf("live status = %d, want 200", w.Code)
	}
	if got := w.Header().Get("Accept-Ranges"); got != "none" {
		t.Fatalf("live Accept-Ranges = %q, want %q", got, "none")
	}
	if got := w.Header().Get("Content-Range"); got != "" {
		t.Fatalf("live Content-Range = %q, want empty", got)
	}
	if w.Body.String() != payload {
		t.Fatalf("live body len = %d, want %d", w.Body.Len(), len(payload))
	}

	// 2. Subsequent request hits the completed cache file and supports Range / 206.
	req2 := httptest.NewRequest(http.MethodGet, "http://localhost/rest/stream", nil)
	req2.Form = url.Values{}
	req2.Header.Set("Range", "bytes=0-15")
	w2 := httptest.NewRecorder()
	if err := srv.serveTranscoded(w2, req2, track, profile); err != nil {
		t.Fatalf("serveTranscoded cached: %v", err)
	}
	if w2.Code != http.StatusPartialContent {
		t.Fatalf("cached status = %d, want 206", w2.Code)
	}
	if got := w2.Header().Get("Accept-Ranges"); got != "bytes" {
		t.Fatalf("cached Accept-Ranges = %q, want %q", got, "bytes")
	}
	if !strings.HasPrefix(w2.Header().Get("Content-Range"), "bytes 0-15/") {
		t.Fatalf("cached Content-Range = %q, want prefix bytes 0-15/", w2.Header().Get("Content-Range"))
	}
	if !bytes.Equal(w2.Body.Bytes(), []byte(payload[:16])) {
		t.Fatalf("cached range body = %q, want %q", w2.Body.String(), payload[:16])
	}
}

func TestServeTranscodedInFlightContentionFallsBackUncached(t *testing.T) {
	srv := newTestServer(t)
	payload := "uncached-fallback-stream-bytes"
	fakeFFmpeg := makeFakeFFmpeg(t, payload)
	cacheDir := t.TempDir()
	srv.transcoder = newTranscoder(fakeFFmpeg, cacheDir, 64, 4, srv.log)
	srv.transcoder.inFlightWait = 80 * time.Millisecond

	track := &db.TrackModel{
		ID:       "track-stalled-1",
		Path:     filepath.Join(t.TempDir(), "song.flac"),
		Duration: 180,
		BitRate:  1000,
		Suffix:   "flac",
	}
	profile := &transcode.Profile{ID: "opus-128", Format: "opus", BitRate: 128}
	_, _, suffix, _ := transcode.ContainerFor(profile.Format)
	cachePath := filepath.Join(cacheDir, entryName(track.ID, 0, profile.ID, suffix))

	// Simulate an earlier stalled client holding the singleflight key indefinitely.
	_, started := srv.transcoder.beginKey(cachePath)
	if !started {
		t.Fatal("expected to acquire in-flight key")
	}
	defer srv.transcoder.finishKey(cachePath)

	start := time.Now()
	req := httptest.NewRequest(http.MethodGet, "http://localhost/rest/stream", nil)
	req.Form = url.Values{}
	w := httptest.NewRecorder()
	if err := srv.serveTranscoded(w, req, track, profile); err != nil {
		t.Fatalf("serveTranscoded fallback: %v", err)
	}
	elapsed := time.Since(start)
	if elapsed > 2*time.Second {
		t.Fatalf("serveTranscoded blocked for %v, expected bounded fallback", elapsed)
	}
	if w.Code != http.StatusOK {
		t.Fatalf("fallback status = %d, want 200", w.Code)
	}
	if got := w.Header().Get("Accept-Ranges"); got != "none" {
		t.Fatalf("fallback Accept-Ranges = %q, want none", got)
	}
	if w.Body.String() != payload {
		t.Fatalf("fallback body = %q, want %q", w.Body.String(), payload)
	}
	if _, err := os.Stat(cachePath); !os.IsNotExist(err) {
		t.Fatalf("fallback unexpectedly created cache file %s (err=%v)", cachePath, err)
	}
}

func TestFFmpegArgsLowLatencyFlags(t *testing.T) {
	hasFlagPair := func(args []string, flag, val string) bool {
		for i := 0; i+1 < len(args); i++ {
			if args[i] == flag && args[i+1] == val {
				return true
			}
		}
		return false
	}

	for _, format := range []string{"opus", "ogg", "aac", "mp3", "flac"} {
		args := ffmpegArgs("/music/a.flac", format+"-128", format, 128, "flac", 0)
		if !hasFlagPair(args, "-flush_packets", "1") {
			t.Errorf("format %s missing -flush_packets 1: %v", format, args)
		}
		if !hasFlagPair(args, "-map_metadata", "0") {
			t.Errorf("format %s missing -map_metadata 0: %v", format, args)
		}
		switch format {
		case "opus", "ogg":
			if !hasFlagPair(args, "-page_duration", "100000") {
				t.Errorf("format %s missing -page_duration 100000: %v", format, args)
			}
		case "aac":
			if !hasFlagPair(args, "-movflags", "frag_keyframe+empty_moov+default_base_moof") {
				t.Errorf("format %s missing fragmented movflags: %v", format, args)
			}
			if !hasFlagPair(args, "-frag_duration", "1000000") {
				t.Errorf("format %s missing -frag_duration 1000000: %v", format, args)
			}
		default:
			if slices.Contains(args, "-page_duration") {
				t.Errorf("format %s unexpectedly has -page_duration: %v", format, args)
			}
			if slices.Contains(args, "-frag_duration") {
				t.Errorf("format %s unexpectedly has -frag_duration: %v", format, args)
			}
		}
	}
}

func TestParseFederatedTrackIDPathTraversalRejected(t *testing.T) {
	bad := []string{
		"fed:sess:../../etc/passwd",
		"fed:../sess:track1",
		"fed:sess:a/b",
		"fed:sess:a\\b",
		"fed:a/b:track1",
		"fed:a\\b:track1",
		"fed:sess:track\x00evil",
		"fed:sess\x00:track1",
		"fed:sess:..track",
		"fed::track1",
		"fed:sess:",
		"notfed:sess:track1",
	}
	for _, id := range bad {
		if sid, tid, ok := parseFederatedTrackID(id); ok {
			t.Errorf("parseFederatedTrackID(%q) unexpectedly accepted: sid=%q tid=%q", id, sid, tid)
		}
	}
	if sid, tid, ok := parseFederatedTrackID("fed:sess-123:track_456"); !ok || sid != "sess-123" || tid != "track_456" {
		t.Errorf("valid federated id failed: sid=%q tid=%q ok=%v", sid, tid, ok)
	}

	// Verify entryName never interpolates raw trackID / traversal characters and stays inside cache dir.
	dir := t.TempDir()
	tc := newTranscoder("ffmpeg", dir, 64, 2, nil)
	name := entryName("../../etc/passwd", 12345, "opus-128", ".ogg")
	if strings.Contains(name, "..") || strings.ContainsAny(name, "/\\") {
		t.Fatalf("entryName leaked traversal characters: %q", name)
	}
	p, err := tc.cachePathFor("../../etc/passwd", 12345, "opus-128", ".ogg")
	if err != nil {
		t.Fatalf("cachePathFor: %v", err)
	}
	if filepath.Dir(p) != filepath.Clean(dir) {
		t.Fatalf("cachePathFor escaped dir: got %q, want under %q", p, dir)
	}
}

func TestServeTranscodedHeadMissAndSafariRangeProbe(t *testing.T) {
	srv := newTestServer(t)
	payload := strings.Repeat("OggS-safari-probe-", 32)
	fakeFFmpeg := makeFakeFFmpeg(t, payload)
	cacheDir := t.TempDir()
	srv.transcoder = newTranscoder(fakeFFmpeg, cacheDir, 64, 4, srv.log)

	track := &db.TrackModel{
		ID:       "track-safari-1",
		Path:     filepath.Join(t.TempDir(), "song.flac"),
		Duration: 180,
		BitRate:  1000,
		Suffix:   "flac",
	}
	profile := &transcode.Profile{ID: "opus-128", Format: "opus", BitRate: 128}

	// 1. HEAD on cache miss returns 200 OK with Accept-Ranges: none and does not populate cache.
	headReq := httptest.NewRequest(http.MethodHead, "http://localhost/rest/stream", nil)
	headReq.Form = url.Values{}
	headW := httptest.NewRecorder()
	if err := srv.serveTranscoded(headW, headReq, track, profile); err != nil {
		t.Fatalf("serveTranscoded HEAD: %v", err)
	}
	if headW.Code != http.StatusOK || headW.Header().Get("Accept-Ranges") != "none" || headW.Body.Len() != 0 {
		t.Fatalf("HEAD miss: code=%d accept-ranges=%q bodyLen=%d", headW.Code, headW.Header().Get("Accept-Ranges"), headW.Body.Len())
	}

	// 2. Safari Range: bytes=0-1 probe completes cacheable transcode and returns 206 Partial Content.
	probeReq := httptest.NewRequest(http.MethodGet, "http://localhost/rest/stream", nil)
	probeReq.Form = url.Values{}
	probeReq.Header.Set("Range", "bytes=0-1")
	probeW := httptest.NewRecorder()
	if err := srv.serveTranscoded(probeW, probeReq, track, profile); err != nil {
		t.Fatalf("serveTranscoded Safari probe: %v", err)
	}
	if probeW.Code != http.StatusPartialContent {
		t.Fatalf("Safari probe status = %d, want 206", probeW.Code)
	}
	if probeW.Body.String() != payload[:2] {
		t.Fatalf("Safari probe body = %q, want %q", probeW.Body.String(), payload[:2])
	}
}

func TestAACTranscodeLinearPipeAndCache(t *testing.T) {
	ffmpegPath, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not installed")
	}

	tmpDir := t.TempDir()
	srcFlac := filepath.Join(tmpDir, "source.flac")

	// 180s is long enough that an unfragmented audio-only MP4 produces a >32 KiB
	// single moof box, which triggers backward-seek failures in linear demuxers
	// (ffmpeg/libmpv) if -frag_duration is missing.
	gen := exec.Command(ffmpegPath,
		"-hide_banner", "-loglevel", "error",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=180",
		"-f", "flac", srcFlac,
	)
	if out, err := gen.CombinedOutput(); err != nil {
		t.Fatalf("generate test flac: %v (%s)", err, string(out))
	}

	cacheDir := filepath.Join(tmpDir, "cache")
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		t.Fatalf("mkdir cache: %v", err)
	}
	tc := newTranscoder(ffmpegPath, cacheDir, 64, 2, nil)
	profile := &transcode.Profile{ID: "aac-96", Format: "aac", BitRate: 96}
	_, _, suffix, _ := transcode.ContainerFor(profile.Format)
	cachePath, err := tc.cachePathFor("aac-linear-track", 1, profile.ID, suffix)
	if err != nil {
		t.Fatalf("cachePathFor: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	// Pipe encoder output directly into a non-seekable ffmpeg linear consumer.
	pr, pw := io.Pipe()
	dec := exec.CommandContext(ctx, ffmpegPath,
		"-hide_banner", "-v", "warning",
		"-i", "pipe:0",
		"-f", "null", "-",
	)
	dec.Stdin = pr
	var decStderr bytes.Buffer
	dec.Stderr = &decStderr
	if err := dec.Start(); err != nil {
		t.Fatalf("start linear decoder: %v", err)
	}

	encErr := tc.encode(ctx, srcFlac, profile, 0, cachePath, pw)
	_ = pw.Close()
	decErr := dec.Wait()
	_ = pr.Close()

	if encErr != nil {
		t.Fatalf("encode aac-96: %v", encErr)
	}
	if decErr != nil {
		t.Fatalf("linear pipe decode failed: %v (stderr: %s)", decErr, strings.TrimSpace(decStderr.String()))
	}
	if warnings := strings.TrimSpace(decStderr.String()); warnings != "" {
		t.Fatalf("unexpected linear pipe decoder warnings/errors: %s", warnings)
	}

	cachedBytes, err := os.ReadFile(cachePath)
	if err != nil {
		t.Fatalf("read cached m4a: %v", err)
	}
	if len(cachedBytes) == 0 {
		t.Fatal("cached m4a is empty")
	}
	if moofCount := bytes.Count(cachedBytes, []byte("moof")); moofCount < 100 {
		t.Fatalf("expected ~180 fragmented moof boxes in cached m4a, got %d", moofCount)
	}

	if ffprobePath, err := exec.LookPath("ffprobe"); err == nil {
		out, err := exec.CommandContext(ctx, ffprobePath,
			"-v", "error",
			"-select_streams", "a:0",
			"-show_entries", "stream=codec_name:format=duration",
			"-of", "default=noprint_wrappers=1",
			cachePath,
		).CombinedOutput()
		if err != nil {
			t.Fatalf("ffprobe cached m4a: %v (%s)", err, string(out))
		}
		probeStr := string(out)
		if !strings.Contains(probeStr, "codec_name=aac") {
			t.Fatalf("expected codec_name=aac in cached m4a, got: %s", probeStr)
		}
		for _, line := range strings.Split(probeStr, "\n") {
			if val, ok := strings.CutPrefix(strings.TrimSpace(line), "duration="); ok {
				dur, err := strconv.ParseFloat(val, 64)
				if err != nil || dur < 179.0 || dur > 181.0 {
					t.Fatalf("unexpected cached m4a duration=%q (parsed=%v err=%v)", val, dur, err)
				}
			}
		}
	}
}

func TestGetTranscodeStreamEnforcesUserMaxBitRate(t *testing.T) {
	srv := newTestServer(t)
	uid, apiKey, libID := seedLibraryUser(t, srv, "capped", true)
	trackID, _, _ := seedSingleTrack(t, srv, libID)
	u, err := srv.store.Users.GetUser(context.Background(), uid)
	if err != nil || u == nil {
		t.Fatalf("get user: %v", err)
	}
	u.MaxBitRate = 128
	if err := srv.store.Users.UpdateUser(context.Background(), u); err != nil {
		t.Fatalf("set user maxBitRate: %v", err)
	}
	q := "v=1.16.1&c=onzoku-test&f=json&apiKey=" + url.QueryEscape(apiKey)

	// 320 kbps profile exceeds user.MaxBitRate (128).
	highTok, err := MintTranscodeParams(uid, trackID, "song", &transcode.Profile{ID: "mp3-320", Format: "mp3", BitRate: 320})
	if err != nil {
		t.Fatal(err)
	}
	code, body := statusGetV135(t, srv, "/rest/getTranscodeStream?"+q+"&transcodeParams="+url.QueryEscape(highTok))
	if code != http.StatusForbidden || !strings.Contains(body, "bitrate") {
		t.Fatalf("high bitrate token: code=%d body=%q", code, body)
	}

	// Lossless FLAC profile (bitrate 0) is also forbidden when user.MaxBitRate > 0.
	flacTok, err := MintTranscodeParams(uid, trackID, "song", &transcode.Profile{ID: "flac", Format: "flac", BitRate: 0})
	if err != nil {
		t.Fatal(err)
	}
	code, body = statusGetV135(t, srv, "/rest/getTranscodeStream?"+q+"&transcodeParams="+url.QueryEscape(flacTok))
	if code != http.StatusForbidden || !strings.Contains(body, "bitrate") {
		t.Fatalf("lossless token under maxBitRate: code=%d body=%q", code, body)
	}
}

func TestTranscoderNilGuards(t *testing.T) {
	srv := newTestServer(t)
	srv.transcoder = nil

	track := &db.TrackModel{
		ID:      "track-nil-tc",
		Path:    filepath.Join(t.TempDir(), "song.flac"),
		BitRate: 1000,
		Suffix:  "flac",
	}
	req := httptest.NewRequest(http.MethodPost, "http://localhost/rest/getTranscodeDecision?mediaId=track-nil-tc&mediaType=song&format=mp3&maxBitRate=128", nil)
	_ = req.ParseForm()
	dec := srv.decideTranscode(req, track, nil)
	if dec.CanTranscode || dec.ErrorReason != "ffmpeg unavailable" {
		t.Fatalf("expected ffmpeg unavailable with nil transcoder, got %+v", dec)
	}

	w := httptest.NewRecorder()
	if err := srv.serveTranscoded(w, req, track, v135Profile); err == nil || !strings.Contains(err.Error(), "transcoder unavailable") {
		t.Fatalf("expected serveTranscoded error with nil transcoder, got %v", err)
	}
	if err := srv.encodeToClient(context.Background(), track, v135Profile, 0, "", "", nil, w); err == nil || !strings.Contains(err.Error(), "transcoder unavailable") {
		t.Fatalf("expected encodeToClient error with nil transcoder, got %v", err)
	}
}

func TestRadioHTTPClientsDisableProxy(t *testing.T) {
	for name, client := range map[string]*http.Client{
		"radio":      getRadioHTTPClient(),
		"radioCover": getRadioCoverHTTPClient(),
	} {
		tr, ok := client.Transport.(*http.Transport)
		if !ok || tr == nil {
			t.Fatalf("%s: expected *http.Transport", name)
		}
		if tr.Proxy != nil {
			t.Fatalf("%s: expected Proxy == nil to prevent SSRF bypass via HTTP_PROXY", name)
		}
	}
}
