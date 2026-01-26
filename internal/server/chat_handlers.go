package server

import (
	"net/http"
	"strconv"

	"github.com/ctag07/Lyra/internal/subsonic"
)

func (s *Server) getChatMessagesHandler(w http.ResponseWriter, r *http.Request) {
	since := r.URL.Query().Get("since")

	var sinceMs int64

	if since == "" {
		sinceMs = -1
	} else {
		var err error
		sinceMs, err = strconv.ParseInt(since, 10, 64)
		if err != nil {
			e := subsonic.NewError(subsonic.ErrGeneric)
			e.Message = "Invalid 'since' time given"
			s.respondError(w, r, e)
		}
	}

	chatMessages, err := s.store.Interactions.GetChatMessages(r.Context(), sinceMs)
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
	}

	response := subsonic.NewResponse(nil)
	response.ChatMessages = chatMessages

	s.respond(w, r, response)
}

func (s *Server) addChatMessageHandler(w http.ResponseWriter, r *http.Request) {
	message := r.URL.Query().Get("message")
	if message == "" {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
	}

	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)

	err := s.store.Interactions.AddChatMessage(ctx, user.ID, message)
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}

	s.respondOK(w, r)
}
