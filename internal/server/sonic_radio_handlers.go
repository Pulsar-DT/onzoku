package server

import (
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"

	"github.com/pulsar-dt/onzoku/internal/db"
	"github.com/pulsar-dt/onzoku/internal/sonic"
	"github.com/pulsar-dt/onzoku/internal/subsonic"
	"github.com/pulsar-dt/onzoku/internal/types"
)

type sonicRadioJSONEnvelope struct {
	SubsonicResponse sonicRadioSubsonicResponse `json:"subsonic-response"`
}

type sonicRadioSubsonicResponse struct {
	XMLName       xml.Name           `json:"-" xml:"http://subsonic.org/restapi subsonic-response"`
	Status        string             `json:"status" xml:"status,attr"`
	Version       string             `json:"version" xml:"version,attr"`
	Type          string             `json:"type,omitempty" xml:"type,attr,omitempty"`
	ServerVersion string             `json:"serverVersion,omitempty" xml:"serverVersion,attr,omitempty"`
	OpenSubsonic  bool               `json:"openSubsonic,omitempty" xml:"openSubsonic,attr,omitempty"`
	SonicRadio    *sonicRadioPayload `json:"sonicRadio" xml:"sonicRadio"`
}

type sonicRadioPayload struct {
	Preset     string             `json:"preset,omitempty" xml:"preset,attr,omitempty"`
	TrackCount int                `json:"trackCount" xml:"trackCount,attr"`
	Tracks     []sonicRadioTrack  `json:"tracks" xml:"tracks>track"`
	Presets    []sonic.VibePreset `json:"presets,omitempty" xml:"presets>preset,omitempty"`
}

type sonicRadioTrack struct {
	Entry       types.Child               `json:"entry" xml:"entry"`
	Score       float64                   `json:"score" xml:"score,attr"`
	Descriptors sonic.AcousticDescriptors `json:"descriptors" xml:"descriptors"`
}

type sonicRadioRequestBody struct {
	Preset          string   `json:"preset"`
	Vibe            string   `json:"vibe"`
	Mood            string   `json:"mood"`
	Moods           []string `json:"moods"`
	BPMMin          *float64 `json:"bpmMin"`
	BPMMax          *float64 `json:"bpmMax"`
	EnergyMin       *float64 `json:"energyMin"`
	EnergyMax       *float64 `json:"energyMax"`
	BrightnessMin   *float64 `json:"brightnessMin"`
	BrightnessMax   *float64 `json:"brightnessMax"`
	ValenceMin      *float64 `json:"valenceMin"`
	ValenceMax      *float64 `json:"valenceMax"`
	DanceabilityMin *float64 `json:"danceabilityMin"`
	DanceabilityMax *float64 `json:"danceabilityMax"`
	AcousticnessMin *float64 `json:"acousticnessMin"`
	AcousticnessMax *float64 `json:"acousticnessMax"`
	SeedTrackID     string   `json:"seedTrackId"`
	LibraryID       int      `json:"libraryId"`
	Count           int      `json:"count"`
	ArtistSpacing   *int     `json:"artistSpacing"`
	MaxPerArtist    int      `json:"maxPerArtist"`
	Seed            int64    `json:"seed"`
	ListPresets     bool     `json:"listPresets"`
}

func sonicRadioParam(r *http.Request, key string) string {
	if r.Form != nil {
		if v := strings.TrimSpace(r.Form.Get(key)); v != "" {
			return v
		}
	}
	return strings.TrimSpace(r.URL.Query().Get(key))
}

func parseOptionalFloatParam(r *http.Request, key string) (*float64, error) {
	raw := sonicRadioParam(r, key)
	if raw == "" {
		return nil, nil
	}
	v, err := strconv.ParseFloat(raw, 64)
	if err != nil {
		return nil, fmt.Errorf("invalid %s: %q", key, raw)
	}
	return &v, nil
}

