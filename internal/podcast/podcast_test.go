package podcast

import (
	"bytes"
	"context"
	"fmt"
	"github.com/pulsar-dt/onzoku/internal/db"
	dbsqlite "github.com/pulsar-dt/onzoku/internal/db/sqlite"
	"github.com/pulsar-dt/onzoku/internal/scanner"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func init() {
	// Tests spin up local httptest.NewServer instances on 127.0.0.1.
	allowPrivateURLs = true
}

func TestFetchFeed(t *testing.T) {
	feed := `<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0" xmlns:itunes="http://www.itunes.com/dtds/podcast-1.0.dtd">
  <channel>
    <title>Plain Title</title>
    <itunes:title>Itunes Title</itunes:title>
    <description><![CDATA[Desc <b>with</b> markup]]></description>
    <itunes:author>Itunes Author</itunes:author>
    <itunes:image href="https://img.example/cover.png"/>
    <item>
      <title>Ep 2</title>
      <pubDate>Mon, 02 Jun 2025 10:00:00 +0000</pubDate>
      <description>plain desc</description>
      <itunes:duration>1:02:03</itunes:duration>
      <enclosure url="https://cdn.example/ep2.mp3" length="12345" type="audio/mpeg"/>
    </item>
    <item>
      <title><![CDATA[Ep 1 <newest>]]></title>
      <pubDate>2025-06-03T09:30:00Z</pubDate>
      <itunes:duration>05:30</itunes:duration>
      <enclosure url="" length="1" type="audio/mpeg"/>
      <enclosure url="https://cdn.example/ep1.mp3" type="audio/mpeg"/>
    </item>
    <item>
      <title>Ep 0 no enclosure</title>
      <pubDate>Mon, 01 Jun 2025 10:00:00 +0000</pubDate>
    </item>
  </channel>
</rss>`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, feed)
	}))
	defer srv.Close()

	f, err := Fetch(context.Background(), srv.URL)
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if f.Title != "Itunes Title" {
		t.Errorf("Title = %q, want itunes:title to win over plain title", f.Title)
	}
	if f.Author != "Itunes Author" {
		t.Errorf("Author = %q, want %q", f.Author, "Itunes Author")
	}
	if f.ImageURL != "https://img.example/cover.png" {
		t.Errorf("ImageURL = %q", f.ImageURL)
	}
	if f.Description != "Desc <b>with</b> markup" {
		t.Errorf("CDATA description = %q, want plain text", f.Description)
	}
	if len(f.Episodes) != 2 {
		t.Fatalf("episodes = %d, want 2 (no-enclosure item skipped)", len(f.Episodes))
	}
	e1, e2 := f.Episodes[0], f.Episodes[1]
	if e1.URL != "https://cdn.example/ep1.mp3" || e2.URL != "https://cdn.example/ep2.mp3" {
		t.Fatalf("order = %q, %q — want newest first", e1.URL, e2.URL)
	}
	if e1.Title != "Ep 1 <newest>" {
		t.Errorf("CDATA title = %q", e1.Title)
	}
	if e1.Duration != 5*60+30 {
		t.Errorf("ep1 Duration = %d, want 330 (MM:SS)", e1.Duration)
	}
	if e1.Size != 0 {
		t.Errorf("ep1 Size = %d, want 0 (length attr absent)", e1.Size)
	}
	if e2.Duration != 1*3600+2*60+3 {
		t.Errorf("ep2 Duration = %d, want 3723 (H:MM:SS)", e2.Duration)
	}
	if e2.Size != 12345 {
		t.Errorf("ep2 Size = %d, want 12345", e2.Size)
	}
}

