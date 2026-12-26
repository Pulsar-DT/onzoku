package server

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/pulsar-dt/onzoku/internal/db"
	"github.com/pulsar-dt/onzoku/internal/subsonic"
)

const (
	maxPlaylistPatchBodyBytes = 1 << 20 // 1 MiB
	maxPlaylistPatchOps       = 2000
)

type playlistPatchOp struct {
	Op           string  `json:"op"`
	TrackID      string  `json:"trackId"`
	AfterTrackID *string `json:"afterTrackId,omitempty"`
	Index        *int    `json:"index,omitempty"`
}

type playlistPatchRequest struct {
	PlaylistID          string            `json:"playlistId"`
	ExpectedRevision    string            `json:"expectedRevision,omitempty"`
	ExpectedUpdatedAt   string            `json:"expectedUpdatedAt,omitempty"`
	ExpectedUpdatedAtMs *int64            `json:"expectedUpdatedAtMs,omitempty"`
	Ops                 []playlistPatchOp `json:"ops"`
	SongIDsToAdd        []string          `json:"songIdsToAdd,omitempty"`
	SongIDsToRemove     []string          `json:"songIdsToRemove,omitempty"`
}

type playlistPatchResponse struct {
	Status     string   `json:"status"`
	Revision   string   `json:"revision"`
	TrackCount int      `json:"trackCount"`
	TrackIDs   []string `json:"trackIds"`
}

type playlistPatchConflictResponse struct {
	Error           string   `json:"error"`
	CurrentRevision string   `json:"currentRevision"`
	CurrentTrackIDs []string `json:"currentTrackIds"`
}

var (
	errPlaylistPatchNotFound  = errors.New("playlist not found")
	errPlaylistPatchForbidden = errors.New("playlist edit forbidden")
	errPlaylistPatchConflict  = errors.New("playlist revision conflict")
)

type playlistPatchBadRequestError struct {
	msg string
}

func (e playlistPatchBadRequestError) Error() string { return e.msg }

// computePlaylistRevision returns a deterministic revision token combining
// updated_at (UTC unix millis) and a 16-hex-char SHA-256 prefix of the ordered
// track IDs, requiring no schema migration.
func computePlaylistRevision(updatedAt sql.NullTime, trackIDs []string) string {
	var ts int64
	if updatedAt.Valid {
		ts = updatedAt.Time.UTC().UnixMilli()
	}
	h := sha256.New()
	for _, id := range trackIDs {
		h.Write([]byte(id))
		h.Write([]byte{0})
	}
	sum := hex.EncodeToString(h.Sum(nil))[:16]
	return fmt.Sprintf("%d-%s", ts, sum)
}

func parseIfMatchRevision(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || s == "*" {
		return ""
	}
	s = strings.TrimPrefix(s, "W/")
	s = strings.TrimPrefix(s, "w/")
	s = strings.Trim(s, `"`)
	return strings.TrimSpace(s)
}

func matchesExpectedUpdatedAt(expected string, actual sql.NullTime) (matched bool, valid bool) {
	expected = strings.TrimSpace(expected)
	if expected == "" {
		return true, true
	}
	if ms, err := strconv.ParseInt(expected, 10, 64); err == nil {
		if !actual.Valid {
			return ms == 0, true
		}
		return actual.Time.UTC().UnixMilli() == ms, true
	}
	parsed, err := time.Parse(time.RFC3339Nano, expected)
	if err != nil {
		return false, false
	}
	if !actual.Valid {
		return false, true
	}
	if strings.Contains(expected, ".") {
		return actual.Time.UTC().UnixMilli() == parsed.UTC().UnixMilli(), true
	}
	return actual.Time.UTC().Unix() == parsed.UTC().Unix(), true
}

