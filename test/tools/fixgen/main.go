// Command fixgen writes the M1 fixture tag sets onto the raw audio files
// produced by test/data/fixtures/generate.sh. It is a repo tool, not part
// of the server build; the committed fixtures are the output of
// `sh test/data/fixtures/generate.sh`.
//
// Usage: go run ./test/tools/fixgen <fixtures-dir>
package main

import (
	"fmt"
	"os"
	"path/filepath"

	"go.senan.xyz/taglib"
)

type fixture struct {
	rel   string
	tags  map[string][]string
	cover bool
}

func base(artist, album, albumArtist, title, trackNum string) map[string][]string {
	return map[string][]string{
		"TITLE":       {title},
		"ARTIST":      {artist},
		"ALBUM":       {album},
		"ALBUMARTIST": {albumArtist},
		"TRACKNUMBER": {trackNum + "/11"},
		"DISCNUMBER":  {"1/1"},
		"DATE":        {"2020"},
	}
}

// fixtures is the complete M1 fixture set (11 formats + tag specials).
// m1-scanner.md §7: per-format tag round-trip with exact values.
func fixtures() []fixture {
	a1 := "album1"
	f := []fixture{
		// album1/track-a.flac — the "full" file: TMOO, replay gain,
		// embedded lyrics, ISRC, explicit, BPM, composer, comment, cover.
		{rel: a1 + "/track-a.flac", cover: true, tags: func() map[string][]string {
			t := base("Test Artist", "Album One", "Test Artist", "Track A", "1")
			t["GENRE"] = []string{"Ambient"}
			t["TMOO"] = []string{"chill", "relaxed"}
			t["REPLAYGAIN_TRACK_GAIN"] = []string{"-8.5 dB"}
			t["REPLAYGAIN_TRACK_PEAK"] = []string{"0.95"}
			t["REPLAYGAIN_ALBUM_GAIN"] = []string{"-9.1 dB"}
			t["REPLAYGAIN_ALBUM_PEAK"] = []string{"0.91"}
			t["LYRICS"] = []string{"hello from the fixture"}
			t["ISRC"] = []string{"USX120000001"}
			t["EXPLICIT"] = []string{"true"}
			t["BPM"] = []string{"120"}
			t["COMPOSER"] = []string{"Composer One"}
			t["DESCRIPTION"] = []string{"fixture comment"}
			return t
		}()},
		// album1/track-b.ogg — genre-only moods (Rock -> energetic).
		{rel: a1 + "/track-b.ogg", tags: func() map[string][]string {
			t := base("Test Artist", "Album One", "Test Artist", "Track B", "2")
			t["GENRE"] = []string{"Rock"}
			return t
		}()},
		{rel: a1 + "/track-c.opus", tags: base("Test Artist", "Album One", "Test Artist", "Track C", "3")},
		{rel: a1 + "/track-d.m4a", tags: base("Test Artist", "Album One", "Test Artist", "Track D", "4")},
		{rel: a1 + "/track-e.aac", tags: base("Test Artist", "Album One", "Test Artist", "Track E", "5")},
		{rel: a1 + "/track-f.wav", tags: base("Test Artist", "Album One", "Test Artist", "Track F", "6")},
		{rel: a1 + "/track-g.aiff", tags: base("Test Artist", "Album One", "Test Artist", "Track G", "7")},
		{rel: a1 + "/track-h.ape", tags: base("Test Artist", "Album One", "Test Artist", "Track H", "8")},
		{rel: a1 + "/track-i.wv", tags: base("Test Artist", "Album One", "Test Artist", "Track I", "9")},
		{rel: a1 + "/track-j.dsf", tags: base("Test Artist", "Album One", "Test Artist", "Track J", "10")},
		// album1/track-k.mp3 — feat. split: main + featured role.
		{rel: a1 + "/track-k.mp3", tags: func() map[string][]string {
			t := base("Test Artist", "Album One", "Test Artist", "Track K", "11")
			t["ARTIST"] = []string{"Test Artist feat. Guest One"}
			return t
		}()},
		// album2.
		{rel: "album2/track-a.flac", tags: func() map[string][]string {
			t := base("Test Artist", "Album Two", "Test Artist", "Track A", "1")
			t["TRACKNUMBER"] = []string{"1/2"}
			t["DATE"] = []string{"2021"}
			return t
		}()},
		{rel: "album2/track-b.ogg", tags: func() map[string][]string {
			t := base("Test Artist", "Album Two", "Test Artist", "Track B", "2")
			t["TRACKNUMBER"] = []string{"2/2"}
			t["DATE"] = []string{"2021"}
			return t
		}()},
		// compilation — "Various Artists" album artist convention.
		{rel: "compilation/track-x.flac", tags: func() map[string][]string {
			t := base("Artist X", "Best Of", "Various Artists", "Track X", "1")
			t["TRACKNUMBER"] = []string{"1/2"}
			t["DATE"] = []string{"2019"}
			return t
		}()},
		{rel: "compilation/track-y.ogg", tags: func() map[string][]string {
			t := base("Artist Y", "Best Of", "Various Artists", "Track Y", "2")
			t["TRACKNUMBER"] = []string{"2/2"}
			t["DATE"] = []string{"2019"}
			return t
		}()},
	}
	return f
}

func main() {
	dir := "."
	if len(os.Args) > 1 {
		dir = os.Args[1]
	}
	coverPath := filepath.Join(dir, "cover.png")
	coverBytes, err := os.ReadFile(coverPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, "cover.png:", err)
		os.Exit(1)
	}
	for _, fx := range fixtures() {
		p := filepath.Join(dir, fx.rel)
		if _, err := os.Stat(p); err != nil {
			fmt.Fprintf(os.Stderr, "missing fixture %s (run generate.sh first): %v\n", p, err)
			os.Exit(1)
		}
		if err := taglib.WriteTags(p, fx.tags, taglib.Clear); err != nil {
			fmt.Fprintf(os.Stderr, "WriteTags %s: %v\n", p, err)
			os.Exit(1)
		}
		if fx.cover {
			if err := taglib.WriteImageOptions(p, coverBytes, 0, "Front Cover", "fixture cover", "image/png"); err != nil {
				fmt.Fprintf(os.Stderr, "WriteImageOptions %s: %v\n", p, err)
				os.Exit(1)
			}
		}
		fmt.Println("tagged", p)
	}
}
