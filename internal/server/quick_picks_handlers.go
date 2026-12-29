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

	"github.com/pulsar-dt/onzoku/internal/db"
	"github.com/pulsar-dt/onzoku/internal/subsonic"
	"github.com/pulsar-dt/onzoku/internal/types"
)

const (
	quickPicksDefaultCount         = 6
	quickPicksMinCount             = 1
	quickPicksMaxCount             = 12
	quickPicksDefaultTracksPerPick = 20
	quickPicksMinTracksPerPick     = 5
	quickPicksMaxTracksPerPick     = 50
	quickPicksForgottenAge         = 30 * 24 * time.Hour
	quickPicksMaxPerAlbum          = 2
	quickPicksMaxPerArtist         = 3
)

// quickPicksNow is overridable in tests to verify deterministic daily seeding across dates.
var quickPicksNow = time.Now

type quickPicksJSONEnvelope struct {
	SubsonicResponse quickPicksSubsonicResponse `json:"subsonic-response"`
}

type quickPicksSubsonicResponse struct {
	XMLName       xml.Name           `json:"-" xml:"http://subsonic.org/restapi subsonic-response"`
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
	isRefresh := isTruthyParam(refreshRaw)
	useCache := !isRefresh && customSeed == ""
	writeCache := customSeed == ""
	dayStr := now.Format("2006-01-02")
	cacheKey := fmt.Sprintf("quickpicks:%s:%d:%s:%d:%d", user.ID, s.libAccessGen(), dayStr, count, tracksPerPick)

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

	picks, err := s.buildQuickPicksScoped(ctx, user.ID, now, count, tracksPerPick, rng)
	if err != nil {
		s.log.Debug("getQuickPicks: build picks", "user", user.ID, "err", err)
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	if writeCache && s.cache != nil {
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

	s.applyCORSOrigin(w, r)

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

func (s *Server) buildQuickPicksScoped(
	ctx context.Context,
	userID string,
	now time.Time,
	count int,
	tracksPerPick int,
	rng *mathRand.Rand,
) ([]quickPickCard, error) {
	totalVisible, err := s.store.Tracks.CountVisibleTracks(ctx, userID)
	if err != nil {
		return nil, err
	}
	if totalVisible == 0 {
		return make([]quickPickCard, 0), nil
	}

	poolCap := tracksPerPick * 4
	if poolCap < 80 {
		poolCap = 80
	}
	recentPoolCap := tracksPerPick * 6
	if recentPoolCap < 120 {
		recentPoolCap = 120
	}

	starred, err := s.store.Tracks.GetStarredTracksBounded(ctx, userID, poolCap)
	if err != nil {
		return nil, err
	}
	played, err := s.store.Tracks.GetTopSongs(ctx, userID, poolCap)
	if err != nil {
		return nil, err
	}
	recentlyPlay, err := s.store.Tracks.GetRecentlyPlayedTracks(ctx, userID, recentPoolCap)
	if err != nil {
		return nil, err
	}
	forgottenCutoff := now.Add(-quickPicksForgottenAge)
	forgotten, err := s.store.Tracks.GetForgottenFavoriteTracks(ctx, userID, forgottenCutoff, poolCap)
	if err != nil {
		return nil, err
	}
	unplayed, err := s.store.Tracks.GetUnplayedTracks(ctx, userID, poolCap)
	if err != nil {
		return nil, err
	}
	recentlyAdded, err := s.store.Tracks.GetRecentlyAddedTracks(ctx, userID, recentPoolCap)
	if err != nil {
		return nil, err
	}

	// Deterministic bounded discovery sample (without scanning the whole catalog).
	discSampleSize := tracksPerPick * 6
	if discSampleSize < 120 {
		discSampleSize = 120
	}
	discOffset := 0
	if totalVisible > discSampleSize {
		discOffset = rng.IntN(totalVisible - discSampleSize + 1)
	}
	discoveryPool, err := s.store.Tracks.GetVisibleTracksPage(ctx, userID, discSampleSize, discOffset)
	if err != nil {
		return nil, err
	}

	var candidates []quickPickCard

	// 1. Sonic mixes (Sonic Analyzer embeddings).
	if sonicCards := s.buildSonicQuickPicks(ctx, userID, discoveryPool, starred, played, tracksPerPick, rng); len(sonicCards) > 0 {
		candidates = append(candidates, sonicCards...)
	}

	// 2. Starred favorites.
	if len(starred) > 0 {
		sampled := sampleDiverseTracks(starred, tracksPerPick, rng)
		candidates = append(candidates, makeQuickPickCard("qp-starred", "Starred Favorites", "Tracks you've loved", "starred", sampled))
	}

	// 3. Most played / heavy rotation.
	if len(played) > 0 {
		sampled := sampleTopQuartilePlusRandom(played, tracksPerPick, rng)
		candidates = append(candidates, makeQuickPickCard("qp-heavy-rotation", "On Repeat", "Your most-played tracks", "heavy_rotation", sampled))
	}

	// 4. Recently played.
	if len(recentlyPlay) > 0 {
		sampled := sampleDiverseTracks(recentlyPlay, tracksPerPick, rng)
		candidates = append(candidates, makeQuickPickCard("qp-recently-played", "Jump Back In", "From your recent listening", "recently_played", sampled))
	}

	// 5. Forgotten favorites.
	if len(forgotten) > 0 {
		sampled := sampleDiverseTracks(forgotten, tracksPerPick, rng)
		candidates = append(candidates, makeQuickPickCard("qp-forgotten-favorites", "Forgotten Favorites", "Favorites you haven't played in a while", "forgotten_favorites", sampled))
	}

	// 6. Unplayed / fresh finds.
	if len(unplayed) > 0 {
		sampled := sampleDiverseTracks(unplayed, tracksPerPick, rng)
		candidates = append(candidates, makeQuickPickCard("qp-unplayed", "Fresh Finds", "Unplayed tracks from your library", "unplayed", sampled))
	}

	// 7. Mood mixes (targeted query for tracks that actually have moods).
	moodPoolLimit := tracksPerPick * 12
	if moodPoolLimit < 300 {
		moodPoolLimit = 300
	}
	if moodTracks, merr := s.store.Tracks.GetTracksWithMoods(ctx, userID, moodPoolLimit); merr == nil && len(moodTracks) > 0 {
		moodMap := make(map[string][]*db.TrackModel)
		for _, t := range moodTracks {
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
		}
		if len(moodMap) > 0 {
			moodKeys := make([]string, 0, len(moodMap))
			for m, list := range moodMap {
				if len(list) >= 2 || totalVisible < 6 {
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
	}

	// 8. Genre mixes (aggregate stats in SQL, then load only the selected genres).
	if genreStats, gerr := s.store.Tracks.GetGenreStats(ctx, userID); gerr == nil && len(genreStats) > 0 {
		genreKeys := make([]string, 0, len(genreStats))
		for _, gs := range genreStats {
			if g := strings.TrimSpace(gs.Value); g != "" && (gs.SongCount >= 2 || totalVisible < 6) {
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
			if tracks, terr := s.store.Tracks.GetSongsByGenre(ctx, userID, g, poolCap, 0); terr == nil && len(tracks) > 0 {
				sampled := sampleDiverseTracks(tracks, tracksPerPick, rng)
				candidates = append(candidates, makeQuickPickCard(
					"qp-genre-"+slugifyQuickPick(g),
					g+" Mix",
					"Curated from your "+g+" collection",
					"genre",
					sampled,
				))
			}
		}
	}

	// 9. Decade throwbacks (aggregate decades in SQL, then load only the selected decades).
	if decadeStats, derr := s.store.Tracks.GetDecadeStats(ctx, userID, now.Year()+1); derr == nil && len(decadeStats) > 0 {
		decades := make([]int, 0, len(decadeStats))
		for _, ds := range decadeStats {
			if ds.Count >= 2 || totalVisible < 6 {
				decades = append(decades, ds.Decade)
			}
		}
		sort.Ints(decades)
		rng.Shuffle(len(decades), func(i, j int) { decades[i], decades[j] = decades[j], decades[i] })
		limit := 2
		if len(decades) < limit {
			limit = len(decades)
		}
		for _, d := range decades[:limit] {
			if tracks, terr := s.store.Tracks.GetTracksByYearRange(ctx, userID, d, d+9, poolCap); terr == nil && len(tracks) > 0 {
				label := fmt.Sprintf("%ds", d)
				sampled := sampleDiverseTracks(tracks, tracksPerPick, rng)
				candidates = append(candidates, makeQuickPickCard(
					"qp-decade-"+label,
					label+" Throwback",
					"Tracks from the "+label,
					"decade",
					sampled,
				))
			}
		}
	}

	// 10. Recently added.
	if len(recentlyAdded) > 0 {
		sampled := sampleDiverseTracks(recentlyAdded, tracksPerPick, rng)
		candidates = append(candidates, makeQuickPickCard("qp-recently-added", "Recently Added", "Newest additions to your library", "recently_added", sampled))
	}

	// 11. Daily discovery / library shuffle (always available when totalVisible > 0).
	if len(discoveryPool) > 0 {
		sampled := sampleDiverseTracks(discoveryPool, tracksPerPick, rng)
		candidates = append(candidates, makeQuickPickCard("qp-discovery", "Daily Discovery", "A fresh mix from your library", "discovery", sampled))
	}

	return selectDiverseQuickPicks(candidates, count, rng), nil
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
	if s.store == nil || s.store.Sonic == nil {
		return nil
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

		cands, ok := s.localSonicSimilar(ctx, userID, anchor.ID, tracksPerPick)
		if !ok || len(cands) == 0 {
			continue
		}

		sampled := buildSeededSonicMix(cands, sonicArtistKey(anchor), tracksPerPick-1, rng)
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

func buildSeededSonicMix(cands []sonicCandidate, anchorArtistKey string, count int, rng *mathRand.Rand) []sonicCandidate {
	return selectDiverseSonicMix(cands, anchorArtistKey, count, rng)
}

func sampleTopQuartilePlusRandom(ordered []*db.TrackModel, limit int, rng *mathRand.Rand) []*db.TrackModel {
	if len(ordered) == 0 || limit <= 0 {
		return nil
	}
	if len(ordered) <= limit {
		selected := selectCappedTracks(ordered, limit, quickPicksMaxPerAlbum, quickPicksMaxPerArtist)
		rng.Shuffle(len(selected), func(i, j int) { selected[i], selected[j] = selected[j], selected[i] })
		return spreadArtists(selected)
	}
	quartile := limit / 4
	if quartile < 1 {
		quartile = 1
	}
	prioritized := make([]*db.TrackModel, 0, len(ordered))
	prioritized = append(prioritized, ordered[:quartile]...)
	rest := append([]*db.TrackModel(nil), ordered[quartile:]...)
	rng.Shuffle(len(rest), func(i, j int) { rest[i], rest[j] = rest[j], rest[i] })
	prioritized = append(prioritized, rest...)

	selected := selectCappedTracks(prioritized, limit, quickPicksMaxPerAlbum, quickPicksMaxPerArtist)
	rng.Shuffle(len(selected), func(i, j int) { selected[i], selected[j] = selected[j], selected[i] })
	return spreadArtists(selected)
}

func sampleDiverseTracks(pool []*db.TrackModel, limit int, rng *mathRand.Rand) []*db.TrackModel {
	if len(pool) == 0 || limit <= 0 {
		return nil
	}
	cp := make([]*db.TrackModel, 0, len(pool))
	for _, t := range pool {
		if t != nil {
			cp = append(cp, t)
		}
	}
	if len(cp) == 0 {
		return nil
	}
	// Canonical order before seeded shuffle keeps deterministic output for identical pools
	// even when SQL queries use ORDER BY RANDOM().
	sort.Slice(cp, func(i, j int) bool { return cp[i].ID < cp[j].ID })
	rng.Shuffle(len(cp), func(i, j int) { cp[i], cp[j] = cp[j], cp[i] })

	selected := selectCappedTracks(cp, limit, quickPicksMaxPerAlbum, quickPicksMaxPerArtist)
	return spreadArtists(selected)
}

// selectCappedTracks picks up to limit unique tracks from ordered, deduplicating cross-release
// duplicates by MusicBrainzRecordingID and normalized (primaryArtist, baseTitle).
// Pass 1 enforces soft per-album and per-artist caps; pass 2 relaxes only those caps when the
// unique pool is too small to fill limit.
func selectCappedTracks(ordered []*db.TrackModel, limit, maxPerAlbum, maxPerArtist int) []*db.TrackModel {
	if len(ordered) == 0 || limit <= 0 {
		return nil
	}

	seenID := make(map[string]struct{}, limit)
	seenMBID := make(map[string]struct{}, limit)
	seenArtistTitle := make(map[string]struct{}, limit)
	albumCounts := make(map[string]int)
	artistCounts := make(map[string]int)

	isDuplicate := func(t *db.TrackModel) bool {
		if _, ok := seenID[t.ID]; ok {
			return true
		}
		if mbid := strings.ToLower(strings.TrimSpace(t.MusicBrainzRecordingID)); mbid != "" {
			if _, ok := seenMBID[mbid]; ok {
				return true
			}
		}
		if key := quickPickArtistTitleKey(t); key != "" {
			if _, ok := seenArtistTitle[key]; ok {
				return true
			}
		}
		return false
	}

	markSeen := func(t *db.TrackModel) {
		seenID[t.ID] = struct{}{}
		if mbid := strings.ToLower(strings.TrimSpace(t.MusicBrainzRecordingID)); mbid != "" {
			seenMBID[mbid] = struct{}{}
		}
		if key := quickPickArtistTitleKey(t); key != "" {
			seenArtistTitle[key] = struct{}{}
		}
	}

	selected := make([]*db.TrackModel, 0, limit)
	var overflow []*db.TrackModel

	for _, t := range ordered {
		if t == nil {
			continue
		}
		if isDuplicate(t) {
			markSeen(t)
			continue
		}
		albumKey := sonicAlbumKey(t)
		artistKey := sonicArtistKey(t)
		if (maxPerAlbum > 0 && albumKey != "" && albumCounts[albumKey] >= maxPerAlbum) ||
			(maxPerArtist > 0 && artistKey != "" && artistCounts[artistKey] >= maxPerArtist) {
			overflow = append(overflow, t)
			continue
		}
		markSeen(t)
		if albumKey != "" {
			albumCounts[albumKey]++
		}
		if artistKey != "" {
			artistCounts[artistKey]++
		}
		selected = append(selected, t)
		if len(selected) >= limit {
			return selected
		}
	}

	for _, t := range overflow {
		if len(selected) >= limit {
			break
		}
		if isDuplicate(t) {
			markSeen(t)
			continue
		}
		markSeen(t)
		selected = append(selected, t)
	}

	return selected
}

func quickPickArtistTitleKey(t *db.TrackModel) string {
	artist := quickPickPrimaryArtist(t)
	title := quickPickBaseTitle(t.Title)
	if artist == "" || title == "" {
		return ""
	}
	return artist + "\x00" + title
}

func quickPickPrimaryArtist(t *db.TrackModel) string {
	if t == nil {
		return ""
	}
	raw := ""
	if len(t.ArtistsJSON) > 0 && strings.TrimSpace(t.ArtistsJSON[0].Name) != "" {
		raw = t.ArtistsJSON[0].Name
	} else if strings.TrimSpace(t.Artist) != "" {
		raw = t.Artist
	} else {
		raw = t.AlbumArtist
	}
	s := strings.ToLower(strings.TrimSpace(raw))
	for _, sep := range []string{" feat. ", " feat ", " ft. ", " ft ", " featuring ", " (feat.", " (ft.", " [feat.", " [ft."} {
		if idx := strings.Index(s, sep); idx > 0 {
			s = strings.TrimSpace(s[:idx])
		}
	}
	return strings.Join(strings.Fields(s), " ")
}

func quickPickBaseTitle(title string) string {
	s := strings.ToLower(strings.TrimSpace(title))
	if s == "" {
		return ""
	}
	for {
		trimmed := stripTrailingReleaseSuffix(s)
		if trimmed == s || trimmed == "" {
			break
		}
		s = trimmed
	}
	return strings.Join(strings.Fields(s), " ")
}

func stripTrailingReleaseSuffix(s string) string {
	s = strings.TrimSpace(s)
	// Strip trailing (...) or [...] if it contains a release/edition/version marker.
	for _, pair := range [][2]byte{{'(', ')'}, {'[', ']'}} {
		if len(s) > 2 && s[len(s)-1] == pair[1] {
			openIdx := strings.LastIndexByte(s, pair[0])
			if openIdx > 0 {
				inner := strings.TrimSpace(s[openIdx+1 : len(s)-1])
				if isReleaseVariantTag(inner) {
					return strings.TrimSpace(s[:openIdx])
				}
			}
		}
	}
	// Strip trailing " - <edition/remaster/single>" suffix.
	if idx := strings.LastIndex(s, " - "); idx > 0 {
		suffix := strings.TrimSpace(s[idx+3:])
		if isReleaseVariantTag(suffix) {
			return strings.TrimSpace(s[:idx])
		}
	}
	return s
}

func isReleaseVariantTag(tag string) bool {
	if tag == "" {
		return false
	}
	// Pure 4-digit year (e.g. "2020").
	if len(tag) == 4 && tag[0] >= '1' && tag[0] <= '2' {
		allDigits := true
		for i := 0; i < 4; i++ {
			if tag[i] < '0' || tag[i] > '9' {
				allDigits = false
				break
			}
		}
		if allDigits {
			return true
		}
	}
	for _, kw := range []string{
		"remaster", "single", "album version", "radio edit", "radio version",
		"deluxe", "bonus", "explicit", "clean", "mono", "stereo",
		"feat.", "feat ", "ft.", "ft ", "featuring",
		"edition", "anniversary", "reissue", "re-issue", "original version",
		"lp version", "ep version", "edit",
	} {
		if strings.Contains(tag, kw) {
			return true
		}
	}
	return false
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
				if sonicArtistKey(t) != lastArtist {
					pickIdx = i
					break
				}
			}
		}
		chosen := remaining[pickIdx]
		out = append(out, chosen)
		lastArtist = sonicArtistKey(chosen)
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

	// Prioritize at least one sonic mix when available.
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
