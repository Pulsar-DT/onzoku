package sonic

import (
	"context"
	"math"
	"sort"
	"sync"
	"sync/atomic"

	"github.com/pulsar-dt/onzoku/internal/db"
	"golang.org/x/sync/singleflight"
)

type dimCorpus struct {
	dims         int
	items        []db.SonicEmbedding
	idxByID      map[string]int
	stats        corpusStats
	zMatrix      []float32
	refVecs      [][]float32
	refIdxByItem map[int]int
}

func (d *dimCorpus) zRow(i int) []float32 {
	off := i * d.dims
	return d.zMatrix[off : off+d.dims]
}

func buildDimCorpus(dims int, items []db.SonicEmbedding) *dimCorpus {
	dc := &dimCorpus{
		dims:    dims,
		items:   items,
		idxByID: make(map[string]int, len(items)),
	}
	for i := range items {
		dc.idxByID[items[i].MediaFileID] = i
	}
	if len(items) < minCorpusForStandardization {
		return dc
	}

	dc.stats = computeCorpusStats(nil, items, dims)
	dc.zMatrix = make([]float32, len(items)*dims)
	for i := range items {
		zv := standardizeUnit(items[i].Embedding, dc.stats)
		copy(dc.zRow(i), zv)
	}
	dc.refVecs, dc.refIdxByItem = buildCSLSRefSet(len(items), dc.zRow)
	return dc
}

type cachedScope struct {
	gen    uint64
	libGen uint64
	raw    []db.SonicEmbedding
	byID   map[string]int
	byDims map[int]*dimCorpus
}

func buildCachedScope(gen, libGen uint64, all []db.SonicEmbedding) *cachedScope {
	byID := make(map[string]int, len(all))
	grouped := make(map[int][]db.SonicEmbedding)
	for i := range all {
		byID[all[i].MediaFileID] = i
		d := len(all[i].Embedding)
		if d > 0 {
			grouped[d] = append(grouped[d], all[i])
		}
	}
	byDims := make(map[int]*dimCorpus, len(grouped))
	for d, items := range grouped {
		byDims[d] = buildDimCorpus(d, items)
	}
	return &cachedScope{
		gen:    gen,
		libGen: libGen,
		raw:    all,
		byID:   byID,
		byDims: byDims,
	}
}

// CorpusCache caches standardized sonic embedding matrices and Welford corpus
// statistics in memory per user/global scope to avoid SQLite rescans and
// repeated Z-score recomputation across similarity and path requests.
type CorpusCache struct {
	mu           sync.RWMutex
	scopes       map[string]*cachedScope
	libAccessGen func() uint64
	sf           singleflight.Group

	hits   atomic.Int64
	misses atomic.Int64
}

// NewCorpusCache creates an empty in-memory CorpusCache.
func NewCorpusCache() *CorpusCache {
	return &CorpusCache{
		scopes: make(map[string]*cachedScope),
	}
}

// SetLibAccessGen configures a generation counter reader used to detect user
// library-access permission changes and invalidate stale cached scopes.
func (c *CorpusCache) SetLibAccessGen(fn func() uint64) {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.libAccessGen = fn
	c.mu.Unlock()
}

func (c *CorpusCache) currentLibAccessGen() uint64 {
	c.mu.RLock()
	fn := c.libAccessGen
	c.mu.RUnlock()
	if fn == nil {
		return 0
	}
	return fn()
}

// InvalidateAll drops all cached scopes.
func (c *CorpusCache) InvalidateAll() {
	if c == nil {
		return
	}
	c.mu.Lock()
	clear(c.scopes)
	c.mu.Unlock()
}

// InvalidateUser drops cached corpus state for one user/global scope.
func (c *CorpusCache) InvalidateUser(userID string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	delete(c.scopes, userID)
	c.mu.Unlock()
}

// Stats returns cache hits, misses, and currently cached scope count.
func (c *CorpusCache) Stats() (hits, misses int64, scopes int) {
	if c == nil {
		return 0, 0, 0
	}
	c.mu.RLock()
	scopes = len(c.scopes)
	c.mu.RUnlock()
	return c.hits.Load(), c.misses.Load(), scopes
}