func TestFetchCappedAt100(t *testing.T) {
	const n = 150
	var b strings.Builder
	b.WriteString(`<rss version="2.0"><channel><title>Cap</title>`)
	base := time.Date(2025, 6, 1, 0, 0, 0, 0, time.UTC)
	for i := 0; i < n; i++ {
		ts := base.Add(-time.Duration(i) * time.Hour).Format(time.RFC1123Z)
		fmt.Fprintf(&b, `<item><title>ep%d</title><pubDate>%s</pubDate><enclosure url="https://cdn.example/ep%d.mp3" type="audio/mpeg"/></item>`, i, ts, i)
	}
	b.WriteString(`</channel></rss>`)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, b.String())
	}))
	defer srv.Close()

	f, err := Fetch(context.Background(), srv.URL)
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if len(f.Episodes) != maxEpisodes {
		t.Fatalf("episodes = %d, want %d", len(f.Episodes), maxEpisodes)
	}
	if want := "https://cdn.example/ep0.mp3"; f.Episodes[0].URL != want {
		t.Errorf("first = %q, want %q (newest kept)", f.Episodes[0].URL, want)
	}
	if want := "https://cdn.example/ep99.mp3"; f.Episodes[maxEpisodes-1].URL != want {
		t.Errorf("last = %q, want %q (100 newest kept)", f.Episodes[maxEpisodes-1].URL, want)
	}
}

func TestFetchNonHTTPURL(t *testing.T) {
	for _, u := range []string{"ftp://example.com/feed", "example.com/feed", "file:///tmp/feed.xml", ""} {
		if _, err := Fetch(context.Background(), u); err == nil {
			t.Errorf("Fetch(%q): want error for non-http(s) url", u)
		}
	}
}

func TestFetchFeedSizeCap(t *testing.T) {
	body := strings.Repeat("a", maxFeedSize+1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, body)
	}))
	defer srv.Close()
	if _, err := Fetch(context.Background(), srv.URL); err == nil || !strings.Contains(err.Error(), "exceeds") {
		t.Errorf("oversized feed: err = %v, want size-cap error", err)
	}
}

func TestFetchFeedStatus(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	defer srv.Close()
	if _, err := Fetch(context.Background(), srv.URL); err == nil || !strings.Contains(err.Error(), "500") {
		t.Errorf("status 500: err = %v, want status error", err)
	}
}

func TestParseITunesDuration(t *testing.T) {
	cases := []struct {
		in   string
		want int
	}{
		{"", 0},
		{"90", 90},
		{"05:30", 330},
		{"1:02:03", 3723},
		{"12:00", 720},
		{"1:2:3:4", 0},
		{"garbage", 0},
		{"12:ab", 0},
		{" 1:00 ", 60},
	}
	for _, c := range cases {
		if got := parseITunesDuration(c.in); got != c.want {
			t.Errorf("parseITunesDuration(%q) = %d, want %d", c.in, got, c.want)
		}
	}
}

func TestParsePubDate(t *testing.T) {
	cases := []struct {
		in   string
		want time.Time
	}{
		{"Mon, 02 Jun 2025 10:00:00 +0000", time.Date(2025, 6, 2, 10, 0, 0, 0, time.UTC)},
		{"2025-06-03T09:30:00Z", time.Date(2025, 6, 3, 9, 30, 0, 0, time.UTC)},
		{"2025-06-03T09:30:00", time.Date(2025, 6, 3, 9, 30, 0, 0, time.UTC)},
		{"2025-06-03", time.Date(2025, 6, 3, 0, 0, 0, 0, time.UTC)},
		{"garbage", time.Time{}},
		{"", time.Time{}},
	}
	for _, c := range cases {
		if got := parsePubDate(c.in); !got.Equal(c.want) {
			t.Errorf("parsePubDate(%q) = %v, want %v", c.in, got, c.want)
		}
	}
}

func TestParseSize(t *testing.T) {
	cases := []struct {
		in   string
		want int64
	}{
		{"", 0},
		{"12345", 12345},
		{" 64 ", 64},
		{"abc", 0},
		{"1.5", 0},
	}
	for _, c := range cases {
		if got := parseSize(c.in); got != c.want {
			t.Errorf("parseSize(%q) = %d, want %d", c.in, got, c.want)
		}
	}
}

func newWorkerEnv(t *testing.T) (*db.Store, string, *scanner.Engine, *slog.Logger) {
	t.Helper()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	dbh, err := dbsqlite.Open(filepath.Join(t.TempDir(), "worker.db"))
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = dbh.Close() })
	if err := dbsqlite.Apply(dbh, log); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	st, err := db.NewStore(dbh)
	if err != nil {
		t.Fatalf("store: %v", err)
	}
	dataDir := t.TempDir()
	return st, dataDir, scanner.New(st, nil, 1, 1000, dataDir, log), log
}

