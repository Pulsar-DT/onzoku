package server

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pulsar-dt/onzoku/internal/config"
	"github.com/pulsar-dt/onzoku/internal/db"
	"github.com/pulsar-dt/onzoku/internal/logging"
	"github.com/pulsar-dt/onzoku/internal/subsonic"
	"github.com/pulsar-dt/onzoku/internal/transcode"
	"github.com/pulsar-dt/onzoku/internal/types"
)

func makeWave2ATestPNG(t *testing.T, c color.RGBA) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 8, 8))
	for y := 0; y < 8; y++ {
		for x := 0; x < 8; x++ {
			img.Set(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

func TestWave2ASonicSimilarSongsAndArtistSimilarityWithIsolation(t *testing.T) {
	srv := newTestServer(t)
	ctx := context.Background()

	_, keyA, libA := seedLibraryUser(t, srv, "sonic-alice", false)
	_, _, libB := seedLibraryUser(t, srv, "sonic-bob", false)

	now := time.Now().UTC()
	seedArtistTrack := func(libID int, arID, arName, alID, trID, title, genre string, vec []float32) {
		if err := srv.store.Scanner.UpsertArtist(ctx, arID, arName, arName); err != nil {
			t.Fatal(err)
		}
		if _, err := srv.store.DB().ExecContext(ctx, `INSERT OR IGNORE INTO library_artist (library_id, artist_id) VALUES (?, ?)`, libID, arID); err != nil {
			t.Fatal(err)
		}
		if err := srv.store.Scanner.CreateAlbum(ctx, alID, libID, "Album "+trID, "Album "+trID); err != nil {
			t.Fatal(err)
		}
		if err := srv.store.Tracks.CreateTrack(ctx, &db.TrackModel{
			ID:                 trID,
			LibraryID:          sql.NullInt64{Int64: int64(libID), Valid: true},
			FolderID:           "/lib",
			Path:               fmt.Sprintf("/lib/%s.flac", trID),
			Title:              title,
			Artist:             arName,
			ArtistID:           sql.NullString{String: arID, Valid: true},
			Album:              "Album " + trID,
			AlbumID:            sql.NullString{String: alID, Valid: true},
			AlbumArtist:        arName,
			Genre:              genre,
			Year:               2023,
			TrackNumber:        1,
			DiscNumber:         1,
			SortTitle:          title,
			SortName:           title,
			DisplayArtist:      arName,
			DisplayAlbumArtist: arName,
			Suffix:             "flac",
			Size:               2048,
			Duration:           180,
			CreatedAt:          sql.NullTime{Time: now, Valid: true},
			BirthTime:          sql.NullTime{Time: now, Valid: true},
			Lyrics:             []byte("[]"),
		}); err != nil {
			t.Fatal(err)
		}
		if err := srv.store.Sonic.Upsert(ctx, &db.SonicEmbedding{
			MediaFileID: trID,
			Embedding:   vec,
			Mood:        "calm",
			Energy:      0.5,
			Brightness:  0.5,
			BPM:         110,
			AnalyzedAt:  now,
		}); err != nil {
			t.Fatal(err)
		}
	}

	// Visible to user A (libA):
	seedArtistTrack(libA, "w2-ar-anchor", "Anchor Artist", "w2-al-0", "w2-t0", "Anchor Song", "Ambient", []float32{1, 0, 0, 0})
	seedArtistTrack(libA, "w2-ar-near", "Near Artist", "w2-al-1", "w2-t1", "Very Similar Song", "Rock", []float32{0.98, 0.199, 0, 0})
	seedArtistTrack(libA, "w2-ar-mid", "Mid Artist", "w2-al-2", "w2-t2", "Moderately Similar", "Jazz", []float32{0.707, 0.707, 0, 0})
	seedArtistTrack(libA, "w2-ar-far", "Far Artist", "w2-al-3", "w2-t3", "Orthogonal Song", "Metal", []float32{0, 1, 0, 0})

	// Private to user B (libB): identical vector to anchor! Must NEVER leak to user A.
	seedArtistTrack(libB, "w2-ar-secret", "Secret Artist", "w2-al-secret", "w2-t-secret", "Secret Twin", "Ambient", []float32{1, 0, 0, 0})

	// 1. Track-level getSimilarSongs & getSimilarSongs2 prioritize sonic neighbor and isolate libB.
	for _, ep := range []string{"getSimilarSongs.view", "getSimilarSongs2.view"} {
		resp := callREST(t, srv, http.MethodGet, ep+"?"+testQS+"&apiKey="+keyA+"&id=w2-t0&count=5")
		if resp.Status != "ok" {
			t.Fatalf("%s failed: %+v", ep, resp)
		}
		var songs []types.Child
		if resp.SimilarSongs != nil {
			songs = resp.SimilarSongs.Song
		} else if resp.SimilarSongs2 != nil {
			songs = resp.SimilarSongs2.Song
		}
		if len(songs) == 0 || songs[0].ID != "w2-t1" {
			t.Fatalf("%s top song = %+v, want w2-t1 first", ep, songs)
		}
		for _, sng := range songs {
			if sng.ID == "w2-t-secret" {
				t.Fatalf("%s leaked private library track w2-t-secret to user A", ep)
			}
		}
	}

	// 2. Artist-level getSimilarSongs2 (by artist ID) uses artist centroid sonic similarity and isolates libB.
	respArtSongs := callREST(t, srv, http.MethodGet, "getSimilarSongs2.view?"+testQS+"&apiKey="+keyA+"&id=w2-ar-anchor&count=5")
	if respArtSongs.Status != "ok" || respArtSongs.SimilarSongs2 == nil || len(respArtSongs.SimilarSongs2.Song) == 0 {
		t.Fatalf("getSimilarSongs2(artist) failed: %+v", respArtSongs)
	}
	foundNear := false
	for _, sng := range respArtSongs.SimilarSongs2.Song {
		if sng.ID == "w2-t-secret" {
			t.Fatalf("getSimilarSongs2(artist) leaked private track w2-t-secret")
		}
		if sng.ID == "w2-t1" {
			foundNear = true
		}
	}
	if !foundNear {
		t.Fatalf("getSimilarSongs2(artist) did not include sonic-nearest track w2-t1: %+v", respArtSongs.SimilarSongs2.Song)
	}

	// 3. getArtistInfo & getArtistInfo2 return similar artists ranked by sonic centroid similarity and isolate libB.
	info2 := callREST(t, srv, http.MethodGet, "getArtistInfo2.view?"+testQS+"&apiKey="+keyA+"&id=w2-ar-anchor&count=5")
	if info2.Status != "ok" || info2.ArtistInfo2 == nil || len(info2.ArtistInfo2.SimilarArtist) == 0 {
		t.Fatalf("getArtistInfo2 failed: %+v", info2)
	}
	if info2.ArtistInfo2.SimilarArtist[0].ID != "w2-ar-near" {
		t.Fatalf("getArtistInfo2 top similar artist = %s, want w2-ar-near", info2.ArtistInfo2.SimilarArtist[0].ID)
	}
	for _, sa := range info2.ArtistInfo2.SimilarArtist {
		if sa.ID == "w2-ar-secret" {
			t.Fatalf("getArtistInfo2 leaked private artist w2-ar-secret to user A")
		}
	}

	info1 := callREST(t, srv, http.MethodGet, "getArtistInfo.view?"+testQS+"&apiKey="+keyA+"&id=w2-ar-anchor&count=5")
	if info1.Status != "ok" || info1.ArtistInfo == nil || len(info1.ArtistInfo.SimilarArtist) == 0 {
		t.Fatalf("getArtistInfo failed: %+v", info1)
	}
	if info1.ArtistInfo.SimilarArtist[0].ID != "w2-ar-near" {
		t.Fatalf("getArtistInfo top similar artist = %s, want w2-ar-near", info1.ArtistInfo.SimilarArtist[0].ID)
	}
	for _, sa := range info1.ArtistInfo.SimilarArtist {
		if sa.ID == "w2-ar-secret" {
			t.Fatalf("getArtistInfo leaked private artist w2-ar-secret to user A")
		}
	}
}

func TestWave2ACreateShareAlbumsArtistsPlaylistsAndSmart(t *testing.T) {
	srv := newTestServer(t)
	ctx := context.Background()

	uA, keyA, libA := seedLibraryUser(t, srv, "share-alice", false)
	uB, _, libB := seedLibraryUser(t, srv, "share-bob", false)

	now := time.Now().UTC()
	if err := srv.store.Scanner.UpsertArtist(ctx, "sh-ar-1", "Share Artist", "Share Artist"); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.store.DB().ExecContext(ctx, `INSERT OR IGNORE INTO library_artist (library_id, artist_id) VALUES (?, ?)`, libA, "sh-ar-1"); err != nil {
		t.Fatal(err)
	}
	if err := srv.store.Scanner.CreateAlbum(ctx, "sh-al-1", libA, "Share Album 1", "Share Album 1"); err != nil {
		t.Fatal(err)
	}
	if err := srv.store.Scanner.CreateAlbum(ctx, "sh-al-2", libA, "Share Album 2", "Share Album 2"); err != nil {
		t.Fatal(err)
	}
	if err := srv.store.Scanner.CreateAlbum(ctx, "sh-al-priv", libB, "Private Album", "Private Album"); err != nil {
		t.Fatal(err)
	}

	seedTrack := func(id string, libID int, alID, genre string, disc, num int) {
		if err := srv.store.Tracks.CreateTrack(ctx, &db.TrackModel{
			ID:                 id,
			LibraryID:          sql.NullInt64{Int64: int64(libID), Valid: true},
			FolderID:           "/sh",
			Path:               "/sh/" + id + ".flac",
			Title:              "Track " + id,
			Artist:             "Share Artist",
			ArtistID:           sql.NullString{String: "sh-ar-1", Valid: true},
			Album:              "Album " + alID,
			AlbumID:            sql.NullString{String: alID, Valid: true},
			AlbumArtist:        "Share Artist",
			Genre:              genre,
			Year:               2024,
			TrackNumber:        num,
			DiscNumber:         disc,
			SortTitle:          id,
			SortName:           id,
			DisplayArtist:      "Share Artist",
			DisplayAlbumArtist: "Share Artist",
			Suffix:             "flac",
			Size:               1024,
			Duration:           120,
			CreatedAt:          sql.NullTime{Time: now, Valid: true},
			BirthTime:          sql.NullTime{Time: now, Valid: true},
			Lyrics:             []byte("[]"),
		}); err != nil {
			t.Fatal(err)
		}
	}

	// Album 1 has 3 tracks across 2 discs (seeded out of order to verify ordering).
	seedTrack("sh-t-d2-1", libA, "sh-al-1", "Synthwave", 2, 1)
	seedTrack("sh-t-d1-2", libA, "sh-al-1", "Synthwave", 1, 2)
	seedTrack("sh-t-d1-1", libA, "sh-al-1", "Jazz", 1, 1)
	// Album 2 has 1 track by same artist.
	seedTrack("sh-t-al2-1", libA, "sh-al-2", "Synthwave", 1, 1)
	// Private track in libB.
	seedTrack("sh-t-priv", libB, "sh-al-priv", "Synthwave", 1, 1)

	// Regular playlist owned by uA (containing sh-t-al2-1 and sh-t-d1-1).
	regPL := &db.PlaylistModel{
		ID:        "sh-pl-1",
		Name:      "My Mix",
		OwnerID:   uA,
		Public:    false,
		CreatedAt: sql.NullTime{Time: now, Valid: true},
		UpdatedAt: sql.NullTime{Time: now, Valid: true},
	}
	if err := srv.store.Playlists.CreatePlaylist(ctx, regPL, []string{"sh-t-al2-1", "sh-t-d1-1"}); err != nil {
		t.Fatal(err)
	}

	// Private playlist owned by uB.
	privPL := &db.PlaylistModel{
		ID:        "sh-pl-priv",
		Name:      "Bob Secret",
		OwnerID:   uB,
		Public:    false,
		CreatedAt: sql.NullTime{Time: now, Valid: true},
		UpdatedAt: sql.NullTime{Time: now, Valid: true},
	}
	if err := srv.store.Playlists.CreatePlaylist(ctx, privPL, []string{"sh-t-priv"}); err != nil {
		t.Fatal(err)
	}

	// Smart playlist owned by uA matching genre == "Synthwave".
	smartPL := &db.SmartPlaylistModel{
		ID:     "sh-smart-1",
		UserID: uA,
		Name:   "All Synthwave",
		Public: false,
		Rules: db.SmartPlaylistRules{
			Match: "all",
			Conditions: []db.SmartPlaylistCondition{
				{Field: "genre", Op: "is", Value: "Synthwave"},
			},
		},
		SortBy:    "title",
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := srv.store.SmartPlaylists.Create(ctx, smartPL); err != nil {
		t.Fatal(err)
	}

	checkShareEntries := func(t *testing.T, idQuery string, wantIDs []string) {
		t.Helper()
		resp := callREST(t, srv, http.MethodGet, "createShare.view?"+testQS+"&apiKey="+keyA+"&"+idQuery)
		if resp.Status != "ok" || resp.Shares == nil || len(resp.Shares.Share) != 1 {
			t.Fatalf("createShare(%s) failed: %+v", idQuery, resp)
		}
		entries := resp.Shares.Share[0].Entry
		got := make([]string, len(entries))
		for i, e := range entries {
			got[i] = e.ID
		}
		if len(got) != len(wantIDs) {
			t.Fatalf("createShare(%s) tracks = %v, want %v", idQuery, got, wantIDs)
		}
		for i := range wantIDs {
			if got[i] != wantIDs[i] {
				t.Fatalf("createShare(%s)[%d] = %s, want %s (full=%v)", idQuery, i, got[i], wantIDs[i], got)
			}
		}
	}

	// 1. Album ID resolves ordered by disc/track.
	checkShareEntries(t, "id=sh-al-1", []string{"sh-t-d1-1", "sh-t-d1-2", "sh-t-d2-1"})

	// 2. Artist ID resolves all visible tracks (excluding private libB track).
	respArt := callREST(t, srv, http.MethodGet, "createShare.view?"+testQS+"&apiKey="+keyA+"&id=sh-ar-1")
	if respArt.Status != "ok" || respArt.Shares == nil || len(respArt.Shares.Share) != 1 {
		t.Fatalf("createShare(artist) failed: %+v", respArt)
	}
	if len(respArt.Shares.Share[0].Entry) != 4 {
		t.Fatalf("createShare(artist) len = %d, want 4", len(respArt.Shares.Share[0].Entry))
	}
	for _, e := range respArt.Shares.Share[0].Entry {
		if e.ID == "sh-t-priv" {
			t.Fatal("createShare(artist) leaked private track sh-t-priv")
		}
	}

	// 3. Regular playlist ID resolves in playlist order.
	checkShareEntries(t, "id=sh-pl-1", []string{"sh-t-al2-1", "sh-t-d1-1"})

	// 4. Smart playlist ID (`smart:<id>`) evaluates rules and filters to visible tracks only.
	respSmart := callREST(t, srv, http.MethodGet, "createShare.view?"+testQS+"&apiKey="+keyA+"&id="+url.QueryEscape("smart:sh-smart-1"))
	if respSmart.Status != "ok" || respSmart.Shares == nil || len(respSmart.Shares.Share) != 1 {
		t.Fatalf("createShare(smart) failed: %+v", respSmart)
	}
	if len(respSmart.Shares.Share[0].Entry) != 3 {
		t.Fatalf("createShare(smart) len = %d, want 3 visible Synthwave tracks", len(respSmart.Shares.Share[0].Entry))
	}
	for _, e := range respSmart.Shares.Share[0].Entry {
		if e.ID == "sh-t-priv" || e.ID == "sh-t-d1-1" {
			t.Fatalf("createShare(smart) included unexpected track %s", e.ID)
		}
	}

	// 5. Mixed overlapping IDs deduplicate preserving order.
	checkShareEntries(t, "id=sh-pl-1&id=sh-al-1", []string{"sh-t-al2-1", "sh-t-d1-1", "sh-t-d1-2", "sh-t-d2-1"})

	// 6. Sharing inaccessible private track or private playlist returns code 70.
	for _, badID := range []string{"sh-t-priv", "sh-pl-priv", "does-not-exist"} {
		badResp := callREST(t, srv, http.MethodGet, "createShare.view?"+testQS+"&apiKey="+keyA+"&id="+badID)
		if badResp.Status != "failed" || badResp.Error == nil || badResp.Error.Code != subsonic.ErrDataNotFound {
			t.Fatalf("createShare(%s) = %+v, want failed/%d", badID, badResp, subsonic.ErrDataNotFound)
		}
	}
}

func TestWave2AGetPodcastEpisode(t *testing.T) {
	srv := newTestServer(t)
	ctx := context.Background()
	_, key, _ := seedLibraryUser(t, srv, "pod-user", false)

	now := time.Now().UTC()
	ch := &db.PodcastChannelModel{
		ID:          "ch-1",
		URL:         "https://example.com/feed.xml",
		Title:       "Test Pod",
		Description: "Desc",
		Status:      "completed",
		AddedAt:     now,
		UpdatedAt:   now,
	}
	if err := srv.store.Extras.CreateChannel(ctx, ch); err != nil {
		t.Fatal(err)
	}
	ep := &db.PodcastEpisodeModel{
		ID:          "ep-42",
		ChannelID:   ch.ID,
		Enclosure:   "https://example.com/ep42.mp3",
		Title:       "Episode Forty-Two",
		Description: "Answer to everything",
		Status:      "completed",
		Duration:    1800,
		CreatedAt:   now,
	}
	if err := srv.store.Extras.UpsertEpisode(ctx, ep); err != nil {
		t.Fatal(err)
	}

	// Found
	okResp := callREST(t, srv, http.MethodGet, "getPodcastEpisode.view?"+testQS+"&apiKey="+key+"&id=ep-42")
	if okResp.Status != "ok" || okResp.PodcastEpisode == nil {
		t.Fatalf("getPodcastEpisode(ep-42) = %+v", okResp)
	}
	if okResp.PodcastEpisode.ID != "ep-42" || okResp.PodcastEpisode.Title != "Episode Forty-Two" {
		t.Fatalf("unexpected episode: %+v", okResp.PodcastEpisode)
	}

	// Missing id -> code 10
	missResp := callREST(t, srv, http.MethodGet, "getPodcastEpisode.view?"+testQS+"&apiKey="+key)
	if missResp.Status != "failed" || missResp.Error == nil || missResp.Error.Code != subsonic.ErrMissingParameter {
		t.Fatalf("getPodcastEpisode(missing) = %+v, want code %d", missResp, subsonic.ErrMissingParameter)
	}

	// Unknown id -> code 70
	notFound := callREST(t, srv, http.MethodGet, "getPodcastEpisode.view?"+testQS+"&apiKey="+key+"&id=ep-missing")
	if notFound.Status != "failed" || notFound.Error == nil || notFound.Error.Code != subsonic.ErrDataNotFound {
		t.Fatalf("getPodcastEpisode(missing) = %+v, want code %d", notFound, subsonic.ErrDataNotFound)
	}
}

func TestWave2AHLSPlaylistAndSegments(t *testing.T) {
	srv := newTestServer(t)
	ctx := context.Background()

	_, keyA, libA := seedLibraryUser(t, srv, "hls-alice", false)
	_, keyB, _ := seedLibraryUser(t, srv, "hls-bob", false)

	mediaFile := filepath.Join(t.TempDir(), "track.flac")
	if err := os.WriteFile(mediaFile, []byte("fake-audio-data"), 0o644); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := srv.store.Tracks.CreateTrack(ctx, &db.TrackModel{
		ID:        "hls-t1",
		LibraryID: sql.NullInt64{Int64: int64(libA), Valid: true},
		FolderID:  filepath.Dir(mediaFile),
		Path:      mediaFile,
		Title:     "HLS Track",
		Artist:    "HLS Artist",
		Album:     "HLS Album",
		Suffix:    "flac",
		Size:      15,
		Duration:  60,
		CreatedAt: sql.NullTime{Time: now, Valid: true},
		BirthTime: sql.NullTime{Time: now, Valid: true},
		Lyrics:    []byte("[]"),
	}); err != nil {
		t.Fatal(err)
	}

	// 1. Multiple bitRate params return an HLS master playlist.
	wMaster := callRestEndpoint(t, srv, "/rest/hls.m3u8", "id=hls-t1&bitRate=128&bitRate=256", keyA)
	if wMaster.Code != http.StatusOK {
		t.Fatalf("hls master status = %d, body = %s", wMaster.Code, wMaster.Body.String())
	}
	if ct := wMaster.Header().Get("Content-Type"); !strings.Contains(ct, "application/vnd.apple.mpegurl") {
		t.Fatalf("hls master Content-Type = %q", ct)
	}
	body := wMaster.Body.String()
	if !strings.HasPrefix(body, "#EXTM3U\n") || !strings.Contains(body, "BANDWIDTH=128000") || !strings.Contains(body, "BANDWIDTH=256000") {
		t.Fatalf("unexpected master playlist:\n%s", body)
	}

	// 2. Missing ffmpeg returns clean Subsonic error instead of panicking.
	srv.transcoder.ffmpeg = "/nonexistent/ffmpeg-binary"
	wNoFF := callRestEndpoint(t, srv, "/rest/hls.m3u8", "id=hls-t1&bitRate=128", keyA)
	envNoFF := decodeSubsonic(t, wNoFF.Body.Bytes())
	if envNoFF.Status != "failed" || envNoFF.Error == nil {
		t.Fatalf("expected clean Subsonic error when ffmpeg missing, got %+v", envNoFF)
	}

	// 3. Cached HLS playlist + segment serving with Content-Type, security, and library isolation.
	mtime, _ := srv.store.Scanner.GetFileMtime(ctx, mediaFile)
	hlsKey := hlsCacheKey("hls-t1", mtime, 128, "")
	hlsDir := filepath.Join(srv.transcoder.dir, "hls", hlsKey)
	if err := os.MkdirAll(hlsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	segBytes := []byte("TS-SEGMENT-PAYLOAD-00000")
	if err := os.WriteFile(filepath.Join(hlsDir, "seg_00000.ts"), segBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(hlsDir, "index.m3u8"), []byte("#EXTM3U\n#EXT-X-VERSION:3\n#EXTINF:6.0,\nseg_00000.ts\n#EXT-X-ENDLIST\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Media playlist hits warm cache even without ffmpeg and rewrites segment URL to hlsSegment.view.
	wMedia := callRestEndpoint(t, srv, "/rest/hls.m3u8", "id=hls-t1&bitRate=128", keyA)
	if wMedia.Code != http.StatusOK {
		t.Fatalf("hls warm playlist status = %d, body = %s", wMedia.Code, wMedia.Body.String())
	}
	if !strings.Contains(wMedia.Body.String(), "hlsSegment.view?") || !strings.Contains(wMedia.Body.String(), "seg=seg_00000.ts") {
		t.Fatalf("unexpected rewritten media playlist:\n%s", wMedia.Body.String())
	}

	// Authorized segment fetch succeeds with video/mp2t.
	wSeg := callRestEndpoint(t, srv, "/rest/hlsSegment.view", "id=hls-t1&key="+url.QueryEscape(hlsKey)+"&seg=seg_00000.ts", keyA)
	if wSeg.Code != http.StatusOK {
		t.Fatalf("hlsSegment status = %d, body = %s", wSeg.Code, wSeg.Body.String())
	}
	if ct := wSeg.Header().Get("Content-Type"); ct != "video/mp2t" {
		t.Fatalf("hlsSegment Content-Type = %q, want video/mp2t", ct)
	}
	if !bytes.Equal(wSeg.Body.Bytes(), segBytes) {
		t.Fatalf("hlsSegment body mismatch")
	}

	// Path traversal rejected.
	wTrav := callRestEndpoint(t, srv, "/rest/hlsSegment.view", "id=hls-t1&key="+url.QueryEscape(hlsKey)+"&seg=../secret.ts", keyA)
	envTrav := decodeSubsonic(t, wTrav.Body.Bytes())
	if envTrav.Status != "failed" {
		t.Fatalf("expected path traversal rejection, got %+v", envTrav)
	}

	// Key belonging to another track rejected.
	wrongKey := hlsCacheKey("other-track", 128, 0, "")
	wWrongKey := callRestEndpoint(t, srv, "/rest/hlsSegment.view", "id=hls-t1&key="+url.QueryEscape(wrongKey)+"&seg=seg_00000.ts", keyA)
	envWrongKey := decodeSubsonic(t, wWrongKey.Body.Bytes())
	if envWrongKey.Status != "failed" || envWrongKey.Error == nil || envWrongKey.Error.Code != subsonic.ErrDataNotFound {
		t.Fatalf("expected cross-track key rejection, got %+v", envWrongKey)
	}

	// Unauthorized user B cannot fetch user A's HLS segment.
	wUnauth := callRestEndpoint(t, srv, "/rest/hlsSegment.view", "id=hls-t1&key="+url.QueryEscape(hlsKey)+"&seg=seg_00000.ts", keyB)
	envUnauth := decodeSubsonic(t, wUnauth.Body.Bytes())
	if envUnauth.Status != "failed" || envUnauth.Error == nil || envUnauth.Error.Code != subsonic.ErrDataNotFound {
		t.Fatalf("expected unauthorized user rejection, got %+v", envUnauth)
	}
}

func TestWave2AReplayGainTranscodingArgsAndResolution(t *testing.T) {
	// 1. ffmpegArgsWithFilter injects -af volume=... and forces FLAC re-encode instead of copy.
	mp3Args := ffmpegArgsWithFilter("/in.flac", "mp3-192", "mp3", 192, "flac", 0, "volume=-5.50dB")
	foundAF := false
	for i := 0; i < len(mp3Args)-1; i++ {
		if mp3Args[i] == "-af" && mp3Args[i+1] == "volume=-5.50dB" {
			foundAF = true
			break
		}
	}
	if !foundAF {
		t.Fatalf("expected -af volume=-5.50dB in mp3 args: %v", mp3Args)
	}

	flacNoRG := ffmpegArgsWithFilter("/in.flac", "flac-0", "flac", 0, "flac", 0, "")
	flacWithRG := ffmpegArgsWithFilter("/in.flac", "flac-0", "flac", 0, "flac", 0, "volume=-3.00dB")
	if !strings.Contains(strings.Join(flacNoRG, " "), "-c:a copy") {
		t.Fatalf("flac without filter should stream copy: %v", flacNoRG)
	}
	if !strings.Contains(strings.Join(flacWithRG, " "), "-c:a flac") || !strings.Contains(strings.Join(flacWithRG, " "), "-af volume=-3.00dB") {
		t.Fatalf("flac with ReplayGain filter must re-encode with -c:a flac and -af: %v", flacWithRG)
	}

	// 2. Server resolveReplayGainFilter respects query param and server default config.
	srv := newTestServer(t)
	track := &db.TrackModel{
		ID:        "rg-t1",
		RGTrackGain: sql.NullFloat64{Float64: -6.2, Valid: true},
		RGTrackPeak: sql.NullFloat64{Float64: 0.95, Valid: true},
		RGAlbumGain: sql.NullFloat64{Float64: -4.1, Valid: true},
		RGAlbumPeak: sql.NullFloat64{Float64: 0.98, Valid: true},
	}

	// Default server config is "" -> no filter unless requested.
	reqDefault := httptest.NewRequest(http.MethodGet, "http://localhost/rest/stream.view?id=rg-t1", nil)
	if f := srv.resolveReplayGainFilter(reqDefault, track); f != "" {
		t.Fatalf("default replayGain filter = %q, want empty", f)
	}

	// Query param replayGain=track
	reqTrack := httptest.NewRequest(http.MethodGet, "http://localhost/rest/stream.view?id=rg-t1&replayGain=track", nil)
	if f := srv.resolveReplayGainFilter(reqTrack, track); f != "volume=-6.20dB" {
		t.Fatalf("replayGain=track filter = %q, want volume=-6.20dB", f)
	}

	// Query param replayGain=album
	reqAlbum := httptest.NewRequest(http.MethodGet, "http://localhost/rest/stream.view?id=rg-t1&replayGain=album", nil)
	if f := srv.resolveReplayGainFilter(reqAlbum, track); f != "volume=-4.10dB" {
		t.Fatalf("replayGain=album filter = %q, want volume=-4.10dB", f)
	}

	// Server default enabled, query param can override to off.
	srv.config.TranscodeReplayGain = transcode.ReplayGainAlbum
	srv.config.TranscodeReplayGainPreamp = 1.0
	if f := srv.resolveReplayGainFilter(reqDefault, track); f != "volume=-3.10dB" {
		t.Fatalf("server default album+preamp filter = %q, want volume=-3.10dB", f)
	}
	reqOff := httptest.NewRequest(http.MethodGet, "http://localhost/rest/stream.view?id=rg-t1&replayGain=off", nil)
	if f := srv.resolveReplayGainFilter(reqOff, track); f != "" {
		t.Fatalf("replayGain=off override filter = %q, want empty", f)
	}
}

func TestWave2ACoverArtAndAvatarUploadDelete(t *testing.T) {
	srv := newTestServer(t)
	ctx := context.Background()

	// Create 3 users:
	// - admin (RoleAdmin)
	// - editor (RoleCoverArt = true, non-admin)
	// - viewer (RoleCoverArt = false, non-admin)
	_, adminKey, libID := seedLibraryUser(t, srv, "art-admin", true)
	editorID, editorKey, _ := seedLibraryUser(t, srv, "art-editor", false)
	viewerID, viewerKey, _ := seedLibraryUser(t, srv, "art-viewer", false)

	// Grant editor and viewer access to libID, and give editor RoleCoverArt.
	if err := srv.store.Users.GrantLibraryAccess(ctx, editorID, libID); err != nil {
		t.Fatal(err)
	}
	if err := srv.store.Users.GrantLibraryAccess(ctx, viewerID, libID); err != nil {
		t.Fatal(err)
	}
	edModel, err := srv.store.Users.GetUser(ctx, editorID)
	if err != nil || edModel == nil {
		t.Fatal("load editor user")
	}
	edModel.RoleCoverArt = true
	edModel.RolePlaylist = true
	if err := srv.store.Users.UpdateUser(ctx, edModel); err != nil {
		t.Fatal(err)
	}
	srv.clearAuthCache()

	if err := srv.store.Scanner.UpsertArtist(ctx, "ca-ar-1", "Cover Artist", "Cover Artist"); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.store.DB().ExecContext(ctx, `INSERT OR IGNORE INTO library_artist (library_id, artist_id) VALUES (?, ?)`, libID, "ca-ar-1"); err != nil {
		t.Fatal(err)
	}
	if err := srv.store.Scanner.CreateAlbum(ctx, "ca-al-1", libID, "Cover Album", "Cover Album"); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := srv.store.Tracks.CreateTrack(ctx, &db.TrackModel{
		ID:        "ca-t-1",
		LibraryID: sql.NullInt64{Int64: int64(libID), Valid: true},
		FolderID:  "/ca",
		Path:      "/ca/t1.flac",
		Title:     "Cover Song",
		Artist:    "Cover Artist",
		ArtistID:  sql.NullString{String: "ca-ar-1", Valid: true},
		Album:     "Cover Album",
		AlbumID:   sql.NullString{String: "ca-al-1", Valid: true},
		Suffix:    "flac",
		CreatedAt: sql.NullTime{Time: now, Valid: true},
		BirthTime: sql.NullTime{Time: now, Valid: true},
		Lyrics:    []byte("[]"),
	}); err != nil {
		t.Fatal(err)
	}

	pngRed := makeWave2ATestPNG(t, color.RGBA{R: 220, G: 20, B: 20, A: 255})
	pngBlue := makeWave2ATestPNG(t, color.RGBA{R: 20, G: 20, B: 220, A: 255})

	uploadMultipart := func(path, qs, fieldName string, payload []byte) *httptest.ResponseRecorder {
		var body bytes.Buffer
		mw := multipart.NewWriter(&body)
		fw, err := mw.CreateFormFile(fieldName, "cover.png")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fw.Write(payload); err != nil {
			t.Fatal(err)
		}
		if err := mw.Close(); err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "http://localhost"+path+"?"+qs, &body)
		req.Header.Set("Content-Type", mw.FormDataContentType())
		w := httptest.NewRecorder()
		srv.Router().ServeHTTP(w, req)
		return w
	}

	// 1. Viewer WITHOUT PermCoverArt is forbidden (code 50).
	wDeny := uploadMultipart("/rest/onzokuSetCoverArt.view", testQS+"&apiKey="+viewerKey+"&id=al-ca-al-1", "file", pngRed)
	envDeny := decodeSubsonic(t, wDeny.Body.Bytes())
	if envDeny.Status != "failed" || envDeny.Error == nil || envDeny.Error.Code != subsonic.ErrUnauthorized {
		t.Fatalf("viewer setCoverArt = %+v, want unauthorized (50)", envDeny)
	}

	// 2. Editor WITH PermCoverArt uploads invalid image bytes -> rejected.
	wBadImg := uploadMultipart("/rest/onzokuSetCoverArt.view", testQS+"&apiKey="+editorKey+"&id=al-ca-al-1", "file", []byte("not-an-image-at-all"))
	envBadImg := decodeSubsonic(t, wBadImg.Body.Bytes())
	if envBadImg.Status != "failed" {
		t.Fatalf("expected invalid image rejection, got %+v", envBadImg)
	}

	// 3. Editor uploads valid PNG for album via multipart, then getCoverArt serves it.
	wUpAl := uploadMultipart("/rest/onzokuSetCoverArt.view", testQS+"&apiKey="+editorKey+"&id=al-ca-al-1", "file", pngRed)
	envUpAl := decodeSubsonic(t, wUpAl.Body.Bytes())
	if envUpAl.Status != "ok" {
		t.Fatalf("editor setCoverArt(album) failed: %+v", envUpAl)
	}
	wGetAl := callRestEndpoint(t, srv, "/rest/getCoverArt.view", "id=al-ca-al-1", viewerKey)
	if wGetAl.Code != http.StatusOK || !bytes.Equal(wGetAl.Body.Bytes(), pngRed) {
		t.Fatalf("getCoverArt(al-ca-al-1) status=%d len=%d, want uploaded PNG (%d bytes)", wGetAl.Code, wGetAl.Body.Len(), len(pngRed))
	}

	// 4. Editor uploads raw PNG body for artist via /api/coverArt, then getCoverArt serves it.
	reqRawAr := httptest.NewRequest(http.MethodPost, "http://localhost/api/coverArt?"+testQS+"&apiKey="+editorKey+"&id=ar-ca-ar-1", bytes.NewReader(pngBlue))
	reqRawAr.Header.Set("Content-Type", "image/png")
	wRawAr := httptest.NewRecorder()
	srv.Router().ServeHTTP(wRawAr, reqRawAr)
	if env := decodeSubsonic(t, wRawAr.Body.Bytes()); env.Status != "ok" {
		t.Fatalf("api/coverArt(artist) failed: %+v", env)
	}
	wGetAr := callRestEndpoint(t, srv, "/rest/getCoverArt.view", "id=ar-ca-ar-1", viewerKey)
	if wGetAr.Code != http.StatusOK || !bytes.Equal(wGetAr.Body.Bytes(), pngBlue) {
		t.Fatalf("getCoverArt(ar-ca-ar-1) status=%d len=%d, want uploaded PNG", wGetAr.Code, wGetAr.Body.Len())
	}

	// 5. Delete album custom cover art -> cache evicted and getCoverArt returns 404/error (no fallback art exists).
	reqDelAl := httptest.NewRequest(http.MethodDelete, "http://localhost/rest/onzokuDeleteCoverArt.view?"+testQS+"&apiKey="+editorKey+"&id=al-ca-al-1", nil)
	wDelAl := httptest.NewRecorder()
	srv.Router().ServeHTTP(wDelAl, reqDelAl)
	if env := decodeSubsonic(t, wDelAl.Body.Bytes()); env.Status != "ok" {
		t.Fatalf("deleteCoverArt(album) failed: %+v", env)
	}
	wGetAlAfter := callRestEndpoint(t, srv, "/rest/getCoverArt.view", "id=al-ca-al-1", viewerKey)
	if bytes.Equal(wGetAlAfter.Body.Bytes(), pngRed) {
		t.Fatal("deleted custom album cover art was still served from cache")
	}

	// 6. Avatar upload/serve/delete & authorization checks.
	// Viewer sets own avatar (succeeds).
	wAvSelf := uploadMultipart("/rest/onzokuSetAvatar.view", testQS+"&apiKey="+viewerKey, "file", pngRed)
	if env := decodeSubsonic(t, wAvSelf.Body.Bytes()); env.Status != "ok" {
		t.Fatalf("self setAvatar failed: %+v", env)
	}
	wGetAv := callRestEndpoint(t, srv, "/rest/getAvatar.view", "username=art-viewer", viewerKey)
	if wGetAv.Code != http.StatusOK || !bytes.Equal(wGetAv.Body.Bytes(), pngRed) {
		t.Fatalf("getAvatar(art-viewer) status=%d len=%d, want uploaded PNG", wGetAv.Code, wGetAv.Body.Len())
	}

	// Viewer cannot overwrite editor's avatar (code 50).
	wAvOther := uploadMultipart("/rest/onzokuSetAvatar.view", testQS+"&apiKey="+viewerKey+"&username=art-editor", "file", pngBlue)
	if env := decodeSubsonic(t, wAvOther.Body.Bytes()); env.Status != "failed" || env.Error == nil || env.Error.Code != subsonic.ErrUnauthorized {
		t.Fatalf("non-admin setAvatar(other) = %+v, want unauthorized (50)", env)
	}

	// Invalid avatar bytes rejected.
	wAvBad := uploadMultipart("/rest/onzokuSetAvatar.view", testQS+"&apiKey="+viewerKey, "file", []byte("<html>not-an-image</html>"))
	if env := decodeSubsonic(t, wAvBad.Body.Bytes()); env.Status != "failed" {
		t.Fatalf("expected invalid avatar rejection, got %+v", env)
	}

	// Admin CAN set and delete another user's avatar.
	wAvAdmin := uploadMultipart("/api/avatar", testQS+"&apiKey="+adminKey+"&username=art-editor", "file", pngBlue)
	if env := decodeSubsonic(t, wAvAdmin.Body.Bytes()); env.Status != "ok" {
		t.Fatalf("admin setAvatar(editor) failed: %+v", env)
	}
	wGetAvEd := callRestEndpoint(t, srv, "/rest/getAvatar.view", "username=art-editor", adminKey)
	if wGetAvEd.Code != http.StatusOK || !bytes.Equal(wGetAvEd.Body.Bytes(), pngBlue) {
		t.Fatalf("getAvatar(art-editor) status=%d len=%d, want blue PNG", wGetAvEd.Code, wGetAvEd.Body.Len())
	}

	reqDelAv := httptest.NewRequest(http.MethodDelete, "http://localhost/rest/onzokuDeleteAvatar.view?"+testQS+"&apiKey="+viewerKey, nil)
	wDelAv := httptest.NewRecorder()
	srv.Router().ServeHTTP(wDelAv, reqDelAv)
	if env := decodeSubsonic(t, wDelAv.Body.Bytes()); env.Status != "ok" {
		t.Fatalf("self deleteAvatar failed: %+v", env)
	}
	wGetAvGone := callRestEndpoint(t, srv, "/rest/getAvatar.view", "username=art-viewer", viewerKey)
	if bytes.Equal(wGetAvGone.Body.Bytes(), pngRed) {
		t.Fatal("deleted avatar was still served")
	}
}

func TestWave2ATrustedProxySSO(t *testing.T) {
	srv := newTestServer(t)
	ctx := context.Background()

	// Seed a shared library so auto-created users receive access.
	sharedLibID, err := srv.store.Scanner.UpsertLibrary(ctx, "SharedSSO", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	_ = sharedLibID

	srv.config.TrustedProxies = []string{"10.0.0.0/8"}
	parsed, err := srv.config.ParseTrustedProxies()
	if err != nil {
		t.Fatal(err)
	}
	srv.trustedProxies = parsed
	srv.config.ProxyAuthEnabled = true
	srv.config.ProxyAuthHeader = "Remote-User"
	srv.config.ProxyAuthAutoCreate = false

	sendProxyReq := func(remoteAddr, qs, remoteUser string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "http://localhost/rest/ping.view?"+qs, nil)
		req.RemoteAddr = remoteAddr
		if remoteUser != "" {
			req.Header.Set("Remote-User", remoteUser)
		}
		w := httptest.NewRecorder()
		srv.Router().ServeHTTP(w, req)
		return w
	}

	// 1. Untrusted IP with Remote-User MUST be rejected!
	wUntrusted := sendProxyReq("203.0.113.9:43210", "f=json", "alice")
	if env := decodeSubsonic(t, wUntrusted.Body.Bytes()); env.Status != "failed" {
		t.Fatalf("untrusted IP accepted Remote-User: %+v", env)
	}

	// 2. Trusted IP with existing user alice succeeds.
	wTrusted := sendProxyReq("10.1.2.3:54321", "f=json", "alice")
	if env := decodeSubsonic(t, wTrusted.Body.Bytes()); env.Status != "ok" {
		t.Fatalf("trusted proxy SSO for alice failed: %+v", env)
	}

	// 3. Explicit wrong credentials from trusted IP must NOT be bypassed by Remote-User.
	wBadCred := sendProxyReq("10.1.2.3:54322", "f=json&v=1.16.1&c=test&u=alice&p=wrongpass", "alice")
	if env := decodeSubsonic(t, wBadCred.Body.Bytes()); env.Status != "failed" || env.Error == nil || env.Error.Code != subsonic.ErrWrongCredentials {
		t.Fatalf("explicit wrong password bypassed by Remote-User: %+v", env)
	}

	// 4. ProxyAuthEnabled=false rejects trusted IP Remote-User.
	srv.config.ProxyAuthEnabled = false
	wDisabled := sendProxyReq("10.1.2.3:54323", "f=json", "alice")
	if env := decodeSubsonic(t, wDisabled.Body.Bytes()); env.Status != "failed" {
		t.Fatalf("disabled proxy auth accepted Remote-User: %+v", env)
	}
	srv.config.ProxyAuthEnabled = true

	// 5. Unknown user with ProxyAuthAutoCreate=false is rejected.
	wUnknown := sendProxyReq("10.1.2.3:54324", "f=json", "sso_new_user")
	if env := decodeSubsonic(t, wUnknown.Body.Bytes()); env.Status != "failed" || env.Error == nil || env.Error.Code != subsonic.ErrWrongCredentials {
		t.Fatalf("unknown user with autoCreate=false = %+v, want wrong credentials", env)
	}

	// 6. Unknown user with ProxyAuthAutoCreate=true is auto-created as non-admin with random password.
	srv.config.ProxyAuthAutoCreate = true
	wAuto := sendProxyReq("10.1.2.3:54325", "f=json", "sso_new_user")
	if env := decodeSubsonic(t, wAuto.Body.Bytes()); env.Status != "ok" {
		t.Fatalf("auto-create SSO user failed: %+v", env)
	}
	created, err := srv.store.Users.GetUserByUsername(ctx, "sso_new_user")
	if err != nil || created == nil {
		t.Fatalf("auto-created user not persisted: err=%v", err)
	}
	if created.RoleAdmin {
		t.Fatal("auto-created SSO user must NOT be admin")
	}
	if created.Password == "" {
		t.Fatal("auto-created SSO user must have an encrypted random password")
	}
}

type recordingJukeboxBackend struct {
	mu     sync.Mutex
	calls  []string
	pos    int
	hasPos bool
	closed bool
}

func (r *recordingJukeboxBackend) record(s string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, s)
}

func (r *recordingJukeboxBackend) LoadAndPlay(path string, pos int) error {
	r.record(fmt.Sprintf("load:%s:%d", path, pos))
	return nil
}
func (r *recordingJukeboxBackend) Pause(paused bool) error {
	r.record(fmt.Sprintf("pause:%v", paused))
	return nil
}
func (r *recordingJukeboxBackend) Stop() error {
	r.record("stop")
	return nil
}
func (r *recordingJukeboxBackend) Seek(pos int) error {
	r.record(fmt.Sprintf("seek:%d", pos))
	return nil
}
func (r *recordingJukeboxBackend) SetVolume(gain float64) error {
	r.record(fmt.Sprintf("vol:%.2f", gain))
	return nil
}
func (r *recordingJukeboxBackend) Clear() error {
	r.record("clear")
	return nil
}
func (r *recordingJukeboxBackend) Position() (int, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.pos, r.hasPos
}
func (r *recordingJukeboxBackend) Close() error {
	r.mu.Lock()
	r.closed = true
	r.calls = append(r.calls, "close")
	r.mu.Unlock()
	return nil
}

func TestWave2AJukeboxBackendAndMPVIPC(t *testing.T) {
	// 1. State transitions against recording backend.
	rec := &recordingJukeboxBackend{pos: 37, hasPos: true}
	jb := newJukeboxStateWithBackend(rec, nil)
	jb.setQueueEntries([]jukeboxEntry{
		{Child: types.Child{ID: "t1", Title: "One"}, Path: "/music/one.flac"},
		{Child: types.Child{ID: "t2", Title: "Two"}, Path: "/music/two.flac"},
	})
	if err := jb.start(-1); err != nil {
		t.Fatalf("start: %v", err)
	}
	if st := jb.status(); !st.Playing || st.Position != 37 || st.CurrentIndex != 0 {
		t.Fatalf("status after start = %+v", st)
	}
	jb.setGain(0.55)
	jb.play(false, -1)
	if err := jb.skip(1, 12); err != nil {
		t.Fatalf("skip: %v", err)
	}
	jb.clear()
	if err := jb.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	if !rec.closed {
		t.Fatal("expected backend Close() to be called")
	}
	joined := strings.Join(rec.calls, ",")
	for _, want := range []string{"load:/music/one.flac:0", "vol:0.55", "pause:true", "load:/music/two.flac:12", "clear", "close"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("backend calls %q missing %q", joined, want)
		}
	}

	// 2. Real Unix domain socket JSON IPC test for mpvBackend (including async event skipping).
	sockPath := filepath.Join(os.TempDir(), fmt.Sprintf("onzoku-mpv-test-%d.sock", time.Now().UnixNano()))
	t.Cleanup(func() { _ = os.Remove(sockPath) })

	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("listen unix: %v", err)
	}
	defer func() { _ = ln.Close() }()

	var cmdsMu sync.Mutex
	var receivedCmds []string
	serverDone := make(chan struct{})
	go func() {
		defer close(serverDone)
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		sc := bufio.NewScanner(conn)
		for sc.Scan() {
			var req struct {
				Command   []any `json:"command"`
				RequestID int64 `json:"request_id"`
			}
			if err := json.Unmarshal(sc.Bytes(), &req); err != nil {
				continue
			}
			name := fmt.Sprint(req.Command[0])
			cmdsMu.Lock()
			receivedCmds = append(receivedCmds, name)
			cmdsMu.Unlock()

			// Inject an async event before replying to verify the client ignores events.
			_, _ = conn.Write([]byte(`{"event":"playback-restart"}` + "\n"))

			var data any
			if name == "get_property" && len(req.Command) > 1 && req.Command[1] == "time-pos" {
				data = 42.7
			}
			respBytes, _ := json.Marshal(map[string]any{
				"data":       data,
				"error":      "success",
				"request_id": req.RequestID,
			})
			_, _ = conn.Write(append(respBytes, '\n'))
			if name == "quit" {
				return
			}
		}
	}()

	mpvB := newMPVBackendWithSocket(sockPath, nil)
	if err := mpvB.LoadAndPlay("/music/song.flac", 15); err != nil {
		t.Fatalf("mpv LoadAndPlay: %v", err)
	}
	if err := mpvB.SetVolume(0.75); err != nil {
		t.Fatalf("mpv SetVolume: %v", err)
	}
	if err := mpvB.Pause(true); err != nil {
		t.Fatalf("mpv Pause: %v", err)
	}
	if pos, ok := mpvB.Position(); !ok || pos != 42 {
		t.Fatalf("mpv Position = (%d, %v), want (42, true)", pos, ok)
	}
	if err := mpvB.Clear(); err != nil {
		t.Fatalf("mpv Clear: %v", err)
	}
	if err := mpvB.Close(); err != nil {
		t.Fatalf("mpv Close: %v", err)
	}
	<-serverDone

	cmdsMu.Lock()
	gotCmds := strings.Join(receivedCmds, ",")
	cmdsMu.Unlock()
	for _, want := range []string{"loadfile", "set_property", "seek", "get_property", "playlist-clear", "stop", "quit"} {
		if !strings.Contains(gotCmds, want) {
			t.Fatalf("mpv IPC commands %q missing %q", gotCmds, want)
		}
	}

	// 3. Missing mpv binary falls back cleanly to noopBackend in NewServer without crashing.
	cfg, err := config.Load(config.LoadOptions{DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	cfg.TranscodeDir = t.TempDir()
	cfg.JukeboxBackend = "mpv"
	cfg.MPVPath = "/nonexistent/onzoku-mpv-missing"
	log, err := logging.New("error", cfg.LogFile(), 100)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = log.Close() })
	srvFallback, err := NewServer(cfg, log)
	if err != nil {
		t.Fatalf("NewServer with missing mpv should fall back cleanly, got err: %v", err)
	}
	if _, ok := srvFallback.jukebox.backend.(noopBackend); !ok {
		t.Fatalf("expected noopBackend fallback, got %T", srvFallback.jukebox.backend)
	}
	srvFallback.Shutdown()
}
