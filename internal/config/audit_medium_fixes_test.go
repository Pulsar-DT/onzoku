package config

import (
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestValidateNormalizesDBEngine(t *testing.T) {
	cfg := defaults()
	cfg.DBEngine = "  SQLite  "
	if err := validate(cfg); err != nil {
		t.Fatalf("validate SQLite: %v", err)
	}
	if cfg.DBEngine != DBSQLite {
		t.Errorf("DBEngine = %q, want %q", cfg.DBEngine, DBSQLite)
	}

	cfgPG := defaults()
	cfgPG.DBEngine = "  PostGres "
	cfgPG.DBDSN = "postgres://user:pass@localhost:5432/onzoku"
	if err := validate(cfgPG); err != nil {
		t.Fatalf("validate Postgres: %v", err)
	}
	if cfgPG.DBEngine != DBPostgres {
		t.Errorf("DBEngine = %q, want %q", cfgPG.DBEngine, DBPostgres)
	}
}

func TestMusicBrainzRateEnvValidation(t *testing.T) {
	badValues := []string{"-1", "-0.5", "NaN", "nan", "Inf", "+Inf", "-Inf", "abc"}
	for _, val := range badValues {
		t.Run("reject_"+val, func(t *testing.T) {
			useTempDir(t)
			t.Setenv("ONZOKU_MUSICBRAINZ_RATE", val)
			_, err := Load(LoadOptions{})
			if err == nil {
				t.Fatalf("expected error for ONZOKU_MUSICBRAINZ_RATE=%q, got nil", val)
			}
			if strings.Contains(err.Error(), "%!w(<nil>)") {
				t.Errorf("error contains %%!w(<nil>): %v", err)
			}
		})
	}

	for _, tc := range []struct {
		raw  string
		want float64
	}{
		{"0", 0},
		{"1.5", 1.5},
	} {
		t.Run("accept_"+tc.raw, func(t *testing.T) {
			useTempDir(t)
			t.Setenv("ONZOKU_MUSICBRAINZ_RATE", tc.raw)
			cfg, err := Load(LoadOptions{})
			if err != nil {
				t.Fatalf("Load(%q): %v", tc.raw, err)
			}
			if cfg.MusicBrainzRate != tc.want {
				t.Errorf("MusicBrainzRate = %v, want %v", cfg.MusicBrainzRate, tc.want)
			}
		})
	}
}

func TestValidateNumericBounds(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*Config)
	}{
		{"TranscodeWork=0", func(c *Config) { c.TranscodeWork = 0 }},
		{"TranscodeWork=-1", func(c *Config) { c.TranscodeWork = -1 }},
		{"UploadMaxMB=0", func(c *Config) { c.UploadMaxMB = 0 }},
		{"UploadMaxUnpackedMB=0", func(c *Config) { c.UploadMaxUnpackedMB = 0 }},
		{"PodcastMaxMB=0", func(c *Config) { c.PodcastMaxMB = 0 }},
		{"MusicBrainzRate=-0.1", func(c *Config) { c.MusicBrainzRate = -0.1 }},
		{"MusicBrainzRate=NaN", func(c *Config) { c.MusicBrainzRate = math.NaN() }},
		{"MusicBrainzRate=+Inf", func(c *Config) { c.MusicBrainzRate = math.Inf(1) }},
		{"MusicBrainzRate=-Inf", func(c *Config) { c.MusicBrainzRate = math.Inf(-1) }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := defaults()
			tc.mutate(cfg)
			if err := validate(cfg); err == nil {
				t.Fatalf("validate(%s) expected error, got nil", tc.name)
			}
		})
	}

	// Verify file-loaded out-of-bounds values are also rejected by Load().
	useTempDir(t)
	cfgPath := filepath.Join(t.TempDir(), "bad-bounds.json")
	if err := os.WriteFile(cfgPath, []byte(`{"transcode":{"workers":0}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(LoadOptions{ConfigPath: cfgPath}); err == nil {
		t.Fatal("expected Load error for transcode.workers=0 in config file")
	}
}

func TestFileConfigInvalidDurationsReturnError(t *testing.T) {
	cases := []struct {
		name string
		json string
	}{
		{"invalid watchDebounce", `{"scan":{"watchDebounce":"not-a-duration"}}`},
		{"invalid podcast refreshInterval", `{"podcast":{"refreshInterval":"bogus"}}`},
		{"negative podcast refreshInterval", `{"podcast":{"refreshInterval":"-5m"}}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			useTempDir(t)
			cfgPath := filepath.Join(t.TempDir(), "config.json")
			if err := os.WriteFile(cfgPath, []byte(tc.json), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := Load(LoadOptions{ConfigPath: cfgPath}); err == nil {
				t.Fatalf("expected error for %s, got nil", tc.name)
			}
		})
	}

	t.Run("valid durations", func(t *testing.T) {
		useTempDir(t)
		cfgPath := filepath.Join(t.TempDir(), "valid.json")
		if err := os.WriteFile(cfgPath, []byte(`{"scan":{"watchDebounce":"2s"},"podcast":{"refreshInterval":"0"}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg, err := Load(LoadOptions{ConfigPath: cfgPath})
		if err != nil {
			t.Fatalf("Load valid durations: %v", err)
		}
		if cfg.WatchDebounce != 2*time.Second {
			t.Errorf("WatchDebounce = %v, want 2s", cfg.WatchDebounce)
		}
		if cfg.PodcastRefreshInterval != 0 {
			t.Errorf("PodcastRefreshInterval = %v, want 0", cfg.PodcastRefreshInterval)
		}
	})
}
