package server

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pulsar-dt/onzoku/internal/db"
	"github.com/pulsar-dt/onzoku/internal/subsonic"
	"github.com/pulsar-dt/onzoku/internal/transcode"
	"github.com/pulsar-dt/onzoku/internal/types"
)

func isLosslessOrRawFormat(f string) bool {
	s := strings.TrimSpace(f)
	return strings.EqualFold(s, "raw") || strings.EqualFold(s, "flac")
}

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
	if user != nil && user.MaxBitRate > 0 {
		if client.MaxBitRate == 0 || client.MaxBitRate > user.MaxBitRate {
			client.MaxBitRate = user.MaxBitRate
		}
		if isLosslessOrRawFormat(client.Format) {
			client.Format = ""
		}
	}

	var pref transcode.Pref
	if user != nil {
		if p, err := s.store.Transcode.GetPref(ctx, user.ID, r.Form.Get("c")); err == nil && p != nil {
			pref = transcode.Pref{Format: p.Format, BitRate: p.BitRate}
		}
		if user.MaxBitRate > 0 {
			if isLosslessOrRawFormat(pref.Format) {
				pref.Format = ""
			}
			if pref.BitRate > user.MaxBitRate {
				pref.BitRate = user.MaxBitRate
			}
		}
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
		Codec:    transcode.CodecForTrack(track.Suffix, track.BitDepth),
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

const (
	transcodeWriteTimeout  = 30 * time.Second
	transcodeFlushBytes    = 16 * 1024
	transcodeFlushInterval = 100 * time.Millisecond
	transcodeProbeTimeout  = 5 * time.Minute
)

type streamCommittedError struct {
	err error
}

func (e *streamCommittedError) Error() string { return e.err.Error() }
func (e *streamCommittedError) Unwrap() error { return e.err }

func isStreamCommitted(err error) bool {
	var ce *streamCommittedError
	return errors.As(err, &ce)
}

func isRangeProbe(rangeHeader string) bool {
	return strings.EqualFold(strings.TrimSpace(rangeHeader), "bytes=0-1")
}

func (s *Server) resolveReplayGainFilter(r *http.Request, track *db.TrackModel) string {
	if track == nil {
		return ""
	}
	modeRaw := ""
	if r != nil {
		if r.Form != nil {
			modeRaw = strings.TrimSpace(r.Form.Get("replayGain"))
		}
		if modeRaw == "" && r.URL != nil {
			modeRaw = strings.TrimSpace(r.URL.Query().Get("replayGain"))
		}
	}
	if modeRaw == "" && s.config != nil {
		modeRaw = s.config.TranscodeReplayGain
	}
	mode, ok := transcode.ParseReplayGainMode(modeRaw)
	if !ok || mode == transcode.ReplayGainOff {
		return ""
	}
	preamp := 0.0
	if s.config != nil {
		preamp = s.config.TranscodeReplayGainPreamp
	}
	opts := transcode.ReplayGainOptions{
		Mode:            mode,
		PreampDB:        preamp,
		PreventClipping: true,
		TrackGain:       track.RGTrackGain.Float64,
		TrackPeak:       track.RGTrackPeak.Float64,
		HasTrackGain:    track.RGTrackGain.Valid,
		AlbumGain:       track.RGAlbumGain.Float64,
		AlbumPeak:       track.RGAlbumPeak.Float64,
		HasAlbumGain:    track.RGAlbumGain.Valid,
	}
	return transcode.ReplayGainFilter(opts)
}

func (s *Server) serveTranscoded(w http.ResponseWriter, r *http.Request, track *db.TrackModel, profile *transcode.Profile) error {
	if s.transcoder == nil {
		return errors.New("transcoder unavailable")
	}
	ctx := r.Context()

	_, contentType, suffix, _ := transcode.ContainerFor(profile.Format)

	seekSec := float64(0)
	if v := r.Form.Get("timeOffset"); v != "" {
		if f, err := strconv.ParseFloat(v, 64); err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) && f > 0 {
			seekSec = f
		}
	}

	rgFilter := s.resolveReplayGainFilter(r, track)
	cacheProfileKey := profile.ID
	if rgFilter != "" {
		cacheProfileKey = profile.ID + "|rg=" + rgFilter
	}

	mtime, _ := s.store.Scanner.GetFileMtime(ctx, track.Path)
	cachePath := ""
	if seekSec == 0 {
		if p, err := s.transcoder.cachePathFor(track.ID, mtime, cacheProfileKey, suffix); err == nil {
			cachePath = p
		} else {
			s.log.Warn("stream: invalid transcode cache path", "id", track.ID, "err", err)
		}
	}

	claimedKey := false
	if cachePath != "" {
		if st, err := os.Stat(cachePath); err == nil && st.Size() > 0 {
			s.transcoder.cacheHits.Add(1)
			s.transcoder.touchIfStale(cachePath, st.ModTime())
			s.log.Debug("stream: cache hit", "id", track.ID, "profile", profile.ID)
			w.Header().Set("Content-Type", contentType)
			http.ServeFile(w, r, cachePath)
			return nil
		}

		// Short-circuit HEAD on cache miss without spawning ffmpeg.
		if r.Method == http.MethodHead {
			w.Header().Set("Content-Type", contentType)
			w.Header().Set("Accept-Ranges", "none")
			w.WriteHeader(http.StatusOK)
			return nil
		}

		done, started := s.transcoder.beginKey(cachePath)
		if started {
			claimedKey = true
		} else {
			waitDur := s.transcoder.inFlightWait
			if waitDur <= 0 {
				waitDur = defaultInFlightWait
			}
			timer := time.NewTimer(waitDur)
			select {
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			case <-done:
				timer.Stop()
				if st, err := os.Stat(cachePath); err == nil && st.Size() > 0 {
					s.transcoder.cacheHits.Add(1)
					s.transcoder.touchIfStale(cachePath, st.ModTime())
					s.log.Debug("stream: cache hit (waited)", "id", track.ID, "profile", profile.ID)
					w.Header().Set("Content-Type", contentType)
					http.ServeFile(w, r, cachePath)
					return nil
				}
				if _, claimed := s.transcoder.beginKey(cachePath); claimed {
					claimedKey = true
				} else {
					cachePath = ""
				}
			case <-timer.C:
				s.log.Debug("stream: in-flight wait timed out, streaming uncached", "id", track.ID, "profile", profile.ID)
				cachePath = ""
			}
		}
	} else if r.Method == http.MethodHead {
		w.Header().Set("Content-Type", contentType)
		w.Header().Set("Accept-Ranges", "none")
		w.WriteHeader(http.StatusOK)
		return nil
	}

	handedOff := false
	if claimedKey {
		defer func() {
			if !handedOff {
				s.transcoder.finishKey(cachePath)
			}
		}()
	}

	// Safari/iOS sends an initial Range: bytes=0-1 probe before playback.
	// Complete the cacheable transcode into the cache file (detached from the
	// 2-byte probe's cancellation) and serve via http.ServeFile for a real 206.
	if cachePath != "" && claimedKey && isRangeProbe(r.Header.Get("Range")) {
		if !s.transcoder.ffmpegReady() {
			return errors.New("ffmpeg not found: " + s.transcoder.ffmpeg)
		}
		select {
		case s.transcoder.sem <- struct{}{}:
		case <-ctx.Done():
			return ctx.Err()
		}

		parentCtx := s.bgCtx
		if parentCtx == nil {
			parentCtx = context.Background()
		}
		if err := parentCtx.Err(); err != nil {
			<-s.transcoder.sem
			return err
		}
		s.transcoder.cacheMisses.Add(1)
		s.bgWG.Add(1)
		encDone := make(chan error, 1)
		handedOff = true
		go func(key string) {
			defer s.bgWG.Done()
			encCtx, encCancel := context.WithTimeout(parentCtx, transcodeProbeTimeout)
			defer encCancel()
			defer s.transcoder.finishKey(key)
			defer func() { <-s.transcoder.sem }()
			err := s.transcoder.encodeWithFilter(encCtx, track.Path, profile, 0, rgFilter, key, io.Discard)
			if err == nil {
				s.transcoder.evictAsync()
			}
			encDone <- err
		}(cachePath)

		select {
		case <-ctx.Done():
			return ctx.Err()
		case err := <-encDone:
			if err != nil {
				return err
			}
			w.Header().Set("Content-Type", contentType)
			http.ServeFile(w, r, cachePath)
			return nil
		}
	}

	if cachePath != "" {
		s.transcoder.cacheMisses.Add(1)
	}
	writeHeaders := func() {
		w.Header().Set("Content-Type", contentType)
		w.Header().Set("Accept-Ranges", "none")
	}

	err := s.encodeToClient(ctx, track, profile, seekSec, rgFilter, cachePath, writeHeaders, w)
	if err == nil && cachePath != "" {
		s.transcoder.evictAsync()
	}
	return err
}

