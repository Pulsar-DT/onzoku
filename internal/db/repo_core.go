package db

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

const (
	// Library Queries
	queryGetLibrary         = `SELECT id, name, path, last_scan_at, full_scan_in_progress, total_songs, total_albums, total_artists, total_size, total_duration, created_at, updated_at FROM library WHERE id = ?`
	queryGetLibraries       = `SELECT id, name, path, last_scan_at, full_scan_in_progress, total_songs, total_albums, total_artists, total_size, total_duration, created_at, updated_at FROM library`
	queryCreateLibrary      = `INSERT INTO library (name, path, created_at, updated_at) VALUES (?, ?, ?, ?) RETURNING id`
	queryUpdateLibrary      = `UPDATE library SET name = ?, path = ?, updated_at = ? WHERE id = ?`
	queryDeleteLibrary      = `DELETE FROM library WHERE id = ?`
	queryUpdateLibraryScan  = `UPDATE library SET last_scan_at = ?, full_scan_in_progress = ? WHERE id = ?`
	queryUpdateLibraryStats = `UPDATE library SET total_songs = ?, total_albums = ?, total_artists = ?, total_size = ?, total_duration = ? WHERE id = ?`

	// Folder Queries
	queryGetFolder           = `SELECT id, library_id, parent_id, name, num_audio_files, modified_at, created_at FROM folder WHERE id = ?`
	queryGetFoldersByLibrary = `SELECT id, library_id, parent_id, name, num_audio_files, modified_at, created_at FROM folder WHERE library_id = ?`
	queryGetFoldersByParent  = `SELECT id, library_id, parent_id, name, num_audio_files, modified_at, created_at FROM folder WHERE parent_id = ?`
	queryCreateFolder        = `INSERT INTO folder (id, library_id, parent_id, name, num_audio_files, modified_at, created_at) VALUES (?, ?, ?, ?, ?, ?, ?)`
	queryUpdateFolder        = `UPDATE folder SET library_id = ?, parent_id = ?, name = ?, num_audio_files = ?, modified_at = ? WHERE id = ?`
	queryDeleteFolder        = `DELETE FROM folder WHERE id = ?`
)

type CoreRepo struct {
	db DBExecutor

	// Library statements
	stmtGetLibrary         *sql.Stmt
	stmtGetLibraries       *sql.Stmt
	stmtCreateLibrary      *sql.Stmt
	stmtUpdateLibrary      *sql.Stmt
	stmtDeleteLibrary      *sql.Stmt
	stmtUpdateLibraryScan  *sql.Stmt
	stmtUpdateLibraryStats *sql.Stmt

	// Folder statements
	stmtGetFolder           *sql.Stmt
	stmtGetFoldersByLibrary *sql.Stmt
	stmtGetFoldersByParent  *sql.Stmt
	stmtCreateFolder        *sql.Stmt
	stmtUpdateFolder        *sql.Stmt
	stmtDeleteFolder        *sql.Stmt
}

func NewCoreRepo(db DBExecutor) (*CoreRepo, error) {
	r := &CoreRepo{db: db}
	var err error

	// Library queries
	if r.stmtGetLibrary, err = db.PrepareContext(context.Background(), queryGetLibrary); err != nil {
		return nil, fmt.Errorf("prepare get library: %w", err)
	}
	if r.stmtGetLibraries, err = db.PrepareContext(context.Background(), queryGetLibraries); err != nil {
		return nil, fmt.Errorf("prepare get libraries: %w", err)
	}
	if r.stmtCreateLibrary, err = db.PrepareContext(context.Background(), queryCreateLibrary); err != nil {
		return nil, fmt.Errorf("prepare create library: %w", err)
	}
	if r.stmtUpdateLibrary, err = db.PrepareContext(context.Background(), queryUpdateLibrary); err != nil {
		return nil, fmt.Errorf("prepare update library: %w", err)
	}
	if r.stmtDeleteLibrary, err = db.PrepareContext(context.Background(), queryDeleteLibrary); err != nil {
		return nil, fmt.Errorf("prepare delete library: %w", err)
	}
	if r.stmtUpdateLibraryScan, err = db.PrepareContext(context.Background(), queryUpdateLibraryScan); err != nil {
		return nil, fmt.Errorf("prepare update library scan: %w", err)
	}
	if r.stmtUpdateLibraryStats, err = db.PrepareContext(context.Background(), queryUpdateLibraryStats); err != nil {
		return nil, fmt.Errorf("prepare update library stats: %w", err)
	}

	// Folder queries
	if r.stmtGetFolder, err = db.PrepareContext(context.Background(), queryGetFolder); err != nil {
		return nil, fmt.Errorf("prepare get folder: %w", err)
	}
	if r.stmtGetFoldersByLibrary, err = db.PrepareContext(context.Background(), queryGetFoldersByLibrary); err != nil {
		return nil, fmt.Errorf("prepare get folders by library: %w", err)
	}
	if r.stmtGetFoldersByParent, err = db.PrepareContext(context.Background(), queryGetFoldersByParent); err != nil {
		return nil, fmt.Errorf("prepare get folders by parent: %w", err)
	}
	if r.stmtCreateFolder, err = db.PrepareContext(context.Background(), queryCreateFolder); err != nil {
		return nil, fmt.Errorf("prepare create folder: %w", err)
	}
	if r.stmtUpdateFolder, err = db.PrepareContext(context.Background(), queryUpdateFolder); err != nil {
		return nil, fmt.Errorf("prepare update folder: %w", err)
	}
	if r.stmtDeleteFolder, err = db.PrepareContext(context.Background(), queryDeleteFolder); err != nil {
		return nil, fmt.Errorf("prepare delete folder: %w", err)
	}

	return r, nil
}

