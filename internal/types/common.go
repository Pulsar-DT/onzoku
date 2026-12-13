package types

// ItemGenre represents a genre in a list of genres for an item.
type ItemGenre struct {
	Name string `json:"name" xml:"name,attr"`
}

// ItemDate represents a date for a media item that may be just a year, or year-month, or full date.
type ItemDate struct {
	Year  int `json:"year,omitempty" xml:"year,attr,omitempty"`
	Month int `json:"month,omitempty" xml:"month,attr,omitempty"`
	Day   int `json:"day,omitempty" xml:"day,attr,omitempty"`
}

// RecordLabel represents a record label for an album.
type RecordLabel struct {
	Name string `json:"name" xml:"name,attr"`
}

// DiscTitle represents a disc title for an album.
type DiscTitle struct {
	Disc     int    `json:"disc" xml:"disc,attr"`
	Title    string `json:"title" xml:"title,attr"`
	CoverArt string `json:"coverArt,omitempty" xml:"coverArt,attr,omitempty"`
}

// ReplayGain represents the replay gain data of a song.
type ReplayGain struct {
	TrackGain    float64 `json:"trackGain,omitempty" xml:"trackGain,attr,omitempty"`
	AlbumGain    float64 `json:"albumGain,omitempty" xml:"albumGain,attr,omitempty"`
	TrackPeak    float64 `json:"trackPeak,omitempty" xml:"trackPeak,attr,omitempty"`
	AlbumPeak    float64 `json:"albumPeak,omitempty" xml:"albumPeak,attr,omitempty"`
	BaseGain     float64 `json:"baseGain,omitempty" xml:"baseGain,attr,omitempty"`
	FallbackGain float64 `json:"fallbackGain,omitempty" xml:"fallbackGain,attr,omitempty"`
}

// Error represents a Subsonic error.
type Error struct {
	Code    int    `json:"code" xml:"code,attr"`
	Message string `json:"message,omitempty" xml:"message,attr,omitempty"`
	HelpURL string `json:"helpUrl,omitempty" xml:"helpUrl,attr,omitempty"`
}
