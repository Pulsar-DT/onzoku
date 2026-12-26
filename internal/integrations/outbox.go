package integrations

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/pulsar-dt/onzoku/internal/db"
)

// Outbox worker: one goroutine, 10 s tick, sequential.

const (
	WorkerTick       = 10 * time.Second
	WorkerClaimCap   = 500
	OutboxMaxBatch   = 50
	outboxAckTimeout = 5 * time.Second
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
	repo             *db.IntegrationsRepo
	targets          *db.ScrobbleTargetsRepo
	listenBz         *ListenBrainzClient
	resolve          TrackResolver
	log              *slog.Logger
	tick             time.Duration
	allowPrivateURLs bool
	lbBackoffUntil   time.Time
	targetBackoff    map[string]time.Time
}

func NewOutboxWorker(repo *db.IntegrationsRepo, listenBz *ListenBrainzClient, resolve TrackResolver, log *slog.Logger) *OutboxWorker {
	return &OutboxWorker{
		repo:          repo,
		listenBz:      listenBz,
		resolve:       resolve,
		log:           log,
		tick:          WorkerTick,
		targetBackoff: make(map[string]time.Time),
	}
}

// SetScrobbleTargets enables multi-target ListenBrainz-compatible scrobble fan-out
// and per-target retry delivery using the provided ScrobbleTargetsRepo.
func (w *OutboxWorker) SetScrobbleTargets(targets *db.ScrobbleTargetsRepo) {
	w.targets = targets
}

// SetAllowPrivateTargets controls whether custom scrobble targets may resolve to
// private/loopback/link-local addresses (disabled by default for SSRF protection).
func (w *OutboxWorker) SetAllowPrivateTargets(allow bool) {
	w.allowPrivateURLs = allow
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
		if k.service == db.OutboxServiceListenBrainz && now.Before(w.lbBackoffUntil) {
			continue
		}
		if targetID, ok := db.ParseOutboxTargetService(k.service); ok {
			if until, exists := w.targetBackoff[targetID]; exists && now.Before(until) {
				continue
			}
		}
		w.flushGroup(ctx, now, k.userID, k.service, groups[k])
	}
}

func (w *OutboxWorker) flushGroup(ctx context.Context, now time.Time, userID, service string, rows []db.OutboxRow) {
	for start := 0; start < len(rows); start += OutboxMaxBatch {
		batch := rows[start:min(start+OutboxMaxBatch, len(rows))]
		switch service {
		case db.OutboxServiceListenBrainz:
			if delay := w.flushListenBrainz(ctx, now, userID, batch); delay > 0 {
				w.lbBackoffUntil = now.Add(delay)
				return
			}
		default:
			if targetID, ok := db.ParseOutboxTargetService(service); ok {
				if delay := w.flushCustomTarget(ctx, now, userID, targetID, batch); delay > 0 {
					if w.targetBackoff == nil {
						w.targetBackoff = make(map[string]time.Time)
					}
					w.targetBackoff[targetID] = now.Add(delay)
					return
				}
				continue
			}
			_ = w.markDone(ctx, idsOf(batch))
		}
	}
}

func (w *OutboxWorker) markDone(ctx context.Context, ids []int64) error {
	if len(ids) == 0 {
		return nil
	}
	ackCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), outboxAckTimeout)
	defer cancel()
	return w.repo.OutboxDone(ackCtx, ids)
}

func lbRateLimitDelay(err error) (time.Duration, bool) {
	var rl *LBRateLimitError
	if !errors.As(err, &rl) {
		return 0, false
	}
	if rl.RetryAfter > 0 {
		return rl.RetryAfter, true
	}
	return OutboxBackoff[0], true
}

