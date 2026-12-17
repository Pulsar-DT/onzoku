package sonic

import (
	"math"
	"testing"

	"github.com/pulsar-dt/onzoku/internal/db"
)

func TestFindPathClampsCountToCandidates(t *testing.T) {
	cands := []db.SonicEmbedding{
		{MediaFileID: "t1", Embedding: []float32{1, 0}},
		{MediaFileID: "t2", Embedding: []float32{0, 1}},
	}
	path := FindPath([]float32{1, 0}, []float32{0, 1}, cands, 1_000_000_000)
	if len(path) != 2 {
		t.Fatalf("FindPath len = %d, want 2", len(path))
	}
}

func TestFindSimilarStandardizationAndHubnessReduction(t *testing.T) {
	// Simulate an all-positive cone (like legacy v1 log-mel embeddings) with two clusters
	// plus a generic "hub" track near the library centroid.
	// Every vector has large shared positive baseline [10, 10, 10, 10] plus small cluster offsets.
	anchor := []float32{10.8, 10.6, 9.4, 9.5}
	candidates := []db.SonicEmbedding{
		// True cluster-A neighbors (same direction from mean as anchor)
		{MediaFileID: "a1", Embedding: []float32{10.9, 10.5, 9.3, 9.4}},
		{MediaFileID: "a2", Embedding: []float32{10.7, 10.7, 9.5, 9.4}},
		{MediaFileID: "a3", Embedding: []float32{10.6, 10.5, 9.6, 9.6}},
		// Hub track sitting near the global mean [10, 10, 10, 10]
		{MediaFileID: "hub", Embedding: []float32{10.05, 10.02, 9.98, 9.99}},
		// Cluster-B tracks (opposite side of mean from anchor)
		{MediaFileID: "b1", Embedding: []float32{9.2, 9.4, 10.7, 10.6}},
		{MediaFileID: "b2", Embedding: []float32{9.3, 9.5, 10.6, 10.8}},
		{MediaFileID: "b3", Embedding: []float32{9.1, 9.3, 10.8, 10.7}},
		{MediaFileID: "b4", Embedding: []float32{9.4, 9.2, 10.5, 10.9}},
		// Extra neutral tracks near the centroid to make "hub" a strong dense hub
		{MediaFileID: "c1", Embedding: []float32{10.02, 10.01, 10.00, 10.01}},
		{MediaFileID: "c2", Embedding: []float32{10.01, 10.03, 9.99, 10.00}},
		{MediaFileID: "c3", Embedding: []float32{9.99, 10.02, 10.01, 9.98}},
	}

	hits := FindSimilar(anchor, candidates, 3)
	if len(hits) != 3 {
		t.Fatalf("len(hits) = %d, want 3", len(hits))
	}
	for i, h := range hits {
		if h.MediaFileID[0] != 'a' {
			t.Fatalf("hit[%d] = %s (score=%.4f), expected only cluster-A tracks in top 3: %+v", i, h.MediaFileID, h.Score, hits)
		}
	}
}

func TestFindSimilarForTrackHalfDoubleBPMCompatibility(t *testing.T) {
	if sim, ok := bpmCompatibility(70, 140); !ok || sim < 0.99 {
		t.Fatalf("half/double BPM (70 vs 140) = %.4f, want ~1.0", sim)
	}
	if sim, ok := bpmCompatibility(120, 165); !ok || sim > 0.25 {
		t.Fatalf("mismatched BPM (120 vs 165) = %.4f, want < 0.25", sim)
	}

	anchor := db.SonicEmbedding{
		MediaFileID: "anc",
		Embedding:   []float32{1, 0, 0, 0},
		BPM:         140,
		Energy:      0.8,
		Brightness:  0.7,
	}
	candidates := []db.SonicEmbedding{
		{MediaFileID: "wrong-tempo", Embedding: []float32{1, 0, 0, 0}, BPM: 95, Energy: 0.2, Brightness: 0.2},
		{MediaFileID: "half-tempo-match", Embedding: []float32{1, 0, 0, 0}, BPM: 70, Energy: 0.78, Brightness: 0.68},
	}

	hits := FindSimilarForTrack(anchor, candidates, 2)
	if len(hits) != 2 {
		t.Fatalf("len(hits) = %d, want 2", len(hits))
	}
	if hits[0].MediaFileID != "half-tempo-match" {
		t.Fatalf("top hit = %s, want half-tempo-match (hits=%+v)", hits[0].MediaFileID, hits)
	}
	if math.Abs(hits[0].Score-hits[1].Score) < 0.05 {
		t.Fatalf("expected clear score separation between tempo/energy match and mismatch: %+v", hits)
	}
}
