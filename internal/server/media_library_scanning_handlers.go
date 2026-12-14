package server

import (
	"net/http"

	"github.com/pulsar-dt/onzoku/internal/subsonic"
)

func (s *Server) getScanStatusHandler(w http.ResponseWriter, r *http.Request) {
	st, err := s.scanner.Status(r.Context())
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	resp := subsonic.NewResponse(nil)
	resp.ScanStatus = st
	s.respond(w, r, resp)
}

func (s *Server) startScanHandler(w http.ResponseWriter, r *http.Request) {
	if _, err := s.scanner.Start(r.Context()); err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	st, err := s.scanner.Status(r.Context())
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	resp := subsonic.NewResponse(nil)
	resp.ScanStatus = st
	s.respond(w, r, resp)
}
