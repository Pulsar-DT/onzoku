package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync"
)

// Store is the container for all Repositories.
type Store struct {
	db       *sql.DB
	readDB   *sql.DB
	executor DBExecutor
	write    *Store // write-pool-prepared repos used by ExecTx when readDB != db

	maintMu   sync.Mutex
	maintStop func()

	Core         *CoreRepo
	Artists      *ArtistRepo
	Albums       *AlbumRepo
	Tracks       *TrackRepo
	Users        *UserRepo
	Playlists    *PlaylistRepo
	Interactions *InteractionRepo
	Search       *SearchRepo
	Extras       *ExtrasRepo
	Scanner      *ScannerRepo
	Transcode      *TranscodeRepo
	Integrations   *IntegrationsRepo
	Stats          *StatsRepo
	SmartPlaylists *SmartPlaylistRepo
	Sonic           *SonicRepository
	Webhooks        *WebhooksRepo
	ScrobbleTargets *ScrobbleTargetsRepo
}

// rwExecutor routes read-only SELECT statements to the read pool and all mutations
// or write-returning statements to the single-writer pool.
type rwExecutor struct {
	write *sql.DB
	read  *sql.DB
}

func (e *rwExecutor) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	return e.write.ExecContext(ctx, query, args...)
}

func (e *rwExecutor) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	if isReadOnlySQL(query) {
		return e.read.QueryContext(ctx, query, args...)
	}
	return e.write.QueryContext(ctx, query, args...)
}

func (e *rwExecutor) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	if isReadOnlySQL(query) {
		return e.read.QueryRowContext(ctx, query, args...)
	}
	return e.write.QueryRowContext(ctx, query, args...)
}

func (e *rwExecutor) PrepareContext(ctx context.Context, query string) (*sql.Stmt, error) {
	if isReadOnlySQL(query) {
		return e.read.PrepareContext(ctx, query)
	}
	return e.write.PrepareContext(ctx, query)
}

func (e *rwExecutor) BeginTx(ctx context.Context, opts *sql.TxOptions) (*sql.Tx, error) {
	return e.write.BeginTx(ctx, opts)
}

func isReadOnlySQL(query string) bool {
	s := query
	for len(s) > 0 {
		switch {
		case s[0] == ' ' || s[0] == '\t' || s[0] == '\n' || s[0] == '\r' || s[0] == '(':
			s = s[1:]
		case strings.HasPrefix(s, "--"):
			if nl := strings.IndexByte(s, '\n'); nl >= 0 {
				s = s[nl+1:]
			} else {
				return false
			}
		case strings.HasPrefix(s, "/*"):
			if end := strings.Index(s[2:], "*/"); end >= 0 {
				s = s[end+4:]
			} else {
				return false
			}
		default:
			end := 0
			for end < len(s) && ((s[end] >= 'a' && s[end] <= 'z') || (s[end] >= 'A' && s[end] <= 'Z') || s[end] == '_') {
				end++
			}
			return strings.EqualFold(s[:end], "SELECT")
		}
	}
	return false
}

// NewStore creates a new Store backed by a DB connection pool.
func NewStore(db *sql.DB) (*Store, error) {
	return NewStoreWithReadPool(db, nil)
}

// NewStoreWithReadPool creates a Store using writeDB for mutations and transactions,
// and readDB for read-only SELECT queries when readDB is non-nil and distinct from writeDB.
func NewStoreWithReadPool(writeDB, readDB *sql.DB) (*Store, error) {
	if readDB == nil {
		readDB = writeDB
	}
	var exec DBExecutor = writeDB
	if readDB != writeDB {
		exec = &rwExecutor{write: writeDB, read: readDB}
	}

	s, err := newStoreWithExecutor(writeDB, readDB, exec)
	if err != nil {
		return nil, err
	}
	if readDB != writeDB {
		writeStore, err := newStoreWithExecutor(writeDB, writeDB, writeDB)
		if err != nil {
			return nil, err
		}
		// Keep atomic generation counters shared across read/write and tx scopes.
		writeStore.Interactions.scrobbleGen = s.Interactions.scrobbleGen
		writeStore.Sonic.embGen = s.Sonic.embGen
		writeStore.Users.libAccessGen = s.Users.libAccessGen
		s.write = writeStore
	}
	return s, nil
}