func applyPlaylistPatchOps(current []string, ops []playlistPatchOp) ([]string, error) {
	result := make([]string, len(current))
	copy(result, current)

	for i, rawOp := range ops {
		kind := strings.ToLower(strings.TrimSpace(rawOp.Op))
		trackID := strings.TrimSpace(rawOp.TrackID)
		if trackID == "" {
			return nil, playlistPatchBadRequestError{msg: fmt.Sprintf("ops[%d]: trackId is required", i)}
		}

		switch kind {
		case "add":
			insertIdx := len(result)
			if rawOp.AfterTrackID != nil {
				anchor := strings.TrimSpace(*rawOp.AfterTrackID)
				if anchor == "" {
					insertIdx = 0
				} else if pos := slices.Index(result, anchor); pos >= 0 {
					insertIdx = pos + 1
				}
			} else if rawOp.Index != nil {
				insertIdx = clampPlaylistIndex(*rawOp.Index, len(result))
			}
			result = slices.Insert(result, insertIdx, trackID)

		case "remove":
			removeIdx := -1
			if rawOp.Index != nil && *rawOp.Index >= 0 && *rawOp.Index < len(result) && result[*rawOp.Index] == trackID {
				removeIdx = *rawOp.Index
			} else {
				removeIdx = slices.Index(result, trackID)
			}
			if removeIdx >= 0 {
				result = slices.Delete(result, removeIdx, removeIdx+1)
			}

		case "move":
			if rawOp.AfterTrackID == nil && rawOp.Index == nil {
				return nil, playlistPatchBadRequestError{msg: fmt.Sprintf("ops[%d]: move requires afterTrackId or index", i)}
			}
			fromIdx := slices.Index(result, trackID)
			if fromIdx < 0 {
				// Idempotent/safe no-op if track was already removed.
				continue
			}
			if rawOp.AfterTrackID != nil {
				anchor := strings.TrimSpace(*rawOp.AfterTrackID)
				if anchor == trackID {
					continue
				}
				result = slices.Delete(result, fromIdx, fromIdx+1)
				insertIdx := len(result)
				if anchor == "" {
					insertIdx = 0
				} else if pos := slices.Index(result, anchor); pos >= 0 {
					insertIdx = pos + 1
				}
				result = slices.Insert(result, insertIdx, trackID)
			} else {
				result = slices.Delete(result, fromIdx, fromIdx+1)
				insertIdx := clampPlaylistIndex(*rawOp.Index, len(result))
				result = slices.Insert(result, insertIdx, trackID)
			}

		default:
			return nil, playlistPatchBadRequestError{msg: fmt.Sprintf("ops[%d]: unsupported op %q", i, rawOp.Op)}
		}
	}

	return result, nil
}

func clampPlaylistIndex(idx, max int) int {
	if idx < 0 {
		return 0
	}
	if idx > max {
		return max
	}
	return idx
}

