package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sync/atomic"
	"time"
)

const (
	userCols = `id, user_name, name, email, password, ldap_authenticated, last_login_at, last_access_at,
		role_admin, role_settings, role_stream, role_jukebox, role_download, role_upload, role_playlist,
		role_cover_art, role_comment, role_podcast, role_share, role_video_conversion, 
		max_bit_rate, avatar_last_changed, created_at, updated_at`

	queryGetUser           = "SELECT " + userCols + " FROM user WHERE id = ?"
	queryGetUserByUsername = "SELECT " + userCols + " FROM user WHERE user_name = ?"
	queryGetUsers          = "SELECT " + userCols + " FROM user ORDER BY user_name ASC"
	queryCreateUser        = `
		INSERT INTO user (
			id, user_name, name, email, password, ldap_authenticated, 
			role_admin, role_settings, role_stream, role_jukebox, role_download, role_upload, role_playlist,
			role_cover_art, role_comment, role_podcast, role_share, role_video_conversion, 
			max_bit_rate, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`
	queryUpdateUser = `
		UPDATE user SET
			user_name = ?, name = ?, email = ?, password = ?, ldap_authenticated = ?,
			role_admin = ?, role_settings = ?, role_stream = ?, role_jukebox = ?, role_download = ?, role_upload = ?,
			role_playlist = ?, role_cover_art = ?, role_comment = ?, role_podcast = ?, role_share = ?, role_video_conversion = ?,
			max_bit_rate = ?, updated_at = ?
		WHERE id = ?`
	queryDeleteUser          = `DELETE FROM user WHERE id = ?`
	queryUpdateUserLastLogin = `UPDATE user SET last_login_at = ?, last_access_at = ? WHERE id = ?`

	querySetUserProp        = `INSERT OR REPLACE INTO user_props (user_id, key, value) VALUES (?, ?, ?)`
	queryGetUserProp        = `SELECT value FROM user_props WHERE user_id = ? AND key = ?`
	queryDeleteUserProp     = `DELETE FROM user_props WHERE user_id = ? AND key = ?`
	queryGetAllUserProps    = `SELECT key, value FROM user_props WHERE user_id = ?`
	queryFindUserPropsByKey = `SELECT user_id, value FROM user_props WHERE key = ?`

	queryGrantLibraryAccess        = `INSERT OR IGNORE INTO user_library_access (user_id, library_id) VALUES (?, ?)`
	queryRevokeLibraryAccess       = `DELETE FROM user_library_access WHERE user_id = ? AND library_id = ?`
	queryRevokeAllLibraryAccess    = `DELETE FROM user_library_access WHERE user_id = ?`
	queryRevokeLibraryForAllExcept = `DELETE FROM user_library_access WHERE library_id = ? AND user_id <> ?`
	queryCountLibraryAccess        = `SELECT COUNT(*) FROM user_library_access WHERE library_id = ?`
	queryGetUserLibraryAccess      = `SELECT library_id FROM user_library_access WHERE user_id = ?`

	apiKeyCols                = `id, user_id, name, api_key_hash, key_prefix, scopes, created_at, expires_at, last_used_at, last_used_ip`
	queryCreateAPIKey         = `INSERT INTO user_api_key (id, user_id, name, api_key_hash, key_prefix, scopes, created_at, expires_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`
	queryGetAPIKeyByHash      = `SELECT ` + apiKeyCols + ` FROM user_api_key WHERE api_key_hash = ?`
	queryGetAPIKeysByUserID   = `SELECT ` + apiKeyCols + ` FROM user_api_key WHERE user_id = ?`
	queryDeleteAPIKey         = `DELETE FROM user_api_key WHERE id = ?`
	queryUpdateAPIKeyLastUsed = `UPDATE user_api_key SET last_used_at = ?, last_used_ip = ? WHERE id = ?`
)

