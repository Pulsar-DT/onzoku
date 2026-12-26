package server

import (
	"context"
	"database/sql"
	"html"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/pulsar-dt/onzoku/internal/db"
	"github.com/pulsar-dt/onzoku/internal/subsonic"
)

var (
	ogMetaPropRe = regexp.MustCompile(`<meta\s+property="([^"]+)"\s+content="([^"]*)">`)
	ogMetaNameRe = regexp.MustCompile(`<meta\s+name="([^"]+)"\s+content="([^"]*)">`)
)

func parseShareMetaTags(body string) map[string]string {
	tags := make(map[string]string)
	for _, m := range ogMetaPropRe.FindAllStringSubmatch(body, -1) {
		tags[m[1]] = html.UnescapeString(m[2])
	}
	for _, m := range ogMetaNameRe.FindAllStringSubmatch(body, -1) {
		tags[m[1]] = html.UnescapeString(m[2])
	}
	return tags
}

func seedShareOGTrack(t *testing.T, srv *Server, libID int, id, title, artist, albumID, albumName, embedArt string, year int, duration float64) {
	t.Helper()
	ctx := context.Background()
	now := time.Now()
	tm := &db.TrackModel{
		ID:                 id,
		LibraryID:          sql.NullInt64{Int64: int64(libID), Valid: true},
		FolderID:           "/lib/og",
		Path:               "/lib/og/" + id + ".flac",
		EmbedArtPath:       embedArt,
		Title:              title,
		Artist:             artist,
		DisplayArtist:      artist,
		Album:              albumName,
		AlbumID:            sql.NullString{String: albumID, Valid: albumID != ""},
		AlbumArtist:        artist,
		DisplayAlbumArtist: artist,
		Genre:              "Electronic",
		Year:               year,
		TrackNumber:        1,
		DiscNumber:         1,
		SortTitle:          title,
		SortName:           title,
		Suffix:             "flac",
		Size:               2048,
		Duration:           duration,
		BitRate:            900,
		SampleRate:         44100,
		Channels:           2,
		BitDepth:           16,
		BirthTime:          sql.NullTime{Time: now, Valid: true},
		Lyrics:             []byte("[]"),
	}
	if err := srv.store.Tracks.CreateTrack(ctx, tm); err != nil {
		t.Fatalf("CreateTrack(%s): %v", id, err)
	}
}

