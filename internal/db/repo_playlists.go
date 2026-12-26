package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"
)

const (
	playlistCols = `p.id, p.owner_id, u.user_name, p.name, p.comment, p.public, p.path, p.sync, p.source_path, p.duration, p.song_count, p.size, p.created_at, p.updated_at`

	queryGetPlaylist = `
		SELECT ` + playlistCols + `
		FROM playlist p
		JOIN user u ON u.id = p.owner_id
		WHERE p.id = ?`

	queryGetPlaylists = `
		SELECT ` + playlistCols + `
		FROM playlist p
		JOIN user u ON u.id = p.owner_id
		ORDER BY p.name ASC`

	queryGetPlaylistsByUser = `
		SELECT ` + playlistCols + `
		FROM playlist p
		JOIN user u ON u.id = p.owner_id
		WHERE p.owner_id = ?
		ORDER BY p.name ASC`

	queryCreatePlaylist = `
		INSERT INTO playlist (
			id, owner_id, name, comment, public, path, sync, source_path,
			duration, song_count, size, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`

	queryUpdatePlaylist = `
		UPDATE playlist SET
			name = ?, comment = ?, public = ?, updated_at = ?,
			duration = (SELECT IFNULL(SUM(m.duration), 0) FROM playlist_tracks pt JOIN media_file m ON m.id = pt.media_file_id WHERE pt.playlist_id = ?),
			song_count = (SELECT COUNT(*) FROM playlist_tracks WHERE playlist_id = ?),
			size = (SELECT IFNULL(SUM(m.size), 0) FROM playlist_tracks pt JOIN media_file m ON m.id = pt.media_file_id WHERE pt.playlist_id = ?)
		WHERE id = ?`

	// stats-only update for track-list mutations.
	queryUpdatePlaylistStats = `
		UPDATE playlist SET
			updated_at = ?,
			duration = (SELECT IFNULL(SUM(m.duration), 0) FROM playlist_tracks pt JOIN media_file m ON m.id = pt.media_file_id WHERE pt.playlist_id = ?),
			song_count = (SELECT COUNT(*) FROM playlist_tracks WHERE playlist_id = ?),
			size = (SELECT IFNULL(SUM(m.size), 0) FROM playlist_tracks pt JOIN media_file m ON m.id = pt.media_file_id WHERE pt.playlist_id = ?)
		WHERE id = ?`

	queryDeletePlaylist = `DELETE FROM playlist WHERE id = ?`

	queryAddPlaylistTrack    = `INSERT INTO playlist_tracks (id, playlist_id, media_file_id) VALUES (?, ?, ?)`
	queryClearPlaylistTracks = `DELETE FROM playlist_tracks WHERE playlist_id = ?`
	queryGetPlaylistTracks   = `
		SELECT 
			t.id, t.library_id, t.folder_id, t.path, t.size, t.suffix, t.birth_time,
			t.duration, t.bit_rate, t.sample_rate, t.channels, t.bit_depth, t.bpm,
			t.rg_album_gain, t.rg_album_peak, t.rg_track_gain, t.rg_track_peak, t.rg_base_gain, t.rg_fallback_gain,
			t.title, t.album, t.artist, t.artist_id, t.album_artist, t.album_id, t.genre, t.year,
			t.genres_json, t.artists_json, t.album_artists_json, t.contributors_json, t.moods_json, t.isrc_json,
			t.track_number, t.disc_number, t.order_title, t.sort_title, t.sort_name, t.comment,
			t.mbz_recording_id, t.mbz_track_id, t.explicit_status,
			t.display_artist, t.display_album_artist, t.display_composer,
			t.created_at, t.updated_at, t.played_at,
			IFNULL(lib.path, ''),
			IFNULL(s.rating, 0), s.starred_at
		FROM media_file t
		JOIN playlist_tracks pt ON pt.media_file_id = t.id
		LEFT JOIN library lib ON lib.id = t.library_id
		LEFT JOIN track_stats s ON s.media_file_id = t.id AND s.user_id = ?
		WHERE pt.playlist_id = ? AND t.library_id` + userLibAccess + `
		ORDER BY pt.id`
)

