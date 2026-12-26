package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pulsar-dt/onzoku/internal/db"
	"github.com/pulsar-dt/onzoku/internal/integrations"
	"github.com/pulsar-dt/onzoku/internal/subsonic"
	"github.com/pulsar-dt/onzoku/internal/types"
)

func doGet(t *testing.T, srv *Server, path, query string) (string, int) {
	t.Helper()
	query = "f=json&" + query
	r, err := http.NewRequest(http.MethodGet, "http://localhost"+path+"?"+query, nil)
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	srv.Router().ServeHTTP(w, r)
	var env map[string]struct {
		Status string `json:"status"`
		Error  struct {
			Code int `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
		t.Fatalf("response not JSON: %v — %q", err, w.Body.String())
	}
	e := env["subsonic-response"]
	return e.Status, e.Error.Code
}

func TestSanitizeUploadName(t *testing.T) {
	cases := []struct{ in, want string }{
		{"a/b/c.mp3", "c.mp3"},
		{"a\\b.mp3", "ab.mp3"},
		{".hidden", "hidden"},
		{"x\ny.mp3", "xy.mp3"},
		{"file with space.flac", "file with space.flac"},
		{"", ""},
		{".", ""},
	}
	for _, c := range cases {
		if got := sanitizeUploadName(c.in); got != c.want {
			t.Errorf("sanitizeUploadName(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestUniqueUploadPath(t *testing.T) {
	dir := t.TempDir()
	p, err := uniqueUploadPath(dir, "a.mp3")
	if err != nil {
		t.Fatalf("first error: %v", err)
	}
	if want := filepath.Join(dir, "a.mp3"); p != want {
		t.Fatalf("first = %q, want %q", p, want)
	}
	if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	p2, err := uniqueUploadPath(dir, "a.mp3")
	if err != nil {
		t.Fatalf("second error: %v", err)
	}
	if want := filepath.Join(dir, "a (1).mp3"); p2 != want {
		t.Fatalf("second = %q, want %q", p2, want)
	}
	if err := os.WriteFile(p2, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	p3, err := uniqueUploadPath(dir, "a.mp3")
	if err != nil {
		t.Fatalf("third error: %v", err)
	}
	if want := filepath.Join(dir, "a (2).mp3"); p3 != want {
		t.Fatalf("third = %q, want %q", p3, want)
	}
}

func TestSharePasswordHashVerify(t *testing.T) {
	if HashSharePassword("") != "" {
		t.Error("empty password must hash to empty (no password)")
	}
	h := HashSharePassword("s3cret")
	if len(h) != 64 {
		t.Fatalf("hash length = %d, want 64 hex chars", len(h))
	}
	if HashSharePassword("s3cret") != h {
		t.Error("hash not deterministic")
	}
	cases := []struct {
		stored, provided string
		want             bool
	}{
		{"", "", true},
		{"", "x", false},
		{h, "s3cret", true},
		{h, "wrong", false},
		{h, "", false},
	}
	for _, c := range cases {
		if got := verifySharePassword(c.stored, c.provided); got != c.want {
			t.Errorf("verifySharePassword(stored=%q, provided=%q) = %v, want %v", c.stored, c.provided, got, c.want)
		}
	}
}

func TestSharePublicGate(t *testing.T) {
	srv := newTestServer(t)
	ctx := context.Background()
	alice, err := srv.store.Users.GetUserByUsername(ctx, "alice")
	if err != nil || alice == nil {
		t.Fatalf("seeded alice missing: %v", err)
	}
	past := time.Now().Add(-time.Hour)
	future := time.Now().Add(24 * time.Hour)
	idExp := subsonic.GenerateID()
	if err := srv.store.Interactions.CreateShare(ctx, alice.ID, idExp, "", "", &past, nil); err != nil {
		t.Fatal(err)
	}
	idPw := subsonic.GenerateID()
	if err := srv.store.Interactions.CreateShare(ctx, alice.ID, idPw, "", HashSharePassword("pw123"), &future, nil); err != nil {
		t.Fatal(err)
	}
	idOK := subsonic.GenerateID()
	if err := srv.store.Interactions.CreateShare(ctx, alice.ID, idOK, "", "", &future, nil); err != nil {
		t.Fatal(err)
	}
	unknown := subsonic.GenerateID()

	cases := []struct {
		name  string
		path  string
		query string
		want  string
		code  int
	}{
		{"expired share", "/rest/getShare.view", "shareId=" + idExp, "failed", subsonic.ErrDataNotFound},
		{"unknown share", "/rest/getShare.view", "shareId=" + unknown, "failed", subsonic.ErrDataNotFound},
		{"no password given", "/rest/getShare.view", "shareId=" + idPw, "failed", subsonic.ErrMissingParameter},
		{"wrong password", "/rest/getShare.view", "shareId=" + idPw + "&pass=wrong", "failed", subsonic.ErrMissingParameter},
		{"correct password", "/rest/getShare.view", "shareId=" + idPw + "&pass=pw123", "ok", 0},
		{"no password set", "/rest/getShare.view", "shareId=" + idOK, "ok", 0},
		{"expired stream", "/rest/shareStream.view", "shareId=" + idExp + "&id=t1", "failed", subsonic.ErrDataNotFound},
		{"wrong password stream", "/rest/shareStream.view", "shareId=" + idPw + "&id=t1&pass=nope", "failed", subsonic.ErrMissingParameter},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			status, code := doGet(t, srv, c.path, c.query)
			if status != c.want || code != c.code {
				t.Errorf("got status=%q code=%d, want %s/%d", status, code, c.want, c.code)
			}
		})
	}
}

func TestSharePublicURL(t *testing.T) {
	srv := newTestServer(t)
	srv.config.PublicURL = "https://onzoku.example.com/"
	if got := srv.sharePublicURL("abc"); got != "https://onzoku.example.com/share/abc" {
		t.Errorf("public url = %q, want https://onzoku.example.com/share/abc", got)
	}
	srv.config.PublicURL = ""
	srv.config.Host = "0.0.0.0"
	if got := srv.sharePublicURL("abc"); got != "http://127.0.0.1:4100/share/abc" {
		t.Errorf("default url = %q, want http://127.0.0.1:4100/share/abc", got)
	}
	srv.config.Host = "db.example.org"
	if got := srv.sharePublicURL("abc"); got != "http://db.example.org:4100/share/abc" {
		t.Errorf("bound host url = %q, want http://db.example.org:4100/share/abc", got)
	}
}

func TestListenBrainzLinkHandler(t *testing.T) {
	lbSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/1/validate-token" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Authorization") == "Token lb-good" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code":      200,
				"message":   "Token valid.",
				"valid":     true,
				"user_name": "alice_lb",
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code":    200,
			"message": "Token invalid.",
			"valid":   false,
		})
	}))
	defer lbSrv.Close()

	srv := newTestServer(t)
	srv.listenBz = integrations.NewListenBrainzClient(lbSrv.URL)

	req := func(query string) (string, int, string, string) {
		r, err := http.NewRequest(http.MethodGet, "http://localhost/rest/onzoku/integrations/listenBrainz/link?v=1.16.1&c=test&f=json&u=alice&p=wonderland&"+query, nil)
		if err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		srv.Router().ServeHTTP(w, r)
		var env struct {
			Subsonic struct {
				Status string `json:"status"`
				Error  struct {
					Code    int    `json:"code"`
					Message string `json:"message"`
				} `json:"error"`
				ListenBrainzLink struct {
					Username string `json:"username"`
				} `json:"listenBrainzLink"`
			} `json:"subsonic-response"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
			t.Fatalf("bad JSON: %v — %q", err, w.Body.String())
		}
		return env.Subsonic.Status, env.Subsonic.Error.Code, env.Subsonic.Error.Message, env.Subsonic.ListenBrainzLink.Username
	}

	if st, code, _, _ := req(""); st != "failed" || code != subsonic.ErrMissingParameter {
		t.Fatalf("empty token: got status=%q code=%d, want failed/%d", st, code, subsonic.ErrMissingParameter)
	}
	if st, code, msg, _ := req("token=lb-bad"); st != "failed" || code != subsonic.ErrUnauthorized || !strings.Contains(msg, "ListenBrainz token rejected") {
		t.Fatalf("bad token: got status=%q code=%d msg=%q", st, code, msg)
	}
	if st, code, msg, user := req("token=Token%20lb-good"); st != "ok" || code != 0 || user != "alice_lb" {
		t.Fatalf("good token: got status=%q code=%d msg=%q user=%q", st, code, msg, user)
	}
}

