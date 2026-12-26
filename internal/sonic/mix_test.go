package sonic

import (
	"math"
	"testing"
	"time"

	"github.com/pulsar-dt/onzoku/internal/db"
)

func TestSonicMixComputeCentroidAndRocchioRepulsion(t *testing.T) {
	// 1. Two orthogonal unit vectors -> L2-normalized midpoint [1/sqrt(2), 1/sqrt(2), 0].
	c := ComputeCentroid([][]float32{{1, 0, 0}, {0, 1, 0}}, nil, 0)
	if len(c) != 3 {
		t.Fatalf("expected 3 dims, got %d", len(c))
	}
	want := float32(1.0 / math.Sqrt(2))
	if math.Abs(float64(c[0]-want)) > 1e-5 || math.Abs(float64(c[1]-want)) > 1e-5 || math.Abs(float64(c[2])) > 1e-5 {
		t.Fatalf("centroid = %v, want [%v, %v, 0]", c, want, want)
	}
	norm := math.Sqrt(float64(c[0]*c[0] + c[1]*c[1] + c[2]*c[2]))
	if math.Abs(norm-1.0) > 1e-5 {
		t.Fatalf("centroid norm = %v, want 1.0", norm)
	}

	// 2. Rocchio negative repulsion pulls centroid away from dim 1.
	posOnly := ComputeCentroid([][]float32{{0.8, 0.6, 0}}, nil, 0)
	repelled := ComputeCentroid([][]float32{{0.8, 0.6, 0}}, [][]float32{{0, 1, 0}}, 0.5)
	if repelled[1] >= posOnly[1] {
		t.Fatalf("expected Rocchio repulsion to lower dim 1: posOnly=%v repelled=%v", posOnly, repelled)
	}
	if repelled[0] <= posOnly[0] {
		t.Fatalf("expected Rocchio repulsion to increase dim 0 share: posOnly=%v repelled=%v", posOnly, repelled)
	}

	// 3. Exact cancellation falls back to positive centroid rather than returning nil/zero.
	fallback := ComputeCentroid([][]float32{{1, 0, 0}}, [][]float32{{1, 0, 0}}, 1.0)
	if len(fallback) != 3 || math.Abs(float64(fallback[0]-1.0)) > 1e-5 {
		t.Fatalf("cancellation fallback = %v, want [1 0 0]", fallback)
	}
}

func TestSonicMixFeedbackModifiers(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	cfg := DefaultFeedbackConfig()
	cfg.Now = now

	// Low-rated (1 and 2 stars) excluded by default.
	if _, excl := ApplyFeedbackModifier(0.95, TrackFeedback{Rating: 1}, cfg); !excl {
		t.Errorf("expected 1-star track to be excluded")
	}
	if _, excl := ApplyFeedbackModifier(0.95, TrackFeedback{Rating: 2}, cfg); !excl {
		t.Errorf("expected 2-star track to be excluded")
	}

	// Unrated (0) is NOT excluded or penalized.
	sUnrated, excl := ApplyFeedbackModifier(0.80, TrackFeedback{Rating: 0}, cfg)
	if excl || math.Abs(sUnrated-0.80) > 1e-9 {
		t.Errorf("unrated = (%v, %v), want (0.80, false)", sUnrated, excl)
	}

	// Non-excluding low-rating mode applies strong penalty.
	penCfg := cfg
	penCfg.ExcludeLowRated = false
	sLow, excl := ApplyFeedbackModifier(0.80, TrackFeedback{Rating: 1}, penCfg)
	if excl || sLow >= 0.40 {
		t.Errorf("penalized 1-star = (%v, %v), want < 0.40 and not excluded", sLow, excl)
	}

	// Recency decay: 1h ago penalized more than 18h ago; 30h ago (>24h) unpenalized.
	s1h, _ := ApplyFeedbackModifier(0.80, TrackFeedback{LastPlayed: now.Add(-1 * time.Hour)}, cfg)
	s18h, _ := ApplyFeedbackModifier(0.80, TrackFeedback{LastPlayed: now.Add(-18 * time.Hour)}, cfg)
	s30h, _ := ApplyFeedbackModifier(0.80, TrackFeedback{LastPlayed: now.Add(-30 * time.Hour)}, cfg)
	if !(s1h < s18h && s18h < s30h) {
		t.Errorf("expected s1h (%v) < s18h (%v) < s30h (%v)", s1h, s18h, s30h)
	}
	if math.Abs(s30h-0.80) > 1e-9 {
		t.Errorf("expected 30h ago track to have zero recency penalty, got %v", s30h)
	}

	// Starred & high-rated modest boost.
	sStar, _ := ApplyFeedbackModifier(0.80, TrackFeedback{Starred: true}, cfg)
	s4, _ := ApplyFeedbackModifier(0.80, TrackFeedback{Rating: 4}, cfg)
	s5, _ := ApplyFeedbackModifier(0.80, TrackFeedback{Rating: 5}, cfg)
	if !(sStar > 0.80 && s4 > 0.80 && s5 > s4) {
		t.Errorf("expected positive boosts: star=%v r4=%v r5=%v", sStar, s4, s5)
	}

	// Disabled feedback returns exact base score and never excludes.
	offCfg := cfg
	offCfg.Enabled = false
	sOff, excl := ApplyFeedbackModifier(0.75, TrackFeedback{Rating: 1, LastPlayed: now}, offCfg)
	if excl || math.Abs(sOff-0.75) > 1e-9 {
		t.Errorf("disabled feedback = (%v, %v), want (0.75, false)", sOff, excl)
	}
}

