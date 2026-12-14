package server

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/rapidfuge/onzoku/internal/db"
	"github.com/rapidfuge/onzoku/internal/subsonic"
	"github.com/rapidfuge/onzoku/internal/types"
)

func (s *Server) starHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)

	q := r.Form

	ids := q["id"]
	for _, id := range ids {
		track, err := s.store.Tracks.GetTrack(ctx, user.ID, id)
		if err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
		if track != nil {
			var stats *db.TrackStatsModel
			stats, err = s.store.Interactions.GetTrackStats(ctx, user.ID, id)
			if err != nil {
				s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
				return
			}

			if stats == nil {
				stats = &db.TrackStatsModel{
					PlayCount: 0,
					Rating:    0,
					Starred:   true,
					StarredAt: db.NullTimePtr(time.Now()),
				}
			} else {
				stats.Starred = true
				stats.StarredAt = db.NullTimePtr(time.Now())
			}

			if err = s.store.Interactions.SetTrackStats(ctx, user.ID, id, stats); err != nil {
				s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
				return
			}
			s.cache.Metadata.Delete(fmt.Sprintf("track:%s:%s", user.ID, id))
			s.enqueueTrackLove(ctx, user.ID, id, db.OutboxKindLove)
		} else {
			album, err := s.store.Albums.GetAlbum(ctx, user.ID, id)
			if err != nil {
				s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
				return
			}
			if album != nil {
				var stats *db.AlbumStatsModel
				stats, err = s.store.Interactions.GetAlbumStats(ctx, user.ID, id)
				if err != nil {
					s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
					return
				}

				if stats == nil {
					stats = &db.AlbumStatsModel{
						Starred:   true,
						StarredAt: db.NullTimePtr(time.Now()),
					}
				} else {
					stats.Starred = true
					stats.StarredAt = db.NullTimePtr(time.Now())
				}

				if err = s.store.Interactions.SetAlbumStats(ctx, user.ID, id, stats); err != nil {
					s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
					return
				}
				s.cache.Metadata.Delete(fmt.Sprintf("album:%s:%s", user.ID, id))
			} else {
				artist, err := s.store.Artists.GetArtist(ctx, user.ID, id)
				if err != nil {
					s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
					return
				}
				if artist != nil {
					var stats *db.ArtistStatsModel
					stats, err = s.store.Interactions.GetArtistStats(ctx, user.ID, id)
					if err != nil {
						s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
						return
					}

					if stats == nil {
						stats = &db.ArtistStatsModel{
							Starred:   true,
							StarredAt: db.NullTimePtr(time.Now()),
						}
					} else {
						stats.Starred = true
						stats.StarredAt = db.NullTimePtr(time.Now())
					}

					if err = s.store.Interactions.SetArtistStats(ctx, user.ID, id, stats); err != nil {
						s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
						return
					}
					s.cache.Metadata.Delete(fmt.Sprintf("artist:%s:%s", user.ID, id))
				} else {
					s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
					return
				}
			}
		}
	}

	albumIds := q["albumId"]
	for _, albumId := range albumIds {
		album, err := s.store.Albums.GetAlbum(ctx, user.ID, albumId)
		if err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
		if album == nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
			return
		}
		stats, err := s.store.Interactions.GetAlbumStats(ctx, user.ID, albumId)
		if err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}

		if stats == nil {
			stats = &db.AlbumStatsModel{
				Rating:    0,
				Starred:   true,
				StarredAt: db.NullTimePtr(time.Now()),
			}
		} else {
			stats.Starred = true
			stats.StarredAt = db.NullTimePtr(time.Now())
		}

		if err = s.store.Interactions.SetAlbumStats(ctx, user.ID, albumId, stats); err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
		s.cache.Metadata.Delete(fmt.Sprintf("album:%s:%s", user.ID, albumId))
	}

	artistIds := q["artistId"]
	for _, artistId := range artistIds {
		artist, err := s.store.Artists.GetArtist(ctx, user.ID, artistId)
		if err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
		if artist == nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
			return
		}
		stats, err := s.store.Interactions.GetArtistStats(ctx, user.ID, artistId)
		if err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}

		if stats == nil {
			stats = &db.ArtistStatsModel{
				Rating:    0,
				Starred:   true,
				StarredAt: db.NullTimePtr(time.Now()),
			}
		} else {
			stats.Starred = true
			stats.StarredAt = db.NullTimePtr(time.Now())
		}

		if err = s.store.Interactions.SetArtistStats(ctx, user.ID, artistId, stats); err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
		s.cache.Metadata.Delete(fmt.Sprintf("artist:%s:%s", user.ID, artistId))
	}

	s.respondOK(w, r)
}

