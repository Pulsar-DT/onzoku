package scanner

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pulsar-dt/onzoku/internal/db"
	"github.com/pulsar-dt/onzoku/internal/types"
)

const (
	manifestBatch               = 500
	finalizeBatchSize           = 250
	maxScanErrors               = 100
	defaultScopedDirThreshold   = 64
	dirtyAlbumFinalizeThreshold = 64
	artDirName                  = "art"
	variousArtists              = "Various Artists"
)

// Engine drives independent per-library scans over the configured library paths.
type Engine struct {
	store   *db.Store
	paths   []string
	workers int
	batch   int
	dataDir string
	log     *slog.Logger

	mu            sync.Mutex
	active        map[int]bool
	libOf         map[int]int
	pauseReq      map[int]bool
	ingestedFiles map[int]map[string]bool
	ingestedDirs  map[int]map[string]bool
	waitCh         chan struct{}
	writeMu        sync.Mutex
	ingestInFlight atomic.Int64

	bgCtx context.Context
	bgWG  sync.WaitGroup

	caaMu      sync.Mutex
	caaRunning bool
	caaBase    string

	rtMu      sync.Mutex
	rtRunning bool

	OnTracksCommitted func(trackIDs []string)

	OnIngest func(pf *ParsedFile)

	OnScanComplete func()

	OnScanFinished func(libraryID int64, libraryPath string, durationMs int64, hasChanges bool)

	listenBzSyncHook func(ctx context.Context)
	lbSyncMu         sync.Mutex
	lbSyncRunning    bool

	artistInfoHook func(ctx context.Context)
	aiHookMu       sync.Mutex
	aiHookRunning  bool

	albumInfoHook func(ctx context.Context)
	abHookMu      sync.Mutex
	abHookRunning bool

	computeReplayGain bool
	ffmpegPath        string
	computeRGFn       func(ctx context.Context, ffmpegBin, filePath string) (float64, float64, bool)
	rgSem             chan struct{}

	// Unexported test hooks for verifying scoped walks and incremental finalization.
	onWalkDir       func(dir string)
	onFinalizeAlbum func(albumID string)
}

// SetListenBrainzSyncHook registers (nil = clear) the post-scan ListenBrainz loved-sync callback.
func (e *Engine) SetListenBrainzSyncHook(fn func(ctx context.Context)) {
	e.lbSyncMu.Lock()
	e.listenBzSyncHook = fn
	e.lbSyncMu.Unlock()
}

func (e *Engine) StartListenBrainzSync() {
	baseCtx := e.baseCtx()
	if baseCtx.Err() != nil {
		return
	}
	e.lbSyncMu.Lock()
	if e.lbSyncRunning || e.listenBzSyncHook == nil {
		e.lbSyncMu.Unlock()
		return
	}
	e.lbSyncRunning = true
	hook := e.listenBzSyncHook
	e.bgWG.Add(1)
	e.lbSyncMu.Unlock()
	go func() {
		defer e.bgWG.Done()
		defer func() {
			e.lbSyncMu.Lock()
			e.lbSyncRunning = false
			e.lbSyncMu.Unlock()
		}()
		ctx, cancel := context.WithTimeout(baseCtx, 15*time.Minute)
		defer cancel()
		hook(ctx)
	}()
}

// SetArtistInfoHook registers (nil = clear) the post-scan Last.fm artist-info enrichment callback.
func (e *Engine) SetArtistInfoHook(fn func(ctx context.Context)) {
	e.aiHookMu.Lock()
	e.artistInfoHook = fn
	e.aiHookMu.Unlock()
}

func (e *Engine) StartArtistInfo() {
	baseCtx := e.baseCtx()
	if baseCtx.Err() != nil {
		return
	}
	e.aiHookMu.Lock()
	if e.aiHookRunning || e.artistInfoHook == nil {
		e.aiHookMu.Unlock()
		return
	}
	e.aiHookRunning = true
	hook := e.artistInfoHook
	e.bgWG.Add(1)
	e.aiHookMu.Unlock()
	go func() {
		defer e.bgWG.Done()
		defer func() {
			e.aiHookMu.Lock()
			e.aiHookRunning = false
			e.aiHookMu.Unlock()
		}()
		ctx, cancel := context.WithTimeout(baseCtx, 15*time.Minute)
		defer cancel()
		hook(ctx)
	}()
}

// SetAlbumInfoHook registers (nil = clear) the post-scan Last.fm album-info enrichment callback.
func (e *Engine) SetAlbumInfoHook(fn func(ctx context.Context)) {
	e.abHookMu.Lock()
	e.albumInfoHook = fn
	e.abHookMu.Unlock()
}

func (e *Engine) StartAlbumInfo() {
	baseCtx := e.baseCtx()
	if baseCtx.Err() != nil {
		return
	}
	e.abHookMu.Lock()
	if e.abHookRunning || e.albumInfoHook == nil {
		e.abHookMu.Unlock()
		return
	}
	e.abHookRunning = true
	hook := e.albumInfoHook
	e.bgWG.Add(1)
	e.abHookMu.Unlock()
	go func() {
		defer e.bgWG.Done()
		defer func() {
			e.abHookMu.Lock()
			e.abHookRunning = false
			e.abHookMu.Unlock()
		}()
		ctx, cancel := context.WithTimeout(baseCtx, 15*time.Minute)
		defer cancel()
		hook(ctx)
	}()
}

// New creates a scanner engine.
func New(store *db.Store, paths []string, workers, batch int, dataDir string, log *slog.Logger) *Engine {
	if workers <= 0 {
		workers = runtime.NumCPU()
	}
	if batch <= 0 {
		batch = 50
	}
	if log == nil {
		log = slog.Default()
	}
	caaBase := os.Getenv("ONZOKU_CAA_BASE")
	if caaBase == "" {
		caaBase = defaultCAABaseURL
	}
	rgSlots := runtime.NumCPU() / 2
	if rgSlots < 1 {
		rgSlots = 1
	}
	return &Engine{
		store: store, paths: paths, workers: workers, batch: batch,
		dataDir: dataDir, log: log, active: map[int]bool{},
		libOf: map[int]int{}, pauseReq: map[int]bool{},
		ingestedFiles: map[int]map[string]bool{},
		ingestedDirs:  map[int]map[string]bool{},
		caaBase:       caaBase,
		rgSem:         make(chan struct{}, rgSlots),
	}
}

// SetContext sets the parent context for background enrichers (cancelled on server shutdown).
func (e *Engine) SetContext(ctx context.Context) {
	e.mu.Lock()
	e.bgCtx = ctx
	e.mu.Unlock()
}

func (e *Engine) baseCtx() context.Context {
	e.mu.Lock()
	ctx := e.bgCtx
	e.mu.Unlock()
	if ctx != nil {
		return ctx
	}
	return context.Background()
}

// WaitBackground blocks until all background enricher goroutines have finished.
func (e *Engine) WaitBackground() {
	e.bgWG.Wait()
}

// SetCAABase applies the resolved CAA endpoint override.
func (e *Engine) SetCAABase(base string) {
	if base != "" {
		e.caaBase = base
	}
}

func (e *Engine) Resume(ctx context.Context) (int, error) {
	if paused, err := e.store.Scanner.ListPausedScans(ctx); err != nil {
		return 0, err
	} else if len(paused) > 0 {
		libs, err := e.store.Scanner.ListLibraries(ctx)
		if err != nil {
			return 0, err
		}
		byID := map[int]string{}
		for _, l := range libs {
			byID[l.ID] = l.Path
		}
		gone := 0
		for _, r := range paused {
			if byID[r.LibraryID] == "" {
				_ = e.store.Scanner.InterruptScan(ctx, r.ID, time.Now())
				gone++
			}
		}
		e.log.Info("paused scan(s) from previous boot kept", "kept", len(paused)-gone, "interrupted", gone)
	}

	active, err := e.store.Scanner.ListActiveScans(ctx)
	if err != nil {
		return 0, err
	}
	if len(active) == 0 {
		return 0, e.store.Scanner.ResetLibraryFlags(ctx)
	}
	libs, err := e.store.Scanner.ListLibraries(ctx)
	if err != nil {
		return 0, err
	}
	byID := map[int]string{}
	for _, l := range libs {
		byID[l.ID] = l.Path
	}
	if err := e.store.Scanner.ResetLibraryFlags(ctx); err != nil {
		return 0, err
	}
	n := 0
	for _, r := range active {
		root := byID[r.LibraryID]
		if root == "" {
			_ = e.store.Scanner.InterruptScan(ctx, r.ID, time.Now())
			continue
		}
		e.begin(r.ID, r.LibraryID, root)
		n++
	}
	e.log.Info("resumed scan(s) from previous boot", "count", n)
	return n, nil
}

// Start begins a scan for every configured library (boot, interval rescan, inotify, standard startScan).
func (e *Engine) Start(ctx context.Context) ([]int, error) {
	started, _, err := e.Trigger(ctx, 0)
	return started, err
}

// ErrLibraryUnknown is returned when a per-library action targets an id with no library row (handlers map it to error 70).
var ErrLibraryUnknown = errors.New("unknown library")

func (e *Engine) triggerRoots(ctx context.Context, libraryID int) ([]string, error) {
	if libraryID == 0 {
		return e.paths, nil
	}
	lib, err := e.store.Core.GetLibrary(ctx, libraryID)
	if err != nil {
		return nil, fmt.Errorf("get library %d: %w", libraryID, err)
	}
	if lib == nil {
		return nil, fmt.Errorf("get library %d: %w", libraryID, ErrLibraryUnknown)
	}
	return []string{lib.Path}, nil
}

// Trigger starts scans for the target libraries.
func (e *Engine) Trigger(ctx context.Context, libraryID int) (started, resumed []int, err error) {
	return e.trigger(ctx, libraryID, false, nil)
}