func seedEpisode(t *testing.T, st *db.Store, epID, chID, encURL string) {
	t.Helper()
	ctx := context.Background()
	now := time.Now()
	ch := &db.PodcastChannelModel{ID: chID, URL: "https://feed.example/c", Title: "C", AddedAt: now, UpdatedAt: now}
	if err := st.Extras.CreateChannel(ctx, ch); err != nil {
		t.Fatalf("create channel: %v", err)
	}
	ep := &db.PodcastEpisodeModel{ID: epID, ChannelID: chID, Title: "E", CreatedAt: now, Status: "downloading", Enclosure: encURL}
	if err := st.Extras.UpsertEpisode(ctx, ep); err != nil {
		t.Fatalf("upsert episode: %v", err)
	}
}

func TestExtForContentType(t *testing.T) {
	cases := []struct {
		in  string
		ext string
		err bool
	}{
		{"", ".mp3", false},
		{"application/octet-stream", ".mp3", false},
		{"APPLICATION/OCTET-STREAM", ".mp3", false},
		{"audio/mpeg", ".mp3", false},
		{"audio/flac", ".flac", false},
		{"audio/ogg", ".ogg", false},
		{"audio/opus", ".opus", false},
		{"audio/mp4", ".m4a", false},
		{"audio/mp4; charset=binary", ".m4a", false},
		{"audio/x-m4a", ".m4a", false},
		{"audio/aac", ".aac", false},
		{"audio/wav", ".wav", false},
		{"audio/x-wav", ".wav", false},
		{"audio/webm", ".webm", false},
		{"audio/aiff", ".aiff", false},
		{"audio/x-aiff", ".aiff", false},
		{"audio/unknown-xyz", ".mp3", false},
		{"video/mp4", "", true},
		{"text/html", "", true},
		{"application/pdf", "", true},
	}
	for _, c := range cases {
		ext, err := extForContentType(c.in)
		if (err != nil) != c.err {
			t.Errorf("extForContentType(%q) err = %v, want err=%v", c.in, err, c.err)
			continue
		}
		if !c.err && ext != c.ext {
			t.Errorf("extForContentType(%q) = %q, want %q", c.in, ext, c.ext)
		}
	}
}

func TestCopyLimited(t *testing.T) {
	var buf bytes.Buffer
	n, overflow, err := copyLimited(&buf, strings.NewReader("123456"), 3)
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if n != 4 || !overflow || buf.String() != "1234" {
		t.Errorf("limit 3: n=%d overflow=%v buf=%q, want n=4 overflow=true buf=1234", n, overflow, buf.String())
	}
	buf.Reset()
	n, overflow, err = copyLimited(&buf, strings.NewReader("123456"), 6)
	if err != nil || n != 6 || overflow || buf.String() != "123456" {
		t.Errorf("limit 6: n=%d overflow=%v buf=%q err=%v", n, overflow, buf.String(), err)
	}
	buf.Reset()
	n, overflow, err = copyLimited(&buf, strings.NewReader("123"), 5)
	if err != nil || n != 3 || overflow {
		t.Errorf("limit 5 (short body): n=%d overflow=%v err=%v", n, overflow, err)
	}
	if maxBytes(2) != (2 << 20) {
		t.Errorf("maxBytes(2) = %d, want %d", maxBytes(2), 2<<20)
	}
}

