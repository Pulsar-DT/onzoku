package types

// Lyrics represents song lyrics.
type Lyrics struct {
	Artist string `json:"artist,omitempty" xml:"artist,attr,omitempty"`
	Title  string `json:"title,omitempty" xml:"title,attr,omitempty"`
	Value  string `json:"value" xml:",chardata"`
}

// line at 0 ms keeps its attribute (v1 payloads). End is sent only
type Line struct {
	Start *int   `json:"start,omitempty" xml:"start,attr,omitempty"`
	End   *int   `json:"end,omitempty" xml:"end,attr,omitempty"`
	Type  string `json:"type,omitempty" xml:"type,attr,omitempty"`
	Value string `json:"value" xml:",chardata"`
}

// Cue is one word/syllable timestamp inside a CueLine.
type Cue struct {
	Start     int    `json:"start" xml:"start,attr"`
	End       int    `json:"end" xml:"end,attr"`
	ByteStart int    `json:"byteStart" xml:"byteStart,attr"`
	ByteEnd   int    `json:"byteEnd" xml:"byteEnd,attr"`
	Value     string `json:"value" xml:",chardata"`
}

// CueLine carries word-level timing for one line (referenced by Index).
type CueLine struct {
	Index   int    `json:"index" xml:"index,attr"`
	AgentID string `json:"agentId,omitempty" xml:"agentId,attr,omitempty"`
	Role    string `json:"role,omitempty" xml:"role,attr,omitempty"`
	Start   int    `json:"start" xml:"start,attr"`
	End     int    `json:"end" xml:"end,attr"`
	Value   string `json:"value" xml:"value,attr"`
	Cue     []Cue  `json:"cue,omitempty" xml:"cue"`
}

// Agent is one voice of a multi-voice track.
type Agent struct {
	ID   string `json:"id" xml:"id,attr"`
	Name string `json:"name,omitempty" xml:"name,attr,omitempty"`
	Role string `json:"role" xml:"role,attr"`
}

// StructuredLyrics represents structured lyrics.
type StructuredLyrics struct {
	DisplayArtist string    `json:"displayArtist,omitempty" xml:"displayArtist,attr,omitempty"`
	DisplayTitle  string    `json:"displayTitle,omitempty" xml:"displayTitle,attr,omitempty"`
	Lang          string    `json:"lang" xml:"lang,attr"`
	Offset        int       `json:"offset,omitempty" xml:"offset,attr,omitempty"`
	Synced        bool      `json:"synced" xml:"synced,attr"`
	Kind          string    `json:"kind,omitempty" xml:"kind,attr,omitempty"`
	Agents        []Agent   `json:"agents,omitempty" xml:"agents,omitempty"`
	Line          []Line    `json:"line" xml:"line"`
	CueLine       []CueLine `json:"cueLine,omitempty" xml:"cueLine,omitempty"`
	Source        string    `json:"source,omitempty" xml:"source,attr,omitempty"`
	Timing        string    `json:"timing,omitempty" xml:"timing,attr,omitempty"`
	Instrumental  bool      `json:"instrumental,omitempty" xml:"instrumental,attr,omitempty"`
}

// LyricsList represents a list of structured lyrics (getLyricsBySongId) or a list of plain lyrics (getLyricsByArtist).
type LyricsList struct {
	StructuredLyrics []StructuredLyrics `json:"structuredLyrics,omitempty" xml:"structuredLyrics,omitempty"`
	Lyrics           []Lyrics           `json:"lyrics,omitempty" xml:"lyrics,omitempty"`
}
