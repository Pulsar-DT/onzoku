package sonic

import (
	"runtime"

	"github.com/pulsar-dt/onzoku/internal/db"
)

// MaxWorkers returns the maximum supported number of parallel analysis workers.
func MaxWorkers() int {
	n := runtime.NumCPU()
	if n < 1 {
		return 1
	}
	return n
}

// DefaultWorkers returns the default number of parallel analysis workers: clamp(NumCPU/2, 1, 8).
func DefaultWorkers() int {
	w := runtime.NumCPU() / 2
	if w < 1 {
		return 1
	}
	if w > 8 {
		return 8
	}
	return w
}

// ClampWorkers normalizes a configured worker count into [1, MaxWorkers()].
// Non-positive values fall back to DefaultWorkers().
func ClampWorkers(n int) int {
	if n <= 0 {
		return DefaultWorkers()
	}
	maxW := MaxWorkers()
	if n > maxW {
		return maxW
	}
	return n
}

// Config holds user-configurable settings for the built-in Sonic Analyzer.
type Config struct {
	Enabled     bool `json:"enabled"`
	AutoAnalyze bool `json:"autoAnalyze"`
	Workers     int  `json:"workers"`
}

// DefaultConfig returns the default sonic analyzer configuration.
func DefaultConfig() Config {
	return Config{
		Enabled:     false,
		AutoAnalyze: false,
		Workers:     DefaultWorkers(),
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
	Workers         int    `json:"workers"`
	MaxWorkers      int    `json:"maxWorkers"`
	Running         bool   `json:"running"`
	Analyzed        int    `json:"analyzed"`
	Total           int    `json:"total"`
	CurrentTrack    string                `json:"currentTrack,omitempty"`
	LastError       string                `json:"lastError,omitempty"`
	InstallLog      string                `json:"installLog,omitempty"`
	Stats           *db.SonicLibraryStats `json:"stats,omitempty"`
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
	MediaFileID  string    `json:"mediaFileId"`
	Score        float64   `json:"score"`
	Mood         string    `json:"mood,omitempty"`
	Energy       float64   `json:"energy,omitempty"`
	Brightness   float64   `json:"brightness,omitempty"`
	BPM          float64   `json:"bpm,omitempty"`
	StdEmbedding []float32 `json:"-"`
}
