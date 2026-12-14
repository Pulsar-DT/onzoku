package server

import (
	"net/http"
	"strconv"

	"github.com/pulsar-dt/onzoku/internal/subsonic"
	"github.com/pulsar-dt/onzoku/internal/types"
)

func (s *Server) getChatMessagesHandler(w http.ResponseWriter, r *http.Request) {
	since := r.Form.Get("since")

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
			return
		}
	}

	chatMessages, err := s.store.Interactions.GetChatMessages(r.Context(), sinceMs)
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}

	response := subsonic.NewResponse(nil)
	var messages types.ChatMessages
	for _, chatMessage := range chatMessages {
		messages.ChatMessage = append(messages.ChatMessage, chatMessage.ToAPI())
	}
	response.ChatMessages = &messages

	s.respond(w, r, response)
}

func (s *Server) addChatMessageHandler(w http.ResponseWriter, r *http.Request) {
	message := r.Form.Get("message")
	if message == "" {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		return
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
