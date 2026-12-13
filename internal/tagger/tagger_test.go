package tagger

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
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

	// Add a queue item via IdentifyNow with fake runner.
	m.SetRunner(&fakeRunner{
		fn: func(_ context.Context, _ string, _ []string, _ []byte) ([]byte, []byte, error) {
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

	var capturedApply applyInput
	m.SetRunner(&fakeRunner{
		fn: func(_ context.Context, _ string, args []string, stdin []byte) ([]byte, []byte, error) {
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
		fn: func(_ context.Context, cmd string, _ []string, _ []byte) ([]byte, []byte, error) {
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

	// Create fake venv python -> true.
	if err := os.MkdirAll(filepath.Dir(m.VenvPython()), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(m.VenvPython(), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if !m.AutoTagEnabled() {
		t.Fatal("expected AutoTagEnabled=true when enabled and venv exists")
	}

	var capturedIdentify identifyInput
	var capturedApply applyInput
	m.SetRunner(&fakeRunner{
		fn: func(_ context.Context, _ string, args []string, stdin []byte) ([]byte, []byte, error) {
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
