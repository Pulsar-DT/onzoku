package webhooks

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/pulsar-dt/onzoku/internal/db"
)

const (
	EventScanCompleted     = "scan.completed"
	EventUploadCompleted   = "upload.completed"
	EventPodcastDownloaded = "podcast.downloaded"
	EventScrobbleCreated   = "scrobble.created"
	EventSessionCreated    = "session.created"
	EventWebhookTest       = "webhook.test"

	HeaderSignature = "X-Onzoku-Signature"
	HeaderEvent     = "X-Onzoku-Event"
	HeaderDelivery  = "X-Onzoku-Delivery"
)

// KnownEvents lists all webhook events emitted by Onzoku.
var KnownEvents = []string{
	EventScanCompleted,
	EventUploadCompleted,
	EventPodcastDownloaded,
	EventScrobbleCreated,
	EventSessionCreated,
}

// Provider fetches enabled webhook targets from storage.
type Provider interface {
	ListEnabled(ctx context.Context) ([]*db.WebhookModel, error)
}

// Options configures the webhook dispatcher.
type Options struct {
	AllowPrivate   bool
	QueueSize      int
	Workers        int
	Timeout        time.Duration
	MaxAttempts    int
	RetryBaseDelay time.Duration
	Logger         *slog.Logger
}

// DeliveryResult summarizes a single webhook delivery attempt sequence.
type DeliveryResult struct {
	DeliveryID string `json:"deliveryId"`
	Event      string `json:"event"`
	URL        string `json:"url"`
	StatusCode int    `json:"statusCode,omitempty"`
	Attempts   int    `json:"attempts"`
	Success    bool   `json:"success"`
	DurationMs int64  `json:"durationMs"`
	Error      string `json:"error,omitempty"`
}

type payloadEnvelope struct {
	ID        string    `json:"id"`
	Event     string    `json:"event"`
	Timestamp time.Time `json:"timestamp"`
	Data      any       `json:"data,omitempty"`
}

type queuedEvent struct {
	event string
	data  any
}

// Dispatcher asynchronously fans out signed webhook HTTP POST deliveries.
type Dispatcher struct {
	provider       Provider
	allowPrivate   bool
	timeout        time.Duration
	maxAttempts    int
	retryBaseDelay time.Duration
	client         *http.Client
	log            *slog.Logger

	ctx    context.Context
	cancel context.CancelFunc
	queue  chan queuedEvent
	wg     sync.WaitGroup

	mu     sync.RWMutex
	closed bool
}

// NewDispatcher constructs and starts a bounded async webhook dispatcher.
func NewDispatcher(provider Provider, opts Options) *Dispatcher {
	if opts.QueueSize <= 0 {
		opts.QueueSize = 256
	}
	if opts.Workers <= 0 {
		opts.Workers = 2
	}
	if opts.Timeout <= 0 {
		opts.Timeout = 10 * time.Second
	}
	if opts.MaxAttempts <= 0 {
		opts.MaxAttempts = 3
	}
	if opts.RetryBaseDelay <= 0 {
		opts.RetryBaseDelay = 500 * time.Millisecond
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}

	ctx, cancel := context.WithCancel(context.Background())
	d := &Dispatcher{
		provider:       provider,
		allowPrivate:   opts.AllowPrivate,
		timeout:        opts.Timeout,
		maxAttempts:    opts.MaxAttempts,
		retryBaseDelay: opts.RetryBaseDelay,
		client:         newHTTPClient(opts.Timeout, opts.AllowPrivate),
		log:            opts.Logger,
		ctx:            ctx,
		cancel:         cancel,
		queue:          make(chan queuedEvent, opts.QueueSize),
	}

	for i := 0; i < opts.Workers; i++ {
		d.wg.Add(1)
		go d.worker()
	}
	return d
}

// AllowPrivate reports whether private/loopback webhook destinations are permitted.
func (d *Dispatcher) AllowPrivate() bool {
	return d != nil && d.allowPrivate
}

// Emit enqueues an event for asynchronous delivery to all matching enabled webhooks.
// It never blocks the caller; if the queue is full or the dispatcher is closed, the event is dropped.
func (d *Dispatcher) Emit(event string, data any) {
	if d == nil {
		return
	}
	d.mu.RLock()
	defer d.mu.RUnlock()
	if d.closed {
		return
	}
	select {
	case d.queue <- queuedEvent{event: event, data: data}:
	default:
		d.log.Warn("webhook queue full, dropping event", "event", event)
	}
}

