package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/rapidfuge/onzoku/internal/db"
	"github.com/rapidfuge/onzoku/internal/subsonic"
)

func callQuickPicks(t *testing.T, srv *Server, query string) *httptest.ResponseRecorder {
	t.Helper()
	h := srv.authenticated(subsonic.PermNone, srv.onzokuGetQuickPicksHandler)
	req, err := http.NewRequest(http.MethodGet, "http://localhost/rest/onzoku/getQuickPicks.view?"+query, nil)
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

func decodeQuickPicksJSON(t *testing.T, body []byte) quickPicksSubsonicResponse {
	t.Helper()
	var env quickPicksJSONEnvelope
	if err := json.Unmarshal(body, &env); err != nil {
		t.Fatalf("invalid quickPicks JSON (%v): %s", err, string(body))
	}
	return env.SubsonicResponse
}

func seedRichLibrary(t *testing.T, srv *Server, userID string, libID int, prefix string, count int) []string {
	t.Helper()
	ctx := context.Background()
	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)

	genres := []string{"Rock", "Electronic", "Jazz", "Indie"}
	moods := []string{"chill", "energetic", "melancholic", "upbeat"}
	years := []int{1985, 1994, 2008, 2022}

	ids := make([]string, 0, count)
	for i := 0; i < count; i++ {
		artistName := fmt.Sprintf("%s Artist %02d", prefix, i%8)
		artistID := fmt.Sprintf("%s-ar-%02d", prefix, i%8)
		if err := srv.store.Scanner.UpsertArtist(ctx, artistID, artistName, artistName); err != nil {
			t.Fatal(err)
		}

		albumName := fmt.Sprintf("%s Album %02d", prefix, i%10)
		albumID := fmt.Sprintf("%s-al-%02d", prefix, i%10)
		if err := srv.store.Scanner.CreateAlbum(ctx, albumID, libID, albumName, albumName); err != nil {
			t.Fatal(err)
		}

		trackID := fmt.Sprintf("%s-tr-%03d", prefix, i)
		title := fmt.Sprintf("%s Song %03d", prefix, i)
		genre := genres[i%len(genres)]
		mood := moods[i%len(moods)]
		year := years[i%len(years)]

		tm := &db.TrackModel{
			ID:                 trackID,
			LibraryID:          sql.NullInt64{Int64: int64(libID), Valid: true},
			FolderID:           "/" + prefix + "/album",
			Path:               fmt.Sprintf("/%s/album/%s.flac", prefix, trackID),
			Title:              title,
			Artist:             artistName,
			ArtistID:           sql.NullString{String: artistID, Valid: true},
			Album:              albumName,
			AlbumID:            sql.NullString{String: albumID, Valid: true},
			AlbumArtist:        artistName,
			Genre:              genre,
			Year:               year,
			MoodsJSON:          db.JSONSlice[string]{mood},
			TrackNumber:        i + 1,
			DiscNumber:         1,
			SortTitle:          title,
			SortName:           title,
			DisplayArtist:      artistName,
			DisplayAlbumArtist: artistName,
			Suffix:             "flac",
			Size:               2048,
			Duration:           180.0,
			BitRate:            900,
			SampleRate:         44100,
			Channels:           2,
			BitDepth:           16,
			CreatedAt:          sql.NullTime{Time: now.Add(-time.Duration(i) * time.Hour), Valid: true},
			BirthTime:          sql.NullTime{Time: now.Add(-time.Duration(i) * time.Hour), Valid: true},
			Lyrics:             []byte("[]"),
		}
		if err := srv.store.Tracks.CreateTrack(ctx, tm); err != nil {
			t.Fatal(err)
		}
		if err := srv.store.Scanner.SetTrackArtists(ctx, tm.ID, []db.ArtistRole{{ArtistID: artistID}}); err != nil {
			t.Fatal(err)
		}

		// Populate diverse track_stats across the library:
		// 0..5: starred + high play count + recent play
		// 6..11: forgotten favorites (high play count, played 90 days ago)
		// 12..17: recently played (moderate play count, played yesterday)
		// 18..end: unplayed
		switch {
		case i < 6:
			err := srv.store.Interactions.SetTrackStats(ctx, userID, trackID, &db.TrackStatsModel{
				PlayCount: 20 - i,
				PlayDate:  sql.NullTime{Time: now.Add(-time.Duration(i+1) * time.Hour), Valid: true},
				Rating:    5,
				Starred:   true,
				StarredAt: sql.NullTime{Time: now.Add(-time.Duration(i+1) * 24 * time.Hour), Valid: true},
			})
			if err != nil {
				t.Fatal(err)
			}
		case i < 12:
			err := srv.store.Interactions.SetTrackStats(ctx, userID, trackID, &db.TrackStatsModel{
				PlayCount: 10 + (i % 4),
				PlayDate:  sql.NullTime{Time: now.Add(-90 * 24 * time.Hour), Valid: true},
				Rating:    4,
				Starred:   false,
			})
			if err != nil {
				t.Fatal(err)
			}
		case i < 18:
			err := srv.store.Interactions.SetTrackStats(ctx, userID, trackID, &db.TrackStatsModel{
				PlayCount: 2,
				PlayDate:  sql.NullTime{Time: now.Add(-24 * time.Hour), Valid: true},
			})
			if err != nil {
				t.Fatal(err)
			}
		}

		ids = append(ids, trackID)
	}
	return ids
}