func (c *CorpusCache) getOrLoad(ctx context.Context, repo *db.SonicRepository, userID string) (*cachedScope, error) {
	gen := repo.EmbGen()
	libGen := c.currentLibAccessGen()

	c.mu.RLock()
	entry := c.scopes[userID]
	c.mu.RUnlock()
	if entry != nil && entry.gen == gen && entry.libGen == libGen {
		c.hits.Add(1)
		return entry, nil
	}

	if err := ctx.Err(); err != nil {
		return nil, err
	}

	// Deduplicate concurrent misses for the same user scope to prevent DB stampedes.
	v, err, _ := c.sf.Do(userID, func() (any, error) {
		genBefore := repo.EmbGen()
		libGenBefore := c.currentLibAccessGen()

		c.mu.RLock()
		cur := c.scopes[userID]
		c.mu.RUnlock()
		if cur != nil && cur.gen == genBefore && cur.libGen == libGenBefore {
			c.hits.Add(1)
			return cur, nil
		}

		c.misses.Add(1)
		loadCtx := context.WithoutCancel(ctx)
		all, err := repo.ListForUser(loadCtx, userID)
		if err != nil {
			return nil, err
		}
		built := buildCachedScope(genBefore, libGenBefore, all)

		// Only persist if no concurrent mutation invalidated embeddings or library access while scanning.
		if repo.EmbGen() == genBefore && c.currentLibAccessGen() == libGenBefore {
			c.mu.Lock()
			if c.scopes == nil {
				c.scopes = make(map[string]*cachedScope)
			}
			if existing := c.scopes[userID]; existing == nil || existing.gen != genBefore || existing.libGen != libGenBefore {
				c.scopes[userID] = built
			} else {
				built = existing
			}
			c.mu.Unlock()
		}
		return built, nil
	})
	if err != nil {
		return nil, err
	}
	return v.(*cachedScope), nil
}

// SimilarForTrack returns up to count similar tracks for anchorID using the cached
// standardized corpus matrix when warm.
func (c *CorpusCache) SimilarForTrack(
	ctx context.Context,
	repo *db.SonicRepository,
	userID, anchorID string,
	count int,
	useDescriptors bool,
) ([]SimilarityHit, bool, error) {
	if c == nil || repo == nil || count <= 0 || anchorID == "" {
		return nil, false, nil
	}
	scope, err := c.getOrLoad(ctx, repo, userID)
	if err != nil {
		return nil, false, err
	}

	var anchor *db.SonicEmbedding
	if idx, ok := scope.byID[anchorID]; ok {
		a := scope.raw[idx]
		anchor = &a
	} else {
		a, err := repo.Get(ctx, anchorID)
		if err != nil || a == nil || len(a.Embedding) == 0 {
			return nil, false, err
		}
		anchor = a
	}

	dims := len(anchor.Embedding)
	dc := scope.byDims[dims]
	if dc == nil {
		return nil, false, nil
	}

	skipIdx := -1
	if idx, ok := dc.idxByID[anchorID]; ok {
		skipIdx = idx
	}
	candCount := len(dc.items)
	if skipIdx >= 0 {
		candCount--
	}
	if candCount <= 0 {
		return nil, false, nil
	}

	if candCount < minCorpusForStandardization || len(dc.zMatrix) == 0 {
		hits := findSimilarSmallCorpus(*anchor, dc.items, skipIdx, count, useDescriptors)
		return hits, len(hits) > 0, nil
	}

	var zAnchor []float32
	if skipIdx >= 0 {
		zAnchor = dc.zRow(skipIdx)
	} else {
		zAnchor = standardizeUnit(anchor.Embedding, dc.stats)
	}

	hits := cslsShortlistAndRank(
		*anchor,
		zAnchor,
		dc.items,
		skipIdx,
		dc.zRow,
		dc.refVecs,
		dc.refIdxByItem,
		count,
		useDescriptors,
	)
	return hits, len(hits) > 0, nil
}

// TrackStdEmbedding returns the cached standardized/whitened embedding vector
// for trackID within userID's library scope (falling back to the raw embedding
// for small corpora), or nil if unavailable.
func (c *CorpusCache) TrackStdEmbedding(
	ctx context.Context,
	repo *db.SonicRepository,
	userID, trackID string,
) []float32 {
	if c == nil || repo == nil || trackID == "" {
		return nil
	}
	scope, err := c.getOrLoad(ctx, repo, userID)
	if err != nil {
		return nil
	}
	var raw []float32
	if idx, ok := scope.byID[trackID]; ok {
		raw = scope.raw[idx].Embedding
	} else {
		a, gErr := repo.Get(ctx, trackID)
		if gErr != nil || a == nil || len(a.Embedding) == 0 {
			return nil
		}
		raw = a.Embedding
	}
	dims := len(raw)
	dc := scope.byDims[dims]
	if dc == nil || len(dc.zMatrix) == 0 {
		return raw
	}
	if idx, ok := dc.idxByID[trackID]; ok {
		return dc.zRow(idx)
	}
	return standardizeUnit(raw, dc.stats)
}

