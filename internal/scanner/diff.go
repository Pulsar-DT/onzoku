package scanner

import (
	"path/filepath"
	"sort"
	"strings"

	"github.com/pulsar-dt/onzoku/internal/db"
)

// WorkKind is one unit of scanner work.
type WorkKind int

const (
	WorkAdd WorkKind = iota
	WorkReparse
	WorkMove
	WorkDelete
	WorkLyrics
	WorkCover
)

// WorkItem is one unit of work produced by the diff.
type WorkItem struct {
	Kind    WorkKind
	Path    string
	TrackID string
	Lrc     string
	Track   string
	Present bool
}

// GoneFile is a manifest row for a file no longer on disk.
type GoneFile struct {
	Path    string
	Hash    string
	TrackID string
}

// MoveGroup is one ambiguous (size,mtime) collision bucket: ≥2 gone × ≥2 appeared sharing the pair.
type MoveGroup struct {
	Size   int64
	Mtime  int64
	Gone   []GoneFile
	Appear []string
}

// Plan is the diff output holding work items and skipped unchanged file counts.
type Plan struct {
	Add       []string
	Reparse   []string
	Move      []WorkItem
	Delete    []WorkItem
	Lyrics    []WorkItem
	Cover     []WorkItem
	Ambiguous []MoveGroup
	Skipped   int
}

func (p *Plan) total() int {
	return len(p.Add) + len(p.Reparse) + len(p.Move) + len(p.Delete) + len(p.Lyrics) + len(p.Cover)
}

type smtime struct {
	size  int64
	mtime int64
}

func keyOf(r db.ScanFileRow) smtime { return smtime{r.Size, r.Mtime} }

