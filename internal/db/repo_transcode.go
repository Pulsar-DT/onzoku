package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// TranscodeProfile is one row of transcode_profile.
type TranscodeProfile struct {
	ID      string
	Format  string
	BitRate int
	Enabled bool
	Builtin bool
}

// TranscodePref is one row of transcode_pref: per-user / per-client overrides acting as implicit request params.
type TranscodePref struct {
	UserID  string
	Client  string
	Format  string
	BitRate int
}

type TranscodeRepo struct {
	db DBExecutor
}

const (
	queryListTranscodeProfiles = `
		SELECT id, format, bit_rate, enabled, builtin
		FROM transcode_profile
		WHERE enabled = 1
		ORDER BY format, bit_rate, id`
	queryGetTranscodePref = `
		SELECT user_id, client, format, bit_rate
		FROM transcode_pref
		WHERE user_id = ? AND client = ?`
	queryUpsertTranscodePref = `
		INSERT INTO transcode_pref (user_id, client, format, bit_rate)
		VALUES (?, ?, ?, ?)
		ON CONFLICT(user_id, client) DO UPDATE SET
			format = excluded.format,
			bit_rate = excluded.bit_rate`
	queryDeleteTranscodePref = `
		DELETE FROM transcode_pref
		WHERE user_id = ? AND client = ?`

	queryListAllTranscodeProfiles = `
		SELECT id, format, bit_rate, enabled, builtin
		FROM transcode_profile
		ORDER BY format, bit_rate, id`
	queryGetTranscodeProfile = `
		SELECT id, format, bit_rate, enabled, builtin
		FROM transcode_profile
		WHERE id = ?`
	queryCreateTranscodeProfile = `
		INSERT INTO transcode_profile (id, format, bit_rate, enabled, builtin)
		VALUES (?, ?, ?, TRUE, FALSE)`
	querySetTranscodeProfileEnabled = `
		UPDATE transcode_profile SET enabled = ? WHERE id = ?`
	queryDeleteTranscodeProfile = `
		DELETE FROM transcode_profile
		WHERE id = ? AND builtin = 0`
	queryListTranscodePrefs = `
		SELECT p.user_id, COALESCE(u.user_name, ''), p.client, p.format, p.bit_rate
		FROM transcode_pref p
		LEFT JOIN user u ON u.id = p.user_id
		ORDER BY p.user_id, p.client`
)

func NewTranscodeRepo(db DBExecutor) (*TranscodeRepo, error) {
	return &TranscodeRepo{db: db}, nil
}

func (r *TranscodeRepo) Copy(tx DBExecutor) *TranscodeRepo {
	return &TranscodeRepo{db: tx}
}