// TriggerDirs starts a directory-scoped incremental scan for the affected
// directories under the target library (or libraries when libraryID == 0).
// If dirs is empty, contains a library root itself, or exceeds the dirty
// directory threshold, it transparently falls back to a full-library scan.
func (e *Engine) TriggerDirs(ctx context.Context, libraryID int, dirs []string) (started, resumed []int, err error) {
	if len(dirs) == 0 {
		return e.trigger(ctx, libraryID, false, nil)
	}
	return e.trigger(ctx, libraryID, false, dirs)
}

func (e *Engine) trigger(ctx context.Context, libraryID int, forced bool, dirs []string) (started, resumed []int, err error) {
	roots, err := e.triggerRoots(ctx, libraryID)
	if err != nil {
		return nil, nil, err
	}
	e.writeMu.Lock()
	defer e.writeMu.Unlock()
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, p := range roots {
		abs, err := filepath.Abs(p)
		if err != nil {
			return started, resumed, fmt.Errorf("abs %q: %w", p, err)
		}
		abs = filepath.Clean(abs)
		var scopedDirs []string
		if !forced && len(dirs) > 0 {
			var fullFallback bool
			scopedDirs, fullFallback = normalizeScopedDirs(abs, dirs, defaultScopedDirThreshold)
			if !fullFallback && len(scopedDirs) == 0 {
				// None of the requested directories belong to this library root.
				continue
			}
		}
		info, err := os.Stat(abs)
		if err != nil {
			e.log.Warn("library path missing, skipping", "path", abs, "err", err)
			continue
		}
		if !info.IsDir() {
			e.log.Warn("library path is not a directory, skipping", "path", abs)
			continue
		}
		libID, err := e.store.Scanner.UpsertLibrary(ctx, filepath.Base(abs), abs)
		if err != nil {
			return started, resumed, fmt.Errorf("upsert library %q: %w", abs, err)
		}
		id, err := e.store.Scanner.ActiveScanForLibrary(ctx, libID)
		if err != nil {
			return started, resumed, fmt.Errorf("active scan for library %d: %w", libID, err)
		}
		switch {
		case id == 0:
			if forced {
				if _, err := e.store.Scanner.ClearLibraryManifest(ctx, abs); err != nil {
					return started, resumed, fmt.Errorf("clear manifest %q: %w", abs, err)
				}
			}
			rowID, err := e.store.Scanner.InsertScanRow(ctx, time.Now(), libID)
			if err != nil {
				return started, resumed, fmt.Errorf("insert scan row: %w", err)
			}
			e.beginLocked(rowID, libID, abs, forced, scopedDirs)
			started = append(started, rowID)
			if len(scopedDirs) > 0 {
				e.log.Info("scoped scan started", "id", rowID, "library", abs, "dirs", len(scopedDirs))
			} else {
				e.log.Info("scan started", "id", rowID, "library", abs)
			}
		case id > 0:
			if e.active[id] {
				continue
			}
			row, err := e.store.Scanner.GetScanRow(ctx, id)
			if err != nil {
				return started, resumed, fmt.Errorf("get scan row %d: %w", id, err)
			}
			if row == nil || row.Status == "scanning" {
				continue
			}
			if forced {
				if _, err := e.store.Scanner.ClearLibraryManifest(ctx, abs); err != nil {
					return started, resumed, fmt.Errorf("clear manifest %q: %w", abs, err)
				}
			}
			if err := e.store.Scanner.ResumeScan(ctx, id); err != nil {
				return started, resumed, fmt.Errorf("resume scan %d: %w", id, err)
			}
			delete(e.pauseReq, id)
			// Resuming a previously paused scan always runs full-library to finish any skipped work.
			e.beginLocked(id, libID, abs, forced, nil)
			resumed = append(resumed, id)
			e.log.Info("scan resumed", "id", id, "library", abs)
		}
	}
	return started, resumed, nil
}

// Pause requests a pause for the in-flight scans of the target libraries.
func (e *Engine) Pause(ctx context.Context, libraryID int) (int, error) {
	if _, err := e.triggerRoots(ctx, libraryID); err != nil {
		return 0, err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	n := 0
	for id := range e.active {
		if libraryID != 0 && e.libOf[id] != libraryID {
			continue
		}
		e.pauseReq[id] = true
		n++
	}
	return n, nil
}

// Force clears the target libraries' manifest rows, so the scan diffs every file as new, then triggers.
func (e *Engine) Force(ctx context.Context, libraryID int) (started, resumed []int, err error) {
	return e.trigger(ctx, libraryID, true, nil)
}

func (e *Engine) pauseTripped(scanID int) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.pauseReq[scanID]
}

func (e *Engine) pauseScan(ctx context.Context, scanID int) {
	if err := e.store.Scanner.PauseScan(ctx, scanID); err != nil {
		e.log.Error("pause scan row", "id", scanID, "err", err)
		return
	}
	e.log.Info("scan paused", "id", scanID)
}

// Wait blocks until no scan is in flight.
func (e *Engine) Wait() {
	e.mu.Lock()
	ch := e.waitCh
	e.mu.Unlock()
	if ch != nil {
		<-ch
	}
}

// Running reports whether any scan is in flight.
func (e *Engine) Running() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.active) > 0
}

func (e *Engine) begin(id, libID int, root string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.beginLocked(id, libID, root, false, nil)
}

func (e *Engine) beginLocked(id, libID int, root string, forced bool, scopedDirs []string) {
	e.active[id] = true
	e.libOf[id] = libID
	if e.ingestedFiles == nil {
		e.ingestedFiles = map[int]map[string]bool{}
	}
	if e.ingestedDirs == nil {
		e.ingestedDirs = map[int]map[string]bool{}
	}
	e.ingestedFiles[id] = map[string]bool{}
	e.ingestedDirs[id] = map[string]bool{}
	if e.waitCh == nil {
		e.waitCh = make(chan struct{})
	}
	go e.run(id, root, forced, scopedDirs)
}

func (e *Engine) end(id int) {
	e.mu.Lock()
	delete(e.active, id)
	delete(e.libOf, id)
	delete(e.pauseReq, id)
	delete(e.ingestedFiles, id)
	delete(e.ingestedDirs, id)
	if len(e.active) == 0 && e.waitCh != nil {
		close(e.waitCh)
		e.waitCh = nil
	}
	e.mu.Unlock()
}

func (e *Engine) recordIngested(absPath string) {
	if absPath == "" {
		return
	}
	cleanFile := filepath.Clean(absPath)
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(e.active) == 0 {
		return
	}
	for id := range e.active {
		if e.ingestedFiles[id] == nil {
			e.ingestedFiles[id] = map[string]bool{}
		}
		e.ingestedFiles[id][cleanFile] = true
		if e.ingestedDirs[id] == nil {
			e.ingestedDirs[id] = map[string]bool{}
		}
		for dir := filepath.Dir(cleanFile); ; {
			e.ingestedDirs[id][dir] = true
			parent := filepath.Dir(dir)
			if parent == dir {
				break
			}
			dir = parent
		}
	}
}

func (e *Engine) mergeIngestedIntoKeep(scanID int, root string, keepFiles, keepDirs map[string]bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for p := range e.ingestedFiles[scanID] {
		if underRoot(p, root) {
			keepFiles[p] = true
		}
	}
	for d := range e.ingestedDirs[scanID] {
		if underRoot(d, root) {
			keepDirs[d] = true
		}
	}
}

func (e *Engine) Status(ctx context.Context) (*types.ScanStatus, error) {
	rows, err := e.store.Scanner.LatestPerLibrary(ctx)
	if err != nil {
		return nil, err
	}
	count, err := e.store.Scanner.CountMediaFiles(ctx)
	if err != nil {
		return nil, err
	}
	st := &types.ScanStatus{Count: count}
	if len(rows) == 0 {
		return st, nil
	}
	var last time.Time
	for _, r := range rows {
		st.Processed += r.Processed
		st.Total += r.Total
		st.Errors = append(st.Errors, parseErrors(r.ErrorsJSON)...)
		if r.Status == "scanning" {
			st.Scanning = true
			st.Phase = r.Phase
			continue
		}
		if r.FinishedAt.Valid && r.FinishedAt.Time.After(last) {
			last = r.FinishedAt.Time
		}
	}
	if !st.Scanning && !last.IsZero() {
		st.LastScan = last.UTC().Format(time.RFC3339)
	}
	return st, nil
}

func parseErrors(b []byte) []string {
	var out []string
	if len(b) == 0 {
		return nil
	}
	if err := json.Unmarshal(b, &out); err != nil {
		return nil
	}
	return out
}

