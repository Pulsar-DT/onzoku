package server

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"math/rand"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"

	"github.com/pulsar-dt/onzoku/internal/types"
)

var errJukeboxOutOfRange = errors.New("jukebox: index out of range")

// JukeboxBackend controls actual audio output for server-side jukebox playback.
type JukeboxBackend interface {
	LoadAndPlay(path string, positionSec int) error
	Pause(paused bool) error
	Stop() error
	Seek(positionSec int) error
	SetVolume(gain float64) error
	Clear() error
	Position() (int, bool)
	Close() error
}

// noopBackend keeps pure in-memory jukebox state with no audio hardware I/O.
type noopBackend struct{}

func (noopBackend) LoadAndPlay(string, int) error { return nil }
func (noopBackend) Pause(bool) error              { return nil }
func (noopBackend) Stop() error                   { return nil }
func (noopBackend) Seek(int) error                { return nil }
func (noopBackend) SetVolume(float64) error       { return nil }
func (noopBackend) Clear() error                  { return nil }
func (noopBackend) Position() (int, bool)         { return 0, false }
func (noopBackend) Close() error                  { return nil }

// mpvBackend drives a headless mpv process over a Unix domain socket JSON IPC channel.
type mpvBackend struct {
	mu           sync.Mutex
	mpvPath      string
	socketPath   string
	ownedSockDir string
	externalSock bool
	log          *slog.Logger

	cmd       *exec.Cmd
	waitCh    chan struct{}
	conn      net.Conn
	reader    *bufio.Reader
	nextReqID int64
	closed    bool
}

type mpvIPCRequest struct {
	Command   []any `json:"command"`
	RequestID int64 `json:"request_id"`
}

type mpvIPCResponse struct {
	Data      any    `json:"data"`
	Error     string `json:"error"`
	RequestID int64  `json:"request_id"`
	Event     string `json:"event"`
}

func newMPVBackend(mpvPath, socketDir string, log *slog.Logger) (*mpvBackend, error) {
	if mpvPath == "" {
		mpvPath = "mpv"
	}
	resolved, err := exec.LookPath(mpvPath)
	if err != nil {
		return nil, fmt.Errorf("jukebox mpv binary %q not found: %w", mpvPath, err)
	}
	var ownedDir, sockPath string
	if socketDir != "" {
		if mkErr := os.MkdirAll(socketDir, 0o755); mkErr == nil {
			if dir, tmpErr := os.MkdirTemp(socketDir, "jb-*"); tmpErr == nil {
				cand := filepath.Join(dir, "mpv.sock")
				// Keep Unix socket path safely under Linux's 108-byte sun_path limit.
				if len(cand) < 96 {
					ownedDir = dir
					sockPath = cand
				} else {
					_ = os.RemoveAll(dir)
				}
			}
		}
	}
	if ownedDir == "" {
		dir, tmpErr := os.MkdirTemp("", "onzoku-jb-*")
		if tmpErr != nil {
			return nil, fmt.Errorf("create jukebox socket dir: %w", tmpErr)
		}
		ownedDir = dir
		sockPath = filepath.Join(dir, "mpv.sock")
	}
	_ = os.Chmod(ownedDir, 0o700)
	return &mpvBackend{
		mpvPath:      resolved,
		socketPath:   sockPath,
		ownedSockDir: ownedDir,
		log:          log,
	}, nil
}

// newMPVBackendWithSocket connects to an already-listening Unix IPC socket without spawning mpv.
// Intended for deterministic unit tests and external mpv supervision.
func newMPVBackendWithSocket(socketPath string, log *slog.Logger) *mpvBackend {
	return &mpvBackend{
		socketPath:   socketPath,
		externalSock: true,
		log:          log,
	}
}

func (b *mpvBackend) resetConnLocked() {
	if b.conn != nil {
		_ = b.conn.Close()
		b.conn = nil
		b.reader = nil
	}
}

func (b *mpvBackend) processExitedLocked() bool {
	if b.waitCh == nil {
		return true
	}
	select {
	case <-b.waitCh:
		return true
	default:
		return false
	}
}

