package admin

import (
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/pulsar-dt/onzoku/internal/logging"
)

func TestAction(t *testing.T) {
	if _, err := Action("trigger", "trigger", "pause"); err != nil {
		t.Fatalf("valid: %v", err)
	}
	if _, err := Action("", "trigger"); err == nil {
		t.Fatal("empty action should fail")
	}
	if _, err := Action("bogus", "trigger"); err == nil {
		t.Fatal("unknown action should fail")
	}
}

func TestIDParsers(t *testing.T) {
	if n, err := OptionalID(""); err != nil || n != 0 {
		t.Fatalf("OptionalID empty: %d %v", n, err)
	}
	if n, err := OptionalID("7"); err != nil || n != 7 {
		t.Fatalf("OptionalID 7: %d %v", n, err)
	}
	for _, bad := range []string{"-1", "0", "x"} {
		if _, err := OptionalID(bad); err == nil {
			t.Fatalf("OptionalID %q should fail", bad)
		}
	}
	if n, err := RequiredID("3"); err != nil || n != 3 {
		t.Fatalf("RequiredID: %d %v", n, err)
	}
	if _, err := RequiredID(""); err == nil {
		t.Fatal("RequiredID empty should fail")
	}
}

func TestBoolAndBitRate(t *testing.T) {
	for v, want := range map[string]bool{"1": true, "true": true, "0": false, "": false} {
		if got, err := Bool("enabled", v); err != nil || got != want {
			t.Fatalf("Bool(%q) = %v, %v", v, got, err)
		}
	}
	if _, err := Bool("enabled", "2"); err == nil {
		t.Fatal("Bool(2) should fail")
	}
	if n, err := BitRate(""); err != nil || n != 0 {
		t.Fatalf("BitRate empty: %d %v", n, err)
	}
	if n, err := BitRate("192"); err != nil || n != 192 {
		t.Fatalf("BitRate 192: %d %v", n, err)
	}
	if _, err := BitRate("-5"); err == nil {
		t.Fatal("negative bitrate should fail")
	}
}

func entries(n int, level slog.Level, q string) []logging.Entry {
	out := make([]logging.Entry, 0, n)
	for i := 0; i < n; i++ {
		out = append(out, logging.Entry{
			Seq:   int64(i),
			Time:  time.Unix(int64(i), 0).UTC(),
			Level: level,
			Line:  "time=2026 line " + q + " " + strings.Repeat("x", 20),
		})
	}
	return out
}

func TestParseLogsQuery(t *testing.T) {
	q, err := ParseLogsQuery("", "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if q.Level != slog.LevelDebug || q.After != -1 || q.Limit != LogsDefaultLimit {
		t.Fatalf("defaults: %+v", q)
	}
	q, err = ParseLogsQuery("debug", "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if q.Level != slog.LevelDebug {
		t.Fatalf("debug level: %+v", q)
	}
	q, err = ParseLogsQuery("warn", "Scan", "42", "5")
	if err != nil {
		t.Fatal(err)
	}
	if q.Level != slog.LevelWarn || q.After != 42 || q.Limit != 5 || q.Q != "scan" {
		t.Fatalf("parsed: %+v", q)
	}
	if _, err = ParseLogsQuery("critical", "", "", ""); err == nil {
		t.Fatal("bad level should fail")
	}
	if _, err = ParseLogsQuery("", "", "-1", ""); err == nil {
		t.Fatal("negative after should fail")
	}
	q, _ = ParseLogsQuery("", "", "", "5000")
	if q.Limit != LogsMaxLimit {
		t.Fatalf("limit clamp: %d", q.Limit)
	}
	q, _ = ParseLogsQuery("", "", "", "junk")
	if q.Limit != LogsDefaultLimit {
		t.Fatalf("limit junk: %d", q.Limit)
	}
}

