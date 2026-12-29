package tagger

import "time"

const (
	DefaultAutoApplyThreshold = 0.90
	DefaultPathTemplate       = "$albumartist/$album ($year)/$track - $title"
	DefaultSingletonTemplate  = "$artist/$title"
)

const (
	QueueStatusIdentifying   = "identifying"
	QueueStatusPendingReview = "pending_review"
	QueueStatusApplied       = "applied"
	QueueStatusSkipped       = "skipped"
	QueueStatusError         = "error"
)

// Config holds user-configurable settings for the optional beets tagger.
type Config struct {
	Enabled            bool    `json:"enabled"`
	AutoApplyThreshold float64 `json:"autoApplyThreshold"`
	ReviewAll          bool    `json:"reviewAll"`
	PathTemplate       string  `json:"pathTemplate"`
	SingletonTemplate  string  `json:"singletonTemplate"`
	FetchArt           bool    `json:"fetchArt"`
	UseAcoustID        bool    `json:"useAcoustID"`
	AcoustIDKey        string  `json:"acoustIDKey,omitempty"`
	OrganizeFiles      bool    `json:"organizeFiles"`
}

// DefaultConfig returns the default tagger configuration.
func DefaultConfig() Config {
	return Config{
		Enabled:            false,
		AutoApplyThreshold: DefaultAutoApplyThreshold,
		ReviewAll:          false,
		PathTemplate:       DefaultPathTemplate,
		SingletonTemplate:  DefaultSingletonTemplate,
		FetchArt:           true,
		UseAcoustID:        true,
		OrganizeFiles:      true,
	}
}

// Normalize clamps out-of-range values and fills empty templates with defaults.
func (c *Config) Normalize() {
	if c.AutoApplyThreshold < 0 {
		c.AutoApplyThreshold = 0
	}
	if c.AutoApplyThreshold > 1 {
		c.AutoApplyThreshold = 1
	}
	if c.PathTemplate == "" {
		c.PathTemplate = DefaultPathTemplate
	}
	if c.SingletonTemplate == "" {
		c.SingletonTemplate = DefaultSingletonTemplate
	}
}

// Status describes the runtime installation state, configuration, and queue summary.
type Status struct {
	Installed       bool   `json:"installed"`
	Installing      bool   `json:"installing"`
	PythonAvailable bool   `json:"pythonAvailable"`
	FpcalcAvailable bool   `json:"fpcalcAvailable"`
	BeetsVersion    string `json:"beetsVersion,omitempty"`
	VenvPath        string `json:"venvPath"`
	InstallLog      string `json:"installLog,omitempty"`
	LastError       string `json:"lastError,omitempty"`
	Config          Config `json:"config"`
	PendingCount    int    `json:"pendingCount"`
	TotalQueueCount int    `json:"totalQueueCount"`
}

// TrackTags represents metadata for a single audio track.
type TrackTags struct {
	Path          string   `json:"path,omitempty"`
	Filename      string   `json:"filename,omitempty"`
	Title         string   `json:"title"`
	Artist        string   `json:"artist"`
	Artists       []string `json:"artists,omitempty"`
	Album         string   `json:"album"`
	AlbumArtist   string   `json:"albumArtist"`
	AlbumArtists  []string `json:"albumArtists,omitempty"`
	Genre         string   `json:"genre"`
	Year          int      `json:"year"`
	Track         int      `json:"track"`
	TrackTotal    int      `json:"trackTotal"`
	Disc          int      `json:"disc"`
	DiscTotal     int      `json:"discTotal"`
	Duration         int      `json:"duration"`
	Format           string   `json:"format,omitempty"`
	MBRecordingID    string   `json:"mbRecordingId,omitempty"`
	MBReleaseID      string   `json:"mbReleaseId,omitempty"`
	MBReleaseGroupID string   `json:"mbReleaseGroupId,omitempty"`
	ISRC             string   `json:"isrc,omitempty"`
	Barcode          string   `json:"barcode,omitempty"`
	CatalogNum       string   `json:"catalognum,omitempty"`
	Label            string   `json:"label,omitempty"`
}

// TrackMatch pairs an audio file's existing tags with a candidate's proposed tags.
type TrackMatch struct {
	SourcePath string    `json:"sourcePath"`
	Before     TrackTags `json:"before"`
	After      TrackTags `json:"after"`
	DestPath   string    `json:"destPath,omitempty"`
	Distance   float64   `json:"distance"`
}

// Candidate represents a release or track match returned by beets.
type Candidate struct {
	ID         string       `json:"id"`
	DataSource string       `json:"dataSource"`
	Album      string       `json:"album"`
	Artist     string       `json:"artist"`
	Year       int          `json:"year"`
	Country    string       `json:"country,omitempty"`
	Media      string       `json:"media,omitempty"`
	Label      string       `json:"label,omitempty"`
	TrackCount int          `json:"trackCount"`
	Confidence float64      `json:"confidence"`
	Distance   float64      `json:"distance"`
	CoverURL   string       `json:"coverUrl,omitempty"`
	Tracks     []TrackMatch `json:"tracks"`
}

// QueueItem tracks a batch of uploaded or selected files through identification and tagging.
type QueueItem struct {
	ID                  string      `json:"id"`
	CreatedAt           time.Time   `json:"createdAt"`
	UpdatedAt           time.Time   `json:"updatedAt"`
	Status              string      `json:"status"`
	LibraryID           int         `json:"libraryId"`
	SourceDir           string      `json:"sourceDir"`
	IsLibraryItem       bool        `json:"isLibraryItem,omitempty"`
	Label               string      `json:"label,omitempty"`
	Files               []string    `json:"files"`
	CurrentTags         []TrackTags `json:"currentTags,omitempty"`
	Candidates          []Candidate `json:"candidates,omitempty"`
	SelectedCandidateID string      `json:"selectedCandidateId,omitempty"`
	AppliedPaths        []string    `json:"appliedPaths,omitempty"`
	Error               string      `json:"error,omitempty"`
}

// ApplyRequest describes how to apply tags and optional file organization to a queue item.
type ApplyRequest struct {
	QueueID       string      `json:"queueId"`
	CandidateID   string      `json:"candidateId,omitempty"`
	Overrides     []TrackTags `json:"overrides,omitempty"`
	OrganizeFiles *bool       `json:"organizeFiles,omitempty"`
	FetchArt      *bool       `json:"fetchArt,omitempty"`
	PathTemplate  string      `json:"pathTemplate,omitempty"`
}

// SearchRequest describes a manual MusicBrainz search or direct MBID lookup for a queue item.
type SearchRequest struct {
	QueueID     string `json:"queueId"`
	Artist      string `json:"artist,omitempty"`
	Album       string `json:"album,omitempty"`
	Title       string `json:"title,omitempty"`
	Query       string `json:"query,omitempty"`
	ReleaseID   string `json:"releaseId,omitempty"`
	RecordingID string `json:"recordingId,omitempty"`
	Limit       int    `json:"limit,omitempty"`
}

// AttachCandidateRequest attaches a search candidate or direct MBID lookup result to a queue item.
type AttachCandidateRequest struct {
	QueueID     string     `json:"queueId"`
	ReleaseID   string     `json:"releaseId,omitempty"`
	RecordingID string     `json:"recordingId,omitempty"`
	Candidate   *Candidate `json:"candidate,omitempty"`
}

// TemplatePreset describes a named path template preset for the admin UI.
type TemplatePreset struct {
	Name        string `json:"name"`
	Template    string `json:"template"`
	Description string `json:"description"`
}
