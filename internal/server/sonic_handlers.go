package server

import (
	"context"
	"errors"
	"io"
	"math/rand"
	"net/http"
	"sort"
	"strconv"
	"time"

	"github.com/rapidfuge/onzoku/internal/db"
	"github.com/rapidfuge/onzoku/internal/integrations"
	"github.com/rapidfuge/onzoku/internal/sonic"
	"github.com/rapidfuge/onzoku/internal/subsonic"
	"github.com/rapidfuge/onzoku/internal/types"
)

const (
	sonicDefaultCount     = 10
	sonicPathDefaultCount = 25
	sonicCandidateTTL     = time.Hour
	sonicOverscanMin      = 30
)

var errAudioMuseNoMatch = errors.New("anchor not found in audiomuse")

type sonicPoolEntry struct {
	pool []integrations.AudioMuseSimilar
	at   time.Time
}

type sonicCandidate struct {
	t        *db.TrackModel
	distance float64
}

func (s *Server) audioMuseClient(ctx context.Context) (*integrations.AudioMuseClient, bool) {
	client := integrations.NewAudioMuseClient(s.config.AudioMuseURL, s.config.AudioMuseToken)
	if client.Enabled() {
		return client, true
	}
	link, err := s.store.Integrations.GetAudioMuseLink(ctx)
	if err != nil || link == nil {
		return nil, false
	}
	return integrations.NewAudioMuseClient(link.URL, link.APIToken), true
}

func (s *Server) respondNotLinked(w http.ResponseWriter, r *http.Request) {
	http.NotFound(w, r)
}

func (s *Server) resolveAudioMuseItem(ctx context.Context, client *integrations.AudioMuseClient, t *db.TrackModel) (string, error) {
	hits, err := client.SearchTracks(ctx, t.Title, t.Artist)
	if err != nil {
		return "", err
	}
	for _, h := range hits {
		if normTitle(h.Title) == normTitle(t.Title) && normTitle(h.Author) == normTitle(t.Artist) {
			return h.ItemID, nil
		}
	}
	if len(hits) == 1 {
		return hits[0].ItemID, nil
	}
	return "", errAudioMuseNoMatch
}

func (s *Server) sonicOverscanPool(ctx context.Context, client *integrations.AudioMuseClient, itemID string, count int) ([]integrations.AudioMuseSimilar, error) {
	overscan := count * 3
	if overscan < sonicOverscanMin {
		overscan = sonicOverscanMin
	}
	key := itemID + "|" + strconv.Itoa(overscan)
	s.sonicMu.Lock()
	if e, ok := s.sonicCache[key]; ok && time.Since(e.at) < sonicCandidateTTL {
		s.sonicMu.Unlock()
		return e.pool, nil
	}
	s.sonicMu.Unlock()

	pool, err := client.SimilarTracks(ctx, itemID, overscan)
	if err != nil {
		return nil, err
	}
	s.sonicMu.Lock()
	if s.sonicCache == nil {
		s.sonicCache = map[string]*sonicPoolEntry{}
	}
	s.sonicCache[key] = &sonicPoolEntry{pool: pool, at: time.Now()}
	if len(s.sonicCache) > 64 {
		for k, e := range s.sonicCache {
			if time.Since(e.at) >= sonicCandidateTTL {
				delete(s.sonicCache, k)
			}
		}
	}
	s.sonicMu.Unlock()
	return pool, nil
}

func buildSonicMix(cands []sonicCandidate, count int) []sonicCandidate {
	if len(cands) <= count {
		return cands
	}
	quartile := len(cands) / 4
	if quartile < 1 {
		quartile = 1
	}
	if quartile >= count {
		return cands[:count]
	}
	always := cands[:quartile]
	rest := cands[quartile:]
	want := count - len(always)
	if want > len(rest) {
		want = len(rest)
	}
	picked := make([]sonicCandidate, 0, want)
	for _, i := range rand.Perm(len(rest))[:want] {
		picked = append(picked, rest[i])
	}
	final := append(always, picked...)
	sort.Slice(final, func(i, j int) bool { return final[i].distance < final[j].distance })
	return final
}

