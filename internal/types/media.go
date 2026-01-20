package types

// Child represents a media file (song, video, etc.) or directory.
type Child struct {
	ID                    string        `json:"id" xml:"id,attr"`
	Parent                string        `json:"parent,omitempty" xml:"parent,attr,omitempty"`
	IsDir                 bool          `json:"isDir" xml:"isDir,attr"`
	Title                 string        `json:"title" xml:"title,attr"`
	Album                 string        `json:"album,omitempty" xml:"album,attr,omitempty"`
	Artist                string        `json:"artist,omitempty" xml:"artist,attr,omitempty"`
	Track                 int           `json:"track,omitempty" xml:"track,attr,omitempty"`
	Year                  int           `json:"year,omitempty" xml:"year,attr,omitempty"`
	Genre                 string        `json:"genre,omitempty" xml:"genre,attr,omitempty"`
	CoverArt              string        `json:"coverArt,omitempty" xml:"coverArt,attr,omitempty"`
	Size                  int64         `json:"size,omitempty" xml:"size,attr,omitempty"`
	ContentType           string        `json:"contentType,omitempty" xml:"contentType,attr,omitempty"`
	Suffix                string        `json:"suffix,omitempty" xml:"suffix,attr,omitempty"`
	TranscodedContentType string        `json:"transcodedContentType,omitempty" xml:"transcodedContentType,attr,omitempty"`
	TranscodedSuffix      string        `json:"transcodedSuffix,omitempty" xml:"transcodedSuffix,attr,omitempty"`
	Duration              int           `json:"duration,omitempty" xml:"duration,attr,omitempty"`
	BitRate               int           `json:"bitRate,omitempty" xml:"bitRate,attr,omitempty"`
	BitDepth              int           `json:"bitDepth,omitempty" xml:"bitDepth,attr,omitempty"`
	SamplingRate          int           `json:"samplingRate,omitempty" xml:"samplingRate,attr,omitempty"`
	ChannelCount          int           `json:"channelCount,omitempty" xml:"channelCount,attr,omitempty"`
	Path                  string        `json:"path,omitempty" xml:"path,attr,omitempty"`
	IsVideo               bool          `json:"isVideo,omitempty" xml:"isVideo,attr,omitempty"`
	UserRating            int           `json:"userRating,omitempty" xml:"userRating,attr,omitempty"`
	AverageRating         float64       `json:"averageRating,omitempty" xml:"averageRating,attr,omitempty"`
	PlayCount             int64         `json:"playCount,omitempty" xml:"playCount,attr,omitempty"`
	DiscNumber            int           `json:"discNumber,omitempty" xml:"discNumber,attr,omitempty"`
	Created               string        `json:"created,omitempty" xml:"created,attr,omitempty"`
	Starred               string        `json:"starred,omitempty" xml:"starred,attr,omitempty"`
	AlbumID               string        `json:"albumId,omitempty" xml:"albumId,attr,omitempty"`
	ArtistID              string        `json:"artistId,omitempty" xml:"artistId,attr,omitempty"`
	Type                  string        `json:"type,omitempty" xml:"type,attr,omitempty"`
	MediaType             string        `json:"mediaType,omitempty" xml:"mediaType,attr,omitempty"`
	BookmarkPosition      int64         `json:"bookmarkPosition,omitempty" xml:"bookmarkPosition,attr,omitempty"`
	OriginalWidth         int           `json:"originalWidth,omitempty" xml:"originalWidth,attr,omitempty"`
	OriginalHeight        int           `json:"originalHeight,omitempty" xml:"originalHeight,attr,omitempty"`
	Played                string        `json:"played,omitempty" xml:"played,attr,omitempty"`
	BPM                   int           `json:"bpm,omitempty" xml:"bpm,attr,omitempty"`
	Comment               string        `json:"comment,omitempty" xml:"comment,attr,omitempty"`
	SortName              string        `json:"sortName,omitempty" xml:"sortName,attr,omitempty"`
	MusicBrainzID         string        `json:"musicBrainzId,omitempty" xml:"musicBrainzId,attr,omitempty"`
	ISRC                  []string      `json:"isrc,omitempty" xml:"isrc>isrc,omitempty"` // Assuming wrapper
	Genres                []ItemGenre   `json:"genres,omitempty" xml:"genres>itemGenre,omitempty"`
	Artists               []ArtistID3   `json:"artists,omitempty" xml:"artists>artist,omitempty"`
	DisplayArtist         string        `json:"displayArtist,omitempty" xml:"displayArtist,attr,omitempty"`
	AlbumArtists          []ArtistID3   `json:"albumArtists,omitempty" xml:"albumArtists>artist,omitempty"`
	DisplayAlbumArtist    string        `json:"displayAlbumArtist,omitempty" xml:"displayAlbumArtist,attr,omitempty"`
	Contributors          []Contributor `json:"contributors,omitempty" xml:"contributors>contributor,omitempty"`
	DisplayComposer       string        `json:"displayComposer,omitempty" xml:"displayComposer,attr,omitempty"`
	Moods                 []string      `json:"moods,omitempty" xml:"moods>mood,omitempty"`
	ReplayGain            *ReplayGain   `json:"replayGain,omitempty" xml:"replayGain,omitempty"`
	ExplicitStatus        string        `json:"explicitStatus,omitempty" xml:"explicitStatus,attr,omitempty"`
}

// Contributor represents a contributor artist for a song or an album.
type Contributor struct {
	Role    string    `json:"role" xml:"role,attr"`
	SubRole string    `json:"subRole,omitempty" xml:"subRole,attr,omitempty"`
	Artist  ArtistID3 `json:"artist" xml:"artist"`
}

// NowPlayingEntry represents a currently playing entry.
type NowPlayingEntry struct {
	Child
	Username   string `json:"username" xml:"username,attr"`
	MinutesAgo int    `json:"minutesAgo" xml:"minutesAgo,attr"`
	PlayerID   int    `json:"playerId" xml:"playerId,attr"`
	PlayerName string `json:"playerName,omitempty" xml:"playerName,attr,omitempty"`
}

// NowPlaying represents the response for getNowPlaying.
type NowPlaying struct {
	Entry []NowPlayingEntry `json:"entry,omitempty" xml:"entry,omitempty"`
}

// Directory represents a music directory.
type Directory struct {
	ID            string  `json:"id" xml:"id,attr"`
	Parent        string  `json:"parent,omitempty" xml:"parent,attr,omitempty"`
	Name          string  `json:"name" xml:"name,attr"`
	Starred       string  `json:"starred,omitempty" xml:"starred,attr,omitempty"`
	UserRating    int     `json:"userRating,omitempty" xml:"userRating,attr,omitempty"`
	AverageRating float64 `json:"averageRating,omitempty" xml:"averageRating,attr,omitempty"`
	PlayCount     int64   `json:"playCount,omitempty" xml:"playCount,attr,omitempty"`
	Child         []Child `json:"child,omitempty" xml:"child,omitempty"`
}