func TestSonicMixFindMixCentroidAndNegativeRepulsion(t *testing.T) {
	seeds := []db.SonicEmbedding{
		{MediaFileID: "s1", Embedding: []float32{1, 0, 0, 0}},
		{MediaFileID: "s2", Embedding: []float32{0, 1, 0, 0}},
	}
	candidates := []db.SonicEmbedding{
		seeds[0],
		seeds[1],
		{MediaFileID: "mid", Embedding: []float32{0.7, 0.7, 0, 0}},
		{MediaFileID: "near-s1", Embedding: []float32{0.95, 0.1, 0, 0}},
		{MediaFileID: "near-dim2", Embedding: []float32{0.4, 0.4, 0.8, 0}},
		{MediaFileID: "excluded", Embedding: []float32{0.71, 0.71, 0, 0}},
	}

	hits, err := FindMix(seeds, nil, candidates, MixQuery{
		SeedTrackIDs:    []string{"s1", "s2"},
		ExcludeTrackIDs: []string{"excluded"},
		Count:           10,
		HasSpacing:      true,
	}, nil, nil)
	if err != nil {
		t.Fatalf("FindMix failed: %v", err)
	}
	if len(hits) != 3 {
		t.Fatalf("expected 3 hits (seeds + excluded omitted), got %d: %+v", len(hits), hits)
	}
	if hits[0].MediaFileID != "mid" {
		t.Errorf("top hit = %q, want mid", hits[0].MediaFileID)
	}
	for _, h := range hits {
		if h.MediaFileID == "s1" || h.MediaFileID == "s2" || h.MediaFileID == "excluded" {
			t.Errorf("excluded track %q appeared in results", h.MediaFileID)
		}
	}

	// Negative seed near dim 1 repels candidates strong in dim 1 in favor of dim 0.
	neg := []db.SonicEmbedding{
		{MediaFileID: "neg", Embedding: []float32{0, 1, 0, 0}},
	}
	cands2 := []db.SonicEmbedding{
		{MediaFileID: "a-dim0", Embedding: []float32{0.9, 0.4, 0, 0}},
		{MediaFileID: "b-dim1", Embedding: []float32{0.4, 0.9, 0, 0}},
	}
	hitsNeg, err := FindMix(
		[]db.SonicEmbedding{{MediaFileID: "seed", Embedding: []float32{0.7, 0.7, 0, 0}}},
		neg,
		cands2,
		MixQuery{
			NegativeWeight: 0.6,
			HasNegWeight:   true,
			Count:          5,
			HasSpacing:     true,
		},
		nil,
		nil,
	)
	if err != nil {
		t.Fatalf("FindMix with negative failed: %v", err)
	}
	if len(hitsNeg) != 2 || hitsNeg[0].MediaFileID != "a-dim0" {
		t.Fatalf("expected a-dim0 ranked first after dim-1 repulsion, got %+v", hitsNeg)
	}
}

