package server

import (
	"context"
	cryptoRand "crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"fmt"
	mathRand "math/rand/v2"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/rapidfuge/onzoku/internal/db"
	"github.com/rapidfuge/onzoku/internal/subsonic"
	"github.com/rapidfuge/onzoku/internal/types"
)

const (
	quickPicksDefaultCount         = 6
	quickPicksMinCount             = 1
	quickPicksMaxCount             = 12
	quickPicksDefaultTracksPerPick = 20
	quickPicksMinTracksPerPick     = 5
	quickPicksMaxTracksPerPick     = 50
	quickPicksForgottenAge         = 30 * 24 * time.Hour
	quickPicksAudioMuseTimeout     = 4 * time.Second
)

// quickPicksNow is overridable in tests to verify deterministic daily seeding across dates.
var quickPicksNow = time.Now

type quickPicksJSONEnvelope struct {
	SubsonicResponse quickPicksSubsonicResponse `json:"subsonic-response"`
}

type quickPicksSubsonicResponse struct {
	XMLName       xml.Name           `json:"-" xml:"subsonic-response"`
	Status        string             `json:"status" xml:"status,attr"`
	Version       string             `json:"version" xml:"version,attr"`
	Type          string             `json:"type,omitempty" xml:"type,attr,omitempty"`
	ServerVersion string             `json:"serverVersion,omitempty" xml:"serverVersion,attr,omitempty"`
	OpenSubsonic  bool               `json:"openSubsonic,omitempty" xml:"openSubsonic,attr,omitempty"`
	QuickPicks    *quickPicksPayload `json:"quickPicks" xml:"quickPicks"`
}

type quickPicksPayload struct {
	Picks []quickPickCard `json:"picks" xml:"pick"`
}

type quickPickCard struct {
	ID         string        `json:"id" xml:"id,attr"`
	Title      string        `json:"title" xml:"title,attr"`
	Subtitle   string        `json:"subtitle,omitempty" xml:"subtitle,attr,omitempty"`
	Kind       string        `json:"kind" xml:"kind,attr"`
	CoverArt   string        `json:"coverArt,omitempty" xml:"coverArt,attr,omitempty"`
	CoverIds   []string      `json:"coverIds,omitempty" xml:"coverIds>coverId,omitempty"`
	TrackCount int           `json:"trackCount" xml:"trackCount,attr"`
	Songs      []types.Child `json:"songs" xml:"songs>song"`
}

func (s *Server) onzokuGetQuickPicksHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)
	if user == nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrUnauthorized))
		return
	}

	count := clampInt(
		parseOptionalInt(quickPicksFormValue(r, "count"), quickPicksDefaultCount),
		quickPicksMinCount,
		quickPicksMaxCount,
	)
	tracksPerPick := clampInt(
		parseOptionalInt(quickPicksFormValue(r, "tracksPerPick"), quickPicksDefaultTracksPerPick),
		quickPicksMinTracksPerPick,
		quickPicksMaxTracksPerPick,
	)

	now := quickPicksNow().UTC()
	refreshRaw := quickPicksFormValue(r, "refresh")
	customSeed := quickPicksFormValue(r, "seed")
	useCache := !isTruthyParam(refreshRaw) && customSeed == ""
	dayStr := now.Format("2006-01-02")
	cacheKey := fmt.Sprintf("quickpicks:%s:%s:%d:%d", user.ID, dayStr, count, tracksPerPick)

	if useCache && s.cache != nil {
		if cached, ok := s.cache.Metadata.Get(cacheKey); ok {
			if picks, ok := cached.([]quickPickCard); ok {
				s.respondQuickPicks(w, r, picks)
				return
			}
		}
	}

	seedStr := resolveQuickPicksSeed(user.ID, now, refreshRaw, customSeed)
	rng := newSeededRNG(seedStr)

	visible, err := s.store.Tracks.GetVisibleTracks(ctx, user.ID)
	if err != nil {
		s.log.Debug("getQuickPicks: load visible tracks", "user", user.ID, "err", err)
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}

	picks := s.buildQuickPicks(ctx, user.ID, visible, now, count, tracksPerPick, rng)
	if useCache && s.cache != nil {
		s.cache.Metadata.Set(cacheKey, picks)
	}
	s.respondQuickPicks(w, r, picks)
}

