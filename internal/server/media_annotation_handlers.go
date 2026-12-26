package server

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"time"

	"github.com/pulsar-dt/onzoku/internal/db"
	"github.com/pulsar-dt/onzoku/internal/subsonic"
	"github.com/pulsar-dt/onzoku/internal/types"
	"github.com/pulsar-dt/onzoku/internal/webhooks"
)

func (s *Server) setStarredForIDs(ctx context.Context, userID string, q map[string][]string, starred bool) int {
	for _, id := range q["id"] {
		code := s.setEntityStarred(ctx, userID, id, starred)
		if code != 0 {
			return code
		}
	}
	for _, albumID := range q["albumId"] {
		album, err := s.store.Albums.GetAlbum(ctx, userID, albumID)
		if err != nil {
			return subsonic.ErrGeneric
		}
		if album == nil {
			return subsonic.ErrDataNotFound
		}
		if code := s.applyAlbumStarred(ctx, userID, album, starred); code != 0 {
			return code
		}
	}
	for _, artistID := range q["artistId"] {
		artist, err := s.store.Artists.GetArtist(ctx, userID, artistID)
		if err != nil {
			return subsonic.ErrGeneric
		}
		if artist == nil {
			return subsonic.ErrDataNotFound
		}
		if code := s.applyArtistStarred(ctx, userID, artistID, starred); code != 0 {
			return code
		}
	}
	return 0
}

func (s *Server) setEntityStarred(ctx context.Context, userID, id string, starred bool) int {
	track, err := s.store.Tracks.GetTrack(ctx, userID, id)
	if err != nil {
		return subsonic.ErrGeneric
	}
	if track != nil {
		if starred {
			if err := s.store.Interactions.SetTrackStarred(ctx, userID, id, true); err != nil {
				return subsonic.ErrGeneric
			}
			s.invalidateTrackMetadata(ctx, userID, track)
			s.enqueueTrackLove(ctx, userID, id, db.OutboxKindLove)
			return 0
		}
		updated, err := s.store.Interactions.UnstarTrack(ctx, userID, id)
		if err != nil {
			return subsonic.ErrGeneric
		}
		if updated {
			s.invalidateTrackMetadata(ctx, userID, track)
			s.enqueueTrackLove(ctx, userID, id, db.OutboxKindUnlove)
		}
		return 0
	}

	album, err := s.store.Albums.GetAlbum(ctx, userID, id)
	if err != nil {
		return subsonic.ErrGeneric
	}
	if album != nil {
		return s.applyAlbumStarred(ctx, userID, album, starred)
	}

	artist, err := s.store.Artists.GetArtist(ctx, userID, id)
	if err != nil {
		return subsonic.ErrGeneric
	}
	if artist != nil {
		return s.applyArtistStarred(ctx, userID, id, starred)
	}
	return subsonic.ErrDataNotFound
}

func (s *Server) applyAlbumStarred(ctx context.Context, userID string, album *db.AlbumModel, starred bool) int {
	if starred {
		if err := s.store.Interactions.SetAlbumStarred(ctx, userID, album.ID, true); err != nil {
			return subsonic.ErrGeneric
		}
		s.invalidateAlbumMetadata(userID, album)
		return 0
	}
	updated, err := s.store.Interactions.UnstarAlbum(ctx, userID, album.ID)
	if err != nil {
		return subsonic.ErrGeneric
	}
	if updated {
		s.invalidateAlbumMetadata(userID, album)
	}
	return 0
}

func (s *Server) applyArtistStarred(ctx context.Context, userID, artistID string, starred bool) int {
	if starred {
		if err := s.store.Interactions.SetArtistStarred(ctx, userID, artistID, true); err != nil {
			return subsonic.ErrGeneric
		}
		s.invalidateArtistMetadata(userID, artistID)
		return 0
	}
	updated, err := s.store.Interactions.UnstarArtist(ctx, userID, artistID)
	if err != nil {
		return subsonic.ErrGeneric
	}
	if updated {
		s.invalidateArtistMetadata(userID, artistID)
	}
	return 0
}

