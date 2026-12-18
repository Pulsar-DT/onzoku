package server

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pulsar-dt/onzoku/internal/db"
	"github.com/pulsar-dt/onzoku/internal/types"
)

func TestSearch3QuotedEmptyAndPastTenThousandOffset(t *testing.T) {
	srv := newTestServer(t)
	defer srv.Shutdown()

	_, apiKey, libID := seedLibraryUser(t, srv, "syncuser", false)
	trackID, _, _ := seedSingleTrack(t, srv, libID)

	// OpenSubsonic full-library sync uses query="" (literal two double quotes).
	sr := callREST(t, srv, http.MethodGet, "search3.view?apiKey="+apiKey+"&"+testQS+`&query=%22%22&songCount=10&songOffset=0`)
	if sr.Status != "ok" || sr.SearchResult3 == nil || len(sr.SearchResult3.Song) != 1 || sr.SearchResult3.Song[0].ID != trackID {
		t.Fatalf(`search3 query="" got %+v, want track %q`, sr.SearchResult3, trackID)
	}

	// Offset > 10000 is not silently clamped back to 10000 (returns empty cleanly).
	srPast := callREST(t, srv, http.MethodGet, "search3.view?apiKey="+apiKey+"&"+testQS+`&query=%22%22&songCount=10&songOffset=15000`)
	if srPast.Status != "ok" || srPast.SearchResult3 == nil || len(srPast.SearchResult3.Song) != 0 {
		t.Fatalf("search3 offset=15000 expected 0 songs, got %+v", srPast.SearchResult3)
	}
}

