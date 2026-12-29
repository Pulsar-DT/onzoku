package db

import (
	"context"
	"database/sql"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"strings"
	"sync/atomic"
	"time"
)

// SonicEmbedding stores the acoustic embedding vector and derived audio features for a track.
type SonicEmbedding struct {
	MediaFileID string    `json:"mediaFileId"`
	Embedding   []float32 `json:"embedding"`
	Mood        string    `json:"mood"`
	Energy      float64   `json:"energy"`
	Brightness  float64   `json:"brightness"`
	BPM         float64   `json:"bpm"`
	AnalyzedAt  time.Time `json:"analyzedAt"`
}

// SonicMoodCount represents the number of analyzed tracks for a given mood.
type SonicMoodCount struct {
	Mood  string `json:"mood"`
	Count int    `json:"count"`
}

// SonicLibraryStats holds aggregate acoustic statistics across analyzed tracks.
type SonicLibraryStats struct {
	AnalyzedCount int              `json:"analyzedCount"`
	TotalCount    int              `json:"totalCount"`
	AvgBPM        float64          `json:"avgBpm"`
	AvgEnergy     float64          `json:"avgEnergy"`
	AvgBrightness float64          `json:"avgBrightness"`
	MinBPM        float64          `json:"minBpm"`
	MaxBPM        float64          `json:"maxBpm"`
	MoodCounts    []SonicMoodCount `json:"moodCounts"`
}

// TrackPathRow is a lightweight track record used by the sonic analyzer.
type TrackPathRow struct {
	ID       string
	Path     string
	Title    string
	Artist   string
	AlbumID  string
	Duration float64
	Moods    JSONSlice[string]
}

// PackEmbedding serializes a float32 slice as little-endian IEEE 754 bytes.
func PackEmbedding(vec []float32) []byte {
	buf := make([]byte, len(vec)*4)
	for i, v := range vec {
		binary.LittleEndian.PutUint32(buf[i*4:], math.Float32bits(v))
	}
	return buf
}

// UnpackEmbedding deserializes little-endian IEEE 754 bytes into a float32 slice.
// If dims > 0, it verifies that the byte slice length matches dims*4.
func UnpackEmbedding(data []byte, dims int) ([]float32, error) {
	if len(data)%4 != 0 {
		return nil, fmt.Errorf("invalid embedding byte length %d: not a multiple of 4", len(data))
	}
	count := len(data) / 4
	if dims > 0 && count != dims {
		return nil, fmt.Errorf("embedding length mismatch: got %d floats, want %d", count, dims)
	}
	vec := make([]float32, count)
	for i := 0; i < count; i++ {
		vec[i] = math.Float32frombits(binary.LittleEndian.Uint32(data[i*4:]))
	}
	return vec, nil
}

// SonicRepository manages sonic_embedding rows.
type SonicRepository struct {
	db     DBExecutor
	embGen *atomic.Uint64
}

// NewSonicRepository creates a SonicRepository backed by db.
func NewSonicRepository(db DBExecutor) (*SonicRepository, error) {
	return &SonicRepository{db: db, embGen: &atomic.Uint64{}}, nil
}

// Copy returns a transaction-scoped copy of SonicRepository.
func (r *SonicRepository) Copy(db DBExecutor) *SonicRepository {
	return &SonicRepository{db: db, embGen: r.embGen}
}

// EmbGen returns a monotonically increasing counter bumped whenever embeddings change.
func (r *SonicRepository) EmbGen() uint64 {
	if r == nil || r.embGen == nil {
		return 0
	}
	return r.embGen.Load()
}

// BumpGen increments the embedding generation counter to invalidate cached views.
func (r *SonicRepository) BumpGen() {
	if r != nil && r.embGen != nil {
		r.embGen.Add(1)
	}
}