func TestQuickPicksDeterministicDailySeedAndDayRollover(t *testing.T) {
	srv := newTestServer(t)
	userID, apiKey, libID := seedLibraryUser(t, srv, "qpalice", false)
	seedRichLibrary(t, srv, userID, libID, "a", 36)

	origNow := quickPicksNow
	t.Cleanup(func() { quickPicksNow = origNow })

	day1 := time.Date(2026, 6, 15, 8, 30, 0, 0, time.UTC)
	quickPicksNow = func() time.Time { return day1 }

	w1 := callQuickPicks(t, srv, testQS+"&apiKey="+apiKey)
	if w1.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", w1.Code, w1.Body.String())
	}
	r1 := decodeQuickPicksJSON(t, w1.Body.Bytes())
	if r1.Status != "ok" || r1.QuickPicks == nil {
		t.Fatalf("unexpected response: %+v", r1)
	}
	if len(r1.QuickPicks.Picks) != quickPicksDefaultCount {
		t.Fatalf("got %d picks, want %d", len(r1.QuickPicks.Picks), quickPicksDefaultCount)
	}

	// Same day, later hour -> identical response.
	quickPicksNow = func() time.Time { return day1.Add(10 * time.Hour) }
	w2 := callQuickPicks(t, srv, testQS+"&apiKey="+apiKey)
	r2 := decodeQuickPicksJSON(t, w2.Body.Bytes())
	if !reflect.DeepEqual(r1.QuickPicks, r2.QuickPicks) {
		t.Fatalf("same-day quick picks differed:\nfirst=%+v\nsecond=%+v", r1.QuickPicks, r2.QuickPicks)
	}

	// Next UTC day -> picks or ordering should change.
	quickPicksNow = func() time.Time { return day1.Add(24 * time.Hour) }
	w3 := callQuickPicks(t, srv, testQS+"&apiKey="+apiKey)
	r3 := decodeQuickPicksJSON(t, w3.Body.Bytes())
	if reflect.DeepEqual(r1.QuickPicks, r3.QuickPicks) {
		t.Fatalf("expected different quick picks on next day")
	}

	// Custom seed -> deterministic across calls, different from another custom seed.
	ws1 := decodeQuickPicksJSON(t, callQuickPicks(t, srv, testQS+"&apiKey="+apiKey+"&seed=custom-alpha").Body.Bytes())
	ws2 := decodeQuickPicksJSON(t, callQuickPicks(t, srv, testQS+"&apiKey="+apiKey+"&seed=custom-alpha").Body.Bytes())
	ws3 := decodeQuickPicksJSON(t, callQuickPicks(t, srv, testQS+"&apiKey="+apiKey+"&seed=custom-beta").Body.Bytes())
	if !reflect.DeepEqual(ws1.QuickPicks, ws2.QuickPicks) {
		t.Fatalf("same custom seed produced different quick picks")
	}
	if reflect.DeepEqual(ws1.QuickPicks, ws3.QuickPicks) {
		t.Fatalf("different custom seeds produced identical quick picks")
	}
}

