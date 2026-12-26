package logging

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestRingEvictionOldestFirst(t *testing.T) {
	r := NewRing(3)
	for _, s := range []string{"a", "b", "c", "d", "e"} {
		r.Append(Entry{Line: s})
	}
	if r.Capacity() != 3 {
		t.Fatalf("Capacity = %d, want 3", r.Capacity())
	}
	got := r.Entries()
	if len(got) != 3 {
		t.Fatalf("len(Entries) = %d, want 3", len(got))
	}
	for i, want := range []string{"c", "d", "e"} {
		if got[i].Line != want {
			t.Errorf("Entries[%d] = %q, want %q", i, got[i].Line, want)
		}
	}
}

func TestRingNotFull(t *testing.T) {
	r := NewRing(10)
	r.Append(Entry{Line: "one"})
	r.Append(Entry{Line: "two"})
	got := r.Entries()
	if len(got) != 2 || got[0].Line != "one" || got[1].Line != "two" {
		t.Errorf("Entries = %+v", got)
	}
}

func TestLoggerFileAndLevelFilter(t *testing.T) {
	dir := t.TempDir()
	logFile := filepath.Join(dir, "onzoku.log")
	l, err := New("info", logFile, 100)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer func() { _ = l.Close() }()

	l.Info("hello info", "k", "v")
	l.Debug("hidden debug")
	l.Warn("a warning")

	entries := l.Ring().Entries()
	if len(entries) != 2 {
		t.Fatalf("ring len = %d, want 2 (debug filtered)", len(entries))
	}
	if entries[0].Level != slog.LevelInfo || entries[1].Level != slog.LevelWarn {
		t.Errorf("levels = %v %v", entries[0].Level, entries[1].Level)
	}
	if !strings.Contains(entries[0].Line, `msg="hello info"`) || !strings.Contains(entries[0].Line, "k=v") {
		t.Errorf("line 0 = %q", entries[0].Line)
	}
	if entries[0].Level.String() != "INFO" || !strings.Contains(entries[0].Line, "level=INFO") {
		t.Errorf("canonical format missing: %q", entries[0].Line)
	}

	raw, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `msg="hello info"`) || !strings.Contains(string(raw), `msg="a warning"`) {
		t.Errorf("file missing lines: %q", string(raw))
	}
	if strings.Contains(string(raw), "hidden debug") {
		t.Error("debug line leaked through info level")
	}
}

func TestLoggerComponent(t *testing.T) {
	dir := t.TempDir()
	l, err := New("debug", filepath.Join(dir, "onzoku.log"), 100)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer func() { _ = l.Close() }()

	l.With("server").Info("serving")
	entry := l.Ring().Entries()[0]
	if !strings.Contains(entry.Line, "component=server") {
		t.Errorf("component missing: %q", entry.Line)
	}
}

func TestLoggerDynamicSetLevel(t *testing.T) {
	dir := t.TempDir()
	l, err := New("warn", filepath.Join(dir, "onzoku.log"), 100)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer func() { _ = l.Close() }()

	comp := l.With("server")
	comp.Debug("ignored-debug")
	comp.Info("ignored-info")
	if got := len(l.Ring().Entries()); got != 0 {
		t.Fatalf("ring len = %d, want 0", got)
	}

	if err := l.SetLevel("debug"); err != nil {
		t.Fatalf("SetLevel(debug): %v", err)
	}
	if l.Level() != "debug" {
		t.Fatalf("Level() = %q, want debug", l.Level())
	}
	comp.Debug("visible-debug")
	if got := len(l.Ring().Entries()); got != 1 {
		t.Fatalf("ring len after SetLevel(debug) = %d, want 1", got)
	}

	if err := l.SetLevel("invalid"); err == nil {
		t.Fatal("expected error for invalid log level")
	}
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("broken pipe") }

func TestCaptureHandleSurvivesStdoutError(t *testing.T) {
	var fileBuf bytes.Buffer
	ring := NewRing(10)
	buf := &bytes.Buffer{}
	inner := slog.NewTextHandler(buf, &slog.HandlerOptions{Level: slog.LevelInfo})
	h := &capture{
		mu:     &sync.Mutex{},
		buf:    buf,
		inner:  inner,
		stdout: failingWriter{},
		file:   &fileBuf,
		ring:   ring,
	}

	rec := slog.NewRecord(time.Now(), slog.LevelInfo, "important log", 0)
	if err := h.Handle(context.Background(), rec); err != nil {
		t.Fatalf("Handle returned error despite file succeeding: %v", err)
	}
	if !strings.Contains(fileBuf.String(), `msg="important log"`) {
		t.Fatalf("file sink missed log line: %q", fileBuf.String())
	}
	entries := ring.Entries()
	if len(entries) != 1 || !strings.Contains(entries[0].Line, `msg="important log"`) {
		t.Fatalf("ring buffer missed log line: %+v", entries)
	}
}