func (r *CoreRepo) Copy(db DBExecutor) *CoreRepo {
	return &CoreRepo{
		db:                      db,
		stmtGetLibrary:          r.stmtGetLibrary,
		stmtGetLibraries:        r.stmtGetLibraries,
		stmtCreateLibrary:       r.stmtCreateLibrary,
		stmtUpdateLibrary:       r.stmtUpdateLibrary,
		stmtDeleteLibrary:       r.stmtDeleteLibrary,
		stmtUpdateLibraryScan:   r.stmtUpdateLibraryScan,
		stmtUpdateLibraryStats:  r.stmtUpdateLibraryStats,
		stmtGetFolder:           r.stmtGetFolder,
		stmtGetFoldersByLibrary: r.stmtGetFoldersByLibrary,
		stmtGetFoldersByParent:  r.stmtGetFoldersByParent,
		stmtCreateFolder:        r.stmtCreateFolder,
		stmtUpdateFolder:        r.stmtUpdateFolder,
		stmtDeleteFolder:        r.stmtDeleteFolder,
	}
}

// -- Library Methods --

type Library struct {
	ID                 int       `json:"id"`
	Name               string    `json:"name"`
	Path               string    `json:"path"`
	LastScanAt         time.Time `json:"lastScanAt"`
	FullScanInProgress bool      `json:"fullScanInProgress"`
	TotalSongs         int       `json:"totalSongs"`
	TotalAlbums        int       `json:"totalAlbums"`
	TotalArtists       int       `json:"totalArtists"`
	TotalSize          int64     `json:"totalSize"`
	TotalDuration      float64   `json:"totalDuration"`
	CreatedAt          time.Time `json:"createdAt"`
	UpdatedAt          time.Time `json:"updatedAt"`
}

func (r *CoreRepo) GetLibrary(ctx context.Context, id int) (*Library, error) {
	stmt := ResolveStmt(r.db, r.stmtGetLibrary)
	l := &Library{}
	err := stmt.QueryRowContext(ctx, id).Scan(
		&l.ID, &l.Name, &l.Path, &l.LastScanAt, &l.FullScanInProgress,
		&l.TotalSongs, &l.TotalAlbums, &l.TotalArtists, &l.TotalSize, &l.TotalDuration,
		&l.CreatedAt, &l.UpdatedAt,
	)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		return nil, err
	}
	return l, nil
}

func (r *CoreRepo) GetAllLibraries(ctx context.Context) ([]*Library, error) {
	stmt := ResolveStmt(r.db, r.stmtGetLibraries)
	rows, err := stmt.QueryContext(ctx)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var libraries []*Library
	for rows.Next() {
		l := &Library{}
		if err := rows.Scan(
			&l.ID, &l.Name, &l.Path, &l.LastScanAt, &l.FullScanInProgress,
			&l.TotalSongs, &l.TotalAlbums, &l.TotalArtists, &l.TotalSize, &l.TotalDuration,
			&l.CreatedAt, &l.UpdatedAt,
		); err != nil {
			return nil, err
		}
		libraries = append(libraries, l)
	}
	return libraries, nil
}

func (r *CoreRepo) CreateLibrary(ctx context.Context, name, path string) (int, error) {
	stmt := ResolveStmt(r.db, r.stmtCreateLibrary)
	now := time.Now()
	var id int
	err := stmt.QueryRowContext(ctx, name, path, now, now).Scan(&id)
	if err != nil {
		return 0, err
	}
	return id, nil
}

