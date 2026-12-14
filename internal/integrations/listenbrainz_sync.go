package integrations

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/pulsar-dt/onzoku/internal/db"
)

const (
	SyncRunTimeout  = 15 * time.Minute
	lbFeedbackLimit = 100
)

// ListenBrainzSyncEngine pulls a linked user's ListenBrainz loved recordings (score=1) into local track stars.
type ListenBrainzSyncEngine struct {
	repo         *db.IntegrationsRepo
	tracks       *db.TrackRepo
	interactions *db.InteractionRepo
	lb           *ListenBrainzClient
	mirror       bool
	log          *slog.Logger

	mu       sync.Mutex
	inFlight map[string]bool
	bgCtx    context.Context
	wg       sync.WaitGroup
}

func NewListenBrainzSyncEngine(repo *db.IntegrationsRepo, tracks *db.TrackRepo, interactions *db.InteractionRepo,
	lb *ListenBrainzClient, mirror bool, log *slog.Logger) *ListenBrainzSyncEngine {
	return &ListenBrainzSyncEngine{
		repo:         repo,
		tracks:       tracks,
		interactions: interactions,
		lb:           lb,
		mirror:       mirror,
		log:          log,
		inFlight:     map[string]bool{},
		bgCtx:        context.Background(),
	}
}

func (e *ListenBrainzSyncEngine) SetContext(ctx context.Context) {
	if e == nil || ctx == nil {
		return
	}
	e.mu.Lock()
	e.bgCtx = ctx
	e.mu.Unlock()
}

func (e *ListenBrainzSyncEngine) baseCtxLocked() context.Context {
	if e.bgCtx != nil {
		return e.bgCtx
	}
	return context.Background()
}

func (e *ListenBrainzSyncEngine) Wait() {
	if e == nil {
		return
	}
	e.mu.Lock()
	e.mu.Unlock() //nolint:staticcheck // barrier: wait for in-flight wg.Add under mu before wg.Wait
	e.wg.Wait()
}

func (e *ListenBrainzSyncEngine) StartUserSync(ctx context.Context, userID string) {
	if e == nil || e.lb == nil {
		return
	}
	e.mu.Lock()
	baseCtx := e.baseCtxLocked()
	if e.inFlight[userID] || baseCtx.Err() != nil {
		e.mu.Unlock()
		return
	}
	e.inFlight[userID] = true
	e.wg.Add(1)
	e.mu.Unlock()
	go func() {
		defer e.wg.Done()
		defer func() {
			e.mu.Lock()
			delete(e.inFlight, userID)
			e.mu.Unlock()
		}()
		runCtx, cancel := context.WithTimeout(baseCtx, SyncRunTimeout)
		defer cancel()
		if _, err := e.SyncUser(runCtx, userID); err != nil {
			e.log.Warn("listenbrainz sync", "user", userID, "err", err)
		}
	}()
}

type SyncStats struct {
	Matched  int
	Starred  int
	Unlisted int
	Total    int
	Complete bool
}

