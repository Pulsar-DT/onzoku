package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"go.senan.xyz/taglib"

	"github.com/pulsar-dt/onzoku/internal/scanner"
	"github.com/pulsar-dt/onzoku/internal/subsonic"
)

func TestExplicitTaggerAutoPassAndFallback(t *testing.T) {
	srv := newTestServer(t)
	ctx := context.Background()

	userID, adminKey, libID := seedLibraryUser(t, srv, "admin_exptagger", true)
	_, nonAdminKey, _ := seedLibraryUser(t, srv, "user_exptagger", false)
	lib, err := srv.store.Core.GetLibrary(ctx, libID)
	if err != nil || lib == nil {
		t.Fatalf("get library: %v", err)
	}

	// Track 1: matched by ISRC via Deezer -> explicit.
	t1Path := filepath.Join(lib.Path, "MixedAlbum", "01.flac")
	copyFixtureFLAC(t, t1Path, map[string][]string{
		"TITLE":       {"ISRC Explicit Song"},
		"ARTIST":      {"Kendrick Tester"},
		"ALBUM":       {"Mixed Album"},
		"ALBUMARTIST": {"Kendrick Tester"},
		"TRACKNUMBER": {"1/3"},
		"ISRC":        {"US-XYZ-24-00001"},
	})
	// Track 2: matched by Deezer search (after transient quota error retry) -> clean.
	t2Path := filepath.Join(lib.Path, "MixedAlbum", "02.flac")
	copyFixtureFLAC(t, t2Path, map[string][]string{
		"TITLE":       {"Gentle Ballad"},
		"ARTIST":      {"Kendrick Tester"},
		"ALBUM":       {"Mixed Album"},
		"ALBUMARTIST": {"Kendrick Tester"},
		"TRACKNUMBER": {"2/3"},
	})
	// Track 3: no match on Deezer, matched by iTunes fallback (after 429 retry) -> explicit.
	t3Path := filepath.Join(lib.Path, "iTunesAlbum", "01.flac")
	copyFixtureFLAC(t, t3Path, map[string][]string{
		"TITLE":       {"Only On Apple"},
		"ARTIST":      {"Indie Artist"},
		"ALBUM":       {"iTunes Album"},
		"ALBUMARTIST": {"Indie Artist"},
		"TRACKNUMBER": {"1/1"},
	})
	// Track 4: completely unknown track -> notFound.
	t4Path := filepath.Join(lib.Path, "UnknownAlbum", "01.flac")
	copyFixtureFLAC(t, t4Path, map[string][]string{
		"TITLE":       {"Totally Unreleased Demo"},
		"ARTIST":      {"Bedroom Band"},
		"ALBUM":       {"Unknown Album"},
		"ALBUMARTIST": {"Bedroom Band"},
		"TRACKNUMBER": {"1/1"},
	})

	pf1, err := srv.scanner.IngestOne(ctx, t1Path, libID)
	if err != nil {
		t.Fatalf("ingest t1: %v", err)
	}
	pf2, err := srv.scanner.IngestOne(ctx, t2Path, libID)
	if err != nil {
		t.Fatalf("ingest t2: %v", err)
	}
	pf3, err := srv.scanner.IngestOne(ctx, t3Path, libID)
	if err != nil {
		t.Fatalf("ingest t3: %v", err)
	}
	pf4, err := srv.scanner.IngestOne(ctx, t4Path, libID)
	if err != nil {
		t.Fatalf("ingest t4: %v", err)
	}

	var deezerQuotaHits atomic.Int32
	deezerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasPrefix(r.URL.Path, "/track/isrc:") {
			isrc := strings.TrimPrefix(r.URL.Path, "/track/isrc:")
			if isrc == "USXYZ2400001" {
				_, _ = w.Write([]byte(`{"id":101,"title":"ISRC Explicit Song","duration":200,"explicit_lyrics":true,"explicit_content_lyrics":1,"artist":{"name":"Kendrick Tester"}}`))
				return
			}
			_, _ = w.Write([]byte(`{"error":{"type":"DataException","message":"no data","code":800}}`))
			return
		}
		if r.URL.Path == "/search/track" {
			q := strings.ToLower(r.URL.Query().Get("q"))
			if strings.Contains(q, "gentle ballad") {
				// Simulate Deezer HTTP 200 quota error once to verify retry/backoff.
				if deezerQuotaHits.Add(1) == 1 {
					_, _ = w.Write([]byte(`{"error":{"type":"Exception","message":"Quota limit exceeded","code":4}}`))
					return
				}
				_, _ = w.Write([]byte(`{"data":[{"id":102,"title":"Gentle Ballad","title_short":"Gentle Ballad","duration":` + strconv.Itoa(int(pf2.Track.Duration+0.5)) + `,"explicit_lyrics":false,"explicit_content_lyrics":0,"artist":{"name":"Kendrick Tester"},"album":{"title":"Mixed Album"}}]}`))
				return
			}
			_, _ = w.Write([]byte(`{"data":[]}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer deezerSrv.Close()

	var itunes429Hits atomic.Int32
	itunesSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		term := strings.ToLower(r.URL.Query().Get("term"))
		if strings.Contains(term, "only on apple") {
			if itunes429Hits.Add(1) == 1 {
				w.WriteHeader(http.StatusTooManyRequests)
				return
			}
			_, _ = w.Write([]byte(`{"resultCount":1,"results":[{"trackName":"Only On Apple","artistName":"Indie Artist","collectionName":"iTunes Album","trackTimeMillis":` + strconv.Itoa(int(pf3.Track.Duration*1000)) + `,"trackExplicitness":"explicit"}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"resultCount":0,"results":[]}`))
	}))
	defer itunesSrv.Close()

	mgr := srv.ensureExplicitTagger()
	mgr.deezerBaseURL = deezerSrv.URL
	mgr.itunesBaseURL = itunesSrv.URL
	mgr.retryBaseWait = 5 * time.Millisecond

	// Non-admin must be denied with Subsonic ErrForbidden.
	wForbidden := callOnzokuJSON(t, srv, http.MethodPost, "/rest/onzoku/explicit/tagger", nonAdminKey, map[string]any{
		"action": "start",
	})
	env := decodeSubsonic(t, wForbidden.Body.Bytes())
	if env.Status != "failed" || env.Error == nil || env.Error.Code != subsonic.ErrForbidden {
		t.Fatalf("non-admin POST explicit tagger = %+v, want ErrForbidden", env)
	}

	// Admin starts explicit tagger pass scoped to libID with writeTags=true.
	wStart := callOnzokuJSON(t, srv, http.MethodPost, "/rest/onzoku/explicit/tagger", adminKey, map[string]any{
		"action":    "start",
		"libraryId": libID,
		"writeTags": true,
		"delayMs":   0,
	})
	if wStart.Code != http.StatusOK {
		t.Fatalf("POST explicit tagger start code = %d body = %s", wStart.Code, wStart.Body.String())
	}

	// Poll status until finished.
	var finalStatus explicitTaggerStatus
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		wSt := callOnzokuJSON(t, srv, http.MethodGet, "/rest/onzoku/explicit/status?libraryId="+strconv.Itoa(libID), adminKey, nil)
		if wSt.Code != http.StatusOK {
			t.Fatalf("GET explicit status code = %d body = %s", wSt.Code, wSt.Body.String())
		}
		var resp struct {
			Status explicitTaggerStatus `json:"status"`
		}
		if err := json.Unmarshal(wSt.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode status: %v", err)
		}
		finalStatus = resp.Status
		if !finalStatus.Running {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	if finalStatus.Running {
		t.Fatalf("explicit tagger did not finish in time: %+v", finalStatus)
	}
	if finalStatus.Total != 4 || finalStatus.Processed != 4 {
		t.Fatalf("unexpected total/processed: %+v", finalStatus)
	}
	if finalStatus.TaggedExplicit != 2 || finalStatus.TaggedClean != 1 || finalStatus.NotFound != 1 || finalStatus.Failed != 0 {
		t.Fatalf("unexpected tallies: %+v", finalStatus)
	}
	if finalStatus.ExplicitTracks != 2 || finalStatus.CleanTracks != 1 || finalStatus.UntaggedTracks != 1 {
		t.Fatalf("unexpected library stats: %+v", finalStatus)
	}
	if deezerQuotaHits.Load() < 2 {
		t.Fatalf("expected Deezer quota retry to happen, hits=%d", deezerQuotaHits.Load())
	}
	if itunes429Hits.Load() < 2 {
		t.Fatalf("expected iTunes 429 retry to happen, hits=%d", itunes429Hits.Load())
	}

	// Verify DB track statuses.
	checkTrack := func(id, want string) {
		t.Helper()
		tr, err := srv.store.Tracks.GetTrack(ctx, userID, id)
		if err != nil || tr == nil {
			t.Fatalf("get track %s: %v", id, err)
		}
		if tr.ExplicitStatus != want {
			t.Errorf("track %s explicitStatus = %q, want %q", id, tr.ExplicitStatus, want)
		}
	}
	checkTrack(pf1.Track.ID, "explicit")
	checkTrack(pf2.Track.ID, "clean")
	checkTrack(pf3.Track.ID, "explicit")
	checkTrack(pf4.Track.ID, "")

	// Verify file tags written on disk.
	if tags, err := taglib.ReadTags(t1Path); err != nil || scanner.ParseExplicitFromTags(tags) != "explicit" {
		t.Fatalf("t1 disk tags explicit = %q err=%v", scanner.ParseExplicitFromTags(tags), err)
	}
	if tags, err := taglib.ReadTags(t2Path); err != nil || scanner.ParseExplicitFromTags(tags) != "clean" {
		t.Fatalf("t2 disk tags explicit = %q err=%v", scanner.ParseExplicitFromTags(tags), err)
	}
	if tags, err := taglib.ReadTags(t3Path); err != nil || scanner.ParseExplicitFromTags(tags) != "explicit" {
		t.Fatalf("t3 disk tags explicit = %q err=%v", scanner.ParseExplicitFromTags(tags), err)
	}

	// Verify album rollups: MixedAlbum has 1 explicit + 1 clean -> album must be "explicit".
	mixedAl, err := srv.store.Albums.GetAlbum(ctx, userID, pf1.Album.ID)
	if err != nil || mixedAl == nil {
		t.Fatalf("get mixed album: %v", err)
	}
	if mixedAl.ExplicitStatus != "explicit" {
		t.Fatalf("MixedAlbum explicitStatus = %q, want explicit", mixedAl.ExplicitStatus)
	}
	itunesAl, err := srv.store.Albums.GetAlbum(ctx, userID, pf3.Album.ID)
	if err != nil || itunesAl == nil {
		t.Fatalf("get itunes album: %v", err)
	}
	if itunesAl.ExplicitStatus != "explicit" {
		t.Fatalf("iTunesAlbum explicitStatus = %q, want explicit", itunesAl.ExplicitStatus)
	}

	// Second pass with force=false should only scan the 1 remaining untagged track (pf4).
	wSecond := callOnzokuJSON(t, srv, http.MethodPost, "/rest/onzoku/explicit/tagger", adminKey, map[string]any{
		"action":    "start",
		"libraryId": libID,
		"force":     false,
		"delayMs":   0,
	})
	if wSecond.Code != http.StatusOK {
		t.Fatalf("second start code = %d body = %s", wSecond.Code, wSecond.Body.String())
	}
	var secondResp struct {
		Status explicitTaggerStatus `json:"status"`
	}
	_ = json.Unmarshal(wSecond.Body.Bytes(), &secondResp)
	if secondResp.Status.Total != 1 {
		t.Fatalf("second pass with force=false total = %d, want 1", secondResp.Status.Total)
	}
	mgr.Stop()

	// List untagged tracks endpoint should return pf4 (the 1 unmatched track).
	wList := callOnzokuJSON(t, srv, http.MethodGet, fmt.Sprintf("/rest/onzoku/explicit/tracks?status=untagged&libraryId=%d", libID), adminKey, nil)
	if wList.Code != http.StatusOK {
		t.Fatalf("list untagged code = %d body = %s", wList.Code, wList.Body.String())
	}
	var listResp struct {
		Filter string                    `json:"filter"`
		Total  int                       `json:"total"`
		Tracks []explicitTaggerTrackItem `json:"tracks"`
	}
	if err := json.Unmarshal(wList.Body.Bytes(), &listResp); err != nil {
		t.Fatalf("decode list untagged: %v", err)
	}
	if listResp.Filter != "untagged" || listResp.Total != 1 || len(listResp.Tracks) != 1 || listResp.Tracks[0].Title != "Totally Unreleased Demo" {
		t.Fatalf("list untagged = %+v, want 1 track Totally Unreleased Demo", listResp)
	}
	untaggedID := listResp.Tracks[0].ID

	// Manually set untagged track as explicit via /rest/onzoku/explicit/set.
	wSet := callOnzokuJSON(t, srv, http.MethodPost, "/rest/onzoku/explicit/set", adminKey, map[string]any{
		"trackId":        untaggedID,
		"explicitStatus": "explicit",
		"writeTags":      false,
		"libraryId":      libID,
	})
	if wSet.Code != http.StatusOK {
		t.Fatalf("manual set code = %d body = %s", wSet.Code, wSet.Body.String())
	}
	var setResp struct {
		OK             bool                 `json:"ok"`
		TrackID        string               `json:"trackId"`
		ExplicitStatus string               `json:"explicitStatus"`
		Status         explicitTaggerStatus `json:"status"`
	}
	if err := json.Unmarshal(wSet.Body.Bytes(), &setResp); err != nil {
		t.Fatalf("decode manual set: %v", err)
	}
	if !setResp.OK || setResp.TrackID != untaggedID || setResp.ExplicitStatus != "explicit" || setResp.Status.UntaggedTracks != 0 {
		t.Fatalf("manual set resp = %+v, want ok with 0 untagged", setResp)
	}
}
