package db

import (
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"time"

	"github.com/ctag07/Lyra/internal/types"
)

type JSONSlice[T any] []T

func (j *JSONSlice[T]) Scan(value interface{}) error {
	if value == nil {
		*j = make([]T, 0)
		return nil
	}
	bytes, ok := value.([]byte)
	if !ok {
		return errors.New("type assertion to []byte failed")
	}
	return json.Unmarshal(bytes, j)
}

func (j JSONSlice[T]) Value() (driver.Value, error) {
	if j == nil {
		return "[]", nil
	}
	return json.Marshal(j)
}

type DBDate string

func (d DBDate) ToAPI() *types.ItemDate {
	if d == "" {
		return nil
	}
	t, err := time.Parse("2006-01-02", string(d))
	if err != nil {
		return nil
	}
	return &types.ItemDate{
		Year:  t.Year(),
		Month: int(t.Month()),
		Day:   t.Day(),
	}
}

type AlbumModel struct {
	ID                        string  `json:"id"`
	LibraryID                 int     `json:"libraryId"`
	Name                      string  `json:"name"`
	Version                   string  `json:"version"`
	MusicBrainzAlbumID        string  `json:"musicBrainzAlbumId"`
	MusicBrainzReleaseGroupID string  `json:"musicBrainzReleaseGroupId"`
	AlbumArtist               string  `json:"albumArtist"`
	AlbumArtistID             *string `json:"albumArtistId"` // Pointer handles NULL automatically
	ArtistsJSON               JSONSlice[types.ArtistID3]
	DisplayArtist             string       `json:"displayArtist"`
	MinYear                   int          `json:"minYear"`
	MaxYear                   int          `json:"maxYear"`
	OriginalReleaseDate       DBDate       `json:"originalReleaseDate"`
	ReleaseDate               DBDate       `json:"releaseDate"`
	CreatedAt                 sql.NullTime `json:"createdAt"`
	UpdatedAt                 sql.NullTime `json:"updatedAt"`
	PlayedAt                  sql.NullTime `json:"playedAt"`
	EmbedArtPath              string       `json:"embedArtPath"`
	Compilation               bool         `json:"compilation"`
	Genre                     string       `json:"genre"`
	GenresJSON                JSONSlice[types.ItemGenre]
	MoodsJSON                 JSONSlice[string]
	RecordLabelsJSON          JSONSlice[types.RecordLabel]
	ReleaseTypesJSON          JSONSlice[string]
	DiscTitlesJSON            JSONSlice[types.DiscTitle]
	Description               string  `json:"description"`
	SmallImageURL             string  `json:"smallImageUrl"`
	MediumImageURL            string  `json:"mediumImageUrl"`
	LargeImageURL             string  `json:"largeImageUrl"`
	SongCount                 int     `json:"songCount"`
	Duration                  float64 `json:"duration"`
	Size                      int64   `json:"size"`
	PlayCount                 int64   `json:"playCount"`
	UserRating                int     `json:"userRating"`
	OrderAlbumName            string  `json:"orderAlbumName"`
	OrderAlbumArtistName      string  `json:"orderAlbumArtistName"`
	SortAlbumName             string  `json:"sortAlbumName"`
	SortAlbumArtistName       string  `json:"sortAlbumArtistName"`
	ExplicitStatus            string  `json:"explicitStatus"`
}

