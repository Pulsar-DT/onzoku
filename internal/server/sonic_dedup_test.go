package server

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/pulsar-dt/onzoku/internal/db"
)

func TestCanonicalTrackTitleAndPrimaryArtist(t *testing.T) {
	// Edition/release noise collapses to the same canonical base title.
	shouldMatch := []string{
		"Bohemian Rhapsody",
		"Bohemian Rhapsody (Remastered 2011)",
		"Bohemian Rhapsody (2011 Remaster)",
		"Bohemian Rhapsody - Remastered 2023",
		"Bohemian Rhapsody (Single Version)",
		"Bohemian Rhapsody (Album Version)",
		"Bohemian Rhapsody (Radio Edit)",
		"Bohemian Rhapsody (Deluxe)",
		"Bohemian Rhapsody (Deluxe Edition)",
		"Bohemian Rhapsody (Bonus Track)",
		"Bohemian Rhapsody (Explicit)",
		"Bohemian Rhapsody (Clean)",
		"Bohemian Rhapsody (Mono)",
		"Bohemian Rhapsody (Stereo)",
		"Bohemian Rhapsody (feat. Guest Artist)",
		"Bohemian Rhapsody (ft. Guest Artist)",
		"Bohemian Rhapsody [2023 Remaster]",
		"Bohemian Rhapsody [Bonus Track]",
	}
	wantBase := canonicalTrackTitle("Bohemian Rhapsody")
	if wantBase != "bohemian rhapsody" {
		t.Fatalf("wantBase = %q, want %q", wantBase, "bohemian rhapsody")
	}
	for _, title := range shouldMatch {
		if got := canonicalTrackTitle(title); got != wantBase {
			t.Errorf("canonicalTrackTitle(%q) = %q, want %q", title, got, wantBase)
		}
	}

	// Genuine musical variants MUST NOT collapse to the studio original.
	variants := []string{
		"Bohemian Rhapsody (Live)",
		"Bohemian Rhapsody (Acoustic)",
		"Bohemian Rhapsody (Remix)",
		"Bohemian Rhapsody (Instrumental)",
		"Bohemian Rhapsody (Karaoke)",
		"Bohemian Rhapsody (Demo)",
		"Bohemian Rhapsody (Cover)",
		"Bohemian Rhapsody (Sped Up)",
		"Bohemian Rhapsody (Slowed)",
		"Bohemian Rhapsody (Nightcore)",
		"Bohemian Rhapsody (Dub)",
		"Bohemian Rhapsody (VIP)",
		"Bohemian Rhapsody (Orchestral)",
		"Bohemian Rhapsody (Unplugged)",
		"Bohemian Rhapsody (Piano)",
		"Bohemian Rhapsody - Live at Wembley",
		"Bohemian Rhapsody [Club Remix]",
	}
	for _, title := range variants {
		if got := canonicalTrackTitle(title); got == wantBase {
			t.Errorf("canonicalTrackTitle(%q) falsely collapsed to studio base %q", title, got)
		}
	}

	// Primary artist normalization.
	artistCases := []struct {
		in   string
		want string
	}{
		{"Daft Punk feat. Pharrell Williams", "daft punk"},
		{"Daft Punk (ft. Pharrell Williams)", "daft punk"},
		{"Daft Punk featuring Julian Casablancas", "daft punk"},
		{"Daft Punk with The Weeknd", "daft punk"},
		{"Daft Punk & Pharrell", "daft punk"},
		{"Daft Punk, Pharrell Williams", "daft punk"},
		{"Daft Punk x Pharrell", "daft punk"},
		{"The xx", "the xx"},
		{"Charli XCX", "charli xcx"},
	}
	for _, tc := range artistCases {
		if got := canonicalPrimaryArtist(tc.in); got != tc.want {
			t.Errorf("canonicalPrimaryArtist(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestRecordingDedupTracker(t *testing.T) {
	d := newRecordingDedupTracker()

	anchor := &db.TrackModel{
		ID:                     "tr-anchor",
		Title:                  "Midnight City",
		Artist:                 "M83",
		Duration:               243,
		MusicBrainzRecordingID: "mbid-1111",
		ISRCJSON:               db.JSONSlice[string]{"US-ABC-11-00001"},
	}
	vecAnchor := make([]float32, 32)
	vecAnchor[0] = 1.0
	d.add(anchor, vecAnchor)

	// 1. Same ID -> duplicate.
	if !d.isDuplicate(&db.TrackModel{ID: "tr-anchor", Title: "Different", Artist: "Other"}, nil) {
		t.Errorf("expected same MediaFileID to be flagged as duplicate")
	}
	// 2. Same MusicBrainzRecordingID -> duplicate.
	if !d.isDuplicate(&db.TrackModel{ID: "tr-mbid", Title: "Other Name", Artist: "Other", MusicBrainzRecordingID: "MBID-1111"}, nil) {
		t.Errorf("expected same MusicBrainzRecordingID to be flagged as duplicate")
	}
	// 3. Same normalized ISRC (without hyphens) -> duplicate.
	if !d.isDuplicate(&db.TrackModel{ID: "tr-isrc", Title: "Other Name", Artist: "Other", ISRCJSON: db.JSONSlice[string]{"usabc1100001"}}, nil) {
		t.Errorf("expected same normalized ISRC to be flagged as duplicate")
	}
	// 4. Same canonical (primaryArtist, baseTitle) + compatible duration -> duplicate.
	if !d.isDuplicate(&db.TrackModel{ID: "tr-remaster", Title: "Midnight City (Remastered 2021)", Artist: "M83 feat. Someone", Duration: 247}, nil) {
		t.Errorf("expected remastered copy within duration tolerance to be flagged as duplicate")
	}
	// 5. Same canonical title/artist but wildly different duration -> NOT duplicate.
	if d.isDuplicate(&db.TrackModel{ID: "tr-extended", Title: "Midnight City", Artist: "M83", Duration: 420}, nil) {
		t.Errorf("expected track with >10%% duration difference not to be flagged as duplicate by title/duration")
	}
	// 6. Genuine musical variant (Live / Acoustic / Remix) -> NOT duplicate.
	if d.isDuplicate(&db.TrackModel{ID: "tr-live", Title: "Midnight City (Live)", Artist: "M83", Duration: 245}, nil) {
		t.Errorf("expected Live variant not to be flagged as duplicate")
	}
	// 7. Acoustic near-identity (cosSim >= 0.985, same primary artist, duration within 10s) -> duplicate.
	vecNear := make([]float32, 32)
	vecNear[0] = 0.999
	vecNear[1] = 0.044
	if !d.isDuplicate(&db.TrackModel{ID: "tr-acoustic-dup", Title: "Untitled Master", Artist: "M83", Duration: 246}, vecNear) {
		t.Errorf("expected acoustic near-identical recording (same artist, dur within 10s) to be flagged as duplicate")
	}
	// 8. Different artist + different title -> NOT duplicate even with close embedding.
	if d.isDuplicate(&db.TrackModel{ID: "tr-other-artist", Title: "Different Song", Artist: "Other Band", Duration: 244}, vecNear) {
		t.Errorf("expected different artist and different title not to be flagged as duplicate")
	}
}

func TestSelectDiverseSonicMixPreservesMMROrderAndFreshness(t *testing.T) {
	// Artist A has two very close tracks (dist 0.05, 0.06); Artist B, C, D are slightly farther (0.08..0.10).
	// True MMR + artist spacing (minArtistSpacing = 2) MUST place Artist A's 2nd track AFTER
	// at least 2 other artists — NOT re-sort it back to index 1!
	cands := []sonicCandidate{
		{t: &db.TrackModel{ID: "a-1", Artist: "Artist A", Album: "Alb A1"}, distance: 0.05, vec: []float32{1, 0, 0, 0}},
		{t: &db.TrackModel{ID: "a-2", Artist: "Artist A", Album: "Alb A2"}, distance: 0.06, vec: []float32{0.98, 0.2, 0, 0}},
		{t: &db.TrackModel{ID: "b-1", Artist: "Artist B", Album: "Alb B1"}, distance: 0.08, vec: []float32{0.9, 0.43, 0, 0}},
		{t: &db.TrackModel{ID: "c-1", Artist: "Artist C", Album: "Alb C1"}, distance: 0.09, vec: []float32{0.85, 0, 0.52, 0}},
		{t: &db.TrackModel{ID: "d-1", Artist: "Artist D", Album: "Alb D1"}, distance: 0.10, vec: []float32{0.85, 0, 0, 0.52}},
	}

	got := selectDiverseSonicMix(cands, "", 5, nil)
	if len(got) != 5 {
		t.Fatalf("len(got) = %d, want 5", len(got))
	}
	if got[0].t.Artist != "Artist A" {
		t.Fatalf("got[0] artist = %q, want Artist A", got[0].t.Artist)
	}
	// Because final distance sort is removed and minArtistSpacing=2, positions 1 and 2 must NOT be Artist A.
	if got[1].t.Artist == "Artist A" || got[2].t.Artist == "Artist A" {
		t.Fatalf("MMR artist spacing violated (destructive distance re-sort?): order = [%s, %s, %s, %s, %s]",
			got[0].t.ID, got[1].t.ID, got[2].t.ID, got[3].t.ID, got[4].t.ID)
	}

	// Verify temperature sampling produces variety across seeds while honoring quality floor.
	pool := make([]sonicCandidate, 0, 12)
	for i := 0; i < 10; i++ {
		pool = append(pool, sonicCandidate{
			t:        &db.TrackModel{ID: fmt.Sprintf("p-%02d", i), Artist: fmt.Sprintf("Ar %d", i), Album: fmt.Sprintf("Al %d", i)},
			distance: 0.10 + float64(i)*0.005,
			vec:      []float32{float32(0.9 - float64(i)*0.01), float32(0.1 * float64(i%3)), 0.1, 0.1},
		})
	}
	pool = append(pool, sonicCandidate{
		t:        &db.TrackModel{ID: "low-outlier", Artist: "Outlier", Album: "Outlier"},
		distance: 0.75,
		vec:      []float32{0, 0, 0, 1},
	})

	orders := make(map[string]struct{})
	for s := int64(1); s <= 20; s++ {
		mix := selectDiverseSonicMix(pool, "", 5, newSeededRand(s))
		key := ""
		for _, c := range mix {
			if c.t.ID == "low-outlier" {
				t.Fatalf("quality floor violated: low-outlier picked in top 5")
			}
			key += c.t.ID + ","
		}
		orders[key] = struct{}{}
	}
	if len(orders) < 4 {
		t.Fatalf("expected varied mixes across 20 seeds, got only %d distinct orderings", len(orders))
	}
}

func TestCrossReleaseDedupAndFreshnessAcrossHandlers(t *testing.T) {
	srv := newTestServer(t)
	_, apiKey, libID := seedLibraryUser(t, srv, "dedupUser", false)
	ctx := context.Background()

	seedTrack := func(id, title, artistID, artist, albumID, album, mbid, isrc string, dur float64, emb []float32) {
		if err := srv.store.Scanner.UpsertArtist(ctx, artistID, artist, artist); err != nil {
			t.Fatal(err)
		}
		if err := srv.store.Scanner.CreateAlbum(ctx, albumID, libID, album, album); err != nil {
			t.Fatal(err)
		}
		var isrcs db.JSONSlice[string]
		if isrc != "" {
			isrcs = db.JSONSlice[string]{isrc}
		}
		if err := srv.store.Tracks.CreateTrack(ctx, &db.TrackModel{
			ID:                     id,
			LibraryID:              sql.NullInt64{Int64: int64(libID), Valid: true},
			FolderID:               "/dedup",
			Path:                   "/dedup/" + id + ".flac",
			Title:                  title,
			Artist:                 artist,
			ArtistID:               sql.NullString{String: artistID, Valid: true},
			Album:                  album,
			AlbumID:                sql.NullString{String: albumID, Valid: true},
			AlbumArtist:            artist,
			Genre:                  "Synthpop",
			Duration:               dur,
			MusicBrainzRecordingID: mbid,
			ISRCJSON:               isrcs,
			SortTitle:              title,
			SortName:               title,
			DisplayArtist:          artist,
			DisplayAlbumArtist:     artist,
			Suffix:                 "flac",
			Lyrics:                 []byte("[]"),
		}); err != nil {
			t.Fatal(err)
		}
		if err := srv.store.Sonic.Upsert(ctx, &db.SonicEmbedding{
			MediaFileID: id,
			Embedding:   emb,
			BPM:         105,
			Energy:      0.55,
			Brightness:  0.50,
			Mood:        "chill",
		}); err != nil {
			t.Fatal(err)
		}
	}

	// Anchor + 2 cross-release duplicates of the anchor + 1 genuine Live variant + duplicate neighbor pair + unique neighbors.
	seedTrack("anc-album", "Midnight City", "ar-m83", "M83", "al-1", "Hurry Up", "mb-anc", "USABC1100001", 243, []float32{1, 0, 0, 0})
	seedTrack("anc-single", "Midnight City (Single Version)", "ar-m83", "M83", "al-2", "Midnight City - Single", "", "US-ABC-11-00001", 243, []float32{1, 0, 0, 0})
	seedTrack("anc-remaster", "Midnight City (Remastered 2023)", "ar-m83", "M83", "al-3", "Hurry Up (Deluxe)", "", "", 245, []float32{0.99, 0.05, 0, 0})
	seedTrack("anc-live", "Midnight City (Live)", "ar-m83", "M83", "al-4", "Live in Paris", "", "", 250, []float32{0.92, 0.39, 0, 0})

	seedTrack("dup-orig", "Starlight", "ar-muse", "Muse", "al-5", "Black Holes", "mb-star", "", 240, []float32{0.95, 0.31, 0, 0})
	seedTrack("dup-deluxe", "Starlight (Deluxe Edition)", "ar-muse", "Muse", "al-6", "Black Holes (Deluxe)", "", "", 241, []float32{0.95, 0.31, 0, 0})

	for i := 0; i < 6; i++ {
		seedTrack(
			fmt.Sprintf("uniq-%d", i),
			fmt.Sprintf("Unique Song %d", i),
			fmt.Sprintf("ar-u-%d", i),
			fmt.Sprintf("Unique Artist %d", i),
			fmt.Sprintf("al-u-%d", i),
			fmt.Sprintf("Unique Album %d", i),
			"", "", 210,
			[]float32{0.88 - float32(i)*0.02, 0.45, float32(i%2) * 0.1, 0},
		)
	}

	assertNoAnchorOrDup := func(label string, ids []string) {
		t.Helper()
		starlightCount := 0
		for _, id := range ids {
			if id == "anc-album" || id == "anc-single" || id == "anc-remaster" {
				t.Errorf("%s leaked anchor or cross-release duplicate of anchor: %q (all=%v)", label, id, ids)
			}
			if id == "dup-orig" || id == "dup-deluxe" {
				starlightCount++
			}
		}
		if starlightCount > 1 {
			t.Errorf("%s returned %d copies of Starlight (cross-release dedup failed): %v", label, starlightCount, ids)
		}
	}

	// 1. getSonicSimilarTracks
	w := callRestEndpoint(t, srv, "/rest/getSonicSimilarTracks.view", "id=anc-album&count=10&seed=42", apiKey)
	if w.Code != http.StatusOK {
		t.Fatalf("getSonicSimilarTracks code=%d body=%s", w.Code, w.Body.String())
	}
	env := decodeSubsonic(t, w.Body.Bytes())
	var similarIDs []string
	foundLive := false
	for _, m := range env.SonicMatch {
		similarIDs = append(similarIDs, m.Entry.ID)
		if m.Entry.ID == "anc-live" {
			foundLive = true
		}
	}
	assertNoAnchorOrDup("getSonicSimilarTracks", similarIDs)
	if !foundLive {
		t.Errorf("getSonicSimilarTracks falsely dropped genuine Live variant anc-live: %v", similarIDs)
	}

	// Explicit seed produces identical order on repeat.
	w2 := callRestEndpoint(t, srv, "/rest/getSonicSimilarTracks.view", "id=anc-album&count=10&seed=42", apiKey)
	env2 := decodeSubsonic(t, w2.Body.Bytes())
	if len(env2.SonicMatch) != len(env.SonicMatch) {
		t.Fatalf("seeded getSonicSimilarTracks length mismatch")
	}
	for i := range env.SonicMatch {
		if env.SonicMatch[i].Entry.ID != env2.SonicMatch[i].Entry.ID {
			t.Fatalf("seeded getSonicSimilarTracks not deterministic at %d: %s vs %s", i, env.SonicMatch[i].Entry.ID, env2.SonicMatch[i].Entry.ID)
		}
	}

	// 2. getSimilarSongs2
	w = callRestEndpoint(t, srv, "/rest/getSimilarSongs2.view", "id=anc-album&count=10", apiKey)
	env = decodeSubsonic(t, w.Body.Bytes())
	var sim2IDs []string
	for _, s := range env.SimilarSongs2.Song {
		sim2IDs = append(sim2IDs, s.ID)
	}
	assertNoAnchorOrDup("getSimilarSongs2", sim2IDs)

	// 3. sonicRadioHandler
	w = callSonicRadio(t, srv, http.MethodGet, "seedTrackId=anc-album&count=10", apiKey, nil)
	radEnv := decodeSonicRadioJSON(t, w.Body.Bytes())
	var radIDs []string
	for _, tr := range radEnv.SubsonicResponse.SonicRadio.Tracks {
		radIDs = append(radIDs, tr.Entry.ID)
	}
	assertNoAnchorOrDup("sonicRadio", radIDs)

	// 4. sonicMixHandler
	w = callSonicMix(t, srv, http.MethodGet, "seedTrackId=anc-album&count=10&deterministic=true", apiKey, nil)
	mixEnv := decodeSonicMixJSON(t, w.Body.Bytes())
	var mixIDs []string
	for _, s := range mixEnv.SubsonicResponse.Songs.Song {
		mixIDs = append(mixIDs, s.ID)
	}
	assertNoAnchorOrDup("sonicMix", mixIDs)
}

func TestRecentRadioRingBufferNoveltyPenalty(t *testing.T) {
	srv := &Server{}
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	store := &recentRadioStore{
		rings: make(map[recentRadioKey]*recentRadioRing),
		nowFn: func() time.Time { return now },
	}

	// Record 5 tracks for user1; verify penalty is 0.12.
	store.record(srv, "user1", []string{"t1", "t2", "t3", "t4", "t5"})
	pens := store.penaltyMap(srv, "user1")
	if len(pens) != 5 || pens["t1"] != recentRadioPenalty {
		t.Fatalf("unexpected penaltyMap: %+v", pens)
	}

	// Verify novelty penalty demotes previously served tracks in selectDiverseSonicMixWithNovelty.
	cands := []sonicCandidate{
		{t: &db.TrackModel{ID: "t1", Artist: "A1", Album: "Al1"}, distance: 0.10, vec: []float32{1, 0, 0, 0}},
		{t: &db.TrackModel{ID: "t6", Artist: "A6", Album: "Al6"}, distance: 0.12, vec: []float32{0.99, 0.1, 0, 0}},
	}
	got := selectDiverseSonicMixWithNovelty(cands, "", 2, nil, pens)
	if len(got) != 2 || got[0].t.ID != "t6" {
		t.Fatalf("expected unserved t6 to outrank recently-served t1 under novelty penalty, got [%s, %s]", got[0].t.ID, got[1].t.ID)
	}

	// Cap at recentRadioCap (120).
	many := make([]string, 150)
	for i := range many {
		many[i] = fmt.Sprintf("bulk-%03d", i)
	}
	store.record(srv, "user1", many)
	pens = store.penaltyMap(srv, "user1")
	if len(pens) != recentRadioCap {
		t.Fatalf("expected cap=%d, got %d", recentRadioCap, len(pens))
	}
	if _, ok := pens["bulk-000"]; ok {
		t.Errorf("expected oldest entry bulk-000 to be evicted by ring cap")
	}
	if _, ok := pens["bulk-149"]; !ok {
		t.Errorf("expected newest entry bulk-149 to be retained")
	}

	// TTL expiry (> 30m) clears entries.
	now = now.Add(recentRadioTTL + time.Minute)
	if expired := store.penaltyMap(srv, "user1"); len(expired) != 0 {
		t.Fatalf("expected all entries expired after TTL, got %d", len(expired))
	}
}
