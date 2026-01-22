package db

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

const (
	// User Queries
	userCols = `id, user_name, name, email, password, ldap_authenticated, last_login_at, last_access_at,
		role_admin, role_settings, role_stream, role_jukebox, role_download, role_upload, role_playlist,
		role_cover_art, role_comment, role_podcast, role_share, role_video_conversion, 
		avatar_last_changed, max_bit_rate, created_at, updated_at`

	queryGetUser           = "SELECT " + userCols + " FROM user WHERE id = ?"
	queryGetUserByUsername = "SELECT " + userCols + " FROM user WHERE user_name = ?"
	queryGetUsers          = "SELECT " + userCols + " FROM user"
	queryCreateUser        = `
		INSERT INTO user (
			id, user_name, name, email, password, ldap_authenticated, last_login_at, last_access_at,
			role_admin, role_settings, role_stream, role_jukebox, role_download, role_upload, role_playlist,
			role_cover_art, role_comment, role_podcast, role_share, role_video_conversion, 
			avatar_last_changed, max_bit_rate, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`
	queryUpdateUser = `
		UPDATE user SET
			user_name = ?, name = ?, email = ?, password = ?, ldap_authenticated = ?,
			role_admin = ?, role_settings = ?, role_stream = ?, role_jukebox = ?, role_download = ?, role_upload = ?,
			role_playlist = ?, role_cover_art = ?, role_comment = ?, role_podcast = ?, role_share = ?, role_video_conversion = ?,
			avatar_last_changed = ?, max_bit_rate = ?, updated_at = ?
		WHERE id = ?
	`
	queryDeleteUser          = `DELETE FROM user WHERE id = ?`
	queryUpdateUserLastLogin = `UPDATE user SET last_login_at = ?, last_access_at = ? WHERE id = ?`

	// User Props Queries
	querySetUserProp     = `INSERT OR REPLACE INTO user_props (user_id, key, value) VALUES (?, ?, ?)`
	queryGetUserProp     = `SELECT value FROM user_props WHERE user_id = ? AND key = ?`
	queryDeleteUserProp  = `DELETE FROM user_props WHERE user_id = ? AND key = ?`
	queryGetAllUserProps = `SELECT key, value FROM user_props WHERE user_id = ?`

	// Library Access Queries
	queryGrantLibraryAccess   = `INSERT OR IGNORE INTO user_library_access (user_id, library_id) VALUES (?, ?)`
	queryRevokeLibraryAccess  = `DELETE FROM user_library_access WHERE user_id = ? AND library_id = ?`
	queryGetUserLibraryAccess = `SELECT library_id FROM user_library_access WHERE user_id = ?`

	// API Key Queries
	apiKeyCols               = `id, user_id, name, api_key_hash, created_at, expires_at`
	queryCreateAPIKey        = `INSERT INTO user_api_key (id, user_id, name, api_key_hash, created_at, expires_at) VALUES (?, ?, ?, ?, ?, ?)`
	queryGetAPIKeyByHash     = `SELECT ` + apiKeyCols + ` FROM user_api_key WHERE api_key_hash = ?`
	queryGetAPIKeysByUserID  = `SELECT ` + apiKeyCols + ` FROM user_api_key WHERE user_id = ?`
	queryGetAPIKeyByID       = `SELECT ` + apiKeyCols + ` FROM user_api_key WHERE id = ?`
	queryDeleteAPIKey        = `DELETE FROM user_api_key WHERE id = ?`
	queryDeleteAPIKeysByUser = `DELETE FROM user_api_key WHERE user_id = ?`
)