func quickPicksFormValue(r *http.Request, key string) string {
	if r.Form != nil {
		if v := strings.TrimSpace(r.Form.Get(key)); v != "" {
			return v
		}
	}
	return strings.TrimSpace(r.URL.Query().Get(key))
}

func parseOptionalInt(raw string, def int) int {
	if raw == "" {
		return def
	}
	n, err := strconv.Atoi(raw)
	if err != nil {
		return def
	}
	return n
}

func clampInt(v, minV, maxV int) int {
	if v < minV {
		return minV
	}
	if v > maxV {
		return maxV
	}
	return v
}

func isTruthyParam(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "true", "1", "yes", "on":
		return true
	default:
		return false
	}
}

func resolveQuickPicksSeed(userID string, now time.Time, refreshRaw, customSeed string) string {
	if isTruthyParam(refreshRaw) {
		var buf [16]byte
		if _, err := cryptoRand.Read(buf[:]); err == nil {
			return userID + ":refresh:" + hex.EncodeToString(buf[:])
		}
		return fmt.Sprintf("%s:refresh:%d", userID, time.Now().UnixNano())
	}
	if customSeed != "" {
		return customSeed
	}
	return userID + ":" + now.UTC().Format("2006-01-02")
}

func newSeededRNG(seed string) *mathRand.Rand {
	sum := sha256.Sum256([]byte(seed))
	s1 := binary.LittleEndian.Uint64(sum[0:8])
	s2 := binary.LittleEndian.Uint64(sum[8:16])
	return mathRand.New(mathRand.NewPCG(s1, s2))
}

func (s *Server) respondQuickPicks(w http.ResponseWriter, r *http.Request, picks []quickPickCard) {
	if picks == nil {
		picks = make([]quickPickCard, 0)
	}
	params := subsonic.ParamsFromContext(r.Context())
	format := "xml"
	if params != nil {
		format = params.Format
	} else if f := r.URL.Query().Get("f"); f == "json" || f == "jsonp" {
		format = f
	}

	body := quickPicksSubsonicResponse{
		Status:        "ok",
		Version:       subsonic.ApiVersion,
		Type:          subsonic.ServerName,
		ServerVersion: subsonic.Version,
		OpenSubsonic:  true,
		QuickPicks:    &quickPicksPayload{Picks: picks},
	}

	w.Header().Set("Access-Control-Allow-Origin", "*")

	switch format {
	case "json":
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(&quickPicksJSONEnvelope{SubsonicResponse: body})

	case "jsonp":
		callback := quickPicksFormValue(r, "callback")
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
		jsonBytes, _ := json.Marshal(&quickPicksJSONEnvelope{SubsonicResponse: body})
		_, _ = fmt.Fprintf(w, "%s(%s);", callback, jsonBytes)

	default:
		w.Header().Set("Content-Type", "text/xml; charset=utf-8")
		_, _ = w.Write([]byte(xml.Header))
		_ = xml.NewEncoder(w).Encode(&body)
	}
}

