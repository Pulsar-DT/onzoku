package types

// Genre represents a genre.
type Genre struct {
	Value      string `json:"value" xml:",chardata"`
	SongCount  int    `json:"songCount" xml:"songCount,attr"`
	AlbumCount int    `json:"albumCount" xml:"albumCount,attr"`
}

// Genres represents a list of genres.
type Genres struct {
	Genre []Genre `json:"genre,omitempty" xml:"genre,omitempty"`
}

// Songs represents a list of songs.
type Songs struct {
	Song []Child `json:"song,omitempty" xml:"song,omitempty"`
}

// Videos represents a list of videos.
type Videos struct {
	Video []Child `json:"video,omitempty" xml:"video,omitempty"`
}

// TopSongs represents a list of top songs.
type TopSongs struct {
	Song []Child `json:"song,omitempty" xml:"song,omitempty"`
}

// SimilarSongs represents a list of similar songs.
type SimilarSongs struct {
	Song []Child `json:"song,omitempty" xml:"song,omitempty"`
}

// SimilarSongs2 represents a list of similar songs (OpenSubsonic).
type SimilarSongs2 struct {
	Song []Child `json:"song,omitempty" xml:"song,omitempty"`
}

// Starred represents starred items (Legacy).
type Starred struct {
	Artist []Artist `json:"artist,omitempty" xml:"artist,omitempty"`
	Album  []Child  `json:"album,omitempty" xml:"album,omitempty"`
	Song   []Child  `json:"song,omitempty" xml:"song,omitempty"`
}

// Starred2 represents starred items (OpenSubsonic).
type Starred2 struct {
	Artist []ArtistID3 `json:"artist,omitempty" xml:"artist,omitempty"`
	Album  []AlbumID3  `json:"album,omitempty" xml:"album,omitempty"`
	Song   []Child     `json:"song,omitempty" xml:"song,omitempty"`
}
