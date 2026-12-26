package db

import (
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/pulsar-dt/onzoku/internal/types"
)

type JSONSlice[T any] []T

func (j *JSONSlice[T]) Scan(value interface{}) error {
	if value == nil {
		*j = make([]T, 0)
		return nil
	}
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
	UserID             string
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
		Type:       "music",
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
	Disambiguation        string
	Missing               bool
	SimilarArtists        JSONSlice[string]
	ExternalInfoUpdatedAt sql.NullTime
	CreatedAt             sql.NullTime
	UpdatedAt             sql.NullTime

	AlbumCount int
	StarredAt  sql.NullTime
	UserRating int
}

func isAbsoluteHTTPURL(raw string) bool {
	s := strings.TrimSpace(raw)
	if len(s) < 8 {
		return false
	}
	lower := strings.ToLower(s)
	return strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://")
}

func (m *ArtistModel) ToAPI() types.ArtistID3 {
	artistImageURL := ""
	if trimmed := strings.TrimSpace(m.LargeImageURL); isAbsoluteHTTPURL(trimmed) {
		artistImageURL = trimmed
	}
	artist := types.ArtistID3{
		ID:             m.ID,
		Name:           m.Name,
		CoverArt:       "ar-" + m.ID,
		ArtistImageURL: artistImageURL,
		AlbumCount:     m.AlbumCount,
		UserRating:     m.UserRating,
		MusicBrainzID:  m.MusicBrainzArtistID,
		Disambiguation: m.Disambiguation,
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
	OriginalReleaseDate       string
	ReleaseDate               string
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
	ExternalURL               string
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
	EnrichedReleaseType       string
	EnrichedReleaseTypeSource string

	StarredAt sql.NullTime
}

func (m *AlbumModel) ToAPI() types.AlbumID3 {
	releaseTypes := m.ReleaseTypesJSON
	if len(releaseTypes) > 0 {
		tagged := false
		for _, rt := range releaseTypes {
			if strings.TrimSpace(rt) != "" {
				tagged = true
				break
			}
		}
		if !tagged {
			releaseTypes = nil
		}
	}
	if len(releaseTypes) == 0 && m.EnrichedReleaseType != "" {
		releaseTypes = []string{m.EnrichedReleaseType}
	}
	album := types.AlbumID3{
		ID:                        m.ID,
		Name:                      m.Name,
		Version:                   m.Version,
		Artist:                    m.AlbumArtist,
		ArtistID:                  m.AlbumArtistID.String,
		CoverArt:                  "al-" + m.ID,
		SongCount:                 m.SongCount,
		Duration:                  int(m.Duration),
		PlayCount:                 m.PlayCount,
		Year:                      m.MaxYear,
		Genre:                     m.Genre,
		UserRating:                m.UserRating,
		RecordLabels:              m.RecordLabelsJSON,
		MusicBrainzID:             m.MusicBrainzAlbumID,
		Genres:                    m.GenresJSON,
		Artists:                   m.ArtistsJSON,
		DisplayArtist:             m.DisplayArtist,
		ReleaseTypes:              releaseTypes,
		Moods:                     m.MoodsJSON,
		SortName:                  m.SortAlbumName,
		IsCompilation:             m.Compilation,
		ExplicitStatus:            m.ExplicitStatus,
		DiscTitles:                m.DiscTitlesJSON,
		LibraryID:                 m.LibraryID,
		EnrichedReleaseType:       m.EnrichedReleaseType,
		EnrichedReleaseTypeSource: m.EnrichedReleaseTypeSource,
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

	parseDate := func(s string) *types.ItemDate {
		var t time.Time
		var err error
		switch {
		case len(s) >= 10:
			t, err = time.Parse("2006-01-02", s[:10])
		case len(s) >= 7:
			t, err = time.Parse("2006-01", s[:7])
		case len(s) >= 4:
			t, err = time.Parse("2006", s[:4])
		default:
			return nil
		}
		if err != nil {
			return nil
		}
		d := &types.ItemDate{Year: t.Year()}
		if len(s) >= 7 {
			d.Month = int(t.Month())
		}
		if len(s) >= 10 {
			d.Day = t.Day()
		}
		return d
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
	ReleaseDate            string
	OriginalReleaseDate    string
	Version                string
	MBZReleaseGroupID      string
	Label                  string
	ReleaseType            string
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
	Lyrics                 []byte
	Comment                string
	MusicBrainzRecordingID string
	MusicBrainzTrackID     string
	MBZAlbumReleaseID      string
	ExplicitStatus         string
	DisplayArtist          string
	DisplayAlbumArtist     string
	DisplayComposer        string
	GroupingsJSON          JSONSlice[string]
	Work                   string
	MBZWorkID              string
	MovementName           string
	MovementNumber         int
	MovementCount          int
	DiscSubtitle           string
	DiscArtPath            string
	Disambiguation         string
	CreatedAt              sql.NullTime
	UpdatedAt              sql.NullTime
	PlayedAt               sql.NullTime

	StarredAt   sql.NullTime
	UserRating  int
	PlayCount   int64
	PlayDate    sql.NullTime
	LibraryPath string
}

// RelativeTrackPath converts a stored track path into a forward-slash path
// relative to its library root without leaking host absolute directory paths.
func RelativeTrackPath(libPath, trackPath string) string {
	if trackPath == "" {
		return ""
	}
	cleanTrack := filepath.Clean(trackPath)
	if libPath != "" {
		cleanLib := filepath.Clean(libPath)
		if rel, err := filepath.Rel(cleanLib, cleanTrack); err == nil &&
			rel != "." && rel != ".." &&
			!strings.HasPrefix(rel, ".."+string(filepath.Separator)) &&
			!filepath.IsAbs(rel) {
			return filepath.ToSlash(rel)
		}
	}
	slash := filepath.ToSlash(cleanTrack)
	if !filepath.IsAbs(cleanTrack) && !strings.HasPrefix(slash, "/") && !strings.HasPrefix(slash, "../") && slash != ".." {
		return slash
	}
	return filepath.Base(cleanTrack)
}

func contentTypeForSuffix(suffix string) string {
	switch strings.ToLower(strings.TrimPrefix(strings.TrimSpace(suffix), ".")) {
	case "mp3":
		return "audio/mpeg"
	case "m4a", "m4b", "m4p", "mp4", "alac":
		return "audio/mp4"
	case "aac":
		return "audio/aac"
	case "flac":
		return "audio/flac"
	case "ogg", "oga", "opus":
		return "audio/ogg"
	case "wav":
		return "audio/wav"
	case "aiff", "aif":
		return "audio/aiff"
	case "ape":
		return "audio/x-ape"
	case "wv":
		return "audio/x-wavpack"
	case "dsf":
		return "audio/x-dsf"
	case "wma":
		return "audio/x-ms-wma"
	case "":
		return "application/octet-stream"
	default:
		return "audio/" + strings.ToLower(strings.TrimPrefix(strings.TrimSpace(suffix), "."))
	}
}

func (m *TrackModel) ToAPI() types.Child {
	parent := m.FolderID
	if parent == "" {
		parent = m.AlbumID.String
	}
	c := types.Child{
		ID:                 m.ID,
		Parent:             parent,
		IsDir:              false,
		Title:              m.Title,
		Album:              m.Album,
		Artist:             m.Artist,
		Track:              m.TrackNumber,
		Year:               m.Year,
		Genre:              m.Genre,
		CoverArt:           "mf-" + m.ID,
		Size:               m.Size,
		ContentType:        contentTypeForSuffix(m.Suffix),
		Suffix:             m.Suffix,
		Duration:           int(m.Duration),
		BitRate:            m.BitRate,
		BitDepth:           m.BitDepth,
		SamplingRate:       m.SampleRate,
		ChannelCount:       m.Channels,
		Path:               RelativeTrackPath(m.LibraryPath, m.Path),
		IsVideo:            false,
		UserRating:         m.UserRating,
		PlayCount:          m.PlayCount,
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
	if m.Work != "" {
		c.Works = []types.Work{{Name: m.Work, MusicBrainzID: m.MBZWorkID}}
	}
	if m.MovementName != "" || m.MovementNumber > 0 || m.MovementCount > 0 {
		c.Movements = []types.Movement{{Name: m.MovementName, Number: m.MovementNumber, Count: m.MovementCount}}
	}
	if len(m.GroupingsJSON) > 0 {
		c.Groupings = m.GroupingsJSON
	}
	if m.PlayDate.Valid {
		c.Played = m.PlayDate.Time.Format(time.RFC3339)
	} else if m.PlayedAt.Valid {
		c.Played = m.PlayedAt.Time.Format(time.RFC3339)
	}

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
	if m.LastLoginAt.Valid {
		u.LastLoggedIn = m.LastLoginAt.Time.Format(time.RFC3339)
	}

	return u
}

type APIKeyModel struct {
	ID         string
	UserID     string
	Name       string
	APIKeyHash string
	KeyPrefix  string
	Scopes     string
	CreatedAt  time.Time
	ExpiresAt  sql.NullTime
	LastUsedAt sql.NullTime
	LastUsedIP string
}

func (m *APIKeyModel) ToAPI(username string) types.TokenInfo {
	return types.TokenInfo{
		Username: username,
	}
}

type PlaylistModel struct {
	ID           string
	OwnerID      string
	Name         string
	Comment      string
	Public       bool
	Path         string
	Sync         bool
	SourcePath   sql.NullString
	Duration     float64
	SongCount    int
	Size         int64
	CreatedAt    sql.NullTime
	UpdatedAt    sql.NullTime
	OwnerName    string
	AllowedUsers []string
}

func (m *PlaylistModel) ToAPI() types.Playlist {
	p := types.Playlist{
		ID:          m.ID,
		Name:        m.Name,
		Comment:     m.Comment,
		Owner:       m.OwnerName,
		Public:      m.Public,
		SongCount:   m.SongCount,
		Duration:    int(m.Duration),
		AllowedUser: m.AllowedUsers,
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
		Username: "",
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
	Password    string
	VisitCount  int
	Expires     sql.NullTime
	LastVisited sql.NullTime
	CreatedAt   time.Time
}

func (m *ShareModel) ToAPI(entries []types.Child) types.Share {
	s := types.Share{
		ID:          m.ID,
		URL:         "",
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
	s.HasPassword = m.Password != ""
	return s
}

type StarredID struct {
	ID string
}

type SearchResultModel struct {
	ItemID   string
	ItemType string
}

type RadioStationModel struct {
	ID           string
	Name         string
	StreamURL    string
	HomepageURL  string
	CoverArtPath string
	CreatedAt    time.Time
	UpdatedAt    time.Time
}

func (m *RadioStationModel) ToAPI() types.InternetRadioStation {
	s := types.InternetRadioStation{
		ID:        m.ID,
		Name:      m.Name,
		StreamURL: m.StreamURL,
		HomeURL:   m.HomepageURL,
	}
	if m.CoverArtPath != "" {
		s.CoverArt = "ir-" + m.ID
	}
	return s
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
	Enclosure   string
}

func (m *PodcastEpisodeModel) ToAPI() types.PodcastEpisode {
	ep := types.PodcastEpisode{
		Child: types.Child{
			ID:          m.ID,
			Parent:      m.ChannelID,
			IsDir:       false,
			Title:       m.Title,
			CoverArt:    "pod-" + m.ChannelID,
			Size:        m.FileSize,
			Duration:    m.Duration,
			Type:        "podcast",
			MediaType:   "song",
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
