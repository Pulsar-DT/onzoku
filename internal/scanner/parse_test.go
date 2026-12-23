package scanner

import (
	"errors"
	"testing"

	"github.com/pulsar-dt/onzoku/internal/db"
)

func TestClassify(t *testing.T) {
	cases := map[string]string{
		"flac": "audio", "mp3": "audio", "ogg": "audio", "opus": "audio",
		"m4a": "audio", "aac": "audio", "wav": "audio", "aiff": "audio",
		"ape": "audio", "wv": "audio", "dsf": "audio",
		"jpg": "art", "jpeg": "art", "png": "art", "webp": "art",
		"lrc": "lrc",
		"txt": "other", "md5": "other", "": "other",
	}
	for ext, want := range cases {
		if got := Classify(ext); got != want {
			t.Errorf("Classify(%q) = %q, want %q", ext, got, want)
		}
	}
}

func TestSplitArtists(t *testing.T) {
	got := splitArtists("Radiohead")
	if len(got) != 1 || got[0].Name != "Radiohead" || got[0].Role != "" {
		t.Errorf("single: %+v", got)
	}

	got = splitArtists("A feat. B")
	if len(got) != 2 {
		t.Fatalf("feat: len=%d %+v", len(got), got)
	}
	if got[0].Name != "A" || got[0].Role != "" {
		t.Errorf("feat main: %+v", got[0])
	}
	if got[1].Name != "B" || got[1].Role != "feat" {
		t.Errorf("feat second: %+v", got[1])
	}

	got = splitArtists("A feat. B with C")
	if len(got) != 3 {
		t.Fatalf("multi: len=%d %+v", len(got), got)
	}
	if got[0].Name != "A" || got[1].Name != "B" || got[2].Name != "C" {
		t.Errorf("multi names: %+v", got)
	}
	if got[1].Role != "feat" || got[2].Role != "with" {
		t.Errorf("multi roles: %+v", got)
	}

	got = splitArtists("X ft. Y")
	if len(got) != 2 || got[1].Role != "ft" {
		t.Errorf("ft: %+v", got)
	}

	got = splitArtists("A Feat. B")
	if len(got) != 2 || got[0].Name != "A" {
		t.Errorf("case: %+v", got)
	}
}

func TestSplitFeaturingTurkishI(t *testing.T) {
	// Turkish capital I with dot (\u0130) expands from 2 bytes to 3 bytes under strings.ToLower.
	got := splitArtists("İstanbul feat. Artist")
	if len(got) != 2 {
		t.Fatalf("len = %d, want 2: %+v", len(got), got)
	}
	if got[0].Name != "İstanbul" || got[0].Role != "" {
		t.Errorf("first = %+v, want İstanbul", got[0])
	}
	if got[1].Name != "Artist" || got[1].Role != "feat" {
		t.Errorf("second = %+v, want Artist (feat)", got[1])
	}

	got = splitArtists("İİİİ ft. Şarkıcı with İkinci")
	if len(got) != 3 {
		t.Fatalf("len = %d, want 3: %+v", len(got), got)
	}
	if got[0].Name != "İİİİ" || got[1].Name != "Şarkıcı" || got[1].Role != "ft" || got[2].Name != "İkinci" || got[2].Role != "with" {
		t.Errorf("multi unicode = %+v", got)
	}
}

func TestSplitArtistsSeparators(t *testing.T) {
	got := splitArtists("Lady Gaga; Bruno Mars")
	if len(got) != 2 || got[0].Name != "Lady Gaga" || got[1].Name != "Bruno Mars" {
		t.Fatalf("semicolon: %+v", got)
	}

	got = splitArtists("DJ A / DJ B")
	if len(got) != 2 || got[0].Name != "DJ A" || got[1].Name != "DJ B" {
		t.Fatalf("slash: %+v", got)
	}

	got = splitArtists("A; B feat. C")
	if len(got) != 3 || got[0].Name != "A" || got[1].Name != "B" || got[2].Name != "C" {
		t.Fatalf("combo: %+v", got)
	}
	if got[2].Role != "feat" {
		t.Errorf("combo role = %q, want feat", got[2].Role)
	}

	got = splitArtists("Lady Gaga; lady gaga; Bruno Mars")
	if len(got) != 2 || got[0].Name != "Lady Gaga" || got[1].Name != "Bruno Mars" {
		t.Fatalf("dedupe: %+v", got)
	}

	got = splitArtists("A; ; B")
	if len(got) != 2 {
		t.Fatalf("empty segments: %+v", got)
	}
}