// onzokuPlaylistPatchHandler handles POST /rest/onzoku/playlists/patch with
// ID-based atomic playlist mutations and optimistic concurrency conflict metadata.
func (s *Server) onzokuPlaylistPatchHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)
	if user == nil {
		writeOnzokuError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	if r.Method != http.MethodPost {
		writeOnzokuError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	var req playlistPatchRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxPlaylistPatchBodyBytes)).Decode(&req); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeOnzokuError(w, http.StatusRequestEntityTooLarge, "request body too large")
			return
		}
		writeOnzokuError(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}

	playlistID := strings.TrimSpace(req.PlaylistID)
	if playlistID == "" {
		writeOnzokuError(w, http.StatusBadRequest, "playlistId is required")
		return
	}
	if strings.HasPrefix(playlistID, db.SmartPlaylistIDPrefix) {
		writeOnzokuError(w, http.StatusBadRequest, "smart playlists cannot be patched")
		return
	}

	// Normalize ops (also supporting shorthand songIdsToRemove / songIdsToAdd).
	ops := make([]playlistPatchOp, 0, len(req.Ops)+len(req.SongIDsToRemove)+len(req.SongIDsToAdd))
	ops = append(ops, req.Ops...)
	for _, id := range req.SongIDsToRemove {
		ops = append(ops, playlistPatchOp{Op: "remove", TrackID: id})
	}
	for _, id := range req.SongIDsToAdd {
		ops = append(ops, playlistPatchOp{Op: "add", TrackID: id})
	}
	if len(ops) > maxPlaylistPatchOps {
		writeOnzokuError(w, http.StatusBadRequest, fmt.Sprintf("too many ops (max %d)", maxPlaylistPatchOps))
		return
	}

	expectedRev := strings.TrimSpace(req.ExpectedRevision)
	if expectedRev == "" {
		expectedRev = parseIfMatchRevision(r.Header.Get("If-Match"))
	}
	expectedUpdatedAt := strings.TrimSpace(req.ExpectedUpdatedAt)
	if expectedUpdatedAt != "" {
		if _, valid := matchesExpectedUpdatedAt(expectedUpdatedAt, sql.NullTime{}); !valid {
			writeOnzokuError(w, http.StatusBadRequest, "invalid expectedUpdatedAt")
			return
		}
	}

	// Pre-validate op syntax and collect unique track IDs referenced by "add".
	addTrackIDs := make([]string, 0)
	seenAdd := make(map[string]struct{})
	for i, op := range ops {
		kind := strings.ToLower(strings.TrimSpace(op.Op))
		tid := strings.TrimSpace(op.TrackID)
		if tid == "" {
			writeOnzokuError(w, http.StatusBadRequest, fmt.Sprintf("ops[%d]: trackId is required", i))
			return
		}
		switch kind {
		case "add":
			if _, ok := seenAdd[tid]; !ok {
				seenAdd[tid] = struct{}{}
				addTrackIDs = append(addTrackIDs, tid)
			}
		case "remove":
		case "move":
			if op.AfterTrackID == nil && op.Index == nil {
				writeOnzokuError(w, http.StatusBadRequest, fmt.Sprintf("ops[%d]: move requires afterTrackId or index", i))
				return
			}
		default:
			writeOnzokuError(w, http.StatusBadRequest, fmt.Sprintf("ops[%d]: unsupported op %q", i, op.Op))
			return
		}
	}

	var (
		finalRevision string
		finalTrackIDs []string
		conflictResp  playlistPatchConflictResponse
		mutated       bool
	)

	err := s.store.ExecTx(ctx, func(txStore *db.Store) error {
		pl, err := txStore.Playlists.GetPlaylist(ctx, playlistID)
		if err != nil {
			return err
		}
		if pl == nil {
			return errPlaylistPatchNotFound
		}

		// Permission check: owner, admin, or collaborator with editor role.
		if !user.AdminRole && pl.OwnerID != user.ID {
			role, ok, rErr := txStore.Playlists.GetAllowedUserRole(ctx, pl.ID, user.ID)
			if rErr != nil {
				return rErr
			}
			if !ok || role != db.PlaylistRoleEditor {
				return errPlaylistPatchForbidden
			}
		}

		tracks, err := txStore.Playlists.GetPlaylistTracks(ctx, user.ID, pl.ID)
		if err != nil {
			return err
		}
		currentTrackIDs := make([]string, len(tracks))
		for i, t := range tracks {
			currentTrackIDs[i] = t.ID
		}
		currentRevision := computePlaylistRevision(pl.UpdatedAt, currentTrackIDs)

		// Optimistic concurrency checks.
		conflict := false
		if expectedRev != "" && expectedRev != currentRevision {
			conflict = true
		}
		if !conflict && expectedUpdatedAt != "" {
			matched, valid := matchesExpectedUpdatedAt(expectedUpdatedAt, pl.UpdatedAt)
			if !valid {
				return playlistPatchBadRequestError{msg: "invalid expectedUpdatedAt"}
			}
			if !matched {
				conflict = true
			}
		}
		if !conflict && req.ExpectedUpdatedAtMs != nil {
			var actualMs int64
			if pl.UpdatedAt.Valid {
				actualMs = pl.UpdatedAt.Time.UTC().UnixMilli()
			}
			if actualMs != *req.ExpectedUpdatedAtMs {
				conflict = true
			}
		}
		if conflict {
			conflictResp = playlistPatchConflictResponse{
				Error:           "conflict",
				CurrentRevision: currentRevision,
				CurrentTrackIDs: currentTrackIDs,
			}
			return errPlaylistPatchConflict
		}

		// Verify all added tracks exist and are accessible to the user.
		if len(addTrackIDs) > 0 {
			visible, err := txStore.Tracks.GetTracksByIDs(ctx, user.ID, addTrackIDs)
			if err != nil {
				return err
			}
			for _, tid := range addTrackIDs {
				if _, ok := visible[tid]; !ok {
					return playlistPatchBadRequestError{msg: fmt.Sprintf("track %q not found or not accessible", tid)}
				}
			}
		}

		nextTrackIDs, err := applyPlaylistPatchOps(currentTrackIDs, ops)
		if err != nil {
			return err
		}

		if slices.Equal(currentTrackIDs, nextTrackIDs) {
			finalRevision = currentRevision
			finalTrackIDs = currentTrackIDs
			return nil
		}

		if err := txStore.Playlists.UpdatePlaylistTracks(ctx, pl.ID, nextTrackIDs); err != nil {
			return err
		}
		updatedPl, err := txStore.Playlists.GetPlaylist(ctx, pl.ID)
		if err != nil {
			return err
		}
		if updatedPl == nil {
			updatedPl = pl
		}

		mutated = true
		finalTrackIDs = nextTrackIDs
		finalRevision = computePlaylistRevision(updatedPl.UpdatedAt, nextTrackIDs)
		return nil
	})

	if err != nil {
		var badReq playlistPatchBadRequestError
		switch {
		case errors.Is(err, errPlaylistPatchNotFound):
			writeOnzokuError(w, http.StatusNotFound, "playlist not found")
		case errors.Is(err, errPlaylistPatchForbidden):
			writeOnzokuError(w, http.StatusForbidden, "forbidden")
		case errors.Is(err, errPlaylistPatchConflict):
			w.Header().Set("ETag", `"`+conflictResp.CurrentRevision+`"`)
			writeOnzokuJSON(w, http.StatusConflict, conflictResp)
		case errors.As(err, &badReq):
			writeOnzokuError(w, http.StatusBadRequest, badReq.msg)
		default:
			writeOnzokuError(w, http.StatusInternalServerError, "failed to patch playlist")
		}
		return
	}

	if mutated {
		s.invalidatePlaylistCoverCache(playlistID)
	}
	if finalTrackIDs == nil {
		finalTrackIDs = []string{}
	}

	w.Header().Set("ETag", `"`+finalRevision+`"`)
	writeOnzokuJSON(w, http.StatusOK, playlistPatchResponse{
		Status:     "ok",
		Revision:   finalRevision,
		TrackCount: len(finalTrackIDs),
		TrackIDs:   finalTrackIDs,
	})
}