func newStoreWithExecutor(writeDB, readDB *sql.DB, exec DBExecutor) (*Store, error) {
	s := &Store{
		db:       writeDB,
		readDB:   readDB,
		executor: exec,
	}
	var err error

	if s.Albums, err = NewAlbumRepo(exec); err != nil {
		return nil, fmt.Errorf("failed to init AlbumRepo: %w", err)
	}
	if s.Artists, err = NewArtistRepo(exec); err != nil {
		return nil, fmt.Errorf("failed to init ArtistRepo: %w", err)
	}
	if s.Core, err = NewCoreRepo(exec); err != nil {
		return nil, fmt.Errorf("failed to init CoreRepo: %w", err)
	}
	if s.Interactions, err = NewInteractionRepo(exec); err != nil {
		return nil, fmt.Errorf("failed to init InteractionRepo: %w", err)
	}
	if s.Playlists, err = NewPlaylistRepo(exec); err != nil {
		return nil, fmt.Errorf("failed to init PlaylistRepo: %w", err)
	}
	if s.Search, err = NewSearchRepo(exec); err != nil {
		return nil, fmt.Errorf("failed to init SearchRepo: %w", err)
	}
	if s.Tracks, err = NewTrackRepo(exec); err != nil {
		return nil, fmt.Errorf("failed to init TrackRepo: %w", err)
	}
	if s.Users, err = NewUserRepo(exec); err != nil {
		return nil, fmt.Errorf("failed to init UserRepo: %w", err)
	}
	if s.Extras, err = NewExtrasRepo(exec); err != nil {
		return nil, fmt.Errorf("failed to init ExtrasRepo: %w", err)
	}
	if s.Scanner, err = NewScannerRepo(exec); err != nil {
		return nil, fmt.Errorf("failed to init ScannerRepo: %w", err)
	}
	if s.Transcode, err = NewTranscodeRepo(exec); err != nil {
		return nil, fmt.Errorf("failed to init TranscodeRepo: %w", err)
	}
	if s.Integrations, err = NewIntegrationsRepo(exec); err != nil {
		return nil, fmt.Errorf("failed to init IntegrationsRepo: %w", err)
	}
	if s.Stats, err = NewStatsRepo(exec); err != nil {
		return nil, fmt.Errorf("failed to init StatsRepo: %w", err)
	}
	if s.SmartPlaylists, err = NewSmartPlaylistRepo(exec); err != nil {
		return nil, fmt.Errorf("failed to init SmartPlaylistRepo: %w", err)
	}
	if s.Sonic, err = NewSonicRepository(exec); err != nil {
		return nil, fmt.Errorf("failed to init SonicRepository: %w", err)
	}
	if s.Webhooks, err = NewWebhooksRepo(exec); err != nil {
		return nil, fmt.Errorf("failed to init WebhooksRepo: %w", err)
	}
	if s.ScrobbleTargets, err = NewScrobbleTargetsRepo(exec); err != nil {
		return nil, fmt.Errorf("failed to init ScrobbleTargetsRepo: %w", err)
	}

	return s, nil
}

// DB exposes the underlying write connection pool (tests, migrations).
func (s *Store) DB() *sql.DB {
	return s.db
}

// ReadDB exposes the read connection pool (equal to DB when unsplit).
func (s *Store) ReadDB() *sql.DB {
	if s.readDB != nil {
		return s.readDB
	}
	return s.db
}

// ExecTx executes a function within a database transaction.
func (s *Store) ExecTx(ctx context.Context, fn func(*Store) error) error {

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("failed to begin transaction: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback()
		}
	}()

	base := s
	if s.write != nil {
		base = s.write
	}
	txStore := &Store{
		db:       s.db,
		readDB:   s.db,
		executor: tx,

		Albums:         base.Albums.Copy(tx),
		Artists:        base.Artists.Copy(tx),
		Core:           base.Core.Copy(tx),
		Interactions:   base.Interactions.Copy(tx),
		Playlists:      base.Playlists.Copy(tx),
		Search:         base.Search.Copy(tx),
		Tracks:         base.Tracks.Copy(tx),
		Users:          base.Users.Copy(tx),
		Extras:         base.Extras.Copy(tx),
		Scanner:        base.Scanner.Copy(tx),
		Transcode:      base.Transcode.Copy(tx),
		Integrations:   base.Integrations.Copy(tx),
		Stats:          base.Stats.Copy(tx),
		SmartPlaylists: base.SmartPlaylists.Copy(tx),
		Sonic:           base.Sonic.Copy(tx),
		Webhooks:        base.Webhooks.Copy(tx),
		ScrobbleTargets: base.ScrobbleTargets.Copy(tx),
	}

	if err = fn(txStore); err != nil {
		if rbErr := tx.Rollback(); rbErr != nil {
			return fmt.Errorf("tx failed: %v, rollback failed: %v", err, rbErr)
		}
		return err
	}

	if err = tx.Commit(); err != nil {
		return fmt.Errorf("failed to commit transaction: %w", err)
	}
	committed = true

	return nil
}

// SetMaintenanceStop registers a cleanup function (e.g. SQLite periodic maintenance ticker)
// invoked automatically when Store.Close is called.
func (s *Store) SetMaintenanceStop(stop func()) {
	if s == nil {
		return
	}
	s.maintMu.Lock()
	prev := s.maintStop
	s.maintStop = stop
	s.maintMu.Unlock()
	if prev != nil {
		prev()
	}
}

// Close closes both the read and write database connection pools.
func (s *Store) Close() error {
	s.maintMu.Lock()
	stop := s.maintStop
	s.maintStop = nil
	s.maintMu.Unlock()
	if stop != nil {
		stop()
	}
	var readErr error
	if s.readDB != nil && s.readDB != s.db {
		readErr = s.readDB.Close()
	}
	var writeErr error
	if s.db != nil {
		writeErr = s.db.Close()
	}
	return errors.Join(readErr, writeErr)
}