func TestShareOGTrackAlbumPlaylistTags(t *testing.T) {
	srv := newTestServer(t)
	srv.config.PublicURL = "https://music.example.com"
	ctx := context.Background()
	ownerID, _, libID := seedLibraryUser(t, srv, "ogowner", false)

	artDir := t.TempDir()
	trackArt := filepath.Join(artDir, "track.jpg")
	if err := os.WriteFile(trackArt, makeTestJPEG(t, 64, 64), 0o644); err != nil {
		t.Fatal(err)
	}

	albumA := subsonic.GenerateID()
	if err := srv.store.Scanner.CreateAlbum(ctx, albumA, libID, "Midnight Echoes", "Midnight Echoes"); err != nil {
		t.Fatal(err)
	}
	albumB := subsonic.GenerateID()
	if err := srv.store.Scanner.CreateAlbum(ctx, albumB, libID, "Solar Drift", "Solar Drift"); err != nil {
		t.Fatal(err)
	}

	t1 := "tr-" + subsonic.GenerateID()
	t2 := "tr-" + subsonic.GenerateID()
	t3 := "tr-" + subsonic.GenerateID()
	seedShareOGTrack(t, srv, libID, t1, "Starlight", "Nova Pulse", albumA, "Midnight Echoes", trackArt, 2024, 215)
	seedShareOGTrack(t, srv, libID, t2, "Moonbeam", "Nova Pulse", albumA, "Midnight Echoes", trackArt, 2024, 185)
	seedShareOGTrack(t, srv, libID, t3, "Sunburst", "Helios", albumB, "Solar Drift", "", 2025, 240)

	future := time.Now().Add(24 * time.Hour)

	trackShareID := "sh-track-" + subsonic.GenerateID()
	if err := srv.store.Interactions.CreateShare(ctx, ownerID, trackShareID, "Check this song", "", &future, []string{t1}); err != nil {
		t.Fatal(err)
	}
	albumShareID := "sh-album-" + subsonic.GenerateID()
	if err := srv.store.Interactions.CreateShare(ctx, ownerID, albumShareID, "", "", &future, []string{t1, t2}); err != nil {
		t.Fatal(err)
	}
	playlistShareID := "sh-pl-" + subsonic.GenerateID()
	if err := srv.store.Interactions.CreateShare(ctx, ownerID, playlistShareID, "Late Night Mix", "", &future, []string{t1, t3}); err != nil {
		t.Fatal(err)
	}
	noArtTrackShareID := "sh-noart-" + subsonic.GenerateID()
	if err := srv.store.Interactions.CreateShare(ctx, ownerID, noArtTrackShareID, "", "", &future, []string{t3}); err != nil {
		t.Fatal(err)
	}

	t.Run("track share", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "https://music.example.com/share/"+trackShareID, nil)
		rec := httptest.NewRecorder()
		srv.Router().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", rec.Code)
		}
		tags := parseShareMetaTags(rec.Body.String())
		if tags["og:type"] != "music.song" {
			t.Errorf("og:type = %q, want music.song", tags["og:type"])
		}
		if tags["og:title"] != "Starlight — Nova Pulse" {
			t.Errorf("og:title = %q, want %q", tags["og:title"], "Starlight — Nova Pulse")
		}
		if !strings.Contains(tags["og:description"], "Midnight Echoes") || !strings.Contains(tags["og:description"], "3:35") {
			t.Errorf("og:description = %q, want album and duration", tags["og:description"])
		}
		wantURL := "https://music.example.com/share/" + trackShareID
		if tags["og:url"] != wantURL {
			t.Errorf("og:url = %q, want %q", tags["og:url"], wantURL)
		}
		if tags["og:site_name"] != subsonic.ServerName {
			t.Errorf("og:site_name = %q, want %q", tags["og:site_name"], subsonic.ServerName)
		}
		wantImg := "https://music.example.com/rest/publicCover.view?share=" + trackShareID + "&id=mf-" + t1 + "&size=600"
		if tags["og:image"] != wantImg {
			t.Errorf("og:image = %q, want %q", tags["og:image"], wantImg)
		}
		if tags["twitter:card"] != "summary_large_image" {
			t.Errorf("twitter:card = %q, want summary_large_image", tags["twitter:card"])
		}
		if tags["twitter:title"] != tags["og:title"] || tags["twitter:description"] != tags["og:description"] || tags["twitter:image"] != wantImg {
			t.Errorf("twitter tags mismatch: %+v", tags)
		}
	})

	t.Run("album share", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "https://music.example.com/share/"+albumShareID, nil)
		rec := httptest.NewRecorder()
		srv.Router().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", rec.Code)
		}
		tags := parseShareMetaTags(rec.Body.String())
		if tags["og:type"] != "music.album" {
			t.Errorf("og:type = %q, want music.album", tags["og:type"])
		}
		if tags["og:title"] != "Midnight Echoes — Nova Pulse" {
			t.Errorf("og:title = %q, want %q", tags["og:title"], "Midnight Echoes — Nova Pulse")
		}
		if !strings.Contains(tags["og:description"], "2 tracks") || !strings.Contains(tags["og:description"], "6:40") || !strings.Contains(tags["og:description"], "2024") {
			t.Errorf("og:description = %q, want track count, duration, and year", tags["og:description"])
		}
		if tags["og:image"] == "" || tags["twitter:image"] != tags["og:image"] {
			t.Errorf("expected og:image and matching twitter:image, got %q / %q", tags["og:image"], tags["twitter:image"])
		}
		if tags["twitter:card"] != "summary_large_image" {
			t.Errorf("twitter:card = %q, want summary_large_image", tags["twitter:card"])
		}
	})

	t.Run("playlist share", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "https://music.example.com/share/"+playlistShareID, nil)
		rec := httptest.NewRecorder()
		srv.Router().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", rec.Code)
		}
		tags := parseShareMetaTags(rec.Body.String())
		if tags["og:type"] != "music.playlist" {
			t.Errorf("og:type = %q, want music.playlist", tags["og:type"])
		}
		if tags["og:title"] != "Late Night Mix" {
			t.Errorf("og:title = %q, want %q", tags["og:title"], "Late Night Mix")
		}
		if !strings.Contains(tags["og:description"], "2 tracks") || !strings.Contains(tags["og:description"], "Nova Pulse") || !strings.Contains(tags["og:description"], "Helios") {
			t.Errorf("og:description = %q, want track count and featured artists", tags["og:description"])
		}
		if tags["og:image"] == "" {
			t.Errorf("expected og:image from first track with artwork")
		}
		if tags["twitter:card"] != "summary_large_image" {
			t.Errorf("twitter:card = %q, want summary_large_image", tags["twitter:card"])
		}
	})

	t.Run("track without artwork uses summary twitter card", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "https://music.example.com/share/"+noArtTrackShareID, nil)
		rec := httptest.NewRecorder()
		srv.Router().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", rec.Code)
		}
		tags := parseShareMetaTags(rec.Body.String())
		if tags["og:image"] != "" || tags["twitter:image"] != "" {
			t.Errorf("expected no image tags when artwork missing, got og:image=%q twitter:image=%q", tags["og:image"], tags["twitter:image"])
		}
		if tags["twitter:card"] != "summary" {
			t.Errorf("twitter:card = %q, want summary", tags["twitter:card"])
		}
	})

	t.Run("bundled SPA injects OG and Twitter meta tags", func(t *testing.T) {
		webDir := t.TempDir()
		const spaHTML = "<!doctype html><html><head><title>Kikite</title></head><body>kikite-spa-root</body></html>"
		if err := os.WriteFile(filepath.Join(webDir, "index.html"), []byte(spaHTML), 0o644); err != nil {
			t.Fatal(err)
		}
		srv.config.WebDir = webDir
		defer func() { srv.config.WebDir = "" }()

		req := httptest.NewRequest(http.MethodGet, "https://music.example.com/share/"+trackShareID, nil)
		req.Header.Set("Accept-Encoding", "gzip, br")
		rec := httptest.NewRecorder()
		srv.Router().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", rec.Code)
		}
		body := rec.Body.String()
		if !strings.Contains(body, "kikite-spa-root") {
			t.Fatalf("expected SPA body preserved, got %q", body)
		}
		tags := parseShareMetaTags(body)
		if tags["og:title"] != "Starlight — Nova Pulse" || tags["og:type"] != "music.song" {
			t.Errorf("SPA OG tags missing or wrong: %+v", tags)
		}
		if tags["twitter:card"] != "summary_large_image" || tags["twitter:image"] == "" {
			t.Errorf("SPA twitter tags missing or wrong: %+v", tags)
		}

		// HEAD request should also succeed with empty body.
		headReq := httptest.NewRequest(http.MethodHead, "https://music.example.com/share/"+trackShareID, nil)
		headRec := httptest.NewRecorder()
		srv.Router().ServeHTTP(headRec, headReq)
		if headRec.Code != http.StatusOK {
			t.Fatalf("HEAD status = %d, want 200", headRec.Code)
		}
		if headRec.Body.Len() != 0 {
			t.Fatalf("HEAD body len = %d, want 0", headRec.Body.Len())
		}
	})
}

