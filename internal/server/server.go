package server

import (
	"net/http"

	"github.com/ctag07/Lyra/internal/db"
)

type Server struct {
	store *db.Store
}

func NewServer(store *db.Store) *Server {
	return &Server{
		store: store,
	}
}

func (s *Server) Router() http.Handler {
	mux := http.NewServeMux()
	s.registerRoutes(mux)
	return mux
}
