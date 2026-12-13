package server

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/rapidfuge/onzoku/internal/db"
	"github.com/rapidfuge/onzoku/internal/subsonic"
	"github.com/rapidfuge/onzoku/internal/transcode"
	"github.com/rapidfuge/onzoku/internal/types"
)

func (s *Server) resolveDecision(ctx context.Context, user *types.User, r *http.Request, track *db.TrackModel) (*transcode.Decision, *types.Error) {
	var client transcode.Params
	if f := r.Form.Get("format"); f != "" {
		client.Format = f
	}
	if v := r.Form.Get("maxBitRate"); v != "" {
		n, err := strconv.Atoi(v)
		if err == nil && n > 0 {
			client.MaxBitRate = n
		}
	}

	var pref transcode.Pref
	if p, err := s.store.Transcode.GetPref(ctx, user.ID, r.Form.Get("c")); err == nil && p != nil {
		pref = transcode.Pref{Format: p.Format, BitRate: p.BitRate}
	}

	profiles, err := s.store.Transcode.ListProfiles(ctx)
	if err != nil {
		return nil, subsonic.NewError(subsonic.ErrGeneric)
	}
	enabled := make([]transcode.Profile, 0, len(profiles))
	for _, p := range profiles {
		enabled = append(enabled, transcode.Profile{ID: p.ID, Format: p.Format, BitRate: p.BitRate})
	}

	src := transcode.Source{
		Codec:    transcode.CodecForSuffix(track.Suffix),
		Suffix:   track.Suffix,
		BitRate:  track.BitRate,
		Duration: track.Duration,
		Size:     track.Size,
	}

	dec, err := transcode.Resolve(client, pref, src, enabled)
	if err != nil {
		e := subsonic.NewError(subsonic.ErrGeneric)
		e.Message = err.Error()
		return nil, e
	}
	if dec.Unknown {
		e := subsonic.NewError(subsonic.ErrGeneric)
		e.Message = "unknown format: " + client.Format
		return nil, e
	}
	return dec, nil
}

func parseRange(spec string) (start, end int64, ok bool) {
	spec = strings.TrimSpace(strings.TrimPrefix(spec, "bytes="))
	if spec == "" {
		return 0, -1, false
	}
	parts := strings.SplitN(spec, "-", 2)
	n, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil || n < 0 {
		return 0, -1, false
	}
	start = n
	end = -1
	if len(parts) == 2 && parts[1] != "" {
		m, err := strconv.ParseInt(parts[1], 10, 64)
		if err != nil || m < start {
			return 0, -1, false
		}
		end = m
	}
	return start, end, true
}

func estimateSizeScale(format string) float64 {
	switch format {
	case "mp3":
		return 1.02
	case "aac":
		return 1.10
	case "ogg":
		return 1.15
	case "opus":
		return 1.25
	case "flac":
		return 1.15
	default:
		return 1.15
	}
}

func (s *Server) serveTranscoded(w http.ResponseWriter, r *http.Request, track *db.TrackModel, profile *transcode.Profile) error {
	ctx := r.Context()

	_, contentType, suffix, _ := transcode.ContainerFor(profile.Format)

	timeOffset := float64(0)
	if v := r.Form.Get("timeOffset"); v != "" {
		if f, err := strconv.ParseFloat(v, 64); err == nil && f > 0 {
			timeOffset = f
		}
	}

	rangeStart, rangeEnd, hasRange := parseRange(r.Header.Get("Range"))

	effKbps := profile.BitRate
	if effKbps == 0 {
		effKbps = track.BitRate
	}
	if effKbps == 0 && track.Size > 0 && track.Duration > 0 {
		effKbps = int(float64(track.Size) * 8 / track.Duration / 1000)
	}
	total := int64(0)
	if track.Duration > 0 && effKbps > 0 {
		total = int64(float64(track.Duration) * float64(effKbps) * 125 * estimateSizeScale(profile.Format))
	}
	partial := hasRange && total > 0 && (rangeStart > 0 || rangeEnd >= 0)
	seekSec := timeOffset
	if partial && rangeStart > 0 && effKbps > 0 {
		scale := 1.0
		if r.Form.Get("estimateContentLength") == "true" {
			scale = estimateSizeScale(profile.Format)
		}
		seekSec += float64(rangeStart) * 8 / (float64(effKbps) * 1000 * scale)
	}

	mtime, _ := s.store.Scanner.GetFileMtime(ctx, track.Path)
	cachePath := ""
	if seekSec == 0 {
		cachePath = filepath.Join(s.transcoder.dir, entryName(track.ID, mtime, profile.ID, suffix))
	}

	if cachePath != "" {
		if st, err := os.Stat(cachePath); err == nil && st.Size() > 0 {
			s.transcoder.touch(cachePath)
			s.log.Debug("stream: cache hit", "id", track.ID, "profile", profile.ID)
			w.Header().Set("Content-Type", contentType)
			http.ServeFile(w, r, cachePath)
			return nil
		}

		if !partial {
			owned := false
			for attempt := 0; attempt < 2; attempt++ {
				done, started := s.transcoder.beginKey(cachePath)
				if started {
					owned = true
					break
				}
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-done:
				}
				if st, err := os.Stat(cachePath); err == nil && st.Size() > 0 {
					s.transcoder.touch(cachePath)
					s.log.Debug("stream: cache hit (waited)", "id", track.ID, "profile", profile.ID)
					w.Header().Set("Content-Type", contentType)
					http.ServeFile(w, r, cachePath)
					return nil
				}
			}
			if owned {
				defer s.transcoder.finishKey(cachePath)
			}
		} else {
			cachePath = ""
		}
	}

	if partial && rangeStart >= total {
		w.Header().Set("Content-Range", fmt.Sprintf("bytes */%d", total))
		w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
		return nil
	}

	var rangeEndClamped int64
	if partial {
		rangeEndClamped = total - 1
		if rangeEnd >= 0 && rangeEnd < rangeEndClamped {
			rangeEndClamped = rangeEnd
		}
	}

	writeHeaders := func() {
		w.Header().Set("Content-Type", contentType)
		w.Header().Set("Accept-Ranges", "bytes")
		if partial {
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", rangeStart, rangeEndClamped, total))
			w.WriteHeader(http.StatusPartialContent)
		}
	}

	limited := partial && rangeEnd >= 0
	err := s.encodeToClient(ctx, track, profile, seekSec, cachePath, func(pr io.Reader) io.Reader {
		if limited {
			return io.LimitReader(pr, rangeEndClamped-rangeStart+1)
		}
		return pr
	}, writeHeaders, w)
	if err == nil && cachePath != "" {
		s.transcoder.evictAsync()
	}
	return err
}