func parseSonicRadioRequest(r *http.Request) (sonic.RadioQuery, int, bool, error) {
	var q sonic.RadioQuery
	var libraryID int
	var listPresets bool

	if r.Body != nil && r.Method == http.MethodPost {
		var body sonicRadioRequestBody
		if err := decodeJSONBody(r, &body); err != nil && !errors.Is(err, io.EOF) {
			return q, 0, false, fmt.Errorf("invalid JSON body: %w", err)
		}
		if body.Preset != "" {
			q.Preset = body.Preset
		} else if body.Vibe != "" {
			q.Preset = body.Vibe
		}
		if len(body.Moods) > 0 {
			q.Moods = append(q.Moods, body.Moods...)
		}
		if body.Mood != "" {
			q.Moods = append(q.Moods, strings.Split(body.Mood, ",")...)
		}
		q.BPM = sonic.FloatRange{Min: body.BPMMin, Max: body.BPMMax}
		q.Energy = sonic.FloatRange{Min: body.EnergyMin, Max: body.EnergyMax}
		q.Brightness = sonic.FloatRange{Min: body.BrightnessMin, Max: body.BrightnessMax}
		q.Valence = sonic.FloatRange{Min: body.ValenceMin, Max: body.ValenceMax}
		q.Danceability = sonic.FloatRange{Min: body.DanceabilityMin, Max: body.DanceabilityMax}
		q.Acousticness = sonic.FloatRange{Min: body.AcousticnessMin, Max: body.AcousticnessMax}
		q.SeedTrackID = strings.TrimSpace(body.SeedTrackID)
		if body.LibraryID < 0 {
			return q, 0, false, errors.New("invalid libraryId")
		}
		libraryID = body.LibraryID
		q.Count = body.Count
		if body.ArtistSpacing != nil {
			q.ArtistSpacing = *body.ArtistSpacing
			q.HasSpacing = true
		}
		q.MaxPerArtist = body.MaxPerArtist
		q.Seed = body.Seed
		listPresets = body.ListPresets
	}

	if v := sonicRadioParam(r, "preset"); v != "" {
		q.Preset = v
	} else if v := sonicRadioParam(r, "vibe"); v != "" && q.Preset == "" {
		q.Preset = v
	}
	if v := sonicRadioParam(r, "mood"); v != "" {
		q.Moods = append(q.Moods, strings.Split(v, ",")...)
	}
	if v := sonicRadioParam(r, "moods"); v != "" {
		q.Moods = append(q.Moods, strings.Split(v, ",")...)
	}

	parseRange := func(prefix string, dst *sonic.FloatRange) error {
		lo, err := parseOptionalFloatParam(r, prefix+"Min")
		if err != nil {
			return err
		}
		hi, err := parseOptionalFloatParam(r, prefix+"Max")
		if err != nil {
			return err
		}
		if lo != nil {
			dst.Min = lo
		}
		if hi != nil {
			dst.Max = hi
		}
		return nil
	}
	if err := parseRange("bpm", &q.BPM); err != nil {
		return q, 0, false, err
	}
	if err := parseRange("energy", &q.Energy); err != nil {
		return q, 0, false, err
	}
	if err := parseRange("brightness", &q.Brightness); err != nil {
		return q, 0, false, err
	}
	if err := parseRange("valence", &q.Valence); err != nil {
		return q, 0, false, err
	}
	if err := parseRange("danceability", &q.Danceability); err != nil {
		return q, 0, false, err
	}
	if err := parseRange("acousticness", &q.Acousticness); err != nil {
		return q, 0, false, err
	}

	if v := sonicRadioParam(r, "seedTrackId"); v != "" {
		q.SeedTrackID = v
	}
	if libID, err := parseOptionalLibraryIDParam(r); err != nil {
		return q, 0, false, err
	} else if libID > 0 {
		libraryID = libID
	}
	if raw := sonicRadioParam(r, "count"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n <= 0 {
			return q, 0, false, fmt.Errorf("invalid count: %q", raw)
		}
		q.Count = n
	}
	if raw := sonicRadioParam(r, "artistSpacing"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 0 {
			return q, 0, false, fmt.Errorf("invalid artistSpacing: %q", raw)
		}
		q.ArtistSpacing = n
		q.HasSpacing = true
	}
	if raw := sonicRadioParam(r, "maxPerArtist"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 0 {
			return q, 0, false, fmt.Errorf("invalid maxPerArtist: %q", raw)
		}
		q.MaxPerArtist = n
	}
	if raw := sonicRadioParam(r, "seed"); raw != "" {
		n, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			return q, 0, false, fmt.Errorf("invalid seed: %q", raw)
		}
		q.Seed = n
	}
	if isTruthyParam(sonicRadioParam(r, "listPresets")) {
		listPresets = true
	}

	return q, libraryID, listPresets, nil
}