func (e *Engine) run(scanID int, root string, forced bool, scopedDirs []string) {
	ctx := context.Background()
	defer e.end(scanID)

	start := time.Now()
	isScoped := len(scopedDirs) > 0 && !forced
	inScope := func(p string) bool {
		if isScoped {
			return underAnyDir(p, scopedDirs)
		}
		return underRoot(p, root)
	}

	oldAll, err := e.store.Scanner.ListScanFiles(ctx)
	if err != nil {
		e.log.Error("scan: list manifest", "id", scanID, "err", err)
		e.failScan(ctx, scanID, "snapshot: "+err.Error())
		return
	}
	oldMine := make([]db.ScanFileRow, 0, len(oldAll))
	for _, r := range oldAll {
		if inScope(r.Path) {
			oldMine = append(oldMine, r)
		}
	}
	tracksAll, err := e.store.Scanner.ListMediaFiles(ctx)
	if err != nil {
		e.log.Error("scan: list media files", "id", scanID, "err", err)
		e.failScan(ctx, scanID, "snapshot: "+err.Error())
		return
	}
	tracksMine := make(map[string]string, len(tracksAll))
	albumByTrackID := make(map[string]string, len(tracksAll))
	for p, t := range tracksAll {
		if inScope(p) {
			tracksMine[p] = t.ID
			if t.AlbumID.Valid && t.AlbumID.String != "" {
				albumByTrackID[t.ID] = t.AlbumID.String
			}
		}
	}

	var walk *walkResult
	if isScoped {
		walk, err = e.walkScoped(ctx, root, scopedDirs)
	} else {
		walk, err = e.walk(ctx, root)
	}
	if err != nil {
		e.log.Error("scan walk failed", "id", scanID, "err", err)
		e.failScan(ctx, scanID, "walk: "+err.Error())
		return
	}

	plan := diff(oldMine, walk.rows, tracksMine)
	errs := &scanErrors{}
	if tripped, err := e.resolveAmbiguous(ctx, scanID, plan); err != nil {
		errs.add("hash: " + err.Error())
	} else if tripped {
		e.pauseScan(ctx, scanID)
		return
	}

	libIDForScan, _ := e.store.Scanner.LibraryIDByPath(ctx, root)
	reparseIDs, preParsed := e.reconcileMetadataMoves(ctx, libIDForScan, plan, tracksMine, walk.lrcFiles)

	e.writeMu.Lock()
	_ = e.store.Scanner.MarkWalkDone(ctx, scanID, plan.total())
	e.writeMu.Unlock()

	albums := map[string]AlbumRef{}
	e.execMoves(ctx, scanID, plan, tracksMine, errs)
	e.execDeletes(ctx, scanID, plan, errs)
	if tripped := e.execParse(ctx, scanID, plan, walk, albums, errs, tracksMine, reparseIDs, preParsed); tripped {
		e.writeMu.Lock()
		e.pauseScan(ctx, scanID)
		e.writeMu.Unlock()
		return
	}
	e.execLyrics(ctx, scanID, plan, tracksMine, errs)
	e.log.Info("work items", "id", scanID,
		"add", len(plan.Add), "reparse", len(plan.Reparse),
		"moved", len(plan.Move), "deleted", len(plan.Delete),
		"lyrics", len(plan.Lyrics), "covers", len(plan.Cover), "skipped", plan.Skipped)

	keepFiles := make(map[string]bool, len(walk.files))
	for p := range walk.files {
		keepFiles[p] = true
	}
	keepDirs := make(map[string]bool, len(walk.dirs))
	for d := range walk.dirs {
		keepDirs[d] = true
	}
	e.writeMu.Lock()
	e.mergeIngestedIntoKeep(scanID, root, keepFiles, keepDirs)
	if isScoped {
		var totalRemoved int64
		for _, sd := range scopedDirs {
			if removed, err := e.store.Scanner.DeleteScanFilesNotIn(ctx, sd, keepFiles); err == nil {
				totalRemoved += removed
			} else {
				e.log.Error("delete stale manifest rows", "dir", sd, "err", err)
			}
			if _, err := e.store.Scanner.DeleteFoldersNotIn(ctx, sd, keepDirs); err != nil {
				e.log.Error("delete stale folders", "dir", sd, "err", err)
			}
			if !keepDirs[sd] && sd != root {
				if _, err := e.store.DB().ExecContext(ctx, `DELETE FROM folder WHERE id = ?`, sd); err != nil {
					e.log.Error("delete removed scoped folder", "dir", sd, "err", err)
				}
			}
		}
		if totalRemoved > 0 {
			e.log.Info("stale manifest rows deleted", "files", totalRemoved)
		}
	} else {
		if removed, err := e.store.Scanner.DeleteScanFilesNotIn(ctx, root, keepFiles); err == nil && removed > 0 {
			e.log.Info("stale manifest rows deleted", "files", removed)
		} else if err != nil {
			e.log.Error("delete stale manifest rows", "err", err)
		}
		if _, err := e.store.Scanner.DeleteFoldersNotIn(ctx, root, keepDirs); err != nil {
			e.log.Error("delete stale folders", "err", err)
		}
	}
	if !isScoped || len(plan.Delete) > 0 || len(plan.Reparse) > 0 || forced {
		if _, err := e.store.Scanner.DeleteOrphanAlbums(ctx); err != nil {
			e.log.Error("delete orphan albums", "err", err)
		}
		if _, err := e.store.Scanner.DeleteOrphanArtists(ctx); err != nil {
			e.log.Error("delete orphan artists", "err", err)
		}
	}
	e.writeMu.Unlock()

	hasChanges := plan.total() > 0 || forced
	if hasChanges {
		var dirtyAlbums map[string]bool
		if !forced {
			dirtyAlbums = e.collectDirtyAlbums(ctx, plan, albums, tracksAll, albumByTrackID)
		}
		if err := e.finalize(ctx, scanID, walk, errs, albums, dirtyAlbums); err != nil {
			e.log.Error("scan finalize failed", "id", scanID, "err", err)
		}
		if tripped := e.coversPhase(ctx, scanID, dirtyAlbums, len(plan.Delete) > 0); tripped {
			e.writeMu.Lock()
			e.pauseScan(ctx, scanID)
			e.writeMu.Unlock()
			return
		}
		if len(plan.Cover) > 0 {
			e.writeMu.Lock()
			_ = e.store.Scanner.BumpProcessed(ctx, scanID, len(plan.Cover))
			e.writeMu.Unlock()
		}
	} else {
		e.writeMu.Lock()
		if err := e.updateLibraryStats(ctx, walk.root, time.Now()); err != nil {
			e.log.Error("scan library stats update failed", "id", scanID, "err", err)
		}
		e.writeMu.Unlock()
	}

	if len(errs.snapshot()) > 0 {
		e.writeMu.Lock()
		_ = e.store.Scanner.SetErrors(ctx, scanID, mustJSON(errs.snapshot()))
		e.writeMu.Unlock()
	}
	e.syncM3UPlaylists(ctx, libIDForScan, walk)
	e.syncCueSheets(ctx, libIDForScan, walk)
	if hasChanges && e.OnScanComplete != nil {
		e.OnScanComplete()
	}
	e.writeMu.Lock()
	_ = e.store.Scanner.Complete(ctx, scanID, time.Now())
	e.writeMu.Unlock()
	elapsedMs := time.Since(start).Milliseconds()
	e.log.Info("scan complete", "id", scanID, "library", root, "ms", elapsedMs)
	if e.OnScanFinished != nil {
		e.OnScanFinished(int64(libIDForScan), root, elapsedMs, hasChanges)
	}
	e.StartCAAFill()
	e.StartListenBrainzSync()
	e.StartArtistInfo()
	e.StartAlbumInfo()
	e.StartReleaseTypeEnrich()
}

func (e *Engine) collectDirtyAlbums(ctx context.Context, plan *Plan, parsedAlbums map[string]AlbumRef, tracksAll map[string]db.TrackRef, albumByTrackID map[string]string) map[string]bool {
	dirty := make(map[string]bool, len(parsedAlbums))
	for id := range parsedAlbums {
		if id != "" {
			dirty[id] = true
		}
	}
	for _, p := range plan.Reparse {
		if t, ok := tracksAll[p]; ok && t.AlbumID.Valid && t.AlbumID.String != "" {
			dirty[t.AlbumID.String] = true
		}
	}
	for _, m := range plan.Move {
		if id := albumByTrackID[m.TrackID]; id != "" {
			dirty[id] = true
		}
	}
	for _, d := range plan.Delete {
		if id := albumByTrackID[d.TrackID]; id != "" {
			dirty[id] = true
		}
	}
	if len(plan.Cover) > 0 {
		dirs := make(map[string]bool, len(plan.Cover))
		for _, c := range plan.Cover {
			dirs[filepath.Dir(c.Path)] = true
		}
		for dir := range dirs {
			ids, err := e.store.Scanner.AlbumsForFolder(ctx, dir)
			if err != nil {
				e.log.Warn("covers: albums for folder", "dir", dir, "err", err)
				continue
			}
			for _, id := range ids {
				if id != "" {
					dirty[id] = true
				}
			}
		}
	}
	return dirty
}

func (e *Engine) failScan(ctx context.Context, id int, msg string) {
	_ = e.store.Scanner.SetErrors(ctx, id, mustJSON([]string{msg}))
	_ = e.store.Scanner.InterruptScan(ctx, id, time.Now())
}

func underRoot(path, root string) bool {
	return path == root || strings.HasPrefix(path, root+string(filepath.Separator))
}

func underAnyDir(path string, dirs []string) bool {
	for _, d := range dirs {
		if underRoot(path, d) {
			return true
		}
	}
	return false
}

// normalizeScopedDirs filters dirs to those under root, collapses redundant
// descendant directories, and reports fullFallback=true if root itself is
// targeted or more than maxDirs distinct directories remain.
func normalizeScopedDirs(root string, dirs []string, maxDirs int) ([]string, bool) {
	cleanRoot := filepath.Clean(root)
	filtered := make([]string, 0, len(dirs))
	for _, d := range dirs {
		if strings.TrimSpace(d) == "" {
			continue
		}
		cd := filepath.Clean(d)
		if !filepath.IsAbs(cd) {
			if abs, err := filepath.Abs(cd); err == nil {
				cd = filepath.Clean(abs)
			}
		}
		if !underRoot(cd, cleanRoot) {
			continue
		}
		if cd == cleanRoot {
			return nil, true
		}
		filtered = append(filtered, cd)
	}
	if len(filtered) == 0 {
		return nil, false
	}
	kept := collapseDirs(filtered)
	if maxDirs > 0 && len(kept) > maxDirs {
		return nil, true
	}
	return kept, false
}

type walkResult struct {
	root       string
	scopedDirs []string
	audio      []string
	rows       []db.ScanFileRow
	fileCount  int
	files      map[string]bool
	dirs       map[string]bool
	dirCounts  map[string]int
	artByDir   map[string][]string
	lrcFiles   map[string]string
	m3uFiles   []string
	cueFiles   []string
}

func (e *Engine) walk(ctx context.Context, root string) (*walkResult, error) {
	return e.walkDirs(ctx, root, nil)
}

func (e *Engine) walkScoped(ctx context.Context, root string, scopedDirs []string) (*walkResult, error) {
	return e.walkDirs(ctx, root, scopedDirs)
}

