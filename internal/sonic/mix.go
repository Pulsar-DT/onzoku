package sonic

import (
	"context"
	"fmt"
	"math"
	"math/rand/v2"
	"sort"
	"strings"
	"time"

	"github.com/pulsar-dt/onzoku/internal/db"
)

const (
	// MixDefaultCount is the default number of tracks returned by a multi-seed sonic mix.
	MixDefaultCount = 25
	// MixMaxCount is the maximum number of tracks returned by a multi-seed sonic mix.
	MixMaxCount = 200
	// MixDefaultRecencyHours is the default recency-decay window in hours (#X-18).
	MixDefaultRecencyHours = 24.0
	// MixDefaultRecencyMaxPenalty is the maximum score penalty applied to a track played right now.
	MixDefaultRecencyMaxPenalty = 0.35
	// MixDefaultLowRatingPenalty is the penalty applied to 1-2 star tracks when not hard-excluded.
	MixDefaultLowRatingPenalty = 0.50
	// MixDefaultStarredBoost is the modest score boost applied to starred tracks (#X-18).
	MixDefaultStarredBoost = 0.08
	// MixDefaultHighRatingBoost is the modest score boost applied to 4-star tracks (5-star gets 1.5x).
	MixDefaultHighRatingBoost = 0.06
	// MixDefaultNegativeWeight is the default Rocchio repulsion weight for negative seeds.
	MixDefaultNegativeWeight = 0.35
	// MixMaxNegativeWeight caps the Rocchio negative repulsion weight.
	MixMaxNegativeWeight = 2.0
	// MixDefaultArtistSpacing is the default minimum number of tracks between repeats of the same artist.
	MixDefaultArtistSpacing = 2
	// MixMaxArtistSpacing is the maximum supported artist spacing window.
	MixMaxArtistSpacing = 10
)

// TrackFeedback holds per-user implicit & explicit interaction signals for a track (#X-18).
type TrackFeedback struct {
	Starred    bool
	Rating     int       // 0 = unrated, 1..5 = explicit user star rating
	PlayCount  int64
	LastPlayed time.Time // zero if never played
}

// FeedbackConfig controls #X-18 implicit recency decay and rating/star modifiers.
type FeedbackConfig struct {
	Enabled           bool
	Now               time.Time // defaults to time.Now() when zero
	RecencyHours      float64   // decay window in hours; <= 0 disables recency penalty
	RecencyMaxPenalty float64   // max penalty at age=0 (defaults to MixDefaultRecencyMaxPenalty)
	ExcludeLowRated   bool      // excludes rating in [1, 2] when true; otherwise penalizes
	LowRatingPenalty  float64   // penalty when ExcludeLowRated is false (defaults to MixDefaultLowRatingPenalty)
	StarredBoost      float64   // modest boost for starred tracks (defaults to MixDefaultStarredBoost)
	HighRatingBoost   float64   // modest boost for rating == 4 (rating == 5 gets 1.5x)
}

// DefaultFeedbackConfig returns the default #X-18 implicit & explicit feedback settings.
func DefaultFeedbackConfig() FeedbackConfig {
	return FeedbackConfig{
		Enabled:           true,
		RecencyHours:      MixDefaultRecencyHours,
		RecencyMaxPenalty: MixDefaultRecencyMaxPenalty,
		ExcludeLowRated:   true,
		LowRatingPenalty:  MixDefaultLowRatingPenalty,
		StarredBoost:      MixDefaultStarredBoost,
		HighRatingBoost:   MixDefaultHighRatingBoost,
	}
}

func (fc FeedbackConfig) normalized() FeedbackConfig {
	out := fc
	if out.Now.IsZero() {
		out.Now = time.Now()
	}
	if out.RecencyMaxPenalty <= 0 {
		out.RecencyMaxPenalty = MixDefaultRecencyMaxPenalty
	}
	if out.LowRatingPenalty <= 0 {
		out.LowRatingPenalty = MixDefaultLowRatingPenalty
	}
	if out.StarredBoost <= 0 {
		out.StarredBoost = MixDefaultStarredBoost
	}
	if out.HighRatingBoost <= 0 {
		out.HighRatingBoost = MixDefaultHighRatingBoost
	}
	return out
}

