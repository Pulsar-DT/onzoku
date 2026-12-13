package server

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"testing"

	"github.com/rapidfuge/onzoku/internal/subsonic"
)

func TestUpdateUserPreservesOmittedRoles(t *testing.T) {
	srv := newTestServer(t)
	_, adminKey, _ := seedLibraryUser(t, srv, "roleadmin", true)

	// Update only email; all role parameters are omitted.
	q := testQS + "&apiKey=" + adminKey + "&username=roleadmin&email=" + url.QueryEscape("updated@example.com")
	res := callREST(t, srv, http.MethodGet, "updateUser.view?"+q)
	if res.Status != "ok" {
		t.Fatalf("updateUser email-only failed: %+v", res)
	}

	u, err := srv.store.Users.GetUserByUsername(context.Background(), "roleadmin")
	if err != nil || u == nil {
		t.Fatalf("GetUserByUsername: user=%v err=%v", u, err)
	}
	if u.Email != "updated@example.com" {
		t.Fatalf("email = %q, want updated@example.com", u.Email)
	}
	if !u.RoleAdmin || !u.RoleStream || !u.RoleDownload || !u.RoleShare || !u.RoleJukebox {
		t.Fatalf("omitted roles were stripped: admin=%v stream=%v download=%v share=%v jukebox=%v",
			u.RoleAdmin, u.RoleStream, u.RoleDownload, u.RoleShare, u.RoleJukebox)
	}

	// Explicitly toggle one role while omitting the rest.
	q2 := testQS + "&apiKey=" + adminKey + "&username=roleadmin&jukeboxRole=false"
	res2 := callREST(t, srv, http.MethodGet, "updateUser.view?"+q2)
	if res2.Status != "ok" {
		t.Fatalf("updateUser jukeboxRole=false failed: %+v", res2)
	}
	u, err = srv.store.Users.GetUserByUsername(context.Background(), "roleadmin")
	if err != nil || u == nil {
		t.Fatalf("GetUserByUsername after toggle: user=%v err=%v", u, err)
	}
	if u.RoleJukebox {
		t.Fatalf("expected jukeboxRole=false after explicit update")
	}
	if !u.RoleAdmin || !u.RoleStream || !u.RoleDownload || !u.RoleShare {
		t.Fatalf("other roles were modified when toggling jukeboxRole: admin=%v stream=%v download=%v share=%v",
			u.RoleAdmin, u.RoleStream, u.RoleDownload, u.RoleShare)
	}

	// Invalid boolean for a role parameter must return ErrMissingParameter without mutating user.
	q3 := testQS + "&apiKey=" + adminKey + "&username=roleadmin&adminRole=notabool"
	res3 := callREST(t, srv, http.MethodGet, "updateUser.view?"+q3)
	if res3.Status != "failed" || res3.Error == nil || res3.Error.Code != subsonic.ErrMissingParameter {
		t.Fatalf("invalid role bool = %+v, want ErrMissingParameter (%d)", res3, subsonic.ErrMissingParameter)
	}
}

func TestCreateUserRejectsInvalidUsernames(t *testing.T) {
	srv := newTestServer(t)
	_, adminKey, _ := seedLibraryUser(t, srv, "usercreator", true)

	invalid := []string{
		"",
		".",
		"..",
		"../foo",
		"foo/../bar",
		"a/b",
		`a\b`,
		"bad\x00name",
		"bad\nname",
		"bad\x7fname",
	}
	for _, name := range invalid {
		q := testQS + "&apiKey=" + adminKey + "&username=" + url.QueryEscape(name) + "&password=secret"
		res := callREST(t, srv, http.MethodGet, "createUser.view?"+q)
		if res.Status != "failed" || res.Error == nil || res.Error.Code != subsonic.ErrMissingParameter {
			t.Errorf("username %q: got %+v, want failed with ErrMissingParameter (%d)", name, res, subsonic.ErrMissingParameter)
		}
	}

	// Valid username should succeed.
	q := testQS + "&apiKey=" + adminKey + "&username=valid.user_1-2&password=secret"
	res := callREST(t, srv, http.MethodGet, "createUser.view?"+q)
	if res.Status != "ok" {
		t.Fatalf("valid username failed: %+v", res)
	}
}

