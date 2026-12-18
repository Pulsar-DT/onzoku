package types

import (
	"encoding/json"
	"encoding/xml"
	"strings"
	"testing"
)

func TestOpenSubsonicFlatXMLElementsAndOmitempty(t *testing.T) {
	child := Child{
		ID:       "s-1",
		Title:    "Track",
		ISRC:     []string{"USRC17607839", "USRC17607840"},
		Genres:   []ItemGenre{{Name: "Electronic"}, {Name: "Ambient"}},
		Artists:  []ArtistID3{{ID: "ar-1", Name: "Artist One"}},
		AlbumArtists: []ArtistID3{{ID: "aa-1", Name: "Album Artist"}},
		Moods:    []string{"chill", "night"},
	}

	xmlBytes, err := xml.Marshal(child)
	if err != nil {
		t.Fatalf("xml.Marshal(child): %v", err)
	}
	xmlStr := string(xmlBytes)
	for _, want := range []string{
		`<isrc>USRC17607839</isrc><isrc>USRC17607840</isrc>`,
		`<genres name="Electronic"></genres><genres name="Ambient"></genres>`,
		`<artists id="ar-1" name="Artist One"`,
		`<albumArtists id="aa-1" name="Album Artist"`,
		`<moods>chill</moods><moods>night</moods>`,
	} {
		if !strings.Contains(xmlStr, want) {
			t.Fatalf("Child XML missing flat repeated element %q; got:\n%s", want, xmlStr)
		}
	}
	for _, forbidden := range []string{"<itemGenre", "<itemMood", "<itemISRC", "<artist ", "played=", "<replayGain"} {
		if strings.Contains(xmlStr, forbidden) {
			t.Fatalf("Child XML unexpectedly contained %q; got:\n%s", forbidden, xmlStr)
		}
	}

	jsonBytes, err := json.Marshal(child)
	if err != nil {
		t.Fatalf("json.Marshal(child): %v", err)
	}
	var jm map[string]any
	if err := json.Unmarshal(jsonBytes, &jm); err != nil {
		t.Fatalf("json.Unmarshal(child): %v", err)
	}
	for _, key := range []string{"isrc", "genres", "artists", "albumArtists", "moods"} {
		if _, ok := jm[key]; !ok {
			t.Fatalf("Child JSON missing %q: %s", key, jsonBytes)
		}
	}
	for _, omitted := range []string{"played", "replayGain"} {
		if _, ok := jm[omitted]; ok {
			t.Fatalf("Child JSON unexpectedly included %q when empty: %s", omitted, jsonBytes)
		}
	}

	// Verify AlbumID3 repeated elements & Played omitempty.
	album := AlbumID3{
		ID:           "al-1",
		Name:         "Album",
		RecordLabels: []RecordLabel{{Name: "Warp"}},
		Genres:       []ItemGenre{{Name: "IDM"}},
		Artists:      []ArtistID3{{ID: "ar-1", Name: "Artist One"}},
		ReleaseTypes: []string{"Album", "LP"},
		Moods:        []string{"dreamy"},
		DiscTitles:   []DiscTitle{{Disc: 1, Title: "Disc One"}},
	}
	albumXMLBytes, err := xml.Marshal(album)
	if err != nil {
		t.Fatalf("xml.Marshal(album): %v", err)
	}
	albumXML := string(albumXMLBytes)
	for _, want := range []string{
		`<recordLabels name="Warp"></recordLabels>`,
		`<genres name="IDM"></genres>`,
		`<artists id="ar-1" name="Artist One"`,
		`<releaseTypes>Album</releaseTypes><releaseTypes>LP</releaseTypes>`,
		`<moods>dreamy</moods>`,
		`<discTitles disc="1" title="Disc One"></discTitles>`,
	} {
		if !strings.Contains(albumXML, want) {
			t.Fatalf("AlbumID3 XML missing %q; got:\n%s", want, albumXML)
		}
	}
	if strings.Contains(albumXML, "played=") {
		t.Fatalf("AlbumID3 XML unexpectedly contained played when empty: %s", albumXML)
	}

	// Verify ArtistID3 repeated flat <roles>.
	artist := ArtistID3{ID: "ar-1", Name: "Artist", Roles: []string{"artist", "composer"}}
	artistXMLBytes, err := xml.Marshal(artist)
	if err != nil {
		t.Fatalf("xml.Marshal(artist): %v", err)
	}
	if !strings.Contains(string(artistXMLBytes), `<roles>artist</roles><roles>composer</roles>`) {
		t.Fatalf("ArtistID3 XML missing flat <roles>: %s", artistXMLBytes)
	}
}

func TestJukeboxStatusGainSerialization(t *testing.T) {
	st := JukeboxStatus{
		CurrentIndex: 2,
		Playing:      true,
		Gain:         0.75,
		Position:     42,
	}
	xmlBytes, err := xml.Marshal(st)
	if err != nil {
		t.Fatalf("xml.Marshal: %v", err)
	}
	if !strings.Contains(string(xmlBytes), `gain="0.75"`) {
		t.Fatalf("expected XML gain=\"0.75\", got %s", xmlBytes)
	}
	if strings.Contains(string(xmlBytes), `volume=`) {
		t.Fatalf("unexpected volume attribute in XML: %s", xmlBytes)
	}

	jsonBytes, err := json.Marshal(st)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(jsonBytes, &m); err != nil {
		t.Fatalf("json.Unmarshal: %v", err)
	}
	if got, ok := m["gain"].(float64); !ok || got != 0.75 {
		t.Fatalf("expected JSON gain=0.75, got %v (%s)", m["gain"], jsonBytes)
	}
	if _, hasVol := m["volume"]; hasVol {
		t.Fatalf("unexpected volume key in JSON: %s", jsonBytes)
	}
}