func (s *Server) invalidateTrackMetadata(ctx context.Context, userID string, track *db.TrackModel) {
	if s.cache == nil || track == nil {
		return
	}
	libGen := s.libAccessGen()
	s.cache.Metadata.Delete(fmt.Sprintf("track:%s:%d:%s", userID, libGen, track.ID))
	if track.ArtistID.Valid && track.ArtistID.String != "" {
		s.cache.Metadata.Delete(fmt.Sprintf("artist:%s:%d:%s", userID, libGen, track.ArtistID.String))
	}
	for _, a := range track.ArtistsJSON {
		if a.ID != "" {
			s.cache.Metadata.Delete(fmt.Sprintf("artist:%s:%d:%s", userID, libGen, a.ID))
		}
	}
	for _, a := range track.AlbumArtistsJSON {
		if a.ID != "" {
			s.cache.Metadata.Delete(fmt.Sprintf("artist:%s:%d:%s", userID, libGen, a.ID))
		}
	}
	if track.AlbumID.Valid && track.AlbumID.String != "" {
		s.cache.Metadata.Delete(fmt.Sprintf("album:%s:%d:%s", userID, libGen, track.AlbumID.String))
		if album, err := s.store.Albums.GetAlbum(ctx, userID, track.AlbumID.String); err == nil && album != nil {
			s.invalidateAlbumMetadata(userID, album)
		}
	}
}

func (s *Server) invalidateAlbumMetadata(userID string, album *db.AlbumModel) {
	if s.cache == nil || album == nil {
		return
	}
	libGen := s.libAccessGen()
	s.cache.Metadata.Delete(fmt.Sprintf("album:%s:%d:%s", userID, libGen, album.ID))
	if album.AlbumArtistID.Valid && album.AlbumArtistID.String != "" {
		s.cache.Metadata.Delete(fmt.Sprintf("artist:%s:%d:%s", userID, libGen, album.AlbumArtistID.String))
	}
	for _, a := range album.ArtistsJSON {
		if a.ID != "" {
			s.cache.Metadata.Delete(fmt.Sprintf("artist:%s:%d:%s", userID, libGen, a.ID))
		}
	}
}

func (s *Server) invalidateArtistMetadata(userID, artistID string) {
	if s.cache == nil || artistID == "" {
		return
	}
	s.cache.Metadata.Delete(fmt.Sprintf("artist:%s:%d:%s", userID, s.libAccessGen(), artistID))
}

func (s *Server) starHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)

	if code := s.setStarredForIDs(ctx, user.ID, r.Form, true); code != 0 {
		s.respondError(w, r, subsonic.NewError(code))
		return
	}
	s.respondOK(w, r)
}

func (s *Server) unstarHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)

	if code := s.setStarredForIDs(ctx, user.ID, r.Form, false); code != 0 {
		s.respondError(w, r, subsonic.NewError(code))
		return
	}
	s.respondOK(w, r)
}

func (s *Server) setRatingHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)

	q := r.Form
	id := q.Get("id")
	ratingStr := q.Get("rating")

	if id == "" || ratingStr == "" {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		return
	}

	rating, err := strconv.Atoi(ratingStr)
	if err != nil || rating < 0 || rating > 5 {
		e := subsonic.NewError(subsonic.ErrGeneric)
		e.Message = "Invalid rating"
		s.respondError(w, r, e)
		return
	}

	track, err := s.store.Tracks.GetTrack(ctx, user.ID, id)
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	if track != nil {
		if err = s.store.Interactions.SetTrackRating(ctx, user.ID, id, rating); err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
		s.invalidateTrackMetadata(ctx, user.ID, track)
		s.respondOK(w, r)
		return
	}

	album, err := s.store.Albums.GetAlbum(ctx, user.ID, id)
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	if album != nil {
		if err = s.store.Interactions.SetAlbumRating(ctx, user.ID, id, rating); err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
		s.invalidateAlbumMetadata(user.ID, album)
		s.respondOK(w, r)
		return
	}

	artist, err := s.store.Artists.GetArtist(ctx, user.ID, id)
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	if artist != nil {
		if err = s.store.Interactions.SetArtistRating(ctx, user.ID, id, rating); err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
		s.invalidateArtistMetadata(user.ID, id)
		s.respondOK(w, r)
		return
	}

	s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
}

