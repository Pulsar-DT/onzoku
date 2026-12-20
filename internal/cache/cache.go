package cache

import (
	"sync"
	"time"

	"github.com/maypok86/otter"
	"github.com/pulsar-dt/onzoku/internal/config"
)

const defaultMetadataTTL = 5 * time.Minute

type Manager struct {
	Auth otter.Cache[string, any]

	Metadata otter.Cache[string, any]

	Images otter.Cache[string, []byte]

	clearAuthMu sync.Mutex
	closeOnce   sync.Once
}

func New(cfg *config.Config) (*Manager, error) {
	if cfg == nil {
		cfg = &config.Config{}
	}

	authSize := cfg.Cache.AuthSize
	if authSize <= 0 {
		authSize = 1
	}
	authCache, err := otter.MustBuilder[string, any](authSize).
		CollectStats().
		Build()
	if err != nil {
		return nil, err
	}

	metaSize := cfg.Cache.MetadataSize
	if metaSize <= 0 {
		metaSize = 1
	}
	metaCache, err := otter.MustBuilder[string, any](metaSize).
		WithTTL(defaultMetadataTTL).
		CollectStats().
		Build()
	if err != nil {
		return nil, err
	}

	imageCapacityBytes := cfg.Cache.CoverMB * 1024 * 1024
	if imageCapacityBytes <= 0 {
		imageCapacityBytes = 1024 * 1024
	}
	imgCache, err := otter.MustBuilder[string, []byte](imageCapacityBytes).
		Cost(func(key string, value []byte) uint32 {
			return uint32(len(value))
		}).
		CollectStats().
		Build()
	if err != nil {
		return nil, err
	}

	return &Manager{
		Auth:     authCache,
		Metadata: metaCache,
		Images:   imgCache,
	}, nil
}

// ClearAuth removes all entries from the auth cache.
func (m *Manager) ClearAuth() {
	m.clearAuthMu.Lock()
	defer m.clearAuthMu.Unlock()
	m.Auth.Clear()
}

// ClearMetadata removes all entries from the metadata cache.
func (m *Manager) ClearMetadata() {
	m.Metadata.Clear()
}

// Close clears and stops all underlying otter cache instances.
// It is safe to call multiple times after all cache callers have stopped.
func (m *Manager) Close() {
	if m == nil {
		return
	}
	m.closeOnce.Do(func() {
		m.Auth.Close()
		m.Metadata.Close()
		m.Images.Close()
	})
}
