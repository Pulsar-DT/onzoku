package db

import (
	"context"
	"database/sql"
	"fmt"
)

// Store is the container for all Repositories.
type Store struct {
	db       *sql.DB
	executor DBExecutor

	// Repositories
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
}

// NewStore creates a new Store backed by a DB connection pool.
func NewStore(db *sql.DB) (*Store, error) {
	s := &Store{
		db:       db,
		executor: db,
	}
	var err error

	// Initialize all repositories.

	if s.Albums, err = NewAlbumRepo(db); err != nil {
		return nil, fmt.Errorf("failed to init AlbumRepo: %w", err)
	}
	if s.Artists, err = NewArtistRepo(db); err != nil {
		return nil, fmt.Errorf("failed to init ArtistRepo: %w", err)
	}
	if s.Core, err = NewCoreRepo(db); err != nil {
		return nil, fmt.Errorf("failed to init CoreRepo: %w", err)
	}
	if s.Interactions, err = NewInteractionRepo(db); err != nil {
		return nil, fmt.Errorf("failed to init InteractionRepo: %w", err)
	}
	if s.Playlists, err = NewPlaylistRepo(db); err != nil {
		return nil, fmt.Errorf("failed to init PlaylistRepo: %w", err)
	}
	if s.Search, err = NewSearchRepo(db); err != nil {
		return nil, fmt.Errorf("failed to init SearchRepo: %w", err)
	}
	if s.Tracks, err = NewTrackRepo(db); err != nil {
		return nil, fmt.Errorf("failed to init TrackRepo: %w", err)
	}
	if s.Users, err = NewUserRepo(db); err != nil {
		return nil, fmt.Errorf("failed to init UserRepo: %w", err)
	}
	if s.Extras, err = NewExtrasRepo(db); err != nil {
		return nil, fmt.Errorf("failed to init ExtrasRepo: %w", err)
	}
	if s.Scanner, err = NewScannerRepo(db); err != nil {
		return nil, fmt.Errorf("failed to init ScannerRepo: %w", err)
	}

	return s, nil
}

// ExecTx executes a function within a database transaction.
// It creates a new Store instance backed by the transaction.
func (s *Store) ExecTx(ctx context.Context, fn func(*Store) error) error {

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("failed to begin transaction: %w", err)
	}

	txStore := &Store{
		db:       s.db,
		executor: tx,

		Albums:       s.Albums.Copy(tx),
		Artists:      s.Artists.Copy(tx),
		Core:         s.Core.Copy(tx),
		Interactions: s.Interactions.Copy(tx),
		Playlists:    s.Playlists.Copy(tx),
		Search:       s.Search.Copy(tx),
		Tracks:       s.Tracks.Copy(tx),
		Users:        s.Users.Copy(tx),
		Extras:       s.Extras.Copy(tx),
		Scanner:      s.Scanner.Copy(tx),
	}

	if err = fn(txStore); err != nil {
		// Rollback on error
		if rbErr := tx.Rollback(); rbErr != nil {
			return fmt.Errorf("tx failed: %v, rollback failed: %v", err, rbErr)
		}
		return err
	}

	if err = tx.Commit(); err != nil {
		return fmt.Errorf("failed to commit transaction: %w", err)
	}

	return nil
}

// Close closes the database connection.
func (s *Store) Close() error {
	return s.db.Close()
}
