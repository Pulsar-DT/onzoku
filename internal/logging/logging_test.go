package logging

import (
	"bytes"
	"context"
	"errors"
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
