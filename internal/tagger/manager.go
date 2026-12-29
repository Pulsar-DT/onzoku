package tagger

import (
	"bytes"
	"context"
	"crypto/rand"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

//go:embed helper.py
var helperPy []byte

const (
	configFileName          = "tagger-config.json"
	queueFileName           = "tagger-queue.json"
	helperFileName          = "tagger-helper.py"
	venvDirName             = "tagger-venv"
	defaultSystemVenvPython = "/opt/tagger-venv/bin/python"
	maxIdentifyConcurrency  = 2
)

// Runner executes external commands (python3, pip, helper.py).
// Injecting a fake Runner enables fast deterministic tests without Python or network access.
type Runner interface {
	Run(ctx context.Context, cmd string, args []string, stdin []byte) (stdout, stderr []byte, err error)
}

type execRunner struct {
	dataDir string
}

func (r execRunner) Run(ctx context.Context, cmd string, args []string, stdin []byte) ([]byte, []byte, error) {
	c := exec.CommandContext(ctx, cmd, args...)
	if r.dataDir != "" {
		cfgDir := filepath.Join(r.dataDir, "tagger-config")
		cacheDir := filepath.Join(r.dataDir, "tagger-cache")
		_ = os.MkdirAll(cfgDir, 0o755)
		_ = os.MkdirAll(cacheDir, 0o755)
		c.Env = append(os.Environ(),
			"BEETSDIR="+cfgDir,
			"XDG_CONFIG_HOME="+cfgDir,
			"XDG_CACHE_HOME="+cacheDir,
		)
	}
	if len(stdin) > 0 {
		c.Stdin = bytes.NewReader(stdin)
	}
	var stdout, stderr bytes.Buffer
	c.Stdout = &stdout
	c.Stderr = &stderr
	err := c.Run()
	return stdout.Bytes(), stderr.Bytes(), err
}

// Manager coordinates the optional beets Python venv, configuration, and tagging queue.
type Manager struct {
	dataDir  string
	logger   *slog.Logger
	onRescan func(ctx context.Context, libraryID int)

	mu             sync.RWMutex
	runner         Runner
	lookPath       func(string) (string, error)
	config         Config
	queue          []*QueueItem
	installing     bool
	installLog     string
	lastError      string
	beetsVersion   string
	versionChecked bool
	closed         bool
	applying       map[string]bool

	ctx         context.Context
	cancel      context.CancelFunc
	wg          sync.WaitGroup
	identifySem chan struct{}
}

// NewManager creates a Manager backed by dataDir and loads persisted config and queue state.
func NewManager(dataDir string, logger *slog.Logger, onRescan func(ctx context.Context, libraryID int)) *Manager {
	if logger == nil {
		logger = slog.Default()
	}
	ctx, cancel := context.WithCancel(context.Background())
	m := &Manager{
		dataDir:     dataDir,
		logger:      logger,
		onRescan:    onRescan,
		runner:      execRunner{dataDir: dataDir},
		lookPath:    exec.LookPath,
		config:      DefaultConfig(),
		queue:       make([]*QueueItem, 0),
		applying:    make(map[string]bool),
		ctx:         ctx,
		cancel:      cancel,
		identifySem: make(chan struct{}, maxIdentifyConcurrency),
	}
	m.loadState()
	return m
}

// SetRunner overrides the command runner (primarily for testing).
func (m *Manager) SetRunner(r Runner) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.versionChecked = false
	if r == nil {
		m.runner = execRunner{dataDir: m.dataDir}
		return
	}
	m.runner = r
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

// Close cancels any in-flight background install or identification tasks and waits for them to exit.
func (m *Manager) Close() {
	m.mu.Lock()
	m.closed = true
	cancel := m.cancel
	m.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	m.wg.Wait()
}

// Wait blocks until all background tasks (installs and async upload identifications) complete.
func (m *Manager) Wait() {
	m.wg.Wait()
}

// VenvPath returns the path to the managed Python virtual environment.
func (m *Manager) VenvPath() string {
	return filepath.Join(m.dataDir, venvDirName)
}

// VenvPython returns the path to the python interpreter used for beets.
// It checks ONZOKU_TAGGER_PYTHON, then /opt/tagger-venv/bin/python, and falls
// back to the managed venv under dataDir.
func (m *Manager) VenvPython() string {
	if envPy := strings.TrimSpace(os.Getenv("ONZOKU_TAGGER_PYTHON")); envPy != "" {
		if _, err := os.Stat(envPy); err == nil {
			return envPy
		}
	}
	if _, err := os.Stat(defaultSystemVenvPython); err == nil {
		return defaultSystemVenvPython
	}
	return filepath.Join(m.VenvPath(), "bin", "python")
}

// VenvPip returns the path to pip inside the managed venv.
func (m *Manager) VenvPip() string {
	return filepath.Join(m.VenvPath(), "bin", "pip")
}

// Config returns a copy of the current tagger configuration.
func (m *Manager) Config() Config {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.config
}

// probeInstalledVersion checks whether the tagger python exists and returns the cached or probed beets version.
func (m *Manager) probeInstalledVersion(ctx context.Context) (venvExists bool, beetsVersion string) {
	m.mu.RLock()
	runner := m.runner
	installing := m.installing
	versionChecked := m.versionChecked
	cachedVersion := m.beetsVersion
	m.mu.RUnlock()

	venvPy := m.VenvPython()
	_, statErr := os.Stat(venvPy)
	venvExists = statErr == nil

	beetsVersion = cachedVersion
	if !venvExists {
		if cachedVersion != "" || versionChecked {
			m.mu.Lock()
			if !m.installing {
				m.beetsVersion = ""
				m.versionChecked = false
			}
			m.mu.Unlock()
		}
		return false, ""
	}
	if !installing && !versionChecked {
		ver, err := probeBeetsVersion(ctx, runner, venvPy)
		m.mu.Lock()
		if !m.installing {
			if err == nil {
				m.beetsVersion = ver
				beetsVersion = ver
			} else {
				m.beetsVersion = ""
				beetsVersion = ""
			}
			m.versionChecked = true
		}
		m.mu.Unlock()
	}
	return true, beetsVersion
}

// AutoTagEnabled reports whether auto-tagging of uploads is enabled and beets is installed.
func (m *Manager) AutoTagEnabled() bool {
	m.mu.RLock()
	enabled := m.config.Enabled
	installing := m.installing
	m.mu.RUnlock()
	if !enabled || installing {
		return false
	}
	probeCtx, cancel := context.WithTimeout(m.ctx, 15*time.Second)
	defer cancel()
	venvExists, beetsVersion := m.probeInstalledVersion(probeCtx)
	return venvExists && beetsVersion != ""
}

// UpdateConfig normalizes and atomically persists the tagger configuration.
func (m *Manager) UpdateConfig(cfg Config) (Config, error) {
	cfg.Normalize()
	m.mu.Lock()
	defer m.mu.Unlock()
	m.config = cfg
	if err := m.saveConfigLocked(); err != nil {
		return Config{}, err
	}
	return m.config, nil
}

// Queue returns copies of all queue items.
func (m *Manager) Queue() []QueueItem {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]QueueItem, 0, len(m.queue))
	for _, item := range m.queue {
		out = append(out, cloneQueueItem(item))
	}
	return out
}

