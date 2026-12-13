package config

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

var onzokuEnv = []string{
	"ONZOKU_HOST", "ONZOKU_PORT", "ONZOKU_DATA", "ONZOKU_LIBRARIES", "ONZOKU_LOG_LEVEL",
	"ONZOKU_DB", "ONZOKU_DB_DSN",
	"ONZOKU_SCAN_WORKERS", "ONZOKU_SCAN_INTERVAL", "ONZOKU_INOTIFY", "ONZOKU_WATCH", "ONZOKU_WATCH_DEBOUNCE", "ONZOKU_SCAN_BATCH", "ONZOKU_COMPUTE_REPLAYGAIN", "ONZOKU_FFMPEG_PATH",
	"ONZOKU_TRANSCODE_WORKERS", "ONZOKU_TRANS_CACHE_DIR", "ONZOKU_TRANS_CACHE_SIZE", "ONZOKU_COVER_CACHE_SIZE",
	"ONZOKU_AUTH_CACHE_SIZE", "ONZOKU_METADATA_CACHE_SIZE",
	"ONZOKU_LOG_RING", "ONZOKU_CONFIG",
	"ONZOKU_MASTER_KEY", "ONZOKU_PUBLIC_URL", "ONZOKU_WEB_DIR", "ONZOKU_UPLOAD_MAX_MB",
	"ONZOKU_UPLOAD_MAX_UNPACKED_MB", "ONZOKU_UPLOAD_FOLDER", "ONZOKU_PODCAST_MAX_MB",
	"ONZOKU_MUSICBRAINZ_BASE", "ONZOKU_MUSICBRAINZ_RATE",
	"ONZOKU_MUSICBRAINZ_ARTISTINFO_AFTER_SCAN", "ONZOKU_MUSICBRAINZ_ALBUMINFO_AFTER_SCAN",
	"ONZOKU_LISTENBRAINZ_BASE", "ONZOKU_LISTENBRAINZ_SYNC_MIRROR", "ONZOKU_LISTENBRAINZ_SYNC_AFTER_SCAN",
	"ONZOKU_AUDIOMUSE_URL", "ONZOKU_AUDIOMUSE_API_TOKEN",
	"ONZOKU_LRCLIB_BASE", "ONZOKU_LRARED_BASE", "ONZOKU_NETEASE_BASE", "ONZOKU_CAA_BASE",
}

func clearOnzokuEnv(t *testing.T) {
	t.Helper()
	for _, k := range onzokuEnv {
		t.Setenv(k, "")
	}
}

