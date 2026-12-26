package sonic

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pulsar-dt/onzoku/internal/db"
)

//go:embed analyzer.py
var analyzerPy []byte

const (
	configFileName            = "sonic-config.json"
	analyzerFileName          = "sonic-analyzer.py"
	venvDirName               = "sonic-venv"
	defaultThrottle           = 0
	defaultInvalidateInterval = 5 * time.Second
)

// Runner executes external commands (python3, pip, analyzer.py).
// Injecting a fake Runner enables fast deterministic tests without Python, ffmpeg, or network access.
type Runner interface {
	Run(ctx context.Context, cmd string, args []string, stdin []byte) (stdout, stderr []byte, err error)
}

type execRunner struct{}

func (execRunner) Run(ctx context.Context, cmd string, args []string, stdin []byte) ([]byte, []byte, error) {
	c := exec.CommandContext(ctx, cmd, args...)
	if len(stdin) > 0 {
		c.Stdin = bytes.NewReader(stdin)
	}
	var stdout, stderr bytes.Buffer
	c.Stdout = &stdout
	c.Stderr = &stderr
	err := c.Run()
	return stdout.Bytes(), stderr.Bytes(), err
}

// Manager coordinates the managed Python venv, configuration, and background audio analysis.
type Manager struct {
	dataDir string
	store   *db.Store
	logger  *slog.Logger

	mu             sync.RWMutex
	runner         Runner
	workerStarter  WorkerStarter
	lookPath       func(string) (string, error)
	throttle           time.Duration
	invalidateInterval time.Duration
	config             Config
	installing     bool
	installed      bool
	installChecked bool
	installLog     string
	lastError      string
	running        bool
	currentTrack   string
	cancelAnalysis context.CancelFunc
	cancelInstall  context.CancelFunc
	closed         bool

	wg     sync.WaitGroup
	corpus *CorpusCache
}

// NewManager creates a Manager backed by dataDir and store, loading any persisted config.
func NewManager(dataDir string, store *db.Store, logger *slog.Logger) *Manager {
	if logger == nil {
		logger = slog.Default()
	}
	corpus := NewCorpusCache()
	if store != nil && store.Users != nil {
		corpus.SetLibAccessGen(store.Users.LibAccessGen)
	}
	m := &Manager{
		dataDir:            dataDir,
		store:              store,
		logger:             logger,
		runner:             execRunner{},
		lookPath:           exec.LookPath,
		throttle:           defaultThrottle,
		invalidateInterval: defaultInvalidateInterval,
		config:             DefaultConfig(),
		corpus:             corpus,
	}
	m.loadConfig()
	return m
}

// SetCorpusCache configures a shared in-memory sonic corpus cache on Manager.
func (m *Manager) SetCorpusCache(c *CorpusCache) {
	if m == nil {
		return
	}
	if c != nil && m.store != nil && m.store.Users != nil {
		c.SetLibAccessGen(m.store.Users.LibAccessGen)
	}
	m.mu.Lock()
	m.corpus = c
	m.mu.Unlock()
}

// CorpusCache returns Manager's in-memory sonic corpus cache.
func (m *Manager) CorpusCache() *CorpusCache {
	if m == nil {
		return nil
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.corpus
}

// InvalidateCorpusCache drops any cached standardized sonic corpus matrices.
func (m *Manager) InvalidateCorpusCache() {
	if c := m.CorpusCache(); c != nil {
		c.InvalidateAll()
	}
}

// SetRunner overrides the command runner (primarily for testing).
func (m *Manager) SetRunner(r Runner) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if r == nil {
		m.runner = execRunner{}
		return
	}
	m.runner = r
}

// SetWorkerStarter overrides the persistent worker factory (primarily for testing).
func (m *Manager) SetWorkerStarter(s WorkerStarter) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.workerStarter = s
}