func (s *Server) localSonicSimilar(ctx context.Context, userID, anchorID string, count int) ([]sonicCandidate, bool) {
	if s.store == nil || s.store.Sonic == nil {
		return nil, false
	}
	anchor, err := s.store.Sonic.Get(ctx, anchorID)
	if err != nil || anchor == nil || len(anchor.Embedding) == 0 {
		return nil, false
	}
	all, err := s.store.Sonic.ListForUser(ctx, userID)
	if err != nil || len(all) == 0 {
		return nil, false
	}
	others := make([]db.SonicEmbedding, 0, len(all))
	for _, emb := range all {
		if emb.MediaFileID == anchorID {
			continue
		}
		others = append(others, emb)
	}
	if len(others) == 0 {
		return nil, false
	}

	overscan := count * 3
	if overscan < sonicOverscanMin {
		overscan = sonicOverscanMin
	}
	hits := sonic.FindSimilar(anchor.Embedding, others, overscan)
	if len(hits) == 0 {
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
		cands = append(cands, sonicCandidate{t: t, distance: dist})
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

	anchor, anchorErr := s.store.Tracks.GetTrack(ctx, user.ID, id)
	if anchorErr == nil && anchor != nil {
		if cands, ok := s.localSonicSimilar(ctx, user.ID, anchor.ID, count); ok {
			mix := buildSonicMix(cands, count)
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
			return
		}
	}

	client, ok := s.audioMuseClient(ctx)
	if !ok {
		s.respondNotLinked(w, r)
		return
	}

	if anchorErr != nil || anchor == nil {
		s.log.Debug("getSonicSimilarTracks: unknown track id", "id", id, "user", user.ID)
		s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
		return
	}
	itemID, err := s.resolveAudioMuseItem(ctx, client, anchor)
	if err != nil {
		s.log.Debug("getSonicSimilarTracks: anchor not in audiomuse", "id", id, "err", err)
		s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
		return
	}
	pool, err := s.sonicOverscanPool(ctx, client, itemID, count)
	if err != nil {
		s.log.Debug("getSonicSimilarTracks: similar_tracks", "id", id, "err", err)
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}

	visible, err := s.store.Tracks.GetVisibleTracks(ctx, user.ID)
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	local := make(map[string]*db.TrackModel, len(visible))
	for _, t := range visible {
		if t.ID == anchor.ID {
			continue
		}
		local[normTitle(t.Artist)+"|"+normTitle(t.Title)] = t
	}
	cands := make([]sonicCandidate, 0, len(pool))
	for _, sim := range pool {
		if sim.ItemID == itemID {
			continue
		}
		if t, ok := local[normTitle(sim.Author)+"|"+normTitle(sim.Title)]; ok {
			cands = append(cands, sonicCandidate{t: t, distance: sim.Distance})
		}
	}

	mix := buildSonicMix(cands, count)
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
	if startID == endID {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}

	start, startErr := s.store.Tracks.GetTrack(ctx, user.ID, startID)
	end, endErr := s.store.Tracks.GetTrack(ctx, user.ID, endID)

	if startErr == nil && start != nil && endErr == nil && end != nil && s.store.Sonic != nil {
		startEmb, sErr := s.store.Sonic.Get(ctx, start.ID)
		endEmb, eErr := s.store.Sonic.Get(ctx, end.ID)
		if sErr == nil && eErr == nil && startEmb != nil && endEmb != nil &&
			len(startEmb.Embedding) > 0 && len(startEmb.Embedding) == len(endEmb.Embedding) {
			if all, lErr := s.store.Sonic.ListForUser(ctx, user.ID); lErr == nil && len(all) > 0 {
				hits := sonic.FindPath(startEmb.Embedding, endEmb.Embedding, all, count)
				if len(hits) > 0 {
					ids := make([]string, 0, len(hits))
					for _, h := range hits {
						ids = append(ids, h.MediaFileID)
					}
					if tracksByID, tErr := s.store.Tracks.GetTracksByIDs(ctx, user.ID, ids); tErr == nil {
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
						if len(out) >= 2 {
							resp := subsonic.NewResponse(nil)
							resp.SonicMatch = out
							s.respond(w, r, resp)
							return
						}
					}
				}
			}
		}
	}

	client, ok := s.audioMuseClient(ctx)
	if !ok {
		s.respondNotLinked(w, r)
		return
	}

	if startErr != nil || start == nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
		return
	}
	if endErr != nil || end == nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
		return
	}
	startItem, err := s.resolveAudioMuseItem(ctx, client, start)
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
		return
	}
	endItem, err := s.resolveAudioMuseItem(ctx, client, end)
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
		return
	}

	path, err := client.FindPath(ctx, startItem, endItem, count)
	if err != nil {
		s.log.Debug("findSonicPath: find_path", "start", startID, "end", endID, "err", err)
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	if len(path.Path) == 0 {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
		return
	}

	visible, err := s.store.Tracks.GetVisibleTracks(ctx, user.ID)
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	local := make(map[string]*db.TrackModel, len(visible))
	for _, t := range visible {
		local[normTitle(t.Artist)+"|"+normTitle(t.Title)] = t
	}

	var startEmb []float64
	if len(path.Path) > 0 {
		startEmb = path.Path[0].Embedding
	}

	out := make([]types.SonicMatch, 0, len(path.Path))
	seen := make(map[string]bool, len(path.Path))
	for i, node := range path.Path {
		var t *db.TrackModel
		switch {
		case i == 0:
			t = start
		case i == len(path.Path)-1:
			t = end
		default:
			t = local[normTitle(node.Author)+"|"+normTitle(node.Title)]
		}
		if t == nil || t.ID == "" {
			continue
		}
		if seen[t.ID] {
			continue
		}
		seen[t.ID] = true
		similarity := integrations.CosineSimilarity(node.Embedding, startEmb)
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

func (s *Server) onzokuAudioMuseLinkHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	url := r.Form.Get("url")
	token := r.Form.Get("apiToken")
	if url == "" {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		return
	}
	client := integrations.NewAudioMuseClient(url, token)
	if err := client.Health(ctx); err != nil {
		s.log.Info("audiomuse link: health check failed", "url", url, "err", err)
		s.respondError(w, r, subsonic.NewError(subsonic.ErrUnauthorized))
		return
	}
	if err := s.store.Integrations.SetAudioMuseLink(ctx, &db.AudioMuseLink{
		URL:      url,
		APIToken: token,
		LinkedAt: time.Now(),
	}); err != nil {
		s.log.Error("audiomuse link: store", "err", err)
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	s.log.Info("audiomuse linked", "url", url)
	s.scanner.StartAudioMuseMoods()
	resp := subsonic.NewResponse(nil)
	resp.Integrations = &types.Integrations{
		AudioMuse: &types.AudioMuseStatus{Linked: true, Username: url},
	}
	s.respond(w, r, resp)
}

func (s *Server) onzokuAudioMuseUnlinkHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if err := s.store.Integrations.DeleteAudioMuseLink(ctx); err != nil {
		s.log.Error("audiomuse unlink: delete", "err", err)
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	s.log.Info("audiomuse unlinked")
	resp := subsonic.NewResponse(nil)
	resp.Integrations = &types.Integrations{
		AudioMuse: &types.AudioMuseStatus{Linked: false},
	}
	s.respond(w, r, resp)
}

func sonicStatusToAPI(st sonic.Status) *types.SonicStatus {
	return &types.SonicStatus{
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
}

func (s *Server) respondSonicStatus(w http.ResponseWriter, r *http.Request) {
	resp := subsonic.NewResponse(nil)
	resp.SonicStatus = sonicStatusToAPI(s.sonic.Status(r.Context()))
	s.respond(w, r, resp)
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
	force := isTruthyParam(r.URL.Query().Get("force"))
	if !force && r.Form != nil {
		force = isTruthyParam(r.Form.Get("force"))
	}
	if r.Body != nil {
		var body struct {
			Force bool `json:"force"`
		}
		if err := decodeJSONBody(r, &body); err == nil {
			if body.Force {
				force = true
			}
		} else if !errors.Is(err, io.EOF) {
			s.respondError(w, r, &types.Error{
				Code:    subsonic.ErrGeneric,
				Message: "invalid JSON body: " + err.Error(),
			})
			return
		}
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