// ApplyFeedbackModifier applies #X-18 implicit recency decay, low-rating suppression,
// and starred/high-rating boosts to a candidate's base similarity score.
// Returns (adjustedScore, excluded). Note: rating == 0 means unrated and is never penalized.
func ApplyFeedbackModifier(baseScore float64, fb TrackFeedback, cfg FeedbackConfig) (float64, bool) {
	if !cfg.Enabled {
		return baseScore, false
	}
	c := cfg.normalized()

	// Strong suppression/exclusion for explicitly low-rated tracks (1-2 stars).
	if fb.Rating > 0 && fb.Rating <= 2 {
		if c.ExcludeLowRated {
			return 0, true
		}
		penalty := c.LowRatingPenalty
		if fb.Rating == 2 {
			penalty *= 0.70
		}
		baseScore -= penalty
	}

	// Recency decay penalty for tracks played within RecencyHours.
	if c.RecencyHours > 0 && !fb.LastPlayed.IsZero() {
		ageHours := c.Now.Sub(fb.LastPlayed).Hours()
		if ageHours < 0 {
			ageHours = 0
		}
		if ageHours < c.RecencyHours {
			decay := 1.0 - (ageHours / c.RecencyHours)
			baseScore -= c.RecencyMaxPenalty * decay
		}
	}

	// Modest positive boost for starred and high-rated tracks (4-5 stars).
	if fb.Starred {
		baseScore += c.StarredBoost
	}
	if fb.Rating >= 5 {
		baseScore += c.HighRatingBoost * 1.5
	} else if fb.Rating == 4 {
		baseScore += c.HighRatingBoost
	}

	if baseScore < 0 {
		baseScore = 0
	}
	return baseScore, false
}

// MixQuery configures a multi-seed centroid sonic mix (#X-16) with optional
// Rocchio negative-seed repulsion and #X-18 implicit feedback modifiers.
type MixQuery struct {
	SeedTrackIDs     []string
	NegativeTrackIDs []string
	ExcludeTrackIDs  []string
	NegativeWeight   float64
	HasNegWeight     bool
	Count            int
	ArtistSpacing    int
	HasSpacing       bool
	MaxPerArtist     int
	UseDescriptors   bool
	Feedback         FeedbackConfig
	Seed             int64
	Deterministic    bool
}

// MixHit is a ranked track returned by a multi-seed centroid sonic mix.
type MixHit struct {
	MediaFileID  string    `json:"mediaFileId"`
	Score        float64   `json:"score"`
	BaseScore    float64   `json:"baseScore"`
	Mood         string    `json:"mood,omitempty"`
	Energy       float64   `json:"energy,omitempty"`
	Brightness   float64   `json:"brightness,omitempty"`
	BPM          float64   `json:"bpm,omitempty"`
	StdEmbedding []float32 `json:"-"`

	rankScore float64 // unclamped adjusted score used for tie-free ranking near 1.0
}

// ResolveMixQuery normalizes defaults and validates numeric bounds on MixQuery.
func ResolveMixQuery(q MixQuery) (MixQuery, error) {
	resolved := q
	if resolved.Count <= 0 {
		resolved.Count = MixDefaultCount
	}
	if resolved.Count > MixMaxCount {
		resolved.Count = MixMaxCount
	}
	if !resolved.HasSpacing && resolved.ArtistSpacing == 0 {
		resolved.ArtistSpacing = MixDefaultArtistSpacing
	}
	if resolved.ArtistSpacing < 0 {
		resolved.ArtistSpacing = 0
	}
	if resolved.ArtistSpacing > MixMaxArtistSpacing {
		resolved.ArtistSpacing = MixMaxArtistSpacing
	}
	if resolved.MaxPerArtist < 0 {
		resolved.MaxPerArtist = 0
	}
	if !resolved.HasNegWeight && resolved.NegativeWeight == 0 {
		resolved.NegativeWeight = MixDefaultNegativeWeight
	}
	if math.IsNaN(resolved.NegativeWeight) || math.IsInf(resolved.NegativeWeight, 0) || resolved.NegativeWeight < 0 {
		return MixQuery{}, fmt.Errorf("negativeWeight must be a non-negative finite number")
	}
	if resolved.NegativeWeight > MixMaxNegativeWeight {
		resolved.NegativeWeight = MixMaxNegativeWeight
	}
	if math.IsNaN(resolved.Feedback.RecencyHours) || math.IsInf(resolved.Feedback.RecencyHours, 0) || resolved.Feedback.RecencyHours < 0 {
		return MixQuery{}, fmt.Errorf("recencyHours must be a non-negative finite number")
	}
	resolved.SeedTrackIDs = dedupeMixIDs(resolved.SeedTrackIDs)
	resolved.NegativeTrackIDs = dedupeMixIDs(resolved.NegativeTrackIDs)
	resolved.ExcludeTrackIDs = dedupeMixIDs(resolved.ExcludeTrackIDs)
	return resolved, nil
}