func (m *Manager) effectiveWorkerStarterLocked() WorkerStarter {
	if m.workerStarter != nil {
		return m.workerStarter
	}
	if ws, ok := m.runner.(WorkerStarter); ok {
		return ws
	}
	if _, isExec := m.runner.(execRunner); isExec {
		return execWorkerStarter{}
	}
	return runnerWorkerStarter{runner: m.runner}
}

// SetLookPath overrides PATH lookup (primarily for testing).
func (m *Manager) SetLookPath(fn func(string) (string, error)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if fn == nil {
		m.lookPath = exec.LookPath
		return
	}
	m.lookPath = fn
}

// SetThrottle configures the delay between consecutive tracks during background analysis.
func (m *Manager) SetThrottle(d time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if d < 0 {
		d = 0
	}
	m.throttle = d
}

// Wait blocks until all background tasks (installs and analysis loops) complete.
func (m *Manager) Wait() {
	m.wg.Wait()
}

// VenvPath returns the path to the managed Python virtual environment.
func (m *Manager) VenvPath() string {
	return filepath.Join(m.dataDir, venvDirName)
}

// VenvPython returns the path to the python interpreter inside the managed venv.
func (m *Manager) VenvPython() string {
	return filepath.Join(m.VenvPath(), "bin", "python")
}

// VenvPip returns the path to pip inside the managed venv.
func (m *Manager) VenvPip() string {
	return filepath.Join(m.VenvPath(), "bin", "pip")
}

// Config returns a copy of the current sonic analyzer configuration.
func (m *Manager) Config() Config {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.config
}

// AutoAnalyzeEnabled reports whether automatic post-scan sonic analysis is enabled.
func (m *Manager) AutoAnalyzeEnabled() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.config.Enabled && m.config.AutoAnalyze
}

// UpdateConfig atomically persists the sonic analyzer configuration.
func (m *Manager) UpdateConfig(cfg Config) (Config, error) {
	cfg.Workers = ClampWorkers(cfg.Workers)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.config = cfg
	if err := m.saveConfigLocked(); err != nil {
		return Config{}, err
	}
	return m.config, nil
}

// Status reports prerequisites, venv installation state, config, and global analysis progress.
func (m *Manager) Status(ctx context.Context) Status {
	return m.status(ctx, nil, false)
}

// StatusForLibraries reports prerequisites, venv installation state, config, and analysis
// progress/statistics scoped to the provided libraryIDs.
func (m *Manager) StatusForLibraries(ctx context.Context, libraryIDs []int) Status {
	return m.status(ctx, libraryIDs, true)
}

func (m *Manager) status(ctx context.Context, libraryIDs []int, scoped bool) Status {
	m.mu.RLock()
	lookPath := m.lookPath
	runner := m.runner
	installing := m.installing
	installChecked := m.installChecked
	cachedInstalled := m.installed
	m.mu.RUnlock()

	_, pyErr := lookPath("python3")
	_, ffErr := lookPath("ffmpeg")

	venvPy := m.VenvPython()
	_, statErr := os.Stat(venvPy)
	venvExists := statErr == nil

	installed := cachedInstalled
	if !venvExists {
		installed = false
		if cachedInstalled || installChecked {
			m.mu.Lock()
			if !m.installing {
				m.installed = false
				m.installChecked = false
			}
			m.mu.Unlock()
		}
	} else if !installing && !installChecked {
		probeCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		probeErr := probeSonicDeps(probeCtx, runner, venvPy)
		probeCanceledOrTimedOut := probeCtx.Err() != nil || ctx.Err() != nil
		cancel()
		ok := probeErr == nil
		if ok || !probeCanceledOrTimedOut {
			m.mu.Lock()
			if !m.installing {
				m.installed = ok
				m.installChecked = true
				installed = ok
			}
			m.mu.Unlock()
		} else {
			installed = false
		}
	}

	var (
		analyzed, total int
		stats           *db.SonicLibraryStats
	)
	if m.store != nil && m.store.Sonic != nil {
		var (
			st  *db.SonicLibraryStats
			err error
		)
		if scoped {
			st, err = m.store.Sonic.GetStatsForLibraries(ctx, libraryIDs)
		} else {
			st, err = m.store.Sonic.GetStats(ctx)
		}
		if err == nil && st != nil {
			stats = st
			analyzed = st.AnalyzedCount
			total = st.TotalCount
		}
	}

	m.mu.RLock()
	defer m.mu.RUnlock()

	return Status{
		Installed:       venvExists && installed,
		Installing:      m.installing,
		PythonAvailable: pyErr == nil,
		FFmpegAvailable: ffErr == nil,
		Enabled:         m.config.Enabled,
		AutoAnalyze:     m.config.AutoAnalyze,
		Workers:         ClampWorkers(m.config.Workers),
		MaxWorkers:      MaxWorkers(),
		Running:         m.running,
		Analyzed:        analyzed,
		Total:           total,
		CurrentTrack:    m.currentTrack,
		LastError:       m.lastError,
		InstallLog:      m.installLog,
		Stats:           stats,
	}
}

