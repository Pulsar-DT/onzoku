package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rapidfuge/onzoku/internal/config"
	"github.com/rapidfuge/onzoku/internal/logging"
	"github.com/rapidfuge/onzoku/internal/subsonic"
)

type settingsAPIResponse struct {
	Status   string          `json:"status"`
	Error    string          `json:"error"`
	Settings RuntimeSettings `json:"settings"`
}

func TestRuntimeSettingsGetAndLiveUpdate(t *testing.T) {
	srv := newTestServer(t)
	defer srv.Shutdown()
	router := srv.Router()

	// 1. GET defaults as admin.
	getReq := httptest.NewRequest(http.MethodGet, "http://localhost/rest/onzoku/settings?u=admin&p=password&v=1.16.1&c=test&f=json", nil)
	getRec := httptest.NewRecorder()
	router.ServeHTTP(getRec, getReq)
	if getRec.Code != http.StatusOK {
		t.Fatalf("GET settings status = %d, want 200 (body=%s)", getRec.Code, getRec.Body.String())
	}
	var got settingsAPIResponse
	if err := json.Unmarshal(getRec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode GET settings: %v", err)
	}
	if got.Status != "ok" {
		t.Fatalf("GET status = %q, want ok", got.Status)
	}
	if got.Settings.FederationEnabled {
		t.Fatal("expected FederationEnabled=false by default")
	}
	if got.Settings.FederationCacheMB != 500 {
		t.Fatalf("FederationCacheMB = %d, want 500", got.Settings.FederationCacheMB)
	}
	if got.Settings.UploadFolder != "Uploads" {
		t.Fatalf("UploadFolder = %q, want Uploads", got.Settings.UploadFolder)
	}

	// Verify federatedSessions is NOT advertised initially.
	extReq := httptest.NewRequest(http.MethodGet, "http://localhost/rest/getOpenSubsonicExtensions.view?u=admin&p=password&v=1.16.1&c=test&f=json", nil)
	extRec := httptest.NewRecorder()
	router.ServeHTTP(extRec, extReq)
	if strings.Contains(extRec.Body.String(), "federatedSessions") {
		t.Fatalf("federatedSessions should not be advertised initially: %s", extRec.Body.String())
	}

	// 2. POST live update enabling federation + updating other knobs without restart.
	payload := `{
		"federationEnabled": true,
		"federationAllowPrivate": true,
		"federationCacheMB": 1024,
		"watchEnabled": true,
		"watchDebounceSeconds": 10,
		"scanInterval": "6h",
		"computeReplayGain": false,
		"uploadFolder": "Incoming/Music",
		"logLevel": "warn"
	}`
	postReq := httptest.NewRequest(http.MethodPost, "http://localhost/rest/onzoku/settings?u=admin&p=password&v=1.16.1&c=test&f=json", strings.NewReader(payload))
	postReq.Header.Set("Content-Type", "application/json")
	postRec := httptest.NewRecorder()
	router.ServeHTTP(postRec, postReq)
	if postRec.Code != http.StatusOK {
		t.Fatalf("POST settings status = %d, want 200 (body=%s)", postRec.Code, postRec.Body.String())
	}
	var updated settingsAPIResponse
	if err := json.Unmarshal(postRec.Body.Bytes(), &updated); err != nil {
		t.Fatalf("decode POST settings: %v", err)
	}
	if updated.Status != "ok" {
		t.Fatalf("POST status = %q, want ok", updated.Status)
	}
	if !updated.Settings.FederationEnabled || !updated.Settings.FederationAllowPrivate || updated.Settings.FederationCacheMB != 1024 {
		t.Fatalf("unexpected federation settings: %+v", updated.Settings)
	}
	if !updated.Settings.WatchEnabled || updated.Settings.WatchDebounceSeconds != 10 {
		t.Fatalf("unexpected watch settings: %+v", updated.Settings)
	}
	if updated.Settings.ScanInterval != "6h" {
		t.Fatalf("ScanInterval = %q, want 6h", updated.Settings.ScanInterval)
	}
	if updated.Settings.ComputeReplayGain {
		t.Fatal("expected ComputeReplayGain=false")
	}
	if updated.Settings.UploadFolder != filepath.Join("Incoming", "Music") {
		t.Fatalf("UploadFolder = %q, want Incoming/Music", updated.Settings.UploadFolder)
	}
	if updated.Settings.LogLevel != "warn" {
		t.Fatalf("LogLevel = %q, want warn", updated.Settings.LogLevel)
	}
	if srv.logger.Level() != "warn" {
		t.Fatalf("live logger level = %q, want warn", srv.logger.Level())
	}

	// Verify federatedSessions IS advertised live immediately without restart.
	extRec2 := httptest.NewRecorder()
	router.ServeHTTP(extRec2, extReq)
	if !strings.Contains(extRec2.Body.String(), `"name":"federatedSessions"`) {
		t.Fatalf("expected federatedSessions extension live after POST: %s", extRec2.Body.String())
	}

	// 3. Partial POST disabling federation flips extension off live without restart.
	disableReq := httptest.NewRequest(http.MethodPost, "http://localhost/rest/onzoku/settings?u=admin&p=password&v=1.16.1&c=test&f=json", strings.NewReader(`{"federationEnabled":false,"watchEnabled":false,"scanInterval":"0"}`))
	disableReq.Header.Set("Content-Type", "application/json")
	disableRec := httptest.NewRecorder()
	router.ServeHTTP(disableRec, disableReq)
	if disableRec.Code != http.StatusOK {
		t.Fatalf("disable POST status = %d, want 200 (body=%s)", disableRec.Code, disableRec.Body.String())
	}
	var afterDisable settingsAPIResponse
	if err := json.Unmarshal(disableRec.Body.Bytes(), &afterDisable); err != nil {
		t.Fatalf("decode disable POST: %v", err)
	}
	if afterDisable.Settings.FederationEnabled {
		t.Fatal("expected FederationEnabled=false after partial POST")
	}
	// Unspecified fields must be preserved by partial POST.
	if afterDisable.Settings.FederationCacheMB != 1024 || afterDisable.Settings.LogLevel != "warn" {
		t.Fatalf("partial POST clobbered unspecified fields: %+v", afterDisable.Settings)
	}
	if afterDisable.Settings.ScanInterval != "" {
		t.Fatalf("ScanInterval after '0' = %q, want empty", afterDisable.Settings.ScanInterval)
	}

	extRec3 := httptest.NewRecorder()
	router.ServeHTTP(extRec3, extReq)
	if strings.Contains(extRec3.Body.String(), "federatedSessions") {
		t.Fatalf("federatedSessions should be removed live after disabling: %s", extRec3.Body.String())
	}
}

