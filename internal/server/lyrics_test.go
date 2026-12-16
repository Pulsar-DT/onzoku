package server

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"github.com/pulsar-dt/onzoku/internal/db"
	"github.com/pulsar-dt/onzoku/internal/subsonic"
	"github.com/pulsar-dt/onzoku/internal/types"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestStripLRCWordMarkers(t *testing.T) {
	in := "[ti:Griddlë]\n[ar:Yeat]\n[00:00.40]<00:00.40>I-I-I— <00:01.14>\n[00:01.25]<00:01.25>Uh, <00:03.01>uh <00:03.47>"
	want := "[ti:Griddlë]\n[ar:Yeat]\n[00:00.40]I-I-I— \n[00:01.25]Uh, uh "
	if got := stripLRCWordMarkers(in); got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	plain := "[00:01.00] hello\n[00:02.50] world"
	if got := stripLRCWordMarkers(plain); got != plain {
		t.Errorf("plain got %q", got)
	}
}

func TestParseStamp(t *testing.T) {
	cases := []struct {
		in string
		ms int
		ok bool
	}{
		{"0:00", 0, true},
		{"00:00.00", 0, true},
		{"1:30", 90000, true},
		{"1:30.5", 90500, true},
		{"1:30.25", 90250, true},
		{"1:30.250", 90250, true},
		{"1:30.2509", 90250, true},
		{"1:30.000", 90000, true},
		{"01:02:03", 3723000, true},
		{"1:02:03.5", 3723500, true},
		{"1.5:30", 0, false},
		{"abc", 0, false},
		{"1:", 0, false},
		{"1:2:3:4", 0, false},
		{"-1:00", 0, false},
		{"", 0, false},
		{"ti", 0, false},
		{"ar:Test", 0, false},
	}
	for _, c := range cases {
		got, ok := parseStamp(c.in)
		if ok != c.ok || (ok && got != c.ms) {
			t.Errorf("parseStamp(%q) = %d, %v; want %d, %v", c.in, got, ok, c.ms, c.ok)
		}
	}
}

func TestParseLyricsSynced(t *testing.T) {
	in := "[00:00.00] first line\n[00:01.50] second line\n[00:02.00][00:04.00] repeated\n"
	p, err := parseLyrics(in)
	if err != nil {
		t.Fatalf("parseLyrics: %v", err)
	}
	if !p.Synced {
		t.Error("Synced = false; want true")
	}
	want := []struct {
		start int
		value string
	}{
		{0, "first line"},
		{1500, "second line"},
		{2000, "repeated"},
		{4000, "repeated"},
	}
	if len(p.Lines) != len(want) {
		t.Fatalf("len(Lines) = %d; want %d", len(p.Lines), len(want))
	}
	for i, w := range want {
		ln := p.Lines[i]
		if !ln.HasStart || ln.Start != w.start || ln.Value != w.value {
			t.Errorf("line %d = %+v; want start %d value %q", i, ln, w.start, w.value)
		}
	}
}

func TestParseLyricsTags(t *testing.T) {
	in := "\uFEFF[ti:My Title]\n[ar:My Artist]\n[la:jpn]\n[offset:+500]\n[00:01.00] one\n"
	p, err := parseLyrics(in)
	if err != nil {
		t.Fatalf("parseLyrics: %v", err)
	}
	if p.Title != "My Title" || p.Artist != "My Artist" || p.Lang != "jpn" {
		t.Errorf("tags = %q/%q/%q; want My Title/My Artist/jpn", p.Title, p.Artist, p.Lang)
	}
	if p.Offset != -500 {
		t.Errorf("Offset = %d; want -500", p.Offset)
	}
	if !p.Synced || len(p.Lines) != 1 || p.Lines[0].Start != 1000 {
		t.Errorf("lines = %+v; want one synced line at 1000", p.Lines)
	}
}

func TestParseLyricsNegativeOffset(t *testing.T) {
	p, _ := parseLyrics("[offset:-200]\n[00:01.00] one\n")
	if p.Offset != 200 {
		t.Errorf("Offset = %d; want 200", p.Offset)
	}
}

func TestHasLRCWithUTF8BOM(t *testing.T) {
	if !hasLRC("\uFEFF[00:01.00] Hello world") {
		t.Error("hasLRC with UTF-8 BOM + timestamp = false, want true")
	}
	if !hasLRC("\uFEFF[ti:Song]\n[00:01.00] Hello") {
		t.Error("hasLRC with UTF-8 BOM + metadata tag = false, want true")
	}
	if hasLRC("\uFEFFPlain lyrics without timestamps") {
		t.Error("hasLRC with UTF-8 BOM + plain lyrics = true, want false")
	}
}

func TestParseLyricsSections(t *testing.T) {
	in := "[Intro]\n[00:00.00] a\n[Verse 2]\n[00:01.00] b\n[CHORUS]\n[00:02.00] c\n"
	p, _ := parseLyrics(in)
	want := []string{lineTypeIntro, lineTypeVerse, lineTypeChorus}
	if len(p.Lines) != 3 {
		t.Fatalf("len(Lines) = %d; want 3", len(p.Lines))
	}
	for i, w := range want {
		if p.Lines[i].Type != w {
			t.Errorf("line %d type = %q; want %q", i, p.Lines[i].Type, w)
		}
	}
}

func TestParseLyricsPlain(t *testing.T) {
	p, _ := parseLyrics("line one\nline two\n\n")
	if p.Synced {
		t.Error("Synced = true; want false")
	}
	if len(p.Lines) != 2 || p.Lines[0].HasStart || p.Lines[1].Value != "line two" {
		t.Errorf("lines = %+v; want two unsynced lines", p.Lines)
	}
}

func TestParseLyricsCRLFAndBOM(t *testing.T) {
	p, _ := parseLyrics("\uFEFF[00:00.00] first\r\n[00:01.00] second\r\n")
	if !p.Synced || len(p.Lines) != 2 {
		t.Fatalf("lines = %+v; want two synced lines", p.Lines)
	}
	if p.Lines[0].Value != "first" || p.Lines[1].Value != "second" {
		t.Errorf("values = %q, %q; want first/second", p.Lines[0].Value, p.Lines[1].Value)
	}
}

func TestParseLyricsUnclosedBracket(t *testing.T) {
	p, _ := parseLyrics("[unclosed")
	if p.Synced || len(p.Lines) != 1 || p.Lines[0].Value != "[unclosed" {
		t.Errorf("lines = %+v; want one plain line \"[unclosed\"", p.Lines)
	}
}

const wordSyncFile = `version: '1.0'
metadata:
  title: Track B
  artist: Test Artist
  language: en
lines:
- text: provider synced line
  start_ms: 3250
  end_ms: 4500
  words:
  - text: 'provider '
    start_ms: 3250
  - text: 'synced '
    start_ms: 3550
  - text: 'line'
    start_ms: 3850
- text: another line
  start_ms: 4500
  end_ms: 5000
  words:
  - text: 'another '
    start_ms: 4500
  - text: 'line'
    start_ms: 4800
`

const lineSyncFile = `version: '1.0'
metadata:
  language: en
lines:
- text: first line
  start_ms: 1000
  end_ms: 2000
- text: second line
  start_ms: 2000
`

func TestParseLyricFileWordSync(t *testing.T) {
	lf, err := parseLyricFile(wordSyncFile)
	if err != nil {
		t.Fatalf("parseLyricFile: %v", err)
	}
	if lf.Lang != "en" {
		t.Errorf("Lang = %q; want en", lf.Lang)
	}
	if len(lf.Lines) != 2 {
		t.Fatalf("lines = %d; want 2", len(lf.Lines))
	}
	l0 := lf.Lines[0]
	if l0.Start != 3250 || l0.End != 4500 || l0.Value != "provider synced line" {
		t.Errorf("line0 = %+v; want start 3250 end 4500", l0)
	}
	if len(l0.Words) != 3 {
		t.Fatalf("line0 words = %d; want 3", len(l0.Words))
	}
	wantWords := []struct {
		start int
		text  string
	}{
		{3250, "provider "},
		{3550, "synced "},
		{3850, "line"},
	}
	for i, w := range wantWords {
		if l0.Words[i].Start != w.start || l0.Words[i].Value != w.text {
			t.Errorf("word %d = %+v; want %d %q", i, l0.Words[i], w.start, w.text)
		}
	}
	if concatWordValues(l0.Words) != l0.Value {
		t.Errorf("word concat %q != line text %q", concatWordValues(l0.Words), l0.Value)
	}
}

func TestParseLyricFileLineSync(t *testing.T) {
	lf, err := parseLyricFile(lineSyncFile)
	if err != nil {
		t.Fatalf("parseLyricFile: %v", err)
	}
	if len(lf.Lines) != 2 {
		t.Fatalf("lines = %d; want 2", len(lf.Lines))
	}
	if len(lf.Lines[0].Words) != 0 {
		t.Errorf("line0 has %d words; want none", len(lf.Lines[0].Words))
	}
	if lf.Lines[1].End != 0 {
		t.Errorf("line1 end = %d; want 0", lf.Lines[1].End)
	}
}

func TestParseLyricFileEdgeCases(t *testing.T) {
	if _, err := parseLyricFile(":\n  - ["); err == nil {
		t.Error("invalid YAML: err = nil; want error")
	}
	lf, err := parseLyricFile("")
	if err != nil {
		t.Fatalf("empty doc: %v", err)
	}
	if len(lf.Lines) != 0 {
		t.Errorf("empty doc lines = %d; want 0", len(lf.Lines))
	}
	if lf.Lang != langUnknown {
		t.Errorf("empty doc lang = %q; want %q", lf.Lang, langUnknown)
	}
}

func TestCueLineFromWordLine(t *testing.T) {
	lf, err := parseLyricFile(wordSyncFile)
	if err != nil {
		t.Fatalf("parseLyricFile: %v", err)
	}
	out := cueLineFromWordLine(0, lf.Lines[0])
	if out.Start != 3250 || out.End != 4500 {
		t.Errorf("bounds = %d-%d; want 3250-4500", out.Start, out.End)
	}
	if out.Value != "provider synced line" {
		t.Errorf("value = %q", out.Value)
	}
	if len(out.Cue) != 3 {
		t.Fatalf("cues = %d; want 3", len(out.Cue))
	}
	want := []struct {
		start, end, bs, be int
		value              string
	}{
		{3250, 3550, 0, 8, "provider "},
		{3550, 3850, 9, 15, "synced "},
		{3850, 4500, 16, 19, "line"},
	}
	for i, w := range want {
		c := out.Cue[i]
		if c.Start != w.start || c.End != w.end || c.ByteStart != w.bs || c.ByteEnd != w.be || c.Value != w.value {
			t.Errorf("cue %d = %+v; want %+v", i, c, w)
		}
	}
	out1 := cueLineFromWordLine(1, lf.Lines[1])
	if out1.End != 5000 || out1.Cue[1].End != 5000 {
		t.Errorf("line1 end/last cue = %d/%d; want 5000", out1.End, out1.Cue[1].End)
	}
}

func TestCueLineFromWordLineNoWords(t *testing.T) {
	lf, err := parseLyricFile(lineSyncFile)
	if err != nil {
		t.Fatalf("parseLyricFile: %v", err)
	}
	out := cueLineFromWordLine(0, lf.Lines[0])
	if out.Start != 1000 || out.End != 2000 {
		t.Errorf("bounds = %d-%d; want 1000-2000", out.Start, out.End)
	}
	if len(out.Cue) != 1 {
		t.Fatalf("cues = %d; want 1 whole-line cue", len(out.Cue))
	}
	c := out.Cue[0]
	if c.Value != "first line" || c.ByteStart != 0 || c.ByteEnd != len("first line")-1 {
		t.Errorf("cue = %+v", c)
	}
	out1 := cueLineFromWordLine(1, lf.Lines[1])
	if out1.End != 2000+defaultLineDurMs {
		t.Errorf("no-end line end = %d; want %d", out1.End, 2000+defaultLineDurMs)
	}
}

func TestDecodeCache(t *testing.T) {
	if env, ok := decodeCache([]byte("")); ok || env.Text != "" {
		t.Errorf("blank = %+v, %v; want miss", env, ok)
	}
	if env, ok := decodeCache([]byte("  \n\t")); ok || env.Text != "" {
		t.Errorf("whitespace = %+v, %v; want miss", env, ok)
	}

	env, ok := decodeCache([]byte("[00:01.00] hello\nworld"))
	if !ok || env.Text != "[00:01.00] hello\nworld" || env.LyricFile != "" || env.Source != "" || !env.Synced || env.Words {
		t.Errorf("legacy = %+v, %v; want synced LRC text", env, ok)
	}
	env, ok = decodeCache([]byte("just a plain line\nof words"))
	if !ok || env.Text != "just a plain line\nof words" || env.Synced || env.Words {
		t.Errorf("legacy plain = %+v, %v; want unsynced", env, ok)
	}

	raw, _ := json.Marshal(cacheEnvelope{Text: "hello", LyricFile: "version: '1.0'", Source: "lrclib", Synced: true, Link: "https://lrclib.net/track/123"})
	env, ok = decodeCache(raw)
	if !ok || env.Text != "hello" || env.LyricFile != "version: '1.0'" || env.Source != "lrclib" || !env.Synced || env.Words || env.Link != "https://lrclib.net/track/123" {
		t.Errorf("envelope = %+v, %v", env, ok)
	}

	const wordFile = "version: '1.0'\nlines:\n- text: hello\n  start_ms: 100\n  words:\n  - text: 'hello'\n    start_ms: 100\n"
	raw, _ = json.Marshal(cacheEnvelope{Text: "[00:01.00] hello", LyricFile: wordFile, Source: "lrclib", Synced: true, Words: true})
	env, ok = decodeCache(raw)
	if !ok || env.Text != "[00:01.00] hello" || !env.Synced || !env.Words {
		t.Errorf("envelope word-sync = %+v, %v", env, ok)
	}

	raw, _ = json.Marshal(cacheEnvelope{Text: "hello", Source: "lrc.red"})
	env, ok = decodeCache(raw)
	if !ok || env.Text != "hello" || env.LyricFile != "" || env.Source != "lrc.red" || env.Synced || env.Words {
		t.Errorf("envelope no-file = %+v, %v", env, ok)
	}

	raw, _ = json.Marshal(cacheEnvelope{Text: "[00:01.00] hello", LyricFile: "version: '1.0'"})
	env, ok = decodeCache(raw)
	if !ok || env.Text != "[00:01.00] hello" || env.LyricFile != "version: '1.0'" || env.Source != "" || !env.Synced || env.Words {
		t.Errorf("legacy envelope = %+v, %v", env, ok)
	}

	env, ok = decodeCache([]byte(`{"text": "oops`))
	if !ok || env.Text == "" || env.LyricFile != "" || env.Source != "" {
		t.Errorf("corrupt = %+v, %v; want non-empty text, no file/src", env, ok)
	}
}

