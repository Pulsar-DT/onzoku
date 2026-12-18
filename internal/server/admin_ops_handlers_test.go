package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/pulsar-dt/onzoku/internal/config"
	"github.com/pulsar-dt/onzoku/internal/subsonic"
)

func TestAdminOpsOnzokuServerHandler(t *testing.T) {
	srv := newTestServer(t)
	_, adminKey, _ := seedLibraryUser(t, srv, "opsadmin", true)
	_, userKey, _ := seedLibraryUser(t, srv, "opsuser", false)

	// Unauthenticated request rejected.
	if resp := callREST(t, srv, http.MethodGet, "onzoku/server?"+testQS); resp.Status != "failed" {
		t.Fatalf("unauth /rest/onzoku/server status = %q, want failed", resp.Status)
	}

	// Non-admin user receives ErrForbidden.
	if resp := callREST(t, srv, http.MethodGet, "onzoku/server?"+testQS+"&apiKey="+userKey); resp.Status != "failed" || resp.Error == nil || resp.Error.Code != subsonic.ErrForbidden {
		t.Fatalf("non-admin /rest/onzoku/server = %+v, want ErrForbidden", resp)
	}

	// Admin user gets full server info payload.
	resp := callREST(t, srv, http.MethodGet, "onzoku/server?"+testQS+"&apiKey="+adminKey)
	if resp.Status != "ok" || resp.OnzokuServerInfo == nil {
		t.Fatalf("admin /rest/onzoku/server = %+v, want ok with OnzokuServerInfo", resp)
	}
	info := resp.OnzokuServerInfo
	if info.DB.Engine != config.DBSQLite {
		t.Fatalf("DB.Engine = %q, want %q", info.DB.Engine, config.DBSQLite)
	}
	if !info.DB.FTSHealthy {
		t.Fatalf("DB.FTSHealthy = false, want true")
	}
	if info.Libraries.Count < 2 {
		t.Fatalf("Libraries.Count = %d, want >= 2", info.Libraries.Count)
	}
	if info.StartedAt == "" || info.UptimeSec < 0 {
		t.Fatalf("unexpected uptime fields: StartedAt=%q UptimeSec=%d", info.StartedAt, info.UptimeSec)
	}
}

