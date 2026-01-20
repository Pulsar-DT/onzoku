package types

// Lyrics represents song lyrics.
type Lyrics struct {
	Artist string `json:"artist,omitempty" xml:"artist,attr,omitempty"`
	Title  string `json:"title,omitempty" xml:"title,attr,omitempty"`
	Value  string `json:"value" xml:",chardata"` // Inner text
}

// Line represents one line of a song lyric.
type Line struct {
	Start int    `json:"start,omitempty" xml:"start,attr,omitempty"`
	Value string `json:"value" xml:",chardata"` // Inner text
}

// StructuredLyrics represents structured lyrics.
type StructuredLyrics struct {
	DisplayArtist string `json:"displayArtist,omitempty" xml:"displayArtist,attr,omitempty"`
	DisplayTitle  string `json:"displayTitle,omitempty" xml:"displayTitle,attr,omitempty"`
	Lang          string `json:"lang" xml:"lang,attr"`
	Offset        int    `json:"offset,omitempty" xml:"offset,attr,omitempty"`
	Synced        bool   `json:"synced" xml:"synced,attr"`
	Line          []Line `json:"line" xml:"line"`
}

// LyricsList represents a list of structured lyrics.
type LyricsList struct {
	StructuredLyrics []StructuredLyrics `json:"structuredLyrics,omitempty" xml:"structuredLyrics,omitempty"`
}
