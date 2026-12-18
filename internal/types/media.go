package types

// Child represents a media file (song, video, etc.) or directory.
type Child struct {
	ID                    string        `json:"id" xml:"id,attr"`
	Parent                string        `json:"parent" xml:"parent,attr"`
	IsDir                 bool          `json:"isDir" xml:"isDir,attr"`
	Title                 string        `json:"title" xml:"title,attr"`
	Album                 string        `json:"album" xml:"album,attr"`
	Artist                string        `json:"artist" xml:"artist,attr"`
	Track                 int           `json:"track" xml:"track,attr"`
	Year                  int           `json:"year" xml:"year,attr"`
	Genre                 string        `json:"genre" xml:"genre,attr"`
	CoverArt              string        `json:"coverArt" xml:"coverArt,attr"`
	Size                  int64         `json:"size" xml:"size,attr"`
	ContentType           string        `json:"contentType" xml:"contentType,attr"`
	Suffix                string        `json:"suffix" xml:"suffix,attr"`
	TranscodedContentType string        `json:"transcodedContentType,omitempty" xml:"transcodedContentType,attr,omitempty"`
	TranscodedSuffix      string        `json:"transcodedSuffix,omitempty" xml:"transcodedSuffix,attr,omitempty"`
	Duration              int           `json:"duration" xml:"duration,attr"`
	BitRate               int           `json:"bitRate" xml:"bitRate,attr"`
	BitDepth              int           `json:"bitDepth" xml:"bitDepth,attr"`
	SamplingRate          int           `json:"samplingRate" xml:"samplingRate,attr"`
	ChannelCount          int           `json:"channelCount" xml:"channelCount,attr"`
	Path                  string        `json:"path" xml:"path,attr"`
	IsVideo               bool          `json:"isVideo" xml:"isVideo,attr"`
	UserRating            int           `json:"userRating" xml:"userRating,attr"`
	AverageRating         float64       `json:"averageRating" xml:"averageRating,attr"`
	PlayCount             int64         `json:"playCount" xml:"playCount,attr"`
	DiscNumber            int           `json:"discNumber" xml:"discNumber,attr"`
	Created               string        `json:"created" xml:"created,attr"`
	Starred               string        `json:"starred,omitempty" xml:"starred,attr,omitempty"`
	AlbumID               string        `json:"albumId" xml:"albumId,attr"`
	ArtistID              string        `json:"artistId" xml:"artistId,attr"`
	Type                  string        `json:"type" xml:"type,attr"`
	MediaType             string        `json:"mediaType" xml:"mediaType,attr"`
	BookmarkPosition      int64         `json:"bookmarkPosition,omitempty" xml:"bookmarkPosition,attr,omitempty"`
	OriginalWidth         int           `json:"originalWidth,omitempty" xml:"originalWidth,attr,omitempty"`
	OriginalHeight        int           `json:"originalHeight,omitempty" xml:"originalHeight,attr,omitempty"`
	Played                string        `json:"played,omitempty" xml:"played,attr,omitempty"`
	BPM                   int           `json:"bpm" xml:"bpm,attr"`
	Comment               string        `json:"comment" xml:"comment,attr"`
	SortName              string        `json:"sortName" xml:"sortName,attr"`
	MusicBrainzID         string        `json:"musicBrainzId" xml:"musicBrainzId,attr"`
	ISRC                  []string      `json:"isrc" xml:"isrc,omitempty"`
	Genres                []ItemGenre   `json:"genres" xml:"genres,omitempty"`
	Artists               []ArtistID3   `json:"artists" xml:"artists,omitempty"`
	DisplayArtist         string        `json:"displayArtist" xml:"displayArtist,attr"`
	AlbumArtists          []ArtistID3   `json:"albumArtists" xml:"albumArtists,omitempty"`
	DisplayAlbumArtist    string        `json:"displayAlbumArtist" xml:"displayAlbumArtist,attr"`
	Contributors          []Contributor `json:"contributors" xml:"contributors>contributor"`
	DisplayComposer       string        `json:"displayComposer" xml:"displayComposer,attr"`
	Moods                 []string      `json:"moods" xml:"moods,omitempty"`
	ReplayGain            *ReplayGain   `json:"replayGain,omitempty" xml:"replayGain,omitempty"`
	ExplicitStatus        string        `json:"explicitStatus" xml:"explicitStatus,attr"`
	Works                 []Work        `json:"works,omitempty" xml:"works>work,omitempty"`
	Movements             []Movement    `json:"movements,omitempty" xml:"movements>movement,omitempty"`
	Groupings             []string      `json:"groupings,omitempty" xml:"groupings>grouping,omitempty"`
}

// Work represents a work associated with a song.
type Work struct {
	Name          string `json:"name" xml:"name,attr"`
	MusicBrainzID string `json:"musicBrainzId,omitempty" xml:"musicBrainzId,attr,omitempty"`
}

// Movement represents a movement of a work.
type Movement struct {
	Name   string `json:"name,omitempty" xml:"name,attr,omitempty"`
	Number int    `json:"number,omitempty" xml:"number,attr,omitempty"`
	Count  int    `json:"count,omitempty" xml:"count,attr,omitempty"`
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
	Username     string  `json:"username" xml:"username,attr"`
	MinutesAgo   int     `json:"minutesAgo" xml:"minutesAgo,attr"`
	PlayerID     int     `json:"playerId" xml:"playerId,attr"`
	PlayerName   string  `json:"playerName,omitempty" xml:"playerName,attr,omitempty"`
	State        string  `json:"state,omitempty" xml:"state,attr,omitempty"`
	PositionMs   *int64  `json:"positionMs,omitempty" xml:"positionMs,attr,omitempty"`
	PlaybackRate float64 `json:"playbackRate,omitempty" xml:"playbackRate,attr,omitempty"`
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
