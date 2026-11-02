// Package logging provides Lyra's structured logging (tech-spec §4.3,
// locked format: docs/milestones/m0-foundation.md §3).
//
// Every line carries time, level, component, message and key-values in
// slog text format, fanned out to (a) stdout, (b) $DATA/logs/lyra.log,
// and (c) an in-memory ring buffer consumed by the M7 admin API.
package logging

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"sync"
	"time"
)

// Entry is one ring-buffer line.
type Entry struct {
	Time  time.Time
	Level slog.Level
	Line  string
}

// Ring is a fixed-capacity, thread-safe FIFO log ring (oldest evicted
// first once full).
type Ring struct {
	mu    sync.Mutex
	buf   []Entry
	cap   int
	next  int // next write slot
	count int
}

func NewRing(capacity int) *Ring {
	if capacity < 1 {
		capacity = 1
	}
	return &Ring{buf: make([]Entry, capacity), cap: capacity}
}

func (r *Ring) Append(e Entry) {
	r.mu.Lock()
	r.buf[r.next] = e
	r.next = (r.next + 1) % r.cap
	if r.count < r.cap {
		r.count++
	}
	r.mu.Unlock()
}

// Entries returns a copy of the ring contents, oldest first.
func (r *Ring) Entries() []Entry {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]Entry, 0, r.count)
	start := (r.next - r.count + r.cap) % r.cap
	for i := 0; i < r.count; i++ {
		out = append(out, r.buf[(start+i)%r.cap])
	}
	return out
}

// Capacity returns the configured ring size.
func (r *Ring) Capacity() int { return r.cap }

// capture is a slog.Handler that delegates all formatting to a standard
// text handler (canonical slog text style) writing into a shared,
// mutex-protected buffer, then fans the captured line out to the
// persistent sinks and the ring. WithAttrs/WithGroup copies of the
// handler share the same buffer; Handle resets it atomically, so
// concurrent records are safe.
type capture struct {
	mu    *sync.Mutex
	buf   *bytes.Buffer
	inner *slog.TextHandler
	w     io.Writer
	ring  *Ring
}

func (c *capture) Enabled(ctx context.Context, level slog.Level) bool {
	return c.inner.Enabled(ctx, level)
}

func (c *capture) WithAttrs(attrs []slog.Attr) slog.Handler {
	return &capture{mu: c.mu, buf: c.buf, inner: c.inner.WithAttrs(attrs).(*slog.TextHandler), w: c.w, ring: c.ring}
}

func (c *capture) WithGroup(name string) slog.Handler {
	return &capture{mu: c.mu, buf: c.buf, inner: c.inner.WithGroup(name).(*slog.TextHandler), w: c.w, ring: c.ring}
}

func (c *capture) Handle(ctx context.Context, r slog.Record) error {
	c.mu.Lock()
	c.buf.Reset()
	err := c.inner.Handle(ctx, r)
	data := make([]byte, c.buf.Len())
	copy(data, c.buf.Bytes())
	c.mu.Unlock()
	if err != nil {
		return err
	}
	line := string(data)
	if n := len(line); n > 0 && line[n-1] == '\n' {
		line = line[:n-1]
	}
	if _, err := c.w.Write(data); err != nil {
		return err
	}
	c.ring.Append(Entry{Time: r.Time, Level: r.Level, Line: line})
	return nil
}

// Logger bundles the root slog.Logger with its ring buffer and file.
type Logger struct {
	*slog.Logger
	ring *Ring
	file *os.File
}

// New builds the logger: the given level, stdout + $DATA/logs/lyra.log
// sinks, and a ring of the given capacity.
func New(level string, logFile string, ringCapacity int) (*Logger, error) {
	var lvl slog.Level
	switch level {
	case "debug":
		lvl = slog.LevelDebug
	case "info":
		lvl = slog.LevelInfo
	case "warn":
		lvl = slog.LevelWarn
	case "error":
		lvl = slog.LevelError
	default:
		return nil, fmt.Errorf("unknown log level %q", level)
	}

	f, err := os.OpenFile(logFile, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return nil, fmt.Errorf("opening log file %s: %w", logFile, err)
	}

	ring := NewRing(ringCapacity)
	buf := &bytes.Buffer{}
	inner := slog.NewTextHandler(buf, &slog.HandlerOptions{Level: lvl})
	handler := &capture{
		mu:    &sync.Mutex{},
		buf:   buf,
		inner: inner,
		w:     io.MultiWriter(os.Stdout, f),
		ring:  ring,
	}
	return &Logger{Logger: slog.New(handler), ring: ring, file: f}, nil
}

// With returns a logger carrying a component tag for all subsequent
// records (slog With semantics).
func (l *Logger) With(component string) *slog.Logger {
	return l.Logger.With(slog.String("component", component))
}

// Ring exposes the buffer for the admin API (M7).
func (l *Logger) Ring() *Ring { return l.ring }

// Close flushes and closes the log file.
func (l *Logger) Close() error {
	return l.file.Close()
}
