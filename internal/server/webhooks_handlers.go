package server

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/pulsar-dt/onzoku/internal/db"
	"github.com/pulsar-dt/onzoku/internal/webhooks"
)

type webhookAPIView struct {
	ID        string    `json:"id"`
	URL       string    `json:"url"`
	HasSecret bool      `json:"hasSecret"`
	Events    []string  `json:"events"`
	Enabled   bool      `json:"enabled"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

func toWebhookAPIView(m *db.WebhookModel) webhookAPIView {
	events := m.Events
	if events == nil {
		events = []string{}
	}
	return webhookAPIView{
		ID:        m.ID,
		URL:       m.URL,
		HasSecret: m.Secret != "",
		Events:    events,
		Enabled:   m.Enabled,
		CreatedAt: m.CreatedAt,
		UpdatedAt: m.UpdatedAt,
	}
}

type webhookMutatePayload struct {
	ID      string   `json:"id"`
	Action  string   `json:"action"`
	URL     string   `json:"url"`
	Secret  *string  `json:"secret"`
	Events  []string `json:"events"`
	Enabled *bool    `json:"enabled"`
}

func (s *Server) webhookAllowPrivate() bool {
	if s.webhooks != nil {
		return s.webhooks.AllowPrivate()
	}
	return s.config != nil && s.config.WebhooksAllowPrivate
}

func parseWebhookPayload(r *http.Request) (webhookMutatePayload, error) {
	var p webhookMutatePayload
	ct := strings.ToLower(r.Header.Get("Content-Type"))
	if strings.Contains(ct, "application/json") && r.Body != nil {
		dec := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 1<<20))
		if err := dec.Decode(&p); err != nil {
			return p, err
		}
	}
	if p.ID == "" {
		p.ID = strings.TrimSpace(r.FormValue("id"))
	}
	if p.Action == "" {
		p.Action = strings.TrimSpace(r.FormValue("action"))
	}
	if p.URL == "" {
		p.URL = strings.TrimSpace(r.FormValue("url"))
	}
	if p.Secret == nil {
		if _, ok := r.Form["secret"]; ok {
			v := r.FormValue("secret")
			p.Secret = &v
		} else if r.URL.Query().Has("secret") {
			v := r.URL.Query().Get("secret")
			p.Secret = &v
		}
	}
	if len(p.Events) == 0 {
		rawEvents := r.Form["events"]
		if len(rawEvents) == 0 {
			rawEvents = r.Form["event"]
		}
		for _, raw := range rawEvents {
			for _, part := range strings.Split(raw, ",") {
				if part = strings.TrimSpace(part); part != "" {
					p.Events = append(p.Events, part)
				}
			}
		}
	}
	if p.Enabled == nil {
		if raw := strings.TrimSpace(r.FormValue("enabled")); raw != "" {
			b, err := strconv.ParseBool(raw)
			if err != nil {
				return p, err
			}
			p.Enabled = &b
		}
	}
	return p, nil
}

func newWebhookID() string {
	var b [12]byte
	_, _ = rand.Read(b[:])
	return "wh-" + hex.EncodeToString(b[:])
}

// onzokuWebhooksHandler handles admin CRUD on both /rest/onzokuWebhooks.view and /api/admin/webhooks[/{id}[/test]].
func (s *Server) onzokuWebhooksHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	// Check if path carries /api/admin/webhooks/{id}[/test]
	pathID := ""
	isTestSubroute := false
	if strings.HasPrefix(r.URL.Path, "/api/admin/webhooks/") {
		rest := strings.TrimPrefix(r.URL.Path, "/api/admin/webhooks/")
		rest = strings.Trim(rest, "/")
		if rest != "" {
			parts := strings.Split(rest, "/")
			pathID = parts[0]
			if len(parts) > 1 && parts[1] == "test" {
				isTestSubroute = true
			}
		}
	}
	if isTestSubroute {
		s.handleWebhookTest(w, r, pathID)
		return
	}

	action := strings.ToLower(strings.TrimSpace(r.FormValue("action")))
	switch {
	case r.Method == http.MethodGet && action == "":
		id := pathID
		if id == "" {
			id = strings.TrimSpace(r.FormValue("id"))
		}
		if id != "" {
			m, err := s.store.Webhooks.Get(ctx, id)
			if err != nil {
				writeOnzokuError(w, http.StatusInternalServerError, "failed to load webhook")
				return
			}
			if m == nil {
				writeOnzokuError(w, http.StatusNotFound, "webhook not found")
				return
			}
			writeOnzokuJSON(w, http.StatusOK, map[string]any{
				"webhook": toWebhookAPIView(m),
			})
			return
		}
		list, err := s.store.Webhooks.List(ctx)
		if err != nil {
			writeOnzokuError(w, http.StatusInternalServerError, "failed to list webhooks")
			return
		}
		views := make([]webhookAPIView, 0, len(list))
		for _, m := range list {
			views = append(views, toWebhookAPIView(m))
		}
		writeOnzokuJSON(w, http.StatusOK, map[string]any{
			"webhooks":    views,
			"knownEvents": webhooks.KnownEvents,
		})
		return

	case r.Method == http.MethodDelete || action == "delete":
		p, _ := parseWebhookPayload(r)
		id := pathID
		if id == "" {
			id = p.ID
		}
		if id == "" {
			writeOnzokuError(w, http.StatusBadRequest, "webhook id is required")
			return
		}
		if err := s.store.Webhooks.Delete(ctx, id); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				writeOnzokuError(w, http.StatusNotFound, "webhook not found")
				return
			}
			writeOnzokuError(w, http.StatusInternalServerError, "failed to delete webhook")
			return
		}
		writeOnzokuJSON(w, http.StatusOK, map[string]any{
			"deleted": true,
			"id":      id,
		})
		return

	case action == "test":
		s.handleWebhookTest(w, r, pathID)
		return

	case r.Method == http.MethodPut || r.Method == http.MethodPatch || action == "update":
		p, err := parseWebhookPayload(r)
		if err != nil {
			writeOnzokuError(w, http.StatusBadRequest, "invalid request payload")
			return
		}
		id := pathID
		if id == "" {
			id = p.ID
		}
		if id == "" {
			writeOnzokuError(w, http.StatusBadRequest, "webhook id is required")
			return
		}
		existing, err := s.store.Webhooks.Get(ctx, id)
		if err != nil {
			writeOnzokuError(w, http.StatusInternalServerError, "failed to load webhook")
			return
		}
		if existing == nil {
			writeOnzokuError(w, http.StatusNotFound, "webhook not found")
			return
		}
		if p.URL != "" {
			if err := webhooks.ValidateURL(p.URL, s.webhookAllowPrivate()); err != nil {
				writeOnzokuError(w, http.StatusBadRequest, err.Error())
				return
			}
			existing.URL = p.URL
		}
		if p.Secret != nil {
			existing.Secret = *p.Secret
		}
		if len(p.Events) > 0 {
			existing.Events = p.Events
		}
		if p.Enabled != nil {
			existing.Enabled = *p.Enabled
		}
		if err := s.store.Webhooks.Update(ctx, existing); err != nil {
			writeOnzokuError(w, http.StatusInternalServerError, "failed to update webhook")
			return
		}
		writeOnzokuJSON(w, http.StatusOK, map[string]any{
			"webhook": toWebhookAPIView(existing),
		})
		return

	case r.Method == http.MethodPost || action == "create":
		p, err := parseWebhookPayload(r)
		if err != nil {
			writeOnzokuError(w, http.StatusBadRequest, "invalid request payload")
			return
		}
		if p.Action != "" {
			// Re-dispatch JSON body action if passed via JSON rather than query param
			switch strings.ToLower(strings.TrimSpace(p.Action)) {
			case "create", "":
				// Fall through to create
			case "delete":
				id := pathID
				if id == "" {
					id = p.ID
				}
				if id == "" {
					writeOnzokuError(w, http.StatusBadRequest, "webhook id is required")
					return
				}
				if err := s.store.Webhooks.Delete(ctx, id); err != nil {
					if errors.Is(err, sql.ErrNoRows) {
						writeOnzokuError(w, http.StatusNotFound, "webhook not found")
						return
					}
					writeOnzokuError(w, http.StatusInternalServerError, "failed to delete webhook")
					return
				}
				writeOnzokuJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": id})
				return
			case "update":
				id := pathID
				if id == "" {
					id = p.ID
				}
				if id == "" {
					writeOnzokuError(w, http.StatusBadRequest, "webhook id is required")
					return
				}
				existing, err := s.store.Webhooks.Get(ctx, id)
				if err != nil {
					writeOnzokuError(w, http.StatusInternalServerError, "failed to load webhook")
					return
				}
				if existing == nil {
					writeOnzokuError(w, http.StatusNotFound, "webhook not found")
					return
				}
				if p.URL != "" {
					if err := webhooks.ValidateURL(p.URL, s.webhookAllowPrivate()); err != nil {
						writeOnzokuError(w, http.StatusBadRequest, err.Error())
						return
					}
					existing.URL = p.URL
				}
				if p.Secret != nil {
					existing.Secret = *p.Secret
				}
				if len(p.Events) > 0 {
					existing.Events = p.Events
				}
				if p.Enabled != nil {
					existing.Enabled = *p.Enabled
				}
				if err := s.store.Webhooks.Update(ctx, existing); err != nil {
					writeOnzokuError(w, http.StatusInternalServerError, "failed to update webhook")
					return
				}
				writeOnzokuJSON(w, http.StatusOK, map[string]any{"webhook": toWebhookAPIView(existing)})
				return
			case "test":
				s.runWebhookTest(w, r, pathID, p)
				return
			default:
				writeOnzokuError(w, http.StatusBadRequest, "unknown action")
				return
			}
		}

		if err := webhooks.ValidateURL(p.URL, s.webhookAllowPrivate()); err != nil {
			writeOnzokuError(w, http.StatusBadRequest, err.Error())
			return
		}
		enabled := true
		if p.Enabled != nil {
			enabled = *p.Enabled
		}
		secret := ""
		if p.Secret != nil {
			secret = *p.Secret
		}
		events := p.Events
		if len(events) == 0 {
			events = append([]string(nil), webhooks.KnownEvents...)
		}
		m := &db.WebhookModel{
			ID:      newWebhookID(),
			URL:     p.URL,
			Secret:  secret,
			Events:  events,
			Enabled: enabled,
		}
		if err := s.store.Webhooks.Create(ctx, m); err != nil {
			writeOnzokuError(w, http.StatusInternalServerError, "failed to create webhook")
			return
		}
		writeOnzokuJSON(w, http.StatusCreated, map[string]any{
			"webhook": toWebhookAPIView(m),
		})
		return

	default:
		writeOnzokuError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (s *Server) onzokuWebhookTestHandler(w http.ResponseWriter, r *http.Request) {
	s.handleWebhookTest(w, r, "")
}

func (s *Server) handleWebhookTest(w http.ResponseWriter, r *http.Request, pathID string) {
	p, err := parseWebhookPayload(r)
	if err != nil {
		writeOnzokuError(w, http.StatusBadRequest, "invalid request payload")
		return
	}
	s.runWebhookTest(w, r, pathID, p)
}

func (s *Server) runWebhookTest(w http.ResponseWriter, r *http.Request, pathID string, p webhookMutatePayload) {
	ctx := r.Context()
	id := pathID
	if id == "" {
		id = p.ID
	}

	var hook *db.WebhookModel
	var err error
	if id != "" {
		hook, err = s.store.Webhooks.Get(ctx, id)
		if err != nil {
			writeOnzokuError(w, http.StatusInternalServerError, "failed to load webhook")
			return
		}
		if hook == nil {
			writeOnzokuError(w, http.StatusNotFound, "webhook not found")
			return
		}
	} else if p.URL != "" {
		if err := webhooks.ValidateURL(p.URL, s.webhookAllowPrivate()); err != nil {
			writeOnzokuError(w, http.StatusBadRequest, err.Error())
			return
		}
		secret := ""
		if p.Secret != nil {
			secret = *p.Secret
		}
		hook = &db.WebhookModel{
			ID:      "ad-hoc",
			URL:     p.URL,
			Secret:  secret,
			Enabled: true,
		}
	} else {
		writeOnzokuError(w, http.StatusBadRequest, "webhook id or url is required")
		return
	}

	disp := s.webhooks
	if disp == nil {
		disp = webhooks.NewDispatcher(s.store.Webhooks, webhooks.Options{
			AllowPrivate: s.webhookAllowPrivate(),
			Logger:       s.log.With("scope", "webhooks"),
		})
		defer func() { _ = disp.Shutdown(context.Background()) }()
	}
	res := disp.TestDelivery(ctx, hook)
	writeOnzokuJSON(w, http.StatusOK, map[string]any{
		"delivery": res,
	})
}
