package tagger

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"go.senan.xyz/taglib"

	"github.com/pulsar-dt/onzoku/internal/scanner"
)

type runnerCall struct {
	cmd   string
	args  []string
	stdin []byte
}

type fakeRunner struct {
	mu    sync.Mutex
	calls []runnerCall
	fn    func(ctx context.Context, cmd string, args []string, stdin []byte) ([]byte, []byte, error)
}

func (f *fakeRunner) Run(ctx context.Context, cmd string, args []string, stdin []byte) ([]byte, []byte, error) {
	f.mu.Lock()
	f.calls = append(f.calls, runnerCall{
		cmd:   cmd,
		args:  append([]string(nil), args...),
		stdin: append([]byte(nil), stdin...),
	})
	fn := f.fn
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, cmd, args, stdin)
	}
	return nil, nil, nil
}

func (f *fakeRunner) Calls() []runnerCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]runnerCall, len(f.calls))
	copy(out, f.calls)
	return out
}

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func TestRenderPathAndSanitization(t *testing.T) {
	t.Run("standard template", func(t *testing.T) {
		got := RenderPath(DefaultPathTemplate, TrackTags{
			AlbumArtist: "Daft Punk",
			Artist:      "Daft Punk",
			Album:       "Discovery",
			Year:        2001,
			Track:       3,
			Title:       "Digital Love",
		}, ".flac")
		want := "Daft Punk/Discovery (2001)/03 - Digital Love.flac"
		if got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	})

	t.Run("fallbacks for missing tags", func(t *testing.T) {
		got := RenderPath("$albumartist/$album ($year)/Disc $disc/$track - $title [$genre]", TrackTags{}, "MP3")
		want := "Unknown Artist/Unknown Album (0000)/Disc 1/00 - Untitled [Unknown Genre].mp3"
		if got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	})

	t.Run("albumartist falls back to artist", func(t *testing.T) {
		got := RenderPath("$albumartist/$title", TrackTags{Artist: "Nujabes", Title: "Feather"}, ".opus")
		want := "Nujabes/Feather.opus"
		if got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	})

	t.Run("sanitizes unsafe chars control chars and traversal", func(t *testing.T) {
		got := RenderPath("../$albumartist/$album/$track - $title", TrackTags{
			AlbumArtist: "AC/DC: Live*?",
			Album:       `Back\In"Black<|>`,
			Track:       12,
			Title:       "Hell\x00s Bells\t\n",
		}, ".flac")
		if strings.Contains(got, "..") {
			t.Fatalf("rendered path still contains traversal: %q", got)
		}
		for _, bad := range []string{":", "*", "?", `"`, "<", ">", "|", "\x00", "\\"} {
			if strings.Contains(got, bad) {
				t.Fatalf("rendered path contains forbidden char %q: %q", bad, got)
			}
		}
		want := "AC_DC_ Live__/Back_In_Black___/12 - Hells Bells.flac"
		if got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	})

	t.Run("presets and previews", func(t *testing.T) {
		if len(TemplatePresets) < 4 {
			t.Fatalf("expected at least 4 presets, got %d", len(TemplatePresets))
		}
		for _, p := range TemplatePresets {
			previews := PreviewTemplate(p.Template)
			if len(previews) < 2 {
				t.Fatalf("preset %q produced %d previews", p.Name, len(previews))
			}
			for _, pr := range previews {
				if pr == "" || strings.Contains(pr, "$") {
					t.Fatalf("preset %q produced invalid preview %q", p.Name, pr)
				}
			}
		}
	})
}

func TestSafeDestPath(t *testing.T) {
	root := t.TempDir()

	dest, err := SafeDestPath(root, "Daft Punk/Discovery (2001)/01 - One More Time.flac")
	if err != nil {
		t.Fatalf("unexpected error for valid relative path: %v", err)
	}
	wantPrefix := filepath.Clean(root) + string(filepath.Separator)
	if !strings.HasPrefix(dest, wantPrefix) {
		t.Fatalf("dest %q does not start with %q", dest, wantPrefix)
	}

	invalidCases := []string{
		"",
		"   ",
		"/etc/passwd",
		"../outside.flac",
		"artist/../../outside.flac",
		`artist\..\..\outside.flac`,
		".",
	}
	for _, rel := range invalidCases {
		if _, err := SafeDestPath(root, rel); err == nil {
			t.Errorf("SafeDestPath(%q, %q) expected error, got nil", root, rel)
		}
	}

	if _, err := SafeDestPath("", "a/b.flac"); err == nil {
		t.Error("expected error for empty rootDir")
	}
}