func TestHasLRC(t *testing.T) {
	cases := map[string]bool{
		"":                    false,
		"   \n\t":             false,
		"[00:01.00] hello":    true,
		"[0:01] hello":        true,
		"  [00:01.00] hi":     false,
		"\n\n[00:01.00] hi":   true,
		"[00:01.00]\nrest":    true,
		"hello [00:01] world": false,
	}
	for in, want := range cases {
		if got := hasLRC(in); got != want {
			t.Errorf("hasLRC(%q) = %v, want %v", in, got, want)
		}
	}
}

func TestLRCLibBestSyncedFlag(t *testing.T) {
	text, file, synced, instr, link := lrclibBest([]lrclibResult{
		{PlainLyrics: "plain", Instrumental: false},
		{ID: 42, SyncedLyrics: "[00:01.00] a", LyricFile: "version: '1.0'", Instrumental: false},
	})
	if text != "[00:01.00] a" || file != "version: '1.0'" || !synced || instr || link != "https://lrclib.net/track/42" {
		t.Errorf("got %q, %q, %v, %v, %q", text, file, synced, instr, link)
	}
	text, file, synced, instr, link = lrclibBest([]lrclibResult{{PlainLyrics: "plain"}})
	if text != "plain" || file != "" || synced || instr || link != "" {
		t.Errorf("got %q, %q, %v, %v, %q", text, file, synced, instr, link)
	}
	text, _, synced, instr, _ = lrclibBest([]lrclibResult{
		{ID: 1, PlainLyrics: "plain", Instrumental: false},
		{ID: 2, SyncedLyrics: "[00:01.00] a", Instrumental: true},
	})
	if text != "plain" || synced || instr {
		t.Errorf("tie got %q, %v, %v", text, synced, instr)
	}
	_, _, _, instr, _ = lrclibBest([]lrclibResult{{ID: 7, PlainLyrics: "intro", Instrumental: true}})
	if !instr {
		t.Error("instrumental flag lost")
	}
}

func TestLRcRedBest(t *testing.T) {
	hits := []lrcredSearchHit{
		{ISRC: "AAAAAAAAAAAA", Title: "Other", Artist: "Test Artist", Duration: 4},
		{ISRC: "BBBBBBBBBBBB", Title: "Track D", Artist: "Wrong Artist", Duration: 99},
		{ISRC: "CCCCCCCCCCCC", Title: "Track D", Artist: "Test Artist", Duration: 4.1},
		{ISRC: "DDDDDDDDDDDD", Title: "Track D", Artist: "Test Artist", Duration: 40},
	}
	if got := lrcredBest(hits, "Test Artist", "Track D", 4); got != "CCCCCCCCCCCC" {
		t.Errorf("got %q, want CCCCCCCCCCC", got)
	}
	if got := lrcredBest(hits, "Test Artist", "Nope", 4); got != "" {
		t.Errorf("got %q, want no hit", got)
	}
	if got := lrcredBest(hits, "Test Artist", "Track D", 0); got != "CCCCCCCCCCCC" {
		t.Errorf("got %q, want CCCCCCCCCCC", got)
	}
	if got := lrcredBest(hits, "test artist", "track d", 4); got != "CCCCCCCCCCCC" {
		t.Errorf("got %q, want CCCCCCCCCCC", got)
	}
}