func (s *Server) scrobbleHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)

	q := r.Form
	ids := q["id"]
	times := q["time"]
	submissionStr := q.Get("submission")

	if len(ids) == 0 {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		return
	}

	isSubmission := true
	if submissionStr != "" {
		submission, err := strconv.ParseBool(submissionStr)
		if err == nil {
			isSubmission = submission
		}
	}

	if !isSubmission {
		var notFound bool
		for i, id := range ids {
			var when time.Time
			if i < len(times) && times[i] != "" {
				if timeVal, err := strconv.ParseInt(times[i], 10, 64); err == nil {
					when = time.UnixMilli(timeVal)
				}
			}
			if when.IsZero() {
				when = time.Now()
			}
			track, err := s.store.Tracks.GetTrack(ctx, user.ID, id)
			if err != nil {
				s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
				return
			}
			if track == nil {
				notFound = true
				continue
			}
			var durationMS int64
			if track.Duration > 0 {
				durationMS = int64(track.Duration * 1000)
			}
			s.playback.Report(user.ID, id, "song", playbackStatePlaying, 0, 1.0, false, false, durationMS)
			s.enqueueOutboxForUser(ctx, user.ID, []db.OutboxRow{{
				UserID:    user.ID,
				TrackID:   id,
				Kind:      db.OutboxKindNowPlaying,
				EventTime: when,
			}})
			s.notifyDiscordTrackPlaybackAsync(user.ID, id, 0, true)
		}
		if notFound {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
			return
		}
		s.respondOK(w, r)
		return
	}

	now := time.Now()
	var notFound bool
	for i, id := range ids {
		var when time.Time
		if i < len(times) && times[i] != "" {
			timeVal, err := strconv.ParseInt(times[i], 10, 64)
			if err != nil {
				continue
			}
			when = time.UnixMilli(timeVal)
		} else {
			when = now
		}

		isTrack, err := s.scrobbleTrack(ctx, user, id, when)
		if err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
		if !isTrack {
			notFound = true
		}
	}
	if notFound {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
		return
	}

	s.respondOK(w, r)
}

func (s *Server) scrobbleTrack(ctx context.Context, user *types.User, id string, when time.Time) (bool, error) {
	now := time.Now()

	track, err := s.store.Tracks.GetTrack(ctx, user.ID, id)
	if err != nil {
		return false, err
	}
	if track == nil {
		s.log.Debug("scrobble: unknown track id", "id", id, "user", user.ID)
		return false, nil
	}

	if _, err := s.store.Integrations.RecordScrobble(ctx, user.ID, id, when, now); err != nil {
		return true, err
	}

	if err = s.store.Interactions.IncrementTrackPlayCount(ctx, user.ID, id, when); err != nil {
		return true, err
	}
	s.invalidateTrackMetadata(ctx, user.ID, track)

	s.enqueueOutboxForUser(ctx, user.ID, []db.OutboxRow{{
		UserID:    user.ID,
		TrackID:   id,
		Kind:      db.OutboxKindScrobble,
		EventTime: when,
	}})
	if s.webhooks != nil {
		s.webhooks.Emit(webhooks.EventScrobbleCreated, map[string]any{
			"userId":   user.ID,
			"username": user.Username,
			"trackId":  track.ID,
			"title":    track.Title,
			"artist":   track.Artist,
			"album":    track.Album,
			"playedAt": when.UTC().Format(time.RFC3339),
		})
	}
	return true, nil
}

