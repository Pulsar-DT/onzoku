package server

import (
	"context"
	"errors"
	"io"
	"math/rand/v2"
	"net/http"
	"sort"
	"strconv"
	"strings"

	"github.com/pulsar-dt/onzoku/internal/db"
	"github.com/pulsar-dt/onzoku/internal/sonic"
	"github.com/pulsar-dt/onzoku/internal/subsonic"
	"github.com/pulsar-dt/onzoku/internal/types"
)

const (
	sonicDefaultCount     = 10
	sonicPathDefaultCount = 25
	sonicOverscanMin      = 60
	maxSonicOverscan      = 500
	maxSonicCount         = 500
	maxSonicPathCount     = 100
)

type sonicCandidate struct {
	t        *db.TrackModel
	distance float64
	vec      []float32
}

func sonicArtistKey(t *db.TrackModel) string {
	if t == nil {
		return ""
	}
	if t.ArtistID.Valid && t.ArtistID.String != "" {
		return "id:" + t.ArtistID.String
	}
	if s := strings.ToLower(strings.TrimSpace(t.Artist)); s != "" {
		return "name:" + s
	}
	return ""
}

func sonicAlbumKey(t *db.TrackModel) string {
	if t == nil {
		return ""
	}
	if t.AlbumID.Valid && t.AlbumID.String != "" {
		return "id:" + t.AlbumID.String
	}
	if s := strings.ToLower(strings.TrimSpace(t.Album)); s != "" {
		return "name:" + s
	}
	return ""
}

// selectDiverseSonicMix picks up to count tracks from a relevance-sorted candidate pool using
// Maximal Marginal Relevance (MMR) combined with artist and album diversity penalties so mixes
// stay tightly matched to the anchor without repeating the same album, artist, or hub tracks.
// If rng is non-nil, a small freshness jitter is applied beyond the top match.
func selectDiverseSonicMix(cands []sonicCandidate, anchorArtistKey string, count int, rng *rand.Rand) []sonicCandidate {
	if count <= 0 || len(cands) == 0 {
		return nil
	}
	if len(cands) <= count {
		out := make([]sonicCandidate, len(cands))
		copy(out, cands)
		sort.Slice(out, func(i, j int) bool {
			if out[i].distance != out[j].distance {
				return out[i].distance < out[j].distance
			}
			return out[i].t.ID < out[j].t.ID
		})
		return out
	}

	const (
		mmrLambda        = 0.78
		albumPenalty     = 0.18
		artistPenalty    = 0.12
		anchorArtPenalty = 0.08
		jitterScale      = 0.035
	)

	n := len(cands)
	used := make([]bool, n)
	jitter := make([]float64, n)
	if rng != nil {
		for i := range jitter {
			jitter[i] = rng.Float64() * jitterScale
		}
	}

	artistCounts := make(map[string]int)
	albumCounts := make(map[string]int)
	selected := make([]sonicCandidate, 0, count)

	for step := 0; step < count; step++ {
		bestIdx := -1
		bestScore := -1e9

		for i, c := range cands {
			if used[i] {
				continue
			}
			rel := 1.0 - c.distance
			if rel < 0 {
				rel = 0
			}

			// Compute max redundancy against already-selected tracks in standardized space.
			maxRedundancy := 0.0
			if len(c.vec) > 0 && len(selected) > 0 {
				for _, prev := range selected {
					if len(prev.vec) == len(c.vec) {
						sim := sonic.CosineSimilarity(c.vec, prev.vec)
						if sim > maxRedundancy {
							maxRedundancy = sim
						}
					}
				}
			}

			score := mmrLambda*rel - (1.0-mmrLambda)*maxRedundancy

			arKey := sonicArtistKey(c.t)
			alKey := sonicAlbumKey(c.t)
			if alKey != "" {
				if cnt := albumCounts[alKey]; cnt > 0 {
					score -= albumPenalty * float64(cnt)
				}
			}
			if arKey != "" {
				if cnt := artistCounts[arKey]; cnt > 0 {
					score -= artistPenalty * float64(cnt)
				}
				if anchorArtistKey != "" && arKey == anchorArtistKey {
					score -= anchorArtPenalty
				}
			}

			// Apply subtle freshness jitter after the #1 pick so mixes vary slightly on refresh
			// while keeping the strongest acoustic neighbor anchored at the top.
			if step > 0 {
				score += jitter[i]
			}

			if score > bestScore || (score == bestScore && bestIdx >= 0 && c.t.ID < cands[bestIdx].t.ID) {
				bestScore = score
				bestIdx = i
			}
		}

		if bestIdx < 0 {
			break
		}
		used[bestIdx] = true
		chosen := cands[bestIdx]
		selected = append(selected, chosen)
		if arKey := sonicArtistKey(chosen.t); arKey != "" {
			artistCounts[arKey]++
		}
		if alKey := sonicAlbumKey(chosen.t); alKey != "" {
			albumCounts[alKey]++
		}
	}

	sort.Slice(selected, func(i, j int) bool {
		if selected[i].distance != selected[j].distance {
			return selected[i].distance < selected[j].distance
		}
		return selected[i].t.ID < selected[j].t.ID
	})
	return selected
}

