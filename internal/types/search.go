package types

// SearchResult2 represents the response for search2.
type SearchResult2 struct {
	Artist []Artist `json:"artist,omitempty" xml:"artist,omitempty"`
	Album  []Child  `json:"album,omitempty" xml:"album,omitempty"`
	Song   []Child  `json:"song,omitempty" xml:"song,omitempty"`
}

// SearchResult3 represents the response for search3 (OpenSubsonic).
type SearchResult3 struct {
	Artist []ArtistID3 `json:"artist,omitempty" xml:"artist,omitempty"`
	Album  []AlbumID3  `json:"album,omitempty" xml:"album,omitempty"`
	Song   []Child     `json:"song,omitempty" xml:"song,omitempty"`
}