func (e *Engine) walkDirs(ctx context.Context, root string, scopedDirs []string) (*walkResult, error) {
	res := &walkResult{
		root: root, scopedDirs: scopedDirs, dirs: map[string]bool{}, dirCounts: map[string]int{},
		files: map[string]bool{}, artByDir: map[string][]string{},
		lrcFiles: map[string]string{},
	}

	libID, err := e.store.Scanner.UpsertLibrary(ctx, filepath.Base(root), root)
	if err != nil {
		return nil, fmt.Errorf("upsert library %q: %w", root, err)
	}
	lib, gerr := e.store.Core.GetLibrary(ctx, libID)
	if gerr != nil || lib == nil {
		return nil, fmt.Errorf("get library %d: %v", libID, gerr)
	}
	users, err := e.store.Users.GetAllUsers(ctx)
	if err != nil {
		return nil, fmt.Errorf("list users: %w", err)
	}
	for _, u := range users {
		if lib.UserID != "" && u.ID != lib.UserID {
			continue
		}
		if err := e.store.Users.GrantLibraryAccess(ctx, u.ID, libID); err != nil {
			return nil, fmt.Errorf("grant library access: %w", err)
		}
	}
	if err := e.store.Scanner.FlagLibraryScanning(ctx, libID); err != nil {
		e.log.Warn("flag library scanning", "lib", libID, "err", err)
	}

	type folderRow struct {
		path, parent, name string
	}
	folders := make([]folderRow, 0, manifestBatch)
	flushFolders := func() error {
		if len(folders) == 0 {
			return nil
		}
		batch := folders
		folders = make([]folderRow, 0, manifestBatch)
		e.writeMu.Lock()
		err := e.store.ExecTx(ctx, func(ts *db.Store) error {
			for _, f := range batch {
				if err := ts.Scanner.UpsertFolder(ctx, f.path, libID, f.parent, f.name); err != nil {
					return err
				}
			}
			return nil
		})
		e.writeMu.Unlock()
		return err
	}

	manifest := make([]db.ScanFileRow, 0, manifestBatch)
	flush := func() error {
		if len(manifest) == 0 {
			return nil
		}
		rows := manifest
		manifest = make([]db.ScanFileRow, 0, manifestBatch)
		e.writeMu.Lock()
		err := e.store.ExecTx(ctx, func(ts *db.Store) error {
			for _, row := range rows {
				if err := ts.Scanner.UpsertScanFile(ctx, row); err != nil {
					return err
				}
			}
			return nil
		})
		e.writeMu.Unlock()
		return err
	}

	walkRoot := root
	if resolved, err := filepath.EvalSymlinks(root); err == nil && resolved != "" {
		walkRoot = resolved
	}

	walkTarget := func(target string) error {
		wt := target
		if walkRoot != root {
			if rel, relErr := filepath.Rel(root, target); relErr == nil {
				if rel == "." {
					wt = walkRoot
				} else {
					wt = filepath.Join(walkRoot, rel)
				}
			}
		}
		if target != root {
			if _, statErr := os.Lstat(wt); statErr != nil {
				if os.IsNotExist(statErr) {
					return nil
				}
			}
		}
		return filepath.WalkDir(wt, func(walkPath string, d fs.DirEntry, err error) error {
			path := walkPath
			if walkRoot != root {
				rel, relErr := filepath.Rel(walkRoot, walkPath)
				if relErr != nil {
					return relErr
				}
				if rel == "." {
					path = root
				} else {
					path = filepath.Join(root, rel)
				}
			}
			if err != nil {
				if os.IsNotExist(err) {
					return nil
				}
				if os.IsPermission(err) || errors.Is(err, fs.ErrPermission) {
					e.log.Warn("scan: skipping unreadable path", "path", path, "err", err)
					if d != nil && d.IsDir() {
						return filepath.SkipDir
					}
					return nil
				}
				return err
			}
			name := d.Name()
			if path == root {
				name = filepath.Base(root)
			}
			if path != root && strings.HasPrefix(name, ".") {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			if d.IsDir() {
				if e.onWalkDir != nil {
					e.onWalkDir(path)
				}
				res.dirs[path] = true
				parent := ""
				if path != root {
					parent = filepath.Dir(path)
				}
				folders = append(folders, folderRow{path: path, parent: parent, name: name})
				if len(folders) >= manifestBatch {
					if err := flushFolders(); err != nil {
						return fmt.Errorf("upsert folders: %w", err)
					}
				}
				return nil
			}
			var fi fs.FileInfo
			if d.Type()&fs.ModeSymlink != 0 {
				fi, err = os.Stat(path)
				if err != nil {
					if !os.IsNotExist(err) {
						e.log.Warn("scan: skipping unreadable symlink", "path", path, "err", err)
					}
					return nil
				}
				if fi.IsDir() {
					return nil
				}
			} else {
				fi, err = d.Info()
				if err != nil {
					return nil
				}
			}
			ext := strings.TrimPrefix(strings.ToLower(filepath.Ext(path)), ".")
			res.fileCount++
			res.files[path] = true
			row := db.ScanFileRow{
				Path:  path,
				Type:  Classify(ext),
				Mtime: fi.ModTime().Unix(),
				Size:  fi.Size(),
			}
			res.rows = append(res.rows, row)
			manifest = append(manifest, row)
			if len(manifest) >= manifestBatch {
				if err := flush(); err != nil {
					return fmt.Errorf("manifest flush: %w", err)
				}
			}
			switch row.Type {
			case "audio":
				res.audio = append(res.audio, path)
				res.dirCounts[filepath.Dir(path)]++
			case "art":
				res.artByDir[filepath.Dir(path)] = append(res.artByDir[filepath.Dir(path)], path)
			case "lrc":
				addLRCFile(res.lrcFiles, path)
			case "playlist":
				res.m3uFiles = append(res.m3uFiles, path)
			case "cue":
				res.cueFiles = append(res.cueFiles, path)
			}
			return nil
		})
	}

	if len(scopedDirs) == 0 {
		if walkErr := walkTarget(root); walkErr != nil {
			return nil, fmt.Errorf("walk %q: %w", root, walkErr)
		}
	} else {
		// Ensure missing ancestor folders between each scoped directory and root exist
		// without resetting num_audio_files on already-indexed ancestor folders.
		seenAncestors := map[string]bool{}
		for _, sd := range scopedDirs {
			for p := filepath.Dir(sd); underRoot(p, root); {
				if seenAncestors[p] {
					break
				}
				seenAncestors[p] = true
				if fi, statErr := os.Stat(p); statErr == nil && fi.IsDir() {
					var exists int
					if err := e.store.DB().QueryRowContext(ctx, `SELECT 1 FROM folder WHERE id = ?`, p).Scan(&exists); err != nil {
						parent := ""
						if p != root {
							parent = filepath.Dir(p)
						}
						folders = append(folders, folderRow{path: p, parent: parent, name: filepath.Base(p)})
					}
				}
				if p == root {
					break
				}
				next := filepath.Dir(p)
				if next == p {
					break
				}
				p = next
			}
		}
		for _, sd := range scopedDirs {
			if walkErr := walkTarget(sd); walkErr != nil {
				return nil, fmt.Errorf("walk scoped %q: %w", sd, walkErr)
			}
		}
	}
	if err := flushFolders(); err != nil {
		return nil, err
	}
	if err := flush(); err != nil {
		return nil, err
	}
	if len(scopedDirs) > 0 {
		e.log.Info("scoped scan walk complete", "library", root, "dirs", len(scopedDirs), "audio", len(res.audio), "files", res.fileCount)
	} else {
		e.log.Info("scan walk complete", "library", root, "audio", len(res.audio), "files", res.fileCount)
	}
	return res, nil
}

type scanErrors struct {
	mu   sync.Mutex
	list []string
}

func (s *scanErrors) add(msg string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.list) < maxScanErrors {
		s.list = append(s.list, msg)
	}
}

func (s *scanErrors) snapshot() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, len(s.list))
	copy(out, s.list)
	return out
}

func extractArt(dataDir, trackID, ext string, data []byte) (string, error) {
	if err := validateCoverImage(data); err != nil {
		return "", err
	}
	dir := filepath.Join(dataDir, artDirName)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	p := filepath.Join(dir, trackID+"."+ext)
	if err := writeFileAtomic(p, data, 0o644); err != nil {
		return "", err
	}
	return p, nil
}

func (e *Engine) reconcileMetadataMoves(ctx context.Context, libID int, plan *Plan, tracks map[string]string, lrcFiles map[string]string) (map[string]string, map[string]*ParsedFile) {
	reparseIDs := map[string]string{}
	preParsed := map[string]*ParsedFile{}
	if libID <= 0 || len(plan.Delete) == 0 || len(plan.Add) == 0 {
		return reparseIDs, preParsed
	}

	allCands, err := e.store.Scanner.ListLibraryTrackMatchCandidates(ctx, libID)
	if err != nil || len(allCands) == 0 {
		return reparseIDs, preParsed
	}
	byID := make(map[string]db.TrackMatchCandidate, len(allCands))
	for _, c := range allCands {
		byID[c.ID] = c
	}

	delCands := make([]db.TrackMatchCandidate, 0, len(plan.Delete))
	for _, d := range plan.Delete {
		id := d.TrackID
		if id == "" {
			id = tracks[d.Path]
		}
		if c, ok := byID[id]; ok {
			delCands = append(delCands, c)
		}
	}
	if len(delCands) == 0 {
		return reparseIDs, preParsed
	}

	idx := newTrackMatchIndex(delCands)
	usedDel := map[string]bool{}
	keptAdd := make([]string, 0, len(plan.Add))
	for _, addPath := range plan.Add {
		pf, err := parseFile(addPath)
		if err != nil || pf == nil {
			keptAdd = append(keptAdd, addPath)
			continue
		}
		// Never retain embedded art buffers across the entire plan.Add slice.
		// Tracks with embedded art will be re-parsed in execParse's bounded
		// worker pool so art extraction still runs without OOMing.
		hadArt := len(pf.ArtBytes) > 0 || len(pf.DiscArtBytes) > 0
		pf.ArtBytes = nil
		pf.DiscArtBytes = nil
		if !hadArt {
			if lrcPath, text, ok := readSidecarLRCKnown(addPath, lrcFiles); ok {
				pf.SidecarPath = lrcPath
				pf.SidecarText = text
			}
			preParsed[addPath] = pf
		}

		if m := idx.MatchAndConsume(pf); m != nil {
			usedDel[m.ID] = true
			reparseIDs[addPath] = m.ID
			plan.Move = append(plan.Move, WorkItem{Kind: WorkMove, Path: addPath, TrackID: m.ID})
			plan.Reparse = append(plan.Reparse, addPath)
			continue
		}
		keptAdd = append(keptAdd, addPath)
	}
	if len(usedDel) > 0 {
		plan.Add = keptAdd
		keptDel := make([]WorkItem, 0, len(plan.Delete)-len(usedDel))
		for _, d := range plan.Delete {
			id := d.TrackID
			if id == "" {
				id = tracks[d.Path]
			}
			if !usedDel[id] {
				keptDel = append(keptDel, d)
			}
		}
		plan.Delete = keptDel
	}
	return reparseIDs, preParsed
}