func buildSonicMix(cands []sonicCandidate, anchorArtistKey string, count int) []sonicCandidate {
	return selectDiverseSonicMix(cands, anchorArtistKey, count, rand.New(rand.NewPCG(rand.Uint64(), rand.Uint64())))
}

func (s *Server) localSonicSimilar(ctx context.Context, userID, anchorID string, count int) ([]sonicCandidate, bool) {
	if s.store == nil || s.store.Sonic == nil {
		return nil, false
	}
	overscan := count * 5
	if overscan < sonicOverscanMin {
		overscan = sonicOverscanMin
	}
	if overscan > maxSonicOverscan {
		overscan = maxSonicOverscan
	}
	hits, ok, err := s.ensureSonicCache().SimilarForTrack(ctx, s.store.Sonic, userID, anchorID, overscan, true)
	if err != nil || !ok || len(hits) == 0 {
		return nil, false
	}

	ids := make([]string, 0, len(hits))
	for _, h := range hits {
		ids = append(ids, h.MediaFileID)
	}
	tracksByID, err := s.store.Tracks.GetTracksByIDs(ctx, userID, ids)
	if err != nil {
		return nil, false
	}

	cands := make([]sonicCandidate, 0, len(hits))
	for _, h := range hits {
		t := tracksByID[h.MediaFileID]
		if t == nil {
			continue
		}
		dist := 1 - h.Score
		if dist < 0 {
			dist = 0
		}
		cands = append(cands, sonicCandidate{t: t, distance: dist, vec: h.StdEmbedding})
	}
	if len(cands) == 0 {
		return nil, false
	}
	return cands, true
}

func (s *Server) sonicSimilarArtists(ctx context.Context, userID, artistID string, count int) ([]*db.ArtistModel, bool) {
	if s.store == nil || s.store.Sonic == nil || artistID == "" {
		return nil, false
	}
	trackArtist, err := s.store.Sonic.ListTrackArtistIDsForUser(ctx, userID)
	if err != nil || len(trackArtist) == 0 {
		return nil, false
	}
	overscan := count
	if overscan <= 0 {
		overscan = 20
	}
	if overscan < 20 {
		overscan = 20
	}
	hits, ok, err := s.ensureSonicCache().SimilarArtists(ctx, s.store.Sonic, userID, artistID, trackArtist, overscan)
	if err != nil || !ok || len(hits) == 0 {
		return nil, false
	}
	ids := make([]string, 0, len(hits))
	for _, h := range hits {
		if h.Score <= 0 {
			continue
		}
		ids = append(ids, h.ArtistID)
	}
	if len(ids) == 0 {
		return nil, false
	}
	byID, err := s.store.Artists.GetArtistsByIDs(ctx, userID, ids)
	if err != nil || len(byID) == 0 {
		return nil, false
	}
	out := make([]*db.ArtistModel, 0, len(ids))
	for _, id := range ids {
		if a := byID[id]; a != nil {
			out = append(out, a)
			if count > 0 && len(out) >= count {
				break
			}
		}
	}
	return out, len(out) > 0
}

