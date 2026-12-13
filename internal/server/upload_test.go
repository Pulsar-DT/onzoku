package server

import (
	"archive/zip"
	"bytes"
	"context"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/rapidfuge/onzoku/internal/subsonic"
	"github.com/rapidfuge/onzoku/internal/types"
)

func readFixture(t *testing.T, rel string) []byte {
	t.Helper()
	p := filepath.Join("..", "..", "test", "data", "fixtures", rel)
	data, err := os.ReadFile(p)
	if err != nil {
		t.Skipf("fixture not present at %s (run test/data/fixtures/generate.sh)", p)
	}
	return data
}

func postUpload(t *testing.T, srv *Server, apiKey, sid, filename string, data []byte) *types.SubsonicResponse {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, err := mw.CreateFormFile("file", filename)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fw.Write(data); err != nil {
		t.Fatal(err)
	}
	_ = mw.Close()

	q := testQS + "&apiKey=" + apiKey
	if sid != "" {
		q += "&sid=" + sid
	}
	req, err := http.NewRequest(http.MethodPost, "http://localhost/rest/upload.view?"+q, &buf)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	w := httptest.NewRecorder()
	srv.Router().ServeHTTP(w, req)
	env := decodeSubsonic(t, w.Body.Bytes())
	return env
}

func grantUploadRole(t *testing.T, srv *Server, userID string) {
	t.Helper()
	ctx := context.Background()
	u, err := srv.store.Users.GetUser(ctx, userID)
	if err != nil {
		t.Fatalf("get user %s: %v", userID, err)
	}
	u.RoleUpload = true
	if err := srv.store.Users.UpdateUser(ctx, u); err != nil {
		t.Fatalf("grant upload role %s: %v", userID, err)
	}
}

func TestUploadReuploadDoesNotDouble(t *testing.T) {
	srv := newTestServer(t)
	user1ID, key1, _ := seedLibraryUser(t, srv, "uone", true)
	user2ID, key2, _ := seedLibraryUser(t, srv, "utwo", false)
	grantUploadRole(t, srv, user1ID)
	grantUploadRole(t, srv, user2ID)

	dataA := readFixture(t, filepath.Join("album1", "track-a.flac"))

	up1 := postUpload(t, srv, key1, "", "01 Track A.flac", dataA)
	if up1.Status != "ok" || up1.Upload == nil || len(up1.Upload.Uploads) != 1 {
		t.Fatalf("first upload = %+v", up1)
	}
	origID := up1.Upload.Uploads[0].ID

	_ = callREST(t, srv, http.MethodGet, "star?"+testQS+"&apiKey="+key1+"&id="+origID)
	_ = callREST(t, srv, http.MethodGet, "scrobble?"+testQS+"&apiKey="+key1+"&id="+origID)

	up2 := postUpload(t, srv, key1, "", "01 Track A (feat. Guest).flac", dataA)
	if up2.Status != "ok" || up2.Upload == nil || len(up2.Upload.Uploads) != 1 {
		t.Fatalf("re-upload = %+v", up2)
	}
	if up2.Upload.Uploads[0].ID != origID {
		t.Fatalf("track ID changed on re-upload: got %q, want %q", up2.Upload.Uploads[0].ID, origID)
	}

	sr := callREST(t, srv, http.MethodGet, "search3?"+testQS+"&apiKey="+key1+"&query=Track")
	if sr.SearchResult3 == nil || len(sr.SearchResult3.Song) != 1 {
		t.Fatalf("songs after re-upload = %+v, want exactly 1", sr.SearchResult3)
	}
	if sr.SearchResult3.Song[0].Starred == "" {
		t.Fatalf("expected star to survive re-upload")
	}

	upOther := postUpload(t, srv, key2, "", "01 Track A.flac", dataA)
	if upOther.Status != "ok" || upOther.Upload == nil || len(upOther.Upload.Uploads) != 1 {
		t.Fatalf("user2 upload = %+v", upOther)
	}
	if upOther.Upload.Uploads[0].ID == origID {
		t.Fatalf("user2 collided with user1 track ID %q", origID)
	}
	tracks1, err := srv.store.Tracks.GetVisibleTracks(context.Background(), user1ID)
	if err != nil || len(tracks1) != 1 {
		t.Fatalf("user1 visible tracks = %d, err=%v", len(tracks1), err)
	}
}