// Shutdown stops accepting new events, cancels pending retries, and waits for workers to exit.
func (d *Dispatcher) Shutdown(ctx context.Context) error {
	if d == nil {
		return nil
	}
	d.mu.Lock()
	if !d.closed {
		d.closed = true
		close(d.queue)
	}
	d.mu.Unlock()

	d.cancel()

	done := make(chan struct{})
	go func() {
		d.wg.Wait()
		close(done)
	}()

	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (d *Dispatcher) worker() {
	defer d.wg.Done()
	for ev := range d.queue {
		if d.ctx.Err() != nil {
			return
		}
		d.dispatchEvent(d.ctx, ev)
	}
}

func (d *Dispatcher) dispatchEvent(ctx context.Context, ev queuedEvent) {
	if d.provider == nil {
		return
	}
	hooks, err := d.provider.ListEnabled(ctx)
	if err != nil {
		if ctx.Err() == nil {
			d.log.Warn("webhooks: list enabled failed", "event", ev.event, "err", err)
		}
		return
	}
	for _, hook := range hooks {
		if !hook.HasEvent(ev.event) {
			continue
		}
		res := d.deliver(ctx, hook, ev.event, ev.data, d.maxAttempts)
		if !res.Success && ctx.Err() == nil {
			d.log.Warn("webhook delivery failed",
				"webhook_id", hook.ID,
				"event", ev.event,
				"delivery_id", res.DeliveryID,
				"attempts", res.Attempts,
				"status", res.StatusCode,
				"err", res.Error,
			)
		}
	}
}

// TestDelivery synchronously sends a signed webhook.test event to hook and returns the result.
func (d *Dispatcher) TestDelivery(ctx context.Context, hook *db.WebhookModel) DeliveryResult {
	return d.deliver(ctx, hook, EventWebhookTest, map[string]any{
		"message":   "Onzoku webhook test delivery",
		"webhookId": hook.ID,
	}, 1)
}

func (d *Dispatcher) deliver(ctx context.Context, hook *db.WebhookModel, event string, data any, maxAttempts int) DeliveryResult {
	start := time.Now()
	deliveryID := newDeliveryID()
	res := DeliveryResult{
		DeliveryID: deliveryID,
		Event:      event,
		URL:        hook.URL,
	}

	if err := ValidateURL(hook.URL, d.allowPrivate); err != nil {
		res.Error = err.Error()
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}

	body, err := json.Marshal(payloadEnvelope{
		ID:        deliveryID,
		Event:     event,
		Timestamp: time.Now().UTC(),
		Data:      data,
	})
	if err != nil {
		res.Error = fmt.Sprintf("marshal payload: %v", err)
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}

	sig := ""
	if hook.Secret != "" {
		sig = SignPayload(hook.Secret, body)
	}

	if maxAttempts < 1 {
		maxAttempts = 1
	}

	for attempt := 1; attempt <= maxAttempts; attempt++ {
		res.Attempts = attempt
		reqCtx, cancel := context.WithTimeout(ctx, d.timeout)
		req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, hook.URL, bytes.NewReader(body))
		if err != nil {
			cancel()
			res.Error = err.Error()
			break
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("User-Agent", "Onzoku-Webhooks/1.0")
		req.Header.Set(HeaderEvent, event)
		req.Header.Set(HeaderDelivery, deliveryID)
		if sig != "" {
			req.Header.Set(HeaderSignature, sig)
		}

		resp, err := d.client.Do(req)
		if err != nil {
			cancel()
			res.Error = err.Error()
			res.StatusCode = 0
		} else {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 8192))
			_ = resp.Body.Close()
			cancel()

			res.StatusCode = resp.StatusCode
			if resp.StatusCode >= 200 && resp.StatusCode < 300 {
				res.Success = true
				res.Error = ""
				res.DurationMs = time.Since(start).Milliseconds()
				return res
			}
			res.Error = fmt.Sprintf("unexpected HTTP status %d", resp.StatusCode)
			// Only retry on 5xx and 429; 4xx (other than 429) is terminal.
			if resp.StatusCode >= 400 && resp.StatusCode < 500 && resp.StatusCode != http.StatusTooManyRequests {
				break
			}
		}

		if attempt < maxAttempts {
			backoff := d.retryBaseDelay * time.Duration(1<<(attempt-1))
			select {
			case <-ctx.Done():
				res.Error = ctx.Err().Error()
				res.DurationMs = time.Since(start).Milliseconds()
				return res
			case <-time.After(backoff):
			}
		}
	}

	res.DurationMs = time.Since(start).Milliseconds()
	return res
}

// SignPayload returns the X-Onzoku-Signature header value ("sha256=<hex>") for payload using secret.
func SignPayload(secret string, payload []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(payload)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

func newDeliveryID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("del-%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b[:])
}