func (m *AlbumModel) ToAPI() *types.AlbumID3 {
	a := &types.AlbumID3{
		ID:                  m.ID,
		Name:                m.Name,
		Version:             m.Version,
		Artist:              m.AlbumArtist,
		CoverArt:            "al-" + m.ID, // Example ID format
		SongCount:           m.SongCount,
		Duration:            int(m.Duration),
		PlayCount:           m.PlayCount,
		Year:                m.MaxYear,
		Genre:               m.Genre,
		UserRating:          m.UserRating,
		RecordLabels:        m.RecordLabelsJSON,
		MusicBrainzID:       m.MusicBrainzAlbumID,
		Genres:              m.GenresJSON,
		Artists:             m.ArtistsJSON,
		DisplayArtist:       m.DisplayArtist,
		ReleaseTypes:        m.ReleaseTypesJSON,
		Moods:               m.MoodsJSON,
		SortName:            m.SortAlbumName,
		OriginalReleaseDate: m.OriginalReleaseDate.ToAPI(),
		ReleaseDate:         m.ReleaseDate.ToAPI(),
		IsCompilation:       m.Compilation,
		ExplicitStatus:      m.ExplicitStatus,
		DiscTitles:          m.DiscTitlesJSON,
	}

	if m.AlbumArtistID != nil {
		a.ArtistID = *m.AlbumArtistID
	}
	if m.CreatedAt.Valid {
		a.Created = m.CreatedAt.Time.Format(time.RFC3339)
	}
	if m.PlayedAt.Valid {
		a.Played = m.PlayedAt.Time.Format(time.RFC3339)
	}

	return a
}

type TrackModel struct {
	ID         string        `json:"id"`
	ParentID   string        `json:"parentId"` // Mapped from FolderID usually, or AlbumID for ID3 browsing
	LibraryID  sql.NullInt64 `json:"libraryId"`
	FolderID   string        `json:"folderId"`
	Path       string        `json:"path"`
	Size       int64         `json:"size"`
	Suffix     string        `json:"suffix"`
	Duration   float64       `json:"duration"`
	BitRate    int           `json:"bitRate"`
	SampleRate int           `json:"sampleRate"`
	Channels   int           `json:"channels"`
	BitDepth   int           `json:"bitDepth"`
	BPM        int           `json:"bpm"`

	// ReplayGain
	RGAlbumGain    *float64 `json:"rgAlbumGain"`
	RGAlbumPeak    *float64 `json:"rgAlbumPeak"`
	RGTrackGain    *float64 `json:"rgTrackGain"`
	RGTrackPeak    *float64 `json:"rgTrackPeak"`
	RGBaseGain     *float64 `json:"rgBaseGain"`
	RGFallbackGain *float64 `json:"rgFallbackGain"`

	Title       string  `json:"title"`
	Album       string  `json:"album"`
	Artist      string  `json:"artist"`
	ArtistID    *string `json:"artistId"`
	AlbumArtist string  `json:"albumArtist"`
	AlbumID     *string `json:"albumId"`
	Genre       string  `json:"genre"`
	Year        int     `json:"year"`

	// JSON Lists
	GenresJSON       JSONSlice[types.ItemGenre]
	ArtistsJSON      JSONSlice[types.ArtistID3]
	AlbumArtistsJSON JSONSlice[types.ArtistID3]
	ContributorsJSON JSONSlice[types.Contributor]
	MoodsJSON        JSONSlice[string]
	ISRCJSON         JSONSlice[string]

	TrackNumber            int             `json:"trackNumber"`
	DiscNumber             int             `json:"discNumber"`
	OrderTitle             string          `json:"orderTitle"`
	SortTitle              string          `json:"sortTitle"`
	Lyrics                 json.RawMessage `json:"lyrics"` // Kept as raw, handled by dedicated endpoint usually
	Comment                string          `json:"comment"`
	MusicBrainzRecordingID string          `json:"musicBrainzRecordingId"`
	MusicBrainzTrackID     string          `json:"musicBrainzTrackId"`
	ExplicitStatus         string          `json:"explicitStatus"`

	DisplayArtist      string `json:"displayArtist"`
	DisplayAlbumArtist string `json:"displayAlbumArtist"`
	DisplayComposer    string `json:"displayComposer"`
	SortName           string `json:"sortName"`

	CreatedAt sql.NullTime `json:"createdAt"`
	PlayedAt  sql.NullTime `json:"playedAt"`
	UpdatedAt sql.NullTime `json:"updatedAt"`
	BirthTime sql.NullTime `json:"birthTime"`

	// Calculated fields usually joined
	PlayCount  int64        `json:"playCount"`
	StarredAt  sql.NullTime `json:"starredAt"`
	UserRating int          `json:"userRating"`
}

