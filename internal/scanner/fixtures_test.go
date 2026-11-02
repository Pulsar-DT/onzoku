package scanner

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/ctag07/Lyra/internal/db"
	"github.com/ctag07/Lyra/internal/types"
)

// fixturesDir locates the committed M1 fixture set (m1-scanner.md §7).
// The test is skipped when the fixtures are absent (e.g. pruned Docker
// builds); the harness regenerates them with
// `sh test/data/fixtures/generate.sh`.
func fixturesDir(t *testing.T) string {
	t.Helper()
	p := filepath.Join("..", "..", "test", "data", "fixtures")
	if fi, err := os.Stat(p); err != nil || !fi.IsDir() {
		t.Skipf("fixtures not present at %s (run test/data/fixtures/generate.sh)", p)
	}
	return p
}

// TestFixturesPerFormat is the per-format tag round-trip (m1-scanner.md §7):
// each of the 11 supported formats is read through the real parseFile path
// and asserted against the exact tag values the fixture generator wrote.
func TestFixturesPerFormat(t *testing.T) {
	dir := fixturesDir(t)

	type expect struct {
		title       string
		artist      string
		album       string
		albumArtist string
		year        int
		trackNo     int
		genera      []string
		moods       []string
		sampleRate  int
		// artistRoles[i] is the role expected for artists[i] ('' = main).
		artistRoles []string
	}
	cases := []struct {
		rel  string
		want expect
	}{
		{rel: "album1/track-a.flac", want: expect{
			title: "Track A", artist: "Test Artist", album: "Album One",
			albumArtist: "Test Artist", year: 2020, trackNo: 1,
			genera: []string{"Ambient"}, moods: []string{"chill", "relaxed"},
			sampleRate: 44100,
		}},
		{rel: "album1/track-b.ogg", want: expect{
			title: "Track B", artist: "Test Artist", album: "Album One",
			albumArtist: "Test Artist", year: 2020, trackNo: 2,
			genera: []string{"Rock"}, moods: []string{"energetic"}, // genre map fallback
			sampleRate: 44100,
		}},
		{rel: "album1/track-c.opus", want: expect{
			title: "Track C", artist: "Test Artist", album: "Album One",
			albumArtist: "Test Artist", year: 2020, trackNo: 3, sampleRate: 48000,
		}},
		{rel: "album1/track-d.m4a", want: expect{
			title: "Track D", artist: "Test Artist", album: "Album One",
			albumArtist: "Test Artist", year: 2020, trackNo: 4, sampleRate: 44100,
		}},
		{rel: "album1/track-e.aac", want: expect{
			title: "Track E", artist: "Test Artist", album: "Album One",
			albumArtist: "Test Artist", year: 2020, trackNo: 5, sampleRate: 44100,
		}},
		{rel: "album1/track-f.wav", want: expect{
			title: "Track F", artist: "Test Artist", album: "Album One",
			albumArtist: "Test Artist", year: 2020, trackNo: 6, sampleRate: 44100,
		}},
		{rel: "album1/track-g.aiff", want: expect{
			title: "Track G", artist: "Test Artist", album: "Album One",
			albumArtist: "Test Artist", year: 2020, trackNo: 7, sampleRate: 44100,
		}},
		{rel: "album1/track-h.ape", want: expect{
			title: "Track H", artist: "Test Artist", album: "Album One",
			albumArtist: "Test Artist", year: 2020, trackNo: 8, sampleRate: 44100,
		}},
		{rel: "album1/track-i.wv", want: expect{
			title: "Track I", artist: "Test Artist", album: "Album One",
			albumArtist: "Test Artist", year: 2020, trackNo: 9, sampleRate: 44100,
		}},
		{rel: "album1/track-j.dsf", want: expect{
			title: "Track J", artist: "Test Artist", album: "Album One",
			albumArtist: "Test Artist", year: 2020, trackNo: 10, sampleRate: 2822400,
		}},
		{rel: "album1/track-k.mp3", want: expect{
			title: "Track K", artist: "Test Artist", album: "Album One",
			albumArtist: "Test Artist", year: 2020, trackNo: 11, sampleRate: 44100,
			artistRoles: []string{"", "feat"}, // "Test Artist feat. Guest One"
		}},
		{rel: "album2/track-a.flac", want: expect{
			title: "Track A", artist: "Test Artist", album: "Album Two",
			albumArtist: "Test Artist", year: 2021, trackNo: 1, sampleRate: 44100,
		}},
		{rel: "album2/track-b.ogg", want: expect{
			title: "Track B", artist: "Test Artist", album: "Album Two",
			albumArtist: "Test Artist", year: 2021, trackNo: 2, sampleRate: 44100,
		}},
		{rel: "compilation/track-x.flac", want: expect{
			title: "Track X", artist: "Artist X", album: "Best Of",
			albumArtist: "Various Artists", year: 2019, trackNo: 1, sampleRate: 44100,
		}},
		{rel: "compilation/track-y.ogg", want: expect{
			title: "Track Y", artist: "Artist Y", album: "Best Of",
			albumArtist: "Various Artists", year: 2019, trackNo: 2, sampleRate: 44100,
		}},
	}

	for _, tc := range cases {
		t.Run(tc.rel, func(t *testing.T) {
			pf, err := parseFile(filepath.Join(dir, tc.rel))
			if err != nil {
				t.Fatalf("parseFile: %v", err)
			}
			tr := pf.Track
			if tr.Title != tc.want.title {
				t.Errorf("title = %q, want %q", tr.Title, tc.want.title)
			}
			if tr.Artist != tc.want.artist {
				t.Errorf("artist = %q, want %q", tr.Artist, tc.want.artist)
			}
			if tr.Album != tc.want.album {
				t.Errorf("album = %q, want %q", tr.Album, tc.want.album)
			}
			if tr.AlbumArtist != tc.want.albumArtist {
				t.Errorf("albumArtist = %q, want %q", tr.AlbumArtist, tc.want.albumArtist)
			}
			if tr.Year != tc.want.year {
				t.Errorf("year = %d, want %d", tr.Year, tc.want.year)
			}
			if tr.TrackNumber != tc.want.trackNo {
				t.Errorf("trackNo = %d, want %d", tr.TrackNumber, tc.want.trackNo)
			}
			if tr.SampleRate != tc.want.sampleRate {
				t.Errorf("sampleRate = %d, want %d", tr.SampleRate, tc.want.sampleRate)
			}
			if tr.Duration <= 0 {
				t.Errorf("duration = %v, want > 0", tr.Duration)
			}
			if got := genreNames(tr.GenresJSON); !equalStrings(got, tc.want.genera) {
				t.Errorf("genres = %v, want %v", got, tc.want.genera)
			}
			if got := moodsOf(tr); !equalStrings(got, tc.want.moods) {
				t.Errorf("moods = %v, want %v", got, tc.want.moods)
			}
			if len(tc.want.artistRoles) > 0 {
				if len(pf.Artists) != len(tc.want.artistRoles) {
					t.Fatalf("artists = %v, want %d entries", pf.Artists, len(tc.want.artistRoles))
				}
				for i, r := range tc.want.artistRoles {
					if pf.Artists[i].Role != r {
						t.Errorf("artists[%d].role = %q, want %q", i, pf.Artists[i].Role, r)
					}
				}
			}
		})
	}
}