func (w *OutboxWorker) flushListenBrainz(ctx context.Context, now time.Time, userID string, batch []db.OutboxRow) time.Duration {
	// Fan out first-attempt rows to any enabled custom ListenBrainz-compatible targets for this user.
	// Failed custom target deliveries are enqueued as independent "lbt:<targetID>" retry rows so
	// partial failures never cause duplicate deliveries on other targets or legacy ListenBrainz.
	if w.targets != nil {
		var firstAttempt []db.OutboxRow
		for _, r := range batch {
			if r.Attempts == 0 {
				firstAttempt = append(firstAttempt, r)
			}
		}
		if len(firstAttempt) > 0 {
			w.fanOutCustomTargets(ctx, now, userID, firstAttempt)
		}
	}

	link, err := w.repo.GetListenBrainzLink(ctx, userID)
	if err != nil {
		w.log.Warn("outbox: listenbrainz link", "err", err)
		w.retry(ctx, batch)
		return 0
	}
	if link == nil {
		_ = w.markDone(ctx, idsOf(batch))
		return 0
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
			_ = w.markDone(ctx, idsOf([]db.OutboxRow{r}))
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
				if delay, limited := lbRateLimitDelay(err); limited {
					w.retryAt(ctx, []db.OutboxRow{r}, now.Add(delay))
					return delay
				}
				w.retry(ctx, []db.OutboxRow{r})
			} else if err := w.markDone(ctx, idsOf([]db.OutboxRow{r})); err != nil {
				w.log.Warn("outbox: listenbrainz done", "err", err)
			}
		case db.OutboxKindLove, db.OutboxKindUnlove:
			if meta.RecordingMBID == "" {
				_ = w.markDone(ctx, idsOf([]db.OutboxRow{r}))
				continue
			}
			score := 1
			if r.Kind == db.OutboxKindUnlove {
				score = 0
			}
			if err := w.listenBz.SubmitFeedback(ctx, link.Token, meta.RecordingMBID, score); err != nil {
				w.log.Warn("outbox: listenbrainz feedback failed", "err", err, "attempts", r.Attempts+1)
				if delay, limited := lbRateLimitDelay(err); limited {
					w.retryAt(ctx, []db.OutboxRow{r}, now.Add(delay))
					return delay
				}
				w.retry(ctx, []db.OutboxRow{r})
			} else if err := w.markDone(ctx, idsOf([]db.OutboxRow{r})); err != nil {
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
		return 0
	}
	if err := w.listenBz.SubmitListens(ctx, link.Token, listens); err != nil {
		w.log.Warn("outbox: listenbrainz submit failed", "err", err, "count", len(rowsForListen))
		if delay, limited := lbRateLimitDelay(err); limited {
			w.retryAt(ctx, rowsForListen, now.Add(delay))
			return delay
		}
		w.retry(ctx, rowsForListen)
		return 0
	}
	if err := w.markDone(ctx, idsOf(rowsForListen)); err != nil {
		w.log.Warn("outbox: listenbrainz done", "err", err)
	}
	return 0
}

func (w *OutboxWorker) retryAt(ctx context.Context, rows []db.OutboxRow, nextAttempt time.Time) {
	if len(rows) == 0 {
		return
	}
	var dropIDs []int64
	var retryIDs []int64
	for _, r := range rows {
		if r.Attempts+1 >= db.OutboxMaxAttempts {
			dropIDs = append(dropIDs, r.ID)
			continue
		}
		retryIDs = append(retryIDs, r.ID)
	}
	if len(dropIDs) > 0 {
		if err := w.markDone(ctx, dropIDs); err != nil {
			w.log.Warn("outbox: drop", "err", err)
		} else {
			w.log.Info("outbox: dropped after max attempts", "count", len(dropIDs))
		}
	}
	if len(retryIDs) > 0 {
		ackCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), outboxAckTimeout)
		defer cancel()
		if err := w.repo.OutboxRetry(ackCtx, retryIDs, nextAttempt); err != nil {
			w.log.Warn("outbox: retry", "err", err)
		}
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

