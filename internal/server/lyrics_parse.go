package server

import (
	"regexp"
	"sort"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

const (
	lineTypeUnknown      = "unknown"
	lineTypeVerse        = "verse"
	lineTypeChorus       = "chorus"
	lineTypeBridge       = "bridge"
	lineTypeIntro        = "intro"
	lineTypeOutro        = "outro"
	lineTypeInstrumental = "instrumental"
	langUnknown          = "und"
)

const defaultLineDurMs = 4000

var sectionMarkers = map[string]string{
	"intro":        lineTypeIntro,
	"verse":        lineTypeVerse,
	"chorus":       lineTypeChorus,
	"bridge":       lineTypeBridge,
	"outro":        lineTypeOutro,
	"instrumental": lineTypeInstrumental,
}

type parsedLine struct {
	Start    int
	HasStart bool
	Value    string
	Type     string
}

type parsedLyrics struct {
	Synced bool
	Offset int
	Artist string
	Title  string
	Lang   string
	Lines  []parsedLine
}

func parseLyrics(text string) (*parsedLyrics, error) {
	p := &parsedLyrics{Lang: langUnknown}
	p.Lines = make([]parsedLine, 0, 16)
	section := lineTypeUnknown
	seen := map[string]bool{}

	for i, raw := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		if i == 0 {
			raw = strings.TrimPrefix(raw, "\uFEFF")
		}
		line := strings.TrimRight(raw, "\r ")

		pos := 0
		var stamps []int
		for pos < len(line) && line[pos] == '[' {
			end := strings.IndexByte(line[pos:], ']')
			if end < 0 {
				break
			}
			token := line[pos+1 : pos+end]
			pos = pos + end + 1

			if ms, ok := parseStamp(token); ok {
				stamps = append(stamps, ms)
				continue
			}
			if key, val := splitTag(token); key != "" {
				applyTag(p, key, val, seen)
				continue
			}
			if st, ok := sectionMarkers[markerWord(token)]; ok {
				section = st
			}
		}

		rest := strings.TrimSpace(line[pos:])
		if rest == "" {
			continue
		}
		if len(stamps) == 0 {
			p.Lines = append(p.Lines, parsedLine{Value: rest, Type: section})
			continue
		}
		p.Synced = true
		for _, ms := range stamps {
			p.Lines = append(p.Lines, parsedLine{Start: ms, HasStart: true, Value: rest, Type: section})
		}
	}
	if p.Synced {
		allTimed := true
		for _, ln := range p.Lines {
			if !ln.HasStart {
				allTimed = false
				break
			}
		}
		if allTimed {
			sort.SliceStable(p.Lines, func(i, j int) bool {
				return p.Lines[i].Start < p.Lines[j].Start
			})
		}
	}
	return p, nil
}

func parseStamp(s string) (int, bool) {
	parts := strings.Split(s, ":")
	if len(parts) < 2 || len(parts) > 3 {
		return 0, false
	}
	ms := 0
	for i, p := range parts {
		last := i == len(parts)-1
		var frac string
		if j := strings.IndexByte(p, '.'); j >= 0 {
			if !last {
				return 0, false
			}
			p, frac = p[:j], p[j+1:]
		}
		v, err := strconv.Atoi(p)
		if err != nil || v < 0 {
			return 0, false
		}
		ms = ms*60 + v*1000
		if frac != "" {
			if len(frac) > 3 {
				frac = frac[:3]
			}
			f, err := strconv.Atoi(frac)
			if err != nil {
				return 0, false
			}
			switch len(frac) {
			case 1:
				f *= 100
			case 2:
				f *= 10
			}
			ms += f
		}
	}
	return ms, true
}

func splitTag(s string) (string, string) {
	key, val, ok := strings.Cut(s, ":")
	if !ok {
		return "", ""
	}
	return strings.ToLower(strings.TrimSpace(key)), strings.TrimSpace(val)
}

func applyTag(p *parsedLyrics, key, val string, seen map[string]bool) {
	switch key {
	case "ti":
		if !seen[key] {
			p.Title = val
			seen[key] = true
		}
	case "ar":
		if !seen[key] {
			p.Artist = val
			seen[key] = true
		}
	case "la", "lang":
		if !seen["la"] && val != "" {
			p.Lang = val
			seen["la"] = true
		}
	case "offset":
		v, err := strconv.Atoi(strings.TrimPrefix(strings.TrimPrefix(val, "+"), "-"))
		if err == nil {
			if strings.HasPrefix(val, "-") {
				v = -v
			}
			p.Offset = -v
		}
	}
}

