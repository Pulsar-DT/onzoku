package sonic

import (
	"context"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"sort"
	"strings"

	"github.com/pulsar-dt/onzoku/internal/db"
)

const (
	// RadioDefaultCount is the default number of tracks returned by an acoustic radio query.
	RadioDefaultCount = 25
	// RadioMaxCount is the maximum number of tracks returned by an acoustic radio query.
	RadioMaxCount = 200
	// RadioDefaultArtistSpacing is the default minimum number of tracks between repeats of the same artist.
	RadioDefaultArtistSpacing = 2
	// RadioMaxArtistSpacing is the maximum supported artist spacing window.
	RadioMaxArtistSpacing = 10
)

// AcousticDescriptors holds normalized acoustic properties derived from a track's
// stored SonicEmbedding (BPM, energy, brightness, mood) for descriptor radio filtering.
type AcousticDescriptors struct {
	BPM          float64 `json:"bpm"`
	Energy       float64 `json:"energy"`
	Brightness   float64 `json:"brightness"`
	Valence      float64 `json:"valence"`
	Danceability float64 `json:"danceability"`
	Acousticness float64 `json:"acousticness"`
	Mood         string  `json:"mood,omitempty"`
}

// FloatRange represents an optional inclusive [Min, Max] numeric filter range.
type FloatRange struct {
	Min *float64 `json:"min,omitempty"`
	Max *float64 `json:"max,omitempty"`
}

// NewFloatRange constructs a FloatRange with both lower and upper bounds set.
func NewFloatRange(minVal, maxVal float64) FloatRange {
	return FloatRange{Min: &minVal, Max: &maxVal}
}

// MinFloatRange constructs a FloatRange with only a lower bound set.
func MinFloatRange(minVal float64) FloatRange {
	return FloatRange{Min: &minVal}
}

// MaxFloatRange constructs a FloatRange with only an upper bound set.
func MaxFloatRange(maxVal float64) FloatRange {
	return FloatRange{Max: &maxVal}
}

// IsEmpty reports whether neither Min nor Max is set.
func (r FloatRange) IsEmpty() bool {
	return r.Min == nil && r.Max == nil
}

// Contains reports whether v satisfies the inclusive bounds of r.
func (r FloatRange) Contains(v float64) bool {
	if r.Min != nil && v < *r.Min {
		return false
	}
	if r.Max != nil && v > *r.Max {
		return false
	}
	return true
}

// Validate checks that any configured bounds are finite, ordered, and within [lo, hi] when enforceBounds is true.
func (r FloatRange) Validate(name string, lo, hi float64, enforceBounds bool) error {
	if r.Min != nil {
		if math.IsNaN(*r.Min) || math.IsInf(*r.Min, 0) {
			return fmt.Errorf("%sMin must be finite", name)
		}
		if enforceBounds && (*r.Min < lo || *r.Min > hi) {
			return fmt.Errorf("%sMin must be between %.2f and %.2f", name, lo, hi)
		}
		if !enforceBounds && *r.Min < lo {
			return fmt.Errorf("%sMin must be >= %.2f", name, lo)
		}
	}
	if r.Max != nil {
		if math.IsNaN(*r.Max) || math.IsInf(*r.Max, 0) {
			return fmt.Errorf("%sMax must be finite", name)
		}
		if enforceBounds && (*r.Max < lo || *r.Max > hi) {
			return fmt.Errorf("%sMax must be between %.2f and %.2f", name, lo, hi)
		}
		if !enforceBounds && *r.Max < lo {
			return fmt.Errorf("%sMax must be >= %.2f", name, lo)
		}
	}
	if r.Min != nil && r.Max != nil && *r.Min > *r.Max {
		return fmt.Errorf("%sMin (%.2f) cannot exceed %sMax (%.2f)", name, *r.Min, name, *r.Max)
	}
	return nil
}

// MergeOverlay returns a new FloatRange starting from base and overriding Min/Max
// with any non-nil bounds from override.
func (r FloatRange) MergeOverlay(override FloatRange) FloatRange {
	out := r
	if override.Min != nil {
		v := *override.Min
		out.Min = &v
	}
	if override.Max != nil {
		v := *override.Max
		out.Max = &v
	}
	return out
}

