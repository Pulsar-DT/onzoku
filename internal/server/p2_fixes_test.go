package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/pulsar-dt/onzoku/internal/db"
	"github.com/pulsar-dt/onzoku/internal/subsonic"
)

func TestP2AuthBruteForceRateLimit(t *testing.T) {
	srv := newTestServer(t)

	origLimit := authFailLimit
	authFailLimit = 3
	t.Cleanup(func() { authFailLimit = origLimit })

	send := func(remoteAddr, query string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, "http://localhost/rest/ping.view?"+query, nil)
		r.RemoteAddr = remoteAddr
		w := httptest.NewRecorder()
		srv.Router().ServeHTTP(w, r)
		return w
	}

	// Valid auths must not trip the rate limiter.
	for i := 0; i < 5; i++ {
		w := send("192.0.2.10:12345", base+"&u=alice&p=wonderland")
		if w.Code != http.StatusOK {
			t.Fatalf("valid auth #%d: status = %d, want 200", i+1, w.Code)
		}
	}

	// 3 failed auth attempts from IP A should return normal Subsonic errors (HTTP 200).
	for i := 0; i < 3; i++ {
		w := send("192.0.2.10:12345", base+"&u=alice&p=wrongpass")
		if w.Code != http.StatusOK {
			t.Fatalf("failed auth #%d: status = %d, want 200", i+1, w.Code)
		}
	}

	// 4th attempt from IP A (different port, same IP) must be rate-limited with 429 + Retry-After.
	w := send("192.0.2.10:54321", base+"&u=alice&p=wonderland")
	if w.Code != http.StatusTooManyRequests {
		t.Fatalf("rate-limited request: status = %d, want 429; body=%s", w.Code, w.Body.String())
	}
	if ra := w.Header().Get("Retry-After"); ra == "" {
		t.Error("expected Retry-After header on 429 response")
	}
	var env map[string]struct {
		Status string `json:"status"`
		Error  struct {
			Code int `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
		t.Fatalf("429 response not valid JSON: %v — %q", err, w.Body.String())
	}
	if resp := env["subsonic-response"]; resp.Status != "failed" || resp.Error.Code != subsonic.ErrUnauthorized {
		t.Errorf("429 subsonic error = %+v, want failed/%d", resp, subsonic.ErrUnauthorized)
	}

	// A different IP must remain unaffected.
	wOther := send("198.51.100.7:44444", base+"&u=alice&p=wonderland")
	if wOther.Code != http.StatusOK {
		t.Fatalf("other IP valid auth: status = %d, want 200", wOther.Code)
	}
}

func TestP2SharePasswordBcryptAndLegacy(t *testing.T) {
	srv := newTestServer(t)
	ctx := context.Background()

	// Seed a library + track so createShare.view satisfies share_files FK, and grant alice access.
	_, _, libID := seedLibraryUser(t, srv, "p2share", false)
	aliceUser, err := srv.store.Users.GetUserByUsername(ctx, "alice")
	if err != nil || aliceUser == nil {
		t.Fatalf("GetUserByUsername(alice): %v", err)
	}
	if err := srv.store.Users.GrantLibraryAccess(ctx, aliceUser.ID, libID); err != nil {
		t.Fatalf("GrantLibraryAccess(alice): %v", err)
	}
	artistID := subsonic.GenerateID()
	if err := srv.store.Scanner.UpsertArtist(ctx, artistID, "P2 Artist", "P2 Artist"); err != nil {
		t.Fatalf("UpsertArtist: %v", err)
	}
	albumID := subsonic.GenerateID()
	if err := srv.store.Scanner.CreateAlbum(ctx, albumID, libID, "P2 Album", "P2 Album"); err != nil {
		t.Fatalf("CreateAlbum: %v", err)
	}
	trackID := "t-" + subsonic.GenerateID()
	now := time.Now()
	tm := &db.TrackModel{
		ID: trackID, LibraryID: sql.NullInt64{Int64: int64(libID), Valid: true},
		FolderID: "/lib/p2share", Path: "/lib/p2share/" + trackID + ".flac",
		Title: "P2 Song", Artist: "P2 Artist",
		ArtistID: sql.NullString{String: artistID, Valid: true},
		Album:    "P2 Album", AlbumID: sql.NullString{String: albumID, Valid: true},
		AlbumArtist: "P2 Artist", Genre: "Pop", Year: 2025, TrackNumber: 1, DiscNumber: 1,
		SortTitle: "P2 Song", SortName: "P2 Song",
		DisplayArtist: "P2 Artist", DisplayAlbumArtist: "P2 Artist",
		Suffix: "flac", Size: 1000, Duration: 120.0, BitRate: 900,
		SampleRate: 44100, Channels: 2, BitDepth: 16,
		BirthTime: sql.NullTime{Time: now, Valid: true},
		Lyrics:    []byte("[]"),
	}
	if err := srv.store.Tracks.CreateTrack(ctx, tm); err != nil {
		t.Fatalf("CreateTrack: %v", err)
	}

	// Create a password-protected share via createShare.view.
	q := base + "&u=alice&p=wonderland&id=" + trackID + "&description=SecretMix&password=my-secret-pass"
	r := httptest.NewRequest(http.MethodGet, "http://localhost/rest/createShare.view?"+q, nil)
	r.RemoteAddr = "192.0.2.20:1111"
	w := httptest.NewRecorder()
	srv.Router().ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("createShare status = %d, body=%s", w.Code, w.Body.String())
	}

	var createResp struct {
		SubsonicResponse struct {
			Status string `json:"status"`
			Shares struct {
				Share []struct {
					ID string `json:"id"`
				} `json:"share"`
			} `json:"shares"`
		} `json:"subsonic-response"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &createResp); err != nil {
		t.Fatalf("decode createShare: %v — %s", err, w.Body.String())
	}
	if createResp.SubsonicResponse.Status != "ok" || len(createResp.SubsonicResponse.Shares.Share) != 1 {
		t.Fatalf("unexpected createShare response: %s", w.Body.String())
	}
	shareID := createResp.SubsonicResponse.Shares.Share[0].ID

	sh, err := srv.store.Interactions.GetShare(ctx, shareID)
	if err != nil || sh == nil {
		t.Fatalf("GetShare(%s): err=%v sh=%v", shareID, err, sh)
	}
	if !strings.HasPrefix(sh.Password, "$2") {
		t.Fatalf("stored share password = %q, want bcrypt hash starting with $2", sh.Password)
	}
	if sh.Password == "my-secret-pass" {
		t.Fatal("share password was stored in plaintext")
	}

	// Wrong password must fail on getShare.view.
	rWrong := httptest.NewRequest(http.MethodGet, "http://localhost/rest/getShare.view?f=json&shareId="+shareID+"&pass=wrong", nil)
	rWrong.RemoteAddr = "192.0.2.21:2222"
	wWrong := httptest.NewRecorder()
	srv.Router().ServeHTTP(wWrong, rWrong)
	if !strings.Contains(wWrong.Body.String(), `"status":"failed"`) {
		t.Errorf("wrong password should fail, got: %s", wWrong.Body.String())
	}

	// Correct password must succeed on getShare.view.
	rOK := httptest.NewRequest(http.MethodGet, "http://localhost/rest/getShare.view?f=json&shareId="+shareID+"&pass=my-secret-pass", nil)
	rOK.RemoteAddr = "192.0.2.21:2222"
	wOK := httptest.NewRecorder()
	srv.Router().ServeHTTP(wOK, rOK)
	if !strings.Contains(wOK.Body.String(), `"status":"ok"`) {
		t.Errorf("correct password should succeed, got: %s", wOK.Body.String())
	}

	// Unlock via POST /share/<id> should set an HMAC cookie that works with the bcrypt hash.
	form := url.Values{"pass": {"my-secret-pass"}}
	rPost := httptest.NewRequest(http.MethodPost, "http://localhost/share/"+shareID, strings.NewReader(form.Encode()))
	rPost.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rPost.RemoteAddr = "192.0.2.22:3333"
	wPost := httptest.NewRecorder()
	srv.Router().ServeHTTP(wPost, rPost)
	if wPost.Code != http.StatusSeeOther {
		t.Fatalf("POST /share unlock: status = %d, want 303", wPost.Code)
	}
	cookies := wPost.Result().Cookies()
	if len(cookies) == 0 {
		t.Fatal("expected unlock cookie to be set")
	}

	// Using the unlock cookie on getShare.view without ?pass= should succeed.
	rCookie := httptest.NewRequest(http.MethodGet, "http://localhost/rest/getShare.view?f=json&shareId="+shareID, nil)
	rCookie.RemoteAddr = "192.0.2.22:3333"
	for _, c := range cookies {
		rCookie.AddCookie(c)
	}
	wCookie := httptest.NewRecorder()
	srv.Router().ServeHTTP(wCookie, rCookie)
	if !strings.Contains(wCookie.Body.String(), `"status":"ok"`) {
		t.Errorf("unlock cookie should authorize getShare.view, got: %s", wCookie.Body.String())
	}

	// Updating share password should store a new bcrypt hash and invalidate the old cookie.
	rUpd := httptest.NewRequest(http.MethodGet, "http://localhost/rest/updateShare.view?"+base+"&u=alice&p=wonderland&id="+shareID+"&password=updated-pass", nil)
	rUpd.RemoteAddr = "192.0.2.20:1111"
	wUpd := httptest.NewRecorder()
	srv.Router().ServeHTTP(wUpd, rUpd)
	if !strings.Contains(wUpd.Body.String(), `"status":"ok"`) {
		t.Fatalf("updateShare failed: %s", wUpd.Body.String())
	}
	shUpd, err := srv.store.Interactions.GetShare(ctx, shareID)
	if err != nil || shUpd == nil {
		t.Fatalf("GetShare after update: err=%v", err)
	}
	if !strings.HasPrefix(shUpd.Password, "$2") {
		t.Fatalf("updated share password = %q, want bcrypt hash", shUpd.Password)
	}
	if shUpd.Password == sh.Password {
		t.Fatal("updated share password hash did not change")
	}

	// Old cookie should now be rejected.
	rOldCookie := httptest.NewRequest(http.MethodGet, "http://localhost/rest/getShare.view?f=json&shareId="+shareID, nil)
	rOldCookie.RemoteAddr = "192.0.2.22:3333"
	for _, c := range cookies {
		rOldCookie.AddCookie(c)
	}
	wOldCookie := httptest.NewRecorder()
	srv.Router().ServeHTTP(wOldCookie, rOldCookie)
	if !strings.Contains(wOldCookie.Body.String(), `"status":"failed"`) {
		t.Errorf("old cookie should be rejected after password update, got: %s", wOldCookie.Body.String())
	}

	// Legacy plaintext password stored directly in DB must still verify.
	alice, err := srv.store.Users.GetUserByUsername(ctx, "alice")
	if err != nil || alice == nil {
		t.Fatalf("get alice: %v", err)
	}
	legacyID := subsonic.GenerateID()
	future := time.Now().Add(24 * time.Hour)
	if err := srv.store.Interactions.CreateShare(ctx, alice.ID, legacyID, "Legacy", "plain-legacy-pw", &future, nil); err != nil {
		t.Fatalf("CreateShare legacy: %v", err)
	}

	rLegBad := httptest.NewRequest(http.MethodGet, "http://localhost/rest/getShare.view?f=json&shareId="+legacyID+"&pass=nope", nil)
	rLegBad.RemoteAddr = "192.0.2.23:4444"
	wLegBad := httptest.NewRecorder()
	srv.Router().ServeHTTP(wLegBad, rLegBad)
	if !strings.Contains(wLegBad.Body.String(), `"status":"failed"`) {
		t.Errorf("legacy plaintext wrong pass should fail, got: %s", wLegBad.Body.String())
	}

	rLegOK := httptest.NewRequest(http.MethodGet, "http://localhost/rest/getShare.view?f=json&shareId="+legacyID+"&pass=plain-legacy-pw", nil)
	rLegOK.RemoteAddr = "192.0.2.23:4444"
	wLegOK := httptest.NewRecorder()
	srv.Router().ServeHTTP(wLegOK, rLegOK)
	if !strings.Contains(wLegOK.Body.String(), `"status":"ok"`) {
		t.Errorf("legacy plaintext correct pass should succeed, got: %s", wLegOK.Body.String())
	}
}