func TestShareOGXSSEscaping(t *testing.T) {
	srv := newTestServer(t)
	srv.config.PublicURL = "https://music.example.com"
	ctx := context.Background()
	ownerID, _, libID := seedLibraryUser(t, srv, "xssowner", false)

	xssTitle := `Song "><script>alert('xss')</script>`
	xssArtist := `A & B "Live" <img src=x onerror=alert(1)>`
	xssAlbum := `Album</head><script>evil()</script>`
	xssDesc := "Check \"this\" &\n<script>boom()</script>"

	albumID := subsonic.GenerateID()
	if err := srv.store.Scanner.CreateAlbum(ctx, albumID, libID, xssAlbum, xssAlbum); err != nil {
		t.Fatal(err)
	}
	tid := "tr-xss-" + subsonic.GenerateID()
	seedShareOGTrack(t, srv, libID, tid, xssTitle, xssArtist, albumID, xssAlbum, "", 2025, 120)

	future := time.Now().Add(24 * time.Hour)
	shareID := "sh-xss-" + subsonic.GenerateID()
	if err := srv.store.Interactions.CreateShare(ctx, ownerID, shareID, xssDesc, "", &future, []string{tid}); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodGet, "https://music.example.com/share/"+shareID, nil)
	rec := httptest.NewRecorder()
	srv.Router().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	body := rec.Body.String()
	if strings.Contains(body, "<script>") || strings.Contains(body, "<img src=x") {
		t.Fatalf("unescaped HTML/script tag leaked into share page:\n%s", body)
	}

	tags := parseShareMetaTags(body)
	wantTitle := xssTitle + " — " + xssArtist
	if tags["og:title"] != wantTitle {
		t.Errorf("og:title round-trip = %q, want %q", tags["og:title"], wantTitle)
	}
	if tags["twitter:title"] != wantTitle {
		t.Errorf("twitter:title round-trip = %q, want %q", tags["twitter:title"], wantTitle)
	}
	if strings.Contains(tags["og:description"], "\n") {
		t.Errorf("og:description should sanitize newlines, got %q", tags["og:description"])
	}
}

