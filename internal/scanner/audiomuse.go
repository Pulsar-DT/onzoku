package scanner

import (
	"context"
	"strings"
	"time"

	"github.com/rapidfuge/onzoku/internal/db"
)

const audioMuseMoodsTimeout = 10 * time.Minute

// StartAudioMuseMoods launches the background mood pass (idempotent: only when not already running).
func (e *Engine) StartAudioMuseMoods() {
	baseCtx := e.baseCtx()
	if baseCtx.Err() != nil {
		return
	}
	e.moodsMu.Lock()
	if e.moodsRunning {
		e.moodsMu.Unlock()
		return
	}
	e.moodsRunning = true
	e.bgWG.Add(1)
	e.moodsMu.Unlock()
	go e.audioMuseMoods(baseCtx)
}

func (e *Engine) audioMuseMoods(parent context.Context) {
	defer e.bgWG.Done()
	ctx, cancel := context.WithTimeout(parent, audioMuseMoodsTimeout)
	defer cancel()
	defer func() {
		e.moodsMu.Lock()
		e.moodsRunning = false
		e.moodsMu.Unlock()
	}()

	client := e.audioMuseClient(ctx)
	if !client.Enabled() {
		return
	}
	items, err := client.Map(ctx)
	if err != nil {
		e.log.Warn("audiomuse mood enrichment: map", "err", err)
		return
	}
	if len(items) == 0 {
		return
	}

	index := make(map[string]string, len(items))
	for _, it := range items {
		key := normTag(it.Artist) + "|" + normTag(it.Title)
		if _, ok := index[key]; !ok {
			index[key] = it.MoodVector
		}
	}

	rows, err := e.store.Scanner.MoodEnrichRows(ctx)
	if err != nil {
		e.log.Warn("audiomuse mood enrichment: rows", "err", err)
		return
	}

	affected := map[string]bool{}
	var updated, matched int
	for _, row := range rows {
		if ctx.Err() != nil {
			return
		}
		label, ok := index[normTag(row.Artist)+"|"+normTag(row.Title)]
		if !ok {
			continue
		}
		matched++
		mood := AudioMuseMood(label)
		if mood == "" {
			continue
		}
		if len(row.Moods) == 1 && row.Moods[0] == mood {
			continue
		}
		if err := e.store.Scanner.SetTrackMoods(ctx, row.ID, db.JSONSlice[string]{mood}); err != nil {
			e.log.Warn("audiomuse mood enrichment: track", "id", row.ID, "err", err)
			continue
		}
		updated++
		if row.AlbumID != "" {
			affected[row.AlbumID] = true
		}
	}

	for albumID := range affected {
		if ctx.Err() != nil {
			return
		}
		moods, err := e.store.Scanner.AlbumMoodsForAlbum(ctx, albumID)
		if err != nil {
			e.log.Warn("audiomuse mood enrichment: album", "album", albumID, "err", err)
			continue
		}
		if err := e.store.Scanner.SetAlbumMoods(ctx, albumID, db.JSONSlice[string](dedupStrings(moods))); err != nil {
			e.log.Warn("audiomuse mood enrichment: album set", "album", albumID, "err", err)
		}
	}
	e.log.Info("audiomuse mood enrichment complete",
		"map", len(items), "matched", matched, "updated", updated, "albums", len(affected))
}

func normTag(s string) string {
	return strings.ToLower(strings.TrimSpace(s))
}
