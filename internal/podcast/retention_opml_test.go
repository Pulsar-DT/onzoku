package podcast

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pulsar-dt/onzoku/internal/db"
	"github.com/pulsar-dt/onzoku/internal/scanner"
)

func TestOPMLRoundTripAndNestedDedup(t *testing.T) {
	channels := []*db.PodcastChannelModel{
		{
			ID:          "ch-1",
			URL:         "https://podcasts.example.com/tech/rss.xml",
			Title:       "Tech Weekly",
			Description: "All about tech & Go",
		},
		{
			ID:          "ch-2",
			URL:         "https://podcasts.example.com/music/feed.xml",
			Title:       "Sound Design",
			Description: "Audio engineering",
		},
		{
			ID:    "ch-empty",
			URL:   "",
			Title: "Skipped Empty URL",
		},
	}

	raw, err := ExportChannelsOPML("My Library Podcasts", channels)
	if err != nil {
		t.Fatalf("ExportChannelsOPML: %v", err)
	}
	xmlStr := string(raw)
	if !strings.Contains(xmlStr, `<?xml version="1.0" encoding="UTF-8"?>`) {
		t.Errorf("missing XML header in OPML output:\n%s", xmlStr)
	}
	if !strings.Contains(xmlStr, `<opml version="2.0">`) {
		t.Errorf("missing OPML 2.0 root element:\n%s", xmlStr)
	}

	parsed, err := ParseOPML(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("ParseOPML: %v", err)
	}
	if len(parsed) != 2 {
		t.Fatalf("parsed len = %d, want 2: %+v", len(parsed), parsed)
	}
	if parsed[0].Title != "Tech Weekly" || parsed[0].XMLURL != "https://podcasts.example.com/tech/rss.xml" || parsed[0].Description != "All about tech & Go" {
		t.Errorf("parsed[0] mismatch: %+v", parsed[0])
	}
	if parsed[1].Title != "Sound Design" || parsed[1].XMLURL != "https://podcasts.example.com/music/feed.xml" {
		t.Errorf("parsed[1] mismatch: %+v", parsed[1])
	}

	// Test nested category folders and case-insensitive duplicate deduplication.
	nested := `<?xml version="1.0" encoding="UTF-8"?>
<opml version="2.0">
  <head><title>Nested</title></head>
  <body>
    <outline text="Category A">
      <outline type="rss" text="Show One" xmlUrl="https://example.com/One.xml"/>
      <outline type="rss" title="Show One Dup" xmlUrl="https://example.com/one.xml"/>
    </outline>
    <outline text="Category B">
      <outline text="Sub">
        <outline type="rss" text="Show Two" xmlUrl="https://example.com/two.xml"/>
      </outline>
    </outline>
  </body>
</opml>`
	nestedFeeds, err := ParseOPML(strings.NewReader(nested))
	if err != nil {
		t.Fatalf("ParseOPML nested: %v", err)
	}
	if len(nestedFeeds) != 2 {
		t.Fatalf("nestedFeeds len = %d, want 2: %+v", len(nestedFeeds), nestedFeeds)
	}
	if nestedFeeds[0].Title != "Show One" || nestedFeeds[1].Title != "Show Two" {
		t.Errorf("nestedFeeds = %+v", nestedFeeds)
	}
}

func TestOPMLImportDeduplicatesExistingSubscriptions(t *testing.T) {
	st, _, _, _ := newWorkerEnv(t)
	ctx := context.Background()

	existingURL := "https://93.184.216.34/already.xml"
	if err := st.Extras.CreateChannel(ctx, &db.PodcastChannelModel{
		ID:     scanner.StableID("podcastchannel|" + strings.ToLower(existingURL)),
		URL:    existingURL,
		Title:  "Already Subscribed",
		Status: "completed",
	}); err != nil {
		t.Fatalf("CreateChannel: %v", err)
	}

	doc, err := ExportOPML("Import Test", []OPMLFeed{
		{Title: "Already Subscribed Upper", XMLURL: "https://93.184.216.34/ALREADY.XML"},
		{Title: "Brand New Show", XMLURL: "https://93.184.216.34/new.xml"},
	})
	if err != nil {
		t.Fatalf("ExportOPML: %v", err)
	}

	fetched := 0
	res, err := ImportOPML(ctx, st, bytes.NewReader(doc), func(_ context.Context, feedURL string) (*Feed, error) {
		fetched++
		return &Feed{
			Title:       "Fetched New Show",
			Description: "Fresh feed",
			Episodes: []Episode{{
				URL:     "https://93.184.216.34/ep1.mp3",
				Title:   "Ep 1",
				PubDate: time.Date(2025, 6, 1, 0, 0, 0, 0, time.UTC),
			}},
		}, nil
	})
	if err != nil {
		t.Fatalf("ImportOPML: %v", err)
	}
	if fetched != 1 {
		t.Errorf("fetchFn called %d times, want 1", fetched)
	}
	if len(res.Skipped) != 1 {
		t.Errorf("Skipped = %v, want 1", res.Skipped)
	}
	if len(res.Imported) != 1 || res.Imported[0].Title != "Fetched New Show" {
		t.Errorf("Imported = %+v, want 1 Fetched New Show", res.Imported)
	}
	if len(res.Rejected) != 0 || len(res.Errors) != 0 {
		t.Errorf("unexpected rejected=%+v errors=%+v", res.Rejected, res.Errors)
	}

	allCh, err := st.Extras.GetAllChannels(ctx)
	if err != nil {
		t.Fatalf("GetAllChannels: %v", err)
	}
	if len(allCh) != 2 {
		t.Fatalf("total channels = %d, want 2", len(allCh))
	}
}

