package scanner

import (
	"bytes"
	"context"
	"database/sql"
	"math"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

const (
	replayGainTargetLUFS  = -18.0
	minReplayGainDB       = -30.0
	maxReplayGainDB       = 30.0
	minReplayGainPeak     = 0.0001
	maxReplayGainPeak     = 2.0
	defaultReplayGainPeak = 1.0
	replayGainTimeout     = 30 * time.Second
)

// ParseEBUR128Output parses FFmpeg's `ebur128=peak=true` stderr summary block
// and returns the ReplayGain 2.0 track gain in dB (relative to -18.0 LUFS) and
// linear true peak amplitude. Returns ok=false for silence (-inf), NaN, or
// malformed output. If the True peak section is absent, peakLinear falls back
// to 1.0.
func ParseEBUR128Output(stderr string) (gainDB float64, peakLinear float64, ok bool) {
	idx := strings.LastIndex(stderr, "Integrated loudness:")
	if idx < 0 {
		return 0, 0, false
	}

	const (
		sectionNone = iota
		sectionIntegrated
		sectionTruePeak
		sectionOther
	)

	section := sectionNone
	var (
		integratedLUFS float64
		hasIntegrated  bool
		truePeakDB     float64
		hasPeak        bool
	)

	for _, rawLine := range strings.Split(stderr[idx:], "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		switch {
		case strings.HasPrefix(line, "Integrated loudness:"):
			section = sectionIntegrated
			continue
		case strings.HasPrefix(line, "True peak:"):
			section = sectionTruePeak
			continue
		case strings.HasSuffix(line, ":"):
			section = sectionOther
			continue
		}

		switch section {
		case sectionIntegrated:
			if rest, found := strings.CutPrefix(line, "I:"); found {
				fields := strings.Fields(rest)
				if len(fields) == 0 {
					return 0, 0, false
				}
				v, err := strconv.ParseFloat(fields[0], 64)
				if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
					return 0, 0, false
				}
				integratedLUFS = v
				hasIntegrated = true
			}
		case sectionTruePeak:
			if rest, found := strings.CutPrefix(line, "Peak:"); found {
				fields := strings.Fields(rest)
				if len(fields) == 0 {
					return 0, 0, false
				}
				v, err := strconv.ParseFloat(fields[0], 64)
				if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
					return 0, 0, false
				}
				truePeakDB = v
				hasPeak = true
			}
		}
	}

	if !hasIntegrated {
		return 0, 0, false
	}

	gainDB = clampFloat(replayGainTargetLUFS-integratedLUFS, minReplayGainDB, maxReplayGainDB)
	gainDB = math.Round(gainDB*100) / 100
	if gainDB == 0 {
		gainDB = 0
	}

	if hasPeak {
		peakLinear = clampFloat(math.Pow(10, truePeakDB/20.0), minReplayGainPeak, maxReplayGainPeak)
	} else {
		peakLinear = defaultReplayGainPeak
	}

	return gainDB, peakLinear, true
}

// ComputeTrackReplayGain analyzes filePath using FFmpeg's ebur128 filter with a
// 30-second per-track timeout. If ffmpeg is unavailable or analysis fails, it
// returns ok=false without failing the scan.
func ComputeTrackReplayGain(ctx context.Context, ffmpegBin string, filePath string) (gainDB float64, peakLinear float64, ok bool) {
	if filePath == "" {
		return 0, 0, false
	}
	if ffmpegBin == "" {
		ffmpegBin = "ffmpeg"
	}
	resolved, err := exec.LookPath(ffmpegBin)
	if err != nil {
		return 0, 0, false
	}

	runCtx, cancel := context.WithTimeout(ctx, replayGainTimeout)
	defer cancel()

	cmd := exec.CommandContext(runCtx, resolved,
		"-nostdin", "-hide_banner",
		"-i", filePath,
		"-vn",
		"-af", "ebur128=peak=true",
		"-f", "null", "-",
	)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return 0, 0, false
	}
	return ParseEBUR128Output(stderr.String())
}

type trackReplayGain struct {
	GainDB     float64
	PeakLinear float64
	HasPeak    bool
	Duration   float64
}

