package scanner

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/rapidfuge/onzoku/internal/db"
)

const (
	rtPassMax = 10 * time.Minute
)

const (
	rtSourceTag       = "tag"
	rtSourceHeuristic = "heuristic"
)

func heuristicReleaseType(songCount int) string {
	switch {
	case songCount >= 7:
		return "album"
	case songCount <= 3:
		return "single"
	default:
		return "ep"
	}
}

func rtResolveAlbum(ctx context.Context, c db.ReleaseTypeCandidate) (string, string, error) {
	if ctx.Err() != nil {
		return "", "", ctx.Err()
	}
	if c.ReleaseTypesJSON != "[]" && c.ReleaseTypesJSON != "" {
		var tags []string
		if err := json.Unmarshal([]byte(c.ReleaseTypesJSON), &tags); err == nil {
			for _, v := range tags {
				if v = strings.TrimSpace(v); v != "" {
					return v, rtSourceTag, nil
				}
			}
		}
	}
	return heuristicReleaseType(c.SongCount), rtSourceHeuristic, nil
}

// StartReleaseTypeEnrich launches the background pass, at most one at a time (mirror of StartCAAFill).
func (e *Engine) StartReleaseTypeEnrich() {
	baseCtx := e.baseCtx()
	if baseCtx.Err() != nil {
		return
	}
	e.rtMu.Lock()
	if e.rtRunning {
		e.rtMu.Unlock()
		return
	}
	e.rtRunning = true
	e.bgWG.Add(1)
	e.rtMu.Unlock()
	go func() {
		defer e.bgWG.Done()
		defer func() {
			e.rtMu.Lock()
			e.rtRunning = false
			e.rtMu.Unlock()
		}()
		e.releaseTypeFill(baseCtx)
	}()
}

func (e *Engine) releaseTypeFill(parent context.Context) {
	ctx, cancel := context.WithTimeout(parent, rtPassMax)
	defer cancel()
	cands, err := e.store.Scanner.ReleaseTypeCandidates(ctx)
	if err != nil {
		e.log.Warn("release-type: candidates", "err", err)
		return
	}
	written := 0
	bySource := map[string]int{}
	for _, c := range cands {
		if ctx.Err() != nil {
			break
		}
		value, source, err := rtResolveAlbum(ctx, c)
		if err != nil {
			e.log.Warn("release-type: album", "album", c.AlbumID, "err", err)
			continue
		}
		bySource[source]++
		if value == c.EnrichedReleaseType && source == c.EnrichedReleaseTypeSource {
			continue
		}
		e.writeMu.Lock()
		werr := e.store.Scanner.SetAlbumEnrichedReleaseType(ctx, c.AlbumID, value, source)
		e.writeMu.Unlock()
		if werr != nil {
			e.log.Warn("release-type: write", "album", c.AlbumID, "err", werr)
			continue
		}
		written++
	}
	sources := make([]string, 0, len(bySource))
	for s, n := range bySource {
		sources = append(sources, fmt.Sprintf("%s=%d", s, n))
	}
	sort.Strings(sources)
	e.log.Info("release-type enrichment complete", "albums", len(cands), "written", written, "sources", strings.Join(sources, ","))
}