type PlaylistRepo struct {
	db DBExecutor

	stmtGetPlaylist         *sql.Stmt
	stmtGetPlaylists        *sql.Stmt
	stmtGetPlaylistsByUser  *sql.Stmt
	stmtCreatePlaylist      *sql.Stmt
	stmtDeletePlaylist      *sql.Stmt
	stmtClearPlaylistTracks *sql.Stmt
	stmtAddPlaylistTrack    *sql.Stmt
	stmtGetPlaylistTracks   *sql.Stmt
}

func NewPlaylistRepo(db DBExecutor) (*PlaylistRepo, error) {
	r := &PlaylistRepo{db: db}
	var err error

	stmts := []struct {
		ptr **sql.Stmt
		sql string
	}{
		{&r.stmtGetPlaylist, queryGetPlaylist},
		{&r.stmtGetPlaylists, queryGetPlaylists},
		{&r.stmtGetPlaylistsByUser, queryGetPlaylistsByUser},
		{&r.stmtCreatePlaylist, queryCreatePlaylist},
		{&r.stmtDeletePlaylist, queryDeletePlaylist},
		{&r.stmtClearPlaylistTracks, queryClearPlaylistTracks},
		{&r.stmtAddPlaylistTrack, queryAddPlaylistTrack},
		{&r.stmtGetPlaylistTracks, queryGetPlaylistTracks},
	}

	for _, s := range stmts {
		if *s.ptr, err = db.PrepareContext(context.Background(), s.sql); err != nil {
			return nil, fmt.Errorf("prepare playlist statement (%s): %w", s.sql, err)
		}
	}

	return r, nil
}

func (r *PlaylistRepo) Copy(db DBExecutor) *PlaylistRepo {
	return &PlaylistRepo{
		db:              db,
		stmtGetPlaylist: r.stmtGetPlaylist, stmtGetPlaylists: r.stmtGetPlaylists,
		stmtGetPlaylistsByUser: r.stmtGetPlaylistsByUser, stmtCreatePlaylist: r.stmtCreatePlaylist,
		stmtDeletePlaylist: r.stmtDeletePlaylist, stmtClearPlaylistTracks: r.stmtClearPlaylistTracks,
		stmtAddPlaylistTrack: r.stmtAddPlaylistTrack, stmtGetPlaylistTracks: r.stmtGetPlaylistTracks,
	}
}

func (r *PlaylistRepo) scanPlaylist(row Scannable) (*PlaylistModel, error) {
	p := &PlaylistModel{}
	err := row.Scan(
		&p.ID, &p.OwnerID, &p.OwnerName, &p.Name, &p.Comment, &p.Public, &p.Path, &p.Sync, &p.SourcePath,
		&p.Duration, &p.SongCount, &p.Size, &p.CreatedAt, &p.UpdatedAt,
	)
	return p, err
}

