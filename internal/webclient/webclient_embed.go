//go:build embed_web

package webclient

import (
	"embed"
	"io/fs"
)

//go:embed all:dist
var rawDistFS embed.FS

var embeddedFS fs.FS = func() fs.FS {
	sub, err := fs.Sub(rawDistFS, "dist")
	if err != nil {
		return nil
	}
	return sub
}()