// Install asynchronously creates the managed venv and installs numpy and scipy.
func (m *Manager) Install(ctx context.Context) error {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return errors.New("sonic manager is closed")
	}
	if m.installing {
		m.mu.Unlock()
		return errors.New("sonic analyzer installation is already in progress")
	}
	if m.running {
		m.mu.Unlock()
		return errors.New("cannot install while analysis is running")
	}
	lookPath := m.lookPath
	runner := m.runner
	m.mu.Unlock()

	pyPath, err := lookPath("python3")
	if err != nil {
		return fmt.Errorf("python3 not found in PATH: %w", err)
	}

	bgCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Minute)

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		cancel()
		return errors.New("sonic manager is closed")
	}
	if m.installing {
		m.mu.Unlock()
		cancel()
		return errors.New("sonic analyzer installation is already in progress")
	}
	if m.running {
		m.mu.Unlock()
		cancel()
		return errors.New("cannot install while analysis is running")
	}
	m.installing = true
	m.installed = false
	m.installChecked = false
	m.installLog = ""
	m.lastError = ""
	m.cancelInstall = cancel
	m.wg.Add(1)
	m.mu.Unlock()

	go func() {
		defer m.wg.Done()
		defer func() {
			cancel()
			m.mu.Lock()
			m.cancelInstall = nil
			m.mu.Unlock()
		}()

		var logBuf strings.Builder
		appendLog := func(line string) {
			logBuf.WriteString(line)
			if !strings.HasSuffix(line, "\n") {
				logBuf.WriteByte('\n')
			}
			m.mu.Lock()
			m.installLog = logBuf.String()
			m.mu.Unlock()
		}

		fail := func(step string, stdout, stderr []byte, runErr error) {
			if len(stdout) > 0 {
				appendLog(string(stdout))
			}
			if len(stderr) > 0 {
				appendLog(string(stderr))
			}
			msg := fmt.Sprintf("%s: %v", step, runErr)
			appendLog("ERROR: " + msg)
			m.mu.Lock()
			m.lastError = msg
			m.installed = false
			m.installChecked = true
			m.installing = false
			m.mu.Unlock()
			m.logger.Error("sonic analyzer install failed", "step", step, "err", runErr)
		}

		venvPath := m.VenvPath()
		if err := os.MkdirAll(m.dataDir, 0o755); err != nil {
			fail("create data directory", nil, nil, err)
			return
		}

		appendLog(fmt.Sprintf("Creating virtual environment at %s...", venvPath))
		if stdout, stderr, err := runner.Run(bgCtx, pyPath, []string{"-m", "venv", venvPath}, nil); err != nil {
			fail("create venv", stdout, stderr, err)
			return
		} else {
			if len(stdout) > 0 {
				appendLog(string(stdout))
			}
			if len(stderr) > 0 {
				appendLog(string(stderr))
			}
		}

		pipPath := m.VenvPip()
		appendLog("Installing numpy and scipy...")
		if stdout, stderr, err := runner.Run(bgCtx, pipPath, []string{"install", "--no-cache-dir", "numpy", "scipy"}, nil); err != nil {
			fail("pip install", stdout, stderr, err)
			return
		} else {
			if len(stdout) > 0 {
				appendLog(string(stdout))
			}
			if len(stderr) > 0 {
				appendLog(string(stderr))
			}
		}

		appendLog("Verifying numpy and scipy installation...")
		if err := probeSonicDeps(bgCtx, runner, m.VenvPython()); err != nil {
			fail("verify dependencies", nil, nil, err)
			return
		}

		if _, err := m.ensureAnalyzerScript(); err != nil {
			fail("write analyzer script", nil, nil, err)
			return
		}

		appendLog("Sonic analyzer installed successfully.")
		m.mu.Lock()
		m.installed = true
		m.installChecked = true
		m.lastError = ""
		m.installing = false
		m.mu.Unlock()
		m.logger.Info("sonic analyzer installed", "venv", venvPath)
	}()

	return nil
}