func (e *Engine) execParse(ctx context.Context, scanID int, plan *Plan, walk *walkResult, albums map[string]AlbumRef, errs *scanErrors, tracks, reparseIDs map[string]string, preParsed map[string]*ParsedFile) (tripped bool) {
	paths := make([]string, 0, len(plan.Add)+len(plan.Reparse))
	paths = append(paths, plan.Add...)
	paths = append(paths, plan.Reparse...)
	if len(paths) == 0 {
		return
	}

	e.writeMu.Lock()
	libID, err := e.store.Scanner.UpsertLibrary(ctx, filepath.Base(walk.root), walk.root)
	e.writeMu.Unlock()
	if err != nil {
		errs.add("lib: " + err.Error())
		return
	}

	lrcFiles := walk.lrcFiles
	if lrcFiles == nil {
		lrcFiles = make(map[string]string)
		for _, row := range walk.rows {
			if row.Type == "lrc" {
				addLRCFile(lrcFiles, row.Path)
			}
		}
	}
	reparseSet := make(map[string]bool, len(plan.Reparse))
	for _, p := range plan.Reparse {
		reparseSet[p] = true
	}

	parseCtx, cancelParse := context.WithCancel(ctx)
	jobs := make(chan string, e.workers*2)
	type result struct {
		path string
		pf   *ParsedFile
		err  error
	}
	results := make(chan result, e.workers*2)

	var wg sync.WaitGroup
	for i := 0; i < e.workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-parseCtx.Done():
					return
				case path, ok := <-jobs:
					if !ok {
						return
					}
					if parseCtx.Err() != nil {
						return
					}
					var pf *ParsedFile
					var err error
					if cached, ok := preParsed[path]; ok {
						pf = cached
					} else {
						pf, err = parseFile(path)
						if err == nil && pf != nil {
							if lrcPath, text, ok := readSidecarLRCKnown(path, lrcFiles); ok {
								pf.SidecarPath = lrcPath
								pf.SidecarText = text
							}
						}
					}
					if err == nil && pf != nil {
						if id := reparseIDs[path]; id != "" {
							pf.Track.ID = id
						} else if id := tracks[path]; id != "" {
							pf.Track.ID = id
						}
						e.maybeComputeReplayGain(parseCtx, pf)
						e.maybeExtractChapters(parseCtx, pf)
					}
					select {
					case results <- result{path: path, pf: pf, err: err}:
					case <-parseCtx.Done():
						return
					}
				}
			}
		}()
	}
	go func() {
		wg.Wait()
		close(results)
	}()

	var feederWG sync.WaitGroup
	feederWG.Add(1)
	go func() {
		defer feederWG.Done()
		defer close(jobs)
		for _, path := range paths {
			select {
			case jobs <- path:
			case <-parseCtx.Done():
				return
			}
		}
	}()
	defer func() {
		cancelParse()
		feederWG.Wait()
		wg.Wait()
	}()

	commit := func(batch []*ParsedFile) error {
		for _, pf := range batch {
			if len(pf.ArtBytes) > 0 {
				artPath, err := extractArt(e.dataDir, pf.Track.ID, pf.ArtExt, pf.ArtBytes)
				if err != nil {
					if errors.Is(err, errInvalidCover) {
						e.log.Warn("scanner: skipping invalid embedded art", "track", pf.Track.ID, "err", err)
					} else {
						return fmt.Errorf("extract art: %w", err)
					}
				} else {
					pf.Track.EmbedArtPath = artPath
				}
			}
			if len(pf.DiscArtBytes) > 0 {
				artPath, err := extractArt(e.dataDir, pf.Track.ID+"-disc", pf.DiscArtExt, pf.DiscArtBytes)
				if err != nil {
					if errors.Is(err, errInvalidCover) {
						e.log.Warn("scanner: skipping invalid embedded disc art", "track", pf.Track.ID, "err", err)
					} else {
						return fmt.Errorf("extract disc art: %w", err)
					}
				} else {
					pf.Track.DiscArtPath = artPath
				}
			}
		}
		if len(batch) > 0 {
			e.writeMu.Lock()
			err := e.store.ExecTx(ctx, func(ts *db.Store) error {
				for _, pf := range batch {
					pf.Track.LibraryID = sql.NullInt64{Int64: int64(libID), Valid: true}
					seen := map[string]bool{}
					for _, a := range pf.Artists {
						if !seen[a.ID] {
							seen[a.ID] = true
							if err := ts.Scanner.UpsertArtist(ctx, a.ID, a.Name, a.SortName); err != nil {
								return err
							}
						}
						if a.MBZArtistID != "" {
							if err := ts.Scanner.SetArtistMBIDIfEmpty(ctx, a.ID, a.MBZArtistID); err != nil {
								return err
							}
						}
					}
					aa := pf.Album.AlbumArtist
					if len(pf.Album.Artists) > 0 {
						aa = pf.Album.Artists[0].Name
					}
					aaID := artistID(aa)
					if !seen[aaID] {
						if err := ts.Scanner.UpsertArtist(ctx, aaID, aa, stripLeadingArticle(aa)); err != nil {
							return err
						}
					}
					for _, a := range pf.Album.Artists {
						if !seen[a.ID] {
							seen[a.ID] = true
							if err := ts.Scanner.UpsertArtist(ctx, a.ID, a.Name, a.SortName); err != nil {
								return err
							}
						}
						if a.MBZArtistID != "" {
							if err := ts.Scanner.SetArtistMBIDIfEmpty(ctx, a.ID, a.MBZArtistID); err != nil {
								return err
							}
						}
					}
					if err := ts.Scanner.CreateAlbum(ctx, pf.Album.ID, libID, pf.Album.Name, pf.Album.SortName); err != nil {
						return err
					}
					if pf.SidecarText != "" {
						srcPath := pf.SidecarPath
						if srcPath == "" {
							srcPath = pf.Path + ".lrc"
						}
						entries := lyricsOf(pf.Track.Lyrics)
						entries = upsertEntry(entries, lyricSource(srcPath), pf.SidecarText)
						pf.Track.Lyrics = mustJSON(entries)
					}
					if err := ts.Scanner.UpsertTrack(ctx, pf.Track); err != nil {
						return err
					}
					if len(pf.Chapters) > 0 {
						if err := ts.Tracks.SetTrackChapters(ctx, pf.Track.ID, pf.Chapters); err != nil {
							return err
						}
					}
					roles := make([]db.ArtistRole, 0, len(pf.Artists))
					for _, a := range pf.Artists {
						roles = append(roles, db.ArtistRole{ArtistID: a.ID, Role: a.Role})
					}
					if err := ts.Scanner.SetTrackArtists(ctx, pf.Track.ID, roles); err != nil {
						return err
					}
					if err := ts.Scanner.SetScanFileMedia(ctx, pf.Path, pf.Track.ID); err != nil {
						return err
					}
				}
				return nil
			})
			if err == nil {
				err = e.store.Scanner.BumpProcessed(ctx, scanID, len(batch))
			}
			e.writeMu.Unlock()
			if err != nil {
				return err
			}
			for _, pf := range batch {
				albums[pf.Album.ID] = pf.Album
			}
		}
		return nil
	}

	var reparsedTrackIDs []string
	batchFiles := make([]*ParsedFile, 0, e.batch)
	flushBatch := func() error {
		if len(batchFiles) == 0 {
			return nil
		}
		if err := commit(batchFiles); err != nil {
			return err
		}
		for _, pf := range batchFiles {
			if reparseSet[pf.Path] {
				reparsedTrackIDs = append(reparsedTrackIDs, pf.Track.ID)
			}
		}
		batchFiles = make([]*ParsedFile, 0, e.batch)
		return nil
	}

	var lastErr error
	for r := range results {
		if e.pauseTripped(scanID) {
			tripped = true
			cancelParse()
			break
		}
		if r.err != nil {
			msg := fmt.Sprintf("%s: %v", r.path, r.err)
			errs.add(msg)
			e.writeMu.Lock()
			_ = e.store.Scanner.SetErrors(ctx, scanID, mustJSON(errs.snapshot()))
			e.writeMu.Unlock()
			continue
		}
		batchFiles = append(batchFiles, r.pf)
		if len(batchFiles) >= e.batch {
			if err := flushBatch(); err != nil {
				lastErr = err
				cancelParse()
				break
			}
		}
	}
	if !tripped && lastErr == nil {
		lastErr = flushBatch()
	}
	if len(reparsedTrackIDs) > 0 && e.OnTracksCommitted != nil {
		e.OnTracksCommitted(reparsedTrackIDs)
	}
	if lastErr != nil {
		errs.add("commit: " + lastErr.Error())
	}
	return tripped
}