const (
	querySonicUpsert = `
		INSERT INTO sonic_embedding (
			media_file_id, embedding, dims, mood, energy, brightness, bpm, analyzed_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (media_file_id) DO UPDATE SET
			embedding   = excluded.embedding,
			dims        = excluded.dims,
			mood        = excluded.mood,
			energy      = excluded.energy,
			brightness  = excluded.brightness,
			bpm         = excluded.bpm,
			analyzed_at = excluded.analyzed_at`

	querySonicGet = `
		SELECT media_file_id, embedding, dims, mood, energy, brightness, bpm, analyzed_at
		FROM sonic_embedding
		WHERE media_file_id = ?`

	querySonicListAll = `
		SELECT media_file_id, embedding, dims, mood, energy, brightness, bpm, analyzed_at
		FROM sonic_embedding
		ORDER BY media_file_id ASC`

	querySonicListForUser = `
		SELECT se.media_file_id, se.embedding, se.dims, se.mood, se.energy, se.brightness, se.bpm, se.analyzed_at
		FROM sonic_embedding se
		JOIN media_file t ON t.id = se.media_file_id
		WHERE t.library_id` + userLibAccess + `
		ORDER BY se.media_file_id ASC`

	querySonicTrackArtistAll = `
		SELECT t.id, t.artist_id
		FROM media_file t
		JOIN sonic_embedding se ON se.media_file_id = t.id
		WHERE t.artist_id IS NOT NULL AND t.artist_id != ''`

	querySonicTrackArtistForUser = `
		SELECT t.id, t.artist_id
		FROM media_file t
		JOIN sonic_embedding se ON se.media_file_id = t.id
		WHERE t.artist_id IS NOT NULL AND t.artist_id != ''
		  AND t.library_id` + userLibAccess

	querySonicCountAnalyzed = `SELECT COUNT(*) FROM sonic_embedding`
	querySonicCountTotal    = `SELECT COUNT(*) FROM media_file`

	querySonicAggregateStats = `
		SELECT
			COUNT(*),
			COALESCE(AVG(CASE WHEN bpm > 0 THEN bpm END), 0),
			COALESCE(AVG(energy), 0),
			COALESCE(AVG(brightness), 0),
			COALESCE(MIN(CASE WHEN bpm > 0 THEN bpm END), 0),
			COALESCE(MAX(CASE WHEN bpm > 0 THEN bpm END), 0)
		FROM sonic_embedding`

	querySonicMoodCounts = `
		SELECT mood, COUNT(*) AS cnt
		FROM sonic_embedding
		WHERE mood != ''
		GROUP BY mood
		ORDER BY cnt DESC, mood ASC`

	querySonicUnanalyzedBase = `
		SELECT t.id, t.path, t.title, t.artist, COALESCE(t.album_id, ''), t.duration, t.moods_json
		FROM media_file t
		LEFT JOIN sonic_embedding se ON se.media_file_id = t.id
		WHERE se.media_file_id IS NULL OR se.dims IN (64, 96)
		ORDER BY t.id ASC`

	querySonicAllTracksBase = `
		SELECT t.id, t.path, t.title, t.artist, COALESCE(t.album_id, ''), t.duration, t.moods_json
		FROM media_file t
		ORDER BY t.id ASC`

	querySonicDeleteAll = `DELETE FROM sonic_embedding`
)

// Upsert inserts or replaces a track's sonic embedding and bumps the embedding generation counter.
func (r *SonicRepository) Upsert(ctx context.Context, emb *SonicEmbedding) error {
	if err := r.UpsertNoBump(ctx, emb); err != nil {
		return err
	}
	r.BumpGen()
	return nil
}

// UpsertNoBump inserts or replaces a track's sonic embedding without immediately bumping
// the generation counter. Callers batching multiple upserts must call BumpGen when flushing.
func (r *SonicRepository) UpsertNoBump(ctx context.Context, emb *SonicEmbedding) error {
	if emb == nil {
		return errors.New("sonic embedding is nil")
	}
	if emb.MediaFileID == "" {
		return errors.New("sonic embedding media_file_id is required")
	}
	analyzedAt := emb.AnalyzedAt
	if analyzedAt.IsZero() {
		analyzedAt = time.Now().UTC()
	}
	blob := PackEmbedding(emb.Embedding)
	_, err := r.db.ExecContext(ctx, querySonicUpsert,
		emb.MediaFileID,
		blob,
		len(emb.Embedding),
		emb.Mood,
		emb.Energy,
		emb.Brightness,
		emb.BPM,
		analyzedAt.UTC(),
	)
	if err != nil {
		return fmt.Errorf("upsert sonic embedding %s: %w", emb.MediaFileID, err)
	}
	return nil
}

