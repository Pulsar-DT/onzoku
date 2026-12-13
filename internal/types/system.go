package types

// License represents the server license status.
type License struct {
	Valid          bool   `json:"valid" xml:"valid,attr"`
	Email          string `json:"email,omitempty" xml:"email,attr,omitempty"`
	LicenseExpires string `json:"licenseExpires,omitempty" xml:"licenseExpires,attr,omitempty"`
	TrialExpires   string `json:"trialExpires,omitempty" xml:"trialExpires,attr,omitempty"`
}

// ScanStatus represents the library scan status.
type ScanStatus struct {
	Scanning  bool     `json:"scanning" xml:"scanning,attr"`
	Phase     string   `json:"phase,omitempty" xml:"phase,attr,omitempty"`
	Processed int      `json:"processed,omitempty" xml:"processed,attr,omitempty"`
	Total     int      `json:"total,omitempty" xml:"total,attr,omitempty"`
	LastScan  string   `json:"lastScan,omitempty" xml:"lastScan,attr,omitempty"`
	Errors    []string `json:"errors,omitempty" xml:"errors>error"`
	Count     int      `json:"count,omitempty" xml:"count,attr,omitempty"`
}

// OpenSubsonicExtension represents a supported OpenSubsonic API extension.
type OpenSubsonicExtension struct {
	Name          string   `json:"name" xml:"name,attr"`
	Versions      []int    `json:"versions" xml:"versions>version"`
	ServerVersion string   `json:"serverVersion,omitempty" xml:"serverVersion,attr,omitempty"`
	Capabilities  []string `json:"capabilities,omitempty" xml:"capabilities>capability,omitempty"`
}

// MusicFolder represents a configured music folder.
type MusicFolder struct {
	ID   int    `json:"id" xml:"id,attr"`
	Name string `json:"name,omitempty" xml:"name,attr,omitempty"`
}

// MusicFolders represents a list of music folders.
type MusicFolders struct {
	MusicFolder []MusicFolder `json:"musicFolder,omitempty" xml:"musicFolder,omitempty"`
}

// InternetRadioStation represents an internet radio station.
type InternetRadioStation struct {
	ID        string `json:"id" xml:"id,attr"`
	Name      string `json:"name" xml:"name,attr"`
	StreamURL string `json:"streamUrl" xml:"streamUrl,attr"`
	HomeURL   string `json:"homePageUrl,omitempty" xml:"homePageUrl,attr,omitempty"`
	CoverArt  string `json:"coverArt,omitempty" xml:"coverArt,attr,omitempty"`
}

// InternetRadioStations represents a list of internet radio stations.
type InternetRadioStations struct {
	InternetRadioStation []InternetRadioStation `json:"internetRadioStation,omitempty" xml:"internetRadioStation,omitempty"`
}
