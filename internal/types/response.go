package types

// Response is the top-level Subsonic response wrapper.
type Response struct {
	SubsonicResponse SubsonicResponse `json:"subsonic-response" xml:"subsonic-response"`
}

// SubsonicResponse contains the actual response data.
type SubsonicResponse struct {
	Status        string `json:"status" xml:"status,attr"`
	Version       string `json:"version" xml:"version,attr"`
	Type          string `json:"type,omitempty" xml:"type,attr,omitempty"`
	ServerVersion string `json:"serverVersion,omitempty" xml:"serverVersion,attr,omitempty"`
	OpenSubsonic  bool   `json:"openSubsonic,omitempty" xml:"openSubsonic,attr,omitempty"`

	Error *Error `json:"error,omitempty" xml:"error,omitempty"`

	// System
	MusicFolders          *MusicFolders           `json:"musicFolders,omitempty" xml:"musicFolders,omitempty"`
	InternetRadioStations *InternetRadioStations  `json:"internetRadioStations,omitempty" xml:"internetRadioStations,omitempty"`
	License               *License                `json:"license,omitempty" xml:"license,omitempty"`
	Extensions            *OpenSubsonicExtensions `json:"openSubsonicExtensions,omitempty" xml:"openSubsonicExtensions,omitempty"`
	ScanStatus            *ScanStatus             `json:"scanStatus,omitempty" xml:"scanStatus,omitempty"`
	TokenInfo             *TokenInfo              `json:"tokenInfo,omitempty" xml:"tokenInfo,omitempty"`

	// Lists / Indexes
	Indexes     *Indexes    `json:"indexes,omitempty" xml:"indexes,omitempty"`
	Artists     *ArtistsID3 `json:"artists,omitempty" xml:"artists,omitempty"`
	Genres      *Genres     `json:"genres,omitempty" xml:"genres,omitempty"`
	MusicFolder *Directory  `json:"musicFolder,omitempty" xml:"musicFolder,omitempty"`
	Directory   *Directory  `json:"directory,omitempty" xml:"directory,omitempty"`

	// Media Details
	Artist    *ArtistWithAlbumsID3 `json:"artist,omitempty" xml:"artist,omitempty"` // For getArtist
	Album     *AlbumID3WithSongs   `json:"album,omitempty" xml:"album,omitempty"`   // For getAlbum
	Song      *Child               `json:"song,omitempty" xml:"song,omitempty"`     // For getSong
	VideoInfo *Child               `json:"videoInfo,omitempty" xml:"videoInfo,omitempty"`

	// Lists of Media
	AlbumList     *AlbumList     `json:"albumList,omitempty" xml:"albumList,omitempty"`
	AlbumList2    *AlbumList2    `json:"albumList2,omitempty" xml:"albumList2,omitempty"`
	RandomSongs   *Songs         `json:"randomSongs,omitempty" xml:"randomSongs,omitempty"`
	SongsByGenre  *Songs         `json:"songsByGenre,omitempty" xml:"songsByGenre,omitempty"`
	NowPlaying    *NowPlaying    `json:"nowPlaying,omitempty" xml:"nowPlaying,omitempty"`
	Starred       *Starred       `json:"starred,omitempty" xml:"starred,omitempty"`
	Starred2      *Starred2      `json:"starred2,omitempty" xml:"starred2,omitempty"`
	TopSongs      *TopSongs      `json:"topSongs,omitempty" xml:"topSongs,omitempty"`
	SimilarSongs  *SimilarSongs  `json:"similarSongs,omitempty" xml:"similarSongs,omitempty"`
	SimilarSongs2 *SimilarSongs2 `json:"similarSongs2,omitempty" xml:"similarSongs2,omitempty"`
	Videos        *Videos        `json:"videos,omitempty" xml:"videos,omitempty"`

	// Search
	SearchResult  *SearchResult2 `json:"searchResult,omitempty" xml:"searchResult,omitempty"`
	SearchResult2 *SearchResult2 `json:"searchResult2,omitempty" xml:"searchResult2,omitempty"`
	SearchResult3 *SearchResult3 `json:"searchResult3,omitempty" xml:"searchResult3,omitempty"`

	// Playlists
	Playlists       *Playlists         `json:"playlists,omitempty" xml:"playlists,omitempty"`
	Playlist        *PlaylistWithSongs `json:"playlist,omitempty" xml:"playlist,omitempty"`
	JukeboxPlaylist *JukeboxPlaylist   `json:"jukeboxPlaylist,omitempty" xml:"jukeboxPlaylist,omitempty"`
	JukeboxStatus   *JukeboxStatus     `json:"jukeboxStatus,omitempty" xml:"jukeboxStatus,omitempty"`
	PlayQueue       *PlayQueue         `json:"playQueue,omitempty" xml:"playQueue,omitempty"`

	// Info
	ArtistInfo  *ArtistInfo  `json:"artistInfo,omitempty" xml:"artistInfo,omitempty"`
	ArtistInfo2 *ArtistInfo2 `json:"artistInfo2,omitempty" xml:"artistInfo2,omitempty"`
	AlbumInfo   *AlbumInfo   `json:"albumInfo,omitempty" xml:"albumInfo,omitempty"`

	// Users / Chat
	Users        *Users        `json:"users,omitempty" xml:"users,omitempty"`
	User         *User         `json:"user,omitempty" xml:"user,omitempty"`
	ChatMessages *ChatMessages `json:"chatMessages,omitempty" xml:"chatMessages,omitempty"`

	// Bookmarks / Sharing
	Bookmarks *Bookmarks `json:"bookmarks,omitempty" xml:"bookmarks,omitempty"`
	Shares    *Shares    `json:"shares,omitempty" xml:"shares,omitempty"`
	Share     *Share     `json:"share,omitempty" xml:"share,omitempty"`

	// Podcasts
	Podcasts       *Podcasts       `json:"podcasts,omitempty" xml:"podcasts,omitempty"`
	NewestPodcasts *NewestPodcasts `json:"newestPodcasts,omitempty" xml:"newestPodcasts,omitempty"`

	// Lyrics
	Lyrics     *Lyrics     `json:"lyrics,omitempty" xml:"lyrics,omitempty"`
	LyricsList *LyricsList `json:"lyricsList,omitempty" xml:"lyricsList,omitempty"`

	// Transcoding / Client
	TranscodeDecision *TranscodeDecision `json:"transcodeDecision,omitempty" xml:"transcodeDecision,omitempty"`
}