func (s *Server) buildQuickPicks(
	ctx context.Context,
	userID string,
	visible []*db.TrackModel,
	now time.Time,
	count int,
	tracksPerPick int,
	rng *mathRand.Rand,
) []quickPickCard {
	if len(visible) == 0 {
		return make([]quickPickCard, 0)
	}

	// Partition tracks into listening-history and metadata buckets in a single pass.
	var (
		starred       []*db.TrackModel
		played        []*db.TrackModel
		recentlyPlay  []*db.TrackModel
		forgotten     []*db.TrackModel
		unplayed      []*db.TrackModel
		recentlyAdded []*db.TrackModel
	)
	moodMap := make(map[string][]*db.TrackModel)
	genreMap := make(map[string][]*db.TrackModel)
	decadeMap := make(map[int][]*db.TrackModel)

	forgottenCutoff := now.Add(-quickPicksForgottenAge)

	for _, t := range visible {
		if t.StarredAt.Valid {
			starred = append(starred, t)
		}
		if t.PlayCount > 0 {
			played = append(played, t)
		} else {
			unplayed = append(unplayed, t)
		}
		if t.PlayDate.Valid {
			recentlyPlay = append(recentlyPlay, t)
			if (t.PlayCount >= 2 || t.StarredAt.Valid || t.UserRating >= 4) && t.PlayDate.Time.Before(forgottenCutoff) {
				forgotten = append(forgotten, t)
			}
		}
		if t.CreatedAt.Valid {
			recentlyAdded = append(recentlyAdded, t)
		}

		// Moods (AudioMuse-enriched or scanner tags).
		seenMood := make(map[string]struct{}, len(t.MoodsJSON))
		for _, rawMood := range t.MoodsJSON {
			m := strings.ToLower(strings.TrimSpace(rawMood))
			if m == "" {
				continue
			}
			if _, dup := seenMood[m]; dup {
				continue
			}
			seenMood[m] = struct{}{}
			moodMap[m] = append(moodMap[m], t)
		}

		// Genres.
		g := strings.TrimSpace(t.Genre)
		if g == "" && len(t.GenresJSON) > 0 {
			g = strings.TrimSpace(t.GenresJSON[0].Name)
		}
		if g != "" {
			genreMap[g] = append(genreMap[g], t)
		}

		// Decades.
		if t.Year >= 1900 && t.Year <= now.Year()+1 {
			dec := (t.Year / 10) * 10
			decadeMap[dec] = append(decadeMap[dec], t)
		}
	}

	var candidates []quickPickCard

	// 1. Sonic mixes (local sonic embeddings first, falling back to AudioMuse-AI).
	if sonicCards := s.buildSonicQuickPicks(ctx, userID, visible, starred, played, tracksPerPick, rng); len(sonicCards) > 0 {
		candidates = append(candidates, sonicCards...)
	}

	// 2. Starred favorites.
	if len(starred) > 0 {
		sort.Slice(starred, func(i, j int) bool {
			ti, tj := starred[i].StarredAt.Time, starred[j].StarredAt.Time
			if !ti.Equal(tj) {
				return ti.After(tj)
			}
			return starred[i].ID < starred[j].ID
		})
		sampled := sampleDiverseTracks(starred, tracksPerPick, rng)
		candidates = append(candidates, makeQuickPickCard("qp-starred", "Starred Favorites", "Tracks you've loved", "starred", sampled))
	}

	// 3. Most played / heavy rotation.
	if len(played) > 0 {
		sort.Slice(played, func(i, j int) bool {
			if played[i].PlayCount != played[j].PlayCount {
				return played[i].PlayCount > played[j].PlayCount
			}
			if played[i].PlayDate.Valid != played[j].PlayDate.Valid {
				return played[i].PlayDate.Valid
			}
			if played[i].PlayDate.Valid && !played[i].PlayDate.Time.Equal(played[j].PlayDate.Time) {
				return played[i].PlayDate.Time.After(played[j].PlayDate.Time)
			}
			return played[i].ID < played[j].ID
		})
		sampled := sampleTopQuartilePlusRandom(played, tracksPerPick, rng)
		candidates = append(candidates, makeQuickPickCard("qp-heavy-rotation", "On Repeat", "Your most-played tracks", "heavy_rotation", sampled))
	}

	// 4. Recently played.
	if len(recentlyPlay) > 0 {
		sort.Slice(recentlyPlay, func(i, j int) bool {
			ti, tj := recentlyPlay[i].PlayDate.Time, recentlyPlay[j].PlayDate.Time
			if !ti.Equal(tj) {
				return ti.After(tj)
			}
			return recentlyPlay[i].ID < recentlyPlay[j].ID
		})
		poolSize := tracksPerPick * 2
		if poolSize > len(recentlyPlay) {
			poolSize = len(recentlyPlay)
		}
		sampled := sampleDiverseTracks(recentlyPlay[:poolSize], tracksPerPick, rng)
		candidates = append(candidates, makeQuickPickCard("qp-recently-played", "Jump Back In", "From your recent listening", "recently_played", sampled))
	}

	// 5. Forgotten favorites.
	if len(forgotten) > 0 {
		sort.Slice(forgotten, func(i, j int) bool {
			ti, tj := forgotten[i].PlayDate.Time, forgotten[j].PlayDate.Time
			if !ti.Equal(tj) {
				return ti.Before(tj)
			}
			if forgotten[i].PlayCount != forgotten[j].PlayCount {
				return forgotten[i].PlayCount > forgotten[j].PlayCount
			}
			return forgotten[i].ID < forgotten[j].ID
		})
		sampled := sampleDiverseTracks(forgotten, tracksPerPick, rng)
		candidates = append(candidates, makeQuickPickCard("qp-forgotten-favorites", "Forgotten Favorites", "Favorites you haven't played in a while", "forgotten_favorites", sampled))
	}

	// 6. Unplayed / fresh finds.
	if len(unplayed) > 0 {
		sampled := sampleDiverseTracks(unplayed, tracksPerPick, rng)
		candidates = append(candidates, makeQuickPickCard("qp-unplayed", "Fresh Finds", "Unplayed tracks from your library", "unplayed", sampled))
	}

	// 7. Mood mixes (sorted keys first for determinism, then shuffled with rng).
	if len(moodMap) > 0 {
		moodKeys := make([]string, 0, len(moodMap))
		for m, list := range moodMap {
			if len(list) >= 2 || len(visible) < 6 {
				moodKeys = append(moodKeys, m)
			}
		}
		sort.Strings(moodKeys)
		rng.Shuffle(len(moodKeys), func(i, j int) { moodKeys[i], moodKeys[j] = moodKeys[j], moodKeys[i] })
		limit := 3
		if len(moodKeys) < limit {
			limit = len(moodKeys)
		}
		for _, m := range moodKeys[:limit] {
			label := titleCaseLabel(m)
			sampled := sampleDiverseTracks(moodMap[m], tracksPerPick, rng)
			candidates = append(candidates, makeQuickPickCard(
				"qp-mood-"+slugifyQuickPick(m),
				label+" Vibes",
				"Mood mix from your library",
				"mood",
				sampled,
			))
		}
	}

	// 8. Genre mixes.
	if len(genreMap) > 0 {
		genreKeys := make([]string, 0, len(genreMap))
		for g, list := range genreMap {
			if len(list) >= 2 || len(visible) < 6 {
				genreKeys = append(genreKeys, g)
			}
		}
		sort.Strings(genreKeys)
		rng.Shuffle(len(genreKeys), func(i, j int) { genreKeys[i], genreKeys[j] = genreKeys[j], genreKeys[i] })
		limit := 3
		if len(genreKeys) < limit {
			limit = len(genreKeys)
		}
		for _, g := range genreKeys[:limit] {
			sampled := sampleDiverseTracks(genreMap[g], tracksPerPick, rng)
			candidates = append(candidates, makeQuickPickCard(
				"qp-genre-"+slugifyQuickPick(g),
				g+" Mix",
				"Curated from your "+g+" collection",
				"genre",
				sampled,
			))
		}
	}

	// 9. Decade throwbacks.
	if len(decadeMap) > 0 {
		decades := make([]int, 0, len(decadeMap))
		for d, list := range decadeMap {
			if len(list) >= 2 || len(visible) < 6 {
				decades = append(decades, d)
			}
		}
		sort.Ints(decades)
		rng.Shuffle(len(decades), func(i, j int) { decades[i], decades[j] = decades[j], decades[i] })
		limit := 2
		if len(decades) < limit {
			limit = len(decades)
		}
		for _, d := range decades[:limit] {
			label := fmt.Sprintf("%ds", d)
			sampled := sampleDiverseTracks(decadeMap[d], tracksPerPick, rng)
			candidates = append(candidates, makeQuickPickCard(
				"qp-decade-"+label,
				label+" Throwback",
				"Tracks from the "+label,
				"decade",
				sampled,
			))
		}
	}

	// 10. Recently added.
	if len(recentlyAdded) > 0 {
		sort.Slice(recentlyAdded, func(i, j int) bool {
			ti, tj := recentlyAdded[i].CreatedAt.Time, recentlyAdded[j].CreatedAt.Time
			if !ti.Equal(tj) {
				return ti.After(tj)
			}
			return recentlyAdded[i].ID < recentlyAdded[j].ID
		})
		poolSize := tracksPerPick * 2
		if poolSize > len(recentlyAdded) {
			poolSize = len(recentlyAdded)
		}
		sampled := sampleDiverseTracks(recentlyAdded[:poolSize], tracksPerPick, rng)
		candidates = append(candidates, makeQuickPickCard("qp-recently-added", "Recently Added", "Newest additions to your library", "recently_added", sampled))
	}

	// 11. Daily discovery / library shuffle (always available when visible > 0).
	{
		sampled := sampleDiverseTracks(visible, tracksPerPick, rng)
		candidates = append(candidates, makeQuickPickCard("qp-discovery", "Daily Discovery", "A fresh mix from your library", "discovery", sampled))
	}

	return selectDiverseQuickPicks(candidates, count, rng)
}

