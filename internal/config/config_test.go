package config

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// lyraEnv is the set of LYRA_* vars Load() reads; tests clear all of them
// so each case starts from a known state.
var lyraEnv = []string{
	"LYRA_HOST", "LYRA_PORT", "LYRA_DATA", "LYRA_LIBRARIES", "LYRA_LOG_LEVEL",
	"LYRA_SCAN_WORKERS", "LYRA_SCAN_INTERVAL", "LYRA_INOTIFY", "LYRA_FFMPEG_PATH",
	"LYRA_TRANS_CACHE_DIR", "LYRA_TRANS_CACHE_SIZE", "LYRA_COVER_CACHE_SIZE",
	"LYRA_LOG_RING", "LYRA_CONFIG",
}

func clearLyraEnv(t *testing.T) {
	t.Helper()
	for _, k := range lyraEnv {
		t.Setenv(k, "")
	}
}

// useTempDir moves the test into a fresh directory (so the implicit
// config.json lookup finds nothing) and clears all LYRA_* vars.
func useTempDir(t *testing.T) {
	t.Helper()
	clearLyraEnv(t)
	t.Chdir(t.TempDir())
}

func TestDefaults(t *testing.T) {
	useTempDir(t)
	cfg, err := Load(LoadOptions{})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Host != "0.0.0.0" {
		t.Errorf("Host = %q, want 0.0.0.0", cfg.Host)
	}
	if cfg.Port != 4100 {
		t.Errorf("Port = %d, want 4100", cfg.Port)
	}
	if cfg.LogLevel != "info" {
		t.Errorf("LogLevel = %q, want info", cfg.LogLevel)
	}
	if cfg.ScanWorkers != runtime.NumCPU() {
		t.Errorf("ScanWorkers = %d, want NumCPU", cfg.ScanWorkers)
	}
	if cfg.ScanInterval != 0 || cfg.Inotify {
		t.Errorf("Scan defaults: interval=%d inotify=%v, want 0/false", cfg.ScanInterval, cfg.Inotify)
	}
	if cfg.FFmpegPath != "ffmpeg" {
		t.Errorf("FFmpegPath = %q, want ffmpeg", cfg.FFmpegPath)
	}
	if cfg.LogRing != 5000 {
		t.Errorf("LogRing = %d, want 5000", cfg.LogRing)
	}
	if cfg.Cache.AuthSize != 1000 || cfg.Cache.MetadataSize != 5000 ||
		cfg.Cache.CoverMB != 512 || cfg.Cache.TranscodeMB != 1024 {
		t.Errorf("Cache defaults = %+v, want {1000 5000 512 1024}", cfg.Cache)
	}
	// Derived paths (slice §1.1).
	wantData := cfg.DataDir
	if got := cfg.DBPath(); got != filepath.Join(wantData, "lyra.db") {
		t.Errorf("DBPath() = %q", got)
	}
	if got := cfg.LogFile(); got != filepath.Join(wantData, "logs", "lyra.log") {
		t.Errorf("LogFile() = %q", got)
	}
	if got := cfg.TranscodeDir; got != filepath.Join(wantData, "transcode") {
		t.Errorf("TranscodeDir = %q", got)
	}
	// Directories created.
	for _, d := range []string{cfg.DataDir, filepath.Join(cfg.DataDir, "logs"), cfg.TranscodeDir} {
		if _, err := os.Stat(d); err != nil {
			t.Errorf("expected dir %s: %v", d, err)
		}
	}
}

func TestEnvOverrides(t *testing.T) {
	useTempDir(t)
	t.Setenv("LYRA_HOST", "127.0.0.1")
	t.Setenv("LYRA_PORT", "9999")
	t.Setenv("LYRA_DATA", "/tmp/lyra-test-data")
	t.Setenv("LYRA_LIBRARIES", "/music/one, /music/two")
	t.Setenv("LYRA_LOG_LEVEL", "debug")
	t.Setenv("LYRA_SCAN_WORKERS", "2")
	t.Setenv("LYRA_SCAN_INTERVAL", "30")
	t.Setenv("LYRA_INOTIFY", "on")
	t.Setenv("LYRA_FFMPEG_PATH", "/usr/bin/ffmpeg")
	t.Setenv("LYRA_TRANS_CACHE_DIR", "/tmp/tc")
	t.Setenv("LYRA_TRANS_CACHE_SIZE", "2048")
	t.Setenv("LYRA_COVER_CACHE_SIZE", "128")
	t.Setenv("LYRA_LOG_RING", "1000")

	cfg, err := Load(LoadOptions{})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Host != "127.0.0.1" || cfg.Port != 9999 {
		t.Errorf("listen = %s:%d, want 127.0.0.1:9999", cfg.Host, cfg.Port)
	}
	if cfg.DataDir != "/tmp/lyra-test-data" {
		t.Errorf("DataDir = %q", cfg.DataDir)
	}
	if len(cfg.Libraries) != 2 || cfg.Libraries[0] != "/music/one" || cfg.Libraries[1] != "/music/two" {
		t.Errorf("Libraries = %v", cfg.Libraries)
	}
	if cfg.LogLevel != "debug" {
		t.Errorf("LogLevel = %q", cfg.LogLevel)
	}
	if cfg.ScanWorkers != 2 || cfg.ScanInterval != 30 || !cfg.Inotify {
		t.Errorf("scan = workers %d interval %d inotify %v", cfg.ScanWorkers, cfg.ScanInterval, cfg.Inotify)
	}
	if cfg.FFmpegPath != "/usr/bin/ffmpeg" {
		t.Errorf("FFmpegPath = %q", cfg.FFmpegPath)
	}
	if cfg.TranscodeDir != "/tmp/tc" {
		t.Errorf("TranscodeDir = %q", cfg.TranscodeDir)
	}
	if cfg.Cache.TranscodeMB != 2048 || cfg.Cache.CoverMB != 128 {
		t.Errorf("cache = %+v", cfg.Cache)
	}
	if cfg.LogRing != 1000 {
		t.Errorf("LogRing = %d", cfg.LogRing)
	}
}

