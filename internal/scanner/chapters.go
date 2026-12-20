package scanner

import (
	"context"
	"encoding/json"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/pulsar-dt/onzoku/internal/db"
)

const ffprobeChapterTimeout = 10 * time.Second

type ffprobeChaptersOutput struct {
	Chapters []struct {
		ID        int               `json:"id"`
		StartTime string            `json:"start_time"`
		EndTime   string            `json:"end_time"`
		Tags      map[string]string `json:"tags"`
	} `json:"chapters"`
}

// resolveFFprobePath locates the ffprobe binary either alongside ffmpegPath or on PATH.
// Returns "" if ffprobe is not available.
func resolveFFprobePath(ffmpegPath string) string {
	ffmpegPath = strings.TrimSpace(ffmpegPath)
	if ffmpegPath != "" && strings.ContainsRune(ffmpegPath, filepath.Separator) {
		dir := filepath.Dir(ffmpegPath)
		base := filepath.Base(ffmpegPath)
		probeName := "ffprobe"
		if strings.HasSuffix(strings.ToLower(base), ".exe") {
			probeName = "ffprobe.exe"
		}
		cand := filepath.Join(dir, probeName)
		if fi, err := os.Stat(cand); err == nil && !fi.IsDir() {
			return cand
		}
	}
	if p, err := exec.LookPath("ffprobe"); err == nil {
		return p
	}
	return ""
}

// ExtractFFprobeChapters invokes `ffprobe -v quiet -print_format json -show_chapters <path>`
// to read embedded chapter markers (e.g. from .m4b audiobooks).
// If ffprobe is absent, it returns (nil, nil) gracefully.
func ExtractFFprobeChapters(ctx context.Context, ffmpegPath, audioPath string) ([]db.MediaChapterModel, error) {
	probeBin := resolveFFprobePath(ffmpegPath)
	if probeBin == "" {
		return nil, nil
	}
	runCtx, cancel := context.WithTimeout(ctx, ffprobeChapterTimeout)
	defer cancel()

	cmd := exec.CommandContext(runCtx, probeBin,
		"-v", "quiet",
		"-print_format", "json",
		"-show_chapters",
		audioPath,
	)
	out, err := cmd.Output()
	if err != nil {
		return nil, err
	}
	return ParseFFprobeChaptersJSON(out)
}

// ParseFFprobeChaptersJSON decodes ffprobe `-show_chapters` JSON output into MediaChapterModel rows.
func ParseFFprobeChaptersJSON(raw []byte) ([]db.MediaChapterModel, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var parsed ffprobeChaptersOutput
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, err
	}
	if len(parsed.Chapters) == 0 {
		return nil, nil
	}
	chapters := make([]db.MediaChapterModel, 0, len(parsed.Chapters))
	for i, ch := range parsed.Chapters {
		startSec, _ := strconv.ParseFloat(strings.TrimSpace(ch.StartTime), 64)
		endSec, _ := strconv.ParseFloat(strings.TrimSpace(ch.EndTime), 64)
		title := ""
		for k, v := range ch.Tags {
			if strings.EqualFold(k, "title") {
				title = strings.TrimSpace(v)
				break
			}
		}
		if title == "" {
			title = "Chapter " + strconv.Itoa(i+1)
		}
		chapters = append(chapters, db.MediaChapterModel{
			ChapterIndex: i,
			StartMs:      int64(math.Round(startSec * 1000)),
			EndMs:        int64(math.Round(endSec * 1000)),
			Title:        title,
			Source:       "embedded",
		})
	}
	return chapters, nil
}

func (e *Engine) maybeExtractChapters(ctx context.Context, pf *ParsedFile) {
	if pf == nil || pf.Track == nil {
		return
	}
	ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(pf.Path), "."))
	if ext != "m4b" {
		return
	}
	chapters, err := ExtractFFprobeChapters(ctx, e.ffmpegPath, pf.Path)
	if err != nil {
		e.log.Debug("chapters: ffprobe extraction skipped", "path", pf.Path, "err", err)
		return
	}
	if len(chapters) > 0 {
		for i := range chapters {
			chapters[i].MediaFileID = pf.Track.ID
		}
		pf.Chapters = chapters
	}
}
