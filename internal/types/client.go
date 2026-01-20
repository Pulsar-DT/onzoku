package types

// ClientInfo contains information about the client's capabilities.
type ClientInfo struct {
	Name                       string               `json:"name" xml:"name,attr"`
	Platform                   string               `json:"platform" xml:"platform,attr"`
	MaxAudioBitrate            int                  `json:"maxAudioBitrate,omitempty" xml:"maxAudioBitrate,attr,omitempty"`
	MaxTranscodingAudioBitrate int                  `json:"maxTranscodingAudioBitrate,omitempty" xml:"maxTranscodingAudioBitrate,attr,omitempty"`
	DirectPlayProfiles         []DirectPlayProfile  `json:"directPlayProfiles,omitempty" xml:"directPlayProfiles>directPlayProfile,omitempty"`
	TranscodingProfiles        []TranscodingProfile `json:"transcodingProfiles,omitempty" xml:"transcodingProfiles>transcodingProfile,omitempty"`
	CodecProfiles              []CodecProfile       `json:"codecProfiles,omitempty" xml:"codecProfiles>codecProfile,omitempty"`
}

// DirectPlayProfile defines a profile for direct playback.
type DirectPlayProfile struct {
	Containers       []string `json:"containers" xml:"containers>container"`
	AudioCodecs      []string `json:"audioCodecs" xml:"audioCodecs>audioCodec"`
	Protocols        []string `json:"protocols" xml:"protocols>protocol"`
	MaxAudioChannels int      `json:"maxAudioChannels,omitempty" xml:"maxAudioChannels,attr,omitempty"`
}

// TranscodingProfile defines a transcoding profile.
type TranscodingProfile struct {
	Container        string `json:"container" xml:"container,attr"`
	AudioCodec       string `json:"audioCodec" xml:"audioCodec,attr"`
	Protocol         string `json:"protocol" xml:"protocol,attr"`
	MaxAudioChannels int    `json:"maxAudioChannels,omitempty" xml:"maxAudioChannels,attr,omitempty"`
}

// CodecProfile defines a codec profile with optional limitations.
type CodecProfile struct {
	Type        string       `json:"type" xml:"type,attr"`
	Name        string       `json:"name" xml:"name,attr"`
	Limitations []Limitation `json:"limitations,omitempty" xml:"limitations>limitation,omitempty"`
}

// Limitation defines a limitation for a codec profile.
type Limitation struct {
	Name       string   `json:"name" xml:"name,attr"`
	Comparison string   `json:"comparison" xml:"comparison,attr"`
	Values     []string `json:"values" xml:"values>value"`
	Required   bool     `json:"required" xml:"required,attr"`
}