func TestEnsureUploadSubfolderBoundaries(t *testing.T) {
	srv := newTestServer(t)
	ctx := context.Background()
	root := t.TempDir()
	libID, err := srv.store.Scanner.UpsertLibrary(ctx, "upload-boundary-lib", root)
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.store.Scanner.UpsertFolder(ctx, root, libID, "", filepath.Base(root)); err != nil {
		t.Fatal(err)
	}

	// Valid nested subfolder (including with trailing slash on root).
	nested := filepath.Join(root, "uploads", "alice")
	if err := srv.ensureUploadSubfolder(ctx, libID, root+string(filepath.Separator), nested); err != nil {
		t.Fatalf("ensureUploadSubfolder valid nested path failed: %v", err)
	}
	if fi, err := os.Stat(nested); err != nil || !fi.IsDir() {
		t.Fatalf("expected nested dir %q to exist: fi=%v err=%v", nested, fi, err)
	}

	// Boundary / escape inputs must return an error without looping or creating dirs.
	escapeTarget := filepath.Join(filepath.Dir(root), "onzoku-escaped-dir")
	t.Cleanup(func() { _ = os.RemoveAll(escapeTarget) })

	badCases := []struct {
		name string
		root string
		abs  string
	}{
		{"equal to root", root, root},
		{"parent of root", root, filepath.Dir(root)},
		{"traversal outside root", root, filepath.Join(root, "..", "onzoku-escaped-dir")},
		{"sibling prefix collision", root, root + "-sibling"},
		{"filesystem root", root, string(filepath.Separator)},
	}
	for _, tc := range badCases {
		if err := srv.ensureUploadSubfolder(ctx, libID, tc.root, tc.abs); err == nil {
			t.Errorf("%s: expected error for root=%q abs=%q, got nil", tc.name, tc.root, tc.abs)
		}
	}
	if _, err := os.Stat(escapeTarget); !os.IsNotExist(err) {
		t.Fatalf("escape directory %q should not have been created", escapeTarget)
	}
}