func TestDownload(t *testing.T) {
	t.Run("audio content type maps to extension", func(t *testing.T) {
		body := []byte("ID3 fake mpeg bytes")
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "audio/mpeg")
			_, _ = w.Write(body)
		}))
		defer srv.Close()
		dir := t.TempDir()
		st, _, eng, log := newWorkerEnv(t)
		w := NewWorker(st, eng, dir, 500, log)
		ext, err := w.download(context.Background(), srv.URL, filepath.Join(dir, "e1"), maxBytes(500))
		if err != nil {
			t.Fatalf("download: %v", err)
		}
		if ext != ".mp3" {
			t.Errorf("ext = %q, want .mp3", ext)
		}
		got, err := os.ReadFile(filepath.Join(dir, "e1.mp3"))
		if err != nil || !bytes.Equal(got, body) {
			t.Errorf("file e1.mp3: %v / %q", err, got)
		}
	})
	t.Run("non-audio content type is an error", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/plain")
			_, _ = fmt.Fprint(w, "hello")
		}))
		defer srv.Close()
		dir := t.TempDir()
		st, _, eng, log := newWorkerEnv(t)
		w := NewWorker(st, eng, dir, 500, log)
		_, err := w.download(context.Background(), srv.URL, filepath.Join(dir, "e2"), maxBytes(500))
		if err == nil || !strings.Contains(err.Error(), "non-audio") {
			t.Fatalf("err = %v, want non-audio error", err)
		}
		entries, _ := os.ReadDir(dir)
		for _, e := range entries {
			if strings.HasSuffix(e.Name(), ".part") {
				t.Errorf("leftover %s", e.Name())
			}
		}
	})
	t.Run("size cap", func(t *testing.T) {
		body := make([]byte, (2<<20)+16)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "audio/mpeg")
			_, _ = w.Write(body)
		}))
		defer srv.Close()
		dir := t.TempDir()
		st, _, eng, log := newWorkerEnv(t)
		w := NewWorker(st, eng, dir, 1, log)
		_, err := w.download(context.Background(), srv.URL, filepath.Join(dir, "e3"), maxBytes(1))
		if err == nil || !strings.Contains(err.Error(), "exceeds 1 MB") {
			t.Fatalf("err = %v, want size-cap error", err)
		}
		entries, _ := os.ReadDir(dir)
		for _, e := range entries {
			if strings.HasSuffix(e.Name(), ".part") {
				t.Errorf("leftover %s", e.Name())
			}
		}
	})
	t.Run("http 404", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			http.NotFound(w, nil)
		}))
		defer srv.Close()
		st, dataDir, eng, log := newWorkerEnv(t)
		w := NewWorker(st, eng, dataDir, 500, log)
		if _, err := w.download(context.Background(), srv.URL, filepath.Join(dataDir, "e4"), maxBytes(500)); err == nil {
			t.Error("want error for 404")
		}
	})
}

func TestWorkerEnsureLibrary(t *testing.T) {
	st, dataDir, eng, log := newWorkerEnv(t)
	ctx := context.Background()
	if err := st.Users.CreateUser(ctx, &db.UserModel{ID: "u-alice", UserName: "alice", Password: "pw"}); err != nil {
		t.Fatal(err)
	}
	w := NewWorker(st, eng, dataDir, 500, log)

	libID, err := w.EnsureLibrary(ctx)
	if err != nil {
		t.Fatalf("EnsureLibrary: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dataDir, "podcasts")); err != nil {
		t.Errorf("podcasts dir missing: %v", err)
	}
	libs, err := st.Users.GetUserLibraryAccess(ctx, "u-alice")
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, l := range libs {
		if l == libID {
			found = true
		}
	}
	if !found {
		t.Errorf("alice not granted the Podcasts library: %v", libs)
	}
	again, err := w.EnsureLibrary(ctx)
	if err != nil || again != libID {
		t.Errorf("second EnsureLibrary = %d (err %v), want %d", again, err, libID)
	}
}

func TestWorkerDrainSizeCap(t *testing.T) {
	st, dataDir, eng, log := newWorkerEnv(t)
	body := make([]byte, (2<<20)+16)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "audio/mpeg")
		_, _ = w.Write(body)
	}))
	defer srv.Close()
	seedEpisode(t, st, "ep1", "ch1", srv.URL+"/enc")

	w := NewWorker(st, eng, dataDir, 1, log)
	w.drain(context.Background())

	ep, err := st.Extras.GetEpisode(context.Background(), "ep1")
	if err != nil || ep == nil {
		t.Fatalf("GetEpisode: %v", err)
	}
	if ep.Status != "error" {
		t.Errorf("status = %q, want error", ep.Status)
	}
	entries, _ := os.ReadDir(filepath.Join(dataDir, "podcasts", "ch1"))
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".part") {
			t.Errorf("leftover %s", e.Name())
		}
	}
}