func useTempDir(t *testing.T) {
	t.Helper()
	clearOnzokuEnv(t)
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
	if cfg.ScanInterval != 0 || cfg.Inotify || cfg.Watch || cfg.WatchDebounce != 5*time.Second || !cfg.ComputeReplayGain {
		t.Errorf("Scan defaults: interval=%d inotify=%v watch=%v watchDebounce=%v computeReplayGain=%v, want 0/false/false/5s/true", cfg.ScanInterval, cfg.Inotify, cfg.Watch, cfg.WatchDebounce, cfg.ComputeReplayGain)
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
	wantData := cfg.DataDir
	if got := cfg.DBPath(); got != filepath.Join(wantData, "onzoku.db") {
		t.Errorf("DBPath() = %q", got)
	}
	if got := cfg.LogFile(); got != filepath.Join(wantData, "logs", "onzoku.log") {
		t.Errorf("LogFile() = %q", got)
	}
	if got := cfg.TranscodeDir; got != filepath.Join(wantData, "transcode") {
		t.Errorf("TranscodeDir = %q", got)
	}
	for _, d := range []string{cfg.DataDir, filepath.Join(cfg.DataDir, "logs"), cfg.TranscodeDir} {
		if _, err := os.Stat(d); err != nil {
			t.Errorf("expected dir %s: %v", d, err)
		}
	}
}

func TestEnvOverrides(t *testing.T) {
	useTempDir(t)
	t.Setenv("ONZOKU_HOST", "127.0.0.1")
	t.Setenv("ONZOKU_PORT", "9999")
	t.Setenv("ONZOKU_DATA", "/tmp/onzoku-test-data")
	t.Setenv("ONZOKU_LIBRARIES", "/music/one, /music/two")
	t.Setenv("ONZOKU_LOG_LEVEL", "debug")
	t.Setenv("ONZOKU_SCAN_WORKERS", "2")
	t.Setenv("ONZOKU_SCAN_INTERVAL", "30")
	t.Setenv("ONZOKU_INOTIFY", "on")
	t.Setenv("ONZOKU_WATCH", "true")
	t.Setenv("ONZOKU_WATCH_DEBOUNCE", "12s")
	t.Setenv("ONZOKU_COMPUTE_REPLAYGAIN", "false")
	t.Setenv("ONZOKU_FFMPEG_PATH", "/usr/bin/ffmpeg")
	t.Setenv("ONZOKU_TRANS_CACHE_DIR", "/tmp/tc")
	t.Setenv("ONZOKU_TRANS_CACHE_SIZE", "2048")
	t.Setenv("ONZOKU_COVER_CACHE_SIZE", "128")
	t.Setenv("ONZOKU_LOG_RING", "1000")

	cfg, err := Load(LoadOptions{})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Host != "127.0.0.1" || cfg.Port != 9999 {
		t.Errorf("listen = %s:%d, want 127.0.0.1:9999", cfg.Host, cfg.Port)
	}
	if cfg.DataDir != "/tmp/onzoku-test-data" {
		t.Errorf("DataDir = %q", cfg.DataDir)
	}
	if len(cfg.Libraries) != 2 || cfg.Libraries[0] != "/music/one" || cfg.Libraries[1] != "/music/two" {
		t.Errorf("Libraries = %v", cfg.Libraries)
	}
	if cfg.LogLevel != "debug" {
		t.Errorf("LogLevel = %q", cfg.LogLevel)
	}
	if cfg.ScanWorkers != 2 || cfg.ScanInterval != 30 || !cfg.Inotify || !cfg.Watch || cfg.WatchDebounce != 12*time.Second || cfg.ComputeReplayGain {
		t.Errorf("scan = workers %d interval %d inotify %v watch %v watchDebounce %v computeReplayGain %v", cfg.ScanWorkers, cfg.ScanInterval, cfg.Inotify, cfg.Watch, cfg.WatchDebounce, cfg.ComputeReplayGain)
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
		"paths":   { "data": "/tmp/onzoku-file-data", "transcode": "/tmp/onzoku-file-tc" },
		"libraries": ["/lib/a"],
		"logging": { "level": "warn", "ring": 2000 },
		"scan":    { "workers": 4, "interval": 60, "inotify": true, "computeReplayGain": false },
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
	if cfg.DataDir != "/tmp/onzoku-file-data" || cfg.TranscodeDir != "/tmp/onzoku-file-tc" {
		t.Errorf("paths = %q %q", cfg.DataDir, cfg.TranscodeDir)
	}
	if len(cfg.Libraries) != 1 || cfg.Libraries[0] != "/lib/a" {
		t.Errorf("Libraries = %v", cfg.Libraries)
	}
	if cfg.LogLevel != "warn" || cfg.LogRing != 2000 {
		t.Errorf("logging = %q %d", cfg.LogLevel, cfg.LogRing)
	}
	if cfg.ScanWorkers != 4 || cfg.ScanInterval != 60 || !cfg.Inotify || cfg.ComputeReplayGain {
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
	if err := os.WriteFile("config.json", []byte(`{"server": {"port": 5000}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ONZOKU_PORT", "6000")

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
	_, err := Load(LoadOptions{ConfigPath: "/nonexistent/onzoku-config.json"})
	if err == nil {
		t.Fatal("expected error for missing explicit config file")
	}
}

func TestFileIntegrations(t *testing.T) {
	useTempDir(t)
	file := `{
		"masterKey": "0123456789abcdef",
		"publicUrl": "https://onzoku.example.com",
		"upload":    { "maxMB": 250, "folder": "My Uploads" },
		"podcast":   { "maxMB": 128 },
		"musicbrainz":  { "base": "http://mb.local", "artistInfoAfterScan": true, "rate": 2 },
		"listenbrainz": { "base": "http://lb.local", "syncAfterScan": true },
		"lyrics":    { "lrclibBase": "http://lrclib.local/get", "lraredBase": "http://lrared.local", "neteaseBase": "http://netease.local" },
		"coverArt":  { "base": "http://caa.local" },
		"cache":     { "authSize": 333, "metadataSize": 444 }
	}`
	if err := os.WriteFile("config.json", []byte(file), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(LoadOptions{})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.MasterKey != "0123456789abcdef" {
		t.Errorf("MasterKey = %q", cfg.MasterKey)
	}
	if cfg.PublicURL != "https://onzoku.example.com" {
		t.Errorf("PublicURL = %q", cfg.PublicURL)
	}
	if cfg.UploadMaxMB != 250 || cfg.UploadFolder != "My Uploads" {
		t.Errorf("upload = %d %q", cfg.UploadMaxMB, cfg.UploadFolder)
	}
	if cfg.PodcastMaxMB != 128 {
		t.Errorf("podcast maxMB = %d", cfg.PodcastMaxMB)
	}
	if cfg.MusicBrainzBase != "http://mb.local" || cfg.MusicBrainzRate != 2 || !cfg.MusicBrainzArtistInfoAfterScan {
		t.Errorf("musicbrainz = %q rate=%v artistInfo=%v", cfg.MusicBrainzBase, cfg.MusicBrainzRate, cfg.MusicBrainzArtistInfoAfterScan)
	}
	if cfg.ListenBrainzBase != "http://lb.local" || !cfg.ListenBrainzSyncAfterScan {
		t.Errorf("listenbrainz = %q syncAfterScan=%v", cfg.ListenBrainzBase, cfg.ListenBrainzSyncAfterScan)
	}
	if cfg.LRCLibBase != "http://lrclib.local/get" || cfg.LRAredBase != "http://lrared.local" ||
		cfg.NeteaseBase != "http://netease.local" {
		t.Errorf("lyrics = %q %q %q", cfg.LRCLibBase, cfg.LRAredBase, cfg.NeteaseBase)
	}
	if cfg.CAABase != "http://caa.local" {
		t.Errorf("coverArt = %q", cfg.CAABase)
	}
	if cfg.Cache.AuthSize != 333 || cfg.Cache.MetadataSize != 444 {
		t.Errorf("cache = %+v", cfg.Cache)
	}
}

func TestIntegrationsPrecedenceEnvOverFile(t *testing.T) {
	useTempDir(t)
	file := `{
		"masterKey": "filefilefilefilefile",
		"musicbrainz": { "base": "http://file.mb.local", "rate": 2 },
		"lyrics":    { "neteaseBase": "http://file.netease.local" }
	}`
	if err := os.WriteFile("config.json", []byte(file), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ONZOKU_MASTER_KEY", "envenvenvenvenvenvenv")
	t.Setenv("ONZOKU_MUSICBRAINZ_BASE", "http://env.mb.local")
	t.Setenv("ONZOKU_NETEASE_BASE", "http://env.netease.local")

	cfg, err := Load(LoadOptions{})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.MasterKey != "envenvenvenvenvenvenv" {
		t.Errorf("env over file: MasterKey = %q", cfg.MasterKey)
	}
	if cfg.MusicBrainzBase != "http://env.mb.local" {
		t.Errorf("env over file: MusicBrainzBase = %q", cfg.MusicBrainzBase)
	}
	if cfg.MusicBrainzRate != 2 {
		t.Errorf("file kept where env absent: MusicBrainzRate = %v", cfg.MusicBrainzRate)
	}
	if cfg.NeteaseBase != "http://env.netease.local" {
		t.Errorf("env over file: NeteaseBase = %q", cfg.NeteaseBase)
	}
}

func TestEnvCacheSizes(t *testing.T) {
	useTempDir(t)
	t.Setenv("ONZOKU_AUTH_CACHE_SIZE", "777")
	t.Setenv("ONZOKU_METADATA_CACHE_SIZE", "888")
	cfg, err := Load(LoadOptions{})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Cache.AuthSize != 777 || cfg.Cache.MetadataSize != 888 {
		t.Errorf("cache = %+v", cfg.Cache)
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
		{"bad port", map[string]string{"ONZOKU_PORT": "70000"}},
		{"zero port", map[string]string{"ONZOKU_PORT": "0"}},
		{"non-numeric port", map[string]string{"ONZOKU_PORT": "abc"}},
		{"bad log level", map[string]string{"ONZOKU_LOG_LEVEL": "verbose"}},
		{"ring too small", map[string]string{"ONZOKU_LOG_RING": "10"}},
		{"bad inotify", map[string]string{"ONZOKU_INOTIFY": "maybe"}},
		{"bad compute replaygain", map[string]string{"ONZOKU_COMPUTE_REPLAYGAIN": "maybe"}},
		{"negative workers", map[string]string{"ONZOKU_SCAN_WORKERS": "-1"}},
		{"cover mb zero", map[string]string{"ONZOKU_COVER_CACHE_SIZE": "0"}},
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
