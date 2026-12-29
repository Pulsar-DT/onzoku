package server

import (
	"context"
	"errors"
	"io"
	"math"
	"math/rand/v2"
	"net/http"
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
// Maximal Marginal Relevance (MMR) combined with artist/album spacing and caps so mixes stay
// tightly matched to the anchor without repeating the same album, artist, or hub tracks.
// When rng is non-nil, temperature-scaled softmax sampling (with quality floor) is used for
// fresh, varied mixes; when rng is nil, selection is deterministic argmax.
func selectDiverseSonicMix(cands []sonicCandidate, anchorArtistKey string, count int, rng *rand.Rand) []sonicCandidate {
	return selectDiverseSonicMixWithNovelty(cands, anchorArtistKey, count, rng, nil)
}

func selectDiverseSonicMixWithNovelty(
	cands []sonicCandidate,
	anchorArtistKey string,
	count int,
	rng *rand.Rand,
	recentPenalty map[string]float64,
) []sonicCandidate {
	if count <= 0 || len(cands) == 0 {
		return nil
	}

	limit := count
	if limit > len(cands) {
		limit = len(cands)
	}

	const (
		mmrLambda        = 0.78
		albumPenalty     = 0.18
		artistPenalty    = 0.12
		anchorArtPenalty = 0.08
		minArtistSpacing = 2
		maxPerAlbum      = 2
		qualityFloor     = 0.14
		temperature      = 0.055
	)

	maxPerArtist := count / 6
	if maxPerArtist < 2 {
		maxPerArtist = 2
	}

	n := len(cands)
	used := make([]bool, n)
	scores := make([]float64, n)
	artistKeys := make([]string, n)
	albumKeys := make([]string, n)
	for i, c := range cands {
		artistKeys[i] = sonicArtistKey(c.t)
		albumKeys[i] = sonicAlbumKey(c.t)
	}

	artistCounts := make(map[string]int)
	albumCounts := make(map[string]int)
	lastArtistPos := make(map[string]int)
	selected := make([]sonicCandidate, 0, limit)
	eligible := make([]int, 0, n)

	for step := 0; step < limit; step++ {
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

			arKey := artistKeys[i]
			alKey := albumKeys[i]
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
			if len(recentPenalty) > 0 && c.t != nil {
				if pen := recentPenalty[c.t.ID]; pen > 0 {
					score -= pen
				}
			}
			scores[i] = score
		}

		// Tier 1: strict artist spacing + album/artist caps.
		eligible = eligible[:0]
		for i := range cands {
			if used[i] {
				continue
			}
			arKey := artistKeys[i]
			alKey := albumKeys[i]
			if alKey != "" && albumCounts[alKey] >= maxPerAlbum {
				continue
			}
			if arKey != "" {
				if artistCounts[arKey] >= maxPerArtist {
					continue
				}
				if prev, seen := lastArtistPos[arKey]; seen && (step-prev) <= minArtistSpacing {
					continue
				}
			}
			eligible = append(eligible, i)
		}

		// Tier 2: relax spacing window if pool is constrained, keep album/artist caps.
		if len(eligible) == 0 {
			for i := range cands {
				if used[i] {
					continue
				}
				arKey := artistKeys[i]
				alKey := albumKeys[i]
				if alKey != "" && albumCounts[alKey] >= maxPerAlbum {
					continue
				}
				if arKey != "" && artistCounts[arKey] >= maxPerArtist {
					continue
				}
				eligible = append(eligible, i)
			}
		}

		// Tier 3: relax all caps so we still fill up to count when pool is small.
		if len(eligible) == 0 {
			for i := range cands {
				if !used[i] {
					eligible = append(eligible, i)
				}
			}
		}

		if len(eligible) == 0 {
			break
		}

		bestIdx := eligible[0]
		bestScore := scores[bestIdx]
		for _, idx := range eligible[1:] {
			sc := scores[idx]
			if sc > bestScore || (sc == bestScore && cands[idx].t.ID < cands[bestIdx].t.ID) {
				bestScore = sc
				bestIdx = idx
			}
		}

		if rng != nil && len(eligible) > 1 {
			minAllowed := bestScore - qualityFloor
			var sumW float64
			weights := make([]float64, 0, len(eligible))
			candIdxs := make([]int, 0, len(eligible))
			for _, idx := range eligible {
				sc := scores[idx]
				if sc < minAllowed {
					continue
				}
				w := math.Exp((sc - bestScore) / temperature)
				sumW += w
				weights = append(weights, w)
				candIdxs = append(candIdxs, idx)
			}
			if len(candIdxs) > 0 && sumW > 0 {
				r := rng.Float64() * sumW
				acc := 0.0
				bestIdx = candIdxs[len(candIdxs)-1]
				for k, w := range weights {
					acc += w
					if r <= acc {
						bestIdx = candIdxs[k]
						break
					}
				}
			}
		}

		used[bestIdx] = true
		chosen := cands[bestIdx]
		selected = append(selected, chosen)
		if arKey := artistKeys[bestIdx]; arKey != "" {
			artistCounts[arKey]++
			lastArtistPos[arKey] = step
		}
		if alKey := albumKeys[bestIdx]; alKey != "" {
			albumCounts[alKey]++
		}
	}

	return selected
}

