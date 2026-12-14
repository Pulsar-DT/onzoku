package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const runtimeSettingsFileName = "server_settings.json"

// RuntimeSettings holds the server settings that can be viewed and updated live via /rest/onzoku/settings.
type RuntimeSettings struct {
	FederationEnabled      bool   `json:"federationEnabled"`
	FederationAllowPrivate bool   `json:"federationAllowPrivate"`
	FederationCacheMB      int    `json:"federationCacheMB"`
	WatchEnabled           bool   `json:"watchEnabled"`
	WatchDebounceSeconds   int    `json:"watchDebounceSeconds"`
	ScanInterval           string `json:"scanInterval"`
	ComputeReplayGain      bool   `json:"computeReplayGain"`
	UploadFolder           string `json:"uploadFolder"`
	LogLevel               string `json:"logLevel"`
	PublicURL              string `json:"publicUrl"`
}

// RuntimeSettingsPatch supports partial or full updates to RuntimeSettings.
type RuntimeSettingsPatch struct {
	FederationEnabled      *bool   `json:"federationEnabled"`
	FederationAllowPrivate *bool   `json:"federationAllowPrivate"`
	FederationCacheMB      *int    `json:"federationCacheMB"`
	WatchEnabled           *bool   `json:"watchEnabled"`
	WatchDebounceSeconds   *int    `json:"watchDebounceSeconds"`
	ScanInterval           *string `json:"scanInterval"`
	ComputeReplayGain      *bool   `json:"computeReplayGain"`
	UploadFolder           *string `json:"uploadFolder"`
	LogLevel               *string `json:"logLevel"`
	PublicURL              *string `json:"publicUrl,omitempty"`
}

func (s *Server) runtimeSettingsPath() string {
	return filepath.Join(s.config.DataDir, runtimeSettingsFileName)
}

func formatScanInterval(seconds int) string {
	if seconds <= 0 {
		return ""
	}
	if seconds%3600 == 0 {
		return fmt.Sprintf("%dh", seconds/3600)
	}
	if seconds%60 == 0 {
		return fmt.Sprintf("%dm", seconds/60)
	}
	return (time.Duration(seconds) * time.Second).String()
}

func parseScanInterval(raw string) (seconds int, normalized string, err error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "0" {
		return 0, "", nil
	}
	d, err := time.ParseDuration(trimmed)
	if err != nil {
		return 0, "", fmt.Errorf("invalid scanInterval %q: %w", raw, err)
	}
	if d < 0 {
		return 0, "", fmt.Errorf("scanInterval %q must be >= 0", raw)
	}
	if d == 0 {
		return 0, "", nil
	}
	if d < time.Second {
		return 0, "", fmt.Errorf("scanInterval %q must be at least 1s", raw)
	}
	sec := int(d / time.Second)
	return sec, formatScanInterval(sec), nil
}

