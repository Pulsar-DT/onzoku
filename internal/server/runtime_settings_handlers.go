package server

import (
	"encoding/json"
	"net/http"
)

func writeSettingsJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func (s *Server) onzokuSettingsHandler(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		writeSettingsJSON(w, http.StatusOK, map[string]any{
			"status":   "ok",
			"settings": s.GetRuntimeSettings(),
		})
	case http.MethodPost:
		var patch RuntimeSettingsPatch
		if err := decodeJSONBody(r, &patch); err != nil {
			writeSettingsJSON(w, http.StatusBadRequest, map[string]any{
				"status": "failed",
				"error":  "invalid JSON body: " + err.Error(),
			})
			return
		}
		updated, err := s.UpdateRuntimeSettings(patch)
		if err != nil {
			writeSettingsJSON(w, http.StatusBadRequest, map[string]any{
				"status": "failed",
				"error":  err.Error(),
			})
			return
		}
		writeSettingsJSON(w, http.StatusOK, map[string]any{
			"status":   "ok",
			"settings": updated,
		})
	default:
		writeSettingsJSON(w, http.StatusMethodNotAllowed, map[string]any{
			"status": "failed",
			"error":  "method not allowed",
		})
	}
}
