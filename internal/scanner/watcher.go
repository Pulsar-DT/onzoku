package scanner

import (
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/fsnotify/fsnotify"
)

const (
	defaultWatchDebounce     = 5 * time.Second
	defaultWatchDirThreshold = 64
	watchDirQueueSize        = 256
)

// LibraryWatchTarget associates a library ID with its filesystem root path.
type LibraryWatchTarget struct {
	ID   int
	Path string
}

type watchTimer struct {
	timer     *time.Timer
	active    int
	dirtyDirs map[string]struct{}
	overflow  bool
}

// Watcher monitors configured library roots recursively, ignores hidden and
// temporary files, debounces events per library ID, and invokes onTrigger or
// onTriggerDirs.
type Watcher struct {
	targets       []LibraryWatchTarget
	debounce      time.Duration
	log           *slog.Logger
	onTrigger     func(libraryID int)
	onTriggerDirs func(libraryID int, dirs []string)
	maxDirtyDirs  int

	mu           sync.Mutex
	w            *fsnotify.Watcher
	roots        []LibraryWatchTarget // resolved absolute paths
	timers       map[int]*watchTimer
	stopped      bool
	stopCh       chan struct{}
	watchDirCh   chan string
	watchErrOnce sync.Once
	wg           sync.WaitGroup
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
		targets:      copied,
		debounce:     debounce,
		log:          log,
		onTrigger:    onTrigger,
		maxDirtyDirs: defaultWatchDirThreshold,
		timers:       make(map[int]*watchTimer),
	}
}

// SetOnTriggerDirs registers a directory-scoped trigger callback.
// When set, debounced events invoke fn(libraryID, dirs) with the deduplicated
// affected directories, or dirs == nil when the dirty-directory threshold was
// exceeded and a full-library scan should be run instead.
func (w *Watcher) SetOnTriggerDirs(fn func(libraryID int, dirs []string)) {
	w.mu.Lock()
	w.onTriggerDirs = fn
	w.mu.Unlock()
}

// SetMaxDirtyDirs overrides the maximum number of distinct dirty directories
// accumulated per library in a debounce window before falling back to a full
// library scan (dirs == nil).
func (w *Watcher) SetMaxDirtyDirs(n int) {
	w.mu.Lock()
	if n <= 0 {
		w.maxDirtyDirs = defaultWatchDirThreshold
	} else {
		w.maxDirtyDirs = n
	}
	w.mu.Unlock()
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
	watchDirCh := make(chan string, watchDirQueueSize)
	w.watchDirCh = watchDirCh

	w.wg.Add(2)
	go func() {
		defer w.wg.Done()
		w.watchDirLoop(fsw, watchDirCh, stopCh)
	}()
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
	for libID, wt := range w.timers {
		if wt.timer.Stop() {
			wt.active--
			w.wg.Done()
		}
		delete(w.timers, libID)
	}
	close(w.stopCh)
	_ = w.w.Close()
	w.w = nil
	w.watchDirCh = nil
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
			if os.IsPermission(err) || errors.Is(err, fs.ErrPermission) {
				w.log.Warn("watcher: skipping unreadable path", "path", path, "err", err)
				if d != nil && d.IsDir() {
					return filepath.SkipDir
				}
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
			if os.IsNotExist(err) || errors.Is(err, fsnotify.ErrClosed) {
				return nil
			}
			w.watchErrOnce.Do(func() {
				w.log.Warn("watcher: failed to watch directory; real-time updates may be incomplete (on Linux, consider raising fs.inotify.max_user_watches)", "path", path, "err", err)
			})
			w.log.Debug("watcher: add dir", "path", path, "err", err)
		}
		return nil
	})
}

func (w *Watcher) watchDirLoop(fsw *fsnotify.Watcher, dirs <-chan string, stopCh <-chan struct{}) {
	for {
		select {
		case <-stopCh:
			return
		case dir := <-dirs:
			if err := w.watchTree(fsw, dir); err != nil {
				w.log.Debug("watcher: add new dir", "path", dir, "err", err)
			}
		}
	}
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
	watchDirCh := w.watchDirCh
	w.mu.Unlock()
	if fsw == nil {
		return
	}

	isDir := false
	switch {
	case ev.Op&fsnotify.Create != 0:
		if fi, err := os.Stat(ev.Name); err == nil && fi.IsDir() {
			isDir = true
			if watchDirCh != nil {
				select {
				case watchDirCh <- ev.Name:
				default:
					w.log.Warn("watcher: directory watch queue full, skipping recursive watch", "path", ev.Name)
				}
			}
		} else if !isRelevantWatchFile(ev.Name) {
			return
		}
	case ev.Op&fsnotify.Remove != 0 || ev.Op&fsnotify.Rename != 0:
		wasWatchedDir := fsw.Remove(ev.Name) == nil
		if wasWatchedDir {
			isDir = true
		} else if !isRelevantWatchFile(ev.Name) {
			return
		}
	default:
		if !isRelevantWatchFile(ev.Name) {
			return
		}
	}

	libID, ok := w.libraryIDForPath(ev.Name)
	if !ok {
		return
	}
	dirtyDir := filepath.Clean(ev.Name)
	if !isDir {
		dirtyDir = filepath.Clean(filepath.Dir(ev.Name))
	}
	w.scheduleDir(libID, dirtyDir)
}