func TestDefaultOptionsEnv(t *testing.T) {
	t.Run("defaults", func(t *testing.T) {
		t.Setenv(envLogFormat, "")
		t.Setenv(envLogMaxSizeMB, "")
		t.Setenv(envLogMaxBackups, "")

		opts := DefaultOptions()
		if opts.Format != "" {
			t.Errorf("Format = %q, want empty", opts.Format)
		}
		if opts.MaxBytes != int64(DefaultMaxSizeMB)*bytesPerMB {
			t.Errorf("MaxBytes = %d, want %d", opts.MaxBytes, int64(DefaultMaxSizeMB)*bytesPerMB)
		}
		if opts.MaxBackups != DefaultMaxBackups {
			t.Errorf("MaxBackups = %d, want %d", opts.MaxBackups, DefaultMaxBackups)
		}
	})

	t.Run("custom", func(t *testing.T) {
		t.Setenv(envLogFormat, "json")
		t.Setenv(envLogMaxSizeMB, "10")
		t.Setenv(envLogMaxBackups, "3")

		opts := DefaultOptions()
		if opts.Format != "json" {
			t.Errorf("Format = %q, want json", opts.Format)
		}
		if opts.MaxBytes != 10*bytesPerMB {
			t.Errorf("MaxBytes = %d, want %d", opts.MaxBytes, 10*bytesPerMB)
		}
		if opts.MaxBackups != 3 {
			t.Errorf("MaxBackups = %d, want 3", opts.MaxBackups)
		}
	})

	t.Run("zero disables rotation and backups", func(t *testing.T) {
		t.Setenv(envLogMaxSizeMB, "0")
		t.Setenv(envLogMaxBackups, "0")

		opts := DefaultOptions()
		if opts.MaxBytes != 0 {
			t.Errorf("MaxBytes = %d, want 0", opts.MaxBytes)
		}
		if opts.MaxBackups != 0 {
			t.Errorf("MaxBackups = %d, want 0", opts.MaxBackups)
		}
	})

	t.Run("invalid values fall back to defaults", func(t *testing.T) {
		t.Setenv(envLogMaxSizeMB, "-5")
		t.Setenv(envLogMaxBackups, "not-a-number")

		opts := DefaultOptions()
		if opts.MaxBytes != int64(DefaultMaxSizeMB)*bytesPerMB {
			t.Errorf("MaxBytes = %d, want default %d", opts.MaxBytes, int64(DefaultMaxSizeMB)*bytesPerMB)
		}
		if opts.MaxBackups != DefaultMaxBackups {
			t.Errorf("MaxBackups = %d, want default %d", opts.MaxBackups, DefaultMaxBackups)
		}
	})
}

func TestLoggerFormatJSONAndText(t *testing.T) {
	t.Run("json via env", func(t *testing.T) {
		t.Setenv(envLogFormat, "JSON")
		dir := t.TempDir()
		logFile := filepath.Join(dir, "onzoku.log")

		l, err := New("info", logFile, 50)
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		defer func() { _ = l.Close() }()

		if l.Format() != "json" {
			t.Fatalf("Format() = %q, want json", l.Format())
		}

		l.With("scanner").WithGroup("stats").Info("scan done", "tracks", 42)

		entries := l.Ring().Entries()
		if len(entries) != 1 {
			t.Fatalf("ring len = %d, want 1", len(entries))
		}
		var parsed map[string]any
		if err := json.Unmarshal([]byte(entries[0].Line), &parsed); err != nil {
			t.Fatalf("ring entry is not valid JSON (%q): %v", entries[0].Line, err)
		}
		if parsed["msg"] != "scan done" || parsed["level"] != "INFO" || parsed["component"] != "scanner" {
			t.Errorf("unexpected JSON payload: %+v", parsed)
		}
		stats, ok := parsed["stats"].(map[string]any)
		if !ok || stats["tracks"] != float64(42) {
			t.Errorf("unexpected grouped attrs in JSON: %+v", parsed)
		}

		raw, err := os.ReadFile(logFile)
		if err != nil {
			t.Fatal(err)
		}
		var fileParsed map[string]any
		if err := json.Unmarshal(bytes.TrimSpace(raw), &fileParsed); err != nil {
			t.Fatalf("log file line is not valid JSON (%q): %v", string(raw), err)
		}
		if fileParsed["msg"] != "scan done" {
			t.Errorf("file JSON msg = %v, want scan done", fileParsed["msg"])
		}
	})

	t.Run("default text via env", func(t *testing.T) {
		t.Setenv(envLogFormat, "")
		dir := t.TempDir()
		logFile := filepath.Join(dir, "onzoku.log")

		l, err := New("info", logFile, 50)
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		defer func() { _ = l.Close() }()

		if l.Format() != "text" {
			t.Fatalf("Format() = %q, want text", l.Format())
		}
		l.Info("plain text", "k", "v")
		line := l.Ring().Entries()[0].Line
		if !strings.Contains(line, `msg="plain text"`) || !strings.Contains(line, "k=v") {
			t.Errorf("unexpected text line: %q", line)
		}
	})

	t.Run("invalid format returns error", func(t *testing.T) {
		dir := t.TempDir()
		_, err := NewWithOptions("info", filepath.Join(dir, "onzoku.log"), 10, Options{Format: "xml"})
		if err == nil {
			t.Fatal("expected error for unknown format")
		}
	})
}