func TestConfigAndQueuePersistence(t *testing.T) {
	dir := t.TempDir()
	m := NewManager(dir, discardLogger(), nil)

	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.AutoApplyThreshold = 1.5 // should clamp to 1.0
	cfg.ReviewAll = true
	cfg.PathTemplate = "" // should normalize to default
	cfg.AcoustIDKey = "test-key"

	updated, err := m.UpdateConfig(cfg)
	if err != nil {
		t.Fatalf("UpdateConfig: %v", err)
	}
	if updated.AutoApplyThreshold != 1.0 {
		t.Fatalf("expected clamped threshold 1.0, got %v", updated.AutoApplyThreshold)
	}
	if updated.PathTemplate != DefaultPathTemplate {
		t.Fatalf("expected default path template, got %q", updated.PathTemplate)
	}

	// Create fake venv python so IdentifyNow sees beets installed.
	if err := os.MkdirAll(filepath.Dir(m.VenvPython()), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(m.VenvPython(), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	// Add a queue item via IdentifyNow with fake runner.
	m.SetRunner(&fakeRunner{
		fn: func(_ context.Context, _ string, args []string, _ []byte) ([]byte, []byte, error) {
			if len(args) >= 1 && args[0] == "-c" {
				return []byte("2.4.0\n"), nil, nil
			}
			b, err := json.Marshal(identifyOutput{
				CurrentTags: []TrackTags{{Path: "/music/a.flac", Title: "Old"}},
				Candidates:  []Candidate{{ID: "c1", Album: "Album", Artist: "Artist", Confidence: 80}},
			})
			return b, nil, err
		},
	})
	item, err := m.IdentifyNow(context.Background(), 7, "/music", []string{"/music/a.flac"})
	if err != nil {
		t.Fatalf("IdentifyNow: %v", err)
	}

	// Reload a brand-new Manager from the same dataDir.
	m2 := NewManager(dir, discardLogger(), nil)
	gotCfg := m2.Config()
	if !gotCfg.Enabled || !gotCfg.ReviewAll || gotCfg.AcoustIDKey != "test-key" {
		t.Fatalf("reloaded config mismatch: %+v", gotCfg)
	}
	reloadedItem, ok := m2.GetQueueItem(item.ID)
	if !ok {
		t.Fatalf("expected persisted queue item %q after reload", item.ID)
	}
	if reloadedItem.Status != QueueStatusPendingReview || reloadedItem.LibraryID != 7 {
		t.Fatalf("unexpected reloaded queue item: %+v", reloadedItem)
	}
}

func TestEnqueueUploadThresholdAndReviewAll(t *testing.T) {
	makeIdentifyOutput := func(conf float64) []byte {
		b, _ := json.Marshal(identifyOutput{
			CurrentTags: []TrackTags{{Path: "/music/01.flac", Title: "Track 1"}},
			Candidates: []Candidate{
				{
					ID:         "mb-rel-1",
					DataSource: "MusicBrainz",
					Album:      "Discovery",
					Artist:     "Daft Punk",
					Year:       2001,
					Confidence: conf,
					Distance:   (100 - conf) / 100,
					CoverURL:   "https://coverartarchive.org/release/mb-rel-1/front-250",
					Tracks: []TrackMatch{
						{
							SourcePath: "/music/01.flac",
							After: TrackTags{
								Path:        "/music/01.flac",
								Title:       "One More Time",
								Artist:      "Daft Punk",
								Album:       "Discovery",
								AlbumArtist: "Daft Punk",
								Year:        2001,
								Track:       1,
							},
						},
					},
				},
			},
		})
		return b
	}

	t.Run("auto-applies when confidence meets threshold and ReviewAll is false", func(t *testing.T) {
		dir := t.TempDir()
		var rescanMu sync.Mutex
		var rescannedLibs []int
		m := NewManager(dir, discardLogger(), func(_ context.Context, libraryID int) {
			rescanMu.Lock()
			rescannedLibs = append(rescannedLibs, libraryID)
			rescanMu.Unlock()
		})

		cfg := DefaultConfig()
		cfg.AutoApplyThreshold = 0.90
		cfg.ReviewAll = false
		if _, err := m.UpdateConfig(cfg); err != nil {
			t.Fatal(err)
		}

		m.SetRunner(&fakeRunner{
			fn: func(_ context.Context, _ string, args []string, _ []byte) ([]byte, []byte, error) {
				if len(args) >= 2 && args[1] == "identify" {
					return makeIdentifyOutput(95.0), nil, nil
				}
				if len(args) >= 2 && args[1] == "apply" {
					b, _ := json.Marshal(applyOutput{
						AppliedPaths: []string{"/music/Daft Punk/Discovery (2001)/01 - One More Time.flac"},
					})
					return b, nil, nil
				}
				return nil, nil, errors.New("unexpected command")
			},
		})

		item, err := m.EnqueueUpload(context.Background(), 3, "/music", []string{"/music/01.flac"})
		if err != nil {
			t.Fatalf("EnqueueUpload: %v", err)
		}
		m.Wait()

		got, ok := m.GetQueueItem(item.ID)
		if !ok {
			t.Fatal("queue item missing")
		}
		if got.Status != QueueStatusApplied {
			t.Fatalf("expected status %q, got %q (err=%q)", QueueStatusApplied, got.Status, got.Error)
		}
		if got.SelectedCandidateID != "mb-rel-1" {
			t.Fatalf("expected selected candidate mb-rel-1, got %q", got.SelectedCandidateID)
		}
		if len(got.AppliedPaths) != 1 {
			t.Fatalf("expected 1 applied path, got %v", got.AppliedPaths)
		}
		rescanMu.Lock()
		defer rescanMu.Unlock()
		if len(rescannedLibs) != 1 || rescannedLibs[0] != 3 {
			t.Fatalf("expected rescan for library 3, got %v", rescannedLibs)
		}
	})

	t.Run("stays pending_review when confidence is below threshold", func(t *testing.T) {
		dir := t.TempDir()
		rescanCalled := false
		m := NewManager(dir, discardLogger(), func(_ context.Context, _ int) {
			rescanCalled = true
		})

		m.SetRunner(&fakeRunner{
			fn: func(_ context.Context, _ string, args []string, _ []byte) ([]byte, []byte, error) {
				if len(args) >= 2 && args[1] == "identify" {
					return makeIdentifyOutput(82.0), nil, nil
				}
				return nil, nil, errors.New("apply should not be called")
			},
		})

		item, err := m.EnqueueUpload(context.Background(), 1, "/music", []string{"/music/01.flac"})
		if err != nil {
			t.Fatal(err)
		}
		m.Wait()

		got, _ := m.GetQueueItem(item.ID)
		if got.Status != QueueStatusPendingReview {
			t.Fatalf("expected pending_review, got %q", got.Status)
		}
		if rescanCalled {
			t.Fatal("rescan should not be triggered when not auto-applied")
		}
	})

	t.Run("never auto-applies when ReviewAll is true", func(t *testing.T) {
		dir := t.TempDir()
		m := NewManager(dir, discardLogger(), nil)
		cfg := DefaultConfig()
		cfg.ReviewAll = true
		cfg.AutoApplyThreshold = 0.50
		if _, err := m.UpdateConfig(cfg); err != nil {
			t.Fatal(err)
		}

		m.SetRunner(&fakeRunner{
			fn: func(_ context.Context, _ string, args []string, _ []byte) ([]byte, []byte, error) {
				if len(args) >= 2 && args[1] == "identify" {
					return makeIdentifyOutput(99.5), nil, nil
				}
				return nil, nil, errors.New("apply should not be called when ReviewAll is true")
			},
		})

		item, err := m.EnqueueUpload(context.Background(), 1, "/music", []string{"/music/01.flac"})
		if err != nil {
			t.Fatal(err)
		}
		m.Wait()

		got, _ := m.GetQueueItem(item.ID)
		if got.Status != QueueStatusPendingReview {
			t.Fatalf("expected pending_review with ReviewAll=true, got %q", got.Status)
		}
	})
}

func TestApplyWithManualOverridesAndSkipDelete(t *testing.T) {
	dir := t.TempDir()
	var rescanned int
	m := NewManager(dir, discardLogger(), func(_ context.Context, libraryID int) {
		rescanned = libraryID
	})

	if err := os.MkdirAll(filepath.Dir(m.VenvPython()), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(m.VenvPython(), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	var capturedApply applyInput
	m.SetRunner(&fakeRunner{
		fn: func(_ context.Context, _ string, args []string, stdin []byte) ([]byte, []byte, error) {
			if len(args) >= 1 && args[0] == "-c" {
				return []byte("2.4.0\n"), nil, nil
			}
			if len(args) >= 2 && args[1] == "identify" {
				b, _ := json.Marshal(identifyOutput{
					CurrentTags: []TrackTags{{Path: "/music/01.flac", Title: "Raw"}},
					Candidates: []Candidate{
						{
							ID:       "cand-1",
							Album:    "Discovery",
							Artist:   "Daft Punk",
							CoverURL: "https://coverartarchive.org/release/cand-1/front-250",
							Tracks: []TrackMatch{
								{
									SourcePath: "/music/01.flac",
									After: TrackTags{
										Path:        "/music/01.flac",
										Title:       "One More Time",
										Artist:      "Daft Punk",
										Album:       "Discovery",
										AlbumArtist: "Daft Punk",
										Year:        2001,
										Track:       1,
									},
								},
							},
						},
					},
				})
				return b, nil, nil
			}
			if len(args) >= 2 && args[1] == "apply" {
				if err := json.Unmarshal(stdin, &capturedApply); err != nil {
					return nil, nil, err
				}
				b, _ := json.Marshal(applyOutput{
					AppliedPaths: []string{"/music/01.flac"},
				})
				return b, nil, nil
			}
			return nil, nil, errors.New("unexpected command")
		},
	})

	item, err := m.IdentifyNow(context.Background(), 42, "/music", []string{"/music/01.flac"})
	if err != nil {
		t.Fatalf("IdentifyNow: %v", err)
	}

	orgFalse := false
	fetchFalse := false
	applied, err := m.Apply(context.Background(), ApplyRequest{
		QueueID:       item.ID,
		CandidateID:   "cand-1",
		OrganizeFiles: &orgFalse,
		FetchArt:      &fetchFalse,
		PathTemplate:  "$artist - $title",
		Overrides: []TrackTags{
			{
				Path:  "/music/01.flac",
				Title: "One More Time (Club Mix)",
				Genre: "French House",
			},
		},
	})
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if applied.Status != QueueStatusApplied {
		t.Fatalf("expected applied status, got %q", applied.Status)
	}
	if rescanned != 42 {
		t.Fatalf("expected rescan callback for library 42, got %d", rescanned)
	}
	if capturedApply.OrganizeFiles || capturedApply.FetchArt {
		t.Fatalf("expected request overrides OrganizeFiles=false, FetchArt=false, got %+v", capturedApply)
	}
	if capturedApply.PathTemplate != "$artist - $title" {
		t.Fatalf("expected custom pathTemplate, got %q", capturedApply.PathTemplate)
	}
	if len(capturedApply.Tracks) != 1 {
		t.Fatalf("expected 1 track in apply payload, got %d", len(capturedApply.Tracks))
	}
	tr := capturedApply.Tracks[0]
	if tr.Title != "One More Time (Club Mix)" || tr.Genre != "French House" || tr.Artist != "Daft Punk" {
		t.Fatalf("merged override mismatch: %+v", tr)
	}

	// Skip and Delete
	skipped, err := m.Skip(item.ID)
	if err != nil {
		t.Fatalf("Skip: %v", err)
	}
	if skipped.Status != QueueStatusSkipped {
		t.Fatalf("expected skipped status, got %q", skipped.Status)
	}

	if err := m.Delete(item.ID); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, ok := m.GetQueueItem(item.ID); ok {
		t.Fatal("expected item to be deleted")
	}
	if err := m.Delete("nonexistent"); err == nil {
		t.Fatal("expected error deleting nonexistent item")
	}
}

func TestInstallUninstallLifecycle(t *testing.T) {
	dir := t.TempDir()
	m := NewManager(dir, discardLogger(), nil)

	m.SetLookPath(func(bin string) (string, error) {
		switch bin {
		case "python3":
			return "/usr/bin/python3", nil
		case "fpcalc":
			return "/usr/bin/fpcalc", nil
		default:
			return "", errors.New("not found")
		}
	})

	st := m.Status(context.Background())
	if st.Installed || st.Installing {
		t.Fatalf("expected clean initial state, got %+v", st)
	}
	if !st.PythonAvailable || !st.FpcalcAvailable {
		t.Fatalf("expected python3 and fpcalc available, got %+v", st)
	}

	blockInstall := make(chan struct{})
	installStarted := make(chan struct{})
	var startOnce sync.Once

	m.SetRunner(&fakeRunner{
		fn: func(_ context.Context, cmd string, args []string, _ []byte) ([]byte, []byte, error) {
			if cmd == "/usr/bin/python3" && len(args) >= 2 && args[1] == "venv" {
				startOnce.Do(func() { close(installStarted) })
				<-blockInstall
				// Create fake venv python binary so os.Stat(VenvPython()) succeeds.
				venvPy := m.VenvPython()
				if err := os.MkdirAll(filepath.Dir(venvPy), 0o755); err != nil {
					return nil, nil, err
				}
				if err := os.WriteFile(venvPy, []byte("#!/bin/sh\n"), 0o755); err != nil {
					return nil, nil, err
				}
				return []byte("venv created\n"), nil, nil
			}
			if strings.HasSuffix(cmd, "pip") {
				return []byte("Successfully installed beets-2.2.0\n"), nil, nil
			}
			if cmd == m.VenvPython() && len(args) >= 2 && args[0] == "-c" {
				return []byte("2.2.0\n"), nil, nil
			}
			return nil, nil, errors.New("unexpected command: " + cmd)
		},
	})

	if err := m.StartInstall(context.Background()); err != nil {
		t.Fatalf("StartInstall: %v", err)
	}
	<-installStarted

	// While installing: concurrent StartInstall and Uninstall must be rejected.
	if err := m.StartInstall(context.Background()); err == nil {
		t.Fatal("expected error on concurrent StartInstall")
	}
	if err := m.Uninstall(context.Background()); err == nil {
		t.Fatal("expected error on Uninstall while installing")
	}
	if st := m.Status(context.Background()); !st.Installing {
		t.Fatalf("expected Installing=true, got %+v", st)
	}

	close(blockInstall)
	m.Wait()

	st = m.Status(context.Background())
	if !st.Installed || st.Installing || st.BeetsVersion != "2.2.0" || st.LastError != "" {
		t.Fatalf("expected installed beets 2.2.0, got %+v", st)
	}
	if !strings.Contains(st.InstallLog, "Installed beets 2.2.0") {
		t.Fatalf("expected install log to record success, got %q", st.InstallLog)
	}

	// Uninstall removes venv and resets state.
	if err := m.Uninstall(context.Background()); err != nil {
		t.Fatalf("Uninstall: %v", err)
	}
	if _, err := os.Stat(m.VenvPath()); !os.IsNotExist(err) {
		t.Fatalf("expected venv directory to be removed, stat err=%v", err)
	}
	st = m.Status(context.Background())
	if st.Installed || st.BeetsVersion != "" {
		t.Fatalf("expected uninstalled state after Uninstall, got %+v", st)
	}
}

func TestInstallFailureRecordsError(t *testing.T) {
	dir := t.TempDir()
	m := NewManager(dir, discardLogger(), nil)
	m.SetLookPath(func(bin string) (string, error) {
		if bin == "python3" {
			return "/usr/bin/python3", nil
		}
		return "", errors.New("not found")
	})
	m.SetRunner(&fakeRunner{
		fn: func(_ context.Context, cmd string, args []string, _ []byte) ([]byte, []byte, error) {
			if len(args) >= 2 && args[1] == "venv" {
				// Simulate partial venv created before pip fails.
				venvPy := filepath.Join(m.VenvPath(), "bin", "python")
				if err := os.MkdirAll(filepath.Dir(venvPy), 0o755); err != nil {
					return nil, nil, err
				}
				if err := os.WriteFile(venvPy, []byte("#!/bin/sh\n"), 0o755); err != nil {
					return nil, nil, err
				}
				return nil, nil, nil
			}
			if strings.HasSuffix(cmd, "pip") {
				return nil, []byte("network unreachable"), errors.New("exit status 1")
			}
			return nil, nil, nil
		},
	})

	if err := m.StartInstall(context.Background()); err != nil {
		t.Fatalf("StartInstall: %v", err)
	}
	m.Wait()

	// Partial venv must be cleaned up on pip install failure.
	if _, err := os.Stat(m.VenvPath()); !os.IsNotExist(err) {
		t.Fatalf("expected partial venv to be removed after pip failure, stat err=%v", err)
	}

	st := m.Status(context.Background())
	if st.Installed || st.Installing {
		t.Fatalf("expected failed install state, got %+v", st)
	}
	if st.LastError == "" || !strings.Contains(st.InstallLog, "network unreachable") {
		t.Fatalf("expected error details in status, got lastError=%q log=%q", st.LastError, st.InstallLog)
	}
}

func TestAutoTagEnabledAndAlbumBatch(t *testing.T) {
	dir := t.TempDir()
	var rescannedLib int
	m := NewManager(dir, discardLogger(), func(_ context.Context, libraryID int) {
		rescannedLib = libraryID
	})

	// Initially disabled and no venv -> false.
	if m.AutoTagEnabled() {
		t.Fatal("expected AutoTagEnabled=false by default")
	}

	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.AutoApplyThreshold = 0.85
	cfg.ReviewAll = false
	if _, err := m.UpdateConfig(cfg); err != nil {
		t.Fatal(err)
	}
	// Enabled, but venv python does not exist yet -> false.
	if m.AutoTagEnabled() {
		t.Fatal("expected AutoTagEnabled=false when venv python is missing")
	}

	// Create fake venv python with broken/missing beets -> AutoTagEnabled must remain false!
	if err := os.MkdirAll(filepath.Dir(m.VenvPython()), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(m.VenvPython(), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	m.SetRunner(&fakeRunner{
		fn: func(_ context.Context, _ string, args []string, _ []byte) ([]byte, []byte, error) {
			if len(args) >= 1 && args[0] == "-c" {
				return nil, []byte("ModuleNotFoundError: No module named 'beets'"), errors.New("exit status 1")
			}
			return nil, nil, errors.New("unexpected")
		},
	})
	if m.AutoTagEnabled() {
		t.Fatal("expected AutoTagEnabled=false for broken/partial venv where beets probe fails")
	}

	var capturedIdentify identifyInput
	var capturedApply applyInput
	m.SetRunner(&fakeRunner{
		fn: func(_ context.Context, _ string, args []string, stdin []byte) ([]byte, []byte, error) {
			if len(args) >= 1 && args[0] == "-c" {
				return []byte("2.4.0\n"), nil, nil
			}
			if len(args) >= 2 && args[1] == "identify" {
				if err := json.Unmarshal(stdin, &capturedIdentify); err != nil {
					return nil, nil, err
				}
				b, _ := json.Marshal(identifyOutput{
					CurrentTags: []TrackTags{
						{Path: "/music/Uploads/01.flac", Title: "Track 1"},
						{Path: "/music/Uploads/02.flac", Title: "Track 2"},
					},
					Candidates: []Candidate{
						{
							ID:         "mb-album-1",
							DataSource: "MusicBrainz",
							Album:      "Midnight Echoes",
							Artist:     "Neon Drift",
							Year:       2025,
							Confidence: 96.0,
							Tracks: []TrackMatch{
								{
									SourcePath: "/music/Uploads/01.flac",
									After:      TrackTags{Path: "/music/Uploads/01.flac", Title: "Intro", Artist: "Neon Drift", Album: "Midnight Echoes", AlbumArtist: "Neon Drift", Year: 2025, Track: 1},
								},
								{
									SourcePath: "/music/Uploads/02.flac",
									After:      TrackTags{Path: "/music/Uploads/02.flac", Title: "Drive", Artist: "Neon Drift", Album: "Midnight Echoes", AlbumArtist: "Neon Drift", Year: 2025, Track: 2},
								},
							},
						},
					},
				})
				return b, nil, nil
			}
			if len(args) >= 2 && args[1] == "apply" {
				if err := json.Unmarshal(stdin, &capturedApply); err != nil {
					return nil, nil, err
				}
				b, _ := json.Marshal(applyOutput{
					AppliedPaths: []string{
						"/music/Neon Drift/Midnight Echoes (2025)/01 - Intro.flac",
						"/music/Neon Drift/Midnight Echoes (2025)/02 - Drive.flac",
					},
				})
				return b, nil, nil
			}
			return nil, nil, errors.New("unexpected command")
		},
	})

	if !m.AutoTagEnabled() {
		t.Fatal("expected AutoTagEnabled=true when enabled and beets is installed")
	}

	batchFiles := []string{"/music/Uploads/01.flac", "/music/Uploads/02.flac"}
	item, err := m.EnqueueUpload(context.Background(), 9, "/music", batchFiles)
	if err != nil {
		t.Fatalf("EnqueueUpload: %v", err)
	}
	m.Wait()

	if len(capturedIdentify.Files) != 2 {
		t.Fatalf("expected 2 files in album identify batch, got %v", capturedIdentify.Files)
	}
	if capturedIdentify.TargetDir != "/music" || capturedApply.TargetDir != "/music" {
		t.Fatalf("expected targetDir=/music, got identify=%q apply=%q", capturedIdentify.TargetDir, capturedApply.TargetDir)
	}
	got, ok := m.GetQueueItem(item.ID)
	if !ok || got.Status != QueueStatusApplied {
		t.Fatalf("expected applied queue item, got %+v (ok=%v)", got, ok)
	}
	if rescannedLib != 9 {
		t.Fatalf("expected rescan for library 9, got %d", rescannedLib)
	}
}

func TestIdentifyNowRejectsWhenBeetsNotInstalled(t *testing.T) {
	dir := t.TempDir()
	m := NewManager(dir, discardLogger(), nil)

	item, err := m.IdentifyNow(context.Background(), 1, "/music", []string{"/music/a.flac"})
	if err == nil {
		t.Fatalf("expected error when beets is not installed, got item %+v", item)
	}
	if len(m.Queue()) != 0 {
		t.Fatalf("expected queue to remain empty when beets is not installed, got %d items", len(m.Queue()))
	}
}

func TestPreinstalledTaggerPythonEnv(t *testing.T) {
	dir := t.TempDir()
	customPy := filepath.Join(dir, "preinstalled-python")
	if err := os.WriteFile(customPy, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ONZOKU_TAGGER_PYTHON", customPy)

	m := NewManager(dir, discardLogger(), nil)
	if got := m.VenvPython(); got != customPy {
		t.Fatalf("VenvPython() = %q, want %q", got, customPy)
	}
}

func TestHelperPyConfigureBeetsPlugins(t *testing.T) {
	pyBin, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not available")
	}

	dir := t.TempDir()
	helperPath := filepath.Join(dir, "helper.py")
	if err := os.WriteFile(helperPath, helperPy, 0o644); err != nil {
		t.Fatal(err)
	}

	script := `
import importlib.util, json, shutil, sys, types

spec = importlib.util.spec_from_file_location("helper", sys.argv[1])
helper = importlib.util.module_from_spec(spec)
spec.loader.exec_module(helper)

class FakeConfig(dict):
    def clear(self):
        super().clear()
    def read(self, user=False, defaults=True):
        self["acoustid"] = {}
        self["chroma"] = {}

def run_case(use_acoustid, has_fpcalc, fail_musicbrainz):
    cfg = FakeConfig()
    loaded_calls = []
    find_calls = []

    beets_mod = types.ModuleType("beets")
    beets_mod.config = cfg

    plugins_mod = types.ModuleType("beets.plugins")
    def load_plugins(names=None):
        names = list(names) if names is not None else list(cfg.get("plugins", []))
        if fail_musicbrainz and "musicbrainz" in names:
            raise RuntimeError("no musicbrainz plugin")
        loaded_calls.append(names)
    def find_plugins():
        find_calls.append(list(cfg.get("plugins", [])))
    plugins_mod.load_plugins = load_plugins
    plugins_mod.find_plugins = find_plugins
    beets_mod.plugins = plugins_mod

    sys.modules["beets"] = beets_mod
    sys.modules["beets.plugins"] = plugins_mod
    orig_which = shutil.which
    shutil.which = (lambda name: "/usr/bin/fpcalc" if (has_fpcalc and name == "fpcalc") else None)
    try:
        helper._configure_beets(use_acoustid=use_acoustid, acoustid_key="k123")
    finally:
        shutil.which = orig_which

    return {
        "plugins": cfg.get("plugins"),
        "loaded": loaded_calls,
        "find": find_calls,
        "apikey": cfg.get("acoustid", {}).get("apikey", ""),
    }

results = {
    "no_acoustid": run_case(False, False, False),
    "with_acoustid": run_case(True, True, False),
    "legacy_beets": run_case(True, True, True),
}
print(json.dumps(results))
`
	cmd := exec.Command(pyBin, "-c", script, helperPath)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("python3 test script failed: %v\noutput: %s", err, string(out))
	}

	// Extract last JSON line (stderr warnings may precede it in CombinedOutput).
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	jsonLine := lines[len(lines)-1]

	var res map[string]struct {
		Plugins []string   `json:"plugins"`
		Loaded  [][]string `json:"loaded"`
		Find    [][]string `json:"find"`
		APIKey  string     `json:"apikey"`
	}
	if err := json.Unmarshal([]byte(jsonLine), &res); err != nil {
		t.Fatalf("unmarshal python output %q: %v", jsonLine, err)
	}

	c1 := res["no_acoustid"]
	if len(c1.Plugins) != 1 || c1.Plugins[0] != "musicbrainz" {
		t.Fatalf("no_acoustid plugins = %v, want [musicbrainz]", c1.Plugins)
	}
	if len(c1.Loaded) != 1 || len(c1.Find) != 1 {
		t.Fatalf("no_acoustid expected load_plugins and find_plugins to be called, got loaded=%v find=%v", c1.Loaded, c1.Find)
	}

	c2 := res["with_acoustid"]
	if len(c2.Plugins) != 2 || c2.Plugins[0] != "musicbrainz" || c2.Plugins[1] != "chroma" {
		t.Fatalf("with_acoustid plugins = %v, want [musicbrainz chroma]", c2.Plugins)
	}
	if c2.APIKey != "k123" || len(c2.Find) != 1 {
		t.Fatalf("with_acoustid unexpected: %+v", c2)
	}

	c3 := res["legacy_beets"]
	if len(c3.Plugins) != 1 || c3.Plugins[0] != "chroma" {
		t.Fatalf("legacy_beets plugins = %v, want [chroma]", c3.Plugins)
	}
	if len(c3.Find) != 1 {
		t.Fatalf("legacy_beets expected find_plugins to be called, got %v", c3.Find)
	}
}

func TestHelperPyMultiArtistTagging(t *testing.T) {
	pyBin, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not available")
	}

	dir := t.TempDir()
	helperPath := filepath.Join(dir, "helper.py")
	if err := os.WriteFile(helperPath, helperPy, 0o644); err != nil {
		t.Fatal(err)
	}
	dummyAudio := filepath.Join(dir, "track.flac")
	if err := os.WriteFile(dummyAudio, []byte("fake"), 0o644); err != nil {
		t.Fatal(err)
	}

	script := `
import importlib.util, json, sys, types

spec = importlib.util.spec_from_file_location("helper", sys.argv[1])
helper = importlib.util.module_from_spec(spec)
spec.loader.exec_module(helper)
audio_path = sys.argv[2]

class FakeInfo:
    def __init__(self, **kw):
        for k, v in kw.items():
            setattr(self, k, v)

before = {"path": audio_path, "filename": "track.flac", "duration": 200, "format": "FLAC"}

# 1. Track with multiple artists in info.artists and '&' join in info.artist
t_amp = helper._track_info_to_tags(
    FakeInfo(title="Die With A Smile", artist="Lady Gaga & Bruno Mars", artists=["Lady Gaga", "Bruno Mars"], index=1, year=2024),
    before,
    album_info=FakeInfo(album="Die With A Smile", artist="Lady Gaga & Bruno Mars", artists=["Lady Gaga", "Bruno Mars"], year=2024),
)

# 2. Track with 'feat.' join phrase
t_feat = helper._track_info_to_tags(
    FakeInfo(title="Get Lucky", artist="Daft Punk feat. Pharrell Williams", artists=["Daft Punk", "Pharrell Williams"], index=8, year=2013),
    before,
    album_info=FakeInfo(album="Random Access Memories", artist="Daft Punk", artists=["Daft Punk"], year=2013),
)

# 3. Track with '×' join phrase
t_cross = helper._track_info_to_tags(
    FakeInfo(title="Collab", artist="Artist A × Artist B", artists=["Artist A", "Artist B"], index=1, year=2025),
    before,
)

# 4. Fallback when artists list is missing (feat., ×, semicolon, and single bands with &/,/)
t_fallback_feat = helper._track_info_to_tags(
    FakeInfo(title="Song", artist="Artist A feat. Artist B ft. Artist C"),
    before,
)
t_fallback_cross = helper._track_info_to_tags(
    FakeInfo(title="Song", artist="Artist A × Artist B"),
    before,
)
t_single_amp = helper._track_info_to_tags(
    FakeInfo(title="The Sound of Silence", artist="Simon & Garfunkel", artists=["Simon & Garfunkel"]),
    before,
)
t_single_amp_no_list = helper._track_info_to_tags(
    FakeInfo(title="September", artist="Earth, Wind & Fire"),
    before,
)
t_single_slash_no_list = helper._track_info_to_tags(
    FakeInfo(title="Back in Black", artist="AC/DC"),
    before,
)
t_credit_fallback = helper._track_info_to_tags(
    FakeInfo(title="Credit", artist="JAY-Z & Kanye West", artists=None, artists_credit=["JAY-Z", "Kanye West"]),
    before,
)

# 5. Fake mediafile module for read_mediafile_tags and cmd_apply
written_records = []

class FakeMediaFile:
    def __init__(self, path):
        self.path = path
        self.title = "Existing"
        self.artist = "Lady Gaga & Bruno Mars"
        self.artists = ["Lady Gaga", "Bruno Mars"]
        self.album = "Single"
        self.albumartist = "Lady Gaga & Bruno Mars"
        self.albumartists = ["Lady Gaga", "Bruno Mars"]
        self.genre = "Pop"
        self.year = 2024
        self.track = 1
        self.tracktotal = 1
        self.disc = 1
        self.disctotal = 1
        self.length = 200.0
        self.format = "FLAC"
        self.mb_trackid = ""
        self.mb_albumid = ""
        self.images = []
    def save(self):
        written_records.append({
            "artist": self.artist,
            "artists": self.artists,
            "albumartist": self.albumartist,
            "albumartists": self.albumartists,
        })

mf_mod = types.ModuleType("mediafile")
mf_mod.MediaFile = FakeMediaFile
mf_mod.Image = object
mf_mod.ImageType = types.SimpleNamespace(front=3)
sys.modules["mediafile"] = mf_mod

read_tags = helper.read_mediafile_tags(audio_path)

# Apply with explicit artists/albumArtists lists
helper.cmd_apply({
    "tracks": [
        {
            "path": audio_path,
            "title": "Collab",
            "artist": "Artist A & Artist B",
            "artists": ["Artist A", "Artist B"],
            "album": "Joint LP",
            "albumArtist": "Album A & Album B",
            "albumArtists": ["Album A", "Album B"],
        },
        {
            "path": audio_path,
            "title": "Manual Override",
            "artist": "Solo One; Solo Two",
            "album": "Split",
            "albumArtist": "AA One; AA Two",
        },
    ],
    "organizeFiles": False,
    "fetchArt": False,
})

print(json.dumps({
    "t_amp": t_amp,
    "t_feat": t_feat,
    "t_cross": t_cross,
    "t_fallback_feat": t_fallback_feat,
    "t_fallback_cross": t_fallback_cross,
    "t_single_amp": t_single_amp,
    "t_single_amp_no_list": t_single_amp_no_list,
    "t_single_slash_no_list": t_single_slash_no_list,
    "t_credit_fallback": t_credit_fallback,
    "read_tags": read_tags,
    "written": written_records,
}))
`
	cmd := exec.Command(pyBin, "-c", script, helperPath, dummyAudio)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("python3 multi-artist test failed: %v\noutput: %s", err, string(out))
	}

	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	var res struct {
		TAmp                TrackTags `json:"t_amp"`
		TFeat               TrackTags `json:"t_feat"`
		TCross              TrackTags `json:"t_cross"`
		TFallbackFeat       TrackTags `json:"t_fallback_feat"`
		TFallbackCross      TrackTags `json:"t_fallback_cross"`
		TSingleAmp          TrackTags `json:"t_single_amp"`
		TSingleAmpNoList    TrackTags `json:"t_single_amp_no_list"`
		TSingleSlashNoList  TrackTags `json:"t_single_slash_no_list"`
		TCreditFallback     TrackTags `json:"t_credit_fallback"`
		ReadTags            TrackTags `json:"read_tags"`
		Written             []struct {
			Artist       string   `json:"artist"`
			Artists      []string `json:"artists"`
			AlbumArtist  string   `json:"albumartist"`
			AlbumArtists []string `json:"albumartists"`
		} `json:"written"`
	}
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &res); err != nil {
		t.Fatalf("unmarshal python output: %v\nraw: %s", err, string(out))
	}

	if res.TAmp.Artist != "Lady Gaga; Bruno Mars" || !reflect.DeepEqual(res.TAmp.Artists, []string{"Lady Gaga", "Bruno Mars"}) {
		t.Fatalf("t_amp artist mismatch: %+v", res.TAmp)
	}
	if res.TAmp.AlbumArtist != "Lady Gaga; Bruno Mars" || !reflect.DeepEqual(res.TAmp.AlbumArtists, []string{"Lady Gaga", "Bruno Mars"}) {
		t.Fatalf("t_amp albumArtist mismatch: %+v", res.TAmp)
	}
	if res.TFeat.Artist != "Daft Punk; Pharrell Williams" || !reflect.DeepEqual(res.TFeat.Artists, []string{"Daft Punk", "Pharrell Williams"}) {
		t.Fatalf("t_feat mismatch: %+v", res.TFeat)
	}
	if res.TFeat.AlbumArtist != "Daft Punk" || !reflect.DeepEqual(res.TFeat.AlbumArtists, []string{"Daft Punk"}) {
		t.Fatalf("t_feat albumArtist mismatch: %+v", res.TFeat)
	}
	if res.TCross.Artist != "Artist A; Artist B" || !reflect.DeepEqual(res.TCross.Artists, []string{"Artist A", "Artist B"}) {
		t.Fatalf("t_cross mismatch: %+v", res.TCross)
	}
	if res.TFallbackFeat.Artist != "Artist A; Artist B; Artist C" || !reflect.DeepEqual(res.TFallbackFeat.Artists, []string{"Artist A", "Artist B", "Artist C"}) {
		t.Fatalf("t_fallback_feat mismatch: %+v", res.TFallbackFeat)
	}
	if res.TFallbackCross.Artist != "Artist A; Artist B" {
		t.Fatalf("t_fallback_cross mismatch: %+v", res.TFallbackCross)
	}
	if res.TSingleAmp.Artist != "Simon & Garfunkel" || !reflect.DeepEqual(res.TSingleAmp.Artists, []string{"Simon & Garfunkel"}) {
		t.Fatalf("t_single_amp should not split '&': %+v", res.TSingleAmp)
	}
	if res.TSingleAmpNoList.Artist != "Earth, Wind & Fire" {
		t.Fatalf("t_single_amp_no_list should not split ',' or '&': %+v", res.TSingleAmpNoList)
	}
	if res.TSingleSlashNoList.Artist != "AC/DC" {
		t.Fatalf("t_single_slash_no_list should not split '/': %+v", res.TSingleSlashNoList)
	}
	if res.TCreditFallback.Artist != "JAY-Z; Kanye West" || !reflect.DeepEqual(res.TCreditFallback.Artists, []string{"JAY-Z", "Kanye West"}) {
		t.Fatalf("t_credit_fallback mismatch: %+v", res.TCreditFallback)
	}
	if res.ReadTags.Artist != "Lady Gaga; Bruno Mars" || !reflect.DeepEqual(res.ReadTags.Artists, []string{"Lady Gaga", "Bruno Mars"}) {
		t.Fatalf("read_mediafile_tags should prefer multi-value mf.artists: %+v", res.ReadTags)
	}
	if res.ReadTags.AlbumArtist != "Lady Gaga; Bruno Mars" || !reflect.DeepEqual(res.ReadTags.AlbumArtists, []string{"Lady Gaga", "Bruno Mars"}) {
		t.Fatalf("read_mediafile_tags should prefer multi-value mf.albumartists: %+v", res.ReadTags)
	}

	if len(res.Written) != 2 {
		t.Fatalf("expected 2 cmd_apply writes, got %d", len(res.Written))
	}
	if res.Written[0].Artist != "Artist A; Artist B" ||
		!reflect.DeepEqual(res.Written[0].Artists, []string{"Artist A", "Artist B"}) ||
		res.Written[0].AlbumArtist != "Album A; Album B" ||
		!reflect.DeepEqual(res.Written[0].AlbumArtists, []string{"Album A", "Album B"}) {
		t.Fatalf("cmd_apply write[0] mismatch: %+v", res.Written[0])
	}
	if res.Written[1].Artist != "Solo One; Solo Two" ||
		!reflect.DeepEqual(res.Written[1].Artists, []string{"Solo One", "Solo Two"}) ||
		res.Written[1].AlbumArtist != "AA One; AA Two" ||
		!reflect.DeepEqual(res.Written[1].AlbumArtists, []string{"AA One", "AA Two"}) {
		t.Fatalf("cmd_apply write[1] mismatch: %+v", res.Written[1])
	}
}

func TestMultiArtistOverrideAndScannerRoundTrip(t *testing.T) {
	// 1. Verify mergeTrackOverride keeps Artist/Artists and AlbumArtist/AlbumArtists in sync.
	base := TrackTags{
		Path:         "/music/01.flac",
		Artist:       "Artist A; Artist B",
		Artists:      []string{"Artist A", "Artist B"},
		AlbumArtist:  "Album A; Album B",
		AlbumArtists: []string{"Album A", "Album B"},
	}
	mergedStr := mergeTrackOverride(base, TrackTags{
		Artist:      "Artist X; Artist Y",
		AlbumArtist: "Album X",
	})
	if mergedStr.Artist != "Artist X; Artist Y" || mergedStr.Artists != nil {
		t.Fatalf("string override should clear stale Artists slice: %+v", mergedStr)
	}
	if mergedStr.AlbumArtist != "Album X" || mergedStr.AlbumArtists != nil {
		t.Fatalf("string override should clear stale AlbumArtists slice: %+v", mergedStr)
	}

	mergedList := mergeTrackOverride(base, TrackTags{
		Artists:      []string{"One", "Two"},
		AlbumArtists: []string{"Three", "Four"},
	})
	if mergedList.Artist != "One; Two" || !reflect.DeepEqual(mergedList.Artists, []string{"One", "Two"}) {
		t.Fatalf("list override mismatch: %+v", mergedList)
	}
	if mergedList.AlbumArtist != "Three; Four" || !reflect.DeepEqual(mergedList.AlbumArtists, []string{"Three", "Four"}) {
		t.Fatalf("album list override mismatch: %+v", mergedList)
	}

	// 2. Round-trip tags written in the tagger's format through Onzoku's scanner.ParseFile.
	fixture := filepath.Join("..", "..", "test", "data", "fixtures", "album1", "track-a.flac")
	raw, err := os.ReadFile(fixture)
	if err != nil {
		t.Skipf("audio fixture not available at %s: %v", fixture, err)
	}
	tmpPath := filepath.Join(t.TempDir(), "collab.flac")
	if err := os.WriteFile(tmpPath, raw, 0o644); err != nil {
		t.Fatal(err)
	}

	tags := map[string][]string{
		"TITLE":        {"Die With A Smile"},
		"ALBUM":        {"Die With A Smile"},
		"ARTIST":       {"Lady Gaga; Bruno Mars"},
		"ARTISTS":      {"Lady Gaga", "Bruno Mars"},
		"ALBUMARTIST":  {"Lady Gaga; Bruno Mars"},
		"ALBUMARTISTS": {"Lady Gaga", "Bruno Mars"},
		"DATE":         {"2024"},
		"TRACKNUMBER":  {"1"},
	}
	if err := taglib.WriteTags(tmpPath, tags, taglib.Clear); err != nil {
		t.Fatalf("taglib.WriteTags: %v", err)
	}

	parsed, err := scanner.ParseFile(tmpPath)
	if err != nil {
		t.Fatalf("scanner.ParseFile: %v", err)
	}
	if len(parsed.Artists) != 2 || parsed.Artists[0].Name != "Lady Gaga" || parsed.Artists[1].Name != "Bruno Mars" {
		t.Fatalf("scanner parsed artists = %+v, want [Lady Gaga, Bruno Mars]", parsed.Artists)
	}
	if len(parsed.Album.Artists) != 2 || parsed.Album.Artists[0].Name != "Lady Gaga" || parsed.Album.Artists[1].Name != "Bruno Mars" {
		t.Fatalf("scanner parsed album artists = %+v, want [Lady Gaga, Bruno Mars]", parsed.Album.Artists)
	}
	if parsed.Track.Artist != "Lady Gaga" {
		t.Fatalf("track primary artist = %q, want Lady Gaga", parsed.Track.Artist)
	}
	if parsed.Track.DisplayArtist != "Lady Gaga & Bruno Mars" {
		t.Fatalf("track displayArtist = %q, want Lady Gaga & Bruno Mars", parsed.Track.DisplayArtist)
	}
	if parsed.Track.AlbumArtist != "Lady Gaga; Bruno Mars" {
		t.Fatalf("track albumArtist = %q, want Lady Gaga; Bruno Mars", parsed.Track.AlbumArtist)
	}
	if parsed.Track.DisplayAlbumArtist != "Lady Gaga & Bruno Mars" {
		t.Fatalf("track displayAlbumArtist = %q, want Lady Gaga & Bruno Mars", parsed.Track.DisplayAlbumArtist)
	}
	if len(parsed.Track.ArtistsJSON) != 2 || len(parsed.Track.AlbumArtistsJSON) != 2 {
		t.Fatalf("expected 2 ArtistsJSON and 2 AlbumArtistsJSON, got artists=%+v albumArtists=%+v",
			parsed.Track.ArtistsJSON, parsed.Track.AlbumArtistsJSON)
	}
}

func TestManagerIdentifyConcurrencyBounded(t *testing.T) {
	dir := t.TempDir()
	m := NewManager(dir, slog.New(slog.NewTextHandler(io.Discard, nil)), nil)
	defer m.Close()

	var cur, maxSeen int32
	var mu sync.Mutex
	m.SetRunner(runnerFunc(func(ctx context.Context, cmd string, args []string, stdin []byte) ([]byte, []byte, error) {
		mu.Lock()
		cur++
		if cur > maxSeen {
			maxSeen = cur
		}
		mu.Unlock()
		time.Sleep(25 * time.Millisecond)
		mu.Lock()
		cur--
		mu.Unlock()
		return []byte(`{"currentTags":[],"candidates":[]}`), nil, nil
	}))

	for i := 0; i < 6; i++ {
		f := filepath.Join(dir, fmt.Sprintf("track-%d.mp3", i))
		if _, err := m.EnqueueUpload(context.Background(), 1, dir, []string{f}); err != nil {
			t.Fatalf("EnqueueUpload %d: %v", i, err)
		}
	}
	m.Wait()

	if maxSeen > maxIdentifyConcurrency {
		t.Fatalf("max concurrent runIdentify = %d, want <= %d", maxSeen, maxIdentifyConcurrency)
	}
	if maxSeen == 0 {
		t.Fatal("expected runIdentify to be invoked")
	}
}

func TestManagerLoadStateRecoversStuckIdentifyingItems(t *testing.T) {
	dir := t.TempDir()
	seed := []*QueueItem{
		{
			ID:     "stuck-1",
			Status: QueueStatusIdentifying,
			Files:  []string{"/music/a.flac"},
		},
		{
			ID:     "ready-1",
			Status: QueueStatusPendingReview,
			Files:  []string{"/music/b.flac"},
		},
	}
	raw, err := json.Marshal(seed)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, queueFileName), raw, 0o600); err != nil {
		t.Fatal(err)
	}

	m := NewManager(dir, slog.New(slog.NewTextHandler(io.Discard, nil)), nil)
	defer m.Close()

	stuck, ok := m.GetQueueItem("stuck-1")
	if !ok {
		t.Fatal("stuck-1 missing after loadState")
	}
	if stuck.Status != QueueStatusError {
		t.Fatalf("stuck-1 status = %q, want %q", stuck.Status, QueueStatusError)
	}
	if stuck.Error == "" {
		t.Fatal("expected non-empty error message on recovered stuck item")
	}

	ready, ok := m.GetQueueItem("ready-1")
	if !ok || ready.Status != QueueStatusPendingReview {
		t.Fatalf("ready-1 unexpectedly modified: %+v (ok=%v)", ready, ok)
	}
}

