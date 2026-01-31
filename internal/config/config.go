package config

import (
	"encoding/json"
	"fmt"
	"os"
	"sync"
)

type Config struct {
	mu     sync.RWMutex
	Server ServerConfig `json:"server"`
	Paths  PathConfig   `json:"paths"`
	Cache  CacheConfig  `json:"cache"`
}

type ServerConfig struct {
	Host       string `json:"host"`
	Port       int    `json:"port"`
	FFmpegPath string `json:"ffmpegPath"`
	DBPath     string `json:"dbPath"`
}

type PathConfig struct {
	Data      string `json:"data"`      // Where lyra.db lives
	Log       string `json:"log"`       // Where logs go
	Transcode string `json:"transcode"` // Where temp audio files go
}

type CacheConfig struct {
	// Item Count Limits
	AuthSize     int `json:"authSize"`     // Number of user/tokens to keep in RAM
	MetadataSize int `json:"metadataSize"` // Number of DB query results to keep

	// Memory Limit (in MB)
	ImageSizeMB int `json:"imageSizeMB"` // Max RAM for cover art

	// Disk Limit (in MB)
	TranscodeSizeMB int64 `json:"transcodeSizeMB"` // Max Disk usage for temp files
}

func Load(configPath string) (*Config, error) {

	cfg := &Config{
		Server: ServerConfig{
			Host:       "0.0.0.0",
			Port:       5972,
			FFmpegPath: "ffmpeg",
			DBPath:     "./lyra.db",
		},
		Paths: PathConfig{
			Data:      "./data",
			Log:       "./logs",
			Transcode: "./data/transcode",
		},
		Cache: CacheConfig{
			AuthSize:        1000, // 1k active sessions
			MetadataSize:    5000, // 5k common DB results
			ImageSizeMB:     100,  // 100MB of RAM for images
			TranscodeSizeMB: 5120, // 5GB of Disk for temp audio
		},
	}

	file, err := os.ReadFile(configPath)
	if err != nil {
		if os.IsNotExist(err) {
			var out []byte
			out, err = json.Marshal(cfg)
			if err != nil {
				return nil, err
			}
			err = os.WriteFile(configPath, out, 0755)
			if err != nil {
				return nil, err
			}
			return cfg, nil
		}
		return nil, fmt.Errorf("failed to read config file: %w", err)
	}

	if err = json.Unmarshal(file, cfg); err != nil {
		return nil, fmt.Errorf("invalid config json: %w", err)
	}

	if err = os.MkdirAll(cfg.Paths.Data, 0755); err != nil {
		return nil, fmt.Errorf("failed to create data path: %w", err)
	}
	if err = os.MkdirAll(cfg.Paths.Transcode, 0755); err != nil {
		return nil, fmt.Errorf("failed to create transcode path: %w", err)
	}

	return cfg, nil
}

// GetFFmpegPath is a thread-safe helper
func (c *Config) GetFFmpegPath() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.Server.FFmpegPath
}

// GetTranscodePath is a thread-safe helper
func (c *Config) GetTranscodePath() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.Paths.Transcode
}
