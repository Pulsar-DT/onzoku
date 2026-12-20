package config

import (
	"reflect"
	"testing"
	"time"
)

func TestWave1EnvVarsCORSAndPodcastRefresh(t *testing.T) {
	t.Setenv("ONZOKU_CORS_ALLOWED_ORIGINS", "https://app.example.com, https://player.example.com")
	t.Setenv("ONZOKU_PODCAST_REFRESH_INTERVAL", "30m")

	cfg := defaults()
	if err := applyEnv(cfg); err != nil {
		t.Fatalf("applyEnv: %v", err)
	}
	wantOrigins := []string{"https://app.example.com", "https://player.example.com"}
	if !reflect.DeepEqual(cfg.CORSAllowedOrigins, wantOrigins) {
		t.Fatalf("CORSAllowedOrigins = %v, want %v", cfg.CORSAllowedOrigins, wantOrigins)
	}
	if cfg.PodcastRefreshInterval != 30*time.Minute {
		t.Fatalf("PodcastRefreshInterval = %v, want 30m", cfg.PodcastRefreshInterval)
	}

	// Zero disables periodic podcast refresh.
	t.Setenv("ONZOKU_PODCAST_REFRESH_INTERVAL", "0")
	if err := applyEnv(cfg); err != nil {
		t.Fatalf("applyEnv 0: %v", err)
	}
	if cfg.PodcastRefreshInterval != 0 {
		t.Fatalf("PodcastRefreshInterval = %v, want 0", cfg.PodcastRefreshInterval)
	}
}
