package types

// OnzokuAPIKey is one API key (hashed, optionally expiring).
type OnzokuAPIKey struct {
	ID         string   `json:"id" xml:"id,attr"`
	UserID     string   `json:"userId" xml:"userId,attr"`
	User       string   `json:"user,omitempty" xml:"user,attr,omitempty"`
	Name       string   `json:"name" xml:"name,attr"`
	Key        string   `json:"key,omitempty" xml:"key,attr,omitempty"`
	KeyPrefix  string   `json:"keyPrefix,omitempty" xml:"keyPrefix,attr,omitempty"`
	Scopes     []string `json:"scopes,omitempty" xml:"scopes,omitempty"`
	CreatedAt  string   `json:"createdAt" xml:"createdAt,attr"`
	ExpiresAt  string   `json:"expiresAt,omitempty" xml:"expiresAt,attr,omitempty"`
	LastUsedAt string   `json:"lastUsedAt,omitempty" xml:"lastUsedAt,attr,omitempty"`
	LastUsedIP string   `json:"lastUsedIp,omitempty" xml:"lastUsedIp,attr,omitempty"`
}

// OnzokuAPIKeys is the onzoku/apiKey list payload.
type OnzokuAPIKeys struct {
	APIKey []OnzokuAPIKey `json:"onzokuApiKey,omitempty" xml:"onzokuApiKey,omitempty"`
}

// OnzokuLibraryScan is one per-library scan row.
type OnzokuLibraryScan struct {
	LibraryID int      `json:"libraryId" xml:"libraryId,attr"`
	Name      string   `json:"name" xml:"name,attr"`
	Path      string   `json:"path" xml:"path,attr"`
	State     string   `json:"state" xml:"state,attr"`
	Phase     string   `json:"phase,omitempty" xml:"phase,attr,omitempty"`
	Processed int      `json:"processed,omitempty" xml:"processed,attr,omitempty"`
	Total     int      `json:"total,omitempty" xml:"total,attr,omitempty"`
	LastScan  string   `json:"lastScan,omitempty" xml:"lastScan,attr,omitempty"`
	Errors    []string `json:"errors,omitempty" xml:"errors>error"`
}

// OnzokuScan is the onzoku/scan status payload: aggregate attributes plus one row per library.
type OnzokuScan struct {
	Scanning  bool                `json:"scanning" xml:"scanning,attr"`
	Paused    bool                `json:"paused" xml:"paused,attr"`
	Processed int                 `json:"processed,omitempty" xml:"processed,attr,omitempty"`
	Total     int                 `json:"total,omitempty" xml:"total,attr,omitempty"`
	LastScan  string              `json:"lastScan,omitempty" xml:"lastScan,attr,omitempty"`
	Libraries []OnzokuLibraryScan `json:"onzokuLibraryScan,omitempty" xml:"onzokuLibraryScan,omitempty"`
}

// OnzokuDBInfo is the database block of onzoku/server.
type OnzokuDBInfo struct {
	Engine     string `json:"engine" xml:"engine,attr"`
	SizeBytes  int64  `json:"sizeBytes" xml:"sizeBytes,attr"`
	FTSRows    int64  `json:"ftsRows" xml:"ftsRows,attr"`
	MediaFiles int64  `json:"mediaFiles" xml:"mediaFiles,attr"`
	FTSHealthy bool   `json:"ftsHealthy" xml:"ftsHealthy,attr"`
}

// OnzokuFFmpeg is the FFmpeg block of onzoku/server (version = first line of -version, empty when absent).
type OnzokuFFmpeg struct {
	Path    string `json:"path" xml:"path,attr"`
	Present bool   `json:"present" xml:"present,attr"`
	Version string `json:"version,omitempty" xml:"version,attr,omitempty"`
}

// OnzokuLibraryTotals is the summed library block of onzoku/server.
type OnzokuLibraryTotals struct {
	Count       int     `json:"count" xml:"count,attr"`
	Songs       int     `json:"songs" xml:"songs,attr"`
	Albums      int     `json:"albums" xml:"albums,attr"`
	Artists     int     `json:"artists" xml:"artists,attr"`
	SizeBytes   int64   `json:"sizeBytes" xml:"sizeBytes,attr"`
	DurationSec float64 `json:"durationSec" xml:"durationSec,attr"`
}

// OnzokuServerInfo is the onzoku/server payload.
type OnzokuServerInfo struct {
	Version   string              `json:"version" xml:"version,attr"`
	GitCommit string              `json:"gitCommit,omitempty" xml:"gitCommit,attr,omitempty"`
	BuildDate string              `json:"buildDate,omitempty" xml:"buildDate,attr,omitempty"`
	StartedAt string              `json:"startedAt" xml:"startedAt,attr"`
	UptimeSec int64               `json:"uptimeSec" xml:"uptimeSec,attr"`
	DB        OnzokuDBInfo        `json:"db" xml:"db"`
	FFmpeg    OnzokuFFmpeg        `json:"ffmpeg" xml:"ffmpeg"`
	Libraries OnzokuLibraryTotals `json:"libraries" xml:"libraries"`
}

