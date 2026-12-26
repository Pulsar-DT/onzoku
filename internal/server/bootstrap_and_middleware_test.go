package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/pulsar-dt/onzoku/internal/config"
	"github.com/pulsar-dt/onzoku/internal/logging"
	"github.com/pulsar-dt/onzoku/internal/subsonic"
)

func TestFirstBootGeneratesRandomAdminPasswordOnce(t *testing.T) {
	t.Setenv("ONZOKU_DB", config.DBSQLite)
	t.Setenv("ONZOKU_ADMIN_USER", "")
	t.Setenv("ONZOKU_ADMIN_PASSWORD", "")

	dataDir := t.TempDir()
	conf1, err := config.Load(config.LoadOptions{DataDir: dataDir})
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	logger1, err := logging.New("info", conf1.LogFile(), 200)
	if err != nil {
		t.Fatalf("logging.New: %v", err)
	}
	t.Cleanup(func() { _ = logger1.Close() })

	srv1, err := NewServer(conf1, logger1)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	if err := srv1.Init(); err != nil {
		t.Fatalf("Init: %v", err)
	}

	// Extract the one-time generated password from the startup warning log.
	passRe := regexp.MustCompile(`password=([^\s"]+)`)
	var loggedPass string
	for _, e := range logger1.Ring().Entries() {
		if strings.Contains(e.Line, "one-time generated password") {
			if m := passRe.FindStringSubmatch(e.Line); len(m) == 2 {
				loggedPass = m[1]
				break
			}
		}
	}
	if loggedPass == "" {
		t.Fatalf("expected one-time generated admin password in startup logs")
	}
	if len(loggedPass) < 20 {
		t.Fatalf("generated password length = %d, want >= 20", len(loggedPass))
	}
	if loggedPass == "password" {
		t.Fatalf("generated password must not be hardcoded \"password\"")
	}

	admin, err := srv1.store.Users.GetUserByUsername(context.Background(), "admin")
	if err != nil || admin == nil {
		t.Fatalf("expected admin user to be created: user=%v err=%v", admin, err)
	}
	if !admin.RoleAdmin {
		t.Fatalf("expected admin user to have RoleAdmin=true")
	}
	if subsonic.ValidateCredentials(admin.Password, &subsonic.Params{Password: "password"}) {
		t.Fatalf("hardcoded \"password\" must not validate on fresh install")
	}
	if !subsonic.ValidateCredentials(admin.Password, &subsonic.Params{Password: loggedPass}) {
		t.Fatalf("generated password did not validate against stored admin credentials")
	}

	srv1.Shutdown()

	// Subsequent boot against the same DB must NOT recreate admin or log the password again.
	conf2, err := config.Load(config.LoadOptions{DataDir: dataDir})
	if err != nil {
		t.Fatalf("config.Load boot 2: %v", err)
	}
	logger2, err := logging.New("info", conf2.LogFile(), 200)
	if err != nil {
		t.Fatalf("logging.New boot 2: %v", err)
	}
	t.Cleanup(func() { _ = logger2.Close() })

	srv2, err := NewServer(conf2, logger2)
	if err != nil {
		t.Fatalf("NewServer boot 2: %v", err)
	}
	if err := srv2.Init(); err != nil {
		t.Fatalf("Init boot 2: %v", err)
	}
	t.Cleanup(srv2.Shutdown)

	for _, e := range logger2.Ring().Entries() {
		if strings.Contains(e.Line, loggedPass) || strings.Contains(e.Line, "one-time generated password") {
			t.Fatalf("subsequent boot unexpectedly logged initial admin password: %s", e.Line)
		}
	}
}

