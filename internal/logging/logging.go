// Package logging provides Onzoku's structured logging.
package logging

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// DefaultMaxSizeMB is the default maximum size of the active log file in MiB before rotation.
	DefaultMaxSizeMB = 25
	// DefaultMaxBackups is the default number of rotated backup log files retained.
	DefaultMaxBackups = 5

	envLogFormat     = "ONZOKU_LOG_FORMAT"
	envLogMaxSizeMB  = "ONZOKU_LOG_MAX_SIZE_MB"
	envLogMaxBackups = "ONZOKU_LOG_MAX_BACKUPS"

	bytesPerMB = 1024 * 1024
)

// Options configures log encoding and size-based file rotation.
type Options struct {
	// Format selects log encoding: "" or "text" (default), or "json".
	Format string
	// MaxBytes is the maximum size in bytes of the active log file before rotation.
	// A value <= 0 disables size-based rotation.
	MaxBytes int64
	// MaxBackups is the maximum number of rotated backup files to retain (e.g. .1 .. .N).
	// A value <= 0 retains no backup files (the active file is replaced on rotation).
	MaxBackups int
}

// DefaultOptions resolves Options from environment variables with safe defaults:
// ONZOKU_LOG_FORMAT (default "text"), ONZOKU_LOG_MAX_SIZE_MB (default 25; 0 disables rotation),
// and ONZOKU_LOG_MAX_BACKUPS (default 5).
func DefaultOptions() Options {
	opts := Options{
		Format:     strings.TrimSpace(os.Getenv(envLogFormat)),
		MaxBytes:   int64(DefaultMaxSizeMB) * bytesPerMB,
		MaxBackups: DefaultMaxBackups,
	}
	if raw := strings.TrimSpace(os.Getenv(envLogMaxSizeMB)); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n >= 0 {
			opts.MaxBytes = int64(n) * bytesPerMB
		}
	}
	if raw := strings.TrimSpace(os.Getenv(envLogMaxBackups)); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n >= 0 {
			opts.MaxBackups = n
		}
	}
	return opts
}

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
	inner  slog.Handler
	stdout io.Writer
	file   io.Writer
	ring   *Ring
}

func (c *capture) Enabled(ctx context.Context, level slog.Level) bool {
	return c.inner.Enabled(ctx, level)
}

func (c *capture) WithAttrs(attrs []slog.Attr) slog.Handler {
	return &capture{mu: c.mu, buf: c.buf, inner: c.inner.WithAttrs(attrs), stdout: c.stdout, file: c.file, ring: c.ring}
}