func (s *Server) encodeToClient(ctx context.Context, track *db.TrackModel, profile *transcode.Profile, seekSec float64, audioFilter string, cachePath string, writeHeaders func(), w http.ResponseWriter) error {
	if s.transcoder == nil {
		return errors.New("transcoder unavailable")
	}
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
		encErr = s.transcoder.encodeWithFilter(encCtx, track.Path, profile, seekSec, audioFilter, cachePath, pw)
		pw.CloseWithError(encErr)
	}()

	var first [4096]byte
	n, firstErr := pr.Read(first[:])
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

	headersCommitted := false
	if writeHeaders != nil {
		writeHeaders()
		headersCommitted = true
	}

	rc := http.NewResponseController(w)
	defer func() { _ = rc.SetWriteDeadline(time.Time{}) }()

	var copyErr error
	if n > 0 {
		headersCommitted = true
		_ = rc.SetWriteDeadline(time.Now().Add(transcodeWriteTimeout))
		if _, err := w.Write(first[:n]); err != nil {
			copyErr = err
		} else {
			_ = rc.Flush()
		}
	}
	if copyErr == nil && firstErr == nil {
		copyErr = copyWithFlush(w, rc, pr, transcodeWriteTimeout, transcodeFlushBytes, transcodeFlushInterval)
	} else if copyErr == nil && firstErr != io.EOF {
		copyErr = firstErr
	}

	encCancel()
	_ = pr.Close()
	<-done

	var retErr error
	switch {
	case ctx.Err() != nil:
		retErr = ctx.Err()
	case encErr != nil && !errors.Is(encErr, context.Canceled):
		retErr = encErr
	default:
		retErr = copyErr
	}
	if retErr != nil && headersCommitted {
		return &streamCommittedError{err: retErr}
	}
	return retErr
}