// GetQueueItem returns a copy of a single queue item by ID.
func (m *Manager) GetQueueItem(id string) (*QueueItem, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, item := range m.queue {
		if item.ID == id {
			cp := cloneQueueItem(item)
			return &cp, true
		}
	}
	return nil, false
}

// Status reports host prerequisites, beets venv installation state, config, and queue counts.
func (m *Manager) Status(ctx context.Context) Status {
	m.mu.RLock()
	lookPath := m.lookPath
	m.mu.RUnlock()

	_, pyErr := lookPath("python3")
	_, fpErr := lookPath("fpcalc")

	venvExists, beetsVersion := m.probeInstalledVersion(ctx)

	m.mu.RLock()
	defer m.mu.RUnlock()

	pending := 0
	for _, item := range m.queue {
		if item.Status == QueueStatusPendingReview {
			pending++
		}
	}

	return Status{
		Installed:       venvExists && beetsVersion != "",
		Installing:      m.installing,
		PythonAvailable: pyErr == nil,
		FpcalcAvailable: fpErr == nil,
		BeetsVersion:    beetsVersion,
		VenvPath:        m.VenvPath(),
		InstallLog:      m.installLog,
		LastError:       m.lastError,
		Config:          m.config,
		PendingCount:    pending,
		TotalQueueCount: len(m.queue),
	}
}

// StartInstall asynchronously creates the managed venv and installs beets, pyacoustid, and requests.
func (m *Manager) StartInstall(ctx context.Context) error {
	m.mu.Lock()
	if m.installing {
		m.mu.Unlock()
		return errors.New("beets installation is already in progress")
	}
	lookPath := m.lookPath
	runner := m.runner
	m.mu.Unlock()

	pyPath, err := lookPath("python3")
	if err != nil {
		return fmt.Errorf("python3 not found in PATH: %w", err)
	}

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return errors.New("tagger manager is closed")
	}
	if m.installing {
		m.mu.Unlock()
		return errors.New("beets installation is already in progress")
	}
	m.installing = true
	m.installLog = ""
	m.lastError = ""
	m.beetsVersion = ""
	m.versionChecked = false
	m.wg.Add(1)
	m.mu.Unlock()

	go func() {
		defer m.wg.Done()
		bgCtx, cancel := context.WithTimeout(m.ctx, 10*time.Minute)
		defer cancel()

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
			m.beetsVersion = ""
			m.versionChecked = true
			m.installing = false
			m.mu.Unlock()
			m.logger.Error("tagger install failed", "step", step, "err", runErr)
		}

		venvPath := m.VenvPath()
		if err := os.MkdirAll(m.dataDir, 0o755); err != nil {
			fail("create data directory", nil, nil, err)
			return
		}

		appendLog(fmt.Sprintf("Creating virtual environment at %s...", venvPath))
		if stdout, stderr, err := runner.Run(bgCtx, pyPath, []string{"-m", "venv", venvPath}, nil); err != nil {
			_ = os.RemoveAll(venvPath)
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
		appendLog("Installing beets, pyacoustid, and requests...")
		if stdout, stderr, err := runner.Run(bgCtx, pipPath, []string{"install", "--no-cache-dir", "beets", "pyacoustid", "requests"}, nil); err != nil {
			_ = os.RemoveAll(venvPath)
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

		appendLog("Verifying beets installation...")
		managedPy := filepath.Join(venvPath, "bin", "python")
		ver, err := probeBeetsVersion(bgCtx, runner, managedPy)
		if err != nil {
			_ = os.RemoveAll(venvPath)
			fail("verify beets", nil, nil, err)
			return
		}

		appendLog(fmt.Sprintf("Installed beets %s successfully.", ver))
		m.mu.Lock()
		m.beetsVersion = ver
		m.versionChecked = true
		m.lastError = ""
		m.installing = false
		m.mu.Unlock()
		m.logger.Info("tagger installed", "beetsVersion", ver, "venv", venvPath)
	}()

	return nil
}

// Uninstall removes the managed Python virtual environment.
func (m *Manager) Uninstall(_ context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.installing {
		return errors.New("cannot uninstall while installation is in progress")
	}

	if err := os.RemoveAll(m.VenvPath()); err != nil {
		return fmt.Errorf("remove tagger venv: %w", err)
	}

	m.beetsVersion = ""
	m.versionChecked = true
	m.lastError = ""
	m.installLog = ""
	return nil
}

type identifyInput struct {
	Files             []string `json:"files"`
	UseAcoustID       bool     `json:"useAcoustID"`
	AcoustIDKey       string   `json:"acoustIDKey,omitempty"`
	PathTemplate      string   `json:"pathTemplate"`
	SingletonTemplate string   `json:"singletonTemplate"`
	TargetDir         string   `json:"targetDir,omitempty"`
}

type identifyOutput struct {
	CurrentTags []TrackTags `json:"currentTags"`
	Candidates  []Candidate `json:"candidates"`
}

type applyInput struct {
	Files             []string    `json:"files"`
	Tracks            []TrackTags `json:"tracks"`
	OrganizeFiles     bool        `json:"organizeFiles"`
	FetchArt          bool        `json:"fetchArt"`
	CoverURL          string      `json:"coverUrl,omitempty"`
	TargetDir         string      `json:"targetDir,omitempty"`
	PathTemplate      string      `json:"pathTemplate"`
	SingletonTemplate string      `json:"singletonTemplate"`
}

