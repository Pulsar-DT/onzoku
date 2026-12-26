package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/pulsar-dt/onzoku/internal/db"
	"github.com/pulsar-dt/onzoku/internal/types"
)

func TestScrobbleGetScrobblesPaginationOffset(t *testing.T) {
	srv := newTestServer(t)
	defer srv.Shutdown()

	ctx := context.Background()
	libDir := t.TempDir()
	libID, err := srv.store.Scanner.UpsertLibrary(ctx, "ScrobbleLib", libDir)
	if err != nil {
		t.Fatalf("upsert lib: %v", err)
	}
	admin, err := srv.store.Users.GetUserByUsername(ctx, "admin")
	if err != nil || admin == nil {
		t.Fatalf("get admin: %v", err)
	}

	trackIDs := []string{"sc-t1", "sc-t2", "sc-t3", "sc-t4", "sc-t5"}
	base := time.Date(2026, 2, 1, 10, 0, 0, 0, time.UTC)
	for i, tid := range trackIDs {
		tr := &db.TrackModel{
			ID:        tid,
			LibraryID: sql.NullInt64{Int64: int64(libID), Valid: true},
			Path:      filepath.Join(libDir, tid+".mp3"),
			Title:     tid,
			Artist:    "Artist",
			Album:     "Album",
			Suffix:    "mp3",
			Lyrics:    []byte("[]"),
		}
		if err := srv.store.Tracks.CreateTrack(ctx, tr); err != nil {
			t.Fatalf("create track %s: %v", tid, err)
		}
		when := base.Add(time.Duration(i) * time.Hour)
		if _, err := srv.store.Integrations.RecordScrobble(ctx, admin.ID, tid, when, when); err != nil {
			t.Fatalf("record scrobble %s: %v", tid, err)
		}
	}

	router := srv.Router()
	fetchPage := func(limit, offset int) *types.SubsonicResponse {
		t.Helper()
		url := fmt.Sprintf("http://localhost/rest/getScrobbles.view?u=admin&p=password&v=1.16.1&c=test&f=json&limit=%d&offset=%d", limit, offset)
		req := httptest.NewRequest(http.MethodGet, url, nil)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
		}
		var env struct {
			Resp types.SubsonicResponse `json:"subsonic-response"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
			t.Fatalf("unmarshal: %v body=%s", err, w.Body.String())
		}
		return &env.Resp
	}

	p0 := fetchPage(2, 0)
	p1 := fetchPage(2, 2)
	p2 := fetchPage(2, 4)
	p3 := fetchPage(2, 6)

	for i, p := range []*types.SubsonicResponse{p0, p1, p2, p3} {
		if p.Status != "ok" || p.Scrobbles == nil {
			t.Fatalf("page %d: unexpected response %+v", i, p)
		}
	}
	if len(p0.Scrobbles.Scrobble) != 2 || len(p1.Scrobbles.Scrobble) != 2 || len(p2.Scrobbles.Scrobble) != 1 || len(p3.Scrobbles.Scrobble) != 0 {
		t.Fatalf("unexpected page sizes: %d, %d, %d, %d",
			len(p0.Scrobbles.Scrobble), len(p1.Scrobbles.Scrobble), len(p2.Scrobbles.Scrobble), len(p3.Scrobbles.Scrobble))
	}

	seen := map[string]bool{}
	var got []string
	for _, p := range []*types.SubsonicResponse{p0, p1, p2} {
		for _, sc := range p.Scrobbles.Scrobble {
			if seen[sc.MediaFileID] {
				t.Fatalf("duplicate scrobble %q across pages", sc.MediaFileID)
			}
			seen[sc.MediaFileID] = true
			got = append(got, sc.MediaFileID)
		}
	}
	if len(got) != len(trackIDs) {
		t.Fatalf("got %v, want %v", got, trackIDs)
	}
	for i := range trackIDs {
		if got[i] != trackIDs[i] {
			t.Fatalf("index %d: got %q, want %q", i, got[i], trackIDs[i])
		}
	}

	// Negative offset must be rejected.
	neg := fetchPage(2, -1)
	if neg.Status != "failed" || neg.Error == nil {
		t.Fatalf("expected error for negative offset, got %+v", neg)
	}
}
