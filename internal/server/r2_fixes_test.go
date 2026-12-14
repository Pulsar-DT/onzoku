package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"encoding/xml"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/pulsar-dt/onzoku/internal/db"
	"github.com/pulsar-dt/onzoku/internal/subsonic"
	"github.com/pulsar-dt/onzoku/internal/types"
)

func extractJSONInt(root map[string]any, key string) (int64, bool) {
	if v, ok := root[key]; ok {
		if n, ok := v.(float64); ok {
			return int64(n), true
		}
	}
	for _, v := range root {
		if sub, ok := v.(map[string]any); ok {
			if inner, ok := sub[key]; ok {
				if n, ok := inner.(float64); ok {
					return int64(n), true
				}
			}
		}
	}
	return 0, false
}

func decodeRawSubsonicJSON(t *testing.T, body []byte) map[string]any {
	t.Helper()
	var env map[string]map[string]any
	if err := json.Unmarshal(body, &env); err != nil {
		t.Fatalf("decode subsonic JSON: %v — %q", err, string(body))
	}
	resp, ok := env["subsonic-response"]
	if !ok || resp == nil {
		t.Fatalf("missing subsonic-response key in %q", string(body))
	}
	return resp
}

func assertXMLRootSubsonicResponse(t *testing.T, body []byte) xml.StartElement {
	t.Helper()
	raw := string(body)
	if strings.Contains(raw, "<Response>") || strings.Contains(raw, "</Response>") {
		t.Fatalf("XML response must not be wrapped in <Response>: %s", raw)
	}
	dec := xml.NewDecoder(strings.NewReader(raw))
	for {
		tok, err := dec.Token()
		if err != nil {
			t.Fatalf("failed to parse XML root element (%v): %s", err, raw)
		}
		if se, ok := tok.(xml.StartElement); ok {
			if se.Name.Local != "subsonic-response" {
				t.Fatalf("XML root element = <%s>, want <subsonic-response>: %s", se.Name.Local, raw)
			}
			return se
		}
	}
}

