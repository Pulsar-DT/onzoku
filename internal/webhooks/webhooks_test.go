package webhooks

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pulsar-dt/onzoku/internal/db"
)

type staticProvider struct {
	mu    sync.RWMutex
	hooks []*db.WebhookModel
}

func (p *staticProvider) ListEnabled(_ context.Context) ([]*db.WebhookModel, error) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	out := make([]*db.WebhookModel, 0, len(p.hooks))
	for _, h := range p.hooks {
		if h.Enabled {
			out = append(out, h)
		}
	}
	return out, nil
}

func TestValidateURLSSRF(t *testing.T) {
	blocked := []string{
		"http://127.0.0.1:8080/hook",
		"http://localhost/hook",
		"https://sub.localhost/hook",
		"http://10.0.0.5/hook",
		"http://172.16.1.2/hook",
		"http://192.168.1.10/hook",
		"http://169.254.169.254/latest/meta-data/",
		"http://[::1]:9000/hook",
		"http://[fe80::1]/hook",
		"http://myservice.local/hook",
		"ftp://example.com/hook",
		"",
		"not-a-url",
	}
	for _, u := range blocked {
		if err := ValidateURL(u, false); err == nil {
			t.Errorf("ValidateURL(%q, false) = nil, expected error", u)
		}
	}

	if err := ValidateURL("https://hooks.example.com/onzoku", false); err != nil {
		t.Errorf("ValidateURL(public, false) unexpected error: %v", err)
	}
	if err := ValidateURL("http://127.0.0.1:8080/hook", true); err != nil {
		t.Errorf("ValidateURL(loopback, true) unexpected error: %v", err)
	}
	if err := ValidateURL("ftp://127.0.0.1/hook", true); err == nil {
		t.Errorf("ValidateURL(ftp, true) = nil, expected scheme error")
	}
}

func TestValidateURLSSRFIPv6TransitionAndZonedLiterals(t *testing.T) {
	blocked := []string{
		"http://255.255.255.255/hook",
		"http://[::127.0.0.1]/hook",
		"http://[::ffff:0:127.0.0.1]/hook",
		"http://[64:ff9b::127.0.0.1]/hook",
		"http://[64:ff9b:1::10.0.0.1]/hook",
		"http://[100::1]/hook",
		"http://[2001::1]/hook",
		"http://[2002:7f00:1::1]/hook",
		"http://[fec0::1]/hook",
		"http://[fe80::1%25eth0]/hook",
		"http://[fe80::1%25lo0]:8080/hook",
		"http://[fec0::1%25eth0]/hook",
	}
	for _, u := range blocked {
		err := ValidateURL(u, false)
		if !errors.Is(err, ErrSSRFBlocked) {
			t.Errorf("ValidateURL(%q, false) = %v, want ErrSSRFBlocked", u, err)
		}
	}

	if err := ValidateURL("https://[2606:4700:4700::1111]/hook", false); err != nil {
		t.Errorf("ValidateURL(public IPv6, false) unexpected error: %v", err)
	}
}

func TestDispatcherHMACSigningHeadersAndRetries(t *testing.T) {
	const secret = "super-secret-signing-key"
	var attempts atomic.Int32
	receivedCh := make(chan struct {
		sig      string
		event    string
		delivery string
		body     []byte
	}, 4)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		n := attempts.Add(1)
		if n < 3 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		receivedCh <- struct {
			sig      string
			event    string
			delivery string
			body     []byte
		}{
			sig:      r.Header.Get(HeaderSignature),
			event:    r.Header.Get(HeaderEvent),
			delivery: r.Header.Get(HeaderDelivery),
			body:     body,
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	provider := &staticProvider{
		hooks: []*db.WebhookModel{
			{
				ID:      "wh-1",
				URL:     srv.URL,
				Secret:  secret,
				Events:  []string{EventScrobbleCreated},
				Enabled: true,
			},
		},
	}

	disp := NewDispatcher(provider, Options{
		AllowPrivate:   true,
		QueueSize:      16,
		Workers:        2,
		Timeout:        2 * time.Second,
		MaxAttempts:    3,
		RetryBaseDelay: 10 * time.Millisecond,
		Logger:         slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if err := disp.Shutdown(ctx); err != nil {
			t.Errorf("Shutdown error: %v", err)
		}
	}()

	// Non-subscribed event should not be delivered.
	disp.Emit(EventScanCompleted, map[string]any{"libraryId": 1})
	// Subscribed event should retry twice on 503 and succeed on attempt 3.
	disp.Emit(EventScrobbleCreated, map[string]any{"trackId": "tr-42"})

	select {
	case got := <-receivedCh:
		if got.event != EventScrobbleCreated {
			t.Fatalf("event header = %q, want %q", got.event, EventScrobbleCreated)
		}
		if got.delivery == "" {
			t.Fatalf("expected non-empty %s header", HeaderDelivery)
		}
		wantSig := SignPayload(secret, got.body)
		if got.sig != wantSig {
			t.Fatalf("signature = %q, want %q", got.sig, wantSig)
		}
		var env struct {
			ID    string         `json:"id"`
			Event string         `json:"event"`
			Data  map[string]any `json:"data"`
		}
		if err := json.Unmarshal(got.body, &env); err != nil {
			t.Fatalf("unmarshal payload: %v", err)
		}
		if env.ID != got.delivery || env.Event != EventScrobbleCreated || env.Data["trackId"] != "tr-42" {
			t.Fatalf("unexpected payload envelope: %+v", env)
		}
		if attempts.Load() != 3 {
			t.Fatalf("attempts = %d, want 3", attempts.Load())
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for webhook delivery (attempts=%d)", attempts.Load())
	}
}

func TestDispatcherSSRFBlockedAtDelivery(t *testing.T) {
	var hit atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hit.Store(true)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	disp := NewDispatcher(nil, Options{
		AllowPrivate: false,
		Timeout:      time.Second,
		Logger:       slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	defer func() { _ = disp.Shutdown(context.Background()) }()

	res := disp.TestDelivery(context.Background(), &db.WebhookModel{
		ID:      "wh-ssrf",
		URL:     srv.URL,
		Secret:  "abc",
		Enabled: true,
	})
	if res.Success {
		t.Fatalf("expected SSRF-blocked delivery to fail, got %+v", res)
	}
	if hit.Load() {
		t.Fatalf("local server should NOT have been contacted when AllowPrivate=false")
	}
}
