// Package webclient serves the Kikite Web SPA frontend and runtime settings.js.
package webclient

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"os"
	"path"
	"strconv"
	"strings"
	"sync"
)

var embeddedETagCache sync.Map // map[string]string (actualPath -> quoted ETag)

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

		assetFS, isEmbedded := resolveAssetFS(webDir)
		if assetFS == nil {
			serveFallbackStatus(w, r, serverName)
			return
		}

		rel := strings.TrimPrefix(cleanPath, "/")
		if rel == "" {
			rel = "index.html"
		}
		if serveFromFS(w, r, assetFS, rel, isEmbedded) {
			return
		}
		// SPA fallback for deep client routes (no file extension).
		if path.Ext(rel) == "" && serveFromFS(w, r, assetFS, "index.html", isEmbedded) {
			return
		}
		http.NotFound(w, r)
	})
}

func resolveAssetFS(webDir string) (fs.FS, bool) {
	if dir := strings.TrimSpace(webDir); dir != "" {
		candidate := os.DirFS(dir)
		if f, err := candidate.Open("index.html"); err == nil {
			_ = f.Close()
			return candidate, false
		}
	}
	if embeddedFS != nil {
		if f, err := embeddedFS.Open("index.html"); err == nil {
			_ = f.Close()
			return embeddedFS, true
		}
	}
	return nil, false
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
	assetFS, _ := resolveAssetFS(webDir)
	return assetFS != nil
}

// ServeShareSPA writes the Kikite Web index.html for public /share/<id> URLs
// when a Web UI bundle is available (via webDir or embedded assets).
func ServeShareSPA(w http.ResponseWriter, r *http.Request, webDir string) bool {
	assetFS, isEmbedded := resolveAssetFS(webDir)
	if assetFS == nil {
		return false
	}
	return serveFromFS(w, r, assetFS, "index.html", isEmbedded)
}

type encodedCandidate struct {
	encoding string
	ext      string
	etagTag  string
}

var (
	brotliCandidate = encodedCandidate{encoding: "br", ext: ".br", etagTag: "-br"}
	gzipCandidate   = encodedCandidate{encoding: "gzip", ext: ".gz", etagTag: "-gz"}
)

func preferredEncodings(acceptEncoding string) []encodedCandidate {
	if strings.TrimSpace(acceptEncoding) == "" {
		return nil
	}
	brQ := -1.0
	gzipQ := -1.0
	for _, part := range strings.Split(acceptEncoding, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		segs := strings.Split(part, ";")
		enc := strings.ToLower(strings.TrimSpace(segs[0]))
		if enc != "br" && enc != "gzip" {
			continue
		}
		q := 1.0
		for _, param := range segs[1:] {
			param = strings.TrimSpace(param)
			if len(param) >= 2 && (param[0] == 'q' || param[0] == 'Q') && param[1] == '=' {
				parsed, err := strconv.ParseFloat(strings.TrimSpace(param[2:]), 64)
				if err != nil || parsed < 0 || parsed > 1 {
					q = 0
				} else {
					q = parsed
				}
				break
			}
		}
		if enc == "br" {
			brQ = q
		} else {
			gzipQ = q
		}
	}
	switch {
	case brQ > 0 && gzipQ > 0:
		if gzipQ > brQ {
			return []encodedCandidate{gzipCandidate, brotliCandidate}
		}
		return []encodedCandidate{brotliCandidate, gzipCandidate}
	case brQ > 0:
		return []encodedCandidate{brotliCandidate}
	case gzipQ > 0:
		return []encodedCandidate{gzipCandidate}
	default:
		return nil
	}
}