// Uninstall removes the managed Python virtual environment and extracted analyzer script.
func (m *Manager) Uninstall() error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.installing {
		return errors.New("cannot uninstall while installation is in progress")
	}
	if m.running {
		return errors.New("cannot uninstall while analysis is running")
	}

	if err := os.RemoveAll(m.VenvPath()); err != nil {
		return fmt.Errorf("remove sonic venv: %w", err)
	}
	_ = os.Remove(filepath.Join(m.dataDir, analyzerFileName))

	m.installed = false
	m.installChecked = true
	m.lastError = ""
	m.installLog = ""
	return nil
}

// StartAnalysis launches a throttled background loop that analyzes unanalyzed tracks
// (or all tracks when force is true) across all libraries and stores their embeddings and derived moods.
func (m *Manager) StartAnalysis(ctx context.Context, force bool) error {
	return m.startAnalysis(ctx, nil, false, force)
}

// StartAnalysisForLibraries launches a throttled background loop that analyzes unanalyzed tracks
// (or all tracks when force is true) restricted to the specified libraryIDs.
func (m *Manager) StartAnalysisForLibraries(ctx context.Context, libraryIDs []int, force bool) error {
	if len(libraryIDs) == 0 {
		return errors.New("no libraries specified for sonic analysis")
	}
	libs := make([]int, len(libraryIDs))
	copy(libs, libraryIDs)
	return m.startAnalysis(ctx, libs, true, force)
}