func TestRuntimeSettingsPersistenceAcrossReload(t *testing.T) {
	t.Setenv("ONZOKU_DB", config.DBSQLite)
	dir := t.TempDir()

	startServer := func() (*Server, *logging.Logger) {
		conf, err := config.Load(config.LoadOptions{DataDir: dir})
		if err != nil {
			t.Fatalf("config.Load: %v", err)
		}
		logger, err := logging.New(conf.LogLevel, conf.LogFile(), 100)
		if err != nil {
			t.Fatalf("logging.New: %v", err)
		}
		srv, err := NewServer(conf, logger)
		if err != nil {
			_ = logger.Close()
			t.Fatalf("NewServer: %v", err)
		}
		if err := srv.Init(); err != nil {
			_ = logger.Close()
			t.Fatalf("Init: %v", err)
		}
		return srv, logger
	}

	// Boot 1: update settings and shut down.
	srv1, log1 := startServer()
	postReq := httptest.NewRequest(http.MethodPost, "http://localhost/rest/onzoku/settings?u=admin&p=password&v=1.16.1&c=test&f=json", strings.NewReader(`{
		"federationEnabled": true,
		"federationAllowPrivate": true,
		"federationCacheMB": 768,
		"watchEnabled": true,
		"watchDebounceSeconds": 15,
		"scanInterval": "1h",
		"computeReplayGain": false,
		"uploadFolder": "DropBox",
		"logLevel": "error"
	}`))
	postReq.Header.Set("Content-Type", "application/json")
	postRec := httptest.NewRecorder()
	srv1.Router().ServeHTTP(postRec, postReq)
	if postRec.Code != http.StatusOK {
		t.Fatalf("boot 1 POST status = %d (body=%s)", postRec.Code, postRec.Body.String())
	}
	srv1.Shutdown()
	_ = log1.Close()

	// Verify file exists on disk.
	if _, err := os.Stat(filepath.Join(dir, runtimeSettingsFileName)); err != nil {
		t.Fatalf("expected persisted settings file: %v", err)
	}

	// Boot 2: fresh Server with default config overlays saved settings on Init().
	srv2, log2 := startServer()
	defer func() {
		srv2.Shutdown()
		_ = log2.Close()
	}()

	getReq := httptest.NewRequest(http.MethodGet, "http://localhost/rest/onzoku/settings?u=admin&p=password&v=1.16.1&c=test&f=json", nil)
	getRec := httptest.NewRecorder()
	srv2.Router().ServeHTTP(getRec, getReq)
	if getRec.Code != http.StatusOK {
		t.Fatalf("boot 2 GET status = %d (body=%s)", getRec.Code, getRec.Body.String())
	}
	var got settingsAPIResponse
	if err := json.Unmarshal(getRec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode boot 2 GET: %v", err)
	}
	if !got.Settings.FederationEnabled || !got.Settings.FederationAllowPrivate || got.Settings.FederationCacheMB != 768 {
		t.Fatalf("boot 2 federation settings not persisted: %+v", got.Settings)
	}
	if !got.Settings.WatchEnabled || got.Settings.WatchDebounceSeconds != 15 {
		t.Fatalf("boot 2 watch settings not persisted: %+v", got.Settings)
	}
	if got.Settings.ScanInterval != "1h" || got.Settings.ComputeReplayGain || got.Settings.UploadFolder != "DropBox" || got.Settings.LogLevel != "error" {
		t.Fatalf("boot 2 settings mismatch: %+v", got.Settings)
	}
	if srv2.logger.Level() != "error" {
		t.Fatalf("boot 2 logger level = %q, want error", srv2.logger.Level())
	}

	extReq := httptest.NewRequest(http.MethodGet, "http://localhost/rest/getOpenSubsonicExtensions.view?u=admin&p=password&v=1.16.1&c=test&f=json", nil)
	extRec := httptest.NewRecorder()
	srv2.Router().ServeHTTP(extRec, extReq)
	if !strings.Contains(extRec.Body.String(), `"name":"federatedSessions"`) {
		t.Fatalf("boot 2 should advertise federatedSessions from persisted settings: %s", extRec.Body.String())
	}
}