func TestFilterEntries(t *testing.T) {
	all := entries(10, slog.LevelInfo, "needle")

	out, next := FilterEntries(all, LogsQuery{After: -1, Limit: LogsDefaultLimit})
	if len(out) != 10 || next != 9 {
		t.Fatalf("all: %d entries, next=%d", len(out), next)
	}

	// Default ParseLogsQuery must include DEBUG logs; level=info excludes them.
	mixed := append(entries(2, slog.LevelDebug, "dbg"), entries(3, slog.LevelInfo, "inf")...)
	defQ, err := ParseLogsQuery("", "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	out, _ = FilterEntries(mixed, defQ)
	if len(out) != 5 {
		t.Fatalf("default query should include debug entries, got %d", len(out))
	}
	infoQ, err := ParseLogsQuery("info", "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	out, _ = FilterEntries(mixed, infoQ)
	if len(out) != 3 {
		t.Fatalf("info query should exclude debug entries, got %d", len(out))
	}

	out, _ = FilterEntries(all, LogsQuery{After: 7, Limit: LogsDefaultLimit})
	if len(out) != 2 || out[0].Seq != 8 || out[1].Seq != 9 {
		t.Fatalf("after: %+v", out)
	}

	warn := append(entries(2, slog.LevelWarn, "n"), entries(3, slog.LevelError, "n")...)
	out, _ = FilterEntries(warn, LogsQuery{Level: slog.LevelWarn, After: -1, Limit: LogsDefaultLimit})
	if len(out) != 5 {
		t.Fatalf("level min: %d", len(out))
	}
	out, _ = FilterEntries(warn, LogsQuery{Level: slog.LevelError, After: -1, Limit: LogsDefaultLimit})
	if len(out) != 3 {
		t.Fatalf("error only: %d", len(out))
	}

	out, _ = FilterEntries(all, LogsQuery{Q: "NEEDLE", After: -1, Limit: LogsDefaultLimit})
	if len(out) != 10 {
		t.Fatalf("q case: %d", len(out))
	}
	out, _ = FilterEntries(all, LogsQuery{Q: "absent", After: -1, Limit: LogsDefaultLimit})
	if len(out) != 0 {
		t.Fatalf("q miss: %d", len(out))
	}

	out, _ = FilterEntries(all, LogsQuery{Limit: 3})
	if len(out) != 3 || out[0].Seq != 7 || out[2].Seq != 9 {
		t.Fatalf("limit tail: %+v", out)
	}
}

func TestFormatDownload(t *testing.T) {
	e := []logging.Entry{{
		Seq: 0, Time: time.Date(2026, 11, 13, 10, 0, 0, 0, time.UTC),
		Level: slog.LevelInfo, Line: "boot complete",
	}}
	got := FormatDownload(e)
	if !strings.HasPrefix(got, "2026-11-13T10:00:00") {
		t.Fatalf("timestamp prefix: %q", got)
	}
	if !strings.Contains(got, " INFO boot complete\n") {
		t.Fatalf("line format: %q", got)
	}
}

func TestGenerateKey(t *testing.T) {
	k1, err := GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	if len(k1) != 32 {
		t.Fatalf("key length: %d", len(k1))
	}
	for _, c := range k1 {
		if !strings.ContainsRune("0123456789abcdef", c) {
			t.Fatalf("non-hex key: %q", k1)
		}
	}
	k2, _ := GenerateKey()
	if k1 == k2 {
		t.Fatal("keys collided")
	}
}

func TestParseExpiry(t *testing.T) {
	if _, ok, err := ParseExpiry(""); err != nil || ok {
		t.Fatalf("empty: %v %v", ok, err)
	}
	tm, ok, err := ParseExpiry("2027-01-01T00:00:00Z")
	if err != nil || !ok || !tm.Equal(time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("parse: %v %v %v", tm, ok, err)
	}
	if _, _, err := ParseExpiry("next tuesday"); err == nil {
		t.Fatal("bad expiry should fail")
	}
}

func TestProfileHelpers(t *testing.T) {
	if !ValidFormat("opus") || !ValidFormat("flac") {
		t.Fatal("known formats must be valid")
	}
	if ValidFormat("wma") {
		t.Fatal("unknown format must be invalid")
	}
	if ProfileID("flac", 0) != "flac-copy" {
		t.Fatal("flac 0 must be flac-copy")
	}
	if ProfileID("opus", 192) != "opus-192" {
		t.Fatal("opus 192 must be opus-192")
	}
}