func TestBrowsingRelativePathsParentsContentTypesAndIndexes(t *testing.T) {
	srv := newTestServer(t)
	defer srv.Shutdown()
	ctx := context.Background()

	_, apiKey, libID := seedLibraryUser(t, srv, "browser", false)
	libs, err := srv.store.Scanner.ListLibraries(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var libPath string
	for _, l := range libs {
		if l.ID == libID {
			libPath = l.Path
			break
		}
	}

	artistDir := filepath.Join(libPath, "Daft Punk")
	albumDir := filepath.Join(artistDir, "Discovery")
	if err := srv.store.Scanner.UpsertFolder(ctx, artistDir, libID, libPath, "Daft Punk"); err != nil {
		t.Fatal(err)
	}
	if err := srv.store.Scanner.UpsertFolder(ctx, albumDir, libID, artistDir, "Discovery"); err != nil {
		t.Fatal(err)
	}

	seedTrack := func(id, suffix string) {
		t.Helper()
		tm := &db.TrackModel{
			ID:        id,
			LibraryID: sql.NullInt64{Int64: int64(libID), Valid: true},
			FolderID:  albumDir,
			Path:      filepath.Join(albumDir, id+"."+suffix),
			Title:     "Song " + id,
			Artist:    "Daft Punk",
			Album:     "Discovery",
			Suffix:    suffix,
			Duration:  180,
			Size:      1024,
			Lyrics:    []byte("[]"),
		}
		if err := srv.store.Tracks.CreateTrack(ctx, tm); err != nil {
			t.Fatal(err)
		}
	}
	seedTrack("tr-mp3", "mp3")
	seedTrack("tr-m4a", "m4a")
	seedTrack("tr-ogg", "ogg")
	seedTrack("tr-opus", "opus")
	seedTrack("tr-wav", "wav")

	// 1. getIndexes populates alphabetical Index[].Artist[] buckets cleanly.
	idxResp := callREST(t, srv, http.MethodGet, "getIndexes.view?apiKey="+apiKey+"&"+testQS)
	if idxResp.Status != "ok" || idxResp.Indexes == nil || len(idxResp.Indexes.Index) != 1 {
		t.Fatalf("getIndexes got %+v", idxResp.Indexes)
	}
	bucket := idxResp.Indexes.Index[0]
	if bucket.Name != "D" || len(bucket.Artist) != 1 || bucket.Artist[0].ID != artistDir || bucket.Artist[0].Name != "Daft Punk" {
		t.Fatalf("unexpected index bucket: %+v", bucket)
	}

	// 2. getMusicDirectory sets Directory.Parent and relative Child.Path + Child.Parent + ContentType.
	dirResp := callREST(t, srv, http.MethodGet, "getMusicDirectory.view?apiKey="+apiKey+"&"+testQS+"&id="+albumDir)
	if dirResp.Status != "ok" || dirResp.Directory == nil {
		t.Fatalf("getMusicDirectory failed: %+v", dirResp.Error)
	}
	if dirResp.Directory.Parent != artistDir {
		t.Fatalf("Directory.Parent = %q, want %q", dirResp.Directory.Parent, artistDir)
	}
	wantCT := map[string]string{
		"tr-mp3":  "audio/mpeg",
		"tr-m4a":  "audio/mp4",
		"tr-ogg":  "audio/ogg",
		"tr-opus": "audio/ogg",
		"tr-wav":  "audio/wav",
	}
	if len(dirResp.Directory.Child) != len(wantCT) {
		t.Fatalf("expected %d children, got %d", len(wantCT), len(dirResp.Directory.Child))
	}
	for _, ch := range dirResp.Directory.Child {
		if ch.Parent != albumDir {
			t.Fatalf("Child[%s].Parent = %q, want %q", ch.ID, ch.Parent, albumDir)
		}
		if strings.HasPrefix(ch.Path, libPath) || strings.HasPrefix(ch.Path, "/") {
			t.Fatalf("Child[%s].Path leaked host path %q", ch.ID, ch.Path)
		}
		if !strings.HasPrefix(ch.Path, "Daft Punk/Discovery/") {
			t.Fatalf("Child[%s].Path = %q, want Daft Punk/Discovery/...", ch.ID, ch.Path)
		}
		if ch.ContentType != wantCT[ch.ID] {
			t.Fatalf("Child[%s].ContentType = %q, want %q", ch.ID, ch.ContentType, wantCT[ch.ID])
		}
	}
}

func TestJukeboxStatusGainFloatAndTranscodeLimitations(t *testing.T) {
	srv := newTestServer(t)
	defer srv.Shutdown()

	_, apiKey, _ := seedLibraryUser(t, srv, "juker", false)

	gainResp := callREST(t, srv, http.MethodGet, "jukeboxControl.view?apiKey="+apiKey+"&"+testQS+"&action=setGain&gain=0.42")
	if gainResp.Status != "ok" || gainResp.JukeboxStatus == nil {
		t.Fatalf("jukeboxControl setGain failed: %+v", gainResp)
	}
	if gainResp.JukeboxStatus.Gain != 0.42 {
		t.Fatalf("JukeboxStatus.Gain = %v, want 0.42", gainResp.JukeboxStatus.Gain)
	}

	// DirectPlayProfiles.MaxAudioChannels and CodecProfiles.Limitations enforcement.
	stereoHiRes := &db.TrackModel{Suffix: "m4a", Channels: 2, SampleRate: 96000, BitDepth: 24, BitRate: 1500}
	surround := &db.TrackModel{Suffix: "flac", Channels: 6, SampleRate: 48000, BitDepth: 16, BitRate: 2500}

	info := &types.ClientInfo{
		DirectPlayProfiles: []types.DirectPlayProfile{
			{
				Protocols:        []string{"http"},
				Containers:       []string{"mp4", "flac"},
				AudioCodecs:      []string{"alac", "aac", "flac"},
				MaxAudioChannels: 2,
			},
		},
		CodecProfiles: []types.CodecProfile{
			{
				Type: "AudioCodec",
				Name: "alac",
				Limitations: []types.Limitation{
					{Name: "audioSamplerate", Comparison: "lessThanEqual", Values: []string{"48000"}},
				},
			},
		},
	}

	// 6-channel FLAC exceeds MaxAudioChannels=2.
	if srv.clientCanDirectPlay(info, surround, "flac", "flac", 2500000) {
		t.Fatal("expected 6ch track to fail MaxAudioChannels=2 direct play check")
	}
	// 96kHz 24-bit .m4a is detected as ALAC (bitDepth > 0) and fails audioSamplerate<=48000.
	tdReq := httptest.NewRequest(http.MethodPost, "http://localhost/rest/getTranscodeDecision.view?mediaType=song&mediaId=t1", nil)
	_ = tdReq.ParseForm()
	dec := srv.decideTranscode(tdReq, stereoHiRes, info)
	if dec.CanDirectPlay || dec.SourceStream == nil || dec.SourceStream.Codec != "alac" {
		t.Fatalf("expected 96kHz 24-bit ALAC .m4a to fail audioSamplerate<=48000 limitation, decision=%+v", dec)
	}
	// 44.1kHz 16-bit ALAC .m4a satisfies limitations and direct-plays.
	cdALAC := &db.TrackModel{Suffix: "m4a", Channels: 2, SampleRate: 44100, BitDepth: 16, BitRate: 900}
	if !srv.clientCanDirectPlay(info, cdALAC, "mp4", "alac", 900000) {
		t.Fatal("expected 44.1kHz stereo ALAC to pass direct play check")
	}
}

func TestSmartPlaylistPreviewAndM3UExportImport(t *testing.T) {
	srv := newTestServer(t)
	defer srv.Shutdown()
	ctx := context.Background()

	// Seed two users with disjoint libraries (both have PermPlaylist).
	u1ID, key1, lib1 := seedLibraryUser(t, srv, "m3uuser1", false)
	_, key2, lib2 := seedLibraryUser(t, srv, "m3uuser2", false)
	for _, uname := range []string{"m3uuser1", "m3uuser2"} {
		u, err := srv.store.Users.GetUserByUsername(ctx, uname)
		if err != nil {
			t.Fatal(err)
		}
		u.RolePlaylist = true
		if err := srv.store.Users.UpdateUser(ctx, u); err != nil {
			t.Fatal(err)
		}
	}
	srv.clearAuthCache()

	libs, _ := srv.store.Scanner.ListLibraries(ctx)
	var lib1Path, lib2Path string
	for _, l := range libs {
		switch l.ID {
		case lib1:
			lib1Path = l.Path
		case lib2:
			lib2Path = l.Path
		}
	}

	seedTrack := func(id string, lib int, root, rel, artist, title string, dur float64) {
		t.Helper()
		tm := &db.TrackModel{
			ID:        id,
			LibraryID: sql.NullInt64{Int64: int64(lib), Valid: true},
			FolderID:  filepath.Dir(filepath.Join(root, rel)),
			Path:      filepath.Join(root, rel),
			Title:     title,
			Artist:    artist,
			Album:     "Test Album",
			Genre:     "Synthwave",
			Suffix:    strings.TrimPrefix(filepath.Ext(rel), "."),
			Duration:  dur,
			BitRate:   900,
			Size:      2048,
			Lyrics:    []byte("[]"),
		}
		if err := srv.store.Tracks.CreateTrack(ctx, tm); err != nil {
			t.Fatal(err)
		}
	}

	seedTrack("u1-t1", lib1, lib1Path, "Artist A/Album 1/01 Sunrise.flac", "Artist A", "Sunrise", 205)
	seedTrack("u1-t2", lib1, lib1Path, "Artist B/Album 2/02 Midnight.mp3", "Artist B", "Midnight", 180)
	seedTrack("u1-t3", lib1, lib1Path, "Artist C/Album 3/shared.ogg", "Artist C", "Ocean", 220)
	seedTrack("u1-t4", lib1, lib1Path, "Artist D/Album 4/shared.ogg", "Artist D", "Forest", 210)
	seedTrack("u2-secret", lib2, lib2Path, "Hidden/Secret/01 Vault.flac", "Secret Artist", "Vault", 300)

	router := srv.Router()

	// 1. Smart Playlist Preview endpoint evaluates without saving.
	previewBody, _ := json.Marshal(map[string]any{
		"rules": map[string]any{
			"match": "all",
			"conditions": []map[string]any{
				{"field": "genre", "op": "is", "value": "Synthwave"},
				{"field": "duration", "op": "gte", "value": 200},
			},
		},
		"sortBy":      "duration_desc",
		"sampleLimit": 2,
	})
	prevReq := httptest.NewRequest(http.MethodPost, "http://localhost/rest/onzoku/smartPlaylist/preview?apiKey="+key1+"&"+testQS, bytes.NewReader(previewBody))
	prevReq.Header.Set("Content-Type", "application/json")
	prevW := httptest.NewRecorder()
	router.ServeHTTP(prevW, prevReq)
	if prevW.Code != http.StatusOK {
		t.Fatalf("smartPlaylist/preview status=%d body=%s", prevW.Code, prevW.Body.String())
	}
	var prevResp struct {
		TotalCount   int           `json:"totalCount"`
		SampleTracks []types.Child `json:"sampleTracks"`
	}
	if err := json.Unmarshal(prevW.Body.Bytes(), &prevResp); err != nil {
		t.Fatalf("decode preview: %v", err)
	}
	if prevResp.TotalCount != 3 || len(prevResp.SampleTracks) != 2 || prevResp.SampleTracks[0].ID != "u1-t3" || prevResp.SampleTracks[1].ID != "u1-t4" {
		t.Fatalf("unexpected preview resp: %+v", prevResp)
	}
	// Ensure nothing was persisted.
	savedSmart, err := srv.store.SmartPlaylists.ListByUser(ctx, u1ID)
	if err != nil || len(savedSmart) != 0 {
		t.Fatalf("preview should not save smart playlist, got %d", len(savedSmart))
	}

	// 2. Import M3U8 via JSON matching by: relative path, filename, #EXTINF artist+title, and ignoring unauthorized lib2 track.
	m3uText := strings.Join([]string{
		"#EXTM3U",
		"#PLAYLIST:Night Drive",
		"#EXTINF:205,Artist A - Sunrise",
		`Artist A\Album 1\01 Sunrise.flac`,
		"#EXTINF:210,Artist D - Forest",
		"Album 4/shared.ogg",
		"#EXTINF:180,Artist B - Midnight",
		"/nonexistent/drive/missing_name.mp3",
		"#EXTINF:300,Secret Artist - Vault",
		"Hidden/Secret/01 Vault.flac",
		"#EXTINF:99,Ghost - Missing",
		"Missing/NoSuchSong.flac",
	}, "\n")

	importJSON, _ := json.Marshal(map[string]any{
		"content": m3uText,
		"public":  false,
	})
	impReq := httptest.NewRequest(http.MethodPost, "http://localhost/rest/onzoku/playlist/import.m3u8?apiKey="+key1+"&"+testQS, bytes.NewReader(importJSON))
	impReq.Header.Set("Content-Type", "application/json")
	impW := httptest.NewRecorder()
	router.ServeHTTP(impW, impReq)
	if impW.Code != http.StatusCreated {
		t.Fatalf("import.m3u8 status=%d body=%s", impW.Code, impW.Body.String())
	}
	var impResp struct {
		OK             bool              `json:"ok"`
		Created        bool              `json:"created"`
		Playlist       types.Playlist    `json:"playlist"`
		TotalEntries   int               `json:"totalEntries"`
		MatchedCount   int               `json:"matchedCount"`
		UnmatchedCount int               `json:"unmatchedCount"`
		Tracks         []types.Child     `json:"tracks"`
	}
	if err := json.Unmarshal(impW.Body.Bytes(), &impResp); err != nil {
		t.Fatalf("decode import resp: %v", err)
	}
	if !impResp.OK || !impResp.Created || impResp.Playlist.Name != "Night Drive" {
		t.Fatalf("unexpected import metadata: %+v", impResp)
	}
	if impResp.TotalEntries != 5 || impResp.MatchedCount != 3 || impResp.UnmatchedCount != 2 {
		t.Fatalf("expected total=5 matched=3 unmatched=2, got %+v", impResp)
	}
	if impResp.Tracks[0].ID != "u1-t1" || impResp.Tracks[1].ID != "u1-t4" || impResp.Tracks[2].ID != "u1-t2" {
		t.Fatalf("unexpected matched track order: %+v", impResp.Tracks)
	}

	// 3. Export M3U8 verifies #EXTM3U, #PLAYLIST, #EXTINF and relative track paths, and forbids u2 on private playlist.
	expForbiddenReq := httptest.NewRequest(http.MethodGet, "http://localhost/rest/onzoku/playlist/export.m3u8?apiKey="+key2+"&"+testQS+"&id="+impResp.Playlist.ID, nil)
	expForbiddenW := httptest.NewRecorder()
	router.ServeHTTP(expForbiddenW, expForbiddenReq)
	if expForbiddenW.Code != http.StatusForbidden {
		t.Fatalf("expected 403 exporting private playlist of another user, got %d", expForbiddenW.Code)
	}

	expReq := httptest.NewRequest(http.MethodGet, "http://localhost/rest/onzoku/playlist/export.m3u8?apiKey="+key1+"&"+testQS+"&id="+impResp.Playlist.ID, nil)
	expW := httptest.NewRecorder()
	router.ServeHTTP(expW, expReq)
	if expW.Code != http.StatusOK {
		t.Fatalf("export.m3u8 status=%d body=%s", expW.Code, expW.Body.String())
	}
	if ct := expW.Header().Get("Content-Type"); !strings.Contains(ct, "mpegurl") {
		t.Fatalf("unexpected Content-Type %q", ct)
	}
	exported := expW.Body.String()
	for _, want := range []string{
		"#EXTM3U",
		"#PLAYLIST:Night Drive",
		"#EXTINF:205,Artist A - Sunrise",
		"Artist A/Album 1/01 Sunrise.flac",
		"#EXTINF:210,Artist D - Forest",
		"Artist D/Album 4/shared.ogg",
		"#EXTINF:180,Artist B - Midnight",
		"Artist B/Album 2/02 Midnight.mp3",
	} {
		if !strings.Contains(exported, want) {
			t.Fatalf("exported M3U8 missing %q:\n%s", want, exported)
		}
	}
	if strings.Contains(exported, lib1Path) {
		t.Fatalf("exported M3U8 leaked host library root %q:\n%s", lib1Path, exported)
	}

	// 4. Multipart M3U8 append mode into the existing playlist.
	var mpBuf bytes.Buffer
	mw := multipart.NewWriter(&mpBuf)
	fw, err := mw.CreateFormFile("file", "append.m3u8")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = fw.Write([]byte("#EXTM3U\nArtist C/Album 3/shared.ogg\n"))
	_ = mw.WriteField("playlistId", impResp.Playlist.ID)
	_ = mw.WriteField("mode", "append")
	_ = mw.Close()

	appReq := httptest.NewRequest(http.MethodPost, "http://localhost/rest/onzoku/playlist/import.m3u8?apiKey="+key1+"&"+testQS, &mpBuf)
	appReq.Header.Set("Content-Type", mw.FormDataContentType())
	appW := httptest.NewRecorder()
	router.ServeHTTP(appW, appReq)
	if appW.Code != http.StatusOK {
		t.Fatalf("multipart append import status=%d body=%s", appW.Code, appW.Body.String())
	}
	var appResp struct {
		Created bool          `json:"created"`
		Tracks  []types.Child `json:"tracks"`
	}
	if err := json.Unmarshal(appW.Body.Bytes(), &appResp); err != nil {
		t.Fatal(err)
	}
	if appResp.Created || len(appResp.Tracks) != 4 || appResp.Tracks[3].ID != "u1-t3" {
		t.Fatalf("expected append to yield 4 tracks ending with u1-t3, got %+v", appResp)
	}

	// 5. Smart playlist export.m3u8 works too.
	sp := &db.SmartPlaylistModel{
		ID:     "sp-exp",
		UserID: u1ID,
		Name:   "Smart Night",
		Rules: db.SmartPlaylistRules{
			Match:      "all",
			Conditions: []db.SmartPlaylistCondition{{Field: "genre", Op: "is", Value: "Synthwave"}},
		},
		SortBy: "title",
	}
	if err := srv.store.SmartPlaylists.Create(ctx, sp); err != nil {
		t.Fatal(err)
	}
	spExpReq := httptest.NewRequest(http.MethodGet, "http://localhost/rest/onzoku/playlist/export.m3u8?apiKey="+key1+"&"+testQS+"&id="+db.SmartPlaylistIDPrefix+"sp-exp", nil)
	spExpW := httptest.NewRecorder()
	router.ServeHTTP(spExpW, spExpReq)
	if spExpW.Code != http.StatusOK || !strings.Contains(spExpW.Body.String(), "#PLAYLIST:Smart Night") || !strings.Contains(spExpW.Body.String(), "Artist A/Album 1/01 Sunrise.flac") {
		t.Fatalf("smart playlist M3U8 export failed: code=%d body=%s", spExpW.Code, spExpW.Body.String())
	}
	_ = time.Now()
}