func (e *Engine) execMoves(ctx context.Context, scanID int, plan *Plan, tracks map[string]string, errs *scanErrors) {
	if len(plan.Move) == 0 {
		return
	}
	for start := 0; start < len(plan.Move); start += finalizeBatchSize {
		end := start + finalizeBatchSize
		if end > len(plan.Move) {
			end = len(plan.Move)
		}
		chunk := plan.Move[start:end]
		e.writeMu.Lock()
		err := e.store.ExecTx(ctx, func(ts *db.Store) error {
			for _, m := range chunk {
				if m.TrackID == "" {
					errs.add("move: no track id for " + m.Path)
					continue
				}
				if err := ts.Scanner.MoveTrack(ctx, m.TrackID, m.Path, filepath.Dir(m.Path)); err != nil {
					return err
				}
				if err := ts.Scanner.SetScanFileMedia(ctx, m.Path, m.TrackID); err != nil {
					return err
				}
			}
			return nil
		})
		_ = e.store.Scanner.BumpProcessed(ctx, scanID, len(chunk))
		e.writeMu.Unlock()
		if err != nil {
			errs.add("move: " + err.Error())
		}
	}
}

func (e *Engine) execDeletes(ctx context.Context, scanID int, plan *Plan, errs *scanErrors) {
	if len(plan.Delete) == 0 {
		return
	}
	for start := 0; start < len(plan.Delete); start += finalizeBatchSize {
		end := start + finalizeBatchSize
		if end > len(plan.Delete) {
			end = len(plan.Delete)
		}
		chunk := plan.Delete[start:end]
		e.writeMu.Lock()
		err := e.store.ExecTx(ctx, func(ts *db.Store) error {
			for _, d := range chunk {
				if d.TrackID == "" {
					continue
				}
				if err := ts.Scanner.DeleteTrack(ctx, d.TrackID); err != nil {
					return err
				}
			}
			return nil
		})
		_ = e.store.Scanner.BumpProcessed(ctx, scanID, len(chunk))
		e.writeMu.Unlock()
		if err != nil {
			errs.add("delete: " + err.Error())
		}
	}
}

func (e *Engine) execLyrics(ctx context.Context, scanID int, plan *Plan, tracks map[string]string, errs *scanErrors) {
	if len(plan.Lyrics) == 0 {
		return
	}
	ids := make(map[string]string, len(tracks))
	for p, id := range tracks {
		ids[p] = id
	}
	for _, m := range plan.Move {
		ids[m.Path] = m.TrackID
	}
	for _, d := range plan.Delete {
		delete(ids, d.Path)
	}
	type lyricUpdate struct {
		item WorkItem
		text string
	}
	updates := make([]lyricUpdate, 0, len(plan.Lyrics))
	for _, l := range plan.Lyrics {
		if id, ok := ids[l.Track]; ok {
			l.TrackID = id
		} else {
			l.TrackID = trackID(l.Track)
		}
		var text string
		if l.Present {
			b, err := os.ReadFile(l.Lrc)
			if err != nil {
				errs.add(fmt.Sprintf("lyrics: read %q: %v", l.Lrc, err))
				continue
			}
			text = string(b)
		}
		updates = append(updates, lyricUpdate{item: l, text: text})
	}
	for start := 0; start < len(updates); start += finalizeBatchSize {
		end := start + finalizeBatchSize
		if end > len(updates) {
			end = len(updates)
		}
		chunk := updates[start:end]
		e.writeMu.Lock()
		err := e.store.ExecTx(ctx, func(ts *db.Store) error {
			for _, u := range chunk {
				if err := applyLyricsTx(ctx, ts, u.item, u.text); err != nil {
					errs.add("lyrics: " + err.Error())
				}
			}
			return nil
		})
		e.writeMu.Unlock()
		if err != nil {
			errs.add("lyrics: " + err.Error())
		}
	}
	e.writeMu.Lock()
	_ = e.store.Scanner.BumpProcessed(ctx, scanID, len(plan.Lyrics))
	e.writeMu.Unlock()
}

