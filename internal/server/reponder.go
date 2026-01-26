package server

import (
	"encoding/json"
	"encoding/xml"
	"net/http"

	"github.com/ctag07/Lyra/internal/subsonic"
	"github.com/ctag07/Lyra/internal/types"
)

func (s *Server) respond(w http.ResponseWriter, r *http.Request, data *types.SubsonicResponse) {

	params := subsonic.ParamsFromContext(r.Context())

	format := "xml"
	if params != nil {
		format = params.Format
	}

	resp := types.Response{
		SubsonicResponse: *data,
	}

	w.Header().Set("Access-Control-Allow-Origin", "*")

	if format == "json" {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(&resp)
	} else {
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