// sonicRadioHandler serves GET/POST /rest/onzoku/sonic/radio.
// It filters analyzed tracks by named vibe preset and/or explicit acoustic descriptor
// ranges, enforces per-user library access scoping and optional libraryId filtering,
// and applies artist diversity spacing.
func (s *Server) sonicRadioHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)
	if user == nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrUnauthorized))
		return
	}

	q, libraryID, listPresets, err := parseSonicRadioRequest(r)
	if err != nil {
		s.respondError(w, r, &types.Error{
			Code:    subsonic.ErrGeneric,
			Message: err.Error(),
		})
		return
	}

	if libraryID > 0 && !canAccessLibrary(user, libraryID) {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrForbidden))
		return
	}

	resolvedQ, preset, err := sonic.ResolveRadioQuery(q)
	if err != nil {
		s.respondError(w, r, &types.Error{
			Code:    subsonic.ErrGeneric,
			Message: err.Error(),
		})
		return
	}

	if s.store == nil || s.store.Sonic == nil {
		payload := &sonicRadioPayload{
			Tracks: make([]sonicRadioTrack, 0),
		}
		if preset != nil {
			payload.Preset = preset.ID
		}
		if listPresets {
			payload.Presets = sonic.ListVibePresets()
		}
		s.respondSonicRadio(w, r, payload)
		return
	}

	// Verify seed track visibility under user's library access before using its embedding.
	var seedTrack *db.TrackModel
	if resolvedQ.SeedTrackID != "" {
		var tErr error
		seedTrack, tErr = s.store.Tracks.GetTrack(ctx, user.ID, resolvedQ.SeedTrackID)
		if tErr != nil || seedTrack == nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
			return
		}
		if libraryID > 0 && (!seedTrack.LibraryID.Valid || int(seedTrack.LibraryID.Int64) != libraryID) {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
			return
		}
	}

	hasExplicitSeed := q.Seed != 0
	effectiveSeed := q.Seed
	if !hasExplicitSeed {
		effectiveSeed = freshSeedInt64()
	}

	// Overscan from cache without spacing/sampling so cross-release dedup, libraryId
	// filtering, novelty penalties, and temperature-scaled spacing apply cleanly.
	overscan := resolvedQ.Count * 4
	if overscan < 100 {
		overscan = 100
	}
	if overscan > sonic.RadioMaxCount || libraryID > 0 {
		overscan = sonic.RadioMaxCount
	}
	queryForCache := q
	queryForCache.Count = overscan
	queryForCache.ArtistSpacing = 0
	queryForCache.HasSpacing = true
	queryForCache.MaxPerArtist = 0
	queryForCache.Seed = 0

	cache := s.ensureSonicCache()
	hits, _, err := cache.Radio(ctx, s.store.Sonic, user.ID, queryForCache, nil)
	if err != nil {
		s.log.Debug("sonicRadio: radio query failed", "user", user.ID, "err", err)
		s.respondError(w, r, &types.Error{
			Code:    subsonic.ErrGeneric,
			Message: err.Error(),
		})
		return
	}

	var tracksByID map[string]*db.TrackModel
	if len(hits) > 0 {
		ids := make([]string, 0, len(hits))
		for _, h := range hits {
			ids = append(ids, h.MediaFileID)
		}
		tracksByID, err = s.store.Tracks.GetTracksByIDs(ctx, user.ID, ids)
		if err != nil {
			s.log.Debug("sonicRadio: load tracks", "user", user.ID, "err", err)
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
	}

	dedup := newRecordingDedupTracker()
	if seedTrack != nil {
		seedVec := cache.TrackStdEmbedding(ctx, s.store.Sonic, user.ID, seedTrack.ID)
		dedup.add(seedTrack, seedVec)
	}

	var recentPenalty map[string]float64
	if !hasExplicitSeed {
		recentPenalty = s.recentRadioPenaltyMap(user.ID)
	}

	// Filter to resolved visible tracks (and optional libraryId) + cross-release dedup.
	filteredHits := make([]sonic.RadioHit, 0, len(hits))
	effectiveArtist := make(map[string]string, len(hits))
	for _, h := range hits {
		t := tracksByID[h.MediaFileID]
		if t == nil {
			continue
		}
		if libraryID > 0 && (!t.LibraryID.Valid || int(t.LibraryID.Int64) != libraryID) {
			continue
		}
		if !dedup.allowAndAdd(t, h.StdEmbedding) {
			continue
		}
		if len(recentPenalty) > 0 {
			if pen := recentPenalty[h.MediaFileID]; pen > 0 {
				h.Score -= pen
				if h.Score < 0 {
					h.Score = 0
				}
			}
		}
		filteredHits = append(filteredHits, h)
		if key := sonicArtistKey(t); key != "" {
			effectiveArtist[h.MediaFileID] = key
		}
	}

	if len(recentPenalty) > 0 && len(filteredHits) > 1 {
		sort.Slice(filteredHits, func(i, j int) bool {
			if filteredHits[i].Score != filteredHits[j].Score {
				return filteredHits[i].Score > filteredHits[j].Score
			}
			return filteredHits[i].MediaFileID < filteredHits[j].MediaFileID
		})
	}

	if len(filteredHits) > 0 {
		filteredHits = sonic.SpaceRadioHitsWithRNG(
			filteredHits,
			effectiveArtist,
			resolvedQ.ArtistSpacing,
			resolvedQ.MaxPerArtist,
			resolvedQ.Count,
			newSeededRand(effectiveSeed),
		)
	}

	out := make([]sonicRadioTrack, 0, len(filteredHits))
	servedIDs := make([]string, 0, len(filteredHits))
	for _, h := range filteredHits {
		t := tracksByID[h.MediaFileID]
		if t == nil {
			continue
		}
		out = append(out, sonicRadioTrack{
			Entry:       t.ToAPI(),
			Score:       h.Score,
			Descriptors: h.Descriptors,
		})
		servedIDs = append(servedIDs, t.ID)
	}
	if !hasExplicitSeed && len(servedIDs) > 0 {
		s.recordRecentRadio(user.ID, servedIDs)
	}

	payload := &sonicRadioPayload{
		TrackCount: len(out),
		Tracks:     out,
	}
	if preset != nil {
		payload.Preset = preset.ID
	}
	if listPresets {
		payload.Presets = sonic.ListVibePresets()
	}
	s.respondSonicRadio(w, r, payload)
}