func TestSharePageHandlerSPA(t *testing.T) {
	srv := newTestServer(t)
	webDir := t.TempDir()
	const spaHTML = "<!doctype html><html><body>kikite-share-spa</body></html>"
	if err := os.WriteFile(filepath.Join(webDir, "index.html"), []byte(spaHTML), 0o644); err != nil {
		t.Fatal(err)
	}
	srv.config.WebDir = webDir

	req := httptest.NewRequest(http.MethodGet, "http://localhost/share/any-share-id?kind=album", nil)
	rec := httptest.NewRecorder()
	srv.Router().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "kikite-share-spa") {
		t.Fatalf("expected SPA index.html body, got %q", rec.Body.String())
	}
}

func TestShareLyricsViewHandler(t *testing.T) {
	srv := newTestServer(t)
	ctx := context.Background()
	userID, _, libID := seedLibraryUser(t, srv, "lyricshare", false)
	now := time.Now()
	artistID := subsonic.GenerateID()
	if err := srv.store.Scanner.UpsertArtist(ctx, artistID, "Share Artist", "Share Artist"); err != nil {
		t.Fatal(err)
	}
	albumID := subsonic.GenerateID()
	if err := srv.store.Scanner.CreateAlbum(ctx, albumID, libID, "Share Album", "Share Album"); err != nil {
		t.Fatal(err)
	}
	sharedTrackID := "t-" + subsonic.GenerateID()
	otherTrackID := "t-" + subsonic.GenerateID()
	for _, tid := range []string{sharedTrackID, otherTrackID} {
		tm := &db.TrackModel{
			ID: tid, LibraryID: sql.NullInt64{Int64: int64(libID), Valid: true},
			FolderID: "/lib/share", Path: "/lib/share/" + tid + ".flac",
			Title: "Shared Song", Artist: "Share Artist",
			ArtistID: sql.NullString{String: artistID, Valid: true},
			Album:    "Share Album", AlbumID: sql.NullString{String: albumID, Valid: true},
			AlbumArtist: "Share Artist", Genre: "Pop", Year: 2025, TrackNumber: 1, DiscNumber: 1,
			SortTitle: "Shared Song", SortName: "Shared Song",
			DisplayArtist: "Share Artist", DisplayAlbumArtist: "Share Artist",
			Suffix: "flac", Size: 1000, Duration: 120.0, BitRate: 900,
			SampleRate: 44100, Channels: 2, BitDepth: 16,
			BirthTime: sql.NullTime{Time: now, Valid: true},
			Lyrics:    []byte(`[{"text":"[00:01.00]hello shared world","source":"embedded"}]`),
		}
		if err := srv.store.Tracks.CreateTrack(ctx, tm); err != nil {
			t.Fatal(err)
		}
	}

	future := time.Now().Add(24 * time.Hour)
	shareID := subsonic.GenerateID()
	if err := srv.store.Interactions.CreateShare(ctx, userID, shareID, "Test share", HashSharePassword("secret"), &future, []string{sharedTrackID}); err != nil {
		t.Fatal(err)
	}

	if st, code := doGet(t, srv, "/rest/shareLyrics.view", "shareId="+shareID); st != "failed" || code != subsonic.ErrMissingParameter {
		t.Fatalf("missing id: got %s/%d", st, code)
	}
	if st, code := doGet(t, srv, "/rest/shareLyrics.view", "shareId="+shareID+"&id="+sharedTrackID); st != "failed" || code != subsonic.ErrMissingParameter {
		t.Fatalf("missing pass: got %s/%d", st, code)
	}
	if st, code := doGet(t, srv, "/rest/shareLyrics.view", "shareId="+shareID+"&id="+otherTrackID+"&pass=secret"); st != "failed" || code != subsonic.ErrDataNotFound {
		t.Fatalf("unshared track: got %s/%d", st, code)
	}

	req := httptest.NewRequest(http.MethodGet, "http://localhost/rest/shareLyrics.view?f=json&shareId="+shareID+"&id="+sharedTrackID+"&pass=secret", nil)
	rec := httptest.NewRecorder()
	srv.Router().ServeHTTP(rec, req)
	var env struct {
		SubsonicResponse struct {
			Status     string            `json:"status"`
			LyricsList *types.LyricsList `json:"lyricsList"`
		} `json:"subsonic-response"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("unmarshal: %v — %q", err, rec.Body.String())
	}
	if env.SubsonicResponse.Status != "ok" {
		t.Fatalf("status = %q", env.SubsonicResponse.Status)
	}
	if env.SubsonicResponse.LyricsList == nil || len(env.SubsonicResponse.LyricsList.StructuredLyrics) == 0 {
		t.Fatalf("expected structured lyrics, got %+v", env.SubsonicResponse.LyricsList)
	}
	lines := env.SubsonicResponse.LyricsList.StructuredLyrics[0].Line
	if len(lines) == 0 || lines[0].Value != "hello shared world" {
		t.Fatalf("unexpected lyric lines: %+v", lines)
	}
}

func TestSharePublicURLForRequest(t *testing.T) {
	srv := newTestServer(t)
	srv.config.PublicURL = ""

	reqLAN := httptest.NewRequest(http.MethodGet, "http://192.168.1.137:4500/rest/createShare.view", nil)
	if got := srv.sharePublicURLForRequest(reqLAN, "abc"); got != "http://192.168.1.137:4500/share/abc" {
		t.Fatalf("LAN host url = %q, want http://192.168.1.137:4500/share/abc", got)
	}

	srv.config.TrustedProxies = []string{"192.0.2.1"}
	reqProxy := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:4500/rest/getShares.view", nil)
	reqProxy.Header.Set("X-Forwarded-Proto", "https")
	reqProxy.Header.Set("X-Forwarded-Host", "music.example.com")
	if got := srv.sharePublicURLForRequest(reqProxy, "abc"); got != "https://music.example.com/share/abc" {
		t.Fatalf("proxy url = %q, want https://music.example.com/share/abc", got)
	}

	srv.config.PublicURL = "https://canonical.example.com/"
	if got := srv.sharePublicURLForRequest(reqLAN, "abc"); got != "https://canonical.example.com/share/abc" {
		t.Fatalf("canonical PublicURL override = %q, want https://canonical.example.com/share/abc", got)
	}
}