func (s *Server) buildSonicQuickPicks(
	ctx context.Context,
	userID string,
	visible []*db.TrackModel,
	starred []*db.TrackModel,
	played []*db.TrackModel,
	tracksPerPick int,
	rng *mathRand.Rand,
) []quickPickCard {
	client, hasAudioMuse := s.audioMuseClient(ctx)
	hasLocalSonic := s.store != nil && s.store.Sonic != nil
	if !hasLocalSonic && !hasAudioMuse {
		return nil
	}

	var (
		amCtx           context.Context
		amCancel        context.CancelFunc
		local           map[string]*db.TrackModel
		audioMuseBroken bool
	)
	if hasAudioMuse {
		amCtx, amCancel = context.WithTimeout(ctx, quickPicksAudioMuseTimeout)
		defer amCancel()
		local = make(map[string]*db.TrackModel, len(visible))
		for _, t := range visible {
			local[normTitle(t.Artist)+"|"+normTitle(t.Title)] = t
		}
	}

	// Build anchor pool preferring starred + played tracks, falling back to visible.
	anchorPool := make([]*db.TrackModel, 0, len(starred)+len(played))
	seenAnchor := make(map[string]struct{})
	for _, t := range starred {
		seenAnchor[t.ID] = struct{}{}
		anchorPool = append(anchorPool, t)
	}
	for _, t := range played {
		if _, exists := seenAnchor[t.ID]; !exists {
			seenAnchor[t.ID] = struct{}{}
			anchorPool = append(anchorPool, t)
		}
	}
	if len(anchorPool) == 0 {
		anchorPool = append(anchorPool, visible...)
	}
	// Deterministic order before seeded shuffle.
	sort.Slice(anchorPool, func(i, j int) bool { return anchorPool[i].ID < anchorPool[j].ID })
	rng.Shuffle(len(anchorPool), func(i, j int) { anchorPool[i], anchorPool[j] = anchorPool[j], anchorPool[i] })

	var out []quickPickCard
	const maxSonicCards = 2
	const maxAnchorAttempts = 4
	usedArtists := make(map[string]struct{})

	for attempts := 0; attempts < len(anchorPool) && attempts < maxAnchorAttempts && len(out) < maxSonicCards; attempts++ {
		anchor := anchorPool[attempts]
		artistKey := normTitle(anchor.Artist)
		if artistKey != "" {
			if _, used := usedArtists[artistKey]; used {
				continue
			}
		}

		var cands []sonicCandidate
		if localCands, ok := s.localSonicSimilar(ctx, userID, anchor.ID, tracksPerPick); ok {
			cands = localCands
		} else if hasAudioMuse && !audioMuseBroken {
			itemID, err := s.resolveAudioMuseItem(amCtx, client, anchor)
			if err != nil {
				continue
			}
			pool, err := s.sonicOverscanPool(amCtx, client, itemID, tracksPerPick)
			if err != nil {
				// If AudioMuse is unreachable, stop trying AudioMuse for further anchors.
				audioMuseBroken = true
				continue
			}

			cands = make([]sonicCandidate, 0, len(pool))
			seenTrack := map[string]struct{}{anchor.ID: {}}
			for _, sim := range pool {
				if sim.ItemID == itemID {
					continue
				}
				t, found := local[normTitle(sim.Author)+"|"+normTitle(sim.Title)]
				if !found {
					continue
				}
				if _, dup := seenTrack[t.ID]; dup {
					continue
				}
				seenTrack[t.ID] = struct{}{}
				cands = append(cands, sonicCandidate{t: t, distance: sim.Distance})
			}
		} else {
			continue
		}
		if len(cands) == 0 {
			continue
		}

		sampled := buildSeededSonicMix(cands, tracksPerPick-1, rng)
		tracks := make([]*db.TrackModel, 0, 1+len(sampled))
		tracks = append(tracks, anchor)
		for _, c := range sampled {
			tracks = append(tracks, c.t)
		}

		subtitle := "Sonic mix"
		if anchor.Artist != "" {
			subtitle = "Sonic neighbors of " + anchor.Artist
		}
		out = append(out, makeQuickPickCard(
			"qp-sonic-"+anchor.ID,
			"Mix from "+anchor.Title,
			subtitle,
			"sonic",
			tracks,
		))
		if artistKey != "" {
			usedArtists[artistKey] = struct{}{}
		}
	}

	return out
}

