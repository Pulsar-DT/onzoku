// Package transcode holds Onzoku's stream decision logic.
package transcode

import (
	"errors"
	"fmt"
	"math"
	"strings"
)

// ReplayGain normalization modes for server-side transcoding.
const (
	ReplayGainOff   = ""
	ReplayGainTrack = "track"
	ReplayGainAlbum = "album"
)

// ReplayGainOptions controls optional server-side ReplayGain volume adjustment during transcoding.
type ReplayGainOptions struct {
	Mode            string  // "", "track", or "album"
	PreampDB        float64 // optional preamp offset in dB
	PreventClipping bool    // clamp gain using peak amplitude when peak > 0
	TrackGain       float64
	TrackPeak       float64
	HasTrackGain    bool
	AlbumGain       float64
	AlbumPeak       float64
	HasAlbumGain    bool
}

// ParseReplayGainMode validates and normalizes a ReplayGain mode parameter.
func ParseReplayGainMode(raw string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "off", "none":
		return ReplayGainOff, true
	case ReplayGainTrack:
		return ReplayGainTrack, true
	case ReplayGainAlbum:
		return ReplayGainAlbum, true
	default:
		return "", false
	}
}

// EffectiveReplayGainDB computes the dB adjustment to apply for opts.
// Returns (0, false) when ReplayGain is disabled, unavailable, or negligible.
func EffectiveReplayGainDB(opts ReplayGainOptions) (float64, bool) {
	mode, ok := ParseReplayGainMode(opts.Mode)
	if !ok || mode == ReplayGainOff {
		return 0, false
	}

	var baseGain, peak float64
	var hasGain bool
	switch mode {
	case ReplayGainTrack:
		if opts.HasTrackGain {
			baseGain = opts.TrackGain
			peak = opts.TrackPeak
			hasGain = true
		} else if opts.HasAlbumGain {
			baseGain = opts.AlbumGain
			peak = opts.AlbumPeak
			hasGain = true
		}
	case ReplayGainAlbum:
		if opts.HasAlbumGain {
			baseGain = opts.AlbumGain
			peak = opts.AlbumPeak
			hasGain = true
		} else if opts.HasTrackGain {
			baseGain = opts.TrackGain
			peak = opts.TrackPeak
			hasGain = true
		}
	}
	if !hasGain || math.IsNaN(baseGain) || math.IsInf(baseGain, 0) {
		return 0, false
	}

	gain := baseGain + opts.PreampDB
	if math.IsNaN(gain) || math.IsInf(gain, 0) {
		return 0, false
	}

	if opts.PreventClipping && peak > 0 && !math.IsNaN(peak) && !math.IsInf(peak, 0) {
		maxGain := -20.0 * math.Log10(peak)
		if !math.IsNaN(maxGain) && !math.IsInf(maxGain, 0) && gain > maxGain {
			gain = maxGain
		}
	}

	if math.Abs(gain) < 0.01 {
		return 0, false
	}
	return gain, true
}

// ReplayGainFilter returns the ffmpeg audio filter expression (e.g. "volume=-4.50dB")
// or "" when no adjustment should be applied.
func ReplayGainFilter(opts ReplayGainOptions) string {
	gain, ok := EffectiveReplayGainDB(opts)
	if !ok {
		return ""
	}
	return fmt.Sprintf("volume=%.2fdB", gain)
}

// Profile mirrors db.TranscodeProfile (the resolver stays DB-free).
type Profile struct {
	ID      string
	Format  string
	BitRate int
}

// Source describes the on-disk media file.
type Source struct {
	Codec    string
	Suffix   string
	BitRate  int
	Duration float64
	Size     int64
}

// Params are the explicit stream params (stream.view / download.view).
type Params struct {
	Format     string
	MaxBitRate int
}

type Pref struct {
	Format  string
	BitRate int
}

// Decision is the outcome of Resolve.
type Decision struct {
	Raw     bool
	Profile *Profile
	Reason  string
	Unknown bool
}