func TestOPMLImportSSRFRejection(t *testing.T) {
	prev := allowPrivateURLs
	allowPrivateURLs = false
	t.Cleanup(func() { allowPrivateURLs = prev })

	st, _, _, _ := newWorkerEnv(t)
	ctx := context.Background()

	maliciousURLs := []string{
		"http://127.0.0.1/feed.xml",
		"http://localhost/feed.xml",
		"http://admin.localhost:8080/feed.xml",
		"http://[::1]/feed.xml",
		"http://169.254.169.254/latest/meta-data/",
		"http://10.0.0.1/internal.xml",
		"http://192.168.1.1/router.xml",
		"http://172.16.0.5/private.xml",
		"http://0.0.0.0/zero.xml",
		"file:///etc/passwd",
		"ftp://93.184.216.34/feed.xml",
		"javascript:alert(1)",
	}
	publicURL := "https://93.184.216.34/public-feed.xml"

	feeds := make([]OPMLFeed, 0, len(maliciousURLs)+1)
	for i, u := range maliciousURLs {
		feeds = append(feeds, OPMLFeed{Title: fmt.Sprintf("Bad %d", i), XMLURL: u})
	}
	feeds = append(feeds, OPMLFeed{Title: "Good Public", XMLURL: publicURL})

	doc, err := ExportOPML("Mixed OPML", feeds)
	if err != nil {
		t.Fatalf("ExportOPML: %v", err)
	}

	var fetchedURLs []string
	res, err := ImportOPML(ctx, st, bytes.NewReader(doc), func(_ context.Context, feedURL string) (*Feed, error) {
		fetchedURLs = append(fetchedURLs, feedURL)
		return &Feed{Title: "Public Podcast"}, nil
	})
	if err != nil {
		t.Fatalf("ImportOPML: %v", err)
	}

	if len(res.Rejected) != len(maliciousURLs) {
		t.Errorf("Rejected len = %d, want %d; rejected=%+v", len(res.Rejected), len(maliciousURLs), res.Rejected)
	}
	if len(res.Imported) != 1 || res.Imported[0].XMLURL != publicURL {
		t.Errorf("Imported = %+v, want only %s", res.Imported, publicURL)
	}
	if len(fetchedURLs) != 1 || fetchedURLs[0] != publicURL {
		t.Errorf("fetchFn was called for %v, want ONLY [%s] (SSRF URLs must never be fetched)", fetchedURLs, publicURL)
	}

	chs, err := st.Extras.GetAllChannels(ctx)
	if err != nil {
		t.Fatalf("GetAllChannels: %v", err)
	}
	if len(chs) != 1 || chs[0].URL != publicURL {
		t.Errorf("DB channels = %+v, want only %s", chs, publicURL)
	}
}

func TestChannelPolicyPersistence(t *testing.T) {
	dataDir := t.TempDir()

	if err := SaveChannelPolicy(dataDir, "ch-1", ChannelPolicy{AutoDownload: true, KeepLatest: -1}); err == nil {
		t.Fatal("expected error for negative keepLatest")
	}

	if err := SaveChannelPolicy(dataDir, "ch-1", ChannelPolicy{AutoDownload: true, KeepLatest: 3}); err != nil {
		t.Fatalf("SaveChannelPolicy: %v", err)
	}
	got, err := LoadChannelPolicy(dataDir, "ch-1")
	if err != nil {
		t.Fatalf("LoadChannelPolicy: %v", err)
	}
	if !got.AutoDownload || got.KeepLatest != 3 {
		t.Errorf("policy = %+v, want {AutoDownload:true KeepLatest:3}", got)
	}

	if err := DeleteChannelPolicy(dataDir, "ch-1"); err != nil {
		t.Fatalf("DeleteChannelPolicy: %v", err)
	}
	got, err = LoadChannelPolicy(dataDir, "ch-1")
	if err != nil {
		t.Fatalf("LoadChannelPolicy after delete: %v", err)
	}
	if got.AutoDownload || got.KeepLatest != 0 {
		t.Errorf("policy after delete = %+v, want zero value", got)
	}
}

