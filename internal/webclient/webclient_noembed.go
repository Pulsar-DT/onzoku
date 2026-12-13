//go:build !embed_web

package webclient

import "io/fs"

var embeddedFS fs.FS
