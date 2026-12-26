package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/pulsar-dt/onzoku/internal/db"
	"github.com/pulsar-dt/onzoku/internal/types"
)

type QueueManager struct {
	mu       sync.RWMutex
	queues   map[string]*types.PlayQueue
	gen      map[string]uint64
	libGen   map[string]uint64
	userDBMu map[string]*sync.Mutex
	store    *db.Store
}

func NewQueueManager() *QueueManager {
	return &QueueManager{
		queues:   make(map[string]*types.PlayQueue),
		gen:      make(map[string]uint64),
		libGen:   make(map[string]uint64),
		userDBMu: make(map[string]*sync.Mutex),
	}
}

func currentLibGen(store *db.Store) uint64 {
	if store == nil || store.Users == nil {
		return 0
	}
	return store.Users.LibAccessGen()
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

func (m *QueueManager) lockUserDB(userID string) *sync.Mutex {
	m.mu.RLock()
	mu := m.userDBMu[userID]
	m.mu.RUnlock()
	if mu != nil {
		return mu
	}
	m.mu.Lock()
	defer m.mu.Unlock()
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
func (m *QueueManager) Get(userID string) (*types.PlayQueue, bool, error) {
	m.mu.RLock()
	q, ok := m.queues[userID]
	store := m.store
	var cp *types.PlayQueue
	if ok {
		if store != nil && m.libGen[userID] != currentLibGen(store) {
			ok = false
		} else {
			cp = clonePlayQueue(q)
		}
	}
	m.mu.RUnlock()
	if ok {
		return cp, true, nil
	}
	if store == nil {
		return nil, false, nil
	}

	dbMu := m.lockUserDB(userID)
	dbMu.Lock()
	defer dbMu.Unlock()

	for {
		m.mu.RLock()
		q, ok := m.queues[userID]
		store = m.store
		gen := m.gen[userID]
		if ok && (store == nil || m.libGen[userID] == currentLibGen(store)) {
			cp = clonePlayQueue(q)
			m.mu.RUnlock()
			return cp, true, nil
		}
		m.mu.RUnlock()
		if store == nil {
			return nil, false, nil
		}

		hydrateLibGen := currentLibGen(store)
		hydrated, ok, err := hydratePlayQueueFromDB(store, userID)
		if err != nil {
			return nil, false, err
		}
		if currentLibGen(store) != hydrateLibGen {
			continue
		}
		if !ok {
			return nil, false, nil
		}

		m.mu.Lock()
		if m.gen[userID] != gen {
			cur, curOK := m.queues[userID]
			curStore := m.store
			curLibGen := m.libGen[userID]
			if !curOK {
				m.mu.Unlock()
				return nil, false, nil
			}
			if curStore == nil || curLibGen == currentLibGen(curStore) {
				curCopy := clonePlayQueue(cur)
				m.mu.Unlock()
				return curCopy, true, nil
			}
			m.mu.Unlock()
			continue
		}
		if currentLibGen(store) != hydrateLibGen {
			m.mu.Unlock()
			continue
		}
		if m.libGen == nil {
			m.libGen = make(map[string]uint64)
		}
		m.queues[userID] = hydrated
		m.libGen[userID] = hydrateLibGen
		out := clonePlayQueue(hydrated)
		m.mu.Unlock()
		return out, true, nil
	}
}

func hydratePlayQueueFromDB(store *db.Store, userID string) (*types.PlayQueue, bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	row, err := store.Interactions.GetPlayQueue(ctx, userID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, false, nil
		}
		return nil, false, err
	}
	if row == nil {
		return nil, false, nil
	}

	var ids []string
	if row.EntryIDsJSON != "" {
		_ = json.Unmarshal([]byte(row.EntryIDsJSON), &ids)
	}
	tracksByID, err := store.Tracks.GetTracksByIDs(ctx, userID, ids)
	if err != nil {
		return nil, false, err
	}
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
		return nil, false, nil
	}

	currentID := row.CurrentID
	currentIndex := remappedIndex
	if !(currentIndex >= 0 && currentIndex < len(entries) && (currentID == "" || entries[currentIndex].ID == currentID)) {
		found := false
		if currentID != "" {
			for i, entry := range entries {
				if entry.ID == currentID {
					currentIndex = i
					found = true
					break
				}
			}
		}
		if !found {
			if len(entries) > 0 {
				currentIndex = 0
				currentID = entries[0].ID
			} else {
				currentID = ""
				currentIndex = 0
			}
		}
	}

	username := ""
	if user, err := store.Users.GetUser(ctx, userID); err == nil && user != nil {
		username = user.UserName
	}

	return &types.PlayQueue{
		Current:      currentID,
		CurrentIndex: currentIndex,
		Position:     row.PositionMs,
		Username:     username,
		Changed:      row.ChangedAt.UTC().Format(time.RFC3339),
		ChangedBy:    row.ChangedBy,
		Entry:        entries,
	}, true, nil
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
func (m *QueueManager) Save(userID string, q *types.PlayQueue) error {
	m.mu.RLock()
	store := m.store
	m.mu.RUnlock()
	return m.SaveWithLibGen(userID, q, currentLibGen(store))
}

// SaveWithLibGen stores the user's play queue in memory tagged with the library
// access generation observed before track hydration, and persists it to the database.
func (m *QueueManager) SaveWithLibGen(userID string, q *types.PlayQueue, libGen uint64) error {
	if q == nil {
		return m.Clear(userID)
	}
	stored := clonePlayQueue(q)
	changedAt, err := time.Parse(time.RFC3339, stored.Changed)
	if err != nil {
		changedAt = time.Now().UTC()
	} else {
		changedAt = changedAt.UTC()
	}
	stored.Changed = changedAt.Format(time.RFC3339)

	ids := make([]string, len(stored.Entry))
	for i, e := range stored.Entry {
		ids[i] = e.ID
	}
	idsBytes, err := json.Marshal(ids)
	if err != nil {
		return err
	}

	dbMu := m.lockUserDB(userID)
	dbMu.Lock()
	defer dbMu.Unlock()

	m.mu.RLock()
	store := m.store
	m.mu.RUnlock()

	if store != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := store.Interactions.UpsertPlayQueue(ctx, &db.PlayQueueModel{
			UserID:       userID,
			CurrentID:    stored.Current,
			CurrentIndex: stored.CurrentIndex,
			PositionMs:   stored.Position,
			ChangedBy:    stored.ChangedBy,
			EntryIDsJSON: string(idsBytes),
			ChangedAt:    changedAt,
		}); err != nil {
			return err
		}
	}

	m.mu.Lock()
	if m.gen == nil {
		m.gen = make(map[string]uint64)
	}
	if m.libGen == nil {
		m.libGen = make(map[string]uint64)
	}
	m.gen[userID]++
	m.queues[userID] = stored
	m.libGen[userID] = libGen
	m.mu.Unlock()
	return nil
}

// Clear removes a specific user's queue from memory and the database.
func (m *QueueManager) Clear(userID string) error {
	dbMu := m.lockUserDB(userID)
	dbMu.Lock()
	defer dbMu.Unlock()

	m.mu.RLock()
	store := m.store
	m.mu.RUnlock()

	if store != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := store.Interactions.DeletePlayQueue(ctx, userID); err != nil {
			return err
		}
	}

	m.mu.Lock()
	if m.gen == nil {
		m.gen = make(map[string]uint64)
	}
	m.gen[userID]++
	delete(m.queues, userID)
	delete(m.libGen, userID)
	m.mu.Unlock()
	return nil
}
