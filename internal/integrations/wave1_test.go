package integrations

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestListenBrainzRecCachingAndTimeout(t *testing.T) {
	var topCalls atomic.Int32
	var simCalls atomic.Int32
	var failFirst atomic.Bool
	failFirst.Store(true)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/1/popularity/top-recordings-for-artist/artist-mbid-1":
			topCalls.Add(1)
			if failFirst.Swap(false) {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[{"recording_mbid":"rec-1","recording_name":"Track One","total_listen_count":100}]`))
		case "/similar-recordings/json":
			simCalls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[{"recording_mbid":"rec-2","recording_name":"Track Two","artist_name":"Artist B","score":0.95}]`))
		case "/1/popularity/top-recordings-for-artist/slow-artist":
			time.Sleep(250 * time.Millisecond)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[]`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	client := NewListenBrainzClient(srv.URL)
	client.LabsBaseURL = srv.URL
	client.RecTimeout = 60 * time.Millisecond

	ctx := context.Background()

	// 1. Errors are NOT cached.
	if _, err := client.TopRecordingsForArtist(ctx, "artist-mbid-1"); err == nil {
		t.Fatalf("expected first call to fail with HTTP 500")
	}

	// 2. Successful call populates cache; subsequent calls hit cache without HTTP.
	recs1, err := client.TopRecordingsForArtist(ctx, "artist-mbid-1")
	if err != nil || len(recs1) != 1 || recs1[0].RecordingMBID != "rec-1" {
		t.Fatalf("TopRecordingsForArtist 2nd call = (%+v, %v)", recs1, err)
	}
	recs2, err := client.TopRecordingsForArtist(ctx, "artist-mbid-1")
	if err != nil || len(recs2) != 1 || recs2[0].RecordingMBID != "rec-1" {
		t.Fatalf("TopRecordingsForArtist cached call = (%+v, %v)", recs2, err)
	}
	if got := topCalls.Load(); got != 2 {
		t.Fatalf("top-recordings HTTP calls = %d, want 2 (1 error + 1 cached success)", got)
	}

	// 3. SimilarRecordings caches hits.
	sim1, err := client.SimilarRecordings(ctx, "rec-anchor")
	if err != nil || len(sim1) != 1 || sim1[0].RecordingMBID != "rec-2" {
		t.Fatalf("SimilarRecordings 1st call = (%+v, %v)", sim1, err)
	}
	sim2, err := client.SimilarRecordings(ctx, "rec-anchor")
	if err != nil || len(sim2) != 1 || sim2[0].RecordingMBID != "rec-2" {
		t.Fatalf("SimilarRecordings cached call = (%+v, %v)", sim2, err)
	}
	if got := simCalls.Load(); got != 1 {
		t.Fatalf("similar-recordings HTTP calls = %d, want 1", got)
	}

	// 4. Slow upstream times out promptly according to RecTimeout.
	start := time.Now()
	if _, err := client.TopRecordingsForArtist(ctx, "slow-artist"); err == nil {
		t.Fatalf("expected slow upstream to time out")
	}
	if elapsed := time.Since(start); elapsed > 200*time.Millisecond {
		t.Fatalf("slow upstream took %v, expected tight timeout near 60ms", elapsed)
	}
}
