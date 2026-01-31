package server

import (
	"database/sql"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/ctag07/Lyra/internal/db"
	"github.com/ctag07/Lyra/internal/subsonic"
)

func (s *Server) starHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)

	q := r.Form

	ids := q["id"]
	for _, id := range ids {
		isTrack, err := s.store.Tracks.IsTrackID(ctx, id)
		if err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
			return
		}
		if isTrack {
			var stats *db.TrackStatsModel
			stats, err = s.store.Interactions.GetTrackStats(ctx, user.ID, id)
			if err != nil {
				s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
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
		} else {
			var isAlbum bool
			isAlbum, err = s.store.Albums.IsAlbumID(ctx, id)
			if err != nil {
				s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
				return
			}
			if isAlbum {
				var stats *db.AlbumStatsModel
				stats, err = s.store.Interactions.GetAlbumStats(ctx, user.ID, id)
				if err != nil {
					s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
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
				var isArtist bool
				isArtist, err = s.store.Artists.IsArtistID(ctx, id)
				if err != nil {
					s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
					return
				}
				if isArtist {
					var stats *db.ArtistStatsModel
					stats, err = s.store.Interactions.GetArtistStats(ctx, user.ID, id)
					if err != nil {
						s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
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
					// ID doesn't correspond to track, album, or artist.
					s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
				}
			}
		}
	}

	albumIds := q["albumId"]
	for _, albumId := range albumIds {
		stats, err := s.store.Interactions.GetAlbumStats(ctx, user.ID, albumId)
		if err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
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
		stats, err := s.store.Interactions.GetArtistStats(ctx, user.ID, artistId)
		if err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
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
		isTrack, err := s.store.Tracks.IsTrackID(ctx, id)
		if err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
			return
		}
		if isTrack {
			var stats *db.TrackStatsModel
			stats, err = s.store.Interactions.GetTrackStats(ctx, user.ID, id)
			if err != nil {
				s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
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
			}
		} else {
			var isAlbum bool
			isAlbum, err = s.store.Albums.IsAlbumID(ctx, id)
			if err != nil {
				s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
				return
			}
			if isAlbum {
				var stats *db.AlbumStatsModel
				stats, err = s.store.Interactions.GetAlbumStats(ctx, user.ID, id)
				if err != nil {
					s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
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
				var isArtist bool
				isArtist, err = s.store.Artists.IsArtistID(ctx, id)
				if err != nil {
					s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
					return
				}
				if isArtist {
					var stats *db.ArtistStatsModel
					stats, err = s.store.Interactions.GetArtistStats(ctx, user.ID, id)
					if err != nil {
						s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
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
					// ID doesn't correspond to track, album, or artist.
					s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
					return
				}
			}
		}
	}

	// Process album IDs
	albumIds := q["albumId"]
	for _, albumId := range albumIds {
		stats, err := s.store.Interactions.GetAlbumStats(ctx, user.ID, albumId)
		if err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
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

	// Process artist IDs
	artistIds := q["artistId"]
	for _, artistId := range artistIds {
		stats, err := s.store.Interactions.GetArtistStats(ctx, user.ID, artistId)
		if err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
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

	isTrack, err := s.store.Tracks.IsTrackID(ctx, id)
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
		return
	}
	if isTrack {
		var stats *db.TrackStatsModel
		stats, err = s.store.Interactions.GetTrackStats(ctx, user.ID, id)
		if err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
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
		var isAlbum bool
		isAlbum, err = s.store.Albums.IsAlbumID(ctx, id)
		if err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
			return
		}

		if isAlbum {
			var stats *db.AlbumStatsModel
			stats, err = s.store.Interactions.GetAlbumStats(ctx, user.ID, id)
			if err != nil {
				s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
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
			var isArtist bool
			isArtist, err = s.store.Artists.IsArtistID(ctx, id)
			if err != nil {
				s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
				return
			}

			if isArtist {
				var stats *db.ArtistStatsModel
				stats, err = s.store.Interactions.GetArtistStats(ctx, user.ID, id)
				if err != nil {
					s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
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
				// ID doesn't correspond to track, album, or artist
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

	isSubmission := true
	if submissionStr != "" {
		submission, err := strconv.ParseBool(submissionStr)
		if err == nil {
			isSubmission = submission
		}
	}

	if !isSubmission {
		s.respondOK(w, r)
		return
	}

	for i, id := range ids {
		var submissionTime int64
		if i < len(times) && times[i] != "" {
			timeVal, err := strconv.ParseInt(times[i], 10, 64)
			if err != nil {
				continue
			}
			submissionTime = timeVal
		} else {
			// Time is optional. If none is provided, we assume it just happened.
			submissionTime = time.Now().UnixMilli()
		}

		if err := s.store.Interactions.AddScrobble(ctx, user.ID, id); err != nil {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
			return
		}

		stats, err := s.store.Interactions.GetTrackStats(ctx, user.ID, id)
		if err != nil {
			continue
		}

		if stats == nil {
			stats = &db.TrackStatsModel{
				PlayCount: 1,
				PlayDate:  db.NullTimePtr(time.UnixMilli(submissionTime)),
				Rating:    0,
				Starred:   false,
			}
		} else {
			stats.PlayCount++
			stats.PlayDate = db.NullTimePtr(time.UnixMilli(submissionTime))
		}

		if err = s.store.Interactions.SetTrackStats(ctx, user.ID, id, stats); err != nil {
			continue
		}
		s.cache.Metadata.Delete(fmt.Sprintf("track:%s:%s", user.ID, id))
	}

	s.respondOK(w, r)
}
