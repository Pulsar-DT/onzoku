package server

import (
	"sync"

	"github.com/ctag07/Lyra/internal/types"
)

// QueueManager handles in-memory storage of user play queues.
// This allows for fast access without persistent DB overhead.
type QueueManager struct {
	mu     sync.RWMutex
	queues map[string]*types.PlayQueue
}

func NewQueueManager() *QueueManager {
	return &QueueManager{
		queues: make(map[string]*types.PlayQueue),
	}
}

// Get returns a pointer to the user's current play queue.
func (m *QueueManager) Get(userID string) (*types.PlayQueue, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	q, ok := m.queues[userID]
	return q, ok
}

// GetAll returns all active queues for the getNowPlaying endpoint.
func (m *QueueManager) GetAll() map[string]*types.PlayQueue {
	m.mu.RLock()
	defer m.mu.RUnlock()
	// Create a snapshot to avoid long locks during hydration
	snapshot := make(map[string]*types.PlayQueue)
	for k, v := range m.queues {
		snapshot[k] = v
	}
	return snapshot
}

// Save stores the user's play queue. If q is nil, it clears the queue.
func (m *QueueManager) Save(userID string, q *types.PlayQueue) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if q == nil {
		delete(m.queues, userID)
		return
	}
	m.queues[userID] = q
}

// Clear removes a specific user's queue from memory.
func (m *QueueManager) Clear(userID string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.queues, userID)
}