// OnzokuLogEntry is one ring-buffer line.
type OnzokuLogEntry struct {
	Seq   int64  `json:"seq" xml:"seq,attr"`
	Time  string `json:"time" xml:"time,attr"`
	Level string `json:"level" xml:"level,attr"`
	Line  string `json:"line" xml:",chardata"`
}

// OnzokuLogEntries is the onzoku/logs query payload.
type OnzokuLogEntries struct {
	Next     int64            `json:"next" xml:"next,attr"`
	Count    int              `json:"count" xml:"count,attr"`
	Capacity int              `json:"capacity" xml:"capacity,attr"`
	Entries  []OnzokuLogEntry `json:"onzokuLogEntry,omitempty" xml:"onzokuLogEntry,omitempty"`
}

// OnzokuTranscodeProfile is one transcode_profile row.
type OnzokuTranscodeProfile struct {
	ID      string `json:"id" xml:"id,attr"`
	Format  string `json:"format" xml:"format,attr"`
	BitRate int    `json:"bitRate" xml:"bitRate,attr"`
	Builtin bool   `json:"builtin" xml:"builtin,attr"`
	Enabled bool   `json:"enabled" xml:"enabled,attr"`
}

// OnzokuTranscodePref is one transcode_pref row (per-user / per-client override; empty client = any client).
type OnzokuTranscodePref struct {
	UserID  string `json:"userId" xml:"userId,attr"`
	User    string `json:"user,omitempty" xml:"user,attr,omitempty"`
	Client  string `json:"client,omitempty" xml:"client,attr,omitempty"`
	Format  string `json:"format" xml:"format,attr"`
	BitRate int    `json:"bitRate" xml:"bitRate,attr"`
}

// OnzokuTranscodePrefs is the prefs block of the transcode list.
type OnzokuTranscodePrefs struct {
	Pref []OnzokuTranscodePref `json:"onzokuTranscodePref,omitempty" xml:"onzokuTranscodePref,omitempty"`
}

// OnzokuTranscodeProfiles is the onzoku/transcodeProfile list payload.
type OnzokuTranscodeProfiles struct {
	Profiles []OnzokuTranscodeProfile `json:"onzokuTranscodeProfile,omitempty" xml:"onzokuTranscodeProfile,omitempty"`
	Prefs    *OnzokuTranscodePrefs    `json:"prefs,omitempty" xml:"prefs,omitempty"`
}

// OnzokuTranscodeStats is the onzoku/transcodeStats payload.
type OnzokuTranscodeStats struct {
	FFmpegReady   bool   `json:"ffmpegReady" xml:"ffmpegReady,attr"`
	FFmpegPath    string `json:"ffmpegPath" xml:"ffmpegPath,attr"`
	CacheDir      string `json:"cacheDir" xml:"cacheDir,attr"`
	FileCount     int    `json:"fileCount" xml:"fileCount,attr"`
	SizeBytes     int64  `json:"sizeBytes" xml:"sizeBytes,attr"`
	MaxBytes      int64  `json:"maxBytes" xml:"maxBytes,attr"`
	MaxConcurrent int    `json:"maxConcurrent" xml:"maxConcurrent,attr"`
}

// OnzokuTranscodeClear is the onzoku/transcodeClear payload.
type OnzokuTranscodeClear struct {
	Removed int `json:"removed" xml:"removed,attr"`
}

// OnzokuLibrary is one music-library row (DB is source of truth).
type OnzokuLibrary struct {
	ID       int     `json:"id" xml:"id,attr"`
	Name     string  `json:"name" xml:"name,attr"`
	Path     string  `json:"path" xml:"path,attr"`
	Owner    string  `json:"owner,omitempty" xml:"owner,attr,omitempty"`
	Songs    int     `json:"songs,omitempty" xml:"songs,attr,omitempty"`
	Albums   int     `json:"albums,omitempty" xml:"albums,attr,omitempty"`
	Artists  int     `json:"artists,omitempty" xml:"artists,attr,omitempty"`
	Size     int64   `json:"size,omitempty" xml:"size,attr,omitempty"`
	Duration float64 `json:"duration,omitempty" xml:"duration,attr,omitempty"`
	LastScan string  `json:"lastScan,omitempty" xml:"lastScan,attr,omitempty"`
	Scanning bool    `json:"scanning" xml:"scanning,attr"`
}

// OnzokuLibraries is the onzoku/library list payload.
type OnzokuLibraries struct {
	Library []OnzokuLibrary `json:"onzokuLibrary,omitempty" xml:"onzokuLibrary,omitempty"`
}

// OnzokuUploadLibrary is the caller's own private upload library plus its real visibility state.
type OnzokuUploadLibrary struct {
	ID          int    `json:"id" xml:"id,attr"`
	Name        string `json:"name" xml:"name,attr"`
	Path        string `json:"path" xml:"path,attr"`
	Owner       string `json:"owner" xml:"owner,attr"`
	Shared      bool   `json:"shared" xml:"shared,attr"`
	Songs       int    `json:"songs,omitempty" xml:"songs,attr,omitempty"`
	AccessCount int    `json:"accessCount,omitempty" xml:"accessCount,attr,omitempty"`
	UserCount   int    `json:"userCount,omitempty" xml:"userCount,attr,omitempty"`
}