func (b *mpvBackend) ensureConnectedLocked() error {
	if b.closed {
		return errors.New("mpv backend closed")
	}
	if b.conn != nil {
		return nil
	}

	if !b.externalSock {
		if b.cmd == nil || b.processExitedLocked() {
			_ = os.Remove(b.socketPath)
			sockDir := filepath.Dir(b.socketPath)
			if err := os.MkdirAll(sockDir, 0o700); err != nil {
				return fmt.Errorf("mpv socket dir: %w", err)
			}
			if b.ownedSockDir != "" {
				if err := os.Chmod(b.ownedSockDir, 0o700); err != nil {
					return fmt.Errorf("chmod mpv socket dir: %w", err)
				}
			}
			cmd := exec.Command(
				b.mpvPath,
				"--no-video",
				"--idle=yes",
				"--audio-display=no",
				"--really-quiet",
				"--input-ipc-server="+b.socketPath,
			)
			if err := cmd.Start(); err != nil {
				return fmt.Errorf("start mpv: %w", err)
			}
			waitCh := make(chan struct{})
			go func() {
				_ = cmd.Wait()
				close(waitCh)
			}()
			b.cmd = cmd
			b.waitCh = waitCh
		}

		deadline := time.Now().Add(3 * time.Second)
		var lastErr error
		for time.Now().Before(deadline) {
			if b.processExitedLocked() {
				return errors.New("mpv exited before IPC socket became ready")
			}
			c, err := net.DialTimeout("unix", b.socketPath, 150*time.Millisecond)
			if err == nil {
				b.conn = c
				b.reader = bufio.NewReader(c)
				return nil
			}
			lastErr = err
			time.Sleep(25 * time.Millisecond)
		}
		return fmt.Errorf("connect mpv IPC socket %s: %w", b.socketPath, lastErr)
	}

	c, err := net.DialTimeout("unix", b.socketPath, 1*time.Second)
	if err != nil {
		return fmt.Errorf("connect mpv IPC socket %s: %w", b.socketPath, err)
	}
	b.conn = c
	b.reader = bufio.NewReader(c)
	return nil
}

func (b *mpvBackend) sendCommandLocked(args ...any) (any, error) {
	var lastErr error
	for attempt := 0; attempt < 2; attempt++ {
		if err := b.ensureConnectedLocked(); err != nil {
			return nil, err
		}
		b.nextReqID++
		reqID := b.nextReqID
		payload, err := json.Marshal(mpvIPCRequest{
			Command:   args,
			RequestID: reqID,
		})
		if err != nil {
			return nil, err
		}
		payload = append(payload, '\n')

		_ = b.conn.SetDeadline(time.Now().Add(2 * time.Second))
		if _, err := b.conn.Write(payload); err != nil {
			lastErr = err
			b.resetConnLocked()
			continue
		}

		// Read newline-delimited JSON messages, skipping asynchronous mpv events.
		for i := 0; i < 64; i++ {
			line, err := b.reader.ReadBytes('\n')
			if err != nil {
				lastErr = err
				b.resetConnLocked()
				break
			}
			var resp mpvIPCResponse
			if err := json.Unmarshal(line, &resp); err != nil {
				continue
			}
			if resp.Event != "" && resp.RequestID == 0 {
				continue
			}
			if resp.RequestID != 0 && resp.RequestID != reqID {
				continue
			}
			if resp.Error != "" && resp.Error != "success" {
				return nil, fmt.Errorf("mpv command %v: %s", args[0], resp.Error)
			}
			return resp.Data, nil
		}
	}
	if lastErr == nil {
		lastErr = errors.New("mpv IPC: no response received")
	}
	return nil, lastErr
}

func (b *mpvBackend) LoadAndPlay(path string, positionSec int) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if path == "" {
		return nil
	}
	if _, err := b.sendCommandLocked("loadfile", path, "replace"); err != nil {
		return err
	}
	if _, err := b.sendCommandLocked("set_property", "pause", false); err != nil {
		return err
	}
	if positionSec > 0 {
		if _, err := b.sendCommandLocked("seek", positionSec, "absolute"); err != nil && b.log != nil {
			b.log.Debug("mpv initial seek ignored", "pos", positionSec, "err", err)
		}
	}
	return nil
}