func TestFormatDisplayArtists(t *testing.T) {
	if got := formatDisplayArtists(nil); got != "Unknown Artist" {
		t.Errorf("empty = %q, want Unknown Artist", got)
	}
	if got := formatDisplayArtists([]string{"Radiohead"}); got != "Radiohead" {
		t.Errorf("single = %q, want Radiohead", got)
	}
	if got := formatDisplayArtists([]string{"Lady Gaga", "Bruno Mars"}); got != "Lady Gaga & Bruno Mars" {
		t.Errorf("two = %q, want Lady Gaga & Bruno Mars", got)
	}
	if got := formatDisplayArtists([]string{"A", "B", "C"}); got != "A, B & C" {
		t.Errorf("three = %q, want A, B & C", got)
	}
}

func TestComposerNames(t *testing.T) {
	if got := formatDisplayNames(composerNames(nil)); got != "" {
		t.Errorf("absent = %q, want empty (absence is real)", got)
	}
	if got := formatDisplayNames(composerNames([]string{"Composer One"})); got != "Composer One" {
		t.Errorf("single = %q, want Composer One", got)
	}
	one := []string{"Brian Thompson; Charles Miller; Harold Ray Brown"}
	if got := formatDisplayNames(composerNames(one)); got != "Brian Thompson, Charles Miller & Harold Ray Brown" {
		t.Errorf("multi = %q, want 'A, B & C'", got)
	}
	multi := []string{"A / B; a", "C"}
	if got := composerNames(multi); len(got) != 3 || got[0] != "A" || got[1] != "B" || got[2] != "C" {
		t.Errorf("split+dedupe = %v, want [A B C]", got)
	}
	if got := composerNames([]string{";  X  ; ;"}); len(got) != 1 || got[0] != "X" {
		t.Errorf("trim = %v, want [X]", got)
	}
}

