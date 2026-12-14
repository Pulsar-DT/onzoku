package db

import (
	"context"
	"database/sql"
	"io"
	"log/slog"
	"math"
	"path/filepath"
	"testing"
	"time"

	dbsqlite "github.com/pulsar-dt/onzoku/internal/db/sqlite"
)

func TestPackUnpackEmbedding(t *testing.T) {
	in := []float32{0, 1, -1, 0.123456, -987.654, float32(math.Pi)}
	packed := PackEmbedding(in)
	if len(packed) != len(in)*4 {
		t.Fatalf("packed len = %d, want %d", len(packed), len(in)*4)
	}
	out, err := UnpackEmbedding(packed, len(in))
	if err != nil {
		t.Fatalf("UnpackEmbedding: %v", err)
	}
	if len(out) != len(in) {
		t.Fatalf("unpacked len = %d, want %d", len(out), len(in))
	}
	for i := range in {
		if out[i] != in[i] {
			t.Fatalf("idx %d: got %v, want %v", i, out[i], in[i])
		}
	}

	if _, err := UnpackEmbedding([]byte{1, 2, 3}, 1); err == nil {
		t.Fatal("expected error for non-multiple-of-4 byte slice")
	}
	if _, err := UnpackEmbedding(packed, len(in)+1); err == nil {
		t.Fatal("expected error for dims mismatch")
	}
}