func (w *OutboxWorker) fanOutCustomTargets(ctx context.Context, now time.Time, userID string, rows []db.OutboxRow) {
	targets, err := w.targets.ListEnabledByUser(ctx, userID)
	if err != nil {
		w.log.Warn("outbox: list custom scrobble targets failed", "user", userID, "err", err)
		return
	}
	if len(targets) == 0 {
		return
	}

	type resolvedRow struct {
		row  db.OutboxRow
		meta TrackMeta
	}
	resolved := make([]resolvedRow, 0, len(rows))
	for _, r := range rows {
		meta, ok, err := w.resolve(ctx, userID, r.TrackID)
		if err != nil {
			w.log.Warn("outbox: custom target resolve track failed", "track", r.TrackID, "err", err)
			for _, t := range targets {
				if targetAcceptsKind(t, r.Kind) {
					w.enqueueTargetRetry(ctx, r, t.ID, 1, now.Add(OutboxBackoff[0]))
				}
			}
			continue
		}
		if !ok {
			continue
		}
		resolved = append(resolved, resolvedRow{row: r, meta: meta})
	}
	if len(resolved) == 0 {
		return
	}

	for _, t := range targets {
		if until, exists := w.targetBackoff[t.ID]; exists && now.Before(until) {
			for _, rr := range resolved {
				if targetAcceptsKind(t, rr.row.Kind) {
					w.enqueueTargetRetry(ctx, rr.row, t.ID, 1, until)
				}
			}
			continue
		}

		client, token, err := w.clientForTarget(t)
		if err != nil {
			w.log.Warn("outbox: custom target init failed", "target", t.ID, "name", t.Name, "err", err)
			continue
		}

		var listens []Listen
		var rowsForListen []db.OutboxRow
		rateLimited := false
		for _, rr := range resolved {
			r := rr.row
			meta := rr.meta
			if !targetAcceptsKind(t, r.Kind) {
				continue
			}
			if rateLimited {
				w.enqueueTargetRetry(ctx, r, t.ID, 1, w.targetBackoff[t.ID])
				continue
			}
			switch r.Kind {
			case db.OutboxKindNowPlaying:
				if err := client.SubmitPlayingNow(ctx, token, listenFromMeta(0, meta)); err != nil {
					w.log.Warn("outbox: custom target nowplaying failed", "target", t.ID, "err", err)
					if delay, limited := lbRateLimitDelay(err); limited {
						w.setTargetBackoff(t.ID, now.Add(delay))
						w.enqueueTargetRetry(ctx, r, t.ID, 1, now.Add(delay))
						rateLimited = true
					} else {
						w.enqueueTargetRetry(ctx, r, t.ID, 1, now.Add(OutboxBackoff[0]))
					}
				}
			case db.OutboxKindLove, db.OutboxKindUnlove:
				if meta.RecordingMBID == "" {
					continue
				}
				score := 1
				if r.Kind == db.OutboxKindUnlove {
					score = 0
				}
				if err := client.SubmitFeedback(ctx, token, meta.RecordingMBID, score); err != nil {
					if errors.Is(err, ErrLBFeedbackUnsupported) {
						w.log.Debug("outbox: custom target does not support feedback, skipping", "target", t.ID)
						continue
					}
					w.log.Warn("outbox: custom target feedback failed", "target", t.ID, "err", err)
					if delay, limited := lbRateLimitDelay(err); limited {
						w.setTargetBackoff(t.ID, now.Add(delay))
						w.enqueueTargetRetry(ctx, r, t.ID, 1, now.Add(delay))
						rateLimited = true
					} else {
						w.enqueueTargetRetry(ctx, r, t.ID, 1, now.Add(OutboxBackoff[0]))
					}
				}
			default:
				listens = append(listens, listenFromMeta(r.EventTime.Unix(), meta))
				rowsForListen = append(rowsForListen, r)
			}
		}

		if len(listens) == 0 {
			continue
		}
		if rateLimited {
			for _, r := range rowsForListen {
				w.enqueueTargetRetry(ctx, r, t.ID, 1, w.targetBackoff[t.ID])
			}
			continue
		}
		if err := client.SubmitListens(ctx, token, listens); err != nil {
			w.log.Warn("outbox: custom target submit failed", "target", t.ID, "err", err, "count", len(rowsForListen))
			nextAt := now.Add(OutboxBackoff[0])
			if delay, limited := lbRateLimitDelay(err); limited {
				nextAt = now.Add(delay)
				w.setTargetBackoff(t.ID, nextAt)
			}
			for _, r := range rowsForListen {
				w.enqueueTargetRetry(ctx, r, t.ID, 1, nextAt)
			}
		}
	}
}

