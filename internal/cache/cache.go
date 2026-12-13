package cache

import (
	"os"

	"github.com/maypok86/otter"
	"github.com/rapidfuge/onzoku/internal/config"
)

type Manager struct {
	Auth otter.Cache[string, any]

	Metadata otter.Cache[string, any]

	Images otter.Cache[string, []byte]

	Transcodes otter.Cache[string, string]
}

func New(cfg *config.Config) (*Manager, error) {
	authCache, err := otter.MustBuilder[string, any](cfg.Cache.AuthSize).
		CollectStats().
		Build()
	if err != nil {
		return nil, err
	}

	metaCache, err := otter.MustBuilder[string, any](cfg.Cache.MetadataSize).
		CollectStats().
		Build()
	if err != nil {
		return nil, err
	}

	imageCapacityBytes := cfg.Cache.CoverMB * 1024 * 1024
	imgCache, err := otter.MustBuilder[string, []byte](imageCapacityBytes).
		Cost(func(key string, value []byte) uint32 {
			return uint32(len(value))
		}).
		CollectStats().
		Build()
	if err != nil {
		return nil, err
	}

	transcodeCapacityBytes := int(cfg.Cache.TranscodeMB * 1024 * 1024)

	transcodeCache, err := otter.MustBuilder[string, string](transcodeCapacityBytes).
		Cost(func(key string, filePath string) uint32 {
			var info os.FileInfo
			info, err = os.Stat(filePath)
			if err != nil {
				return 0
			}
			return uint32(info.Size())
		}).
		DeletionListener(func(key string, filePath string, cause otter.DeletionCause) {
			_ = os.Remove(filePath)
		}).
		CollectStats().
		Build()
	if err != nil {
		return nil, err
	}

	return &Manager{
		Auth:       authCache,
		Metadata:   metaCache,
		Images:     imgCache,
		Transcodes: transcodeCache,
	}, nil
}
