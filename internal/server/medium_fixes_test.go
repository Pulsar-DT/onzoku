package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/pulsar-dt/onzoku/internal/config"
)

func TestWebhookJSONActionDispatch(t *testing.T) {
	t.Setenv("ONZOKU_WEBHOOKS_ALLOW_PRIVATE", "true")
	srv := newTestServer(t)
	t.Cleanup(srv.Shutdown)
	_, adminKey, _ := seedLibraryUser(t, srv, "wh-action-admin", true)

	var hits atomic.Int32
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(receiver.Close)

	authQS := "?apiKey=" + adminKey + "&v=1.16.1&c=test"

	// 1. Unknown action in JSON body must return 400 and not create a webhook.
	reqBad := httptest.NewRequest(http.MethodPost, "/api/admin/webhooks"+authQS,
		strings.NewReader(`{"action":"bogus","url":"`+receiver.URL+`"}`))
	reqBad.Header.Set("Content-Type", "application/json")
	recBad := httptest.NewRecorder()
	srv.Router().ServeHTTP(recBad, reqBad)
	if recBad.Code != http.StatusBadRequest {
		t.Fatalf("unknown action: status=%d want 400 body=%s", recBad.Code, recBad.Body.String())
	}
	if !strings.Contains(recBad.Body.String(), "unknown action") {
		t.Errorf("unknown action body = %s, want 'unknown action'", recBad.Body.String())
	}

	// 2. Normalized " CREATE " action creates a webhook.
	reqCreate := httptest.NewRequest(http.MethodPost, "/api/admin/webhooks"+authQS,
		strings.NewReader(`{"action":"  CREATE ","url":"`+receiver.URL+`","events":["scrobble.created"]}`))
	reqCreate.Header.Set("Content-Type", "application/json")
	recCreate := httptest.NewRecorder()
	srv.Router().ServeHTTP(recCreate, reqCreate)
	if recCreate.Code != http.StatusCreated {
		t.Fatalf("create action: status=%d want 201 body=%s", recCreate.Code, recCreate.Body.String())
	}
	var created struct {
		Webhook webhookAPIView `json:"webhook"`
	}
	if err := json.Unmarshal(recCreate.Body.Bytes(), &created); err != nil {
		t.Fatalf("unmarshal create: %v", err)
	}
	if created.Webhook.ID == "" {
		t.Fatalf("expected webhook ID in create response: %s", recCreate.Body.String())
	}

	// 3. JSON body action "TEST" with id in body triggers test delivery.
	reqTestBody := httptest.NewRequest(http.MethodPost, "/api/admin/webhooks"+authQS,
		strings.NewReader(`{"action":" TEST ","id":"`+created.Webhook.ID+`"}`))
	reqTestBody.Header.Set("Content-Type", "application/json")
	recTestBody := httptest.NewRecorder()
	srv.Router().ServeHTTP(recTestBody, reqTestBody)
	if recTestBody.Code != http.StatusOK {
		t.Fatalf("test action with body id: status=%d want 200 body=%s", recTestBody.Code, recTestBody.Body.String())
	}
	if hits.Load() != 1 {
		t.Fatalf("expected 1 test delivery hit, got %d", hits.Load())
	}

	// 4. JSON body action "test" on /api/admin/webhooks/{id} uses pathID fallback when p.ID == "".
	reqTestPath := httptest.NewRequest(http.MethodPost, "/api/admin/webhooks/"+created.Webhook.ID+authQS,
		strings.NewReader(`{"action":"test"}`))
	reqTestPath.Header.Set("Content-Type", "application/json")
	recTestPath := httptest.NewRecorder()
	srv.Router().ServeHTTP(recTestPath, reqTestPath)
	if recTestPath.Code != http.StatusOK {
		t.Fatalf("test action with pathID fallback: status=%d want 200 body=%s", recTestPath.Code, recTestPath.Body.String())
	}
	if hits.Load() != 2 {
		t.Fatalf("expected 2 test delivery hits, got %d", hits.Load())
	}

	// 5. JSON body action " UPDATE " with pathID fallback updates webhook.
	reqUpdate := httptest.NewRequest(http.MethodPost, "/api/admin/webhooks/"+created.Webhook.ID+authQS,
		strings.NewReader(`{"action":" UPDATE ","enabled":false}`))
	reqUpdate.Header.Set("Content-Type", "application/json")
	recUpdate := httptest.NewRecorder()
	srv.Router().ServeHTTP(recUpdate, reqUpdate)
	if recUpdate.Code != http.StatusOK {
		t.Fatalf("update action: status=%d want 200 body=%s", recUpdate.Code, recUpdate.Body.String())
	}
	var updated struct {
		Webhook webhookAPIView `json:"webhook"`
	}
	if err := json.Unmarshal(recUpdate.Body.Bytes(), &updated); err != nil {
		t.Fatalf("unmarshal update: %v", err)
	}
	if updated.Webhook.Enabled {
		t.Errorf("expected enabled=false after update")
	}

	// 6. JSON body action " DELETE " with pathID fallback deletes webhook.
	reqDelete := httptest.NewRequest(http.MethodPost, "/api/admin/webhooks/"+created.Webhook.ID+authQS,
		strings.NewReader(`{"action":" DELETE "}`))
	reqDelete.Header.Set("Content-Type", "application/json")
	recDelete := httptest.NewRecorder()
	srv.Router().ServeHTTP(recDelete, reqDelete)
	if recDelete.Code != http.StatusOK {
		t.Fatalf("delete action: status=%d want 200 body=%s", recDelete.Code, recDelete.Body.String())
	}
}

func TestServerListenAddrIPv6(t *testing.T) {
	cases := []struct {
		host string
		port int
		want string
	}{
		{"::", 4100, "[::]:4100"},
		{"::1", 4100, "[::1]:4100"},
		{"0.0.0.0", 4100, "0.0.0.0:4100"},
		{"127.0.0.1", 8080, "127.0.0.1:8080"},
	}
	for _, tc := range cases {
		s := &Server{config: &config.Config{Host: tc.host, Port: tc.port}}
		if got := s.listenAddr(); got != tc.want {
			t.Errorf("listenAddr(%q, %d) = %q, want %q", tc.host, tc.port, got, tc.want)
		}
	}
}