var transcodeCopyBufPool = sync.Pool{
	New: func() any {
		b := make([]byte, 16*1024)
		return &b
	},
}

func copyWithFlush(w io.Writer, rc *http.ResponseController, src io.Reader, writeTimeout time.Duration, flushBytes int, flushInterval time.Duration) error {
	bufPtr := transcodeCopyBufPool.Get().(*[]byte)
	defer transcodeCopyBufPool.Put(bufPtr)
	buf := *bufPtr

	unflushed := 0
	now := time.Now()
	lastFlush := now
	var lastDeadline time.Time
	for {
		nr, rerr := src.Read(buf)
		if nr > 0 {
			now = time.Now()
			if lastDeadline.IsZero() || now.Sub(lastDeadline) >= time.Second {
				_ = rc.SetWriteDeadline(now.Add(writeTimeout))
				lastDeadline = now
			}
			nw, werr := w.Write(buf[:nr])
			unflushed += nw
			if werr != nil {
				return werr
			}
			if nw != nr {
				return io.ErrShortWrite
			}
			if unflushed >= flushBytes || time.Since(lastFlush) >= flushInterval {
				_ = rc.Flush()
				unflushed = 0
				lastFlush = time.Now()
			}
		}
		if rerr != nil {
			if unflushed > 0 {
				_ = rc.Flush()
			}
			if rerr == io.EOF {
				return nil
			}
			return rerr
		}
	}
}

func (s *Server) getTranscodeStreamHandler(w http.ResponseWriter, r *http.Request) {
	s.activeStreams.Add(1)
	defer s.activeStreams.Add(-1)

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
	if claim.UserID == "" || user == nil || claim.UserID != user.ID {
		s.transcodeStreamError(w, http.StatusForbidden, "transcodeParams user mismatch")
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
	if user != nil && user.MaxBitRate > 0 && (isLosslessOrRawFormat(profile.Format) || profile.BitRate == 0 || profile.BitRate > user.MaxBitRate) {
		s.transcodeStreamError(w, http.StatusForbidden, "requested bitrate exceeds user limit")
		return
	}

	if err := s.serveTranscoded(w, r, track, profile); err != nil {
		if ctx.Err() != nil || errors.Is(err, context.Canceled) {
			return
		}
		s.log.Warn("getTranscodeStream: encode", "track", track.ID, "profile", profile.ID, "err", err)
		if !isStreamCommitted(err) {
			s.transcodeStreamError(w, http.StatusInternalServerError, "transcode failed")
		}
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