type runnerFunc func(ctx context.Context, cmd string, args []string, stdin []byte) ([]byte, []byte, error)

func (f runnerFunc) Run(ctx context.Context, cmd string, args []string, stdin []byte) ([]byte, []byte, error) {
	return f(ctx, cmd, args, stdin)
}

func TestAttachCandidateAndBuildApplyTracksPathValidation(t *testing.T) {
	dir := t.TempDir()
	allowed := filepath.Join(dir, "allowed.flac")
	outside := filepath.Join(dir, "outside.flac")

	m := NewManager(dir, discardLogger(), nil)
	defer m.Close()

	m.mu.Lock()
	m.queue = append(m.queue, &QueueItem{
		ID:        "q-path-val",
		SourceDir: dir,
		Files:     []string{allowed},
		Status:    QueueStatusPendingReview,
	})
	m.mu.Unlock()

	// Reject SourcePath outside item.Files.
	_, _, err := m.AttachCandidate(context.Background(), AttachCandidateRequest{
		QueueID: "q-path-val",
		Candidate: &Candidate{
			ID: "cand-bad-src",
			Tracks: []TrackMatch{
				{SourcePath: outside, After: TrackTags{Path: allowed, Title: "Song"}},
			},
		},
	})
	if err == nil || !strings.Contains(err.Error(), "not in queue item files") {
		t.Fatalf("expected source path rejection, got err=%v", err)
	}

	// Reject After.Path outside item.Files.
	_, _, err = m.AttachCandidate(context.Background(), AttachCandidateRequest{
		QueueID: "q-path-val",
		Candidate: &Candidate{
			ID: "cand-bad-after",
			Tracks: []TrackMatch{
				{SourcePath: allowed, After: TrackTags{Path: outside, Title: "Song"}},
			},
		},
	})
	if err == nil || !strings.Contains(err.Error(), "not in queue item files") {
		t.Fatalf("expected after path rejection, got err=%v", err)
	}

	// Accept valid paths.
	_, _, err = m.AttachCandidate(context.Background(), AttachCandidateRequest{
		QueueID: "q-path-val",
		Candidate: &Candidate{
			ID: "cand-ok",
			Tracks: []TrackMatch{
				{SourcePath: allowed, After: TrackTags{Path: allowed, Title: "Song"}},
			},
		},
	})
	if err != nil {
		t.Fatalf("expected valid candidate attach to succeed, got %v", err)
	}

	// Defense-in-depth: buildApplyTracks rejects tampered candidate paths.
	tampered := QueueItem{
		ID:    "q-tampered",
		Files: []string{allowed},
		Candidates: []Candidate{
			{
				ID: "cand-tampered",
				Tracks: []TrackMatch{
					{SourcePath: outside, After: TrackTags{Path: outside, Title: "Evil"}},
				},
			},
		},
	}
	if _, _, err := buildApplyTracks(tampered, ApplyRequest{QueueID: "q-tampered", CandidateID: "cand-tampered"}); err == nil || !strings.Contains(err.Error(), "not in queue item files") {
		t.Fatalf("expected buildApplyTracks to reject outside path, got err=%v", err)
	}
}