func (b *mpvBackend) Pause(paused bool) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	_, err := b.sendCommandLocked("set_property", "pause", paused)
	return err
}

func (b *mpvBackend) Stop() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.conn == nil && b.cmd == nil && !b.externalSock {
		return nil
	}
	_, err := b.sendCommandLocked("stop")
	return err
}

func (b *mpvBackend) Seek(positionSec int) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if positionSec < 0 {
		positionSec = 0
	}
	_, err := b.sendCommandLocked("seek", positionSec, "absolute")
	return err
}

func (b *mpvBackend) SetVolume(gain float64) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if math.IsNaN(gain) || math.IsInf(gain, 0) {
		return errors.New("jukebox: invalid non-finite gain")
	}
	if gain < 0 {
		gain = 0
	}
	if gain > 1 {
		gain = 1
	}
	vol := math.Round(gain * 100)
	_, err := b.sendCommandLocked("set_property", "volume", vol)
	return err
}

func (b *mpvBackend) Clear() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.conn == nil && b.cmd == nil && !b.externalSock {
		return nil
	}
	if _, err := b.sendCommandLocked("playlist-clear"); err != nil {
		return err
	}
	_, err := b.sendCommandLocked("stop")
	return err
}

func (b *mpvBackend) Position() (int, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.conn == nil {
		return 0, false
	}
	data, err := b.sendCommandLocked("get_property", "time-pos")
	if err != nil {
		return 0, false
	}
	switch v := data.(type) {
	case float64:
		if v < 0 {
			return 0, true
		}
		return int(v), true
	case int:
		if v < 0 {
			return 0, true
		}
		return v, true
	default:
		return 0, false
	}
}

func (b *mpvBackend) Close() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return nil
	}
	if b.conn != nil {
		_, _ = b.sendCommandLocked("quit")
	}
	b.closed = true
	b.resetConnLocked()

	if b.cmd != nil && b.cmd.Process != nil {
		select {
		case <-b.waitCh:
		case <-time.After(500 * time.Millisecond):
			_ = b.cmd.Process.Kill()
			if b.waitCh != nil {
				<-b.waitCh
			}
		}
		b.cmd = nil
		b.waitCh = nil
	}
	if !b.externalSock {
		if b.socketPath != "" {
			_ = os.Remove(b.socketPath)
		}
		if b.ownedSockDir != "" {
			_ = os.RemoveAll(b.ownedSockDir)
		}
	}
	return nil
}

type jukeboxEntry struct {
	Child types.Child
	Path  string
}

type jukeboxState struct {
	mu        sync.Mutex
	backend   JukeboxBackend
	log       *slog.Logger
	queue     []jukeboxEntry
	current   int
	loadedIdx int
	playing   bool
	gain      float64
	position  int
}

func newJukeboxState() *jukeboxState {
	return newJukeboxStateWithBackend(noopBackend{}, nil)
}

func newJukeboxStateWithBackend(backend JukeboxBackend, log *slog.Logger) *jukeboxState {
	if backend == nil {
		backend = noopBackend{}
	}
	return &jukeboxState{
		backend:   backend,
		log:       log,
		loadedIdx: -1,
		gain:      1.0,
	}
}

func (j *jukeboxState) logBackendErr(op string, err error) {
	if err != nil && j.log != nil {
		j.log.Warn("jukebox backend error", "op", op, "err", err)
	}
}

func (j *jukeboxState) status() types.JukeboxStatus {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.playing {
		if pos, ok := j.backend.Position(); ok && pos >= 0 {
			j.position = pos
		}
	}
	return types.JukeboxStatus{
		CurrentIndex: j.current,
		Playing:      j.playing,
		Gain:         j.gain,
		Position:     j.position,
	}
}

func (j *jukeboxState) playlist() types.JukeboxPlaylist {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.playing {
		if pos, ok := j.backend.Position(); ok && pos >= 0 {
			j.position = pos
		}
	}
	entries := make([]types.Child, len(j.queue))
	for i, e := range j.queue {
		entries[i] = e.Child
	}
	return types.JukeboxPlaylist{
		JukeboxStatus: types.JukeboxStatus{
			CurrentIndex: j.current,
			Playing:      j.playing,
			Gain:         j.gain,
			Position:     j.position,
		},
		Entry: entries,
	}
}