func (w *OutboxWorker) flushCustomTarget(ctx context.Context, now time.Time, userID, targetID string, batch []db.OutboxRow) time.Duration {
	if w.targets == nil {
		_ = w.markDone(ctx, idsOf(batch))
		return 0
	}
	target, err := w.targets.GetByID(ctx, targetID)
	if err != nil {
		w.log.Warn("outbox: get custom target failed", "target", targetID, "err", err)
		w.retry(ctx, batch)
		return 0
	}
	if target == nil || !target.Enabled || target.UserID != userID {
		_ = w.markDone(ctx, idsOf(batch))
		return 0
	}
	client, token, err := w.clientForTarget(target)
	if err != nil {
		w.log.Warn("outbox: custom target init failed, dropping batch", "target", targetID, "err", err)
		_ = w.markDone(ctx, idsOf(batch))
		return 0
	}

	var listens []Listen
	var rowsForListen []db.OutboxRow
	for _, r := range batch {
		if !targetAcceptsKind(target, r.Kind) {
			_ = w.markDone(ctx, idsOf([]db.OutboxRow{r}))
			continue
		}
		meta, ok, err := w.resolve(ctx, userID, r.TrackID)
		if err != nil {
			w.log.Warn("outbox: custom target resolve track failed", "target", targetID, "track", r.TrackID, "err", err)
			w.retry(ctx, []db.OutboxRow{r})
			continue
		}
		if !ok {
			_ = w.markDone(ctx, idsOf([]db.OutboxRow{r}))
			continue
		}
		switch r.Kind {
		case db.OutboxKindNowPlaying:
			if err := client.SubmitPlayingNow(ctx, token, listenFromMeta(0, meta)); err != nil {
				w.log.Warn("outbox: custom target nowplaying failed", "target", targetID, "err", err, "attempts", r.Attempts+1)
				if delay, limited := lbRateLimitDelay(err); limited {
					w.retryAt(ctx, []db.OutboxRow{r}, now.Add(delay))
					return delay
				}
				w.retry(ctx, []db.OutboxRow{r})
			} else if err := w.markDone(ctx, idsOf([]db.OutboxRow{r})); err != nil {
				w.log.Warn("outbox: custom target done", "err", err)
			}
		case db.OutboxKindLove, db.OutboxKindUnlove:
			if meta.RecordingMBID == "" {
				_ = w.markDone(ctx, idsOf([]db.OutboxRow{r}))
				continue
			}
			score := 1
			if r.Kind == db.OutboxKindUnlove {
				score = 0
			}
			if err := client.SubmitFeedback(ctx, token, meta.RecordingMBID, score); err != nil {
				if errors.Is(err, ErrLBFeedbackUnsupported) {
					w.log.Debug("outbox: custom target does not support feedback, dropping", "target", targetID)
					_ = w.markDone(ctx, idsOf([]db.OutboxRow{r}))
					continue
				}
				w.log.Warn("outbox: custom target feedback failed", "target", targetID, "err", err, "attempts", r.Attempts+1)
				if delay, limited := lbRateLimitDelay(err); limited {
					w.retryAt(ctx, []db.OutboxRow{r}, now.Add(delay))
					return delay
				}
				w.retry(ctx, []db.OutboxRow{r})
			} else if err := w.markDone(ctx, idsOf([]db.OutboxRow{r})); err != nil {
				w.log.Warn("outbox: custom target done", "err", err)
			}
		default:
			listens = append(listens, listenFromMeta(r.EventTime.Unix(), meta))
			rowsForListen = append(rowsForListen, r)
		}
	}
	if len(listens) == 0 {
		return 0
	}
	if err := client.SubmitListens(ctx, token, listens); err != nil {
		w.log.Warn("outbox: custom target submit failed", "target", targetID, "err", err, "count", len(rowsForListen))
		if delay, limited := lbRateLimitDelay(err); limited {
			w.retryAt(ctx, rowsForListen, now.Add(delay))
			return delay
		}
		w.retry(ctx, rowsForListen)
		return 0
	}
	if err := w.markDone(ctx, idsOf(rowsForListen)); err != nil {
		w.log.Warn("outbox: custom target done", "err", err)
	}
	return 0
}

func (w *OutboxWorker) clientForTarget(t *db.ScrobbleTarget) (*ListenBrainzClient, string, error) {
	normalized, err := ValidateScrobbleTargetURL(t.BaseURL, w.allowPrivateURLs)
	if err != nil {
		return nil, "", err
	}
	token, err := DecryptScrobbleToken(t.Token)
	if err != nil {
		return nil, "", err
	}
	httpClient := NewScrobbleTargetHTTPClient(lbHTTPTimeout, w.allowPrivateURLs)
	return NewListenBrainzClientWithHTTP(normalized, httpClient), token, nil
}

func (w *OutboxWorker) setTargetBackoff(targetID string, until time.Time) {
	if w.targetBackoff == nil {
		w.targetBackoff = make(map[string]time.Time)
	}
	w.targetBackoff[targetID] = until
}

func (w *OutboxWorker) enqueueTargetRetry(ctx context.Context, row db.OutboxRow, targetID string, attempts int, nextAt time.Time) {
	if w.targets == nil || attempts >= db.OutboxMaxAttempts {
		return
	}
	ackCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), outboxAckTimeout)
	defer cancel()
	if err := w.targets.EnqueueTargetOutboxRetry(ackCtx, row, targetID, attempts, nextAt); err != nil {
		w.log.Warn("outbox: enqueue custom target retry failed", "target", targetID, "err", err)
	}
}

func targetAcceptsKind(t *db.ScrobbleTarget, kind string) bool {
	if t == nil || !t.Enabled {
		return false
	}
	switch kind {
	case db.OutboxKindNowPlaying:
		return t.NowPlayingEnabled
	case db.OutboxKindLove, db.OutboxKindUnlove:
		return t.LoveEnabled
	default:
		return t.ScrobbleEnabled
	}
}

func listenFromMeta(listenedAt int64, meta TrackMeta) Listen {
	return Listen{
		ListenedAt:    listenedAt,
		Artist:        meta.Artist,
		Track:         meta.Track,
		Album:         meta.Album,
		DurationMS:    meta.Duration * 1000,
		RecordingMBID: meta.RecordingMBID,
		ReleaseMBID:   meta.ReleaseMBID,
		ArtistMBIDs:   meta.ArtistMBIDs,
		ISRC:          meta.ISRC,
	}
}

func idsOf(rows []db.OutboxRow) []int64 {
	ids := make([]int64, len(rows))
	for i, r := range rows {
		ids[i] = r.ID
	}
	return ids
}