func dedupeMixIDs(ids []string) []string {
	if len(ids) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(ids))
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	return out
}

// ComputeCentroid computes the L2-normalized centroid of positive seed vectors,
// optionally subtracting negativeWeight * mean(negative) (Rocchio-style repulsion).
// If Rocchio subtraction cancels the vector to near-zero, it falls back to the
// L2-normalized positive centroid.
func ComputeCentroid(positive [][]float32, negative [][]float32, negativeWeight float64) []float32 {
	if len(positive) == 0 {
		return nil
	}
	dims := 0
	for _, v := range positive {
		if len(v) > 0 {
			dims = len(v)
			break
		}
	}
	if dims == 0 {
		return nil
	}

	posAcc := make([]float64, dims)
	posCount := 0
	for _, v := range positive {
		if len(v) != dims {
			continue
		}
		for d := 0; d < dims; d++ {
			x := float64(v[d])
			if math.IsNaN(x) || math.IsInf(x, 0) {
				continue
			}
			posAcc[d] += x
		}
		posCount++
	}
	if posCount == 0 {
		return nil
	}
	invPos := 1.0 / float64(posCount)
	for d := 0; d < dims; d++ {
		posAcc[d] *= invPos
	}

	combined := make([]float64, dims)
	copy(combined, posAcc)

	if len(negative) > 0 && negativeWeight > 0 {
		negAcc := make([]float64, dims)
		negCount := 0
		for _, v := range negative {
			if len(v) != dims {
				continue
			}
			for d := 0; d < dims; d++ {
				x := float64(v[d])
				if math.IsNaN(x) || math.IsInf(x, 0) {
					continue
				}
				negAcc[d] += x
			}
			negCount++
		}
		if negCount > 0 {
			invNeg := 1.0 / float64(negCount)
			for d := 0; d < dims; d++ {
				combined[d] -= negativeWeight * (negAcc[d] * invNeg)
			}
		}
	}

	if out, ok := normalizeFloat64ToFloat32(combined); ok {
		return out
	}
	if out, ok := normalizeFloat64ToFloat32(posAcc); ok {
		return out
	}
	return nil
}

func normalizeFloat64ToFloat32(v []float64) ([]float32, bool) {
	var normSq float64
	for _, x := range v {
		normSq += x * x
	}
	if normSq <= 1e-12 || math.IsNaN(normSq) || math.IsInf(normSq, 0) {
		return nil, false
	}
	inv := 1.0 / math.Sqrt(normSq)
	out := make([]float32, len(v))
	for i, x := range v {
		out[i] = float32(x * inv)
	}
	return out, true
}

func averageSeedDescriptors(seeds []db.SonicEmbedding) db.SonicEmbedding {
	var bpmSum, energySum, brightSum float64
	var bpmN, energyN, brightN int
	for _, s := range seeds {
		if s.BPM > 0 && !math.IsNaN(s.BPM) && !math.IsInf(s.BPM, 0) {
			bpmSum += s.BPM
			bpmN++
		}
		if s.Energy > 0 && !math.IsNaN(s.Energy) && !math.IsInf(s.Energy, 0) {
			energySum += s.Energy
			energyN++
		}
		if s.Brightness > 0 && !math.IsNaN(s.Brightness) && !math.IsInf(s.Brightness, 0) {
			brightSum += s.Brightness
			brightN++
		}
	}
	var anchor db.SonicEmbedding
	if bpmN > 0 {
		anchor.BPM = bpmSum / float64(bpmN)
	}
	if energyN > 0 {
		anchor.Energy = energySum / float64(energyN)
	}
	if brightN > 0 {
		anchor.Brightness = brightSum / float64(brightN)
	}
	return anchor
}

