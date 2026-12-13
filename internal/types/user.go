package types

// User represents a Subsonic user.
type User struct {
	ID                  string `json:"id" xml:"id,attr"`
	Username            string `json:"username" xml:"username,attr"`
	Password            string `json:"-" xml:"-"`
	Email               string `json:"email,omitempty" xml:"email,attr,omitempty"`
	LDAPAuthenticated   bool   `json:"ldapAuthenticated,omitempty" xml:"ldapAuthenticated,attr,omitempty"`
	ScrobblingEnabled   bool   `json:"scrobblingEnabled" xml:"scrobblingEnabled,attr"`
	MaxBitRate          int    `json:"maxBitRate,omitempty" xml:"maxBitRate,attr,omitempty"`
	AdminRole           bool   `json:"adminRole" xml:"adminRole,attr"`
	SettingsRole        bool   `json:"settingsRole" xml:"settingsRole,attr"`
	DownloadRole        bool   `json:"downloadRole" xml:"downloadRole,attr"`
	UploadRole          bool   `json:"uploadRole" xml:"uploadRole,attr"`
	PlaylistRole        bool   `json:"playlistRole" xml:"playlistRole,attr"`
	CoverArtRole        bool   `json:"coverArtRole" xml:"coverArtRole,attr"`
	CommentRole         bool   `json:"commentRole" xml:"commentRole,attr"`
	PodcastRole         bool   `json:"podcastRole" xml:"podcastRole,attr"`
	StreamRole          bool   `json:"streamRole" xml:"streamRole,attr"`
	JukeboxRole         bool   `json:"jukeboxRole" xml:"jukeboxRole,attr"`
	ShareRole           bool   `json:"shareRole" xml:"shareRole,attr"`
	VideoConversionRole bool   `json:"videoConversionRole" xml:"videoConversionRole,attr"`
	AvatarLastChanged   string `json:"avatarLastChanged,omitempty" xml:"avatarLastChanged,attr,omitempty"`
	LastLoggedIn        string `json:"lastLoggedIn,omitempty" xml:"lastLoggedIn,attr,omitempty"`
	Folder              []int  `json:"folder,omitempty" xml:"folder,omitempty"`
	CreatedAt           string `json:"createdAt,omitempty" xml:"createdAt,attr,omitempty"`
}

// Users represents a list of users.
type Users struct {
	User []User `json:"user,omitempty" xml:"user,omitempty"`
}

// TokenInfo represents information about an API key.
type TokenInfo struct {
	Username string `json:"username" xml:"username,attr"`
}
