package sonic

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"log/slog"
	"math"
	"path/filepath"
	"testing"

	"github.com/pulsar-dt/onzoku/internal/db"
	dbsqlite "github.com/pulsar-dt/onzoku/internal/db/sqlite"
)

func TestAcousticDeriveDescriptors(t *testing.T) {
	upbeat := DeriveDescriptors(db.SonicEmbedding{
		MediaFileID: "t-upbeat",
		BPM:         122,
		Energy:      0.78,
		Brightness:  0.72,
		Mood:        "upbeat",
	})
	melancholy := DeriveDescriptors(db.SonicEmbedding{
		MediaFileID: "t-melancholy",
		BPM:         78,
		Energy:      0.24,
		Brightness:  0.18,
		Mood:        "melancholic",
	})
	acoustic := DeriveDescriptors(db.SonicEmbedding{
		MediaFileID: "t-acoustic",
		BPM:         86,
		Energy:      0.22,
		Brightness:  0.30,
		Mood:        "acoustic",
	})

	for _, tc := range []struct {
		name string
		d    AcousticDescriptors
	}{
		{"upbeat", upbeat},
		{"melancholy", melancholy},
		{"acoustic", acoustic},
	} {
		for field, val := range map[string]float64{
			"energy":       tc.d.Energy,
			"brightness":   tc.d.Brightness,
			"valence":      tc.d.Valence,
			"danceability": tc.d.Danceability,
			"acousticness": tc.d.Acousticness,
		} {
			if val < 0 || val > 1 || math.IsNaN(val) {
				t.Errorf("%s.%s = %v, want in [0, 1]", tc.name, field, val)
			}
		}
	}

	if upbeat.Valence <= melancholy.Valence {
		t.Errorf("expected upbeat valence (%v) > melancholy valence (%v)", upbeat.Valence, melancholy.Valence)
	}
	if upbeat.Danceability <= acoustic.Danceability {
		t.Errorf("expected upbeat danceability (%v) > acoustic danceability (%v)", upbeat.Danceability, acoustic.Danceability)
	}
	if acoustic.Acousticness <= upbeat.Acousticness {
		t.Errorf("expected acoustic acousticness (%v) > upbeat acousticness (%v)", acoustic.Acousticness, upbeat.Acousticness)
	}

	// Non-finite and negative inputs are sanitized safely.
	sanitized := DeriveDescriptors(db.SonicEmbedding{
		BPM:        math.NaN(),
		Energy:     -5,
		Brightness: math.Inf(1),
		Mood:       "  CHILL ",
	})
	if sanitized.BPM != 0 || sanitized.Energy != 0 || sanitized.Brightness != 0 || sanitized.Mood != "chill" {
		t.Errorf("unexpected sanitized descriptors: %+v", sanitized)
	}
}

func TestAcousticVibePresetsLookup(t *testing.T) {
	presets := ListVibePresets()
	wantIDs := []string{"chill", "energetic", "focus", "workout", "late-night", "upbeat", "melancholy"}
	if len(presets) != len(wantIDs) {
		t.Fatalf("ListVibePresets() len = %d, want %d", len(presets), len(wantIDs))
	}
	for _, id := range wantIDs {
		p, ok := LookupVibePreset(id)
		if !ok || p.ID != id {
			t.Errorf("LookupVibePreset(%q) = (%+v, %v), want found", id, p, ok)
		}
	}

	// Case-insensitive and alias lookup.
	for alias, want := range map[string]string{
		"CHILL":       "chill",
		"late_night":  "late-night",
		"LateNight":   "late-night",
		"melancholic": "melancholy",
		"study":       "focus",
		"gym":         "workout",
	} {
		p, ok := LookupVibePreset(alias)
		if !ok || p.ID != want {
			t.Errorf("LookupVibePreset(%q) = (%q, %v), want %q", alias, p.ID, ok, want)
		}
	}

	if _, ok := LookupVibePreset("nonexistent-vibe"); ok {
		t.Fatalf("expected unknown preset lookup to return false")
	}
}