func TestR2TranscodeStatsAndClear(t *testing.T) {
	srv := newTestServer(t)
	_, adminKey, _ := seedLibraryUser(t, srv, "r2tcadmin", true)

	// Non-admin user (alice) must be rejected by PermAdmin.
	for _, ep := range []struct {
		method string
		path   string
	}{
		{http.MethodGet, "onzoku/transcodeStats"},
		{http.MethodPost, "onzoku/transcodeClear"},
	} {
		res := callREST(t, srv, ep.method, ep.path+"?"+testQS+"&apiKey=alice-key-1")
		if res.Status != "failed" || res.Error == nil || res.Error.Code != subsonic.ErrForbidden {
			t.Fatalf("non-admin %s %s = %+v, want failed/%d", ep.method, ep.path, res, subsonic.ErrForbidden)
		}
	}

	// Seed two cached files and one in-progress .tmp file in the transcoder cache dir.
	if srv.transcoder == nil || srv.transcoder.dir == "" {
		t.Fatal("expected test server to initialize transcoder cache dir")
	}
	if err := os.MkdirAll(srv.transcoder.dir, 0o755); err != nil {
		t.Fatalf("mkdir transcoder dir: %v", err)
	}
	f1 := filepath.Join(srv.transcoder.dir, "cached-one.mp3")
	f2 := filepath.Join(srv.transcoder.dir, "cached-two.opus")
	tmpFile := filepath.Join(srv.transcoder.dir, "in-progress.tmp")
	if err := os.WriteFile(f1, make([]byte, 100), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f2, make([]byte, 250), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tmpFile, make([]byte, 500), 0o600); err != nil {
		t.Fatal(err)
	}

	// JSON stats must count only non-.tmp cached files.
	reqStats := httptest.NewRequest(http.MethodGet, "http://localhost/rest/onzoku/transcodeStats?"+testQS+"&apiKey="+adminKey, nil)
	wStats := httptest.NewRecorder()
	srv.Router().ServeHTTP(wStats, reqStats)
	if wStats.Code != http.StatusOK {
		t.Fatalf("transcodeStats JSON status = %d, body=%s", wStats.Code, wStats.Body.String())
	}
	statsJSON := decodeRawSubsonicJSON(t, wStats.Body.Bytes())
	if statsJSON["status"] != "ok" {
		t.Fatalf("transcodeStats status = %v, want ok", statsJSON["status"])
	}
	if fc, ok := extractJSONInt(statsJSON, "fileCount"); !ok || fc != 2 {
		t.Errorf("transcodeStats fileCount = %d (found=%v), want 2; body=%s", fc, ok, wStats.Body.String())
	}
	if sb, ok := extractJSONInt(statsJSON, "sizeBytes"); !ok || sb != 350 {
		t.Errorf("transcodeStats sizeBytes = %d (found=%v), want 350; body=%s", sb, ok, wStats.Body.String())
	}

	// XML stats must return a proper <subsonic-response> XML envelope.
	reqStatsXML := httptest.NewRequest(http.MethodGet, "http://localhost/rest/onzoku/transcodeStats?v=1.16.1&c=test&f=xml&apiKey="+adminKey, nil)
	wStatsXML := httptest.NewRecorder()
	srv.Router().ServeHTTP(wStatsXML, reqStatsXML)
	if wStatsXML.Code != http.StatusOK {
		t.Fatalf("transcodeStats XML status = %d, body=%s", wStatsXML.Code, wStatsXML.Body.String())
	}
	if ct := wStatsXML.Header().Get("Content-Type"); !strings.Contains(ct, "xml") {
		t.Errorf("transcodeStats XML Content-Type = %q, want xml", ct)
	}
	assertXMLRootSubsonicResponse(t, wStatsXML.Body.Bytes())

	// Clear cache: removes cached files and preserves .tmp files.
	reqClear := httptest.NewRequest(http.MethodPost, "http://localhost/rest/onzoku/transcodeClear?"+testQS+"&apiKey="+adminKey, nil)
	wClear := httptest.NewRecorder()
	srv.Router().ServeHTTP(wClear, reqClear)
	if wClear.Code != http.StatusOK {
		t.Fatalf("transcodeClear JSON status = %d, body=%s", wClear.Code, wClear.Body.String())
	}
	clearJSON := decodeRawSubsonicJSON(t, wClear.Body.Bytes())
	if clearJSON["status"] != "ok" {
		t.Fatalf("transcodeClear status = %v, want ok", clearJSON["status"])
	}
	if rem, ok := extractJSONInt(clearJSON, "removed"); !ok || rem != 2 {
		t.Errorf("transcodeClear removed = %d (found=%v), want 2; body=%s", rem, ok, wClear.Body.String())
	}

	if _, err := os.Stat(f1); !os.IsNotExist(err) {
		t.Errorf("expected %s to be removed, stat err = %v", f1, err)
	}
	if _, err := os.Stat(f2); !os.IsNotExist(err) {
		t.Errorf("expected %s to be removed, stat err = %v", f2, err)
	}
	if _, err := os.Stat(tmpFile); err != nil {
		t.Errorf("expected .tmp file %s to be preserved, stat err = %v", tmpFile, err)
	}

	// XML envelope on transcodeClear as well.
	reqClearXML := httptest.NewRequest(http.MethodPost, "http://localhost/rest/onzoku/transcodeClear?v=1.16.1&c=test&f=xml&apiKey="+adminKey, nil)
	wClearXML := httptest.NewRecorder()
	srv.Router().ServeHTTP(wClearXML, reqClearXML)
	if wClearXML.Code != http.StatusOK {
		t.Fatalf("transcodeClear XML status = %d, body=%s", wClearXML.Code, wClearXML.Body.String())
	}
	assertXMLRootSubsonicResponse(t, wClearXML.Body.Bytes())
}