func (m *Manager) startAnalysis(ctx context.Context, libraryIDs []int, scoped bool, force bool) error {
	if m.store == nil || m.store.Sonic == nil {
		return errors.New("database store is not configured")
	}

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return errors.New("sonic manager is closed")
	}
	if m.running {
		m.mu.Unlock()
		return errors.New("sonic analysis is already running")
	}
	if m.installing {
		m.mu.Unlock()
		return errors.New("sonic analyzer installation is in progress")
	}
	lookPath := m.lookPath
	m.mu.Unlock()

	if _, err := os.Stat(m.VenvPython()); err != nil {
		return errors.New("sonic analyzer is not installed")
	}
	if _, err := lookPath("ffmpeg"); err != nil {
		return fmt.Errorf("ffmpeg not found in PATH: %w", err)
	}

	analyzerPath, err := m.ensureAnalyzerScript()
	if err != nil {
		return err
	}

	bgCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		cancel()
		return errors.New("sonic manager is closed")
	}
	if m.running {
		m.mu.Unlock()
		cancel()
		return errors.New("sonic analysis is already running")
	}
	if m.installing {
		m.mu.Unlock()
		cancel()
		return errors.New("sonic analyzer installation is in progress")
	}
	m.running = true
	m.currentTrack = ""
	m.lastError = ""
	m.cancelAnalysis = cancel
	m.wg.Add(1)
	m.mu.Unlock()

	go func() {
		defer m.wg.Done()
		defer func() {
			cancel()
			m.mu.Lock()
			m.running = false
			m.currentTrack = ""
			m.cancelAnalysis = nil
			m.mu.Unlock()
		}()

		var (
			tracks []db.TrackPathRow
			err    error
		)
		if scoped {
			tracks, err = m.store.Sonic.ListUnanalyzedForLibraries(bgCtx, libraryIDs, force, 0)
		} else {
			tracks, err = m.store.Sonic.ListUnanalyzed(bgCtx, force, 0)
		}
		if err != nil {
			m.setLastError(fmt.Sprintf("list tracks for analysis: %v", err))
			m.logger.Error("sonic analysis failed to list tracks", "err", err)
			return
		}
		if len(tracks) == 0 {
			return
		}

		m.mu.RLock()
		workers := ClampWorkers(m.config.Workers)
		starter := m.effectiveWorkerStarterLocked()
		m.mu.RUnlock()

		n := workers
		if n > len(tracks) {
			n = len(tracks)
		}

		jobs := make(chan db.TrackPathRow, n*2)
		var poolWG sync.WaitGroup
		var dbMu sync.Mutex
		var corpusDirty atomic.Bool

		flushCorpus := func() {
			if corpusDirty.Swap(false) {
				if m.store != nil && m.store.Sonic != nil {
					m.store.Sonic.BumpGen()
				}
				m.InvalidateCorpusCache()
			}
		}

		m.mu.RLock()
		flushEvery := m.invalidateInterval
		m.mu.RUnlock()
		if flushEvery <= 0 {
			flushEvery = defaultInvalidateInterval
		}
		flushStop := make(chan struct{})
		flushDone := make(chan struct{})
		go func() {
			defer close(flushDone)
			ticker := time.NewTicker(flushEvery)
			defer ticker.Stop()
			for {
				select {
				case <-ticker.C:
					flushCorpus()
				case <-flushStop:
					return
				case <-bgCtx.Done():
					return
				}
			}
		}()

		for wIdx := 0; wIdx < n; wIdx++ {
			poolWG.Add(1)
			go func(workerID int) {
				defer poolWG.Done()
				m.runAnalysisWorker(bgCtx, workerID, starter, analyzerPath, jobs, &dbMu, &corpusDirty)
			}(wIdx)
		}

	feedLoop:
		for _, tr := range tracks {
			select {
			case jobs <- tr:
			case <-bgCtx.Done():
				break feedLoop
			}
		}
		close(jobs)
		poolWG.Wait()
		close(flushStop)
		<-flushDone
		flushCorpus()
	}()

	return nil
}