func TestQuickPicksRefreshVariation(t *testing.T) {
	srv := newTestServer(t)
	userID, apiKey, libID := seedLibraryUser(t, srv, "bob", false)
	seedRichLibrary(t, srv, userID, libID, "b", 36)

	origNow := quickPicksNow
	t.Cleanup(func() { quickPicksNow = origNow })
	quickPicksNow = func() time.Time { return time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC) }

	base := decodeQuickPicksJSON(t, callQuickPicks(t, srv, testQS+"&apiKey="+apiKey).Body.Bytes())

	varied := false
	for i := 0; i < 5; i++ {
		ref := decodeQuickPicksJSON(t, callQuickPicks(t, srv, testQS+"&apiKey="+apiKey+"&refresh=true").Body.Bytes())
		if ref.Status != "ok" || ref.QuickPicks == nil || len(ref.QuickPicks.Picks) == 0 {
			t.Fatalf("refresh call %d returned invalid payload: %+v", i, ref)
		}
		if !reflect.DeepEqual(base.QuickPicks, ref.QuickPicks) {
			varied = true
			break
		}
	}
	if !varied {
		t.Fatalf("expected refresh=true to produce variation from daily picks")
	}
}

func TestQuickPicksClampingParameters(t *testing.T) {
	srv := newTestServer(t)
	userID, apiKey, libID := seedLibraryUser(t, srv, "clampuser", false)
	seedRichLibrary(t, srv, userID, libID, "c", 60)

	// count=0 clamps to 1; tracksPerPick=1 clamps to 5.
	rLow := decodeQuickPicksJSON(t, callQuickPicks(t, srv, testQS+"&apiKey="+apiKey+"&count=0&tracksPerPick=1").Body.Bytes())
	if len(rLow.QuickPicks.Picks) != 1 {
		t.Fatalf("count=0 got %d picks, want 1", len(rLow.QuickPicks.Picks))
	}
	if got := len(rLow.QuickPicks.Picks[0].Songs); got > 5 {
		t.Fatalf("tracksPerPick=1 got %d songs, want <= 5", got)
	}
	if rLow.QuickPicks.Picks[0].TrackCount != len(rLow.QuickPicks.Picks[0].Songs) {
		t.Fatalf("trackCount=%d != len(songs)=%d", rLow.QuickPicks.Picks[0].TrackCount, len(rLow.QuickPicks.Picks[0].Songs))
	}

	// count=99 clamps to 12; tracksPerPick=500 clamps to 50.
	rHigh := decodeQuickPicksJSON(t, callQuickPicks(t, srv, testQS+"&apiKey="+apiKey+"&count=99&tracksPerPick=500").Body.Bytes())
	if len(rHigh.QuickPicks.Picks) > 12 || len(rHigh.QuickPicks.Picks) == 0 {
		t.Fatalf("count=99 got %d picks, want 1..12", len(rHigh.QuickPicks.Picks))
	}
	for _, p := range rHigh.QuickPicks.Picks {
		if len(p.Songs) > 50 {
			t.Fatalf("pick %s had %d songs, want <= 50", p.ID, len(p.Songs))
		}
		if p.TrackCount != len(p.Songs) {
			t.Fatalf("pick %s trackCount=%d != len(songs)=%d", p.ID, p.TrackCount, len(p.Songs))
		}
	}
}

func TestQuickPicksPerUserLibraryScoping(t *testing.T) {
	srv := newTestServer(t)
	userA, keyA, libA := seedLibraryUser(t, srv, "userA", false)
	userB, keyB, libB := seedLibraryUser(t, srv, "userB", false)

	idsA := seedRichLibrary(t, srv, userA, libA, "libA", 20)
	idsB := seedRichLibrary(t, srv, userB, libB, "libB", 20)

	setA := make(map[string]bool, len(idsA))
	for _, id := range idsA {
		setA[id] = true
	}
	setB := make(map[string]bool, len(idsB))
	for _, id := range idsB {
		setB[id] = true
	}

	resA := decodeQuickPicksJSON(t, callQuickPicks(t, srv, testQS+"&apiKey="+keyA+"&count=12").Body.Bytes())
	if len(resA.QuickPicks.Picks) == 0 {
		t.Fatalf("userA got 0 picks")
	}
	for _, p := range resA.QuickPicks.Picks {
		for _, s := range p.Songs {
			if !setA[s.ID] {
				t.Fatalf("userA received unauthorized track %q in pick %q", s.ID, p.ID)
			}
		}
	}

	resB := decodeQuickPicksJSON(t, callQuickPicks(t, srv, testQS+"&apiKey="+keyB+"&count=12").Body.Bytes())
	if len(resB.QuickPicks.Picks) == 0 {
		t.Fatalf("userB got 0 picks")
	}
	for _, p := range resB.QuickPicks.Picks {
		for _, s := range p.Songs {
			if !setB[s.ID] {
				t.Fatalf("userB received unauthorized track %q in pick %q", s.ID, p.ID)
			}
		}
	}
}