func TestR2JukeboxStateRemoveAndEdgeCases(t *testing.T) {
	j := newJukeboxState()
	tracks := []types.Child{
		{ID: "t0", Title: "Zero"},
		{ID: "t1", Title: "One"},
		{ID: "t2", Title: "Two"},
		{ID: "t3", Title: "Three"},
	}

	// Empty queue errors.
	if err := j.start(0); err != errJukeboxOutOfRange {
		t.Fatalf("start on empty queue = %v, want errJukeboxOutOfRange", err)
	}
	if err := j.remove(0); err != errJukeboxOutOfRange {
		t.Fatalf("remove on empty queue = %v, want errJukeboxOutOfRange", err)
	}
	if err := j.skip(0, 0); err != errJukeboxOutOfRange {
		t.Fatalf("skip on empty queue = %v, want errJukeboxOutOfRange", err)
	}

	j.setQueue(append([]types.Child(nil), tracks...))
	if err := j.skip(2, 42); err != nil {
		t.Fatalf("skip(2, 42): %v", err)
	}

	// Out-of-range remove & skip.
	if err := j.remove(-1); err != errJukeboxOutOfRange {
		t.Errorf("remove(-1) = %v, want errJukeboxOutOfRange", err)
	}
	if err := j.remove(4); err != errJukeboxOutOfRange {
		t.Errorf("remove(4) = %v, want errJukeboxOutOfRange", err)
	}
	if err := j.skip(-1, 0); err != errJukeboxOutOfRange {
		t.Errorf("skip(-1, 0) = %v, want errJukeboxOutOfRange", err)
	}
	if err := j.skip(4, 0); err != errJukeboxOutOfRange {
		t.Errorf("skip(4, 0) = %v, want errJukeboxOutOfRange", err)
	}

	// Remove BEFORE current (index 0 < current 2) -> current decrements to 1 (still t2).
	if err := j.remove(0); err != nil {
		t.Fatalf("remove(0): %v", err)
	}
	pl := j.playlist()
	if pl.CurrentIndex != 1 || pl.Entry[pl.CurrentIndex].ID != "t2" || !pl.Playing || pl.Position != 42 {
		t.Fatalf("after remove before current: idx=%d playing=%v pos=%d entries=%+v", pl.CurrentIndex, pl.Playing, pl.Position, pl.Entry)
	}

	// Remove AFTER current (index 2 > current 1) -> current stays 1, position unchanged.
	if err := j.remove(2); err != nil {
		t.Fatalf("remove(2): %v", err)
	}
	pl = j.playlist()
	if len(pl.Entry) != 2 || pl.CurrentIndex != 1 || pl.Entry[pl.CurrentIndex].ID != "t2" || pl.Position != 42 {
		t.Fatalf("after remove after current: idx=%d pos=%d entries=%+v", pl.CurrentIndex, pl.Position, pl.Entry)
	}

	// Remove AT current when current is the last element -> current clamps to 0, position resets to 0.
	if err := j.remove(1); err != nil {
		t.Fatalf("remove(1): %v", err)
	}
	pl = j.playlist()
	if len(pl.Entry) != 1 || pl.CurrentIndex != 0 || pl.Entry[0].ID != "t1" || pl.Position != 0 || !pl.Playing {
		t.Fatalf("after remove at current (end): idx=%d playing=%v pos=%d entries=%+v", pl.CurrentIndex, pl.Playing, pl.Position, pl.Entry)
	}

	// Removing the last remaining item resets playing=false, current=0, position=0.
	if err := j.remove(0); err != nil {
		t.Fatalf("remove(0) last item: %v", err)
	}
	st := j.status()
	if st.Playing || st.CurrentIndex != 0 || st.Position != 0 || len(j.playlist().Entry) != 0 {
		t.Fatalf("after removing last item: status=%+v len=%d", st, len(j.playlist().Entry))
	}

	// Shuffle keeps current track at index 0 and preserves all items.
	j.setQueue(append([]types.Child(nil), tracks...))
	if err := j.skip(2, 15); err != nil {
		t.Fatalf("skip(2, 15): %v", err)
	}
	j.shuffle()
	pl = j.playlist()
	if len(pl.Entry) != 4 || pl.CurrentIndex != 0 || pl.Position != 0 || pl.Entry[0].ID != "t2" {
		t.Fatalf("after shuffle: idx=%d pos=%d first=%+v len=%d", pl.CurrentIndex, pl.Position, pl.Entry[0], len(pl.Entry))
	}
	seen := make(map[string]bool, 4)
	for _, e := range pl.Entry {
		seen[e.ID] = true
	}
	for _, id := range []string{"t0", "t1", "t2", "t3"} {
		if !seen[id] {
			t.Errorf("shuffle lost track %s", id)
		}
	}

	// Clear resets everything.
	j.clear()
	st = j.status()
	if st.Playing || st.CurrentIndex != 0 || st.Position != 0 || len(j.playlist().Entry) != 0 {
		t.Fatalf("after clear: status=%+v len=%d", st, len(j.playlist().Entry))
	}

	// HTTP handler rejects negative skip offset.
	srv := newTestServer(t)
	_, key, libID := seedLibraryUser(t, srv, "jbuser", false)
	tid, _, _ := seedSingleTrack(t, srv, libID)
	if r := callREST(t, srv, http.MethodGet, "jukeboxControl.view?"+testQS+"&apiKey="+key+"&action=set&id="+tid); r.Status != "ok" {
		t.Fatalf("jukebox set: %+v", r)
	}
	rNeg := callREST(t, srv, http.MethodGet, "jukeboxControl.view?"+testQS+"&apiKey="+key+"&action=skip&index=0&offset=-5")
	if rNeg.Status != "failed" || rNeg.Error == nil || rNeg.Error.Code != subsonic.ErrMissingParameter {
		t.Fatalf("jukebox skip with negative offset = %+v, want failed/%d", rNeg, subsonic.ErrMissingParameter)
	}
}

