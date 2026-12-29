package server

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/pulsar-dt/onzoku/internal/db"
	"github.com/pulsar-dt/onzoku/internal/sonic"
	"github.com/pulsar-dt/onzoku/internal/subsonic"
	"github.com/pulsar-dt/onzoku/internal/types"
)

type sonicMixJSONEnvelope struct {
	SubsonicResponse sonicMixSubsonicResponse `json:"subsonic-response"`
}

type sonicMixSubsonicResponse struct {
	XMLName         xml.Name     `json:"-" xml:"http://subsonic.org/restapi subsonic-response"`
	Status          string       `json:"status" xml:"status,attr"`
	Version         string       `json:"version" xml:"version,attr"`
	Type            string       `json:"type,omitempty" xml:"type,attr,omitempty"`
	ServerVersion   string       `json:"serverVersion,omitempty" xml:"serverVersion,attr,omitempty"`
	OpenSubsonic    bool         `json:"openSubsonic,omitempty" xml:"openSubsonic,attr,omitempty"`
	Songs           *types.Songs `json:"songs" xml:"songs"`
	SeedCount       int          `json:"seedCount,omitempty" xml:"seedCount,attr,omitempty"`
	RespectFeedback bool         `json:"respectFeedback" xml:"respectFeedback,attr"`
}

type sonicMixRequestBody struct {
	SeedTrackID      string   `json:"seedTrackId"`
	SeedTrackIDs     []string `json:"seedTrackIds"`
	PlaylistID       string   `json:"playlistId"`
	ExcludeTrackID   string   `json:"excludeTrackId"`
	ExcludeTrackIDs  []string `json:"excludeTrackIds"`
	NegativeTrackID  string   `json:"negativeTrackId"`
	NegativeTrackIDs []string `json:"negativeTrackIds"`
	NegativeWeight   *float64 `json:"negativeWeight"`
	LibraryID        int      `json:"libraryId"`
	Count            int      `json:"count"`
	RecencyHours     *float64 `json:"recencyHours"`
	RespectFeedback  *bool    `json:"respectFeedback"`
	ArtistSpacing    *int     `json:"artistSpacing"`
	MaxPerArtist     int      `json:"maxPerArtist"`
	Seed             int64    `json:"seed"`
	Deterministic    *bool    `json:"deterministic"`
}

type parsedSonicMixRequest struct {
	query           sonic.MixQuery
	playlistID      string
	libraryID       int
	hasExplicitSeed bool
}

func sonicMixMultiParam(r *http.Request, keys ...string) []string {
	var out []string
	appendSplit := func(raw string) {
		for _, part := range strings.Split(raw, ",") {
			if s := strings.TrimSpace(part); s != "" {
				out = append(out, s)
			}
		}
	}
	q := r.URL.Query()
	for _, k := range keys {
		for _, v := range q[k] {
			appendSplit(v)
		}
		if r.Form != nil {
			// Avoid duplicating values already read from URL.Query when r.Form includes query params.
			if len(q[k]) == 0 {
				for _, v := range r.Form[k] {
					appendSplit(v)
				}
			}
		}
	}
	return out
}

func parseOptionalBoolParam(r *http.Request, key string) (*bool, error) {
	raw := sonicRadioParam(r, key)
	if raw == "" {
		return nil, nil
	}
	switch strings.ToLower(raw) {
	case "true", "1", "yes", "on":
		v := true
		return &v, nil
	case "false", "0", "no", "off":
		v := false
		return &v, nil
	default:
		return nil, fmt.Errorf("invalid %s: %q", key, raw)
	}
}

