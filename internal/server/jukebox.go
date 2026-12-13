package server

import (
	"errors"
	"math/rand"
	"sync"

	"github.com/rapidfuge/onzoku/internal/types"
)

var errJukeboxOutOfRange = errors.New("jukebox: index out of range")

type jukeboxState struct {
	mu       sync.Mutex
	queue    []types.Child
	current  int
	playing  bool
	gain     float64
	position int
}

func newJukeboxState() *jukeboxState {
	return &jukeboxState{gain: 1.0}
}

func (j *jukeboxState) status() types.JukeboxStatus {
	j.mu.Lock()
	defer j.mu.Unlock()
	return types.JukeboxStatus{
		CurrentIndex: j.current,
		Playing:      j.playing,
		Volume:       int(j.gain * 100),
		Position:     j.position,
	}
}

func (j *jukeboxState) playlist() types.JukeboxPlaylist {
	j.mu.Lock()
	defer j.mu.Unlock()
	entries := make([]types.Child, len(j.queue))
	copy(entries, j.queue)
	return types.JukeboxPlaylist{
		JukeboxStatus: types.JukeboxStatus{
			CurrentIndex: j.current,
			Playing:      j.playing,
			Volume:       int(j.gain * 100),
			Position:     j.position,
		},
		Entry: entries,
	}
}

func (j *jukeboxState) setQueue(queue []types.Child) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.queue = queue
	j.current = 0
	j.position = 0
	if len(queue) == 0 {
		j.playing = false
	}
}

func (j *jukeboxState) addQueue(queue []types.Child) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.queue = append(j.queue, queue...)
}

func (j *jukeboxState) play(playing bool, position int) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.playing = playing
	if position >= 0 {
		j.position = position
	}
}

func (j *jukeboxState) start(position int) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if len(j.queue) == 0 {
		return errJukeboxOutOfRange
	}
	if j.current < 0 || j.current >= len(j.queue) {
		j.current = 0
	}
	j.playing = true
	if position >= 0 {
		j.position = position
	}
	return nil
}

func (j *jukeboxState) skip(index, position int) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if index < 0 || index >= len(j.queue) {
		return errJukeboxOutOfRange
	}
	j.current = index
	j.position = position
	j.playing = true
	return nil
}

func (j *jukeboxState) remove(index int) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if index < 0 || index >= len(j.queue) {
		return errJukeboxOutOfRange
	}
	j.queue = append(j.queue[:index], j.queue[index+1:]...)
	if len(j.queue) == 0 {
		j.current = 0
		j.playing = false
		j.position = 0
		return nil
	}
	switch {
	case index < j.current:
		j.current--
	case index == j.current:
		j.position = 0
		if j.current >= len(j.queue) {
			j.current = len(j.queue) - 1
		}
	}
	return nil
}

func (j *jukeboxState) clear() {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.queue = nil
	j.current = 0
	j.playing = false
	j.position = 0
}

func (j *jukeboxState) shuffle() {
	j.mu.Lock()
	defer j.mu.Unlock()
	if len(j.queue) < 2 {
		return
	}
	if j.current < 0 || j.current >= len(j.queue) {
		j.current = 0
	}
	cur := j.queue[j.current]
	rest := append(append([]types.Child{}, j.queue[:j.current]...), j.queue[j.current+1:]...)
	rand.Shuffle(len(rest), func(i, k int) { rest[i], rest[k] = rest[k], rest[i] })
	j.queue = append([]types.Child{cur}, rest...)
	j.current = 0
	j.position = 0
}

func (j *jukeboxState) setGain(gain float64) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.gain = gain
}
