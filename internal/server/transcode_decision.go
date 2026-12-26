package server

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/pulsar-dt/onzoku/internal/db"
	"github.com/pulsar-dt/onzoku/internal/subsonic"
	"github.com/pulsar-dt/onzoku/internal/transcode"
	"github.com/pulsar-dt/onzoku/internal/types"
)

func (s *Server) getTranscodeDecisionHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if r.Method != http.MethodPost {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	user := subsonic.UserFromContext(ctx)
	mediaID := r.Form.Get("mediaId")
	mediaType := r.Form.Get("mediaType")
	if mediaID == "" || mediaType != "song" && mediaType != "podcast" {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		return
	}

	var track *db.TrackModel
	switch mediaType {
	case "song":
		track, _ = s.store.Tracks.GetTrack(ctx, user.ID, mediaID)
	case "podcast":
		track = s.podcastTrack(ctx, user.ID, mediaID)
	}
	if track == nil {
		s.log.Debug("decision: get track (DBG no row)", "id", mediaID, "user", user.ID)
		s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
		return
	}

	var info *types.ClientInfo
	if r.Body != nil {
		raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		if err != nil {
			s.log.Warn("getTranscodeDecision: read client info body", "err", err)
		} else if trimmed := bytes.TrimSpace(raw); len(trimmed) > 0 {
			var parsed types.ClientInfo
			if err := json.Unmarshal(trimmed, &parsed); err != nil {
				s.log.Warn("getTranscodeDecision: bad client info body", "err", err)
			} else {
				info = &parsed
			}
		}
	}

	decision := s.decideTranscode(r, track, info)
	response := subsonic.NewResponse(nil)
	response.TranscodeDecision = decision
	s.respond(w, r, response)
}

func sourceContainer(suffix string) string {
	s := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(suffix), "."))
	switch s {
	case "ogg", "oga", "opus":
		return "ogg"
	case "m4a", "mp4", "aac", "alac":
		return "mp4"
	default:
		return s
	}
}

func (s *Server) decideTranscode(r *http.Request, track *db.TrackModel, info *types.ClientInfo) *types.TranscodeDecision {
	codec := transcode.CodecForTrack(track.Suffix, track.BitDepth)
	container := sourceContainer(track.Suffix)
	bitrateBps := track.BitRate * 1000
	src := &types.StreamDetails{
		Protocol:        "http",
		Container:       container,
		Codec:           codec,
		AudioBitrate:    bitrateBps,
		AudioSamplerate: track.SampleRate,
		AudioChannels:   track.Channels,
		AudioBitdepth:   track.BitDepth,
	}
	d := &types.TranscodeDecision{SourceStream: src}

	mediaType := r.Form.Get("mediaType")
	mediaID := r.Form.Get("mediaId")
	if mediaID == "" {
		mediaID = track.ID
	}

	if info == nil {
		user := subsonic.UserFromContext(r.Context())
		userID := ""
		if user != nil {
			userID = user.ID
		}
		dec, err := s.resolveDecision(r.Context(), user, r, track)
		if err != nil || dec == nil {
			d.ErrorReason = "unresolvable stream params"
			return d
		}
		if dec.Raw {
			d.CanDirectPlay = true
			return d
		}
		if s.transcoder == nil || !s.transcoder.ffmpegReady() {
			d.ErrorReason = "ffmpeg unavailable"
			return d
		}
		tok := s.mintTranscodeParams(userID, mediaID, mediaType, dec.Profile)
		if tok == "" {
			d.ErrorReason = "failed to mint transcode params"
			return d
		}
		d.CanTranscode = true
		d.TranscodeReason = []string{dec.Reason}
		d.TranscodeStream = streamDetailsForProfile(dec.Profile)
		d.TranscodeParams = tok
		return d
	}

	user := subsonic.UserFromContext(r.Context())
	userID := ""
	userMaxBitRate := 0
	if user != nil {
		userID = user.ID
		if user.MaxBitRate > 0 {
			userMaxBitRate = user.MaxBitRate
		}
	}

	d.CanDirectPlay = s.clientCanDirectPlay(info, track, container, codec, bitrateBps)
	if d.CanDirectPlay && userMaxBitRate > 0 && (track.BitRate > userMaxBitRate || (track.BitRate == 0 && transcode.IsLosslessCodec(codec))) {
		d.CanDirectPlay = false
	}

	if len(info.TranscodingProfiles) > 0 && s.transcoder != nil && s.transcoder.ffmpegReady() {
		profiles, err := s.store.Transcode.ListProfiles(r.Context())
		if err == nil {
			enabled := make([]transcode.Profile, 0, len(profiles))
			for _, p := range profiles {
				tp := transcode.Profile{ID: p.ID, Format: p.Format, BitRate: p.BitRate}
				if matchesClientTranscodingProfiles(info.TranscodingProfiles, &tp) {
					enabled = append(enabled, tp)
				}
			}
			budget := info.MaxTranscodingAudioBitrate / 1000
			if budget <= 0 {
				budget = 100000
			}
			if userMaxBitRate > 0 && budget > userMaxBitRate {
				budget = userMaxBitRate
			}
			p := transcode.PickBest(enabled, budget)
			if p == nil && userMaxBitRate == 0 {
				for i := range enabled {
					if strings.EqualFold(enabled[i].Format, "flac") && enabled[i].BitRate == 0 {
						p = &enabled[i]
						break
					}
				}
			}
			if p != nil {
				tok := s.mintTranscodeParams(userID, mediaID, mediaType, p)
				if tok == "" {
					d.CanTranscode = false
					d.ErrorReason = "failed to mint transcode params"
				} else {
					d.CanTranscode = true
					d.TranscodeReason = []string{"client transcoding profiles"}
					d.TranscodeStream = streamDetailsForProfile(p)
					d.TranscodeParams = tok
				}
			}
		}
	}
	return d
}

