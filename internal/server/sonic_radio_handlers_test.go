package server

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/pulsar-dt/onzoku/internal/db"
	"github.com/pulsar-dt/onzoku/internal/subsonic"
)

func callSonicRadio(t *testing.T, srv *Server, method, query, apiKey string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var reader *bytes.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal body: %v", err)
		}
		reader = bytes.NewReader(raw)
	} else {
		reader = bytes.NewReader(nil)
	}
	url := "http://localhost/rest/onzoku/sonic/radio?" + testQS + "&apiKey=" + apiKey
	if query != "" {
		url += "&" + query
	}
	req, err := http.NewRequest(method, url, reader)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	srv.authenticated(subsonic.PermNone, srv.sonicRadioHandler).ServeHTTP(w, req)
	return w
}

func seedSonicRadioTrack(
	t *testing.T,
	srv *Server,
	libID int,
	id, artistID, artistName string,
	bpm, energy, brightness float64,
	mood string,
	emb []float32,
) {
	t.Helper()
	ctx := context.Background()
	if err := srv.store.Scanner.UpsertArtist(ctx, artistID, artistName, artistName); err != nil {
		t.Fatal(err)
	}
	albumID := "al-" + id
	if err := srv.store.Scanner.CreateAlbum(ctx, albumID, libID, "Album "+id, "Album "+id); err != nil {
		t.Fatal(err)
	}
	if err := srv.store.Tracks.CreateTrack(ctx, &db.TrackModel{
		ID:                 id,
		LibraryID:          sql.NullInt64{Int64: int64(libID), Valid: true},
		FolderID:           "/radio",
		Path:               "/radio/" + id + ".flac",
		Title:              "Title " + id,
		Artist:             artistName,
		ArtistID:           sql.NullString{String: artistID, Valid: true},
		Album:              "Album " + id,
		AlbumID:            sql.NullString{String: albumID, Valid: true},
		AlbumArtist:        artistName,
		SortTitle:          "Title " + id,
		SortName:           "Title " + id,
		DisplayArtist:      artistName,
		DisplayAlbumArtist: artistName,
		Suffix:             "flac",
		Duration:           200,
		Lyrics:             []byte("[]"),
	}); err != nil {
		t.Fatal(err)
	}
	if err := srv.store.Sonic.Upsert(ctx, &db.SonicEmbedding{
		MediaFileID: id,
		Embedding:   emb,
		BPM:         bpm,
		Energy:      energy,
		Brightness:  brightness,
		Mood:        mood,
	}); err != nil {
		t.Fatal(err)
	}
}

func decodeSonicRadioJSON(t *testing.T, body []byte) sonicRadioJSONEnvelope {
	t.Helper()
	var env sonicRadioJSONEnvelope
	if err := json.Unmarshal(body, &env); err != nil {
		t.Fatalf("decode sonicRadio JSON: %v\nbody=%s", err, string(body))
	}
	return env
}