func TestAdminOpsOnzokuScanHandler(t *testing.T) {
	srv := newTestServer(t)
	ctx := context.Background()
	_, adminKey, adminLibID := seedLibraryUser(t, srv, "scanadmin", true)
	userID, userKey, _ := seedLibraryUser(t, srv, "scanuser", false)

	// Create a library owned by scanuser so we can verify owner-scoped force scan.
	ownedPath := t.TempDir()
	ownedLibID, err := srv.store.Scanner.UpsertLibraryOwned(ctx, "UserOwned", ownedPath, userID)
	if err != nil {
		t.Fatalf("UpsertLibraryOwned: %v", err)
	}
	if err := srv.store.Users.GrantLibraryAccess(ctx, userID, ownedLibID); err != nil {
		t.Fatalf("GrantLibraryAccess: %v", err)
	}

	// Unauthenticated rejected.
	if resp := callREST(t, srv, http.MethodGet, "onzoku/scan?"+testQS+"&action=status"); resp.Status != "failed" {
		t.Fatalf("unauth scan status = %+v, want failed", resp)
	}

	// Non-admin cannot call status, trigger, pause, or force on unowned library.
	for _, action := range []string{"status", "trigger", "pause"} {
		resp := callREST(t, srv, http.MethodGet, "onzoku/scan?"+testQS+"&apiKey="+userKey+"&action="+action)
		if resp.Status != "failed" || resp.Error == nil || resp.Error.Code != subsonic.ErrForbidden {
			t.Fatalf("non-admin scan %s = %+v, want ErrForbidden", action, resp)
		}
	}
	respOtherForce := callREST(t, srv, http.MethodGet, fmt.Sprintf("onzoku/scan?%s&apiKey=%s&action=force&libraryId=%d", testQS, userKey, adminLibID))
	if respOtherForce.Status != "failed" || respOtherForce.Error == nil || respOtherForce.Error.Code != subsonic.ErrForbidden {
		t.Fatalf("non-admin force on unowned lib = %+v, want ErrForbidden", respOtherForce)
	}

	// Non-admin CAN force-scan their own owned library.
	respOwnedForce := callREST(t, srv, http.MethodGet, fmt.Sprintf("onzoku/scan?%s&apiKey=%s&action=force&libraryId=%d", testQS, userKey, ownedLibID))
	if respOwnedForce.Status != "ok" || respOwnedForce.OnzokuScan == nil {
		t.Fatalf("non-admin force on owned lib = %+v, want ok", respOwnedForce)
	}
	if len(respOwnedForce.OnzokuScan.Libraries) != 1 || respOwnedForce.OnzokuScan.Libraries[0].LibraryID != ownedLibID {
		t.Fatalf("non-admin scan libraries = %+v, want only owned lib %d", respOwnedForce.OnzokuScan.Libraries, ownedLibID)
	}

	// Admin happy paths and validation errors.
	if resp := callREST(t, srv, http.MethodGet, "onzoku/scan?"+testQS+"&apiKey="+adminKey+"&action=status"); resp.Status != "ok" || resp.OnzokuScan == nil {
		t.Fatalf("admin scan status = %+v, want ok", resp)
	}
	if resp := callREST(t, srv, http.MethodGet, fmt.Sprintf("onzoku/scan?%s&apiKey=%s&action=trigger&libraryId=%d", testQS, adminKey, adminLibID)); resp.Status != "ok" {
		t.Fatalf("admin scan trigger = %+v, want ok", resp)
	}
	if resp := callREST(t, srv, http.MethodGet, fmt.Sprintf("onzoku/scan?%s&apiKey=%s&action=pause&libraryId=%d", testQS, adminKey, adminLibID)); resp.Status != "ok" {
		t.Fatalf("admin scan pause = %+v, want ok", resp)
	}
	if resp := callREST(t, srv, http.MethodGet, "onzoku/scan?"+testQS+"&apiKey="+adminKey+"&action=bogus"); resp.Status != "failed" || resp.Error == nil || resp.Error.Code != subsonic.ErrMissingParameter {
		t.Fatalf("admin scan bogus action = %+v, want ErrMissingParameter", resp)
	}
	if resp := callREST(t, srv, http.MethodGet, "onzoku/scan?"+testQS+"&apiKey="+adminKey+"&action=trigger&libraryId=999999"); resp.Status != "failed" || resp.Error == nil || resp.Error.Code != subsonic.ErrDataNotFound {
		t.Fatalf("admin scan unknown libraryId = %+v, want ErrDataNotFound", resp)
	}
}

