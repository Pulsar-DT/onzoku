package types

// ChatMessage represents a chat message.
type ChatMessage struct {
	Username string `json:"username" xml:"username,attr"`
	Time     int64  `json:"time" xml:"time,attr"`
	Message  string `json:"message" xml:"message,attr"` // message is often text content in XML? Docs say "The message". Example shows it as value in JSON. Legacy XML: <chatMessage username="user" time="123">Message</chatMessage>? or <chatMessage ... message="Message" />?
	// Legacy Subsonic often puts message as content. But `error` has message as attribute.
	// Let's check `chatMessage.md`. JSON `{"message": "Api Script Testing"}`.
	// If I assume attribute for consistency with other "message" fields in Subsonic (like error), I'll use `xml:"message,attr"`.
}

// ChatMessages represents a list of chat messages.
type ChatMessages struct {
	ChatMessage []ChatMessage `json:"chatMessage,omitempty" xml:"chatMessage,omitempty"`
}
