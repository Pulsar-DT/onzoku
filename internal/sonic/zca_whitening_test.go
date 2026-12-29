package sonic

import (
	"fmt"
	"math"
	"math/rand/v2"
	"testing"

	"github.com/pulsar-dt/onzoku/internal/db"
)

func TestJacobiSymEigenAccuracy(t *testing.T) {
	const m = 12
	rng := rand.New(rand.NewPCG(42, 99))

	// Build a random symmetric positive-definite matrix A = B^T * B + 0.2*I.
	b := make([]float64, m*m)
	for i := range b {
		b[i] = rng.NormFloat64()
	}
	orig := make([]float64, m*m)
	for i := 0; i < m; i++ {
		for j := 0; j < m; j++ {
			var sum float64
			for k := 0; k < m; k++ {
				sum += b[k*m+i] * b[k*m+j]
			}
			if i == j {
				sum += 0.2
			}
			orig[i*m+j] = sum
		}
	}

	work := make([]float64, len(orig))
	copy(work, orig)
	evals, evecs := jacobiSymEigen(work, m)

	// Verify V^T * V == I and V * diag(evals) * V^T == orig.
	for i := 0; i < m; i++ {
		if evals[i] <= 0 {
			t.Fatalf("expected positive eigenvalue at %d, got %v", i, evals[i])
		}
		for j := 0; j < m; j++ {
			var ortho, recon float64
			for k := 0; k < m; k++ {
				ortho += evecs[k*m+i] * evecs[k*m+j]
				recon += evecs[i*m+k] * evals[k] * evecs[j*m+k]
			}
			wantOrtho := 0.0
			if i == j {
				wantOrtho = 1.0
			}
			if math.Abs(ortho-wantOrtho) > 1e-8 {
				t.Fatalf("eigenvectors not orthonormal at (%d,%d): got %v want %v", i, j, ortho, wantOrtho)
			}
			if math.Abs(recon-orig[i*m+j]) > 1e-7 {
				t.Fatalf("reconstruction error at (%d,%d): got %v want %v", i, j, recon, orig[i*m+j])
			}
		}
	}
}

func TestBlockWiseZCAWhiteningPreservesPerceptualBlockWeights(t *testing.T) {
	cases := []struct {
		name    string
		dims    int
		weights []float64
	}{
		{name: "v2_96dim", dims: 96, weights: []float64{0.40, 0.22, 0.16, 0.14, 0.08}},
		{name: "v3_128dim", dims: 128, weights: []float64{0.38, 0.22, 0.16, 0.15, 0.09}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rng := rand.New(rand.NewPCG(12345, 67890))
			const corpusN = 80
			blocks := featureBlocksForDims(tc.dims)
			if len(blocks) != len(tc.weights) {
				t.Fatalf("block count = %d, want %d", len(blocks), len(tc.weights))
			}

			cands := make([]db.SonicEmbedding, corpusN)
			for i := 0; i < corpusN; i++ {
				vec := make([]float32, tc.dims)
				// Inject strong intra-block correlation and varying block scales
				// to verify ZCA whitening decorrelates AND restores perceptual weights.
				for bi, bd := range blocks {
					shared := rng.NormFloat64()
					scale := 0.1 + float64(bi)*0.5
					for d := bd.start; d < bd.end; d++ {
						vec[d] = float32((0.7*shared + 0.3*rng.NormFloat64()) * scale)
					}
				}
				cands[i] = db.SonicEmbedding{
					MediaFileID: fmt.Sprintf("tr-%03d", i),
					Embedding:   vec,
				}
			}

			stats := computeCorpusStats(nil, cands, tc.dims)
			for bi, bw := range stats.blocks {
				m := bw.end - bw.start
				if len(bw.matrix) != m*m {
					t.Fatalf("block %d expected full ZCA matrix of size %d, got %d", bi, m*m, len(bw.matrix))
				}
			}

			// Measure average squared L2 energy per block across standardized vectors.
			blockEnergy := make([]float64, len(blocks))
			for i := range cands {
				zv := standardizeUnit(cands[i].Embedding, stats)
				var totalSq float64
				for bi, bd := range blocks {
					var bSq float64
					for d := bd.start; d < bd.end; d++ {
						v := float64(zv[d])
						if math.IsNaN(v) || math.IsInf(v, 0) {
							t.Fatalf("non-finite standardized value at track %d dim %d", i, d)
						}
						bSq += v * v
					}
					blockEnergy[bi] += bSq
					totalSq += bSq
				}
				if math.Abs(totalSq-1.0) > 1e-4 {
					t.Fatalf("standardized vector %d not unit norm: normSq=%v", i, totalSq)
				}
			}

			for bi, wantW := range tc.weights {
				avgShare := blockEnergy[bi] / float64(corpusN)
				// Regularized ZCA (alpha=0.18) + per-vector unit normalization keeps
				// average block energy tightly aligned with the target perceptual weight.
				if math.Abs(avgShare-wantW) > 0.05 {
					t.Errorf("block %d energy share = %.4f, want ~%.4f (tol 0.05)", bi, avgShare, wantW)
				}
			}
		})
	}
}