func (r *PlaylistRepo) GetPlaylist(ctx context.Context, id string) (*PlaylistModel, error) {
	stmt := ResolveStmt(r.db, r.stmtGetPlaylist)
	p, err := r.scanPlaylist(stmt.QueryRowContext(ctx, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return p, err
}

func (r *PlaylistRepo) GetPlaylists(ctx context.Context) ([]*PlaylistModel, error) {
	stmt := ResolveStmt(r.db, r.stmtGetPlaylists)
	rows, err := stmt.QueryContext(ctx)
	if err != nil {
		return nil, err
	}
	defer func(rows *sql.Rows) {
		_ = rows.Close()
	}(rows)

	var playlists []*PlaylistModel
	for rows.Next() {
		p, err := r.scanPlaylist(rows)
		if err != nil {
			return nil, err
		}
		playlists = append(playlists, p)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return playlists, nil
}

func (r *PlaylistRepo) GetPlaylistsByUser(ctx context.Context, ownerID string) ([]*PlaylistModel, error) {
	stmt := ResolveStmt(r.db, r.stmtGetPlaylistsByUser)
	rows, err := stmt.QueryContext(ctx, ownerID)
	if err != nil {
		return nil, err
	}
	defer func(rows *sql.Rows) {
		_ = rows.Close()
	}(rows)

	var playlists []*PlaylistModel
	for rows.Next() {
		p, err := r.scanPlaylist(rows)
		if err != nil {
			return nil, err
		}
		playlists = append(playlists, p)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return playlists, nil
}

func (r *PlaylistRepo) withTx(ctx context.Context, fn func(exec DBExecutor) error) error {
	return withTx(ctx, r.db, fn)
}

func (r *PlaylistRepo) CreatePlaylist(ctx context.Context, p *PlaylistModel, trackIDs []string) error {
	return r.withTx(ctx, func(exec DBExecutor) error {
		stmtCreate := ResolveStmt(exec, r.stmtCreatePlaylist)
		stmtAdd := ResolveStmt(exec, r.stmtAddPlaylistTrack)

		now := time.Now()
		_, err := stmtCreate.ExecContext(ctx,
			p.ID, p.OwnerID, p.Name, p.Comment, p.Public, p.Path, p.Sync, p.SourcePath,
			p.Duration, len(trackIDs), p.Size, now, now,
		)
		if err != nil {
			return err
		}

		for i, trackID := range trackIDs {
			_, err = stmtAdd.ExecContext(ctx, i, p.ID, trackID)
			if err != nil {
				return err
			}
		}

		if len(trackIDs) > 0 {
			if _, err := exec.ExecContext(ctx, queryUpdatePlaylistStats, now, p.ID, p.ID, p.ID, p.ID); err != nil {
				return err
			}
		}

		return nil
	})
}

func (r *PlaylistRepo) UpdatePlaylistTracks(ctx context.Context, playlistID string, trackIDs []string) error {
	return r.withTx(ctx, func(exec DBExecutor) error {
		stmtClear := ResolveStmt(exec, r.stmtClearPlaylistTracks)
		stmtAdd := ResolveStmt(exec, r.stmtAddPlaylistTrack)

		if _, err := stmtClear.ExecContext(ctx, playlistID); err != nil {
			return err
		}

		for i, trackID := range trackIDs {
			if _, err := stmtAdd.ExecContext(ctx, i, playlistID, trackID); err != nil {
				return err
			}
		}

		_, err := exec.ExecContext(ctx, queryUpdatePlaylistStats, time.Now(), playlistID, playlistID, playlistID, playlistID)
		return err
	})
}

// AppendPlaylistTracks appends trackIDs to the end of a playlist without clearing and re-inserting existing tracks.
func (r *PlaylistRepo) AppendPlaylistTracks(ctx context.Context, playlistID string, trackIDs []string) error {
	if len(trackIDs) == 0 {
		return nil
	}
	return r.withTx(ctx, func(exec DBExecutor) error {
		var maxPos int
		if err := exec.QueryRowContext(ctx,
			`SELECT COALESCE(MAX(id), -1) FROM playlist_tracks WHERE playlist_id = ?`, playlistID,
		).Scan(&maxPos); err != nil {
			return err
		}

		stmtAdd := ResolveStmt(exec, r.stmtAddPlaylistTrack)
		for i, trackID := range trackIDs {
			if _, err := stmtAdd.ExecContext(ctx, maxPos+1+i, playlistID, trackID); err != nil {
				return err
			}
		}

		_, err := exec.ExecContext(ctx, queryUpdatePlaylistStats, time.Now(), playlistID, playlistID, playlistID, playlistID)
		return err
	})
}

func (r *PlaylistRepo) UpdatePlaylistMetadata(ctx context.Context, id, name, comment string, public bool) error {
	_, err := r.db.ExecContext(ctx, queryUpdatePlaylist, name, comment, public, time.Now(), id, id, id, id)
	return err
}

func (r *PlaylistRepo) DeletePlaylist(ctx context.Context, id string) error {
	stmt := ResolveStmt(r.db, r.stmtDeletePlaylist)
	_, err := stmt.ExecContext(ctx, id)
	return err
}

func (r *PlaylistRepo) GetPlaylistTracks(ctx context.Context, userID, playlistID string) ([]*TrackModel, error) {
	stmt := ResolveStmt(r.db, r.stmtGetPlaylistTracks)
	rows, err := stmt.QueryContext(ctx, userID, playlistID, userID)
	if err != nil {
		return nil, err
	}
	defer func(rows *sql.Rows) {
		_ = rows.Close()
	}(rows)

	var tracks []*TrackModel
	for rows.Next() {
		t := &TrackModel{}
		err := rows.Scan(
			&t.ID, &t.LibraryID, &t.FolderID, &t.Path, &t.Size, &t.Suffix, &t.BirthTime,
			&t.Duration, &t.BitRate, &t.SampleRate, &t.Channels, &t.BitDepth, &t.BPM,
			&t.RGAlbumGain, &t.RGAlbumPeak, &t.RGTrackGain, &t.RGTrackPeak, &t.RGBaseGain, &t.RGFallbackGain,
			&t.Title, &t.Album, &t.Artist, &t.ArtistID, &t.AlbumArtist, &t.AlbumID, &t.Genre, &t.Year,
			&t.GenresJSON, &t.ArtistsJSON, &t.AlbumArtistsJSON, &t.ContributorsJSON, &t.MoodsJSON, &t.ISRCJSON,
			&t.TrackNumber, &t.DiscNumber, &t.OrderTitle, &t.SortTitle, &t.SortName, &t.Comment,
			&t.MusicBrainzRecordingID, &t.MusicBrainzTrackID, &t.ExplicitStatus,
			&t.DisplayArtist, &t.DisplayAlbumArtist, &t.DisplayComposer,
			&t.CreatedAt, &t.UpdatedAt, &t.PlayedAt,
			&t.LibraryPath,
			&t.UserRating, &t.StarredAt,
		)
		if err != nil {
			return nil, err
		}
		tracks = append(tracks, t)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return tracks, nil
}

// GetPlaylistBySourcePath fetches a scanner-synced playlist by its filesystem source_path.
func (r *PlaylistRepo) GetPlaylistBySourcePath(ctx context.Context, sourcePath string) (*PlaylistModel, error) {
	p, err := r.scanPlaylist(r.db.QueryRowContext(ctx,
		`SELECT `+playlistCols+`
		 FROM playlist p
		 JOIN user u ON u.id = p.owner_id
		 WHERE p.source_path = ?`,
		sourcePath,
	))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return p, err
}

// ListSyncedPlaylists returns all playlists that were synced from filesystem .m3u/.m3u8 files.
func (r *PlaylistRepo) ListSyncedPlaylists(ctx context.Context) ([]*PlaylistModel, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT `+playlistCols+`
		 FROM playlist p
		 JOIN user u ON u.id = p.owner_id
		 WHERE p.source_path IS NOT NULL
		 ORDER BY p.source_path ASC`,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var playlists []*PlaylistModel
	for rows.Next() {
		p, err := r.scanPlaylist(rows)
		if err != nil {
			return nil, err
		}
		playlists = append(playlists, p)
	}
	return playlists, rows.Err()
}

// UpsertSyncedPlaylist creates or updates a scanner-synced playlist identified by sourcePath.
// It never modifies user-created playlists (where source_path IS NULL).
func (r *PlaylistRepo) UpsertSyncedPlaylist(ctx context.Context, newID, ownerID, name, comment, sourcePath string, public bool, trackIDs []string) (*PlaylistModel, error) {
	existing, err := r.GetPlaylistBySourcePath(ctx, sourcePath)
	if err != nil {
		return nil, err
	}
	if existing == nil {
		p := &PlaylistModel{
			ID:         newID,
			OwnerID:    ownerID,
			Name:       name,
			Comment:    comment,
			Public:     public,
			Path:       sourcePath,
			Sync:       true,
			SourcePath: sql.NullString{String: sourcePath, Valid: true},
		}
		if err := r.CreatePlaylist(ctx, p, trackIDs); err != nil {
			return nil, err
		}
		return r.GetPlaylist(ctx, newID)
	}

	if err := r.UpdatePlaylistTracks(ctx, existing.ID, trackIDs); err != nil {
		return nil, err
	}
	if err := r.UpdatePlaylistMetadata(ctx, existing.ID, name, comment, existing.Public); err != nil {
		return nil, err
	}
	return r.GetPlaylist(ctx, existing.ID)
}

// DeleteSyncedPlaylistsMissing deletes scanner-synced playlists whose source_path lies under
// rootDir and is absent from keepPaths. User-created playlists (source_path IS NULL) are never touched.
func (r *PlaylistRepo) DeleteSyncedPlaylistsMissing(ctx context.Context, rootDir string, keepPaths map[string]bool) (int, error) {
	synced, err := r.ListSyncedPlaylists(ctx)
	if err != nil {
		return 0, err
	}
	cleanRoot := filepath.Clean(rootDir)
	deleted := 0
	for _, p := range synced {
		if !p.SourcePath.Valid || p.SourcePath.String == "" {
			continue
		}
		sp := filepath.Clean(p.SourcePath.String)
		rel, relErr := filepath.Rel(cleanRoot, sp)
		if relErr != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			continue
		}
		if keepPaths[sp] || keepPaths[p.SourcePath.String] {
			continue
		}
		if err := r.DeletePlaylist(ctx, p.ID); err != nil {
			return deleted, err
		}
		deleted++
	}
	return deleted, nil
}

// Playlist collaborator role constants.
const (
	PlaylistRoleViewer = "viewer"
	PlaylistRoleEditor = "editor"
)

// NormalizePlaylistRole validates and normalizes a collaborator role.
// An empty string defaults to PlaylistRoleViewer.
func NormalizePlaylistRole(role string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(role)) {
	case "", PlaylistRoleViewer:
		return PlaylistRoleViewer, nil
	case PlaylistRoleEditor:
		return PlaylistRoleEditor, nil
	default:
		return "", fmt.Errorf("invalid playlist role %q (want %q or %q)", role, PlaylistRoleViewer, PlaylistRoleEditor)
	}
}

// PlaylistCollaborator represents a user explicitly granted access to a playlist along with their role.
type PlaylistCollaborator struct {
	UserID   string `json:"userId,omitempty"`
	Username string `json:"username"`
	Role     string `json:"role"`
}

// GetAllowedUsers returns the sorted usernames explicitly granted access to playlistID.
func (r *PlaylistRepo) GetAllowedUsers(ctx context.Context, playlistID string) ([]string, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT u.user_name
		 FROM playlist_allowed_user pau
		 JOIN user u ON u.id = pau.user_id
		 WHERE pau.playlist_id = ?
		 ORDER BY u.user_name ASC`,
		playlistID,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var users []string
	for rows.Next() {
		var uname string
		if err := rows.Scan(&uname); err != nil {
			return nil, err
		}
		users = append(users, uname)
	}
	return users, rows.Err()
}

// GetAllowedUsersMap batch-fetches allowed usernames keyed by playlist_id.
func (r *PlaylistRepo) GetAllowedUsersMap(ctx context.Context, playlistIDs []string) (map[string][]string, error) {
	unique := dedupeStrings(playlistIDs)
	out := make(map[string][]string, len(unique))
	if len(unique) == 0 {
		return out, nil
	}
	for start := 0; start < len(unique); start += idBatchSize {
		end := min(start+idBatchSize, len(unique))
		chunk := unique[start:end]
		placeholders := strings.Repeat("?,", len(chunk)-1) + "?"
		args := make([]any, len(chunk))
		for i, id := range chunk {
			args[i] = id
		}
		rows, err := r.db.QueryContext(ctx,
			`SELECT pau.playlist_id, u.user_name
			 FROM playlist_allowed_user pau
			 JOIN user u ON u.id = pau.user_id
			 WHERE pau.playlist_id IN (`+placeholders+`)
			 ORDER BY u.user_name ASC`,
			args...,
		)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var pid, uname string
			if err := rows.Scan(&pid, &uname); err != nil {
				_ = rows.Close()
				return nil, err
			}
			out[pid] = append(out[pid], uname)
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return nil, err
		}
		_ = rows.Close()
	}
	return out, nil
}

// IsAllowedUser reports whether userID has been explicitly shared playlistID.
func (r *PlaylistRepo) IsAllowedUser(ctx context.Context, playlistID, userID string) (bool, error) {
	var one int
	err := r.db.QueryRowContext(ctx,
		`SELECT 1 FROM playlist_allowed_user WHERE playlist_id = ? AND user_id = ?`,
		playlistID, userID,
	).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

// GetAllowedPlaylistIDsForUser returns the set of playlist IDs explicitly shared with userID.
func (r *PlaylistRepo) GetAllowedPlaylistIDsForUser(ctx context.Context, userID string) (map[string]bool, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT playlist_id FROM playlist_allowed_user WHERE user_id = ?`,
		userID,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	out := make(map[string]bool)
	for rows.Next() {
		var pid string
		if err := rows.Scan(&pid); err != nil {
			return nil, err
		}
		out[pid] = true
	}
	return out, rows.Err()
}

// AddAllowedUser grants userID read/play access to playlistID (idempotent).
func (r *PlaylistRepo) AddAllowedUser(ctx context.Context, playlistID, userID string) error {
	_, err := r.db.ExecContext(ctx,
		`INSERT INTO playlist_allowed_user (playlist_id, user_id)
		 VALUES (?, ?)
		 ON CONFLICT (playlist_id, user_id) DO NOTHING`,
		playlistID, userID,
	)
	return err
}

// RemoveAllowedUser revokes userID's explicit access to playlistID.
func (r *PlaylistRepo) RemoveAllowedUser(ctx context.Context, playlistID, userID string) error {
	_, err := r.db.ExecContext(ctx,
		`DELETE FROM playlist_allowed_user WHERE playlist_id = ? AND user_id = ?`,
		playlistID, userID,
	)
	return err
}

// SetAllowedUsers replaces the entire allowed-user list for playlistID.
func (r *PlaylistRepo) SetAllowedUsers(ctx context.Context, playlistID string, userIDs []string) error {
	return r.withTx(ctx, func(exec DBExecutor) error {
		if _, err := exec.ExecContext(ctx, `DELETE FROM playlist_allowed_user WHERE playlist_id = ?`, playlistID); err != nil {
			return err
		}
		for _, uid := range userIDs {
			if _, err := exec.ExecContext(ctx,
				`INSERT INTO playlist_allowed_user (playlist_id, user_id, role)
				 VALUES (?, ?, ?)
				 ON CONFLICT (playlist_id, user_id) DO NOTHING`,
				playlistID, uid, PlaylistRoleViewer,
			); err != nil {
				return err
			}
		}
		return nil
	})
}

// GetAllowedUserRole returns the explicit collaborator role ("viewer" or "editor")
// for userID on playlistID. Returns ("", false, nil) if userID is not in playlist_allowed_user.
func (r *PlaylistRepo) GetAllowedUserRole(ctx context.Context, playlistID, userID string) (string, bool, error) {
	var role string
	err := r.db.QueryRowContext(ctx,
		`SELECT role FROM playlist_allowed_user WHERE playlist_id = ? AND user_id = ?`,
		playlistID, userID,
	).Scan(&role)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	if role == "" {
		role = PlaylistRoleViewer
	}
	return role, true, nil
}

// GetCollaborators returns all explicitly shared users for playlistID with their roles,
// ordered by username ascending.
func (r *PlaylistRepo) GetCollaborators(ctx context.Context, playlistID string) ([]PlaylistCollaborator, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT pau.user_id, u.user_name, pau.role
		 FROM playlist_allowed_user pau
		 JOIN user u ON u.id = pau.user_id
		 WHERE pau.playlist_id = ?
		 ORDER BY u.user_name ASC`,
		playlistID,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var out []PlaylistCollaborator
	for rows.Next() {
		var c PlaylistCollaborator
		if err := rows.Scan(&c.UserID, &c.Username, &c.Role); err != nil {
			return nil, err
		}
		if c.Role == "" {
			c.Role = PlaylistRoleViewer
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// AddAllowedUserWithRole grants userID access to playlistID with the given role ("viewer" or "editor").
// If userID already has access, their role is updated to role.
func (r *PlaylistRepo) AddAllowedUserWithRole(ctx context.Context, playlistID, userID, role string) error {
	normRole, err := NormalizePlaylistRole(role)
	if err != nil {
		return err
	}
	_, err = r.db.ExecContext(ctx,
		`INSERT INTO playlist_allowed_user (playlist_id, user_id, role)
		 VALUES (?, ?, ?)
		 ON CONFLICT (playlist_id, user_id) DO UPDATE SET role = excluded.role`,
		playlistID, userID, normRole,
	)
	return err
}

// SetCollaborators replaces the entire collaborator list (with roles) for playlistID.
func (r *PlaylistRepo) SetCollaborators(ctx context.Context, playlistID string, collaborators []PlaylistCollaborator) error {
	normalized := make([]PlaylistCollaborator, 0, len(collaborators))
	for _, c := range collaborators {
		if c.UserID == "" {
			continue
		}
		normRole, err := NormalizePlaylistRole(c.Role)
		if err != nil {
			return err
		}
		normalized = append(normalized, PlaylistCollaborator{
			UserID: c.UserID,
			Role:   normRole,
		})
	}
	return r.withTx(ctx, func(exec DBExecutor) error {
		if _, err := exec.ExecContext(ctx, `DELETE FROM playlist_allowed_user WHERE playlist_id = ?`, playlistID); err != nil {
			return err
		}
		for _, c := range normalized {
			if _, err := exec.ExecContext(ctx,
				`INSERT INTO playlist_allowed_user (playlist_id, user_id, role)
				 VALUES (?, ?, ?)
				 ON CONFLICT (playlist_id, user_id) DO UPDATE SET role = excluded.role`,
				playlistID, c.UserID, c.Role,
			); err != nil {
				return err
			}
		}
		return nil
	})
}

// CanEditPlaylist reports whether userID is allowed to modify tracks in playlistID:
// true if userID is the playlist's owner or has an explicit "editor" role in playlist_allowed_user.
func (r *PlaylistRepo) CanEditPlaylist(ctx context.Context, playlistID, userID string) (bool, error) {
	if playlistID == "" || userID == "" {
		return false, nil
	}
	var one int
	err := r.db.QueryRowContext(ctx,
		`SELECT 1
		 FROM playlist p
		 WHERE p.id = ?
		   AND (
		     p.owner_id = ?
		     OR EXISTS (
		       SELECT 1
		       FROM playlist_allowed_user pau
		       WHERE pau.playlist_id = p.id
		         AND pau.user_id = ?
		         AND pau.role = ?
		     )
		   )`,
		playlistID, userID, userID, PlaylistRoleEditor,
	).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

// IsSmartPlaylistAllowedUser reports whether userID has been explicitly shared smartPlaylistID.
func (r *PlaylistRepo) IsSmartPlaylistAllowedUser(ctx context.Context, smartPlaylistID, userID string) (bool, error) {
	var one int
	err := r.db.QueryRowContext(ctx,
		`SELECT 1 FROM smart_playlist_allowed_user WHERE smart_playlist_id = ? AND user_id = ?`,
		smartPlaylistID, userID,
	).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

// GetAllowedSmartPlaylistIDsForUser returns the set of smart playlist IDs explicitly shared with userID.
func (r *PlaylistRepo) GetAllowedSmartPlaylistIDsForUser(ctx context.Context, userID string) (map[string]bool, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT smart_playlist_id FROM smart_playlist_allowed_user WHERE user_id = ?`,
		userID,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	out := make(map[string]bool)
	for rows.Next() {
		var spID string
		if err := rows.Scan(&spID); err != nil {
			return nil, err
		}
		out[spID] = true
	}
	return out, rows.Err()
}

// GetSmartPlaylistAllowedUsers returns the sorted usernames explicitly granted access to smartPlaylistID.
func (r *PlaylistRepo) GetSmartPlaylistAllowedUsers(ctx context.Context, smartPlaylistID string) ([]string, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT u.user_name
		 FROM smart_playlist_allowed_user spau
		 JOIN user u ON u.id = spau.user_id
		 WHERE spau.smart_playlist_id = ?
		 ORDER BY u.user_name ASC`,
		smartPlaylistID,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var users []string
	for rows.Next() {
		var uname string
		if err := rows.Scan(&uname); err != nil {
			return nil, err
		}
		users = append(users, uname)
	}
	return users, rows.Err()
}

// GetSmartPlaylistCollaborators returns all explicitly shared users for smartPlaylistID with their roles.
func (r *PlaylistRepo) GetSmartPlaylistCollaborators(ctx context.Context, smartPlaylistID string) ([]PlaylistCollaborator, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT spau.user_id, u.user_name, spau.role
		 FROM smart_playlist_allowed_user spau
		 JOIN user u ON u.id = spau.user_id
		 WHERE spau.smart_playlist_id = ?
		 ORDER BY u.user_name ASC`,
		smartPlaylistID,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var out []PlaylistCollaborator
	for rows.Next() {
		var c PlaylistCollaborator
		if err := rows.Scan(&c.UserID, &c.Username, &c.Role); err != nil {
			return nil, err
		}
		if c.Role == "" {
			c.Role = PlaylistRoleViewer
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// AddSmartPlaylistAllowedUserWithRole grants userID access to smartPlaylistID with the given role.
func (r *PlaylistRepo) AddSmartPlaylistAllowedUserWithRole(ctx context.Context, smartPlaylistID, userID, role string) error {
	normRole, err := NormalizePlaylistRole(role)
	if err != nil {
		return err
	}
	_, err = r.db.ExecContext(ctx,
		`INSERT INTO smart_playlist_allowed_user (smart_playlist_id, user_id, role)
		 VALUES (?, ?, ?)
		 ON CONFLICT (smart_playlist_id, user_id) DO UPDATE SET role = excluded.role`,
		smartPlaylistID, userID, normRole,
	)
	return err
}

// RemoveSmartPlaylistAllowedUser revokes userID's explicit access to smartPlaylistID.
func (r *PlaylistRepo) RemoveSmartPlaylistAllowedUser(ctx context.Context, smartPlaylistID, userID string) error {
	_, err := r.db.ExecContext(ctx,
		`DELETE FROM smart_playlist_allowed_user WHERE smart_playlist_id = ? AND user_id = ?`,
		smartPlaylistID, userID,
	)
	return err
}

// SetSmartPlaylistCollaborators replaces the entire collaborator list for smartPlaylistID.
func (r *PlaylistRepo) SetSmartPlaylistCollaborators(ctx context.Context, smartPlaylistID string, collaborators []PlaylistCollaborator) error {
	normalized := make([]PlaylistCollaborator, 0, len(collaborators))
	for _, c := range collaborators {
		if c.UserID == "" {
			continue
		}
		normRole, err := NormalizePlaylistRole(c.Role)
		if err != nil {
			return err
		}
		normalized = append(normalized, PlaylistCollaborator{
			UserID: c.UserID,
			Role:   normRole,
		})
	}
	return r.withTx(ctx, func(exec DBExecutor) error {
		if _, err := exec.ExecContext(ctx, `DELETE FROM smart_playlist_allowed_user WHERE smart_playlist_id = ?`, smartPlaylistID); err != nil {
			return err
		}
		for _, c := range normalized {
			if _, err := exec.ExecContext(ctx,
				`INSERT INTO smart_playlist_allowed_user (smart_playlist_id, user_id, role)
				 VALUES (?, ?, ?)
				 ON CONFLICT (smart_playlist_id, user_id) DO UPDATE SET role = excluded.role`,
				smartPlaylistID, c.UserID, c.Role,
			); err != nil {
				return err
			}
		}
		return nil
	})
}