func TestRuntimeSettingsNonAdminForbidden(t *testing.T) {
	srv := newTestServer(t)
	defer srv.Shutdown()
	router := srv.Router()

	for _, method := range []string{http.MethodGet, http.MethodPost} {
		var body *bytes.Reader
		if method == http.MethodPost {
			body = bytes.NewReader([]byte(`{"federationEnabled":true}`))
		} else {
			body = bytes.NewReader(nil)
		}
		req := httptest.NewRequest(method, "http://localhost/rest/onzoku/settings?u=alice&p=wonderland&v=1.16.1&c=test&f=json", body)
		if method == http.MethodPost {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		var resp struct {
			SubsonicResponse struct {
				Status string `json:"status"`
				Error  *struct {
					Code int `json:"code"`
				} `json:"error"`
			} `json:"subsonic-response"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("%s non-admin decode: %v (body=%s)", method, err, rec.Body.String())
		}
		if resp.SubsonicResponse.Status != "failed" || resp.SubsonicResponse.Error == nil || resp.SubsonicResponse.Error.Code != subsonic.ErrForbidden {
			t.Fatalf("%s non-admin got %+v, want ErrForbidden (%d)", method, resp.SubsonicResponse, subsonic.ErrForbidden)
		}
	}
}

func TestRuntimeSettingsValidationErrors(t *testing.T) {
	srv := newTestServer(t)
	defer srv.Shutdown()
	router := srv.Router()

	before := srv.GetRuntimeSettings()

	cases := []struct {
		name string
		body string
	}{
		{"bad json", `{not-json`},
		{"bad scanInterval", `{"scanInterval":"not-a-duration"}`},
		{"negative scanInterval", `{"scanInterval":"-10m"}`},
		{"subsecond scanInterval", `{"scanInterval":"500ms"}`},
		{"bad logLevel", `{"logLevel":"trace"}`},
		{"cache too small", `{"federationCacheMB":5}`},
		{"cache too large", `{"federationCacheMB":20000}`},
		{"debounce too small", `{"watchDebounceSeconds":0}`},
		{"debounce too large", `{"watchDebounceSeconds":301}`},
		{"uploadFolder traversal", `{"uploadFolder":"../outside"}`},
		{"uploadFolder nested traversal", `{"uploadFolder":"a/../../outside"}`},
		{"uploadFolder absolute", `{"uploadFolder":"/etc/passwd"}`},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "http://localhost/rest/onzoku/settings?u=admin&p=password&v=1.16.1&c=test&f=json", strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("%s: status = %d, want 400 (body=%s)", tc.name, rec.Code, rec.Body.String())
			}
			var res settingsAPIResponse
			if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
				t.Fatalf("%s: decode error: %v", tc.name, err)
			}
			if res.Status != "failed" || res.Error == "" {
				t.Fatalf("%s: expected failed status and error message, got %+v", tc.name, res)
			}
		})
	}

	after := srv.GetRuntimeSettings()
	if after != before {
		t.Fatalf("settings mutated after invalid updates: before=%+v after=%+v", before, after)
	}
}