func matchesClientTranscodingProfiles(clientProfiles []types.TranscodingProfile, p *transcode.Profile) bool {
	sd := streamDetailsForProfile(p)
	for _, cp := range clientProfiles {
		if cp.Protocol != "" && !strings.EqualFold(cp.Protocol, sd.Protocol) {
			continue
		}
		if cp.Container != "" && !strings.EqualFold(cp.Container, sd.Container) &&
			!strings.EqualFold(sourceContainer(strings.ToLower(cp.Container)), sd.Container) {
			continue
		}
		if cp.AudioCodec != "" && !strings.EqualFold(cp.AudioCodec, sd.Codec) &&
			!strings.EqualFold(cp.AudioCodec, p.Format) {
			continue
		}
		return true
	}
	return false
}

func (s *Server) clientCanDirectPlay(info *types.ClientInfo, track *db.TrackModel, container, codec string, bitrateBps int) bool {
	matched := false
	for _, p := range info.DirectPlayProfiles {
		if !hasProtocol(p.Protocols, "http") {
			continue
		}
		if len(p.Containers) > 0 && !containsContainer(p.Containers, container) {
			continue
		}
		if len(p.AudioCodecs) > 0 && !containsStr(p.AudioCodecs, codec) {
			continue
		}
		if p.MaxAudioChannels > 0 && track != nil && track.Channels > p.MaxAudioChannels {
			continue
		}
		matched = true
		break
	}
	if !matched {
		return false
	}
	if info.MaxAudioBitrate > 0 && bitrateBps > info.MaxAudioBitrate {
		return false
	}
	for _, cp := range info.CodecProfiles {
		if cp.Type != "" && !strings.EqualFold(cp.Type, "AudioCodec") {
			continue
		}
		if !strings.EqualFold(cp.Name, codec) && cp.Name != "*" {
			continue
		}
		for _, l := range cp.Limitations {
			actual, ok := trackLimitationMetric(l.Name, track, bitrateBps)
			if !ok || actual <= 0 || len(l.Values) == 0 {
				continue
			}
			if !limitationSatisfied(actual, l.Comparison, l.Values) {
				return false
			}
		}
	}
	return true
}

func trackLimitationMetric(name string, track *db.TrackModel, bitrateBps int) (int, bool) {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "audiobitrate":
		return bitrateBps, true
	case "audiochannels":
		if track == nil {
			return 0, false
		}
		return track.Channels, true
	case "audiosamplerate":
		if track == nil {
			return 0, false
		}
		return track.SampleRate, true
	case "audiobitdepth":
		if track == nil {
			return 0, false
		}
		return track.BitDepth, true
	default:
		return 0, false
	}
}

func limitationSatisfied(actual int, comparison string, values []string) bool {
	var parsed []int
	for _, raw := range values {
		v, err := strconv.Atoi(strings.TrimSpace(raw))
		if err == nil {
			parsed = append(parsed, v)
		}
	}
	if len(parsed) == 0 {
		return true
	}
	switch strings.ToLower(strings.TrimSpace(comparison)) {
	case "equals":
		for _, v := range parsed {
			if actual == v {
				return true
			}
		}
		return false
	case "notequals":
		for _, v := range parsed {
			if actual == v {
				return false
			}
		}
		return true
	case "lessthan":
		return actual < parsed[0]
	case "lessthanequal", "lessthanorequal":
		return actual <= parsed[0]
	case "greaterthan":
		return actual > parsed[0]
	case "greaterthanequal", "greaterthanorequal":
		return actual >= parsed[0]
	default:
		return true
	}
}

func streamDetailsForProfile(p *transcode.Profile) *types.StreamDetails {
	container, _, _, _ := transcode.ContainerFor(p.Format)
	codec := p.Format
	if p.Format == "ogg" {
		codec = "vorbis"
	}
	return &types.StreamDetails{
		Protocol:     "http",
		Container:    container,
		Codec:        codec,
		AudioBitrate: p.BitRate * 1000,
	}
}

func (s *Server) mintTranscodeParams(userID, mediaID, mediaType string, profile *transcode.Profile) string {
	tok, err := MintTranscodeParams(userID, mediaID, mediaType, profile)
	if err != nil {
		s.log.Warn("transcodeParams: mint", "mediaId", mediaID, "err", err)
		return ""
	}
	return tok
}

func (s *Server) podcastTrack(ctx context.Context, userID, episodeID string) *db.TrackModel {
	ep, err := s.store.Extras.GetEpisode(ctx, episodeID)
	if err != nil || ep == nil || !ep.MediaFileID.Valid {
		return nil
	}
	track, err := s.store.Tracks.GetTrack(ctx, userID, ep.MediaFileID.String)
	if err != nil || track == nil {
		return nil
	}
	return track
}

func hasProtocol(list []string, want string) bool {
	return containsStr(list, want)
}

func containsStr(list []string, want string) bool {
	for _, s := range list {
		if strings.EqualFold(s, want) {
			return true
		}
	}
	return false
}

func containsContainer(list []string, want string) bool {
	for _, c := range list {
		if strings.EqualFold(c, want) || strings.EqualFold(sourceContainer(c), want) {
			return true
		}
	}
	return false
}
