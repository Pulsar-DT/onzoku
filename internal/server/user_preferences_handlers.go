package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/pulsar-dt/onzoku/internal/subsonic"
	"github.com/pulsar-dt/onzoku/internal/types"
)

const (
	userPreferencesPropKey  = "client.preferences.v1"
	maxUserPreferencesBytes = 256 << 10 // 256 KiB
)

type storedUserPreferences struct {
	Preferences map[string]any `json:"preferences"`
	UpdatedAt   int64          `json:"updatedAt"`
}

type userPreferencesPutRequest struct {
	Preferences map[string]any `json:"preferences"`
	Merge       bool           `json:"merge"`
}

func (s *Server) loadUserPreferences(ctx context.Context, userID string) (storedUserPreferences, error) {
	raw, err := s.store.Users.GetUserProp(ctx, userID, userPreferencesPropKey)
	if err != nil {
		return storedUserPreferences{}, err
	}
	if raw == "" {
		return storedUserPreferences{
			Preferences: map[string]any{},
			UpdatedAt:   0,
		}, nil
	}
	var stored storedUserPreferences
	if err := json.Unmarshal([]byte(raw), &stored); err != nil {
		return storedUserPreferences{
			Preferences: map[string]any{},
			UpdatedAt:   0,
		}, nil
	}
	if stored.Preferences == nil {
		stored.Preferences = map[string]any{}
	}
	return stored, nil
}

func (s *Server) onzokuUserPreferencesHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)
	if user == nil {
		writeOnzokuError(w, http.StatusUnauthorized, "unauthorized")
		return
	}

	switch r.Method {
	case http.MethodGet:
		s.onzokuUserPreferencesGet(w, ctx, user)
	case http.MethodPut, http.MethodPost:
		s.onzokuUserPreferencesPut(w, r, ctx, user)
	default:
		writeOnzokuError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (s *Server) onzokuUserPreferencesGet(w http.ResponseWriter, ctx context.Context, user *types.User) {
	stored, err := s.loadUserPreferences(ctx, user.ID)
	if err != nil {
		writeOnzokuError(w, http.StatusInternalServerError, "failed to load user preferences")
		return
	}
	writeOnzokuJSON(w, http.StatusOK, map[string]any{
		"status":      "ok",
		"preferences": stored.Preferences,
		"updatedAt":   stored.UpdatedAt,
	})
}

func (s *Server) onzokuUserPreferencesPut(w http.ResponseWriter, r *http.Request, ctx context.Context, user *types.User) {
	if r.Body != nil {
		r.Body = http.MaxBytesReader(w, r.Body, maxUserPreferencesBytes)
	}
	var req userPreferencesPutRequest
	if err := decodeJSONBodyLimited(r, &req, maxUserPreferencesBytes); err != nil {
		if errors.Is(err, errRequestBodyTooLarge) {
			writeOnzokuError(w, http.StatusRequestEntityTooLarge, "request body too large")
			return
		}
		writeOnzokuError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if req.Preferences == nil {
		writeOnzokuError(w, http.StatusBadRequest, "preferences must be a JSON object")
		return
	}

	prefs := req.Preferences
	if req.Merge {
		existing, err := s.loadUserPreferences(ctx, user.ID)
		if err != nil {
			writeOnzokuError(w, http.StatusInternalServerError, "failed to load user preferences")
			return
		}
		merged := make(map[string]any, len(existing.Preferences)+len(req.Preferences))
		for k, v := range existing.Preferences {
			merged[k] = v
		}
		for k, v := range req.Preferences {
			merged[k] = v
		}
		prefs = merged
	}

	nowMs := time.Now().UnixMilli()
	payload := storedUserPreferences{
		Preferences: prefs,
		UpdatedAt:   nowMs,
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		writeOnzokuError(w, http.StatusInternalServerError, "failed to encode user preferences")
		return
	}
	if len(encoded) > maxUserPreferencesBytes {
		writeOnzokuError(w, http.StatusRequestEntityTooLarge, "preferences payload too large")
		return
	}

	if err := s.store.Users.SetUserProp(ctx, user.ID, userPreferencesPropKey, string(encoded)); err != nil {
		writeOnzokuError(w, http.StatusInternalServerError, "failed to save user preferences")
		return
	}

	writeOnzokuJSON(w, http.StatusOK, map[string]any{
		"status":      "ok",
		"preferences": payload.Preferences,
		"updatedAt":   payload.UpdatedAt,
	})
}