func buildSeededSonicMix(cands []sonicCandidate, count int, rng *mathRand.Rand) []sonicCandidate {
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
	quartile := len(cands) / 4
	if quartile < 1 {
		quartile = 1
	}
	if quartile >= count {
		out := make([]sonicCandidate, count)
		copy(out, cands[:count])
		return out
	}
	always := append([]sonicCandidate(nil), cands[:quartile]...)
	rest := cands[quartile:]
	want := count - len(always)
	if want > len(rest) {
		want = len(rest)
	}
	perm := rng.Perm(len(rest))
	for _, idx := range perm[:want] {
		always = append(always, rest[idx])
	}
	sort.Slice(always, func(i, j int) bool {
		if always[i].distance != always[j].distance {
			return always[i].distance < always[j].distance
		}
		return always[i].t.ID < always[j].t.ID
	})
	return always
}

func sampleTopQuartilePlusRandom(ordered []*db.TrackModel, limit int, rng *mathRand.Rand) []*db.TrackModel {
	if len(ordered) == 0 || limit <= 0 {
		return nil
	}
	if len(ordered) <= limit {
		out := append([]*db.TrackModel(nil), ordered...)
		rng.Shuffle(len(out), func(i, j int) { out[i], out[j] = out[j], out[i] })
		return spreadArtists(out)
	}
	quartile := limit / 4
	if quartile < 1 {
		quartile = 1
	}
	selected := make([]*db.TrackModel, 0, limit)
	selected = append(selected, ordered[:quartile]...)
	rest := ordered[quartile:]
	want := limit - len(selected)
	if want > len(rest) {
		want = len(rest)
	}
	perm := rng.Perm(len(rest))
	for _, idx := range perm[:want] {
		selected = append(selected, rest[idx])
	}
	rng.Shuffle(len(selected), func(i, j int) { selected[i], selected[j] = selected[j], selected[i] })
	return spreadArtists(selected)
}