func (s *Server) encodeToClient(ctx context.Context, track *db.TrackModel, profile *transcode.Profile, seekSec float64, cachePath string, limit func(io.Reader) io.Reader, writeHeaders func(), clientWriter io.Writer) error {
	if !s.transcoder.ffmpegReady() {
		return errors.New("ffmpeg not found: " + s.transcoder.ffmpeg)
	}

	select {
	case s.transcoder.sem <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-s.transcoder.sem }()

	encCtx, encCancel := context.WithCancel(ctx)
	defer encCancel()

	pr, pw := io.Pipe()
	done := make(chan struct{})
	var encErr error
	go func() {
		defer close(done)
		encErr = s.transcoder.encode(encCtx, track.Path, profile, seekSec, cachePath, pw)
		pw.CloseWithError(encErr)
	}()

	src := limit(pr)
	var first [4096]byte
	n, firstErr := src.Read(first[:])
	if n == 0 && firstErr != nil {
		encCancel()
		_ = pr.Close()
		<-done
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if encErr != nil && !errors.Is(encErr, context.Canceled) {
			return encErr
		}
		if firstErr == io.EOF {
			if writeHeaders != nil {
				writeHeaders()
			}
			return nil
		}
		return firstErr
	}

	if writeHeaders != nil {
		writeHeaders()
	}

	var copyErr error
	if n > 0 {
		if _, err := clientWriter.Write(first[:n]); err != nil {
			copyErr = err
		}
	}
	if copyErr == nil && firstErr == nil {
		_, copyErr = io.Copy(clientWriter, src)
	} else if copyErr == nil && firstErr != io.EOF {
		copyErr = firstErr
	}

	encCancel()
	_ = pr.Close()
	<-done

	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case encErr != nil && !errors.Is(encErr, context.Canceled):
		return encErr
	default:
		return copyErr
	}
}

func (s *Server) getTranscodeStreamHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)

	tok := r.Form.Get("transcodeParams")
	claim, err := ParseTranscodeParams(tok)
	if err != nil {
		status := http.StatusBadRequest
		if strings.Contains(err.Error(), "expired") {
			status = http.StatusGone
		}
		s.transcodeStreamError(w, status, err.Error())
		return
	}
	if id := r.Form.Get("mediaId"); id != "" && id != claim.MediaID {
		s.transcodeStreamError(w, http.StatusBadRequest, "mediaId does not match transcodeParams")
		return
	}
	if mt := r.Form.Get("mediaType"); mt != "" && mt != claim.MediaType {
		s.transcodeStreamError(w, http.StatusBadRequest, "mediaType does not match transcodeParams")
		return
	}
	if off := r.Form.Get("offset"); off != "" && r.Form.Get("timeOffset") == "" {
		r.Form.Set("timeOffset", off)
	}

	var track *db.TrackModel
	if claim.MediaType == "podcast" {
		track = s.podcastTrack(ctx, user.ID, claim.MediaID)
	} else {
		track, _ = s.store.Tracks.GetTrack(ctx, user.ID, claim.MediaID)
	}
	if track == nil {
		s.transcodeStreamError(w, http.StatusNotFound, "media not found")
		return
	}

	profile := s.resolveTokenProfile(ctx, claim)
	if profile == nil {
		s.transcodeStreamError(w, http.StatusBadRequest, "unknown transcode profile")
		return
	}

	if err := s.serveTranscoded(w, r, track, profile); err != nil {
		if ctx.Err() != nil {
			return
		}
		s.log.Warn("getTranscodeStream: encode", "track", track.ID, "profile", profile.ID, "err", err)
	}
}

func (s *Server) resolveTokenProfile(ctx context.Context, claim *TranscodeParamsClaim) *transcode.Profile {
	if claim.ProfileID != "" {
		profiles, err := s.store.Transcode.ListProfiles(ctx)
		if err == nil {
			for _, p := range profiles {
				if p.ID == claim.ProfileID {
					return &transcode.Profile{ID: p.ID, Format: p.Format, BitRate: p.BitRate}
				}
			}
		}
	}
	if claim.Format != "" {
		return &transcode.Profile{
			ID:      fmt.Sprintf("%s-%d", claim.Format, claim.BitRate),
			Format:  claim.Format,
			BitRate: claim.BitRate,
		}
	}
	return nil
}

func (s *Server) transcodeStreamError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, msg)
}

func (t *transcoder) beginKey(key string) (done chan struct{}, started bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if ch, ok := t.inFlight[key]; ok {
		return ch, false
	}
	ch := make(chan struct{})
	t.inFlight[key] = ch
	return ch, true
}

func (t *transcoder) finishKey(key string) {
	t.mu.Lock()
	ch, ok := t.inFlight[key]
	delete(t.inFlight, key)
	t.mu.Unlock()
	if ok {
		close(ch)
	}
}
