package types

// StreamDetails provides details about a media stream.
type StreamDetails struct {
	Protocol        string `json:"protocol" xml:"protocol,attr"`
	Container       string `json:"container" xml:"container,attr"`
	Codec           string `json:"codec" xml:"codec,attr"`
	AudioChannels   int    `json:"audioChannels,omitempty" xml:"audioChannels,attr,omitempty"`
	AudioBitrate    int    `json:"audioBitrate,omitempty" xml:"audioBitrate,attr,omitempty"`
	AudioProfile    string `json:"audioProfile,omitempty" xml:"audioProfile,attr,omitempty"`
	AudioSamplerate int    `json:"audioSamplerate,omitempty" xml:"audioSamplerate,attr,omitempty"`
	AudioBitdepth   int    `json:"audioBitdepth,omitempty" xml:"audioBitdepth,attr,omitempty"`
}

// TranscodeDecision represents the response from the getTranscodeDecision endpoint.
type TranscodeDecision struct {
	CanDirectPlay   bool           `json:"canDirectPlay" xml:"canDirectPlay,attr"`
	CanTranscode    bool           `json:"canTranscode" xml:"canTranscode,attr"`
	TranscodeReason []string       `json:"transcodeReason,omitempty" xml:"transcodeReason,omitempty"`
	ErrorReason     string         `json:"errorReason,omitempty" xml:"errorReason,attr,omitempty"`
	TranscodeParams string         `json:"transcodeParams,omitempty" xml:"transcodeParams,attr,omitempty"`
	SourceStream    *StreamDetails `json:"sourceStream,omitempty" xml:"sourceStream,omitempty"`
	TranscodeStream *StreamDetails `json:"transcodeStream,omitempty" xml:"transcodeStream,omitempty"`
}
