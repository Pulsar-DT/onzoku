package podcast

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
)

const policiesFileName = "policies.json"

// ChannelPolicy controls per-channel automatic episode downloading and local retention pruning.
type ChannelPolicy struct {
	AutoDownload bool `json:"autoDownload"`
	// KeepLatest is the maximum number of newest downloaded episodes to retain on disk.
	// 0 disables retention pruning (unlimited).
	KeepLatest int `json:"keepLatest"`
}

// PruneResult reports the episodes and media files removed by a retention prune pass.
type PruneResult struct {
	ChannelID        string   `json:"channelId"`
	PrunedEpisodeIDs []string `json:"prunedEpisodeIds"`
	DeletedMediaIDs  []string `json:"deletedMediaIds"`
}

var policyFileMu sync.Mutex

func policiesPath(dataDir string) string {
	return filepath.Join(dataDir, "podcasts", policiesFileName)
}

// LoadChannelPolicies reads all persisted per-channel policies from <dataDir>/podcasts/policies.json.
func LoadChannelPolicies(dataDir string) (map[string]ChannelPolicy, error) {
	policyFileMu.Lock()
	defer policyFileMu.Unlock()
	return loadChannelPoliciesLocked(dataDir)
}

func loadChannelPoliciesLocked(dataDir string) (map[string]ChannelPolicy, error) {
	out := make(map[string]ChannelPolicy)
	if dataDir == "" {
		return out, nil
	}
	raw, err := os.ReadFile(policiesPath(dataDir))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return out, nil
		}
		return nil, fmt.Errorf("read podcast policies: %w", err)
	}
	if len(raw) == 0 {
		return out, nil
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("parse podcast policies: %w", err)
	}
	return out, nil
}

// LoadChannelPolicy returns the persisted policy for a single channel (zero value if unset).
func LoadChannelPolicy(dataDir, channelID string) (ChannelPolicy, error) {
	all, err := LoadChannelPolicies(dataDir)
	if err != nil {
		return ChannelPolicy{}, err
	}
	return all[channelID], nil
}

// SaveChannelPolicy persists the policy for channelID atomically to <dataDir>/podcasts/policies.json.
func SaveChannelPolicy(dataDir, channelID string, p ChannelPolicy) error {
	if channelID == "" {
		return errors.New("channel id is required")
	}
	if p.KeepLatest < 0 {
		return fmt.Errorf("keepLatest must be >= 0, got %d", p.KeepLatest)
	}
	if dataDir == "" {
		return nil
	}
	policyFileMu.Lock()
	defer policyFileMu.Unlock()

	all, err := loadChannelPoliciesLocked(dataDir)
	if err != nil {
		return err
	}
	if !p.AutoDownload && p.KeepLatest == 0 {
		delete(all, channelID)
	} else {
		all[channelID] = p
	}
	return writeChannelPoliciesLocked(dataDir, all)
}

// DeleteChannelPolicy removes any persisted policy for channelID.
func DeleteChannelPolicy(dataDir, channelID string) error {
	if dataDir == "" || channelID == "" {
		return nil
	}
	policyFileMu.Lock()
	defer policyFileMu.Unlock()

	all, err := loadChannelPoliciesLocked(dataDir)
	if err != nil {
		return err
	}
	if _, ok := all[channelID]; !ok {
		return nil
	}
	delete(all, channelID)
	return writeChannelPoliciesLocked(dataDir, all)
}

func writeChannelPoliciesLocked(dataDir string, all map[string]ChannelPolicy) error {
	dir := filepath.Join(dataDir, "podcasts")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("mkdir podcasts dir: %w", err)
	}
	data, err := json.MarshalIndent(all, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal podcast policies: %w", err)
	}
	data = append(data, '\n')

	tmp, err := os.CreateTemp(dir, "policies-*.tmp")
	if err != nil {
		return fmt.Errorf("create temp policies file: %w", err)
	}
	tmpPath := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return fmt.Errorf("write temp policies file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return fmt.Errorf("sync temp policies file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("close temp policies file: %w", err)
	}
	if err := os.Rename(tmpPath, policiesPath(dataDir)); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("rename policies file: %w", err)
	}
	return nil
}
