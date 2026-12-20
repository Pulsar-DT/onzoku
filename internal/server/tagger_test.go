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

func callRawTaggerPath(t *testing.T, srv *Server, method, rawPath, apiKey string, body any) *httptest.ResponseRecorder {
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
	if strings.Contains(rawPath, "?") {
		sep = "&"
	}
	req, err := http.NewRequest(method, "http://localhost"+rawPath+sep+testQS+"&apiKey="+apiKey, reader)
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

func TestTaggerReidentifyAndSplitSinglesEndpoints(t *testing.T) {
	srv := newTestServer(t)
	_, adminKey, libID := seedLibraryUser(t, srv, "reidadmin", true)
	_, otherKey, _ := seedLibraryUser(t, srv, "otheruser", false)

	lib, err := srv.store.Core.GetLibrary(context.Background(), libID)
	if err != nil || lib == nil {
		t.Fatalf("get library: %v", err)
	}

	if err := os.MkdirAll(filepath.Dir(srv.tagger.VenvPython()), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(srv.tagger.VenvPython(), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	srv.tagger.SetRunner(&stubTaggerRunner{})

	f1 := filepath.Join(lib.Path, "single-1.flac")
	f2 := filepath.Join(lib.Path, "single-2.flac")
	f3 := filepath.Join(lib.Path, "single-3.flac")
	for _, f := range []string{f1, f2, f3} {
		if err := os.WriteFile(f, []byte("fake"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// Enqueue one multi-file item to simulate a previously lumped batch.
	multi, err := srv.tagger.EnqueueUpload(context.Background(), libID, lib.Path, []string{f1, f2, f3})
	if err != nil {
		t.Fatalf("EnqueueUpload: %v", err)
	}
	srv.tagger.Wait()

	// Non-authorized user for this library must get 403 Forbidden.
	wForbidden := callRawTaggerPath(t, srv, http.MethodPost, "/rest/onzokuTaggerReidentify.view", otherKey, map[string]any{
		"queueId": multi.ID,
	})
	if wForbidden.Code != http.StatusForbidden {
		t.Fatalf("other user reidentify code = %d, want 403; body = %s", wForbidden.Code, wForbidden.Body.String())
	}

	// Unknown queueId returns 404.
	wNotFound := callRawTaggerPath(t, srv, http.MethodPost, "/api/tagger/reidentify", adminKey, map[string]any{
		"queueId": "does-not-exist",
	})
	if wNotFound.Code != http.StatusNotFound {
		t.Fatalf("unknown queueId code = %d, want 404; body = %s", wNotFound.Code, wNotFound.Body.String())
	}

	// 1. In-place re-identify via /rest/onzokuTaggerReidentify.view (splitSingles=false)
	wInPlace := callRawTaggerPath(t, srv, http.MethodPost, "/rest/onzokuTaggerReidentify.view", adminKey, map[string]any{
		"queueId":      multi.ID,
		"splitSingles": false,
	})
	if wInPlace.Code != http.StatusOK {
		t.Fatalf("in-place reidentify code = %d, body = %s", wInPlace.Code, wInPlace.Body.String())
	}
	srv.tagger.Wait()

	var reidResp struct {
		OK    bool               `json:"ok"`
		Items []tagger.QueueItem `json:"items"`
		Item  *tagger.QueueItem  `json:"item"`
	}
	if err := json.Unmarshal(wInPlace.Body.Bytes(), &reidResp); err != nil {
		t.Fatalf("decode in-place resp: %v", err)
	}
	if !reidResp.OK || len(reidResp.Items) != 1 || reidResp.Item == nil || reidResp.Item.ID != multi.ID {
		t.Fatalf("unexpected in-place response: %+v", reidResp)
	}

	// 2. Split into individual singletons via /api/tagger/queue/reidentify (splitSingles=true)
	wSplit := callRawTaggerPath(t, srv, http.MethodPost, "/api/tagger/queue/reidentify", adminKey, map[string]any{
		"queueId":      multi.ID,
		"splitSingles": true,
	})
	if wSplit.Code != http.StatusOK {
		t.Fatalf("split reidentify code = %d, body = %s", wSplit.Code, wSplit.Body.String())
	}
	srv.tagger.Wait()

	var splitResp struct {
		OK    bool               `json:"ok"`
		Items []tagger.QueueItem `json:"items"`
	}
	if err := json.Unmarshal(wSplit.Body.Bytes(), &splitResp); err != nil {
		t.Fatalf("decode split resp: %v", err)
	}
	if !splitResp.OK || len(splitResp.Items) != 3 {
		t.Fatalf("expected 3 split singleton items, got %+v", splitResp)
	}
	for i, it := range splitResp.Items {
		if len(it.Files) != 1 {
			t.Fatalf("split item[%d] has %d files, want 1", i, len(it.Files))
		}
		got, ok := srv.tagger.GetQueueItem(it.ID)
		if !ok || got.Status != tagger.QueueStatusPendingReview {
			t.Fatalf("split item[%d] final state = %+v (ok=%v), want pending_review", i, got, ok)
		}
	}
	if _, exists := srv.tagger.GetQueueItem(multi.ID); exists {
		t.Fatalf("original multi-file item %q should have been removed after split", multi.ID)
	}

	// 3. Verify /api/tagger/reidentify and /rest/onzoku/tagger/reidentify aliases work on a singleton.
	for _, ep := range []string{"/api/tagger/reidentify", "/rest/onzoku/tagger/reidentify"} {
		w := callRawTaggerPath(t, srv, http.MethodPost, ep, adminKey, map[string]any{
			"id": splitResp.Items[0].ID,
		})
		if w.Code != http.StatusOK {
			t.Fatalf("POST %s code = %d, body = %s", ep, w.Code, w.Body.String())
		}
		srv.tagger.Wait()
	}
}

func TestUploadClusteredLooseSingles(t *testing.T) {
	srv := newTestServer(t)
	userID, key, _ := seedLibraryUser(t, srv, "clusteruploader", false)
	grantUploadRole(t, srv, userID)

	cfg := tagger.DefaultConfig()
	cfg.Enabled = true
	cfg.ReviewAll = true
	if _, err := srv.tagger.UpdateConfig(cfg); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(srv.tagger.VenvPython()), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(srv.tagger.VenvPython(), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	runner := &stubTaggerRunner{}
	srv.tagger.SetRunner(runner)

	// Upload 3 untagged loose singles in one batch to the upload root.
	res := postUploadWithParams(t, srv, key, map[string]string{}, []uploadPart{
		{filename: "Tokyo Manaka - Poor Poor.wav", data: []byte("RIFF0000WAVE1")},
		{filename: "なきそ - い咒り.wav", data: []byte("RIFF0000WAVE2")},
		{filename: "虚無さん ⧸ ¿？ feat.flower.wav", data: []byte("RIFF0000WAVE3")},
	})
	if res.Status != "ok" || res.Upload == nil {
		t.Fatalf("upload failed: %+v", res)
	}
	if res.Upload.TaggerStatus != "queued" {
		t.Fatalf("expected taggerStatus=queued, got %q", res.Upload.TaggerStatus)
	}
	if res.Upload.TaggerQueueID == "" {
		t.Fatalf("expected non-empty taggerQueueId for backward compatibility")
	}
	if len(res.Upload.TaggerQueueIDs) != 3 {
		t.Fatalf("expected 3 taggerQueueIds for 3 loose singles, got %v", res.Upload.TaggerQueueIDs)
	}
	if res.Upload.TaggerQueueID != res.Upload.TaggerQueueIDs[0] {
		t.Fatalf("taggerQueueId %q != taggerQueueIds[0] %q", res.Upload.TaggerQueueID, res.Upload.TaggerQueueIDs[0])
	}

	srv.tagger.Wait()

	runner.mu.Lock()
	defer runner.mu.Unlock()
	if len(runner.identifyFiles) != 3 {
		t.Fatalf("expected 3 separate singleton identify calls, got %d: %v", len(runner.identifyFiles), runner.identifyFiles)
	}
	for i, batch := range runner.identifyFiles {
		if len(batch) != 1 {
			t.Fatalf("identify call[%d] had %d files, want 1 singleton", i, len(batch))
		}
	}
}

type searchAttachRunner struct {
	identifyResp []byte
	searchFn     func(stdin []byte) ([]byte, error)
}

func (r *searchAttachRunner) Run(_ context.Context, _ string, args []string, stdin []byte) ([]byte, []byte, error) {
	if len(args) >= 1 && args[0] == "-c" {
		return []byte("2.15.0\n"), nil, nil
	}
	if len(args) >= 2 {
		switch args[1] {
		case "identify":
			if len(r.identifyResp) > 0 {
				return r.identifyResp, nil, nil
			}
			return []byte(`{"currentTags":[],"candidates":[]}`), nil, nil
		case "search":
			if r.searchFn != nil {
				out, err := r.searchFn(stdin)
				return out, nil, err
			}
			return []byte(`{"candidates":[]}`), nil, nil
		case "apply":
			return []byte(`{"appliedPaths":[],"moved":[]}`), nil, nil
		}
	}
	return []byte("2.15.0\n"), nil, nil
}

func TestTaggerSearchAndAttachEndpoints(t *testing.T) {
	srv := newTestServer(t)
	_, adminKey, libID := seedLibraryUser(t, srv, "searchadmin", true)
	_, otherKey, _ := seedLibraryUser(t, srv, "othersearchuser", false)

	lib, err := srv.store.Core.GetLibrary(context.Background(), libID)
	if err != nil || lib == nil {
		t.Fatalf("get library: %v", err)
	}
	if err := os.MkdirAll(filepath.Dir(srv.tagger.VenvPython()), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(srv.tagger.VenvPython(), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	f1 := filepath.Join(lib.Path, "song.flac")
	if err := os.WriteFile(f1, []byte("fake"), 0o644); err != nil {
		t.Fatal(err)
	}

	const relID = "37d286c4-f471-4132-9b1f-ce8681b703b3"
	srv.tagger.SetRunner(&searchAttachRunner{
		identifyResp: []byte(`{
			"currentTags": [{"path": "` + filepath.ToSlash(f1) + `", "filename": "song.flac", "title": "Unknown"}],
			"candidates": []
		}`),
		searchFn: func(stdin []byte) ([]byte, error) {
			var req map[string]any
			_ = json.Unmarshal(stdin, &req)
			if req["releaseId"] != nil && req["releaseId"] != "" {
				return []byte(`{
					"candidates": [{
						"id": "` + relID + `",
						"dataSource": "MusicBrainz (ID)",
						"album": "Discovery",
						"artist": "Daft Punk",
						"year": 2001,
						"trackCount": 14,
						"confidence": 96.0,
						"distance": 0.04,
						"coverUrl": "https://coverartarchive.org/release/` + relID + `/front-250",
						"tracks": [{
							"sourcePath": "` + filepath.ToSlash(f1) + `",
							"before": {"path": "` + filepath.ToSlash(f1) + `", "title": "Unknown"},
							"after": {"path": "` + filepath.ToSlash(f1) + `", "title": "One More Time", "artist": "Daft Punk", "album": "Discovery", "mbReleaseId": "` + relID + `"},
							"destPath": "Daft Punk/One More Time.flac",
							"distance": 0.04
						}]
					}]
				}`), nil
			}
			return []byte(`{
				"candidates": [{
					"id": "` + relID + `",
					"dataSource": "MusicBrainz",
					"album": "Discovery",
					"artist": "Daft Punk",
					"year": 2001,
					"trackCount": 14,
					"confidence": 91.5,
					"distance": 0.085,
					"coverUrl": "https://coverartarchive.org/release/` + relID + `/front-250",
					"tracks": []
				}]
			}`), nil
		},
	})

	qItem, err := srv.tagger.EnqueueUpload(context.Background(), libID, lib.Path, []string{f1})
	if err != nil {
		t.Fatalf("EnqueueUpload: %v", err)
	}
	srv.tagger.Wait()

	// 400 validation errors on search & attach
	wBadSearch := callRawTaggerPath(t, srv, http.MethodPost, "/api/tagger/search", adminKey, map[string]any{
		"queueId": qItem.ID,
	})
	if wBadSearch.Code != http.StatusBadRequest {
		t.Fatalf("empty search query code = %d, want 400; body = %s", wBadSearch.Code, wBadSearch.Body.String())
	}
	wMissingID := callRawTaggerPath(t, srv, http.MethodPost, "/api/tagger/queue/search", adminKey, map[string]any{
		"artist": "Daft Punk",
	})
	if wMissingID.Code != http.StatusBadRequest {
		t.Fatalf("missing queueId search code = %d, want 400; body = %s", wMissingID.Code, wMissingID.Body.String())
	}
	wBadAttach := callRawTaggerPath(t, srv, http.MethodPost, "/api/tagger/attach", adminKey, map[string]any{
		"queueId": qItem.ID,
	})
	if wBadAttach.Code != http.StatusBadRequest {
		t.Fatalf("empty attach target code = %d, want 400; body = %s", wBadAttach.Code, wBadAttach.Body.String())
	}

	// 403 Forbidden for user without library access
	wSearchForbidden := callRawTaggerPath(t, srv, http.MethodPost, "/rest/onzokuTaggerSearch.view", otherKey, map[string]any{
		"queueId": qItem.ID,
		"artist":  "Daft Punk",
	})
	if wSearchForbidden.Code != http.StatusForbidden {
		t.Fatalf("other user search code = %d, want 403; body = %s", wSearchForbidden.Code, wSearchForbidden.Body.String())
	}
	wAttachForbidden := callRawTaggerPath(t, srv, http.MethodPost, "/rest/onzokuTaggerAttach.view", otherKey, map[string]any{
		"queueId":   qItem.ID,
		"releaseId": relID,
	})
	if wAttachForbidden.Code != http.StatusForbidden {
		t.Fatalf("other user attach code = %d, want 403; body = %s", wAttachForbidden.Code, wAttachForbidden.Body.String())
	}

	// 404 Not Found for unknown queueId
	wSearch404 := callRawTaggerPath(t, srv, http.MethodPost, "/rest/onzoku/tagger/search", adminKey, map[string]any{
		"queueId": "nonexistent",
		"artist":  "Daft Punk",
	})
	if wSearch404.Code != http.StatusNotFound {
		t.Fatalf("unknown queueId search code = %d, want 404; body = %s", wSearch404.Code, wSearch404.Body.String())
	}
	wAttach404 := callRawTaggerPath(t, srv, http.MethodPost, "/rest/onzoku/tagger/attach", adminKey, map[string]any{
		"queueId":   "nonexistent",
		"releaseId": relID,
	})
	if wAttach404.Code != http.StatusNotFound {
		t.Fatalf("unknown queueId attach code = %d, want 404; body = %s", wAttach404.Code, wAttach404.Body.String())
	}

	// Verify all 4 search routes return {"ok": true, "candidates": [...]}
	searchRoutes := []string{
		"/api/tagger/queue/search",
		"/api/tagger/search",
		"/rest/onzokuTaggerSearch.view",
		"/rest/onzoku/tagger/search",
	}
	for _, route := range searchRoutes {
		w := callRawTaggerPath(t, srv, http.MethodPost, route, adminKey, map[string]any{
			"queueId": qItem.ID,
			"artist":  "Daft Punk",
			"album":   "Discovery",
		})
		if w.Code != http.StatusOK {
			t.Fatalf("POST %s code = %d, body = %s", route, w.Code, w.Body.String())
		}
		var resp struct {
			OK         bool               `json:"ok"`
			Candidates []tagger.Candidate `json:"candidates"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode %s: %v", route, err)
		}
		if !resp.OK || len(resp.Candidates) != 1 || resp.Candidates[0].ID != relID {
			t.Fatalf("unexpected %s response: %+v", route, resp)
		}
	}

	// Verify all 4 attach routes return {"ok": true, "item": ..., "candidate": ...}
	attachRoutes := []string{
		"/api/tagger/queue/attach",
		"/api/tagger/attach",
		"/rest/onzokuTaggerAttach.view",
		"/rest/onzoku/tagger/attach",
	}
	for _, route := range attachRoutes {
		w := callRawTaggerPath(t, srv, http.MethodPost, route, adminKey, map[string]any{
			"queueId":   qItem.ID,
			"releaseId": relID,
		})
		if w.Code != http.StatusOK {
			t.Fatalf("POST %s code = %d, body = %s", route, w.Code, w.Body.String())
		}
		var resp struct {
			OK        bool              `json:"ok"`
			Item      *tagger.QueueItem `json:"item"`
			Candidate *tagger.Candidate `json:"candidate"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode %s: %v", route, err)
		}
		if !resp.OK || resp.Item == nil || resp.Candidate == nil {
			t.Fatalf("unexpected %s response: %+v", route, resp)
		}
		if resp.Item.SelectedCandidateID != relID || len(resp.Candidate.Tracks) != 1 {
			t.Fatalf("unexpected attached state on %s: item=%+v cand=%+v", route, resp.Item, resp.Candidate)
		}
	}
}