// ListProfiles returns the enabled profiles, ordered by format then bitrate.
func (r *TranscodeRepo) ListProfiles(ctx context.Context) ([]TranscodeProfile, error) {
	rows, err := r.db.QueryContext(ctx, queryListTranscodeProfiles)
	if err != nil {
		return nil, fmt.Errorf("list transcode profiles: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var profiles []TranscodeProfile
	for rows.Next() {
		var p TranscodeProfile
		if err := rows.Scan(&p.ID, &p.Format, &p.BitRate, &p.Enabled, &p.Builtin); err != nil {
			return nil, fmt.Errorf("scan transcode profile: %w", err)
		}
		profiles = append(profiles, p)
	}
	return profiles, rows.Err()
}

// GetPref returns the override for (userID, client); a row stored with client ” matches any client.
func (r *TranscodeRepo) GetPref(ctx context.Context, userID, client string) (*TranscodePref, error) {
	pref, err := r.prefRow(ctx, userID, client)
	if err == nil {
		return pref, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	return r.prefRow(ctx, userID, "")
}

func (r *TranscodeRepo) prefRow(ctx context.Context, userID, client string) (*TranscodePref, error) {
	var p TranscodePref
	err := r.db.QueryRowContext(ctx, queryGetTranscodePref, userID, client).
		Scan(&p.UserID, &p.Client, &p.Format, &p.BitRate)
	if err != nil {
		return nil, err
	}
	return &p, nil
}

func (r *TranscodeRepo) UpsertPref(ctx context.Context, p *TranscodePref) error {
	if _, err := r.db.ExecContext(ctx, queryUpsertTranscodePref,
		p.UserID, p.Client, p.Format, p.BitRate); err != nil {
		return fmt.Errorf("upsert transcode pref: %w", err)
	}
	return nil
}

func (r *TranscodeRepo) DeletePref(ctx context.Context, userID, client string) error {
	if _, err := r.db.ExecContext(ctx, queryDeleteTranscodePref, userID, client); err != nil {
		return fmt.Errorf("delete transcode pref: %w", err)
	}
	return nil
}

// ListAllProfiles returns every profile.
func (r *TranscodeRepo) ListAllProfiles(ctx context.Context) ([]TranscodeProfile, error) {
	rows, err := r.db.QueryContext(ctx, queryListAllTranscodeProfiles)
	if err != nil {
		return nil, fmt.Errorf("list transcode profiles: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var profiles []TranscodeProfile
	for rows.Next() {
		var p TranscodeProfile
		if err := rows.Scan(&p.ID, &p.Format, &p.BitRate, &p.Enabled, &p.Builtin); err != nil {
			return nil, fmt.Errorf("scan transcode profile: %w", err)
		}
		profiles = append(profiles, p)
	}
	return profiles, rows.Err()
}

// GetProfile returns one profile by id; nil when absent.
func (r *TranscodeRepo) GetProfile(ctx context.Context, id string) (*TranscodeProfile, error) {
	var p TranscodeProfile
	err := r.db.QueryRowContext(ctx, queryGetTranscodeProfile, id).
		Scan(&p.ID, &p.Format, &p.BitRate, &p.Enabled, &p.Builtin)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get transcode profile: %w", err)
	}
	return &p, nil
}

// CreateProfile inserts a custom (non-builtin, enabled) profile.
func (r *TranscodeRepo) CreateProfile(ctx context.Context, p *TranscodeProfile) error {
	if _, err := r.db.ExecContext(ctx, queryCreateTranscodeProfile, p.ID, p.Format, p.BitRate); err != nil {
		return fmt.Errorf("create transcode profile: %w", err)
	}
	return nil
}

// SetProfileEnabled toggles a profile.
func (r *TranscodeRepo) SetProfileEnabled(ctx context.Context, id string, enabled bool) error {
	if _, err := r.db.ExecContext(ctx, querySetTranscodeProfileEnabled, enabled, id); err != nil {
		return fmt.Errorf("set transcode profile enabled: %w", err)
	}
	return nil
}

// DeleteProfile removes a CUSTOM profile; the builtin guard lives in the SQL so a builtin row can never be deleted.
func (r *TranscodeRepo) DeleteProfile(ctx context.Context, id string) error {
	if _, err := r.db.ExecContext(ctx, queryDeleteTranscodeProfile, id); err != nil {
		return fmt.Errorf("delete transcode profile: %w", err)
	}
	return nil
}

// TranscodePrefRecord is a pref + its owner's username (admin list).
type TranscodePrefRecord struct {
	TranscodePref
	UserName string
}

// ListPrefs returns every pref with its owner's username.
func (r *TranscodeRepo) ListPrefs(ctx context.Context) ([]TranscodePrefRecord, error) {
	rows, err := r.db.QueryContext(ctx, queryListTranscodePrefs)
	if err != nil {
		return nil, fmt.Errorf("list transcode prefs: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var prefs []TranscodePrefRecord
	for rows.Next() {
		var p TranscodePrefRecord
		if err := rows.Scan(&p.UserID, &p.UserName, &p.Client, &p.Format, &p.BitRate); err != nil {
			return nil, fmt.Errorf("scan transcode pref: %w", err)
		}
		prefs = append(prefs, p)
	}
	return prefs, rows.Err()
}