func (e *ListenBrainzSyncEngine) SyncUser(ctx context.Context, userID string) (SyncStats, error) {
	var stats SyncStats
	if e == nil || e.lb == nil {
		return stats, nil
	}
	link, err := e.repo.GetListenBrainzLink(ctx, userID)
	if err != nil {
		return stats, err
	}
	if link == nil || link.Username == "" {
		return stats, nil
	}

	st, err := e.repo.GetListenBrainzSync(ctx, userID)
	if err != nil {
		return stats, err
	}
	if st == nil {
		st = &db.ListenBrainzSyncState{UserID: userID}
	}
	st.Syncing = true
	if err := e.repo.UpsertListenBrainzSync(ctx, st); err != nil {
		return stats, err
	}
	defer func() {
		st.Syncing = false
		_ = e.repo.UpsertListenBrainzSync(context.Background(), st)
	}()

	byMBID, byName, err := e.localPools(ctx, userID)
	if err != nil {
		return stats, err
	}

	matched := map[string]bool{}
	offset := st.NextOffset
	fullPass := offset == 0
	totalRemote := 0
	for {
		items, total, err := e.lb.GetUserFeedback(ctx, link.Username, offset, lbFeedbackLimit)
		if err != nil {
			return stats, err
		}
		totalRemote = total
		for _, it := range items {
			id := ""
			if it.RecordingMBID != "" {
				id = byMBID[it.RecordingMBID]
			}
			if id == "" && it.Artist != "" && it.Track != "" {
				id = byName[normSyncKey(it.Artist)+"|"+normSyncKey(it.Track)]
			}
			if id == "" {
				continue
			}
			stats.Matched++
			matched[id] = true
			cur, _ := e.interactions.GetTrackStats(ctx, userID, id)
			if cur == nil || !cur.Starred {
				ts := &db.TrackStatsModel{
					UserID:      userID,
					MediaFileID: id,
					Starred:     true,
					StarredAt:   db.NullTimePtr(time.Now()),
				}
				if cur != nil {
					ts.PlayCount = cur.PlayCount
					ts.PlayDate = cur.PlayDate
					ts.Rating = cur.Rating
				}
				if err := e.interactions.SetTrackStats(ctx, userID, id, ts); err != nil {
					return stats, fmt.Errorf("listenbrainz sync: star %s: %w", id, err)
				}
				stats.Starred++
			}
			if err := e.repo.AddListenBrainzSyncTrack(ctx, userID, id); err != nil {
				return stats, err
			}
		}
		offset += len(items)
		st.Total = totalRemote
		st.NextOffset = offset
		_ = e.repo.UpsertListenBrainzSync(ctx, st)
		if len(items) < lbFeedbackLimit || offset >= total {
			break
		}
	}

	if e.mirror && fullPass {
		managed, err := e.repo.ListListenBrainzSyncTracks(ctx, userID)
		if err != nil {
			return stats, err
		}
		var dropped []string
		for _, id := range managed {
			if matched[id] {
				continue
			}
			dropped = append(dropped, id)
			if cur, _ := e.interactions.GetTrackStats(ctx, userID, id); cur != nil && cur.Starred {
				cur.Starred = false
				cur.StarredAt = sql.NullTime{}
				if err := e.interactions.SetTrackStats(ctx, userID, id, cur); err != nil {
					return stats, err
				}
				stats.Unlisted++
			}
		}
		if err := e.repo.RemoveListenBrainzSyncTracks(ctx, userID, dropped); err != nil {
			return stats, err
		}
	}

	now := time.Now()
	st.NextOffset = 0
	st.Total = totalRemote
	if !st.FirstSynced.Valid {
		st.FirstSynced = db.NullTimePtr(now)
	}
	st.LastSyncedAt = db.NullTimePtr(now)
	st.Syncing = false
	if err := e.repo.UpsertListenBrainzSync(ctx, st); err != nil {
		return stats, err
	}
	stats.Complete = true
	return stats, nil
}

func (e *ListenBrainzSyncEngine) localPools(ctx context.Context, userID string) (byMBID map[string]string, byName map[string]string, err error) {
	all, err := e.tracks.GetVisibleTracks(ctx, userID)
	if err != nil {
		return nil, nil, err
	}
	byMBID = make(map[string]string, len(all))
	byName = make(map[string]string, len(all))
	for _, t := range all {
		if t.MusicBrainzRecordingID != "" {
			if _, ok := byMBID[t.MusicBrainzRecordingID]; !ok {
				byMBID[t.MusicBrainzRecordingID] = t.ID
			}
		}
		key := normSyncKey(t.Artist) + "|" + normSyncKey(t.Title)
		if _, ok := byName[key]; !ok {
			byName[key] = t.ID
		}
	}
	return byMBID, byName, nil
}

func normSyncKey(s string) string {
	return strings.ToLower(strings.TrimSpace(s))
}