// Get fetches a single track's sonic embedding. Returns (nil, nil) if not found.
func (r *SonicRepository) Get(ctx context.Context, mediaFileID string) (*SonicEmbedding, error) {
	row := r.db.QueryRowContext(ctx, querySonicGet, mediaFileID)
	emb, err := scanSonicEmbedding(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get sonic embedding %s: %w", mediaFileID, err)
	}
	return emb, nil
}

// ListAll returns all stored sonic embeddings.
func (r *SonicRepository) ListAll(ctx context.Context) ([]SonicEmbedding, error) {
	rows, err := r.db.QueryContext(ctx, querySonicListAll)
	if err != nil {
		return nil, fmt.Errorf("list sonic embeddings: %w", err)
	}
	defer func() { _ = rows.Close() }()
	return scanSonicEmbeddings(rows)
}

// ListForUser returns sonic embeddings restricted to libraries accessible by userID.
// If userID is empty, it falls back to ListAll.
func (r *SonicRepository) ListForUser(ctx context.Context, userID string) ([]SonicEmbedding, error) {
	if userID == "" {
		return r.ListAll(ctx)
	}
	rows, err := r.db.QueryContext(ctx, querySonicListForUser, userID)
	if err != nil {
		return nil, fmt.Errorf("list sonic embeddings for user %s: %w", userID, err)
	}
	defer func() { _ = rows.Close() }()
	return scanSonicEmbeddings(rows)
}

