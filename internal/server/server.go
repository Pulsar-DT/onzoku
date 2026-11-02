package server

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	_ "github.com/mattn/go-sqlite3"

	"github.com/ctag07/Lyra/internal/cache"
	"github.com/ctag07/Lyra/internal/config"
	"github.com/ctag07/Lyra/internal/db"
	"github.com/ctag07/Lyra/internal/db/schema"
	"github.com/ctag07/Lyra/internal/logging"
	"github.com/ctag07/Lyra/internal/scanner"
	"github.com/ctag07/Lyra/internal/subsonic"
)

// shutdownGrace is how long in-flight requests get to finish once the
// server stops accepting new connections (slice §2).
const shutdownGrace = 5 * time.Second

func initDB(dataSource string) (*sql.DB, error) {
	return sql.Open("sqlite3", dataSource)
}

type Server struct {
	store   *db.Store
	cache   *cache.Manager
	config  *config.Config
	queue   *QueueManager
	scanner *scanner.Engine
	log     *slog.Logger
	logger  *logging.Logger
}

func NewServer(conf *config.Config, logger *logging.Logger) (*Server, error) {
	cach, err := cache.New(conf)
	if err != nil {
		return nil, err
	}
	return &Server{
		cache:  cach,
		config: conf,
		queue:  NewQueueManager(),
		log:    logger.With("server"),
		logger: logger,
	}, nil
}

func (s *Server) Config() *config.Config { return s.config }

func (s *Server) Init() error {
	logger := s.log
	dbPath := s.config.DBPath()
	logger.Info("opening database", "path", dbPath)
	conn, err := initDB(dbPath)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = conn.Close()
		}
	}()

	if err = conn.Ping(); err != nil {
		return fmt.Errorf("connecting to %s: %w", dbPath, err)
	}

	s.log.Info("checking database schema")
	if err = schema.Apply(conn, s.log); err != nil {
		return err
	}
	s.log.Info("database schema up to date")
	s.store, err = db.NewStore(conn)
	if err != nil {
		return err
	}

	// Some simple logic to insert a default user with all permissions if there are no users.
	users, err := s.store.Users.GetAllUsers(context.Background())
	if err != nil {
		return err
	}
	if len(users) == 0 {
		pass, err := subsonic.EncryptPassword("password")
		if err != nil {
			return err
		}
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
		s.log.Warn("no users found; created default admin user \"admin\" (password \"password\") — change it before exposing the server")
	}

	// M1 scanner engine: recover orphans from a previous (crashed) boot,
	// then auto-run the first full scan if the library has never been
	// scanned (m1-scanner.md §10: auto-scan on first boot if empty).
	s.scanner = scanner.New(s.store, s.config.Libraries, s.config.ScanWorkers, s.config.DataDir, s.log)
	if _, err := s.scanner.RecoverOrphans(context.Background()); err != nil {
		s.log.Warn("scanner orphan recovery", "err", err)
	}
	count, err := s.store.Scanner.CountMediaFiles(context.Background())
	if err != nil {
		return err
	}
	if len(s.config.Libraries) > 0 && count == 0 {
		s.log.Info("empty library; starting first full scan", "libraries", s.config.Libraries)
		if _, err := s.scanner.Start(context.Background()); err != nil {
			s.log.Error("auto scan start", "err", err)
		}
	}
	return nil
}

// Run starts the HTTP server and blocks until SIGINT/SIGTERM, then
// performs the locked graceful-shutdown sequence (slice §2). It returns
// nil on a clean shutdown.
func (s *Server) Run() error {
	// Wait for the first signal before binding the port: a signal during
	// startup should not start serving, and this keeps signal handling in
	// one place.
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)

	router := s.Router()
	addr := fmt.Sprintf("%s:%d", s.config.Host, s.config.Port)
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("listening on %s: %w", addr, err)
	}

	httpServer := &http.Server{
		Handler:     router,
		ReadHeaderTimeout: 10 * time.Second,
	}
	s.log.Info("listening", "addr", addr)

	serveErr := make(chan error, 1)
	go func() {
		err := httpServer.Serve(ln)
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			serveErr <- err
			return
		}
		serveErr <- nil
	}()

	var sig os.Signal
	select {
	case sig = <-stop:
	case err = <-serveErr:
		signal.Stop(stop)
		return err
	}
	signal.Stop(stop)
	s.log.Info("shutdown signal received", "signal", sig.String())

	// 1+2: stop accepting connections; in-flight requests get the grace.
	ctx, cancel := context.WithTimeout(context.Background(), shutdownGrace)
	defer cancel()
	if err := httpServer.Shutdown(ctx); err != nil {
		s.log.Error("http shutdown", "error", err)
	}

	// 3: scan pause hook (M1/M2 fills it; no-op at M0).
	s.log.Info("pause scan")

	// 4: DB closed (SQLite clean close).
	if err := s.store.Close(); err != nil {
		s.log.Error("closing database", "error", err)
	}
	s.log.Info("shutdown complete")
	_ = s.logger.Close()
	return nil
}

func (s *Server) Router() http.Handler {
	mux := http.NewServeMux()
	s.registerRoutes(mux)
	return mux
}