// PathBetweenTracks computes a sonic transition path between startID and endID using
// the cached standardized corpus matrix when warm.
func (c *CorpusCache) PathBetweenTracks(
	ctx context.Context,
	repo *db.SonicRepository,
	userID, startID, endID string,
	count int,
) ([]SimilarityHit, bool, error) {
	if c == nil || repo == nil || count <= 0 || startID == "" || endID == "" {
		return nil, false, nil
	}
	scope, err := c.getOrLoad(ctx, repo, userID)
	if err != nil {
		return nil, false, err
	}

	lookup := func(id string) (*db.SonicEmbedding, error) {
		if idx, ok := scope.byID[id]; ok {
			e := scope.raw[idx]
			return &e, nil
		}
		return repo.Get(ctx, id)
	}

	startEmb, err := lookup(startID)
	if err != nil || startEmb == nil || len(startEmb.Embedding) == 0 {
		return nil, false, err
	}
	endEmb, err := lookup(endID)
	if err != nil || endEmb == nil || len(endEmb.Embedding) != len(startEmb.Embedding) {
		return nil, false, err
	}

	dims := len(startEmb.Embedding)
	dc := scope.byDims[dims]
	if dc == nil || len(dc.items) == 0 {
		return nil, false, nil
	}

	useStd := len(dc.items) >= minCorpusForStandardization && len(dc.zMatrix) > 0
	var zStart, zEnd []float32
	var vecAt func(int) []float32
	if useStd {
		if idx, ok := dc.idxByID[startID]; ok {
			zStart = dc.zRow(idx)
		} else {
			zStart = standardizeUnit(startEmb.Embedding, dc.stats)
		}
		if idx, ok := dc.idxByID[endID]; ok {
			zEnd = dc.zRow(idx)
		} else {
			zEnd = standardizeUnit(endEmb.Embedding, dc.stats)
		}
		vecAt = dc.zRow
	} else {
		zStart = startEmb.Embedding
		zEnd = endEmb.Embedding
		vecAt = func(i int) []float32 { return dc.items[i].Embedding }
	}

	hits := buildPathGreedy(dims, useStd, zStart, zEnd, dc.items, vecAt, count)
	return hits, len(hits) > 0, nil
}

// ArtistSimilarityHit holds an artist ID and its sonic centroid similarity score.
type ArtistSimilarityHit struct {
	ArtistID string
	Score    float64
}

func unitNormalizeFloat32(v []float32) []float32 {
	var sq float64
	for _, x := range v {
		f := float64(x)
		if math.IsNaN(f) || math.IsInf(f, 0) {
			continue
		}
		sq += f * f
	}
	out := make([]float32, len(v))
	if sq <= 1e-12 {
		return out
	}
	inv := float32(1.0 / math.Sqrt(sq))
	for i, x := range v {
		f := float64(x)
		if math.IsNaN(f) || math.IsInf(f, 0) {
			continue
		}
		out[i] = x * inv
	}
	return out
}

func selectArtistDimCorpus(scope *cachedScope, anchorArtistID string, trackArtist map[string]string) (*dimCorpus, func(int) []float32) {
	var bestDC *dimCorpus
	bestCount := 0
	for _, dc := range scope.byDims {
		if dc == nil || len(dc.items) == 0 {
			continue
		}
		n := 0
		for i := range dc.items {
			if trackArtist[dc.items[i].MediaFileID] == anchorArtistID {
				n++
			}
		}
		if n > bestCount || (n == bestCount && n > 0 && (bestDC == nil || dc.dims > bestDC.dims)) {
			bestCount = n
			bestDC = dc
		}
	}
	if bestDC == nil || bestCount == 0 {
		return nil, nil
	}
	if len(bestDC.items) >= minCorpusForStandardization && len(bestDC.zMatrix) > 0 {
		return bestDC, bestDC.zRow
	}
	return bestDC, func(i int) []float32 {
		return unitNormalizeFloat32(bestDC.items[i].Embedding)
	}
}

