package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ctag07/Lyra/internal/subsonic"
	"github.com/ctag07/Lyra/internal/types"
)

// respondCtx builds a request context carrying parsed params (as the
// middleware would), so respond() picks up the requested format.
func respondCtx(t *testing.T, format string) context.Context {
	t.Helper()
	ctx := subsonic.NewContext(context.Background(), &types.User{}, &subsonic.Params{Format: format})
	return ctx
}

func TestRespondOKFormats(t *testing.T) {
	s := &Server{}

	t.Run("xml", func(t *testing.T) {
		r := httptest.NewRequest(http.MethodGet, "/rest/ping.view", nil)
		r = r.WithContext(respondCtx(t, "xml"))
		w := httptest.NewRecorder()
		s.respondOK(w, r)
		if ct := w.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/xml") {
			t.Errorf("Content-Type = %q", ct)
		}
		body := w.Body.String()
		if !strings.Contains(body, `status="ok"`) || !strings.Contains(body, `serverVersion="`) {
			t.Errorf("body = %q", body)
		}
	})

	t.Run("json", func(t *testing.T) {
		r := httptest.NewRequest(http.MethodGet, "/rest/ping.view", nil)
		r = r.WithContext(respondCtx(t, "json"))
		w := httptest.NewRecorder()
		s.respondOK(w, r)
		if ct := w.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
			t.Errorf("Content-Type = %q", ct)
		}
		var m map[string]struct {
			Status string `json:"status"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &m); err != nil {
			t.Fatalf("json: %v — body %q", err, w.Body.String())
		}
		if m["subsonic-response"].Status != "ok" {
			t.Errorf("status = %q", m["subsonic-response"].Status)
		}
	})

	t.Run("jsonp", func(t *testing.T) {
		r := httptest.NewRequest(http.MethodGet, "/rest/ping.view?callback=mycb", nil)
		if err := r.ParseForm(); err != nil {
			t.Fatal(err)
		}
		r = r.WithContext(respondCtx(t, "jsonp"))
		w := httptest.NewRecorder()
		s.respondOK(w, r)
		body := w.Body.String()
		if !strings.HasPrefix(body, "mycb(") || !strings.HasSuffix(body, ");") {
			t.Errorf("jsonp body = %q", body)
		}
		if ct := w.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/javascript") {
			t.Errorf("Content-Type = %q", ct)
		}
	})

	t.Run("no-params-defaults-to-xml", func(t *testing.T) {
		r := httptest.NewRequest(http.MethodGet, "/rest/ping.view", nil)
		w := httptest.NewRecorder()
		s.respondOK(w, r)
		if !strings.Contains(w.Body.String(), `status="ok"`) {
			t.Errorf("body = %q", w.Body.String())
		}
	})
}

func TestRespondErrorEnvelope(t *testing.T) {
	s := &Server{}

	t.Run("xml", func(t *testing.T) {
		r := httptest.NewRequest(http.MethodGet, "/rest/ping.view", nil)
		r = r.WithContext(respondCtx(t, "xml"))
		w := httptest.NewRecorder()
		s.respondError(w, r, subsonic.NewError(subsonic.ErrInvalidApiKey))
		body := w.Body.String()
		if !strings.Contains(body, `status="failed"`) || !strings.Contains(body, `code="44"`) {
			t.Errorf("body = %q", body)
		}
	})

	t.Run("json", func(t *testing.T) {
		r := httptest.NewRequest(http.MethodGet, "/rest/ping.view", nil)
		r = r.WithContext(respondCtx(t, "json"))
		w := httptest.NewRecorder()
		s.respondError(w, r, subsonic.NewError(subsonic.ErrInvalidApiKey))
		var m map[string]struct {
			Status string `json:"status"`
			Error  struct {
				Code int `json:"code"`
			} `json:"error"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &m); err != nil {
			t.Fatalf("json: %v — %q", err, w.Body.String())
		}
		if m["subsonic-response"].Status != "failed" || m["subsonic-response"].Error.Code != 44 {
			t.Errorf("envelope = %+v", m)
		}
	})
}