func TestManagerApplyGuardsConcurrentAndStatus(t *testing.T) {
	dir := t.TempDir()
	allowed := filepath.Join(dir, "track.flac")
	if err := os.WriteFile(allowed, []byte("fake"), 0o600); err != nil {
		t.Fatal(err)
	}

	m := NewManager(dir, discardLogger(), nil)
	defer m.Close()

	started := make(chan struct{})
	release := make(chan struct{})
	m.SetRunner(runnerFunc(func(ctx context.Context, cmd string, args []string, stdin []byte) ([]byte, []byte, error) {
		close(started)
		<-release
		return []byte(`{"appliedPaths":["` + filepath.ToSlash(allowed) + `"],"moved":[]}`), nil, nil
	}))

	m.mu.Lock()
	m.queue = append(m.queue,
		&QueueItem{
			ID:        "q-identifying",
			SourceDir: dir,
			Files:     []string{allowed},
			Status:    QueueStatusIdentifying,
		},
		&QueueItem{
			ID:        "q-concurrent",
			SourceDir: dir,
			Files:     []string{allowed},
			Status:    QueueStatusPendingReview,
		},
	)
	m.mu.Unlock()

	// Reject while identifying.
	if _, err := m.Apply(context.Background(), ApplyRequest{QueueID: "q-identifying"}); err == nil || !strings.Contains(err.Error(), "identified") {
		t.Fatalf("expected identifying status error, got %v", err)
	}

	// Start first Apply and wait until runner is in-flight.
	firstErrCh := make(chan error, 1)
	go func() {
		_, err := m.Apply(context.Background(), ApplyRequest{QueueID: "q-concurrent"})
		firstErrCh <- err
	}()

	<-started

	// Second concurrent Apply on the same item must fail immediately.
	if _, err := m.Apply(context.Background(), ApplyRequest{QueueID: "q-concurrent"}); err == nil || !strings.Contains(err.Error(), "already in progress") {
		t.Fatalf("expected concurrent apply error, got %v", err)
	}

	close(release)
	if err := <-firstErrCh; err != nil {
		t.Fatalf("first Apply failed: %v", err)
	}

	// Repeat Apply after Applied must fail.
	if _, err := m.Apply(context.Background(), ApplyRequest{QueueID: "q-concurrent"}); err == nil || !strings.Contains(err.Error(), "already been applied") {
		t.Fatalf("expected already applied error, got %v", err)
	}
}