func buildSonicMix(cands []sonicCandidate, anchorArtistKey string, count int) []sonicCandidate {
	return selectDiverseSonicMix(cands, anchorArtistKey, count, newFreshRand())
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
	cache := s.ensureSonicCache()
	hits, ok, err := cache.SimilarForTrack(ctx, s.store.Sonic, userID, anchorID, overscan, true)
	if err != nil || !ok || len(hits) == 0 {
		return nil, false
	}

	ids := make([]string, 0, len(hits)+1)
	ids = append(ids, anchorID)
	for _, h := range hits {
		ids = append(ids, h.MediaFileID)
	}
	tracksByID, err := s.store.Tracks.GetTracksByIDs(ctx, userID, ids)
	if err != nil {
		return nil, false
	}

	dedup := newRecordingDedupTracker()
	dedup.addID(anchorID)
	if anchorTrack := tracksByID[anchorID]; anchorTrack != nil {
		anchorVec := cache.TrackStdEmbedding(ctx, s.store.Sonic, userID, anchorID)
		dedup.add(anchorTrack, anchorVec)
	}

	cands := make([]sonicCandidate, 0, len(hits))
	for _, h := range hits {
		t := tracksByID[h.MediaFileID]
		if t == nil {
			continue
		}
		if !dedup.allowAndAdd(t, h.StdEmbedding) {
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
	dedup := newRecordingDedupTracker()
	cands := make([]sonicCandidate, 0, len(hits))
	for _, h := range hits {
		t := tracksByID[h.MediaFileID]
		if t == nil {
			continue
		}
		if !dedup.allowAndAdd(t, h.StdEmbedding) {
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

	var (
		rng           *rand.Rand
		recentPenalty map[string]float64
		explicitSeed  bool
	)
	if rawSeed := strings.TrimSpace(r.Form.Get("seed")); rawSeed != "" {
		if sv, err := strconv.ParseInt(rawSeed, 10, 64); err == nil {
			rng = newSeededRand(sv)
			explicitSeed = true
		}
	}
	if !explicitSeed {
		rng = newFreshRand()
		recentPenalty = s.recentRadioPenaltyMap(user.ID)
	}

	mix := selectDiverseSonicMixWithNovelty(cands, sonicArtistKey(anchor), count, rng, recentPenalty)
	out := make([]types.SonicMatch, 0, len(mix))
	servedIDs := make([]string, 0, len(mix))
	for _, c := range mix {
		similarity := 1 - c.distance
		if similarity < 0 {
			similarity = 0
		} else if similarity > 1 {
			similarity = 1
		}
		out = append(out, types.SonicMatch{Entry: c.t.ToAPI(), Similarity: similarity})
		servedIDs = append(servedIDs, c.t.ID)
	}
	if !explicitSeed && len(servedIDs) > 0 {
		s.recordRecentRadio(user.ID, servedIDs)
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
