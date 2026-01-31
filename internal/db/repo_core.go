package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

const (
	// Library SQL
	queryGetLibrary   = `SELECT id, name, path, last_scan_at, full_scan_in_progress, total_songs, total_albums, total_artists, total_size, total_duration, created_at, updated_at FROM library WHERE id = ?`
	queryGetLibraries = `SELECT id, name, path, last_scan_at, full_scan_in_progress, total_songs, total_albums, total_artists, total_size, total_duration, created_at, updated_at FROM library ORDER BY name`

	queryCreateLibrary = `INSERT INTO library (name, path, created_at, updated_at) VALUES (?, ?, ?, ?) RETURNING id`
	queryUpdateLibrary = `UPDATE library SET name = ?, path = ?, updated_at = ? WHERE id = ?`
	queryDeleteLibrary = `DELETE FROM library WHERE id = ?`

	// Folder SQL
	// Folder-level starring unsupported because starring albums makes more sense
	folderCols = `id, library_id, parent_id, name, num_audio_files, modified_at, created_at`

	queryGetFolder          = `SELECT ` + folderCols + ` FROM folder WHERE id = ?`
	queryGetFoldersByParent = `SELECT ` + folderCols + ` FROM folder WHERE parent_id = ? ORDER BY name ASC`
	queryGetRootFolders     = `SELECT ` + folderCols + ` FROM folder WHERE parent_id = '' AND library_id = ? ORDER BY name ASC`

	queryCreateFolder = `INSERT INTO folder (id, library_id, parent_id, name, num_audio_files, modified_at, created_at) VALUES (?, ?, ?, ?, ?, ?, ?)`
	queryUpdateFolder = `UPDATE folder SET num_audio_files = ?, modified_at = ? WHERE id = ?`
	queryDeleteFolder = `DELETE FROM folder WHERE id = ?`
)

type CoreRepo struct {
	db DBExecutor

	stmtGetLibrary    *sql.Stmt
	stmtGetLibraries  *sql.Stmt
	stmtCreateLibrary *sql.Stmt
	stmtUpdateLibrary *sql.Stmt
	stmtDeleteLibrary *sql.Stmt

	stmtGetFolder          *sql.Stmt
	stmtGetFoldersByParent *sql.Stmt
	stmtGetRootFolders     *sql.Stmt
	stmtCreateFolder       *sql.Stmt
	stmtUpdateFolder       *sql.Stmt
	stmtDeleteFolder       *sql.Stmt
}

func NewCoreRepo(db DBExecutor) (*CoreRepo, error) {
	r := &CoreRepo{db: db}
	var err error

	// Library Preparation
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

	// Folder Preparation
	if r.stmtGetFolder, err = db.PrepareContext(context.Background(), queryGetFolder); err != nil {
		return nil, fmt.Errorf("prepare get folder: %w", err)
	}
	if r.stmtGetFoldersByParent, err = db.PrepareContext(context.Background(), queryGetFoldersByParent); err != nil {
		return nil, fmt.Errorf("prepare get folders by parent: %w", err)
	}
	if r.stmtGetRootFolders, err = db.PrepareContext(context.Background(), queryGetRootFolders); err != nil {
		return nil, fmt.Errorf("prepare get root folders: %w", err)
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
		db:                     db,
		stmtGetLibrary:         r.stmtGetLibrary,
		stmtGetLibraries:       r.stmtGetLibraries,
		stmtCreateLibrary:      r.stmtCreateLibrary,
		stmtUpdateLibrary:      r.stmtUpdateLibrary,
		stmtDeleteLibrary:      r.stmtDeleteLibrary,
		stmtGetFolder:          r.stmtGetFolder,
		stmtGetFoldersByParent: r.stmtGetFoldersByParent,
		stmtGetRootFolders:     r.stmtGetRootFolders,
		stmtCreateFolder:       r.stmtCreateFolder,
		stmtUpdateFolder:       r.stmtUpdateFolder,
		stmtDeleteFolder:       r.stmtDeleteFolder,
	}
}

// --- Library Methods ---