// proximityScore scores how well an in-range value v aligns with the center of r.
// Returns (score in [0.5, 1.0], true) when r has at least one bound, or (0, false) when empty.
func (r FloatRange) proximityScore(v, defaultSpan float64) (float64, bool) {
	if r.IsEmpty() {
		return 0, false
	}
	switch {
	case r.Min != nil && r.Max != nil:
		span := *r.Max - *r.Min
		if span <= 1e-9 {
			return 1.0, true
		}
		mid := 0.5 * (*r.Min + *r.Max)
		dist := math.Abs(v-mid) / (0.5 * span)
		if dist > 1 {
			dist = 1
		}
		return 1.0 - 0.45*dist, true
	case r.Min != nil:
		// Favor values comfortably above Min without penalizing strong matches.
		excess := v - *r.Min
		if excess < 0 {
			return 0.5, true
		}
		span := defaultSpan
		if span <= 0 {
			span = 1.0
		}
		norm := math.Min(excess/span, 1.0)
		return 0.65 + 0.35*norm, true
	default:
		// r.Max != nil: favor values comfortably below Max.
		margin := *r.Max - v
		if margin < 0 {
			return 0.5, true
		}
		span := defaultSpan
		if span <= 0 {
			span = 1.0
		}
		norm := math.Min(margin/span, 1.0)
		return 0.65 + 0.35*norm, true
	}
}

// VibePreset defines a named acoustic radio envelope.
type VibePreset struct {
	ID           string     `json:"id"`
	Name         string     `json:"name"`
	Description  string     `json:"description"`
	Moods        []string   `json:"moods,omitempty"`
	BPM          FloatRange `json:"bpm,omitempty"`
	Energy       FloatRange `json:"energy,omitempty"`
	Brightness   FloatRange `json:"brightness,omitempty"`
	Valence      FloatRange `json:"valence,omitempty"`
	Danceability FloatRange `json:"danceability,omitempty"`
	Acousticness FloatRange `json:"acousticness,omitempty"`
}

var builtinVibePresets = []VibePreset{
	{
		ID:          "chill",
		Name:        "Chill",
		Description: "Laid-back, warm grooves with relaxed tempo and moderate energy.",
		Moods:       []string{"chill", "acoustic", "ambient"},
		BPM:         NewFloatRange(65, 115),
		Energy:      NewFloatRange(0.15, 0.55),
		Valence:     NewFloatRange(0.30, 0.85),
	},
	{
		ID:           "energetic",
		Name:         "Energetic",
		Description:  "High-momentum tracks with driving rhythm and strong energy.",
		Moods:        []string{"energetic", "upbeat", "intense"},
		BPM:          NewFloatRange(115, 195),
		Energy:       NewFloatRange(0.62, 1.0),
		Danceability: NewFloatRange(0.45, 1.0),
	},
	{
		ID:           "focus",
		Name:         "Focus",
		Description:  "Steady, low-distraction tracks suited for deep work or study.",
		Moods:        []string{"ambient", "chill", "acoustic"},
		BPM:          NewFloatRange(55, 115),
		Energy:       NewFloatRange(0.05, 0.48),
		Acousticness: NewFloatRange(0.35, 1.0),
	},
	{
		ID:           "workout",
		Name:         "Workout",
		Description:  "Fast, high-energy tracks with strong rhythmic pulse for training.",
		Moods:        []string{"energetic", "intense", "upbeat"},
		BPM:          NewFloatRange(120, 195),
		Energy:       NewFloatRange(0.70, 1.0),
		Danceability: NewFloatRange(0.50, 1.0),
	},
	{
		ID:          "late-night",
		Name:        "Late Night",
		Description: "Atmospheric, darker after-hours soundscapes with lower brightness.",
		Moods:       []string{"ambient", "dark", "chill", "melancholic"},
		BPM:         NewFloatRange(55, 112),
		Energy:      NewFloatRange(0.05, 0.48),
		Brightness:  NewFloatRange(0.0, 0.45),
	},
	{
		ID:           "upbeat",
		Name:         "Upbeat",
		Description:  "Bright, feel-good tracks with buoyant tempo and high valence.",
		Moods:        []string{"upbeat", "energetic"},
		BPM:          NewFloatRange(100, 155),
		Energy:       NewFloatRange(0.45, 0.95),
		Valence:      NewFloatRange(0.55, 1.0),
		Danceability: NewFloatRange(0.50, 1.0),
	},
	{
		ID:          "melancholy",
		Name:        "Melancholy",
		Description: "Introspective, bittersweet tracks with gentle energy and lower valence.",
		Moods:       []string{"melancholic", "dark", "acoustic"},
		BPM:         NewFloatRange(55, 112),
		Energy:      NewFloatRange(0.05, 0.50),
		Valence:     NewFloatRange(0.0, 0.45),
	},
}