func (w *Watcher) libraryIDForPath(path string) (int, bool) {
	clean := filepath.Clean(path)
	w.mu.Lock()
	defer w.mu.Unlock()

	bestLen := -1
	bestID := 0
	for _, r := range w.roots {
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
	w.scheduleDir(libraryID, "")
}

func (w *Watcher) recordDirtyDirLocked(wt *watchTimer, dir string) {
	if wt.overflow {
		return
	}
	if dir == "" {
		wt.overflow = true
		wt.dirtyDirs = nil
		return
	}
	if wt.dirtyDirs == nil {
		wt.dirtyDirs = make(map[string]struct{})
	}
	wt.dirtyDirs[dir] = struct{}{}
	limit := w.maxDirtyDirs
	if limit <= 0 {
		limit = defaultWatchDirThreshold
	}
	if len(wt.dirtyDirs) > limit {
		collapsed := collapseDirSet(wt.dirtyDirs)
		if len(collapsed) > limit {
			wt.overflow = true
			wt.dirtyDirs = nil
			return
		}
		wt.dirtyDirs = make(map[string]struct{}, len(collapsed))
		for _, d := range collapsed {
			wt.dirtyDirs[d] = struct{}{}
		}
	}
}

func (w *Watcher) scheduleDir(libraryID int, dir string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.stopped {
		return
	}
	if existing, ok := w.timers[libraryID]; ok {
		w.recordDirtyDirLocked(existing, dir)
		if !existing.timer.Reset(w.debounce) {
			existing.active++
			w.wg.Add(1)
		}
		return
	}
	w.wg.Add(1)
	wt := &watchTimer{active: 1}
	w.recordDirtyDirLocked(wt, dir)
	wt.timer = time.AfterFunc(w.debounce, func() {
		defer w.wg.Done()
		w.mu.Lock()
		wt.active--
		overflow := wt.overflow
		var dirs []string
		if !overflow && len(wt.dirtyDirs) > 0 {
			dirs = collapseDirSet(wt.dirtyDirs)
		}
		wt.dirtyDirs = nil
		wt.overflow = false
		if wt.active == 0 && w.timers[libraryID] == wt {
			delete(w.timers, libraryID)
		}
		stopped := w.stopped
		onTriggerDirs := w.onTriggerDirs
		onTrigger := w.onTrigger
		w.mu.Unlock()
		if stopped {
			return
		}

		if onTriggerDirs != nil {
			if overflow {
				w.log.Debug("watcher: dirty directory threshold exceeded; triggering full rescan", "libraryId", libraryID)
				onTriggerDirs(libraryID, nil)
			} else {
				w.log.Debug("watcher: filesystem change detected; triggering scoped rescan", "libraryId", libraryID, "dirs", len(dirs))
				onTriggerDirs(libraryID, dirs)
			}
			return
		}
		w.log.Debug("watcher: filesystem change detected; triggering rescan", "libraryId", libraryID)
		if onTrigger != nil {
			onTrigger(libraryID)
		}
	})
	w.timers[libraryID] = wt
}

func collapseDirSet(set map[string]struct{}) []string {
	if len(set) == 0 {
		return nil
	}
	all := make([]string, 0, len(set))
	for d := range set {
		all = append(all, filepath.Clean(d))
	}
	return collapseDirs(all)
}

func collapseDirs(dirs []string) []string {
	if len(dirs) <= 1 {
		return dirs
	}
	// Sort shorter paths first so ancestors are always considered before descendants.
	for i := 1; i < len(dirs); i++ {
		cur := dirs[i]
		j := i - 1
		for j >= 0 && (len(dirs[j]) > len(cur) || (len(dirs[j]) == len(cur) && dirs[j] > cur)) {
			dirs[j+1] = dirs[j]
			j--
		}
		dirs[j+1] = cur
	}
	kept := make([]string, 0, len(dirs))
	for _, d := range dirs {
		covered := false
		for _, k := range kept {
			if underRoot(d, k) {
				covered = true
				break
			}
		}
		if !covered {
			kept = append(kept, d)
		}
	}
	// Sort lexicographically for deterministic output.
	for i := 1; i < len(kept); i++ {
		cur := kept[i]
		j := i - 1
		for j >= 0 && kept[j] > cur {
			kept[j+1] = kept[j]
			j--
		}
		kept[j+1] = cur
	}
	return kept
}

func isRelevantWatchFile(path string) bool {
	ext := strings.TrimPrefix(strings.ToLower(filepath.Ext(path)), ".")
	if ext == "" {
		return false
	}
	return Classify(ext) != "other"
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