type movedFile struct {
	From string `json:"from"`
	To   string `json:"to"`
}

type applyOutput struct {
	AppliedPaths []string    `json:"appliedPaths"`
	Moved        []movedFile `json:"moved"`
}

type searchInput struct {
	Files             []string    `json:"files"`
	CurrentTags       []TrackTags `json:"currentTags,omitempty"`
	Artist            string      `json:"artist,omitempty"`
	Album             string      `json:"album,omitempty"`
	Title             string      `json:"title,omitempty"`
	Query             string      `json:"query,omitempty"`
	ReleaseID         string      `json:"releaseId,omitempty"`
	RecordingID       string      `json:"recordingId,omitempty"`
	Limit             int         `json:"limit,omitempty"`
	PathTemplate      string      `json:"pathTemplate"`
	SingletonTemplate string      `json:"singletonTemplate"`
}

type searchOutput struct {
	Candidates []Candidate `json:"candidates"`
}

// EnqueueUpload creates a single queue item for uploaded files and runs identification asynchronously.
// If the top candidate meets AutoApplyThreshold and ReviewAll is false, tags are auto-applied.
func (m *Manager) EnqueueUpload(ctx context.Context, libraryID int, sourceDir string, files []string) (*QueueItem, error) {
	if len(files) == 0 {
		return nil, errors.New("no files provided")
	}
	return m.enqueueUploadCluster(ctx, libraryID, sourceDir, files, "")
}

// EnqueueUploadClustered splits uploaded files into Picard-style album and singleton clusters
// via ClusterFilesWithRoot and enqueues one QueueItem per cluster.
func (m *Manager) EnqueueUploadClustered(ctx context.Context, libraryID int, sourceDir string, files []string) ([]*QueueItem, error) {
	if len(files) == 0 {
		return nil, errors.New("no files provided")
	}

	clusters := ClusterFilesWithRoot(sourceDir, files)
	if len(clusters) == 0 {
		return nil, errors.New("no files provided")
	}

	items := make([]*QueueItem, 0, len(clusters))
	for _, cl := range clusters {
		item, err := m.enqueueUploadCluster(ctx, libraryID, sourceDir, cl.Files, cl.Label)
		if err != nil {
			return items, err
		}
		items = append(items, item)
	}
	return items, nil
}

func (m *Manager) enqueueUploadCluster(_ context.Context, libraryID int, sourceDir string, files []string, label string) (*QueueItem, error) {
	item, err := m.createQueueItemWithOpts(libraryID, sourceDir, files, false, strings.TrimSpace(label))
	if err != nil {
		return nil, err
	}

	itemID := item.ID
	filesCopy := append([]string(nil), files...)

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return &item, nil
	}
	m.wg.Add(1)
	m.mu.Unlock()

	go func() {
		defer m.wg.Done()
		bgCtx, cancel := context.WithTimeout(m.ctx, 5*time.Minute)
		defer cancel()

		out, idErr := m.runIdentify(bgCtx, sourceDir, filesCopy)
		if idErr != nil {
			m.logger.Warn("tagger background identification failed", "queueId", itemID, "libraryId", libraryID, "err", idErr)
			m.setQueueError(itemID, idErr)
			return
		}

		m.mu.Lock()
		cfg := m.config
		qItem := m.findQueueItemLocked(itemID)
		if qItem == nil {
			m.mu.Unlock()
			return
		}
		qItem.CurrentTags = out.CurrentTags
		qItem.Candidates = out.Candidates
		qItem.Error = ""
		qItem.UpdatedAt = time.Now().UTC()

		autoApply := len(out.Candidates) > 0 &&
			!cfg.ReviewAll &&
			out.Candidates[0].Confidence >= cfg.AutoApplyThreshold*100.0

		qItem.Status = QueueStatusPendingReview
		if err := m.saveQueueLocked(); err != nil {
			m.logger.Error("failed to save tagger queue", "err", err)
		}
		m.mu.Unlock()

		if autoApply {
			if _, err := m.Apply(bgCtx, ApplyRequest{
				QueueID:     itemID,
				CandidateID: out.Candidates[0].ID,
			}); err != nil {
				m.logger.Error("tagger auto-apply failed", "queueId", itemID, "err", err)
			}
		}
	}()

	return &item, nil
}

