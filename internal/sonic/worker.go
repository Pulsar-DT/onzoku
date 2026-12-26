package sonic

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ErrWorkerCrashed indicates that a persistent worker process exited unexpectedly
// (e.g. broken pipe, EOF, or corrupted stdout stream) and should be respawned.
var ErrWorkerCrashed = errors.New("sonic worker process crashed")

// workerThreadEnv pins BLAS/OpenMP thread counts to 1 per worker process so
// multiple parallel Python workers do not oversubscribe CPU cores.
var workerThreadEnv = []string{
	"OMP_NUM_THREADS=1",
	"OPENBLAS_NUM_THREADS=1",
	"MKL_NUM_THREADS=1",
}

// WorkerProcess represents a long-lived analyzer worker communicating over JSON lines.
type WorkerProcess interface {
	Analyze(ctx context.Context, trackPath string, duration float64) (*AnalysisResult, error)
	Close() error
}

// WorkerStarter spawns persistent WorkerProcess instances for batch analysis.
type WorkerStarter interface {
	StartWorker(ctx context.Context, pythonPath, analyzerPath string, env []string) (WorkerProcess, error)
}

type workerRequest struct {
	Path     string  `json:"path"`
	Duration float64 `json:"duration"`
}

type workerResponse struct {
	OK     bool            `json:"ok"`
	Result *AnalysisResult `json:"result,omitempty"`
	Error  string          `json:"error,omitempty"`
}

// cappedBuffer is a thread-safe bounded buffer for capturing worker stderr output.
type cappedBuffer struct {
	mu  sync.Mutex
	max int
	buf bytes.Buffer
}

func newCappedBuffer(maxBytes int) *cappedBuffer {
	return &cappedBuffer{max: maxBytes}
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	origLen := len(p)
	if b.max <= 0 {
		return origLen, nil
	}
	if len(p) >= b.max {
		b.buf.Reset()
		b.buf.Write(p[len(p)-b.max:])
		return origLen, nil
	}
	if b.buf.Len()+len(p) > b.max {
		drop := b.buf.Len() + len(p) - b.max
		b.buf.Next(drop)
	}
	b.buf.Write(p)
	return origLen, nil
}

func (b *cappedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return strings.TrimSpace(b.buf.String())
}

type execWorkerStarter struct{}

func (execWorkerStarter) StartWorker(ctx context.Context, pythonPath, analyzerPath string, env []string) (WorkerProcess, error) {
	cmd := exec.CommandContext(ctx, pythonPath, analyzerPath, "--worker")
	cmd.Env = append(os.Environ(), env...)
	configureWorkerCmd(cmd)

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("create worker stdin pipe: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, fmt.Errorf("create worker stdout pipe: %w", err)
	}
	stderr := newCappedBuffer(8 * 1024)
	cmd.Stderr = stderr

	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		return nil, fmt.Errorf("start sonic worker: %w", err)
	}

	return &execWorkerProcess{
		cmd:    cmd,
		stdin:  stdin,
		stdout: bufio.NewReaderSize(stdout, 64*1024),
		stderr: stderr,
	}, nil
}

type execWorkerProcess struct {
	cmd       *exec.Cmd
	stdin     io.WriteCloser
	stdout    *bufio.Reader
	stderr    *cappedBuffer
	closeOnce sync.Once
	closeErr  error
}

func (w *execWorkerProcess) stderrSuffix() string {
	if s := w.stderr.String(); s != "" {
		return " (" + s + ")"
	}
	return ""
}

func (w *execWorkerProcess) Analyze(ctx context.Context, trackPath string, duration float64) (*AnalysisResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	payload, err := json.Marshal(workerRequest{
		Path:     trackPath,
		Duration: duration,
	})
	if err != nil {
		return nil, fmt.Errorf("marshal worker request: %w", err)
	}
	payload = append(payload, '\n')

	if _, err := w.stdin.Write(payload); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("%w: write stdin: %v%s", ErrWorkerCrashed, err, w.stderrSuffix())
	}

	line, err := w.stdout.ReadBytes('\n')
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("%w: read stdout: %v%s", ErrWorkerCrashed, err, w.stderrSuffix())
	}

	var resp workerResponse
	if err := json.Unmarshal(bytes.TrimSpace(line), &resp); err != nil {
		return nil, fmt.Errorf("%w: parse worker response: %v%s", ErrWorkerCrashed, err, w.stderrSuffix())
	}
	if !resp.OK {
		msg := strings.TrimSpace(resp.Error)
		if msg == "" {
			msg = "unknown analyzer error"
		}
		return nil, errors.New(msg)
	}
	if resp.Result == nil || len(resp.Result.Embedding) == 0 {
		return nil, errors.New("sonic analyzer returned empty embedding")
	}
	return resp.Result, nil
}

func (w *execWorkerProcess) Close() error {
	w.closeOnce.Do(func() {
		_ = w.stdin.Close()

		done := make(chan error, 1)
		go func() {
			done <- w.cmd.Wait()
		}()

		timer := time.NewTimer(3 * time.Second)
		defer timer.Stop()

		select {
		case err := <-done:
			// Process has already been reaped by Wait(); do not kill by PID to avoid PID-reuse race.
			w.closeErr = err
		case <-timer.C:
			killWorkerProcessGroup(w.cmd)
			w.closeErr = <-done
		}
	})
	return w.closeErr
}

// runnerWorkerStarter adapts a one-shot Runner into a WorkerStarter so tests
// that inject a fake Runner automatically exercise the parallel worker pool.
type runnerWorkerStarter struct {
	runner Runner
}

func (s runnerWorkerStarter) StartWorker(_ context.Context, pythonPath, analyzerPath string, _ []string) (WorkerProcess, error) {
	return &runnerWorkerProcess{
		runner:       s.runner,
		pythonPath:   pythonPath,
		analyzerPath: analyzerPath,
	}, nil
}

type runnerWorkerProcess struct {
	runner       Runner
	pythonPath   string
	analyzerPath string
}

func (p *runnerWorkerProcess) Analyze(ctx context.Context, trackPath string, duration float64) (*AnalysisResult, error) {
	args := []string{p.analyzerPath, trackPath}
	if duration > 0 {
		args = append(args, strconv.FormatFloat(duration, 'f', 3, 64))
	}
	stdout, stderr, err := p.runner.Run(ctx, p.pythonPath, args, nil)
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

func (p *runnerWorkerProcess) Close() error {
	return nil
}