func TestR2UpdatePlaylistRemoveBeforeAdd(t *testing.T) {
	srv := newTestServer(t)
	ctx := context.Background()

	// Grant alice access to a seeded library and create a second user (bob) with RolePlaylist.
	alice, err := srv.store.Users.GetUserByUsername(ctx, "alice")
	if err != nil || alice == nil {
		t.Fatalf("get alice: %v", err)
	}
	bobID, bobKey, libID := seedLibraryUser(t, srv, "plbob", false)
	bob, err := srv.store.Users.GetUser(ctx, bobID)
	if err != nil || bob == nil {
		t.Fatalf("get bob: %v", err)
	}
	bob.RolePlaylist = true
	if err := srv.store.Users.UpdateUser(ctx, bob); err != nil {
		t.Fatalf("grant bob RolePlaylist: %v", err)
	}
	if err := srv.store.Users.GrantLibraryAccess(ctx, alice.ID, libID); err != nil {
		t.Fatalf("grant alice library: %v", err)
	}

	t1, _, _ := seedSingleTrack(t, srv, libID)
	t2, _, _ := seedSingleTrack(t, srv, libID)
	t3, _, _ := seedSingleTrack(t, srv, libID)

	// Create playlist with [t1, t2].
	created := callREST(t, srv, http.MethodGet, "createPlaylist.view?"+testQS+"&apiKey=alice-key-1&name=R2Mix&songId="+t1+"&songId="+t2)
	if created.Status != "ok" || created.Playlist == nil {
		t.Fatalf("createPlaylist: %+v", created)
	}
	plID := created.Playlist.ID

	// songIndexToRemove=2 must run BEFORE songIdToAdd=t3 (index 2 is out of range for 2 tracks),
	// so t3 must be kept -> [t1, t2, t3].
	upd := callREST(t, srv, http.MethodGet, "updatePlaylist.view?"+testQS+"&apiKey=alice-key-1&playlistId="+plID+"&songIndexToRemove=2&songIdToAdd="+t3)
	if upd.Status != "ok" {
		t.Fatalf("updatePlaylist remove-before-add: %+v", upd)
	}
	got := callREST(t, srv, http.MethodGet, "getPlaylist.view?"+testQS+"&apiKey=alice-key-1&id="+plID)
	if got.Status != "ok" || got.Playlist == nil {
		t.Fatalf("getPlaylist: %+v", got)
	}
	if len(got.Playlist.Entry) != 3 || got.Playlist.Entry[0].ID != t1 || got.Playlist.Entry[1].ID != t2 || got.Playlist.Entry[2].ID != t3 {
		t.Fatalf("entries after remove(2)+add(t3) = %+v, want [%s %s %s]", got.Playlist.Entry, t1, t2, t3)
	}

	// Duplicate and unsorted indices: remove 0, 2, 0 -> leaves only [t2].
	upd2 := callREST(t, srv, http.MethodGet, "updatePlaylist.view?"+testQS+"&apiKey=alice-key-1&playlistId="+plID+"&songIndexToRemove=0&songIndexToRemove=2&songIndexToRemove=0")
	if upd2.Status != "ok" {
		t.Fatalf("updatePlaylist dup/unsorted: %+v", upd2)
	}
	got2 := callREST(t, srv, http.MethodGet, "getPlaylist.view?"+testQS+"&apiKey=alice-key-1&id="+plID)
	if got2.Status != "ok" || got2.Playlist == nil || len(got2.Playlist.Entry) != 1 || got2.Playlist.Entry[0].ID != t2 {
		t.Fatalf("entries after dup/unsorted remove = %+v, want [%s]", got2.Playlist, t2)
	}

	// Non-owner must be rejected with ErrUnauthorized.
	nonOwner := callREST(t, srv, http.MethodGet, "updatePlaylist.view?"+testQS+"&apiKey="+bobKey+"&playlistId="+plID+"&name=Hijacked")
	if nonOwner.Status != "failed" || nonOwner.Error == nil || nonOwner.Error.Code != subsonic.ErrUnauthorized {
		t.Fatalf("non-owner updatePlaylist = %+v, want failed/%d", nonOwner, subsonic.ErrUnauthorized)
	}
}

