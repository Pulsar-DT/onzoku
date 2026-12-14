package scanner

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"go.senan.xyz/taglib"

	"github.com/pulsar-dt/onzoku/internal/db"
	"github.com/pulsar-dt/onzoku/internal/types"
)

func fixturesDir(t *testing.T) string {
	t.Helper()
	p := filepath.Join("..", "..", "test", "data", "fixtures")
	if fi, err := os.Stat(p); err != nil || !fi.IsDir() {
		t.Skipf("fixtures not present at %s (run test/data/fixtures/generate.sh)", p)
	}
	return p
}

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
			genera: []string{"Rock"}, moods: []string{"energetic"},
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
			artistRoles: []string{"", "feat"},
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
	if tr.DisplayComposer != "Composer One & Composer Two" {
		t.Errorf("composer = %q, want 'Composer One & Composer Two'", tr.DisplayComposer)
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

func TestParseFileMultiArtistTPE2(t *testing.T) {
	src := filepath.Join(fixturesDir(t), "album1", "track-k.mp3")
	data, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(t.TempDir(), "track-k-aa.mp3")
	if err := os.WriteFile(dst, data, 0o644); err != nil {
		t.Fatal(err)
	}
	existing, err := taglib.ReadTags(dst)
	if err != nil {
		t.Fatal(err)
	}
	existing["ALBUMARTIST"] = []string{"Lady Gaga; Bruno Mars"}
	existing["GENRE"] = []string{"Pop; Dance; pop"}
	if err := taglib.WriteTags(dst, existing, taglib.Clear); err != nil {
		t.Fatal(err)
	}
	pf, err := parseFile(dst)
	if err != nil {
		t.Fatalf("parseFile: %v", err)
	}
	tr := pf.Track
	if tr.DisplayArtist != "Test Artist & Guest One" {
		t.Errorf("displayArtist = %q, want Test Artist & Guest One", tr.DisplayArtist)
	}
	if tr.AlbumArtist != "Lady Gaga; Bruno Mars" {
		t.Errorf("albumArtist = %q, want Lady Gaga; Bruno Mars", tr.AlbumArtist)
	}
	if tr.DisplayAlbumArtist != "Lady Gaga & Bruno Mars" {
		t.Errorf("displayAlbumArtist = %q, want Lady Gaga & Bruno Mars", tr.DisplayAlbumArtist)
	}
	if len(tr.AlbumArtistsJSON) != 2 ||
		tr.AlbumArtistsJSON[0].Name != "Lady Gaga" ||
		tr.AlbumArtistsJSON[1].Name != "Bruno Mars" {
		t.Errorf("albumArtistsJSON = %+v, want [Lady Gaga Bruno Mars]", tr.AlbumArtistsJSON)
	}
	if pf.Album.AlbumArtist != "Lady Gaga; Bruno Mars" || len(pf.Album.Artists) != 2 {
		t.Errorf("albumRef = %+v, want TPE2 credit + parts", pf.Album)
	}
	if tr.Genre != "Pop" {
		t.Errorf("genre = %q, want Pop", tr.Genre)
	}
	if len(tr.GenresJSON) != 2 ||
		tr.GenresJSON[0].Name != "Pop" || tr.GenresJSON[1].Name != "Dance" {
		t.Errorf("genresJSON = %+v, want [Pop Dance]", tr.GenresJSON)
	}
}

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

	base := make(map[string]*db.TrackModel, len(paths))
	for _, p := range paths {
		pf, err := parseFile(p)
		if err != nil {
			t.Fatalf("baseline parseFile(%s): %v", p, err)
		}
		base[p] = pf.Track
	}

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
