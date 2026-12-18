package types

// AlbumID3 represents an album from ID3 tags.
type AlbumID3 struct {
	ID                        string        `json:"id" xml:"id,attr"`
	Name                      string        `json:"name" xml:"name,attr"`
	Version                   string        `json:"version" xml:"version,attr"`
	Artist                    string        `json:"artist" xml:"artist,attr"`
	ArtistID                  string        `json:"artistId" xml:"artistId,attr"`
	CoverArt                  string        `json:"coverArt" xml:"coverArt,attr"`
	SongCount                 int           `json:"songCount" xml:"songCount,attr"`
	Duration                  int           `json:"duration" xml:"duration,attr"`
	PlayCount                 int64         `json:"playCount" xml:"playCount,attr"`
	Created                   string        `json:"created" xml:"created,attr"`
	Starred                   string        `json:"starred,omitempty" xml:"starred,attr,omitempty"`
	Year                      int           `json:"year" xml:"year,attr"`
	Genre                     string        `json:"genre" xml:"genre,attr"`
	Played                    string        `json:"played,omitempty" xml:"played,attr,omitempty"`
	UserRating                int           `json:"userRating" xml:"userRating,attr"`
	RecordLabels              []RecordLabel `json:"recordLabels" xml:"recordLabels,omitempty"`
	MusicBrainzID             string        `json:"musicBrainzId" xml:"musicBrainzId,attr"`
	Genres                    []ItemGenre   `json:"genres" xml:"genres,omitempty"`
	Artists                   []ArtistID3   `json:"artists" xml:"artists,omitempty"`
	DisplayArtist             string        `json:"displayArtist" xml:"displayArtist,attr"`
	ReleaseTypes              []string      `json:"releaseTypes" xml:"releaseTypes,omitempty"`
	Moods                     []string      `json:"moods" xml:"moods,omitempty"`
	SortName                  string        `json:"sortName" xml:"sortName,attr"`
	OriginalReleaseDate       *ItemDate     `json:"originalReleaseDate" xml:"originalReleaseDate"`
	ReleaseDate               *ItemDate     `json:"releaseDate" xml:"releaseDate"`
	IsCompilation             bool          `json:"isCompilation" xml:"isCompilation,attr"`
	ExplicitStatus            string        `json:"explicitStatus" xml:"explicitStatus,attr"`
	DiscTitles                []DiscTitle   `json:"discTitles" xml:"discTitles,omitempty"`
	LibraryID                 int           `json:"musicFolderId,omitempty" xml:"musicFolderId,attr,omitempty"`
	EnrichedReleaseType       string        `json:"enrichedReleaseType,omitempty" xml:"enrichedReleaseType,attr,omitempty"`
	EnrichedReleaseTypeSource string        `json:"enrichedReleaseTypeSource,omitempty" xml:"enrichedReleaseTypeSource,attr,omitempty"`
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