func diff(old, new []db.ScanFileRow, tracks map[string]string) *Plan {
	oldByPath := make(map[string]db.ScanFileRow, len(old))
	for _, r := range old {
		oldByPath[r.Path] = r
	}
	newByPath := make(map[string]db.ScanFileRow, len(new))
	for _, r := range new {
		newByPath[r.Path] = r
	}

	plan := &Plan{}

	goneByKey := map[smtime][]GoneFile{}
	appearByKey := map[smtime][]string{}
	for path, r := range oldByPath {
		if r.Type != "audio" {
			continue
		}
		if _, ok := newByPath[path]; ok {
			continue
		}
		g := GoneFile{Path: path, Hash: r.Hash, TrackID: r.MediaFileID}
		if g.TrackID == "" {
			g.TrackID = tracks[path]
		}
		k := keyOf(r)
		goneByKey[k] = append(goneByKey[k], g)
	}
	for path, trackID := range tracks {
		if _, ok := newByPath[path]; ok {
			continue
		}
		if _, ok := oldByPath[path]; ok {
			continue
		}
		goneByKey[smtime{}] = append(goneByKey[smtime{}], GoneFile{Path: path, TrackID: trackID})
	}
	for path, r := range newByPath {
		if r.Type != "audio" {
			continue
		}
		if _, ok := oldByPath[path]; ok {
			continue
		}
		k := keyOf(r)
		appearByKey[k] = append(appearByKey[k], path)
	}

	keySet := map[smtime]bool{}
	for k := range goneByKey {
		keySet[k] = true
	}
	for k := range appearByKey {
		keySet[k] = true
	}
	keys := make([]smtime, 0, len(keySet))
	for k := range keySet {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].size != keys[j].size {
			return keys[i].size < keys[j].size
		}
		return keys[i].mtime < keys[j].mtime
	})

	for _, k := range keys {
		gone := goneByKey[k]
		appear := appearByKey[k]
		if len(gone) == 0 {
			plan.Add = append(plan.Add, appear...)
			continue
		}
		if len(appear) == 0 {
			for _, g := range gone {
				plan.Delete = append(plan.Delete, WorkItem{Kind: WorkDelete, Path: g.Path, TrackID: g.TrackID})
			}
			continue
		}
		if len(gone) == 1 && len(appear) == 1 {
			plan.Move = append(plan.Move, WorkItem{Kind: WorkMove, Path: appear[0], TrackID: gone[0].TrackID})
			continue
		}
		sort.Slice(gone, func(i, j int) bool { return gone[i].Path < gone[j].Path })
		sort.Strings(appear)
		plan.Ambiguous = append(plan.Ambiguous, MoveGroup{Size: k.size, Mtime: k.mtime, Gone: gone, Appear: appear})
	}

	parsed := make(map[string]bool, len(oldByPath))
	for path, r := range oldByPath {
		if r.MediaFileID != "" || tracks[path] != "" {
			parsed[path] = true
		}
	}
	for path, r := range oldByPath {
		if r.Type != "audio" {
			continue
		}
		nr, ok := newByPath[path]
		if !ok {
			continue
		}
		if nr.Size != r.Size || nr.Mtime != r.Mtime {
			plan.Reparse = append(plan.Reparse, path)
			continue
		}
		if parsed[path] {
			plan.Skipped++
			continue
		}
		plan.Add = append(plan.Add, path)
	}

	audioByPathLower := map[string][]string{}
	audioByStemLower := map[string][]string{}
	for path, r := range newByPath {
		if r.Type != "audio" {
			continue
		}
		lowPath := strings.ToLower(path)
		audioByPathLower[lowPath] = append(audioByPathLower[lowPath], path)
		stem := strings.ToLower(strings.TrimSuffix(path, filepath.Ext(path)))
		audioByStemLower[stem] = append(audioByStemLower[stem], path)
	}
	for k := range audioByPathLower {
		sort.Strings(audioByPathLower[k])
	}
	for stem := range audioByStemLower {
		sort.Strings(audioByStemLower[stem])
	}
	lrcTargets := func(lrcPath string) []string {
		base := strings.TrimSuffix(lrcPath, filepath.Ext(lrcPath))
		if newByPath[base].Type == "audio" {
			return []string{base}
		}
		lowBase := strings.ToLower(base)
		if exact := audioByPathLower[lowBase]; len(exact) > 0 {
			return exact
		}
		return audioByStemLower[lowBase]
	}

	for path, r := range oldByPath {
		if r.Type != "lrc" {
			continue
		}
		if _, ok := newByPath[path]; ok {
			continue
		}
		for _, track := range lrcTargets(path) {
			plan.Lyrics = append(plan.Lyrics, WorkItem{Kind: WorkLyrics, Lrc: path, Track: track, Present: false})
		}
	}
	for path, r := range newByPath {
		if r.Type != "lrc" {
			continue
		}
		targets := lrcTargets(path)
		if len(targets) == 0 {
			continue
		}
		or, ok := oldByPath[path]
		if !ok || or.Size != r.Size || or.Mtime != r.Mtime {
			for _, track := range targets {
				plan.Lyrics = append(plan.Lyrics, WorkItem{Kind: WorkLyrics, Lrc: path, Track: track, Present: true})
			}
		}
	}

	for path, r := range oldByPath {
		if r.Type != "art" || !isCoverName(filepath.Base(path)) {
			continue
		}
		if _, ok := newByPath[path]; ok {
			continue
		}
		plan.Cover = append(plan.Cover, WorkItem{Kind: WorkCover, Path: path, Present: false})
	}
	for path, r := range newByPath {
		if r.Type != "art" || !isCoverName(filepath.Base(path)) {
			continue
		}
		or, ok := oldByPath[path]
		if !ok || or.Size != r.Size || or.Mtime != r.Mtime {
			plan.Cover = append(plan.Cover, WorkItem{Kind: WorkCover, Path: path, Present: true})
		}
	}

	sort.Strings(plan.Add)
	sort.Strings(plan.Reparse)
	sort.Slice(plan.Lyrics, func(i, j int) bool {
		if plan.Lyrics[i].Lrc != plan.Lyrics[j].Lrc {
			return plan.Lyrics[i].Lrc < plan.Lyrics[j].Lrc
		}
		return plan.Lyrics[i].Track < plan.Lyrics[j].Track
	})
	sort.Slice(plan.Cover, func(i, j int) bool { return plan.Cover[i].Path < plan.Cover[j].Path })
	sort.Slice(plan.Delete, func(i, j int) bool { return plan.Delete[i].Path < plan.Delete[j].Path })
	return plan
}
