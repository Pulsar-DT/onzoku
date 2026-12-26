package config

import (
	"net/netip"
	"testing"
)

func TestTrustedProxiesEnvAndValidation(t *testing.T) {
	t.Setenv("ONZOKU_DB", DBSQLite)
	t.Setenv("ONZOKU_TRUSTED_PROXIES", "127.0.0.1, 10.0.0.0/8, fd00::/8")

	cfg, err := Load(LoadOptions{DataDir: t.TempDir()})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(cfg.TrustedProxies) != 3 {
		t.Fatalf("TrustedProxies len = %d, want 3: %v", len(cfg.TrustedProxies), cfg.TrustedProxies)
	}
	prefixes, err := cfg.ParseTrustedProxies()
	if err != nil {
		t.Fatalf("ParseTrustedProxies: %v", err)
	}
	if len(prefixes) != 3 {
		t.Fatalf("prefixes len = %d, want 3", len(prefixes))
	}
	if !prefixes[0].Contains(netip.MustParseAddr("127.0.0.1")) {
		t.Fatal("expected 127.0.0.1 prefix match")
	}
	if !prefixes[1].Contains(netip.MustParseAddr("10.20.30.40")) {
		t.Fatal("expected 10.0.0.0/8 prefix match")
	}
	if !prefixes[2].Contains(netip.MustParseAddr("fd00::1")) {
		t.Fatal("expected fd00::/8 prefix match")
	}

	t.Setenv("ONZOKU_TRUSTED_PROXIES", "not-a-valid-cidr")
	if _, err := Load(LoadOptions{DataDir: t.TempDir()}); err == nil {
		t.Fatal("expected validation error for invalid ONZOKU_TRUSTED_PROXIES")
	}
}

func TestParseTrustedProxiesIPv4MappedPrefixValidationAndMasking(t *testing.T) {
	t.Run("rejects IPv4-mapped IPv6 prefix shorter than 96 bits", func(t *testing.T) {
		for _, cidr := range []string{"::ffff:10.0.0.1/64", "::ffff:127.0.0.1/95", "::ffff:0.0.0.0/0"} {
			cfg := &Config{TrustedProxies: []string{cidr}}
			if _, err := cfg.ParseTrustedProxies(); err == nil {
				t.Errorf("ParseTrustedProxies(%q) = nil error, want rejection for prefix < 96", cidr)
			}
		}
	})

	t.Run("masks unmapped IPv4-mapped and regular prefixes", func(t *testing.T) {
		cfg := &Config{
			TrustedProxies: []string{
				"::ffff:10.1.2.3/104",
				"::ffff:192.168.1.42/120",
				"10.1.2.3/8",
				"fd12:3456::1/32",
			},
		}
		prefixes, err := cfg.ParseTrustedProxies()
		if err != nil {
			t.Fatalf("ParseTrustedProxies: %v", err)
		}
		want := []string{
			"10.0.0.0/8",
			"192.168.1.0/24",
			"10.0.0.0/8",
			"fd12:3456::/32",
		}
		if len(prefixes) != len(want) {
			t.Fatalf("prefixes len = %d, want %d", len(prefixes), len(want))
		}
		for i, w := range want {
			if got := prefixes[i].String(); got != w {
				t.Errorf("prefixes[%d] = %q, want %q", i, got, w)
			}
		}
	})
}