func childrenToJukeboxEntries(queue []types.Child) []jukeboxEntry {
	entries := make([]jukeboxEntry, len(queue))
	for i, c := range queue {
		entries[i] = jukeboxEntry{Child: c, Path: c.Path}
	}
	return entries
}

func (j *jukeboxState) setQueue(queue []types.Child) {
	j.setQueueEntries(childrenToJukeboxEntries(queue))
}

func (j *jukeboxState) setQueueEntries(queue []jukeboxEntry) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.queue = queue
	j.current = 0
	j.position = 0
	j.loadedIdx = -1
	if len(queue) == 0 {
		j.playing = false
		j.logBackendErr("clear", j.backend.Clear())
		return
	}
	if j.playing {
		j.logBackendErr("load", j.backend.LoadAndPlay(j.queue[0].Path, 0))
		j.logBackendErr("volume", j.backend.SetVolume(j.gain))
		j.loadedIdx = 0
	}
}

func (j *jukeboxState) addQueueEntries(queue []jukeboxEntry) {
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
	if playing {
		if j.current >= 0 && j.current < len(j.queue) {
			if j.loadedIdx != j.current {
				j.logBackendErr("load", j.backend.LoadAndPlay(j.queue[j.current].Path, j.position))
				j.logBackendErr("volume", j.backend.SetVolume(j.gain))
				j.loadedIdx = j.current
			} else {
				if position >= 0 {
					j.logBackendErr("seek", j.backend.Seek(position))
				}
				j.logBackendErr("unpause", j.backend.Pause(false))
			}
		}
		return
	}
	if j.loadedIdx >= 0 {
		j.logBackendErr("pause", j.backend.Pause(true))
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
	if j.loadedIdx != j.current {
		j.logBackendErr("load", j.backend.LoadAndPlay(j.queue[j.current].Path, j.position))
		j.logBackendErr("volume", j.backend.SetVolume(j.gain))
		j.loadedIdx = j.current
	} else {
		if position >= 0 {
			j.logBackendErr("seek", j.backend.Seek(position))
		}
		j.logBackendErr("unpause", j.backend.Pause(false))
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
	j.logBackendErr("skip", j.backend.LoadAndPlay(j.queue[j.current].Path, position))
	j.logBackendErr("volume", j.backend.SetVolume(j.gain))
	j.loadedIdx = j.current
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
		j.loadedIdx = -1
		j.playing = false
		j.position = 0
		j.logBackendErr("clear", j.backend.Clear())
		return nil
	}
	switch {
	case index < j.current:
		j.current--
		if j.loadedIdx >= 0 {
			j.loadedIdx--
		}
	case index == j.current:
		j.position = 0
		if j.current >= len(j.queue) {
			j.current = len(j.queue) - 1
		}
		j.loadedIdx = -1
		if j.playing {
			j.logBackendErr("load", j.backend.LoadAndPlay(j.queue[j.current].Path, 0))
			j.logBackendErr("volume", j.backend.SetVolume(j.gain))
			j.loadedIdx = j.current
		} else {
			j.logBackendErr("stop", j.backend.Stop())
		}
	}
	return nil
}

func (j *jukeboxState) clear() {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.queue = nil
	j.current = 0
	j.loadedIdx = -1
	j.playing = false
	j.position = 0
	j.logBackendErr("clear", j.backend.Clear())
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
	rest := append(append([]jukeboxEntry{}, j.queue[:j.current]...), j.queue[j.current+1:]...)
	rand.Shuffle(len(rest), func(i, k int) { rest[i], rest[k] = rest[k], rest[i] })
	j.queue = append([]jukeboxEntry{cur}, rest...)
	j.current = 0
	j.position = 0
	if j.loadedIdx >= 0 {
		j.loadedIdx = 0
	}
}

func (j *jukeboxState) setGain(gain float64) {
	if math.IsNaN(gain) || math.IsInf(gain, 0) {
		return
	}
	if gain < 0 {
		gain = 0
	}
	if gain > 1 {
		gain = 1
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	j.gain = gain
	j.logBackendErr("volume", j.backend.SetVolume(gain))
}

func (j *jukeboxState) Close() error {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.backend.Close()
}