func TestAdminOpsOnzokuLogsHandlers(t *testing.T) {
	srv := newTestServer(t)
	_, adminKey, _ := seedLibraryUser(t, srv, "logsadmin", true)
	_, userKey, _ := seedLibraryUser(t, srv, "logsuser", false)

	srv.logger.Info("admin_ops_test_info_marker", "component", "ops-test")
	srv.logger.Error("admin_ops_test_error_marker", "code", 500)

	// Unauthenticated & non-admin blocked from /rest/onzoku/logs and /rest/onzoku/logs/download.
	if resp := callREST(t, srv, http.MethodGet, "onzoku/logs?"+testQS); resp.Status != "failed" {
		t.Fatalf("unauth logs = %+v, want failed", resp)
	}
	if resp := callREST(t, srv, http.MethodGet, "onzoku/logs?"+testQS+"&apiKey="+userKey); resp.Status != "failed" || resp.Error == nil || resp.Error.Code != subsonic.ErrForbidden {
		t.Fatalf("non-admin logs = %+v, want ErrForbidden", resp)
	}
	if resp := callREST(t, srv, http.MethodGet, "onzoku/logs/download?"+testQS+"&apiKey="+userKey); resp.Status != "failed" || resp.Error == nil || resp.Error.Code != subsonic.ErrForbidden {
		t.Fatalf("non-admin logs/download = %+v, want ErrForbidden", resp)
	}

	// Admin queries logs with filter.
	resp := callREST(t, srv, http.MethodGet, "onzoku/logs?"+testQS+"&apiKey="+adminKey+"&level=error&q=admin_ops_test_error_marker&limit=10")
	if resp.Status != "ok" || resp.OnzokuLogEntries == nil {
		t.Fatalf("admin logs = %+v, want ok", resp)
	}
	if len(resp.OnzokuLogEntries.Entries) == 0 {
		t.Fatalf("expected matching error log entry, got 0 entries")
	}
	if !strings.Contains(resp.OnzokuLogEntries.Entries[0].Line, "admin_ops_test_error_marker") {
		t.Fatalf("unexpected log entry line: %q", resp.OnzokuLogEntries.Entries[0].Line)
	}

	// Invalid query parameter rejected.
	if bad := callREST(t, srv, http.MethodGet, "onzoku/logs?"+testQS+"&apiKey="+adminKey+"&after=not-a-number"); bad.Status != "failed" || bad.Error == nil || bad.Error.Code != subsonic.ErrMissingParameter {
		t.Fatalf("invalid after param = %+v, want ErrMissingParameter", bad)
	}

	// Admin downloads raw log text via full router.
	req := httptest.NewRequest(http.MethodGet, "http://localhost/rest/onzoku/logs/download?"+testQS+"&apiKey="+adminKey, nil)
	w := httptest.NewRecorder()
	srv.Router().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("logs/download status = %d, want 200", w.Code)
	}
	if ct := w.Header().Get("Content-Type"); !strings.Contains(ct, "text/plain") {
		t.Fatalf("logs/download Content-Type = %q, want text/plain", ct)
	}
	if cd := w.Header().Get("Content-Disposition"); !strings.Contains(cd, "onzoku.log") {
		t.Fatalf("logs/download Content-Disposition = %q, want filename onzoku.log", cd)
	}
	body := w.Body.String()
	if !strings.Contains(body, "admin_ops_test_info_marker") || !strings.Contains(body, "admin_ops_test_error_marker") {
		t.Fatalf("logs/download missing markers in body:\n%s", body)
	}
}

func TestAdminOpsOnzokuLibraryHandler(t *testing.T) {
	srv := newTestServer(t)
	_, adminKey, _ := seedLibraryUser(t, srv, "libadmin", true)
	_, userKey, _ := seedLibraryUser(t, srv, "libuser", false)

	// Non-admin forbidden.
	if resp := callREST(t, srv, http.MethodGet, "onzoku/library?"+testQS+"&apiKey="+userKey+"&action=list"); resp.Status != "failed" || resp.Error == nil || resp.Error.Code != subsonic.ErrForbidden {
		t.Fatalf("non-admin library list = %+v, want ErrForbidden", resp)
	}

	// Admin list.
	listResp := callREST(t, srv, http.MethodGet, "onzoku/library?"+testQS+"&apiKey="+adminKey+"&action=list")
	if listResp.Status != "ok" || listResp.OnzokuLibraries == nil || len(listResp.OnzokuLibraries.Library) < 2 {
		t.Fatalf("admin library list = %+v, want >= 2 libraries", listResp)
	}

	// Invalid/relative path rejected.
	if bad := callREST(t, srv, http.MethodGet, "onzoku/library?"+testQS+"&apiKey="+adminKey+"&action=add&path=relative/path"); bad.Status != "failed" || bad.Error == nil || bad.Error.Code != subsonic.ErrMissingParameter {
		t.Fatalf("relative library add = %+v, want ErrMissingParameter", bad)
	}

	// Admin add valid temp directory.
	newDir := t.TempDir()
	addResp := callREST(t, srv, http.MethodGet, "onzoku/library?"+testQS+"&apiKey="+adminKey+"&action=add&path="+url.QueryEscape(newDir))
	if addResp.Status != "ok" || addResp.OnzokuLibraries == nil || len(addResp.OnzokuLibraries.Library) != 1 {
		t.Fatalf("admin library add = %+v, want 1 created library", addResp)
	}
	addedID := addResp.OnzokuLibraries.Library[0].ID

	// Admin share / unshare.
	if resp := callREST(t, srv, http.MethodGet, fmt.Sprintf("onzoku/library?%s&apiKey=%s&action=share&id=%d", testQS, adminKey, addedID)); resp.Status != "ok" {
		t.Fatalf("admin library share = %+v, want ok", resp)
	}
	if resp := callREST(t, srv, http.MethodGet, fmt.Sprintf("onzoku/library?%s&apiKey=%s&action=unshare&id=%d", testQS, adminKey, addedID)); resp.Status != "ok" {
		t.Fatalf("admin library unshare = %+v, want ok", resp)
	}

	// Admin remove.
	if resp := callREST(t, srv, http.MethodGet, fmt.Sprintf("onzoku/library?%s&apiKey=%s&action=remove&id=%d", testQS, adminKey, addedID)); resp.Status != "ok" {
		t.Fatalf("admin library remove = %+v, want ok", resp)
	}
	if resp := callREST(t, srv, http.MethodGet, fmt.Sprintf("onzoku/library?%s&apiKey=%s&action=remove&id=%d", testQS, adminKey, addedID)); resp.Status != "failed" || resp.Error == nil || resp.Error.Code != subsonic.ErrDataNotFound {
		t.Fatalf("remove already-deleted library = %+v, want ErrDataNotFound", resp)
	}
}

