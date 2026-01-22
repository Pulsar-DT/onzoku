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
	Scanning bool `json:"scanning" xml:"scanning,attr"`
	Count    int  `json:"count,omitempty" xml:"count,attr,omitempty"`
}

// OpenSubsonicExtension represents a supported OpenSubsonic API extension.
type OpenSubsonicExtension struct {
	Name     string `json:"name" xml:"name,attr"`
	Versions []int  `json:"versions" xml:"versions>version"` // Assumption: <versions><version>1</version>...</versions>
}

type OpenSubsonicExtensions struct {
	Extensions []OpenSubsonicExtension `json:"openSubsonicExtensions" xml:"openSubsonicExtensions"`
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
	ID          string `json:"id" xml:"id,attr"`
	Name        string `json:"name" xml:"name,attr"`
	StreamURL   string `json:"streamUrl" xml:"streamUrl,attr"`
	HomePageURL string `json:"homepageUrl,omitempty" xml:"homepageUrl,attr,omitempty"`
}

// InternetRadioStations represents a list of internet radio stations.
type InternetRadioStations struct {
	InternetRadioStation []InternetRadioStation `json:"internetRadioStation,omitempty" xml:"internetRadioStation,omitempty"`
}