type OnzokuLyricsTrace struct {
	ID     string             `json:"id" xml:"id,attr"`
	Title  string             `json:"title" xml:"title,attr"`
	Artist string             `json:"artist" xml:"artist,attr"`
	Winner string             `json:"winner" xml:"winner,attr"`
	Timing string             `json:"timing,omitempty" xml:"timing,attr,omitempty"`
	Cached bool               `json:"cached" xml:"cached,attr"`
	Ref    string             `json:"ref,omitempty" xml:"ref,attr,omitempty"`
	Step   []OnzokuLyricsStep `json:"step,omitempty" xml:"step,omitempty"`
}

type OnzokuLyricsStep struct {
	Provider  string `json:"provider" xml:"provider,attr"`
	Consulted bool   `json:"consulted" xml:"consulted,attr"`
	Outcome   string `json:"outcome,omitempty" xml:"outcome,attr,omitempty"`
	Rank      string `json:"rank,omitempty" xml:"rank,attr,omitempty"`
	Detail    string `json:"detail,omitempty" xml:"detail,attr,omitempty"`
}

type OnzokuLyricProvider struct {
	Provider string `json:"provider" xml:"provider,attr"`
	Enabled  bool   `json:"enabled" xml:"enabled,attr"`
	Order    int    `json:"order" xml:"order,attr"`
	Quality  string `json:"quality" xml:"quality,attr"`
}

type OnzokuLyricProviders struct {
	AllowByModel bool                  `json:"allowByModel" xml:"allowByModel,attr"`
	Provider     []OnzokuLyricProvider `json:"provider,omitempty" xml:"provider,omitempty"`
}

// SonicMoodCount is one mood bucket in SonicLibraryStats.
type SonicMoodCount struct {
	Mood  string `json:"mood" xml:"mood,attr"`
	Count int    `json:"count" xml:"count,attr"`
}

// SonicLibraryStats holds aggregate acoustic statistics across analyzed tracks.
type SonicLibraryStats struct {
	AnalyzedCount int              `json:"analyzedCount" xml:"analyzedCount,attr"`
	TotalCount    int              `json:"totalCount" xml:"totalCount,attr"`
	AvgBPM        float64          `json:"avgBpm" xml:"avgBpm,attr"`
	AvgEnergy     float64          `json:"avgEnergy" xml:"avgEnergy,attr"`
	AvgBrightness float64          `json:"avgBrightness" xml:"avgBrightness,attr"`
	MinBPM        float64          `json:"minBpm" xml:"minBpm,attr"`
	MaxBPM        float64          `json:"maxBpm" xml:"maxBpm,attr"`
	MoodCounts    []SonicMoodCount `json:"moodCounts,omitempty" xml:"moodCount,omitempty"`
}

// SonicStatus describes the Sonic Analyzer installation, configuration, and analysis state.
type SonicStatus struct {
	Installed       bool               `json:"installed" xml:"installed,attr"`
	Installing      bool               `json:"installing" xml:"installing,attr"`
	PythonAvailable bool               `json:"pythonAvailable" xml:"pythonAvailable,attr"`
	FFmpegAvailable bool               `json:"ffmpegAvailable" xml:"ffmpegAvailable,attr"`
	Enabled         bool               `json:"enabled" xml:"enabled,attr"`
	AutoAnalyze     bool               `json:"autoAnalyze" xml:"autoAnalyze,attr"`
	Workers         int                `json:"workers" xml:"workers,attr"`
	MaxWorkers      int                `json:"maxWorkers" xml:"maxWorkers,attr"`
	Running         bool               `json:"running" xml:"running,attr"`
	Analyzed        int                `json:"analyzed" xml:"analyzed,attr"`
	Total           int                `json:"total" xml:"total,attr"`
	CurrentTrack    string             `json:"currentTrack,omitempty" xml:"currentTrack,attr,omitempty"`
	LastError       string             `json:"lastError,omitempty" xml:"lastError,attr,omitempty"`
	InstallLog      string             `json:"installLog,omitempty" xml:"installLog,omitempty"`
	Stats           *SonicLibraryStats `json:"stats,omitempty" xml:"stats,omitempty"`
}

// OnzokuDiscordQR represents the state of a Discord Remote Auth v2 QR login session.
type OnzokuDiscordQR struct {
	SessionID string `json:"sessionId" xml:"sessionId,attr"`
	QRURL     string `json:"qrUrl,omitempty" xml:"qrUrl,attr,omitempty"`
	Status    string `json:"status" xml:"status,attr"`
	Username  string `json:"username,omitempty" xml:"username,attr,omitempty"`
	Error     string `json:"error,omitempty" xml:"error,attr,omitempty"`
	ExpiresAt int64  `json:"expiresAt,omitempty" xml:"expiresAt,attr,omitempty"`
}