type UserRepo struct {
	db DBExecutor

	libAccessGen *atomic.Uint64

	stmtGetUser             *sql.Stmt
	stmtGetUserByUsername   *sql.Stmt
	stmtGetUsers            *sql.Stmt
	stmtCreateUser          *sql.Stmt
	stmtUpdateUser          *sql.Stmt
	stmtDeleteUser          *sql.Stmt
	stmtUpdateUserLastLogin *sql.Stmt

	stmtSetUserProp        *sql.Stmt
	stmtGetUserProp        *sql.Stmt
	stmtDeleteUserProp     *sql.Stmt
	stmtGetAllUserProps    *sql.Stmt
	stmtFindUserPropsByKey *sql.Stmt

	stmtGrantLibraryAccess   *sql.Stmt
	stmtRevokeLibraryAccess  *sql.Stmt
	stmtGetUserLibraryAccess *sql.Stmt

	stmtCreateAPIKey         *sql.Stmt
	stmtGetAPIKeyByHash      *sql.Stmt
	stmtGetAPIKeysByUID      *sql.Stmt
	stmtDeleteAPIKey         *sql.Stmt
	stmtUpdateAPIKeyLastUsed *sql.Stmt
}

func NewUserRepo(db DBExecutor) (*UserRepo, error) {
	r := &UserRepo{db: db, libAccessGen: &atomic.Uint64{}}
	var err error

	stmts := []struct {
		ptr **sql.Stmt
		sql string
	}{
		{&r.stmtGetUser, queryGetUser},
		{&r.stmtGetUserByUsername, queryGetUserByUsername},
		{&r.stmtGetUsers, queryGetUsers},
		{&r.stmtCreateUser, queryCreateUser},
		{&r.stmtUpdateUser, queryUpdateUser},
		{&r.stmtDeleteUser, queryDeleteUser},
		{&r.stmtUpdateUserLastLogin, queryUpdateUserLastLogin},
		{&r.stmtSetUserProp, querySetUserProp},
		{&r.stmtGetUserProp, queryGetUserProp},
		{&r.stmtDeleteUserProp, queryDeleteUserProp},
		{&r.stmtGetAllUserProps, queryGetAllUserProps},
		{&r.stmtFindUserPropsByKey, queryFindUserPropsByKey},
		{&r.stmtGrantLibraryAccess, queryGrantLibraryAccess},
		{&r.stmtRevokeLibraryAccess, queryRevokeLibraryAccess},
		{&r.stmtGetUserLibraryAccess, queryGetUserLibraryAccess},
		{&r.stmtCreateAPIKey, queryCreateAPIKey},
		{&r.stmtGetAPIKeyByHash, queryGetAPIKeyByHash},
		{&r.stmtGetAPIKeysByUID, queryGetAPIKeysByUserID},
		{&r.stmtDeleteAPIKey, queryDeleteAPIKey},
		{&r.stmtUpdateAPIKeyLastUsed, queryUpdateAPIKeyLastUsed},
	}

	for _, s := range stmts {
		if *s.ptr, err = db.PrepareContext(context.Background(), s.sql); err != nil {
			return nil, fmt.Errorf("prepare user statement (%s): %w", s.sql, err)
		}
	}

	return r, nil
}

func (r *UserRepo) Copy(db DBExecutor) *UserRepo {
	return &UserRepo{
		db:           db,
		libAccessGen: r.libAccessGen,
		stmtGetUser: r.stmtGetUser, stmtGetUserByUsername: r.stmtGetUserByUsername, stmtGetUsers: r.stmtGetUsers,
		stmtCreateUser: r.stmtCreateUser, stmtUpdateUser: r.stmtUpdateUser, stmtDeleteUser: r.stmtDeleteUser,
		stmtUpdateUserLastLogin: r.stmtUpdateUserLastLogin, stmtSetUserProp: r.stmtSetUserProp,
		stmtGetUserProp: r.stmtGetUserProp, stmtDeleteUserProp: r.stmtDeleteUserProp, stmtGetAllUserProps: r.stmtGetAllUserProps,
		stmtFindUserPropsByKey: r.stmtFindUserPropsByKey,
		stmtGrantLibraryAccess: r.stmtGrantLibraryAccess, stmtRevokeLibraryAccess: r.stmtRevokeLibraryAccess,
		stmtGetUserLibraryAccess: r.stmtGetUserLibraryAccess, stmtCreateAPIKey: r.stmtCreateAPIKey,
		stmtGetAPIKeyByHash: r.stmtGetAPIKeyByHash, stmtGetAPIKeysByUID: r.stmtGetAPIKeysByUID, stmtDeleteAPIKey: r.stmtDeleteAPIKey,
		stmtUpdateAPIKeyLastUsed: r.stmtUpdateAPIKeyLastUsed,
	}
}