// DefaultTier per format when no maxBitRate narrows it.
var DefaultTier = map[string]int{
	"opus": 128,
	"aac":  128,
	"mp3":  192,
	"ogg":  128,
	"flac": 0,
}

// NativePlayable are the codecs most clients play directly.
var NativePlayable = map[string]bool{
	"opus":   true,
	"vorbis": true,
	"ogg":    true,
	"mp3":    true,
	"flac":   true,
	"aac":    true,
}

// CodecForSuffix maps the file suffix to the native codec.
func CodecForSuffix(suffix string) string {
	switch strings.ToLower(strings.TrimPrefix(strings.TrimSpace(suffix), ".")) {
	case "flac":
		return "flac"
	case "ogg", "oga":
		return "vorbis"
	case "opus":
		return "opus"
	case "m4a", "mp4", "aac":
		return "aac"
	case "mp3":
		return "mp3"
	case "wav", "aiff":
		return "pcm"
	case "ape":
		return "ape"
	case "wv":
		return "wv"
	case "dsf":
		return "dsf"
	case "alac":
		return "alac"
	default:
		return ""
	}
}

// CodecForTrack infers the native audio codec from suffix and stream metadata.
// For MP4 containers (.m4a/.mp4), a non-zero bit depth indicates ALAC while 0 indicates AAC.
func CodecForTrack(suffix string, bitDepth int) string {
	s := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(suffix), "."))
	if (s == "m4a" || s == "mp4") && bitDepth > 0 {
		return "alac"
	}
	return CodecForSuffix(s)
}

// IsLosslessCodec reports whether codec is a lossless audio codec.
func IsLosslessCodec(codec string) bool {
	switch codec {
	case "flac", "pcm", "alac", "ape", "wv", "dsf":
		return true
	default:
		return false
	}
}

// ContainerFor returns the FFmpeg muxer, Content-Type and on-disk suffix for a profile format.
func ContainerFor(format string) (container, contentType, suffix string, ok bool) {
	switch format {
	case "opus":
		return "ogg", "audio/ogg", ".ogg", true
	case "aac":
		return "mp4", "audio/mp4", ".m4a", true
	case "mp3":
		return "mp3", "audio/mpeg", ".mp3", true
	case "ogg":
		return "ogg", "audio/ogg", ".ogg", true
	case "flac":
		return "flac", "audio/flac", ".flac", true
	default:
		return "", "", "", false
	}
}

// Resolve decides raw vs transcode.
func Resolve(client Params, pref Pref, src Source, profiles []Profile) (*Decision, error) {
	format := client.Format
	if format == "" {
		format = pref.Format
	}
	maxBitRate := client.MaxBitRate
	if maxBitRate == 0 {
		maxBitRate = pref.BitRate
	}

	if format == "raw" {
		return &Decision{Raw: true, Reason: "format=raw"}, nil
	}
	if format == "" && maxBitRate == 0 {
		return &Decision{Raw: true, Reason: "no params"}, nil
	}
	if format != "" {
		if _, _, _, ok := ContainerFor(format); !ok {
			return &Decision{Unknown: true, Reason: fmt.Sprintf("unknown format %q", format)}, nil
		}
	}

	if format != "" {
		if format == "flac" {
			if src.Codec == "flac" {
				return &Decision{Raw: true, Reason: "native flac"}, nil
			}
			p := exactProfile(profiles, "flac", 0)
			return &Decision{Profile: p,
				Reason: fmt.Sprintf("%s source, format=%s", src.Codec, p.ID)}, nil
		}
		if format == src.Codec || (format == "ogg" && src.Codec == "vorbis") {
			if maxBitRate > 0 && src.BitRate > 0 && src.BitRate > maxBitRate {
				p := exactProfile(profiles, format, maxBitRate)
				return &Decision{Profile: p,
					Reason: fmt.Sprintf("native %s above target %d, re-encode to %s", src.Codec, maxBitRate, p.ID)}, nil
			}
			return &Decision{Raw: true, Reason: fmt.Sprintf("native %s at or under target", src.Codec)}, nil
		}
		var p *Profile
		if maxBitRate > 0 {
			p = exactProfile(profiles, format, maxBitRate)
		} else {
			p = bestTier(profiles, format)
		}
		return &Decision{Profile: p,
			Reason: fmt.Sprintf("%s source, format=%s", src.Codec, p.ID)}, nil
	}

	if NativePlayable[src.Codec] && ((src.BitRate == 0 && !IsLosslessCodec(src.Codec)) || (src.BitRate > 0 && src.BitRate <= maxBitRate)) {
		return &Decision{Raw: true,
			Reason: fmt.Sprintf("native %s within %d kbps", src.Codec, maxBitRate)}, nil
	}
	p := pickBest(profiles, maxBitRate)
	if p == nil {
		return nil, errors.New("no enabled transcode profiles")
	}
	return &Decision{Profile: p,
		Reason: fmt.Sprintf("maxBitRate=%d, %s source", maxBitRate, src.Codec)}, nil
}