func openAssetWithNegotiation(fsys fs.FS, rel, acceptEncoding string) (fs.File, fs.FileInfo, string, string, string) {
	lowerRel := strings.ToLower(rel)
	if !strings.HasSuffix(lowerRel, ".br") && !strings.HasSuffix(lowerRel, ".gz") {
		for _, cand := range preferredEncodings(acceptEncoding) {
			sidecar := rel + cand.ext
			if f, err := fsys.Open(sidecar); err == nil {
				if info, statErr := f.Stat(); statErr == nil && !info.IsDir() {
					return f, info, sidecar, cand.encoding, cand.etagTag
				}
				_ = f.Close()
			}
		}
	}
	f, err := fsys.Open(rel)
	if err != nil {
		return nil, nil, "", "", ""
	}
	info, err := f.Stat()
	if err != nil || info.IsDir() {
		_ = f.Close()
		return nil, nil, "", "", ""
	}
	return f, info, rel, "", ""
}

func serveFromFS(w http.ResponseWriter, r *http.Request, fsys fs.FS, rel string, isEmbedded bool) bool {
	f, info, actualPath, encoding, etagTag := openAssetWithNegotiation(fsys, rel, r.Header.Get("Accept-Encoding"))
	if f == nil {
		return false
	}
	defer func() { _ = f.Close() }()

	var rs io.ReadSeeker
	size := info.Size()
	if seeker, ok := f.(io.ReadSeeker); ok {
		rs = seeker
	} else {
		data, err := io.ReadAll(f)
		if err != nil {
			return false
		}
		size = int64(len(data))
		rs = bytes.NewReader(data)
	}

	etag := ""
	if isEmbedded {
		if cached, ok := embeddedETagCache.Load(actualPath); ok {
			etag = cached.(string)
		}
	}
	if etag == "" {
		computed, err := computeETag(rs, etagTag)
		if err == nil {
			etag = computed
			if isEmbedded {
				embeddedETagCache.Store(actualPath, etag)
			}
		}
	}

	w.Header().Set("Content-Type", contentTypeFor(rel))
	w.Header().Set("Cache-Control", cacheControlFor(rel))
	w.Header().Set("Vary", "Accept-Encoding")
	if encoding != "" {
		w.Header().Set("Content-Encoding", encoding)
		// http.ServeContent skips Content-Length when Content-Encoding is set;
		// for pre-compressed sidecars, size is already the exact encoded length.
		if r.Header.Get("Range") == "" && size >= 0 {
			w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
		}
	}
	if etag != "" {
		w.Header().Set("ETag", etag)
	}

	http.ServeContent(w, r, rel, info.ModTime(), rs)
	return true
}

func computeETag(rs io.ReadSeeker, etagTag string) (string, error) {
	h := sha256.New()
	if _, err := io.Copy(h, rs); err != nil {
		return "", err
	}
	if _, err := rs.Seek(0, io.SeekStart); err != nil {
		return "", err
	}
	sum := hex.EncodeToString(h.Sum(nil)[:16])
	return fmt.Sprintf(`"%s%s"`, sum, etagTag), nil
}

func cacheControlFor(rel string) string {
	if isEntrypointFile(rel) {
		return "no-cache"
	}
	if isContentHashedAsset(rel) {
		return "public, max-age=31536000, immutable"
	}
	return "public, max-age=86400"
}

func isEntrypointFile(rel string) bool {
	base := strings.ToLower(path.Base(rel))
	if strings.HasSuffix(base, ".html") {
		return true
	}
	switch base {
	case "flutter_bootstrap.js", "flutter_service_worker.js", "version.json", "manifest.json":
		return true
	default:
		return false
	}
}

func isContentHashedAsset(rel string) bool {
	base := path.Base(rel)
	ext := path.Ext(base)
	stem := strings.TrimSuffix(base, ext)
	parts := strings.FieldsFunc(stem, func(r rune) bool {
		return r == '.' || r == '-' || r == '_'
	})
	if len(parts) < 2 {
		return false
	}
	for _, seg := range parts[1:] {
		if len(seg) >= 8 && len(seg) <= 64 && isHexString(seg) {
			return true
		}
	}
	return false
}

func isHexString(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		isHex := (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
		if !isHex {
			return false
		}
	}
	return len(s) > 0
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