func TestFirstBootUsesEnvAdminCredentialsWithoutLoggingPassword(t *testing.T) {
	t.Setenv("ONZOKU_DB", config.DBSQLite)
	t.Setenv("ONZOKU_ADMIN_USER", "rootadmin")
	t.Setenv("ONZOKU_ADMIN_PASSWORD", "Sup3r-Secret-Env-Pass!")

	dataDir := t.TempDir()
	conf, err := config.Load(config.LoadOptions{DataDir: dataDir})
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	logger, err := logging.New("debug", conf.LogFile(), 200)
	if err != nil {
		t.Fatalf("logging.New: %v", err)
	}
	t.Cleanup(func() { _ = logger.Close() })

	srv, err := NewServer(conf, logger)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	if err := srv.Init(); err != nil {
		t.Fatalf("Init: %v", err)
	}
	t.Cleanup(srv.Shutdown)

	user, err := srv.store.Users.GetUserByUsername(context.Background(), "rootadmin")
	if err != nil || user == nil {
		t.Fatalf("expected rootadmin user: user=%v err=%v", user, err)
	}
	if !user.RoleAdmin {
		t.Fatalf("expected RoleAdmin=true")
	}
	if !subsonic.ValidateCredentials(user.Password, &subsonic.Params{Password: "Sup3r-Secret-Env-Pass!"}) {
		t.Fatalf("configured ONZOKU_ADMIN_PASSWORD did not validate")
	}
	if def, _ := srv.store.Users.GetUserByUsername(context.Background(), "admin"); def != nil {
		t.Fatalf("unexpected default admin user when ONZOKU_ADMIN_USER=rootadmin")
	}

	for _, e := range logger.Ring().Entries() {
		if strings.Contains(e.Line, "Sup3r-Secret-Env-Pass!") {
			t.Fatalf("configured ONZOKU_ADMIN_PASSWORD must never be logged: %s", e.Line)
		}
	}
}

func TestFirstBootRejectsInvalidAdminUsername(t *testing.T) {
	t.Setenv("ONZOKU_DB", config.DBSQLite)
	t.Setenv("ONZOKU_ADMIN_USER", "../bad")
	t.Setenv("ONZOKU_ADMIN_PASSWORD", "validpass")

	conf, err := config.Load(config.LoadOptions{DataDir: t.TempDir()})
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	logger, err := logging.New("error", conf.LogFile(), 100)
	if err != nil {
		t.Fatalf("logging.New: %v", err)
	}
	t.Cleanup(func() { _ = logger.Close() })

	srv, err := NewServer(conf, logger)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	if err := srv.Init(); err == nil {
		srv.Shutdown()
		t.Fatalf("expected Init() to reject invalid ONZOKU_ADMIN_USER")
	}
}

func TestRequestIDMiddleware(t *testing.T) {
	srv := &Server{}

	t.Run("generates_id_when_missing", func(t *testing.T) {
		var ctxID string
		h := srv.requestID(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctxID = RequestIDFromContext(r.Context())
			w.WriteHeader(http.StatusOK)
		}))

		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
		h.ServeHTTP(rec, req)

		hdr := rec.Header().Get("X-Request-Id")
		if len(hdr) != 32 || !isHexString(hdr) {
			t.Fatalf("generated X-Request-Id = %q, want 32-char hex", hdr)
		}
		if ctxID != hdr {
			t.Fatalf("context reqID = %q, header = %q", ctxID, hdr)
		}
	})

	t.Run("accepts_valid_x_request_id", func(t *testing.T) {
		var ctxID string
		h := srv.requestID(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctxID = RequestIDFromContext(r.Context())
			w.WriteHeader(http.StatusOK)
		}))

		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
		req.Header.Set("X-Request-Id", "  kikite-req_123.abc  ")
		h.ServeHTTP(rec, req)

		if got := rec.Header().Get("X-Request-Id"); got != "kikite-req_123.abc" {
			t.Fatalf("X-Request-Id = %q, want %q", got, "kikite-req_123.abc")
		}
		if ctxID != "kikite-req_123.abc" {
			t.Fatalf("context reqID = %q, want %q", ctxID, "kikite-req_123.abc")
		}
	})

	t.Run("extracts_w3c_traceparent", func(t *testing.T) {
		var ctxID string
		h := srv.requestID(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctxID = RequestIDFromContext(r.Context())
			w.WriteHeader(http.StatusOK)
		}))

		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
		req.Header.Set("traceparent", "00-4BF92F3577B34DA6A3CE929D0E0E4736-00f067aa0ba902b7-01")
		h.ServeHTTP(rec, req)

		want := "4bf92f3577b34da6a3ce929d0e0e4736"
		if got := rec.Header().Get("X-Request-Id"); got != want {
			t.Fatalf("X-Request-Id = %q, want %q", got, want)
		}
		if ctxID != want {
			t.Fatalf("context reqID = %q, want %q", ctxID, want)
		}
	})

	t.Run("rejects_unsafe_x_request_id_and_malformed_traceparent", func(t *testing.T) {
		h := srv.requestID(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
		}))

		badIDs := []string{
			"bad\r\ninjected",
			"has spaces",
			"bad/slash",
			strings.Repeat("a", maxRequestIDLength+1),
		}
		for _, bad := range badIDs {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
			req.Header.Set("X-Request-Id", bad)
			req.Header.Set("traceparent", "00-00000000000000000000000000000000-00f067aa0ba902b7-01")
			h.ServeHTTP(rec, req)

			got := rec.Header().Get("X-Request-Id")
			if got == bad || len(got) != 32 || !isHexString(got) {
				t.Fatalf("bad input %q produced X-Request-Id = %q, want fresh 32-char hex", bad, got)
			}
		}
	})
}