func markerWord(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	if w, _, _ := strings.Cut(s, " "); w != "" {
		return w
	}
	return s
}

type cue struct {
	Start     int
	End       int
	ByteStart int
	ByteEnd   int
	Value     string
}

type cueLineOut struct {
	Index int
	Start int
	End   int
	Value string
	Cue   []cue
}

type wordCue struct {
	Start int
	Value string
}

type wordLine struct {
	Start int
	End   int
	Value string
	Words []wordCue
}

type lyricFile struct {
	Lang  string
	Lines []wordLine
}

func parseLyricFile(y string) (*lyricFile, error) {
	var doc struct {
		Metadata struct {
			Language string `yaml:"language"`
		} `yaml:"metadata"`
		Lines []struct {
			Text    string `yaml:"text"`
			StartMs *int   `yaml:"start_ms"`
			EndMs   int    `yaml:"end_ms"`
			Words   []struct {
				Text    string `yaml:"text"`
				StartMs *int   `yaml:"start_ms"`
			} `yaml:"words"`
		} `yaml:"lines"`
	}
	if err := yaml.Unmarshal([]byte(y), &doc); err != nil {
		return nil, err
	}
	lf := &lyricFile{Lang: doc.Metadata.Language}
	if lf.Lang == "" {
		lf.Lang = langUnknown
	}
	for _, l := range doc.Lines {
		if l.Text == "" || l.StartMs == nil || *l.StartMs < 0 {
			continue
		}
		wl := wordLine{Start: *l.StartMs, End: l.EndMs, Value: l.Text}
		if len(l.Words) > 0 {
			words := make([]wordCue, 0, len(l.Words))
			prevStart := *l.StartMs
			hasValidWordStart := false
			for _, w := range l.Words {
				wStart := prevStart
				if w.StartMs != nil && *w.StartMs >= 0 {
					wStart = *w.StartMs
					hasValidWordStart = true
				}
				prevStart = wStart
				words = append(words, wordCue{Start: wStart, Value: w.Text})
			}
			if hasValidWordStart {
				wl.Words = words
			}
		}
		lf.Lines = append(lf.Lines, wl)
	}
	return lf, nil
}

func lyricFileHasWords(file string) bool {
	lf, err := parseLyricFile(file)
	if err != nil {
		return false
	}
	for _, l := range lf.Lines {
		if len(l.Words) > 0 {
			return true
		}
	}
	return false
}

var lrcWordMarker = regexp.MustCompile(`</?\d{1,2}:\d{1,2}(?:\.\d{1,3})?>`)

func stripLRCWordMarkers(text string) string {
	return lrcWordMarker.ReplaceAllString(text, "")
}

func concatWordValues(words []wordCue) string {
	total := 0
	for _, w := range words {
		total += len(w.Value)
	}
	out := make([]byte, 0, total)
	for _, w := range words {
		out = append(out, w.Value...)
	}
	return string(out)
}

func cueLineFromWordLine(index int, wl wordLine) cueLineOut {
	end := wl.End
	if end <= wl.Start {
		end = wl.Start + defaultLineDurMs
	}
	if len(wl.Words) == 0 {
		cl := cueLineOut{Index: index, Start: wl.Start, End: end, Value: wl.Value}
		if wl.Value != "" {
			cl.Cue = []cue{{Start: wl.Start, End: end, ByteStart: 0, ByteEnd: len(wl.Value) - 1, Value: wl.Value}}
		}
		return cl
	}
	cues := make([]cue, 0, len(wl.Words))
	pos := 0
	for j, w := range wl.Words {
		from := pos
		pos += len(w.Value)
		wEnd := end
		if j+1 < len(wl.Words) && wl.Words[j+1].Start > w.Start {
			wEnd = wl.Words[j+1].Start
		}
		cues = append(cues, cue{
			Start:     w.Start,
			End:       wEnd,
			ByteStart: from,
			ByteEnd:   pos - 1,
			Value:     w.Value,
		})
	}
	return cueLineOut{Index: index, Start: wl.Start, End: end, Value: concatWordValues(wl.Words), Cue: cues}
}
