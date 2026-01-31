package server

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"net/http"
	"time"

	_ "github.com/mattn/go-sqlite3"

	"github.com/ctag07/Lyra/internal/cache"
	"github.com/ctag07/Lyra/internal/config"
	"github.com/ctag07/Lyra/internal/db"
	"github.com/ctag07/Lyra/internal/db/schema"
	"github.com/ctag07/Lyra/internal/subsonic"
)

func initDB(dataSource string) (*sql.DB, error) {
	return sql.Open("sqlite3", dataSource)
}

type Server struct {
	store  *db.Store
	cache  *cache.Manager
	config *config.Config
	queue  *QueueManager
}

func NewServer() *Server {
	conf, err := config.Load("./config.json")
	if err != nil {
		panic(err)
	}
	cach, err := cache.New(conf)
	if err != nil {
		panic(err)
	}
	return &Server{
		store:  nil,
		cache:  cach,
		config: conf,
		queue:  NewQueueManager(),
	}
}

func (s *Server) Init() error {
	dbPath := s.config.Server.DBPath
	conn, err := initDB(dbPath)
	if err != nil {
		return err
	}
	defer func(err error, db *sql.DB) {
		if err != nil {
			_ = db.Close()
		}
	}(err, conn)
	s.store, err = db.NewStore(conn)
	if err != nil {
		return err
	}

	if err = conn.Ping(); err != nil {
		return err
	}

	log.Println("Checking database schema...")
	if err = schema.Apply(conn); err != nil {
		return err
	}
	log.Println("Database schema up to date.")

	// Some simple logic to insert a default user with all permissions if there are no users.
	users, err := s.store.Users.GetAllUsers(context.Background())
	if err != nil {
		panic(err)
	}
	if len(users) == 0 {
		pass, _ := subsonic.EncryptPassword("password")
		err = s.store.Users.CreateUser(
			context.Background(),
			&db.UserModel{
				ID:                  subsonic.GenerateID(),
				UserName:            "admin",
				Name:                "admin",
				Email:               "admin@admin.admin",
				Password:            pass,
				LdapAuthenticated:   false,
				LastLoginAt:         sql.NullTime{Time: time.Now(), Valid: true},
				LastAccessAt:        sql.NullTime{Time: time.Now(), Valid: true},
				RoleAdmin:           true,
				RoleSettings:        true,
				RoleStream:          true,
				RoleJukebox:         true,
				RoleDownload:        true,
				RoleUpload:          true,
				RolePlaylist:        true,
				RoleCoverArt:        true,
				RoleComment:         true,
				RolePodcast:         true,
				RoleShare:           true,
				RoleVideoConversion: true,
				MaxBitRate:          0,
				AvatarLastChanged:   sql.NullTime{Time: time.Now(), Valid: true},
				CreatedAt:           time.Now(),
				UpdatedAt:           time.Now(),
			},
		)
		if err != nil {
			return err
		}
	}
	return nil
}

func (s *Server) Start() error {
	defer func(s *Server) {
		_ = s.store.Close()
	}(s)
	router := s.Router()
	log.Printf("Listening on %s:%v", s.config.Server.Host, s.config.Server.Port)
	err := http.ListenAndServe(fmt.Sprintf("%s:%v", s.config.Server.Host, s.config.Server.Port), router)
	if err != nil {
		return err
	}
	return nil
}

func (s *Server) Router() http.Handler {
	mux := http.NewServeMux()
	s.registerRoutes(mux)
	return mux
}
