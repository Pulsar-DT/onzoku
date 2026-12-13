package server

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"github.com/rapidfuge/onzoku/internal/db"
	"github.com/rapidfuge/onzoku/internal/types"
)

type QueueManager struct {
	mu     sync.RWMutex
	queues map[string]*types.PlayQueue
	gen    map[string]uint64
	store  *db.Store
}

func NewQueueManager() *QueueManager {
	return &QueueManager{
		queues: make(map[string]*types.PlayQueue),
		gen:    make(map[string]uint64),
	}
}

// SetStore binds the backing store for DB-persisted queues.
func (m *QueueManager) SetStore(store *db.Store) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.store = store
}

// Get returns a pointer to the user's current play queue, hydrating from DB on a cold cache miss after a server restart.
func (m *QueueManager) Get(userID string) (*types.PlayQueue, bool) {
	m.mu.RLock()
	q, ok := m.queues[userID]
	store := m.store
	gen := m.gen[userID]
	m.mu.RUnlock()
	if ok {
		return q, true
	}
	if store == nil {
		return nil, false
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	row, err := store.Interactions.GetPlayQueue(ctx, userID)
	if err != nil || row == nil {
		return nil, false
	}

	var ids []string
	if row.EntryIDsJSON != "" {
		_ = json.Unmarshal([]byte(row.EntryIDsJSON), &ids)
	}
	tracksByID, _ := store.Tracks.GetTracksByIDs(ctx, userID, ids)
	entries := make([]types.Child, 0, len(ids))
	for _, id := range ids {
		if track := tracksByID[id]; track != nil {
			entries = append(entries, track.ToAPI())
		}
	}
	if len(entries) == 0 && row.CurrentID == "" {
		return nil, false
	}

	username := ""
	if user, err := store.Users.GetUser(ctx, userID); err == nil && user != nil {
		username = user.UserName
	}

	hydrated := &types.PlayQueue{
		Current:      row.CurrentID,
		CurrentIndex: row.CurrentIndex,
		Position:     row.PositionMs,
		Username:     username,
		Changed:      row.ChangedAt.UTC().Format(time.RFC3339),
		ChangedBy:    row.ChangedBy,
		Entry:        entries,
	}

	m.mu.Lock()
	if m.gen[userID] != gen {
		cur, ok := m.queues[userID]
		m.mu.Unlock()
		return cur, ok
	}
	m.queues[userID] = hydrated
	m.mu.Unlock()
	return hydrated, true
}

// GetAll returns all active in-memory queues for the getNowPlaying endpoint.
func (m *QueueManager) GetAll() map[string]*types.PlayQueue {
	m.mu.RLock()
	defer m.mu.RUnlock()
	snapshot := make(map[string]*types.PlayQueue)
	for k, v := range m.queues {
		snapshot[k] = v
	}
	return snapshot
}

// Save stores the user's play queue in memory and persists it to the database.
func (m *QueueManager) Save(userID string, q *types.PlayQueue) {
	if q == nil {
		m.Clear(userID)
		return
	}
	m.mu.Lock()
	if m.gen == nil {
		m.gen = make(map[string]uint64)
	}
	m.gen[userID]++
	m.queues[userID] = q
	store := m.store
	m.mu.Unlock()

	if store == nil {
		return
	}
	ids := make([]string, len(q.Entry))
	for i, e := range q.Entry {
		ids[i] = e.ID
	}
	idsBytes, _ := json.Marshal(ids)
	changedAt, err := time.Parse(time.RFC3339, q.Changed)
	if err != nil {
		changedAt = time.Now().UTC()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = store.Interactions.UpsertPlayQueue(ctx, &db.PlayQueueModel{
		UserID:       userID,
		CurrentID:    q.Current,
		CurrentIndex: q.CurrentIndex,
		PositionMs:   q.Position,
		ChangedBy:    q.ChangedBy,
		EntryIDsJSON: string(idsBytes),
		ChangedAt:    changedAt,
	})
}

// Clear removes a specific user's queue from memory and the database.
func (m *QueueManager) Clear(userID string) {
	m.mu.Lock()
	if m.gen == nil {
		m.gen = make(map[string]uint64)
	}
	m.gen[userID]++
	delete(m.queues, userID)
	store := m.store
	m.mu.Unlock()

	if store == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = store.Interactions.DeletePlayQueue(ctx, userID)
}
