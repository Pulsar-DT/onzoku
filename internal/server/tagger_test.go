package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pulsar-dt/onzoku/internal/subsonic"
	"github.com/pulsar-dt/onzoku/internal/tagger"
)

type fakeTaggerRunner struct {
	identifyResp []byte
	applyResp    []byte
}

func (f *fakeTaggerRunner) Run(_ context.Context, _ string, args []string, _ []byte) ([]byte, []byte, error) {
	if len(args) >= 2 {
		switch args[1] {
		case "identify":
			return f.identifyResp, nil, nil
		case "apply":
			return f.applyResp, nil, nil
		}
	}
	return []byte("2.0.0\n"), nil, nil
}

func callTaggerJSON(t *testing.T, srv *Server, method, endpoint, apiKey string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var reader *bytes.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal body: %v", err)
		}
		reader = bytes.NewReader(raw)
	} else {
		reader = bytes.NewReader(nil)
	}
	sep := "?"
	if strings.Contains(endpoint, "?") {
		sep = "&"
	}
	url := "http://localhost/rest/onzoku/tagger/" + endpoint + sep + testQS + "&apiKey=" + apiKey
	req, err := http.NewRequest(method, url, reader)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	srv.Router().ServeHTTP(w, req)
	return w
}

func TestTaggerPermissions(t *testing.T) {
	srv := newTestServer(t)
	_, regularKey, libID := seedLibraryUser(t, srv, "regular", false)

	// Non-admin can read tagger status (scoped to their accessible libraries).
	wStatus := callTaggerJSON(t, srv, http.MethodGet, "status", regularKey, nil)
	if wStatus.Code != http.StatusOK {
		t.Fatalf("non-admin GET /tagger/status code = %d, body = %s", wStatus.Code, wStatus.Body.String())
	}
	var statusResp struct {
		Libraries []taggerLibraryInfo `json:"libraries"`
	}
	if err := json.Unmarshal(wStatus.Body.Bytes(), &statusResp); err != nil {
		t.Fatalf("decode status: %v", err)
	}
	if len(statusResp.Libraries) != 1 || statusResp.Libraries[0].ID != libID {
		t.Fatalf("non-admin status libraries = %+v, want only lib %d", statusResp.Libraries, libID)
	}

	// Server-wide install/uninstall/config/previewPath remain admin-only.
	adminOnly := []struct {
		endpoint string
		body     any
	}{
		{"config", tagger.Config{Enabled: true}},
		{"install", nil},
		{"uninstall", nil},
		{"previewPath", map[string]string{"template": "$artist/$title"}},
	}
	for _, tc := range adminOnly {
		w := callTaggerJSON(t, srv, http.MethodPost, tc.endpoint, regularKey, tc.body)
		env := decodeSubsonic(t, w.Body.Bytes())
		if env.Status != "failed" || env.Error == nil || env.Error.Code != subsonic.ErrForbidden {
			t.Fatalf("non-admin POST /tagger/%s = %+v, want Subsonic ErrForbidden (%d)", tc.endpoint, env, subsonic.ErrForbidden)
		}
	}
}