func sampleDiverseTracks(pool []*db.TrackModel, limit int, rng *mathRand.Rand) []*db.TrackModel {
	if len(pool) == 0 || limit <= 0 {
		return nil
	}
	cp := make([]*db.TrackModel, len(pool))
	copy(cp, pool)
	rng.Shuffle(len(cp), func(i, j int) { cp[i], cp[j] = cp[j], cp[i] })
	if len(cp) > limit {
		cp = cp[:limit]
	}
	return spreadArtists(cp)
}

// spreadArtists greedily avoids placing two consecutive tracks by the same artist when possible.
func spreadArtists(tracks []*db.TrackModel) []*db.TrackModel {
	if len(tracks) <= 2 {
		return tracks
	}
	remaining := append([]*db.TrackModel(nil), tracks...)
	out := make([]*db.TrackModel, 0, len(tracks))
	lastArtist := ""
	for len(remaining) > 0 {
		pickIdx := 0
		if lastArtist != "" {
			for i, t := range remaining {
				if normTitle(t.Artist) != lastArtist {
					pickIdx = i
					break
				}
			}
		}
		chosen := remaining[pickIdx]
		out = append(out, chosen)
		lastArtist = normTitle(chosen.Artist)
		remaining = append(remaining[:pickIdx], remaining[pickIdx+1:]...)
	}
	return out
}