// TestFixturesFullFile asserts the exact values on the "full" fixture
// (TMOO, replay gain, embedded lyrics, ISRC, explicit, BPM, composer,
// comment, embedded cover) — m1-scanner.md §7 spot-checks.
func TestFixturesFullFile(t *testing.T) {
	pf, err := parseFile(filepath.Join(fixturesDir(t), "album1", "track-a.flac"))
	if err != nil {
		t.Fatalf("parseFile: %v", err)
	}
	tr := pf.Track
	if tr.ExplicitStatus != "explicit" {
		t.Errorf("explicit = %q, want explicit", tr.ExplicitStatus)
	}
	if tr.BPM != 120 {
		t.Errorf("bpm = %d, want 120", tr.BPM)
	}
	if tr.DisplayComposer != "Composer One" {
		t.Errorf("composer = %q, want Composer One", tr.DisplayComposer)
	}
	if tr.Comment != "fixture comment" {
		t.Errorf("comment = %q, want fixture comment", tr.Comment)
	}
	if isrc := tr.ISRCJSON; len(isrc) != 1 || isrc[0] != "USX120000001" {
		t.Errorf("isrc = %v, want [USX120000001]", isrc)
	}
	if !tr.RGTrackGain.Valid || tr.RGTrackGain.Float64 != -8.5 {
		t.Errorf("rgTrackGain = %v, want -8.5", tr.RGTrackGain)
	}
	if tr.RGTrackPeak.Float64 != 0.95 {
		t.Errorf("rgTrackPeak = %v, want 0.95", tr.RGTrackPeak)
	}
	if tr.RGAlbumGain.Float64 != -9.1 {
		t.Errorf("rgAlbumGain = %v, want -9.1", tr.RGAlbumGain)
	}
	if tr.RGAlbumPeak.Float64 != 0.91 {
		t.Errorf("rgAlbumPeak = %v, want 0.91", tr.RGAlbumPeak)
	}
	if tr.Lyrics == nil || string(tr.Lyrics) != `[{"source":"embedded","text":"hello from the fixture"}]` {
		t.Errorf("lyrics = %s, want embedded fixture text", tr.Lyrics)
	}
	if len(pf.ArtBytes) == 0 {
		t.Error("embedded art: want non-empty bytes")
	}
	if pf.ArtExt != "png" {
		t.Errorf("art ext = %q, want png", pf.ArtExt)
	}
}

