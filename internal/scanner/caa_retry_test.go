package scanner

import (
	"bytes"
	"context"
	"image"
	"image/png"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pulsar-dt/onzoku/internal/db"
	dbsqlite "github.com/pulsar-dt/onzoku/internal/db/sqlite"
)

func TestCAAFetchAlbumRetriesOn503And429(t *testing.T) {
	origBase := caaRetryBase
	caaRetryBase = 5 * time.Millisecond
	t.Cleanup(func() { caaRetryBase = origBase })

	var pngBuf bytes.Buffer
	if err := png.Encode(&pngBuf, image.NewRGBA(image.Rect(0, 0, 1, 1))); err != nil {
		t.Fatal(err)
	}
	pngBytes := pngBuf.Bytes()

	var attempts atomic.Int32
	caaSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := attempts.Add(1)
		switch n {
		case 1:
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		case 2:
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(pngBytes)
	}))
	defer caaSrv.Close()

	data := t.TempDir()
	root := filepath.Join(data, "lib")
	_ = os.MkdirAll(root, 0o755)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	dbh, err := dbsqlite.Open(filepath.Join(data, "caa-retry.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbh.Close() })
	if err := dbsqlite.Apply(dbh, log); err != nil {
		t.Fatal(err)
	}
	s, err := db.NewStore(dbh)
	if err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	libID, _ := s.Scanner.UpsertLibrary(ctx, "CAA", root)
	_ = s.Scanner.CreateAlbum(ctx, "al-retry", libID, "Album", "Album")
	_, _ = s.DB().ExecContext(ctx, `UPDATE album SET mbz_album_id = 'rel-retry' WHERE id = 'al-retry'`)

	eng := New(s, []string{root}, 1, 10, data, log)
	eng.SetCAABase(caaSrv.URL + "/release/")

	var backoffCalls atomic.Int32
	if err := eng.caaFetchAlbumWithBackoff(ctx, caaSrv.Client(), db.CAACandidate{
		AlbumID: "al-retry", MbzAlbumID: "rel-retry",
	}, func(d time.Duration) {
		if d > 0 {
			backoffCalls.Add(1)
		}
	}); err != nil {
		t.Fatalf("caaFetchAlbumWithBackoff: %v", err)
	}
	if got := attempts.Load(); got != 3 {
		t.Fatalf("attempts = %d, want 3", got)
	}
	if got := backoffCalls.Load(); got != 2 {
		t.Fatalf("backoffCalls = %d, want 2", got)
	}
	info, err := s.Scanner.AlbumCoverInfo(ctx, "al-retry")
	if err != nil || info.CoverSource != "caa" || !fileExists(info.SmallURL) {
		t.Fatalf("AlbumCoverInfo = %+v, err=%v", info, err)
	}
}
