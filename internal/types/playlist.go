package types

// Playlist represents a playlist.
type Playlist struct {
	ID          string   `json:"id" xml:"id,attr"`
	Name        string   `json:"name" xml:"name,attr"`
	Comment     string   `json:"comment,omitempty" xml:"comment,attr,omitempty"`
	Owner       string   `json:"owner,omitempty" xml:"owner,attr,omitempty"`
	Public      bool     `json:"public,omitempty" xml:"public,attr,omitempty"`
	SongCount   int      `json:"songCount" xml:"songCount,attr"`
	Duration    int      `json:"duration" xml:"duration,attr"`
	Created     string   `json:"created" xml:"created,attr"`
	Changed     string   `json:"changed" xml:"changed,attr"`
	CoverArt    string   `json:"coverArt,omitempty" xml:"coverArt,attr,omitempty"`
	AllowedUser []string `json:"allowedUser,omitempty" xml:"allowedUser,omitempty"`
}

// PlaylistWithSongs extends Playlist with song entries.
type PlaylistWithSongs struct {
	Playlist
	Entry []Child `json:"entry,omitempty" xml:"entry,omitempty"`
}

// Playlists represents a list of playlists.
type Playlists struct {
	Playlist []Playlist `json:"playlist,omitempty" xml:"playlist,omitempty"`
}

// PlayQueue represents the play queue (supports both ID-based and Index-based).
type PlayQueue struct {
	Current      string  `json:"current,omitempty" xml:"current,attr,omitempty"`
	CurrentIndex int     `json:"currentIndex,omitempty" xml:"currentIndex,attr,omitempty"`
	Position     int64   `json:"position,omitempty" xml:"position,attr,omitempty"`
	Username     string  `json:"username" xml:"username,attr"`
	Changed      string  `json:"changed" xml:"changed,attr"`
	ChangedBy    string  `json:"changedBy" xml:"changedBy,attr"`
	Entry        []Child `json:"entry,omitempty" xml:"entry,omitempty"`
}

// PlayQueueByIndex represents the OpenSubsonic index-based play queue.
type PlayQueueByIndex struct {
	CurrentIndex *int    `json:"currentIndex,omitempty" xml:"currentIndex,attr,omitempty"`
	Position     int64   `json:"position,omitempty" xml:"position,attr,omitempty"`
	Username     string  `json:"username" xml:"username,attr"`
	Changed      string  `json:"changed" xml:"changed,attr"`
	ChangedBy    string  `json:"changedBy" xml:"changedBy,attr"`
	Entry        []Child `json:"entry,omitempty" xml:"entry,omitempty"`
}

// JukeboxPlaylist represents the jukebox playlist.
type JukeboxPlaylist struct {
	JukeboxStatus
	Entry []Child `json:"entry,omitempty" xml:"entry,omitempty"`
}

// JukeboxStatus represents the jukebox status.
type JukeboxStatus struct {
	CurrentIndex int     `json:"currentIndex" xml:"currentIndex,attr"`
	Playing      bool    `json:"playing" xml:"playing,attr"`
	Gain         float64 `json:"gain" xml:"gain,attr"`
	Position     int     `json:"position,omitempty" xml:"position,attr,omitempty"`
}