func TestAdminOpsOnzokuUploadLibraryHandler(t *testing.T) {
	srv := newTestServer(t)
	ctx := context.Background()
	_, _, _ = seedLibraryUser(t, srv, "uppeer", false)
	ownerID, ownerKey, _ := seedLibraryUser(t, srv, "upowner", false)

	// Unauthenticated rejected.
	if resp := callREST(t, srv, http.MethodGet, "onzoku/uploadLibrary?"+testQS); resp.Status != "failed" {
		t.Fatalf("unauth uploadLibrary = %+v, want failed", resp)
	}

	// Before owning a library: status returns ok (empty), share returns ErrDataNotFound.
	if resp := callREST(t, srv, http.MethodGet, "onzoku/uploadLibrary?"+testQS+"&apiKey="+ownerKey); resp.Status != "ok" {
		t.Fatalf("uploadLibrary status without owned lib = %+v, want ok", resp)
	}
	if resp := callREST(t, srv, http.MethodGet, "onzoku/uploadLibrary?"+testQS+"&apiKey="+ownerKey+"&action=share"); resp.Status != "failed" || resp.Error == nil || resp.Error.Code != subsonic.ErrDataNotFound {
		t.Fatalf("uploadLibrary share without owned lib = %+v, want ErrDataNotFound", resp)
	}

	// Seed an owned upload library for ownerID.
	uploadDir := t.TempDir()
	uploadLibID, err := srv.store.Scanner.UpsertLibraryOwned(ctx, "OwnerUploads", uploadDir, ownerID)
	if err != nil {
		t.Fatalf("UpsertLibraryOwned: %v", err)
	}
	if err := srv.store.Users.GrantLibraryAccess(ctx, ownerID, uploadLibID); err != nil {
		t.Fatalf("GrantLibraryAccess: %v", err)
	}

	// Status reports non-shared owned library.
	statusResp := callREST(t, srv, http.MethodGet, "onzoku/uploadLibrary?"+testQS+"&apiKey="+ownerKey)
	if statusResp.Status != "ok" || statusResp.OnzokuUploadLibrary == nil {
		t.Fatalf("uploadLibrary status = %+v, want ok with OnzokuUploadLibrary", statusResp)
	}
	if statusResp.OnzokuUploadLibrary.ID != uploadLibID || statusResp.OnzokuUploadLibrary.Owner != "upowner" || statusResp.OnzokuUploadLibrary.Shared {
		t.Fatalf("unexpected uploadLibrary status: %+v", statusResp.OnzokuUploadLibrary)
	}

	// Share -> Shared becomes true.
	if resp := callREST(t, srv, http.MethodGet, "onzoku/uploadLibrary?"+testQS+"&apiKey="+ownerKey+"&action=share"); resp.Status != "ok" {
		t.Fatalf("uploadLibrary share = %+v, want ok", resp)
	}
	sharedStatus := callREST(t, srv, http.MethodGet, "onzoku/uploadLibrary?"+testQS+"&apiKey="+ownerKey)
	if sharedStatus.OnzokuUploadLibrary == nil || !sharedStatus.OnzokuUploadLibrary.Shared || sharedStatus.OnzokuUploadLibrary.AccessCount != sharedStatus.OnzokuUploadLibrary.UserCount {
		t.Fatalf("after share = %+v, want Shared=true and AccessCount==UserCount", sharedStatus.OnzokuUploadLibrary)
	}

	// Unshare -> Shared becomes false.
	if resp := callREST(t, srv, http.MethodGet, "onzoku/uploadLibrary?"+testQS+"&apiKey="+ownerKey+"&action=unshare"); resp.Status != "ok" {
		t.Fatalf("uploadLibrary unshare = %+v, want ok", resp)
	}
	unsharedStatus := callREST(t, srv, http.MethodGet, "onzoku/uploadLibrary?"+testQS+"&apiKey="+ownerKey)
	if unsharedStatus.OnzokuUploadLibrary == nil || unsharedStatus.OnzokuUploadLibrary.Shared {
		t.Fatalf("after unshare = %+v, want Shared=false", unsharedStatus.OnzokuUploadLibrary)
	}

	// Invalid action rejected.
	if resp := callREST(t, srv, http.MethodGet, "onzoku/uploadLibrary?"+testQS+"&apiKey="+ownerKey+"&action=invalid"); resp.Status != "failed" || resp.Error == nil || resp.Error.Code != subsonic.ErrMissingParameter {
		t.Fatalf("invalid uploadLibrary action = %+v, want ErrMissingParameter", resp)
	}
}