// ComputeAlbumReplayGain computes the energy-weighted average ReplayGain (weighted
// by track duration when > 0) and maximum peak across an album's tracks.
func ComputeAlbumReplayGain(tracks []trackReplayGain) (gainDB float64, peakLinear float64, hasPeak bool, ok bool) {
	if len(tracks) == 0 {
		return 0, 0, false, false
	}
	var (
		energySum float64
		weightSum float64
		maxPeak   float64
	)
	for _, tr := range tracks {
		if math.IsNaN(tr.GainDB) || math.IsInf(tr.GainDB, 0) {
			continue
		}
		w := tr.Duration
		if w <= 0 || math.IsNaN(w) || math.IsInf(w, 0) {
			w = 1.0
		}
		energySum += w * math.Pow(10, -tr.GainDB/10.0)
		weightSum += w
		if tr.HasPeak && !math.IsNaN(tr.PeakLinear) && !math.IsInf(tr.PeakLinear, 0) && tr.PeakLinear > 0 {
			if !hasPeak || tr.PeakLinear > maxPeak {
				maxPeak = tr.PeakLinear
				hasPeak = true
			}
		}
	}
	if weightSum <= 0 || energySum <= 0 {
		return 0, 0, false, false
	}
	meanEnergy := energySum / weightSum
	gainDB = clampFloat(-10.0*math.Log10(meanEnergy), minReplayGainDB, maxReplayGainDB)
	gainDB = math.Round(gainDB*100) / 100
	if gainDB == 0 {
		gainDB = 0
	}
	if hasPeak {
		peakLinear = clampFloat(maxPeak, minReplayGainPeak, maxReplayGainPeak)
	}
	return gainDB, peakLinear, hasPeak, true
}

func clampFloat(v, minVal, maxVal float64) float64 {
	if v < minVal {
		return minVal
	}
	if v > maxVal {
		return maxVal
	}
	return v
}

// SetReplayGain enables or disables server-side EBU R128 loudness computation
// for tracks missing embedded ReplayGain tags.
func (e *Engine) SetReplayGain(enabled bool, ffmpegPath string) {
	e.mu.Lock()
	e.computeReplayGain = enabled
	e.ffmpegPath = ffmpegPath
	e.mu.Unlock()
}

func (e *Engine) replayGainConfig() (bool, string, func(context.Context, string, string) (float64, float64, bool)) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.computeReplayGain, e.ffmpegPath, e.computeRGFn
}

func (e *Engine) maybeComputeReplayGain(ctx context.Context, pf *ParsedFile) {
	if pf == nil || pf.Track == nil || pf.Track.RGTrackGain.Valid {
		return
	}
	enabled, ffmpegBin, fn := e.replayGainConfig()
	if !enabled {
		return
	}
	if fn == nil {
		fn = ComputeTrackReplayGain
	}
	gain, peak, ok := fn(ctx, ffmpegBin, pf.Path)
	if !ok {
		return
	}
	pf.Track.RGTrackGain = sql.NullFloat64{Float64: gain, Valid: true}
	if !pf.Track.RGTrackPeak.Valid {
		pf.Track.RGTrackPeak = sql.NullFloat64{Float64: peak, Valid: true}
	}
}

func (e *Engine) fillAlbumReplayGain(ctx context.Context, albumID string) {
	if albumID == "" {
		return
	}
	enabled, _, _ := e.replayGainConfig()
	if !enabled {
		return
	}
	rows, err := e.store.DB().QueryContext(ctx,
		`SELECT rg_track_gain, rg_track_peak, rg_album_gain, duration FROM media_file WHERE album_id = ?`,
		albumID,
	)
	if err != nil {
		return
	}
	var (
		tracks      []trackReplayGain
		needsUpdate bool
	)
	for rows.Next() {
		var (
			tg, tp, ag sql.NullFloat64
			dur        float64
		)
		if err := rows.Scan(&tg, &tp, &ag, &dur); err != nil {
			_ = rows.Close()
			return
		}
		if !ag.Valid {
			needsUpdate = true
		}
		if tg.Valid {
			tracks = append(tracks, trackReplayGain{
				GainDB:     tg.Float64,
				PeakLinear: tp.Float64,
				HasPeak:    tp.Valid,
				Duration:   dur,
			})
		}
	}
	if err := rows.Close(); err != nil || rows.Err() != nil {
		return
	}
	if !needsUpdate || len(tracks) == 0 {
		return
	}
	albumGain, albumPeak, hasPeak, ok := ComputeAlbumReplayGain(tracks)
	if !ok {
		return
	}
	var peakArg any
	if hasPeak {
		peakArg = albumPeak
	}
	if _, err := e.store.DB().ExecContext(ctx,
		`UPDATE media_file SET rg_album_gain = ?, rg_album_peak = COALESCE(rg_album_peak, ?) WHERE album_id = ? AND rg_album_gain IS NULL`,
		albumGain, peakArg, albumID,
	); err != nil {
		e.log.Warn("replaygain: update album gain", "album", albumID, "err", err)
	}
}