func (m *Manager) runAnalysisWorker(
	ctx context.Context,
	workerID int,
	starter WorkerStarter,
	analyzerPath string,
	jobs <-chan db.TrackPathRow,
	dbMu *sync.Mutex,
	corpusDirty *atomic.Bool,
) {
	var proc WorkerProcess
	defer func() {
		if proc != nil {
			_ = proc.Close()
		}
	}()

	venvPy := m.VenvPython()
	startProc := func() (WorkerProcess, error) {
		return starter.StartWorker(ctx, venvPy, analyzerPath, workerThreadEnv)
	}

	for {
		var (
			tr db.TrackPathRow
			ok bool
		)
		select {
		case <-ctx.Done():
			return
		case tr, ok = <-jobs:
			if !ok {
				return
			}
		}

		if ctx.Err() != nil {
			return
		}

		label := formatTrackLabel(tr)
		m.mu.Lock()
		m.currentTrack = label
		throttle := m.throttle
		m.mu.Unlock()

		if proc == nil {
			var err error
			proc, err = startProc()
			if err != nil {
				if ctx.Err() != nil {
					return
				}
				m.setLastError(fmt.Sprintf("start worker %d for %s: %v", workerID, label, err))
				m.logger.Warn("sonic worker failed to start", "worker", workerID, "trackId", tr.ID, "err", err)
				continue
			}
		}

		res, err := proc.Analyze(ctx, tr.Path, tr.Duration)
		if err != nil && errors.Is(err, ErrWorkerCrashed) && ctx.Err() == nil {
			m.logger.Warn("sonic worker crashed, respawning", "worker", workerID, "trackId", tr.ID, "path", tr.Path, "err", err)
			_ = proc.Close()
			proc = nil

			newProc, startErr := startProc()
			if startErr != nil {
				if ctx.Err() != nil {
					return
				}
				m.setLastError(fmt.Sprintf("respawn worker %d for %s: %v", workerID, label, startErr))
				m.logger.Warn("sonic worker failed to respawn", "worker", workerID, "trackId", tr.ID, "err", startErr)
				continue
			}
			proc = newProc

			res, err = proc.Analyze(ctx, tr.Path, tr.Duration)
			if err != nil && errors.Is(err, ErrWorkerCrashed) {
				_ = proc.Close()
				proc = nil
			}
		}

		if err != nil {
			if ctx.Err() != nil {
				return
			}
			m.setLastError(fmt.Sprintf("analyze %s: %v", label, err))
			m.logger.Warn("sonic track analysis failed", "worker", workerID, "trackId", tr.ID, "path", tr.Path, "err", err)
			continue
		}

		emb := &db.SonicEmbedding{
			MediaFileID: tr.ID,
			Embedding:   res.Embedding,
			Mood:        res.Mood,
			Energy:      res.Energy,
			Brightness:  res.Brightness,
			BPM:         res.BPM,
			AnalyzedAt:  time.Now().UTC(),
		}

		dbMu.Lock()
		saveErr := m.store.Sonic.UpsertNoBump(ctx, emb)
		if saveErr == nil && res.Mood != "" && len(tr.Moods) == 0 && m.store.Scanner != nil {
			if err := m.store.Scanner.SetTrackMoods(ctx, tr.ID, db.JSONSlice[string]{res.Mood}); err != nil {
				m.logger.Warn("failed to set track mood from sonic analysis", "trackId", tr.ID, "err", err)
			} else if tr.AlbumID != "" {
				m.syncAlbumMoods(ctx, tr.AlbumID)
			}
		}
		dbMu.Unlock()
		if saveErr == nil && corpusDirty != nil {
			corpusDirty.Store(true)
		}

		if saveErr != nil {
			if ctx.Err() != nil {
				return
			}
			m.setLastError(fmt.Sprintf("save embedding %s: %v", label, saveErr))
			m.logger.Warn("failed to save sonic embedding", "trackId", tr.ID, "err", saveErr)
			continue
		}

		if throttle > 0 {
			timer := time.NewTimer(throttle)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
		}
	}
}