func TestAcousticResolveRadioQueryValidation(t *testing.T) {
	// Unknown preset.
	if _, _, err := ResolveRadioQuery(RadioQuery{Preset: "bogus"}); !errors.Is(err, ErrUnknownVibePreset) {
		t.Fatalf("expected ErrUnknownVibePreset, got %v", err)
	}

	// Inverted BPM range.
	if _, _, err := ResolveRadioQuery(RadioQuery{BPM: NewFloatRange(140, 100)}); err == nil {
		t.Fatalf("expected error for bpmMin > bpmMax")
	}

	// Out-of-bounds energy.
	if _, _, err := ResolveRadioQuery(RadioQuery{Energy: NewFloatRange(-0.1, 0.5)}); err == nil {
		t.Fatalf("expected error for negative energyMin")
	}
	if _, _, err := ResolveRadioQuery(RadioQuery{Valence: NewFloatRange(0.2, 1.5)}); err == nil {
		t.Fatalf("expected error for valenceMax > 1")
	}

	// Preset + explicit override merges cleanly.
	resolved, preset, err := ResolveRadioQuery(RadioQuery{
		Preset: "chill",
		BPM:    MinFloatRange(85),
	})
	if err != nil {
		t.Fatalf("ResolveRadioQuery failed: %v", err)
	}
	if preset == nil || preset.ID != "chill" {
		t.Fatalf("expected chill preset, got %+v", preset)
	}
	if resolved.BPM.Min == nil || *resolved.BPM.Min != 85 {
		t.Fatalf("expected overridden bpmMin=85, got %+v", resolved.BPM)
	}
	if resolved.BPM.Max == nil || *resolved.BPM.Max != 115 {
		t.Fatalf("expected inherited preset bpmMax=115, got %+v", resolved.BPM)
	}
	if resolved.Count != RadioDefaultCount {
		t.Fatalf("expected default count %d, got %d", RadioDefaultCount, resolved.Count)
	}
	if resolved.ArtistSpacing != RadioDefaultArtistSpacing {
		t.Fatalf("expected default artist spacing %d, got %d", RadioDefaultArtistSpacing, resolved.ArtistSpacing)
	}
}

func sampleRadioCorpus() ([]db.SonicEmbedding, map[string]string) {
	cands := []db.SonicEmbedding{
		{MediaFileID: "tr-chill-1", Embedding: []float32{1, 0, 0, 0}, BPM: 90, Energy: 0.35, Brightness: 0.40, Mood: "chill"},
		{MediaFileID: "tr-chill-2", Embedding: []float32{0.9, 0.1, 0, 0}, BPM: 95, Energy: 0.40, Brightness: 0.45, Mood: "chill"},
		{MediaFileID: "tr-focus-1", Embedding: []float32{0.8, 0.2, 0, 0}, BPM: 78, Energy: 0.20, Brightness: 0.28, Mood: "acoustic"},
		{MediaFileID: "tr-night-1", Embedding: []float32{0.7, 0.3, 0, 0}, BPM: 72, Energy: 0.18, Brightness: 0.15, Mood: "ambient"},
		{MediaFileID: "tr-mel-1", Embedding: []float32{0.6, 0.4, 0, 0}, BPM: 80, Energy: 0.25, Brightness: 0.16, Mood: "melancholic"},
		{MediaFileID: "tr-upbeat-1", Embedding: []float32{0, 1, 0, 0}, BPM: 120, Energy: 0.72, Brightness: 0.70, Mood: "upbeat"},
		{MediaFileID: "tr-work-1", Embedding: []float32{0, 0.9, 0.1, 0}, BPM: 138, Energy: 0.88, Brightness: 0.60, Mood: "energetic"},
		{MediaFileID: "tr-work-2", Embedding: []float32{0, 0.85, 0.15, 0}, BPM: 145, Energy: 0.92, Brightness: 0.55, Mood: "energetic"},
		{MediaFileID: "tr-work-3", Embedding: []float32{0, 0.8, 0.2, 0}, BPM: 150, Energy: 0.85, Brightness: 0.50, Mood: "intense"},
	}
	artists := map[string]string{
		"tr-chill-1":  "ar-1",
		"tr-chill-2":  "ar-2",
		"tr-focus-1":  "ar-3",
		"tr-night-1":  "ar-4",
		"tr-mel-1":    "ar-5",
		"tr-upbeat-1": "ar-6",
		"tr-work-1":   "ar-7",
		"tr-work-2":   "ar-7",
		"tr-work-3":   "ar-8",
	}
	return cands, artists
}