var standardBitRates = []int{32, 48, 64, 80, 96, 112, 128, 160, 192, 224, 256, 320, 384, 512}

func normalizeBitRate(format string, bitrate int) int {
	if format == "flac" {
		return 0
	}
	maxBR := 512
	if format == "mp3" {
		maxBR = 320
	}
	if bitrate <= standardBitRates[0] {
		return standardBitRates[0]
	}
	if bitrate >= maxBR {
		return maxBR
	}
	best := standardBitRates[0]
	for _, step := range standardBitRates {
		if step > maxBR {
			break
		}
		if step <= bitrate {
			best = step
		} else {
			break
		}
	}
	return best
}

func exactProfile(profiles []Profile, format string, bitrate int) *Profile {
	bitrate = normalizeBitRate(format, bitrate)
	for i := range profiles {
		p := &profiles[i]
		if p.Format == format && p.BitRate == bitrate {
			return p
		}
	}
	return &Profile{ID: fmt.Sprintf("%s-%d", format, bitrate), Format: format, BitRate: bitrate}
}

func bestTier(profiles []Profile, format string) *Profile {
	wantDef := DefaultTier[format]
	var best, copy *Profile
	for i := range profiles {
		p := &profiles[i]
		if p.Format != format {
			continue
		}
		if p.BitRate <= 0 {
			if copy == nil {
				copy = p
			}
			continue
		}
		if best == nil || p.BitRate > best.BitRate {
			best = p
		}
	}
	switch {
	case best != nil:
		return best
	case copy != nil:
		return copy
	default:
		return &Profile{ID: fmt.Sprintf("%s-%d", format, wantDef), Format: format, BitRate: wantDef}
	}
}

var codecOrder = map[string]int{"opus": 0, "aac": 1, "mp3": 2, "ogg": 3}

func PickBest(profiles []Profile, budget int) *Profile {
	return pickBest(profiles, budget)
}

func pickBest(profiles []Profile, budget int) *Profile {
	var best, smallest *Profile
	for i := range profiles {
		p := &profiles[i]
		if p.BitRate <= 0 {
			continue
		}
		if smallest == nil || p.BitRate < smallest.BitRate ||
			(p.BitRate == smallest.BitRate && rank(p.Format) < rank(smallest.Format)) {
			smallest = p
		}
		if p.BitRate > budget {
			continue
		}
		if best == nil || p.BitRate > best.BitRate ||
			(p.BitRate == best.BitRate && rank(p.Format) < rank(best.Format)) {
			best = p
		}
	}
	if best == nil {
		best = smallest
	}
	return best
}

func rank(format string) int {
	r, ok := codecOrder[format]
	if !ok {
		return 99
	}
	return r
}
