package server

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"github.com/pulsar-dt/onzoku/internal/db"
	"github.com/pulsar-dt/onzoku/internal/types"
)

type QueueManager struct {
	mu       sync.RWMutex
	queues   map[string]*types.PlayQueue
	gen      map[string]uint64
	userDBMu map[string]*sync.Mutex
	store    *db.Store
}

func NewQueueManager() *QueueManager {
	return &QueueManager{
		queues:   make(map[string]*types.PlayQueue),
		gen:      make(map[string]uint64),
		userDBMu: make(map[string]*sync.Mutex),
	}
}

func clonePlayQueue(q *types.PlayQueue) *types.PlayQueue {
	if q == nil {
		return nil
	}
	cp := *q
	if q.Entry != nil {
		cp.Entry = make([]types.Child, len(q.Entry))
		copy(cp.Entry, q.Entry)
	}
	return &cp
}

func (m *QueueManager) userDBMutexLocked(userID string) *sync.Mutex {
	if m.userDBMu == nil {
		m.userDBMu = make(map[string]*sync.Mutex)
	}
	mu, ok := m.userDBMu[userID]
	if !ok {
		mu = &sync.Mutex{}
		m.userDBMu[userID] = mu
	}
	return mu
}

// SetStore binds the backing store for DB-persisted queues.
func (m *QueueManager) SetStore(store *db.Store) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.store = store
}

// Get returns a copy of the user's current play queue, hydrating from DB on a cold cache miss after a server restart.
func (m *QueueManager) Get(userID string) (*types.PlayQueue, bool) {
	m.mu.RLock()
	q, ok := m.queues[userID]
	store := m.store
	gen := m.gen[userID]
	var cp *types.PlayQueue
	if ok {
		cp = clonePlayQueue(q)
	}
	m.mu.RUnlock()
	if ok {
		return cp, true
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
	remappedIndex := -1
	for i, id := range ids {
		if track := tracksByID[id]; track != nil {
			if i == row.CurrentIndex {
				remappedIndex = len(entries)
			}
			entries = append(entries, track.ToAPI())
		}
	}
	if len(entries) == 0 && row.CurrentID == "" {
		return nil, false
	}

	currentID := row.CurrentID
	currentIndex := remappedIndex
	if currentIndex < 0 {
		if currentID != "" {
			for i, entry := range entries {
				if entry.ID == currentID {
					currentIndex = i
					break
				}
			}
		}
		if currentIndex < 0 {
			if len(entries) == 0 {
				currentIndex = 0
			} else {
				currentIndex = row.CurrentIndex
				if currentIndex < 0 {
					currentIndex = 0
				} else if currentIndex >= len(entries) {
					currentIndex = len(entries) - 1
				}
				currentID = entries[currentIndex].ID
			}
		}
	}

	username := ""
	if user, err := store.Users.GetUser(ctx, userID); err == nil && user != nil {
		username = user.UserName
	}

	hydrated := &types.PlayQueue{
		Current:      currentID,
		CurrentIndex: currentIndex,
		Position:     row.PositionMs,
		Username:     username,
		Changed:      row.ChangedAt.UTC().Format(time.RFC3339),
		ChangedBy:    row.ChangedBy,
		Entry:        entries,
	}

	m.mu.Lock()
	if m.gen[userID] != gen {
		cur, ok := m.queues[userID]
		curCopy := clonePlayQueue(cur)
		m.mu.Unlock()
		return curCopy, ok
	}
	m.queues[userID] = hydrated
	out := clonePlayQueue(hydrated)
	m.mu.Unlock()
	return out, true
}

// GetAll returns all active in-memory queues for the getNowPlaying endpoint.
func (m *QueueManager) GetAll() map[string]*types.PlayQueue {
	m.mu.RLock()
	defer m.mu.RUnlock()
	snapshot := make(map[string]*types.PlayQueue, len(m.queues))
	for k, v := range m.queues {
		snapshot[k] = clonePlayQueue(v)
	}
	return snapshot
}

// Save stores the user's play queue in memory and persists it to the database.
func (m *QueueManager) Save(userID string, q *types.PlayQueue) {
	if q == nil {
		m.Clear(userID)
		return
	}
	stored := clonePlayQueue(q)
	m.mu.Lock()
	if m.gen == nil {
		m.gen = make(map[string]uint64)
	}
	m.gen[userID]++
	myGen := m.gen[userID]
	m.queues[userID] = stored
	store := m.store
	dbMu := m.userDBMutexLocked(userID)
	m.mu.Unlock()

	if store == nil {
		return
	}
	ids := make([]string, len(stored.Entry))
	for i, e := range stored.Entry {
		ids[i] = e.ID
	}
	idsBytes, _ := json.Marshal(ids)
	changedAt, err := time.Parse(time.RFC3339, stored.Changed)
	if err != nil {
		changedAt = time.Now().UTC()
	}

	dbMu.Lock()
	defer dbMu.Unlock()
	m.mu.RLock()
	latest := m.gen[userID] == myGen
	m.mu.RUnlock()
	if !latest {
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = store.Interactions.UpsertPlayQueue(ctx, &db.PlayQueueModel{
		UserID:       userID,
		CurrentID:    stored.Current,
		CurrentIndex: stored.CurrentIndex,
		PositionMs:   stored.Position,
		ChangedBy:    stored.ChangedBy,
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
	myGen := m.gen[userID]
	delete(m.queues, userID)
	store := m.store
	dbMu := m.userDBMutexLocked(userID)
	m.mu.Unlock()

	if store == nil {
		return
	}

	dbMu.Lock()
	defer dbMu.Unlock()
	m.mu.RLock()
	latest := m.gen[userID] == myGen
	m.mu.RUnlock()
	if !latest {
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = store.Interactions.DeletePlayQueue(ctx, userID)
}