func (m *TrackModel) ToAPI() *types.Child {
	c := &types.Child{
		ID:                 m.ID,
		Parent:             m.ParentID,
		Title:              m.Title,
		Album:              m.Album,
		Artist:             m.Artist,
		Track:              m.TrackNumber,
		Year:               m.Year,
		Genre:              m.Genre,
		CoverArt:           "mf-" + m.ID, // Or "al-"+AlbumID
		Size:               m.Size,
		ContentType:        "audio/" + m.Suffix, // Simple mapping, real one might need lookup
		Suffix:             m.Suffix,
		Duration:           int(m.Duration),
		BitRate:            m.BitRate,
		BitDepth:           m.BitDepth,
		SamplingRate:       m.SampleRate,
		ChannelCount:       m.Channels,
		Path:               m.Path,
		PlayCount:          m.PlayCount,
		DiscNumber:         m.DiscNumber,
		MediaType:          "song",
		Type:               "music",
		IsVideo:            false,
		BPM:                m.BPM,
		Comment:            m.Comment,
		SortName:           m.SortName,
		MusicBrainzID:      m.MusicBrainzRecordingID, // Mapping Track ID or Recording ID depends on preference
		ISRC:               m.ISRCJSON,
		Genres:             m.GenresJSON,
		Artists:            m.ArtistsJSON,
		DisplayArtist:      m.DisplayArtist,
		AlbumArtists:       m.AlbumArtistsJSON,
		DisplayAlbumArtist: m.DisplayAlbumArtist,
		Contributors:       m.ContributorsJSON,
		DisplayComposer:    m.DisplayComposer,
		Moods:              m.MoodsJSON,
		ExplicitStatus:     m.ExplicitStatus,
		UserRating:         m.UserRating,
	}

	if m.ArtistID != nil {
		c.ArtistID = *m.ArtistID
	}
	if m.AlbumID != nil {
		c.AlbumID = *m.AlbumID
	}

	// Dates
	if m.CreatedAt.Valid {
		c.Created = m.CreatedAt.Time.Format(time.RFC3339)
	}
	if m.StarredAt.Valid {
		c.Starred = m.StarredAt.Time.Format(time.RFC3339)
	}
	if m.PlayedAt.Valid {
		c.Played = m.PlayedAt.Time.Format(time.RFC3339)
	}

	// ReplayGain
	hasRG := m.RGTrackGain != nil || m.RGAlbumGain != nil
	if hasRG {
		c.ReplayGain = &types.ReplayGain{}
		if m.RGTrackGain != nil {
			c.ReplayGain.TrackGain = *m.RGTrackGain
		}
		if m.RGAlbumGain != nil {
			c.ReplayGain.AlbumGain = *m.RGAlbumGain
		}
		if m.RGTrackPeak != nil {
			c.ReplayGain.TrackPeak = *m.RGTrackPeak
		}
		if m.RGAlbumPeak != nil {
			c.ReplayGain.AlbumPeak = *m.RGAlbumPeak
		}
		if m.RGBaseGain != nil {
			c.ReplayGain.BaseGain = *m.RGBaseGain
		}
		if m.RGFallbackGain != nil {
			c.ReplayGain.FallbackGain = *m.RGFallbackGain
		}
	}

	return c
}

