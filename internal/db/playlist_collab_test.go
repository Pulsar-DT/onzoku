package db

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"testing"

	dbsqlite "github.com/pulsar-dt/onzoku/internal/db/sqlite"
)

func TestPlaylistCollabRolesAndCanEdit(t *testing.T) {
	ctx := context.Background()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	dbh, err := dbsqlite.Open(filepath.Join(t.TempDir(), "playlist_collab.db"))
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = dbh.Close() })
	if err := dbsqlite.Apply(dbh, log); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	store, err := NewStore(dbh)
	if err != nil {
		t.Fatalf("store: %v", err)
	}

	users := []*UserModel{
		{ID: "u-owner", UserName: "owner", Name: "Owner", Email: "o@example.com", Password: "enc"},
		{ID: "u-editor", UserName: "editor", Name: "Editor", Email: "e@example.com", Password: "enc"},
		{ID: "u-viewer", UserName: "viewer", Name: "Viewer", Email: "v@example.com", Password: "enc"},
		{ID: "u-stranger", UserName: "stranger", Name: "Stranger", Email: "s@example.com", Password: "enc"},
	}
	for _, u := range users {
		if err := store.Users.CreateUser(ctx, u); err != nil {
			t.Fatalf("CreateUser(%s): %v", u.ID, err)
		}
	}

	pl := &PlaylistModel{
		ID:      "pl-collab-1",
		OwnerID: "u-owner",
		Name:    "Roadtrip",
		Public:  false,
	}
	if err := store.Playlists.CreatePlaylist(ctx, pl, nil); err != nil {
		t.Fatalf("CreatePlaylist: %v", err)
	}

	// NormalizePlaylistRole validation
	if role, err := NormalizePlaylistRole(""); err != nil || role != PlaylistRoleViewer {
		t.Fatalf("NormalizePlaylistRole('') = (%q, %v), want (viewer, nil)", role, err)
	}
	if role, err := NormalizePlaylistRole("EDITOR"); err != nil || role != PlaylistRoleEditor {
		t.Fatalf("NormalizePlaylistRole('EDITOR') = (%q, %v), want (editor, nil)", role, err)
	}
	if _, err := NormalizePlaylistRole("owner"); err == nil {
		t.Fatal("expected error for invalid role 'owner'")
	}

	// Default AddAllowedUser assigns 'viewer'
	if err := store.Playlists.AddAllowedUser(ctx, pl.ID, "u-viewer"); err != nil {
		t.Fatalf("AddAllowedUser: %v", err)
	}
	role, ok, err := store.Playlists.GetAllowedUserRole(ctx, pl.ID, "u-viewer")
	if err != nil || !ok || role != PlaylistRoleViewer {
		t.Fatalf("GetAllowedUserRole(viewer) = (%q, %v, %v), want (viewer, true, nil)", role, ok, err)
	}

	// AddAllowedUserWithRole sets 'editor'
	if err := store.Playlists.AddAllowedUserWithRole(ctx, pl.ID, "u-editor", PlaylistRoleEditor); err != nil {
		t.Fatalf("AddAllowedUserWithRole(editor): %v", err)
	}
	// Calling legacy AddAllowedUser must not downgrade existing editor
	if err := store.Playlists.AddAllowedUser(ctx, pl.ID, "u-editor"); err != nil {
		t.Fatalf("AddAllowedUser(existing editor): %v", err)
	}
	role, ok, err = store.Playlists.GetAllowedUserRole(ctx, pl.ID, "u-editor")
	if err != nil || !ok || role != PlaylistRoleEditor {
		t.Fatalf("GetAllowedUserRole(editor) = (%q, %v, %v), want (editor, true, nil)", role, ok, err)
	}

	// CanEditPlaylist checks
	cases := []struct {
		name   string
		plID   string
		userID string
		want   bool
	}{
		{"owner", pl.ID, "u-owner", true},
		{"editor", pl.ID, "u-editor", true},
		{"viewer", pl.ID, "u-viewer", false},
		{"stranger", pl.ID, "u-stranger", false},
		{"missing playlist", "no-such-pl", "u-owner", false},
	}
	for _, tc := range cases {
		got, err := store.Playlists.CanEditPlaylist(ctx, tc.plID, tc.userID)
		if err != nil {
			t.Fatalf("CanEditPlaylist(%s): %v", tc.name, err)
		}
		if got != tc.want {
			t.Errorf("CanEditPlaylist(%s) = %v, want %v", tc.name, got, tc.want)
		}
	}

	// GetCollaborators returns sorted roles
	collabs, err := store.Playlists.GetCollaborators(ctx, pl.ID)
	if err != nil {
		t.Fatalf("GetCollaborators: %v", err)
	}
	if len(collabs) != 2 ||
		collabs[0].Username != "editor" || collabs[0].Role != PlaylistRoleEditor ||
		collabs[1].Username != "viewer" || collabs[1].Role != PlaylistRoleViewer {
		t.Fatalf("unexpected collaborators: %+v", collabs)
	}

	// Downgrade editor -> viewer via AddAllowedUserWithRole
	if err := store.Playlists.AddAllowedUserWithRole(ctx, pl.ID, "u-editor", PlaylistRoleViewer); err != nil {
		t.Fatalf("downgrade editor: %v", err)
	}
	if canEdit, err := store.Playlists.CanEditPlaylist(ctx, pl.ID, "u-editor"); err != nil || canEdit {
		t.Fatalf("expected downgraded editor CanEditPlaylist=false, got (%v, %v)", canEdit, err)
	}

	// SetCollaborators replaces the full list
	if err := store.Playlists.SetCollaborators(ctx, pl.ID, []PlaylistCollaborator{
		{UserID: "u-viewer", Role: PlaylistRoleEditor},
	}); err != nil {
		t.Fatalf("SetCollaborators: %v", err)
	}
	if canEdit, err := store.Playlists.CanEditPlaylist(ctx, pl.ID, "u-viewer"); err != nil || !canEdit {
		t.Fatalf("expected promoted viewer CanEditPlaylist=true, got (%v, %v)", canEdit, err)
	}
	if allowed, err := store.Playlists.IsAllowedUser(ctx, pl.ID, "u-editor"); err != nil || allowed {
		t.Fatalf("expected removed editor IsAllowedUser=false, got (%v, %v)", allowed, err)
	}

	// Smart playlist shared access
	sp := &SmartPlaylistModel{
		ID:       "sp-collab-1",
		UserID:   "u-owner",
		Name:     "Shared Smart",
		Public:   false,
		Rules:    SmartPlaylistRules{Match: "all", Conditions: []SmartPlaylistCondition{}},
		SortBy:   "recently_added",
		MaxItems: 50,
	}
	if err := store.SmartPlaylists.Create(ctx, sp); err != nil {
		t.Fatalf("SmartPlaylists.Create: %v", err)
	}
	if err := store.Playlists.AddSmartPlaylistAllowedUserWithRole(ctx, sp.ID, "u-viewer", PlaylistRoleViewer); err != nil {
		t.Fatalf("AddSmartPlaylistAllowedUserWithRole: %v", err)
	}
	if ok, err := store.Playlists.IsSmartPlaylistAllowedUser(ctx, sp.ID, "u-viewer"); err != nil || !ok {
		t.Fatalf("IsSmartPlaylistAllowedUser = (%v, %v), want (true, nil)", ok, err)
	}
	ids, err := store.Playlists.GetAllowedSmartPlaylistIDsForUser(ctx, "u-viewer")
	if err != nil || !ids[sp.ID] {
		t.Fatalf("GetAllowedSmartPlaylistIDsForUser = (%v, %v), want %s", ids, err, sp.ID)
	}
	spCollabs, err := store.Playlists.GetSmartPlaylistCollaborators(ctx, sp.ID)
	if err != nil || len(spCollabs) != 1 || spCollabs[0].Username != "viewer" || spCollabs[0].Role != PlaylistRoleViewer {
		t.Fatalf("GetSmartPlaylistCollaborators = (%+v, %v)", spCollabs, err)
	}
	if err := store.Playlists.RemoveSmartPlaylistAllowedUser(ctx, sp.ID, "u-viewer"); err != nil {
		t.Fatalf("RemoveSmartPlaylistAllowedUser: %v", err)
	}
	if ok, err := store.Playlists.IsSmartPlaylistAllowedUser(ctx, sp.ID, "u-viewer"); err != nil || ok {
		t.Fatalf("expected false after removal, got (%v, %v)", ok, err)
	}
}