func (s *Server) sonicSimilarTracksForArtist(ctx context.Context, userID, artistID string, count int) ([]sonicCandidate, bool) {
	if s.store == nil || s.store.Sonic == nil || artistID == "" || count <= 0 {
		return nil, false
	}
	trackArtist, err := s.store.Sonic.ListTrackArtistIDsForUser(ctx, userID)
	if err != nil || len(trackArtist) == 0 {
		return nil, false
	}
	overscan := count * 5
	if overscan < sonicOverscanMin {
		overscan = sonicOverscanMin
	}
	if overscan > maxSonicOverscan {
		overscan = maxSonicOverscan
	}
	hits, ok, err := s.ensureSonicCache().SimilarTracksForArtist(ctx, s.store.Sonic, userID, artistID, trackArtist, overscan, true)
	if err != nil || !ok || len(hits) == 0 {
		return nil, false
	}
	ids := make([]string, 0, len(hits))
	for _, h := range hits {
		ids = append(ids, h.MediaFileID)
	}
	tracksByID, err := s.store.Tracks.GetTracksByIDs(ctx, userID, ids)
	if err != nil || len(tracksByID) == 0 {
		return nil, false
	}
	cands := make([]sonicCandidate, 0, len(hits))
	for _, h := range hits {
		t := tracksByID[h.MediaFileID]
		if t == nil {
			continue
		}
		dist := 1 - h.Score
		if dist < 0 {
			dist = 0
		}
		cands = append(cands, sonicCandidate{t: t, distance: dist, vec: h.StdEmbedding})
	}
	if len(cands) == 0 {
		return nil, false
	}
	return cands, true
}

func (s *Server) getSonicSimilarTracksHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)

	id := r.Form.Get("id")
	if id == "" {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		return
	}
	count := sonicDefaultCount
	if c := r.Form.Get("count"); c != "" {
		if n, err := strconv.Atoi(c); err == nil && n > 0 {
			count = n
		}
	}
	if count > maxSonicCount {
		count = maxSonicCount
	}

	anchor, anchorErr := s.store.Tracks.GetTrack(ctx, user.ID, id)
	if anchorErr != nil || anchor == nil {
		s.log.Debug("getSonicSimilarTracks: unknown track id", "id", id, "user", user.ID)
		s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
		return
	}

	cands, ok := s.localSonicSimilar(ctx, user.ID, anchor.ID, count)
	if !ok {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
		return
	}

	mix := buildSonicMix(cands, sonicArtistKey(anchor), count)
	out := make([]types.SonicMatch, 0, len(mix))
	for _, c := range mix {
		similarity := 1 - c.distance
		if similarity < 0 {
			similarity = 0
		} else if similarity > 1 {
			similarity = 1
		}
		out = append(out, types.SonicMatch{Entry: c.t.ToAPI(), Similarity: similarity})
	}
	resp := subsonic.NewResponse(nil)
	resp.SonicMatch = out
	s.respond(w, r, resp)
}

func (s *Server) findSonicPathHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)

	startID := r.Form.Get("startSongId")
	endID := r.Form.Get("endSongId")
	if startID == "" || endID == "" {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		return
	}
	count := sonicPathDefaultCount
	if c := r.Form.Get("count"); c != "" {
		if n, err := strconv.Atoi(c); err == nil && n > 0 {
			count = n
		}
	}
	if count > maxSonicPathCount {
		count = maxSonicPathCount
	}
	if startID == endID {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}

	start, startErr := s.store.Tracks.GetTrack(ctx, user.ID, startID)
	if startErr != nil || start == nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
		return
	}
	end, endErr := s.store.Tracks.GetTrack(ctx, user.ID, endID)
	if endErr != nil || end == nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
		return
	}
	if s.store.Sonic == nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
		return
	}

	hits, ok, hErr := s.ensureSonicCache().PathBetweenTracks(ctx, s.store.Sonic, user.ID, start.ID, end.ID, count)
	if hErr != nil || !ok || len(hits) == 0 {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
		return
	}

	ids := make([]string, 0, len(hits))
	for _, h := range hits {
		ids = append(ids, h.MediaFileID)
	}
	tracksByID, tErr := s.store.Tracks.GetTracksByIDs(ctx, user.ID, ids)
	if tErr != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}

	out := make([]types.SonicMatch, 0, len(hits))
	for _, h := range hits {
		t := tracksByID[h.MediaFileID]
		if t == nil {
			continue
		}
		similarity := h.Score
		if similarity < 0 {
			similarity = 0
		} else if similarity > 1 {
			similarity = 1
		}
		out = append(out, types.SonicMatch{Entry: t.ToAPI(), Similarity: similarity})
	}
	if len(out) < 2 {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
		return
	}

	resp := subsonic.NewResponse(nil)
	resp.SonicMatch = out
	s.respond(w, r, resp)
}

