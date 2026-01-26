package cache

import (
	"os"

	"github.com/ctag07/Lyra/internal/config"
	"github.com/maypok86/otter"
)

type Manager struct {
	// API keys and User objects.
	// Key: "token_hash" or "username" -> Value: *types.User
	Auth otter.Cache[string, any]

	// Database query results (e.g. "GetAlbum").
	// Key: "album:123" -> Value: *types.AlbumID3
	Metadata otter.Cache[string, any]

	// Binary image data (Cover Art).
	// Key: "art:album_id:size" -> Value: []byte
	Images otter.Cache[string, []byte]

	// Paths to temporary files on disk.
	// Key: "stream:file_id:bitrate" -> Value: "/path/to/temp/file.mp3"
	Transcodes otter.Cache[string, string]
}

func New(cfg *config.Config) (*Manager, error) {
	// Auth Cache (Fixed Item Count)
	authCache, err := otter.MustBuilder[string, any](cfg.Cache.AuthSize).
		CollectStats().
		Build()
	if err != nil {
		return nil, err
	}

	// Metadata Cache (Fixed Item Count)
	metaCache, err := otter.MustBuilder[string, any](cfg.Cache.MetadataSize).
		CollectStats().
		Build()
	if err != nil {
		return nil, err
	}

	// Image Cache (RAM-Based Count)
	// We convert MB to Bytes for the capacity.
	imageCapacityBytes := cfg.Cache.ImageSizeMB * 1024 * 1024
	imgCache, err := otter.MustBuilder[string, []byte](imageCapacityBytes).
		Cost(func(key string, value []byte) uint32 {
			return uint32(len(value))
		}).
		CollectStats().
		Build()
	if err != nil {
		return nil, err
	}

	// Transcode Cache (Filesize-Based Count)
	transcodeCapacityBytes := int(cfg.Cache.TranscodeSizeMB * 1024 * 1024)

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