type UserRepo struct {
	db DBExecutor

	stmtGetUser             *sql.Stmt
	stmtGetUserByUsername   *sql.Stmt
	stmtGetUsers            *sql.Stmt
	stmtCreateUser          *sql.Stmt
	stmtUpdateUser          *sql.Stmt
	stmtDeleteUser          *sql.Stmt
	stmtUpdateUserLastLogin *sql.Stmt

	stmtSetUserProp     *sql.Stmt
	stmtGetUserProp     *sql.Stmt
	stmtDeleteUserProp  *sql.Stmt
	stmtGetAllUserProps *sql.Stmt

	stmtGrantLibraryAccess   *sql.Stmt
	stmtRevokeLibraryAccess  *sql.Stmt
	stmtGetUserLibraryAccess *sql.Stmt

	stmtCreateAPIKey        *sql.Stmt
	stmtGetAPIKeyByHash     *sql.Stmt
	stmtGetAPIKeysByUserID  *sql.Stmt
	stmtGetAPIKeyByID       *sql.Stmt
	stmtDeleteAPIKey        *sql.Stmt
	stmtDeleteAPIKeysByUser *sql.Stmt
}

func NewUserRepo(db DBExecutor) (*UserRepo, error) {
	r := &UserRepo{db: db}
	var err error

	if r.stmtGetUser, err = db.PrepareContext(context.Background(), queryGetUser); err != nil {
		return nil, fmt.Errorf("prepare get user: %w", err)
	}
	if r.stmtGetUserByUsername, err = db.PrepareContext(context.Background(), queryGetUserByUsername); err != nil {
		return nil, fmt.Errorf("prepare get user by username: %w", err)
	}
	if r.stmtGetUsers, err = db.PrepareContext(context.Background(), queryGetUsers); err != nil {
		return nil, fmt.Errorf("prepare get users: %w", err)
	}
	if r.stmtCreateUser, err = db.PrepareContext(context.Background(), queryCreateUser); err != nil {
		return nil, fmt.Errorf("prepare create user: %w", err)
	}
	if r.stmtUpdateUser, err = db.PrepareContext(context.Background(), queryUpdateUser); err != nil {
		return nil, fmt.Errorf("prepare update user: %w", err)
	}
	if r.stmtDeleteUser, err = db.PrepareContext(context.Background(), queryDeleteUser); err != nil {
		return nil, fmt.Errorf("prepare delete user: %w", err)
	}
	if r.stmtUpdateUserLastLogin, err = db.PrepareContext(context.Background(), queryUpdateUserLastLogin); err != nil {
		return nil, fmt.Errorf("prepare update user last login: %w", err)
	}

	if r.stmtSetUserProp, err = db.PrepareContext(context.Background(), querySetUserProp); err != nil {
		return nil, fmt.Errorf("prepare set user prop: %w", err)
	}
	if r.stmtGetUserProp, err = db.PrepareContext(context.Background(), queryGetUserProp); err != nil {
		return nil, fmt.Errorf("prepare get user prop: %w", err)
	}
	if r.stmtDeleteUserProp, err = db.PrepareContext(context.Background(), queryDeleteUserProp); err != nil {
		return nil, fmt.Errorf("prepare delete user prop: %w", err)
	}
	if r.stmtGetAllUserProps, err = db.PrepareContext(context.Background(), queryGetAllUserProps); err != nil {
		return nil, fmt.Errorf("prepare get all user props: %w", err)
	}

	if r.stmtGrantLibraryAccess, err = db.PrepareContext(context.Background(), queryGrantLibraryAccess); err != nil {
		return nil, fmt.Errorf("prepare grant library access: %w", err)
	}
	if r.stmtRevokeLibraryAccess, err = db.PrepareContext(context.Background(), queryRevokeLibraryAccess); err != nil {
		return nil, fmt.Errorf("prepare revoke library access: %w", err)
	}
	if r.stmtGetUserLibraryAccess, err = db.PrepareContext(context.Background(), queryGetUserLibraryAccess); err != nil {
		return nil, fmt.Errorf("prepare get user library access: %w", err)
	}

	if r.stmtCreateAPIKey, err = db.PrepareContext(context.Background(), queryCreateAPIKey); err != nil {
		return nil, fmt.Errorf("prepare create api key: %w", err)
	}
	if r.stmtGetAPIKeyByHash, err = db.PrepareContext(context.Background(), queryGetAPIKeyByHash); err != nil {
		return nil, fmt.Errorf("prepare get api key by hash: %w", err)
	}
	if r.stmtGetAPIKeysByUserID, err = db.PrepareContext(context.Background(), queryGetAPIKeysByUserID); err != nil {
		return nil, fmt.Errorf("prepare get api keys by user id: %w", err)
	}
	if r.stmtGetAPIKeyByID, err = db.PrepareContext(context.Background(), queryGetAPIKeyByID); err != nil {
		return nil, fmt.Errorf("prepare get api key by id: %w", err)
	}
	if r.stmtDeleteAPIKey, err = db.PrepareContext(context.Background(), queryDeleteAPIKey); err != nil {
		return nil, fmt.Errorf("prepare delete api key: %w", err)
	}
	if r.stmtDeleteAPIKeysByUser, err = db.PrepareContext(context.Background(), queryDeleteAPIKeysByUser); err != nil {
		return nil, fmt.Errorf("prepare delete api keys by user: %w", err)
	}

	return r, nil
}

