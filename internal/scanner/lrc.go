package scanner

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

type lyricEntry struct {
	Text   string `json:"text"`
	Source string `json:"source"`
}

func lyricSource(lrcPath string) string { return "sidecar:" + lrcPath }

// sidecarLRCPaths returns candidate sidecar .lrc paths for audioPath in preference order:
// standard stem-based (<stem>.lrc) first, then legacy full-path (<audioPath>.lrc).
func sidecarLRCPaths(audioPath string) []string {
	legacy := audioPath + ".lrc"
	ext := filepath.Ext(audioPath)
	if ext == "" {
		return []string{legacy}
	}
	stem := strings.TrimSuffix(audioPath, ext) + ".lrc"
	if stem == legacy {
		return []string{legacy}
	}
	return []string{stem, legacy}
}

// readSidecarLRC returns the first readable sidecar .lrc file for audioPath.
func readSidecarLRC(audioPath string) (lrcPath, text string, ok bool) {
	for _, p := range sidecarLRCPaths(audioPath) {
		if b, err := os.ReadFile(p); err == nil {
			return p, string(b), true
		}
	}
	return "", "", false
}

func (e *Engine) applyLyrics(ctx context.Context, item WorkItem) error {
	if item.TrackID == "" {
		item.TrackID = trackID(item.Track)
	}
	entries, err := e.loadLyrics(ctx, item.TrackID)
	if err != nil {
		return err
	}
	if item.Present {
		text, err := os.ReadFile(item.Lrc)
		if err != nil {
			return fmt.Errorf("read %q: %w", item.Lrc, err)
		}
		src := lyricSource(item.Lrc)
		entries = upsertEntry(entries, src, string(text))
	} else {
		src := lyricSource(item.Lrc)
		entries = dropEntry(entries, src)
	}
	return e.store.Scanner.SetLyrics(ctx, item.TrackID, mustJSON(entries))
}

func (e *Engine) loadLyrics(ctx context.Context, trackID string) ([]lyricEntry, error) {
	b, err := e.store.Scanner.GetLyrics(ctx, trackID)
	if err != nil {
		return nil, fmt.Errorf("load lyrics %q: %w", trackID, err)
	}
	return lyricsOf(b), nil
}

func lyricsOf(b []byte) []lyricEntry {
	var out []lyricEntry
	if len(b) == 0 || string(b) == "null" {
		return out
	}
	_ = json.Unmarshal(b, &out)
	return out
}

func upsertEntry(entries []lyricEntry, src, text string) []lyricEntry {
	out := make([]lyricEntry, 0, len(entries)+1)
	found := false
	for _, en := range entries {
		if en.Source == src {
			found = true
			out = append(out, lyricEntry{Text: text, Source: src})
			continue
		}
		if !found && isEmbedded(en.Source) && isSidecar(src) {
			out = append(out, lyricEntry{Text: text, Source: src})
			found = true
		}
		out = append(out, en)
	}
	if !found {
		out = append([]lyricEntry{{Text: text, Source: src}}, out...)
	}
	return out
}

func dropEntry(entries []lyricEntry, src string) []lyricEntry {
	out := make([]lyricEntry, 0, len(entries))
	for _, en := range entries {
		if en.Source != src {
			out = append(out, en)
		}
	}
	return out
}

func isEmbedded(src string) bool { return src == "embedded" }
func isSidecar(src string) bool {
	return len(src) > len("sidecar:") && src[:len("sidecar:")] == "sidecar:"
}