func makeQuickPickCard(id, title, subtitle, kind string, tracks []*db.TrackModel) quickPickCard {
	songs := make([]types.Child, 0, len(tracks))
	seenTrack := make(map[string]struct{}, len(tracks))
	coverIds := make([]string, 0, 4)
	seenCover := make(map[string]struct{}, 4)

	for _, t := range tracks {
		if t == nil {
			continue
		}
		if _, dup := seenTrack[t.ID]; dup {
			continue
		}
		seenTrack[t.ID] = struct{}{}
		songs = append(songs, t.ToAPI())

		if len(coverIds) < 4 {
			cov := "mf-" + t.ID
			if t.AlbumID.Valid && t.AlbumID.String != "" {
				cov = "al-" + t.AlbumID.String
			}
			if _, ok := seenCover[cov]; !ok {
				seenCover[cov] = struct{}{}
				coverIds = append(coverIds, cov)
			}
		}
	}

	var coverArt string
	if len(coverIds) > 0 {
		coverArt = coverIds[0]
	}

	return quickPickCard{
		ID:         id,
		Title:      title,
		Subtitle:   subtitle,
		Kind:       kind,
		CoverArt:   coverArt,
		CoverIds:   coverIds,
		TrackCount: len(songs),
		Songs:      songs,
	}
}

func selectDiverseQuickPicks(candidates []quickPickCard, count int, rng *mathRand.Rand) []quickPickCard {
	// Filter out empty cards and cards with duplicate IDs or identical song sets.
	filtered := make([]quickPickCard, 0, len(candidates))
	seenID := make(map[string]struct{}, len(candidates))
	seenSig := make(map[string]struct{}, len(candidates))

	for _, c := range candidates {
		if len(c.Songs) == 0 {
			continue
		}
		if _, dup := seenID[c.ID]; dup {
			continue
		}
		sig := songSetSignature(c.Songs)
		if _, dup := seenSig[sig]; dup {
			continue
		}
		seenID[c.ID] = struct{}{}
		seenSig[sig] = struct{}{}
		filtered = append(filtered, c)
	}

	if len(filtered) <= count {
		rng.Shuffle(len(filtered), func(i, j int) { filtered[i], filtered[j] = filtered[j], filtered[i] })
		return filtered
	}

	// Shuffle candidates, then pick one per unique kind first for diversity, then fill remaining slots.
	rng.Shuffle(len(filtered), func(i, j int) { filtered[i], filtered[j] = filtered[j], filtered[i] })

	selected := make([]quickPickCard, 0, count)
	usedKind := make(map[string]bool)
	var overflow []quickPickCard

	// Prioritize at least one AudioMuse sonic mix when available.
	for _, c := range filtered {
		if c.Kind == "sonic" && !usedKind["sonic"] && len(selected) < count {
			usedKind["sonic"] = true
			selected = append(selected, c)
		}
	}

	for _, c := range filtered {
		if c.Kind == "sonic" && len(selected) > 0 && selected[0].ID == c.ID {
			continue
		}
		if !usedKind[c.Kind] && len(selected) < count {
			usedKind[c.Kind] = true
			selected = append(selected, c)
		} else {
			overflow = append(overflow, c)
		}
	}

	for _, c := range overflow {
		if len(selected) >= count {
			break
		}
		selected = append(selected, c)
	}

	return selected
}

func songSetSignature(songs []types.Child) string {
	ids := make([]string, len(songs))
	for i, s := range songs {
		ids[i] = s.ID
	}
	sort.Strings(ids)
	return strings.Join(ids, ",")
}

func slugifyQuickPick(s string) string {
	var b strings.Builder
	lastDash := false
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
			lastDash = false
		} else if !lastDash {
			b.WriteByte('-')
			lastDash = true
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		return "mix"
	}
	return out
}

func titleCaseLabel(s string) string {
	words := strings.Fields(s)
	for i, w := range words {
		runes := []rune(w)
		if len(runes) > 0 {
			runes[0] = unicode.ToUpper(runes[0])
			words[i] = string(runes)
		}
	}
	return strings.Join(words, " ")
}