func TestQuickPicksEmptyLibrary(t *testing.T) {
	srv := newTestServer(t)
	_, apiKey, _ := seedLibraryUser(t, srv, "emptyuser", false)

	// JSON
	wJSON := callQuickPicks(t, srv, testQS+"&apiKey="+apiKey)
	if wJSON.Code != http.StatusOK {
		t.Fatalf("empty JSON status = %d", wJSON.Code)
	}
	if !strings.Contains(wJSON.Body.String(), `"picks":[]`) {
		t.Fatalf("expected non-null empty picks array in JSON, got: %s", wJSON.Body.String())
	}
	rJSON := decodeQuickPicksJSON(t, wJSON.Body.Bytes())
	if rJSON.Status != "ok" || rJSON.QuickPicks == nil || len(rJSON.QuickPicks.Picks) != 0 {
		t.Fatalf("unexpected empty JSON response: %+v", rJSON)
	}

	// XML
	wXML := callQuickPicks(t, srv, "v=1.16.1&c=test&f=xml&apiKey="+apiKey)
	if wXML.Code != http.StatusOK {
		t.Fatalf("empty XML status = %d", wXML.Code)
	}
	var parsed quickPicksSubsonicResponse
	if err := xml.Unmarshal(wXML.Body.Bytes(), &parsed); err != nil {
		t.Fatalf("invalid empty XML (%v): %s", err, wXML.Body.String())
	}
	if parsed.Status != "ok" || parsed.QuickPicks == nil || len(parsed.QuickPicks.Picks) != 0 {
		t.Fatalf("unexpected empty XML response: %+v", parsed)
	}
}

func TestQuickPicksJSONXMLAndJSONPStructure(t *testing.T) {
	srv := newTestServer(t)
	userID, apiKey, libID := seedLibraryUser(t, srv, "fmtuser", false)
	seedRichLibrary(t, srv, userID, libID, "fmt", 24)

	// JSON check
	wJSON := callQuickPicks(t, srv, testQS+"&apiKey="+apiKey+"&seed=fixed-seed&count=4&tracksPerPick=8")
	if wJSON.Code != http.StatusOK {
		t.Fatalf("JSON status = %d", wJSON.Code)
	}
	if ct := wJSON.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Fatalf("JSON Content-Type = %q", ct)
	}
	rJSON := decodeQuickPicksJSON(t, wJSON.Body.Bytes())
	if rJSON.Status != "ok" || !rJSON.OpenSubsonic || rJSON.Type != subsonic.ServerName {
		t.Fatalf("unexpected envelope metadata: %+v", rJSON)
	}
	if len(rJSON.QuickPicks.Picks) != 4 {
		t.Fatalf("got %d picks, want 4", len(rJSON.QuickPicks.Picks))
	}
	for _, p := range rJSON.QuickPicks.Picks {
		if p.ID == "" || p.Title == "" || p.Kind == "" {
			t.Fatalf("pick missing required fields: %+v", p)
		}
		if p.CoverArt == "" || len(p.CoverIds) == 0 || p.CoverArt != p.CoverIds[0] {
			t.Fatalf("pick %s has invalid coverArt/coverIds: art=%q ids=%v", p.ID, p.CoverArt, p.CoverIds)
		}
		if p.TrackCount == 0 || p.TrackCount != len(p.Songs) || len(p.Songs) > 8 {
			t.Fatalf("pick %s invalid trackCount=%d len(songs)=%d", p.ID, p.TrackCount, len(p.Songs))
		}
		for _, s := range p.Songs {
			if s.ID == "" || s.Title == "" || s.Artist == "" || s.CoverArt == "" {
				t.Fatalf("pick %s song missing Child fields: %+v", p.ID, s)
			}
		}
	}

	// XML check (same seed -> same picks structure)
	wXML := callQuickPicks(t, srv, "v=1.16.1&c=test&f=xml&apiKey="+apiKey+"&seed=fixed-seed&count=4&tracksPerPick=8")
	if wXML.Code != http.StatusOK {
		t.Fatalf("XML status = %d", wXML.Code)
	}
	if ct := wXML.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/xml") {
		t.Fatalf("XML Content-Type = %q", ct)
	}
	if !strings.HasPrefix(wXML.Body.String(), xml.Header) {
		t.Fatalf("XML missing header: %q", wXML.Body.String())
	}
	var rXML quickPicksSubsonicResponse
	if err := xml.Unmarshal(wXML.Body.Bytes(), &rXML); err != nil {
		t.Fatalf("XML unmarshal failed (%v): %s", err, wXML.Body.String())
	}
	if rXML.Status != "ok" || rXML.QuickPicks == nil || len(rXML.QuickPicks.Picks) != 4 {
		t.Fatalf("unexpected XML picks: %+v", rXML)
	}
	for i, xp := range rXML.QuickPicks.Picks {
		jp := rJSON.QuickPicks.Picks[i]
		if xp.ID != jp.ID || xp.Title != jp.Title || xp.Kind != jp.Kind || xp.TrackCount != jp.TrackCount || len(xp.Songs) != len(jp.Songs) {
			t.Fatalf("XML pick[%d] mismatch:\nxml=%+v\njson=%+v", i, xp, jp)
		}
	}

	// JSONP check
	wJSONP := callQuickPicks(t, srv, "v=1.16.1&c=test&f=jsonp&callback=myCb&apiKey="+apiKey+"&seed=fixed-seed&count=2")
	if wJSONP.Code != http.StatusOK {
		t.Fatalf("JSONP status = %d", wJSONP.Code)
	}
	if !strings.HasPrefix(wJSONP.Body.String(), "myCb(") || !strings.HasSuffix(wJSONP.Body.String(), ");") {
		t.Fatalf("unexpected JSONP body: %s", wJSONP.Body.String())
	}

	// Invalid JSONP callback rejected
	wBadCB := callQuickPicks(t, srv, "v=1.16.1&c=test&f=jsonp&callback=alert(1)&apiKey="+apiKey)
	if wBadCB.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid JSONP callback, got %d", wBadCB.Code)
	}
}

