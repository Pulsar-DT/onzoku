package server

import (
	"net/http"

	"github.com/ctag07/Lyra/internal/subsonic"
	"github.com/ctag07/Lyra/internal/types"
)

func (s *Server) getInternetRadioStationsHandler(w http.ResponseWriter, r *http.Request) {
	models, _ := s.store.Extras.GetAllRadios(r.Context())
	stations := make([]types.InternetRadioStation, len(models))
	for i, m := range models {
		stations[i] = m.ToAPI()
	}

	resp := subsonic.NewResponse(nil)
	resp.InternetRadioStations = &types.InternetRadioStations{InternetRadioStation: stations}
	s.respond(w, r, resp)
}

func (s *Server) createInternetRadioStationHandler(w http.ResponseWriter, r *http.Request) {
	q := r.Form
	_ = s.store.Extras.CreateRadio(r.Context(), subsonic.GenerateID(), q.Get("name"), q.Get("streamUrl"), q.Get("homepageUrl"))
	s.respondOK(w, r)
}

func (s *Server) updateInternetRadioStationHandler(w http.ResponseWriter, r *http.Request) {
	q := r.Form
	_ = s.store.Extras.UpdateRadio(r.Context(), q.Get("id"), q.Get("name"), q.Get("streamUrl"), q.Get("homepageUrl"))
	s.respondOK(w, r)
}

func (s *Server) deleteInternetRadioStationHandler(w http.ResponseWriter, r *http.Request) {
	_ = s.store.Extras.DeleteRadio(r.Context(), r.Form.Get("id"))
	s.respondOK(w, r)
}
