package server

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pulsar-dt/onzoku/internal/db"
)

const (
	defaultLyricsPrefetchDelayMs     = 500
	maxLyricsPrefetchDelayMs         = 10000
	defaultLyricsPrefetchConcurrency = 1
	maxLyricsPrefetchConcurrency     = 4
)

type lyricsPrefetchOptions struct {
	DelayMs     int `json:"delayMs"`
	Concurrency int `json:"concurrency"`
	Limit       int `json:"limit"`
}

type lyricsPrefetchStatus struct {
	Running     bool   `json:"running"`
	Cancelled   bool   `json:"cancelled"`
	StartedAt   string `json:"startedAt,omitempty"`
	FinishedAt  string `json:"finishedAt,omitempty"`
	Total       int    `json:"total"`
	Processed   int    `json:"processed"`
	Fetched     int    `json:"fetched"`
	Skipped     int    `json:"skipped"`
	NotFound    int    `json:"notFound"`
	Failed      int    `json:"failed"`
	DelayMs     int    `json:"delayMs"`
	Concurrency int    `json:"concurrency"`
	LastError   string `json:"lastError,omitempty"`
}

type lyricsPrefetchManager struct {
	server *Server

	mu      sync.Mutex
	running bool
	cancel  context.CancelFunc
	wg      sync.WaitGroup
	status  lyricsPrefetchStatus
}

func newLyricsPrefetchManager(s *Server) *lyricsPrefetchManager {
	return &lyricsPrefetchManager{server: s}
}

func (m *lyricsPrefetchManager) Status() lyricsPrefetchStatus {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.status
}

func (m *lyricsPrefetchManager) Cancel() bool {
	m.mu.Lock()
	cancel := m.cancel
	wasRunning := m.running
	if wasRunning {
		m.status.Cancelled = true
	}
	m.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	return wasRunning
}

func (m *lyricsPrefetchManager) Stop() {
	if m == nil {
		return
	}
	m.Cancel()
	m.wg.Wait()
}

func (m *lyricsPrefetchManager) Start(baseCtx context.Context, opts lyricsPrefetchOptions) (lyricsPrefetchStatus, bool, error) {
	if opts.DelayMs < 0 {
		opts.DelayMs = defaultLyricsPrefetchDelayMs
	}
	if opts.DelayMs > maxLyricsPrefetchDelayMs {
		opts.DelayMs = maxLyricsPrefetchDelayMs
	}
	if opts.Concurrency <= 0 {
		opts.Concurrency = defaultLyricsPrefetchConcurrency
	}
	if opts.Concurrency > maxLyricsPrefetchConcurrency {
		opts.Concurrency = maxLyricsPrefetchConcurrency
	}
	if opts.Limit < 0 {
		opts.Limit = 0
	}

	m.mu.Lock()
	if m.running {
		st := m.status
		m.mu.Unlock()
		return st, false, nil
	}
	tracks, err := m.server.store.Tracks.ListTracksMissingLyrics(baseCtx, opts.Limit)
	if err != nil {
		m.mu.Unlock()
		return lyricsPrefetchStatus{}, false, err
	}

	runCtx, cancel := context.WithCancel(baseCtx)
	now := time.Now().UTC().Format(time.RFC3339)
	m.running = true
	m.cancel = cancel
	m.status = lyricsPrefetchStatus{
		Running:     true,
		StartedAt:   now,
		Total:       len(tracks),
		DelayMs:     opts.DelayMs,
		Concurrency: opts.Concurrency,
	}
	st := m.status
	m.wg.Add(1)
	m.mu.Unlock()

	go m.run(runCtx, cancel, tracks, opts)
	return st, true, nil
}

func (m *lyricsPrefetchManager) run(ctx context.Context, cancel context.CancelFunc, tracks []db.LyricsPrefetchTrackRow, opts lyricsPrefetchOptions) {
	defer m.wg.Done()
	defer cancel()
	defer func() {
		m.mu.Lock()
		m.running = false
		m.cancel = nil
		m.status.Running = false
		m.status.FinishedAt = time.Now().UTC().Format(time.RFC3339)
		m.mu.Unlock()
	}()

	if len(tracks) == 0 {
		return
	}

	jobs := make(chan db.LyricsPrefetchTrackRow)
	var workerWG sync.WaitGroup
	delay := time.Duration(opts.DelayMs) * time.Millisecond

	for i := 0; i < opts.Concurrency; i++ {
		workerWG.Add(1)
		go func() {
			defer workerWG.Done()
			first := true
			for row := range jobs {
				if ctx.Err() != nil {
					return
				}
				if !first && delay > 0 {
					timer := time.NewTimer(delay)
					select {
					case <-ctx.Done():
						timer.Stop()
						return
					case <-timer.C:
					}
				}
				first = false
				m.prefetchOne(ctx, row)
			}
		}()
	}

	for _, row := range tracks {
		select {
		case <-ctx.Done():
			close(jobs)
			workerWG.Wait()
			return
		case jobs <- row:
		}
	}
	close(jobs)
	workerWG.Wait()
}