func TestWorkerDrainNonAudio(t *testing.T) {
	st, dataDir, eng, log := newWorkerEnv(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = fmt.Fprint(w, "<html>not audio</html>")
	}))
	defer srv.Close()
	seedEpisode(t, st, "ep1", "ch1", srv.URL+"/enc")

	w := NewWorker(st, eng, dataDir, 500, log)
	w.drain(context.Background())

	ep, _ := st.Extras.GetEpisode(context.Background(), "ep1")
	if ep.Status != "error" {
		t.Errorf("status = %q, want error", ep.Status)
	}
}

func TestWorkerDrainRetryAfterError(t *testing.T) {
	st, dataDir, eng, log := newWorkerEnv(t)
	ctx := context.Background()
	if err := st.Users.CreateUser(ctx, &db.UserModel{ID: "u-alice", UserName: "alice", Password: "pw"}); err != nil {
		t.Fatal(err)
	}
	flac, err := os.ReadFile(filepath.Join("..", "..", "test", "data", "fixtures", "album1", "track-a.flac"))
	if err != nil {
		t.Skipf("fixtures not present: %v", err)
	}
	mode := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if mode == 0 {
			w.Header().Set("Content-Type", "audio/mp4")
			_, _ = w.Write([]byte("ftypM4A "))
		} else {
			w.Header().Set("Content-Type", "audio/flac")
			_, _ = w.Write(flac)
		}
	}))
	defer srv.Close()
	seedEpisode(t, st, "ep1", "ch1", srv.URL+"/enc")

	w := NewWorker(st, eng, dataDir, 500, log)
	w.drain(ctx)
	ep, _ := st.Extras.GetEpisode(ctx, "ep1")
	if ep.Status != "error" {
		t.Fatalf("after failed ingest: status = %q, want error", ep.Status)
	}
	if entries, _ := os.ReadDir(filepath.Join(dataDir, "podcasts", "ch1")); len(entries) != 0 {
		for _, e := range entries {
			t.Errorf("failed download left %s behind", e.Name())
		}
	}

	if err := st.Extras.SetEpisodeStatus(ctx, "ep1", "downloading"); err != nil {
		t.Fatal(err)
	}
	mode = 1
	w.drain(ctx)

	ep, _ = st.Extras.GetEpisode(ctx, "ep1")
	if ep.Status != "completed" {
		t.Fatalf("after retry: status = %q, want completed", ep.Status)
	}
	if !ep.MediaFileID.Valid {
		t.Fatal("media_file_id not set after completed download")
	}
	if _, err := os.Stat(filepath.Join(dataDir, "podcasts", "ch1", "ep1.flac")); err != nil {
		t.Errorf("downloaded file missing: %v", err)
	}
	tr, err := st.Tracks.GetTrack(ctx, "u-alice", ep.MediaFileID.String)
	if err != nil {
		t.Fatal(err)
	}
	if tr == nil {
		t.Fatal("ingested track not visible to the user")
	}
	if tr.Title != "Track A" {
		t.Errorf("ingested track title = %q, want %q", tr.Title, "Track A")
	}
}

func TestSafeHTTPClientDisablesProxy(t *testing.T) {
	c := newSafeHTTPClient(5*time.Second, 5*time.Second)
	tr, ok := c.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("unexpected transport type %T", c.Transport)
	}
	if tr.Proxy != nil {
		t.Fatal("expected safe HTTP client transport Proxy to be nil so HTTP_PROXY cannot bypass safeDialContext")
	}
}

func TestWorkerStopAndTriggerRefreshNoRace(t *testing.T) {
	for i := 0; i < 20; i++ {
		st, dataDir, eng, log := newWorkerEnv(t)
		w := NewWorker(st, eng, dataDir, 500, log)
		w.SetRefreshInterval(0)
		w.SetFetchFunc(func(ctx context.Context, rawURL string) (*Feed, error) {
			return &Feed{Title: "T"}, nil
		})
		w.Start()

		var wg sync.WaitGroup
		for g := 0; g < 4; g++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for j := 0; j < 10; j++ {
					w.TriggerRefresh()
				}
			}()
		}
		w.Stop()
		wg.Wait()

		if w.TriggerRefresh() {
			t.Fatal("expected TriggerRefresh to return false after Stop")
		}
	}
}