func buildMixExcludeSet(q MixQuery, seeds, negatives []db.SonicEmbedding) map[string]struct{} {
	excl := make(map[string]struct{}, len(q.SeedTrackIDs)+len(q.NegativeTrackIDs)+len(q.ExcludeTrackIDs)+len(seeds)+len(negatives))
	for _, id := range q.SeedTrackIDs {
		excl[id] = struct{}{}
	}
	for _, id := range q.NegativeTrackIDs {
		excl[id] = struct{}{}
	}
	for _, id := range q.ExcludeTrackIDs {
		excl[id] = struct{}{}
	}
	for _, s := range seeds {
		if s.MediaFileID != "" {
			excl[s.MediaFileID] = struct{}{}
		}
	}
	for _, n := range negatives {
		if n.MediaFileID != "" {
			excl[n.MediaFileID] = struct{}{}
		}
	}
	return excl
}

// ApplyFeedbackToMixHits applies #X-18 feedback modifiers to pre-scored MixHits,
// dropping excluded low-rated tracks and re-sorting by adjusted score descending.
func ApplyFeedbackToMixHits(
	hits []MixHit,
	feedbackByTrack map[string]TrackFeedback,
	cfg FeedbackConfig,
) []MixHit {
	if len(hits) == 0 {
		return nil
	}
	if !cfg.Enabled || len(feedbackByTrack) == 0 {
		out := make([]MixHit, len(hits))
		copy(out, hits)
		for i := range out {
			if out[i].rankScore == 0 && out[i].Score > 0 {
				out[i].rankScore = out[i].Score
			}
		}
		sortMixHits(out)
		return out
	}

	out := make([]MixHit, 0, len(hits))
	for _, h := range hits {
		base := h.BaseScore
		if base == 0 && h.Score > 0 {
			base = h.Score
		}
		fb, hasFB := feedbackByTrack[h.MediaFileID]
		if !hasFB {
			h.rankScore = base
			h.Score = clampMix01(base)
			out = append(out, h)
			continue
		}
		adj, excluded := ApplyFeedbackModifier(base, fb, cfg)
		if excluded {
			continue
		}
		h.rankScore = adj
		h.Score = clampMix01(adj)
		out = append(out, h)
	}
	sortMixHits(out)
	return out
}

// ApplyNoveltyPenaltyToMixHits subtracts per-track novelty penalties (e.g. for
// recently-served radio/mix tracks) from MixHit scores and re-sorts descending.
func ApplyNoveltyPenaltyToMixHits(hits []MixHit, penalties map[string]float64) []MixHit {
	if len(hits) == 0 || len(penalties) == 0 {
		return hits
	}
	out := make([]MixHit, len(hits))
	copy(out, hits)
	for i := range out {
		if out[i].rankScore == 0 && out[i].Score > 0 {
			out[i].rankScore = out[i].Score
		}
		if p, ok := penalties[out[i].MediaFileID]; ok && p > 0 {
			out[i].rankScore -= p
			if out[i].rankScore < 0 {
				out[i].rankScore = 0
			}
			out[i].Score = clampMix01(out[i].rankScore)
		}
	}
	sortMixHits(out)
	return out
}

