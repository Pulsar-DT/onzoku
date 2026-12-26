// Package logging provides Onzoku's structured logging.
package logging

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"sync"
	"time"
)

// Entry is one ring-buffer line.
type Entry struct {
	Seq   int64
	Time  time.Time
	Level slog.Level
	Line  string
}

// Ring is a fixed-capacity, thread-safe FIFO log ring (oldest evicted first once full).
type Ring struct {
	mu    sync.Mutex
	buf   []Entry
	cap   int
	next  int
	count int
	seq   int64
}

func NewRing(capacity int) *Ring {
	if capacity < 1 {
		capacity = 1
	}
	return &Ring{buf: make([]Entry, capacity), cap: capacity}
}

func (r *Ring) Append(e Entry) {
	r.mu.Lock()
	e.Seq = r.seq
	r.seq++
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

type capture struct {
	mu     *sync.Mutex
	buf    *bytes.Buffer
	inner  *slog.TextHandler
	stdout io.Writer
	file   io.Writer
	ring   *Ring
}

func (c *capture) Enabled(ctx context.Context, level slog.Level) bool {
	return c.inner.Enabled(ctx, level)
}

func (c *capture) WithAttrs(attrs []slog.Attr) slog.Handler {
	return &capture{mu: c.mu, buf: c.buf, inner: c.inner.WithAttrs(attrs).(*slog.TextHandler), stdout: c.stdout, file: c.file, ring: c.ring}
}

func (c *capture) WithGroup(name string) slog.Handler {
	return &capture{mu: c.mu, buf: c.buf, inner: c.inner.WithGroup(name).(*slog.TextHandler), stdout: c.stdout, file: c.file, ring: c.ring}
}

func (c *capture) Handle(ctx context.Context, r slog.Record) error {
	c.mu.Lock()
	c.buf.Reset()
	err := c.inner.Handle(ctx, r)
	if err != nil {
		c.mu.Unlock()
		return err
	}
	data := make([]byte, c.buf.Len())
	copy(data, c.buf.Bytes())

	var fileErr error
	if c.file != nil {
		_, fileErr = c.file.Write(data)
	}
	if c.stdout != nil {
		_, _ = c.stdout.Write(data)
	}
	c.mu.Unlock()

	line := string(data)
	if n := len(line); n > 0 && line[n-1] == '\n' {
		line = line[:n-1]
	}
	c.ring.Append(Entry{Time: r.Time, Level: r.Level, Line: line})
	return fileErr
}

// Logger bundles the root slog.Logger with its ring buffer and file.
type Logger struct {
	*slog.Logger
	level *slog.LevelVar
	ring  *Ring
	file  *os.File
}

func parseLevel(level string) (slog.Level, error) {
	switch strings.ToLower(strings.TrimSpace(level)) {
	case "debug":
		return slog.LevelDebug, nil
	case "info":
		return slog.LevelInfo, nil
	case "warn":
		return slog.LevelWarn, nil
	case "error":
		return slog.LevelError, nil
	default:
		return slog.LevelInfo, fmt.Errorf("unknown log level %q", level)
	}
}

// New builds the logger: the given level, stdout + $DATA/logs/onzoku.log sinks, and a ring of the given capacity.
func New(level string, logFile string, ringCapacity int) (*Logger, error) {
	lvl, err := parseLevel(level)
	if err != nil {
		return nil, err
	}
	levelVar := &slog.LevelVar{}
	levelVar.Set(lvl)

	f, err := os.OpenFile(logFile, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return nil, fmt.Errorf("opening log file %s: %w", logFile, err)
	}

	ring := NewRing(ringCapacity)
	buf := &bytes.Buffer{}
	inner := slog.NewTextHandler(buf, &slog.HandlerOptions{Level: levelVar})
	handler := &capture{
		mu:     &sync.Mutex{},
		buf:    buf,
		inner:  inner,
		stdout: os.Stdout,
		file:   f,
		ring:   ring,
	}
	return &Logger{Logger: slog.New(handler), level: levelVar, ring: ring, file: f}, nil
}

// SetLevel updates the active log level dynamically across this logger and all derived component loggers.
func (l *Logger) SetLevel(level string) error {
	lvl, err := parseLevel(level)
	if err != nil {
		return err
	}
	if l.level != nil {
		l.level.Set(lvl)
	}
	return nil
}

// Level returns the current log level name ("debug", "info", "warn", or "error").
func (l *Logger) Level() string {
	if l.level == nil {
		return "info"
	}
	switch l.level.Level() {
	case slog.LevelDebug:
		return "debug"
	case slog.LevelWarn:
		return "warn"
	case slog.LevelError:
		return "error"
	default:
		return "info"
	}
}

// With returns a logger carrying a component tag for all subsequent records (slog With semantics).
func (l *Logger) With(component string) *slog.Logger {
	return l.Logger.With(slog.String("component", component))
}

// Ring exposes the buffer for the admin API.
func (l *Logger) Ring() *Ring { return l.ring }

// Close flushes and closes the log file.
func (l *Logger) Close() error {
	return l.file.Close()
}
