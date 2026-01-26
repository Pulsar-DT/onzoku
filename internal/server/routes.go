package server

import (
	"net/http"

	"github.com/ctag07/Lyra/internal/subsonic"
)

func (s *Server) registerRoutes(mux *http.ServeMux) {
	//system_handlers.go
	mux.Handle("/rest/ping.view", s.authenticated(subsonic.PermNone, s.pingHandler))
	mux.Handle("/rest/getLicense.view", s.authenticated(subsonic.PermNone, s.getLicenseHandler))
	mux.Handle("/rest/getOpenSubsonicExtensions.view", s.authenticated(subsonic.PermNone, s.getOpenSubsonicExtensionsHandler))
	mux.Handle("/rest/tokenInfo.view", s.authenticated(subsonic.PermNone, s.tokenInfoHandler))

	//browsing_handlers.go

	//album_song_lists_handlers.go

	//searching_handlers.go

	//playlists_handlers.go

	//media_retrieval_handlers.go

	//media_annotation_handlers.go
	mux.Handle("/rest/star.view", s.authenticated(subsonic.PermNone, s.starHandler))
	mux.Handle("/rest/unstar.view", s.authenticated(subsonic.PermNone, s.unstarHandler))
	mux.Handle("/rest/setRating.view", s.authenticated(subsonic.PermNone, s.setRatingHandler))
	mux.Handle("/rest/scrobble.view", s.authenticated(subsonic.PermNone, s.scrobbleHandler))

	//sharing_handlers.go

	//podcast_handlers.go

	//jukebox_handlers.go

	//internet_radio_handlers.go

	//chat_handlers.go
	mux.Handle("/rest/addChatMessage.view", s.authenticated(subsonic.PermComment, s.addChatMessageHandler))
	mux.Handle("rest/getChatMessages.view", s.authenticated(subsonic.PermComment, s.getChatMessagesHandler))

	//user_management_handlers.go

	//media_library_scanning_handlers.go

}