func clampMix01(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

func sortMixHits(hits []MixHit) {
	sort.Slice(hits, func(i, j int) bool {
		if hits[i].rankScore != hits[j].rankScore {
			return hits[i].rankScore > hits[j].rankScore
		}
		if hits[i].BaseScore != hits[j].BaseScore {
			return hits[i].BaseScore > hits[j].BaseScore
		}
		return hits[i].MediaFileID < hits[j].MediaFileID
	})
}

// SpaceMixHitsByArtist reorders relevance-sorted MixHits to enforce artist
// diversity spacing (at least minSpacing tracks between repeats of the same artist
// whenever alternatives exist) and an optional per-artist cap.
func SpaceMixHitsByArtist(
	hits []MixHit,
	artistByTrack map[string]string,
	minSpacing int,
	maxPerArtist int,
	count int,
) []MixHit {
	return SpaceMixHitsWithRNG(hits, artistByTrack, minSpacing, maxPerArtist, count, nil)
}

func effectiveMixRankScore(h MixHit) float64 {
	if h.rankScore > 0 {
		return h.rankScore
	}
	return h.Score
}

// SpaceMixHitsWithRNG reorders relevance-sorted MixHits to enforce artist
// diversity spacing and an optional per-artist cap. When rng is non-nil, each
// step applies mild temperature-scaled softmax sampling (quality floor 0.10,
// T = 0.04) so repeated mixes stay fresh without promoting weak outliers.
func SpaceMixHitsWithRNG(
	hits []MixHit,
	artistByTrack map[string]string,
	minSpacing int,
	maxPerArtist int,
	count int,
	rng *rand.Rand,
) []MixHit {
	if len(hits) == 0 || count <= 0 {
		return nil
	}
	if minSpacing < 0 {
		minSpacing = 0
	}

	limit := count
	if limit > len(hits) {
		limit = len(hits)
	}

	const (
		qualityFloor = 0.10
		temperature  = 0.04
	)

	used := make([]bool, len(hits))
	selected := make([]MixHit, 0, limit)
	lastPos := make(map[string]int)
	artistCounts := make(map[string]int)
	eligible := make([]int, 0, len(hits))

	for pos := 0; pos < limit; pos++ {
		eligible = eligible[:0]

		// Pass 1: candidates satisfying both minSpacing and maxPerArtist.
		for i, h := range hits {
			if used[i] {
				continue
			}
			ar := ""
			if artistByTrack != nil {
				ar = artistByTrack[h.MediaFileID]
			}
			if ar != "" {
				if maxPerArtist > 0 && artistCounts[ar] >= maxPerArtist {
					continue
				}
				if minSpacing > 0 {
					if prev, seen := lastPos[ar]; seen && (pos-prev) <= minSpacing {
						continue
					}
				}
			}
			eligible = append(eligible, i)
		}

		// Pass 2: if strict spacing cannot be satisfied, pick among unused candidates
		// with the largest gap since that artist last appeared, while still respecting maxPerArtist.
		if len(eligible) == 0 {
			bestGap := -1
			for i, h := range hits {
				if used[i] {
					continue
				}
				ar := ""
				if artistByTrack != nil {
					ar = artistByTrack[h.MediaFileID]
				}
				if ar != "" && maxPerArtist > 0 && artistCounts[ar] >= maxPerArtist {
					continue
				}
				gap := pos + 1
				if ar != "" {
					if prev, seen := lastPos[ar]; seen {
						gap = pos - prev
					}
				}
				if gap > bestGap {
					bestGap = gap
					eligible = eligible[:0]
					eligible = append(eligible, i)
				} else if gap == bestGap {
					eligible = append(eligible, i)
				}
			}
		}

		if len(eligible) == 0 {
			break
		}

		bestIdx := eligible[0]
		if rng != nil && len(eligible) > 1 {
			bestScore := effectiveMixRankScore(hits[eligible[0]])
			for _, idx := range eligible[1:] {
				if sc := effectiveMixRankScore(hits[idx]); sc > bestScore {
					bestScore = sc
				}
			}
			minAllowed := bestScore - qualityFloor
			var sumW float64
			weights := make([]float64, 0, len(eligible))
			candIdxs := make([]int, 0, len(eligible))
			for _, idx := range eligible {
				sc := effectiveMixRankScore(hits[idx])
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
		chosen := hits[bestIdx]
		selected = append(selected, chosen)
		if artistByTrack != nil {
			if ar := artistByTrack[chosen.MediaFileID]; ar != "" {
				lastPos[ar] = pos
				artistCounts[ar]++
			}
		}
	}

	return selected
}

func rankCentroidSmallCorpus(
	centroid []float32,
	anchorDesc db.SonicEmbedding,
	items []db.SonicEmbedding,
	excl map[string]struct{},
	useDescriptors bool,
) []MixHit {
	hits := make([]MixHit, 0, len(items))
	for i := range items {
		c := items[i]
		if _, skip := excl[c.MediaFileID]; skip {
			continue
		}
		sim := CosineSimilarity(centroid, c.Embedding)
		if sim < 0 {
			sim = 0
		}
		if useDescriptors {
			sim = descriptorBlend(sim, anchorDesc, c, true)
		}
		sim = clampMix01(sim)
		hits = append(hits, MixHit{
			MediaFileID:  c.MediaFileID,
			Score:        sim,
			BaseScore:    sim,
			Mood:         c.Mood,
			Energy:       c.Energy,
			Brightness:   c.Brightness,
			BPM:          c.BPM,
			StdEmbedding: c.Embedding,
			rankScore:    sim,
		})
	}
	sortMixHits(hits)
	return hits
}

func rankCentroidCSLS(
	centroid []float32,
	anchorDesc db.SonicEmbedding,
	items []db.SonicEmbedding,
	excl map[string]struct{},
	zRow func(i int) []float32,
	refVecs [][]float32,
	refIdxByItem map[int]int,
	shortlistCap int,
	useDescriptors bool,
) []MixHit {
	type scoredCand struct {
		idx  int
		cosZ float64
	}
	scored := make([]scoredCand, 0, len(items))
	for i := range items {
		if _, skip := excl[items[i].MediaFileID]; skip {
			continue
		}
		scored = append(scored, scoredCand{idx: i, cosZ: dotFloat32(centroid, zRow(i))})
	}
	if len(scored) == 0 {
		return nil
	}

	sort.Slice(scored, func(i, j int) bool {
		if scored[i].cosZ != scored[j].cosZ {
			return scored[i].cosZ > scored[j].cosZ
		}
		return items[scored[i].idx].MediaFileID < items[scored[j].idx].MediaFileID
	})

	shortlist := shortlistCap
	if shortlist < cslsShortlistMin {
		shortlist = cslsShortlistMin
	}
	if shortlist > len(scored) {
		shortlist = len(scored)
	}
	short := scored[:shortlist]

	k := cslsNeighbors
	if k >= len(refVecs) {
		k = len(refVecs) - 1
	}
	rAnchor := meanTopKSimilarityExcluding(centroid, refVecs, -1, -1, k)

	hits := make([]MixHit, 0, len(short))
	for _, sc := range short {
		c := items[sc.idx]
		zv := zRow(sc.idx)
		selfRef := -1
		if ri, ok := refIdxByItem[sc.idx]; ok {
			selfRef = ri
		}
		rCand := meanTopKSimilarityExcluding(zv, refVecs, selfRef, -1, k)

		effCos := sc.cosZ + 0.5*(rAnchor-rCand)
		effCos = clampMix01(effCos)
		finalScore := descriptorBlend(effCos, anchorDesc, c, useDescriptors)
		finalScore = clampMix01(finalScore)

		hits = append(hits, MixHit{
			MediaFileID:  c.MediaFileID,
			Score:        finalScore,
			BaseScore:    finalScore,
			Mood:         c.Mood,
			Energy:       c.Energy,
			Brightness:   c.Brightness,
			BPM:          c.BPM,
			StdEmbedding: zv,
			rankScore:    finalScore,
		})
	}

	sortMixHits(hits)
	return hits
}

func dominantSeedDims(seeds []db.SonicEmbedding) int {
	counts := make(map[int]int)
	bestDim := 0
	bestCount := 0
	for _, s := range seeds {
		d := len(s.Embedding)
		if d == 0 {
			continue
		}
		counts[d]++
		if counts[d] > bestCount || (counts[d] == bestCount && d > bestDim) {
			bestCount = counts[d]
			bestDim = d
		}
	}
	return bestDim
}

// FindMix computes a multi-seed centroid sonic mix from raw embeddings, applying
// optional Rocchio negative-seed repulsion, #X-18 feedback modifiers, seed/negative/explicit
// exclusion, and artist diversity spacing.
func FindMix(
	seeds []db.SonicEmbedding,
	negatives []db.SonicEmbedding,
	candidates []db.SonicEmbedding,
	q MixQuery,
	artistByTrack map[string]string,
	feedbackByTrack map[string]TrackFeedback,
) ([]MixHit, error) {
	resolved, err := ResolveMixQuery(q)
	if err != nil {
		return nil, err
	}
	if len(seeds) == 0 || len(candidates) == 0 {
		return nil, nil
	}

	dims := dominantSeedDims(seeds)
	if dims == 0 {
		return nil, nil
	}

	matchingSeeds := make([]db.SonicEmbedding, 0, len(seeds))
	for _, s := range seeds {
		if len(s.Embedding) == dims {
			matchingSeeds = append(matchingSeeds, s)
		}
	}
	if len(matchingSeeds) == 0 {
		return nil, nil
	}

	matchingNegs := make([]db.SonicEmbedding, 0, len(negatives))
	for _, n := range negatives {
		if len(n.Embedding) == dims {
			matchingNegs = append(matchingNegs, n)
		}
	}

	valid := make([]db.SonicEmbedding, 0, len(candidates))
	for _, c := range candidates {
		if len(c.Embedding) == dims {
			valid = append(valid, c)
		}
	}
	if len(valid) == 0 {
		return nil, nil
	}

	excl := buildMixExcludeSet(resolved, matchingSeeds, matchingNegs)
	anchorDesc := averageSeedDescriptors(matchingSeeds)

	var hits []MixHit
	if len(valid) < minCorpusForStandardization {
		posVecs := make([][]float32, len(matchingSeeds))
		for i, s := range matchingSeeds {
			posVecs[i] = unitNormalizeFloat32(s.Embedding)
		}
		negVecs := make([][]float32, len(matchingNegs))
		for i, n := range matchingNegs {
			negVecs[i] = unitNormalizeFloat32(n.Embedding)
		}
		centroid := ComputeCentroid(posVecs, negVecs, resolved.NegativeWeight)
		if len(centroid) == 0 {
			return nil, nil
		}
		hits = rankCentroidSmallCorpus(centroid, anchorDesc, valid, excl, resolved.UseDescriptors)
	} else {
		extra := make([][]float32, 0, len(matchingSeeds)+len(matchingNegs))
		for _, s := range matchingSeeds {
			extra = append(extra, s.Embedding)
		}
		for _, n := range matchingNegs {
			extra = append(extra, n.Embedding)
		}
		stats := computeCorpusStats(extra, valid, dims)
		posVecs := make([][]float32, len(matchingSeeds))
		for i, s := range matchingSeeds {
			posVecs[i] = standardizeUnit(s.Embedding, stats)
		}
		negVecs := make([][]float32, len(matchingNegs))
		for i, n := range matchingNegs {
			negVecs[i] = standardizeUnit(n.Embedding, stats)
		}
		centroid := ComputeCentroid(posVecs, negVecs, resolved.NegativeWeight)
		if len(centroid) == 0 {
			return nil, nil
		}

		zValid := make([][]float32, len(valid))
		for i := range valid {
			zValid[i] = standardizeUnit(valid[i].Embedding, stats)
		}
		zRow := func(i int) []float32 { return zValid[i] }
		refVecs, refIdxByValid := buildCSLSRefSet(len(zValid), zRow)
		hits = rankCentroidCSLS(
			centroid,
			anchorDesc,
			valid,
			excl,
			zRow,
			refVecs,
			refIdxByValid,
			resolved.Count*cslsShortlistMultiplier,
			resolved.UseDescriptors,
		)
	}

	hits = ApplyFeedbackToMixHits(hits, feedbackByTrack, resolved.Feedback)
	if len(hits) == 0 {
		return nil, nil
	}
	var rng *rand.Rand
	if !resolved.Deterministic && resolved.Seed != 0 {
		s := uint64(resolved.Seed)
		rng = rand.New(rand.NewPCG(s, s^0x9e3779b97f4a7c15))
	}
	return SpaceMixHitsWithRNG(hits, artistByTrack, resolved.ArtistSpacing, resolved.MaxPerArtist, resolved.Count, rng), nil
}

// SimilarForSeeds runs a multi-seed centroid sonic mix (#X-16) against the cached
// user-scoped standardized sonic corpus, optionally applying Rocchio negative-seed
// repulsion, #X-18 feedback modifiers, and artist diversity spacing.
// Returns (hits, resolvedSeedCount, err).
func (c *CorpusCache) SimilarForSeeds(
	ctx context.Context,
	repo *db.SonicRepository,
	userID string,
	q MixQuery,
	artistByTrack map[string]string,
	feedbackByTrack map[string]TrackFeedback,
) ([]MixHit, int, error) {
	if c == nil || repo == nil {
		return nil, 0, nil
	}
	resolved, err := ResolveMixQuery(q)
	if err != nil {
		return nil, 0, err
	}
	if len(resolved.SeedTrackIDs) == 0 {
		return nil, 0, nil
	}

	scope, err := c.getOrLoad(ctx, repo, userID)
	if err != nil {
		return nil, 0, err
	}

	lookup := func(id string) (*db.SonicEmbedding, error) {
		if idx, ok := scope.byID[id]; ok {
			e := scope.raw[idx]
			return &e, nil
		}
		return repo.Get(ctx, id)
	}

	seeds := make([]db.SonicEmbedding, 0, len(resolved.SeedTrackIDs))
	for _, id := range resolved.SeedTrackIDs {
		emb, gErr := lookup(id)
		if gErr != nil {
			return nil, 0, gErr
		}
		if emb != nil && len(emb.Embedding) > 0 {
			seeds = append(seeds, *emb)
		}
	}
	if len(seeds) == 0 {
		return nil, 0, nil
	}

	dims := dominantSeedDims(seeds)
	dc := scope.byDims[dims]
	if dc == nil || len(dc.items) == 0 {
		return nil, 0, nil
	}

	matchingSeeds := make([]db.SonicEmbedding, 0, len(seeds))
	for _, s := range seeds {
		if len(s.Embedding) == dims {
			matchingSeeds = append(matchingSeeds, s)
		}
	}
	if len(matchingSeeds) == 0 {
		return nil, 0, nil
	}

	matchingNegs := make([]db.SonicEmbedding, 0, len(resolved.NegativeTrackIDs))
	for _, id := range resolved.NegativeTrackIDs {
		emb, gErr := lookup(id)
		if gErr != nil {
			return nil, 0, gErr
		}
		if emb != nil && len(emb.Embedding) == dims {
			matchingNegs = append(matchingNegs, *emb)
		}
	}

	excl := buildMixExcludeSet(resolved, matchingSeeds, matchingNegs)
	anchorDesc := averageSeedDescriptors(matchingSeeds)

	useStd := len(dc.items) >= minCorpusForStandardization && len(dc.zMatrix) > 0
	var hits []MixHit
	if !useStd {
		posVecs := make([][]float32, len(matchingSeeds))
		for i, s := range matchingSeeds {
			posVecs[i] = unitNormalizeFloat32(s.Embedding)
		}
		negVecs := make([][]float32, len(matchingNegs))
		for i, n := range matchingNegs {
			negVecs[i] = unitNormalizeFloat32(n.Embedding)
		}
		centroid := ComputeCentroid(posVecs, negVecs, resolved.NegativeWeight)
		if len(centroid) == 0 {
			return nil, len(matchingSeeds), nil
		}
		hits = rankCentroidSmallCorpus(centroid, anchorDesc, dc.items, excl, resolved.UseDescriptors)
	} else {
		vecFor := func(e db.SonicEmbedding) []float32 {
			if idx, ok := dc.idxByID[e.MediaFileID]; ok {
				return dc.zRow(idx)
			}
			return standardizeUnit(e.Embedding, dc.stats)
		}
		posVecs := make([][]float32, len(matchingSeeds))
		for i, s := range matchingSeeds {
			posVecs[i] = vecFor(s)
		}
		negVecs := make([][]float32, len(matchingNegs))
		for i, n := range matchingNegs {
			negVecs[i] = vecFor(n)
		}
		centroid := ComputeCentroid(posVecs, negVecs, resolved.NegativeWeight)
		if len(centroid) == 0 {
			return nil, len(matchingSeeds), nil
		}
		hits = rankCentroidCSLS(
			centroid,
			anchorDesc,
			dc.items,
			excl,
			dc.zRow,
			dc.refVecs,
			dc.refIdxByItem,
			resolved.Count*cslsShortlistMultiplier,
			resolved.UseDescriptors,
		)
	}

	hits = ApplyFeedbackToMixHits(hits, feedbackByTrack, resolved.Feedback)
	if len(hits) == 0 {
		return nil, len(matchingSeeds), nil
	}
	var rng *rand.Rand
	if !resolved.Deterministic && resolved.Seed != 0 {
		s := uint64(resolved.Seed)
		rng = rand.New(rand.NewPCG(s, s^0x9e3779b97f4a7c15))
	}
	spaced := SpaceMixHitsWithRNG(hits, artistByTrack, resolved.ArtistSpacing, resolved.MaxPerArtist, resolved.Count, rng)
	return spaced, len(matchingSeeds), nil
}
