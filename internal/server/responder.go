package server

import (
	"encoding/json"
	"encoding/xml"
	"fmt"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/pulsar-dt/onzoku/internal/subsonic"
	"github.com/pulsar-dt/onzoku/internal/types"
)

var validJSONPCallback = regexp.MustCompile(`^[A-Za-z_$][0-9A-Za-z_$.]*$`)

func init() {
	for ext, typ := range map[string]string{
		".flac": "audio/flac",
		".m4a":  "audio/mp4",
		".m4b":  "audio/mp4",
		".mp3":  "audio/mpeg",
		".ogg":  "audio/ogg",
		".opus": "audio/ogg",
		".aac":  "audio/aac",
		".wav":  "audio/wav",
		".aiff": "audio/aiff",
		".wv":   "audio/wavpack",
		".dsf":  "audio/dsf",
		".webm": "audio/webm",
	} {
		_ = mime.AddExtensionType(ext, typ)
	}
}

func (s *Server) respond(w http.ResponseWriter, r *http.Request, data *types.SubsonicResponse) {
	params := subsonic.ParamsFromContext(r.Context())
	format := "xml"
	if params != nil {
		format = params.Format
	} else {
		_ = r.ParseForm()
		if f := r.FormValue("f"); f == "json" || f == "jsonp" {
			format = f
		}
	}

	resp := types.Response{SubsonicResponse: *data}
	s.applyCORSOrigin(w, r)

	switch format {
	case "json":
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(&resp)

	case "jsonp":
		callback := r.FormValue("callback")
		if callback == "" {
			callback = "callback"
		}
		if !validJSONPCallback.MatchString(callback) {
			errResp := types.Response{
				SubsonicResponse: *subsonic.NewResponse(&types.Error{
					Code:    subsonic.ErrGeneric,
					Message: "Invalid callback parameter",
					HelpURL: subsonic.HelpURL,
				}),
			}
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(&errResp)
			return
		}
		w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
		jsonBytes, _ := json.Marshal(resp)
		_, _ = fmt.Fprintf(w, "%s(%s);", callback, jsonBytes)

	default:
		w.Header().Set("Content-Type", "text/xml; charset=utf-8")
		_, _ = w.Write([]byte(xml.Header))
		_ = xml.NewEncoder(w).Encode(data)
	}
}

func (s *Server) respondError(w http.ResponseWriter, r *http.Request, error *types.Error) {
	s.respond(w, r, subsonic.NewResponse(error))
}

func (s *Server) respondOK(w http.ResponseWriter, r *http.Request) {
	s.respond(w, r, subsonic.NewResponse(nil))
}

func isRFC5987AttrChar(b byte) bool {
	if (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9') {
		return true
	}
	switch b {
	case '!', '#', '$', '&', '+', '-', '.', '^', '_', '`', '|', '~':
		return true
	}
	return false
}

func encodeRFC5987(s string) string {
	const hexChars = "0123456789ABCDEF"
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if isRFC5987AttrChar(c) {
			b.WriteByte(c)
		} else {
			b.WriteByte('%')
			b.WriteByte(hexChars[c>>4])
			b.WriteByte(hexChars[c&0x0f])
		}
	}
	return b.String()
}

// formatAttachmentDisposition builds an RFC 6266 / RFC 5987 Content-Disposition header
// with a safe ASCII fallback filename and UTF-8 filename* when needed.
func formatAttachmentDisposition(filename string) string {
	clean := strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, filepath.Base(filename))
	if clean == "" || clean == "." || clean == ".." {
		clean = "download"
	}

	var ascii strings.Builder
	ascii.Grow(len(clean))
	needsExt := false
	for _, r := range clean {
		if r >= 0x20 && r <= 0x7e && r != '"' && r != '\\' && r != ';' {
			ascii.WriteRune(r)
		} else {
			needsExt = true
			if r == '"' || r == '\\' || r == ';' {
				ascii.WriteByte('_')
			} else {
				ascii.WriteByte('_')
			}
		}
	}
	fallback := ascii.String()
	if strings.Trim(fallback, "_") == "" {
		fallback = "download"
		if ext := filepath.Ext(clean); ext != "" && len(ext) <= 16 {
			validExt := true
			for _, r := range ext {
				if r < 0x20 || r > 0x7e || r == '"' || r == '\\' || r == ';' {
					validExt = false
					break
				}
			}
			if validExt {
				fallback += ext
			}
		}
	}
	if !needsExt {
		return fmt.Sprintf(`attachment; filename="%s"`, fallback)
	}
	return fmt.Sprintf(`attachment; filename="%s"; filename*=UTF-8''%s`, fallback, encodeRFC5987(clean))
}

func (s *Server) serveFile(w http.ResponseWriter, r *http.Request, path string, filename string) {
	f, err := os.Open(path)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer func() { _ = f.Close() }()

	fi, err := f.Stat()
	if err != nil || fi.IsDir() {
		http.NotFound(w, r)
		return
	}

	if filename != "" {
		w.Header().Set("Content-Disposition", formatAttachmentDisposition(filename))
	}
	http.ServeContent(w, r, filepath.Base(path), fi.ModTime(), f)
}