func parseSonicMixRequest(r *http.Request) (parsedSonicMixRequest, error) {
	req := parsedSonicMixRequest{
		query: sonic.MixQuery{
			UseDescriptors: true,
			Feedback:       sonic.DefaultFeedbackConfig(),
		},
	}

	if r.Body != nil && r.Method == http.MethodPost {
		var body sonicMixRequestBody
		if err := decodeJSONBody(r, &body); err != nil && !errors.Is(err, io.EOF) {
			return req, fmt.Errorf("invalid JSON body: %w", err)
		}
		if body.SeedTrackID != "" {
			for _, part := range strings.Split(body.SeedTrackID, ",") {
				if s := strings.TrimSpace(part); s != "" {
					req.query.SeedTrackIDs = append(req.query.SeedTrackIDs, s)
				}
			}
		}
		req.query.SeedTrackIDs = append(req.query.SeedTrackIDs, body.SeedTrackIDs...)
		req.playlistID = strings.TrimSpace(body.PlaylistID)

		if body.ExcludeTrackID != "" {
			for _, part := range strings.Split(body.ExcludeTrackID, ",") {
				if s := strings.TrimSpace(part); s != "" {
					req.query.ExcludeTrackIDs = append(req.query.ExcludeTrackIDs, s)
				}
			}
		}
		req.query.ExcludeTrackIDs = append(req.query.ExcludeTrackIDs, body.ExcludeTrackIDs...)

		if body.NegativeTrackID != "" {
			for _, part := range strings.Split(body.NegativeTrackID, ",") {
				if s := strings.TrimSpace(part); s != "" {
					req.query.NegativeTrackIDs = append(req.query.NegativeTrackIDs, s)
				}
			}
		}
		req.query.NegativeTrackIDs = append(req.query.NegativeTrackIDs, body.NegativeTrackIDs...)

		if body.NegativeWeight != nil {
			req.query.NegativeWeight = *body.NegativeWeight
			req.query.HasNegWeight = true
		}
		if body.LibraryID < 0 {
			return req, errors.New("invalid libraryId")
		}
		req.libraryID = body.LibraryID
		req.query.Count = body.Count
		if body.RecencyHours != nil {
			req.query.Feedback.RecencyHours = *body.RecencyHours
		}
		if body.RespectFeedback != nil {
			req.query.Feedback.Enabled = *body.RespectFeedback
		}
		if body.ArtistSpacing != nil {
			req.query.ArtistSpacing = *body.ArtistSpacing
			req.query.HasSpacing = true
		}
		req.query.MaxPerArtist = body.MaxPerArtist
		if body.Seed != 0 {
			req.query.Seed = body.Seed
			req.hasExplicitSeed = true
		}
		if body.Deterministic != nil {
			req.query.Deterministic = *body.Deterministic
		}
	}

	req.query.SeedTrackIDs = append(req.query.SeedTrackIDs, sonicMixMultiParam(r, "seedTrackId", "seedTrackIds")...)
	req.query.ExcludeTrackIDs = append(req.query.ExcludeTrackIDs, sonicMixMultiParam(r, "excludeTrackId", "excludeTrackIds")...)
	req.query.NegativeTrackIDs = append(req.query.NegativeTrackIDs, sonicMixMultiParam(r, "negativeTrackId", "negativeTrackIds")...)

	if v := sonicRadioParam(r, "playlistId"); v != "" {
		req.playlistID = v
	}
	if libID, err := parseOptionalLibraryIDParam(r); err != nil {
		return req, err
	} else if libID > 0 {
		req.libraryID = libID
	}
	if raw := sonicRadioParam(r, "count"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n <= 0 {
			return req, fmt.Errorf("invalid count: %q", raw)
		}
		req.query.Count = n
	}
	if raw := sonicRadioParam(r, "artistSpacing"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 0 {
			return req, fmt.Errorf("invalid artistSpacing: %q", raw)
		}
		req.query.ArtistSpacing = n
		req.query.HasSpacing = true
	}
	if raw := sonicRadioParam(r, "maxPerArtist"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 0 {
			return req, fmt.Errorf("invalid maxPerArtist: %q", raw)
		}
		req.query.MaxPerArtist = n
	}
	if v, err := parseOptionalFloatParam(r, "recencyHours"); err != nil {
		return req, err
	} else if v != nil {
		req.query.Feedback.RecencyHours = *v
	}
	if v, err := parseOptionalFloatParam(r, "negativeWeight"); err != nil {
		return req, err
	} else if v != nil {
		req.query.NegativeWeight = *v
		req.query.HasNegWeight = true
	}
	if v, err := parseOptionalBoolParam(r, "respectFeedback"); err != nil {
		return req, err
	} else if v != nil {
		req.query.Feedback.Enabled = *v
	}
	if raw := sonicRadioParam(r, "seed"); raw != "" {
		n, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			return req, fmt.Errorf("invalid seed: %q", raw)
		}
		req.query.Seed = n
		req.hasExplicitSeed = true
	}
	if v, err := parseOptionalBoolParam(r, "deterministic"); err != nil {
		return req, err
	} else if v != nil {
		req.query.Deterministic = *v
	}

	return req, nil
}