func computeArtistCentroids(dc *dimCorpus, vecAt func(int) []float32, trackArtist map[string]string) map[string][]float32 {
	sums := make(map[string][]float64)
	counts := make(map[string]int)
	for i := range dc.items {
		aid := trackArtist[dc.items[i].MediaFileID]
		if aid == "" {
			continue
		}
		v := vecAt(i)
		if len(v) != dc.dims {
			continue
		}
		acc := sums[aid]
		if acc == nil {
			acc = make([]float64, dc.dims)
			sums[aid] = acc
		}
		for d := 0; d < dc.dims; d++ {
			acc[d] += float64(v[d])
		}
		counts[aid]++
	}
	centroids := make(map[string][]float32, len(sums))
	for aid, acc := range sums {
		n := float64(counts[aid])
		if n <= 0 {
			continue
		}
		var normSq float64
		for d := 0; d < dc.dims; d++ {
			acc[d] /= n
			normSq += acc[d] * acc[d]
		}
		if normSq <= 1e-12 {
			continue
		}
		inv := 1.0 / math.Sqrt(normSq)
		c := make([]float32, dc.dims)
		for d := 0; d < dc.dims; d++ {
			c[d] = float32(acc[d] * inv)
		}
		centroids[aid] = c
	}
	return centroids
}

// SimilarArtists computes artist-level sonic similarity using the mean (centroid)
// embeddings of each artist's visible tracks within userID's library scope.
func (c *CorpusCache) SimilarArtists(
	ctx context.Context,
	repo *db.SonicRepository,
	userID, anchorArtistID string,
	trackArtist map[string]string,
	count int,
) ([]ArtistSimilarityHit, bool, error) {
	if c == nil || repo == nil || anchorArtistID == "" || len(trackArtist) == 0 {
		return nil, false, nil
	}
	scope, err := c.getOrLoad(ctx, repo, userID)
	if err != nil {
		return nil, false, err
	}
	dc, vecAt := selectArtistDimCorpus(scope, anchorArtistID, trackArtist)
	if dc == nil {
		return nil, false, nil
	}
	centroids := computeArtistCentroids(dc, vecAt, trackArtist)
	anchorVec, ok := centroids[anchorArtistID]
	if !ok || len(anchorVec) == 0 {
		return nil, false, nil
	}

	hits := make([]ArtistSimilarityHit, 0, len(centroids))
	for aid, vec := range centroids {
		if aid == anchorArtistID {
			continue
		}
		sim := CosineSimilarity(anchorVec, vec)
		hits = append(hits, ArtistSimilarityHit{ArtistID: aid, Score: sim})
	}
	if len(hits) == 0 {
		return nil, false, nil
	}
	sort.Slice(hits, func(i, j int) bool {
		if hits[i].Score != hits[j].Score {
			return hits[i].Score > hits[j].Score
		}
		return hits[i].ArtistID < hits[j].ArtistID
	})
	if count > 0 && len(hits) > count {
		hits = hits[:count]
	}
	return hits, true, nil
}

// SimilarTracksForArtist finds visible tracks closest to anchorArtistID's centroid embedding.
// When excludeOwnArtist is true, tracks belonging to anchorArtistID are omitted.
func (c *CorpusCache) SimilarTracksForArtist(
	ctx context.Context,
	repo *db.SonicRepository,
	userID, anchorArtistID string,
	trackArtist map[string]string,
	count int,
	excludeOwnArtist bool,
) ([]SimilarityHit, bool, error) {
	if c == nil || repo == nil || count <= 0 || anchorArtistID == "" || len(trackArtist) == 0 {
		return nil, false, nil
	}
	scope, err := c.getOrLoad(ctx, repo, userID)
	if err != nil {
		return nil, false, err
	}
	dc, vecAt := selectArtistDimCorpus(scope, anchorArtistID, trackArtist)
	if dc == nil {
		return nil, false, nil
	}
	centroids := computeArtistCentroids(dc, vecAt, trackArtist)
	anchorVec, ok := centroids[anchorArtistID]
	if !ok || len(anchorVec) == 0 {
		return nil, false, nil
	}

	hits := make([]SimilarityHit, 0, len(dc.items))
	for i := range dc.items {
		item := dc.items[i]
		if excludeOwnArtist && trackArtist[item.MediaFileID] == anchorArtistID {
			continue
		}
		v := vecAt(i)
		sim := CosineSimilarity(anchorVec, v)
		hits = append(hits, SimilarityHit{
			MediaFileID:  item.MediaFileID,
			Score:        sim,
			StdEmbedding: v,
		})
	}
	if len(hits) == 0 {
		return nil, false, nil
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
	return hits, true, nil
}
