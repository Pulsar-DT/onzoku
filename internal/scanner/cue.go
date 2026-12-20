package scanner

import (
	"bufio"
	"context"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/pulsar-dt/onzoku/internal/db"
)

// CueTrack represents one AUDIO track entry inside a CUE sheet FILE block.
type CueTrack struct {
	Number    int
	Title     string
	Performer string
	StartMs   int64
	EndMs     int64
	HasIndex1 bool
}

// CueFile represents a backing audio FILE referenced in a CUE sheet.
type CueFile struct {
	Filename string
	Type     string
	Tracks   []CueTrack
}

// CueSheet represents a parsed .cue sheet document.
type CueSheet struct {
	Title     string
	Performer string
	Date      string
	Genre     string
	Files     []CueFile
}

// ToChapters converts a CueFile's tracks into MediaChapterModel entries.
// If totalDurationMs > last track's StartMs, the final track's EndMs is set to totalDurationMs.
func (cf *CueFile) ToChapters(mediaFileID string, totalDurationMs int64) []db.MediaChapterModel {
	if cf == nil || len(cf.Tracks) == 0 {
		return nil
	}
	out := make([]db.MediaChapterModel, 0, len(cf.Tracks))
	for i, tr := range cf.Tracks {
		endMs := tr.EndMs
		if i == len(cf.Tracks)-1 && endMs == 0 && totalDurationMs > tr.StartMs {
			endMs = totalDurationMs
		}
		title := strings.TrimSpace(tr.Title)
		if title == "" {
			title = fmt.Sprintf("Track %02d", tr.Number)
		}
		out = append(out, db.MediaChapterModel{
			MediaFileID:  mediaFileID,
			ChapterIndex: i,
			StartMs:      tr.StartMs,
			EndMs:        endMs,
			Title:        title,
			Artist:       strings.TrimSpace(tr.Performer),
			Source:       "cue",
		})
	}
	return out
}

// ParseCueSheetFile reads and parses a .cue file from disk.
func ParseCueSheetFile(path string) (*CueSheet, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return ParseCueSheet(string(raw))
}

// ParseCueSheet parses CUE sheet text supporting TITLE, PERFORMER, REM DATE, REM GENRE,
// FILE, TRACK NN AUDIO, and INDEX 01 MM:SS:FF (1/75th second CD frames).
func ParseCueSheet(content string) (*CueSheet, error) {
	content = strings.TrimPrefix(content, "\uFEFF")
	sheet := &CueSheet{}

	var curFile *CueFile
	var curTrack *CueTrack

	flushTrack := func() {
		if curFile != nil && curTrack != nil {
			if curTrack.Performer == "" {
				curTrack.Performer = sheet.Performer
			}
			curFile.Tracks = append(curFile.Tracks, *curTrack)
		}
		curTrack = nil
	}

	flushFile := func() {
		flushTrack()
		if curFile != nil {
			// Populate each track's EndMs from the following track's StartMs.
			for i := 0; i+1 < len(curFile.Tracks); i++ {
				if curFile.Tracks[i+1].StartMs >= curFile.Tracks[i].StartMs {
					curFile.Tracks[i].EndMs = curFile.Tracks[i+1].StartMs
				}
			}
			sheet.Files = append(sheet.Files, *curFile)
		}
		curFile = nil
	}

	sc := bufio.NewScanner(strings.NewReader(content))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}

		cmd, rest := splitCueCommand(line)
		switch strings.ToUpper(cmd) {
		case "REM":
			subCmd, subVal := splitCueCommand(rest)
			switch strings.ToUpper(subCmd) {
			case "DATE":
				sheet.Date = unquoteCueValue(subVal)
			case "GENRE":
				sheet.Genre = unquoteCueValue(subVal)
			}

		case "TITLE":
			val := unquoteCueValue(rest)
			if curTrack != nil {
				curTrack.Title = val
			} else if curFile == nil {
				sheet.Title = val
			}

		case "PERFORMER":
			val := unquoteCueValue(rest)
			if curTrack != nil {
				curTrack.Performer = val
			} else if curFile == nil {
				sheet.Performer = val
			}

		case "FILE":
			flushFile()
			filename, fileType := parseCueFileArgs(rest)
			if filename == "" {
				return nil, fmt.Errorf("cue: invalid FILE directive %q", line)
			}
			curFile = &CueFile{
				Filename: filename,
				Type:     fileType,
			}

		case "TRACK":
			flushTrack()
			if curFile == nil {
				continue
			}
			fields := strings.Fields(rest)
			if len(fields) < 2 {
				continue
			}
			if !strings.EqualFold(fields[1], "AUDIO") {
				continue
			}
			num, err := strconv.Atoi(fields[0])
			if err != nil {
				return nil, fmt.Errorf("cue: invalid track number %q: %w", fields[0], err)
			}
			curTrack = &CueTrack{
				Number: num,
			}

		case "INDEX":
			if curTrack == nil {
				continue
			}
			fields := strings.Fields(rest)
			if len(fields) < 2 {
				continue
			}
			idxNum, err := strconv.Atoi(fields[0])
			if err != nil || idxNum != 1 {
				continue
			}
			ms, err := parseCueTimestampMs(fields[1])
			if err != nil {
				return nil, fmt.Errorf("cue: invalid INDEX 01 timestamp %q: %w", fields[1], err)
			}
			curTrack.StartMs = ms
			curTrack.HasIndex1 = true
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	flushFile()

	return sheet, nil
}