func (s *Server) loadMixPlaylistSeedIDs(ctx context.Context, user *types.User, playlistID string, libraryID int) ([]string, *types.Error) {
	if strings.HasPrefix(playlistID, db.SmartPlaylistIDPrefix) {
		rawID := strings.TrimPrefix(playlistID, db.SmartPlaylistIDPrefix)
		sp, err := s.store.SmartPlaylists.Get(ctx, rawID)
		if err != nil || sp == nil {
			return nil, subsonic.NewError(subsonic.ErrDataNotFound)
		}
		if !user.AdminRole && !sp.Public && sp.UserID != user.ID {
			return nil, subsonic.NewError(subsonic.ErrUnauthorized)
		}
		_, tracks, err := s.smartPlaylistToAPI(ctx, user.ID, sp)
		if err != nil {
			return nil, subsonic.NewError(subsonic.ErrGeneric)
		}
		ids := make([]string, 0, len(tracks))
		for _, t := range tracks {
			if t == nil {
				continue
			}
			if libraryID > 0 && (!t.LibraryID.Valid || int(t.LibraryID.Int64) != libraryID) {
				continue
			}
			ids = append(ids, t.ID)
		}
		return ids, nil
	}

	model, err := s.store.Playlists.GetPlaylist(ctx, playlistID)
	if err != nil || model == nil {
		return nil, subsonic.NewError(subsonic.ErrDataNotFound)
	}
	canRead, rErr := s.canReadPlaylist(ctx, user, model)
	if rErr != nil {
		return nil, subsonic.NewError(subsonic.ErrGeneric)
	}
	if !canRead {
		return nil, subsonic.NewError(subsonic.ErrUnauthorized)
	}
	tracks, err := s.store.Playlists.GetPlaylistTracks(ctx, user.ID, playlistID)
	if err != nil {
		return nil, subsonic.NewError(subsonic.ErrGeneric)
	}
	ids := make([]string, 0, len(tracks))
	for _, t := range tracks {
		if t == nil {
			continue
		}
		if libraryID > 0 && (!t.LibraryID.Valid || int(t.LibraryID.Int64) != libraryID) {
			continue
		}
		ids = append(ids, t.ID)
	}
	return ids, nil
}