func (r *CoreRepo) UpdateLibrary(ctx context.Context, id int, name, path string) error {
	stmt := ResolveStmt(r.db, r.stmtUpdateLibrary)
	_, err := stmt.ExecContext(ctx, name, path, time.Now(), id)
	return err
}

func (r *CoreRepo) DeleteLibrary(ctx context.Context, id int) error {
	stmt := ResolveStmt(r.db, r.stmtDeleteLibrary)
	_, err := stmt.ExecContext(ctx, id)
	return err
}

func (r *CoreRepo) UpdateLibraryScanStatus(ctx context.Context, id int, lastScanAt time.Time, inProgress bool) error {
	stmt := ResolveStmt(r.db, r.stmtUpdateLibraryScan)
	_, err := stmt.ExecContext(ctx, lastScanAt, inProgress, id)
	return err
}

func (r *CoreRepo) UpdateLibraryStats(ctx context.Context, id int, songs, albums, artists int, size int64, duration float64) error {
	stmt := ResolveStmt(r.db, r.stmtUpdateLibraryStats)
	_, err := stmt.ExecContext(ctx, songs, albums, artists, size, duration, id)
	return err
}

// -- Folder Methods --

type Folder struct {
	ID            string    `json:"id"`
	LibraryID     int       `json:"libraryId"`
	ParentID      string    `json:"parentId"`
	Name          string    `json:"name"`
	NumAudioFiles int       `json:"numAudioFiles"`
	ModifiedAt    time.Time `json:"modifiedAt"`
	CreatedAt     time.Time `json:"createdAt"`
}

func (r *CoreRepo) GetFolder(ctx context.Context, id string) (*Folder, error) {
	stmt := ResolveStmt(r.db, r.stmtGetFolder)
	f := &Folder{}
	err := stmt.QueryRowContext(ctx, id).Scan(
		&f.ID, &f.LibraryID, &f.ParentID, &f.Name, &f.NumAudioFiles, &f.ModifiedAt, &f.CreatedAt,
	)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		return nil, err
	}
	return f, nil
}

func (r *CoreRepo) GetFoldersByLibrary(ctx context.Context, libraryID int) ([]*Folder, error) {
	stmt := ResolveStmt(r.db, r.stmtGetFoldersByLibrary)
	rows, err := stmt.QueryContext(ctx, libraryID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var folders []*Folder
	for rows.Next() {
		f := &Folder{}
		if err := rows.Scan(
			&f.ID, &f.LibraryID, &f.ParentID, &f.Name, &f.NumAudioFiles, &f.ModifiedAt, &f.CreatedAt,
		); err != nil {
			return nil, err
		}
		folders = append(folders, f)
	}
	return folders, nil
}

func (r *CoreRepo) GetFoldersByParent(ctx context.Context, parentID string) ([]*Folder, error) {
	stmt := ResolveStmt(r.db, r.stmtGetFoldersByParent)
	rows, err := stmt.QueryContext(ctx, parentID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var folders []*Folder
	for rows.Next() {
		f := &Folder{}
		if err := rows.Scan(
			&f.ID, &f.LibraryID, &f.ParentID, &f.Name, &f.NumAudioFiles, &f.ModifiedAt, &f.CreatedAt,
		); err != nil {
			return nil, err
		}
		folders = append(folders, f)
	}
	return folders, nil
}

func (r *CoreRepo) CreateFolder(ctx context.Context, folder *Folder) error {
	stmt := ResolveStmt(r.db, r.stmtCreateFolder)
	if folder.CreatedAt.IsZero() {
		folder.CreatedAt = time.Now()
	}
	if folder.ModifiedAt.IsZero() {
		folder.ModifiedAt = time.Now()
	}
	_, err := stmt.ExecContext(ctx, folder.ID, folder.LibraryID, folder.ParentID, folder.Name, folder.NumAudioFiles, folder.ModifiedAt, folder.CreatedAt)
	return err
}

func (r *CoreRepo) UpdateFolder(ctx context.Context, folder *Folder) error {
	stmt := ResolveStmt(r.db, r.stmtUpdateFolder)
	folder.ModifiedAt = time.Now()
	_, err := stmt.ExecContext(ctx, folder.LibraryID, folder.ParentID, folder.Name, folder.NumAudioFiles, folder.ModifiedAt, folder.ID)
	return err
}

func (r *CoreRepo) DeleteFolder(ctx context.Context, id string) error {
	stmt := ResolveStmt(r.db, r.stmtDeleteFolder)
	_, err := stmt.ExecContext(ctx, id)
	return err
}