func (s *Server) unstarHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)

	q := r.Form

	ids := q["id"]
	for _, id := range ids {
		track, err := s.store.Tracks.GetTrack(ctx, user.ID, id)
		if err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
		if track != nil {
			var stats *db.TrackStatsModel
			stats, err = s.store.Interactions.GetTrackStats(ctx, user.ID, id)
			if err != nil {
				s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
				return
			}

			if stats != nil {
				stats.Starred = false
				stats.StarredAt = sql.NullTime{}

				if err = s.store.Interactions.SetTrackStats(ctx, user.ID, id, stats); err != nil {
					s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
					return
				}
				s.cache.Metadata.Delete(fmt.Sprintf("track:%s:%s", user.ID, id))
				s.enqueueTrackLove(ctx, user.ID, id, db.OutboxKindUnlove)
			}
		} else {
			album, err := s.store.Albums.GetAlbum(ctx, user.ID, id)
			if err != nil {
				s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
				return
			}
			if album != nil {
				var stats *db.AlbumStatsModel
				stats, err = s.store.Interactions.GetAlbumStats(ctx, user.ID, id)
				if err != nil {
					s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
					return
				}

				if stats != nil {
					stats.Starred = false
					stats.StarredAt = sql.NullTime{}

					if err = s.store.Interactions.SetAlbumStats(ctx, user.ID, id, stats); err != nil {
						s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
						return
					}
					s.cache.Metadata.Delete(fmt.Sprintf("album:%s:%s", user.ID, id))
				}
			} else {
				artist, err := s.store.Artists.GetArtist(ctx, user.ID, id)
				if err != nil {
					s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
					return
				}
				if artist != nil {
					var stats *db.ArtistStatsModel
					stats, err = s.store.Interactions.GetArtistStats(ctx, user.ID, id)
					if err != nil {
						s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
						return
					}

					if stats != nil {
						stats.Starred = false
						stats.StarredAt = sql.NullTime{}
						if err = s.store.Interactions.SetArtistStats(ctx, user.ID, id, stats); err != nil {
							s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
							return
						}
						s.cache.Metadata.Delete(fmt.Sprintf("artist:%s:%s", user.ID, id))
					}
				} else {
					s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
					return
				}
			}
		}
	}

	albumIds := q["albumId"]
	for _, albumId := range albumIds {
		album, err := s.store.Albums.GetAlbum(ctx, user.ID, albumId)
		if err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
		if album == nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
			return
		}
		stats, err := s.store.Interactions.GetAlbumStats(ctx, user.ID, albumId)
		if err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}

		if stats != nil {
			stats.Starred = false
			stats.StarredAt = sql.NullTime{}

			if err := s.store.Interactions.SetAlbumStats(ctx, user.ID, albumId, stats); err != nil {
				s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
				return
			}
			s.cache.Metadata.Delete(fmt.Sprintf("album:%s:%s", user.ID, albumId))
		}
	}

	artistIds := q["artistId"]
	for _, artistId := range artistIds {
		artist, err := s.store.Artists.GetArtist(ctx, user.ID, artistId)
		if err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
		if artist == nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
			return
		}
		stats, err := s.store.Interactions.GetArtistStats(ctx, user.ID, artistId)
		if err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}

		if stats != nil {
			stats.Starred = false
			stats.StarredAt = sql.NullTime{}

			if err := s.store.Interactions.SetArtistStats(ctx, user.ID, artistId, stats); err != nil {
				s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
				return
			}
			s.cache.Metadata.Delete(fmt.Sprintf("artist:%s:%s", user.ID, artistId))
		}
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
		var stats *db.TrackStatsModel
		stats, err = s.store.Interactions.GetTrackStats(ctx, user.ID, id)
		if err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}

		if stats == nil {
			stats = &db.TrackStatsModel{
				PlayCount: 0,
				Rating:    rating,
				Starred:   false,
			}
		} else {
			stats.Rating = rating
		}

		if err = s.store.Interactions.SetTrackStats(ctx, user.ID, id, stats); err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}
		s.cache.Metadata.Delete(fmt.Sprintf("track:%s:%s", user.ID, id))
	} else {
		album, err := s.store.Albums.GetAlbum(ctx, user.ID, id)
		if err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}

		if album != nil {
			var stats *db.AlbumStatsModel
			stats, err = s.store.Interactions.GetAlbumStats(ctx, user.ID, id)
			if err != nil {
				s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
				return
			}

			if stats == nil {
				stats = &db.AlbumStatsModel{
					Rating:  rating,
					Starred: false,
				}
			} else {
				stats.Rating = rating
			}

			if err = s.store.Interactions.SetAlbumStats(ctx, user.ID, id, stats); err != nil {
				s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
				return
			}
			s.cache.Metadata.Delete(fmt.Sprintf("album:%s:%s", user.ID, id))
		} else {
			artist, err := s.store.Artists.GetArtist(ctx, user.ID, id)
			if err != nil {
				s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
				return
			}

			if artist != nil {
				var stats *db.ArtistStatsModel
				stats, err = s.store.Interactions.GetArtistStats(ctx, user.ID, id)
				if err != nil {
					s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
					return
				}

				if stats == nil {
					stats = &db.ArtistStatsModel{
						Rating:  rating,
						Starred: false,
					}
				} else {
					stats.Rating = rating
				}

				if err = s.store.Interactions.SetArtistStats(ctx, user.ID, id, stats); err != nil {
					s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
					return
				}
				s.cache.Metadata.Delete(fmt.Sprintf("artist:%s:%s", user.ID, id))
			} else {
				s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
				return
			}
		}
	}

	s.respondOK(w, r)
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

	stats, err := s.store.Interactions.GetTrackStats(ctx, user.ID, id)
	if err != nil {
		return true, err
	}
	if stats == nil {
		stats = &db.TrackStatsModel{
			PlayCount: 1,
			PlayDate:  db.NullTimePtr(when),
			Rating:    0,
			Starred:   false,
		}
	} else {
		stats.PlayCount++
		stats.PlayDate = db.NullTimePtr(when)
	}
	if err = s.store.Interactions.SetTrackStats(ctx, user.ID, id, stats); err != nil {
		return true, err
	}
	s.cache.Metadata.Delete(fmt.Sprintf("track:%s:%s", user.ID, id))

	s.enqueueOutboxForUser(ctx, user.ID, []db.OutboxRow{{
		UserID:    user.ID,
		TrackID:   id,
		Kind:      db.OutboxKindScrobble,
		EventTime: when,
	}})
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
		if err != nil || rate <= 0 || rate > 8 {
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
		if m, _ := s.store.Tracks.GetTrack(ctx, user.ID, mediaID); m != nil && m.Duration > 0 {
			durationMS = int64(m.Duration * 1000)
		}
	default:
		if e, _ := s.store.Extras.GetEpisode(ctx, mediaID); e != nil && e.Duration > 0 {
			durationMS = int64(e.Duration * 1000)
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
		return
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
		return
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
