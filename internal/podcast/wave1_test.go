package podcast

import (
	"context"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pulsar-dt/onzoku/internal/db"
	"github.com/pulsar-dt/onzoku/internal/db/sqlite"
	"github.com/pulsar-dt/onzoku/internal/scanner"
)

func TestWebmExtensionClassifiedAsAudio(t *testing.T) {
	ext, err := extForContentType("audio/webm")
	if err != nil || ext != ".webm" {
		t.Fatalf("extForContentType(audio/webm) = (%q, %v), want (.webm, nil)", ext, err)
	}
	if got := scanner.Classify("webm"); got != "audio" {
		t.Fatalf("scanner.Classify(webm) = %q, want audio", got)
	}
}

func TestWorkerAsyncDeduplicatedAndPeriodicRefresh(t *testing.T) {
	ctx := context.Background()
	conn, err := sqlite.Open(":memory:")
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	if err := sqlite.Apply(conn, slog.Default()); err != nil {
		t.Fatalf("sqlite.Apply: %v", err)
	}
	store, err := db.NewStore(conn)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	defer func() { _ = store.Close() }()

	if err := store.Extras.CreateChannel(ctx, &db.PodcastChannelModel{
		ID:     "ch-1",
		URL:    "https://example.com/feed.xml",
		Title:  "Initial Title",
		Status: "completed",
	}); err != nil {
		t.Fatalf("CreateChannel: %v", err)
	}

	w := NewWorker(store, nil, t.TempDir(), 50, slog.Default())
	started := make(chan struct{})
	release := make(chan struct{})
	var calls atomic.Int32

	w.SetFetchFunc(func(fctx context.Context, rawURL string) (*Feed, error) {
		n := calls.Add(1)
		if n == 1 {
			close(started)
			select {
			case <-release:
			case <-fctx.Done():
				return nil, fctx.Err()
			}
		}
		return &Feed{
			Title:       "Updated Podcast",
			Description: "Refreshed",
			Episodes: []Episode{{
				Title: "Episode 1",
				URL:   "https://example.com/ep1.webm",
			}},
		}, nil
	})
	w.SetRefreshInterval(40 * time.Millisecond)
	w.Start()
	defer w.Stop()

	// 1. TriggerRefresh is async and deduplicates concurrent triggers.
	if !w.TriggerRefresh() {
		t.Fatalf("first TriggerRefresh returned false, want true")
	}
	<-started
	if w.TriggerRefresh() {
		t.Fatalf("second concurrent TriggerRefresh returned true, want false (deduplicated)")
	}
	close(release)

	// Wait for initial refresh + at least one periodic tick to run.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		ch, _ := store.Extras.GetChannel(ctx, "ch-1")
		if ch != nil && ch.Title == "Updated Podcast" && calls.Load() >= 2 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	if got := calls.Load(); got < 2 {
		t.Fatalf("expected manual + periodic refresh calls >= 2, got %d", got)
	}
	eps, err := store.Extras.GetEpisodesByChannel(ctx, "ch-1")
	if err != nil || len(eps) != 1 || eps[0].Title != "Episode 1" {
		t.Fatalf("episodes after refresh = (%+v, %v), want 1 episode", eps, err)
	}
}