// sonicMixHandler serves GET/POST /rest/onzoku/sonic/mix (#X-16 & #X-18).
// It computes a multi-seed L2-normalized centroid sonic mix (with optional
// Rocchio negative-seed repulsion), applies per-user implicit feedback
// modifiers (recency decay, low-rating exclusion, starred/high-rating boost),
// enforces per-user library access scoping and artist diversity spacing, and
// returns a Subsonic `songs` JSON/XML response.
func (s *Server) sonicMixHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)
	if user == nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrUnauthorized))
		return
	}

	parsed, err := parseSonicMixRequest(r)
	if err != nil {
		s.respondError(w, r, &types.Error{
			Code:    subsonic.ErrGeneric,
			Message: err.Error(),
		})
		return
	}

	if parsed.libraryID > 0 && !canAccessLibrary(user, parsed.libraryID) {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrForbidden))
		return
	}

	resolvedQ, err := sonic.ResolveMixQuery(parsed.query)
	if err != nil {
		s.respondError(w, r, &types.Error{
			Code:    subsonic.ErrGeneric,
			Message: err.Error(),
		})
		return
	}

	if len(resolvedQ.SeedTrackIDs) == 0 && parsed.playlistID == "" {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		return
	}

	if s.store == nil || s.store.Sonic == nil {
		s.respondSonicMix(w, r, nil, 0, resolvedQ.Feedback.Enabled)
		return
	}

	// 1. Validate explicit seed tracks against the user's visible libraries.
	explicitSeeds := resolvedQ.SeedTrackIDs
	visibleSeedIDs := make([]string, 0, len(explicitSeeds))
	seedTrackModels := make([]*db.TrackModel, 0, len(explicitSeeds))
	if len(explicitSeeds) > 0 {
		found, fErr := s.store.Tracks.GetTracksByIDsInLibrary(ctx, user.ID, explicitSeeds, parsed.libraryID)
		if fErr != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
		for _, id := range explicitSeeds {
			if t := found[id]; t != nil {
				visibleSeedIDs = append(visibleSeedIDs, id)
				seedTrackModels = append(seedTrackModels, t)
			}
		}
		if len(visibleSeedIDs) == 0 && parsed.playlistID == "" {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
			return
		}
	}

	// 2. Load optional playlist seeds (regular or smart playlist).
	if parsed.playlistID != "" {
		plSeedIDs, apiErr := s.loadMixPlaylistSeedIDs(ctx, user, parsed.playlistID, parsed.libraryID)
		if apiErr != nil {
			s.respondError(w, r, apiErr)
			return
		}
		if len(plSeedIDs) > 0 {
			if plFound, fErr := s.store.Tracks.GetTracksByIDsInLibrary(ctx, user.ID, plSeedIDs, parsed.libraryID); fErr == nil {
				for _, id := range plSeedIDs {
					if t := plFound[id]; t != nil {
						seedTrackModels = append(seedTrackModels, t)
					}
				}
			}
		}
		visibleSeedIDs = append(visibleSeedIDs, plSeedIDs...)
	}

	// 3. Validate optional negative seeds against user's visible libraries so
	// inaccessible track IDs can never influence the centroid.
	var visibleNegIDs []string
	var negTrackModels []*db.TrackModel
	if len(resolvedQ.NegativeTrackIDs) > 0 {
		foundNeg, fErr := s.store.Tracks.GetTracksByIDsInLibrary(ctx, user.ID, resolvedQ.NegativeTrackIDs, parsed.libraryID)
		if fErr != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
		for _, id := range resolvedQ.NegativeTrackIDs {
			if t := foundNeg[id]; t != nil {
				visibleNegIDs = append(visibleNegIDs, id)
				negTrackModels = append(negTrackModels, t)
			}
		}
	}

	if len(visibleSeedIDs) == 0 {
		s.respondSonicMix(w, r, nil, 0, resolvedQ.Feedback.Enabled)
		return
	}

	// 4. Overscan acoustic candidates from the warm CorpusCache, then hydrate
	// only the candidate pool from DB to obtain per-user feedback (#X-18) and
	// enforce libraryId filtering, cross-release dedup, and artist diversity spacing cleanly.
	overscan := resolvedQ.Count * 6
	if overscan < 120 {
		overscan = 120
	}
	if overscan > sonic.MixMaxCount {
		overscan = sonic.MixMaxCount
	}

	cacheQuery := resolvedQ
	cacheQuery.SeedTrackIDs = visibleSeedIDs
	cacheQuery.NegativeTrackIDs = visibleNegIDs
	cacheQuery.Count = overscan
	cacheQuery.ArtistSpacing = 0
	cacheQuery.HasSpacing = true
	cacheQuery.MaxPerArtist = 0
	cacheQuery.Feedback = sonic.FeedbackConfig{Enabled: false}
	cacheQuery.Seed = 0
	cacheQuery.Deterministic = true

	cache := s.ensureSonicCache()
	hits, seedCount, err := cache.SimilarForSeeds(ctx, s.store.Sonic, user.ID, cacheQuery, nil, nil)
	if err != nil {
		s.log.Debug("sonicMix: similar for seeds failed", "user", user.ID, "err", err)
		s.respondError(w, r, &types.Error{
			Code:    subsonic.ErrGeneric,
			Message: err.Error(),
		})
		return
	}
	if len(hits) == 0 {
		s.respondSonicMix(w, r, nil, seedCount, resolvedQ.Feedback.Enabled)
		return
	}

	ids := make([]string, 0, len(hits))
	for _, h := range hits {
		ids = append(ids, h.MediaFileID)
	}
	tracksByID, err := s.store.Tracks.GetTracksByIDsInLibrary(ctx, user.ID, ids, parsed.libraryID)
	if err != nil {
		s.log.Debug("sonicMix: load tracks", "user", user.ID, "err", err)
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}

	// Seed cross-release dedup tracker with all positive/negative seed tracks so
	// alternate releases/remasters of seeds can never appear in the mix.
	dedup := newRecordingDedupTracker()
	for _, st := range seedTrackModels {
		dedup.add(st, cache.TrackStdEmbedding(ctx, s.store.Sonic, user.ID, st.ID))
	}
	for _, nt := range negTrackModels {
		dedup.add(nt, cache.TrackStdEmbedding(ctx, s.store.Sonic, user.ID, nt.ID))
	}

	visibleHits := make([]sonic.MixHit, 0, len(hits))
	artistByTrack := make(map[string]string, len(hits))
	feedbackByTrack := make(map[string]sonic.TrackFeedback, len(hits))
	for _, h := range hits {
		t := tracksByID[h.MediaFileID]
		if t == nil {
			continue
		}
		if !dedup.allowAndAdd(t, h.StdEmbedding) {
			continue
		}
		visibleHits = append(visibleHits, h)
		if key := sonicArtistKey(t); key != "" {
			artistByTrack[h.MediaFileID] = key
		}
		var lastPlayed time.Time
		if t.PlayDate.Valid {
			lastPlayed = t.PlayDate.Time
		}
		feedbackByTrack[h.MediaFileID] = sonic.TrackFeedback{
			Starred:    t.StarredAt.Valid,
			Rating:     t.UserRating,
			PlayCount:  t.PlayCount,
			LastPlayed: lastPlayed,
		}
	}

	if resolvedQ.Feedback.Enabled {
		visibleHits = sonic.ApplyFeedbackToMixHits(visibleHits, feedbackByTrack, resolvedQ.Feedback)
	}

	var rng *rand.Rand
	freshMode := !resolvedQ.Deterministic && !parsed.hasExplicitSeed
	if !resolvedQ.Deterministic {
		if parsed.hasExplicitSeed {
			rng = newSeededRand(resolvedQ.Seed)
		} else {
			rng = newFreshRand()
			if recentPen := s.recentRadioPenaltyMap(user.ID); len(recentPen) > 0 {
				visibleHits = sonic.ApplyNoveltyPenaltyToMixHits(visibleHits, recentPen)
			}
		}
	}

	spaced := sonic.SpaceMixHitsWithRNG(
		visibleHits,
		artistByTrack,
		resolvedQ.ArtistSpacing,
		resolvedQ.MaxPerArtist,
		resolvedQ.Count,
		rng,
	)

	songs := make([]types.Child, 0, len(spaced))
	servedIDs := make([]string, 0, len(spaced))
	for _, h := range spaced {
		if t := tracksByID[h.MediaFileID]; t != nil {
			songs = append(songs, t.ToAPI())
			servedIDs = append(servedIDs, t.ID)
		}
	}
	if freshMode && len(servedIDs) > 0 {
		s.recordRecentRadio(user.ID, servedIDs)
	}
	s.respondSonicMix(w, r, songs, seedCount, resolvedQ.Feedback.Enabled)
}