func hashFile(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func (e *Engine) resolveAmbiguous(ctx context.Context, scanID int, plan *Plan) (bool, error) {
	for i := range plan.Ambiguous {
		if e.pauseTripped(scanID) {
			return true, nil
		}
		g := &plan.Ambiguous[i]

		type appear struct {
			path, hash string
			paired     bool
		}
		type gone struct {
			path, hash, id string
			paired         bool
		}
		appears := make([]appear, 0, len(g.Appear))
		for _, p := range g.Appear {
			a := appear{path: p}
			if h, err := hashFile(p); err != nil {
				e.log.Warn("hash failed, pairing by path order", "path", p, "err", err)
			} else {
				a.hash = h
				_ = e.store.Scanner.SetScanFileHash(ctx, p, h)
			}
			appears = append(appears, a)
		}
		pool := make([]gone, 0, len(g.Gone))
		for _, gf := range g.Gone {
			pool = append(pool, gone{path: gf.Path, hash: gf.Hash, id: gf.TrackID})
		}

		for ai := range appears {
			if appears[ai].hash == "" {
				continue
			}
			for gi := range pool {
				if !pool[gi].paired && pool[gi].hash != "" && pool[gi].hash == appears[ai].hash {
					plan.Move = append(plan.Move, WorkItem{Kind: WorkMove, Path: appears[ai].path, TrackID: pool[gi].id})
					appears[ai].paired = true
					pool[gi].paired = true
					break
				}
			}
		}
		restGone := make([]gone, 0)
		for _, p := range pool {
			if !p.paired {
				restGone = append(restGone, p)
			}
		}
		restAppear := make([]appear, 0)
		for _, a := range appears {
			if !a.paired {
				restAppear = append(restAppear, a)
			}
		}
		n := len(restGone)
		if len(restAppear) < n {
			n = len(restAppear)
		}
		for i := 0; i < n; i++ {
			plan.Move = append(plan.Move, WorkItem{Kind: WorkMove, Path: restAppear[i].path, TrackID: restGone[i].id})
		}
		for i := n; i < len(restGone); i++ {
			plan.Delete = append(plan.Delete, WorkItem{Kind: WorkDelete, Path: restGone[i].path, TrackID: restGone[i].id})
		}
		for i := n; i < len(restAppear); i++ {
			plan.Add = append(plan.Add, restAppear[i].path)
		}
	}
	sort.Strings(plan.Add)
	sort.Slice(plan.Delete, func(i, j int) bool { return plan.Delete[i].Path < plan.Delete[j].Path })
	return false, nil
}

func (e *Engine) finalize(ctx context.Context, scanID int, walk *walkResult, errs *scanErrors, albums map[string]AlbumRef, dirtyAlbums map[string]bool) error {
	now := time.Now()
	if dirtyAlbums != nil && len(dirtyAlbums) <= dirtyAlbumFinalizeThreshold {
		return e.finalizeDirtyAlbums(ctx, now, walk, albums, dirtyAlbums)
	}

	aggs, err := e.store.Scanner.AlbumAggRows(ctx)
	if err != nil {
		return err
	}
	artistModes, _ := groupNames(e.store.Scanner.AlbumArtistModes(ctx))
	_, artistNames := groupNames(e.store.Scanner.AlbumMainArtists(ctx))
	genreModes, genreNames := groupNames(e.store.Scanner.AlbumGenreModes(ctx))
	moods, err := e.store.Scanner.AlbumMoodsRows(ctx)
	if err != nil {
		return err
	}
	artFirst := map[string]db.AlbumArtTrack{}
	if tracks, err := e.store.Scanner.AlbumArtTracks(ctx); err == nil {
		for _, t := range tracks {
			if _, ok := artFirst[t.AlbumID]; !ok {
				artFirst[t.AlbumID] = t
			}
		}
	}
	releaseModes := map[string]string{}
	if rows, err := e.store.Scanner.AlbumReleaseIDModes(ctx); err == nil {
		for _, r := range rows {
			if _, ok := releaseModes[r.AlbumID]; !ok {
				releaseModes[r.AlbumID] = r.Name
			}
		}
	}

	dateRelease := map[string]string{}
	if rows, err := e.store.Scanner.AlbumReleaseDateModes(ctx); err == nil {
		dateRelease, _ = pickDateMode(rows, nil)
	}
	dateOriginal := map[string]string{}
	if rows, err := e.store.Scanner.AlbumOriginalDateModes(ctx); err == nil {
		dateOriginal, _ = pickDateMode(rows, nil)
	}
	versionModes := map[string]string{}
	if rows, err := e.store.Scanner.AlbumVersionModes(ctx); err == nil {
		versionModes, _ = groupNames(rows, nil)
	}
	rgidModes := map[string]string{}
	if rows, err := e.store.Scanner.AlbumReleaseGroupIDModes(ctx); err == nil {
		rgidModes, _ = groupNames(rows, nil)
	}
	explicitModes := map[string]string{}
	if rows, err := e.store.Scanner.AlbumExplicitModes(ctx); err == nil {
		explicitModes = rollupAlbumExplicit(rows)
	}
	labelMap := map[string][]string{}
	if rows, err := e.store.Scanner.AlbumLabelRows(ctx); err == nil {
		labelMap = rows
	}
	rtMap := map[string][]string{}
	if rows, err := e.store.Scanner.AlbumReleaseTypeRows(ctx); err == nil {
		rtMap = rows
	}

	discSubs := map[string]map[int]string{}
	if rows, err := e.store.Scanner.AlbumDiscSubtitles(ctx); err != nil {
		e.log.Warn("scanner: album disc subtitles", "err", err)
	} else {
		for _, r := range rows {
			m, ok := discSubs[r.AlbumID]
			if !ok {
				m = map[int]string{}
				discSubs[r.AlbumID] = m
			}
			if _, seen := m[r.DiscNumber]; !seen {
				m[r.DiscNumber] = r.Value
			}
		}
	}
	discArt := map[string]map[int]string{}
	if rows, err := e.store.Scanner.AlbumDiscArt(ctx); err == nil {
		for _, r := range rows {
			m, ok := discArt[r.AlbumID]
			if !ok {
				m = map[int]string{}
				discArt[r.AlbumID] = m
			}
			if _, seen := m[r.DiscNumber]; !seen {
				m[r.DiscNumber] = r.Value
			}
		}
	}

	type albumWrite struct {
		parts []string
		agg   db.AlbumAgg
	}
	seenArtists := map[string]bool{}
	for start := 0; start < len(aggs); start += finalizeBatchSize {
		end := start + finalizeBatchSize
		if end > len(aggs) {
			end = len(aggs)
		}
		batch := make([]albumWrite, 0, end-start)
		for _, a := range aggs[start:end] {
			ref := albums[a.AlbumID]
			names := artistNames[a.AlbumID]
			sort.Strings(names)
			albumArtist := artistModes[a.AlbumID]
			if albumArtist == "" {
				albumArtist = ref.AlbumArtist
			}
			compilation := isVariousArtists(albumArtist)
			parts := splitAlbumArtistParts(albumArtist)
			if len(parts) == 0 {
				parts = []string{albumArtist}
			}
			displayArtist := albumArtist
			listArtists := names
			if len(parts) > 1 {
				listArtists = parts
				displayArtist = formatDisplayArtists(parts)
			}
			if ref.Name == "" {
				ref.Name = a.Name
			}
			if ref.Name == "" {
				ref = AlbumRef{ID: a.AlbumID, Name: a.AlbumID}
			}
			agg := db.AlbumAgg{
				ID:              a.AlbumID,
				Name:            ref.Name,
				AlbumArtist:     albumArtist,
				AlbumArtistID:   artistID(parts[0]),
				DisplayArtist:   displayArtist,
				MBZAlbumID:      releaseModes[a.AlbumID],
				Compilation:     compilation,
				Genre:           genreModes[a.AlbumID],
				SongCount:       a.Count,
				Duration:        a.Duration,
				Size:            a.Size,
				MinYear:         a.MinYear,
				MaxYear:         a.MaxYear,
				OrderAlbumName:  ref.Name,
				OrderArtistName: parts[0],
				SortAlbumName:   stripLeadingArticle(ref.Name),
				SortArtistName:  stripLeadingArticle(parts[0]),
			}
			for _, n := range listArtists {
				agg.ArtistsJSON = append(agg.ArtistsJSON, types.ArtistID3{ID: artistID(n), Name: n, SortName: stripLeadingArticle(n)})
			}
			for _, gn := range genreNames[a.AlbumID] {
				agg.GenresJSON = append(agg.GenresJSON, types.ItemGenre{Name: gn})
			}
			agg.MoodsJSON = dedupStrings(moods[a.AlbumID])
			agg.ReleaseDate = dateRelease[a.AlbumID]
			agg.OriginalReleaseDate = dateOriginal[a.AlbumID]
			agg.Version = versionModes[a.AlbumID]
			agg.MBZReleaseGroupID = rgidModes[a.AlbumID]
			agg.ExplicitStatus = explicitModes[a.AlbumID]
			for _, l := range labelMap[a.AlbumID] {
				agg.LabelsJSON = append(agg.LabelsJSON, types.RecordLabel{Name: l})
			}
			for _, rt := range rtMap[a.AlbumID] {
				agg.ReleaseTypesJSON = append(agg.ReleaseTypesJSON, rt)
			}
			if t, ok := artFirst[a.AlbumID]; ok {
				agg.EmbedArtPath = t.EmbedArtPath
			}
			if subs := discSubs[a.AlbumID]; len(subs) > 0 || len(discArt[a.AlbumID]) > 0 {
				nums := map[int]bool{}
				for n := range subs {
					nums[n] = true
				}
				for n := range discArt[a.AlbumID] {
					nums[n] = true
				}
				ns := make([]int, 0, len(nums))
				for n := range nums {
					ns = append(ns, n)
				}
				sort.Ints(ns)
				for _, n := range ns {
					dt := types.DiscTitle{Disc: n, Title: subs[n]}
					if p := discArt[a.AlbumID][n]; p != "" {
						dt.CoverArt = "al-" + a.AlbumID + "-d" + strconv.Itoa(n)
					}
					if dt.Title != "" || dt.CoverArt != "" {
						agg.DiscTitlesJSON = append(agg.DiscTitlesJSON, dt)
					}
				}
			}
			batch = append(batch, albumWrite{parts: parts, agg: agg})
		}
		e.writeMu.Lock()
		txErr := e.store.ExecTx(ctx, func(ts *db.Store) error {
			for i := range batch {
				for _, p := range batch[i].parts {
					id := artistID(p)
					if !seenArtists[id] {
						if err := ts.Scanner.UpsertArtist(ctx, id, p, stripLeadingArticle(p)); err != nil {
							return err
						}
						seenArtists[id] = true
					}
				}
				if err := ts.Scanner.FinalizeAlbum(ctx, &batch[i].agg); err != nil {
					return err
				}
				if e.onFinalizeAlbum != nil {
					e.onFinalizeAlbum(batch[i].agg.ID)
				}
			}
			return nil
		})
		e.writeMu.Unlock()
		if txErr != nil {
			return txErr
		}
		rgAlbumIDs := make([]string, len(batch))
		for i := range batch {
			rgAlbumIDs[i] = batch[i].agg.ID
		}
		e.fillAlbumReplayGainBatch(ctx, rgAlbumIDs)
	}

	if rows, err := e.store.Scanner.ArtistDisambiguationModes(ctx); err == nil {
		seen := map[string]bool{}
		type artistDisambig struct {
			artistID string
			value    string
		}
		disambigs := make([]artistDisambig, 0, len(rows))
		for _, r := range rows {
			if seen[r.ArtistID] {
				continue
			}
			seen[r.ArtistID] = true
			disambigs = append(disambigs, artistDisambig{artistID: r.ArtistID, value: r.Value})
		}
		for start := 0; start < len(disambigs); start += finalizeBatchSize {
			end := start + finalizeBatchSize
			if end > len(disambigs) {
				end = len(disambigs)
			}
			chunk := disambigs[start:end]
			e.writeMu.Lock()
			txErr := e.store.ExecTx(ctx, func(ts *db.Store) error {
				for _, d := range chunk {
					_ = ts.Scanner.SetArtistDisambiguation(ctx, d.artistID, d.value)
				}
				return nil
			})
			e.writeMu.Unlock()
			if txErr != nil {
				e.log.Warn("finalize: artist disambiguation batch", "err", txErr)
			}
		}
	}

	e.finalizeFolderCounts(ctx, walk)

	e.writeMu.Lock()
	err = e.updateLibraryStats(ctx, walk.root, now)
	e.writeMu.Unlock()
	return err
}

func (e *Engine) finalizeFolderCounts(ctx context.Context, walk *walkResult) {
	type folderCount struct {
		dir   string
		count int
	}
	folderCounts := make([]folderCount, 0, len(walk.dirs)+len(walk.dirCounts))
	for dir, n := range walk.dirCounts {
		folderCounts = append(folderCounts, folderCount{dir: dir, count: n})
	}
	for dir := range walk.dirs {
		if _, ok := walk.dirCounts[dir]; !ok {
			folderCounts = append(folderCounts, folderCount{dir: dir, count: 0})
		}
	}
	for start := 0; start < len(folderCounts); start += finalizeBatchSize {
		end := start + finalizeBatchSize
		if end > len(folderCounts) {
			end = len(folderCounts)
		}
		chunk := folderCounts[start:end]
		e.writeMu.Lock()
		txErr := e.store.ExecTx(ctx, func(ts *db.Store) error {
			for _, fc := range chunk {
				_ = ts.Scanner.SetFolderCount(ctx, fc.dir, fc.count)
			}
			return nil
		})
		e.writeMu.Unlock()
		if txErr != nil {
			e.log.Warn("finalize: folder count batch", "err", txErr)
		}
	}
}

func (e *Engine) finalizeDirtyAlbums(ctx context.Context, now time.Time, walk *walkResult, albums map[string]AlbumRef, dirtyAlbums map[string]bool) error {
	ids := make([]string, 0, len(dirtyAlbums))
	for id := range dirtyAlbums {
		if id != "" {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)

	type albumWrite struct {
		parts []string
		agg   db.AlbumAgg
	}
	type artistDisambig struct {
		artistID string
		value    string
	}

	writes := make([]albumWrite, 0, len(ids))
	disambigSeen := map[string]bool{}
	var disambigs []artistDisambig

	for _, albumID := range ids {
		aggs, err := e.store.Scanner.AlbumAggForAlbum(ctx, albumID)
		if err != nil {
			return err
		}
		if len(aggs) == 0 {
			continue
		}
		a := aggs[0]
		artistModes, _ := groupNames(e.store.Scanner.AlbumArtistModesForAlbum(ctx, albumID))
		_, artistNames := groupNames(e.store.Scanner.AlbumMainArtistsForAlbum(ctx, albumID))
		genreModes, genreNames := groupNames(e.store.Scanner.AlbumGenreModesForAlbum(ctx, albumID))
		moods, err := e.store.Scanner.AlbumMoodsForAlbum(ctx, albumID)
		if err != nil {
			return err
		}

		dateRelease := map[string]string{}
		if rows, err := e.store.Scanner.AlbumReleaseDateModesForAlbum(ctx, albumID); err == nil {
			dateRelease, _ = pickDateMode(rows, nil)
		}
		dateOriginal := map[string]string{}
		if rows, err := e.store.Scanner.AlbumOriginalDateModesForAlbum(ctx, albumID); err == nil {
			dateOriginal, _ = pickDateMode(rows, nil)
		}
		versionModes := map[string]string{}
		if rows, err := e.store.Scanner.AlbumVersionModesForAlbum(ctx, albumID); err == nil {
			versionModes, _ = groupNames(rows, nil)
		}
		rgidModes := map[string]string{}
		if rows, err := e.store.Scanner.AlbumReleaseGroupIDModesForAlbum(ctx, albumID); err == nil {
			rgidModes, _ = groupNames(rows, nil)
		}
		explicitModes := map[string]string{}
		if rows, err := e.store.Scanner.AlbumExplicitModesForAlbum(ctx, albumID); err == nil {
			explicitModes = rollupAlbumExplicit(rows)
		}

		ref := albums[albumID]
		names := artistNames[albumID]
		sort.Strings(names)
		albumArtist := artistModes[albumID]
		if albumArtist == "" {
			albumArtist = ref.AlbumArtist
		}
		compilation := isVariousArtists(albumArtist)
		parts := splitAlbumArtistParts(albumArtist)
		if len(parts) == 0 {
			parts = []string{albumArtist}
		}
		displayArtist := albumArtist
		listArtists := names
		if len(parts) > 1 {
			listArtists = parts
			displayArtist = formatDisplayArtists(parts)
		}
		if ref.Name == "" {
			ref.Name = a.Name
		}
		if ref.Name == "" {
			ref = AlbumRef{ID: albumID, Name: albumID}
		}
		agg := db.AlbumAgg{
			ID:              albumID,
			Name:            ref.Name,
			AlbumArtist:     albumArtist,
			AlbumArtistID:   artistID(parts[0]),
			DisplayArtist:   displayArtist,
			Compilation:     compilation,
			Genre:           genreModes[albumID],
			SongCount:       a.Count,
			Duration:        a.Duration,
			Size:            a.Size,
			MinYear:         a.MinYear,
			MaxYear:         a.MaxYear,
			OrderAlbumName:  ref.Name,
			OrderArtistName: parts[0],
			SortAlbumName:   stripLeadingArticle(ref.Name),
			SortArtistName:  stripLeadingArticle(parts[0]),
		}
		for _, n := range listArtists {
			agg.ArtistsJSON = append(agg.ArtistsJSON, types.ArtistID3{ID: artistID(n), Name: n, SortName: stripLeadingArticle(n)})
		}
		for _, gn := range genreNames[albumID] {
			agg.GenresJSON = append(agg.GenresJSON, types.ItemGenre{Name: gn})
		}
		agg.MoodsJSON = dedupStrings(moods)
		agg.ReleaseDate = dateRelease[albumID]
		agg.OriginalReleaseDate = dateOriginal[albumID]
		agg.Version = versionModes[albumID]
		agg.MBZReleaseGroupID = rgidModes[albumID]
		agg.ExplicitStatus = explicitModes[albumID]
		if labels, err := e.store.Scanner.AlbumLabelRowsForAlbum(ctx, albumID); err == nil {
			for _, l := range labels {
				agg.LabelsJSON = append(agg.LabelsJSON, types.RecordLabel{Name: l})
			}
		}
		if rts, err := e.store.Scanner.AlbumReleaseTypeRowsForAlbum(ctx, albumID); err == nil {
			for _, rt := range rts {
				agg.ReleaseTypesJSON = append(agg.ReleaseTypesJSON, rt)
			}
		}
		if tracks, err := e.store.Scanner.AlbumArtTracksForAlbum(ctx, albumID); err == nil && len(tracks) > 0 {
			agg.EmbedArtPath = tracks[0].EmbedArtPath
		}
		if rows, err := e.store.Scanner.AlbumReleaseIDModesForAlbum(ctx, albumID); err == nil && len(rows) > 0 {
			agg.MBZAlbumID = rows[0].Name
		}

		discSubs := map[int]string{}
		if rows, err := e.store.Scanner.AlbumDiscSubtitlesForAlbum(ctx, albumID); err != nil {
			e.log.Warn("scanner: album disc subtitles for album", "album", albumID, "err", err)
		} else {
			for _, r := range rows {
				if _, seen := discSubs[r.DiscNumber]; !seen {
					discSubs[r.DiscNumber] = r.Value
				}
			}
		}
		discArt := map[int]string{}
		if rows, err := e.store.Scanner.AlbumDiscArtForAlbum(ctx, albumID); err == nil {
			for _, r := range rows {
				if _, seen := discArt[r.DiscNumber]; !seen {
					discArt[r.DiscNumber] = r.Value
				}
			}
		}
		if len(discSubs) > 0 || len(discArt) > 0 {
			nums := map[int]bool{}
			for n := range discSubs {
				nums[n] = true
			}
			for n := range discArt {
				nums[n] = true
			}
			ns := make([]int, 0, len(nums))
			for n := range nums {
				ns = append(ns, n)
			}
			sort.Ints(ns)
			for _, n := range ns {
				dt := types.DiscTitle{Disc: n, Title: discSubs[n]}
				if p := discArt[n]; p != "" {
					dt.CoverArt = "al-" + albumID + "-d" + strconv.Itoa(n)
				}
				if dt.Title != "" || dt.CoverArt != "" {
					agg.DiscTitlesJSON = append(agg.DiscTitlesJSON, dt)
				}
			}
		}
		if rows, err := e.store.Scanner.ArtistDisambiguationModesForAlbum(ctx, albumID); err == nil {
			for _, r := range rows {
				if disambigSeen[r.ArtistID] {
					continue
				}
				disambigSeen[r.ArtistID] = true
				disambigs = append(disambigs, artistDisambig{artistID: r.ArtistID, value: r.Value})
			}
		}
		writes = append(writes, albumWrite{parts: parts, agg: agg})
	}

	seenArtists := map[string]bool{}
	for start := 0; start < len(writes); start += finalizeBatchSize {
		end := start + finalizeBatchSize
		if end > len(writes) {
			end = len(writes)
		}
		batch := writes[start:end]
		e.writeMu.Lock()
		txErr := e.store.ExecTx(ctx, func(ts *db.Store) error {
			for i := range batch {
				for _, p := range batch[i].parts {
					id := artistID(p)
					if !seenArtists[id] {
						if err := ts.Scanner.UpsertArtist(ctx, id, p, stripLeadingArticle(p)); err != nil {
							return err
						}
						seenArtists[id] = true
					}
				}
				if err := ts.Scanner.FinalizeAlbum(ctx, &batch[i].agg); err != nil {
					return err
				}
				if e.onFinalizeAlbum != nil {
					e.onFinalizeAlbum(batch[i].agg.ID)
				}
			}
			return nil
		})
		e.writeMu.Unlock()
		if txErr != nil {
			return txErr
		}
		rgAlbumIDs := make([]string, len(batch))
		for i := range batch {
			rgAlbumIDs[i] = batch[i].agg.ID
		}
		e.fillAlbumReplayGainBatch(ctx, rgAlbumIDs)
	}

	for start := 0; start < len(disambigs); start += finalizeBatchSize {
		end := start + finalizeBatchSize
		if end > len(disambigs) {
			end = len(disambigs)
		}
		chunk := disambigs[start:end]
		e.writeMu.Lock()
		txErr := e.store.ExecTx(ctx, func(ts *db.Store) error {
			for _, d := range chunk {
				_ = ts.Scanner.SetArtistDisambiguation(ctx, d.artistID, d.value)
			}
			return nil
		})
		e.writeMu.Unlock()
		if txErr != nil {
			e.log.Warn("finalize: artist disambiguation batch", "err", txErr)
		}
	}

	e.finalizeFolderCounts(ctx, walk)

	e.writeMu.Lock()
	err := e.updateLibraryStats(ctx, walk.root, now)
	e.writeMu.Unlock()
	return err
}

func (e *Engine) updateLibraryStats(ctx context.Context, root string, now time.Time) error {
	libID, err := e.store.Scanner.UpsertLibrary(ctx, filepath.Base(root), root)
	if err != nil {
		return err
	}
	songs, size, dur, err := e.store.Scanner.LibraryMediaStats(ctx, libID)
	if err != nil {
		return err
	}
	artists, err := e.store.Scanner.LibraryArtistCount(ctx, libID)
	if err != nil {
		return err
	}
	albumCount, err := e.store.Scanner.CountAlbumsForLibrary(ctx, libID)
	if err != nil {
		return err
	}
	return e.store.Scanner.SetLibraryStats(ctx, libID, now, false, songs, albumCount, artists, size, dur)
}

func mustJSON(v any) []byte {
	b, _ := json.Marshal(v)
	return b
}

func dedupStrings(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

// rollupAlbumExplicit reduces per-album track explicit_status counts to a single
// album-level status: if ANY track on the album is "explicit", the album is
// "explicit"; otherwise if any track is "clean", the album is "clean".
func rollupAlbumExplicit(rows []db.NameCount) map[string]string {
	out := make(map[string]string)
	for _, r := range rows {
		if r.Count <= 0 {
			continue
		}
		val := strings.ToLower(strings.TrimSpace(r.Name))
		switch val {
		case "explicit":
			out[r.AlbumID] = "explicit"
		case "clean":
			if out[r.AlbumID] != "explicit" {
				out[r.AlbumID] = "clean"
			}
		}
	}
	return out
}

func groupNames(rows []db.NameCount, err error) (modes map[string]string, all map[string][]string) {
	modes = map[string]string{}
	all = map[string][]string{}
	if err != nil || len(rows) == 0 {
		return modes, all
	}
	best := map[string]*db.NameCount{}
	for i := range rows {
		r := &rows[i]
		if !contains(all[r.AlbumID], r.Name) {
			all[r.AlbumID] = append(all[r.AlbumID], r.Name)
		}
		cur, ok := best[r.AlbumID]
		if !ok || r.Count > cur.Count || (r.Count == cur.Count && r.Name < cur.Name) {
			best[r.AlbumID] = r
		}
	}
	for id, r := range best {
		modes[id] = r.Name
	}
	return modes, all
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

func pickDateMode(rows []db.NameCount, err error) (map[string]string, error) {
	out := map[string]string{}
	if err != nil {
		return out, err
	}
	best := map[string]*db.NameCount{}
	for i := range rows {
		r := &rows[i]
		cur, ok := best[r.AlbumID]
		if !ok || dateValueWins(r, cur) {
			best[r.AlbumID] = r
		}
	}
	for id, r := range best {
		out[id] = r.Name
	}
	return out, nil
}

func dateValueWins(a, b *db.NameCount) bool {
	if a.Count != b.Count {
		return a.Count > b.Count
	}
	prec := func(s string) int {
		n := 1
		for i := 0; i < len(s); i++ {
			if s[i] == '-' {
				n++
			}
		}
		return n
	}
	if pa, pb := prec(a.Name), prec(b.Name); pa != pb {
		return pa > pb
	}
	return a.Name > b.Name
}
