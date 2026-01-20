package types

// Artist represents a legacy Subsonic artist.
type Artist struct {
	ID             string  `json:"id" xml:"id,attr"`
	Name           string  `json:"name" xml:"name,attr"`
	CoverArt       string  `json:"coverArt,omitempty" xml:"coverArt,attr,omitempty"`
	ArtistImageURL string  `json:"artistImageUrl,omitempty" xml:"artistImageUrl,attr,omitempty"`
	Starred        string  `json:"starred,omitempty" xml:"starred,attr,omitempty"`
	UserRating     int     `json:"userRating,omitempty" xml:"userRating,attr,omitempty"`
	AverageRating  float64 `json:"averageRating,omitempty" xml:"averageRating,attr,omitempty"`
}

// ArtistID3 represents an artist from ID3 tags (OpenSubsonic).
type ArtistID3 struct {
	ID             string   `json:"id" xml:"id,attr"`
	Name           string   `json:"name" xml:"name,attr"`
	CoverArt       string   `json:"coverArt,omitempty" xml:"coverArt,attr,omitempty"`
	ArtistImageURL string   `json:"artistImageUrl,omitempty" xml:"artistImageUrl,attr,omitempty"`
	AlbumCount     int      `json:"albumCount" xml:"albumCount,attr"`
	Starred        string   `json:"starred,omitempty" xml:"starred,attr,omitempty"`
	UserRating     int      `json:"userRating,omitempty" xml:"userRating,attr,omitempty"`
	MusicBrainzID  string   `json:"musicBrainzId,omitempty" xml:"musicBrainzId,attr,omitempty"`
	SortName       string   `json:"sortName,omitempty" xml:"sortName,attr,omitempty"`
	Roles          []string `json:"roles,omitempty" xml:"roles>role,omitempty"`
}

// ArtistWithAlbumsID3 extends ArtistID3 with AlbumID3 entries.
type ArtistWithAlbumsID3 struct {
	ArtistID3
	Album []AlbumID3 `json:"album,omitempty" xml:"album,omitempty"`
}

// ArtistsID3 represents a list of indexed Artists.
type ArtistsID3 struct {
	IgnoredArticles string     `json:"ignoredArticles" xml:"ignoredArticles,attr"`
	Index           []IndexID3 `json:"index,omitempty" xml:"index,omitempty"`
}

// IndexID3 represents an indexed artist list by ID3 tags.
type IndexID3 struct {
	Name   string      `json:"name" xml:"name,attr"`
	Artist []ArtistID3 `json:"artist,omitempty" xml:"artist,omitempty"`
}

// Index represents a standard Subsonic index.
type Index struct {
	Name   string   `json:"name" xml:"name,attr"`
	Artist []Artist `json:"artist,omitempty" xml:"artist,omitempty"`
}

// Indexes represents the structure for the getIndexes response.
type Indexes struct {
	LastModified    int64    `json:"lastModified" xml:"lastModified,attr"`
	IgnoredArticles string   `json:"ignoredArticles" xml:"ignoredArticles,attr"`
	Shortcut        []Artist `json:"shortcut,omitempty" xml:"shortcut,omitempty"`
	Index           []Index  `json:"index,omitempty" xml:"index,omitempty"`
	Child           []Child  `json:"child,omitempty" xml:"child,omitempty"`
}

// ArtistInfo represents artist info (biography etc).
type ArtistInfo struct {
	Biography      string   `json:"biography,omitempty" xml:"biography,omitempty"`
	MusicBrainzID  string   `json:"musicBrainzId,omitempty" xml:"musicBrainzId,omitempty"`
	LastFmURL      string   `json:"lastFmUrl,omitempty" xml:"lastFmUrl,omitempty"`
	SmallImageURL  string   `json:"smallImageUrl,omitempty" xml:"smallImageUrl,omitempty"`
	MediumImageURL string   `json:"mediumImageUrl,omitempty" xml:"mediumImageUrl,omitempty"`
	LargeImageURL  string   `json:"largeImageUrl,omitempty" xml:"largeImageUrl,omitempty"`
	SimilarArtist  []Artist `json:"similarArtist,omitempty" xml:"similarArtist,omitempty"`
}

// ArtistInfo2 represents artist info with ArtistID3 similar artists.
type ArtistInfo2 struct {
	Biography      string      `json:"biography,omitempty" xml:"biography,omitempty"`
	MusicBrainzID  string      `json:"musicBrainzId,omitempty" xml:"musicBrainzId,omitempty"`
	LastFmURL      string      `json:"lastFmUrl,omitempty" xml:"lastFmUrl,omitempty"`
	SmallImageURL  string      `json:"smallImageUrl,omitempty" xml:"smallImageUrl,omitempty"`
	MediumImageURL string      `json:"mediumImageUrl,omitempty" xml:"mediumImageUrl,omitempty"`
	LargeImageURL  string      `json:"largeImageUrl,omitempty" xml:"largeImageUrl,omitempty"`
	SimilarArtist  []ArtistID3 `json:"similarArtist,omitempty" xml:"similarArtist,omitempty"`
}