type UserModel struct {
	ID                string       `json:"id"`
	UserName          string       `json:"userName"`
	Name              string       `json:"name"`
	Email             string       `json:"email"`
	Password          string       `json:"password"`
	LdapAuthenticated bool         `json:"ldapAuthenticated"`
	LastLoginAt       sql.NullTime `json:"lastLoginAt"`
	LastAccessAt      sql.NullTime `json:"lastAccessAt"`

	// Roles
	RoleAdmin           bool `json:"roleAdmin"`
	RoleSettings        bool `json:"roleSettings"`
	RoleStream          bool `json:"roleStream"`
	RoleJukebox         bool `json:"roleJukebox"`
	RoleDownload        bool `json:"roleDownload"`
	RoleUpload          bool `json:"roleUpload"`
	RolePlaylist        bool `json:"rolePlaylist"`
	RoleCoverArt        bool `json:"roleCoverArt"`
	RoleComment         bool `json:"roleComment"`
	RolePodcast         bool `json:"rolePodcast"`
	RoleShare           bool `json:"roleShare"`
	RoleVideoConversion bool `json:"roleVideoConversion"`

	AvatarLastChanged sql.NullTime `json:"avatarLastChanged"`
	MaxBitRate        int          `json:"maxBitRate"`

	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

func (m *UserModel) ToAPI() *types.User {
	u := &types.User{
		ID:                  m.ID,
		Username:            m.UserName,
		Email:               m.Email,
		LDAPAuthenticated:   m.LdapAuthenticated,
		ScrobblingEnabled:   true, // Usually stored in user_props, defaulting true here
		MaxBitRate:          m.MaxBitRate,
		AdminRole:           m.RoleAdmin,
		SettingsRole:        m.RoleSettings,
		StreamRole:          m.RoleStream,
		JukeboxRole:         m.RoleJukebox,
		DownloadRole:        m.RoleDownload,
		UploadRole:          m.RoleUpload,
		PlaylistRole:        m.RolePlaylist,
		CoverArtRole:        m.RoleCoverArt,
		CommentRole:         m.RoleComment,
		PodcastRole:         m.RolePodcast,
		ShareRole:           m.RoleShare,
		VideoConversionRole: m.RoleVideoConversion,
		CreatedAt:           m.CreatedAt.Format(time.RFC3339),
	}
	if m.AvatarLastChanged.Valid {
		u.AvatarLastChanged = m.AvatarLastChanged.Time.Format(time.RFC3339)
	}
	return u
}

type ArtistModel struct {
	ID                    string            `json:"id"`
	Name                  string            `json:"name"`
	FullText              string            `json:"fullText"`
	Biography             string            `json:"biography"`
	SmallImageURL         string            `json:"smallImageUrl"`
	MediumImageURL        string            `json:"mediumImageUrl"`
	LargeImageURL         string            `json:"largeImageUrl"`
	ExternalURL           string            `json:"externalUrl"`
	OrderArtistName       string            `json:"orderArtistName"`
	SortArtistName        string            `json:"sortArtistName"`
	MusicBrainzArtistID   string            `json:"musicBrainzArtistId"`
	Missing               bool              `json:"missing"`
	SimilarArtists        JSONSlice[string] // Auto-scan
	ExternalInfoUpdatedAt sql.NullTime      `json:"externalInfoUpdatedAt"`
	CreatedAt             sql.NullTime      `json:"createdAt"`
	UpdatedAt             sql.NullTime      `json:"updatedAt"`

	// Joined fields
	AlbumCount int          `json:"albumCount"`
	UserRating int          `json:"userRating"`
	StarredAt  sql.NullTime `json:"starredAt"`
}

func (m *ArtistModel) ToAPI() *types.ArtistID3 {
	a := &types.ArtistID3{
		ID:             m.ID,
		Name:           m.Name,
		CoverArt:       "ar-" + m.ID,
		ArtistImageURL: m.LargeImageURL,
		AlbumCount:     m.AlbumCount,
		UserRating:     m.UserRating,
		MusicBrainzID:  m.MusicBrainzArtistID,
		SortName:       m.SortArtistName,
		// Roles: populated via join table if needed, otherwise omitted
	}
	if m.StarredAt.Valid {
		a.Starred = m.StarredAt.Time.Format(time.RFC3339)
	}
	return a
}

type APIKeyModel struct {
	ID         string     `json:"id"`
	UserID     string     `json:"userId"`
	Name       string     `json:"name"`
	APIKeyHash string     `json:"apiKeyHash"`
	CreatedAt  time.Time  `json:"createdAt"`
	ExpiresAt  *time.Time `json:"expiresAt"`
}
