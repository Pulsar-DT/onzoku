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
