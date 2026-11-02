// Package config resolves Lyra's runtime configuration.
//
// Precedence (highest wins): CLI flags > LYRA_* env vars > config file
// (JSON, optional) > defaults. Locked contract: docs/milestones/m0-foundation.md §1.
package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
)

// Config is the fully resolved, immutable-after-load server configuration.
type Config struct {
	Host         string
	Port         int
	DataDir      string
	Libraries    []string
	LogLevel     string // debug/info/warn/error
	ScanWorkers  int    // 0 = CPU count
	ScanInterval int    // seconds; 0 = off
	Inotify      bool
	FFmpegPath   string
	TranscodeDir string
	LogRing      int // ring buffer capacity, lines

	Cache CacheConfig
}

// CacheConfig holds the cache tuning knobs (tech-spec §4.3 + cache layer).
type CacheConfig struct {
	AuthSize     int    // in-memory user/token entries
	MetadataSize int    // in-memory DB query result entries
	CoverMB      int    // in-memory cover art budget (LYRA_COVER_CACHE_SIZE)
	TranscodeMB  int64  // on-disk transcode cache budget (LYRA_TRANS_CACHE_SIZE)
}

// LoadOptions carries the CLI flags; empty values mean "flag not given".
type LoadOptions struct {
	ConfigPath string // --config
	Host       string // --host
	Port       int    // --port (0 = not given)
	DataDir    string // --data
	LogLevel   string // --log-level
}

// DefaultConfigFile is used when neither --config nor LYRA_CONFIG is set
// and a file happens to exist at this path in the working directory.
const DefaultConfigFile = "config.json"

func (c *Config) DBPath() string  { return filepath.Join(c.DataDir, "lyra.db") }
func (c *Config) LogFile() string { return filepath.Join(c.DataDir, "logs", "lyra.log") }

// defaults is the bottom of the precedence stack (slice §1.1).
func defaults() *Config {
	return &Config{
		Host:         "0.0.0.0",
		Port:         4100,
		DataDir:      "./data",
		LogLevel:     "info",
		ScanWorkers:  runtime.NumCPU(),
		ScanInterval: 0,
		Inotify:      false,
		FFmpegPath:   "ffmpeg",
		TranscodeDir: "", // derived: $DATA/transcode
		LogRing:      5000,
		Cache: CacheConfig{
			AuthSize:     1000,
			MetadataSize: 5000,
			CoverMB:      512,
			TranscodeMB:  1024,
		},
	}
}

// fileConfig mirrors the JSON config-file shape (slice §1.2). Pointer
// fields distinguish "absent" (keep current value) from "present".
type fileConfig struct {
	Server struct {
		Host       *string `json:"host"`
		Port       *int    `json:"port"`
		FFmpegPath *string `json:"ffmpegPath"`
	} `json:"server"`
	Paths struct {
		Data      *string `json:"data"`
		Transcode *string `json:"transcode"`
	} `json:"paths"`
	Libraries *[]string `json:"libraries"`
	Logging   struct {
		Level *string `json:"level"`
		Ring  *int    `json:"ring"`
	} `json:"logging"`
	Scan struct {
		Workers  *int  `json:"workers"`
		Interval *int  `json:"interval"`
		Inotify  *bool `json:"inotify"`
	} `json:"scan"`
	Cache struct {
		AuthSize     *int   `json:"authSize"`
		MetadataSize *int   `json:"metadataSize"`
		CoverMB      *int   `json:"coverMB"`
		TranscodeMB  *int64 `json:"transcodeMB"`
	} `json:"cache"`
}

