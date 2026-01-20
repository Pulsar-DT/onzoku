package types

// Bookmark represents a media bookmark.
type Bookmark struct {
	Entry    Child  `json:"entry" xml:"entry"`
	Position int64  `json:"position" xml:"position,attr"`
	Username string `json:"username" xml:"username,attr"`
	Comment  string `json:"comment,omitempty" xml:"comment,attr,omitempty"`
	Created  string `json:"created" xml:"created,attr"`
	Changed  string `json:"changed" xml:"changed,attr"`
}

// Bookmarks represents a list of bookmarks.
type Bookmarks struct {
	Bookmark []Bookmark `json:"bookmark,omitempty" xml:"bookmark,omitempty"`
}
