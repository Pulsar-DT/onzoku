package types

// ChatMessage represents a chat message.
type ChatMessage struct {
	Username string `json:"username" xml:"username,attr"`
	Time     int64  `json:"time" xml:"time,attr"`
	Message  string `json:"message" xml:"message,attr"`
}

// ChatMessages represents a list of chat messages.
type ChatMessages struct {
	ChatMessage []ChatMessage `json:"chatMessage,omitempty" xml:"chatMessage,omitempty"`
}