func sonicStatusToAPI(st sonic.Status) *types.SonicStatus {
	api := &types.SonicStatus{
		Installed:       st.Installed,
		Installing:      st.Installing,
		PythonAvailable: st.PythonAvailable,
		FFmpegAvailable: st.FFmpegAvailable,
		Enabled:         st.Enabled,
		AutoAnalyze:     st.AutoAnalyze,
		Workers:         st.Workers,
		MaxWorkers:      st.MaxWorkers,
		Running:         st.Running,
		Analyzed:        st.Analyzed,
		Total:           st.Total,
		CurrentTrack:    st.CurrentTrack,
		LastError:       st.LastError,
		InstallLog:      st.InstallLog,
	}
	if st.Stats != nil {
		moods := make([]types.SonicMoodCount, len(st.Stats.MoodCounts))
		for i, mc := range st.Stats.MoodCounts {
			moods[i] = types.SonicMoodCount{
				Mood:  mc.Mood,
				Count: mc.Count,
			}
		}
		api.Stats = &types.SonicLibraryStats{
			AnalyzedCount: st.Stats.AnalyzedCount,
			TotalCount:    st.Stats.TotalCount,
			AvgBPM:        st.Stats.AvgBPM,
			AvgEnergy:     st.Stats.AvgEnergy,
			AvgBrightness: st.Stats.AvgBrightness,
			MinBPM:        st.Stats.MinBPM,
			MaxBPM:        st.Stats.MaxBPM,
			MoodCounts:    moods,
		}
	}
	return api
}

func (s *Server) respondSonicStatus(w http.ResponseWriter, r *http.Request) {
	resp := subsonic.NewResponse(nil)
	resp.SonicStatus = sonicStatusToAPI(s.sonic.Status(r.Context()))
	s.respond(w, r, resp)
}

func (s *Server) respondSonicStatusForLibraries(w http.ResponseWriter, r *http.Request, libraryIDs []int) {
	resp := subsonic.NewResponse(nil)
	resp.SonicStatus = sonicStatusToAPI(s.sonic.StatusForLibraries(r.Context(), libraryIDs))
	s.respond(w, r, resp)
}

func parseOptionalLibraryIDParam(r *http.Request) (int, error) {
	raw := strings.TrimSpace(r.URL.Query().Get("libraryId"))
	if raw == "" && r.Form != nil {
		raw = strings.TrimSpace(r.Form.Get("libraryId"))
	}
	if raw == "" {
		return 0, nil
	}
	id, err := strconv.Atoi(raw)
	if err != nil || id <= 0 {
		return 0, errors.New("invalid libraryId")
	}
	return id, nil
}

func (s *Server) ensureSonicReady(w http.ResponseWriter, r *http.Request) bool {
	if s.sonic == nil {
		s.respondError(w, r, &types.Error{
			Code:    subsonic.ErrGeneric,
			Message: "sonic analyzer is not initialized",
		})
		return false
	}
	return true
}

func (s *Server) sonicStatusHandler(w http.ResponseWriter, r *http.Request) {
	if !s.ensureSonicReady(w, r) {
		return
	}
	user := subsonic.UserFromContext(r.Context())
	if user == nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrForbidden))
		return
	}
	libraryID, err := parseOptionalLibraryIDParam(r)
	if err != nil {
		s.respondError(w, r, &types.Error{
			Code:    subsonic.ErrGeneric,
			Message: err.Error(),
		})
		return
	}
	if libraryID > 0 {
		if !canAccessLibrary(user, libraryID) {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrForbidden))
			return
		}
		s.respondSonicStatusForLibraries(w, r, []int{libraryID})
		return
	}
	if !user.AdminRole {
		s.respondSonicStatusForLibraries(w, r, user.Folder)
		return
	}
	s.respondSonicStatus(w, r)
}

func (s *Server) sonicInstallHandler(w http.ResponseWriter, r *http.Request) {
	if !s.ensureSonicReady(w, r) {
		return
	}
	if err := s.sonic.Install(s.bgCtx); err != nil {
		s.respondError(w, r, &types.Error{
			Code:    subsonic.ErrGeneric,
			Message: err.Error(),
		})
		return
	}
	s.respondSonicStatus(w, r)
}

