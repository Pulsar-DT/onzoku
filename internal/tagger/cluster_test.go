package tagger

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"go.senan.xyz/taglib"
)

func copyFixtureWithTags(t *testing.T, dst string, tags map[string][]string) string {
	t.Helper()
	fixture := filepath.Join("..", "..", "test", "data", "fixtures", "album1", "track-a.flac")
	raw, err := os.ReadFile(fixture)
	if err != nil {
		t.Fatalf("read audio fixture %s: %v", fixture, err)
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	if tags != nil {
		if err := taglib.WriteTags(dst, tags, taglib.Clear); err != nil {
			t.Fatalf("taglib.WriteTags(%s): %v", dst, err)
		}
	} else {
		// Explicitly clear tags so fixture metadata does not bleed through.
		if err := taglib.WriteTags(dst, map[string][]string{}, taglib.Clear); err != nil {
			t.Fatalf("taglib.WriteTags clear(%s): %v", dst, err)
		}
	}
	return dst
}

func TestClusterFilesLooseMixedSingles(t *testing.T) {
	uploadsDir := filepath.Join(t.TempDir(), "uploads")
	if err := os.MkdirAll(uploadsDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// Real-world user batch:
	// 1. Tagged single with romanized tags & album empty (or single title)
	f1 := copyFixtureWithTags(t, filepath.Join(uploadsDir, "Tokyo Manaka - Poor Poor.flac"), map[string][]string{
		"TITLE":  {"Poor Poor"},
		"ARTIST": {"Tokyo Manaka"},
	})
	// 2. Untagged .wav file
	f2 := filepath.Join(uploadsDir, "なきそ - い咒り.wav")
	if err := os.WriteFile(f2, []byte("RIFF0000WAVE"), 0o644); err != nil {
		t.Fatal(err)
	}
	// 3. Untagged yt-dlp .flac file
	f3 := copyFixtureWithTags(t, filepath.Join(uploadsDir, "虚無さん ⧸ ¿？ feat.flower.flac"), nil)

	clusters := ClusterFilesWithRoot(uploadsDir, []string{f1, f2, f3})
	if len(clusters) != 3 {
		t.Fatalf("expected 3 separate singleton clusters, got %d: %+v", len(clusters), clusters)
	}
	for i, c := range clusters {
		if !c.IsSingleton || len(c.Files) != 1 {
			t.Fatalf("cluster[%d] = %+v, want singleton with 1 file", i, c)
		}
	}

	// Also verify ClusterFiles (without explicit rootDir) splits them into 3 singletons.
	clustersNoRoot := ClusterFiles([]string{f1, f2, f3})
	if len(clustersNoRoot) != 3 {
		t.Fatalf("ClusterFiles without rootDir expected 3 singletons, got %d: %+v", len(clustersNoRoot), clustersNoRoot)
	}
}

func TestClusterFilesFullAlbumSharedTags(t *testing.T) {
	root := t.TempDir()
	albumDir := filepath.Join(root, "Daft Punk", "Discovery")

	f1 := copyFixtureWithTags(t, filepath.Join(albumDir, "01 - One More Time.flac"), map[string][]string{
		"TITLE":       {"One More Time"},
		"ARTIST":      {"Daft Punk feat. Romanthony"},
		"ALBUM":       {"Discovery"},
		"ALBUMARTIST": {"Daft Punk"},
		"TRACKNUMBER": {"1/14"},
	})
	f2 := copyFixtureWithTags(t, filepath.Join(albumDir, "02 - Aerodynamic.flac"), map[string][]string{
		"TITLE":       {"Aerodynamic"},
		"ARTIST":      {"Daft Punk"},
		"ALBUM":       {"Discovery"},
		"ALBUMARTIST": {"Daft Punk"},
		"TRACKNUMBER": {"2/14"},
	})
	f3 := copyFixtureWithTags(t, filepath.Join(albumDir, "03 - Digital Love.flac"), map[string][]string{
		"TITLE":       {"Digital Love"},
		"ARTIST":      {"Daft Punk"},
		"ALBUM":       {"Discovery"},
		"ALBUMARTIST": {"Daft Punk"},
		"TRACKNUMBER": {"3/14"},
	})

	clusters := ClusterFilesWithRoot(root, []string{f3, f1, f2})
	if len(clusters) != 1 {
		t.Fatalf("expected 1 album cluster, got %d: %+v", len(clusters), clusters)
	}
	if clusters[0].IsSingleton {
		t.Fatalf("expected album cluster (IsSingleton=false), got %+v", clusters[0])
	}
	if len(clusters[0].Files) != 3 {
		t.Fatalf("expected 3 files in album cluster, got %d", len(clusters[0].Files))
	}
	// Files inside album cluster should be ordered by track number.
	if clusters[0].Files[0] != f1 || clusters[0].Files[1] != f2 || clusters[0].Files[2] != f3 {
		t.Fatalf("expected track-sorted order [f1, f2, f3], got %v", clusters[0].Files)
	}
}

func TestClusterFilesMixedBatchTwoAlbumsAndTwoSingles(t *testing.T) {
	root := t.TempDir()

	// Album 1 (2 tracks)
	a1 := copyFixtureWithTags(t, filepath.Join(root, "a1.flac"), map[string][]string{
		"TITLE":       {"One More Time"},
		"ARTIST":      {"Daft Punk"},
		"ALBUM":       {"Discovery"},
		"TRACKNUMBER": {"1"},
	})
	a2 := copyFixtureWithTags(t, filepath.Join(root, "a2.flac"), map[string][]string{
		"TITLE":       {"Aerodynamic"},
		"ARTIST":      {"Daft Punk"},
		"ALBUM":       {"Discovery"},
		"TRACKNUMBER": {"2"},
	})

	// Album 2 (2 tracks, Various Artists compilation)
	b1 := copyFixtureWithTags(t, filepath.Join(root, "b1.flac"), map[string][]string{
		"TITLE":       {"Track Alpha"},
		"ARTIST":      {"Artist Alpha"},
		"ALBUM":       {"Summer Hits 2025"},
		"ALBUMARTIST": {"Various Artists"},
		"COMPILATION": {"1"},
		"TRACKNUMBER": {"1"},
	})
	b2 := copyFixtureWithTags(t, filepath.Join(root, "b2.flac"), map[string][]string{
		"TITLE":       {"Track Beta"},
		"ARTIST":      {"Artist Beta"},
		"ALBUM":       {"Summer Hits 2025"},
		"ALBUMARTIST": {"Various Artists"},
		"COMPILATION": {"1"},
		"TRACKNUMBER": {"2"},
	})

	// Loose singles (2 files: one untagged, one self-titled single with same title==album from different artist)
	s1 := copyFixtureWithTags(t, filepath.Join(root, "Loose Track One.flac"), nil)
	s2 := copyFixtureWithTags(t, filepath.Join(root, "Loose Track Two.flac"), map[string][]string{
		"TITLE":  {"Solitude"},
		"ARTIST": {"Solo Artist"},
		"ALBUM":  {"Solitude"},
	})

	clusters := ClusterFilesWithRoot(root, []string{a1, s1, b1, a2, s2, b2})
	if len(clusters) != 4 {
		t.Fatalf("expected 4 clusters (2 albums + 2 singletons), got %d: %+v", len(clusters), clusters)
	}

	albumCount := 0
	singletonCount := 0
	for _, c := range clusters {
		if c.IsSingleton {
			singletonCount++
			if len(c.Files) != 1 {
				t.Fatalf("singleton cluster has %d files: %+v", len(c.Files), c)
			}
		} else {
			albumCount++
			if len(c.Files) != 2 {
				t.Fatalf("album cluster has %d files, want 2: %+v", len(c.Files), c)
			}
		}
	}
	if albumCount != 2 || singletonCount != 2 {
		t.Fatalf("got %d albums and %d singletons, want 2 and 2", albumCount, singletonCount)
	}
}

func TestClusterFilesSameMBReleaseID(t *testing.T) {
	root := t.TempDir()
	mbRel := "37d286c4-f471-4132-9b1f-ce8681b703b3"

	f1 := copyFixtureWithTags(t, filepath.Join(root, "Disc 1", "01.flac"), map[string][]string{
		"TITLE":               {"Intro"},
		"ARTIST":              {"Artist One"},
		"MUSICBRAINZ_ALBUMID": {mbRel},
		"TRACKNUMBER":         {"1"},
		"DISCNUMBER":          {"1"},
	})
	f2 := copyFixtureWithTags(t, filepath.Join(root, "Disc 2", "01.flac"), map[string][]string{
		"TITLE":               {"Outro"},
		"ARTIST":              {"Artist Two"},
		"MUSICBRAINZ_ALBUMID": {mbRel},
		"TRACKNUMBER":         {"1"},
		"DISCNUMBER":          {"2"},
	})

	clusters := ClusterFilesWithRoot(root, []string{f2, f1})
	if len(clusters) != 1 {
		t.Fatalf("expected 1 cluster grouped by MUSICBRAINZ_ALBUMID, got %d: %+v", len(clusters), clusters)
	}
	if clusters[0].IsSingleton || clusters[0].MBReleaseID != mbRel {
		t.Fatalf("unexpected cluster: %+v", clusters[0])
	}
	if clusters[0].Files[0] != f1 || clusters[0].Files[1] != f2 {
		t.Fatalf("expected disc-ordered files [f1, f2], got %v", clusters[0].Files)
	}
}

func TestClusterFilesUntaggedSubdirHeuristics(t *testing.T) {
	root := t.TempDir()

	// 1. Dedicated album subdir with clear sequential numbering and no conflicting artist prefixes -> 1 album cluster
	albDir := filepath.Join(root, "Secret Tape")
	t1 := copyFixtureWithTags(t, filepath.Join(albDir, "01 - Opening.flac"), nil)
	t2 := copyFixtureWithTags(t, filepath.Join(albDir, "02 - Interlude.flac"), nil)
	t3 := copyFixtureWithTags(t, filepath.Join(albDir, "03 - Finale.flac"), nil)

	cAlbum := ClusterFilesWithRoot(root, []string{t1, t2, t3})
	if len(cAlbum) != 1 || cAlbum[0].IsSingleton || len(cAlbum[0].Files) != 3 {
		t.Fatalf("expected sequential untagged subdir to cluster into 1 album, got %+v", cAlbum)
	}

	// 2. Dedicated subdir with conflicting artist prefixes -> split into singletons
	conflictDir := filepath.Join(root, "Random Folder")
	c1 := copyFixtureWithTags(t, filepath.Join(conflictDir, "01 - Artist A - Song 1.flac"), nil)
	c2 := copyFixtureWithTags(t, filepath.Join(conflictDir, "02 - Artist B - Song 2.flac"), nil)

	cConflict := ClusterFilesWithRoot(root, []string{c1, c2})
	if len(cConflict) != 2 || !cConflict[0].IsSingleton || !cConflict[1].IsSingleton {
		t.Fatalf("expected conflicting artist prefixes to stay singletons, got %+v", cConflict)
	}

	// 3. Same-named self-titled singles (title == album) from different artists -> separate singletons
	sDir := filepath.Join(root, "Love")
	s1 := copyFixtureWithTags(t, filepath.Join(sDir, "a.flac"), map[string][]string{
		"TITLE":  {"Love"},
		"ALBUM":  {"Love"},
		"ARTIST": {"Artist A"},
	})
	s2 := copyFixtureWithTags(t, filepath.Join(sDir, "b.flac"), map[string][]string{
		"TITLE":  {"Love"},
		"ALBUM":  {"Love"},
		"ARTIST": {"Artist B"},
	})
	cSingles := ClusterFilesWithRoot(root, []string{s1, s2})
	if len(cSingles) != 2 || !cSingles[0].IsSingleton || !cSingles[1].IsSingleton {
		t.Fatalf("expected self-titled singles from different artists to stay singletons, got %+v", cSingles)
	}
}

func TestEnqueueUploadClusteredAndReidentifySplitSingles(t *testing.T) {
	dir := t.TempDir()
	m := NewManager(dir, discardLogger(), nil)
	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.ReviewAll = true
	if _, err := m.UpdateConfig(cfg); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(m.VenvPython()), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(m.VenvPython(), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var identifiedBatches [][]string
	m.SetRunner(&fakeRunner{
		fn: func(_ context.Context, _ string, args []string, stdin []byte) ([]byte, []byte, error) {
			if len(args) >= 1 && args[0] == "-c" {
				return []byte("2.15.0\n"), nil, nil
			}
			if len(args) >= 2 && args[1] == "identify" {
				var in identifyInput
				_ = json.Unmarshal(stdin, &in)
				mu.Lock()
				identifiedBatches = append(identifiedBatches, append([]string(nil), in.Files...))
				mu.Unlock()
				out := identifyOutput{
					CurrentTags: make([]TrackTags, 0, len(in.Files)),
					Candidates: []Candidate{{
						ID:         "cand-1",
						Album:      "Matched",
						Artist:     "Artist",
						Confidence: 95.0,
					}},
				}
				for _, f := range in.Files {
					out.CurrentTags = append(out.CurrentTags, TrackTags{Path: f, Filename: filepath.Base(f)})
				}
				b, _ := json.Marshal(out)
				return b, nil, nil
			}
			return []byte(`{"appliedPaths":[],"moved":[]}`), nil, nil
		},
	})

	uploadRoot := filepath.Join(t.TempDir(), "uploads")
	f1 := copyFixtureWithTags(t, filepath.Join(uploadRoot, "Tokyo Manaka - Poor Poor.flac"), nil)
	f2 := copyFixtureWithTags(t, filepath.Join(uploadRoot, "なきそ - い咒り.flac"), nil)
	f3 := copyFixtureWithTags(t, filepath.Join(uploadRoot, "虚無さん ⧸ ¿？ feat.flower.flac"), nil)

	// 1. EnqueueUploadClustered should create 3 separate singleton QueueItems.
	items, err := m.EnqueueUploadClustered(context.Background(), 1, uploadRoot, []string{f1, f2, f3})
	if err != nil {
		t.Fatalf("EnqueueUploadClustered: %v", err)
	}
	m.Wait()

	if len(items) != 3 {
		t.Fatalf("expected 3 clustered queue items, got %d", len(items))
	}
	mu.Lock()
	if len(identifiedBatches) != 3 {
		mu.Unlock()
		t.Fatalf("expected 3 separate identify invocations, got %d: %v", len(identifiedBatches), identifiedBatches)
	}
	for i, batch := range identifiedBatches {
		if len(batch) != 1 {
			mu.Unlock()
			t.Fatalf("identify batch[%d] has %d files, want 1 singleton", i, len(batch))
		}
	}
	identifiedBatches = nil
	mu.Unlock()

	// 2. Test Reidentify with splitSingles=true on a multi-file queue item.
	multiItem, err := m.EnqueueUpload(context.Background(), 1, uploadRoot, []string{f1, f2})
	if err != nil {
		t.Fatalf("EnqueueUpload multi: %v", err)
	}
	m.Wait()

	mu.Lock()
	identifiedBatches = nil
	mu.Unlock()

	splitItems, err := m.Reidentify(context.Background(), multiItem.ID, true)
	if err != nil {
		t.Fatalf("Reidentify(splitSingles=true): %v", err)
	}
	m.Wait()

	if len(splitItems) != 2 {
		t.Fatalf("expected 2 split singleton items, got %d", len(splitItems))
	}
	if _, exists := m.GetQueueItem(multiItem.ID); exists {
		t.Fatalf("original multi-file item %q should be replaced after splitSingles", multiItem.ID)
	}
	for i, si := range splitItems {
		got, ok := m.GetQueueItem(si.ID)
		if !ok || got.Status != QueueStatusPendingReview || len(got.Files) != 1 {
			t.Fatalf("split item[%d] unexpected: %+v (ok=%v)", i, got, ok)
		}
	}

	// 3. Test Reidentify in-place (splitSingles=false) on one of the split items.
	reidItems, err := m.Reidentify(context.Background(), splitItems[0].ID, false)
	if err != nil {
		t.Fatalf("Reidentify(splitSingles=false): %v", err)
	}
	m.Wait()

	if len(reidItems) != 1 || reidItems[0].ID != splitItems[0].ID {
		t.Fatalf("in-place reidentify unexpected: %+v", reidItems)
	}
	got, ok := m.GetQueueItem(splitItems[0].ID)
	if !ok || got.Status != QueueStatusPendingReview {
		t.Fatalf("expected pending_review after in-place reidentify, got %+v", got)
	}
}

func TestSearchCandidatesAndAttachCandidate(t *testing.T) {
	dir := t.TempDir()
	m := NewManager(dir, discardLogger(), nil)
	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.ReviewAll = true
	if _, err := m.UpdateConfig(cfg); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(m.VenvPython()), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(m.VenvPython(), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	const relID = "37d286c4-f471-4132-9b1f-ce8681b703b3"
	const recID = "a6b8cb22-1111-2222-3333-444444444444"

	var mu sync.Mutex
	var searchCalls []searchInput
	m.SetRunner(&fakeRunner{
		fn: func(_ context.Context, _ string, args []string, stdin []byte) ([]byte, []byte, error) {
			if len(args) >= 1 && args[0] == "-c" {
				return []byte("2.15.0\n"), nil, nil
			}
			if len(args) >= 2 && args[1] == "identify" {
				var in identifyInput
				_ = json.Unmarshal(stdin, &in)
				out := identifyOutput{
					CurrentTags: []TrackTags{{Path: in.Files[0], Filename: filepath.Base(in.Files[0]), Title: "Old Title"}},
					Candidates: []Candidate{{
						ID:         "auto-cand-1",
						Album:      "Auto Album",
						Artist:     "Auto Artist",
						Confidence: 42.0,
					}},
				}
				b, _ := json.Marshal(out)
				return b, nil, nil
			}
			if len(args) >= 2 && args[1] == "search" {
				var in searchInput
				_ = json.Unmarshal(stdin, &in)
				mu.Lock()
				searchCalls = append(searchCalls, in)
				mu.Unlock()
				if in.ReleaseID != "" || in.RecordingID != "" {
					id := in.ReleaseID
					if id == "" {
						id = relID
					}
					out := searchOutput{
						Candidates: []Candidate{{
							ID:         id,
							DataSource: "MusicBrainz (ID)",
							Album:      "Discovery",
							Artist:     "Daft Punk",
							Year:       2001,
							TrackCount: 1,
							Confidence: 97.5,
							Distance:   0.025,
							Tracks: []TrackMatch{{
								SourcePath: in.Files[0],
								Before:     TrackTags{Path: in.Files[0], Title: "Old Title"},
								After:      TrackTags{Path: in.Files[0], Title: "One More Time", Artist: "Daft Punk", Album: "Discovery", MBReleaseID: id, MBRecordingID: recID},
								DestPath:   "Daft Punk/One More Time.flac",
								Distance:   0.025,
							}},
						}},
					}
					b, _ := json.Marshal(out)
					return b, nil, nil
				}
				out := searchOutput{
					Candidates: []Candidate{{
						ID:         relID,
						DataSource: "MusicBrainz",
						Album:      "Discovery",
						Artist:     "Daft Punk",
						Year:       2001,
						TrackCount: 14,
						Confidence: 92.0,
						Distance:   0.08,
					}},
				}
				b, _ := json.Marshal(out)
				return b, nil, nil
			}
			return []byte(`{"appliedPaths":[],"moved":[]}`), nil, nil
		},
	})

	uploadRoot := t.TempDir()
	f1 := filepath.Join(uploadRoot, "track1.flac")
	if err := os.WriteFile(f1, []byte("fake"), 0o644); err != nil {
		t.Fatal(err)
	}

	item, err := m.EnqueueUpload(context.Background(), 1, uploadRoot, []string{f1})
	if err != nil {
		t.Fatalf("EnqueueUpload: %v", err)
	}
	m.Wait()

	// 1. SearchCandidates queries helper.py without mutating queue state.
	results, err := m.SearchCandidates(context.Background(), SearchRequest{
		QueueID: item.ID,
		Artist:  "Daft Punk",
		Album:   "Discovery",
		Limit:   10,
	})
	if err != nil {
		t.Fatalf("SearchCandidates: %v", err)
	}
	if len(results) != 1 || results[0].ID != relID {
		t.Fatalf("unexpected search results: %+v", results)
	}
	snap, ok := m.GetQueueItem(item.ID)
	if !ok || len(snap.Candidates) != 1 || snap.Candidates[0].ID != "auto-cand-1" {
		t.Fatalf("SearchCandidates must not mutate queue item, got %+v", snap)
	}

	// 2. AttachCandidate with summary candidate (len(Tracks) == 0) resolves via helper.py search and prepends at index 0.
	updated, attached, err := m.AttachCandidate(context.Background(), AttachCandidateRequest{
		QueueID:   item.ID,
		Candidate: &results[0],
	})
	if err != nil {
		t.Fatalf("AttachCandidate summary: %v", err)
	}
	if attached == nil || attached.ID != relID || len(attached.Tracks) != 1 {
		t.Fatalf("expected resolved candidate with 1 track, got %+v", attached)
	}
	if updated.SelectedCandidateID != relID || len(updated.Candidates) != 2 || updated.Candidates[0].ID != relID {
		t.Fatalf("expected attached candidate prepended and selected, got %+v", updated)
	}

	// 3. AttachCandidate with pre-populated Tracks attaches directly (no extra helper search call) and recovers error status.
	m.setQueueError(item.ID, os.ErrNotExist)
	mu.Lock()
	callsBefore := len(searchCalls)
	mu.Unlock()

	directCand := &Candidate{
		ID:         relID,
		DataSource: "MusicBrainz",
		Album:      "Discovery (Remastered)",
		Artist:     "Daft Punk",
		Confidence: 99.0,
		Tracks: []TrackMatch{{
			SourcePath: f1,
			After:      TrackTags{Path: f1, Title: "One More Time", Artist: "Daft Punk"},
		}},
	}
	updated2, attached2, err := m.AttachCandidate(context.Background(), AttachCandidateRequest{
		QueueID:   item.ID,
		Candidate: directCand,
	})
	if err != nil {
		t.Fatalf("AttachCandidate direct: %v", err)
	}
	mu.Lock()
	callsAfter := len(searchCalls)
	mu.Unlock()
	if callsAfter != callsBefore {
		t.Fatalf("direct candidate with tracks should not invoke helper.py search (calls %d -> %d)", callsBefore, callsAfter)
	}
	if updated2.Status != QueueStatusPendingReview || updated2.Error != "" {
		t.Fatalf("expected error status cleared to pending_review, got status=%q err=%q", updated2.Status, updated2.Error)
	}
	// Existing candidate with same ID is replaced in-place at index 0 (no duplicate).
	if len(updated2.Candidates) != 2 || updated2.Candidates[0].Album != "Discovery (Remastered)" || attached2.Album != "Discovery (Remastered)" {
		t.Fatalf("expected updated candidate at index 0 without duplicates, got %+v", updated2.Candidates)
	}

	// 4. AttachCandidate by RecordingID invokes helper.py search with recordingId.
	_, _, err = m.AttachCandidate(context.Background(), AttachCandidateRequest{
		QueueID:     item.ID,
		RecordingID: recID,
	})
	if err != nil {
		t.Fatalf("AttachCandidate recordingId: %v", err)
	}
	mu.Lock()
	lastCall := searchCalls[len(searchCalls)-1]
	mu.Unlock()
	if lastCall.RecordingID != recID {
		t.Fatalf("expected helper search call with recordingId=%q, got %+v", recID, lastCall)
	}

	// 5. Validation errors.
	if _, err := m.SearchCandidates(context.Background(), SearchRequest{QueueID: ""}); err == nil {
		t.Fatalf("expected error for missing queueId")
	}
	if _, err := m.SearchCandidates(context.Background(), SearchRequest{QueueID: item.ID}); err == nil {
		t.Fatalf("expected error for empty search query")
	}
	if _, _, err := m.AttachCandidate(context.Background(), AttachCandidateRequest{QueueID: "missing", ReleaseID: relID}); err == nil {
		t.Fatalf("expected error for unknown queue item")
	}
}

func TestClusterUntaggedMultiDiscFoldersWithSubtitles(t *testing.T) {
	uploadsDir := filepath.Join(t.TempDir(), "uploads")
	albumRoot := filepath.Join(uploadsDir, "Greatest Double Album")

	d1t1 := copyFixtureWithTags(t, filepath.Join(albumRoot, "CD1", "01 - Opening.flac"), nil)
	d1t2 := copyFixtureWithTags(t, filepath.Join(albumRoot, "CD1", "02 - Second.flac"), nil)
	d2t1 := copyFixtureWithTags(t, filepath.Join(albumRoot, "Disc 02 - Bonus", "01 - Bonus Track.flac"), nil)
	d2t2 := copyFixtureWithTags(t, filepath.Join(albumRoot, "Disc 02 - Bonus", "02 - Encore.flac"), nil)
	d3t1 := copyFixtureWithTags(t, filepath.Join(albumRoot, "CD 03 (Live)", "01 - Live Finale.flac"), nil)

	clusters := ClusterFilesWithRoot(uploadsDir, []string{d2t2, d3t1, d1t2, d2t1, d1t1})
	if len(clusters) != 1 {
		t.Fatalf("expected 1 multi-disc album cluster, got %d: %+v", len(clusters), clusters)
	}
	cl := clusters[0]
	if cl.IsSingleton {
		t.Fatalf("expected multi-disc cluster not to be singleton")
	}
	wantOrder := []string{d1t1, d1t2, d2t1, d2t2, d3t1}
	if len(cl.Files) != len(wantOrder) {
		t.Fatalf("got %d files, want %d", len(cl.Files), len(wantOrder))
	}
	for i, want := range wantOrder {
		if cl.Files[i] != want {
			t.Fatalf("file[%d] = %q, want %q", i, cl.Files[i], want)
		}
	}

	// Verify parseClusterDiscFolder edge cases.
	for _, tc := range []struct {
		name     string
		wantDisc int
		wantOK   bool
	}{
		{"CD1", 1, true},
		{"CD 02", 2, true},
		{"Disc 03 - Bonus", 3, true},
		{"CD 02 (Live)", 2, true},
		{"Disk_4: Extras", 4, true},
		{"CD0", 0, false},
		{"CD 2024", 0, false},
		{"Disco", 0, false},
		{"Discography", 0, false},
	} {
		gotDisc, gotOK := parseClusterDiscFolder(tc.name)
		if gotDisc != tc.wantDisc || gotOK != tc.wantOK {
			t.Errorf("parseClusterDiscFolder(%q) = (%d, %v), want (%d, %v)", tc.name, gotDisc, gotOK, tc.wantDisc, tc.wantOK)
		}
	}
}

func TestClusterMultilingualVariousArtists(t *testing.T) {
	uploadsDir := filepath.Join(t.TempDir(), "uploads")
	albumDir := filepath.Join(uploadsDir, "International Hits")

	f1 := copyFixtureWithTags(t, filepath.Join(albumDir, "01.flac"), map[string][]string{
		"ALBUM":       {"World Compilation"},
		"ALBUMARTIST": {"オムニバス"},
		"ARTIST":      {"Artist JP"},
		"TITLE":       {"Track 1"},
		"TRACKNUMBER": {"1"},
	})
	f2 := copyFixtureWithTags(t, filepath.Join(albumDir, "02.flac"), map[string][]string{
		"ALBUM":       {"World Compilation"},
		"ALBUMARTIST": {"群星"},
		"ARTIST":      {"Artist CN"},
		"TITLE":       {"Track 2"},
		"TRACKNUMBER": {"2"},
	})
	f3 := copyFixtureWithTags(t, filepath.Join(albumDir, "03.flac"), map[string][]string{
		"ALBUM":       {"World Compilation"},
		"ALBUMARTIST": {"Verschiedene Interpreten"},
		"ARTIST":      {"Artist DE"},
		"TITLE":       {"Track 3"},
		"TRACKNUMBER": {"3"},
	})
	f4 := copyFixtureWithTags(t, filepath.Join(albumDir, "04.flac"), map[string][]string{
		"ALBUM":       {"World Compilation"},
		"ALBUMARTIST": {"Сборник"},
		"ARTIST":      {"Artist RU"},
		"TITLE":       {"Track 4"},
		"TRACKNUMBER": {"4"},
	})

	clusters := ClusterFilesWithRoot(uploadsDir, []string{f1, f2, f3, f4})
	if len(clusters) != 1 || clusters[0].IsSingleton || len(clusters[0].Files) != 4 {
		t.Fatalf("expected 1 multilingual VA cluster with 4 files, got %+v", clusters)
	}
	for _, va := range []string{"Varios Artistas", "Artistes Divers", "オムニバス", "群星", "Verschiedene Interpreten", "Сборник"} {
		if !isVariousArtistsName(va) {
			t.Errorf("expected %q to be recognized as Various Artists", va)
		}
	}
}

func TestHelperPyUnitSuite(t *testing.T) {
	pyBin, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not available")
	}
	cmd := exec.Command(pyBin, "-B", "-m", "unittest", "-v", "test_helper.py")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("python3 unittest failed: %v\n%s", err, string(out))
	}
	if !strings.Contains(string(out), "OK") {
		t.Fatalf("unexpected unittest output:\n%s", string(out))
	}
}