func (r *UserRepo) Copy(db DBExecutor) *UserRepo {
	return &UserRepo{
		db:                       db,
		stmtGetUser:              r.stmtGetUser,
		stmtGetUserByUsername:    r.stmtGetUserByUsername,
		stmtGetUsers:             r.stmtGetUsers,
		stmtCreateUser:           r.stmtCreateUser,
		stmtUpdateUser:           r.stmtUpdateUser,
		stmtDeleteUser:           r.stmtDeleteUser,
		stmtUpdateUserLastLogin:  r.stmtUpdateUserLastLogin,
		stmtSetUserProp:          r.stmtSetUserProp,
		stmtGetUserProp:          r.stmtGetUserProp,
		stmtDeleteUserProp:       r.stmtDeleteUserProp,
		stmtGetAllUserProps:      r.stmtGetAllUserProps,
		stmtGrantLibraryAccess:   r.stmtGrantLibraryAccess,
		stmtRevokeLibraryAccess:  r.stmtRevokeLibraryAccess,
		stmtGetUserLibraryAccess: r.stmtGetUserLibraryAccess,

		stmtCreateAPIKey:        r.stmtCreateAPIKey,
		stmtGetAPIKeyByHash:     r.stmtGetAPIKeyByHash,
		stmtGetAPIKeysByUserID:  r.stmtGetAPIKeysByUserID,
		stmtGetAPIKeyByID:       r.stmtGetAPIKeyByID,
		stmtDeleteAPIKey:        r.stmtDeleteAPIKey,
		stmtDeleteAPIKeysByUser: r.stmtDeleteAPIKeysByUser,
	}
}

func (r *UserRepo) scanUser(row Scannable) (*UserModel, error) {
	u := &UserModel{}
	err := row.Scan(
		&u.ID, &u.UserName, &u.Name, &u.Email, &u.Password, &u.LdapAuthenticated, &u.LastLoginAt, &u.LastAccessAt,
		&u.RoleAdmin, &u.RoleSettings, &u.RoleStream, &u.RoleJukebox, &u.RoleDownload, &u.RoleUpload, &u.RolePlaylist,
		&u.RoleCoverArt, &u.RoleComment, &u.RolePodcast, &u.RoleShare, &u.RoleVideoConversion,
		&u.AvatarLastChanged, &u.MaxBitRate, &u.CreatedAt, &u.UpdatedAt,
	)
	return u, err
}

func (r *UserRepo) GetUser(ctx context.Context, id string) (*UserModel, error) {
	stmt := ResolveStmt(r.db, r.stmtGetUser)
	u, err := r.scanUser(stmt.QueryRowContext(ctx, id))
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		return nil, err
	}
	return u, nil
}