func (s *Server) reportPlaybackHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)

	q := r.Form
	mediaID := q.Get("mediaId")
	mediaType := q.Get("mediaType")
	state := q.Get("state")
	if mediaID == "" ||
		(mediaType != "song" && mediaType != "podcast") ||
		!playbackStates[state] {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		return
	}
	posMS, err := strconv.ParseInt(q.Get("positionMs"), 10, 64)
	if err != nil || posMS < 0 {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		return
	}
	rate := 1.0
	if rs := q.Get("playbackRate"); rs != "" {
		rate, err = strconv.ParseFloat(rs, 64)
		if err != nil || math.IsNaN(rate) || math.IsInf(rate, 0) || rate < 0.1 || rate > 8 {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
			return
		}
	}
	noScrobble, hasIgnore := false, false
	if v := q.Get("ignoreScrobble"); v != "" {
		hasIgnore = true
		noScrobble, err = strconv.ParseBool(v)
		if err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
			return
		}
	}

	var durationMS int64
	switch mediaType {
	case "song":
		m, err := s.store.Tracks.GetTrack(ctx, user.ID, mediaID)
		if err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
		if m == nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
			return
		}
		if m.Duration > 0 {
			durationMS = int64(m.Duration * 1000)
		}
	default:
		ep, err := s.store.Extras.GetEpisode(ctx, mediaID)
		if err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
		if ep == nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
			return
		}
		if ep.Duration > 0 {
			durationMS = int64(ep.Duration * 1000)
		}
	}

	sess := s.playback.Report(user.ID, mediaID, mediaType, state, posMS, rate, noScrobble, hasIgnore, durationMS)

	if mediaType == "song" {
		s.notifyDiscordTrackPlaybackAsync(user.ID, mediaID, posMS, state == playbackStatePlaying || state == playbackStateStarting)
	}

	if state == playbackStateStopped && mediaType == "song" && sess.shouldScrobble() {
		if _, err := s.scrobbleTrack(ctx, user, mediaID, time.Now()); err != nil {
			s.log.Debug("reportPlayback: scrobble failed", "err", err, "id", mediaID)
		}
	}

	s.respondOK(w, r)
}

func (s *Server) enqueueOutboxForUser(ctx context.Context, userID string, rows []db.OutboxRow) {
	lb, err := s.store.Integrations.GetListenBrainzLink(ctx, userID)
	if err != nil {
		s.log.Warn("scrobble: get listenbrainz link", "err", err)
	}
	if lb == nil {
		hasTargets, _ := s.store.ScrobbleTargets.HasEnabledForUser(ctx, userID)
		if !hasTargets {
			return
		}
	}
	out := make([]db.OutboxRow, 0, len(rows))
	for _, r := range rows {
		out = append(out, db.OutboxRow{
			UserID:    r.UserID,
			TrackID:   r.TrackID,
			Service:   db.OutboxServiceListenBrainz,
			Kind:      r.Kind,
			EventTime: r.EventTime,
		})
	}
	if len(out) > 0 {
		if err := s.store.Integrations.EnqueueOutbox(ctx, out); err != nil {
			s.log.Warn("scrobble: enqueue outbox", "err", err)
		}
	}
}

func (s *Server) enqueueTrackLove(ctx context.Context, userID, trackID, kind string) {
	link, err := s.store.Integrations.GetListenBrainzLink(ctx, userID)
	if err != nil {
		s.log.Warn("star: get listenbrainz link", "err", err)
		return
	}
	if link == nil {
		hasTargets, _ := s.store.ScrobbleTargets.HasEnabledForUser(ctx, userID)
		if !hasTargets {
			return
		}
	}
	row := db.OutboxRow{
		UserID:    userID,
		TrackID:   trackID,
		Service:   db.OutboxServiceListenBrainz,
		Kind:      kind,
		EventTime: time.Now(),
	}
	if err := s.store.Integrations.EnqueueOutbox(ctx, []db.OutboxRow{row}); err != nil {
		s.log.Warn("star: enqueue outbox", "err", err)
	}
}
