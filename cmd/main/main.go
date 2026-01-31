package main

import (
	"log"

	"github.com/ctag07/Lyra/internal/server"
)

func main() {
	s := server.NewServer()
	err := s.Init()
	if err != nil {
		log.Fatalf("Failed to initialize server: %v", err)
	}
	err = s.Start()
	if err != nil {
		log.Fatalf("Failed to start server: %v", err)
	}
}