func (r *UserRepo) scanUser(row Scannable) (*UserModel, error) {
	u := &UserModel{}
	err := row.Scan(
		&u.ID, &u.UserName, &u.Name, &u.Email, &u.Password, &u.LdapAuthenticated, &u.LastLoginAt, &u.LastAccessAt,
		&u.RoleAdmin, &u.RoleSettings, &u.RoleStream, &u.RoleJukebox, &u.RoleDownload, &u.RoleUpload, &u.RolePlaylist,
		&u.RoleCoverArt, &u.RoleComment, &u.RolePodcast, &u.RoleShare, &u.RoleVideoConversion,
		&u.MaxBitRate, &u.AvatarLastChanged, &u.CreatedAt, &u.UpdatedAt,
	)
	return u, err
}

func (r *UserRepo) GetUser(ctx context.Context, id string) (*UserModel, error) {
	stmt := ResolveStmt(r.db, r.stmtGetUser)
	u, err := r.scanUser(stmt.QueryRowContext(ctx, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return u, err
}

func (r *UserRepo) GetUserByUsername(ctx context.Context, username string) (*UserModel, error) {
	stmt := ResolveStmt(r.db, r.stmtGetUserByUsername)
	u, err := r.scanUser(stmt.QueryRowContext(ctx, username))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return u, err
}

func (r *UserRepo) GetAllUsers(ctx context.Context) ([]*UserModel, error) {
	stmt := ResolveStmt(r.db, r.stmtGetUsers)
	rows, err := stmt.QueryContext(ctx)
	if err != nil {
		return nil, err
	}
	defer func(rows *sql.Rows) {
		_ = rows.Close()
	}(rows)
	var users []*UserModel
	for rows.Next() {
		u, err := r.scanUser(rows)
		if err != nil {
			return nil, err
		}
		users = append(users, u)
	}
	return users, nil
}

func (r *UserRepo) UpdateUserLastLogin(ctx context.Context, id string) error {
	stmt := ResolveStmt(r.db, r.stmtUpdateUserLastLogin)
	now := time.Now()
	_, err := stmt.ExecContext(ctx, now, now, id)
	return err
}

func (r *UserRepo) SetUserProp(ctx context.Context, userID, key, value string) error {
	stmt := ResolveStmt(r.db, r.stmtSetUserProp)
	_, err := stmt.ExecContext(ctx, userID, key, value)
	return err
}

func (r *UserRepo) GetUserProp(ctx context.Context, userID, key string) (string, error) {
	stmt := ResolveStmt(r.db, r.stmtGetUserProp)
	var val string
	err := stmt.QueryRowContext(ctx, userID, key).Scan(&val)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return val, err
}

func (r *UserRepo) DeleteUserProp(ctx context.Context, userID, key string) error {
	stmt := ResolveStmt(r.db, r.stmtDeleteUserProp)
	_, err := stmt.ExecContext(ctx, userID, key)
	return err
}

// UserPropRow is a single (user_id, value) entry returned by FindUserPropsByKey.
type UserPropRow struct {
	UserID string
	Value  string
}

func (r *UserRepo) FindUserPropsByKey(ctx context.Context, key string) ([]UserPropRow, error) {
	stmt := ResolveStmt(r.db, r.stmtFindUserPropsByKey)
	rows, err := stmt.QueryContext(ctx, key)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []UserPropRow
	for rows.Next() {
		var row UserPropRow
		if err := rows.Scan(&row.UserID, &row.Value); err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

func (r *UserRepo) GetUserLibraryAccess(ctx context.Context, userID string) ([]int, error) {
	stmt := ResolveStmt(r.db, r.stmtGetUserLibraryAccess)
	rows, err := stmt.QueryContext(ctx, userID)
	if err != nil {
		return nil, err
	}
	defer func(rows *sql.Rows) {
		_ = rows.Close()
	}(rows)
	var ids []int
	for rows.Next() {
		var id int
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, nil
}

// LibAccessGen returns a monotonically increasing generation counter bumped whenever
// any user's library access rows are modified.
func (r *UserRepo) LibAccessGen() uint64 {
	if r.libAccessGen == nil {
		return 0
	}
	return r.libAccessGen.Load()
}

func (r *UserRepo) bumpLibAccessGen() {
	if r.libAccessGen != nil {
		r.libAccessGen.Add(1)
	}
}

func (r *UserRepo) GrantLibraryAccess(ctx context.Context, userID string, libraryID int) error {
	stmt := ResolveStmt(r.db, r.stmtGrantLibraryAccess)
	_, err := stmt.ExecContext(ctx, userID, libraryID)
	if err == nil {
		r.bumpLibAccessGen()
	}
	return err
}

// RevokeLibraryAccessForAllExcept drops every user's access row for one library except the owner's.
func (r *UserRepo) RevokeLibraryAccessForAllExcept(ctx context.Context, libraryID int, ownerID string) error {
	_, err := r.db.ExecContext(ctx, queryRevokeLibraryForAllExcept, libraryID, ownerID)
	if err == nil {
		r.bumpLibAccessGen()
	}
	return err
}

// CountLibraryAccess returns how many users hold an access row for the library.
func (r *UserRepo) CountLibraryAccess(ctx context.Context, libraryID int) (int, error) {
	var n int
	err := r.db.QueryRowContext(ctx, queryCountLibraryAccess, libraryID).Scan(&n)
	return n, err
}

// SetUserLibraryAccess replaces the user's library-access set: delete all rows, insert the given set.
func (r *UserRepo) SetUserLibraryAccess(ctx context.Context, userID string, libraryIDs []int) error {
	err := withTx(ctx, r.db, func(exec DBExecutor) error {
		if _, err := exec.ExecContext(ctx, queryRevokeAllLibraryAccess, userID); err != nil {
			return fmt.Errorf("revoke all library access: %w", err)
		}
		stmtGrant := ResolveStmt(exec, r.stmtGrantLibraryAccess)
		for _, id := range libraryIDs {
			if _, err := stmtGrant.ExecContext(ctx, userID, id); err != nil {
				return fmt.Errorf("grant library %d: %w", id, err)
			}
		}
		return nil
	})
	if err == nil {
		r.bumpLibAccessGen()
	}
	return err
}

func (r *UserRepo) scanAPIKey(row Scannable) (*APIKeyModel, error) {
	k := &APIKeyModel{}
	err := row.Scan(
		&k.ID, &k.UserID, &k.Name, &k.APIKeyHash, &k.KeyPrefix, &k.Scopes,
		&k.CreatedAt, &k.ExpiresAt, &k.LastUsedAt, &k.LastUsedIP,
	)
	return k, err
}

func (r *UserRepo) GetAPIKeyByHash(ctx context.Context, hash string) (*APIKeyModel, error) {
	stmt := ResolveStmt(r.db, r.stmtGetAPIKeyByHash)
	k, err := r.scanAPIKey(stmt.QueryRowContext(ctx, hash))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return k, err
}

func (r *UserRepo) CreateAPIKey(ctx context.Context, k *APIKeyModel) error {
	stmt := ResolveStmt(r.db, r.stmtCreateAPIKey)
	scopes := k.Scopes
	if scopes == "" {
		scopes = "*"
	}
	_, err := stmt.ExecContext(ctx, k.ID, k.UserID, k.Name, k.APIKeyHash, k.KeyPrefix, scopes, time.Now(), k.ExpiresAt)
	return err
}

func (r *UserRepo) UpdateAPIKeyLastUsed(ctx context.Context, id string, usedAt time.Time, ip string) error {
	stmt := ResolveStmt(r.db, r.stmtUpdateAPIKeyLastUsed)
	_, err := stmt.ExecContext(ctx, usedAt, ip, id)
	return err
}

func (r *UserRepo) GetAPIKeysByUserID(ctx context.Context, userID string) ([]*APIKeyModel, error) {
	stmt := ResolveStmt(r.db, r.stmtGetAPIKeysByUID)
	rows, err := stmt.QueryContext(ctx, userID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var keys []*APIKeyModel
	for rows.Next() {
		k, err := r.scanAPIKey(rows)
		if err != nil {
			return nil, err
		}
		keys = append(keys, k)
	}
	return keys, rows.Err()
}

// GetAPIKeyByID fetches an API key row by its ID. Returns (nil, nil) if not found.
func (r *UserRepo) GetAPIKeyByID(ctx context.Context, id string) (*APIKeyModel, error) {
	k, err := r.scanAPIKey(r.db.QueryRowContext(ctx,
		`SELECT `+apiKeyCols+` FROM user_api_key WHERE id = ?`,
		id,
	))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return k, nil
}

// DeleteAPIKey removes a key by id and reports whether a row was deleted.
func (r *UserRepo) DeleteAPIKey(ctx context.Context, id string) (bool, error) {
	stmt := ResolveStmt(r.db, r.stmtDeleteAPIKey)
	res, err := stmt.ExecContext(ctx, id)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

// APIKeyRecord is an API key + its owner's username.
type APIKeyRecord struct {
	APIKeyModel
	UserName string
}

// ListAllAPIKeys returns every key with its owner's username.
func (r *UserRepo) ListAllAPIKeys(ctx context.Context) ([]APIKeyRecord, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT k.id, k.user_id, COALESCE(u.user_name, ''), k.name,
		       k.api_key_hash, k.key_prefix, k.scopes,
		       k.created_at, k.expires_at, k.last_used_at, k.last_used_ip
		FROM user_api_key k
		LEFT JOIN user u ON u.id = k.user_id
		ORDER BY k.created_at, k.id`)
	if err != nil {
		return nil, fmt.Errorf("list api keys: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var keys []APIKeyRecord
	for rows.Next() {
		var k APIKeyRecord
		if err := rows.Scan(
			&k.ID, &k.UserID, &k.UserName, &k.Name,
			&k.APIKeyHash, &k.KeyPrefix, &k.Scopes,
			&k.CreatedAt, &k.ExpiresAt, &k.LastUsedAt, &k.LastUsedIP,
		); err != nil {
			return nil, err
		}
		keys = append(keys, k)
	}
	return keys, rows.Err()
}

func (r *UserRepo) CreateUser(ctx context.Context, u *UserModel) error {
	stmt := ResolveStmt(r.db, r.stmtCreateUser)
	now := time.Now()
	_, err := stmt.ExecContext(ctx,
		u.ID, u.UserName, u.Name, u.Email, u.Password, u.LdapAuthenticated,
		u.RoleAdmin, u.RoleSettings, u.RoleStream, u.RoleJukebox, u.RoleDownload, u.RoleUpload, u.RolePlaylist,
		u.RoleCoverArt, u.RoleComment, u.RolePodcast, u.RoleShare, u.RoleVideoConversion,
		u.MaxBitRate, now, now,
	)
	return err
}

func (r *UserRepo) UpdateUser(ctx context.Context, u *UserModel) error {
	stmt := ResolveStmt(r.db, r.stmtUpdateUser)
	_, err := stmt.ExecContext(ctx,
		u.UserName, u.Name, u.Email, u.Password, u.LdapAuthenticated,
		u.RoleAdmin, u.RoleSettings, u.RoleStream, u.RoleJukebox, u.RoleDownload, u.RoleUpload, u.RolePlaylist,
		u.RoleCoverArt, u.RoleComment, u.RolePodcast, u.RoleShare, u.RoleVideoConversion,
		u.MaxBitRate, time.Now(), u.ID,
	)
	return err
}

func (r *UserRepo) DeleteUser(ctx context.Context, id string) error {
	stmt := ResolveStmt(r.db, r.stmtDeleteUser)
	_, err := stmt.ExecContext(ctx, id)
	return err
}
