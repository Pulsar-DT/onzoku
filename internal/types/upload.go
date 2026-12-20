package types

// Upload is one ingested track (OpenSubsonic): the new track's id plus the id3 fields parsed from the uploaded file.
type Upload struct {
	ID          string `json:"id" xml:"id,attr"`
	Title       string `json:"title,omitempty" xml:"title,attr,omitempty"`
	Artist      string `json:"artist,omitempty" xml:"artist,attr,omitempty"`
	TrackNumber *int   `json:"trackNumber,omitempty" xml:"trackNumber,attr,omitempty"`
	Year        *int   `json:"year,omitempty" xml:"year,attr,omitempty"`
	Genre       string `json:"genre,omitempty" xml:"genre,attr,omitempty"`
	Album       string `json:"album,omitempty" xml:"album,attr,omitempty"`
	BPM         *int   `json:"bpm,omitempty" xml:"bpm,attr,omitempty"`
	Size        int64  `json:"size,omitempty" xml:"size,attr,omitempty"`
	Suffix      string `json:"suffix,omitempty" xml:"suffix,attr,omitempty"`
}

type UploadSkipped struct {
	Name   string `json:"name" xml:"name,attr"`
	Reason string `json:"reason,omitempty" xml:"reason,attr,omitempty"`
}

type UploadResult struct {
	Uploads        []Upload        `json:"upload,omitempty" xml:"upload"`
	Skipped        []UploadSkipped `json:"skipped,omitempty" xml:"skipped"`
	TaggerStatus   string          `json:"taggerStatus,omitempty" xml:"taggerStatus,attr,omitempty"`
	TaggerQueueID  string          `json:"taggerQueueId,omitempty" xml:"taggerQueueId,attr,omitempty"`
	TaggerQueueIDs []string        `json:"taggerQueueIds,omitempty" xml:"taggerQueueIds,omitempty"`
}
