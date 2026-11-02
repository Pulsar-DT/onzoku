package scanner

import (
	"testing"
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
	// Single artist, no markers.
	got := splitArtists("Radiohead")
	if len(got) != 1 || got[0].Name != "Radiohead" || got[0].Role != "" {
		t.Errorf("single: %+v", got)
	}

	// feat. marker.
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

	// Multiple markers, mixed.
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

	// ft. marker.
	got = splitArtists("X ft. Y")
	if len(got) != 2 || got[1].Role != "ft" {
		t.Errorf("ft: %+v", got)
	}

	// Case-insensitive marker.
	got = splitArtists("A Feat. B")
	if len(got) != 2 || got[0].Name != "A" {
		t.Errorf("case: %+v", got)
	}
}

func TestStripLeadingArticle(t *testing.T) {
	cases := map[string]string{
		"The Wire":     "the Wire",
		"A Day":        "a Day",
		"An Hour":      "an Hour",
		"El Paso":      "el Paso",
		"No Article":   "No Article",
		"The":          "The", // only the article, no-op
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
		"2001":   2001,
		"2001/2002": 2001,
		"1999-":  1999,
		"":       0,
		"25":     0, // too short
		"9999":   0, // > 2100
		"2100":   2100,
		"1234":   0, // < 1900
	}
	for in, want := range cases {
		if got := parseYear(in); got != want {
			t.Errorf("parseYear(%q) = %d, want %d", in, got, want)
		}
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
	// Deterministic: a fixed input maps to a fixed non-empty id.
	a1 := artistID("Foo")
	a2 := artistID("Foo")
	if a1 == "" || a1 != a2 {
		t.Errorf("artistID not stable: %q vs %q", a1, a2)
	}
	// Case-insensitive.
	if artistID("Foo") != artistID("foo") {
		t.Error("artistID should be case-insensitive")
	}
	// Album id differs by artist.
	if albumID("A", "X") == albumID("B", "X") {
		t.Error("albumID should differ by artist")
	}
	// Different entities don't collide.
	if artistID("A") == albumID("A", "X") {
		t.Error("artist and album id should not collide")
	}
}
