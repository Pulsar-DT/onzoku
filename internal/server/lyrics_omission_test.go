package server

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pulsar-dt/onzoku/internal/db"
	"github.com/pulsar-dt/onzoku/internal/types"
)

func TestLyricsEndpointsFetchStoredLyricsWhenOmittedFromTrackCols(t *testing.T) {
	ctx := context.Background()
	srv := newTestServer(t)

	adminID, adminKey, libID := seedLibraryUser(t, srv, "lyricomitadmin", true)

	musicDir := t.TempDir()
	audioPath := filepath.Join(musicDir, "01 - Embedded Only.flac")
	if err := os.WriteFile(audioPath, []byte("fake audio"), 0o644); err != nil {
		t.Fatal(err)
	}

	const embeddedLRC = "[00:01.00] Embedded verse one\n[00:05.00] Embedded chorus two"
	embeddedJSON, _ := json.Marshal([]storedLyricEntry{{
		Source: "embedded",
		Text:   embeddedLRC,
	}})

	now := sql.NullTime{Time: time.Now().UTC(), Valid: true}
	const trackID = "tr-embedded-lyrics"
	if err := srv.store.Tracks.CreateTrack(ctx, &db.TrackModel{
		ID:        trackID,
		LibraryID: sql.NullInt64{Int64: int64(libID), Valid: true},
		FolderID:  "fld-1",
		Path:      audioPath,
		Size:      10,
		Suffix:    "flac",
		Duration:  120,
		Title:     "Embedded Only",
		Album:     "Embedded Album",
		Artist:    "Embedded Artist",
		Lyrics:    embeddedJSON,
		CreatedAt: now,
		UpdatedAt: now,
	}); err != nil {
		t.Fatalf("CreateTrack: %v", err)
	}

	// Confirm GetTrack itself omits Lyrics.
	gotTrack, err := srv.store.Tracks.GetTrack(ctx, adminID, trackID)
	if err != nil || gotTrack == nil {
		t.Fatalf("GetTrack: %v", err)
	}
	if len(gotTrack.Lyrics) != 0 {
		t.Fatalf("expected GetTrack to omit Lyrics, got %q", string(gotTrack.Lyrics))
	}

	// Disable external providers so only stored DB lyrics can satisfy requests.
	srv.lyricProv = newTestLyricsProvider("http://127.0.0.1:1", t.TempDir())

	authQ := "apiKey=" + url.QueryEscape(adminKey) + "&v=1.16.1&c=test&f=json"
	doReq := func(method, target string, body []byte, contentType string) *httptest.ResponseRecorder {
		var r *http.Request
		if body != nil {
			r = httptest.NewRequest(method, target, bytes.NewReader(body))
		} else {
			r = httptest.NewRequest(method, target, nil)
		}
		if contentType != "" {
			r.Header.Set("Content-Type", contentType)
		}
		w := httptest.NewRecorder()
		srv.Router().ServeHTTP(w, r)
		return w
	}

	// 1. getLyricsBySongId.view returns full embedded lyrics.
	w := doReq(http.MethodGet, "/rest/getLyricsBySongId.view?id="+trackID+"&"+authQ, nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("getLyricsBySongId = %d %s", w.Code, w.Body.String())
	}
	var byIDResp struct {
		SubsonicResponse struct {
			LyricsList struct {
				StructuredLyrics []types.StructuredLyrics `json:"structuredLyrics"`
			} `json:"lyricsList"`
		} `json:"subsonic-response"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &byIDResp); err != nil {
		t.Fatalf("decode getLyricsBySongId: %v", err)
	}
	if len(byIDResp.SubsonicResponse.LyricsList.StructuredLyrics) != 1 ||
		len(byIDResp.SubsonicResponse.LyricsList.StructuredLyrics[0].Line) != 2 ||
		byIDResp.SubsonicResponse.LyricsList.StructuredLyrics[0].Line[0].Value != "Embedded verse one" {
		t.Fatalf("unexpected getLyricsBySongId response: %s", w.Body.String())
	}

	// 2. getLyrics.view (artist + title) returns full embedded lyrics.
	w = doReq(http.MethodGet, "/rest/getLyrics.view?artist="+url.QueryEscape("Embedded Artist")+"&title="+url.QueryEscape("Embedded Only")+"&"+authQ, nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("getLyrics = %d %s", w.Code, w.Body.String())
	}
	var legacyResp struct {
		SubsonicResponse struct {
			Lyrics *types.Lyrics `json:"lyrics"`
		} `json:"subsonic-response"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &legacyResp); err != nil {
		t.Fatalf("decode getLyrics: %v", err)
	}
	if legacyResp.SubsonicResponse.Lyrics == nil || !strings.Contains(legacyResp.SubsonicResponse.Lyrics.Value, "Embedded chorus two") {
		t.Fatalf("unexpected getLyrics response: %s", w.Body.String())
	}

	// 3. /rest/onzoku/lyrics/raw returns stored embedded lyrics.
	w = doReq(http.MethodGet, "/rest/onzoku/lyrics/raw?id="+trackID+"&"+authQ, nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("lyrics/raw = %d %s", w.Code, w.Body.String())
	}
	var rawResp onzokuRawLyricsResponse
	if err := json.Unmarshal(w.Body.Bytes(), &rawResp); err != nil {
		t.Fatalf("decode lyrics/raw: %v", err)
	}
	if rawResp.Source != "stored:embedded" || !strings.Contains(rawResp.LRC, "Embedded verse one") {
		t.Fatalf("unexpected lyrics/raw response: %+v", rawResp)
	}

	// 4. Saving a sidecar and then deleting it preserves the embedded lyrics entry in DB.
	saveBody, _ := json.Marshal(map[string]string{
		"id":  trackID,
		"lrc": "[00:02.00] Sidecar override\n",
	})
	w = doReq(http.MethodPost, "/rest/onzoku/lyrics/save?"+authQ, saveBody, "application/json")
	if w.Code != http.StatusOK {
		t.Fatalf("lyrics/save add = %d %s", w.Code, w.Body.String())
	}
	delBody, _ := json.Marshal(map[string]string{
		"id":  trackID,
		"lrc": "",
	})
	w = doReq(http.MethodPost, "/rest/onzoku/lyrics/save?"+authQ, delBody, "application/json")
	if w.Code != http.StatusOK {
		t.Fatalf("lyrics/save remove = %d %s", w.Code, w.Body.String())
	}
	var afterDel onzokuRawLyricsResponse
	if err := json.Unmarshal(w.Body.Bytes(), &afterDel); err != nil {
		t.Fatalf("decode afterDel: %v", err)
	}
	if afterDel.Source != "stored:embedded" || !strings.Contains(afterDel.LRC, "Embedded verse one") {
		t.Fatalf("expected embedded lyrics to survive sidecar add+delete, got: %+v", afterDel)
	}
}