func TestStripLeadingArticle(t *testing.T) {
	cases := map[string]string{
		"The Wire":      "the Wire",
		"A Day":         "a Day",
		"An Hour":       "an Hour",
		"El Paso":       "el Paso",
		"No Article":    "No Article",
		"The":           "The",
		"the lowercase": "the lowercase",
	}
	for in, want := range cases {
		if got := stripLeadingArticle(in); got != want {
			t.Errorf("stripLeadingArticle(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestParseTrackNumber(t *testing.T) {
	if got := parseTrackNumber("3/12"); got != 3 {
		t.Errorf("3/12 = %d, want 3", got)
	}
	if got := parseTrackNumber("7"); got != 7 {
		t.Errorf("7 = %d, want 7", got)
	}
	if got := parseTrackNumber(""); got != 0 {
		t.Errorf("empty = %d, want 0", got)
	}
	if got := parseTrackNumber("abc"); got != 0 {
		t.Errorf("abc = %d, want 0", got)
	}
}

func TestParseYear(t *testing.T) {
	cases := map[string]int{
		"2001":      2001,
		"2001/2002": 2001,
		"1999-":     1999,
		"":          0,
		"25":        0,
		"9999":      0,
		"2100":      2100,
		"1234":      0,
	}
	for in, want := range cases {
		if got := parseYear(in); got != want {
			t.Errorf("parseYear(%q) = %d, want %d", in, got, want)
		}
	}
}

func TestParseDateValue(t *testing.T) {
	cases := map[string]string{
		"2021-06-15":         "2021-06-15",
		"2021-06":            "2021-06",
		"2021":               "2021",
		"1964-11":            "1964-11",
		"2021/6/7":           "2021-06-07",
		"2021.06.07":         "2021-06-07",
		"2021 6 7":           "2021-06-07",
		" 2021 ":             "2021",
		"2001/2002":          "",
		"2021-13":            "",
		"2021-00":            "",
		"2021-06-32":         "",
		"2021-06-00":         "",
		"999-06":             "",
		"10000":              "",
		"2021-06-15-extra":   "",
		"abc":                "",
		"":                   "",
		"2021-06-15/2022-01": "",
	}
	for in, want := range cases {
		if got := parseDateValue(in); got != want {
			t.Errorf("parseDateValue(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestPickDateMode(t *testing.T) {
	rows := []db.NameCount{
		{AlbumID: "a", Name: "2021", Count: 10},
		{AlbumID: "a", Name: "2021-06-15", Count: 1},
	}
	m, err := pickDateMode(rows, nil)
	if err != nil || m["a"] != "2021" {
		t.Errorf("majority: got %v err %v, want 2021", m, err)
	}

	rows = []db.NameCount{
		{AlbumID: "b", Name: "2021", Count: 5},
		{AlbumID: "b", Name: "2021-06", Count: 5},
	}
	m, _ = pickDateMode(rows, nil)
	if m["b"] != "2021-06" {
		t.Errorf("precision tie-break: got %q, want 2021-06", m["b"])
	}

	rows = []db.NameCount{
		{AlbumID: "c", Name: "2021-06", Count: 3},
		{AlbumID: "c", Name: "2021-07", Count: 3},
	}
	m, _ = pickDateMode(rows, nil)
	if m["c"] != "2021-07" {
		t.Errorf("later-date tie-break: got %q, want 2021-07", m["c"])
	}

	rows = []db.NameCount{
		{AlbumID: "c", Name: "2021-07", Count: 3},
		{AlbumID: "d", Name: "1999", Count: 1},
	}
	m, _ = pickDateMode(rows, nil)
	if m["c"] != "2021-07" || m["d"] != "1999" {
		t.Errorf("per-album: got %v", m)
	}
	if _, err := pickDateMode(nil, errors.New("x")); err == nil {
		t.Error("err not passed through")
	}
	if m, _ := pickDateMode(nil, nil); len(m) != 0 {
		t.Errorf("empty rows: got %v", m)
	}
}

func TestParseReplayGain(t *testing.T) {
	cases := map[string]float64{
		"-8.5 dB": -8.5,
		"0.95":    0.95,
		"2.1 dB":  2.1,
		"":        0,
		"abc":     0,
	}
	for in, want := range cases {
		if got := parseReplayGain(in); got != want {
			t.Errorf("parseReplayGain(%q) = %v, want %v", in, got, want)
		}
	}
}

func TestParseExplicit(t *testing.T) {
	if got := parseExplicit("true"); got != "explicit" {
		t.Errorf("true = %q, want explicit", got)
	}
	if got := parseExplicit("1"); got != "explicit" {
		t.Errorf("1 = %q, want explicit", got)
	}
	if got := parseExplicit("no"); got != "clean" {
		t.Errorf("no = %q, want clean", got)
	}
	if got := parseExplicit("maybe"); got != "" {
		t.Errorf("maybe = %q, want empty", got)
	}
}

func TestMoodsForGenre(t *testing.T) {
	if got := MoodsForGenre("Rock"); got != "energetic" {
		t.Errorf("Rock = %q, want energetic", got)
	}
	if got := MoodsForGenre("rock (live)"); got != "energetic" {
		t.Errorf("rock (live) = %q, want energetic", got)
	}
	if got := MoodsForGenre("Unknown Genre"); got != "" {
		t.Errorf("Unknown = %q, want empty", got)
	}
	if got := MoodsForGenre(""); got != "" {
		t.Errorf("empty = %q, want empty", got)
	}
}

func TestStableIDs(t *testing.T) {
	a1 := artistID("Foo")
	a2 := artistID("Foo")
	if a1 == "" || a1 != a2 {
		t.Errorf("artistID not stable: %q vs %q", a1, a2)
	}
	if artistID("Foo") != artistID("foo") {
		t.Error("artistID should be case-insensitive")
	}
	if albumID("A", "X", "D") == albumID("B", "X", "D") {
		t.Error("albumID should differ by artist")
	}
	if albumID("A", "X", "A") == albumID("A", "X", "A/X (2026)") {
		t.Error("albumID should differ by directory")
	}
	if albumID("A", "X", "a") == albumID("A", "X", "A") {
		t.Error("albumID should treat directories verbatim")
	}
	if artistID("A") == albumID("A", "X", "D") {
		t.Error("artist and album id should not collide")
	}
}

func TestAlbumDirFor(t *testing.T) {
	cases := map[string]string{
		"/music/Monsune/Sure.flac":                 "/music/Monsune",
		"/music/Monsune/Sure (2026)/02. Sure.flac": "/music/Monsune/Sure (2026)",
		"/music/Artist/Album [E]/CD 1/01. A.flac":  "/music/Artist/Album [E]",
		"/music/Artist/Album/CD 2/02. B.flac":      "/music/Artist/Album",
		"/music/Artist/Album/disc 2/02. B.flac":    "/music/Artist/Album",
		"/music/Artist/Album/Disk3/02. B.flac":     "/music/Artist/Album",
		"/music/Artist/Album/1/02. B.flac":         "/music/Artist/Album",
		"/music/Artist/Deluxe/02. B.flac":          "/music/Artist/Deluxe",
		"/music/Artist/CDs/02. B.flac":             "/music/Artist/CDs",
		"/music/Artist/Compact Disc 1/01. A.flac":  "/music/Artist/Compact Disc 1",
		"/music/Artist/CD/01. A.flac":              "/music/Artist/CD",
		"/music/Artist/Album CD 1 of 2/01. A.flac": "/music/Artist/Album CD 1 of 2",
	}
	for in, want := range cases {
		if got := albumDirFor(in); got != want {
			t.Errorf("albumDirFor(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestParseExplicitFromTags(t *testing.T) {
	cases := []struct {
		name string
		tags map[string][]string
		want string
	}{
		{"empty", nil, ""},
		{"explicit true", map[string][]string{"EXPLICIT": {"true"}}, "explicit"},
		{"explicit yes", map[string][]string{"EXPLICIT": {"YES"}}, "explicit"},
		{"explicit word", map[string][]string{"EXPLICIT": {"explicit"}}, "explicit"},
		{"explicit clean", map[string][]string{"EXPLICIT": {"clean"}}, "clean"},
		{"explicit false", map[string][]string{"EXPLICIT": {"false"}}, "clean"},
		{"explicit 0", map[string][]string{"EXPLICIT": {"0"}}, "clean"},
		{"itunes 1", map[string][]string{"ITUNESADVISORY": {"1"}}, "explicit"},
		{"itunes 4", map[string][]string{"ITUNESADVISORY": {"4"}}, "explicit"},
		{"itunes 2", map[string][]string{"ITUNESADVISORY": {"2"}}, "clean"},
		{"itunes 0 unset", map[string][]string{"ITUNESADVISORY": {"0"}}, ""},
		{"rtng 1", map[string][]string{"RTNG": {"1"}}, "explicit"},
		{"rtng 2", map[string][]string{"RTNG": {"2"}}, "clean"},
		{"advisory word", map[string][]string{"ADVISORY": {"Explicit"}}, "explicit"},
		{"content advisory clean", map[string][]string{"CONTENTADVISORY": {"Clean"}}, "clean"},
		{"custom prefixed", map[string][]string{"TXXX:ITUNESADVISORY": {"1"}}, "explicit"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ParseExplicitFromTags(tc.tags); got != tc.want {
				t.Errorf("ParseExplicitFromTags(%v) = %q, want %q", tc.tags, got, tc.want)
			}
		})
	}
}

func TestRollupAlbumExplicit(t *testing.T) {
	rows := []db.NameCount{
		{AlbumID: "mixed", Name: "clean", Count: 9},
		{AlbumID: "mixed", Name: "explicit", Count: 1},
		{AlbumID: "cleanOnly", Name: "clean", Count: 5},
		{AlbumID: "explicitOnly", Name: "explicit", Count: 2},
	}
	got := rollupAlbumExplicit(rows)
	if got["mixed"] != "explicit" {
		t.Errorf("mixed album = %q, want explicit (any explicit track marks album explicit)", got["mixed"])
	}
	if got["cleanOnly"] != "clean" {
		t.Errorf("cleanOnly album = %q, want clean", got["cleanOnly"])
	}
	if got["explicitOnly"] != "explicit" {
		t.Errorf("explicitOnly album = %q, want explicit", got["explicitOnly"])
	}
}