func startProviderMock(t *testing.T) (string, *atomic.Int64, *atomic.Int64) {
	t.Helper()
	var lrcHits, redHits atomic.Int64
	const wordFile = "version: '1.0'\nlines:\n" +
		"- text: e line one\n  start_ms: 500\n  end_ms: 1200\n  words:\n" +
		"  - text: 'e '\n    start_ms: 500\n" +
		"  - text: 'line'\n    start_ms: 750\n" +
		"  - text: ' one'\n    start_ms: 1000\n"
	mux := http.NewServeMux()
	mux.HandleFunc("/api/get", func(w http.ResponseWriter, r *http.Request) {
		lrcHits.Add(1)
		if r.URL.Query().Get("track_name") == "Track T" {
			_, _ = w.Write([]byte(`{"trackName":"Track T","artistName":"Test Artist",` +
				`"syncedLyrics":"[00:00.50] t line","plainLyrics":"t plain","instrumental":false}`))
			return
		}
		_, _ = w.Write([]byte(`{"trackName":"Track E","artistName":"Test Artist",` +
			`"syncedLyrics":"[00:00.50] e line one\n[00:01.25] e line two",` +
			`"plainLyrics":"e plain","instrumental":false}`))
	})
	mux.HandleFunc("/search.json", func(w http.ResponseWriter, r *http.Request) {
		redHits.Add(1)
		if r.URL.Query().Get("q") == "Test Artist Track T" {
			_, _ = w.Write([]byte(`{"hits":[{"isrc":"TESTLINE0001","title":"Track T",` +
				`"artist":"Test Artist","duration":2.0}],"next":null}`))
			return
		}
		_, _ = w.Write([]byte(`{"hits":[{"isrc":"TESTWORD0001","title":"Track E",` +
			`"artist":"Test Artist","duration":2.0}],"next":null}`))
	})
	mux.HandleFunc("/s/TESTWORD0001.json", func(w http.ResponseWriter, r *http.Request) {
		redHits.Add(1)
		_, _ = w.Write([]byte(`{"isrc":"TESTWORD0001","title":"Track E","artist":"Test Artist",` +
			`"sync":"word","page":"/s/TESTWORD0001","files":{` +
			`"lrc":"/s/TESTWORD0001.lrc","lyricsfile":"/s/TESTWORD0001.lyricsfile.yaml"}}`))
	})
	mux.HandleFunc("/s/TESTWORD0001.lrc", func(w http.ResponseWriter, r *http.Request) {
		redHits.Add(1)
		_, _ = w.Write([]byte("[00:00.50]<00:00.50>e <00:00.75>line <00:01.00>one\n[00:01.25] e line two\n"))
	})
	mux.HandleFunc("/s/TESTWORD0001.lyricsfile.yaml", func(w http.ResponseWriter, r *http.Request) {
		redHits.Add(1)
		_, _ = w.Write([]byte(wordFile))
	})
	mux.HandleFunc("/s/TESTWORD0001.song.json", func(w http.ResponseWriter, r *http.Request) {
		redHits.Add(1)
		_, _ = w.Write([]byte(`{"isrc":"TESTWORD0001","byModel":null}`))
	})
	mux.HandleFunc("/s/TESTLINE0001.json", func(w http.ResponseWriter, r *http.Request) {
		redHits.Add(1)
		_, _ = w.Write([]byte(`{"isrc":"TESTLINE0001","title":"Track T","artist":"Test Artist",` +
			`"duration":10.0,"sync":"line","page":"/s/TESTLINE0001","files":{"lrc":"/s/TESTLINE0001.lrc"}}`))
	})
	mux.HandleFunc("/s/TESTLINE0001.lrc", func(w http.ResponseWriter, r *http.Request) {
		redHits.Add(1)
		_, _ = w.Write([]byte("[00:00.50] t line red\n"))
	})
	mux.HandleFunc("/s/TESTLINE0001.song.json", func(w http.ResponseWriter, r *http.Request) {
		redHits.Add(1)
		_, _ = w.Write([]byte(`{"isrc":"TESTLINE0001","byModel":false}`))
	})
	mux.HandleFunc("/s/TESTBYMODEL1.json", func(w http.ResponseWriter, r *http.Request) {
		redHits.Add(1)
		_, _ = w.Write([]byte(`{"isrc":"TESTBYMODEL1","title":"Track E","artist":"Test Artist",` +
			`"duration":2.0,"sync":"word","page":"/s/TESTBYMODEL1","files":{` +
			`"lrc":"/s/TESTBYMODEL1.lrc","lyricsfile":"/s/TESTBYMODEL1.lyricsfile.yaml"}}`))
	})
	mux.HandleFunc("/s/TESTBYMODEL1.song.json", func(w http.ResponseWriter, r *http.Request) {
		redHits.Add(1)
		_, _ = w.Write([]byte(`{"isrc":"TESTBYMODEL1","byModel":true}`))
	})
	mux.HandleFunc("/s/TESTBYMODEL1.lrc", func(w http.ResponseWriter, r *http.Request) {
		redHits.Add(1)
		_, _ = w.Write([]byte("[00:00.50] model line\n"))
	})
	mux.HandleFunc("/s/TESTBRACKET1.json", func(w http.ResponseWriter, r *http.Request) {
		redHits.Add(1)
		_, _ = w.Write([]byte(`{"isrc":"TESTBRACKET1","title":"Track E (alt)","artist":"Test Artist",` +
			`"duration":2.0,"sync":"word","page":"/s/TESTBRACKET1","files":{` +
			`"lrc":"/s/TESTBRACKET1.lrc","lyricsfile":"/s/TESTBRACKET1.lyricsfile.yaml"}}`))
	})
	mux.HandleFunc("/s/TESTBRACKET1.lrc", func(w http.ResponseWriter, r *http.Request) {
		redHits.Add(1)
		_, _ = w.Write([]byte("[00:00.50]<00:00.50>e <00:00.75>line <00:01.00>one\n[00:01.25] e line two\n"))
	})
	mux.HandleFunc("/s/TESTBRACKET1.lyricsfile.yaml", func(w http.ResponseWriter, r *http.Request) {
		redHits.Add(1)
		_, _ = w.Write([]byte(wordFile))
	})
	mux.HandleFunc("/s/TESTBRACKET1.song.json", func(w http.ResponseWriter, r *http.Request) {
		redHits.Add(1)
		_, _ = w.Write([]byte(`{"isrc":"TESTBRACKET1","byModel":null}`))
	})
	mux.HandleFunc("/s/", func(w http.ResponseWriter, r *http.Request) {
		redHits.Add(1)
		_, _ = w.Write([]byte(`{"message":"Not in the catalog."}`))
	})
	mux.HandleFunc("/eapi/", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	return ts.URL, &lrcHits, &redHits
}

func newTestLyricsProvider(base, cacheDir string) *lyricsProvider {
	return &lyricsProvider{
		log:      slog.New(slog.NewTextHandler(io.Discard, nil)),
		cacheDir: cacheDir,
		lrclib:   base + "/api/get",
		lrared:   base,
		netease:  base,
		client:   &http.Client{Timeout: lyricsProviderTimeout},
		sem:      make(chan struct{}, lyricsProviderConcurrency),
	}
}

func TestFetchWordPreference(t *testing.T) {
	base, lrcHits, redHits := startProviderMock(t)
	p := newTestLyricsProvider(base, t.TempDir())
	ctx := context.Background()

	text, file, _, src := p.fetch(ctx, "Test Artist", "Track E", "Album One", nil, 2, false)
	if text == "" || !hasLRC(text) || file != "" || src.Source != "lrclib" || src.WordSync || !src.LineSync || src.Cached {
		t.Fatalf("classic = %q, %q, %+v", text, file, src)
	}
	if redHits.Load() != 0 {
		t.Fatalf("classic asked lrc.red %d times", redHits.Load())
	}

	p.lastAt = time.Time{}
	text, file, _, src = p.fetch(ctx, "Test Artist", "Track E", "Album One", nil, 2, true)
	if text == "" || file == "" || !lyricFileHasWords(file) || src.Source != "lrc.red" || !src.WordSync || src.Cached {
		t.Fatalf("enhanced default = %q, %q, %+v", text, file, src)
	}
	if src.Ref != base+"/s/TESTWORD0001" {
		t.Errorf("enhanced ref = %q, want %q", src.Ref, base+"/s/TESTWORD0001")
	}
	if !hasLRC(text) || strings.Contains(text, "<") {
		t.Errorf("lrc word markers not stripped: %q", text)
	}
	if lrcHits.Load() != 2 || redHits.Load() != 5 {
		t.Errorf("enhanced walk hits = lrc %d red %d, want 2/5", lrcHits.Load(), redHits.Load())
	}

	pref := ctxWithLyricPref(ctx, []types.OnzokuLyricProvider{
		{Provider: "lrc.red", Enabled: true, Order: 0, Quality: "word"},
		{Provider: "lrclib", Enabled: true, Order: 1, Quality: "word"},
		{Provider: "netease", Enabled: true, Order: 2, Quality: "word"},
	})
	p2 := newTestLyricsProvider(base, t.TempDir())
	lrcBefore := lrcHits.Load()
	text, file, _, src = p2.fetch(pref, "Test Artist", "Track E", "Album One", nil, 2, true)
	if text == "" || file == "" || !lyricFileHasWords(file) || src.Source != "lrc.red" || !src.WordSync || src.Cached {
		t.Fatalf("pref = %q, %q, %+v", text, file, src)
	}
	if lrcHits.Load() != lrcBefore {
		t.Errorf("pref walk consulted LRCLIB: %d -> %d", lrcBefore, lrcHits.Load())
	}

	lrcBefore, redBefore := lrcHits.Load(), redHits.Load()
	text, file, _, src = p.fetch(ctx, "Test Artist", "Track E", "Album One", nil, 2, true)
	if !src.Cached || !src.WordSync || src.Source != "lrc.red" || file == "" || !lyricFileHasWords(file) {
		t.Fatalf("repeat = %q, %q, %+v", text, file, src)
	}
	if lrcHits.Load() != lrcBefore || redHits.Load() != redBefore {
		t.Errorf("repeat refetched: lrc %d->%d red %d->%d",
			lrcBefore, lrcHits.Load(), redBefore, redHits.Load())
	}
}

func TestFetchFirstHitWins(t *testing.T) {
	base, _, redHits := startProviderMock(t)
	p := newTestLyricsProvider(base, t.TempDir())
	ctx := context.Background()

	text, file, _, src := p.fetch(ctx, "Test Artist", "Track T", "Album One", nil, 2, false)
	if text != "[00:00.50] t line" || file != "" || src.Source != "lrclib" || src.WordSync || !src.LineSync || src.Cached {
		t.Fatalf("default = %q, %q, %+v", text, file, src)
	}
	if redHits.Load() != 0 {
		t.Errorf("red hits = %d, want 0", redHits.Load())
	}

	p2 := newTestLyricsProvider(base, t.TempDir())
	pref := ctxWithLyricPref(ctx, []types.OnzokuLyricProvider{
		{Provider: "lrc.red", Enabled: true, Order: 0, Quality: "word"},
		{Provider: "lrclib", Enabled: true, Order: 1, Quality: "word"},
		{Provider: "netease", Enabled: true, Order: 2, Quality: "word"},
	})
	text, file, _, src = p2.fetch(pref, "Test Artist", "Track T", "Album One", nil, 2, false)
	if text != "[00:00.50] t line red" || file != "" || src.Source != "lrc.red" || src.WordSync || !src.LineSync || src.Cached {
		t.Fatalf("pref = %q, %q, %+v", text, file, src)
	}
	if redHits.Load() != 4 {
		t.Errorf("red hits = %d, want 4", redHits.Load())
	}

	p3 := newTestLyricsProvider(base, t.TempDir())
	redBefore := redHits.Load()
	text, file, _, src = p3.fetch(ctx, "Test Artist", "Track T", "Album One", nil, 2, true)
	if text != "[00:00.50] t line" || file != "" || src.Source != "lrclib" || src.WordSync || !src.LineSync || src.Cached {
		t.Fatalf("enhanced no-word = %q, %q, %+v", text, file, src)
	}
	if redHits.Load() != redBefore+4 {
		t.Errorf("enhanced red hits = %d, want %d", redHits.Load(), redBefore+4)
	}
}

func TestFetchISRCFirst(t *testing.T) {
	base, _, redHits := startProviderMock(t)
	ctx := context.Background()
	pref := ctxWithLyricPref(ctx, []types.OnzokuLyricProvider{
		{Provider: "lrc.red", Enabled: true, Order: 0, Quality: "word"},
		{Provider: "lrclib", Enabled: true, Order: 1, Quality: "word"},
		{Provider: "netease", Enabled: true, Order: 2, Quality: "word"},
	})

	p := newTestLyricsProvider(base, t.TempDir())
	text, file, _, src := p.fetch(pref, "Test Artist", "Track E", "Album One",
		[]string{" testword0001 "}, 2, true)
	if text == "" || file == "" || !lyricFileHasWords(file) || src.Source != "lrc.red" || !src.WordSync || src.Cached {
		t.Fatalf("direct = %q, %q, %+v", text, file, src)
	}
	if src.Ref != base+"/s/TESTWORD0001" {
		t.Errorf("direct ref = %q, want %q", src.Ref, base+"/s/TESTWORD0001")
	}
	if redHits.Load() != 4 {
		t.Errorf("direct red hits = %d, want 4 (no search)", redHits.Load())
	}

	p2 := newTestLyricsProvider(base, t.TempDir())
	text, file, _, src = p2.fetch(pref, "Test Artist", "Track E", "Album One",
		[]string{"TESTLINE0001", "short", "BAD ISRC!"}, 2, true)
	if text == "" || file == "" || !lyricFileHasWords(file) || src.Source != "lrc.red" || !src.WordSync || src.Cached {
		t.Fatalf("fallback = %q, %q, %+v", text, file, src)
	}
	if redHits.Load() != 11 {
		t.Errorf("fallback red hits = %d, want 11", redHits.Load())
	}

	p3 := newTestLyricsProvider(base, t.TempDir())
	text, file, _, src = p3.fetch(pref, "Test Artist", "Track E", "Album One",
		[]string{"USX120000001"}, 2, true)
	if text == "" || file == "" || !lyricFileHasWords(file) || src.Source != "lrc.red" || !src.WordSync || src.Cached {
		t.Fatalf("catalog = %q, %q, %+v", text, file, src)
	}
	if redHits.Load() != 17 {
		t.Errorf("catalog red hits = %d, want 17", redHits.Load())
	}

	p4 := newTestLyricsProvider(base, t.TempDir())
	text, file, _, src = p4.fetch(pref, "Test Artist", "Track E [alt]", "Album One",
		[]string{"TESTBRACKET1"}, 2, true)
	if text == "" || file == "" || !lyricFileHasWords(file) || src.Source != "lrc.red" || !src.WordSync || src.Cached {
		t.Fatalf("bracket = %q, %q, %+v", text, file, src)
	}
	if src.Ref != base+"/s/TESTBRACKET1" {
		t.Errorf("bracket ref = %q, want %q", src.Ref, base+"/s/TESTBRACKET1")
	}
	if redHits.Load() != 21 {
		t.Errorf("bracket red hits = %d, want 21", redHits.Load())
	}
}

func TestNeteaseYRCAndTrashStripping(t *testing.T) {
	decryptParams := func(t *testing.T, r *http.Request) (string, map[string]any) {
		t.Helper()
		if err := r.ParseForm(); err != nil {
			t.Fatalf("ParseForm: %v", err)
		}
		rawHex := r.Form.Get("params")
		cipherBytes, err := hex.DecodeString(rawHex)
		if err != nil {
			t.Fatalf("hex params: %v", err)
		}
		plain, err := eapiDecrypt(cipherBytes)
		if err != nil {
			t.Fatalf("eapiDecrypt: %v", err)
		}
		parts := strings.Split(string(plain), "-36cd479b6b5-")
		if len(parts) != 3 {
			t.Fatalf("unexpected EAPI plaintext parts: %q", string(plain))
		}
		var body map[string]any
		if err := json.Unmarshal([]byte(parts[1]), &body); err != nil {
			t.Fatalf("json payload: %v", err)
		}
		return parts[0], body
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/api/get", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNotFound) })
	mux.HandleFunc("/s/", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"message":"Not in the catalog."}`))
	})
	mux.HandleFunc("/search/track", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`[]`))
	})
	mux.HandleFunc("/eapi/cloudsearch/pc", func(w http.ResponseWriter, r *http.Request) {
		signPath, body := decryptParams(t, r)
		if signPath != "/api/cloudsearch/pc" {
			t.Errorf("search sign path = %q", signPath)
		}
		q, _ := body["s"].(string)
		switch {
		case strings.Contains(q, "Blue Flower"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 200,
				"result": map[string]any{
					"songs": []map[string]any{
						{"id": 1001, "name": "Blue Flower", "ar": []map[string]string{{"name": "Wrong Artist"}}, "dt": 210000},
						{"id": 185809, "name": "Blue Flower", "ar": []map[string]string{{"name": "Jay Chou"}}, "dt": 238000},
					},
				},
			})
		case strings.Contains(q, "Line Track"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 200,
				"result": map[string]any{
					"songs": []map[string]any{
						{"id": 2002, "name": "Line Track", "ar": []map[string]string{{"name": "Tester"}}, "dt": 180000},
					},
				},
			})
		case strings.Contains(q, "Pure Track"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 200,
				"result": map[string]any{
					"songs": []map[string]any{
						{"id": 3003, "name": "Pure Track", "ar": []map[string]string{{"name": "Tester"}}, "dt": 120000},
					},
				},
			})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 200, "result": map[string]any{"songs": []any{}}})
		}
	})
	mux.HandleFunc("/eapi/song/lyric/v1", func(w http.ResponseWriter, r *http.Request) {
		signPath, body := decryptParams(t, r)
		if signPath != "/api/song/lyric/v1" {
			t.Errorf("lyric sign path = %q", signPath)
		}
		idFloat, _ := body["id"].(float64)
		switch int64(idFloat) {
		case 185809:
			yrc := strings.Join([]string{
				`{"t":0,"c":[{"tx":"作词 : "},{"tx":"方文山","or":"orpheus://nm/artist/1"}]}`,
				`{"t":1000,"c":[{"tx":"作曲 : "},{"tx":"周杰伦"}]}`,
				`[0,400](0,200,0)编曲：林迈可`,
				`[500,300](500,300,0)Blue Flower - Jay Chou`,
				`[12450,3500](12450,400,0)素(12850,500,0)胚(13350,600,0)勾勒`,
				`[16000,2000](16000,800,0)Lyrics: (16800,1200,0)kept mid-song`,
			}, "\n")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 200,
				"yrc":  map[string]string{"lyric": yrc},
				"lrc":  map[string]string{"lyric": "[00:12.45] fallback"},
			})
		case 2002:
			lrc := strings.Join([]string{
				`[by:UploaderName]`,
				`{"t":0,"c":[{"tx":"制作人 : 测试"}]}`,
				`[00:00.00] 作词 : Alice`,
				`[00:01.00] Composer: Bob`,
				`[00:10.50] First sung line`,
				`[00:15.00] Second sung line`,
			}, "\n")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 200,
				"lrc":  map[string]string{"lyric": lrc},
			})
		case 3003:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code":      200,
				"pureMusic": true,
				"lrc":       map[string]string{"lyric": "[00:00.00] 纯音乐，请欣赏\n"},
			})
		}
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()

	ctx := context.Background()
	p := newTestLyricsProvider(ts.URL, t.TempDir())

	text, file, _, src := p.fetch(ctx, "Jay Chou", "Blue Flower", "", nil, 238, true)
	if !src.WordSync || !src.LineSync || src.Source != "netease" {
		t.Fatalf("yrc src = %+v, text=%q", src, text)
	}
	if src.Ref != "https://music.163.com/#/song?id=185809" {
		t.Errorf("yrc ref = %q", src.Ref)
	}
	if strings.Contains(text, "作词") || strings.Contains(text, "编曲") || strings.Contains(text, "Jay Chou") || strings.Contains(text, "orpheus") {
		t.Errorf("trash survived into LRC text: %q", text)
	}
	if !strings.Contains(text, "素胚勾勒") || !strings.Contains(text, "Lyrics: kept mid-song") {
		t.Errorf("missing real lines in text: %q", text)
	}
	lf, err := parseLyricFile(file)
	if err != nil || len(lf.Lines) != 2 || len(lf.Lines[0].Words) != 3 {
		t.Fatalf("parsed lyricsfile = %+v, err=%v", lf, err)
	}
	if lf.Lines[0].Words[0].Start != 12450 || lf.Lines[0].Words[0].Value != "素" {
		t.Errorf("first word = %+v", lf.Lines[0].Words[0])
	}

	p.lastAt = time.Time{}
	migrated := normalizeLyricPrefs(`[{"provider":"qq","enabled":true,"order":0}]`)
	if len(migrated) != 9 || migrated[0].Provider != "netease" || migrated[0].Quality != "word" || !migrated[0].Enabled || migrated[1].Provider != "embedded" || migrated[1].Quality != "line" {
		t.Fatalf("legacy qq pref migration = %+v", migrated)
	}
	text, file, _, src = p.fetch(ctx, "Tester", "Line Track", "", nil, 180, true)
	if src.Source != "netease" || src.WordSync || !src.LineSync || file != "" {
		t.Fatalf("lrc fallback = src=%+v file=%q", src, file)
	}
	if strings.Contains(text, "UploaderName") || strings.Contains(text, "Alice") || strings.Contains(text, "Bob") || strings.Contains(text, "制作人") {
		t.Errorf("trash survived into LRC fallback: %q", text)
	}
	if !strings.Contains(text, "[00:10.50] First sung line") || !strings.Contains(text, "[00:15.00] Second sung line") {
		t.Errorf("missing real LRC lines: %q", text)
	}

	p.lastAt = time.Time{}
	text, _, _, _ = p.fetch(ctx, "Tester", "Pure Track", "", nil, 120, true)
	if text != "" {
		t.Errorf("pure instrumental returned unexpected text: %q", text)
	}
}

func TestTtmlTimeMs(t *testing.T) {
	cases := []struct {
		in   string
		want int
		ok   bool
	}{
		{"18.039", 18039, true},
		{"0.500", 500, true},
		{"1:26.611", 86611, true},
		{"4:12.069", 252069, true},
		{"0:00", 0, true},
		{"9.9", 9900, true},
		{"", 0, false},
		{"1:2:3:4", 0, false},
		{"1:x.001", 0, false},
		{"-1.000", 0, false},
	}
	for _, c := range cases {
		got, ok := ttmlTimeMs(c.in)
		if ok != c.ok || (ok && got != c.want) {
			t.Errorf("ttmlTimeMs(%q) = %d, %v; want %d, %v", c.in, got, ok, c.want, c.ok)
		}
	}
}

func TestParseTtmlInheritance(t *testing.T) {
	const doc = `<tt xmlns="http://www.w3.org/ns/ttml"
     xmlns:ttm="http://www.w3.org/ns/ttml#metadata">
  <head><metadata>
    <ttm:agent type="person" xml:id="a1"/>
    <ttm:agent type="person" xml:id="a2"/>
  </metadata></head>
  <body ttm:agent="a1">
    <p begin="0.100">inherited body agent</p>
    <p begin="0.500" ttm:agent="a2"><span begin="0.600">word</span></p>
    <div begin="1.000" ttm:agent="a2">
      <p begin="1.100"><span ttm:role="x-bg"><span begin="1.200">ooh</span></span></p>
      <p begin="1.500"><span ttm:role="x-bg" begin="1.600">no timed children</span></p>
      <p begin="2.000"><span ttm:role="x-bg"><span begin="2.000">collision</span></span></p>
    </div>
  </body>
</tt>`
	d := parseTtml(doc)
	if d == nil {
		t.Fatal("parseTtml = nil; want parsed")
	}
	if len(d.AgentOrder) != 2 || d.AgentOrder[0] != "a1" || d.AgentOrder[1] != "a2" {
		t.Fatalf("AgentOrder = %v; want [a1 a2]", d.AgentOrder)
	}
	want := map[int]ttmlLineRef{
		100:  {Agent: "a1"},
		500:  {Agent: "a2"},
		1100: {Agent: "a2"},
		1200: {Agent: "a2", Bg: true},
		1500: {Agent: "a2"},
		1600: {Agent: "a2", Bg: true},
		2000: {Agent: "a2"},
	}
	if len(d.ByStart) != len(want) {
		t.Fatalf("len(ByStart) = %d; want %d (%v)", len(d.ByStart), len(want), d.ByStart)
	}
	for k, v := range want {
		if got := d.ByStart[k]; got != v {
			t.Errorf("ByStart[%d] = %+v; want %+v", k, got, v)
		}
	}
	if parseTtml(`<tt x="unterminated`) != nil {
		t.Errorf("parseTtml(malformed) = non-nil; want nil")
	}
}

func TestParseTtmlFamilyTies(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "family-ties.ttml"))
	if err != nil {
		t.Fatal(err)
	}
	d := parseTtml(string(raw))
	if d == nil {
		t.Fatal("parseTtml(family ties) = nil")
	}
	if len(d.AgentOrder) != 2 || d.AgentOrder[0] != "v1" || d.AgentOrder[1] != "v2" {
		t.Fatalf("AgentOrder = %v; want [v1 v2]", d.AgentOrder)
	}
	if len(d.ByStart) != 91 {
		t.Fatalf("len(ByStart) = %d; want 91", len(d.ByStart))
	}
	bgs := 0
	for _, r := range d.ByStart {
		if r.Bg {
			bgs++
		}
	}
	if bgs != 7 {
		t.Fatalf("bg entries = %d; want 7", bgs)
	}
	cases := map[int]ttmlLineRef{
		18039:  {Agent: "v1"},
		18546:  {Agent: "v1", Bg: true},
		20651:  {Agent: "v1"},
		70272:  {Agent: "v1", Bg: true},
		140748: {Agent: "v2"},
		227325: {Agent: "v2", Bg: true},
		234525: {Agent: "v2", Bg: true},
	}
	for k, v := range cases {
		if got := d.ByStart[k]; got != v {
			t.Errorf("ByStart[%d] = %+v; want %+v", k, got, v)
		}
	}
}

