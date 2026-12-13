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

const defaultWatchDebounce = 5 * time.Second

// LibraryWatchTarget associates a library ID with its filesystem root path.
type LibraryWatchTarget struct {
	ID   int
	Path string
}

// Watcher monitors configured library roots recursively, ignores hidden and
// temporary files, debounces events per library ID, and invokes onTrigger.
type Watcher struct {
	targets   []LibraryWatchTarget
	debounce  time.Duration
	log       *slog.Logger
	onTrigger func(libraryID int)

	mu      sync.Mutex
	w       *fsnotify.Watcher
	roots   []LibraryWatchTarget // resolved absolute paths
	timers  map[int]*time.Timer
	stopped bool
	stopCh  chan struct{}
	wg      sync.WaitGroup
}

// NewWatcher creates a real-time filesystem watcher for the given library targets.
func NewWatcher(targets []LibraryWatchTarget, debounce time.Duration, log *slog.Logger, onTrigger func(libraryID int)) *Watcher {
	if log == nil {
		log = slog.Default()
	}
	if debounce <= 0 {
		debounce = defaultWatchDebounce
	}
	copied := make([]LibraryWatchTarget, len(targets))
	copy(copied, targets)
	return &Watcher{
		targets:   copied,
		debounce:  debounce,
		log:       log,
		onTrigger: onTrigger,
		timers:    make(map[int]*time.Timer),
	}
}

// Start opens the underlying fsnotify watcher, walks every configured root,
// and begins processing filesystem events.
func (w *Watcher) Start() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.w != nil {
		return nil
	}

	fsw, err := fsnotify.NewWatcher()
	if err != nil {
		return err
	}

	resolved := make([]LibraryWatchTarget, 0, len(w.targets))
	for _, t := range w.targets {
		abs, err := filepath.Abs(t.Path)
		if err != nil {
			w.log.Warn("watcher: abs path failed", "path", t.Path, "err", err)
			continue
		}
		abs = filepath.Clean(abs)
		resolved = append(resolved, LibraryWatchTarget{ID: t.ID, Path: abs})
		if err := w.watchTree(fsw, abs); err != nil {
			w.log.Warn("watcher: initial walk", "libraryId", t.ID, "path", abs, "err", err)
		}
	}

	w.w = fsw
	w.roots = resolved
	w.stopped = false
	stopCh := make(chan struct{})
	w.stopCh = stopCh

	w.wg.Add(1)
	go func() {
		defer w.wg.Done()
		w.loop(fsw.Events, fsw.Errors, stopCh)
	}()
	return nil
}

// Stop closes the watcher, cancels pending debounce timers, and waits for
// background goroutines to exit cleanly.
func (w *Watcher) Stop() {
	w.mu.Lock()
	if w.w == nil {
		w.mu.Unlock()
		return
	}
	w.stopped = true
	for libID, timer := range w.timers {
		if timer.Stop() {
			w.wg.Done()
		}
		delete(w.timers, libID)
	}
	close(w.stopCh)
	_ = w.w.Close()
	w.w = nil
	w.mu.Unlock()

	w.wg.Wait()
}

// AddTarget dynamically registers a library root with the watcher so newly
// created libraries are monitored without restarting the server.
func (w *Watcher) AddTarget(libID int, root string) error {
	if strings.TrimSpace(root) == "" {
		return nil
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		return err
	}
	abs = filepath.Clean(abs)

	w.mu.Lock()
	for i, r := range w.roots {
		if r.Path == abs {
			if r.ID == 0 && libID != 0 {
				w.roots[i].ID = libID
			}
			w.mu.Unlock()
			return nil
		}
	}
	target := LibraryWatchTarget{ID: libID, Path: abs}
	w.targets = append(w.targets, target)
	w.roots = append(w.roots, target)
	fsw := w.w
	stopped := w.stopped
	w.mu.Unlock()

	if fsw != nil && !stopped {
		return w.watchTree(fsw, abs)
	}
	return nil
}

func (w *Watcher) watchTree(fsw *fsnotify.Watcher, root string) error {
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
		if path != root && strings.HasPrefix(d.Name(), ".") {
			return filepath.SkipDir
		}
		if err := fsw.Add(path); err != nil {
			w.log.Debug("watcher: add dir", "path", path, "err", err)
		}
		return nil
	})
}

func (w *Watcher) loop(events <-chan fsnotify.Event, errs <-chan error, stopCh <-chan struct{}) {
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
				w.log.Debug("watcher: error", "err", err)
			}
		}
	}
}

func (w *Watcher) handle(ev fsnotify.Event) {
	if ev.Op == fsnotify.Chmod {
		return
	}
	if isIgnoredWatchPath(ev.Name) {
		return
	}

	w.mu.Lock()
	fsw := w.w
	w.mu.Unlock()
	if fsw == nil {
		return
	}

	switch {
	case ev.Op&fsnotify.Create != 0:
		if fi, err := os.Stat(ev.Name); err == nil && fi.IsDir() {
			if err := w.watchTree(fsw, ev.Name); err != nil {
				w.log.Debug("watcher: add new dir", "path", ev.Name, "err", err)
			}
		}
	case ev.Op&fsnotify.Remove != 0 || ev.Op&fsnotify.Rename != 0:
		_ = fsw.Remove(ev.Name)
	}

	libID, ok := w.libraryIDForPath(ev.Name)
	if !ok {
		return
	}
	w.schedule(libID)
}

func (w *Watcher) libraryIDForPath(path string) (int, bool) {
	clean := filepath.Clean(path)
	w.mu.Lock()
	roots := w.roots
	w.mu.Unlock()

	bestLen := -1
	bestID := 0
	for _, r := range roots {
		if clean == r.Path || strings.HasPrefix(clean, r.Path+string(filepath.Separator)) {
			if len(r.Path) > bestLen {
				bestLen = len(r.Path)
				bestID = r.ID
			}
		}
	}
	return bestID, bestLen >= 0
}

func (w *Watcher) schedule(libraryID int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.stopped {
		return
	}
	if existing, ok := w.timers[libraryID]; ok {
		if existing.Stop() {
			w.wg.Done()
		}
	}
	w.wg.Add(1)
	w.timers[libraryID] = time.AfterFunc(w.debounce, func() {
		defer w.wg.Done()
		w.mu.Lock()
		if w.stopped {
			w.mu.Unlock()
			return
		}
		delete(w.timers, libraryID)
		w.mu.Unlock()

		w.log.Debug("watcher: filesystem change detected; triggering rescan", "libraryId", libraryID)
		if w.onTrigger != nil {
			w.onTrigger(libraryID)
		}
	})
}

func isIgnoredWatchPath(path string) bool {
	base := filepath.Base(path)
	if base == "" || base == "." || base == string(filepath.Separator) {
		return true
	}
	if strings.HasPrefix(base, ".") {
		return true
	}
	lower := strings.ToLower(base)
	for _, suffix := range []string{".tmp", ".part", ".crdownload", ".download", ".swp", ".swo", "~"} {
		if strings.HasSuffix(lower, suffix) {
			return true
		}
	}
	return false
}