func TestSonicMixFindMixFeedbackAndArtistSpacing(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	seed := []db.SonicEmbedding{{MediaFileID: "seed", Embedding: []float32{1, 0, 0, 0}}}
	candidates := []db.SonicEmbedding{
		{MediaFileID: "t-low", Embedding: []float32{1.0, 0.0, 0, 0}},     // closest, but 1-star -> excluded
		{MediaFileID: "t-recent", Embedding: []float32{0.99, 0.05, 0, 0}}, // played 1h ago -> penalized
		{MediaFileID: "t-a1", Embedding: []float32{0.95, 0.1, 0, 0}},     // Artist A
		{MediaFileID: "t-a2", Embedding: []float32{0.94, 0.1, 0, 0}},     // Artist A
		{MediaFileID: "t-b1", Embedding: []float32{0.93, 0.1, 0, 0}},     // Artist B
		{MediaFileID: "t-c1", Embedding: []float32{0.92, 0.1, 0, 0}},     // Artist C (starred + 5★ -> boosted!)
	}
	artists := map[string]string{
		"t-low":    "ar-low",
		"t-recent": "ar-rec",
		"t-a1":     "ar-a",
		"t-a2":     "ar-a",
		"t-b1":     "ar-b",
		"t-c1":     "ar-c",
	}
	fb := map[string]TrackFeedback{
		"t-low":    {Rating: 1},
		"t-recent": {LastPlayed: now.Add(-1 * time.Hour)},
		"t-c1":     {Starred: true, Rating: 5},
	}
	cfg := DefaultFeedbackConfig()
	cfg.Now = now

	hits, err := FindMix(seed, nil, candidates, MixQuery{
		SeedTrackIDs:  []string{"seed"},
		Count:         5,
		ArtistSpacing: 2,
		HasSpacing:    true,
		Feedback:      cfg,
	}, artists, fb)
	if err != nil {
		t.Fatalf("FindMix failed: %v", err)
	}
	if len(hits) != 5 {
		t.Fatalf("expected 5 hits (t-low excluded), got %d: %+v", len(hits), hits)
	}
	for _, h := range hits {
		if h.MediaFileID == "t-low" {
			t.Fatalf("low-rated track t-low should have been excluded")
		}
	}
	if hits[0].MediaFileID != "t-c1" {
		t.Errorf("expected starred+5★ t-c1 to be boosted to #1, got %q", hits[0].MediaFileID)
	}
	// Verify recency penalty lowered t-recent's score well below unplayed tracks,
	// while artistSpacing=2 separated t-a1 and t-a2 by more than 2 positions.
	posByID := make(map[string]int, len(hits))
	scoreByID := make(map[string]float64, len(hits))
	for i, h := range hits {
		posByID[h.MediaFileID] = i
		scoreByID[h.MediaFileID] = h.Score
	}
	if !(scoreByID["t-recent"] < scoreByID["t-b1"]-0.20) {
		t.Errorf("expected t-recent score (%v) strongly penalized below t-b1 (%v)", scoreByID["t-recent"], scoreByID["t-b1"])
	}
	if gap := posByID["t-a2"] - posByID["t-a1"]; gap <= 2 {
		t.Errorf("expected artistSpacing=2 to separate t-a1 and t-a2 by >2 slots, got gap=%d (%+v)", gap, hits)
	}
	for i := 1; i < len(hits); i++ {
		if artists[hits[i].MediaFileID] == artists[hits[i-1].MediaFileID] {
			t.Errorf("consecutive duplicate artist at %d and %d: %+v", i-1, i, hits)
		}
	}
}

func TestSonicMixLargeCorpusCSLS(t *testing.T) {
	// Build a 12-track corpus (>= minCorpusForStandardization) to exercise Z-score + CSLS path.
	candidates := []db.SonicEmbedding{
		{MediaFileID: "s1", Embedding: []float32{1.0, 0.1, 0.0, 0.0}, BPM: 120, Energy: 0.7, Brightness: 0.6},
		{MediaFileID: "s2", Embedding: []float32{0.9, 0.2, 0.0, 0.0}, BPM: 122, Energy: 0.72, Brightness: 0.58},
		{MediaFileID: "match-1", Embedding: []float32{0.95, 0.15, 0.0, 0.0}, BPM: 121, Energy: 0.71, Brightness: 0.59},
		{MediaFileID: "match-2", Embedding: []float32{0.85, 0.25, 0.05, 0.0}, BPM: 118, Energy: 0.68, Brightness: 0.55},
		{MediaFileID: "far-1", Embedding: []float32{0.0, 0.0, 1.0, 0.0}, BPM: 70, Energy: 0.2, Brightness: 0.2},
		{MediaFileID: "far-2", Embedding: []float32{0.0, 0.0, 0.9, 0.2}, BPM: 75, Energy: 0.25, Brightness: 0.22},
		{MediaFileID: "far-3", Embedding: []float32{0.0, 0.0, 0.2, 0.9}, BPM: 80, Energy: 0.3, Brightness: 0.3},
		{MediaFileID: "far-4", Embedding: []float32{0.1, 0.0, 0.1, 0.95}, BPM: 85, Energy: 0.35, Brightness: 0.28},
		{MediaFileID: "far-5", Embedding: []float32{0.0, 0.8, 0.5, 0.1}, BPM: 95, Energy: 0.4, Brightness: 0.4},
		{MediaFileID: "far-6", Embedding: []float32{0.1, 0.9, 0.3, 0.1}, BPM: 100, Energy: 0.45, Brightness: 0.42},
		{MediaFileID: "far-7", Embedding: []float32{0.2, 0.7, 0.6, 0.2}, BPM: 92, Energy: 0.38, Brightness: 0.35},
		{MediaFileID: "far-8", Embedding: []float32{0.0, 0.2, 0.8, 0.5}, BPM: 78, Energy: 0.22, Brightness: 0.18},
	}

	hits, err := FindMix(candidates[:2], nil, candidates, MixQuery{
		SeedTrackIDs:   []string{"s1", "s2"},
		Count:          4,
		UseDescriptors: true,
		HasSpacing:     true,
	}, nil, nil)
	if err != nil {
		t.Fatalf("FindMix large corpus failed: %v", err)
	}
	if len(hits) != 4 {
		t.Fatalf("expected 4 hits, got %d", len(hits))
	}
	if hits[0].MediaFileID != "match-1" {
		t.Errorf("top hit = %q, want match-1", hits[0].MediaFileID)
	}
	for _, h := range hits {
		if h.MediaFileID == "s1" || h.MediaFileID == "s2" {
			t.Errorf("seed %q should be excluded", h.MediaFileID)
		}
		if h.Score < 0 || h.Score > 1 {
			t.Errorf("score out of [0,1]: %v", h.Score)
		}
	}
}