func TestTaggerAdminLifecycle(t *testing.T) {
	srv := newTestServer(t)
	_, adminKey, libID := seedLibraryUser(t, srv, "tagadmin", true)

	lib, err := srv.store.Core.GetLibrary(context.Background(), libID)
	if err != nil || lib == nil {
		t.Fatalf("get library: %v", err)
	}

	// 1. GET /rest/onzoku/tagger/status
	w := callTaggerJSON(t, srv, http.MethodGet, "status", adminKey, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("GET status code = %d, body = %s", w.Code, w.Body.String())
	}
	var statusResp struct {
		Status    tagger.Status           `json:"status"`
		Presets   []tagger.TemplatePreset `json:"presets"`
		Libraries []taggerLibraryInfo     `json:"libraries"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &statusResp); err != nil {
		t.Fatalf("decode status: %v", err)
	}
	if len(statusResp.Presets) == 0 {
		t.Fatalf("expected non-empty presets")
	}
	if len(statusResp.Libraries) == 0 {
		t.Fatalf("expected at least one library in status response")
	}

	// 2. POST /rest/onzoku/tagger/config
	w = callTaggerJSON(t, srv, http.MethodPost, "config", adminKey, tagger.Config{
		Enabled:            true,
		AutoApplyThreshold: 0.85,
		ReviewAll:          true,
		PathTemplate:       "$albumartist/$year - $album/$track - $title",
		FetchArt:           true,
		UseAcoustID:        false,
		OrganizeFiles:      true,
	})
	if w.Code != http.StatusOK {
		t.Fatalf("POST config code = %d, body = %s", w.Code, w.Body.String())
	}
	var cfgResp struct {
		OK     bool          `json:"ok"`
		Config tagger.Config `json:"config"`
		Status tagger.Status `json:"status"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &cfgResp); err != nil {
		t.Fatalf("decode config resp: %v", err)
	}
	if !cfgResp.OK || !cfgResp.Config.Enabled || cfgResp.Config.AutoApplyThreshold != 0.85 || !cfgResp.Config.ReviewAll {
		t.Fatalf("unexpected config response: %+v", cfgResp)
	}
	if !cfgResp.Status.Config.Enabled {
		t.Fatalf("expected status.config.enabled to be true")
	}

	// 3. POST /rest/onzoku/tagger/previewPath (JSON body)
	tmpl := "$albumartist/$year - $album/$track - $title"
	w = callTaggerJSON(t, srv, http.MethodPost, "previewPath", adminKey, map[string]string{
		"template": tmpl,
	})
	if w.Code != http.StatusOK {
		t.Fatalf("POST previewPath code = %d, body = %s", w.Code, w.Body.String())
	}
	var previewResp struct {
		Template string   `json:"template"`
		Samples  []string `json:"samples"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &previewResp); err != nil {
		t.Fatalf("decode previewPath resp: %v", err)
	}
	if previewResp.Template != tmpl || len(previewResp.Samples) == 0 {
		t.Fatalf("unexpected previewPath response: %+v", previewResp)
	}
	if !strings.Contains(previewResp.Samples[0], "Daft Punk/2001 - Discovery/01 - One More Time.flac") {
		t.Fatalf("unexpected preview sample: %q", previewResp.Samples[0])
	}

	// 4. GET /rest/onzoku/tagger/queue (initially empty)
	w = callTaggerJSON(t, srv, http.MethodGet, "queue", adminKey, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("GET queue code = %d, body = %s", w.Code, w.Body.String())
	}
	var queueResp struct {
		Items []tagger.QueueItem `json:"items"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &queueResp); err != nil {
		t.Fatalf("decode queue resp: %v", err)
	}
	if len(queueResp.Items) != 0 {
		t.Fatalf("expected empty queue, got %d items", len(queueResp.Items))
	}

	// 5. POST /rest/onzoku/tagger/identify with fake runner
	if err := os.MkdirAll(filepath.Dir(srv.tagger.VenvPython()), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(srv.tagger.VenvPython(), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	albumDir := filepath.Join(lib.Path, "TestAlbum")
	if err := os.MkdirAll(albumDir, 0o755); err != nil {
		t.Fatal(err)
	}
	audioFile := filepath.Join(albumDir, "01.flac")
	if err := os.WriteFile(audioFile, []byte("fake-audio"), 0o644); err != nil {
		t.Fatal(err)
	}

	srv.tagger.SetRunner(&fakeTaggerRunner{
		identifyResp: []byte(`{
			"currentTags": [{"path": "` + filepath.ToSlash(audioFile) + `", "title": "Track 1", "artist": "Unknown"}],
			"candidates": [{
				"id": "cand-1",
				"dataSource": "MusicBrainz",
				"album": "Discovery",
				"artist": "Daft Punk",
				"year": 2001,
				"trackCount": 1,
				"confidence": 96.5,
				"distance": 0.035,
				"tracks": [{
					"sourcePath": "` + filepath.ToSlash(audioFile) + `",
					"before": {"title": "Track 1"},
					"after": {"title": "One More Time", "artist": "Daft Punk", "album": "Discovery", "year": 2001, "track": 1}
				}]
			}]
		}`),
		applyResp: []byte(`{"appliedPaths": ["` + filepath.ToSlash(audioFile) + `"], "moved": []}`),
	})

	w = callTaggerJSON(t, srv, http.MethodPost, "identify", adminKey, map[string]any{
		"libraryId": libID,
		"dir":       "TestAlbum",
	})
	if w.Code != http.StatusOK {
		t.Fatalf("POST identify code = %d, body = %s", w.Code, w.Body.String())
	}
	var idResp struct {
		Item *tagger.QueueItem `json:"item"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &idResp); err != nil {
		t.Fatalf("decode identify resp: %v", err)
	}
	if idResp.Item == nil || idResp.Item.ID == "" || idResp.Item.Status != tagger.QueueStatusPendingReview {
		t.Fatalf("unexpected identify item: %+v", idResp.Item)
	}
	absLibPath, _ := filepath.Abs(lib.Path)
	if idResp.Item.SourceDir != absLibPath {
		t.Fatalf("identify SourceDir = %q, want library root %q", idResp.Item.SourceDir, absLibPath)
	}
	itemID := idResp.Item.ID

	// 6. POST /rest/onzoku/tagger/skip
	w = callTaggerJSON(t, srv, http.MethodPost, "skip", adminKey, map[string]string{
		"id": itemID,
	})
	if w.Code != http.StatusOK {
		t.Fatalf("POST skip code = %d, body = %s", w.Code, w.Body.String())
	}
	gotItem, ok := srv.tagger.GetQueueItem(itemID)
	if !ok || gotItem.Status != tagger.QueueStatusSkipped {
		t.Fatalf("expected skipped status, got %+v (ok=%v)", gotItem, ok)
	}

	// 7. POST /rest/onzoku/tagger/apply
	w = callTaggerJSON(t, srv, http.MethodPost, "apply", adminKey, tagger.ApplyRequest{
		QueueID:     itemID,
		CandidateID: "cand-1",
	})
	if w.Code != http.StatusOK {
		t.Fatalf("POST apply code = %d, body = %s", w.Code, w.Body.String())
	}
	var applyResp struct {
		Item *tagger.QueueItem `json:"item"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &applyResp); err != nil {
		t.Fatalf("decode apply resp: %v", err)
	}
	if applyResp.Item == nil || applyResp.Item.Status != tagger.QueueStatusApplied {
		t.Fatalf("expected applied status, got %+v", applyResp.Item)
	}

	// 8. POST /rest/onzoku/tagger/delete
	w = callTaggerJSON(t, srv, http.MethodPost, "delete", adminKey, map[string]string{
		"id": itemID,
	})
	if w.Code != http.StatusOK {
		t.Fatalf("POST delete code = %d, body = %s", w.Code, w.Body.String())
	}

	w = callTaggerJSON(t, srv, http.MethodGet, "queue", adminKey, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("GET queue after delete code = %d", w.Code)
	}
	if err := json.Unmarshal(w.Body.Bytes(), &queueResp); err != nil {
		t.Fatalf("decode queue after delete: %v", err)
	}
	if len(queueResp.Items) != 0 {
		t.Fatalf("expected empty queue after delete, got %d", len(queueResp.Items))
	}
}

func TestTaggerIdentifyRejectsOutsideLibrary(t *testing.T) {
	srv := newTestServer(t)
	_, adminKey, libID := seedLibraryUser(t, srv, "secadmin", true)

	outsideDir := t.TempDir()
	outsideFile := filepath.Join(outsideDir, "secret.flac")
	if err := os.WriteFile(outsideFile, []byte("outside"), 0o644); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name string
		body map[string]any
	}{
		{
			name: "absolute dir outside library with libraryId",
			body: map[string]any{
				"libraryId": libID,
				"dir":       outsideDir,
			},
		},
		{
			name: "absolute dir outside all libraries without libraryId",
			body: map[string]any{
				"dir": outsideDir,
			},
		},
		{
			name: "relative path traversal escaping library",
			body: map[string]any{
				"libraryId": libID,
				"dir":       "../../etc",
			},
		},
		{
			name: "nested relative traversal",
			body: map[string]any{
				"libraryId": libID,
				"dir":       "subdir/../../outside",
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := callTaggerJSON(t, srv, http.MethodPost, "identify", adminKey, tc.body)
			if w.Code != http.StatusForbidden {
				t.Fatalf("%s: status = %d, want %d; body = %s", tc.name, w.Code, http.StatusForbidden, w.Body.String())
			}
		})
	}
}