func TestTrackTagsTier1IdentifiersJSONAndOverride(t *testing.T) {
	base := TrackTags{
		Path:             "/music/track.flac",
		Title:            "Song",
		Artist:           "Artist",
		MBRecordingID:    "11111111-1111-1111-1111-111111111111",
		MBReleaseID:      "22222222-2222-2222-2222-222222222222",
		MBReleaseGroupID: "33333333-3333-3333-3333-333333333333",
		ISRC:             "USRC17607839",
		Barcode:          "00602527000000",
		CatalogNum:       "CAT-001",
		Label:            "Warp Records",
	}

	raw, err := json.Marshal(base)
	if err != nil {
		t.Fatalf("marshal TrackTags: %v", err)
	}
	var decoded TrackTags
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal TrackTags: %v", err)
	}
	if decoded.MBReleaseGroupID != base.MBReleaseGroupID ||
		decoded.ISRC != base.ISRC ||
		decoded.Barcode != base.Barcode ||
		decoded.CatalogNum != base.CatalogNum ||
		decoded.Label != base.Label {
		t.Fatalf("Tier-1 identifiers did not round-trip: got %+v", decoded)
	}

	// Verify omitempty omits empty optional fields.
	emptyRaw, err := json.Marshal(TrackTags{Title: "Minimal"})
	if err != nil {
		t.Fatalf("marshal minimal TrackTags: %v", err)
	}
	for _, field := range []string{"mbReleaseGroupId", "isrc", "barcode", "catalognum", "label"} {
		if strings.Contains(string(emptyRaw), field) {
			t.Errorf("expected %q to be omitted when empty, got %s", field, string(emptyRaw))
		}
	}

	// Verify mergeTrackOverride preserves existing Tier-1 fields and applies overrides.
	merged := mergeTrackOverride(base, TrackTags{
		ISRC:  "GBAYE0000001",
		Label: "Ninja Tune",
	})
	if merged.ISRC != "GBAYE0000001" || merged.Label != "Ninja Tune" {
		t.Fatalf("override did not update ISRC/Label: %+v", merged)
	}
	if merged.MBReleaseGroupID != base.MBReleaseGroupID || merged.Barcode != base.Barcode || merged.CatalogNum != base.CatalogNum {
		t.Fatalf("override clobbered unspecified Tier-1 fields: %+v", merged)
	}
}

