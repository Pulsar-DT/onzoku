package types

// AlbumID3 represents an album from ID3 tags.
type AlbumID3 struct {
	ID                  string        `json:"id" xml:"id,attr"`
	Name                string        `json:"name" xml:"name,attr"`
	Version             string        `json:"version,omitempty" xml:"version,attr,omitempty"`
	Artist              string        `json:"artist,omitempty" xml:"artist,attr,omitempty"`
	ArtistID            string        `json:"artistId,omitempty" xml:"artistId,attr,omitempty"`
	CoverArt            string        `json:"coverArt,omitempty" xml:"coverArt,attr,omitempty"`
	SongCount           int           `json:"songCount" xml:"songCount,attr"`
	Duration            int           `json:"duration" xml:"duration,attr"`
	PlayCount           int64         `json:"playCount,omitempty" xml:"playCount,attr,omitempty"`
	Created             string        `json:"created" xml:"created,attr"`
	Starred             string        `json:"starred,omitempty" xml:"starred,attr,omitempty"`
	Year                int           `json:"year,omitempty" xml:"year,attr,omitempty"`
	Genre               string        `json:"genre,omitempty" xml:"genre,attr,omitempty"`
	Played              string        `json:"played,omitempty" xml:"played,attr,omitempty"`
	UserRating          int           `json:"userRating,omitempty" xml:"userRating,attr,omitempty"`
	RecordLabels        []RecordLabel `json:"recordLabels,omitempty" xml:"recordLabels>recordLabel,omitempty"`
	MusicBrainzID       string        `json:"musicBrainzId,omitempty" xml:"musicBrainzId,attr,omitempty"`
	Genres              []ItemGenre   `json:"genres,omitempty" xml:"genres>itemGenre,omitempty"` // Check XML mapping for ItemGenre list
	Artists             []ArtistID3   `json:"artists,omitempty" xml:"artists>artist,omitempty"`
	DisplayArtist       string        `json:"displayArtist,omitempty" xml:"displayArtist,attr,omitempty"`
	ReleaseTypes        []string      `json:"releaseTypes,omitempty" xml:"releaseTypes>releaseType,omitempty"`
	Moods               []string      `json:"moods,omitempty" xml:"moods>mood,omitempty"`
	SortName            string        `json:"sortName,omitempty" xml:"sortName,attr,omitempty"`
	OriginalReleaseDate *ItemDate     `json:"originalReleaseDate,omitempty" xml:"originalReleaseDate,omitempty"`
	ReleaseDate         *ItemDate     `json:"releaseDate,omitempty" xml:"releaseDate,omitempty"`
	IsCompilation       bool          `json:"isCompilation,omitempty" xml:"isCompilation,attr,omitempty"`
	ExplicitStatus      string        `json:"explicitStatus,omitempty" xml:"explicitStatus,attr,omitempty"`
	DiscTitles          []DiscTitle   `json:"discTitles,omitempty" xml:"discTitles>discTitle,omitempty"`
}

// AlbumID3WithSongs extends AlbumID3 with song entries.
type AlbumID3WithSongs struct {
	AlbumID3
	Song []Child `json:"song,omitempty" xml:"song,omitempty"`
}

// AlbumList represents a list of albums (as Child objects).
type AlbumList struct {
	Album []Child `json:"album,omitempty" xml:"album,omitempty"`
}

// AlbumList2 represents a list of albums (as AlbumID3 objects).
type AlbumList2 struct {
	Album []AlbumID3 `json:"album,omitempty" xml:"album,omitempty"`
}

// AlbumInfo represents album info.
type AlbumInfo struct {
	Notes          string `json:"notes,omitempty" xml:"notes,omitempty"`
	MusicBrainzID  string `json:"musicBrainzId,omitempty" xml:"musicBrainzId,omitempty"`
	LastFmURL      string `json:"lastFmUrl,omitempty" xml:"lastFmUrl,omitempty"`
	SmallImageURL  string `json:"smallImageUrl,omitempty" xml:"smallImageUrl,omitempty"`
	MediumImageURL string `json:"mediumImageUrl,omitempty" xml:"mediumImageUrl,omitempty"`
	LargeImageURL  string `json:"largeImageUrl,omitempty" xml:"largeImageUrl,omitempty"`
}