func validateUploadFolder(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "Uploads", nil
	}
	if strings.ContainsRune(trimmed, '\x00') {
		return "", errors.New("uploadFolder must not contain NUL bytes")
	}
	if filepath.IsAbs(trimmed) || strings.HasPrefix(trimmed, "/") || strings.HasPrefix(trimmed, `\`) {
		return "", fmt.Errorf("uploadFolder %q must be a relative path", raw)
	}
	normalized := strings.ReplaceAll(trimmed, `\`, "/")
	for _, seg := range strings.Split(normalized, "/") {
		if seg == ".." {
			return "", fmt.Errorf("uploadFolder %q must not escape library root", raw)
		}
	}
	cleaned := filepath.Clean(trimmed)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, ".."+string(filepath.Separator)) || filepath.IsAbs(cleaned) {
		return "", fmt.Errorf("uploadFolder %q must not escape library root", raw)
	}
	return cleaned, nil
}

func validatePublicURL(raw string) (string, error) {
	trimmed := strings.TrimRight(strings.TrimSpace(raw), "/")
	if trimmed == "" {
		return "", nil
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return "", fmt.Errorf("invalid publicUrl %q: %w", raw, err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", fmt.Errorf("publicUrl %q must use http:// or https:// scheme", raw)
	}
	if u.Host == "" || u.Hostname() == "" {
		return "", fmt.Errorf("publicUrl %q must include a valid host", raw)
	}
	return trimmed, nil
}

func validateRuntimeSettings(rs *RuntimeSettings) (int, error) {
	scanSec, normInterval, err := parseScanInterval(rs.ScanInterval)
	if err != nil {
		return 0, err
	}
	rs.ScanInterval = normInterval

	lvl := strings.ToLower(strings.TrimSpace(rs.LogLevel))
	switch lvl {
	case "debug", "info", "warn", "error":
		rs.LogLevel = lvl
	default:
		return 0, fmt.Errorf("logLevel %q must be one of debug, info, warn, error", rs.LogLevel)
	}

	if rs.FederationCacheMB < 10 || rs.FederationCacheMB > 10240 {
		return 0, fmt.Errorf("federationCacheMB %d must be between 10 and 10240", rs.FederationCacheMB)
	}
	if rs.WatchDebounceSeconds < 1 || rs.WatchDebounceSeconds > 300 {
		return 0, fmt.Errorf("watchDebounceSeconds %d must be between 1 and 300", rs.WatchDebounceSeconds)
	}

	uploadFolder, err := validateUploadFolder(rs.UploadFolder)
	if err != nil {
		return 0, err
	}
	rs.UploadFolder = uploadFolder

	pubURL, err := validatePublicURL(rs.PublicURL)
	if err != nil {
		return 0, err
	}
	rs.PublicURL = pubURL

	return scanSec, nil
}

// runtimeSettingsFromConfigLocked builds RuntimeSettings from s.config. Caller must hold s.settingsMu.
func (s *Server) runtimeSettingsFromConfigLocked() RuntimeSettings {
	debounceSec := int(s.config.WatchDebounce / time.Second)
	if debounceSec < 1 {
		debounceSec = 5
	}
	logLevel := strings.ToLower(strings.TrimSpace(s.config.LogLevel))
	if logLevel == "" {
		logLevel = "info"
	}
	uploadFolder := strings.TrimSpace(s.config.UploadFolder)
	if uploadFolder == "" {
		uploadFolder = "Uploads"
	}
	return RuntimeSettings{
		FederationEnabled:      s.config.Federation,
		FederationAllowPrivate: s.config.FederationAllowPrivate,
		FederationCacheMB:      s.config.FederationCacheMB,
		WatchEnabled:           s.config.Watch,
		WatchDebounceSeconds:   debounceSec,
		ScanInterval:           formatScanInterval(s.config.ScanInterval),
		ComputeReplayGain:      s.config.ComputeReplayGain,
		UploadFolder:           uploadFolder,
		LogLevel:               logLevel,
		PublicURL:              strings.TrimRight(strings.TrimSpace(s.config.PublicURL), "/"),
	}
}

func applyRuntimeSettingsPatch(base RuntimeSettings, p RuntimeSettingsPatch) RuntimeSettings {
	out := base
	if p.FederationEnabled != nil {
		out.FederationEnabled = *p.FederationEnabled
	}
	if p.FederationAllowPrivate != nil {
		out.FederationAllowPrivate = *p.FederationAllowPrivate
	}
	if p.FederationCacheMB != nil {
		out.FederationCacheMB = *p.FederationCacheMB
	}
	if p.WatchEnabled != nil {
		out.WatchEnabled = *p.WatchEnabled
	}
	if p.WatchDebounceSeconds != nil {
		out.WatchDebounceSeconds = *p.WatchDebounceSeconds
	}
	if p.ScanInterval != nil {
		out.ScanInterval = *p.ScanInterval
	}
	if p.ComputeReplayGain != nil {
		out.ComputeReplayGain = *p.ComputeReplayGain
	}
	if p.UploadFolder != nil {
		out.UploadFolder = *p.UploadFolder
	}
	if p.LogLevel != nil {
		out.LogLevel = *p.LogLevel
	}
	if p.PublicURL != nil {
		out.PublicURL = *p.PublicURL
	}
	return out
}

func writeJSONAtomic(path string, v any) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')

	tmp, err := os.CreateTemp(dir, filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

// loadRuntimeSettings overlays persisted settings from <dataDir>/server_settings.json onto s.config
// before startup subsystems (watcher, scan ticker, federation, scanner) are initialized.
func (s *Server) loadRuntimeSettings() {
	if s.config == nil || s.config.DataDir == "" {
		return
	}
	path := s.runtimeSettingsPath()
	raw, err := os.ReadFile(path)
	if err != nil {
		if !os.IsNotExist(err) && s.log != nil {
			s.log.Warn("reading runtime settings", "path", path, "err", err)
		}
		return
	}

	var patch RuntimeSettingsPatch
	if err := json.Unmarshal(raw, &patch); err != nil {
		if s.log != nil {
			s.log.Warn("parsing runtime settings", "path", path, "err", err)
		}
		return
	}

	s.settingsMu.Lock()
	merged := applyRuntimeSettingsPatch(s.runtimeSettingsFromConfigLocked(), patch)
	scanSec, err := validateRuntimeSettings(&merged)
	if err != nil {
		s.settingsMu.Unlock()
		if s.log != nil {
			s.log.Warn("ignoring invalid runtime settings", "path", path, "err", err)
		}
		return
	}
	s.config.Federation = merged.FederationEnabled
	s.config.FederationAllowPrivate = merged.FederationAllowPrivate
	s.config.FederationCacheMB = merged.FederationCacheMB
	s.config.Watch = merged.WatchEnabled
	s.config.WatchDebounce = time.Duration(merged.WatchDebounceSeconds) * time.Second
	s.config.ScanInterval = scanSec
	s.config.ComputeReplayGain = merged.ComputeReplayGain
	s.config.UploadFolder = merged.UploadFolder
	s.config.LogLevel = merged.LogLevel
	s.config.PublicURL = merged.PublicURL
	s.settingsMu.Unlock()

	if s.federatedSessions != nil {
		s.federatedSessions.Reconfigure(merged.FederationEnabled, merged.FederationAllowPrivate, merged.FederationCacheMB)
	}
	if s.logger != nil {
		_ = s.logger.SetLevel(merged.LogLevel)
	}
	if s.log != nil {
		s.log.Info("loaded persisted runtime settings", "path", path)
	}
}

// GetRuntimeSettings returns a snapshot of the active runtime settings.
func (s *Server) GetRuntimeSettings() RuntimeSettings {
	s.settingsMu.RLock()
	defer s.settingsMu.RUnlock()
	return s.runtimeSettingsFromConfigLocked()
}

// effectivePublicURL returns the active runtime PublicURL (trimmed of whitespace and trailing slash),
// falling back to s.config.PublicURL if runtime settings have not been customized.
func (s *Server) effectivePublicURL() string {
	if s == nil || s.config == nil {
		return ""
	}
	s.settingsMu.RLock()
	raw := s.config.PublicURL
	s.settingsMu.RUnlock()
	return strings.TrimRight(strings.TrimSpace(raw), "/")
}

func (s *Server) effectivePublicURLBase() string {
	if s == nil || s.config == nil {
		return ""
	}
	s.settingsMu.RLock()
	defer s.settingsMu.RUnlock()
	return s.config.PublicURLBase()
}

// UpdateRuntimeSettings validates, atomically persists, and applies runtime settings live without restart.
func (s *Server) UpdateRuntimeSettings(patch RuntimeSettingsPatch) (RuntimeSettings, error) {
	s.settingsWriteMu.Lock()
	defer s.settingsWriteMu.Unlock()

	s.settingsMu.Lock()
	cur := s.runtimeSettingsFromConfigLocked()
	prevScanSec := s.config.ScanInterval
	ffmpegPath := s.config.FFmpegPath
	next := applyRuntimeSettingsPatch(cur, patch)
	scanSec, err := validateRuntimeSettings(&next)
	if err != nil {
		s.settingsMu.Unlock()
		return RuntimeSettings{}, err
	}
	settingsPath := s.runtimeSettingsPath()
	s.settingsMu.Unlock()

	if err := writeJSONAtomic(settingsPath, next); err != nil {
		return RuntimeSettings{}, fmt.Errorf("persisting runtime settings: %w", err)
	}

	s.settingsMu.Lock()
	s.config.Federation = next.FederationEnabled
	s.config.FederationAllowPrivate = next.FederationAllowPrivate
	s.config.FederationCacheMB = next.FederationCacheMB
	s.config.Watch = next.WatchEnabled
	s.config.WatchDebounce = time.Duration(next.WatchDebounceSeconds) * time.Second
	s.config.ScanInterval = scanSec
	s.config.ComputeReplayGain = next.ComputeReplayGain
	s.config.UploadFolder = next.UploadFolder
	s.config.LogLevel = next.LogLevel
	s.config.PublicURL = next.PublicURL
	s.settingsMu.Unlock()

	fedChanged := cur.FederationEnabled != next.FederationEnabled ||
		cur.FederationAllowPrivate != next.FederationAllowPrivate ||
		cur.FederationCacheMB != next.FederationCacheMB
	watchChanged := cur.WatchEnabled != next.WatchEnabled ||
		cur.WatchDebounceSeconds != next.WatchDebounceSeconds
	scanIntervalChanged := prevScanSec != scanSec
	replayGainChanged := cur.ComputeReplayGain != next.ComputeReplayGain
	logLevelChanged := cur.LogLevel != next.LogLevel

	if fedChanged && s.federatedSessions != nil {
		s.federatedSessions.Reconfigure(next.FederationEnabled, next.FederationAllowPrivate, next.FederationCacheMB)
	}
	if replayGainChanged && s.scanner != nil {
		s.scanner.SetReplayGain(next.ComputeReplayGain, ffmpegPath)
	}
	if logLevelChanged && s.logger != nil {
		if lerr := s.logger.SetLevel(next.LogLevel); lerr != nil && s.log != nil {
			s.log.Warn("updating log level", "level", next.LogLevel, "err", lerr)
		}
	}
	if watchChanged {
		s.reconfigureWatcher(next.WatchEnabled, time.Duration(next.WatchDebounceSeconds)*time.Second)
	}
	if scanIntervalChanged {
		s.reconfigureScanTicker(scanSec)
	}

	return next, nil
}