func (s *Server) sonicUninstallHandler(w http.ResponseWriter, r *http.Request) {
	if !s.ensureSonicReady(w, r) {
		return
	}
	if err := s.sonic.Uninstall(); err != nil {
		s.respondError(w, r, &types.Error{
			Code:    subsonic.ErrGeneric,
			Message: err.Error(),
		})
		return
	}
	s.respondSonicStatus(w, r)
}

func (s *Server) sonicConfigHandler(w http.ResponseWriter, r *http.Request) {
	if !s.ensureSonicReady(w, r) {
		return
	}
	var body struct {
		Enabled     *bool `json:"enabled"`
		AutoAnalyze *bool `json:"autoAnalyze"`
		Workers     *int  `json:"workers"`
	}
	if err := decodeJSONBody(r, &body); err != nil {
		s.respondError(w, r, &types.Error{
			Code:    subsonic.ErrGeneric,
			Message: "invalid JSON body: " + err.Error(),
		})
		return
	}
	cfg := s.sonic.Config()
	if body.Enabled != nil {
		cfg.Enabled = *body.Enabled
	}
	if body.AutoAnalyze != nil {
		cfg.AutoAnalyze = *body.AutoAnalyze
	}
	if body.Workers != nil {
		cfg.Workers = *body.Workers
	}
	if _, err := s.sonic.UpdateConfig(cfg); err != nil {
		s.respondError(w, r, &types.Error{
			Code:    subsonic.ErrGeneric,
			Message: err.Error(),
		})
		return
	}
	s.respondSonicStatus(w, r)
}

func (s *Server) sonicAnalyzeHandler(w http.ResponseWriter, r *http.Request) {
	if !s.ensureSonicReady(w, r) {
		return
	}
	user := subsonic.UserFromContext(r.Context())
	if user == nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrForbidden))
		return
	}
	force := isTruthyParam(r.URL.Query().Get("force"))
	if !force && r.Form != nil {
		force = isTruthyParam(r.Form.Get("force"))
	}
	libraryID, err := parseOptionalLibraryIDParam(r)
	if err != nil {
		s.respondError(w, r, &types.Error{
			Code:    subsonic.ErrGeneric,
			Message: err.Error(),
		})
		return
	}
	if r.Body != nil {
		var body struct {
			Force     bool `json:"force"`
			LibraryID int  `json:"libraryId"`
		}
		if err := decodeJSONBody(r, &body); err == nil {
			if body.Force {
				force = true
			}
			if body.LibraryID < 0 {
				s.respondError(w, r, &types.Error{
					Code:    subsonic.ErrGeneric,
					Message: "invalid libraryId",
				})
				return
			}
			if body.LibraryID > 0 && libraryID == 0 {
				libraryID = body.LibraryID
			}
		} else if !errors.Is(err, io.EOF) {
			s.respondError(w, r, &types.Error{
				Code:    subsonic.ErrGeneric,
				Message: "invalid JSON body: " + err.Error(),
			})
			return
		}
	}

	if libraryID > 0 {
		if !canAccessLibrary(user, libraryID) {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrForbidden))
			return
		}
		libs := []int{libraryID}
		if err := s.sonic.StartAnalysisForLibraries(s.bgCtx, libs, force); err != nil {
			s.respondError(w, r, &types.Error{
				Code:    subsonic.ErrGeneric,
				Message: err.Error(),
			})
			return
		}
		s.respondSonicStatusForLibraries(w, r, libs)
		return
	}

	if !user.AdminRole {
		if len(user.Folder) == 0 {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrForbidden))
			return
		}
		if err := s.sonic.StartAnalysisForLibraries(s.bgCtx, user.Folder, force); err != nil {
			s.respondError(w, r, &types.Error{
				Code:    subsonic.ErrGeneric,
				Message: err.Error(),
			})
			return
		}
		s.respondSonicStatusForLibraries(w, r, user.Folder)
		return
	}

	if err := s.sonic.StartAnalysis(s.bgCtx, force); err != nil {
		s.respondError(w, r, &types.Error{
			Code:    subsonic.ErrGeneric,
			Message: err.Error(),
		})
		return
	}
	s.respondSonicStatus(w, r)
}

func (s *Server) sonicStopHandler(w http.ResponseWriter, r *http.Request) {
	if !s.ensureSonicReady(w, r) {
		return
	}
	s.sonic.StopAnalysis()
	s.respondSonicStatus(w, r)
}