func TestArchiveUploadAndIntegrationsSurface(t *testing.T) {
	srv := newTestServer(t)
	seedLibraryUser(t, srv, "bob", true)

	if r := callREST(t, srv, http.MethodGet, "onzoku/integrations?"+testQS+"&apiKey=alice-key-1"); r.Status != "ok" {
		t.Fatalf("alice integrations = %+v", r)
	}
	if r := callREST(t, srv, http.MethodGet, "onzoku/integrations?"+testQS+"&apiKey=alice-key-1&user=bob"); r.Status != "failed" || r.Error.Code != subsonic.ErrForbidden {
		t.Fatalf("alice user=bob = %+v, want 60", r)
	}
	if r := callREST(t, srv, http.MethodGet, "onzoku/integrations/musicBrainz/artistInfo?"+testQS+"&apiKey=alice-key-1"); r.Status != "failed" || r.Error.Code != subsonic.ErrForbidden {
		t.Fatalf("alice musicBrainz/artistInfo = %+v, want 60", r)
	}

	adminID, adminKey, _ := seedLibraryUser(t, srv, "adminup", true)
	grantUploadRole(t, srv, adminID)
	dataA := readFixture(t, filepath.Join("album1", "track-a.flac"))
	var zbuf bytes.Buffer
	zw := zip.NewWriter(&zbuf)
	w, err := zw.Create("album1/track-a.flac")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = w.Write(dataA)
	_ = zw.Close()

	res := postUpload(t, srv, adminKey, "", "release.zip", zbuf.Bytes())
	if res.Status != "ok" || res.Upload == nil || len(res.Upload.Uploads) != 1 {
		t.Fatalf("zip upload = %+v", res)
	}
}

func TestUploadRequiresUploadRole(t *testing.T) {
	srv := newTestServer(t)
	_, key, _ := seedLibraryUser(t, srv, "noupload", false)

	res := postUpload(t, srv, key, "", "track.flac", []byte("not-a-real-flac"))
	if res.Status != "failed" || res.Error == nil || res.Error.Code != subsonic.ErrUnauthorized {
		t.Fatalf("upload without UploadRole = %+v, want failed/%d", res, subsonic.ErrUnauthorized)
	}
}

func TestUploadHonorsUploadFolder(t *testing.T) {
	dataA := readFixture(t, filepath.Join("album1", "track-a.flac"))

	t.Run("absolute UploadFolder", func(t *testing.T) {
		srv := newTestServer(t)
		customRoot := filepath.Join(t.TempDir(), "custom-uploads")
		srv.config.UploadFolder = customRoot

		userID, key, _ := seedLibraryUser(t, srv, "absuser", false)
		grantUploadRole(t, srv, userID)

		res := postUpload(t, srv, key, "", "01 Track A.flac", dataA)
		if res.Status != "ok" || res.Upload == nil || len(res.Upload.Uploads) != 1 {
			t.Fatalf("upload = %+v", res)
		}

		wantDir := filepath.Join(customRoot, "absuser")
		entries, err := os.ReadDir(wantDir)
		if err != nil || len(entries) == 0 {
			t.Fatalf("expected uploaded file in %q, err=%v entries=%d", wantDir, err, len(entries))
		}
		// Must not have written into DataDir/users/absuser.
		if _, err := os.Stat(filepath.Join(srv.config.DataDir, "users", "absuser")); err == nil {
			t.Fatalf("upload unexpectedly wrote to DataDir/users/absuser")
		}
	})

	t.Run("relative UploadFolder", func(t *testing.T) {
		srv := newTestServer(t)
		srv.config.UploadFolder = "MyUploads"

		userID, key, _ := seedLibraryUser(t, srv, "reluser", false)
		grantUploadRole(t, srv, userID)

		res := postUpload(t, srv, key, "", "01 Track A.flac", dataA)
		if res.Status != "ok" || res.Upload == nil || len(res.Upload.Uploads) != 1 {
			t.Fatalf("upload = %+v", res)
		}

		wantDir := filepath.Join(srv.config.DataDir, "MyUploads", "reluser")
		entries, err := os.ReadDir(wantDir)
		if err != nil || len(entries) == 0 {
			t.Fatalf("expected uploaded file in %q, err=%v entries=%d", wantDir, err, len(entries))
		}
	})
}