func TestRotatingFileWriterThresholdAndBackups(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "onzoku.log")

	// Each write is 10 bytes ("line-0001\n"). MaxBytes=25 allows 2 writes (20 bytes)
	// before the 3rd write triggers rotation (20+10 > 25).
	w, err := newRotatingFileWriter(logPath, 25, 3)
	if err != nil {
		t.Fatalf("newRotatingFileWriter: %v", err)
	}

	// Write 10 lines -> 5 chunks of 2 lines:
	// chunk1: 01,02 -> rotated out (evicted, since maxBackups=3)
	// chunk2: 03,04 -> .3
	// chunk3: 05,06 -> .2
	// chunk4: 07,08 -> .1
	// chunk5: 09,10 -> active
	for i := 1; i <= 10; i++ {
		line := fmt.Sprintf("line-%04d\n", i)
		if _, err := w.Write([]byte(line)); err != nil {
			t.Fatalf("Write %d: %v", i, err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	// Idempotent second Close().
	if err := w.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	// Write after Close returns os.ErrClosed.
	if _, err := w.Write([]byte("after-close\n")); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("Write after Close err = %v, want os.ErrClosed", err)
	}

	wantContents := map[string]string{
		logPath:        "line-0009\nline-0010\n",
		logPath + ".1": "line-0007\nline-0008\n",
		logPath + ".2": "line-0005\nline-0006\n",
		logPath + ".3": "line-0003\nline-0004\n",
	}
	for path, want := range wantContents {
		got, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("ReadFile(%s): %v", filepath.Base(path), err)
		}
		if string(got) != want {
			t.Errorf("%s = %q, want %q", filepath.Base(path), string(got), want)
		}
	}
	if _, err := os.Stat(logPath + ".4"); !os.IsNotExist(err) {
		t.Errorf("expected %s.4 to not exist, stat err = %v", filepath.Base(logPath), err)
	}
}