// TestFixturesArtists asserts the feat. split produces the main artist plus
// a featured role (m1-scanner.md §4).
func TestFixturesArtists(t *testing.T) {
	pf, err := parseFile(filepath.Join(fixturesDir(t), "album1", "track-k.mp3"))
	if err != nil {
		t.Fatalf("parseFile: %v", err)
	}
	want := []struct {
		name string
		role string
	}{
		{"Test Artist", ""},
		{"Guest One", "feat"},
	}
	if len(pf.Artists) != len(want) {
		t.Fatalf("artists = %+v, want %d entries", pf.Artists, len(want))
	}
	for i, w := range want {
		if pf.Artists[i].Name != w.name {
			t.Errorf("artists[%d].name = %q, want %q", i, pf.Artists[i].Name, w.name)
		}
		if pf.Artists[i].Role != w.role {
			t.Errorf("artists[%d].role = %q, want %q", i, pf.Artists[i].Role, w.role)
		}
	}
}

// TestParseFileConcurrent runs the full fixture set through the worker-pool
// shape the scanner uses (goroutines over a jobs channel) and checks the
// results against a sequential baseline. Under `go test -race` this proves
// the TagLib path is safe for concurrent per-file handles — the property
// the multi-threaded scan relies on (spec §5.1.3).
func TestParseFileConcurrent(t *testing.T) {
	dir := fixturesDir(t)
	var paths []string
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && Classify(strings.ToLower(strings.TrimPrefix(filepath.Ext(p), "."))) == "audio" {
			paths = append(paths, p)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk fixtures: %v", err)
	}
	if len(paths) < 10 {
		t.Fatalf("expected >=10 audio fixtures, found %d", len(paths))
	}

	// Sequential baseline (single-threaded ground truth).
	base := make(map[string]*db.TrackModel, len(paths))
	for _, p := range paths {
		pf, err := parseFile(p)
		if err != nil {
			t.Fatalf("baseline parseFile(%s): %v", p, err)
		}
		base[p] = pf.Track
	}

	// Concurrent pass: every file parsed concurrently, repeated to make
	// the interleaving denser.
	for round := 0; round < 3; round++ {
		jobs := make(chan string, runtime.NumCPU()*2)
		var wg sync.WaitGroup
		for i := 0; i < runtime.NumCPU(); i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for p := range jobs {
					pf, err := parseFile(p)
					if err != nil {
						t.Errorf("concurrent parseFile(%s): %v", p, err)
						continue
					}
					want := base[p]
					if pf.Track.Title != want.Title || pf.Track.Artist != want.Artist || pf.Track.Album != want.Album {
						t.Errorf("concurrent parse %s = (%q %q %q), want baseline (%q %q %q)",
							p, pf.Track.Title, pf.Track.Artist, pf.Track.Album,
							want.Title, want.Artist, want.Album)
					}
				}
			}()
		}
		for _, p := range paths {
			jobs <- p
		}
		close(jobs)
		wg.Wait()
	}
}

// --- helpers ---

func genreNames(gs []types.ItemGenre) []string {
	out := make([]string, 0, len(gs))
	for _, g := range gs {
		out = append(out, g.Name)
	}
	return out
}

func moodsOf(tr *db.TrackModel) []string {
	return tr.MoodsJSON
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
