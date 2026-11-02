package server

import (
	"encoding/json"
	"encoding/xml"
	"fmt"
	"net/http"

	"github.com/ctag07/Lyra/internal/subsonic"
	"github.com/ctag07/Lyra/internal/types"
)

func (s *Server) respond(w http.ResponseWriter, r *http.Request, data *types.SubsonicResponse) {
	params := subsonic.ParamsFromContext(r.Context())
	format := "xml"
	if params != nil {
		format = params.Format
	} else if f := r.URL.Query().Get("f"); f == "json" || f == "jsonp" {
		// Params failed to parse, so honour the requested format from
		// the raw query so error envelopes match the client's ask.
		format = f
	}

	resp := types.Response{SubsonicResponse: *data}
	w.Header().Set("Access-Control-Allow-Origin", "*")

	switch format {
	case "json":
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(&resp)

	case "jsonp":
		callback := r.Form.Get("callback")
		if callback == "" {
			callback = "callback"
		}
		w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
		jsonBytes, _ := json.Marshal(resp)
		_, _ = fmt.Fprintf(w, "%s(%s);", callback, jsonBytes)

	default: // xml
		w.Header().Set("Content-Type", "text/xml; charset=utf-8")
		_, _ = w.Write([]byte(xml.Header))
		_ = xml.NewEncoder(w).Encode(&resp)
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
		w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=\"%s\"", filename))
	}
	http.ServeFile(w, r, path)
}