var vibePresetAliases = map[string]string{
	"late_night":  "late-night",
	"latenight":   "late-night",
	"melancholic": "melancholy",
	"sad":         "melancholy",
	"study":       "focus",
	"gym":         "workout",
	"happy":       "upbeat",
}

// ListVibePresets returns a copy of all built-in vibe presets.
func ListVibePresets() []VibePreset {
	out := make([]VibePreset, len(builtinVibePresets))
	for i, p := range builtinVibePresets {
		cp := p
		if len(p.Moods) > 0 {
			cp.Moods = append([]string(nil), p.Moods...)
		}
		out[i] = cp
	}
	return out
}

// LookupVibePreset finds a built-in vibe preset by ID or common alias (case-insensitive).
func LookupVibePreset(name string) (VibePreset, bool) {
	key := strings.ToLower(strings.TrimSpace(name))
	if key == "" {
		return VibePreset{}, false
	}
	if canonical, ok := vibePresetAliases[key]; ok {
		key = canonical
	}
	for _, p := range builtinVibePresets {
		if p.ID == key {
			cp := p
			if len(p.Moods) > 0 {
				cp.Moods = append([]string(nil), p.Moods...)
			}
			return cp, true
		}
	}
	return VibePreset{}, false
}

func clamp01(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

// DeriveDescriptors computes deterministic acoustic descriptors (BPM, energy,
// brightness, valence, danceability, acousticness, mood) from a SonicEmbedding.
func DeriveDescriptors(emb db.SonicEmbedding) AcousticDescriptors {
	energy := clamp01(emb.Energy)
	brightness := clamp01(emb.Brightness)
	bpm := emb.BPM
	if math.IsNaN(bpm) || math.IsInf(bpm, 0) || bpm < 0 {
		bpm = 0
	}
	mood := strings.ToLower(strings.TrimSpace(emb.Mood))

	bpmNorm := 0.5
	bpmGroove := 0.40
	if bpm > 0 {
		bpmNorm = clamp01((bpm - 60.0) / 120.0)
		// Groove sweet spot peaks around ~118 BPM (house/pop/disco/funk) with smooth falloff.
		d := (bpm - 118.0) / 40.0
		bpmGroove = math.Exp(-(d * d))
	}

	valence := 0.55*brightness + 0.30*energy + 0.15*bpmNorm
	danceability := 0.50*bpmGroove + 0.35*energy + 0.15*brightness
	brightnessWarmth := 1.0 - math.Min(math.Abs(brightness-0.30)/0.70, 1.0)
	acousticness := 0.55*(1.0-energy) + 0.25*brightnessWarmth + 0.20*(1.0-bpmNorm)

	switch mood {
	case "upbeat":
		valence += 0.20
		danceability += 0.16
		acousticness -= 0.08
	case "energetic":
		valence += 0.12
		danceability += 0.14
		acousticness -= 0.20
	case "chill":
		valence += 0.05
		danceability += 0.02
		acousticness += 0.08
	case "acoustic":
		valence += 0.02
		danceability -= 0.12
		acousticness += 0.30
	case "ambient":
		valence -= 0.04
		danceability -= 0.25
		acousticness += 0.18
	case "intense":
		valence -= 0.10
		danceability += 0.04
		acousticness -= 0.22
	case "dark":
		valence -= 0.22
		danceability -= 0.05
		acousticness -= 0.05
	case "melancholic", "melancholy":
		valence -= 0.24
		danceability -= 0.15
		acousticness += 0.12
	}

	return AcousticDescriptors{
		BPM:          bpm,
		Energy:       clamp01(energy),
		Brightness:   clamp01(brightness),
		Valence:      clamp01(valence),
		Danceability: clamp01(danceability),
		Acousticness: clamp01(acousticness),
		Mood:         mood,
	}
}

// RadioQuery specifies filters, preset, diversity, and ranking options for acoustic descriptor radio.
type RadioQuery struct {
	Preset        string     `json:"preset,omitempty"`
	Moods         []string   `json:"moods,omitempty"`
	BPM           FloatRange `json:"bpm,omitempty"`
	Energy        FloatRange `json:"energy,omitempty"`
	Brightness    FloatRange `json:"brightness,omitempty"`
	Valence       FloatRange `json:"valence,omitempty"`
	Danceability  FloatRange `json:"danceability,omitempty"`
	Acousticness  FloatRange `json:"acousticness,omitempty"`
	SeedTrackID   string     `json:"seedTrackId,omitempty"`
	Count         int        `json:"count,omitempty"`
	ArtistSpacing int        `json:"artistSpacing,omitempty"`
	HasSpacing    bool       `json:"-"` // distinguishes explicit 0 from default
	MaxPerArtist  int        `json:"maxPerArtist,omitempty"`
	Seed          int64      `json:"seed,omitempty"`
}

// RadioHit is a ranked track selected by FilterAndRankRadio.
type RadioHit struct {
	MediaFileID  string              `json:"mediaFileId"`
	Score        float64             `json:"score"`
	Descriptors  AcousticDescriptors `json:"descriptors"`
	StdEmbedding []float32           `json:"-"`
}

// ErrUnknownVibePreset is returned when RadioQuery.Preset does not match any known preset.
var ErrUnknownVibePreset = errors.New("unknown vibe preset")

// ResolveRadioQuery merges any named vibe preset with explicit query overrides,
// applies defaults, and validates all numeric ranges.
func ResolveRadioQuery(q RadioQuery) (RadioQuery, *VibePreset, error) {
	resolved := q
	var presetPtr *VibePreset

	if strings.TrimSpace(q.Preset) != "" {
		p, ok := LookupVibePreset(q.Preset)
		if !ok {
			return RadioQuery{}, nil, fmt.Errorf("%w: %q", ErrUnknownVibePreset, q.Preset)
		}
		presetPtr = &p
		resolved.Preset = p.ID
		resolved.BPM = p.BPM.MergeOverlay(q.BPM)
		resolved.Energy = p.Energy.MergeOverlay(q.Energy)
		resolved.Brightness = p.Brightness.MergeOverlay(q.Brightness)
		resolved.Valence = p.Valence.MergeOverlay(q.Valence)
		resolved.Danceability = p.Danceability.MergeOverlay(q.Danceability)
		resolved.Acousticness = p.Acousticness.MergeOverlay(q.Acousticness)
		if len(resolved.Moods) == 0 && len(p.Moods) > 0 {
			resolved.Moods = append([]string(nil), p.Moods...)
		}
	}

	// Normalize moods list.
	if len(resolved.Moods) > 0 {
		clean := make([]string, 0, len(resolved.Moods))
		seen := make(map[string]struct{}, len(resolved.Moods))
		for _, m := range resolved.Moods {
			m = strings.ToLower(strings.TrimSpace(m))
			if m == "" {
				continue
			}
			if _, dup := seen[m]; dup {
				continue
			}
			seen[m] = struct{}{}
			clean = append(clean, m)
		}
		resolved.Moods = clean
	}

	if err := resolved.BPM.Validate("bpm", 0, 400, false); err != nil {
		return RadioQuery{}, nil, err
	}
	if err := resolved.Energy.Validate("energy", 0, 1, true); err != nil {
		return RadioQuery{}, nil, err
	}
	if err := resolved.Brightness.Validate("brightness", 0, 1, true); err != nil {
		return RadioQuery{}, nil, err
	}
	if err := resolved.Valence.Validate("valence", 0, 1, true); err != nil {
		return RadioQuery{}, nil, err
	}
	if err := resolved.Danceability.Validate("danceability", 0, 1, true); err != nil {
		return RadioQuery{}, nil, err
	}
	if err := resolved.Acousticness.Validate("acousticness", 0, 1, true); err != nil {
		return RadioQuery{}, nil, err
	}

	if resolved.Count <= 0 {
		resolved.Count = RadioDefaultCount
	}
	if resolved.Count > RadioMaxCount {
		resolved.Count = RadioMaxCount
	}
	if !resolved.HasSpacing && resolved.ArtistSpacing == 0 {
		resolved.ArtistSpacing = RadioDefaultArtistSpacing
	}
	if resolved.ArtistSpacing < 0 {
		resolved.ArtistSpacing = 0
	}
	if resolved.ArtistSpacing > RadioMaxArtistSpacing {
		resolved.ArtistSpacing = RadioMaxArtistSpacing
	}
	if resolved.MaxPerArtist < 0 {
		resolved.MaxPerArtist = 0
	}

	return resolved, presetPtr, nil
}

// FilterAndRankRadio filters candidates against q (resolving any vibe preset),
// scores each match by descriptor fit (+ optional seed embedding similarity),
// and applies artist diversity spacing.
func FilterAndRankRadio(
	candidates []db.SonicEmbedding,
	q RadioQuery,
	artistByTrack map[string]string,
	seedEmbedding []float32,
) ([]RadioHit, *VibePreset, error) {
	explicitMoods := len(q.Moods) > 0
	resolved, preset, err := ResolveRadioQuery(q)
	if err != nil {
		return nil, nil, err
	}
	if len(candidates) == 0 {
		return nil, preset, nil
	}

	moodSet := make(map[string]struct{}, len(resolved.Moods))
	for _, m := range resolved.Moods {
		moodSet[m] = struct{}{}
	}

	var rng *rand.Rand
	if resolved.Seed != 0 {
		s := uint64(resolved.Seed)
		rng = rand.New(rand.NewPCG(s, s^0x9e3779b97f4a7c15))
	}

	hits := make([]RadioHit, 0, len(candidates))
	for i := range candidates {
		c := candidates[i]
		if resolved.SeedTrackID != "" && c.MediaFileID == resolved.SeedTrackID {
			continue
		}
		desc := DeriveDescriptors(c)

		if !resolved.BPM.IsEmpty() {
			if desc.BPM <= 0 || !resolved.BPM.Contains(desc.BPM) {
				continue
			}
		}
		if !resolved.Energy.Contains(desc.Energy) {
			continue
		}
		if !resolved.Brightness.Contains(desc.Brightness) {
			continue
		}
		if !resolved.Valence.Contains(desc.Valence) {
			continue
		}
		if !resolved.Danceability.Contains(desc.Danceability) {
			continue
		}
		if !resolved.Acousticness.Contains(desc.Acousticness) {
			continue
		}

		_, moodMatches := moodSet[desc.Mood]
		if explicitMoods && !moodMatches {
			continue
		}

		// Compute descriptor proximity score.
		var sumScore float64
		var activeDims int
		if s, ok := resolved.BPM.proximityScore(desc.BPM, 40.0); ok {
			sumScore += s
			activeDims++
		}
		if s, ok := resolved.Energy.proximityScore(desc.Energy, 0.35); ok {
			sumScore += s
			activeDims++
		}
		if s, ok := resolved.Brightness.proximityScore(desc.Brightness, 0.35); ok {
			sumScore += s
			activeDims++
		}
		if s, ok := resolved.Valence.proximityScore(desc.Valence, 0.35); ok {
			sumScore += s
			activeDims++
		}
		if s, ok := resolved.Danceability.proximityScore(desc.Danceability, 0.35); ok {
			sumScore += s
			activeDims++
		}
		if s, ok := resolved.Acousticness.proximityScore(desc.Acousticness, 0.35); ok {
			sumScore += s
			activeDims++
		}

		score := 0.75
		if activeDims > 0 {
			score = sumScore / float64(activeDims)
		}
		if len(moodSet) > 0 {
			if moodMatches {
				score = 0.85*score + 0.15
			} else {
				score = 0.85 * score
			}
		}

		if len(seedEmbedding) > 0 && len(c.Embedding) == len(seedEmbedding) {
			sim := CosineSimilarity(seedEmbedding, c.Embedding)
			if sim < 0 {
				sim = 0
			}
			score = 0.55*score + 0.45*sim
		}

		score = clamp01(score)

		hits = append(hits, RadioHit{
			MediaFileID:  c.MediaFileID,
			Score:        score,
			Descriptors:  desc,
			StdEmbedding: c.Embedding,
		})
	}

	if len(hits) == 0 {
		return nil, preset, nil
	}

	sort.Slice(hits, func(i, j int) bool {
		if hits[i].Score != hits[j].Score {
			return hits[i].Score > hits[j].Score
		}
		return hits[i].MediaFileID < hits[j].MediaFileID
	})

	spaced := SpaceRadioHitsWithRNG(hits, artistByTrack, resolved.ArtistSpacing, resolved.MaxPerArtist, resolved.Count, rng)
	return spaced, preset, nil
}

// SpaceRadioHitsByArtist reorders relevance-sorted RadioHits to enforce artist
// diversity spacing (at least minSpacing tracks between repeats of the same artist
// whenever alternatives exist) and an optional per-artist cap.
func SpaceRadioHitsByArtist(
	hits []RadioHit,
	artistByTrack map[string]string,
	minSpacing int,
	maxPerArtist int,
	count int,
) []RadioHit {
	return SpaceRadioHitsWithRNG(hits, artistByTrack, minSpacing, maxPerArtist, count, nil)
}

// SpaceRadioHitsWithRNG reorders relevance-sorted RadioHits to enforce artist
// diversity spacing and an optional per-artist cap. When rng is non-nil, each
// step samples among eligible candidates within a quality floor (bestScore - 0.14)
// using temperature-scaled softmax (T = 0.055) for fresh, varied radio orderings.
func SpaceRadioHitsWithRNG(
	hits []RadioHit,
	artistByTrack map[string]string,
	minSpacing int,
	maxPerArtist int,
	count int,
	rng *rand.Rand,
) []RadioHit {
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
		qualityFloor = 0.14
		temperature  = 0.055
	)

	used := make([]bool, len(hits))
	selected := make([]RadioHit, 0, limit)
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

		// Pass 2: if spacing cannot be strictly met, pick among unused candidates
		// with the largest gap since that artist last played, still respecting maxPerArtist.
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
			bestScore := hits[eligible[0]].Score
			for _, idx := range eligible[1:] {
				if hits[idx].Score > bestScore {
					bestScore = hits[idx].Score
				}
			}
			minAllowed := bestScore - qualityFloor
			var sumW float64
			weights := make([]float64, 0, len(eligible))
			candIdxs := make([]int, 0, len(eligible))
			for _, idx := range eligible {
				sc := hits[idx].Score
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

// Radio runs an acoustic descriptor radio query against the cached user-scoped
// sonic corpus, optionally anchored by q.SeedTrackID.
func (c *CorpusCache) Radio(
	ctx context.Context,
	repo *db.SonicRepository,
	userID string,
	q RadioQuery,
	artistByTrack map[string]string,
) ([]RadioHit, *VibePreset, error) {
	if c == nil || repo == nil {
		return nil, nil, nil
	}
	// Validate query before touching DB/cache.
	if _, _, err := ResolveRadioQuery(q); err != nil {
		return nil, nil, err
	}

	scope, err := c.getOrLoad(ctx, repo, userID)
	if err != nil {
		return nil, nil, err
	}

	var seedEmb []float32
	if q.SeedTrackID != "" {
		if idx, ok := scope.byID[q.SeedTrackID]; ok {
			seedEmb = scope.raw[idx].Embedding
		} else {
			emb, err := repo.Get(ctx, q.SeedTrackID)
			if err != nil {
				return nil, nil, err
			}
			if emb != nil {
				seedEmb = emb.Embedding
			}
		}
	}

	return FilterAndRankRadio(scope.raw, q, artistByTrack, seedEmb)
}