func TestShareOGProtectedExpiredAndMissingFallbacks(t *testing.T) {
	srv := newTestServer(t)
	srv.config.PublicURL = "https://music.example.com"
	ctx := context.Background()
	ownerID, _, libID := seedLibraryUser(t, srv, "privowner", false)

	artPath := filepath.Join(t.TempDir(), "secret.jpg")
	if err := os.WriteFile(artPath, makeTestJPEG(t, 64, 64), 0o644); err != nil {
		t.Fatal(err)
	}
	secretTrackID := "tr-sec-" + subsonic.GenerateID()
	seedShareOGTrack(t, srv, libID, secretTrackID, "Top Secret Unreleased Track", "Hidden Artist", "", "Vault Album", artPath, 2025, 300)

	past := time.Now().Add(-time.Hour)
	future := time.Now().Add(24 * time.Hour)

	expiredID := "sh-exp-" + subsonic.GenerateID()
	if err := srv.store.Interactions.CreateShare(ctx, ownerID, expiredID, "Secret Expired Desc", "", &past, []string{secretTrackID}); err != nil {
		t.Fatal(err)
	}
	protectedID := "sh-pw-" + subsonic.GenerateID()
	if err := srv.store.Interactions.CreateShare(ctx, ownerID, protectedID, "Secret Protected Desc", HashSharePassword("s3cr3t"), &future, []string{secretTrackID}); err != nil {
		t.Fatal(err)
	}
	revokedID := "sh-rev-" + subsonic.GenerateID()
	if err := srv.store.Interactions.CreateShare(ctx, ownerID, revokedID, "Secret Revoked Desc", "", &future, []string{secretTrackID}); err != nil {
		t.Fatal(err)
	}
	if err := srv.store.Interactions.DeleteShare(ctx, revokedID); err != nil {
		t.Fatal(err)
	}
	missingID := "sh-missing-" + subsonic.GenerateID()

	assertNoLeaks := func(t *testing.T, body string) {
		t.Helper()
		for _, secret := range []string{"Top Secret Unreleased Track", "Hidden Artist", "Vault Album", "Secret Expired Desc", "Secret Revoked Desc", "publicCover.view"} {
			if strings.Contains(body, secret) {
				t.Errorf("response leaked private info %q in body:\n%s", secret, body)
			}
		}
	}

	for _, tc := range []struct {
		name string
		id   string
	}{
		{"expired", expiredID},
		{"revoked", revokedID},
		{"nonexistent", missingID},
	} {
		t.Run("standalone_"+tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "https://music.example.com/share/"+tc.id, nil)
			rec := httptest.NewRecorder()
			srv.Router().ServeHTTP(rec, req)
			if rec.Code != http.StatusNotFound {
				t.Fatalf("status = %d, want 404", rec.Code)
			}
			body := rec.Body.String()
			assertNoLeaks(t, body)
			tags := parseShareMetaTags(body)
			if tags["og:title"] == "" || tags["og:description"] == "" || tags["og:type"] != "website" {
				t.Errorf("expected fallback OG tags, got %+v", tags)
			}
			if tags["og:site_name"] != subsonic.ServerName {
				t.Errorf("og:site_name = %q, want %q", tags["og:site_name"], subsonic.ServerName)
			}
			if tags["og:url"] != "https://music.example.com/share/"+tc.id {
				t.Errorf("og:url = %q", tags["og:url"])
			}
			if tags["og:image"] != "" || tags["twitter:image"] != "" {
				t.Errorf("fallback share must not emit image tags, got %+v", tags)
			}
			if tags["twitter:card"] != "summary" {
				t.Errorf("twitter:card = %q, want summary", tags["twitter:card"])
			}
		})
	}

	t.Run("password protected share emits generic card without leaking track metadata", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "https://music.example.com/share/"+protectedID, nil)
		rec := httptest.NewRecorder()
		srv.Router().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", rec.Code)
		}
		body := rec.Body.String()
		for _, secret := range []string{"Top Secret Unreleased Track", "Hidden Artist", "Vault Album"} {
			if strings.Contains(body, secret) {
				t.Errorf("protected share leaked %q", secret)
			}
		}
		tags := parseShareMetaTags(body)
		if tags["og:title"] != "Protected "+subsonic.ServerName+" Share" {
			t.Errorf("og:title = %q, want Protected %s Share", tags["og:title"], subsonic.ServerName)
		}
		if tags["og:type"] != "website" || tags["twitter:card"] != "summary" {
			t.Errorf("unexpected protected tags: %+v", tags)
		}
		if tags["og:image"] != "" || tags["twitter:image"] != "" {
			t.Errorf("protected share must not emit image tags: %+v", tags)
		}
	})

	t.Run("SPA mode expired and protected shares use clean fallback without leaking", func(t *testing.T) {
		webDir := t.TempDir()
		const spaHTML = "<!doctype html><html><head><title>Kikite</title></head><body>spa</body></html>"
		if err := os.WriteFile(filepath.Join(webDir, "index.html"), []byte(spaHTML), 0o644); err != nil {
			t.Fatal(err)
		}
		srv.config.WebDir = webDir
		defer func() { srv.config.WebDir = "" }()

		// Expired
		reqExp := httptest.NewRequest(http.MethodGet, "https://music.example.com/share/"+expiredID, nil)
		recExp := httptest.NewRecorder()
		srv.Router().ServeHTTP(recExp, reqExp)
		if recExp.Code != http.StatusOK {
			t.Fatalf("SPA expired status = %d, want 200", recExp.Code)
		}
		assertNoLeaks(t, recExp.Body.String())
		tagsExp := parseShareMetaTags(recExp.Body.String())
		if tagsExp["og:type"] != "website" || tagsExp["twitter:card"] != "summary" {
			t.Errorf("SPA expired tags = %+v", tagsExp)
		}

		// Protected
		reqPw := httptest.NewRequest(http.MethodGet, "https://music.example.com/share/"+protectedID, nil)
		recPw := httptest.NewRecorder()
		srv.Router().ServeHTTP(recPw, reqPw)
		if recPw.Code != http.StatusOK {
			t.Fatalf("SPA protected status = %d, want 200", recPw.Code)
		}
		assertNoLeaks(t, recPw.Body.String())
		if strings.Contains(recPw.Body.String(), "Secret Protected Desc") {
			t.Errorf("SPA protected share leaked description")
		}
		tagsPw := parseShareMetaTags(recPw.Body.String())
		if tagsPw["og:title"] != "Protected "+subsonic.ServerName+" Share" {
			t.Errorf("SPA protected og:title = %q", tagsPw["og:title"])
		}
	})
}
