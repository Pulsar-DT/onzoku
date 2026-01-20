package types

// PodcastStatus represents the status of a podcast channel or episode.
type PodcastStatus string

const (
	PodcastStatusNew         PodcastStatus = "new"
	PodcastStatusDownloading PodcastStatus = "downloading"
	PodcastStatusCompleted   PodcastStatus = "completed"
	PodcastStatusError       PodcastStatus = "error"
	PodcastStatusDeleted     PodcastStatus = "deleted"
	PodcastStatusSkipped     PodcastStatus = "skipped"
)

// PodcastChannel represents a podcast channel.
type PodcastChannel struct {
	ID               string           `json:"id" xml:"id,attr"`
	URL              string           `json:"url" xml:"url,attr"`
	Title            string           `json:"title,omitempty" xml:"title,attr,omitempty"`
	Description      string           `json:"description,omitempty" xml:"description,attr,omitempty"`
	CoverArt         string           `json:"coverArt,omitempty" xml:"coverArt,attr,omitempty"`
	OriginalImageURL string           `json:"originalImageUrl,omitempty" xml:"originalImageUrl,attr,omitempty"`
	Status           PodcastStatus    `json:"status" xml:"status,attr"`
	ErrorMessage     string           `json:"errorMessage,omitempty" xml:"errorMessage,attr,omitempty"`
	Episode          []PodcastEpisode `json:"episode,omitempty" xml:"episode,omitempty"`
}

// PodcastEpisode represents a podcast episode.
type PodcastEpisode struct {
	Child
	StreamID    string        `json:"streamId,omitempty" xml:"streamId,attr,omitempty"`
	ChannelID   string        `json:"channelId" xml:"channelId,attr"`
	Description string        `json:"description,omitempty" xml:"description,attr,omitempty"`
	Status      PodcastStatus `json:"status" xml:"status,attr"`
	PublishDate string        `json:"publishDate,omitempty" xml:"publishDate,attr,omitempty"`
}

// NewestPodcasts represents the response for getNewestPodcasts.
type NewestPodcasts struct {
	Episode []PodcastEpisode `json:"episode,omitempty" xml:"episode,omitempty"`
}

// Podcasts represents a list of podcast channels.
type Podcasts struct {
	Channel []PodcastChannel `json:"channel,omitempty" xml:"channel,omitempty"`
}