func TestSonicRadioPresetsAndDescriptors(t *testing.T) {
	srv := newTestServer(t)
	_, keyA, libA := seedLibraryUser(t, srv, "radioUserA", false)
	_, keyB, libB := seedLibraryUser(t, srv, "radioUserB", false)

	// Library A tracks across different vibes & artists.
	seedSonicRadioTrack(t, srv, libA, "a-chill-1", "ar-1", "Artist One", 90, 0.35, 0.42, "chill", []float32{1, 0, 0, 0})
	seedSonicRadioTrack(t, srv, libA, "a-chill-2", "ar-1", "Artist One", 92, 0.36, 0.41, "chill", []float32{0.95, 0.05, 0, 0})
	seedSonicRadioTrack(t, srv, libA, "a-chill-3", "ar-2", "Artist Two", 88, 0.32, 0.38, "chill", []float32{0.90, 0.10, 0, 0})
	seedSonicRadioTrack(t, srv, libA, "a-chill-4", "ar-3", "Artist Three", 96, 0.40, 0.44, "chill", []float32{0.85, 0.15, 0, 0})
	seedSonicRadioTrack(t, srv, libA, "a-work-1", "ar-4", "Artist Four", 140, 0.88, 0.62, "energetic", []float32{0, 1, 0, 0})
	seedSonicRadioTrack(t, srv, libA, "a-mel-1", "ar-5", "Artist Five", 76, 0.22, 0.16, "melancholic", []float32{0, 0, 1, 0})

	// Library B track (must never leak to user A).
	seedSonicRadioTrack(t, srv, libB, "b-chill-1", "ar-b", "Artist B", 91, 0.35, 0.42, "chill", []float32{1, 0, 0, 0})

	// 1. GET with preset=chill & artistSpacing=2: Artist One should not appear consecutively.
	w := callSonicRadio(t, srv, http.MethodGet, "preset=chill&artistSpacing=2&listPresets=true", keyA, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("GET preset=chill status=%d body=%s", w.Code, w.Body.String())
	}
	env := decodeSonicRadioJSON(t, w.Body.Bytes())
	if env.SubsonicResponse.Status != "ok" || env.SubsonicResponse.SonicRadio == nil {
		t.Fatalf("unexpected response: %+v", env)
	}
	rad := env.SubsonicResponse.SonicRadio
	if rad.Preset != "chill" {
		t.Errorf("preset = %q, want chill", rad.Preset)
	}
	if len(rad.Presets) < 7 {
		t.Errorf("expected at least 7 built-in presets, got %d", len(rad.Presets))
	}
	if rad.TrackCount != 4 || len(rad.Tracks) != 4 {
		t.Fatalf("expected 4 chill tracks in libA, got %d (%+v)", rad.TrackCount, rad.Tracks)
	}
	for i, tr := range rad.Tracks {
		if tr.Entry.ID == "b-chill-1" {
			t.Fatalf("library B track leaked into user A radio results")
		}
		if i > 0 && rad.Tracks[i-1].Entry.ArtistID == tr.Entry.ArtistID {
			t.Errorf("consecutive duplicate artist %q at positions %d and %d", tr.Entry.ArtistID, i-1, i)
		}
	}

	// 2. GET with explicit numeric ranges (workout-like).
	w = callSonicRadio(t, srv, http.MethodGet, "bpmMin=130&bpmMax=150&energyMin=0.80&danceabilityMin=0.55", keyA, nil)
	env = decodeSonicRadioJSON(t, w.Body.Bytes())
	if env.SubsonicResponse.SonicRadio == nil || len(env.SubsonicResponse.SonicRadio.Tracks) != 1 || env.SubsonicResponse.SonicRadio.Tracks[0].Entry.ID != "a-work-1" {
		t.Fatalf("explicit numeric range query got %+v, want only a-work-1", env.SubsonicResponse.SonicRadio)
	}

	// 3. POST JSON body with preset=melancholy + strict valenceMax override.
	w = callSonicRadio(t, srv, http.MethodPost, "", keyA, map[string]any{
		"preset":     "melancholy",
		"valenceMax": 0.25,
		"count":      5,
	})
	env = decodeSonicRadioJSON(t, w.Body.Bytes())
	if env.SubsonicResponse.SonicRadio == nil || len(env.SubsonicResponse.SonicRadio.Tracks) != 1 || env.SubsonicResponse.SonicRadio.Tracks[0].Entry.ID != "a-mel-1" {
		t.Fatalf("POST melancholy query got %+v, want only a-mel-1", env.SubsonicResponse.SonicRadio)
	}

	// 4. Library access scoping: user A cannot request library B or use library B's seed track.
	w = callSonicRadio(t, srv, http.MethodGet, "preset=chill&libraryId="+strconv.Itoa(libB), keyA, nil)
	errEnv := decodeSubsonic(t, w.Body.Bytes())
	if errEnv.Status != "failed" || errEnv.Error == nil || errEnv.Error.Code != subsonic.ErrForbidden {
		t.Fatalf("forbidden libraryId expected ErrForbidden, got %+v", errEnv)
	}

	w = callSonicRadio(t, srv, http.MethodGet, "seedTrackId=b-chill-1", keyA, nil)
	errEnv = decodeSubsonic(t, w.Body.Bytes())
	if errEnv.Status != "failed" || errEnv.Error == nil || errEnv.Error.Code != subsonic.ErrDataNotFound {
		t.Fatalf("inaccessible seedTrackId expected ErrDataNotFound, got %+v", errEnv)
	}

	// User B sees only library B's chill track.
	w = callSonicRadio(t, srv, http.MethodGet, "preset=chill", keyB, nil)
	env = decodeSonicRadioJSON(t, w.Body.Bytes())
	if env.SubsonicResponse.SonicRadio == nil || len(env.SubsonicResponse.SonicRadio.Tracks) != 1 || env.SubsonicResponse.SonicRadio.Tracks[0].Entry.ID != "b-chill-1" {
		t.Fatalf("user B expected only b-chill-1, got %+v", env.SubsonicResponse.SonicRadio)
	}
}

func TestSonicRadioValidationErrorsAndXML(t *testing.T) {
	srv := newTestServer(t)
	_, key, libID := seedLibraryUser(t, srv, "radioValUser", false)
	seedSonicRadioTrack(t, srv, libID, "v-1", "ar-v", "Artist V", 120, 0.72, 0.68, "upbeat", []float32{1, 0, 0, 0})

	// Unknown preset -> ErrGeneric.
	w := callSonicRadio(t, srv, http.MethodGet, "preset=unknownvibe", key, nil)
	errEnv := decodeSubsonic(t, w.Body.Bytes())
	if errEnv.Status != "failed" || errEnv.Error == nil || errEnv.Error.Code != subsonic.ErrGeneric {
		t.Fatalf("unknown preset expected ErrGeneric, got %+v", errEnv)
	}

	// Invalid range bpmMin > bpmMax -> ErrGeneric.
	w = callSonicRadio(t, srv, http.MethodGet, "bpmMin=150&bpmMax=100", key, nil)
	errEnv = decodeSubsonic(t, w.Body.Bytes())
	if errEnv.Status != "failed" || errEnv.Error == nil || errEnv.Error.Code != subsonic.ErrGeneric {
		t.Fatalf("inverted bpm range expected ErrGeneric, got %+v", errEnv)
	}

	// XML response format.
	req, err := http.NewRequest(http.MethodGet, "http://localhost/rest/onzoku/sonic/radio?v=1.16.1&c=test&f=xml&apiKey="+key+"&preset=upbeat", nil)
	if err != nil {
		t.Fatal(err)
	}
	w = httptest.NewRecorder()
	srv.authenticated(subsonic.PermNone, srv.sonicRadioHandler).ServeHTTP(w, req)
	if ct := w.Header().Get("Content-Type"); !strings.Contains(ct, "text/xml") {
		t.Fatalf("expected text/xml content type, got %q", ct)
	}
	if !strings.Contains(w.Body.String(), "<sonicRadio") || !strings.Contains(w.Body.String(), "v-1") {
		t.Fatalf("unexpected XML body: %s", w.Body.String())
	}
}
