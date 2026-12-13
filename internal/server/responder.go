package server

import (
	"encoding/json"
	"encoding/xml"
	"fmt"
	"mime"
	"net/http"
	"regexp"

	"github.com/rapidfuge/onzoku/internal/subsonic"
	"github.com/rapidfuge/onzoku/internal/types"
)

var validJSONPCallback = regexp.MustCompile(`^[A-Za-z_$][0-9A-Za-z_$.]*$`)

func init() {
	for ext, typ := range map[string]string{
		".flac": "audio/flac",
		".m4a":  "audio/mp4",
		".mp3":  "audio/mpeg",
		".ogg":  "audio/ogg",
		".opus": "audio/ogg",
		".aac":  "audio/aac",
		".wav":  "audio/wav",
		".aiff": "audio/aiff",
		".wv":   "audio/wavpack",
		".dsf":  "audio/dsf",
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
	w.Header().Set("Access-Control-Allow-Origin", "*")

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

func (s *Server) serveFile(w http.ResponseWriter, r *http.Request, path string, filename string) {
	if filename != "" {
		if cd := mime.FormatMediaType("attachment", map[string]string{"filename": filename}); cd != "" {
			w.Header().Set("Content-Disposition", cd)
		}
	}
	http.ServeFile(w, r, path)
}
