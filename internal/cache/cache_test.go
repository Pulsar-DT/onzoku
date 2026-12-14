package cache

import (
	"fmt"
	"sync"
	"testing"

	"github.com/pulsar-dt/onzoku/internal/config"
)

func TestCacheNew(t *testing.T) {
	t.Run("valid capacities", func(t *testing.T) {
		cfg := &config.Config{}
		cfg.Cache.AuthSize = 128
		cfg.Cache.MetadataSize = 256
		cfg.Cache.CoverMB = 2

		m, err := New(cfg)
		if err != nil {
			t.Fatalf("New() error = %v", err)
		}
		if m == nil {
			t.Fatal("New() returned nil manager")
		}
		m.Auth.Set("u1", "ok")
		if v, ok := m.Auth.Get("u1"); !ok || v != "ok" {
			t.Fatalf("Auth.Get(u1) = (%v, %v), want (ok, true)", v, ok)
		}
		m.Metadata.Set("m1", 42)
		if v, ok := m.Metadata.Get("m1"); !ok || v != 42 {
			t.Fatalf("Metadata.Get(m1) = (%v, %v), want (42, true)", v, ok)
		}
		m.Images.Set("img1", []byte("abc"))
		if v, ok := m.Images.Get("img1"); !ok || string(v) != "abc" {
			t.Fatalf("Images.Get(img1) = (%q, %v), want (abc, true)", v, ok)
		}
	})

	t.Run("zero and negative capacities guarded", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			cfg  *config.Config
		}{
			{name: "nil config", cfg: nil},
			{name: "zero sizes", cfg: &config.Config{}},
			{name: "negative sizes", cfg: func() *config.Config {
				c := &config.Config{}
				c.Cache.AuthSize = -10
				c.Cache.MetadataSize = -5
				c.Cache.CoverMB = -1
				return c
			}()},
		} {
			t.Run(tc.name, func(t *testing.T) {
				m, err := New(tc.cfg)
				if err != nil {
					t.Fatalf("New(%s) error = %v", tc.name, err)
				}
				if m == nil {
					t.Fatalf("New(%s) returned nil", tc.name)
				}
			})
		}
	})
}

func TestCacheClearAuth(t *testing.T) {
	cfg := &config.Config{}
	cfg.Cache.AuthSize = 64
	cfg.Cache.MetadataSize = 64
	cfg.Cache.CoverMB = 1

	m, err := New(cfg)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	m.Auth.Set("alice", "token-a")
	m.Auth.Set("bob", "token-b")
	m.Metadata.Set("track-1", "meta")

	m.ClearAuth()

	if _, ok := m.Auth.Get("alice"); ok {
		t.Fatal("expected alice to be evicted after ClearAuth")
	}
	if _, ok := m.Auth.Get("bob"); ok {
		t.Fatal("expected bob to be evicted after ClearAuth")
	}
	if v, ok := m.Metadata.Get("track-1"); !ok || v != "meta" {
		t.Fatalf("Metadata should remain intact after ClearAuth, got (%v, %v)", v, ok)
	}
}

func TestCacheConcurrentAccess(t *testing.T) {
	cfg := &config.Config{}
	cfg.Cache.AuthSize = 512
	cfg.Cache.MetadataSize = 512
	cfg.Cache.CoverMB = 2

	m, err := New(cfg)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	var wg sync.WaitGroup
	const workers = 16
	const iters = 200

	for g := 0; g < workers; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < iters; i++ {
				key := fmt.Sprintf("k-%d-%d", id, i%32)
				m.Auth.Set(key, i)
				_, _ = m.Auth.Get(key)
				m.Metadata.Set(key, i)
				_, _ = m.Metadata.Get(key)
				m.Images.Set(key, []byte("payload"))
				_, _ = m.Images.Get(key)
				if i%50 == 0 {
					m.ClearAuth()
				}
			}
		}(g)
	}
	wg.Wait()
}
