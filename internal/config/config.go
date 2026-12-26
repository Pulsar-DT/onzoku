// Package config resolves Onzoku's runtime configuration.
package config

import (
	"encoding/json"
	"fmt"
	"math"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// Database engines.
const (
	DBPostgres = "postgres"
	DBSQLite   = "sqlite"
)

// Config is the fully resolved, immutable-after-load server configuration.
type Config struct {
	Host               string
	Port               int
	TrustedProxies     []string
	CORSAllowedOrigins []string
	DataDir            string
	Libraries     []string
	LogLevel      string
	DBEngine      string
	DBDSN         string
	ScanWorkers   int
	ScanBatch     int
	ScanInterval      int
	Inotify           bool
	Watch             bool
	WatchDebounce     time.Duration
	ComputeReplayGain bool
	FFmpegPath                string
	TranscodeDir              string
	TranscodeWork             int
	TranscodeReplayGain       string
	TranscodeReplayGainPreamp float64
	LogRing                   int

	ProxyAuthEnabled    bool
	ProxyAuthHeader     string
	ProxyAuthAutoCreate bool

	JukeboxEnabled bool
	JukeboxBackend string
	MPVPath        string

	MasterKey     string
	AdminUser     string
	AdminPassword string

	LRCLibBase  string
	LRAredBase  string
	NeteaseBase string
	CAABase     string

	MusicBrainzBase                string
	MusicBrainzArtistInfoAfterScan bool
	MusicBrainzAlbumInfoAfterScan  bool
	MusicBrainzRate                float64
	ListenBrainzBase               string
	ListenBrainzSyncMirror         bool
	ListenBrainzSyncAfterScan      bool

	PublicURL           string
	WebDir              string
	UploadMaxMB         int
	UploadMaxUnpackedMB int
	UploadFolder        string
	PodcastMaxMB           int
	PodcastRefreshInterval time.Duration

	Federation             bool
	FederationAllowPrivate bool
	FederationCacheMB      int
	WebhooksAllowPrivate   bool

	Cache CacheConfig
}

// CacheConfig holds the cache tuning knobs.
type CacheConfig struct {
	AuthSize     int
	MetadataSize int
	CoverMB      int
	TranscodeMB  int64
}

// LoadOptions carries the CLI flags; empty values mean "flag not given".
type LoadOptions struct {
	ConfigPath string
	Host       string
	Port       int
	DataDir    string
	LogLevel   string
}

const DefaultConfigFile = "config.json"

func (c *Config) DBPath() string  { return filepath.Join(c.DataDir, "onzoku.db") }
func (c *Config) LogFile() string { return filepath.Join(c.DataDir, "logs", "onzoku.log") }

func defaults() *Config {
	return &Config{
		Host:                "0.0.0.0",
		Port:                4100,
		DataDir:             "./data",
		LogLevel:            "info",
		DBEngine:            DBPostgres,
		DBDSN:               "postgres://onzoku:onzoku@localhost:5432/onzoku",
		ScanWorkers:         runtime.NumCPU(),
		ScanBatch:           0,
		ScanInterval:        0,
		Inotify:             false,
		Watch:               false,
		WatchDebounce:       5 * time.Second,
		ComputeReplayGain:   true,
		FFmpegPath:                "ffmpeg",
		TranscodeDir:              "",
		TranscodeWork:             runtime.NumCPU(),
		TranscodeReplayGain:       "",
		TranscodeReplayGainPreamp: 0,
		ProxyAuthEnabled:          false,
		ProxyAuthHeader:           "Remote-User",
		ProxyAuthAutoCreate:       false,
		JukeboxEnabled:            false,
		JukeboxBackend:            "",
		MPVPath:                   "mpv",
		LogRing:                   5000,
		UploadMaxMB:         500,
		UploadMaxUnpackedMB: 4096,
		UploadFolder:        "Uploads",
		PodcastMaxMB:           500,
		PodcastRefreshInterval: time.Hour,
		Federation:          false,
		FederationAllowPrivate: false,
		FederationCacheMB:   500,
		MusicBrainzRate:     1,
		Cache: CacheConfig{
			AuthSize:     1000,
			MetadataSize: 5000,
			CoverMB:      512,
			TranscodeMB:  1024,
		},
	}
}

type fileConfig struct {
	Server struct {
		Host               *string   `json:"host"`
		Port               *int      `json:"port"`
		FFmpegPath         *string   `json:"ffmpegPath"`
		TrustedProxies     *[]string `json:"trustedProxies"`
		CORSAllowedOrigins *[]string `json:"corsAllowedOrigins"`
	} `json:"server"`
	Paths struct {
		Data      *string `json:"data"`
		Transcode *string `json:"transcode"`
		Web       *string `json:"web"`
	} `json:"paths"`
	Libraries *[]string `json:"libraries"`
	Transcode struct {
		Workers          *int     `json:"workers"`
		ReplayGain       *string  `json:"replayGain"`
		ReplayGainPreamp *float64 `json:"replayGainPreamp"`
	} `json:"transcode"`
	ProxyAuth struct {
		Enabled    *bool   `json:"enabled"`
		Header     *string `json:"header"`
		AutoCreate *bool   `json:"autoCreate"`
	} `json:"proxyAuth"`
	Jukebox struct {
		Enabled *bool   `json:"enabled"`
		Backend *string `json:"backend"`
		MPVPath *string `json:"mpvPath"`
	} `json:"jukebox"`
	DB struct {
		Engine *string `json:"engine"`
		DSN    *string `json:"dsn"`
	} `json:"db"`
	Logging struct {
		Level *string `json:"level"`
		Ring  *int    `json:"ring"`
	} `json:"logging"`
	Scan struct {
		Workers           *int    `json:"workers"`
		Interval          *int    `json:"interval"`
		Inotify           *bool   `json:"inotify"`
		Watch             *bool   `json:"watch"`
		WatchDebounce     *string `json:"watchDebounce"`
		Batch             *int    `json:"batch"`
		ComputeReplayGain *bool   `json:"computeReplayGain"`
	} `json:"scan"`
	Cache struct {
		AuthSize     *int   `json:"authSize"`
		MetadataSize *int   `json:"metadataSize"`
		CoverMB      *int   `json:"coverMB"`
		TranscodeMB  *int64 `json:"transcodeMB"`
	} `json:"cache"`
	MasterKey *string `json:"masterKey"`
	PublicURL *string `json:"publicUrl"`
	Upload    struct {
		MaxMB         *int    `json:"maxMB"`
		MaxUnpackedMB *int    `json:"maxUnpackedMB"`
		Folder        *string `json:"folder"`
	} `json:"upload"`
	Podcast struct {
		MaxMB           *int    `json:"maxMB"`
		RefreshInterval *string `json:"refreshInterval"`
	} `json:"podcast"`
	Federation struct {
		Enabled      *bool `json:"enabled"`
		AllowPrivate *bool `json:"allowPrivate"`
		CacheMB      *int  `json:"cacheMB"`
	} `json:"federation"`
	Webhooks struct {
		AllowPrivate *bool `json:"allowPrivate"`
	} `json:"webhooks"`
	MusicBrainz struct {
		Base                *string  `json:"base"`
		ArtistInfoAfterScan *bool    `json:"artistInfoAfterScan"`
		AlbumInfoAfterScan  *bool    `json:"albumInfoAfterScan"`
		Rate                *float64 `json:"rate"`
	} `json:"musicbrainz"`
	ListenBrainz struct {
		Base          *string `json:"base"`
		SyncMirror    *bool   `json:"syncMirror"`
		SyncAfterScan *bool   `json:"syncAfterScan"`
	} `json:"listenbrainz"`
	Lyrics struct {
		LRCLibBase  *string `json:"lrclibBase"`
		LRAredBase  *string `json:"lraredBase"`
		NeteaseBase *string `json:"neteaseBase"`
	} `json:"lyrics"`
	CoverArt struct {
		Base *string `json:"base"`
	} `json:"coverArt"`
}

func (f *fileConfig) apply(cfg *Config) error {
	if f.Server.Host != nil {
		cfg.Host = *f.Server.Host
	}
	if f.Server.Port != nil {
		cfg.Port = *f.Server.Port
	}
	if f.Server.FFmpegPath != nil {
		cfg.FFmpegPath = *f.Server.FFmpegPath
	}
	if f.Server.TrustedProxies != nil {
		cfg.TrustedProxies = append([]string(nil), (*f.Server.TrustedProxies)...)
	}
	if f.Server.CORSAllowedOrigins != nil {
		cfg.CORSAllowedOrigins = append([]string(nil), (*f.Server.CORSAllowedOrigins)...)
	}
	if f.Paths.Data != nil {
		cfg.DataDir = *f.Paths.Data
	}
	if f.Paths.Transcode != nil {
		cfg.TranscodeDir = *f.Paths.Transcode
	}
	if f.Paths.Web != nil {
		cfg.WebDir = *f.Paths.Web
	}
	if f.Libraries != nil {
		cfg.Libraries = *f.Libraries
	}
	if f.Transcode.Workers != nil {
		cfg.TranscodeWork = *f.Transcode.Workers
	}
	if f.Transcode.ReplayGain != nil {
		cfg.TranscodeReplayGain = strings.ToLower(strings.TrimSpace(*f.Transcode.ReplayGain))
	}
	if f.Transcode.ReplayGainPreamp != nil {
		cfg.TranscodeReplayGainPreamp = *f.Transcode.ReplayGainPreamp
	}
	if f.ProxyAuth.Enabled != nil {
		cfg.ProxyAuthEnabled = *f.ProxyAuth.Enabled
	}
	if f.ProxyAuth.Header != nil {
		cfg.ProxyAuthHeader = strings.TrimSpace(*f.ProxyAuth.Header)
	}
	if f.ProxyAuth.AutoCreate != nil {
		cfg.ProxyAuthAutoCreate = *f.ProxyAuth.AutoCreate
	}
	if f.Jukebox.Enabled != nil {
		cfg.JukeboxEnabled = *f.Jukebox.Enabled
	}
	if f.Jukebox.Backend != nil {
		cfg.JukeboxBackend = strings.ToLower(strings.TrimSpace(*f.Jukebox.Backend))
	}
	if f.Jukebox.MPVPath != nil {
		cfg.MPVPath = strings.TrimSpace(*f.Jukebox.MPVPath)
	}
	if f.DB.Engine != nil {
		cfg.DBEngine = *f.DB.Engine
	}
	if f.DB.DSN != nil {
		cfg.DBDSN = *f.DB.DSN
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
	if f.Scan.Watch != nil {
		cfg.Watch = *f.Scan.Watch
	}
	if f.Scan.WatchDebounce != nil {
		d, err := time.ParseDuration(strings.TrimSpace(*f.Scan.WatchDebounce))
		if err != nil {
			return fmt.Errorf("scan.watchDebounce %q: %w", *f.Scan.WatchDebounce, err)
		}
		cfg.WatchDebounce = d
	}
	if f.Scan.Batch != nil {
		cfg.ScanBatch = *f.Scan.Batch
	}
	if f.Scan.ComputeReplayGain != nil {
		cfg.ComputeReplayGain = *f.Scan.ComputeReplayGain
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
	if f.MasterKey != nil {
		cfg.MasterKey = *f.MasterKey
	}
	if f.PublicURL != nil {
		cfg.PublicURL = *f.PublicURL
	}
	if f.Upload.MaxMB != nil {
		cfg.UploadMaxMB = *f.Upload.MaxMB
	}
	if f.Upload.MaxUnpackedMB != nil {
		cfg.UploadMaxUnpackedMB = *f.Upload.MaxUnpackedMB
	}
	if f.Upload.Folder != nil {
		cfg.UploadFolder = *f.Upload.Folder
	}
	if f.Podcast.MaxMB != nil {
		cfg.PodcastMaxMB = *f.Podcast.MaxMB
	}
	if f.Podcast.RefreshInterval != nil {
		raw := strings.TrimSpace(*f.Podcast.RefreshInterval)
		if raw == "0" {
			cfg.PodcastRefreshInterval = 0
		} else {
			d, err := time.ParseDuration(raw)
			if err != nil {
				return fmt.Errorf("podcast.refreshInterval %q: %w", *f.Podcast.RefreshInterval, err)
			}
			if d < 0 {
				return fmt.Errorf("podcast.refreshInterval %q must be >= 0", *f.Podcast.RefreshInterval)
			}
			cfg.PodcastRefreshInterval = d
		}
	}
	if f.Federation.Enabled != nil {
		cfg.Federation = *f.Federation.Enabled
	}
	if f.Federation.AllowPrivate != nil {
		cfg.FederationAllowPrivate = *f.Federation.AllowPrivate
	}
	if f.Federation.CacheMB != nil {
		cfg.FederationCacheMB = *f.Federation.CacheMB
	}
	if f.MusicBrainz.Base != nil {
		cfg.MusicBrainzBase = *f.MusicBrainz.Base
	}
	if f.MusicBrainz.ArtistInfoAfterScan != nil {
		cfg.MusicBrainzArtistInfoAfterScan = *f.MusicBrainz.ArtistInfoAfterScan
	}
	if f.MusicBrainz.AlbumInfoAfterScan != nil {
		cfg.MusicBrainzAlbumInfoAfterScan = *f.MusicBrainz.AlbumInfoAfterScan
	}
	if f.MusicBrainz.Rate != nil {
		cfg.MusicBrainzRate = *f.MusicBrainz.Rate
	}
	if f.ListenBrainz.Base != nil {
		cfg.ListenBrainzBase = *f.ListenBrainz.Base
	}
	if f.ListenBrainz.SyncMirror != nil {
		cfg.ListenBrainzSyncMirror = *f.ListenBrainz.SyncMirror
	}
	if f.ListenBrainz.SyncAfterScan != nil {
		cfg.ListenBrainzSyncAfterScan = *f.ListenBrainz.SyncAfterScan
	}
	if f.Lyrics.LRCLibBase != nil {
		cfg.LRCLibBase = *f.Lyrics.LRCLibBase
	}
	if f.Lyrics.LRAredBase != nil {
		cfg.LRAredBase = *f.Lyrics.LRAredBase
	}
	if f.Lyrics.NeteaseBase != nil {
		cfg.NeteaseBase = *f.Lyrics.NeteaseBase
	}
	if f.CoverArt.Base != nil {
		cfg.CAABase = *f.CoverArt.Base
	}
	if f.Webhooks.AllowPrivate != nil {
		cfg.WebhooksAllowPrivate = *f.Webhooks.AllowPrivate
	}
	return nil
}

func configFilePath(opts LoadOptions) (string, error) {
	path := opts.ConfigPath
	if path == "" {
		path = os.Getenv("ONZOKU_CONFIG")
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
	if err := fc.apply(cfg); err != nil {
		return fmt.Errorf("invalid config in %s: %w", path, err)
	}
	return nil
}

func applyEnv(cfg *Config) error {
	if v := os.Getenv("ONZOKU_HOST"); v != "" {
		cfg.Host = v
	}
	if v, ok := os.LookupEnv("ONZOKU_TRUSTED_PROXIES"); ok {
		cfg.TrustedProxies = splitCSV(v)
	}
	if v, ok := os.LookupEnv("ONZOKU_CORS_ALLOWED_ORIGINS"); ok {
		cfg.CORSAllowedOrigins = splitCSV(v)
	}
	if v := os.Getenv("ONZOKU_PORT"); v != "" {
		port, err := strconv.Atoi(v)
		if err != nil {
			return fmt.Errorf("ONZOKU_PORT: %w", err)
		}
		cfg.Port = port
	}
	if v := os.Getenv("ONZOKU_DATA"); v != "" {
		cfg.DataDir = v
	}
	if v := os.Getenv("ONZOKU_DB"); v != "" {
		cfg.DBEngine = strings.ToLower(v)
	}
	if v := os.Getenv("ONZOKU_DB_DSN"); v != "" {
		cfg.DBDSN = v
	}
	if v := os.Getenv("ONZOKU_LIBRARIES"); v != "" {
		var libs []string
		for _, p := range strings.Split(v, ",") {
			if p = strings.TrimSpace(p); p != "" {
				libs = append(libs, p)
			}
		}
		cfg.Libraries = libs
	}
	if v := os.Getenv("ONZOKU_LOG_LEVEL"); v != "" {
		cfg.LogLevel = v
	}
	if v := os.Getenv("ONZOKU_SCAN_WORKERS"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil {
			return fmt.Errorf("ONZOKU_SCAN_WORKERS: %w", err)
		}
		cfg.ScanWorkers = n
	}
	if v := os.Getenv("ONZOKU_SCAN_BATCH"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil {
			return fmt.Errorf("ONZOKU_SCAN_BATCH: %w", err)
		}
		cfg.ScanBatch = n
	}
	if v := os.Getenv("ONZOKU_SCAN_INTERVAL"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil {
			return fmt.Errorf("ONZOKU_SCAN_INTERVAL: %w", err)
		}
		cfg.ScanInterval = n
	}
	if v := os.Getenv("ONZOKU_INOTIFY"); v != "" {
		on, err := parseBoolEnv(v)
		if err != nil {
			return fmt.Errorf("ONZOKU_INOTIFY: %w", err)
		}
		cfg.Inotify = on
	}
	if v := os.Getenv("ONZOKU_WATCH"); v != "" {
		on, err := parseBoolEnv(v)
		if err != nil {
			return fmt.Errorf("ONZOKU_WATCH: %w", err)
		}
		cfg.Watch = on
	}
	if v := os.Getenv("ONZOKU_WATCH_DEBOUNCE"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil {
			return fmt.Errorf("ONZOKU_WATCH_DEBOUNCE: %w", err)
		}
		if d <= 0 {
			return fmt.Errorf("ONZOKU_WATCH_DEBOUNCE: %s must be > 0", d)
		}
		cfg.WatchDebounce = d
	}
	if v := os.Getenv("ONZOKU_COMPUTE_REPLAYGAIN"); v != "" {
		on, err := parseBoolEnv(v)
		if err != nil {
			return fmt.Errorf("ONZOKU_COMPUTE_REPLAYGAIN: %w", err)
		}
		cfg.ComputeReplayGain = on
	}
	if v := os.Getenv("ONZOKU_FFMPEG_PATH"); v != "" {
		cfg.FFmpegPath = v
	}
	if v := os.Getenv("ONZOKU_TRANSCODE_WORKERS"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil {
			return fmt.Errorf("ONZOKU_TRANSCODE_WORKERS: %w", err)
		}
		if n < 1 {
			return fmt.Errorf("ONZOKU_TRANSCODE_WORKERS: %d below minimum 1", n)
		}
		cfg.TranscodeWork = n
	}
	if v, ok := os.LookupEnv("ONZOKU_TRANSCODE_REPLAYGAIN"); ok {
		cfg.TranscodeReplayGain = strings.ToLower(strings.TrimSpace(v))
	}
	if v := os.Getenv("ONZOKU_TRANSCODE_REPLAYGAIN_PREAMP"); v != "" {
		f, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
		if err != nil {
			return fmt.Errorf("ONZOKU_TRANSCODE_REPLAYGAIN_PREAMP: %w", err)
		}
		cfg.TranscodeReplayGainPreamp = f
	}
	if v := os.Getenv("ONZOKU_PROXY_AUTH_ENABLED"); v != "" {
		on, err := parseBoolEnv(v)
		if err != nil {
			return fmt.Errorf("ONZOKU_PROXY_AUTH_ENABLED: %w", err)
		}
		cfg.ProxyAuthEnabled = on
	}
	if v := os.Getenv("ONZOKU_PROXY_AUTH_HEADER"); v != "" {
		cfg.ProxyAuthHeader = strings.TrimSpace(v)
	}
	if v := os.Getenv("ONZOKU_PROXY_AUTH_AUTO_CREATE"); v != "" {
		on, err := parseBoolEnv(v)
		if err != nil {
			return fmt.Errorf("ONZOKU_PROXY_AUTH_AUTO_CREATE: %w", err)
		}
		cfg.ProxyAuthAutoCreate = on
	}
	if v := os.Getenv("ONZOKU_JUKEBOX_ENABLED"); v != "" {
		on, err := parseBoolEnv(v)
		if err != nil {
			return fmt.Errorf("ONZOKU_JUKEBOX_ENABLED: %w", err)
		}
		cfg.JukeboxEnabled = on
	}
	if v, ok := os.LookupEnv("ONZOKU_JUKEBOX_BACKEND"); ok {
		cfg.JukeboxBackend = strings.ToLower(strings.TrimSpace(v))
	}
	if v := os.Getenv("ONZOKU_MPV_PATH"); v != "" {
		cfg.MPVPath = strings.TrimSpace(v)
	}
	if v := os.Getenv("ONZOKU_TRANS_CACHE_DIR"); v != "" {
		cfg.TranscodeDir = v
	}
	if v := os.Getenv("ONZOKU_TRANS_CACHE_SIZE"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			return fmt.Errorf("ONZOKU_TRANS_CACHE_SIZE: %w", err)
		}
		cfg.Cache.TranscodeMB = n
	}
	if v := os.Getenv("ONZOKU_COVER_CACHE_SIZE"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil {
			return fmt.Errorf("ONZOKU_COVER_CACHE_SIZE: %w", err)
		}
		cfg.Cache.CoverMB = n
	}
	if v := os.Getenv("ONZOKU_AUTH_CACHE_SIZE"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil {
			return fmt.Errorf("ONZOKU_AUTH_CACHE_SIZE: %w", err)
		}
		cfg.Cache.AuthSize = n
	}
	if v := os.Getenv("ONZOKU_METADATA_CACHE_SIZE"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil {
			return fmt.Errorf("ONZOKU_METADATA_CACHE_SIZE: %w", err)
		}
		cfg.Cache.MetadataSize = n
	}
	if v := os.Getenv("ONZOKU_LOG_RING"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil {
			return fmt.Errorf("ONZOKU_LOG_RING: %w", err)
		}
		cfg.LogRing = n
	}
	if v := os.Getenv("ONZOKU_MUSICBRAINZ_BASE"); v != "" {
		cfg.MusicBrainzBase = v
	}
	if v := os.Getenv("ONZOKU_MUSICBRAINZ_ARTISTINFO_AFTER_SCAN"); v != "" {
		on, err := parseBoolEnv(v)
		if err != nil {
			return fmt.Errorf("ONZOKU_MUSICBRAINZ_ARTISTINFO_AFTER_SCAN: %w", err)
		}
		cfg.MusicBrainzArtistInfoAfterScan = on
	}
	if v := os.Getenv("ONZOKU_MUSICBRAINZ_ALBUMINFO_AFTER_SCAN"); v != "" {
		on, err := parseBoolEnv(v)
		if err != nil {
			return fmt.Errorf("ONZOKU_MUSICBRAINZ_ALBUMINFO_AFTER_SCAN: %w", err)
		}
		cfg.MusicBrainzAlbumInfoAfterScan = on
	}
	if v := os.Getenv("ONZOKU_MUSICBRAINZ_RATE"); v != "" {
		n, err := strconv.ParseFloat(v, 64)
		if err != nil {
			return fmt.Errorf("ONZOKU_MUSICBRAINZ_RATE: %w", err)
		}
		if n < 0 || math.IsNaN(n) || math.IsInf(n, 0) {
			return fmt.Errorf("ONZOKU_MUSICBRAINZ_RATE: %v must be a finite number >= 0", n)
		}
		cfg.MusicBrainzRate = n
	}
	if v := os.Getenv("ONZOKU_LISTENBRAINZ_BASE"); v != "" {
		cfg.ListenBrainzBase = v
	}
	if v := os.Getenv("ONZOKU_LISTENBRAINZ_SYNC_MIRROR"); v != "" {
		on, err := parseBoolEnv(v)
		if err != nil {
			return fmt.Errorf("ONZOKU_LISTENBRAINZ_SYNC_MIRROR: %w", err)
		}
		cfg.ListenBrainzSyncMirror = on
	}
	if v := os.Getenv("ONZOKU_LISTENBRAINZ_SYNC_AFTER_SCAN"); v != "" {
		on, err := parseBoolEnv(v)
		if err != nil {
			return fmt.Errorf("ONZOKU_LISTENBRAINZ_SYNC_AFTER_SCAN: %w", err)
		}
		cfg.ListenBrainzSyncAfterScan = on
	}
	if v := os.Getenv("ONZOKU_MASTER_KEY"); v != "" {
		cfg.MasterKey = v
	}
	if v := strings.TrimSpace(os.Getenv("ONZOKU_ADMIN_USER")); v != "" {
		cfg.AdminUser = v
	}
	if v := os.Getenv("ONZOKU_ADMIN_PASSWORD"); v != "" {
		cfg.AdminPassword = v
	}
	if v := os.Getenv("ONZOKU_LRCLIB_BASE"); v != "" {
		cfg.LRCLibBase = v
	}
	if v := os.Getenv("ONZOKU_LRARED_BASE"); v != "" {
		cfg.LRAredBase = v
	}
	if v := os.Getenv("ONZOKU_NETEASE_BASE"); v != "" {
		cfg.NeteaseBase = v
	}
	if v := os.Getenv("ONZOKU_CAA_BASE"); v != "" {
		cfg.CAABase = v
	}
	if v := os.Getenv("ONZOKU_PUBLIC_URL"); v != "" {
		cfg.PublicURL = v
	}
	if v := os.Getenv("ONZOKU_WEB_DIR"); v != "" {
		cfg.WebDir = v
	}
	if v := os.Getenv("ONZOKU_UPLOAD_MAX_MB"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil {
			return fmt.Errorf("ONZOKU_UPLOAD_MAX_MB: %w", err)
		}
		if n < 1 {
			return fmt.Errorf("ONZOKU_UPLOAD_MAX_MB: %d below minimum 1", n)
		}
		cfg.UploadMaxMB = n
	}
	if v := os.Getenv("ONZOKU_UPLOAD_MAX_UNPACKED_MB"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil {
			return fmt.Errorf("ONZOKU_UPLOAD_MAX_UNPACKED_MB: %w", err)
		}
		if n < 1 {
			return fmt.Errorf("ONZOKU_UPLOAD_MAX_UNPACKED_MB: %d below minimum 1", n)
		}
		cfg.UploadMaxUnpackedMB = n
	}
	if v := os.Getenv("ONZOKU_UPLOAD_FOLDER"); v != "" {
		cfg.UploadFolder = v
	}
	if v := os.Getenv("ONZOKU_PODCAST_MAX_MB"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil {
			return fmt.Errorf("ONZOKU_PODCAST_MAX_MB: %w", err)
		}
		if n < 1 {
			return fmt.Errorf("ONZOKU_PODCAST_MAX_MB: %d below minimum 1", n)
		}
		cfg.PodcastMaxMB = n
	}
	if v, ok := os.LookupEnv("ONZOKU_PODCAST_REFRESH_INTERVAL"); ok {
		raw := strings.TrimSpace(v)
		if raw == "0" {
			cfg.PodcastRefreshInterval = 0
		} else if raw != "" {
			d, err := time.ParseDuration(raw)
			if err != nil {
				return fmt.Errorf("ONZOKU_PODCAST_REFRESH_INTERVAL: %w", err)
			}
			if d < 0 {
				return fmt.Errorf("ONZOKU_PODCAST_REFRESH_INTERVAL: %s must be >= 0", raw)
			}
			cfg.PodcastRefreshInterval = d
		}
	}
	if v := os.Getenv("ONZOKU_FEDERATION"); v != "" {
		on, err := parseBoolEnv(v)
		if err != nil {
			return fmt.Errorf("ONZOKU_FEDERATION: %w", err)
		}
		cfg.Federation = on
	}
	if v := os.Getenv("ONZOKU_FEDERATION_ALLOW_PRIVATE"); v != "" {
		on, err := parseBoolEnv(v)
		if err != nil {
			return fmt.Errorf("ONZOKU_FEDERATION_ALLOW_PRIVATE: %w", err)
		}
		cfg.FederationAllowPrivate = on
	}
	if v := os.Getenv("ONZOKU_FEDERATION_CACHE_MB"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil {
			return fmt.Errorf("ONZOKU_FEDERATION_CACHE_MB: %w", err)
		}
		if n < 1 {
			return fmt.Errorf("ONZOKU_FEDERATION_CACHE_MB: %d below minimum 1", n)
		}
		cfg.FederationCacheMB = n
	}
	if v := os.Getenv("ONZOKU_WEBHOOKS_ALLOW_PRIVATE"); v != "" {
		on, err := parseBoolEnv(v)
		if err != nil {
			return fmt.Errorf("ONZOKU_WEBHOOKS_ALLOW_PRIVATE: %w", err)
		}
		cfg.WebhooksAllowPrivate = on
	}
	return nil
}

func (c *Config) PublicURLBase() string {
	if c.PublicURL != "" {
		return strings.TrimRight(c.PublicURL, "/")
	}
	host := c.Host
	if host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(host, strconv.Itoa(c.Port))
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

func splitCSV(v string) []string {
	var out []string
	for _, part := range strings.Split(v, ",") {
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

// ParseTrustedProxies parses TrustedProxies entries (IPs or CIDRs) into normalized prefixes.
func (c *Config) ParseTrustedProxies() ([]netip.Prefix, error) {
	if c == nil || len(c.TrustedProxies) == 0 {
		return nil, nil
	}
	out := make([]netip.Prefix, 0, len(c.TrustedProxies))
	for _, raw := range c.TrustedProxies {
		s := strings.TrimSpace(raw)
		if s == "" {
			continue
		}
		if strings.Contains(s, "/") {
			p, err := netip.ParsePrefix(s)
			if err != nil {
				return nil, fmt.Errorf("trusted proxy CIDR %q: %w", raw, err)
			}
			if addr := p.Addr(); addr.Is4In6() {
				if p.Bits() < 96 {
					return nil, fmt.Errorf("trusted proxy CIDR %q: IPv4-mapped IPv6 prefix length %d must be at least 96", raw, p.Bits())
				}
				p = netip.PrefixFrom(addr.Unmap(), p.Bits()-96).Masked()
			} else {
				p = p.Masked()
			}
			out = append(out, p)
			continue
		}
		addr, err := netip.ParseAddr(s)
		if err != nil {
			return nil, fmt.Errorf("trusted proxy IP %q: %w", raw, err)
		}
		addr = addr.Unmap()
		out = append(out, netip.PrefixFrom(addr, addr.BitLen()))
	}
	return out, nil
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
	cfg.DBEngine = strings.ToLower(strings.TrimSpace(cfg.DBEngine))
	switch cfg.DBEngine {
	case DBPostgres:
		if cfg.DBDSN == "" {
			return fmt.Errorf("DB engine %q requires a DSN (ONZOKU_DB_DSN)", cfg.DBEngine)
		}
	case DBSQLite:
	default:
		return fmt.Errorf("DB engine %q must be %s or %s", cfg.DBEngine, DBPostgres, DBSQLite)
	}
	if cfg.ScanBatch < 0 {
		return fmt.Errorf("scan batch %d must be >= 0", cfg.ScanBatch)
	}
	if cfg.ScanWorkers < 0 {
		return fmt.Errorf("scan workers %d must be >= 0", cfg.ScanWorkers)
	}
	if cfg.WatchDebounce <= 0 {
		return fmt.Errorf("watch debounce %s must be > 0", cfg.WatchDebounce)
	}
	if cfg.TranscodeWork < 1 {
		return fmt.Errorf("transcode workers %d below minimum 1", cfg.TranscodeWork)
	}
	if cfg.UploadMaxMB < 1 {
		return fmt.Errorf("upload max MB %d below minimum 1", cfg.UploadMaxMB)
	}
	if cfg.UploadMaxUnpackedMB < 1 {
		return fmt.Errorf("upload max unpacked MB %d below minimum 1", cfg.UploadMaxUnpackedMB)
	}
	if cfg.PodcastMaxMB < 1 {
		return fmt.Errorf("podcast max MB %d below minimum 1", cfg.PodcastMaxMB)
	}
	if cfg.MusicBrainzRate < 0 || math.IsNaN(cfg.MusicBrainzRate) || math.IsInf(cfg.MusicBrainzRate, 0) {
		return fmt.Errorf("musicbrainz rate %v must be a finite number >= 0", cfg.MusicBrainzRate)
	}
	if cfg.Cache.CoverMB < 1 {
		return fmt.Errorf("cover cache size %d MB below minimum 1", cfg.Cache.CoverMB)
	}
	if cfg.Cache.TranscodeMB < 1 {
		return fmt.Errorf("transcode cache size %d MB below minimum 1", cfg.Cache.TranscodeMB)
	}
	if cfg.FederationCacheMB < 1 {
		return fmt.Errorf("federation cache size %d MB below minimum 1", cfg.FederationCacheMB)
	}
	switch strings.ToLower(strings.TrimSpace(cfg.TranscodeReplayGain)) {
	case "", "off", "none":
		cfg.TranscodeReplayGain = ""
	case "track", "album":
		cfg.TranscodeReplayGain = strings.ToLower(strings.TrimSpace(cfg.TranscodeReplayGain))
	default:
		return fmt.Errorf("transcode replayGain %q must be empty, track, or album", cfg.TranscodeReplayGain)
	}
	if strings.TrimSpace(cfg.ProxyAuthHeader) == "" {
		cfg.ProxyAuthHeader = "Remote-User"
	}
	switch strings.ToLower(strings.TrimSpace(cfg.JukeboxBackend)) {
	case "", "noop", "disabled", "mpv":
		cfg.JukeboxBackend = strings.ToLower(strings.TrimSpace(cfg.JukeboxBackend))
	default:
		return fmt.Errorf("jukebox backend %q must be noop, disabled, or mpv", cfg.JukeboxBackend)
	}
	if strings.TrimSpace(cfg.MPVPath) == "" {
		cfg.MPVPath = "mpv"
	}
	if _, err := cfg.ParseTrustedProxies(); err != nil {
		return err
	}
	return nil
}

// Load resolves the configuration per the locked precedence and creates the runtime directories.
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

	if abs, err := filepath.Abs(cfg.DataDir); err == nil {
		cfg.DataDir = abs
	}

	if cfg.TranscodeDir == "" {
		cfg.TranscodeDir = filepath.Join(cfg.DataDir, "transcode")
	}
	if abs, err := filepath.Abs(cfg.TranscodeDir); err == nil {
		cfg.TranscodeDir = abs
	}
	for i, p := range cfg.Libraries {
		if abs, err := filepath.Abs(p); err == nil {
			cfg.Libraries[i] = abs
		}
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
