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

// Scrobble is one played-track record returned by getScrobbles: a media file id + submission time (ISO 8601).
type Scrobble struct {
	MediaFileID string `json:"mediaFileId" xml:"mediaFileId,attr"`
	Time        string `json:"time" xml:"time,attr"`
}

// Scrobbles is the getScrobbles payload.
type Scrobbles struct {
	Scrobble []Scrobble `json:"scrobble,omitempty" xml:"scrobble,omitempty"`
}

// IntegrationStatus is one service's link state.
type IntegrationStatus struct {
	Linked   bool   `json:"linked" xml:"linked,attr"`
	Username string `json:"username,omitempty" xml:"username,attr,omitempty"`
}

// AudioMuseStatus is the AudioMuse server-level link state.
type AudioMuseStatus struct {
	Linked   bool   `json:"linked" xml:"linked,attr"`
	Username string `json:"username,omitempty" xml:"username,attr,omitempty"`
}

// ListenBrainzSyncStatus is the loved-track (feedback) sync state for a linked user.
type ListenBrainzSyncStatus struct {
	Linked      bool   `json:"linked" xml:"linked,attr"`
	Username    string `json:"username,omitempty" xml:"username,attr,omitempty"`
	Syncing     bool   `json:"syncing" xml:"syncing,attr"`
	Total       int    `json:"total" xml:"total,attr"`
	NextOffset  int    `json:"nextOffset" xml:"nextOffset,attr"`
	FirstSynced string `json:"firstSynced,omitempty" xml:"firstSynced,attr,omitempty"`
	LastSynced  string `json:"lastSynced,omitempty" xml:"lastSynced,attr,omitempty"`
}

// ArtistInfoStatus is the library-wide MusicBrainz artist-info enrichment state.
type ArtistInfoStatus struct {
	Enabled  bool `json:"enabled" xml:"enabled,attr"`
	Running  bool `json:"running" xml:"running,attr"`
	Total    int  `json:"total" xml:"total,attr"`
	Enriched int  `json:"enriched" xml:"enriched,attr"`
	Missing  int  `json:"missing" xml:"missing,attr"`
}

// AlbumInfoStatus is the library-wide MusicBrainz album-info enrichment state.
type AlbumInfoStatus struct {
	Enabled  bool `json:"enabled" xml:"enabled,attr"`
	Running  bool `json:"running" xml:"running,attr"`
	Total    int  `json:"total" xml:"total,attr"`
	Enriched int  `json:"enriched" xml:"enriched,attr"`
	Missing  int  `json:"missing" xml:"missing,attr"`
}

// Integrations is the `GET onzoku/integrations` payload.
type Integrations struct {
	ArtistInfo       *ArtistInfoStatus       `json:"artistInfo,omitempty" xml:"artistInfo,omitempty"`
	AlbumInfo        *AlbumInfoStatus        `json:"albumInfo,omitempty" xml:"albumInfo,omitempty"`
	ListenBrainz     *IntegrationStatus      `json:"listenBrainz,omitempty" xml:"listenBrainz,omitempty"`
	ListenBrainzSync *ListenBrainzSyncStatus `json:"listenBrainzSync,omitempty" xml:"listenBrainzSync,omitempty"`
	AudioMuse        *AudioMuseStatus        `json:"audioMuse,omitempty" xml:"audioMuse,omitempty"`
}

type SonicMatch struct {
	Entry      Child   `json:"entry" xml:"entry"`
	Similarity float64 `json:"similarity" xml:"similarity,attr"`
}

// ListenBrainzLinkResult is the `POST onzoku/integrations/listenBrainz/link` payload.
type ListenBrainzLinkResult struct {
	Username string `json:"username" xml:"username,attr"`
}