func (c *capture) WithGroup(name string) slog.Handler {
	return &capture{mu: c.mu, buf: c.buf, inner: c.inner.WithGroup(name), stdout: c.stdout, file: c.file, ring: c.ring}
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

// rotatingFileWriter is a thread-safe size-based rotating file sink.
type rotatingFileWriter struct {
	mu         sync.Mutex
	path       string
	maxBytes   int64
	maxBackups int
	file       *os.File
	size       int64
	closed     bool
}

func newRotatingFileWriter(path string, maxBytes int64, maxBackups int) (*rotatingFileWriter, error) {
	if maxBackups < 0 {
		maxBackups = 0
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return nil, fmt.Errorf("opening log file %s: %w", path, err)
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("stat log file %s: %w", path, err)
	}
	return &rotatingFileWriter{
		path:       path,
		maxBytes:   maxBytes,
		maxBackups: maxBackups,
		file:       f,
		size:       info.Size(),
	}, nil
}

func (w *rotatingFileWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	if w.closed || w.file == nil {
		return 0, os.ErrClosed
	}

	if w.maxBytes > 0 && w.size > 0 && w.size+int64(len(p)) > w.maxBytes {
		if err := w.rotateLocked(); err != nil {
			return 0, err
		}
	}

	n, err := w.file.Write(p)
	w.size += int64(n)
	return n, err
}

func (w *rotatingFileWriter) rotateLocked() error {
	if w.file != nil {
		err := w.file.Close()
		w.file = nil
		if err != nil {
			return fmt.Errorf("closing log file %s for rotation: %w", w.path, err)
		}
	}

	if w.maxBackups > 0 {
		// Remove oldest backup and any surplus backups from prior larger MaxBackups settings.
		for i := w.maxBackups; ; i++ {
			if err := os.Remove(fmt.Sprintf("%s.%d", w.path, i)); err != nil {
				if os.IsNotExist(err) {
					break
				}
				return fmt.Errorf("removing old log backup %s.%d: %w", w.path, i, err)
			}
		}
		for i := w.maxBackups - 1; i >= 1; i-- {
			src := fmt.Sprintf("%s.%d", w.path, i)
			dst := fmt.Sprintf("%s.%d", w.path, i+1)
			if err := os.Rename(src, dst); err != nil && !os.IsNotExist(err) {
				return fmt.Errorf("rotating log backup %s -> %s: %w", src, dst, err)
			}
		}
		if err := os.Rename(w.path, w.path+".1"); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("rotating active log %s -> %s.1: %w", w.path, w.path, err)
		}
	} else {
		if err := os.Remove(w.path); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("removing active log %s during rotation: %w", w.path, err)
		}
		for i := 1; ; i++ {
			if err := os.Remove(fmt.Sprintf("%s.%d", w.path, i)); err != nil {
				break
			}
		}
	}

	f, err := os.OpenFile(w.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return fmt.Errorf("reopening log file %s after rotation: %w", w.path, err)
	}
	w.file = f
	w.size = 0
	return nil
}

func (w *rotatingFileWriter) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()

	if w.closed {
		return nil
	}
	w.closed = true
	if w.file == nil {
		return nil
	}
	err := w.file.Close()
	w.file = nil
	return err
}

// Logger bundles the root slog.Logger with its ring buffer and file.
type Logger struct {
	*slog.Logger
	level  *slog.LevelVar
	format string
	ring   *Ring
	file   *rotatingFileWriter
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

func parseFormat(format string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(format)) {
	case "", "text":
		return "text", nil
	case "json":
		return "json", nil
	default:
		return "text", fmt.Errorf("unknown log format %q", format)
	}
}

// New builds the logger: the given level, stdout + $DATA/logs/onzoku.log sinks, and a ring of the given capacity.
// Formatting and size-based rotation settings are resolved from environment variables via DefaultOptions().
func New(level string, logFile string, ringCapacity int) (*Logger, error) {
	return NewWithOptions(level, logFile, ringCapacity, DefaultOptions())
}

// NewWithOptions builds the logger with explicit format and size-based rotation options.
func NewWithOptions(level string, logFile string, ringCapacity int, opts Options) (*Logger, error) {
	lvl, err := parseLevel(level)
	if err != nil {
		return nil, err
	}
	format, err := parseFormat(opts.Format)
	if err != nil {
		return nil, err
	}
	levelVar := &slog.LevelVar{}
	levelVar.Set(lvl)

	fw, err := newRotatingFileWriter(logFile, opts.MaxBytes, opts.MaxBackups)
	if err != nil {
		return nil, err
	}

	ring := NewRing(ringCapacity)
	buf := &bytes.Buffer{}
	handlerOpts := &slog.HandlerOptions{Level: levelVar}
	var inner slog.Handler
	if format == "json" {
		inner = slog.NewJSONHandler(buf, handlerOpts)
	} else {
		inner = slog.NewTextHandler(buf, handlerOpts)
	}
	handler := &capture{
		mu:     &sync.Mutex{},
		buf:    buf,
		inner:  inner,
		stdout: os.Stdout,
		file:   fw,
		ring:   ring,
	}
	return &Logger{Logger: slog.New(handler), level: levelVar, format: format, ring: ring, file: fw}, nil
}

// Format returns the active log encoding ("text" or "json").
func (l *Logger) Format() string {
	if l.format == "" {
		return "text"
	}
	return l.format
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
	if l.file == nil {
		return nil
	}
	return l.file.Close()
}
