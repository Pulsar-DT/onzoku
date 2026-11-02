package db

import (
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"time"

	"github.com/ctag07/Lyra/internal/types"
)

type JSONSlice[T any] []T

func (j *JSONSlice[T]) Scan(value interface{}) error {
	if value == nil {
		*j = make([]T, 0)
		return nil
	}
	// mattn/go-sqlite3 returns TEXT/JSON columns as string, BLOB as
	// []byte; accept both.
	var bytes []byte
	switch v := value.(type) {
	case []byte:
		bytes = v
	case string:
		bytes = []byte(v)
	default:
		return fmt.Errorf("unsupported type %T for JSONSlice", value)
	}
	return json.Unmarshal(bytes, j)
}

// Value uses a value receiver so both JSONSlice[T] and *JSONSlice[T]
// satisfy driver.Valuer: database/sql converts bound arguments by value,
// and a pointer-receiver method is invisible on the field itself.
func (j JSONSlice[T]) Value() (driver.Value, error) {
	if j == nil {
		return "[]", nil
	}
	return json.Marshal(j)
}

type Date string

func (d Date) ToAPI() *types.ItemDate {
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

type LibraryModel struct {
	ID                 int
	Name               string
	Path               string
	LastScanAt         time.Time
	FullScanInProgress bool
	TotalSongs         int
	TotalAlbums        int
	TotalArtists       int
	TotalSize          int64
	TotalDuration      float64
	CreatedAt          time.Time
	UpdatedAt          time.Time
}

func (m *LibraryModel) ToAPI() types.MusicFolder {
	return types.MusicFolder{
		ID:   m.ID,
		Name: m.Name,
	}
}

type FolderModel struct {
	ID            string
	LibraryID     int
	ParentID      string
	Name          string
	NumAudioFiles int
	ModifiedAt    time.Time
	CreatedAt     time.Time
	// Potential joined fields for getMusicDirectory
	StarredAt     sql.NullTime
	UserRating    int
	AverageRating float64
	PlayCount     int64
}

func (m *FolderModel) ToAPI() types.Child {
	child := types.Child{
		ID:         m.ID,
		Parent:     m.ParentID,
		IsDir:      true,
		Title:      m.Name,
		Created:    m.CreatedAt.Format(time.RFC3339),
		UserRating: m.UserRating,
		PlayCount:  m.PlayCount,
		Type:       "music", // Strictly music
	}

	if m.StarredAt.Valid {
		child.Starred = m.StarredAt.Time.Format(time.RFC3339)
	}

	return child
}

type ArtistModel struct {
	ID                    string
	Name                  string
	FullText              string
	Biography             string
	SmallImageURL         string
	MediumImageURL        string
	LargeImageURL         string
	ExternalURL           string
	OrderArtistName       string
	SortArtistName        string
	MusicBrainzArtistID   string
	Missing               bool
	SimilarArtists        JSONSlice[string] // Defined in models.go already
	ExternalInfoUpdatedAt sql.NullTime
	CreatedAt             sql.NullTime
	UpdatedAt             sql.NullTime

	// Joined/Calculated fields
	AlbumCount int
	StarredAt  sql.NullTime
	UserRating int
}

func (m *ArtistModel) ToAPI() types.ArtistID3 {
	artist := types.ArtistID3{
		ID:             m.ID,
		Name:           m.Name,
		CoverArt:       "ar-" + m.ID,
		ArtistImageURL: m.LargeImageURL,
		AlbumCount:     m.AlbumCount,
		UserRating:     m.UserRating,
		MusicBrainzID:  m.MusicBrainzArtistID,
		SortName:       m.SortArtistName,
	}

	if m.StarredAt.Valid {
		artist.Starred = m.StarredAt.Time.Format(time.RFC3339)
	}

	return artist
}

type AlbumModel struct {
	ID                        string
	LibraryID                 int
	Name                      string
	Version                   string
	MusicBrainzAlbumID        string
	MusicBrainzReleaseGroupID string
	AlbumArtist               string
	AlbumArtistID             sql.NullString
	ArtistsJSON               JSONSlice[types.ArtistID3]
	DisplayArtist             string
	MinYear                   int
	MaxYear                   int
	OriginalReleaseDate       string // YYYY-MM-DD
	ReleaseDate               string // YYYY-MM-DD
	CreatedAt                 sql.NullTime
	UpdatedAt                 sql.NullTime
	PlayedAt                  sql.NullTime
	EmbedArtPath              string
	Compilation               bool
	Genre                     string
	GenresJSON                JSONSlice[types.ItemGenre]
	MoodsJSON                 JSONSlice[string]
	RecordLabelsJSON          JSONSlice[types.RecordLabel]
	ReleaseTypesJSON          JSONSlice[string]
	Description               string
	SmallImageURL             string
	MediumImageURL            string
	LargeImageURL             string
	SongCount                 int
	Duration                  float64
	Size                      int64
	PlayCount                 int64
	UserRating                int
	OrderAlbumName            string
	OrderAlbumArtistName      string
	SortAlbumName             string
	SortAlbumArtistName       string
	ExplicitStatus            string
	DiscTitlesJSON            JSONSlice[types.DiscTitle]

	// Joined fields from interactions
	StarredAt sql.NullTime
}

func (m *AlbumModel) ToAPI() types.AlbumID3 {
	album := types.AlbumID3{
		ID:             m.ID,
		Name:           m.Name,
		Version:        m.Version,
		Artist:         m.AlbumArtist,
		ArtistID:       m.AlbumArtistID.String,
		CoverArt:       "al-" + m.ID,
		SongCount:      m.SongCount,
		Duration:       int(m.Duration),
		PlayCount:      m.PlayCount,
		Year:           m.MaxYear,
		Genre:          m.Genre,
		UserRating:     m.UserRating,
		RecordLabels:   m.RecordLabelsJSON,
		MusicBrainzID:  m.MusicBrainzAlbumID,
		Genres:         m.GenresJSON,
		Artists:        m.ArtistsJSON,
		DisplayArtist:  m.DisplayArtist,
		ReleaseTypes:   m.ReleaseTypesJSON,
		Moods:          m.MoodsJSON,
		SortName:       m.SortAlbumName,
		IsCompilation:  m.Compilation,
		ExplicitStatus: m.ExplicitStatus,
		DiscTitles:     m.DiscTitlesJSON,
	}

	if m.CreatedAt.Valid {
		album.Created = m.CreatedAt.Time.Format(time.RFC3339)
	}
	if m.PlayedAt.Valid {
		album.Played = m.PlayedAt.Time.Format(time.RFC3339)
	}
	if m.StarredAt.Valid {
		album.Starred = m.StarredAt.Time.Format(time.RFC3339)
	}

	// Helper to parse YYYY-MM-DD into ItemDate
	parseDate := func(s string) *types.ItemDate {
		if len(s) < 4 {
			return nil
		}
		t, err := time.Parse("2006-01-02", s)
		if err != nil {
			// Fallback for year only
			t, _ = time.Parse("2006", s[:4])
		}
		return &types.ItemDate{Year: t.Year(), Month: int(t.Month()), Day: t.Day()}
	}

	album.OriginalReleaseDate = parseDate(m.OriginalReleaseDate)
	album.ReleaseDate = parseDate(m.ReleaseDate)

	return album
}

type TrackModel struct {
	ID                     string
	LibraryID              sql.NullInt64
	FolderID               string
	Path                   string
	EmbedArtPath           string
	Size                   int64
	Suffix                 string
	BirthTime              sql.NullTime
	Duration               float64
	BitRate                int
	SampleRate             int
	Channels               int
	BitDepth               int
	BPM                    int
	RGAlbumGain            sql.NullFloat64
	RGAlbumPeak            sql.NullFloat64
	RGTrackGain            sql.NullFloat64
	RGTrackPeak            sql.NullFloat64
	RGBaseGain             sql.NullFloat64
	RGFallbackGain         sql.NullFloat64
	Title                  string
	Album                  string
	Artist                 string
	ArtistID               sql.NullString
	AlbumArtist            string
	AlbumID                sql.NullString
	Genre                  string
	Year                   int
	GenresJSON             JSONSlice[types.ItemGenre]
	ArtistsJSON            JSONSlice[types.ArtistID3]
	AlbumArtistsJSON       JSONSlice[types.ArtistID3]
	ContributorsJSON       JSONSlice[types.Contributor]
	MoodsJSON              JSONSlice[string]
	ISRCJSON               JSONSlice[string]
	TrackNumber            int
	DiscNumber             int
	OrderTitle             string
	SortTitle              string
	SortName               string
	Lyrics                 []byte // Raw JSON
	Comment                string
	MusicBrainzRecordingID string
	MusicBrainzTrackID     string
	ExplicitStatus         string
	DisplayArtist          string
	DisplayAlbumArtist     string
	DisplayComposer        string
	CreatedAt              sql.NullTime
	UpdatedAt              sql.NullTime
	PlayedAt               sql.NullTime

	// Joined fields from interactions
	StarredAt  sql.NullTime
	UserRating int
}

func (m *TrackModel) ToAPI() types.Child {
	c := types.Child{
		ID:                 m.ID,
		Parent:             m.AlbumID.String, // In ID3 browsing, parent is usually the AlbumID
		IsDir:              false,
		Title:              m.Title,
		Album:              m.Album,
		Artist:             m.Artist,
		Track:              m.TrackNumber,
		Year:               m.Year,
		Genre:              m.Genre,
		CoverArt:           "mf-" + m.ID,
		Size:               m.Size,
		ContentType:        "audio/" + m.Suffix,
		Suffix:             m.Suffix,
		Duration:           int(m.Duration),
		BitRate:            m.BitRate,
		BitDepth:           m.BitDepth,
		SamplingRate:       m.SampleRate,
		ChannelCount:       m.Channels,
		Path:               m.Path,
		IsVideo:            false, // Strictly music
		UserRating:         m.UserRating,
		DiscNumber:         m.DiscNumber,
		AlbumID:            m.AlbumID.String,
		ArtistID:           m.ArtistID.String,
		Type:               "music",
		MediaType:          "song",
		BPM:                m.BPM,
		Comment:            m.Comment,
		SortName:           m.SortName,
		MusicBrainzID:      m.MusicBrainzRecordingID,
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
	}

	if m.CreatedAt.Valid {
		c.Created = m.CreatedAt.Time.Format(time.RFC3339)
	}
	if m.StarredAt.Valid {
		c.Starred = m.StarredAt.Time.Format(time.RFC3339)
	}
	if m.PlayedAt.Valid {
		c.Played = m.PlayedAt.Time.Format(time.RFC3339)
	}

	// ReplayGain mapping
	if m.RGTrackGain.Valid || m.RGAlbumGain.Valid {
		c.ReplayGain = &types.ReplayGain{
			TrackGain:    m.RGTrackGain.Float64,
			AlbumGain:    m.RGAlbumGain.Float64,
			TrackPeak:    m.RGTrackPeak.Float64,
			AlbumPeak:    m.RGAlbumPeak.Float64,
			BaseGain:     m.RGBaseGain.Float64,
			FallbackGain: m.RGFallbackGain.Float64,
		}
	}

	return c
}

type UserModel struct {
	ID                  string
	UserName            string
	Name                string
	Email               string
	Password            string
	LdapAuthenticated   bool
	LastLoginAt         sql.NullTime
	LastAccessAt        sql.NullTime
	RoleAdmin           bool
	RoleSettings        bool
	RoleStream          bool
	RoleJukebox         bool
	RoleDownload        bool
	RoleUpload          bool
	RolePlaylist        bool
	RoleCoverArt        bool
	RoleComment         bool
	RolePodcast         bool
	RoleShare           bool
	RoleVideoConversion bool
	MaxBitRate          int
	AvatarLastChanged   sql.NullTime
	CreatedAt           time.Time
	UpdatedAt           time.Time
}

func (m *UserModel) ToAPI(folderIDs []int, scrobblingEnabled bool) types.User {
	u := types.User{
		ID:                  m.ID,
		Username:            m.UserName,
		Email:               m.Email,
		LDAPAuthenticated:   m.LdapAuthenticated,
		ScrobblingEnabled:   scrobblingEnabled,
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
		Folder:              folderIDs,
		CreatedAt:           m.CreatedAt.Format(time.RFC3339),
	}

	if m.AvatarLastChanged.Valid {
		u.AvatarLastChanged = m.AvatarLastChanged.Time.Format(time.RFC3339)
	}

	return u
}

type APIKeyModel struct {
	ID         string
	UserID     string
	Name       string
	APIKeyHash string
	CreatedAt  time.Time
	ExpiresAt  sql.NullTime
}

func (m *APIKeyModel) ToAPI(username string) types.TokenInfo {
	return types.TokenInfo{
		Username: username,
	}
}

type PlaylistModel struct {
	ID        string
	OwnerID   string
	Name      string
	Comment   string
	Public    bool
	Path      string
	Sync      bool
	Duration  int
	SongCount int
	Size      int64
	CreatedAt sql.NullTime
	UpdatedAt sql.NullTime
	// Joined field
	OwnerName string
}

func (m *PlaylistModel) ToAPI() types.Playlist {
	p := types.Playlist{
		ID:        m.ID,
		Name:      m.Name,
		Comment:   m.Comment,
		Owner:     m.OwnerName,
		Public:    m.Public,
		SongCount: m.SongCount,
		Duration:  m.Duration,
	}

	if m.CreatedAt.Valid {
		p.Created = m.CreatedAt.Time.Format(time.RFC3339)
	}
	if m.UpdatedAt.Valid {
		p.Changed = m.UpdatedAt.Time.Format(time.RFC3339)
	}

	return p
}

type BookmarkModel struct {
	MediaFileID string
	UserID      string
	Position    float64
	Comment     string
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

func (m *BookmarkModel) ToAPI(entry types.Child) types.Bookmark {
	return types.Bookmark{
		Entry:    entry,
		Position: int64(m.Position),
		Username: "", // Set by handler if needed
		Comment:  m.Comment,
		Created:  m.CreatedAt.Format(time.RFC3339),
		Changed:  m.UpdatedAt.Format(time.RFC3339),
	}
}

type ChatMessageModel struct {
	ID       int64
	UserID   string
	UserName string
	Time     int64
	Message  string
}

func (m *ChatMessageModel) ToAPI() types.ChatMessage {
	return types.ChatMessage{
		Username: m.UserName,
		Time:     m.Time,
		Message:  m.Message,
	}
}

type ShareModel struct {
	ID          string
	UserID      string
	UserName    string
	Description string
	VisitCount  int
	Expires     sql.NullTime
	LastVisited sql.NullTime
	CreatedAt   time.Time
}

func (m *ShareModel) ToAPI(entries []types.Child) types.Share {
	s := types.Share{
		ID:          m.ID,
		URL:         "", // Formed by server (e.g., config.BaseURL + "/share.view?id=" + m.ID)
		Description: m.Description,
		Username:    m.UserName,
		Created:     m.CreatedAt.Format(time.RFC3339),
		VisitCount:  m.VisitCount,
		Entry:       entries,
	}
	if m.Expires.Valid {
		s.Expires = m.Expires.Time.Format(time.RFC3339)
	}
	if m.LastVisited.Valid {
		s.LastVisited = m.LastVisited.Time.Format(time.RFC3339)
	}
	return s
}

type StarredID struct {
	ID string
}

type SearchResultModel struct {
	ItemID   string
	ItemType string // 'artist', 'album', or 'track'
}

type RadioStationModel struct {
	ID          string
	Name        string
	StreamURL   string
	HomepageURL string
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

func (m *RadioStationModel) ToAPI() types.InternetRadioStation {
	return types.InternetRadioStation{
		ID:          m.ID,
		Name:        m.Name,
		StreamURL:   m.StreamURL,
		HomePageURL: m.HomepageURL,
	}
}

type PodcastChannelModel struct {
	ID               string
	URL              string
	Title            string
	Description      string
	CoverArt         string
	OriginalImageURL string
	Status           string
	ErrorMessage     string
	AddedAt          time.Time
	UpdatedAt        time.Time
}

func (m *PodcastChannelModel) ToAPI(episodes []types.PodcastEpisode) types.PodcastChannel {
	return types.PodcastChannel{
		ID:               m.ID,
		URL:              m.URL,
		Title:            m.Title,
		Description:      m.Description,
		CoverArt:         m.CoverArt,
		OriginalImageURL: m.OriginalImageURL,
		Status:           types.PodcastStatus(m.Status),
		ErrorMessage:     m.ErrorMessage,
		Episode:          episodes,
	}
}

type PodcastEpisodeModel struct {
	ID          string
	ChannelID   string
	MediaFileID sql.NullString
	StreamID    string
	Title       string
	Description string
	PublishDate sql.NullTime
	Status      string
	Duration    int
	FileSize    int64
	CreatedAt   time.Time
}

func (m *PodcastEpisodeModel) ToAPI() types.PodcastEpisode {
	// Podcast episodes inherit from Child in the API
	ep := types.PodcastEpisode{
		Child: types.Child{
			ID:          m.ID,
			Parent:      m.ChannelID, // Channel acts as parent
			IsDir:       false,
			Title:       m.Title,
			CoverArt:    "pod-" + m.ChannelID,
			Size:        m.FileSize,
			Duration:    m.Duration,
			Type:        "podcast",
			MediaType:   "song", // API treats downloaded podcasts as songs
			ContentType: "audio/mpeg",
		},
		StreamID:    m.StreamID,
		ChannelID:   m.ChannelID,
		Description: m.Description,
		Status:      types.PodcastStatus(m.Status),
	}

	if m.PublishDate.Valid {
		ep.PublishDate = m.PublishDate.Time.Format(time.RFC3339)
	}

	return ep
}

type TrackStatsModel struct {
	UserID      string
	MediaFileID string
	PlayCount   int
	PlayDate    sql.NullTime
	Rating      int
	Starred     bool
	StarredAt   sql.NullTime
}

type AlbumStatsModel struct {
	UserID    string
	AlbumID   string
	Rating    int
	Starred   bool
	StarredAt sql.NullTime
}

type ArtistStatsModel struct {
	UserID    string
	ArtistID  string
	Rating    int
	Starred   bool
	StarredAt sql.NullTime
}
