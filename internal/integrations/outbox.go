package integrations

import (
	"context"
	"log/slog"
	"time"

	"github.com/pulsar-dt/onzoku/internal/db"
)

// Outbox worker: one goroutine, 10 s tick, sequential.

const (
	WorkerTick     = 10 * time.Second
	WorkerClaimCap = 500
	OutboxMaxBatch = 50
)

// OutboxBackoff is the retry schedule (minutes) after failed attempts 1..OutboxMaxAttempts.
var OutboxBackoff = []time.Duration{
	1 * time.Minute,
	5 * time.Minute,
	25 * time.Minute,
	120 * time.Minute,
	600 * time.Minute,
}

type TrackResolver func(ctx context.Context, userID, trackID string) (TrackMeta, bool, error)

// TrackMeta is the metadata ListenBrainz accepts.
type TrackMeta struct {
	Track         string
	Artist        string
	Album         string
	Duration      int
	RecordingMBID string
	ReleaseMBID   string
	ArtistMBIDs   []string
	ISRC          string
}

// OutboxWorker drives the scrobble_outbox table.
type OutboxWorker struct {
	repo     *db.IntegrationsRepo
	listenBz *ListenBrainzClient
	resolve  TrackResolver
	log      *slog.Logger
	tick     time.Duration
}

func NewOutboxWorker(repo *db.IntegrationsRepo, listenBz *ListenBrainzClient, resolve TrackResolver, log *slog.Logger) *OutboxWorker {
	return &OutboxWorker{
		repo:     repo,
		listenBz: listenBz,
		resolve:  resolve,
		log:      log,
		tick:     WorkerTick,
	}
}

// Run blocks until ctx is done, ticking every w.tick.
func (w *OutboxWorker) Run(ctx context.Context) {
	t := time.NewTicker(w.tick)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			w.tickOnce(ctx)
		}
	}
}

func (w *OutboxWorker) tickOnce(ctx context.Context) {
	w.tickOnceAt(ctx, time.Now())
}

func (w *OutboxWorker) tickOnceAt(ctx context.Context, now time.Time) {
	rows, err := w.repo.ClaimOutbox(ctx, now, WorkerClaimCap)
	if err != nil {
		w.log.Warn("outbox: claim failed", "err", err)
		return
	}
	if len(rows) == 0 {
		return
	}

	type groupKey struct {
		userID  string
		service string
	}
	groups := map[groupKey][]db.OutboxRow{}
	var order []groupKey
	for _, r := range rows {
		k := groupKey{r.UserID, r.Service}
		if _, ok := groups[k]; !ok {
			order = append(order, k)
		}
		groups[k] = append(groups[k], r)
	}

	for _, k := range order {
		w.flushGroup(ctx, k.userID, k.service, groups[k])
	}
}

func (w *OutboxWorker) flushGroup(ctx context.Context, userID, service string, rows []db.OutboxRow) {
	for start := 0; start < len(rows); start += OutboxMaxBatch {
		batch := rows[start:min(start+OutboxMaxBatch, len(rows))]
		switch service {
		case db.OutboxServiceListenBrainz:
			w.flushListenBrainz(ctx, userID, batch)
		default:
			_ = w.repo.OutboxDone(ctx, idsOf(batch))
		}
	}
}