// Reidentify re-runs identification on an existing queue item. When splitSingles is true
// and the item contains multiple files, it replaces the multi-file queue item with one
// singleton QueueItem per file and identifies each asynchronously.
func (m *Manager) Reidentify(ctx context.Context, queueID string, splitSingles bool) ([]*QueueItem, error) {
	queueID = strings.TrimSpace(queueID)
	if queueID == "" {
		return nil, errors.New("queueId is required")
	}

	m.mu.RLock()
	installing := m.installing
	m.mu.RUnlock()
	if installing {
		return nil, errors.New("beets installation is in progress")
	}
	if venvExists, ver := m.probeInstalledVersion(ctx); !venvExists || ver == "" {
		return nil, errors.New("beets is not installed")
	}

	type identifyJob struct {
		id        string
		libraryID int
		sourceDir string
		files     []string
	}

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil, errors.New("tagger manager is closed")
	}
	idx := -1
	for i, it := range m.queue {
		if it.ID == queueID {
			idx = i
			break
		}
	}
	if idx < 0 {
		m.mu.Unlock()
		return nil, fmt.Errorf("queue item %q not found", queueID)
	}
	orig := m.queue[idx]
	if orig.Status == QueueStatusApplied {
		m.mu.Unlock()
		return nil, errors.New("cannot re-identify an already applied queue item")
	}
	if orig.Status == QueueStatusIdentifying {
		m.mu.Unlock()
		return nil, errors.New("queue item is already being identified")
	}
	if len(orig.Files) == 0 {
		m.mu.Unlock()
		return nil, errors.New("queue item has no files")
	}

	now := time.Now().UTC()
	var (
		resultItems []*QueueItem
		jobs        []identifyJob
	)

	if splitSingles && len(orig.Files) > 1 {
		newItems := make([]*QueueItem, 0, len(orig.Files))
		for _, f := range orig.Files {
			label := strings.TrimSuffix(filepath.Base(f), filepath.Ext(f))
			if cls := ClusterFilesWithRoot(orig.SourceDir, []string{f}); len(cls) > 0 && cls[0].Label != "" {
				label = cls[0].Label
			}
			single := &QueueItem{
				ID:            newQueueID(),
				CreatedAt:     now,
				UpdatedAt:     now,
				Status:        QueueStatusIdentifying,
				LibraryID:     orig.LibraryID,
				SourceDir:     orig.SourceDir,
				IsLibraryItem: orig.IsLibraryItem,
				Label:         label,
				Files:         []string{f},
			}
			newItems = append(newItems, single)
			cp := cloneQueueItem(single)
			resultItems = append(resultItems, &cp)
			jobs = append(jobs, identifyJob{
				id:        single.ID,
				libraryID: single.LibraryID,
				sourceDir: single.SourceDir,
				files:     []string{f},
			})
		}

		replaced := make([]*QueueItem, 0, len(m.queue)-1+len(newItems))
		replaced = append(replaced, m.queue[:idx]...)
		replaced = append(replaced, newItems...)
		replaced = append(replaced, m.queue[idx+1:]...)
		m.queue = replaced
	} else {
		orig.Status = QueueStatusIdentifying
		orig.Candidates = nil
		orig.SelectedCandidateID = ""
		orig.Error = ""
		orig.UpdatedAt = now
		cp := cloneQueueItem(orig)
		resultItems = append(resultItems, &cp)
		jobs = append(jobs, identifyJob{
			id:        orig.ID,
			libraryID: orig.LibraryID,
			sourceDir: orig.SourceDir,
			files:     append([]string(nil), orig.Files...),
		})
	}

	if err := m.saveQueueLocked(); err != nil {
		m.mu.Unlock()
		return nil, err
	}

	m.wg.Add(len(jobs))
	m.mu.Unlock()

	for _, job := range jobs {
		job := job
		go func() {
			defer m.wg.Done()
			bgCtx, cancel := context.WithTimeout(m.ctx, 5*time.Minute)
			defer cancel()

			out, idErr := m.runIdentify(bgCtx, job.sourceDir, job.files)
			if idErr != nil {
				m.logger.Warn("tagger re-identification failed", "queueId", job.id, "libraryId", job.libraryID, "err", idErr)
				m.setQueueError(job.id, idErr)
				return
			}

			m.mu.Lock()
			qItem := m.findQueueItemLocked(job.id)
			if qItem == nil {
				m.mu.Unlock()
				return
			}
			qItem.CurrentTags = out.CurrentTags
			qItem.Candidates = out.Candidates
			qItem.Status = QueueStatusPendingReview
			qItem.Error = ""
			qItem.UpdatedAt = time.Now().UTC()
			if err := m.saveQueueLocked(); err != nil {
				m.logger.Error("failed to save tagger queue", "err", err)
			}
			m.mu.Unlock()
		}()
	}

	return resultItems, nil
}

// EnqueueLibrary creates a library-sourced queue item for existing library files and runs
// identification asynchronously. Library items are never auto-applied, never move/delete
// files on Apply, and Delete/Skip only touch queue metadata — never audio files on disk.
func (m *Manager) EnqueueLibrary(ctx context.Context, libraryID int, paths []string, label string) (*QueueItem, error) {
	if len(paths) == 0 {
		return nil, errors.New("no files provided")
	}

	sourceDir := filepath.Dir(paths[0])
	item, err := m.createLibraryQueueItem(libraryID, sourceDir, paths, strings.TrimSpace(label))
	if err != nil {
		return nil, err
	}

	itemID := item.ID
	filesCopy := append([]string(nil), paths...)

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return &item, nil
	}
	m.wg.Add(1)
	m.mu.Unlock()

	go func() {
		defer m.wg.Done()
		bgCtx, cancel := context.WithTimeout(m.ctx, 5*time.Minute)
		defer cancel()

		out, idErr := m.runIdentify(bgCtx, sourceDir, filesCopy)
		if idErr != nil {
			m.logger.Warn("tagger library identification failed", "queueId", itemID, "libraryId", libraryID, "err", idErr)
			m.setQueueError(itemID, idErr)
			return
		}

		m.mu.Lock()
		qItem := m.findQueueItemLocked(itemID)
		if qItem == nil {
			m.mu.Unlock()
			return
		}
		qItem.CurrentTags = out.CurrentTags
		qItem.Candidates = out.Candidates
		qItem.Status = QueueStatusPendingReview
		qItem.Error = ""
		qItem.UpdatedAt = time.Now().UTC()
		if err := m.saveQueueLocked(); err != nil {
			m.logger.Error("failed to save tagger queue", "err", err)
		}
		m.mu.Unlock()
	}()

	return &item, nil
}

// IdentifyNow synchronously identifies files and adds the result to the queue as pending_review.
func (m *Manager) IdentifyNow(ctx context.Context, libraryID int, sourceDir string, files []string) (*QueueItem, error) {
	if len(files) == 0 {
		return nil, errors.New("no files provided")
	}

	m.mu.RLock()
	installing := m.installing
	m.mu.RUnlock()
	if installing {
		return nil, errors.New("beets installation is in progress")
	}
	if venvExists, ver := m.probeInstalledVersion(ctx); !venvExists || ver == "" {
		return nil, errors.New("beets is not installed")
	}

	item, err := m.createQueueItem(libraryID, sourceDir, files)
	if err != nil {
		return nil, err
	}

	out, idErr := m.runIdentify(ctx, sourceDir, files)
	if idErr != nil {
		m.setQueueError(item.ID, idErr)
		updated, _ := m.GetQueueItem(item.ID)
		return updated, idErr
	}

	m.mu.Lock()
	qItem := m.findQueueItemLocked(item.ID)
	if qItem == nil {
		m.mu.Unlock()
		return nil, errors.New("queue item no longer exists")
	}
	qItem.CurrentTags = out.CurrentTags
	qItem.Candidates = out.Candidates
	qItem.Status = QueueStatusPendingReview
	qItem.Error = ""
	qItem.UpdatedAt = time.Now().UTC()
	if err := m.saveQueueLocked(); err != nil {
		m.mu.Unlock()
		return nil, err
	}
	cp := cloneQueueItem(qItem)
	m.mu.Unlock()

	return &cp, nil
}