func TestAdminHandlerErrorCodesAndAuthCacheEviction(t *testing.T) {
	srv := newTestServer(t)
	_, adminKey, _ := seedLibraryUser(t, srv, "erradmin", true)

	// 1. Transcode profile conflict & builtin delete must return ErrGeneric (0), not ErrUnauthorized (50).
	list := callREST(t, srv, http.MethodGet, "onzoku/transcodeProfile?"+testQS+"&apiKey="+adminKey+"&action=list")
	if list.Status != "ok" || list.OnzokuTranscodeProfiles == nil || len(list.OnzokuTranscodeProfiles.Profiles) == 0 {
		t.Fatalf("list transcode profiles = %+v", list)
	}
	var builtinID string
	for _, p := range list.OnzokuTranscodeProfiles.Profiles {
		if p.Builtin {
			builtinID = p.ID
			break
		}
	}
	if builtinID == "" {
		t.Fatalf("expected at least one builtin transcode profile")
	}
	delBuiltin := callREST(t, srv, http.MethodGet, "onzoku/transcodeProfile?"+testQS+"&apiKey="+adminKey+"&action=delete&id="+url.QueryEscape(builtinID))
	if delBuiltin.Status != "failed" || delBuiltin.Error == nil || delBuiltin.Error.Code != subsonic.ErrGeneric {
		t.Fatalf("delete builtin profile = %+v, want ErrGeneric (%d)", delBuiltin, subsonic.ErrGeneric)
	}

	// Create custom profile, then attempt duplicate create -> ErrGeneric (0).
	createQ := "onzoku/transcodeProfile?" + testQS + "&apiKey=" + adminKey + "&action=create&format=mp3&bitrate=224"
	c1 := callREST(t, srv, http.MethodGet, createQ)
	if c1.Status != "ok" {
		t.Fatalf("first create profile = %+v", c1)
	}
	c2 := callREST(t, srv, http.MethodGet, createQ)
	if c2.Status != "failed" || c2.Error == nil || c2.Error.Code != subsonic.ErrGeneric {
		t.Fatalf("duplicate create profile = %+v, want ErrGeneric (%d)", c2, subsonic.ErrGeneric)
	}

	// Non-admin user may list enabled profiles (without prefs), but cannot mutate profiles.
	_, userKey, _ := seedLibraryUser(t, srv, "regularuser", false)
	uList := callREST(t, srv, http.MethodGet, "onzoku/transcodeProfile?"+testQS+"&apiKey="+userKey+"&action=list")
	if uList.Status != "ok" || uList.OnzokuTranscodeProfiles == nil || len(uList.OnzokuTranscodeProfiles.Profiles) == 0 {
		t.Fatalf("non-admin list transcode profiles = %+v", uList)
	}
	if uList.OnzokuTranscodeProfiles.Prefs != nil {
		t.Fatalf("non-admin should not receive transcode prefs, got %+v", uList.OnzokuTranscodeProfiles.Prefs)
	}
	for _, p := range uList.OnzokuTranscodeProfiles.Profiles {
		if !p.Enabled {
			t.Fatalf("non-admin received disabled profile: %+v", p)
		}
	}
	uCreate := callREST(t, srv, http.MethodGet, "onzoku/transcodeProfile?"+testQS+"&apiKey="+userKey+"&action=create&format=mp3&bitrate=160")
	if uCreate.Status != "failed" || uCreate.Error == nil || uCreate.Error.Code != subsonic.ErrForbidden {
		t.Fatalf("non-admin create profile = %+v, want ErrForbidden (%d)", uCreate, subsonic.ErrForbidden)
	}

	// 2. Revoking an API key must evict it from the auth cache immediately.
	created := callREST(t, srv, http.MethodGet, "onzoku/apiKey?"+testQS+"&apiKey="+adminKey+"&action=create&name=ephemeral&user=alice")
	if created.Status != "ok" || created.OnzokuAPIKeys == nil || len(created.OnzokuAPIKeys.APIKey) != 1 {
		t.Fatalf("create apiKey = %+v", created)
	}
	keyID := created.OnzokuAPIKeys.APIKey[0].ID
	keyPlain := created.OnzokuAPIKeys.APIKey[0].Key

	// Prime the auth cache with the new key.
	if r := callREST(t, srv, http.MethodGet, "ping.view?"+testQS+"&apiKey="+url.QueryEscape(keyPlain)); r.Status != "ok" {
		t.Fatalf("ping with new key = %+v", r)
	}
	// Revoke the key.
	if r := callREST(t, srv, http.MethodGet, "onzoku/apiKey?"+testQS+"&apiKey="+adminKey+"&action=revoke&id="+url.QueryEscape(keyID)); r.Status != "ok" {
		t.Fatalf("revoke apiKey = %+v", r)
	}
	// Subsequent request with the revoked key must fail immediately (not served from cache).
	if r := callREST(t, srv, http.MethodGet, "ping.view?"+testQS+"&apiKey="+url.QueryEscape(keyPlain)); r.Status != "failed" || r.Error == nil || r.Error.Code != subsonic.ErrInvalidApiKey {
		t.Fatalf("ping with revoked key = %+v, want ErrInvalidApiKey (%d)", r, subsonic.ErrInvalidApiKey)
	}

	// 3. Updating a user's roles must evict cached API-key auth entries immediately.
	_, bobKey, _ := seedLibraryUser(t, srv, "cachebob", true)
	if r := callREST(t, srv, http.MethodGet, "onzoku/apiKey?"+testQS+"&apiKey="+bobKey+"&action=list"); r.Status != "ok" {
		t.Fatalf("bob admin call before demote = %+v", r)
	}
	if r := callREST(t, srv, http.MethodGet, "updateUser.view?"+testQS+"&apiKey="+adminKey+"&username=cachebob&adminRole=false"); r.Status != "ok" {
		t.Fatalf("demote bob = %+v", r)
	}
	if r := callREST(t, srv, http.MethodGet, "onzoku/apiKey?"+testQS+"&apiKey="+bobKey+"&action=list"); r.Status != "failed" || r.Error == nil || r.Error.Code != subsonic.ErrForbidden {
		t.Fatalf("bob admin call after demote = %+v, want ErrForbidden (%d)", r, subsonic.ErrForbidden)
	}
}
