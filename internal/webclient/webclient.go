// Package webclient serves the Kikite Web SPA frontend and runtime settings.js.
package webclient

import (
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"os"
	"path"
	"strings"
)

// Handler serves Kikite Web assets from webDir (when present on disk) or the
// embedded build (-tags embed_web), injecting dynamic /settings.js config.
func Handler(webDir, serverName string) http.Handler {
	if strings.TrimSpace(serverName) == "" {
		serverName = "Onzoku"
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}

		cleanPath := path.Clean("/" + r.URL.Path)
		if cleanPath == "/settings.js" {
			serveSettingsJS(w, r, serverName)
			return
		}
		if cleanPath == "/rest" || strings.HasPrefix(cleanPath, "/rest/") ||
			cleanPath == "/share" || strings.HasPrefix(cleanPath, "/share/") {
			http.NotFound(w, r)
			return
		}

		assetFS := resolveAssetFS(webDir)
		if assetFS == nil {
			serveFallbackStatus(w, r, serverName)
			return
		}

		rel := strings.TrimPrefix(cleanPath, "/")
		if rel == "" {
			rel = "index.html"
		}
		if serveFromFS(w, r, assetFS, rel) {
			return
		}
		// SPA fallback for deep client routes (no file extension).
		if path.Ext(rel) == "" && serveFromFS(w, r, assetFS, "index.html") {
			return
		}
		http.NotFound(w, r)
	})
}

func resolveAssetFS(webDir string) fs.FS {
	if dir := strings.TrimSpace(webDir); dir != "" {
		candidate := os.DirFS(dir)
		if f, err := candidate.Open("index.html"); err == nil {
			_ = f.Close()
			return candidate
		}
	}
	if embeddedFS != nil {
		if f, err := embeddedFS.Open("index.html"); err == nil {
			_ = f.Close()
			return embeddedFS
		}
	}
	return nil
}

func serveSettingsJS(w http.ResponseWriter, r *http.Request, serverName string) {
	nameJSON, _ := json.Marshal(serverName)
	body := fmt.Sprintf(
		"window.__KIKITE_SETTINGS__ = { serverLock: true, serverUrl: \"\", serverName: %s };\n",
		nameJSON,
	)
	w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if r.Method == http.MethodHead {
		return
	}
	_, _ = io.WriteString(w, body)
}

// HasWebUI reports whether a Kikite Web UI bundle is available
// (via webDir or embedded assets).
func HasWebUI(webDir string) bool {
	return resolveAssetFS(webDir) != nil
}

// ServeShareSPA writes the Kikite Web index.html for public /share/<id> URLs
// when a Web UI bundle is available (via webDir or embedded assets).
func ServeShareSPA(w http.ResponseWriter, r *http.Request, webDir string) bool {
	assetFS := resolveAssetFS(webDir)
	if assetFS == nil {
		return false
	}
	return serveFromFS(w, r, assetFS, "index.html")
}

func serveFromFS(w http.ResponseWriter, r *http.Request, fsys fs.FS, rel string) bool {
	f, err := fsys.Open(rel)
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()

	info, err := f.Stat()
	if err != nil || info.IsDir() {
		return false
	}

	w.Header().Set("Content-Type", contentTypeFor(rel))
	if isNoCacheFile(rel) {
		w.Header().Set("Cache-Control", "no-store, must-revalidate")
	} else {
		w.Header().Set("Cache-Control", "public, max-age=86400")
	}
	if r.Method == http.MethodHead {
		return true
	}
	_, _ = io.Copy(w, f)
	return true
}

func isNoCacheFile(rel string) bool {
	switch strings.ToLower(path.Ext(rel)) {
	case ".html", ".js", ".mjs", ".json":
		return true
	default:
		return false
	}
}

func contentTypeFor(rel string) string {
	switch strings.ToLower(path.Ext(rel)) {
	case ".html":
		return "text/html; charset=utf-8"
	case ".js", ".mjs":
		return "text/javascript; charset=utf-8"
	case ".css":
		return "text/css; charset=utf-8"
	case ".wasm":
		return "application/wasm"
	case ".json":
		return "application/json; charset=utf-8"
	case ".svg":
		return "image/svg+xml"
	case ".png":
		return "image/png"
	case ".ico":
		return "image/x-icon"
	case ".ttf":
		return "font/ttf"
	case ".otf":
		return "font/otf"
	case ".woff2":
		return "font/woff2"
	default:
		if mt := mime.TypeByExtension(path.Ext(rel)); mt != "" {
			return mt
		}
		return "application/octet-stream"
	}
}

func serveFallbackStatus(w http.ResponseWriter, r *http.Request, serverName string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if r.Method == http.MethodHead {
		return
	}
	_, _ = fmt.Fprintf(w, `<!doctype html>
<html><head><meta charset="utf-8"><title>%s</title></head>
<body style="background:#0f0f11;color:#eceef2;font-family:system-ui,sans-serif;padding:40px;max-width:600px;margin:auto">
<h2>%s OpenSubsonic Server</h2>
<p>Backend API (<code>/rest/*</code>) is running.</p>
<p>Web frontend assets are not bundled in this build. Build with <code>make build-full</code> or set <code>ONZOKU_WEB_DIR</code>.</p>
</body></html>`, serverName, serverName)
}