// Apply writes tags (from a selected candidate and/or manual overrides) and optionally organizes files.
func (m *Manager) Apply(ctx context.Context, req ApplyRequest) (*QueueItem, error) {
	if strings.TrimSpace(req.QueueID) == "" {
		return nil, errors.New("queueId is required")
	}

	m.mu.Lock()
	qItem := m.findQueueItemLocked(req.QueueID)
	if qItem == nil {
		m.mu.Unlock()
		return nil, fmt.Errorf("queue item %q not found", req.QueueID)
	}
	if qItem.Status == QueueStatusApplied {
		m.mu.Unlock()
		return nil, errors.New("queue item has already been applied")
	}
	if qItem.Status == QueueStatusIdentifying {
		m.mu.Unlock()
		return nil, errors.New("queue item is still being identified")
	}
	if m.applying == nil {
		m.applying = make(map[string]bool)
	}
	if m.applying[qItem.ID] {
		m.mu.Unlock()
		return nil, errors.New("apply is already in progress for this queue item")
	}
	m.applying[qItem.ID] = true
	itemSnap := cloneQueueItem(qItem)
	cfg := m.config
	m.mu.Unlock()

	defer func() {
		m.mu.Lock()
		delete(m.applying, itemSnap.ID)
		m.mu.Unlock()
	}()

	organize := cfg.OrganizeFiles
	if req.OrganizeFiles != nil {
		organize = *req.OrganizeFiles
	}
	// Safety invariant: existing library items are always tagged in-place so their
	// paths stay intact and no audio files are moved or deleted.
	if itemSnap.IsLibraryItem {
		organize = false
	}
	fetchArt := cfg.FetchArt
	if req.FetchArt != nil {
		fetchArt = *req.FetchArt
	}
	pathTemplate := cfg.PathTemplate
	if strings.TrimSpace(req.PathTemplate) != "" {
		pathTemplate = req.PathTemplate
	}

	tracks, coverURL, err := buildApplyTracks(itemSnap, req)
	if err != nil {
		return nil, err
	}

	helperPath, err := m.ensureHelperScript()
	if err != nil {
		return nil, err
	}

	payload, err := json.Marshal(applyInput{
		Files:             itemSnap.Files,
		Tracks:            tracks,
		OrganizeFiles:     organize,
		FetchArt:          fetchArt,
		CoverURL:          coverURL,
		TargetDir:         itemSnap.SourceDir,
		PathTemplate:      pathTemplate,
		SingletonTemplate: cfg.SingletonTemplate,
	})
	if err != nil {
		return nil, fmt.Errorf("encode apply payload: %w", err)
	}

	m.mu.RLock()
	runner := m.runner
	m.mu.RUnlock()

	stdout, stderr, runErr := runner.Run(ctx, m.VenvPython(), []string{helperPath, "apply"}, payload)
	if runErr != nil {
		errMsg := formatCommandError("apply tags", stderr, runErr)
		m.setQueueError(itemSnap.ID, errors.New(errMsg))
		return nil, errors.New(errMsg)
	}

	var out applyOutput
	if err := json.Unmarshal(stdout, &out); err != nil {
		errMsg := fmt.Sprintf("decode apply response: %v", err)
		m.setQueueError(itemSnap.ID, errors.New(errMsg))
		return nil, errors.New(errMsg)
	}

	m.mu.Lock()
	target := m.findQueueItemLocked(itemSnap.ID)
	if target == nil {
		m.mu.Unlock()
		return nil, fmt.Errorf("queue item %q not found", req.QueueID)
	}
	target.Status = QueueStatusApplied
	target.SelectedCandidateID = req.CandidateID
	target.AppliedPaths = out.AppliedPaths
	target.Error = ""
	target.UpdatedAt = time.Now().UTC()
	if err := m.saveQueueLocked(); err != nil {
		m.mu.Unlock()
		return nil, err
	}
	result := cloneQueueItem(target)
	rescanFn := m.onRescan
	libID := target.LibraryID
	m.mu.Unlock()

	if rescanFn != nil {
		baseCtx := m.ctx
		if baseCtx == nil {
			baseCtx = context.Background()
		}
		rescanCtx, cancel := context.WithTimeout(baseCtx, 5*time.Minute)
		defer cancel()
		rescanFn(rescanCtx, libID)
	}

	return &result, nil
}

// Skip marks a queue item as skipped. It never touches audio files on disk
// (critical for IsLibraryItem entries).
func (m *Manager) Skip(id string) (*QueueItem, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	item := m.findQueueItemLocked(id)
	if item == nil {
		return nil, fmt.Errorf("queue item %q not found", id)
	}
	item.Status = QueueStatusSkipped
	item.UpdatedAt = time.Now().UTC()
	if err := m.saveQueueLocked(); err != nil {
		return nil, err
	}
	cp := cloneQueueItem(item)
	return &cp, nil
}

// Delete removes a queue item permanently from the queue. It never deletes
// audio files on disk (critical for IsLibraryItem entries).
func (m *Manager) Delete(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	idx := -1
	for i, item := range m.queue {
		if item.ID == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		return fmt.Errorf("queue item %q not found", id)
	}
	m.queue = append(m.queue[:idx], m.queue[idx+1:]...)
	return m.saveQueueLocked()
}

// SearchCandidates runs an interactive MusicBrainz search or direct MBID lookup
// against the files of an existing queue item without mutating queue state.
func (m *Manager) SearchCandidates(ctx context.Context, req SearchRequest) ([]Candidate, error) {
	queueID := strings.TrimSpace(req.QueueID)
	if queueID == "" {
		return nil, errors.New("queueId is required")
	}

	artist := strings.TrimSpace(req.Artist)
	album := strings.TrimSpace(req.Album)
	title := strings.TrimSpace(req.Title)
	query := strings.TrimSpace(req.Query)
	releaseID := strings.TrimSpace(req.ReleaseID)
	recordingID := strings.TrimSpace(req.RecordingID)
	if artist == "" && album == "" && title == "" && query == "" && releaseID == "" && recordingID == "" {
		return nil, errors.New("search query or MBID is required")
	}

	m.mu.RLock()
	installing := m.installing
	qItem := m.findQueueItemLocked(queueID)
	if qItem == nil {
		m.mu.RUnlock()
		return nil, fmt.Errorf("queue item %q not found", queueID)
	}
	itemSnap := cloneQueueItem(qItem)
	m.mu.RUnlock()

	if installing {
		return nil, errors.New("beets installation is in progress")
	}
	if venvExists, ver := m.probeInstalledVersion(ctx); !venvExists || ver == "" {
		return nil, errors.New("beets is not installed")
	}

	limit := req.Limit
	if limit <= 0 {
		limit = 15
	} else if limit > 25 {
		limit = 25
	}

	out, err := m.runSearch(ctx, searchInput{
		Files:       itemSnap.Files,
		CurrentTags: itemSnap.CurrentTags,
		Artist:      artist,
		Album:       album,
		Title:       title,
		Query:       query,
		ReleaseID:   releaseID,
		RecordingID: recordingID,
		Limit:       limit,
	})
	if err != nil {
		return nil, err
	}
	if out.Candidates == nil {
		return []Candidate{}, nil
	}
	return out.Candidates, nil
}

