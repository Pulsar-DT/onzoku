package sonic

import (
	"context"
	"sync"
	"sync/atomic"

	"github.com/pulsar-dt/onzoku/internal/db"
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
	raw    []db.SonicEmbedding
	byID   map[string]int
	byDims map[int]*dimCorpus
}

func buildCachedScope(gen uint64, all []db.SonicEmbedding) *cachedScope {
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
		raw:    all,
		byID:   byID,
		byDims: byDims,
	}
}

// CorpusCache caches standardized sonic embedding matrices and Welford corpus
// statistics in memory per user/global scope to avoid SQLite rescans and
// repeated Z-score recomputation across similarity and path requests.
type CorpusCache struct {
	mu     sync.RWMutex
	scopes map[string]*cachedScope

	hits   atomic.Int64
	misses atomic.Int64
}

// NewCorpusCache creates an empty in-memory CorpusCache.
func NewCorpusCache() *CorpusCache {
	return &CorpusCache{
		scopes: make(map[string]*cachedScope),
	}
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

	c.mu.RLock()
	entry := c.scopes[userID]
	c.mu.RUnlock()
	if entry != nil && entry.gen == gen {
		c.hits.Add(1)
		return entry, nil
	}

	c.misses.Add(1)
	genBefore := repo.EmbGen()
	all, err := repo.ListForUser(ctx, userID)
	if err != nil {
		return nil, err
	}
	built := buildCachedScope(genBefore, all)

	// Only persist if no concurrent mutation invalidated embeddings while scanning.
	if repo.EmbGen() == genBefore {
		c.mu.Lock()
		if c.scopes == nil {
			c.scopes = make(map[string]*cachedScope)
		}
		if cur := c.scopes[userID]; cur == nil || cur.gen != genBefore {
			c.scopes[userID] = built
		} else {
			built = cur
		}
		c.mu.Unlock()
	}
	return built, nil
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