func (s *Server) respondSonicMix(w http.ResponseWriter, r *http.Request, songs []types.Child, seedCount int, respectFeedback bool) {
	if songs == nil {
		songs = make([]types.Child, 0)
	}
	params := subsonic.ParamsFromContext(r.Context())
	format := "xml"
	if params != nil {
		format = params.Format
	} else if f := sonicRadioParam(r, "f"); f == "json" || f == "jsonp" {
		format = f
	}

	body := sonicMixSubsonicResponse{
		Status:          "ok",
		Version:         subsonic.ApiVersion,
		Type:            subsonic.ServerName,
		ServerVersion:   subsonic.Version,
		OpenSubsonic:    true,
		Songs:           &types.Songs{Song: songs},
		SeedCount:       seedCount,
		RespectFeedback: respectFeedback,
	}

	s.applyCORSOrigin(w, r)

	switch format {
	case "json":
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(&sonicMixJSONEnvelope{SubsonicResponse: body})

	case "jsonp":
		callback := sonicRadioParam(r, "callback")
		if callback == "" {
			callback = "callback"
		}
		if !validJSONPCallback.MatchString(callback) {
			errResp := types.Response{
				SubsonicResponse: *subsonic.NewResponse(&types.Error{
					Code:    subsonic.ErrGeneric,
					Message: "Invalid callback parameter",
					HelpURL: subsonic.HelpURL,
				}),
			}
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(&errResp)
			return
		}
		w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
		jsonBytes, _ := json.Marshal(sonicMixJSONEnvelope{SubsonicResponse: body})
		_, _ = fmt.Fprintf(w, "%s(%s);", callback, jsonBytes)

	default:
		w.Header().Set("Content-Type", "text/xml; charset=utf-8")
		_, _ = w.Write([]byte(xml.Header))
		_ = xml.NewEncoder(w).Encode(body)
	}
}