// AttachCandidate attaches a manually searched or directly looked-up MusicBrainz
// candidate to a queue item, prepending or updating it at index 0 and selecting it.
func (m *Manager) AttachCandidate(ctx context.Context, req AttachCandidateRequest) (*QueueItem, *Candidate, error) {
	queueID := strings.TrimSpace(req.QueueID)
	if queueID == "" {
		return nil, nil, errors.New("queueId is required")
	}

	m.mu.RLock()
	installing := m.installing
	qItem := m.findQueueItemLocked(queueID)
	if qItem == nil {
		m.mu.RUnlock()
		return nil, nil, fmt.Errorf("queue item %q not found", queueID)
	}
	itemSnap := cloneQueueItem(qItem)
	m.mu.RUnlock()

	if itemSnap.Status == QueueStatusApplied {
		return nil, nil, errors.New("cannot attach candidate to an already applied queue item")
	}

	releaseID := strings.TrimSpace(req.ReleaseID)
	recordingID := strings.TrimSpace(req.RecordingID)

	var attached Candidate
	if req.Candidate != nil && len(req.Candidate.Tracks) > 0 {
		allowedFiles := make(map[string]struct{}, len(itemSnap.Files))
		for _, f := range itemSnap.Files {
			if f != "" {
				allowedFiles[f] = struct{}{}
			}
		}
		for _, tm := range req.Candidate.Tracks {
			if tm.SourcePath != "" {
				if _, ok := allowedFiles[tm.SourcePath]; !ok {
					return nil, nil, fmt.Errorf("candidate track source path %q is not in queue item files", tm.SourcePath)
				}
			}
			if tm.After.Path != "" {
				if _, ok := allowedFiles[tm.After.Path]; !ok {
					return nil, nil, fmt.Errorf("candidate track path %q is not in queue item files", tm.After.Path)
				}
			}
		}
		attached = cloneCandidate(*req.Candidate)
		if strings.TrimSpace(attached.ID) == "" {
			switch {
			case releaseID != "":
				attached.ID = releaseID
			case recordingID != "":
				attached.ID = recordingID
			default:
				attached.ID = "manual-" + newQueueID()
			}
		}
	} else if releaseID != "" || recordingID != "" || (req.Candidate != nil && strings.TrimSpace(req.Candidate.ID) != "") {
		if installing {
			return nil, nil, errors.New("beets installation is in progress")
		}
		if venvExists, ver := m.probeInstalledVersion(ctx); !venvExists || ver == "" {
			return nil, nil, errors.New("beets is not installed")
		}

		lookupReleaseID := releaseID
		lookupRecordingID := recordingID
		if lookupReleaseID == "" && lookupRecordingID == "" && req.Candidate != nil {
			lookupReleaseID = strings.TrimSpace(req.Candidate.ID)
		}

		out, err := m.runSearch(ctx, searchInput{
			Files:       itemSnap.Files,
			CurrentTags: itemSnap.CurrentTags,
			ReleaseID:   lookupReleaseID,
			RecordingID: lookupRecordingID,
			Limit:       1,
		})
		if err != nil {
			return nil, nil, err
		}
		if len(out.Candidates) == 0 {
			return nil, nil, errors.New("no matching release or recording found on MusicBrainz")
		}
		attached = cloneCandidate(out.Candidates[0])
	} else {
		return nil, nil, errors.New("releaseId, recordingId, or candidate is required")
	}

	m.mu.Lock()
	target := m.findQueueItemLocked(queueID)
	if target == nil {
		m.mu.Unlock()
		return nil, nil, fmt.Errorf("queue item %q not found", queueID)
	}
	if target.Status == QueueStatusApplied {
		m.mu.Unlock()
		return nil, nil, errors.New("cannot attach candidate to an already applied queue item")
	}

	updatedCands := make([]Candidate, 0, len(target.Candidates)+1)
	updatedCands = append(updatedCands, cloneCandidate(attached))
	for _, existing := range target.Candidates {
		if existing.ID == attached.ID {
			continue
		}
		updatedCands = append(updatedCands, existing)
	}
	target.Candidates = updatedCands
	target.SelectedCandidateID = attached.ID
	if target.Status == QueueStatusError || target.Status == QueueStatusPendingReview {
		target.Status = QueueStatusPendingReview
	}
	target.Error = ""
	target.UpdatedAt = time.Now().UTC()

	if err := m.saveQueueLocked(); err != nil {
		m.mu.Unlock()
		return nil, nil, err
	}
	updatedItem := cloneQueueItem(target)
	attachedCopy := cloneCandidate(attached)
	m.mu.Unlock()

	return &updatedItem, &attachedCopy, nil
}

func (m *Manager) runSearch(ctx context.Context, in searchInput) (*searchOutput, error) {
	helperPath, err := m.ensureHelperScript()
	if err != nil {
		return nil, err
	}

	m.mu.RLock()
	cfg := m.config
	runner := m.runner
	m.mu.RUnlock()

	if strings.TrimSpace(in.PathTemplate) == "" {
		in.PathTemplate = cfg.PathTemplate
	}
	if strings.TrimSpace(in.SingletonTemplate) == "" {
		in.SingletonTemplate = cfg.SingletonTemplate
	}

	payload, err := json.Marshal(in)
	if err != nil {
		return nil, fmt.Errorf("encode search payload: %w", err)
	}

	stdout, stderr, runErr := runner.Run(ctx, m.VenvPython(), []string{helperPath, "search"}, payload)
	if runErr != nil {
		return nil, errors.New(formatCommandError("search MusicBrainz", stderr, runErr))
	}

	var out searchOutput
	if err := json.Unmarshal(stdout, &out); err != nil {
		return nil, fmt.Errorf("decode search response: %w", err)
	}
	if out.Candidates == nil {
		out.Candidates = []Candidate{}
	}
	return &out, nil
}