func TestStructuredLyricsFromLyricFileAgents(t *testing.T) {
	lyricFile, err := os.ReadFile(filepath.Join("testdata", "family-ties.lyricsfile.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	ttml, err := os.ReadFile(filepath.Join("testdata", "family-ties.ttml"))
	if err != nil {
		t.Fatal(err)
	}
	lf, err := parseLyricFile(string(lyricFile))
	if err != nil || len(lf.Lines) != 91 {
		t.Fatalf("lyricsfile: %v, %d lines; want 91", err, len(lf.Lines))
	}
	track := &db.TrackModel{Artist: "Baby Keem, Kendrick Lamar", Title: "family ties"}
	sl := structuredLyricsFromLyricFile(track, lf, string(ttml))

	if len(sl.Line) != 91 || len(sl.CueLine) != 91 {
		t.Fatalf("lines=%d cueLines=%d; want 91/91", len(sl.Line), len(sl.CueLine))
	}
	if len(sl.Agents) != 2 || sl.Agents[0].ID != "v1" || sl.Agents[0].Role != "main" ||
		sl.Agents[1].ID != "v2" || sl.Agents[1].Role != "voice" {
		t.Fatalf("Agents = %+v; want v1/main, v2/voice", sl.Agents)
	}
	if sl.CueLine[0].AgentID != "v1" || sl.CueLine[0].Role != "" {
		t.Errorf("cueLine 0 = %q/%q; want v1, no role", sl.CueLine[0].AgentID, sl.CueLine[0].Role)
	}
	if sl.CueLine[1].AgentID != "v1" || sl.CueLine[1].Role != "bg" {
		t.Errorf("cueLine 1 = %q/%q; want v1/bg", sl.CueLine[1].AgentID, sl.CueLine[1].Role)
	}
	firstV2 := -1
	for i, cl := range sl.CueLine {
		if cl.AgentID == "v2" {
			firstV2 = i
			break
		}
	}
	if firstV2 < 0 {
		t.Fatal("no v2 cueLine")
	}
	if got := sl.CueLine[firstV2].Start; got != 140748 {
		t.Errorf("first v2 cueLine start = %d; want 140748", got)
	}
	for i := 0; i < firstV2; i++ {
		if sl.CueLine[i].AgentID != "v1" {
			t.Fatalf("cueLine %d = %q; want v1 (before the hand-off)", i, sl.CueLine[i].AgentID)
		}
	}
	bgs := 0
	for _, cl := range sl.CueLine {
		if cl.Role == "bg" {
			bgs++
		}
	}
	if bgs != 7 {
		t.Errorf("bg cueLines = %d; want 7", bgs)
	}
	if sl.Line[0].End == nil || *sl.Line[0].End != 20642 {
		t.Errorf("line 0 end = %v; want 20642", sl.Line[0].End)
	}
}

func TestStructuredLyricsFromLyricFileDeclarationOrder(t *testing.T) {
	const lfYAML = `version: '1.0'
metadata:
  language: en
lines:
- text: guest intro line
  start_ms: 2803
  end_ms: 4259
  words:
  - text: 'guest '
    start_ms: 2803
  - text: 'intro'
    start_ms: 3500
- text: main verse line
  start_ms: 7675
  end_ms: 10183
  words:
  - text: 'main '
    start_ms: 7675
  - text: 'verse'
    start_ms: 9000
`
	const ttml = `<tt xmlns="http://www.w3.org/ns/ttml"
     xmlns:ttm="http://www.w3.org/ns/ttml#metadata">
  <head><metadata>
    <ttm:agent type="person" xml:id="v1"/>
    <ttm:agent type="person" xml:id="v2"/>
  </metadata></head>
  <body>
    <p begin="2.803" ttm:agent="v2">guest intro line</p>
    <p begin="7.675" ttm:agent="v1">main verse line</p>
  </body>
</tt>`
	lf, err := parseLyricFile(lfYAML)
	if err != nil || len(lf.Lines) != 2 {
		t.Fatalf("lyricsfile: %v, %d lines", err, len(lf.Lines))
	}
	sl := structuredLyricsFromLyricFile(&db.TrackModel{Artist: "A", Title: "B"}, lf, ttml)
	if len(sl.Agents) != 2 || sl.Agents[0].ID != "v1" || sl.Agents[0].Role != "main" ||
		sl.Agents[1].ID != "v2" || sl.Agents[1].Role != "voice" {
		t.Fatalf("Agents = %+v; want v1/main, v2/voice despite v2 singing first", sl.Agents)
	}
	if sl.CueLine[0].AgentID != "v2" || sl.CueLine[1].AgentID != "v1" {
		t.Errorf("cueLine agentIds = %q, %q; want v2, v1", sl.CueLine[0].AgentID, sl.CueLine[1].AgentID)
	}
}

func TestStructuredLyricsFromLyricFileSolo(t *testing.T) {
	const lfYAML = `version: '1.0'
metadata:
  language: en
lines:
- text: solo line
  start_ms: 1000
  end_ms: 2000
  words:
  - text: 'solo '
    start_ms: 1000
  - text: 'line'
    start_ms: 1500
`
	const ttml = `<tt xmlns="http://www.w3.org/ns/ttml"
     xmlns:ttm="http://www.w3.org/ns/ttml#metadata">
  <head><metadata><ttm:agent type="person" xml:id="v1"/></metadata></head>
  <body ttm:agent="v1"><p begin="1.000">solo line</p></body>
</tt>`
	lf, err := parseLyricFile(lfYAML)
	if err != nil || len(lf.Lines) != 1 {
		t.Fatalf("lyricsfile: %v, %d lines", err, len(lf.Lines))
	}
	sl := structuredLyricsFromLyricFile(&db.TrackModel{Artist: "A", Title: "B"}, lf, ttml)
	if len(sl.Agents) != 0 {
		t.Errorf("solo Agents = %+v; want none", sl.Agents)
	}
	if sl.CueLine[0].AgentID != "" || sl.CueLine[0].Role != "" {
		t.Errorf("solo cueLine 0 agentId/role = %q/%q; want none", sl.CueLine[0].AgentID, sl.CueLine[0].Role)
	}
}

func TestCacheEnvelopeTTML(t *testing.T) {
	const ttml = `<tt xmlns="http://www.w3.org/ns/ttml"></tt>`
	const lf = "lines:\n- text: 'w '\n  start_ms: 1\n  words:\n  - text: 'w '\n    start_ms: 1\n"
	env := cacheEnvelope{Text: "x", LyricFile: lf, TTML: ttml, Source: "lrc.red", Words: true, Link: "L"}
	out, _ := json.Marshal(env)
	env2, ok := decodeCache(out)
	if !ok {
		t.Fatal("decodeCache = false")
	}
	if env2.TTML != ttml || env2.Source != "lrc.red" || !env2.Words {
		t.Errorf("round trip = %+v; want ttml + provenance kept", env2)
	}
	legacy := []byte(`{"text":"old"}`)
	env3, ok := decodeCache(legacy)
	if !ok || env3.TTML != "" || env3.Text != "old" {
		t.Errorf("legacy = %+v, %v; want ttml kept blank", env3, ok)
	}
}

func TestLiveTraceBypassesCacheAndQueriesAllProviders(t *testing.T) {
	base, lrcHits, redHits := startProviderMock(t)
	cacheDir := t.TempDir()
	p := newTestLyricsProvider(base, cacheDir)

	ctx := ctxWithLyricPref(context.Background(), []types.OnzokuLyricProvider{
		{Provider: "lrc.red", Enabled: true, Order: 0, Quality: "word"},
		{Provider: "lrclib", Enabled: true, Order: 1, Quality: "word"},
		{Provider: "netease", Enabled: false, Order: 2, Quality: "word"},
	})

	// Prime disk cache with a word-synced hit from lrc.red.
	_, _, _, first := p.fetch(ctx, "Test Artist", "Track E", "Album One", nil, 2, true)
	if first.Source != "lrc.red" || !first.WordSync {
		t.Fatalf("prime = %+v", first)
	}

	// Normal fetch uses disk cache and hits neither provider.
	lrcBefore, redBefore := lrcHits.Load(), redHits.Load()
	_, _, _, cached := p.fetch(ctx, "Test Artist", "Track E", "Album One", nil, 2, true)
	if !cached.Cached || lrcHits.Load() != lrcBefore || redHits.Load() != redBefore {
		t.Fatalf("expected disk cache hit; cached=%v lrc=%d->%d red=%d->%d",
			cached.Cached, lrcBefore, lrcHits.Load(), redBefore, redHits.Load())
	}

	// Live trace bypasses cache AND queries every provider even after an early word winner.
	liveCtx := ctxWithLyricTrace(ctx, lyricTraceOptions{SkipCache: true, AllProviders: true})
	_, _, _, traced := p.fetch(liveCtx, "Test Artist", "Track E", "Album One", nil, 2, true)
	if traced.Cached {
		t.Fatalf("expected Cached=false on live trace, got true")
	}
	if traced.Source != "lrc.red" {
		t.Fatalf("winner = %q, want lrc.red", traced.Source)
	}
	if lrcHits.Load() == lrcBefore || redHits.Load() == redBefore {
		t.Fatalf("expected live calls to lrclib & lrc.red: lrc=%d->%d red=%d->%d",
			lrcBefore, lrcHits.Load(), redBefore, redHits.Load())
	}
	var cacheStep, lrcStep, neteaseStep *providerStep
	for i := range traced.Steps {
		s := &traced.Steps[i]
		switch s.Provider {
		case "cache":
			cacheStep = s
		case "lrclib":
			lrcStep = s
		case "netease":
			neteaseStep = s
		}
	}
	if cacheStep == nil || cacheStep.Consulted || cacheStep.Detail != "bypassed (live trace)" {
		t.Fatalf("cache step = %+v", cacheStep)
	}
	if lrcStep == nil || !lrcStep.Consulted || lrcStep.Outcome != "hit" {
		t.Fatalf("lrclib step = %+v; expected live hit despite earlier winner", lrcStep)
	}
	if neteaseStep == nil || !neteaseStep.Consulted {
		t.Fatalf("netease step = %+v; expected live check even when disabled in prefs", neteaseStep)
	}
}

func TestEnhancedIgnoresNonWordCache(t *testing.T) {
	base, _, _ := startProviderMock(t)
	cacheDir := t.TempDir()
	ctx := context.Background()

	// Seed disk cache with a classic (line-only, non-word) entry from a classic fetch.
	classic := newTestLyricsProvider(base, cacheDir)
	_, _, _, csrc := classic.fetch(ctx, "Test Artist", "Track E", "Album One", nil, 2, false)
	if csrc.Source != "lrclib" || csrc.WordSync {
		t.Fatalf("seed classic = %+v", csrc)
	}

	// On an enhanced request where providers are unavailable, the non-word cache entry
	// is skipped initially (so enhanced providers are attempted) and then used as a
	// fallback rather than returning empty or overwriting the valid cache with a miss marker.
	deadMux := http.NewServeMux()
	deadSrv := httptest.NewServer(deadMux)
	defer deadSrv.Close()
	dead := newTestLyricsProvider(deadSrv.URL, cacheDir)
	text, _, _, esrc := dead.fetch(ctx, "Test Artist", "Track E", "Album One", nil, 2, true)
	if text == "" || !esrc.Cached || esrc.WordSync {
		t.Fatalf("expected non-word cache fallback on enhanced miss, got text=%q src=%+v", text, esrc)
	}
	if len(esrc.Steps) == 0 || esrc.Steps[0].Provider != "cache" || esrc.Steps[0].Detail != "ignored non-word cache (enhanced request)" {
		t.Fatalf("cache step = %+v", esrc.Steps)
	}
}

func TestEmbeddedLyricPreferenceOrderAndDisable(t *testing.T) {
	srv := newTestServer(t)
	base, _, _ := startProviderMock(t)
	srv.lyricProv = newTestLyricsProvider(base, t.TempDir())

	// Default prefs expose all 9 (provider, sync-tier) entries cleanly.
	defs := defaultLyricPrefs()
	if len(defs) != 9 || defs[0].Provider != "lrclib" || defs[0].Quality != "word" || defs[3].Provider != "embedded" || defs[3].Quality != "line" || defs[7].Quality != "plain" {
		t.Fatalf("defaultLyricPrefs = %+v", defs)
	}
	// Legacy stored prefs missing embedded keep existing order behind prepended embedded line/plain tiers.
	up := normalizeLyricPrefs(`[{"provider":"lrc.red","enabled":true,"order":0}]`)
	if len(up) != 9 || up[0].Provider != "lrc.red" || up[0].Quality != "word" || up[1].Provider != "embedded" || up[1].Quality != "line" {
		t.Fatalf("normalizeLyricPrefs upgrade = %+v", up)
	}

	track := &db.TrackModel{
		Artist:   "Test Artist",
		Title:    "Track F",
		Album:    "Album One",
		Duration: 2,
		Path:     "/music/track-f.flac",
		Lyrics:   []byte(`[{"text":"[00:00.00]embedded line one","source":"embedded"}]`),
	}

	// Default order: embedded:line runs before lrclib:line and wins when no word sync exists.
	ctxDef := ctxWithLyricPref(context.Background(), defaultLyricPrefs())
	text, _, _, src := srv.resolveLyrics(ctxDef, track.Artist, track.Title, track.Album, track, true, false)
	if !strings.HasPrefix(src.Source, "stored:") || !strings.Contains(text, "embedded line one") {
		t.Fatalf("default order: text=%q src=%+v; want stored embedded", text, src)
	}

	// Moving lrclib:line ahead of embedded:line lets lrclib line hit beat stored embedded.
	srv.lyricProv.mu.Lock()
	srv.lyricProv.lastAt = time.Time{}
	srv.lyricProv.mu.Unlock()
	provFirst := []types.OnzokuLyricProvider{
		{Provider: "lrclib", Enabled: true, Order: 0, Quality: "line"},
		{Provider: "embedded", Enabled: true, Order: 1, Quality: "line"},
		{Provider: "lrc.red", Enabled: true, Order: 2, Quality: "word"},
		{Provider: "lrclib", Enabled: true, Order: 3, Quality: "word"},
		{Provider: "netease", Enabled: true, Order: 4, Quality: "word"},
		{Provider: "lrc.red", Enabled: true, Order: 5, Quality: "line"},
		{Provider: "netease", Enabled: true, Order: 6, Quality: "line"},
		{Provider: "embedded", Enabled: true, Order: 7, Quality: "plain"},
		{Provider: "lrclib", Enabled: true, Order: 8, Quality: "plain"},
	}
	text2, _, _, src2 := srv.resolveLyrics(ctxWithLyricPref(context.Background(), provFirst), track.Artist, track.Title, track.Album, track, true, false)
	if src2.Source != "lrclib" || !strings.Contains(text2, "e line one") {
		t.Fatalf("lrclib:line before embedded:line: text=%q src=%+v; want lrclib", text2, src2)
	}

	// Moving lrclib:line ahead of lrc.red:word lets line-synced LRCLIB beat word-synced lrc.red even on enhanced=true.
	srv.lyricProv.mu.Lock()
	srv.lyricProv.lastAt = time.Time{}
	srv.lyricProv.mu.Unlock()
	wordTrack := &db.TrackModel{Artist: "Test Artist", Title: "Track E", Album: "Album One", Duration: 2}
	textW, fileW, _, srcW := srv.resolveLyrics(ctxWithLyricPref(context.Background(), provFirst), wordTrack.Artist, wordTrack.Title, wordTrack.Album, wordTrack, true, false)
	if srcW.Source != "lrclib" || srcW.WordSync || fileW != "" || !strings.Contains(textW, "e line one") {
		t.Fatalf("lrclib:line ahead of lrc.red:word: text=%q file=%q src=%+v; want lrclib line-only", textW, fileW, srcW)
	}

	// Disabling all tiers omits both stored and network lyrics.
	srv.lyricProv.mu.Lock()
	srv.lyricProv.lastAt = time.Time{}
	srv.lyricProv.mu.Unlock()
	var disabled []types.OnzokuLyricProvider
	for _, r := range defaultLyricPrefs() {
		r.Enabled = false
		disabled = append(disabled, r)
	}
	text3, _, _, src3 := srv.resolveLyrics(ctxWithLyricPref(context.Background(), disabled), track.Artist, track.Title, track.Album, track, false, false)
	if text3 != "" || src3.Source != "none" {
		t.Fatalf("all disabled: text=%q src=%+v; want empty/none", text3, src3)
	}
}

func TestLyricsPacedConcurrencyPrefersProviders(t *testing.T) {
	base, _, _ := startProviderMock(t)
	srv := newTestServer(t)
	srv.lyricProv = newTestLyricsProvider(base, t.TempDir())

	// Even when tracks carry embedded lyrics, two concurrent enhanced requests
	// pace cleanly via acquirePaced instead of dropping to stored embedded tags.
	t1 := &db.TrackModel{
		Artist:   "Test Artist",
		Title:    "Track E",
		Album:    "Album One",
		Duration: 2,
		Path:     "/music/e1.flac",
		Lyrics:   []byte(`[{"text":"[00:00.00]embedded fallback 1","source":"embedded"}]`),
	}
	t2 := &db.TrackModel{
		Artist:   "Test Artist",
		Title:    "Track E",
		Album:    "Album Two",
		Duration: 2,
		Path:     "/music/e2.flac",
		Lyrics:   []byte(`[{"text":"[00:00.00]embedded fallback 2","source":"embedded"}]`),
	}

	ctx := ctxWithLyricPref(context.Background(), defaultLyricPrefs())
	results := make(chan lyricsSource, 2)
	go func() {
		_, _, _, s1 := srv.resolveLyrics(ctx, t1.Artist, t1.Title, t1.Album, t1, true, false)
		results <- s1
	}()
	go func() {
		_, _, _, s2 := srv.resolveLyrics(ctx, t2.Artist, t2.Title, t2.Album, t2, true, false)
		results <- s2
	}()

	for i := 0; i < 2; i++ {
		s := <-results
		if !s.WordSync || strings.HasPrefix(s.Source, "stored:") {
			t.Fatalf("concurrent request %d dropped to non-word/stored: %+v", i, s)
		}
	}
}

func TestLyricProvidersAllowByModelAPI(t *testing.T) {
	srv := newTestServer(t)
	h := srv.Router()

	doJSON := func(path string) (string, *types.OnzokuLyricProviders) {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, path+"&u=alice&p=wonderland&v=1.16.1&c=test&f=json", nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s status = %d body=%s", path, rec.Code, rec.Body.String())
		}
		var env struct {
			Subsonic struct {
				Status               string                      `json:"status"`
				OnzokuLyricProviders *types.OnzokuLyricProviders `json:"onzokuLyricProviders"`
			} `json:"subsonic-response"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
			t.Fatalf("decode %s: %v body=%s", path, err, rec.Body.String())
		}
		return env.Subsonic.Status, env.Subsonic.OnzokuLyricProviders
	}

	// Default is allowByModel=false (and serialized explicitly in JSON).
	status, lp := doJSON("/rest/getLyricProviders.view?x=1")
	if status != "ok" || lp == nil || lp.AllowByModel {
		t.Fatalf("default getLyricProviders = %q, %+v; want ok with allowByModel=false", status, lp)
	}

	// XML response includes allowByModel="false".
	xmlReq := httptest.NewRequest(http.MethodGet, "/rest/getLyricProviders.view?u=alice&p=wonderland&v=1.16.1&c=test", nil)
	xmlRec := httptest.NewRecorder()
	h.ServeHTTP(xmlRec, xmlReq)
	if !strings.Contains(xmlRec.Body.String(), `allowByModel="false"`) {
		t.Fatalf("xml default missing allowByModel=\"false\": %s", xmlRec.Body.String())
	}

	// Enable allowByModel via setLyricProviders.
	status, lp = doJSON("/rest/setLyricProviders.view?providers=lrc.red:word,lrclib:line&allowByModel=true")
	if status != "ok" || lp == nil || !lp.AllowByModel {
		t.Fatalf("set allowByModel=true = %q, %+v; want ok with allowByModel=true", status, lp)
	}

	// Read back via getLyricProviders.
	status, lp = doJSON("/rest/getLyricProviders.view?x=1")
	if status != "ok" || lp == nil || !lp.AllowByModel {
		t.Fatalf("get after set true = %q, %+v; want ok with allowByModel=true", status, lp)
	}

	// Omitting allowByModel on setLyricProviders preserves true.
	status, lp = doJSON("/rest/setLyricProviders.view?providers=lrclib:word,lrc.red:word")
	if status != "ok" || lp == nil || !lp.AllowByModel {
		t.Fatalf("set omitting allowByModel = %q, %+v; want preserved allowByModel=true", status, lp)
	}

	// Updating allowByModel=false (even without providers) persists false.
	status, lp = doJSON("/rest/setLyricProviders.view?allowByModel=false")
	if status != "ok" || lp == nil || lp.AllowByModel {
		t.Fatalf("set allowByModel=false = %q, %+v; want ok with allowByModel=false", status, lp)
	}
	status, lp = doJSON("/rest/getLyricProviders.view?x=1")
	if status != "ok" || lp == nil || lp.AllowByModel {
		t.Fatalf("get after set false = %q, %+v; want ok with allowByModel=false", status, lp)
	}

	// Invalid allowByModel value returns failed status.
	status, _ = doJSON("/rest/setLyricProviders.view?allowByModel=maybe")
	if status != "failed" {
		t.Fatalf("invalid allowByModel status = %q; want failed", status)
	}
}

func TestLRcRedByModelToggle(t *testing.T) {
	var songJSONHits atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("/api/get", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	})
	mux.HandleFunc("/search.json", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"hits":[{"isrc":"TESTBYMODEL1","title":"Model Track","artist":"Model Artist","duration":2.0}],"next":null}`))
	})
	mux.HandleFunc("/s/TESTBYMODEL1.json", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"isrc":"TESTBYMODEL1","title":"Model Track","artist":"Model Artist","duration":2.0,"sync":"line","page":"/s/TESTBYMODEL1","files":{"lrc":"/s/TESTBYMODEL1.lrc"}}`))
	})
	mux.HandleFunc("/s/TESTBYMODEL1.song.json", func(w http.ResponseWriter, r *http.Request) {
		songJSONHits.Add(1)
		_, _ = w.Write([]byte(`{"isrc":"TESTBYMODEL1","byModel":true}`))
	})
	mux.HandleFunc("/s/TESTBYMODEL1.lrc", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("[00:00.50] model line\n"))
	})
	mux.HandleFunc("/eapi/", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)

	pref := []types.OnzokuLyricProvider{
		{Provider: "lrc.red", Enabled: true, Order: 0, Quality: "line"},
	}

	// Default (allowByModel=false): lrcredByModel is consulted and byModel record is rejected.
	p1 := newTestLyricsProvider(ts.URL, t.TempDir())
	ctxOff := ctxWithLyricPref(context.Background(), pref)
	text, _, _, src := p1.fetch(ctxOff, "Model Artist", "Model Track", "Model Album", []string{"TESTBYMODEL1"}, 2, false)
	if text != "" || src.Source != "" {
		t.Fatalf("allowByModel=false: got text=%q src=%+v; want rejected empty", text, src)
	}
	if songJSONHits.Load() == 0 {
		t.Fatalf("allowByModel=false: expected .song.json check to run")
	}

	// Opt-in (allowByModel=true): lrcredByModel check is skipped and byModel record is accepted.
	hitsBefore := songJSONHits.Load()
	p2 := newTestLyricsProvider(ts.URL, t.TempDir())
	ctxOn := ctxWithLyricAllowByModel(ctxWithLyricPref(context.Background(), pref), true)
	text, _, _, src = p2.fetch(ctxOn, "Model Artist", "Model Track", "Model Album", []string{"TESTBYMODEL1"}, 2, false)
	if !strings.Contains(text, "model line") || src.Source != "lrc.red" {
		t.Fatalf("allowByModel=true: got text=%q src=%+v; want lrc.red model line", text, src)
	}
	if songJSONHits.Load() != hitsBefore {
		t.Fatalf("allowByModel=true: expected .song.json to be skipped, hits %d -> %d", hitsBefore, songJSONHits.Load())
	}

	// End-to-end via Server.resolveLyrics + per-user preference with shared cacheDir.
	srv := newTestServer(t)
	srv.lyricProv = newTestLyricsProvider(ts.URL, t.TempDir())
	alice, err := srv.store.Users.GetUserByUsername(context.Background(), "alice")
	if err != nil || alice == nil {
		t.Fatalf("GetUserByUsername alice: %v", err)
	}
	userCtx := subsonic.NewContext(context.Background(), &types.User{ID: alice.ID, Username: alice.UserName}, nil)
	track := &db.TrackModel{
		Artist:   "Model Artist",
		Title:    "Model Track",
		Album:    "Model Album",
		Duration: 2,
		ISRCJSON: []string{"TESTBYMODEL1"},
	}

	// Default user pref (allowByModel=false) -> rejected.
	text, _, _, src = srv.resolveLyrics(userCtx, track.Artist, track.Title, track.Album, track, false, false)
	if text != "" || src.Source != "none" {
		t.Fatalf("user default allowByModel=false: text=%q src=%+v; want empty/none", text, src)
	}

	// Enable for user -> accepted (not blocked by cached miss from allowByModel=false).
	if err := srv.setUserAllowByModel(context.Background(), alice.ID, true); err != nil {
		t.Fatalf("setUserAllowByModel true: %v", err)
	}
	srv.lyricProv.mu.Lock()
	srv.lyricProv.lastAt = time.Time{}
	srv.lyricProv.mu.Unlock()
	text, _, _, src = srv.resolveLyrics(userCtx, track.Artist, track.Title, track.Album, track, false, false)
	if !strings.Contains(text, "model line") || src.Source != "lrc.red" {
		t.Fatalf("user allowByModel=true: text=%q src=%+v; want lrc.red model line", text, src)
	}
}

func TestSidecarAutoSaveAndServeWithoutRefetch(t *testing.T) {
	base, lrcHits, redHits := startProviderMock(t)
	srv := newTestServer(t)
	srv.lyricProv = newTestLyricsProvider(base, t.TempDir())

	musicDir := t.TempDir()
	audioPath := filepath.Join(musicDir, "01 - Track E.flac")
	if err := os.WriteFile(audioPath, []byte("fake-audio"), 0o644); err != nil {
		t.Fatal(err)
	}
	track := &db.TrackModel{
		Artist:   "Test Artist",
		Title:    "Track E",
		Album:    "Album One",
		Duration: 2,
		Path:     audioPath,
	}

	ctx := ctxWithLyricPref(context.Background(), defaultLyricPrefs())
	text, file, _, src := srv.resolveLyrics(ctx, track.Artist, track.Title, track.Album, track, true, false)
	if src.Source != "lrc.red" || !src.WordSync || text == "" || file == "" {
		t.Fatalf("initial fetch = text=%q fileLen=%d src=%+v; want lrc.red word-sync", text, len(file), src)
	}

	lrcPath := filepath.Join(musicDir, "01 - Track E.lrc")
	yamlPath := filepath.Join(musicDir, "01 - Track E.lyricsfile.yaml")
	lrcBytes, err := os.ReadFile(lrcPath)
	if err != nil {
		t.Fatalf("expected auto-saved .lrc sidecar at %s: %v", lrcPath, err)
	}
	if strings.TrimSpace(string(lrcBytes)) == "" {
		t.Fatalf("auto-saved .lrc sidecar is empty")
	}
	yamlBytes, err := os.ReadFile(yamlPath)
	if err != nil {
		t.Fatalf("expected auto-saved .lyricsfile.yaml sidecar at %s: %v", yamlPath, err)
	}
	if !lyricFileHasWords(string(yamlBytes)) {
		t.Fatalf("auto-saved .lyricsfile.yaml has no words: %q", string(yamlBytes))
	}

	// Subsequent request serves directly from sidecar with zero provider hits even with empty cache.
	srv.lyricProv = newTestLyricsProvider(base, t.TempDir())
	lrcBefore, redBefore := lrcHits.Load(), redHits.Load()
	text2, file2, _, src2 := srv.resolveLyrics(ctx, track.Artist, track.Title, track.Album, track, true, false)
	if src2.Source != "lrc.red" || !src2.Cached || !src2.WordSync || text2 == "" || !lyricFileHasWords(file2) {
		t.Fatalf("sidecar serve = text=%q fileLen=%d src=%+v; want cached lrc.red word-sync", text2, len(file2), src2)
	}
	if lrcHits.Load() != lrcBefore || redHits.Load() != redBefore {
		t.Fatalf("expected zero provider hits when sidecar exists: lrclib %d->%d lrc.red %d->%d",
			lrcBefore, lrcHits.Load(), redBefore, redHits.Load())
	}

	// Case-insensitive .LRC and .LYRICSFILE.YAML sidecar matching.
	caseAudio := filepath.Join(musicDir, "02 - Case.flac")
	if err := os.WriteFile(caseAudio, []byte("fake"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(musicDir, "02 - Case.LRC"), []byte("[00:01.00] Upper LRC\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(musicDir, "02 - Case.LYRICSFILE.YAML"), []byte(stripLyricFileProvider(string(yamlBytes))), 0o644); err != nil {
		t.Fatal(err)
	}
	caseTrack := &db.TrackModel{Artist: "Nobody", Title: "No Match", Path: caseAudio}
	cText, cFile, _, cSrc := srv.resolveLyrics(ctx, caseTrack.Artist, caseTrack.Title, "", caseTrack, true, false)
	if cSrc.Source != "stored:sidecar" || !cSrc.WordSync || !strings.Contains(cText, "Upper LRC") || !lyricFileHasWords(cFile) {
		t.Fatalf("case-insensitive sidecar = text=%q fileLen=%d src=%+v", cText, len(cFile), cSrc)
	}
}

func TestSidecarAutoSaveReadOnlyGracefulFallback(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("running as root bypasses directory mode 0555")
	}
	base, lrcHits, redHits := startProviderMock(t)
	srv := newTestServer(t)
	srv.lyricProv = newTestLyricsProvider(base, t.TempDir())

	roDir := t.TempDir()
	audioPath := filepath.Join(roDir, "01 - Track E.flac")
	if err := os.WriteFile(audioPath, []byte("fake-audio"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(roDir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(roDir, 0o755) })

	if isTrackDirWritable(audioPath) {
		t.Fatalf("expected isTrackDirWritable=false for 0555 directory")
	}

	track := &db.TrackModel{
		Artist:   "Test Artist",
		Title:    "Track E",
		Album:    "Album One",
		Duration: 2,
		Path:     audioPath,
	}
	ctx := ctxWithLyricPref(context.Background(), defaultLyricPrefs())
	text, _, _, src := srv.resolveLyrics(ctx, track.Artist, track.Title, track.Album, track, true, false)
	if src.Source != "lrc.red" || text == "" {
		t.Fatalf("read-only fetch = text=%q src=%+v; want lrc.red hit despite unwritable dir", text, src)
	}
	if _, err := os.Stat(filepath.Join(roDir, "01 - Track E.lrc")); !os.IsNotExist(err) {
		t.Fatalf("expected no .lrc written in read-only dir, stat err=%v", err)
	}

	// Disk cache fallback still prevents re-hitting providers.
	lrcBefore, redBefore := lrcHits.Load(), redHits.Load()
	text2, _, _, src2 := srv.resolveLyrics(ctx, track.Artist, track.Title, track.Album, track, true, false)
	if !src2.Cached || text2 == "" || lrcHits.Load() != lrcBefore || redHits.Load() != redBefore {
		t.Fatalf("expected disk cache fallback; cached=%v lrc %d->%d red %d->%d",
			src2.Cached, lrcBefore, lrcHits.Load(), redBefore, redHits.Load())
	}
}

func TestLyricsEditorEndpointsRawSaveRefetch(t *testing.T) {
	base, lrcHits, redHits := startProviderMock(t)
	srv := newTestServer(t)
	srv.lyricProv = newTestLyricsProvider(base, t.TempDir())

	_, adminKey, libID := seedLibraryUser(t, srv, "lyricadmin", true)
	_, normKey, _ := seedLibraryUser(t, srv, "lyricuser", false)

	musicDir := t.TempDir()
	audioPath := filepath.Join(musicDir, "01 - Track E.flac")
	if err := os.WriteFile(audioPath, []byte("fake-audio"), 0o644); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	now := time.Now()
	artistID := subsonic.GenerateID()
	if err := srv.store.Scanner.UpsertArtist(ctx, artistID, "Test Artist", "Test Artist"); err != nil {
		t.Fatal(err)
	}
	albumID := subsonic.GenerateID()
	if err := srv.store.Scanner.CreateAlbum(ctx, albumID, libID, "Album One", "Album One"); err != nil {
		t.Fatal(err)
	}
	trackID := "t-" + subsonic.GenerateID()
	tm := &db.TrackModel{
		ID: trackID, LibraryID: sql.NullInt64{Int64: int64(libID), Valid: true},
		FolderID: musicDir, Path: audioPath,
		Title: "Track E", Artist: "Test Artist",
		ArtistID: sql.NullString{String: artistID, Valid: true},
		Album:    "Album One", AlbumID: sql.NullString{String: albumID, Valid: true},
		AlbumArtist: "Test Artist", Genre: "Pop", Year: 2024, TrackNumber: 1, DiscNumber: 1,
		SortTitle: "Track E", SortName: "Track E",
		DisplayArtist: "Test Artist", DisplayAlbumArtist: "Test Artist",
		Suffix: "flac", Size: 1000, Duration: 2.0, BitRate: 900,
		SampleRate: 44100, Channels: 1, BitDepth: 16,
		BirthTime: sql.NullTime{Time: now, Valid: true}, Lyrics: []byte("[]"),
	}
	if err := srv.store.Tracks.CreateTrack(ctx, tm); err != nil {
		t.Fatal(err)
	}

	authQ := func(key string) string {
		return "apiKey=" + key + "&v=1.16.1&c=test&f=json"
	}
	doReq := func(method, path string, body io.Reader, contentType string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "http://localhost"+path, body)
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
		}
		w := httptest.NewRecorder()
		srv.Router().ServeHTTP(w, req)
		return w
	}

	// Non-admin without access to libID is rejected (404) on raw, save, refetch.
	for _, tc := range []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/rest/onzoku/lyrics/raw?id=" + trackID + "&" + authQ(normKey)},
		{http.MethodPost, "/rest/onzoku/lyrics/save?id=" + trackID + "&" + authQ(normKey)},
		{http.MethodPost, "/rest/onzoku/lyrics/refetch?id=" + trackID + "&" + authQ(normKey)},
	} {
		w := doReq(tc.method, tc.path, nil, "")
		if w.Code != http.StatusNotFound && w.Code != http.StatusForbidden {
			t.Fatalf("non-admin inaccessible library %s %s = status %d body %s; want 404 or 403", tc.method, tc.path, w.Code, w.Body.String())
		}
	}

	// 1. GET /rest/onzoku/lyrics/raw with no lyrics yet returns empty without hitting providers.
	lrcBefore, redBefore := lrcHits.Load(), redHits.Load()
	w := doReq(http.MethodGet, "/rest/onzoku/lyrics/raw?id="+trackID+"&"+authQ(adminKey), nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("GET raw = %d %s", w.Code, w.Body.String())
	}
	var rawResp onzokuRawLyricsResponse
	if err := json.Unmarshal(w.Body.Bytes(), &rawResp); err != nil {
		t.Fatalf("decode raw: %v", err)
	}
	if rawResp.TrackID != trackID || rawResp.Title != "Track E" || rawResp.Artist != "Test Artist" ||
		rawResp.Source != "none" || rawResp.LRC != "" || rawResp.LyricFile != "" ||
		rawResp.HasWordSync || !rawResp.Writable || rawResp.Path != filepath.Join(musicDir, "01 - Track E.lrc") {
		t.Fatalf("unexpected initial raw response: %+v", rawResp)
	}
	if lrcHits.Load() != lrcBefore || redHits.Load() != redBefore {
		t.Fatalf("GET raw should not hit external providers")
	}

	// 2. POST /rest/onzoku/lyrics/save with JSON (LRC + word-synced lyricsfile).
	sampleYAML := "metadata:\n  language: en\nlines:\n  - text: Custom line\n    start_ms: 1000\n    end_ms: 2500\n    words:\n      - text: Custom \n        start_ms: 1000\n      - text: line\n        start_ms: 1500\n"
	saveBody, _ := json.Marshal(map[string]string{
		"id":         trackID,
		"lrc":        "[00:01.00] Custom line\n",
		"lyricsfile": sampleYAML,
	})
	w = doReq(http.MethodPost, "/rest/onzoku/lyrics/save.view?"+authQ(adminKey), bytes.NewReader(saveBody), "application/json")
	if w.Code != http.StatusOK {
		t.Fatalf("POST save = %d %s", w.Code, w.Body.String())
	}
	var saveResp onzokuRawLyricsResponse
	if err := json.Unmarshal(w.Body.Bytes(), &saveResp); err != nil {
		t.Fatalf("decode save: %v", err)
	}
	if saveResp.Source != "stored:sidecar" || !saveResp.HasWordSync || !strings.Contains(saveResp.LRC, "Custom line") || saveResp.LyricFile != sampleYAML {
		t.Fatalf("unexpected save response: %+v", saveResp)
	}

	// Playback endpoint now serves stored:sidecar with word timing without hitting providers.
	lrcBefore, redBefore = lrcHits.Load(), redHits.Load()
	w = doReq(http.MethodGet, "/rest/getLyricsBySongId.view?id="+trackID+"&enhanced=true&"+authQ(adminKey), nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("getLyricsBySongId = %d %s", w.Code, w.Body.String())
	}
	var subLyrics struct {
		SubsonicResponse struct {
			LyricsList struct {
				StructuredLyrics []types.StructuredLyrics `json:"structuredLyrics"`
			} `json:"lyricsList"`
		} `json:"subsonic-response"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &subLyrics); err != nil || len(subLyrics.SubsonicResponse.LyricsList.StructuredLyrics) != 1 {
		t.Fatalf("decode getLyricsBySongId: %v body=%s", err, w.Body.String())
	}
	sl := subLyrics.SubsonicResponse.LyricsList.StructuredLyrics[0]
	if sl.Source != "stored:sidecar" || sl.Timing != "word" || len(sl.CueLine) != 1 {
		t.Fatalf("structured lyrics = %+v; want stored:sidecar word", sl)
	}
	if lrcHits.Load() != lrcBefore || redHits.Load() != redBefore {
		t.Fatalf("getLyricsBySongId hit external providers despite sidecar")
	}

	// 3. POST /rest/onzoku/lyrics/save editing LRC with empty lyricsfile removes stale .lyricsfile.yaml.
	editBody, _ := json.Marshal(map[string]string{
		"id":  trackID,
		"lrc": "[00:02.00] Edited line only\n",
	})
	w = doReq(http.MethodPost, "/rest/onzoku/lyrics/save?"+authQ(adminKey), bytes.NewReader(editBody), "application/json")
	if w.Code != http.StatusOK {
		t.Fatalf("POST save edit = %d %s", w.Code, w.Body.String())
	}
	if err := json.Unmarshal(w.Body.Bytes(), &saveResp); err != nil {
		t.Fatalf("decode save edit: %v", err)
	}
	if saveResp.HasWordSync || saveResp.LyricFile != "" || !strings.Contains(saveResp.LRC, "Edited line only") {
		t.Fatalf("unexpected save edit response: %+v", saveResp)
	}
	if _, err := os.Stat(filepath.Join(musicDir, "01 - Track E.lyricsfile.yaml")); !os.IsNotExist(err) {
		t.Fatalf("expected stale .lyricsfile.yaml to be removed, stat err=%v", err)
	}

	// 4. POST /rest/onzoku/lyrics/save via form params works too.
	form := url.Values{}
	form.Set("id", trackID)
	form.Set("lrc", "[00:03.00] Form line\n")
	w = doReq(http.MethodPost, "/rest/onzoku/lyrics/save?"+authQ(adminKey), strings.NewReader(form.Encode()), "application/x-www-form-urlencoded")
	if w.Code != http.StatusOK {
		t.Fatalf("POST save form = %d %s", w.Code, w.Body.String())
	}
	if err := json.Unmarshal(w.Body.Bytes(), &saveResp); err != nil || !strings.Contains(saveResp.LRC, "Form line") {
		t.Fatalf("unexpected form save response: %v %+v", err, saveResp)
	}

	// 5. POST /rest/onzoku/lyrics/save with empty/whitespace LRC removes sidecar files.
	clearBody, _ := json.Marshal(map[string]string{"id": trackID, "lrc": "   "})
	w = doReq(http.MethodPost, "/rest/onzoku/lyrics/save?"+authQ(adminKey), bytes.NewReader(clearBody), "application/json")
	if w.Code != http.StatusOK {
		t.Fatalf("POST save clear = %d %s", w.Code, w.Body.String())
	}
	if err := json.Unmarshal(w.Body.Bytes(), &saveResp); err != nil || saveResp.LRC != "" || saveResp.Source != "none" {
		t.Fatalf("unexpected clear response: %v %+v", err, saveResp)
	}
	if _, err := os.Stat(filepath.Join(musicDir, "01 - Track E.lrc")); !os.IsNotExist(err) {
		t.Fatalf("expected .lrc removed on clear, stat err=%v", err)
	}

	// 6. POST /rest/onzoku/lyrics/refetch removes stale sidecar, fetches fresh lyrics, and saves sidecar.
	if err := os.WriteFile(filepath.Join(musicDir, "01 - Track E.lrc"), []byte("[00:00.00] stale manual\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	refetchBody, _ := json.Marshal(map[string]string{"id": trackID})
	w = doReq(http.MethodPost, "/rest/onzoku/lyrics/refetch.view?"+authQ(adminKey), bytes.NewReader(refetchBody), "application/json")
	if w.Code != http.StatusOK {
		t.Fatalf("POST refetch = %d %s", w.Code, w.Body.String())
	}
	var refetchResp onzokuRawLyricsResponse
	if err := json.Unmarshal(w.Body.Bytes(), &refetchResp); err != nil {
		t.Fatalf("decode refetch: %v", err)
	}
	if refetchResp.Source != "lrc.red" || !refetchResp.HasWordSync || refetchResp.LRC == "" || strings.Contains(refetchResp.LRC, "stale manual") {
		t.Fatalf("unexpected refetch response: %+v", refetchResp)
	}
	// Verify fresh sidecars are on disk and GET raw now sees stored:sidecar with word sync.
	w = doReq(http.MethodGet, "/rest/onzoku/lyrics/raw.view?id="+trackID+"&"+authQ(adminKey), nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("GET raw after refetch = %d %s", w.Code, w.Body.String())
	}
	if err := json.Unmarshal(w.Body.Bytes(), &rawResp); err != nil {
		t.Fatalf("decode raw after refetch: %v", err)
	}
	if rawResp.Source != "lrc.red" || !rawResp.HasWordSync || rawResp.LRC == "" || rawResp.LyricFile == "" {
		t.Fatalf("raw after refetch = %+v; want lrc.red with word sync", rawResp)
	}
	if strings.Contains(rawResp.LRC, "onzoku-provider") || strings.Contains(rawResp.LyricFile, "onzoku-provider") {
		t.Fatalf("raw editor payload should strip internal provider header, got lrc=%q yaml=%q", rawResp.LRC, rawResp.LyricFile)
	}

	// 7. POST /rest/onzoku/lyrics/refetch preserves existing word-synced sidecar if providers return nothing or lower-tier lyrics.
	srv.lyricProv = newTestLyricsProvider("http://127.0.0.1:1", t.TempDir())
	w = doReq(http.MethodPost, "/rest/onzoku/lyrics/refetch.view?"+authQ(adminKey), bytes.NewReader(refetchBody), "application/json")
	if w.Code != http.StatusOK {
		t.Fatalf("POST refetch (provider miss) = %d %s", w.Code, w.Body.String())
	}
	if err := json.Unmarshal(w.Body.Bytes(), &refetchResp); err != nil {
		t.Fatalf("decode refetch (provider miss): %v", err)
	}
	if refetchResp.Source != "lrc.red" || !refetchResp.HasWordSync || refetchResp.LRC == "" || refetchResp.LyricFile == "" {
		t.Fatalf("refetch on provider miss should preserve existing word-sync sidecar & provider, got: %+v", refetchResp)
	}

	// 8. autoSaveSidecarLyrics upgrades a plain sidecar when a higher-tier version is fetched.
	plainAudio := filepath.Join(musicDir, "02 - Upgrade.flac")
	if err := os.WriteFile(plainAudio, []byte("fake"), 0o644); err != nil {
		t.Fatal(err)
	}
	plainLRC := filepath.Join(musicDir, "02 - Upgrade.lrc")
	if err := os.WriteFile(plainLRC, []byte("Just plain lyrics\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	upTrack := &db.TrackModel{ID: trackID, Path: plainAudio}
	srv.autoSaveSidecarLyrics(ctx, upTrack, "[00:01.00] Upgraded line\n", wordSyncFile, "lrc.red")
	gotSidecar := readSidecarLyrics(plainAudio)
	if !gotSidecar.HasWordSync || !strings.Contains(gotSidecar.LRC, "Upgraded line") || gotSidecar.Provider != "lrc.red" {
		t.Fatalf("expected autoSaveSidecarLyrics to upgrade plain sidecar to word-sync with lrc.red provenance, got: %+v", gotSidecar)
	}
}

func TestSidecarEnhancedUpgradeFallbackAndNonEnhancedNoAutoSave(t *testing.T) {
	ctx := context.Background()
	srv := newTestServer(t)
	defer srv.Shutdown()

	musicDir := t.TempDir()
	wordSyncFile := "metadata:\n  language: en\nlines:\n  - text: \"Hello world\"\n    start_ms: 1000\n    end_ms: 2500\n    words:\n      - text: \"Hello \"\n        start_ms: 1000\n      - text: \"world\"\n        start_ms: 1700\n"

	// 1. Non-enhanced request with no sidecar must NOT auto-save a line-only .lrc sidecar.
	var lrclibHits int
	lrclibSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lrclibHits++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"syncedLyrics":"[00:01.00] Line from lrclib\n"}`))
	}))
	defer lrclibSrv.Close()

	srv.lyricProv = newTestLyricsProvider(lrclibSrv.URL, t.TempDir())
	noSidecarAudio := filepath.Join(musicDir, "01 - NoSidecar.flac")
	if err := os.WriteFile(noSidecarAudio, []byte("fake"), 0o644); err != nil {
		t.Fatal(err)
	}
	track1 := &db.TrackModel{ID: "tr-1", Artist: "ArtistA", Title: "SongA", Path: noSidecarAudio, Duration: 180}
	text, _, _, src := srv.resolveLyrics(ctx, track1.Artist, track1.Title, "", track1, false, false)
	if text == "" || src.Source != "lrclib" {
		t.Fatalf("expected lrclib hit on non-enhanced fetch, got source=%q text=%q", src.Source, text)
	}
	if sc := readSidecarLyrics(noSidecarAudio); sc.found() {
		t.Fatalf("non-enhanced request must not auto-save sidecar, got: %+v", sc)
	}

	// 2. Non-enhanced request with existing .lrc sidecar short-circuits without consulting providers.
	lrcAudio := filepath.Join(musicDir, "02 - LineSidecar.flac")
	if err := os.WriteFile(lrcAudio, []byte("fake"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(musicDir, "02 - LineSidecar.lrc"), []byte("[00:01.00] Existing line sidecar\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	hitsBefore := lrclibHits
	track2 := &db.TrackModel{ID: "tr-2", Artist: "ArtistB", Title: "SongB", Path: lrcAudio, Duration: 180}
	text, _, _, src = srv.resolveLyrics(ctx, track2.Artist, track2.Title, "", track2, false, false)
	if src.Source != "stored:sidecar" || !strings.Contains(text, "Existing line sidecar") {
		t.Fatalf("non-enhanced request should short-circuit to sidecar, got source=%q text=%q", src.Source, text)
	}
	if lrclibHits != hitsBefore {
		t.Fatalf("non-enhanced sidecar hit should not consult providers, hits delta=%d", lrclibHits-hitsBefore)
	}

	// 3. Enhanced request with line-only .lrc sidecar and embedded DISABLED in prefs:
	//    when providers miss or return equal/lower rank (line-only), still falls back to stored:sidecar.
	prefsNoEmbedded := []types.OnzokuLyricProvider{
		{Provider: "lrclib", Quality: "line", Enabled: true, Order: 0},
		{Provider: "embedded", Quality: "line", Enabled: false, Order: 1},
		{Provider: "embedded", Quality: "plain", Enabled: false, Order: 2},
	}
	ctxNoEmbedded := ctxWithLyricPref(ctx, prefsNoEmbedded)
	text, file, _, src := srv.resolveLyrics(ctxNoEmbedded, track2.Artist, track2.Title, "", track2, true, false)
	if src.Source != "stored:sidecar" || file != "" || !strings.Contains(text, "Existing line sidecar") {
		t.Fatalf("enhanced request with line-only sidecar should fall back to stored:sidecar even with embedded disabled, got source=%q file=%q text=%q", src.Source, file, text)
	}

	// 4. Enhanced request with line-only .lrc sidecar upgrades to .lyricsfile.yaml when a word-sync provider hits.
	srv.lyricProv = newTestLyricsProvider("http://127.0.0.1:1", t.TempDir())
	// Seed word-sync provider cache for lrc.red so fetchWithStored returns word-sync without network.
	prefsWord := []types.OnzokuLyricProvider{
		{Provider: "lrc.red", Quality: "word", Enabled: true, Order: 0},
		{Provider: "embedded", Quality: "line", Enabled: true, Order: 1},
	}
	cachePath := srv.lyricProv.cachePath(track2.Artist, track2.Title, "", prefsWord, false)
	envBytes, _ := json.Marshal(cacheEnvelope{
		Text:      "[00:01.00] Hello world\n",
		LyricFile: wordSyncFile,
		Source:    "lrc.red",
		Synced:    true,
		Words:     true,
	})
	if err := os.WriteFile(cachePath, envBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	ctxWord := ctxWithLyricPref(ctx, prefsWord)
	_, file, _, src = srv.resolveLyrics(ctxWord, track2.Artist, track2.Title, "", track2, true, false)
	if !src.WordSync || file == "" || src.Source != "lrc.red" {
		t.Fatalf("enhanced request should upgrade line-only sidecar via word-sync provider, got source=%q wordSync=%v", src.Source, src.WordSync)
	}
	upgraded := readSidecarLyrics(lrcAudio)
	if !upgraded.HasWordSync || upgraded.Provider != "lrc.red" {
		t.Fatalf("expected sidecar to be upgraded to .lyricsfile.yaml on disk with lrc.red provenance, got: %+v", upgraded)
	}

	// 5. Subsequent cached read from the auto-saved sidecar preserves original provider ("lrc.red")
	//    instead of collapsing to "stored:sidecar", and parses cleanly without leaking the header tag.
	srv.lyricProv = newTestLyricsProvider("http://127.0.0.1:1", t.TempDir())
	cachedText, cachedFile, _, cachedSrc := srv.resolveLyrics(ctxWord, track2.Artist, track2.Title, "", track2, true, false)
	if cachedSrc.Source != "lrc.red" || !cachedSrc.Cached || !cachedSrc.WordSync || cachedFile == "" {
		t.Fatalf("cached sidecar read should preserve provider lrc.red, got source=%q cached=%v wordSync=%v", cachedSrc.Source, cachedSrc.Cached, cachedSrc.WordSync)
	}
	sl := buildStructuredLyrics(track2, cachedText, cachedFile, "", true, cachedSrc)
	if sl == nil || sl.Source != "lrc.red" || len(sl.CueLine) != 1 {
		t.Fatalf("structured lyrics from cached sidecar = %+v; want source=lrc.red and 1 cue line", sl)
	}
}

func TestParseLyricFileOmittedStartMs(t *testing.T) {
	y := `metadata:
  language: en
lines:
  - text: "Missing start_ms line"
  - text: "Zero start_ms line"
    start_ms: 0
    end_ms: 1000
    words:
      - text: "Zero "
        start_ms: 0
      - text: "start"
  - text: "All words missing start_ms"
    start_ms: 2000
    end_ms: 3500
    words:
      - text: "All "
      - text: "words"
`
	lf, err := parseLyricFile(y)
	if err != nil {
		t.Fatalf("parseLyricFile: %v", err)
	}
	if len(lf.Lines) != 2 {
		t.Fatalf("expected 2 valid lines (omitted start_ms skipped), got %d: %+v", len(lf.Lines), lf.Lines)
	}
	if lf.Lines[0].Value != "Zero start_ms line" || lf.Lines[0].Start != 0 {
		t.Fatalf("line 0 mismatch: %+v", lf.Lines[0])
	}
	if len(lf.Lines[0].Words) != 2 || lf.Lines[0].Words[1].Value != "start" || lf.Lines[0].Words[1].Start != 0 {
		t.Fatalf("line 0 missing word start_ms should inherit previous start without dropping text, got: %+v", lf.Lines[0].Words)
	}
	if lf.Lines[1].Value != "All words missing start_ms" || len(lf.Lines[1].Words) != 0 {
		t.Fatalf("line 1 with all omitted word start_ms should keep text and have no word cues, got: %+v", lf.Lines[1])
	}

	onlyUntimedWords := "lines:\n  - text: \"Untimed\"\n    start_ms: 1000\n    words:\n      - text: \"Untimed\"\n"
	if lyricFileHasWords(onlyUntimedWords) {
		t.Fatalf("lyricFileHasWords should return false when no words have start_ms")
	}
}

func TestParseLyricsAndNeteaseMultiTimestampChronological(t *testing.T) {
	raw := "[00:10.00][00:30.00] Chorus\n[00:20.00] Verse\n"
	p, err := parseLyrics(raw)
	if err != nil {
		t.Fatalf("parseLyrics: %v", err)
	}
	if len(p.Lines) != 3 {
		t.Fatalf("expected 3 lines, got %d", len(p.Lines))
	}
	wantStarts := []int{10000, 20000, 30000}
	wantVals := []string{"Chorus", "Verse", "Chorus"}
	for i := range wantStarts {
		if p.Lines[i].Start != wantStarts[i] || p.Lines[i].Value != wantVals[i] {
			t.Fatalf("parseLyrics line %d = (%d, %q), want (%d, %q)", i, p.Lines[i].Start, p.Lines[i].Value, wantStarts[i], wantVals[i])
		}
	}

	lrc, _ := neteaseToLRC(raw, "Song", "Artist")
	np, err := parseLyrics(lrc)
	if err != nil {
		t.Fatalf("parseLyrics(neteaseToLRC): %v", err)
	}
	if len(np.Lines) != 3 {
		t.Fatalf("expected 3 netease lines, got %d (%q)", len(np.Lines), lrc)
	}
	for i := range wantStarts {
		if np.Lines[i].Start != wantStarts[i] || np.Lines[i].Value != wantVals[i] {
			t.Fatalf("neteaseToLRC line %d = (%d, %q), want (%d, %q)", i, np.Lines[i].Start, np.Lines[i].Value, wantStarts[i], wantVals[i])
		}
	}
}

func TestLyricsConcurrentEnhancedFetchesRunInParallel(t *testing.T) {
	// Simulate slow external providers (~250ms per request). With 4 concurrent
	// semaphore slots and no serialized 1s pacing while slots are available,
	// 4 overlapping enhanced=true fetches should all return word-synced lyrics
	// in parallel well under 1.5s instead of starving or timing out.
	wordYAML := "version: '1.0'\nlines:\n  - text: \"hello world\"\n    start_ms: 1000\n    words:\n      - text: \"hello\"\n        start_ms: 1000\n      - text: \"world\"\n        start_ms: 1500\n"
	mux := http.NewServeMux()
	mux.HandleFunc("/api/get", func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(250 * time.Millisecond)
		w.WriteHeader(http.StatusNotFound)
	})
	mux.HandleFunc("/api/search", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`[]`))
	})
	mux.HandleFunc("/search.json", func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(250 * time.Millisecond)
		_, _ = w.Write([]byte(`{"hits":[{"isrc":"TESTCONC0001","title":"Parallel Track","artist":"Test Artist","duration":2}]}`))
	})
	mux.HandleFunc("/s/TESTCONC0001.json", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"title":"Parallel Track","artist":"Test Artist","duration":2,"sync":"word","page":"/s/TESTCONC0001","files":{"lrc":"/s/TESTCONC0001.lrc","lyricsfile":"/s/TESTCONC0001.lyricsfile.yaml"}}`))
	})
	mux.HandleFunc("/s/TESTCONC0001.song.json", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"byModel":false}`))
	})
	mux.HandleFunc("/s/TESTCONC0001.lrc", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("[00:01.00] hello world"))
	})
	mux.HandleFunc("/s/TESTCONC0001.lyricsfile.yaml", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(wordYAML))
	})
	mux.HandleFunc("/eapi/", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)

	p := newLyricsProvider(slog.New(slog.NewTextHandler(io.Discard, nil)), t.TempDir())
	p.SetBases(ts.URL+"/api/get", ts.URL, ts.URL)
	if cap(p.sem) != lyricsProviderConcurrency {
		t.Fatalf("sem capacity = %d, want %d", cap(p.sem), lyricsProviderConcurrency)
	}

	ctx := ctxWithLyricPref(context.Background(), defaultLyricPrefs())
	start := time.Now()
	errs := make(chan string, 4)
	for i := 0; i < 4; i++ {
		album := fmt.Sprintf("Album %d", i)
		go func() {
			text, file, _, src := p.fetchWithStored(ctx, "Test Artist", "Parallel Track", album, nil, 2, true, storedLyricsContext{
				Text:   "[00:01.00] embedded line fallback",
				Source: "embedded",
				Path:   "/music/parallel.flac",
			})
			if !src.WordSync || file == "" || text == "" || src.Source != "lrc.red" {
				errs <- fmt.Sprintf("album=%s got wordSync=%v source=%q fileLen=%d steps=%+v", album, src.WordSync, src.Source, len(file), src.Steps)
				return
			}
			errs <- ""
		}()
	}
	for i := 0; i < 4; i++ {
		if msg := <-errs; msg != "" {
			t.Fatal(msg)
		}
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("4 concurrent enhanced fetches took %v; expected parallel execution under 2s", elapsed)
	}
}

func TestLyricsAcquireTimeoutDoesNotPoisonNegativeCache(t *testing.T) {
	base, _, _ := startProviderMock(t)
	cacheDir := t.TempDir()
	p := newTestLyricsProvider(base, cacheDir)
	ctx := ctxWithLyricPref(context.Background(), defaultLyricPrefs())

	// Saturate all semaphore slots so acquirePaced times out.
	for i := 0; i < cap(p.sem); i++ {
		p.sem <- struct{}{}
	}
	shortCtx, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	text, _, _, src := p.fetch(shortCtx, "Test Artist", "Track E", "Album Timeout", nil, 2, true)
	if text != "" || src.Cached {
		t.Fatalf("expected busy miss without cache hit, got text=%q src=%+v", text, src)
	}

	// Verify no negative-cache miss marker was written on disk.
	cacheFile := p.cachePath("Test Artist", "Track E", "Album Timeout", defaultLyricPrefs(), false)
	if _, err := os.Stat(cacheFile); err == nil {
		t.Fatalf("acquirePaced timeout must not write negative-cache marker at %s", cacheFile)
	}

	// Release all slots and verify the next enhanced=true request fetches word-synced lyrics cleanly.
	for i := 0; i < cap(p.sem); i++ {
		<-p.sem
	}
	text, file, _, src := p.fetch(ctx, "Test Artist", "Track E", "Album Timeout", nil, 2, true)
	if text == "" || file == "" || !src.WordSync || src.Source != "lrc.red" {
		t.Fatalf("post-timeout enhanced fetch = text=%q fileLen=%d src=%+v; want lrc.red word sync", text, len(file), src)
	}
}

func TestLyricsEnhancedCheckedCacheAndTransientRetry(t *testing.T) {
	var redDown atomic.Bool
	var redHits atomic.Int32
	wordYAML := "version: '1.0'\nlines:\n  - text: \"word line\"\n    start_ms: 1000\n    words:\n      - text: \"word\"\n        start_ms: 1000\n      - text: \"line\"\n        start_ms: 1400\n"
	mux := http.NewServeMux()
	mux.HandleFunc("/api/get", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"id":1,"trackName":"Upgrade Track","artistName":"Test Artist","duration":2,"syncedLyrics":"[00:01.00] line only"}`))
	})
	mux.HandleFunc("/search.json", func(w http.ResponseWriter, r *http.Request) {
		redHits.Add(1)
		if redDown.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte(`{"hits":[{"isrc":"TESTUPGR0001","title":"Upgrade Track","artist":"Test Artist","duration":2}]}`))
	})
	mux.HandleFunc("/s/TESTUPGR0001.json", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"title":"Upgrade Track","artist":"Test Artist","duration":2,"sync":"word","page":"/s/TESTUPGR0001","files":{"lrc":"/s/TESTUPGR0001.lrc","lyricsfile":"/s/TESTUPGR0001.lyricsfile.yaml"}}`))
	})
	mux.HandleFunc("/s/TESTUPGR0001.song.json", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"byModel":false}`))
	})
	mux.HandleFunc("/s/TESTUPGR0001.lrc", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("[00:01.00] word line"))
	})
	mux.HandleFunc("/s/TESTUPGR0001.lyricsfile.yaml", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(wordYAML))
	})
	mux.HandleFunc("/eapi/", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)

	p := newTestLyricsProvider(ts.URL, t.TempDir())
	ctx := ctxWithLyricPref(context.Background(), defaultLyricPrefs())

	// 1. Enhanced request while lrc.red returns 503 falls back to lrclib line-only,
	//    but must NOT mark EnhancedChecked=true so a later enhanced request retries.
	redDown.Store(true)
	text, _, _, src := p.fetch(ctx, "Test Artist", "Upgrade Track", "Album Retry", nil, 2, true)
	if text == "" || src.WordSync || src.Source != "lrclib" {
		t.Fatalf("transient 503 fallback = text=%q src=%+v; want lrclib line-only", text, src)
	}
	env, ok := p.readCached(ctx, "Test Artist", "Upgrade Track", "Album Retry")
	if !ok || env.EnhancedChecked {
		t.Fatalf("transient word provider error should not set EnhancedChecked=true, got ok=%v env=%+v", ok, env)
	}

	// 2. Once lrc.red recovers, a subsequent enhanced=true request upgrades the cached line entry to word sync.
	redDown.Store(false)
	text, file, _, src := p.fetch(ctx, "Test Artist", "Upgrade Track", "Album Retry", nil, 2, true)
	if text == "" || file == "" || !src.WordSync || src.Source != "lrc.red" {
		t.Fatalf("recovery upgrade = text=%q fileLen=%d src=%+v; want lrc.red word sync", text, len(file), src)
	}

	// 3. For a track where enhanced word providers cleanly return no match (404 / empty),
	//    EnhancedChecked=true is persisted so subsequent enhanced=true requests serve from cache.
	base, _, mockRedHits := startProviderMock(t)
	p2 := newTestLyricsProvider(base, t.TempDir())
	text, _, _, src = p2.fetch(ctx, "Test Artist", "Track T", "Album Clean", nil, 2, true)
	if text == "" || src.WordSync || src.Source != "lrclib" {
		t.Fatalf("clean enhanced line-only = text=%q src=%+v", text, src)
	}
	redBefore := mockRedHits.Load()
	text, _, _, src = p2.fetch(ctx, "Test Artist", "Track T", "Album Clean", nil, 2, true)
	if text == "" || !src.Cached || src.WordSync || src.Source != "lrclib" {
		t.Fatalf("repeat enhanced after clean check = text=%q src=%+v; want cached lrclib", text, src)
	}
	if mockRedHits.Load() != redBefore {
		t.Fatalf("repeat enhanced after clean check should not re-hit lrc.red (%d -> %d)", redBefore, mockRedHits.Load())
	}
}
