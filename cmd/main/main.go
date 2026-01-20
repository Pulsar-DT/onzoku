package main

import (
	"database/sql"
	"log"

	"github.com/ctag07/Lyra/internal/db/schema"
)

func main() {
	dbPath := "./lyra.db"
	db, err := initDB(dbPath)
	if err != nil {
		log.Fatalf("Failed to open database: %v", err)
	}
	defer func(db *sql.DB) {
		_ = db.Close()
	}(db)

	if err = db.Ping(); err != nil {
		log.Fatalf("Failed to ping database: %v", err)
	}

	log.Println("Checking database schema...")
	if err = schema.Apply(db); err != nil {
		log.Fatalf("Database migration failed: %v", err)
	}
	log.Println("Database schema up to date.")
}