// StopAnalysis cancels any in-progress background analysis loop.
func (m *Manager) StopAnalysis() {
	m.mu.Lock()
	cancel := m.cancelAnalysis
	m.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// StopInstall cancels any in-progress installation.
func (m *Manager) StopInstall() {
	m.mu.Lock()
	cancel := m.cancelInstall
	m.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// Close cancels any in-progress installation or analysis and waits for all background tasks to finish.
func (m *Manager) Close() {
	m.mu.Lock()
	m.closed = true
	cancelInstall := m.cancelInstall
	cancelAnalysis := m.cancelAnalysis
	m.mu.Unlock()

	if cancelInstall != nil {
		cancelInstall()
	}
	if cancelAnalysis != nil {
		cancelAnalysis()
	}
	m.wg.Wait()
}

// AnalyzeTrack runs analyzer.py on a single audio file and returns its parsed AnalysisResult.
func (m *Manager) AnalyzeTrack(ctx context.Context, path string, duration float64) (*AnalysisResult, error) {
	if _, err := os.Stat(m.VenvPython()); err != nil {
		return nil, errors.New("sonic analyzer is not installed")
	}
	analyzerPath, err := m.ensureAnalyzerScript()
	if err != nil {
		return nil, err
	}
	return m.analyzeWithScript(ctx, analyzerPath, path, duration)
}

func (m *Manager) analyzeWithScript(ctx context.Context, analyzerPath, trackPath string, duration float64) (*AnalysisResult, error) {
	m.mu.RLock()
	runner := m.runner
	m.mu.RUnlock()

	args := []string{analyzerPath, trackPath}
	if duration > 0 {
		args = append(args, strconv.FormatFloat(duration, 'f', 3, 64))
	}

	stdout, stderr, err := runner.Run(ctx, m.VenvPython(), args, nil)
	if err != nil {
		return nil, errors.New(formatCommandError("run sonic analyzer", stderr, err))
	}

	var res AnalysisResult
	if err := json.Unmarshal(bytes.TrimSpace(stdout), &res); err != nil {
		return nil, fmt.Errorf("parse sonic analyzer output: %w", err)
	}
	if len(res.Embedding) == 0 {
		return nil, errors.New("sonic analyzer returned empty embedding")
	}
	return &res, nil
}

func (m *Manager) syncAlbumMoods(ctx context.Context, albumID string) {
	moods, err := m.store.Scanner.AlbumMoodsForAlbum(ctx, albumID)
	if err != nil {
		m.logger.Warn("failed to read album moods", "albumId", albumID, "err", err)
		return
	}
	seen := make(map[string]struct{}, len(moods))
	deduped := make(db.JSONSlice[string], 0, len(moods))
	for _, mood := range moods {
		if mood == "" {
			continue
		}
		if _, ok := seen[mood]; ok {
			continue
		}
		seen[mood] = struct{}{}
		deduped = append(deduped, mood)
	}
	if err := m.store.Scanner.SetAlbumMoods(ctx, albumID, deduped); err != nil {
		m.logger.Warn("failed to update album moods", "albumId", albumID, "err", err)
	}
}

func (m *Manager) setLastError(msg string) {
	m.mu.Lock()
	m.lastError = msg
	m.mu.Unlock()
}

func (m *Manager) ensureAnalyzerScript() (string, error) {
	if err := os.MkdirAll(m.dataDir, 0o755); err != nil {
		return "", fmt.Errorf("create data directory: %w", err)
	}
	scriptPath := filepath.Join(m.dataDir, analyzerFileName)
	existing, err := os.ReadFile(scriptPath)
	if err == nil && bytes.Equal(existing, analyzerPy) {
		return scriptPath, nil
	}
	if err := writeFileAtomic(scriptPath, analyzerPy, 0o755); err != nil {
		return "", fmt.Errorf("write analyzer script: %w", err)
	}
	return scriptPath, nil
}

func (m *Manager) loadConfig() {
	cfgPath := filepath.Join(m.dataDir, configFileName)
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		return
	}
	var cfg Config
	if err := json.Unmarshal(raw, &cfg); err != nil {
		m.logger.Warn("failed to parse sonic config, using defaults", "path", cfgPath, "err", err)
		return
	}
	cfg.Workers = ClampWorkers(cfg.Workers)
	m.config = cfg
}

func (m *Manager) saveConfigLocked() error {
	raw, err := json.MarshalIndent(m.config, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal sonic config: %w", err)
	}
	return writeFileAtomic(filepath.Join(m.dataDir, configFileName), raw, 0o600)
}

func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".sonic-tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}

func probeSonicDeps(ctx context.Context, runner Runner, venvPython string) error {
	_, stderr, err := runner.Run(ctx, venvPython, []string{"-c", "import numpy, scipy; print('ok')"}, nil)
	if err != nil {
		return errors.New(formatCommandError("probe sonic dependencies", stderr, err))
	}
	return nil
}

func formatCommandError(action string, stderr []byte, err error) string {
	detail := strings.TrimSpace(string(stderr))
	if detail != "" {
		return fmt.Sprintf("%s: %v (%s)", action, err, detail)
	}
	return fmt.Sprintf("%s: %v", action, err)
}

func formatTrackLabel(tr db.TrackPathRow) string {
	if tr.Artist != "" && tr.Title != "" {
		return tr.Artist + " - " + tr.Title
	}
	if tr.Title != "" {
		return tr.Title
	}
	return filepath.Base(tr.Path)
}