func TestBlockWiseZCAWhiteningSmallCorpusFallback(t *testing.T) {
	rng := rand.New(rand.NewPCG(7, 11))
	const dims = 96
	const corpusN = 14 // >= 8+4 (Dynamics block uses ZCA) but < 40+4 (Timbre uses diagonal fallback)

	cands := make([]db.SonicEmbedding, corpusN)
	for i := 0; i < corpusN; i++ {
		vec := make([]float32, dims)
		for d := 0; d < dims; d++ {
			vec[d] = float32(rng.NormFloat64())
		}
		cands[i] = db.SonicEmbedding{
			MediaFileID: fmt.Sprintf("small-%02d", i),
			Embedding:   vec,
		}
	}

	stats := computeCorpusStats(nil, cands, dims)
	if stats.blocks[0].matrix != nil {
		t.Fatalf("expected diagonal fallback (nil matrix) for 40-dim block with n=%d", corpusN)
	}
	if stats.blocks[4].matrix == nil {
		t.Fatalf("expected ZCA matrix for 8-dim block with n=%d", corpusN)
	}

	hits := FindSimilar(cands[0].Embedding, cands[1:], 5)
	if len(hits) != 5 {
		t.Fatalf("FindSimilar returned %d hits, want 5", len(hits))
	}
	for _, h := range hits {
		if math.IsNaN(h.Score) || math.IsInf(h.Score, 0) {
			t.Fatalf("non-finite hit score: %+v", h)
		}
	}
}

func TestRadioAndMixTemperatureSamplingFreshness(t *testing.T) {
	radioHits := make([]RadioHit, 0, 12)
	mixHits := make([]MixHit, 0, 12)
	artists := make(map[string]string, 12)
	for i := 0; i < 10; i++ {
		id := fmt.Sprintf("close-%02d", i)
		sc := 0.90 - float64(i)*0.005 // all within 0.045 of bestScore
		radioHits = append(radioHits, RadioHit{MediaFileID: id, Score: sc})
		mixHits = append(mixHits, MixHit{MediaFileID: id, Score: sc, BaseScore: sc, rankScore: sc})
		artists[id] = fmt.Sprintf("ar-%d", i)
	}
	// Add low-quality outliers well below quality floor (0.90 - 0.14 = 0.76).
	for i := 0; i < 2; i++ {
		id := fmt.Sprintf("outlier-%d", i)
		radioHits = append(radioHits, RadioHit{MediaFileID: id, Score: 0.30})
		mixHits = append(mixHits, MixHit{MediaFileID: id, Score: 0.30, BaseScore: 0.30, rankScore: 0.30})
		artists[id] = fmt.Sprintf("ar-out-%d", i)
	}

	seenRadioOrders := make(map[string]struct{})
	seenMixOrders := make(map[string]struct{})
	for seed := uint64(1); seed <= 20; seed++ {
		r1 := SpaceRadioHitsWithRNG(radioHits, artists, 2, 0, 5, rand.New(rand.NewPCG(seed, seed^0x5555)))
		if len(r1) != 5 {
			t.Fatalf("radio len = %d, want 5", len(r1))
		}
		keyR := ""
		for _, h := range r1 {
			if h.Score < 0.70 {
				t.Fatalf("radio quality floor violated: picked outlier %s (score=%.2f)", h.MediaFileID, h.Score)
			}
			keyR += h.MediaFileID + ","
		}
		seenRadioOrders[keyR] = struct{}{}

		m1 := SpaceMixHitsWithRNG(mixHits, artists, 2, 0, 5, rand.New(rand.NewPCG(seed, seed^0x7777)))
		if len(m1) != 5 {
			t.Fatalf("mix len = %d, want 5", len(m1))
		}
		keyM := ""
		for _, h := range m1 {
			if h.Score < 0.70 {
				t.Fatalf("mix quality floor violated: picked outlier %s (score=%.2f)", h.MediaFileID, h.Score)
			}
			keyM += h.MediaFileID + ","
		}
		seenMixOrders[keyM] = struct{}{}
	}

	if len(seenRadioOrders) < 4 {
		t.Fatalf("expected varied radio orderings across 20 seeds, got only %d distinct", len(seenRadioOrders))
	}
	if len(seenMixOrders) < 4 {
		t.Fatalf("expected varied mix orderings across 20 seeds, got only %d distinct", len(seenMixOrders))
	}
}