func (r *CoreRepo) GetLibrary(ctx context.Context, id int) (*LibraryModel, error) {
	stmt := ResolveStmt(r.db, r.stmtGetLibrary)
	l := &LibraryModel{}
	err := stmt.QueryRowContext(ctx, id).Scan(
		&l.ID, &l.Name, &l.Path, &l.LastScanAt, &l.FullScanInProgress,
		&l.TotalSongs, &l.TotalAlbums, &l.TotalArtists, &l.TotalSize, &l.TotalDuration,
		&l.CreatedAt, &l.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return l, err
}

func (r *CoreRepo) GetAllLibraries(ctx context.Context) ([]*LibraryModel, error) {
	stmt := ResolveStmt(r.db, r.stmtGetLibraries)
	rows, err := stmt.QueryContext(ctx)
	if err != nil {
		return nil, err
	}
	defer func(rows *sql.Rows) {
		_ = rows.Close()
	}(rows)

	var libs []*LibraryModel
	for rows.Next() {
		l := &LibraryModel{}
		err := rows.Scan(
			&l.ID, &l.Name, &l.Path, &l.LastScanAt, &l.FullScanInProgress,
			&l.TotalSongs, &l.TotalAlbums, &l.TotalArtists, &l.TotalSize, &l.TotalDuration,
			&l.CreatedAt, &l.UpdatedAt,
		)
		if err != nil {
			return nil, err
		}
		libs = append(libs, l)
	}
	return libs, nil
}

// --- Folder Methods ---

func (r *CoreRepo) scanFolder(row Scannable) (*FolderModel, error) {
	f := &FolderModel{}
	err := row.Scan(&f.ID, &f.LibraryID, &f.ParentID, &f.Name, &f.NumAudioFiles, &f.ModifiedAt, &f.CreatedAt)
	return f, err
}

func (r *CoreRepo) GetFolder(ctx context.Context, id string) (*FolderModel, error) {
	stmt := ResolveStmt(r.db, r.stmtGetFolder)
	f, err := r.scanFolder(stmt.QueryRowContext(ctx, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return f, err
}

func (r *CoreRepo) GetFoldersByParent(ctx context.Context, parentID string) ([]*FolderModel, error) {
	stmt := ResolveStmt(r.db, r.stmtGetFoldersByParent)
	rows, err := stmt.QueryContext(ctx, parentID)
	if err != nil {
		return nil, err
	}
	defer func(rows *sql.Rows) {
		_ = rows.Close()
	}(rows)

	var folders []*FolderModel
	for rows.Next() {
		f, err := r.scanFolder(rows)
		if err != nil {
			return nil, err
		}
		folders = append(folders, f)
	}
	return folders, nil
}

func (r *CoreRepo) GetRootFolders(ctx context.Context, libraryID int) ([]*FolderModel, error) {
	stmt := ResolveStmt(r.db, r.stmtGetRootFolders)
	rows, err := stmt.QueryContext(ctx, libraryID)
	if err != nil {
		return nil, err
	}
	defer func(rows *sql.Rows) {
		_ = rows.Close()
	}(rows)

	var folders []*FolderModel
	for rows.Next() {
		f, err := r.scanFolder(rows)
		if err != nil {
			return nil, err
		}
		folders = append(folders, f)
	}
	return folders, nil
}

func (r *CoreRepo) CreateFolder(ctx context.Context, f *FolderModel) error {
	stmt := ResolveStmt(r.db, r.stmtCreateFolder)
	if f.CreatedAt.IsZero() {
		f.CreatedAt = time.Now()
	}
	if f.ModifiedAt.IsZero() {
		f.ModifiedAt = time.Now()
	}
	_, err := stmt.ExecContext(ctx, f.ID, f.LibraryID, f.ParentID, f.Name, f.NumAudioFiles, f.ModifiedAt, f.CreatedAt)
	return err
}

func (r *CoreRepo) UpdateFolder(ctx context.Context, id string, numFiles int) error {
	stmt := ResolveStmt(r.db, r.stmtUpdateFolder)
	_, err := stmt.ExecContext(ctx, numFiles, time.Now(), id)
	return err
}

func (r *CoreRepo) DeleteFolder(ctx context.Context, id string) error {
	stmt := ResolveStmt(r.db, r.stmtDeleteFolder)
	_, err := stmt.ExecContext(ctx, id)
	return err
}