func TestManagerApplyRescanUsesDetachedContext(t *testing.T) {
	dir := t.TempDir()
	allowed := filepath.Join(dir, "track.flac")
	if err := os.WriteFile(allowed, []byte("fake"), 0o600); err != nil {
		t.Fatal(err)
	}

	reqCtx, cancelReq := context.WithCancel(context.Background())

	var rescanCalled bool
	var rescanCtxErr error
	m := NewManager(dir, discardLogger(), func(ctx context.Context, libraryID int) {
		rescanCalled = true
		rescanCtxErr = ctx.Err()
	})
	defer m.Close()

	m.SetRunner(runnerFunc(func(ctx context.Context, cmd string, args []string, stdin []byte) ([]byte, []byte, error) {
		// Simulate HTTP client disconnecting right as helper finishes applying tags.
		cancelReq()
		return []byte(`{"appliedPaths":["` + filepath.ToSlash(allowed) + `"],"moved":[]}`), nil, nil
	}))

	m.mu.Lock()
	m.queue = append(m.queue, &QueueItem{
		ID:        "q-detached-rescan",
		LibraryID: 7,
		SourceDir: dir,
		Files:     []string{allowed},
		Status:    QueueStatusPendingReview,
	})
	m.mu.Unlock()

	if _, err := m.Apply(reqCtx, ApplyRequest{QueueID: "q-detached-rescan"}); err != nil {
		t.Fatalf("Apply failed: %v", err)
	}
	if !rescanCalled {
		t.Fatal("expected onRescan to be called")
	}
	if rescanCtxErr != nil {
		t.Fatalf("expected detached rescan context to remain active after request ctx cancel, got err=%v", rescanCtxErr)
	}
}