func TestR2GetOpenSubsonicExtensionsComplete(t *testing.T) {
	srv := newTestServer(t)

	res := callREST(t, srv, http.MethodGet, "getOpenSubsonicExtensions.view?"+testQS)
	if res.Status != "ok" {
		t.Fatalf("getOpenSubsonicExtensions: %+v", res)
	}

	extMap := make(map[string]types.OpenSubsonicExtension, len(res.Extensions))
	for _, ext := range res.Extensions {
		extMap[ext.Name] = ext
	}

	required := []string{
		"apiKeyAuthentication",
		"formPost",
		"getQuickPicks",
		"indexBasedQueue",
		"lyricsTrace",
		"playbackReport",
		"songLyrics",
		"transcodeOffset",
		"transcoding",
		"uploadLibrary",
		"onzoku",
	}
	for _, name := range required {
		ext, ok := extMap[name]
		if !ok {
			t.Errorf("missing expected OpenSubsonic extension %q", name)
			continue
		}
		if len(ext.Versions) == 0 {
			t.Errorf("extension %q has empty versions", name)
		}
	}

	onzokuExt := extMap["onzoku"]
	capSet := make(map[string]bool, len(onzokuExt.Capabilities))
	for _, c := range onzokuExt.Capabilities {
		capSet[c] = true
	}
	for _, wantCap := range []string{"apiKey", "integrations", "library", "logs", "scan", "server", "transcodeProfile"} {
		if !capSet[wantCap] {
			t.Errorf("onzoku extension missing capability %q (have %v)", wantCap, onzokuExt.Capabilities)
		}
	}
}

func TestR2XMLRootElementIsSubsonicResponse(t *testing.T) {
	srv := newTestServer(t)

	for _, path := range []string{
		"/rest/ping.view?v=1.16.1&c=test&f=xml&apiKey=alice-key-1",
		"/rest/getOpenSubsonicExtensions.view?v=1.16.1&c=test&f=xml",
	} {
		req := httptest.NewRequest(http.MethodGet, "http://localhost"+path, nil)
		w := httptest.NewRecorder()
		srv.Router().ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("GET %s status = %d, body=%s", path, w.Code, w.Body.String())
		}
		if ct := w.Header().Get("Content-Type"); !strings.Contains(ct, "xml") {
			t.Errorf("GET %s Content-Type = %q, want xml", path, ct)
		}
		se := assertXMLRootSubsonicResponse(t, w.Body.Bytes())
		statusOK := false
		for _, attr := range se.Attr {
			if attr.Name.Local == "status" && attr.Value == "ok" {
				statusOK = true
			}
		}
		if !statusOK {
			t.Errorf("GET %s <subsonic-response> missing status=\"ok\": %s", path, w.Body.String())
		}
	}
}

