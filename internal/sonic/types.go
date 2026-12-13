package sonic

// Config holds user-configurable settings for the built-in Sonic Analyzer.
type Config struct {
	Enabled     bool `json:"enabled"`
	AutoAnalyze bool `json:"autoAnalyze"`
}

// DefaultConfig returns the default sonic analyzer configuration.
func DefaultConfig() Config {
	return Config{
		Enabled:     false,
		AutoAnalyze: false,
	}
}

// Status describes the runtime installation, configuration, and analysis state.
type Status struct {
	Installed       bool   `json:"installed"`
	Installing      bool   `json:"installing"`
	PythonAvailable bool   `json:"pythonAvailable"`
	FFmpegAvailable bool   `json:"ffmpegAvailable"`
	Enabled         bool   `json:"enabled"`
	AutoAnalyze     bool   `json:"autoAnalyze"`
	Running         bool   `json:"running"`
	Analyzed        int    `json:"analyzed"`
	Total           int    `json:"total"`
	CurrentTrack    string `json:"currentTrack,omitempty"`
	LastError       string `json:"lastError,omitempty"`
	InstallLog      string `json:"installLog,omitempty"`
}

// AnalysisResult is the JSON output returned by analyzer.py for a single track.
type AnalysisResult struct {
	Embedding  []float32 `json:"embedding"`
	Mood       string    `json:"mood"`
	Energy     float64   `json:"energy"`
	Brightness float64   `json:"brightness"`
	BPM        float64   `json:"bpm"`
}

// SimilarityHit represents a ranked candidate returned by FindSimilar or FindPath.
type SimilarityHit struct {
	MediaFileID string  `json:"mediaFileId"`
	Score       float64 `json:"score"`
	Mood        string  `json:"mood,omitempty"`
	Energy      float64 `json:"energy,omitempty"`
	Brightness  float64 `json:"brightness,omitempty"`
	BPM         float64 `json:"bpm,omitempty"`
}
