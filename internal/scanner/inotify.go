package scanner

import (
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/fsnotify/fsnotify"
)

const fsDebounce = 2 * time.Second

// FSWatcher triggers rescan on library filesystem changes.
type FSWatcher struct {
	paths    []string
	log      *slog.Logger
	onEvent  func()
	debounce time.Duration

	mu      sync.Mutex
	w       *fsnotify.Watcher
	timer   *time.Timer
	stopped bool
	stopCh  chan struct{}
	wg      sync.WaitGroup
}

// NewFSWatcher creates a watcher over the given library roots.
func NewFSWatcher(paths []string, log *slog.Logger, onEvent func()) *FSWatcher {
	if log == nil {
		log = slog.Default()
	}
	return &FSWatcher{paths: paths, log: log, onEvent: onEvent, debounce: fsDebounce}
}

// Start begins watching every directory under the library roots.
func (w *FSWatcher) Start() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.w != nil {
		return nil
	}
	watch, err := fsnotify.NewWatcher()
	if err != nil {
		return err
	}
	for _, p := range w.paths {
		abs, err := filepath.Abs(p)
		if err != nil {
			continue
		}
		if err := w.watchTree(watch, abs); err != nil {
			w.log.Warn("fs watch: initial walk", "path", abs, "err", err)
		}
	}
	w.w = watch
	w.stopped = false
	stopCh := make(chan struct{})
	w.stopCh = stopCh
	w.wg.Add(1)
	go func() {
		defer w.wg.Done()
		w.loop(watch.Events, watch.Errors, stopCh)
	}()
	return nil
}

// Stop closes the watcher and waits for the event loop and any pending callback to finish.
func (w *FSWatcher) Stop() {
	w.mu.Lock()
	if w.w == nil {
		w.mu.Unlock()
		return
	}
	w.stopped = true
	if w.timer != nil {
		if w.timer.Stop() {
			w.wg.Done()
		}
		w.timer = nil
	}
	close(w.stopCh)
	_ = w.w.Close()
	w.w = nil
	w.mu.Unlock()

	w.wg.Wait()
}

func (w *FSWatcher) watchTree(watch *fsnotify.Watcher, root string) error {
	return filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		if !d.IsDir() {
			return nil
		}
		if strings.HasPrefix(d.Name(), ".") {
			return filepath.SkipDir
		}
		if err := watch.Add(path); err != nil {
			w.log.Debug("fs watch: add", "path", path, "err", err)
		}
		return nil
	})
}

func (w *FSWatcher) loop(events <-chan fsnotify.Event, errs <-chan error, stopCh <-chan struct{}) {
	for {
		select {
		case <-stopCh:
			return
		case ev, ok := <-events:
			if !ok {
				return
			}
			w.handle(ev)
		case err, ok := <-errs:
			if !ok {
				return
			}
			if err != nil {
				w.log.Debug("fs watch error", "err", err)
			}
		}
	}
}

func (w *FSWatcher) handle(ev fsnotify.Event) {
	w.mu.Lock()
	watch := w.w
	w.mu.Unlock()
	if watch == nil {
		return
	}
	switch {
	case ev.Op&fsnotify.Create != 0:
		if fi, err := os.Stat(ev.Name); err == nil && fi.IsDir() {
			if !strings.HasPrefix(filepath.Base(ev.Name), ".") {
				if err := w.watchTree(watch, ev.Name); err != nil {
					w.log.Debug("fs watch: add dir", "path", ev.Name, "err", err)
				}
			}
		}
	case ev.Op&fsnotify.Remove != 0 || ev.Op&fsnotify.Rename != 0:
		_ = watch.Remove(ev.Name)
	}
	w.schedule()
}

func (w *FSWatcher) schedule() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.stopped {
		return
	}
	if w.timer != nil {
		if w.timer.Stop() {
			w.wg.Done()
		}
	}
	w.wg.Add(1)
	w.timer = time.AfterFunc(w.debounce, func() {
		defer w.wg.Done()
		w.mu.Lock()
		if w.stopped {
			w.mu.Unlock()
			return
		}
		w.mu.Unlock()
		w.log.Debug("fs change detected; rescan triggered")
		w.onEvent()
	})
}
