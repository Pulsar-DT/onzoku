package sonic

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"sync"
	"testing"

	"github.com/pulsar-dt/onzoku/internal/db"
	dbsqlite "github.com/pulsar-dt/onzoku/internal/db/sqlite"
)

func setupSonicCacheStore(t *testing.T) (*db.Store, string) {
	t.Helper()
	ctx := context.Background()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	dbh, err := dbsqlite.Open(filepath.Join(t.TempDir(), "sonic_cache.db"))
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

	libID, err := s.Scanner.UpsertLibrary(ctx, "Main", "/music")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Users.CreateUser(ctx, &db.UserModel{ID: "u1", UserName: "u1", Password: "pw"}); err != nil {
		t.Fatal(err)
	}
	if err := s.Users.GrantLibraryAccess(ctx, "u1", libID); err != nil {
		t.Fatal(err)
	}
	if err := s.Scanner.UpsertArtist(ctx, "ar1", "Artist", "Artist"); err != nil {
		t.Fatal(err)
	}
	if err := s.Scanner.CreateAlbum(ctx, "al1", libID, "Album", "Artist"); err != nil {
		t.Fatal(err)
	}

	for i := 0; i < 12; i++ {
		tid := fmt.Sprintf("tr-%02d", i)
		err := s.Tracks.CreateTrack(ctx, &db.TrackModel{
			ID:        tid,
			LibraryID: sql.NullInt64{Int64: int64(libID), Valid: true},
			FolderID:  "/music",
			Path:      fmt.Sprintf("/music/%s.flac", tid),
			Title:     tid,
			Artist:    "Artist",
			Album:     "Album",
			Lyrics:    []byte("[]"),
		})
		if err != nil {
			t.Fatal(err)
		}
		emb := &db.SonicEmbedding{
			MediaFileID: tid,
			Embedding: []float32{
				float32(12 - i),
				float32(i) * 0.5,
				float32((i%3)+1) * 0.25,
				float32((i%4)+1) * 0.1,
			},
			BPM:        float64(90 + i*5),
			Energy:     float64(i) / 12.0,
			Brightness: float64(12-i) / 12.0,
			Mood:       "energetic",
		}
		if err := s.Sonic.Upsert(ctx, emb); err != nil {
			t.Fatal(err)
		}
	}
	return s, "u1"
}

func TestCorpusCacheHitsAndInvalidation(t *testing.T) {
	ctx := context.Background()
	store, userID := setupSonicCacheStore(t)
	cache := NewCorpusCache()

	// Uncached reference result via FindSimilarForTrack.
	anchor, err := store.Sonic.Get(ctx, "tr-00")
	if err != nil || anchor == nil {
		t.Fatalf("Get tr-00: %v", err)
	}
	all, err := store.Sonic.ListForUser(ctx, userID)
	if err != nil {
		t.Fatal(err)
	}
	others := make([]db.SonicEmbedding, 0, len(all)-1)
	for _, e := range all {
		if e.MediaFileID != "tr-00" {
			others = append(others, e)
		}
	}
	wantHits := FindSimilarForTrack(*anchor, others, 5)

	// 1st call warms cache (1 miss).
	gotHits, ok, err := cache.SimilarForTrack(ctx, store.Sonic, userID, "tr-00", 5, true)
	if err != nil || !ok {
		t.Fatalf("SimilarForTrack 1: ok=%v err=%v", ok, err)
	}
	if len(gotHits) != len(wantHits) {
		t.Fatalf("len=%d, want %d", len(gotHits), len(wantHits))
	}
	for i := range wantHits {
		if gotHits[i].MediaFileID != wantHits[i].MediaFileID {
			t.Fatalf("hit[%d]=%s, want %s", i, gotHits[i].MediaFileID, wantHits[i].MediaFileID)
		}
	}

	// Subsequent similarity & path calls hit warm cache with zero additional misses.
	for i := 0; i < 4; i++ {
		if _, ok, err := cache.SimilarForTrack(ctx, store.Sonic, userID, "tr-01", 5, true); err != nil || !ok {
			t.Fatalf("SimilarForTrack warm %d: ok=%v err=%v", i, ok, err)
		}
		if path, ok, err := cache.PathBetweenTracks(ctx, store.Sonic, userID, "tr-00", "tr-11", 5); err != nil || !ok || len(path) != 5 {
			t.Fatalf("PathBetweenTracks warm %d: len=%d ok=%v err=%v", i, len(path), ok, err)
		}
	}
	hits, misses, scopes := cache.Stats()
	if misses != 1 || hits != 8 || scopes != 1 {
		t.Fatalf("Stats after warm reads = (hits=%d, misses=%d, scopes=%d), want (8, 1, 1)", hits, misses, scopes)
	}

	// Upsert invalidates via Store.Sonic generation bump automatically.
	if err := store.Sonic.Upsert(ctx, &db.SonicEmbedding{
		MediaFileID: "tr-11",
		Embedding:   []float32{12, 0, 0.25, 0.1}, // identical to tr-00
		BPM:         90,
		Energy:      0,
		Brightness:  1,
		Mood:        "energetic",
	}); err != nil {
		t.Fatal(err)
	}

	updatedHits, ok, err := cache.SimilarForTrack(ctx, store.Sonic, userID, "tr-00", 3, true)
	if err != nil || !ok || len(updatedHits) == 0 {
		t.Fatalf("SimilarForTrack after Upsert: ok=%v err=%v", ok, err)
	}
	if updatedHits[0].MediaFileID != "tr-11" {
		t.Fatalf("expected tr-11 to be top match after Upsert, got %s", updatedHits[0].MediaFileID)
	}
	_, missesAfterUpsert, _ := cache.Stats()
	if missesAfterUpsert != 2 {
		t.Fatalf("misses after Upsert = %d, want 2", missesAfterUpsert)
	}

	// DeleteAll invalidates cache automatically too.
	if err := store.Sonic.DeleteAll(ctx); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := cache.SimilarForTrack(ctx, store.Sonic, userID, "tr-00", 3, true); err != nil || ok {
		t.Fatalf("SimilarForTrack after DeleteAll = (ok=%v, err=%v), want (false, nil)", ok, err)
	}
}

func TestCorpusCacheConcurrentAccess(t *testing.T) {
	ctx := context.Background()
	store, userID := setupSonicCacheStore(t)
	cache := NewCorpusCache()

	var wg sync.WaitGroup
	for g := 0; g < 6; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 15; i++ {
				if _, _, err := cache.SimilarForTrack(ctx, store.Sonic, userID, "tr-00", 5, true); err != nil {
					t.Errorf("SimilarForTrack error: %v", err)
					return
				}
				if _, _, err := cache.PathBetweenTracks(ctx, store.Sonic, userID, "tr-00", "tr-10", 4); err != nil {
					t.Errorf("PathBetweenTracks error: %v", err)
					return
				}
				if id == 0 && i%5 == 0 {
					_ = store.Sonic.Upsert(ctx, &db.SonicEmbedding{
						MediaFileID: "tr-05",
						Embedding:   []float32{7, float32(i), 0.5, 0.2},
						BPM:         115,
					})
				}
			}
		}(g)
	}
	wg.Wait()
}