func TestAutoDownloadAndRetentionPruning(t *testing.T) {
	st, dataDir, eng, log := newWorkerEnv(t)
	ctx := context.Background()

	chID := "ch-retain"
	if err := st.Extras.CreateChannel(ctx, &db.PodcastChannelModel{
		ID:     chID,
		URL:    "https://feed.example/retain.xml",
		Title:  "Retain Show",
		Status: "completed",
	}); err != nil {
		t.Fatalf("CreateChannel: %v", err)
	}

	w := NewWorker(st, eng, dataDir, 50, log)
	if err := w.SetChannelPolicy(chID, ChannelPolicy{AutoDownload: true, KeepLatest: 2}); err != nil {
		t.Fatalf("SetChannelPolicy: %v", err)
	}

	// 1. RefreshAll with AutoDownload=true and KeepLatest=2 should queue ONLY the newest 2 episodes.
	base := time.Date(2025, 6, 10, 12, 0, 0, 0, time.UTC)
	w.SetFetchFunc(func(_ context.Context, _ string) (*Feed, error) {
		return &Feed{
			Title: "Retain Show",
			Episodes: []Episode{
				{URL: "https://cdn.example/ep4.mp3", Title: "Ep 4 (newest)", PubDate: base},
				{URL: "https://cdn.example/ep3.mp3", Title: "Ep 3", PubDate: base.Add(-24 * time.Hour)},
				{URL: "https://cdn.example/ep2.mp3", Title: "Ep 2", PubDate: base.Add(-48 * time.Hour)},
				{URL: "https://cdn.example/ep1.mp3", Title: "Ep 1 (oldest)", PubDate: base.Add(-72 * time.Hour)},
			},
		}, nil
	})
	if err := w.RefreshAll(ctx); err != nil {
		t.Fatalf("RefreshAll: %v", err)
	}

	eps, err := st.Extras.GetEpisodesByChannel(ctx, chID)
	if err != nil || len(eps) != 4 {
		t.Fatalf("GetEpisodesByChannel = (%d, %v), want 4", len(eps), err)
	}
	if eps[0].Status != "downloading" || eps[1].Status != "downloading" {
		t.Errorf("newest 2 statuses = %q, %q; want downloading, downloading", eps[0].Status, eps[1].Status)
	}
	if eps[2].Status != "new" || eps[3].Status != "new" {
		t.Errorf("older 2 statuses = %q, %q; want new, new", eps[2].Status, eps[3].Status)
	}

	// 2. Simulate all 4 episodes being downloaded on disk, then enforce KeepLatest=2 pruning.
	chDir := filepath.Join(dataDir, "podcasts", chID)
	if err := os.MkdirAll(chDir, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	for _, ep := range eps {
		audioPath := filepath.Join(chDir, ep.ID+".mp3")
		if err := os.WriteFile(audioPath, []byte("fake-mp3-data"), 0o644); err != nil {
			t.Fatalf("WriteFile %s: %v", audioPath, err)
		}
		if _, err := st.DB().ExecContext(
			ctx,
			`UPDATE podcast_episode SET status = 'completed', stream_id = ? WHERE id = ?`,
			"stream-"+ep.ID, ep.ID,
		); err != nil {
			t.Fatalf("mark completed: %v", err)
		}
	}

	pruned, err := w.PruneChannel(ctx, chID)
	if err != nil {
		t.Fatalf("PruneChannel: %v", err)
	}
	if len(pruned.PrunedEpisodeIDs) != 2 {
		t.Fatalf("PrunedEpisodeIDs = %v, want 2 older episodes pruned", pruned.PrunedEpisodeIDs)
	}

	// Verify newest 2 still completed with files intact; older 2 reset cleanly and files deleted.
	epsAfter, err := st.Extras.GetEpisodesByChannel(ctx, chID)
	if err != nil || len(epsAfter) != 4 {
		t.Fatalf("GetEpisodesByChannel after prune: %v", err)
	}
	for i, ep := range epsAfter {
		p := filepath.Join(chDir, ep.ID+".mp3")
		_, statErr := os.Stat(p)
		if i < 2 {
			if ep.Status != "completed" {
				t.Errorf("kept ep[%d] status = %q, want completed", i, ep.Status)
			}
			if statErr != nil {
				t.Errorf("kept ep[%d] file missing: %v", i, statErr)
			}
		} else {
			if ep.Status != "skipped" {
				t.Errorf("pruned ep[%d] status = %q, want skipped", i, ep.Status)
			}
			if ep.MediaFileID.Valid {
				t.Errorf("pruned ep[%d] still has media_file_id %q", i, ep.MediaFileID.String)
			}
			if ep.StreamID != "" {
				t.Errorf("pruned ep[%d] still has stream_id %q", i, ep.StreamID)
			}
			if !os.IsNotExist(statErr) {
				t.Errorf("pruned ep[%d] file %s was not deleted (err=%v)", i, p, statErr)
			}
		}
	}

	// 3. Re-running RefreshAll with AutoDownload=true must NOT re-queue pruned ("skipped") episodes.
	if err := w.RefreshAll(ctx); err != nil {
		t.Fatalf("second RefreshAll: %v", err)
	}
	epsRe, _ := st.Extras.GetEpisodesByChannel(ctx, chID)
	for i := 2; i < 4; i++ {
		if epsRe[i].Status != "skipped" {
			t.Errorf("pruned ep[%d] status after refresh = %q, want skipped", i, epsRe[i].Status)
		}
	}

	// 4. PruneChannel is idempotent when already within KeepLatest.
	prunedAgain, err := w.PruneChannel(ctx, chID)
	if err != nil {
		t.Fatalf("second PruneChannel: %v", err)
	}
	if len(prunedAgain.PrunedEpisodeIDs) != 0 {
		t.Errorf("second PruneChannel pruned %v, want empty", prunedAgain.PrunedEpisodeIDs)
	}
}

func TestPostDownloadPruneCleansIngestedTrack(t *testing.T) {
	flac, err := os.ReadFile(filepath.Join("..", "..", "test", "data", "fixtures", "album1", "track-a.flac"))
	if err != nil {
		t.Skipf("fixtures not present: %v", err)
	}

	st, dataDir, eng, log := newWorkerEnv(t)
	ctx := context.Background()
	if err := st.Users.CreateUser(ctx, &db.UserModel{ID: "u-bob", UserName: "bob", Password: "pw"}); err != nil {
		t.Fatal(err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "audio/flac")
		_, _ = w.Write(flac)
	}))
	defer srv.Close()

	chID := "ch-postdl"
	if err := st.Extras.CreateChannel(ctx, &db.PodcastChannelModel{
		ID: chID, URL: "https://feed.example/postdl.xml", Title: "PostDL", Status: "completed",
	}); err != nil {
		t.Fatal(err)
	}

	base := time.Date(2025, 7, 1, 0, 0, 0, 0, time.UTC)
	for i, id := range []string{"ep-old", "ep-new"} {
		ep := &db.PodcastEpisodeModel{
			ID:          id,
			ChannelID:   chID,
			Title:       id,
			Status:      "downloading",
			Enclosure:   srv.URL + "/" + id + ".flac",
			PublishDate: sql.NullTime{Time: base.Add(time.Duration(i) * time.Hour), Valid: true},
		}
		if err := st.Extras.UpsertEpisode(ctx, ep); err != nil {
			t.Fatal(err)
		}
	}

	w := NewWorker(st, eng, dataDir, 50, log)
	if err := w.SetChannelPolicy(chID, ChannelPolicy{AutoDownload: true, KeepLatest: 1}); err != nil {
		t.Fatal(err)
	}

	var prunedMedia []string
	w.OnEpisodesPruned = func(ids []string) {
		prunedMedia = append(prunedMedia, ids...)
	}

	// Drain downloads ep-new and ep-old; after both download, KeepLatest=1 prunes ep-old.
	w.drain(ctx)

	epNew, _ := st.Extras.GetEpisode(ctx, "ep-new")
	epOld, _ := st.Extras.GetEpisode(ctx, "ep-old")
	if epNew == nil || epNew.Status != "completed" || !epNew.MediaFileID.Valid {
		t.Fatalf("ep-new = %+v, want completed with media_file_id", epNew)
	}
	if epOld == nil || epOld.Status != "skipped" || epOld.MediaFileID.Valid || epOld.StreamID != "" {
		t.Fatalf("ep-old = %+v, want skipped with cleared media_file_id/stream_id", epOld)
	}
	if _, err := os.Stat(filepath.Join(dataDir, "podcasts", chID, "ep-new.flac")); err != nil {
		t.Errorf("ep-new.flac missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dataDir, "podcasts", chID, "ep-old.flac")); !os.IsNotExist(err) {
		t.Errorf("ep-old.flac should have been deleted, err=%v", err)
	}
	if len(prunedMedia) != 1 {
		t.Errorf("OnEpisodesPruned called with %v, want 1 deleted media ID", prunedMedia)
	}
}