func (m *lyricsPrefetchManager) prefetchOne(ctx context.Context, row db.LyricsPrefetchTrackRow) {
	trackStub := &db.TrackModel{
		ID:       row.ID,
		Path:     row.Path,
		Title:    row.Title,
		Artist:   row.Artist,
		Album:    row.Album,
		Duration: row.Duration,
	}

	// Skip tracks that already have a valid sidecar .lrc/.lyricsfile.yaml on disk.
	if row.Path != "" {
		sc := readSidecarLyrics(row.Path)
		if sc.found() && strings.TrimSpace(sc.text()) != "" {
			m.server.syncTrackSidecarLyricsInDB(ctx, trackStub, sc.primaryPath(), sc.text())
			m.mu.Lock()
			m.status.Processed++
			m.status.Skipped++
			m.mu.Unlock()
			return
		}
	}

	text, _, _, src := m.server.resolveLyrics(ctx, row.Artist, row.Title, row.Album, trackStub, false, false)
	if ctx.Err() != nil {
		return
	}

	if strings.TrimSpace(text) != "" {
		// Ensure the fetched lyrics are persisted in media_file.lyrics even if the audio directory
		// is read-only or unavailable for sidecar writes.
		source := src.Source
		if source == "" {
			source = "prefetch"
		}
		if len(trackStub.Lyrics) == 0 && m.server.store != nil && m.server.store.Scanner != nil {
			encoded, err := json.Marshal([]storedLyricEntry{{
				Text:   text,
				Source: source,
			}})
			if err == nil {
				if serr := m.server.store.Scanner.SetLyrics(ctx, row.ID, encoded); serr != nil {
					m.mu.Lock()
					m.status.Processed++
					m.status.Failed++
					m.status.LastError = serr.Error()
					m.mu.Unlock()
					return
				}
			}
		}
		m.mu.Lock()
		m.status.Processed++
		m.status.Fetched++
		m.mu.Unlock()
		return
	}

	m.mu.Lock()
	m.status.Processed++
	m.status.NotFound++
	m.mu.Unlock()
}

func (s *Server) ensureLyricsPrefetch() *lyricsPrefetchManager {
	if s.lyricsPrefetch == nil {
		s.lyricsPrefetch = newLyricsPrefetchManager(s)
	}
	return s.lyricsPrefetch
}

type lyricsPrefetchActionReq struct {
	Action      string `json:"action"`
	DelayMs     *int   `json:"delayMs"`
	Concurrency *int   `json:"concurrency"`
	Limit       *int   `json:"limit"`
}

func (s *Server) onzokuLyricsPrefetchStatusHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeOnzokuError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	mgr := s.ensureLyricsPrefetch()
	writeOnzokuJSON(w, http.StatusOK, map[string]any{
		"status": mgr.Status(),
	})
}

func (s *Server) onzokuLyricsPrefetchHandler(w http.ResponseWriter, r *http.Request) {
	mgr := s.ensureLyricsPrefetch()

	if r.Method == http.MethodGet {
		writeOnzokuJSON(w, http.StatusOK, map[string]any{
			"status": mgr.Status(),
		})
		return
	}

	if r.Method == http.MethodDelete {
		cancelled := mgr.Cancel()
		writeOnzokuJSON(w, http.StatusOK, map[string]any{
			"cancelled": cancelled,
			"status":    mgr.Status(),
		})
		return
	}

	if r.Method != http.MethodPost {
		writeOnzokuError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	var req lyricsPrefetchActionReq
	if strings.Contains(strings.ToLower(r.Header.Get("Content-Type")), "application/json") && r.Body != nil {
		if err := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 1<<20)).Decode(&req); err != nil {
			writeOnzokuError(w, http.StatusBadRequest, "invalid JSON payload")
			return
		}
	}

	action := strings.ToLower(strings.TrimSpace(req.Action))
	if action == "" {
		action = strings.ToLower(strings.TrimSpace(r.FormValue("action")))
	}
	if action == "" {
		action = "start"
	}

	switch action {
	case "cancel", "stop":
		cancelled := mgr.Cancel()
		writeOnzokuJSON(w, http.StatusOK, map[string]any{
			"cancelled": cancelled,
			"status":    mgr.Status(),
		})
		return

	case "start":
		opts := lyricsPrefetchOptions{
			DelayMs:     defaultLyricsPrefetchDelayMs,
			Concurrency: defaultLyricsPrefetchConcurrency,
		}
		if req.DelayMs != nil {
			opts.DelayMs = *req.DelayMs
		} else if raw := strings.TrimSpace(r.FormValue("delayMs")); raw != "" {
			n, err := strconv.Atoi(raw)
			if err != nil || n < 0 {
				writeOnzokuError(w, http.StatusBadRequest, "delayMs must be a non-negative integer")
				return
			}
			opts.DelayMs = n
		}
		if req.Concurrency != nil {
			opts.Concurrency = *req.Concurrency
		} else if raw := strings.TrimSpace(r.FormValue("concurrency")); raw != "" {
			n, err := strconv.Atoi(raw)
			if err != nil || n < 1 {
				writeOnzokuError(w, http.StatusBadRequest, "concurrency must be a positive integer")
				return
			}
			opts.Concurrency = n
		}
		if req.Limit != nil {
			opts.Limit = *req.Limit
		} else if raw := strings.TrimSpace(r.FormValue("limit")); raw != "" {
			n, err := strconv.Atoi(raw)
			if err != nil || n < 0 {
				writeOnzokuError(w, http.StatusBadRequest, "limit must be a non-negative integer")
				return
			}
			opts.Limit = n
		}

		baseCtx := s.bgCtx
		if baseCtx == nil {
			baseCtx = context.Background()
		}
		st, started, err := mgr.Start(baseCtx, opts)
		if err != nil {
			writeOnzokuError(w, http.StatusInternalServerError, "failed to start lyrics prefetch")
			return
		}
		writeOnzokuJSON(w, http.StatusOK, map[string]any{
			"started":        started,
			"alreadyRunning": !started,
			"status":         st,
		})
		return

	default:
		writeOnzokuError(w, http.StatusBadRequest, "action must be start or cancel")
	}
}
