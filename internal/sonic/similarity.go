package sonic

import (
	"math"
	"sort"

	"github.com/pulsar-dt/onzoku/internal/db"
)

const (
	// minCorpusForStandardization avoids distorting tiny synthetic test fixtures
	// while activating corpus Z-scoring, block-wise ZCA whitening, and CSLS hubness
	// reduction for real libraries.
	minCorpusForStandardization = 8
	zScoreClip                  = 4.0
	zcaAlpha                    = 0.18
	cslsRefCap                  = 1024
	cslsNeighbors               = 10
	cslsShortlistMin            = 250
	cslsShortlistMultiplier     = 10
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

func dotFloat32(a, b []float32) float64 {
	var dot float64
	for i := range a {
		dot += float64(a[i]) * float64(b[i])
	}
	if math.IsNaN(dot) || math.IsInf(dot, 0) {
		return 0
	}
	return dot
}

type featureBlock struct {
	start  int
	end    int
	weight float64
}

func featureBlocksForDims(dims int) []featureBlock {
	switch dims {
	case 96:
		return []featureBlock{
			{start: 0, end: 40, weight: 0.40},
			{start: 40, end: 58, weight: 0.22},
			{start: 58, end: 74, weight: 0.16},
			{start: 74, end: 88, weight: 0.14},
			{start: 88, end: 96, weight: 0.08},
		}
	case 128:
		return []featureBlock{
			{start: 0, end: 48, weight: 0.38},
			{start: 48, end: 72, weight: 0.22},
			{start: 72, end: 96, weight: 0.16},
			{start: 96, end: 114, weight: 0.15},
			{start: 114, end: 128, weight: 0.09},
		}
	default:
		return []featureBlock{
			{start: 0, end: dims, weight: 1.0},
		}
	}
}

type blockWhitener struct {
	start  int
	end    int
	scale  float64   // sqrt(weight / blockDims)
	meanZ  []float64 // mean of clipped Z-scores in this block (len = m)
	matrix []float64 // m x m row-major scale * Σ_reg^{-1/2}, or nil for diagonal fallback
}

type corpusStats struct {
	mean   []float64
	inv    []float64
	blocks []blockWhitener
}

// jacobiSymEigen computes eigenvalues and eigenvectors of an m x m real symmetric
// matrix a (modified in place). Eigenvector k is stored in column k of evecs
// (evecs[row*m + k]).
func jacobiSymEigen(a []float64, m int) (evals []float64, evecs []float64) {
	evecs = make([]float64, m*m)
	for i := 0; i < m; i++ {
		evecs[i*m+i] = 1.0
	}

	const maxSweeps = 50
	for sweep := 0; sweep < maxSweeps; sweep++ {
		maxOff := 0.0
		for p := 0; p < m-1; p++ {
			for q := p + 1; q < m; q++ {
				apq := a[p*m+q]
				absApq := math.Abs(apq)
				if absApq > maxOff {
					maxOff = absApq
				}
				if absApq <= 1e-12 {
					continue
				}
				app := a[p*m+p]
				aqq := a[q*m+q]
				tau := (aqq - app) / (2.0 * apq)
				var t float64
				if tau >= 0 {
					t = 1.0 / (tau + math.Sqrt(1.0+tau*tau))
				} else {
					t = -1.0 / (-tau + math.Sqrt(1.0+tau*tau))
				}
				c := 1.0 / math.Sqrt(1.0+t*t)
				s := t * c

				a[p*m+p] = app - t*apq
				a[q*m+q] = aqq + t*apq
				a[p*m+q] = 0
				a[q*m+p] = 0

				for r := 0; r < m; r++ {
					if r != p && r != q {
						arp := a[r*m+p]
						arq := a[r*m+q]
						nrp := c*arp - s*arq
						nrq := s*arp + c*arq
						a[r*m+p] = nrp
						a[p*m+r] = nrp
						a[r*m+q] = nrq
						a[q*m+r] = nrq
					}
					vrp := evecs[r*m+p]
					vrq := evecs[r*m+q]
					evecs[r*m+p] = c*vrp - s*vrq
					evecs[r*m+q] = s*vrp + c*vrq
				}
			}
		}
		if maxOff <= 1e-10 {
			break
		}
	}

	evals = make([]float64, m)
	for i := 0; i < m; i++ {
		evals[i] = a[i*m+i]
	}
	return evals, evecs
}

func clippedZBlock(v []float32, mean, inv []float64, start, end int, dst []float64) {
	for i := 0; i < end-start; i++ {
		d := start + i
		if inv[d] == 0 {
			dst[i] = 0
			continue
		}
		x := float64(v[d])
		if math.IsNaN(x) || math.IsInf(x, 0) {
			x = 0
		}
		z := (x - mean[d]) * inv[d]
		if z > zScoreClip {
			z = zScoreClip
		} else if z < -zScoreClip {
			z = -zScoreClip
		}
		dst[i] = z
	}
}

func computeCorpusStats(extra [][]float32, candidates []db.SonicEmbedding, dims int) corpusStats {
	mean := make([]float64, dims)
	m2 := make([]float64, dims)
	var n int

	accumulate := func(v []float32) {
		if len(v) != dims {
			return
		}
		n++
		nf := float64(n)
		for d := 0; d < dims; d++ {
			x := float64(v[d])
			if math.IsNaN(x) || math.IsInf(x, 0) {
				x = 0
			}
			delta := x - mean[d]
			mean[d] += delta / nf
			m2[d] += delta * (x - mean[d])
		}
	}

	for _, v := range extra {
		accumulate(v)
	}
	for i := range candidates {
		accumulate(candidates[i].Embedding)
	}

	inv := make([]float64, dims)
	if n > 1 {
		nf := float64(n)
		for d := 0; d < dims; d++ {
			sd := math.Sqrt(m2[d] / nf)
			if sd > 1e-6 {
				inv[d] = 1.0 / sd
			}
		}
	}

	blockDefs := featureBlocksForDims(dims)
	blocks := make([]blockWhitener, 0, len(blockDefs))

	forEachVec := func(fn func(v []float32)) {
		for _, v := range extra {
			if len(v) == dims {
				fn(v)
			}
		}
		for i := range candidates {
			if len(candidates[i].Embedding) == dims {
				fn(candidates[i].Embedding)
			}
		}
	}

	for _, bd := range blockDefs {
		m := bd.end - bd.start
		if m <= 0 {
			continue
		}
		scale := math.Sqrt(bd.weight / float64(m))
		bw := blockWhitener{
			start: bd.start,
			end:   bd.end,
			scale: scale,
		}

		// Compute regularized ZCA whitening matrix when corpus has enough samples
		// relative to block dimensionality; otherwise fall back to diagonal Z-score
		// with re-applied perceptual block weights.
		if n >= m+4 {
			meanZ := make([]float64, m)
			zBuf := make([]float64, m)
			forEachVec(func(v []float32) {
				clippedZBlock(v, mean, inv, bd.start, bd.end, zBuf)
				for i := 0; i < m; i++ {
					meanZ[i] += zBuf[i]
				}
			})
			invN := 1.0 / float64(n)
			for i := 0; i < m; i++ {
				meanZ[i] *= invN
			}

			cov := make([]float64, m*m)
			forEachVec(func(v []float32) {
				clippedZBlock(v, mean, inv, bd.start, bd.end, zBuf)
				for i := 0; i < m; i++ {
					zBuf[i] -= meanZ[i]
				}
				for i := 0; i < m; i++ {
					zi := zBuf[i]
					row := i * m
					for j := i; j < m; j++ {
						cov[row+j] += zi * zBuf[j]
					}
				}
			})

			for i := 0; i < m; i++ {
				for j := i; j < m; j++ {
					val := (1.0 - zcaAlpha) * (cov[i*m+j] * invN)
					if i == j {
						val += zcaAlpha
					}
					cov[i*m+j] = val
					cov[j*m+i] = val
				}
			}

			evals, evecs := jacobiSymEigen(cov, m)
			invSqrt := make([]float64, m)
			for k := 0; k < m; k++ {
				ev := evals[k]
				if ev < 1e-6 {
					ev = 1e-6
				}
				invSqrt[k] = scale / math.Sqrt(ev)
			}

			wMat := make([]float64, m*m)
			for i := 0; i < m; i++ {
				for j := i; j < m; j++ {
					var sum float64
					rowI := i * m
					rowJ := j * m
					for k := 0; k < m; k++ {
						sum += evecs[rowI+k] * evecs[rowJ+k] * invSqrt[k]
					}
					wMat[rowI+j] = sum
					wMat[rowJ+i] = sum
				}
			}
			bw.meanZ = meanZ
			bw.matrix = wMat
		}

		blocks = append(blocks, bw)
	}

	return corpusStats{mean: mean, inv: inv, blocks: blocks}
}

func standardizeUnit(v []float32, stats corpusStats) []float32 {
	dims := len(v)
	out := make([]float32, dims)
	zFull := make([]float64, dims)
	for d := 0; d < dims; d++ {
		if stats.inv[d] == 0 {
			continue
		}
		x := float64(v[d])
		if math.IsNaN(x) || math.IsInf(x, 0) {
			x = 0
		}
		z := (x - stats.mean[d]) * stats.inv[d]
		if z > zScoreClip {
			z = zScoreClip
		} else if z < -zScoreClip {
			z = -zScoreClip
		}
		zFull[d] = z
	}

	var normSq float64
	if len(stats.blocks) == 0 {
		for d := 0; d < dims; d++ {
			out[d] = float32(zFull[d])
			normSq += zFull[d] * zFull[d]
		}
	} else {
		for _, bw := range stats.blocks {
			m := bw.end - bw.start
			if len(bw.matrix) == m*m {
				for i := 0; i < m; i++ {
					var sum float64
					row := i * m
					for j := 0; j < m; j++ {
						sum += bw.matrix[row+j] * (zFull[bw.start+j] - bw.meanZ[j])
					}
					out[bw.start+i] = float32(sum)
					normSq += sum * sum
				}
			} else {
				for i := 0; i < m; i++ {
					val := zFull[bw.start+i] * bw.scale
					out[bw.start+i] = float32(val)
					normSq += val * val
				}
			}
		}
	}

	if normSq <= 1e-12 {
		// Degenerate zero-variance fallback: L2-normalize raw vector.
		var rawSq float64
		for d := 0; d < dims; d++ {
			x := float64(v[d])
			rawSq += x * x
		}
		if rawSq > 1e-12 {
			invN := float32(1.0 / math.Sqrt(rawSq))
			for d := 0; d < dims; d++ {
				out[d] = v[d] * invN
			}
		}
		return out
	}
	invNorm := float32(1.0 / math.Sqrt(normSq))
	for d := 0; d < dims; d++ {
		out[d] *= invNorm
	}
	return out
}

// meanTopKSimilarityExcluding computes the mean of the top-k dot products
// between target and refVectors (excluding skipA/skipB if >= 0). Used for CSLS hubness reduction.
func meanTopKSimilarityExcluding(target []float32, refVectors [][]float32, skipA, skipB, k int) float64 {
	if k <= 0 || len(refVectors) == 0 {
		return 0
	}
	top := make([]float64, 0, k)
	minIdx := 0
	minVal := math.Inf(1)

	for i, rv := range refVectors {
		if i == skipA || i == skipB {
			continue
		}
		sim := dotFloat32(target, rv)
		if len(top) < k {
			top = append(top, sim)
			if sim < minVal {
				minVal = sim
				minIdx = len(top) - 1
			}
			continue
		}
		if sim > minVal {
			top[minIdx] = sim
			minVal = top[0]
			minIdx = 0
			for j := 1; j < len(top); j++ {
				if top[j] < minVal {
					minVal = top[j]
					minIdx = j
				}
			}
		}
	}
	if len(top) == 0 {
		return 0
	}
	var sum float64
	for _, s := range top {
		sum += s
	}
	return sum / float64(len(top))
}

// bpmCompatibility returns a [0, 1] tempo compatibility score that accounts for
// half-time and double-time equivalence (e.g., 70 BPM <-> 140 BPM).
func bpmCompatibility(bpmA, bpmB float64) (float64, bool) {
	if bpmA <= 0 || bpmB <= 0 {
		return 0, false
	}
	r0 := math.Abs(math.Log2(bpmA / bpmB))
	rHalf := math.Abs(math.Log2(bpmA / (2.0 * bpmB)))
	rDouble := math.Abs(math.Log2((2.0 * bpmA) / bpmB))
	ratio := math.Min(r0, math.Min(rHalf, rDouble))
	scaled := ratio / 0.22
	return math.Exp(-(scaled * scaled)), true
}

func descriptorBlend(embSim float64, anchor, cand db.SonicEmbedding, useDescriptors bool) float64 {
	if !useDescriptors {
		return embSim
	}
	wEmb := 1.0
	score := 0.0

	if bpmSim, ok := bpmCompatibility(anchor.BPM, cand.BPM); ok {
		score += 0.08 * bpmSim
		wEmb -= 0.08
	}
	if anchor.Energy > 0 || cand.Energy > 0 {
		eSim := 1.0 - math.Abs(anchor.Energy-cand.Energy)
		if eSim < 0 {
			eSim = 0
		}
		score += 0.06 * eSim
		wEmb -= 0.06
	}
	if anchor.Brightness > 0 || cand.Brightness > 0 {
		bSim := 1.0 - math.Abs(anchor.Brightness-cand.Brightness)
		if bSim < 0 {
			bSim = 0
		}
		score += 0.04 * bSim
		wEmb -= 0.04
	}
	score += wEmb * embSim
	if score < 0 {
		return 0
	}
	if score > 1 {
		return 1
	}
	return score
}

// FindSimilar returns up to count candidates ordered by descending sonic similarity to anchor.
// For libraries with at least 8 matching-dimension candidates, it applies corpus-level Z-score
// standardization and CSLS (Cross-Domain Similarity Local Scaling) hubness reduction.
func FindSimilar(anchor []float32, candidates []db.SonicEmbedding, count int) []SimilarityHit {
	return findSimilarInternal(db.SonicEmbedding{Embedding: anchor}, candidates, count, false)
}

// FindSimilarForTrack returns up to count candidates ordered by descending sonic similarity to
// anchor, combining corpus-standardized CSLS embedding similarity with tempo (half/double-time
// aware), energy, and brightness compatibility.
func FindSimilarForTrack(anchor db.SonicEmbedding, candidates []db.SonicEmbedding, count int) []SimilarityHit {
	return findSimilarInternal(anchor, candidates, count, true)
}

func findSimilarSmallCorpus(anchor db.SonicEmbedding, valid []db.SonicEmbedding, skipIdx int, count int, useDescriptors bool) []SimilarityHit {
	hits := make([]SimilarityHit, 0, len(valid))
	for i, c := range valid {
		if i == skipIdx {
			continue
		}
		sim := CosineSimilarity(anchor.Embedding, c.Embedding)
		if useDescriptors {
			sim = descriptorBlend(sim, anchor, c, true)
		}
		hits = append(hits, SimilarityHit{
			MediaFileID:  c.MediaFileID,
			Score:        sim,
			Mood:         c.Mood,
			Energy:       c.Energy,
			Brightness:   c.Brightness,
			BPM:          c.BPM,
			StdEmbedding: c.Embedding,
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

func buildCSLSRefSet(n int, zRow func(i int) []float32) ([][]float32, map[int]int) {
	refCount := n
	if refCount > cslsRefCap {
		refCount = cslsRefCap
	}
	refVecs := make([][]float32, 0, refCount)
	refIdxByValid := make(map[int]int, refCount)
	if n <= cslsRefCap {
		for i := 0; i < n; i++ {
			refIdxByValid[i] = len(refVecs)
			refVecs = append(refVecs, zRow(i))
		}
		return refVecs, refIdxByValid
	}
	step := float64(n) / float64(cslsRefCap)
	for s := 0; s < cslsRefCap; s++ {
		vi := int(float64(s) * step)
		if vi >= n {
			vi = n - 1
		}
		refIdxByValid[vi] = len(refVecs)
		refVecs = append(refVecs, zRow(vi))
	}
	return refVecs, refIdxByValid
}

func cslsShortlistAndRank(
	anchor db.SonicEmbedding,
	zAnchor []float32,
	items []db.SonicEmbedding,
	skipIdx int,
	zRow func(i int) []float32,
	refVecs [][]float32,
	refIdxByItem map[int]int,
	count int,
	useDescriptors bool,
) []SimilarityHit {
	type scoredCand struct {
		idx  int
		cosZ float64
	}
	scored := make([]scoredCand, 0, len(items))
	for i := range items {
		if i == skipIdx {
			continue
		}
		scored = append(scored, scoredCand{idx: i, cosZ: dotFloat32(zAnchor, zRow(i))})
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

	shortlist := count * cslsShortlistMultiplier
	if shortlist < cslsShortlistMin {
		shortlist = cslsShortlistMin
	}
	if shortlist > len(scored) {
		shortlist = len(scored)
	}
	short := scored[:shortlist]

	anchorRef := -1
	if skipIdx >= 0 {
		if ri, ok := refIdxByItem[skipIdx]; ok {
			anchorRef = ri
		}
	}
	effRefCount := len(refVecs)
	if anchorRef >= 0 {
		effRefCount--
	}
	k := cslsNeighbors
	if k >= effRefCount {
		k = effRefCount - 1
	}
	rAnchor := meanTopKSimilarityExcluding(zAnchor, refVecs, anchorRef, -1, k)

	hits := make([]SimilarityHit, 0, len(short))
	for _, sc := range short {
		c := items[sc.idx]
		zv := zRow(sc.idx)
		selfRef := -1
		if ri, ok := refIdxByItem[sc.idx]; ok {
			selfRef = ri
		}
		rCand := meanTopKSimilarityExcluding(zv, refVecs, selfRef, anchorRef, k)

		effCos := sc.cosZ + 0.5*(rAnchor-rCand)
		if effCos < 0 {
			effCos = 0
		} else if effCos > 1 {
			effCos = 1
		}
		finalScore := descriptorBlend(effCos, anchor, c, useDescriptors)

		hits = append(hits, SimilarityHit{
			MediaFileID:  c.MediaFileID,
			Score:        finalScore,
			Mood:         c.Mood,
			Energy:       c.Energy,
			Brightness:   c.Brightness,
			BPM:          c.BPM,
			StdEmbedding: zv,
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

func findSimilarInternal(anchor db.SonicEmbedding, candidates []db.SonicEmbedding, count int, useDescriptors bool) []SimilarityHit {
	if count <= 0 || len(anchor.Embedding) == 0 || len(candidates) == 0 {
		return nil
	}

	dims := len(anchor.Embedding)
	valid := make([]db.SonicEmbedding, 0, len(candidates))
	for _, c := range candidates {
		if len(c.Embedding) == dims {
			valid = append(valid, c)
		}
	}
	if len(valid) == 0 {
		return nil
	}

	// Small corpus fast-path (preserves exact raw cosine similarity for tiny libraries & unit tests).
	if len(valid) < minCorpusForStandardization {
		return findSimilarSmallCorpus(anchor, valid, -1, count, useDescriptors)
	}

	// 1) Corpus Z-score standardization + outlier clipping + L2 normalization.
	stats := computeCorpusStats([][]float32{anchor.Embedding}, valid, dims)
	zAnchor := standardizeUnit(anchor.Embedding, stats)
	zValid := make([][]float32, len(valid))
	for i := range valid {
		zValid[i] = standardizeUnit(valid[i].Embedding, stats)
	}
	zRow := func(i int) []float32 { return zValid[i] }

	// 2-4) Deterministic CSLS reference set + shortlist + re-ranking.
	refVecs, refIdxByValid := buildCSLSRefSet(len(zValid), zRow)
	return cslsShortlistAndRank(anchor, zAnchor, valid, -1, zRow, refVecs, refIdxByValid, count, useDescriptors)
}

// slerpUnit performs spherical linear interpolation between two unit vectors a and b at t in [0, 1].
func slerpUnit(a, b []float32, t float64, out []float32) {
	dot := dotFloat32(a, b)
	if dot > 1.0 {
		dot = 1.0
	} else if dot < -1.0 {
		dot = -1.0
	}
	omega := math.Acos(dot)
	sinOmega := math.Sin(omega)
	var normSq float64
	if sinOmega < 1e-4 {
		for d := range out {
			v := (1.0-t)*float64(a[d]) + t*float64(b[d])
			out[d] = float32(v)
			normSq += v * v
		}
	} else {
		wa := math.Sin((1.0-t)*omega) / sinOmega
		wb := math.Sin(t*omega) / sinOmega
		for d := range out {
			v := wa*float64(a[d]) + wb*float64(b[d])
			out[d] = float32(v)
			normSq += v * v
		}
	}
	if normSq > 1e-12 {
		inv := float32(1.0 / math.Sqrt(normSq))
		for d := range out {
			out[d] *= inv
		}
	}
}

func buildPathGreedy(
	dims int,
	useStd bool,
	zStart, zEnd []float32,
	valid []db.SonicEmbedding,
	vecAt func(i int) []float32,
	count int,
) []SimilarityHit {
	if count > len(valid) {
		count = len(valid)
	}
	used := make([]bool, len(valid))
	target := make([]float32, dims)
	path := make([]SimilarityHit, 0, count)

	for step := 0; step < count; step++ {
		var t float64
		if count == 1 {
			t = 0.5
		} else {
			t = float64(step) / float64(count-1)
		}

		if useStd {
			slerpUnit(zStart, zEnd, t, target)
		} else {
			for d := 0; d < dims; d++ {
				target[d] = float32((1.0-t)*float64(zStart[d]) + t*float64(zEnd[d]))
			}
		}

		bestIdx := -1
		bestScore := math.Inf(-1)
		for i := range valid {
			if used[i] {
				continue
			}
			var score float64
			v := vecAt(i)
			if useStd {
				score = dotFloat32(target, v)
			} else {
				score = CosineSimilarity(target, v)
			}
			if score > bestScore || (score == bestScore && bestIdx >= 0 && valid[i].MediaFileID < valid[bestIdx].MediaFileID) {
				bestScore = score
				bestIdx = i
			}
		}

		if bestIdx < 0 {
			break
		}
		used[bestIdx] = true
		chosen := valid[bestIdx]
		if bestScore < 0 {
			bestScore = 0
		} else if bestScore > 1 {
			bestScore = 1
		}
		path = append(path, SimilarityHit{
			MediaFileID:  chosen.MediaFileID,
			Score:        bestScore,
			Mood:         chosen.Mood,
			Energy:       chosen.Energy,
			Brightness:   chosen.Brightness,
			BPM:          chosen.BPM,
			StdEmbedding: vecAt(bestIdx),
		})
	}

	return path
}

// FindPath builds a smooth sonic transition of up to count unique tracks by
// interpolating between start and end in (standardized, when corpus >= 8) embedding
// space using spherical linear interpolation and selecting the closest unused candidate
// at each step.
func FindPath(start, end []float32, candidates []db.SonicEmbedding, count int) []SimilarityHit {
	if count <= 0 || len(start) == 0 || len(start) != len(end) || len(candidates) == 0 {
		return nil
	}

	dims := len(start)
	valid := make([]db.SonicEmbedding, 0, len(candidates))
	for _, c := range candidates {
		if len(c.Embedding) == dims {
			valid = append(valid, c)
		}
	}
	if len(valid) == 0 {
		return nil
	}

	useStd := len(valid) >= minCorpusForStandardization
	var zStart, zEnd []float32
	var vecAt func(int) []float32
	if useStd {
		stats := computeCorpusStats([][]float32{start, end}, valid, dims)
		zStart = standardizeUnit(start, stats)
		zEnd = standardizeUnit(end, stats)
		zCands := make([][]float32, len(valid))
		for i := range valid {
			zCands[i] = standardizeUnit(valid[i].Embedding, stats)
		}
		vecAt = func(i int) []float32 { return zCands[i] }
	} else {
		zStart = start
		zEnd = end
		vecAt = func(i int) []float32 { return valid[i].Embedding }
	}

	return buildPathGreedy(dims, useStd, zStart, zEnd, valid, vecAt, count)
}