func TestAdminOpsFullRouterHealthReadyMetrics(t *testing.T) {
	srv := newTestServer(t)
	router := srv.Router()

	// GET /healthz via full router -> 200 {"status":"ok"}
	wHealth := httptest.NewRecorder()
	router.ServeHTTP(wHealth, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if wHealth.Code != http.StatusOK {
		t.Fatalf("GET /healthz = %d, want 200", wHealth.Code)
	}
	var healthPayload map[string]string
	if err := json.Unmarshal(wHealth.Body.Bytes(), &healthPayload); err != nil || healthPayload["status"] != "ok" {
		t.Fatalf("GET /healthz body = %q, err=%v", wHealth.Body.String(), err)
	}

	// GET /readyz via full router -> 200 {"status":"ok"}
	wReady := httptest.NewRecorder()
	router.ServeHTTP(wReady, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if wReady.Code != http.StatusOK {
		t.Fatalf("GET /readyz = %d, want 200", wReady.Code)
	}

	// GET /metrics via full router -> 200 text/plain with expected metrics
	wMetrics := httptest.NewRecorder()
	router.ServeHTTP(wMetrics, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if wMetrics.Code != http.StatusOK {
		t.Fatalf("GET /metrics = %d, want 200", wMetrics.Code)
	}
	if ct := wMetrics.Header().Get("Content-Type"); !strings.Contains(ct, "text/plain") {
		t.Fatalf("GET /metrics Content-Type = %q", ct)
	}
	metricsBody := wMetrics.Body.String()
	for _, want := range []string{
		"onzoku_active_streams ",
		"onzoku_library_tracks ",
		"onzoku_uptime_seconds ",
	} {
		if !strings.Contains(metricsBody, want) {
			t.Errorf("GET /metrics missing %q:\n%s", want, metricsBody)
		}
	}

	// After Shutdown, GET /readyz via full router returns 503.
	srv.Shutdown()
	wDown := httptest.NewRecorder()
	router.ServeHTTP(wDown, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if wDown.Code != http.StatusServiceUnavailable {
		t.Fatalf("GET /readyz after Shutdown = %d, want 503", wDown.Code)
	}
}
