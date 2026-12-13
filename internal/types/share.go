package types

// Share represents a shared media entry.
type Share struct {
	ID          string  `json:"id" xml:"id,attr"`
	URL         string  `json:"url" xml:"url,attr"`
	Description string  `json:"description,omitempty" xml:"description,attr,omitempty"`
	Username    string  `json:"username" xml:"username,attr"`
	Created     string  `json:"created" xml:"created,attr"`
	Expires     string  `json:"expires,omitempty" xml:"expires,attr,omitempty"`
	LastVisited string  `json:"lastVisited,omitempty" xml:"lastVisited,attr,omitempty"`
	HasPassword bool    `json:"hasPassword,omitempty" xml:"hasPassword,attr,omitempty"`
	VisitCount  int     `json:"visitCount" xml:"visitCount,attr"`
	Entry       []Child `json:"entry,omitempty" xml:"entry,omitempty"`
}

// Shares represents a list of shares.
type Shares struct {
	Share []Share `json:"share,omitempty" xml:"share,omitempty"`
}