func TestRecoverPanicMiddleware(t *testing.T) {
	logger, err := logging.New("debug", t.TempDir()+"/test.log", 200)
	if err != nil {
		t.Fatalf("logging.New: %v", err)
	}
	t.Cleanup(func() { _ = logger.Close() })

	srv := &Server{
		log:    logger.With("server"),
		logger: logger,
	}

	chain := srv.requestID(srv.accessLog(srv.recoverPanic(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/boom":
			panic("kaboom!")
		case "/api/boom":
			panic("api-kaboom!")
		case "/partial":
			w.WriteHeader(http.StatusAccepted)
			_, _ = w.Write([]byte("partial-body"))
			panic("after-write")
		case "/abort":
			panic(http.ErrAbortHandler)
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))))

	t.Run("recovers_plain_500_logs_stack_and_reqid", func(t *testing.T) {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/boom", nil)
		req.Header.Set("X-Request-Id", "req-panic-1")
		chain.ServeHTTP(rec, req)

		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("status = %d, want 500", rec.Code)
		}
		if got := rec.Header().Get("X-Request-Id"); got != "req-panic-1" {
			t.Fatalf("X-Request-Id = %q, want req-panic-1", got)
		}
		if srv.httpMetrics.panicsTotal.Load() != 1 {
			t.Fatalf("panicsTotal = %d, want 1", srv.httpMetrics.panicsTotal.Load())
		}
		if srv.httpMetrics.requests5xx.Load() != 1 {
			t.Fatalf("requests5xx = %d, want 1", srv.httpMetrics.requests5xx.Load())
		}

		found := false
		for _, e := range logger.Ring().Entries() {
			if strings.Contains(e.Line, "http handler panic recovered") &&
				strings.Contains(e.Line, "reqId=req-panic-1") &&
				strings.Contains(e.Line, "path=/boom") &&
				strings.Contains(e.Line, "kaboom!") &&
				strings.Contains(e.Line, "stack=") {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("expected structured panic recovery log with reqId, path, panic, and stack")
		}
	})

	t.Run("recovers_json_500_for_api_route", func(t *testing.T) {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/boom", nil)
		req.Header.Set("X-Request-Id", "req-panic-json")
		chain.ServeHTTP(rec, req)

		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("status = %d, want 500", rec.Code)
		}
		if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "application/json") {
			t.Fatalf("Content-Type = %q, want application/json", ct)
		}
		var body map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("unmarshal json 500: %v (body=%q)", err, rec.Body.String())
		}
		if body["requestId"] != "req-panic-json" {
			t.Fatalf("body.requestId = %v, want req-panic-json", body["requestId"])
		}
	})

	t.Run("does_not_overwrite_already_written_response", func(t *testing.T) {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/partial", nil)
		chain.ServeHTTP(rec, req)

		if rec.Code != http.StatusAccepted {
			t.Fatalf("status = %d, want 202", rec.Code)
		}
		if rec.Body.String() != "partial-body" {
			t.Fatalf("body = %q, want %q", rec.Body.String(), "partial-body")
		}
	})

	t.Run("repanics_http_err_abort_handler", func(t *testing.T) {
		before := srv.httpMetrics.panicsTotal.Load()
		var caught any
		func() {
			defer func() { caught = recover() }()
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, "/abort", nil)
			chain.ServeHTTP(rec, req)
		}()
		if caught != http.ErrAbortHandler {
			t.Fatalf("caught = %v, want http.ErrAbortHandler", caught)
		}
		if srv.httpMetrics.panicsTotal.Load() != before {
			t.Fatalf("panicsTotal incremented on ErrAbortHandler")
		}
	})
}

func TestRouterWiresRequestIDHeader(t *testing.T) {
	srv := newTestServer(t)
	router := srv.Router()

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	req.Header.Set("X-Request-Id", "router-check-42")
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("GET /healthz status = %d, want 200", rec.Code)
	}
	if got := rec.Header().Get("X-Request-Id"); got != "router-check-42" {
		t.Fatalf("X-Request-Id = %q, want router-check-42", got)
	}
}