func TestR2CoverArtXSSContentTypeAndCSP(t *testing.T) {
	srv := newTestServer(t)
	ctx := context.Background()
	_, apiKey, libID := seedLibraryUser(t, srv, "xssuser", false)

	htmlPath := filepath.Join(t.TempDir(), "evil.html")
	htmlPayload := []byte("<!DOCTYPE html><html><body><script>alert(1)</script></body></html>")
	if err := os.WriteFile(htmlPath, htmlPayload, 0o600); err != nil {
		t.Fatal(err)
	}

	tid := "t-" + subsonic.GenerateID()
	now := time.Now()
	if err := srv.store.Tracks.CreateTrack(ctx, &db.TrackModel{
		ID: tid, LibraryID: sql.NullInt64{Int64: int64(libID), Valid: true},
		FolderID: "/lib", Path: "/lib/" + tid + ".flac",
		Title: "Evil Art", Artist: "Artist", Album: "Album",
		EmbedArtPath: htmlPath, Suffix: "flac",
		BirthTime: sql.NullTime{Time: now, Valid: true}, Lyrics: []byte("[]"),
	}); err != nil {
		t.Fatal(err)
	}

	// Test both initial cache MISS and subsequent cache HIT.
	for attempt := 1; attempt <= 2; attempt++ {
		req := httptest.NewRequest(http.MethodGet, "http://localhost/rest/getCoverArt.view?"+testQS+"&apiKey="+apiKey+"&id=mf-"+tid, nil)
		w := httptest.NewRecorder()
		srv.Router().ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("attempt %d: status = %d, body=%q", attempt, w.Code, w.Body.String())
		}
		if ct := w.Header().Get("Content-Type"); ct != "application/octet-stream" {
			t.Errorf("attempt %d: Content-Type = %q, want application/octet-stream", attempt, ct)
		}
		if csp := w.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "sandbox") {
			t.Errorf("attempt %d: Content-Security-Policy = %q, want sandbox", attempt, csp)
		}
		if xcto := w.Header().Get("X-Content-Type-Options"); xcto != "nosniff" {
			t.Errorf("attempt %d: X-Content-Type-Options = %q, want nosniff", attempt, xcto)
		}
	}
}

func TestR2GetRandomSongsLibraryIsolation(t *testing.T) {
	srv := newTestServer(t)

	_, keyA, libA := seedLibraryUser(t, srv, "randA", false)
	_, keyB, libB := seedLibraryUser(t, srv, "randB", false)

	trackA1, _, _ := seedSingleTrack(t, srv, libA)
	trackA2, _, _ := seedSingleTrack(t, srv, libA)
	trackB1, _, _ := seedSingleTrack(t, srv, libB)
	trackB2, _, _ := seedSingleTrack(t, srv, libB)

	libATracks := map[string]bool{trackA1: true, trackA2: true}
	libBTracks := map[string]bool{trackB1: true, trackB2: true}

	// User A must only see tracks from libA.
	resA := callREST(t, srv, http.MethodGet, "getRandomSongs.view?"+testQS+"&apiKey="+keyA+"&size=50")
	if resA.Status != "ok" || resA.RandomSongs == nil {
		t.Fatalf("userA getRandomSongs: %+v", resA)
	}
	if len(resA.RandomSongs.Song) != 2 {
		t.Errorf("userA got %d random songs, want 2", len(resA.RandomSongs.Song))
	}
	for _, s := range resA.RandomSongs.Song {
		if !libATracks[s.ID] {
			t.Errorf("userA received unauthorized track %s (libB tracks: %v)", s.ID, libBTracks)
		}
	}

	// User A requesting libB explicitly via musicFolderId must receive 0 songs.
	resACross := callREST(t, srv, http.MethodGet, "getRandomSongs.view?"+testQS+"&apiKey="+keyA+"&size=50&musicFolderId="+strconv.Itoa(libB))
	if resACross.Status != "ok" || resACross.RandomSongs == nil {
		t.Fatalf("userA getRandomSongs(libB): %+v", resACross)
	}
	if len(resACross.RandomSongs.Song) != 0 {
		t.Errorf("userA requesting libB got %d songs, want 0", len(resACross.RandomSongs.Song))
	}

	// User B must only see tracks from libB.
	resB := callREST(t, srv, http.MethodGet, "getRandomSongs.view?"+testQS+"&apiKey="+keyB+"&size=50")
	if resB.Status != "ok" || resB.RandomSongs == nil {
		t.Fatalf("userB getRandomSongs: %+v", resB)
	}
	if len(resB.RandomSongs.Song) != 2 {
		t.Errorf("userB got %d random songs, want 2", len(resB.RandomSongs.Song))
	}
	for _, s := range resB.RandomSongs.Song {
		if !libBTracks[s.ID] {
			t.Errorf("userB received unauthorized track %s", s.ID)
		}
	}
}