func (f *fileConfig) apply(cfg *Config) {
	if f.Server.Host != nil {
		cfg.Host = *f.Server.Host
	}
	if f.Server.Port != nil {
		cfg.Port = *f.Server.Port
	}
	if f.Server.FFmpegPath != nil {
		cfg.FFmpegPath = *f.Server.FFmpegPath
	}
	if f.Paths.Data != nil {
		cfg.DataDir = *f.Paths.Data
	}
	if f.Paths.Transcode != nil {
		cfg.TranscodeDir = *f.Paths.Transcode
	}
	if f.Libraries != nil {
		cfg.Libraries = *f.Libraries
	}
	if f.Logging.Level != nil {
		cfg.LogLevel = *f.Logging.Level
	}
	if f.Logging.Ring != nil {
		cfg.LogRing = *f.Logging.Ring
	}
	if f.Scan.Workers != nil {
		cfg.ScanWorkers = *f.Scan.Workers
	}
	if f.Scan.Interval != nil {
		cfg.ScanInterval = *f.Scan.Interval
	}
	if f.Scan.Inotify != nil {
		cfg.Inotify = *f.Scan.Inotify
	}
	if f.Cache.AuthSize != nil {
		cfg.Cache.AuthSize = *f.Cache.AuthSize
	}
	if f.Cache.MetadataSize != nil {
		cfg.Cache.MetadataSize = *f.Cache.MetadataSize
	}
	if f.Cache.CoverMB != nil {
		cfg.Cache.CoverMB = *f.Cache.CoverMB
	}
	if f.Cache.TranscodeMB != nil {
		cfg.Cache.TranscodeMB = *f.Cache.TranscodeMB
	}
}

// configFilePath resolves where the optional JSON file lives. An explicit
// path (--config or $LYRA_CONFIG) must exist; the implicit default is used
// only if it happens to exist. Returns ("", nil) for "no file".
func configFilePath(opts LoadOptions) (string, error) {
	path := opts.ConfigPath
	if path == "" {
		path = os.Getenv("LYRA_CONFIG")
	}
	if path != "" {
		if _, err := os.Stat(path); err != nil {
			return "", fmt.Errorf("config file %s: %w", path, err)
		}
		return path, nil
	}
	if _, err := os.Stat(DefaultConfigFile); err == nil {
		return DefaultConfigFile, nil
	}
	return "", nil
}

func loadFile(path string, cfg *Config) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("reading config file: %w", err)
	}
	var fc fileConfig
	if err := json.Unmarshal(raw, &fc); err != nil {
		return fmt.Errorf("invalid config JSON in %s: %w", path, err)
	}
	fc.apply(cfg)
	return nil
}

func applyEnv(cfg *Config) error {
	if v := os.Getenv("LYRA_HOST"); v != "" {
		cfg.Host = v
	}
	if v := os.Getenv("LYRA_PORT"); v != "" {
		port, err := strconv.Atoi(v)
		if err != nil {
			return fmt.Errorf("LYRA_PORT: %w", err)
		}
		cfg.Port = port
	}
	if v := os.Getenv("LYRA_DATA"); v != "" {
		cfg.DataDir = v
	}
	if v := os.Getenv("LYRA_LIBRARIES"); v != "" {
		var libs []string
		for _, p := range strings.Split(v, ",") {
			if p = strings.TrimSpace(p); p != "" {
				libs = append(libs, p)
			}
		}
		cfg.Libraries = libs
	}
	if v := os.Getenv("LYRA_LOG_LEVEL"); v != "" {
		cfg.LogLevel = v
	}
	if v := os.Getenv("LYRA_SCAN_WORKERS"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil {
			return fmt.Errorf("LYRA_SCAN_WORKERS: %w", err)
		}
		cfg.ScanWorkers = n
	}
	if v := os.Getenv("LYRA_SCAN_INTERVAL"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil {
			return fmt.Errorf("LYRA_SCAN_INTERVAL: %w", err)
		}
		cfg.ScanInterval = n
	}
	if v := os.Getenv("LYRA_INOTIFY"); v != "" {
		on, err := parseBoolEnv(v)
		if err != nil {
			return fmt.Errorf("LYRA_INOTIFY: %w", err)
		}
		cfg.Inotify = on
	}
	if v := os.Getenv("LYRA_FFMPEG_PATH"); v != "" {
		cfg.FFmpegPath = v
	}
	if v := os.Getenv("LYRA_TRANS_CACHE_DIR"); v != "" {
		cfg.TranscodeDir = v
	}
	if v := os.Getenv("LYRA_TRANS_CACHE_SIZE"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			return fmt.Errorf("LYRA_TRANS_CACHE_SIZE: %w", err)
		}
		cfg.Cache.TranscodeMB = n
	}
	if v := os.Getenv("LYRA_COVER_CACHE_SIZE"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil {
			return fmt.Errorf("LYRA_COVER_CACHE_SIZE: %w", err)
		}
		cfg.Cache.CoverMB = n
	}
	if v := os.Getenv("LYRA_LOG_RING"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil {
			return fmt.Errorf("LYRA_LOG_RING: %w", err)
		}
		cfg.LogRing = n
	}
	return nil
}