func TestSonicRepository(t *testing.T) {
	ctx := context.Background()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	dbh, err := dbsqlite.Open(filepath.Join(t.TempDir(), "sonic.db"))
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = dbh.Close() })
	if err := dbsqlite.Apply(dbh, log); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	s, err := NewStore(dbh)
	if err != nil {
		t.Fatalf("store: %v", err)
	}

	// Setup two libraries, two users, and three tracks.
	libA, err := s.Scanner.UpsertLibrary(ctx, "LibA", "/liba")
	if err != nil {
		t.Fatal(err)
	}
	libB, err := s.Scanner.UpsertLibrary(ctx, "LibB", "/libb")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Users.CreateUser(ctx, &UserModel{ID: "u1", UserName: "u1", Password: "pw"}); err != nil {
		t.Fatal(err)
	}
	if err := s.Users.CreateUser(ctx, &UserModel{ID: "u2", UserName: "u2", Password: "pw"}); err != nil {
		t.Fatal(err)
	}
	if err := s.Users.GrantLibraryAccess(ctx, "u1", libA); err != nil {
		t.Fatal(err)
	}
	if err := s.Users.GrantLibraryAccess(ctx, "u2", libB); err != nil {
		t.Fatal(err)
	}

	if err := s.Scanner.UpsertFolder(ctx, "fa", libA, "", "liba"); err != nil {
		t.Fatal(err)
	}
	if err := s.Scanner.UpsertFolder(ctx, "fb", libB, "", "libb"); err != nil {
		t.Fatal(err)
	}
	if err := s.Scanner.CreateAlbum(ctx, "al1", libA, "Album A", "Album A"); err != nil {
		t.Fatal(err)
	}
	if err := s.Scanner.CreateAlbum(ctx, "al2", libB, "Album B", "Album B"); err != nil {
		t.Fatal(err)
	}

	for _, tr := range []*TrackModel{
		{ID: "t1", LibraryID: sql.NullInt64{Int64: int64(libA), Valid: true}, FolderID: "fa", Path: "/liba/1.flac", Title: "One", Artist: "Art1", AlbumID: sql.NullString{String: "al1", Valid: true}, Duration: 180, Suffix: "flac", Lyrics: []byte("[]")},
		{ID: "t2", LibraryID: sql.NullInt64{Int64: int64(libA), Valid: true}, FolderID: "fa", Path: "/liba/2.flac", Title: "Two", Artist: "Art1", AlbumID: sql.NullString{String: "al1", Valid: true}, Duration: 210, Suffix: "flac", Lyrics: []byte("[]")},
		{ID: "t3", LibraryID: sql.NullInt64{Int64: int64(libB), Valid: true}, FolderID: "fb", Path: "/libb/3.flac", Title: "Three", Artist: "Art2", AlbumID: sql.NullString{String: "al2", Valid: true}, Duration: 150, Suffix: "flac", Lyrics: []byte("[]")},
	} {
		if err := s.Scanner.UpsertTrack(ctx, tr); err != nil {
			t.Fatal(err)
		}
	}

	// Initially 0 analyzed, 3 total.
	analyzed, total, err := s.Sonic.CountStats(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if analyzed != 0 || total != 3 {
		t.Fatalf("CountStats = (%d, %d), want (0, 3)", analyzed, total)
	}

	// Get missing returns (nil, nil).
	got, err := s.Sonic.Get(ctx, "t1")
	if err != nil || got != nil {
		t.Fatalf("Get missing = (%v, %v), want (nil, nil)", got, err)
	}

	// ListUnanalyzed returns all 3; limit works.
	un, err := s.Sonic.ListUnanalyzed(ctx, false, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(un) != 2 || un[0].ID != "t1" || un[1].ID != "t2" {
		t.Fatalf("ListUnanalyzed(false, 2) = %+v", un)
	}

	// Upsert t1 and t3.
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	vec1 := []float32{0.6, 0.8, 0.0}
	vec3 := []float32{0.0, 0.0, 1.0}
	if err := s.Sonic.Upsert(ctx, &SonicEmbedding{
		MediaFileID: "t1",
		Embedding:   vec1,
		Mood:        "energetic",
		Energy:      0.85,
		Brightness:  0.72,
		BPM:         128.5,
		AnalyzedAt:  now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.Sonic.Upsert(ctx, &SonicEmbedding{
		MediaFileID: "t3",
		Embedding:   vec3,
		Mood:        "ambient",
		Energy:      0.15,
		Brightness:  0.30,
		BPM:         72.0,
		AnalyzedAt:  now,
	}); err != nil {
		t.Fatal(err)
	}

	// Verify Get & Upsert overwrite.
	got, err = s.Sonic.Get(ctx, "t1")
	if err != nil || got == nil {
		t.Fatalf("Get t1 = (%v, %v)", got, err)
	}
	if got.Mood != "energetic" || len(got.Embedding) != 3 || got.Embedding[0] != 0.6 || got.BPM != 128.5 {
		t.Fatalf("Get t1 mismatch: %+v", got)
	}

	if err := s.Sonic.Upsert(ctx, &SonicEmbedding{
		MediaFileID: "t1",
		Embedding:   []float32{1, 0, 0},
		Mood:        "intense",
		Energy:      0.95,
		Brightness:  0.80,
		BPM:         140,
		AnalyzedAt:  now.Add(time.Minute),
	}); err != nil {
		t.Fatal(err)
	}
	got, err = s.Sonic.Get(ctx, "t1")
	if err != nil || got.Mood != "intense" || got.Embedding[0] != 1 {
		t.Fatalf("Get t1 after overwrite = %+v, err=%v", got, err)
	}

	// CountStats = (2, 3).
	analyzed, total, err = s.Sonic.CountStats(ctx)
	if err != nil || analyzed != 2 || total != 3 {
		t.Fatalf("CountStats = (%d, %d, %v), want (2, 3, nil)", analyzed, total, err)
	}

	// ListUnanalyzed(false, 0) returns only t2; ListUnanalyzed(true, 0) returns all 3.
	un, err = s.Sonic.ListUnanalyzed(ctx, false, 0)
	if err != nil || len(un) != 1 || un[0].ID != "t2" {
		t.Fatalf("ListUnanalyzed(false, 0) = %+v, err=%v", un, err)
	}
	allTracks, err := s.Sonic.ListUnanalyzed(ctx, true, 0)
	if err != nil || len(allTracks) != 3 {
		t.Fatalf("ListUnanalyzed(true, 0) len = %d, err=%v", len(allTracks), err)
	}

	// ListAll vs ListForUser.
	all, err := s.Sonic.ListAll(ctx)
	if err != nil || len(all) != 2 {
		t.Fatalf("ListAll len = %d, err=%v", len(all), err)
	}
	u1List, err := s.Sonic.ListForUser(ctx, "u1")
	if err != nil || len(u1List) != 1 || u1List[0].MediaFileID != "t1" {
		t.Fatalf("ListForUser(u1) = %+v, err=%v", u1List, err)
	}
	u2List, err := s.Sonic.ListForUser(ctx, "u2")
	if err != nil || len(u2List) != 1 || u2List[0].MediaFileID != "t3" {
		t.Fatalf("ListForUser(u2) = %+v, err=%v", u2List, err)
	}

	// DeleteTrack cascades to sonic_embedding.
	if err := s.Scanner.DeleteTrack(ctx, "t3"); err != nil {
		t.Fatal(err)
	}
	got3, err := s.Sonic.Get(ctx, "t3")
	if err != nil || got3 != nil {
		t.Fatalf("expected cascade delete for t3, got (%v, %v)", got3, err)
	}

	// DeleteAll clears remaining rows.
	if err := s.Sonic.DeleteAll(ctx); err != nil {
		t.Fatal(err)
	}
	analyzed, total, err = s.Sonic.CountStats(ctx)
	if err != nil || analyzed != 0 || total != 2 {
		t.Fatalf("after DeleteAll CountStats = (%d, %d, %v), want (0, 2, nil)", analyzed, total, err)
	}
}

func TestSonicRepositoryGetStats(t *testing.T) {
	ctx := context.Background()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	dbh, err := dbsqlite.Open(filepath.Join(t.TempDir(), "sonic_stats.db"))
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = dbh.Close() })
	if err := dbsqlite.Apply(dbh, log); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	s, err := NewStore(dbh)
	if err != nil {
		t.Fatalf("store: %v", err)
	}

	libID, err := s.Scanner.UpsertLibrary(ctx, "StatsLib", "/stats")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Scanner.UpsertFolder(ctx, "fs", libID, "", "stats"); err != nil {
		t.Fatal(err)
	}
	if err := s.Scanner.CreateAlbum(ctx, "al-s", libID, "Stats Album", "Stats Album"); err != nil {
		t.Fatal(err)
	}

	for _, id := range []string{"s1", "s2", "s3", "s4", "s5"} {
		if err := s.Scanner.UpsertTrack(ctx, &TrackModel{
			ID:        id,
			LibraryID: sql.NullInt64{Int64: int64(libID), Valid: true},
			FolderID:  "fs",
			Path:      "/stats/" + id + ".flac",
			Title:     "Track " + id,
			Artist:    "Stats Artist",
			AlbumID:   sql.NullString{String: "al-s", Valid: true},
			Duration:  180,
			Suffix:    "flac",
			Lyrics:    []byte("[]"),
		}); err != nil {
			t.Fatal(err)
		}
	}

	// Empty sonic_embedding table: zero averages/BPMs, TotalCount = 5.
	emptyStats, err := s.Sonic.GetStats(ctx)
	if err != nil {
		t.Fatalf("GetStats empty: %v", err)
	}
	if emptyStats.AnalyzedCount != 0 || emptyStats.TotalCount != 5 {
		t.Fatalf("empty counts = (%d, %d), want (0, 5)", emptyStats.AnalyzedCount, emptyStats.TotalCount)
	}
	if emptyStats.AvgBPM != 0 || emptyStats.MinBPM != 0 || emptyStats.MaxBPM != 0 || emptyStats.AvgEnergy != 0 || emptyStats.AvgBrightness != 0 {
		t.Fatalf("expected zero metrics for empty stats, got %+v", emptyStats)
	}
	if len(emptyStats.MoodCounts) != 0 {
		t.Fatalf("expected empty MoodCounts, got %+v", emptyStats.MoodCounts)
	}

	// Insert 4 embeddings (leaving s5 unanalyzed); s4 has BPM=0 (should not skew min/avg BPM).
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	entries := []*SonicEmbedding{
		{MediaFileID: "s1", Embedding: []float32{1, 0}, Mood: "chill", Energy: 0.20, Brightness: 0.40, BPM: 90, AnalyzedAt: now},
		{MediaFileID: "s2", Embedding: []float32{0, 1}, Mood: "chill", Energy: 0.40, Brightness: 0.60, BPM: 120, AnalyzedAt: now},
		{MediaFileID: "s3", Embedding: []float32{1, 1}, Mood: "energetic", Energy: 0.80, Brightness: 0.80, BPM: 150, AnalyzedAt: now},
		{MediaFileID: "s4", Embedding: []float32{0.5, 0.5}, Mood: "ambient", Energy: 0.60, Brightness: 0.20, BPM: 0, AnalyzedAt: now},
	}
	for _, e := range entries {
		if err := s.Sonic.Upsert(ctx, e); err != nil {
			t.Fatal(err)
		}
	}

	stats, err := s.Sonic.GetStats(ctx)
	if err != nil {
		t.Fatalf("GetStats populated: %v", err)
	}
	if stats.AnalyzedCount != 4 || stats.TotalCount != 5 {
		t.Fatalf("counts = (%d, %d), want (4, 5)", stats.AnalyzedCount, stats.TotalCount)
	}
	// BPM stats across positive BPMs: (90 + 120 + 150) / 3 = 120, min = 90, max = 150.
	if math.Abs(stats.AvgBPM-120) > 1e-6 {
		t.Fatalf("AvgBPM = %v, want 120", stats.AvgBPM)
	}
	if math.Abs(stats.MinBPM-90) > 1e-6 {
		t.Fatalf("MinBPM = %v, want 90", stats.MinBPM)
	}
	if math.Abs(stats.MaxBPM-150) > 1e-6 {
		t.Fatalf("MaxBPM = %v, want 150", stats.MaxBPM)
	}
	// Energy avg = (0.2 + 0.4 + 0.8 + 0.6) / 4 = 0.5; Brightness avg = (0.4 + 0.6 + 0.8 + 0.2) / 4 = 0.5.
	if math.Abs(stats.AvgEnergy-0.5) > 1e-6 {
		t.Fatalf("AvgEnergy = %v, want 0.5", stats.AvgEnergy)
	}
	if math.Abs(stats.AvgBrightness-0.5) > 1e-6 {
		t.Fatalf("AvgBrightness = %v, want 0.5", stats.AvgBrightness)
	}
	// MoodCounts sorted descending by count, then ascending by mood: chill(2), ambient(1), energetic(1).
	wantMoods := []SonicMoodCount{
		{Mood: "chill", Count: 2},
		{Mood: "ambient", Count: 1},
		{Mood: "energetic", Count: 1},
	}
	if len(stats.MoodCounts) != len(wantMoods) {
		t.Fatalf("MoodCounts len = %d, want %d: %+v", len(stats.MoodCounts), len(wantMoods), stats.MoodCounts)
	}
	for i, want := range wantMoods {
		if stats.MoodCounts[i] != want {
			t.Fatalf("MoodCounts[%d] = %+v, want %+v", i, stats.MoodCounts[i], want)
		}
	}
}
