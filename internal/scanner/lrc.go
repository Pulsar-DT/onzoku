package scanner

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/rapidfuge/onzoku/internal/db"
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

// addLRCFile indexes a discovered .lrc path by its lowercased path -> actual disk path.
func addLRCFile(index map[string]string, path string) {
	low := strings.ToLower(path)
	if cur, ok := index[low]; !ok || path < cur {
		index[low] = path
	}
}

// readSidecarLRC returns the first readable sidecar .lrc file for audioPath,
// falling back to a case-insensitive directory scan for single-file ingestion.
func readSidecarLRC(audioPath string) (lrcPath, text string, ok bool) {
	cands := sidecarLRCPaths(audioPath)
	for _, p := range cands {
		if b, err := os.ReadFile(p); err == nil {
			return p, strings.TrimPrefix(string(b), "\uFEFF"), true
		}
	}
	dir := filepath.Dir(audioPath)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", "", false
	}
	byLower := make(map[string]string)
	for _, en := range entries {
		if en.IsDir() {
			continue
		}
		name := en.Name()
		if !strings.EqualFold(filepath.Ext(name), ".lrc") {
			continue
		}
		low := strings.ToLower(name)
		if cur, exists := byLower[low]; !exists || name < cur {
			byLower[low] = name
		}
	}
	for _, p := range cands {
		if name, found := byLower[strings.ToLower(filepath.Base(p))]; found {
			actual := filepath.Join(dir, name)
			if b, err := os.ReadFile(actual); err == nil {
				return actual, strings.TrimPrefix(string(b), "\uFEFF"), true
			}
		}
	}
	return "", "", false
}

// readSidecarLRCKnown returns the first readable sidecar .lrc file for audioPath.
// When lrcFiles is non-nil (mapping lowercased path -> actual disk path), only
// candidate paths present in lrcFiles are read from disk.
func readSidecarLRCKnown(audioPath string, lrcFiles map[string]string) (lrcPath, text string, ok bool) {
	if lrcFiles == nil {
		return readSidecarLRC(audioPath)
	}
	for _, p := range sidecarLRCPaths(audioPath) {
		actual, found := lrcFiles[strings.ToLower(p)]
		if !found {
			continue
		}
		if actual != p {
			if b, err := os.ReadFile(p); err == nil {
				return p, strings.TrimPrefix(string(b), "\uFEFF"), true
			}
		}
		if b, err := os.ReadFile(actual); err == nil {
			return actual, strings.TrimPrefix(string(b), "\uFEFF"), true
		}
	}
	return "", "", false
}

func applyLyricsTx(ctx context.Context, store *db.Store, item WorkItem, text string) error {
	if item.TrackID == "" {
		item.TrackID = trackID(item.Track)
	}
	b, err := store.Scanner.GetLyrics(ctx, item.TrackID)
	if err != nil {
		return fmt.Errorf("load lyrics %q: %w", item.TrackID, err)
	}
	entries := lyricsOf(b)
	src := lyricSource(item.Lrc)
	if item.Present {
		entries = upsertEntry(entries, src, text)
	} else {
		entries = dropEntry(entries, src)
	}
	return store.Scanner.SetLyrics(ctx, item.TrackID, mustJSON(entries))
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
