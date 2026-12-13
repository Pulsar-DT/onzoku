package scanner

import (
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestWatcherTriggersDebouncedCallbackAndShutsDownCleanly(t *testing.T) {
	root1 := t.TempDir()
	root2 := t.TempDir()

	var (
		mu       sync.Mutex
		triggers []int
		notifyCh = make(chan int, 16)
	)

	w := NewWatcher(
		[]LibraryWatchTarget{
			{ID: 1, Path: root1},
			{ID: 2, Path: root2},
		},
		80*time.Millisecond,
		nil,
		func(libraryID int) {
			mu.Lock()
			triggers = append(triggers, libraryID)
			mu.Unlock()
			notifyCh <- libraryID
		},
	)

	if err := w.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer w.Stop()

	// Ignored and non-media files should NOT trigger callback.
	for _, name := range []string{".DS_Store", "track.tmp", "album.part", ".hidden.flac", "album.nfo", "rip.log"} {
		if err := os.WriteFile(filepath.Join(root1, name), []byte("x"), 0o644); err != nil {
			t.Fatalf("write ignored file %s: %v", name, err)
		}
	}
	select {
	case id := <-notifyCh:
		t.Fatalf("unexpected trigger for ignored files: libraryID=%d", id)
	case <-time.After(180 * time.Millisecond):
	}

	// Multiple rapid writes in root1 should coalesce into one trigger for library 1.
	for i := 0; i < 3; i++ {
		if err := os.WriteFile(filepath.Join(root1, "song.flac"), []byte("audio"), 0o644); err != nil {
			t.Fatalf("write song.flac: %v", err)
		}
		time.Sleep(15 * time.Millisecond)
	}

	select {
	case id := <-notifyCh:
		if id != 1 {
			t.Fatalf("got libraryID %d, want 1", id)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for library 1 trigger")
	}

	// Creating a new subdirectory in root2 and adding a file inside it should trigger library 2.
	sub := filepath.Join(root2, "Artist", "Album")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	time.Sleep(30 * time.Millisecond)
	if err := os.WriteFile(filepath.Join(sub, "01.flac"), []byte("audio"), 0o644); err != nil {
		t.Fatalf("write nested song: %v", err)
	}

	select {
	case id := <-notifyCh:
		if id != 2 {
			t.Fatalf("got libraryID %d, want 2", id)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for library 2 trigger")
	}

	// Stop should cancel pending timers and exit cleanly.
	if err := os.WriteFile(filepath.Join(root1, "late.flac"), []byte("audio"), 0o644); err != nil {
		t.Fatalf("write late.flac: %v", err)
	}
	w.Stop()
	// Calling Stop a second time must be a safe no-op.
	w.Stop()
}
