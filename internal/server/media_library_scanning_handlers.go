package server

import (
	"net/http"

	"github.com/ctag07/Lyra/internal/subsonic"
	"github.com/ctag07/Lyra/internal/types"
)

func (s *Server) getScanStatusHandler(w http.ResponseWriter, r *http.Request) {
	// TODO: Link to real scanning engine
	resp := subsonic.NewResponse(nil)
	resp.ScanStatus = &types.ScanStatus{Scanning: false, Count: 0}
	s.respond(w, r, resp)
}

func (s *Server) startScanHandler(w http.ResponseWriter, r *http.Request) {
	// TODO: Initiate background scan
	resp := subsonic.NewResponse(nil)
	resp.ScanStatus = &types.ScanStatus{Scanning: true, Count: 0}
	s.respond(w, r, resp)
}