func (r *UserRepo) GetUserByUsername(ctx context.Context, username string) (*UserModel, error) {
	stmt := ResolveStmt(r.db, r.stmtGetUserByUsername)
	u, err := r.scanUser(stmt.QueryRowContext(ctx, username))
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		return nil, err
	}
	return u, nil
}

func (r *UserRepo) GetAllUsers(ctx context.Context) ([]*UserModel, error) {
	stmt := ResolveStmt(r.db, r.stmtGetUsers)
	rows, err := stmt.QueryContext(ctx)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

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

func (r *UserRepo) CreateUser(ctx context.Context, user *UserModel) error {
	stmt := ResolveStmt(r.db, r.stmtCreateUser)
	now := time.Now()
	if user.CreatedAt.IsZero() {
		user.CreatedAt = now
	}
	if user.UpdatedAt.IsZero() {
		user.UpdatedAt = now
	}
	_, err := stmt.ExecContext(ctx,
		user.ID, user.UserName, user.Name, user.Email, user.Password, user.LdapAuthenticated, user.LastLoginAt, user.LastAccessAt,
		user.RoleAdmin, user.RoleSettings, user.RoleStream, user.RoleJukebox, user.RoleDownload, user.RoleUpload, user.RolePlaylist,
		user.RoleCoverArt, user.RoleComment, user.RolePodcast, user.RoleShare, user.RoleVideoConversion,
		user.AvatarLastChanged, user.MaxBitRate, user.CreatedAt, user.UpdatedAt,
	)
	return err
}

func (r *UserRepo) UpdateUser(ctx context.Context, user *UserModel) error {
	stmt := ResolveStmt(r.db, r.stmtUpdateUser)
	user.UpdatedAt = time.Now()
	_, err := stmt.ExecContext(ctx,
		user.UserName, user.Name, user.Email, user.Password, user.LdapAuthenticated,
		user.RoleAdmin, user.RoleSettings, user.RoleStream, user.RoleJukebox, user.RoleDownload, user.RoleUpload,
		user.RolePlaylist, user.RoleCoverArt, user.RoleComment, user.RolePodcast, user.RoleShare, user.RoleVideoConversion,
		user.AvatarLastChanged, user.MaxBitRate, user.UpdatedAt,
		user.ID,
	)
	return err
}

func (r *UserRepo) DeleteUser(ctx context.Context, id string) error {
	stmt := ResolveStmt(r.db, r.stmtDeleteUser)
	_, err := stmt.ExecContext(ctx, id)
	return err
}

func (r *UserRepo) UpdateUserLastLogin(ctx context.Context, id string) error {
	stmt := ResolveStmt(r.db, r.stmtUpdateUserLastLogin)
	now := time.Now()
	_, err := stmt.ExecContext(ctx, now, now, id)
	return err
}

// User Props

func (r *UserRepo) SetUserProp(ctx context.Context, userID, key, value string) error {
	stmt := ResolveStmt(r.db, r.stmtSetUserProp)
	_, err := stmt.ExecContext(ctx, userID, key, value)
	return err
}

func (r *UserRepo) GetUserProp(ctx context.Context, userID, key string) (string, error) {
	stmt := ResolveStmt(r.db, r.stmtGetUserProp)
	var value string
	err := stmt.QueryRowContext(ctx, userID, key).Scan(&value)
	if err != nil {
		if err == sql.ErrNoRows {
			return "", nil
		}
		return "", err
	}
	return value, nil
}

func (r *UserRepo) DeleteUserProp(ctx context.Context, userID, key string) error {
	stmt := ResolveStmt(r.db, r.stmtDeleteUserProp)
	_, err := stmt.ExecContext(ctx, userID, key)
	return err
}

func (r *UserRepo) GetAllUserProps(ctx context.Context, userID string) (map[string]string, error) {
	stmt := ResolveStmt(r.db, r.stmtGetAllUserProps)
	rows, err := stmt.QueryContext(ctx, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	props := make(map[string]string)
	for rows.Next() {
		var key, value string
		if err := rows.Scan(&key, &value); err != nil {
			return nil, err
		}
		props[key] = value
	}
	return props, nil
}

// Library Access

func (r *UserRepo) GrantLibraryAccess(ctx context.Context, userID string, libraryID int) error {
	stmt := ResolveStmt(r.db, r.stmtGrantLibraryAccess)
	_, err := stmt.ExecContext(ctx, userID, libraryID)
	return err
}

func (r *UserRepo) RevokeLibraryAccess(ctx context.Context, userID string, libraryID int) error {
	stmt := ResolveStmt(r.db, r.stmtRevokeLibraryAccess)
	_, err := stmt.ExecContext(ctx, userID, libraryID)
	return err
}

func (r *UserRepo) GetUserLibraryAccess(ctx context.Context, userID string) ([]int, error) {
	stmt := ResolveStmt(r.db, r.stmtGetUserLibraryAccess)
	rows, err := stmt.QueryContext(ctx, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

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

func (r *UserRepo) scanAPIKey(row Scannable) (*APIKeyModel, error) {
	k := &APIKeyModel{}
	var expiresAt sql.NullTime
	err := row.Scan(
		&k.ID, &k.UserID, &k.Name, &k.APIKeyHash, &k.CreatedAt, &expiresAt,
	)
	if err != nil {
		return nil, err
	}

	if expiresAt.Valid {
		k.ExpiresAt = &expiresAt.Time
	}

	return k, nil
}

func (r *UserRepo) CreateAPIKey(ctx context.Context, key *APIKeyModel) error {
	stmt := ResolveStmt(r.db, r.stmtCreateAPIKey)
	var expiresAt sql.NullTime
	if key.ExpiresAt != nil {
		expiresAt.Valid = true
		expiresAt.Time = *key.ExpiresAt
	} else {
		expiresAt.Valid = false
	}
	_, err := stmt.ExecContext(ctx,
		key.ID, key.UserID, key.Name, key.APIKeyHash, key.CreatedAt, expiresAt,
	)
	return err
}

func (r *UserRepo) GetAPIKeyByHash(ctx context.Context, hash string) (*APIKeyModel, error) {
	stmt := ResolveStmt(r.db, r.stmtGetAPIKeyByHash)
	k, err := r.scanAPIKey(stmt.QueryRowContext(ctx, hash))
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		return nil, err
	}
	return k, nil
}

func (r *UserRepo) GetAPIKeyByID(ctx context.Context, id string) (*APIKeyModel, error) {
	stmt := ResolveStmt(r.db, r.stmtGetAPIKeyByID)
	k, err := r.scanAPIKey(stmt.QueryRowContext(ctx, id))
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		return nil, err
	}
	return k, nil
}

func (r *UserRepo) GetAPIKeysByUserID(ctx context.Context, userID string) ([]*APIKeyModel, error) {
	stmt := ResolveStmt(r.db, r.stmtGetAPIKeysByUserID)
	rows, err := stmt.QueryContext(ctx, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var keys []*APIKeyModel
	for rows.Next() {
		k, err := r.scanAPIKey(rows)
		if err != nil {
			return nil, err
		}
		keys = append(keys, k)
	}
	return keys, nil
}

func (r *UserRepo) DeleteAPIKey(ctx context.Context, id string) error {
	stmt := ResolveStmt(r.db, r.stmtDeleteAPIKey)
	_, err := stmt.ExecContext(ctx, id)
	return err
}

func (r *UserRepo) DeleteAPIKeysByUser(ctx context.Context, userID string) error {
	stmt := ResolveStmt(r.db, r.stmtDeleteAPIKeysByUser)
	_, err := stmt.ExecContext(ctx, userID)
	return err
}