func TestQuickPicksAudioMuseSonicIntegrationAndGracefulDegradation(t *testing.T) {
	srv := newTestServer(t)
	userID, apiKey, libID := seedLibraryUser(t, srv, "sonicuser", false)
	_, _, otherLibID := seedLibraryUser(t, srv, "otheruser", false)
	seedRichLibrary(t, srv, userID, libID, "su", 16)
	seedRichLibrary(t, srv, userID, otherLibID, "other", 6)

	// Mock AudioMuse returning both authorized ("su") and unauthorized ("other") tracks.
	mockAM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/search_tracks":
			title := r.URL.Query().Get("title")
			artist := r.URL.Query().Get("artist")
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"item_id": "am-" + title, "title": title, "author": artist},
			})
		case "/api/similar_tracks":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"item_id": "am-1", "title": "su Song 001", "author": "su Artist 01", "distance": 0.10},
				{"item_id": "am-2", "title": "su Song 002", "author": "su Artist 02", "distance": 0.15},
				{"item_id": "am-3", "title": "su Song 003", "author": "su Artist 03", "distance": 0.20},
				{"item_id": "am-4", "title": "su Song 004", "author": "su Artist 04", "distance": 0.25},
				{"item_id": "am-leak", "title": "other Song 000", "author": "other Artist 00", "distance": 0.05},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer mockAM.Close()

	srv.config.AudioMuseURL = mockAM.URL

	res := decodeQuickPicksJSON(t, callQuickPicks(t, srv, testQS+"&apiKey="+apiKey+"&seed=am-seed&count=6").Body.Bytes())
	if res.Status != "ok" || res.QuickPicks == nil {
		t.Fatalf("unexpected response: %+v", res)
	}

	var foundSonic bool
	for _, p := range res.QuickPicks.Picks {
		if p.Kind == "sonic" {
			foundSonic = true
		}
		for _, s := range p.Songs {
			if strings.HasPrefix(s.ID, "other-") {
				t.Fatalf("sonic pick leaked track %q from another user's library", s.ID)
			}
		}
	}
	if !foundSonic {
		t.Fatalf("expected a sonic pick card when AudioMuse is configured, got kinds: %+v", res.QuickPicks.Picks)
	}

	// Now simulate AudioMuse returning 500 -> should gracefully degrade without failing.
	brokenAM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "internal error", http.StatusInternalServerError)
	}))
	defer brokenAM.Close()
	srv.config.AudioMuseURL = brokenAM.URL

	resDegraded := decodeQuickPicksJSON(t, callQuickPicks(t, srv, testQS+"&apiKey="+apiKey+"&seed=am-seed&count=6").Body.Bytes())
	if resDegraded.Status != "ok" || resDegraded.QuickPicks == nil || len(resDegraded.QuickPicks.Picks) == 0 {
		t.Fatalf("expected graceful degradation when AudioMuse fails, got: %+v", resDegraded)
	}
}