func (s *Server) respondSonicRadio(w http.ResponseWriter, r *http.Request, payload *sonicRadioPayload) {
	if payload == nil {
		payload = &sonicRadioPayload{Tracks: make([]sonicRadioTrack, 0)}
	}
	if payload.Tracks == nil {
		payload.Tracks = make([]sonicRadioTrack, 0)
	}
	params := subsonic.ParamsFromContext(r.Context())
	format := "xml"
	if params != nil {
		format = params.Format
	} else if f := sonicRadioParam(r, "f"); f == "json" || f == "jsonp" {
		format = f
	}

	body := sonicRadioSubsonicResponse{
		Status:        "ok",
		Version:       subsonic.ApiVersion,
		Type:          subsonic.ServerName,
		ServerVersion: subsonic.Version,
		OpenSubsonic:  true,
		SonicRadio:    payload,
	}

	s.applyCORSOrigin(w, r)

	switch format {
	case "json":
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(&sonicRadioJSONEnvelope{SubsonicResponse: body})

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
		jsonBytes, _ := json.Marshal(sonicRadioJSONEnvelope{SubsonicResponse: body})
		_, _ = fmt.Fprintf(w, "%s(%s);", callback, jsonBytes)

	default:
		w.Header().Set("Content-Type", "text/xml; charset=utf-8")
		_, _ = w.Write([]byte(xml.Header))
		_ = xml.NewEncoder(w).Encode(body)
	}
}