func applyFlags(cfg *Config, opts LoadOptions) {
	if opts.Host != "" {
		cfg.Host = opts.Host
	}
	if opts.Port != 0 {
		cfg.Port = opts.Port
	}
	if opts.DataDir != "" {
		cfg.DataDir = opts.DataDir
	}
	if opts.LogLevel != "" {
		cfg.LogLevel = opts.LogLevel
	}
}

func parseBoolEnv(v string) (bool, error) {
	switch strings.ToLower(v) {
	case "on", "true", "1", "yes":
		return true, nil
	case "off", "false", "0", "no":
		return false, nil
	default:
		return false, fmt.Errorf("value %q must be on/off, true/false, or 1/0", v)
	}
}

func validate(cfg *Config) error {
	if cfg.Port < 1 || cfg.Port > 65535 {
		return fmt.Errorf("listen port %d out of range 1-65535", cfg.Port)
	}
	switch strings.ToLower(cfg.LogLevel) {
	case "debug", "info", "warn", "error":
		cfg.LogLevel = strings.ToLower(cfg.LogLevel)
	default:
		return fmt.Errorf("log level %q must be debug/info/warn/error", cfg.LogLevel)
	}
	if cfg.LogRing < 100 {
		return fmt.Errorf("log ring buffer %d below minimum 100", cfg.LogRing)
	}
	if cfg.ScanWorkers < 0 {
		return fmt.Errorf("scan workers %d must be >= 0", cfg.ScanWorkers)
	}
	if cfg.Cache.CoverMB < 1 {
		return fmt.Errorf("cover cache size %d MB below minimum 1", cfg.Cache.CoverMB)
	}
	if cfg.Cache.TranscodeMB < 1 {
		return fmt.Errorf("transcode cache size %d MB below minimum 1", cfg.Cache.TranscodeMB)
	}
	return nil
}

// Load resolves the configuration per the locked precedence and creates
// the runtime directories. It never fails on a missing default file.
func Load(opts LoadOptions) (*Config, error) {
	cfg := defaults()

	path, err := configFilePath(opts)
	if err != nil {
		return nil, err
	}
	if path != "" {
		if err := loadFile(path, cfg); err != nil {
			return nil, err
		}
	}
	if err := applyEnv(cfg); err != nil {
		return nil, err
	}
	applyFlags(cfg, opts)

	// Derived paths (slice §1.1): DB, logs, transcode dir.
	if cfg.TranscodeDir == "" {
		cfg.TranscodeDir = filepath.Join(cfg.DataDir, "transcode")
	}
	logDir := filepath.Join(cfg.DataDir, "logs")

	if err := validate(cfg); err != nil {
		return nil, err
	}
	for _, dir := range []string{cfg.DataDir, logDir, cfg.TranscodeDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, fmt.Errorf("creating %s: %w", dir, err)
		}
	}
	return cfg, nil
}