func splitCueCommand(line string) (string, string) {
	line = strings.TrimSpace(line)
	for i := 0; i < len(line); i++ {
		if line[i] == ' ' || line[i] == '\t' {
			return line[:i], strings.TrimSpace(line[i+1:])
		}
	}
	return line, ""
}

func unquoteCueValue(raw string) string {
	s := strings.TrimSpace(raw)
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		return strings.ReplaceAll(s[1:len(s)-1], `\"`, `"`)
	}
	return s
}

func parseCueFileArgs(rest string) (filename, fileType string) {
	rest = strings.TrimSpace(rest)
	if rest == "" {
		return "", ""
	}
	if rest[0] == '"' {
		end := strings.IndexByte(rest[1:], '"')
		if end >= 0 {
			filename = rest[1 : 1+end]
			fileType = strings.TrimSpace(rest[2+end:])
			return filename, fileType
		}
	}
	fields := strings.Fields(rest)
	if len(fields) == 0 {
		return "", ""
	}
	filename = fields[0]
	if len(fields) > 1 {
		fileType = fields[1]
	}
	return filename, fileType
}

// parseCueTimestampMs parses MM:SS:FF where FF is 0..74 (1/75th second CD frames).
func parseCueTimestampMs(ts string) (int64, error) {
	parts := strings.Split(strings.TrimSpace(ts), ":")
	if len(parts) != 3 {
		return 0, fmt.Errorf("expected MM:SS:FF, got %q", ts)
	}
	mm, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil || mm < 0 {
		return 0, fmt.Errorf("invalid minutes in %q", ts)
	}
	ss, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil || ss < 0 || ss >= 60 {
		return 0, fmt.Errorf("invalid seconds in %q", ts)
	}
	ff, err := strconv.ParseInt(parts[2], 10, 64)
	if err != nil || ff < 0 || ff >= 75 {
		return 0, fmt.Errorf("invalid frames in %q", ts)
	}
	totalMs := (mm*60+ss)*1000 + (ff*1000+37)/75
	return totalMs, nil
}

// syncCueSheets parses discovered .cue files under walk.root and stores their track entries
// as chapters on the backing scanned audio file without duplicating media_file rows.
func (e *Engine) syncCueSheets(ctx context.Context, libID int, walk *walkResult) {
	if walk == nil || len(walk.cueFiles) == 0 {
		return
	}

	exactIndex, lowerIndex, err := e.store.Tracks.GetTrackPathIndex(ctx, int64(libID))
	if err != nil {
		e.log.Warn("cue sync: load track path index failed", "library", libID, "err", err)
		return
	}

	cuePaths := append([]string(nil), walk.cueFiles...)
	sort.Strings(cuePaths)

	for _, cuePath := range cuePaths {
		if ctx.Err() != nil {
			return
		}
		sheet, perr := ParseCueSheetFile(cuePath)
		if perr != nil {
			e.log.Warn("cue sync: parse failed", "path", cuePath, "err", perr)
			continue
		}
		dir := filepath.Dir(cuePath)
		for i := range sheet.Files {
			cf := &sheet.Files[i]
			if len(cf.Tracks) == 0 {
				continue
			}
			targetName := strings.ReplaceAll(strings.TrimSpace(cf.Filename), "\\", "/")
			if targetName == "" {
				continue
			}
			candPath := filepath.Clean(filepath.Join(dir, filepath.Base(targetName)))
			trackID := exactIndex[candPath]
			if trackID == "" {
				// Try relative path within cue dir as written.
				relCand := filepath.Clean(filepath.Join(dir, filepath.FromSlash(targetName)))
				trackID = exactIndex[relCand]
				if trackID == "" {
					trackID = lowerIndex[strings.ToLower(candPath)]
				}
				if trackID == "" {
					trackID = lowerIndex[strings.ToLower(relCand)]
				}
			}
			if trackID == "" {
				continue
			}

			var totalDurMs int64
			if durSec, derr := e.store.Tracks.GetTrackDurationByID(ctx, trackID); derr == nil && durSec > 0 {
				totalDurMs = int64(math.Round(durSec * 1000))
			}

			chapters := cf.ToChapters(trackID, totalDurMs)
			if len(chapters) == 0 {
				continue
			}

			e.writeMu.Lock()
			serr := e.store.Tracks.SetTrackChapters(ctx, trackID, chapters)
			e.writeMu.Unlock()
			if serr != nil {
				e.log.Warn("cue sync: set track chapters failed", "cue", cuePath, "trackId", trackID, "err", serr)
			}
		}
	}
}