func TestRotatingFileWriterZeroBackupsAndExistingFile(t *testing.T) {
	t.Run("zero backups", func(t *testing.T) {
		dir := t.TempDir()
		logPath := filepath.Join(dir, "onzoku.log")

		w, err := newRotatingFileWriter(logPath, 15, 0)
		if err != nil {
			t.Fatalf("newRotatingFileWriter: %v", err)
		}
		defer func() { _ = w.Close() }()

		for i := 0; i < 5; i++ {
			if _, err := w.Write([]byte("0123456789\n")); err != nil {
				t.Fatalf("Write %d: %v", i, err)
			}
		}
		if _, err := os.Stat(logPath + ".1"); !os.IsNotExist(err) {
			t.Errorf("expected no .1 backup when maxBackups=0, err=%v", err)
		}
		got, err := os.ReadFile(logPath)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != "0123456789\n" {
			t.Errorf("active log = %q, want single latest line", string(got))
		}
	})

	t.Run("rotates pre-existing file on startup", func(t *testing.T) {
		dir := t.TempDir()
		logPath := filepath.Join(dir, "onzoku.log")
		if err := os.WriteFile(logPath, []byte("preexisting-content\n"), 0o644); err != nil {
			t.Fatal(err)
		}

		w, err := newRotatingFileWriter(logPath, 25, 2)
		if err != nil {
			t.Fatalf("newRotatingFileWriter: %v", err)
		}
		defer func() { _ = w.Close() }()

		if _, err := w.Write([]byte("new-line-12345\n")); err != nil {
			t.Fatalf("Write: %v", err)
		}
		backup, err := os.ReadFile(logPath + ".1")
		if err != nil {
			t.Fatalf("expected preexisting file rotated to .1: %v", err)
		}
		if string(backup) != "preexisting-content\n" {
			t.Errorf(".1 = %q, want preexisting-content", string(backup))
		}
		active, err := os.ReadFile(logPath)
		if err != nil {
			t.Fatal(err)
		}
		if string(active) != "new-line-12345\n" {
			t.Errorf("active = %q, want new-line-12345", string(active))
		}
	})

	t.Run("oversized single write does not create empty backup", func(t *testing.T) {
		dir := t.TempDir()
		logPath := filepath.Join(dir, "onzoku.log")

		w, err := newRotatingFileWriter(logPath, 10, 2)
		if err != nil {
			t.Fatalf("newRotatingFileWriter: %v", err)
		}
		defer func() { _ = w.Close() }()

		big := strings.Repeat("x", 30) + "\n"
		if _, err := w.Write([]byte(big)); err != nil {
			t.Fatalf("Write: %v", err)
		}
		if _, err := os.Stat(logPath + ".1"); !os.IsNotExist(err) {
			t.Errorf("expected no empty .1 backup after first oversized write, err=%v", err)
		}
	})
}

func TestLoggerConcurrentWritesWithRotationAndClose(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "onzoku.log")

	const maxBytes = 512
	const maxBackups = 3
	l, err := NewWithOptions("debug", logPath, 200, Options{
		Format:     "json",
		MaxBytes:   maxBytes,
		MaxBackups: maxBackups,
	})
	if err != nil {
		t.Fatalf("NewWithOptions: %v", err)
	}

	const goroutines = 8
	const msgsPerGoroutine = 40
	var wg sync.WaitGroup
	wg.Add(goroutines)
	for g := 0; g < goroutines; g++ {
		comp := l.With(fmt.Sprintf("worker-%d", g))
		go func(id int) {
			defer wg.Done()
			for i := 0; i < msgsPerGoroutine; i++ {
				comp.Info("concurrent log message", "worker", id, "seq", i)
			}
		}(g)
	}
	wg.Wait()

	if err := l.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := l.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}

	// Verify backup retention cap.
	if _, err := os.Stat(fmt.Sprintf("%s.%d", logPath, maxBackups+1)); !os.IsNotExist(err) {
		t.Fatalf("backup %d should not exist, err=%v", maxBackups+1, err)
	}

	// Verify every file (active + backups) contains complete, valid JSON lines and respects maxBytes.
	files := []string{logPath}
	for i := 1; i <= maxBackups; i++ {
		p := fmt.Sprintf("%s.%d", logPath, i)
		if _, err := os.Stat(p); err == nil {
			files = append(files, p)
		}
	}
	if len(files) < 2 {
		t.Fatalf("expected rotation to produce at least 1 backup, found %d files", len(files))
	}

	totalLines := 0
	for _, p := range files {
		raw, err := os.ReadFile(p)
		if err != nil {
			t.Fatalf("ReadFile(%s): %v", p, err)
		}
		if int64(len(raw)) > maxBytes {
			t.Errorf("%s size = %d exceeds maxBytes %d", filepath.Base(p), len(raw), maxBytes)
		}
		lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
		for _, line := range lines {
			if line == "" {
				continue
			}
			var rec map[string]any
			if err := json.Unmarshal([]byte(line), &rec); err != nil {
				t.Errorf("%s has corrupt JSON line %q: %v", filepath.Base(p), line, err)
			}
			totalLines++
		}
	}
	if totalLines == 0 {
		t.Fatal("expected non-zero JSON lines across active and backup files")
	}
}

func TestLoggerConcurrentCloseDuringWrites(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "onzoku.log")

	l, err := NewWithOptions("info", logPath, 64, Options{
		Format:     "text",
		MaxBytes:   256,
		MaxBackups: 2,
	})
	if err != nil {
		t.Fatalf("NewWithOptions: %v", err)
	}

	var wg sync.WaitGroup
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 30; i++ {
				l.Info("during close", "g", id, "i", i)
			}
		}(g)
	}
	if err := l.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	wg.Wait()
}