func (m *Manager) runIdentify(ctx context.Context, sourceDir string, files []string) (*identifyOutput, error) {
	if m.identifySem != nil {
		select {
		case m.identifySem <- struct{}{}:
			defer func() { <-m.identifySem }()
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}

	helperPath, err := m.ensureHelperScript()
	if err != nil {
		return nil, err
	}

	m.mu.RLock()
	cfg := m.config
	runner := m.runner
	m.mu.RUnlock()

	payload, err := json.Marshal(identifyInput{
		Files:             files,
		UseAcoustID:       cfg.UseAcoustID,
		AcoustIDKey:       cfg.AcoustIDKey,
		PathTemplate:      cfg.PathTemplate,
		SingletonTemplate: cfg.SingletonTemplate,
		TargetDir:         sourceDir,
	})
	if err != nil {
		return nil, fmt.Errorf("encode identify payload: %w", err)
	}

	stdout, stderr, runErr := runner.Run(ctx, m.VenvPython(), []string{helperPath, "identify"}, payload)
	if runErr != nil {
		return nil, errors.New(formatCommandError("identify files", stderr, runErr))
	}

	var out identifyOutput
	if err := json.Unmarshal(stdout, &out); err != nil {
		return nil, fmt.Errorf("decode identify response: %w", err)
	}
	return &out, nil
}

func (m *Manager) createQueueItem(libraryID int, sourceDir string, files []string) (QueueItem, error) {
	return m.createQueueItemWithOpts(libraryID, sourceDir, files, false, "")
}

func (m *Manager) createLibraryQueueItem(libraryID int, sourceDir string, files []string, label string) (QueueItem, error) {
	return m.createQueueItemWithOpts(libraryID, sourceDir, files, true, label)
}

func (m *Manager) createQueueItemWithOpts(libraryID int, sourceDir string, files []string, isLibraryItem bool, label string) (QueueItem, error) {
	now := time.Now().UTC()
	item := &QueueItem{
		ID:            newQueueID(),
		CreatedAt:     now,
		UpdatedAt:     now,
		Status:        QueueStatusIdentifying,
		LibraryID:     libraryID,
		SourceDir:     sourceDir,
		IsLibraryItem: isLibraryItem,
		Label:         label,
		Files:         append([]string(nil), files...),
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	m.queue = append(m.queue, item)
	if err := m.saveQueueLocked(); err != nil {
		return QueueItem{}, err
	}
	return cloneQueueItem(item), nil
}

func (m *Manager) setQueueError(id string, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	item := m.findQueueItemLocked(id)
	if item == nil {
		return
	}
	item.Status = QueueStatusError
	item.Error = err.Error()
	item.UpdatedAt = time.Now().UTC()
	if saveErr := m.saveQueueLocked(); saveErr != nil {
		m.logger.Error("failed to save tagger queue error state", "err", saveErr)
	}
}

func (m *Manager) findQueueItemLocked(id string) *QueueItem {
	for _, item := range m.queue {
		if item.ID == id {
			return item
		}
	}
	return nil
}

func (m *Manager) ensureHelperScript() (string, error) {
	if err := os.MkdirAll(m.dataDir, 0o755); err != nil {
		return "", fmt.Errorf("create data directory: %w", err)
	}
	helperPath := filepath.Join(m.dataDir, helperFileName)
	existing, err := os.ReadFile(helperPath)
	if err == nil && bytes.Equal(existing, helperPy) {
		return helperPath, nil
	}
	if err := writeFileAtomic(helperPath, helperPy, 0o755); err != nil {
		return "", fmt.Errorf("write helper script: %w", err)
	}
	return helperPath, nil
}

func (m *Manager) loadState() {
	cfgPath := filepath.Join(m.dataDir, configFileName)
	if raw, err := os.ReadFile(cfgPath); err == nil {
		var cfg Config
		if err := json.Unmarshal(raw, &cfg); err == nil {
			cfg.Normalize()
			m.config = cfg
		} else {
			m.logger.Warn("failed to parse tagger config, using defaults", "path", cfgPath, "err", err)
		}
	}

	queuePath := filepath.Join(m.dataDir, queueFileName)
	if raw, err := os.ReadFile(queuePath); err == nil {
		var items []*QueueItem
		if err := json.Unmarshal(raw, &items); err == nil {
			dirty := false
			now := time.Now().UTC()
			for _, item := range items {
				if item != nil && item.Status == QueueStatusIdentifying {
					item.Status = QueueStatusError
					if item.Error == "" {
						item.Error = "identification interrupted by server restart"
					}
					item.UpdatedAt = now
					dirty = true
				}
			}
			m.queue = items
			if dirty {
				if err := m.saveQueueLocked(); err != nil {
					m.logger.Warn("failed to persist recovered tagger queue", "path", queuePath, "err", err)
				}
			}
		} else {
			m.logger.Warn("failed to parse tagger queue, starting empty", "path", queuePath, "err", err)
		}
	}
}

func (m *Manager) saveConfigLocked() error {
	raw, err := json.MarshalIndent(m.config, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal tagger config: %w", err)
	}
	return writeFileAtomic(filepath.Join(m.dataDir, configFileName), raw, 0o600)
}

func (m *Manager) saveQueueLocked() error {
	raw, err := json.MarshalIndent(m.queue, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal tagger queue: %w", err)
	}
	return writeFileAtomic(filepath.Join(m.dataDir, queueFileName), raw, 0o600)
}

func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".tagger-tmp-*")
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

func probeBeetsVersion(ctx context.Context, runner Runner, venvPython string) (string, error) {
	stdout, stderr, err := runner.Run(ctx, venvPython, []string{"-c", "import beets; print(beets.__version__)"}, nil)
	if err != nil {
		return "", errors.New(formatCommandError("probe beets version", stderr, err))
	}
	ver := strings.TrimSpace(string(stdout))
	if ver == "" {
		return "", errors.New("empty beets version output")
	}
	return ver, nil
}

func buildApplyTracks(item QueueItem, req ApplyRequest) ([]TrackTags, string, error) {
	allowedFiles := make(map[string]struct{}, len(item.Files))
	for _, f := range item.Files {
		if f != "" {
			allowedFiles[f] = struct{}{}
		}
	}

	var tracks []TrackTags
	var coverURL string

	if req.CandidateID != "" {
		var selected *Candidate
		for i := range item.Candidates {
			if item.Candidates[i].ID == req.CandidateID {
				selected = &item.Candidates[i]
				break
			}
		}
		if selected == nil {
			return nil, "", fmt.Errorf("candidate %q not found in queue item %q", req.CandidateID, item.ID)
		}
		coverURL = selected.CoverURL
		tracks = make([]TrackTags, 0, len(selected.Tracks))
		for _, tm := range selected.Tracks {
			t := tm.After
			if t.Path == "" {
				t.Path = tm.SourcePath
			}
			if t.Filename == "" && t.Path != "" {
				t.Filename = filepath.Base(t.Path)
			}
			tracks = append(tracks, t)
		}
	} else if len(item.CurrentTags) > 0 {
		tracks = append([]TrackTags(nil), item.CurrentTags...)
	} else {
		tracks = make([]TrackTags, 0, len(item.Files))
		for _, f := range item.Files {
			tracks = append(tracks, TrackTags{
				Path:     f,
				Filename: filepath.Base(f),
			})
		}
	}

	if len(req.Overrides) > 0 {
		byPath := make(map[string]int, len(tracks))
		for i, t := range tracks {
			if t.Path != "" {
				byPath[t.Path] = i
			}
		}
		for i, ov := range req.Overrides {
			if ov.Path != "" {
				if _, ok := allowedFiles[ov.Path]; !ok {
					return nil, "", fmt.Errorf("override path %q is not in queue item files", ov.Path)
				}
			}
			targetIdx := -1
			if ov.Path != "" {
				if idx, ok := byPath[ov.Path]; ok {
					targetIdx = idx
				}
			} else if i < len(tracks) {
				targetIdx = i
			}
			if targetIdx >= 0 {
				tracks[targetIdx] = mergeTrackOverride(tracks[targetIdx], ov)
			} else if ov.Path != "" {
				tracks = append(tracks, ov)
				byPath[ov.Path] = len(tracks) - 1
			}
		}
	}

	if len(tracks) == 0 {
		return nil, "", errors.New("no tracks available to apply")
	}

	for _, t := range tracks {
		if t.Path == "" {
			return nil, "", errors.New("track entry missing path")
		}
		if _, ok := allowedFiles[t.Path]; !ok {
			return nil, "", fmt.Errorf("track path %q is not in queue item files", t.Path)
		}
	}

	return tracks, coverURL, nil
}

func mergeTrackOverride(base, ov TrackTags) TrackTags {
	out := base
	if ov.Title != "" {
		out.Title = ov.Title
	}
	if len(ov.Artists) > 0 {
		out.Artists = append([]string(nil), ov.Artists...)
		if ov.Artist != "" {
			out.Artist = ov.Artist
		} else {
			out.Artist = strings.Join(ov.Artists, "; ")
		}
	} else if ov.Artist != "" {
		out.Artist = ov.Artist
		out.Artists = nil
	}
	if ov.Album != "" {
		out.Album = ov.Album
	}
	if len(ov.AlbumArtists) > 0 {
		out.AlbumArtists = append([]string(nil), ov.AlbumArtists...)
		if ov.AlbumArtist != "" {
			out.AlbumArtist = ov.AlbumArtist
		} else {
			out.AlbumArtist = strings.Join(ov.AlbumArtists, "; ")
		}
	} else if ov.AlbumArtist != "" {
		out.AlbumArtist = ov.AlbumArtist
		out.AlbumArtists = nil
	}
	if ov.Genre != "" {
		out.Genre = ov.Genre
	}
	if ov.Year > 0 {
		out.Year = ov.Year
	}
	if ov.Track > 0 {
		out.Track = ov.Track
	}
	if ov.TrackTotal > 0 {
		out.TrackTotal = ov.TrackTotal
	}
	if ov.Disc > 0 {
		out.Disc = ov.Disc
	}
	if ov.DiscTotal > 0 {
		out.DiscTotal = ov.DiscTotal
	}
	if ov.MBRecordingID != "" {
		out.MBRecordingID = ov.MBRecordingID
	}
	if ov.MBReleaseID != "" {
		out.MBReleaseID = ov.MBReleaseID
	}
	if ov.MBReleaseGroupID != "" {
		out.MBReleaseGroupID = ov.MBReleaseGroupID
	}
	if ov.ISRC != "" {
		out.ISRC = ov.ISRC
	}
	if ov.Barcode != "" {
		out.Barcode = ov.Barcode
	}
	if ov.CatalogNum != "" {
		out.CatalogNum = ov.CatalogNum
	}
	if ov.Label != "" {
		out.Label = ov.Label
	}
	return out
}

func formatCommandError(action string, stderr []byte, err error) string {
	detail := strings.TrimSpace(string(stderr))
	if detail != "" {
		return fmt.Sprintf("%s: %v (%s)", action, err, detail)
	}
	return fmt.Sprintf("%s: %v", action, err)
}

func newQueueID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("q-%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b[:])
}

func cloneTrackTags(t TrackTags) TrackTags {
	if t.Artists != nil {
		t.Artists = append([]string(nil), t.Artists...)
	}
	if t.AlbumArtists != nil {
		t.AlbumArtists = append([]string(nil), t.AlbumArtists...)
	}
	return t
}

func cloneCandidate(c Candidate) Candidate {
	cc := c
	if c.Tracks != nil {
		cc.Tracks = make([]TrackMatch, len(c.Tracks))
		for j, tm := range c.Tracks {
			tm.Before = cloneTrackTags(tm.Before)
			tm.After = cloneTrackTags(tm.After)
			cc.Tracks[j] = tm
		}
	}
	return cc
}

func cloneQueueItem(src *QueueItem) QueueItem {
	cp := *src
	if src.Files != nil {
		cp.Files = append([]string(nil), src.Files...)
	}
	if src.CurrentTags != nil {
		cp.CurrentTags = make([]TrackTags, len(src.CurrentTags))
		for i, t := range src.CurrentTags {
			cp.CurrentTags[i] = cloneTrackTags(t)
		}
	}
	if src.AppliedPaths != nil {
		cp.AppliedPaths = append([]string(nil), src.AppliedPaths...)
	}
	if src.Candidates != nil {
		cp.Candidates = make([]Candidate, len(src.Candidates))
		for i, c := range src.Candidates {
			cp.Candidates[i] = cloneCandidate(c)
		}
	}
	return cp
}