func TestFileApplied(t *testing.T) {
	useTempDir(t)
	file := `{
		"server":  { "host": "10.0.0.5", "port": 5000 },
		"paths":   { "data": "/tmp/lyra-file-data", "transcode": "/tmp/lyra-file-tc" },
		"libraries": ["/lib/a"],
		"logging": { "level": "warn", "ring": 2000 },
		"scan":    { "workers": 4, "interval": 60, "inotify": true },
		"cache":   { "authSize": 111, "metadataSize": 222, "coverMB": 111, "transcodeMB": 222 }
	}`
	if err := os.WriteFile("config.json", []byte(file), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(LoadOptions{})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Host != "10.0.0.5" || cfg.Port != 5000 {
		t.Errorf("listen = %s:%d", cfg.Host, cfg.Port)
	}
	if cfg.DataDir != "/tmp/lyra-file-data" || cfg.TranscodeDir != "/tmp/lyra-file-tc" {
		t.Errorf("paths = %q %q", cfg.DataDir, cfg.TranscodeDir)
	}
	if len(cfg.Libraries) != 1 || cfg.Libraries[0] != "/lib/a" {
		t.Errorf("Libraries = %v", cfg.Libraries)
	}
	if cfg.LogLevel != "warn" || cfg.LogRing != 2000 {
		t.Errorf("logging = %q %d", cfg.LogLevel, cfg.LogRing)
	}
	if cfg.ScanWorkers != 4 || cfg.ScanInterval != 60 || !cfg.Inotify {
		t.Errorf("scan = %+v", cfg)
	}
	if cfg.Cache.AuthSize != 111 || cfg.Cache.MetadataSize != 222 ||
		cfg.Cache.CoverMB != 111 || cfg.Cache.TranscodeMB != 222 {
		t.Errorf("cache = %+v", cfg.Cache)
	}
}

func TestFilePartialKeepsDefaults(t *testing.T) {
	useTempDir(t)
	if err := os.WriteFile("config.json", []byte(`{"server": {"port": 5000}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(LoadOptions{})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Port != 5000 {
		t.Errorf("Port = %d, want 5000 from file", cfg.Port)
	}
	if cfg.Host != "0.0.0.0" {
		t.Errorf("Host = %q, want default kept", cfg.Host)
	}
	if cfg.LogRing != 5000 {
		t.Errorf("LogRing = %d, want default kept", cfg.LogRing)
	}
}

func TestPrecedenceFlagsEnvFile(t *testing.T) {
	useTempDir(t)
	// File says 5000; env says 6000; flag says 7000.
	if err := os.WriteFile("config.json", []byte(`{"server": {"port": 5000}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LYRA_PORT", "6000")

	cfg, err := Load(LoadOptions{})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Port != 6000 {
		t.Errorf("env over file: Port = %d, want 6000", cfg.Port)
	}

	cfg, err = Load(LoadOptions{Port: 7000})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Port != 7000 {
		t.Errorf("flag over env: Port = %d, want 7000", cfg.Port)
	}
}

func TestExplicitConfigMissingIsError(t *testing.T) {
	useTempDir(t)
	_, err := Load(LoadOptions{ConfigPath: "/nonexistent/lyra-config.json"})
	if err == nil {
		t.Fatal("expected error for missing explicit config file")
	}
}

func TestExplicitConfigPath(t *testing.T) {
	useTempDir(t)
	dir := t.TempDir()
	p := filepath.Join(dir, "custom.json")
	if err := os.WriteFile(p, []byte(`{"server": {"port": 4242}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(LoadOptions{ConfigPath: p})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Port != 4242 {
		t.Errorf("Port = %d, want 4242", cfg.Port)
	}
}

func TestValidation(t *testing.T) {
	cases := []struct {
		name string
		env  map[string]string
	}{
		{"bad port", map[string]string{"LYRA_PORT": "70000"}},
		{"zero port", map[string]string{"LYRA_PORT": "0"}},
		{"non-numeric port", map[string]string{"LYRA_PORT": "abc"}},
		{"bad log level", map[string]string{"LYRA_LOG_LEVEL": "verbose"}},
		{"ring too small", map[string]string{"LYRA_LOG_RING": "10"}},
		{"bad inotify", map[string]string{"LYRA_INOTIFY": "maybe"}},
		{"negative workers", map[string]string{"LYRA_SCAN_WORKERS": "-1"}},
		{"cover mb zero", map[string]string{"LYRA_COVER_CACHE_SIZE": "0"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			useTempDir(t)
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			if _, err := Load(LoadOptions{}); err == nil {
				t.Fatal("expected validation error")
			}
		})
	}
}