// ListTrackArtistIDsForUser returns a map from media_file_id to artist_id for all
// sonically-analyzed tracks visible to userID.
func (r *SonicRepository) ListTrackArtistIDsForUser(ctx context.Context, userID string) (map[string]string, error) {
	var (
		rows *sql.Rows
		err  error
	)
	if userID == "" {
		rows, err = r.db.QueryContext(ctx, querySonicTrackArtistAll)
	} else {
		rows, err = r.db.QueryContext(ctx, querySonicTrackArtistForUser, userID)
	}
	if err != nil {
		return nil, fmt.Errorf("list sonic track artist ids for user %s: %w", userID, err)
	}
	defer func() { _ = rows.Close() }()
	out := make(map[string]string)
	for rows.Next() {
		var trackID, artistID string
		if err := rows.Scan(&trackID, &artistID); err != nil {
			return nil, fmt.Errorf("scan sonic track artist id: %w", err)
		}
		if trackID != "" && artistID != "" {
			out[trackID] = artistID
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// CountStats returns the count of analyzed tracks and total tracks in media_file.
func (r *SonicRepository) CountStats(ctx context.Context) (analyzed int, total int, err error) {
	if err = r.db.QueryRowContext(ctx, querySonicCountAnalyzed).Scan(&analyzed); err != nil {
		return 0, 0, fmt.Errorf("count analyzed sonic embeddings: %w", err)
	}
	if err = r.db.QueryRowContext(ctx, querySonicCountTotal).Scan(&total); err != nil {
		return 0, 0, fmt.Errorf("count total media files: %w", err)
	}
	return analyzed, total, nil
}

// GetStats computes library-wide aggregate acoustic statistics and mood distribution.
func (r *SonicRepository) GetStats(ctx context.Context) (*SonicLibraryStats, error) {
	stats := &SonicLibraryStats{
		MoodCounts: []SonicMoodCount{},
	}
	if err := r.db.QueryRowContext(ctx, querySonicAggregateStats).Scan(
		&stats.AnalyzedCount,
		&stats.AvgBPM,
		&stats.AvgEnergy,
		&stats.AvgBrightness,
		&stats.MinBPM,
		&stats.MaxBPM,
	); err != nil {
		return nil, fmt.Errorf("aggregate sonic stats: %w", err)
	}
	if err := r.db.QueryRowContext(ctx, querySonicCountTotal).Scan(&stats.TotalCount); err != nil {
		return nil, fmt.Errorf("count total media files: %w", err)
	}
	rows, err := r.db.QueryContext(ctx, querySonicMoodCounts)
	if err != nil {
		return nil, fmt.Errorf("query sonic mood counts: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var mc SonicMoodCount
		if err := rows.Scan(&mc.Mood, &mc.Count); err != nil {
			return nil, fmt.Errorf("scan sonic mood count: %w", err)
		}
		stats.MoodCounts = append(stats.MoodCounts, mc)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return stats, nil
}

// GetStatsForLibraries computes aggregate acoustic statistics and mood distribution
// restricted to tracks belonging to the given libraryIDs.
func (r *SonicRepository) GetStatsForLibraries(ctx context.Context, libraryIDs []int) (*SonicLibraryStats, error) {
	stats := &SonicLibraryStats{
		MoodCounts: []SonicMoodCount{},
	}
	unique := dedupeLibraryIDs(libraryIDs)
	if len(unique) == 0 {
		return stats, nil
	}
	ph := strings.Repeat("?,", len(unique)-1) + "?"
	args := make([]any, len(unique))
	for i, id := range unique {
		args[i] = id
	}

	aggQuery := `
		SELECT
			COUNT(*),
			COALESCE(AVG(CASE WHEN se.bpm > 0 THEN se.bpm END), 0),
			COALESCE(AVG(se.energy), 0),
			COALESCE(AVG(se.brightness), 0),
			COALESCE(MIN(CASE WHEN se.bpm > 0 THEN se.bpm END), 0),
			COALESCE(MAX(CASE WHEN se.bpm > 0 THEN se.bpm END), 0)
		FROM sonic_embedding se
		JOIN media_file t ON t.id = se.media_file_id
		WHERE t.library_id IN (` + ph + `)`
	if err := r.db.QueryRowContext(ctx, aggQuery, args...).Scan(
		&stats.AnalyzedCount,
		&stats.AvgBPM,
		&stats.AvgEnergy,
		&stats.AvgBrightness,
		&stats.MinBPM,
		&stats.MaxBPM,
	); err != nil {
		return nil, fmt.Errorf("aggregate sonic stats for libraries: %w", err)
	}

	totalQuery := `SELECT COUNT(*) FROM media_file WHERE library_id IN (` + ph + `)`
	if err := r.db.QueryRowContext(ctx, totalQuery, args...).Scan(&stats.TotalCount); err != nil {
		return nil, fmt.Errorf("count total media files for libraries: %w", err)
	}

	moodQuery := `
		SELECT se.mood, COUNT(*) AS cnt
		FROM sonic_embedding se
		JOIN media_file t ON t.id = se.media_file_id
		WHERE se.mood != '' AND t.library_id IN (` + ph + `)
		GROUP BY se.mood
		ORDER BY cnt DESC, se.mood ASC`
	rows, err := r.db.QueryContext(ctx, moodQuery, args...)
	if err != nil {
		return nil, fmt.Errorf("query sonic mood counts for libraries: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var mc SonicMoodCount
		if err := rows.Scan(&mc.Mood, &mc.Count); err != nil {
			return nil, fmt.Errorf("scan sonic mood count for libraries: %w", err)
		}
		stats.MoodCounts = append(stats.MoodCounts, mc)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return stats, nil
}

// ListUnanalyzed returns tracks that have not yet been analyzed, or all tracks when force is true.
// If limit > 0, at most limit rows are returned.
func (r *SonicRepository) ListUnanalyzed(ctx context.Context, force bool, limit int) ([]TrackPathRow, error) {
	query := querySonicUnanalyzedBase
	if force {
		query = querySonicAllTracksBase
	}
	var args []any
	if limit > 0 {
		query += " LIMIT ?"
		args = append(args, limit)
	}

	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list unanalyzed tracks: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []TrackPathRow
	for rows.Next() {
		var tr TrackPathRow
		if err := rows.Scan(&tr.ID, &tr.Path, &tr.Title, &tr.Artist, &tr.AlbumID, &tr.Duration, &tr.Moods); err != nil {
			return nil, fmt.Errorf("scan unanalyzed track: %w", err)
		}
		out = append(out, tr)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// ListUnanalyzedForLibraries returns tracks in the given libraryIDs that have not yet been analyzed
// (or all tracks in those libraries when force is true). If limit > 0, at most limit rows are returned.
func (r *SonicRepository) ListUnanalyzedForLibraries(ctx context.Context, libraryIDs []int, force bool, limit int) ([]TrackPathRow, error) {
	unique := dedupeLibraryIDs(libraryIDs)
	if len(unique) == 0 {
		return nil, nil
	}
	ph := strings.Repeat("?,", len(unique)-1) + "?"
	args := make([]any, 0, len(unique)+1)
	for _, id := range unique {
		args = append(args, id)
	}

	var query string
	if force {
		query = `
			SELECT t.id, t.path, t.title, t.artist, COALESCE(t.album_id, ''), t.duration, t.moods_json
			FROM media_file t
			WHERE t.library_id IN (` + ph + `)
			ORDER BY t.id ASC`
	} else {
		query = `
			SELECT t.id, t.path, t.title, t.artist, COALESCE(t.album_id, ''), t.duration, t.moods_json
			FROM media_file t
			LEFT JOIN sonic_embedding se ON se.media_file_id = t.id
			WHERE (se.media_file_id IS NULL OR se.dims IN (64, 96)) AND t.library_id IN (` + ph + `)
			ORDER BY t.id ASC`
	}
	if limit > 0 {
		query += " LIMIT ?"
		args = append(args, limit)
	}

	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list unanalyzed tracks for libraries: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []TrackPathRow
	for rows.Next() {
		var tr TrackPathRow
		if err := rows.Scan(&tr.ID, &tr.Path, &tr.Title, &tr.Artist, &tr.AlbumID, &tr.Duration, &tr.Moods); err != nil {
			return nil, fmt.Errorf("scan unanalyzed track for libraries: %w", err)
		}
		out = append(out, tr)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func dedupeLibraryIDs(ids []int) []int {
	if len(ids) == 0 {
		return nil
	}
	seen := make(map[int]struct{}, len(ids))
	out := make([]int, 0, len(ids))
	for _, id := range ids {
		if id <= 0 {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	return out
}

// DeleteAll removes all rows from sonic_embedding.
func (r *SonicRepository) DeleteAll(ctx context.Context) error {
	if _, err := r.db.ExecContext(ctx, querySonicDeleteAll); err != nil {
		return fmt.Errorf("delete all sonic embeddings: %w", err)
	}
	r.BumpGen()
	return nil
}

func scanSonicEmbedding(s Scannable) (*SonicEmbedding, error) {
	var (
		emb      SonicEmbedding
		rawBlob  []byte
		dims     int
		rawTime  any
	)
	if err := s.Scan(
		&emb.MediaFileID,
		&rawBlob,
		&dims,
		&emb.Mood,
		&emb.Energy,
		&emb.Brightness,
		&emb.BPM,
		&rawTime,
	); err != nil {
		return nil, err
	}
	vec, err := UnpackEmbedding(rawBlob, dims)
	if err != nil {
		return nil, fmt.Errorf("unpack embedding for %s: %w", emb.MediaFileID, err)
	}
	emb.Embedding = vec
	if ts := FlexTime(rawTime); ts.Valid {
		emb.AnalyzedAt = ts.Time
	}
	return &emb, nil
}

func scanSonicEmbeddings(rows *sql.Rows) ([]SonicEmbedding, error) {
	var out []SonicEmbedding
	for rows.Next() {
		emb, err := scanSonicEmbedding(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *emb)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}
