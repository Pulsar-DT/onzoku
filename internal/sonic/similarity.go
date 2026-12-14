package sonic

import (
	"math"
	"sort"

	"github.com/rapidfuge/onzoku/internal/db"
)

// CosineSimilarity computes the cosine similarity between two equal-length float32 vectors.
// Returns 0 if the vectors are empty, differ in length, or either has zero magnitude.
func CosineSimilarity(a, b []float32) float64 {
	if len(a) == 0 || len(a) != len(b) {
		return 0
	}
	var dot, normA, normB float64
	for i := range a {
		av := float64(a[i])
		bv := float64(b[i])
		dot += av * bv
		normA += av * av
		normB += bv * bv
	}
	if normA == 0 || normB == 0 {
		return 0
	}
	score := dot / (math.Sqrt(normA) * math.Sqrt(normB))
	if math.IsNaN(score) || math.IsInf(score, 0) {
		return 0
	}
	return score
}

// FindSimilar returns up to count candidates ordered by descending cosine similarity to anchor.
func FindSimilar(anchor []float32, candidates []db.SonicEmbedding, count int) []SimilarityHit {
	if count <= 0 || len(anchor) == 0 || len(candidates) == 0 {
		return nil
	}

	hits := make([]SimilarityHit, 0, len(candidates))
	for _, c := range candidates {
		if len(c.Embedding) != len(anchor) {
			continue
		}
		hits = append(hits, SimilarityHit{
			MediaFileID: c.MediaFileID,
			Score:       CosineSimilarity(anchor, c.Embedding),
			Mood:        c.Mood,
			Energy:      c.Energy,
			Brightness:  c.Brightness,
			BPM:         c.BPM,
		})
	}

	sort.Slice(hits, func(i, j int) bool {
		if hits[i].Score != hits[j].Score {
			return hits[i].Score > hits[j].Score
		}
		return hits[i].MediaFileID < hits[j].MediaFileID
	})

	if len(hits) > count {
		hits = hits[:count]
	}
	return hits
}

// FindPath builds a smooth sonic transition of up to count unique tracks by linearly
// interpolating between start and end in embedding space and selecting the closest
// unused candidate at each step.
func FindPath(start, end []float32, candidates []db.SonicEmbedding, count int) []SimilarityHit {
	if count <= 0 || len(start) == 0 || len(start) != len(end) || len(candidates) == 0 {
		return nil
	}
	if count > len(candidates) {
		count = len(candidates)
	}

	dims := len(start)
	used := make([]bool, len(candidates))
	target := make([]float32, dims)
	path := make([]SimilarityHit, 0, count)

	for step := 0; step < count; step++ {
		var t float64
		if count == 1 {
			t = 0.5
		} else {
			t = float64(step) / float64(count-1)
		}

		for d := 0; d < dims; d++ {
			target[d] = float32((1.0-t)*float64(start[d]) + t*float64(end[d]))
		}

		bestIdx := -1
		bestScore := math.Inf(-1)
		for i, c := range candidates {
			if used[i] || len(c.Embedding) != dims {
				continue
			}
			score := CosineSimilarity(target, c.Embedding)
			if score > bestScore || (score == bestScore && bestIdx >= 0 && c.MediaFileID < candidates[bestIdx].MediaFileID) {
				bestScore = score
				bestIdx = i
			}
		}

		if bestIdx < 0 {
			break
		}
		used[bestIdx] = true
		chosen := candidates[bestIdx]
		path = append(path, SimilarityHit{
			MediaFileID: chosen.MediaFileID,
			Score:       bestScore,
			Mood:        chosen.Mood,
			Energy:      chosen.Energy,
			Brightness:  chosen.Brightness,
			BPM:         chosen.BPM,
		})
	}

	return path
}