func TestAcousticFilterAndRankRadioPresetsAndRanges(t *testing.T) {
	cands, artists := sampleRadioCorpus()

	// 1. Named presets return matching tracks.
	for _, tc := range []struct {
		preset   string
		mustHave string
	}{
		{"chill", "tr-chill-1"},
		{"energetic", "tr-work-1"},
		{"focus", "tr-focus-1"},
		{"workout", "tr-work-1"},
		{"late-night", "tr-night-1"},
		{"upbeat", "tr-upbeat-1"},
		{"melancholy", "tr-mel-1"},
	} {
		hits, p, err := FilterAndRankRadio(cands, RadioQuery{Preset: tc.preset}, artists, nil)
		if err != nil {
			t.Fatalf("preset %q error: %v", tc.preset, err)
		}
		if p == nil || p.ID != tc.preset {
			t.Fatalf("preset %q returned preset %+v", tc.preset, p)
		}
		found := false
		for _, h := range hits {
			if h.MediaFileID == tc.mustHave {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("preset %q hits %+v missing expected track %q", tc.preset, hits, tc.mustHave)
		}
	}

	// 2. Explicit numeric ranges (BPM + Energy + Valence + Danceability + Acousticness).
	hits, _, err := FilterAndRankRadio(cands, RadioQuery{
		BPM:          NewFloatRange(115, 140),
		Energy:       NewFloatRange(0.65, 0.90),
		Valence:      MinFloatRange(0.55),
		Danceability: MinFloatRange(0.65),
		Acousticness: MaxFloatRange(0.45),
	}, artists, nil)
	if err != nil {
		t.Fatalf("explicit range error: %v", err)
	}
	if len(hits) == 0 {
		t.Fatalf("expected hits for explicit numeric ranges, got 0")
	}
	for _, h := range hits {
		d := h.Descriptors
		if d.BPM < 115 || d.BPM > 140 || d.Energy < 0.65 || d.Energy > 0.90 || d.Valence < 0.55 || d.Danceability < 0.65 || d.Acousticness > 0.45 {
			t.Errorf("hit %s violated explicit ranges: %+v", h.MediaFileID, d)
		}
	}

	// 3. SeedTrackID excludes the seed itself and boosts acoustically close neighbors.
	hits, _, err = FilterAndRankRadio(cands, RadioQuery{
		SeedTrackID: "tr-chill-1",
		BPM:         NewFloatRange(60, 160),
	}, artists, []float32{1, 0, 0, 0})
	if err != nil {
		t.Fatalf("seed query error: %v", err)
	}
	for _, h := range hits {
		if h.MediaFileID == "tr-chill-1" {
			t.Fatalf("seed track should be excluded from radio hits")
		}
	}
	if len(hits) == 0 || hits[0].MediaFileID != "tr-chill-2" {
		t.Fatalf("expected tr-chill-2 as top hit for tr-chill-1 seed, got %+v", hits)
	}
}

func TestAcousticArtistDiversitySpacing(t *testing.T) {
	// Artist A dominates the top 4 relevance scores; spacing=2 should interleave B and C.
	hits := []RadioHit{
		{MediaFileID: "a1", Score: 0.99},
		{MediaFileID: "a2", Score: 0.98},
		{MediaFileID: "a3", Score: 0.97},
		{MediaFileID: "a4", Score: 0.96},
		{MediaFileID: "b1", Score: 0.90},
		{MediaFileID: "c1", Score: 0.85},
		{MediaFileID: "b2", Score: 0.80},
		{MediaFileID: "c2", Score: 0.75},
	}
	artists := map[string]string{
		"a1": "A", "a2": "A", "a3": "A", "a4": "A",
		"b1": "B", "b2": "B",
		"c1": "C", "c2": "C",
	}

	spaced := SpaceRadioHitsByArtist(hits, artists, 2, 0, 6)
	if len(spaced) != 6 {
		t.Fatalf("len(spaced) = %d, want 6", len(spaced))
	}
	// Verify no artist repeats within window of 2 positions.
	lastSeen := make(map[string]int)
	for i, h := range spaced {
		ar := artists[h.MediaFileID]
		if prev, ok := lastSeen[ar]; ok && (i-prev) <= 2 {
			t.Errorf("artist %s repeated too soon at pos %d (prev %d) in %+v", ar, i, prev, spaced)
		}
		lastSeen[ar] = i
	}

	// Verify MaxPerArtist cap is strictly respected even if it returns fewer than count.
	capped := SpaceRadioHitsByArtist(hits, artists, 1, 1, 8)
	if len(capped) != 3 {
		t.Fatalf("len(capped with maxPerArtist=1) = %d, want 3", len(capped))
	}
}

func TestSonicCorpusCacheRadioLibraryScoping(t *testing.T) {
	ctx := context.Background()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	dbh, err := dbsqlite.Open(filepath.Join(t.TempDir(), "sonic_radio_cache.db"))
	if err != nil {
		t.Fatalf("dbsqlite.Open: %v", err)
	}
	t.Cleanup(func() { _ = dbh.Close() })
	if err := dbsqlite.Apply(dbh, log); err != nil {
		t.Fatalf("dbsqlite.Apply: %v", err)
	}
	store, err := db.NewStore(dbh)
	if err != nil {
		t.Fatalf("db.NewStore: %v", err)
	}

	libAID, err := store.Scanner.UpsertLibrary(ctx, "LibA", "/libA")
	if err != nil {
		t.Fatal(err)
	}
	libBID, err := store.Scanner.UpsertLibrary(ctx, "LibB", "/libB")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Users.CreateUser(ctx, &db.UserModel{ID: "uA", UserName: "uA", Password: "x"}); err != nil {
		t.Fatal(err)
	}
	if err := store.Users.CreateUser(ctx, &db.UserModel{ID: "uB", UserName: "uB", Password: "x"}); err != nil {
		t.Fatal(err)
	}
	if err := store.Users.GrantLibraryAccess(ctx, "uA", libAID); err != nil {
		t.Fatal(err)
	}
	if err := store.Users.GrantLibraryAccess(ctx, "uB", libBID); err != nil {
		t.Fatal(err)
	}

	seedTrack := func(id string, libID int, artistID string, bpm, energy, brightness float64, mood string) {
		t.Helper()
		_ = store.Scanner.UpsertArtist(ctx, artistID, artistID, artistID)
		_ = store.Scanner.CreateAlbum(ctx, "al-"+id, libID, "Album "+id, "Album "+id)
		if err := store.Tracks.CreateTrack(ctx, &db.TrackModel{
			ID:        id,
			LibraryID: sql.NullInt64{Int64: int64(libID), Valid: true},
			FolderID:  "/",
			Path:      "/" + id + ".flac",
			Title:     id,
			Artist:    artistID,
			ArtistID:  sql.NullString{String: artistID, Valid: true},
			Album:     "Album " + id,
			AlbumID:   sql.NullString{String: "al-" + id, Valid: true},
			Suffix:    "flac",
			Duration:  180,
			Lyrics:    []byte("[]"),
		}); err != nil {
			t.Fatal(err)
		}
		if err := store.Sonic.Upsert(ctx, &db.SonicEmbedding{
			MediaFileID: id,
			Embedding:   []float32{1, 0, 0, 0},
			BPM:         bpm,
			Energy:      energy,
			Brightness:  brightness,
			Mood:        mood,
		}); err != nil {
			t.Fatal(err)
		}
	}

	seedTrack("libA-chill", libAID, "arA", 92, 0.35, 0.42, "chill")
	seedTrack("libB-chill", libBID, "arB", 94, 0.38, 0.44, "chill")

	cache := NewCorpusCache()
	cache.SetLibAccessGen(store.Users.LibAccessGen)

	hitsA, _, err := cache.Radio(ctx, store.Sonic, "uA", RadioQuery{Preset: "chill"}, nil)
	if err != nil {
		t.Fatalf("cache.Radio uA: %v", err)
	}
	if len(hitsA) != 1 || hitsA[0].MediaFileID != "libA-chill" {
		t.Fatalf("uA hits = %+v, want only libA-chill", hitsA)
	}

	hitsB, _, err := cache.Radio(ctx, store.Sonic, "uB", RadioQuery{Preset: "chill"}, nil)
	if err != nil {
		t.Fatalf("cache.Radio uB: %v", err)
	}
	if len(hitsB) != 1 || hitsB[0].MediaFileID != "libB-chill" {
		t.Fatalf("uB hits = %+v, want only libB-chill", hitsB)
	}
}
