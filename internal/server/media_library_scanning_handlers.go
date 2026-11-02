package server

import (
	"net/http"

	"github.com/ctag07/Lyra/internal/subsonic"
)

// getScanStatusHandler reports live scan progress (m1-scanner.md §3):
// the widened ScanStatus with phase/processed/total from the persisted
// scan row, plus the back-compat count.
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

// startScanHandler begins a full scan. Single-flight: if a scan is
// already running it returns that scan's live status (idempotent).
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