func (w *OutboxWorker) flushListenBrainz(ctx context.Context, userID string, batch []db.OutboxRow) {
	link, err := w.repo.GetListenBrainzLink(ctx, userID)
	if err != nil {
		w.log.Warn("outbox: listenbrainz link", "err", err)
		w.retry(ctx, batch)
		return
	}
	if link == nil {
		_ = w.repo.OutboxDone(ctx, idsOf(batch))
		return
	}

	var listens []Listen
	var rowsForListen []db.OutboxRow
	for _, r := range batch {
		meta, ok, err := w.resolve(ctx, userID, r.TrackID)
		if err != nil {
			w.log.Warn("outbox: listenbrainz resolve track failed", "track", r.TrackID, "err", err)
			w.retry(ctx, []db.OutboxRow{r})
			continue
		}
		if !ok {
			w.log.Info("outbox: listenbrainz track gone, dropping", "track", r.TrackID)
			_ = w.repo.OutboxDone(ctx, idsOf([]db.OutboxRow{r}))
			continue
		}
		switch r.Kind {
		case db.OutboxKindNowPlaying:
			if err := w.listenBz.SubmitPlayingNow(ctx, link.Token, Listen{
				Artist:        meta.Artist,
				Track:         meta.Track,
				Album:         meta.Album,
				DurationMS:    meta.Duration * 1000,
				RecordingMBID: meta.RecordingMBID,
				ReleaseMBID:   meta.ReleaseMBID,
				ArtistMBIDs:   meta.ArtistMBIDs,
				ISRC:          meta.ISRC,
			}); err != nil {
				w.log.Warn("outbox: listenbrainz nowplaying failed", "err", err, "attempts", r.Attempts+1)
				w.retry(ctx, []db.OutboxRow{r})
			} else if err := w.repo.OutboxDone(ctx, idsOf([]db.OutboxRow{r})); err != nil {
				w.log.Warn("outbox: listenbrainz done", "err", err)
			}
		case db.OutboxKindLove, db.OutboxKindUnlove:
			if meta.RecordingMBID == "" {
				_ = w.repo.OutboxDone(ctx, idsOf([]db.OutboxRow{r}))
				continue
			}
			score := 1
			if r.Kind == db.OutboxKindUnlove {
				score = 0
			}
			if err := w.listenBz.SubmitFeedback(ctx, link.Token, meta.RecordingMBID, score); err != nil {
				w.log.Warn("outbox: listenbrainz feedback failed", "err", err, "attempts", r.Attempts+1)
				w.retry(ctx, []db.OutboxRow{r})
			} else if err := w.repo.OutboxDone(ctx, idsOf([]db.OutboxRow{r})); err != nil {
				w.log.Warn("outbox: listenbrainz done", "err", err)
			}
		default:
			listens = append(listens, Listen{
				ListenedAt:    r.EventTime.Unix(),
				Artist:        meta.Artist,
				Track:         meta.Track,
				Album:         meta.Album,
				DurationMS:    meta.Duration * 1000,
				RecordingMBID: meta.RecordingMBID,
				ReleaseMBID:   meta.ReleaseMBID,
				ArtistMBIDs:   meta.ArtistMBIDs,
				ISRC:          meta.ISRC,
			})
			rowsForListen = append(rowsForListen, r)
		}
	}
	if len(listens) == 0 {
		return
	}
	if err := w.listenBz.SubmitListens(ctx, link.Token, listens); err != nil {
		w.log.Warn("outbox: listenbrainz submit failed", "err", err, "count", len(rowsForListen))
		w.retry(ctx, rowsForListen)
		return
	}
	if err := w.repo.OutboxDone(ctx, idsOf(rowsForListen)); err != nil {
		w.log.Warn("outbox: listenbrainz done", "err", err)
	}
}

func (w *OutboxWorker) retry(ctx context.Context, rows []db.OutboxRow) {
	if len(rows) == 0 {
		return
	}
	var dropIDs []int64
	byAttempts := map[int][]int64{}
	var attemptOrder []int
	for _, r := range rows {
		attempts := r.Attempts + 1
		if attempts >= db.OutboxMaxAttempts {
			dropIDs = append(dropIDs, r.ID)
			continue
		}
		if _, ok := byAttempts[attempts]; !ok {
			attemptOrder = append(attemptOrder, attempts)
		}
		byAttempts[attempts] = append(byAttempts[attempts], r.ID)
	}
	if len(dropIDs) > 0 {
		if err := w.repo.OutboxDone(ctx, dropIDs); err != nil {
			w.log.Warn("outbox: drop", "err", err)
		} else {
			w.log.Info("outbox: dropped after max attempts", "count", len(dropIDs))
		}
	}
	now := time.Now()
	for _, attempts := range attemptOrder {
		backoff := OutboxBackoff[min(attempts-1, len(OutboxBackoff)-1)]
		if err := w.repo.OutboxRetry(ctx, byAttempts[attempts], now.Add(backoff)); err != nil {
			w.log.Warn("outbox: retry", "err", err)
		}
	}
}

func idsOf(rows []db.OutboxRow) []int64 {
	ids := make([]int64, len(rows))
	for i, r := range rows {
		ids[i] = r.ID
	}
	return ids
}
