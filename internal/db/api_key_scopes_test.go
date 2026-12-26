package db

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	dbsqlite "github.com/pulsar-dt/onzoku/internal/db/sqlite"
)

func TestAPIKeyScopesAndTelemetryRepo(t *testing.T) {
	ctx := context.Background()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	dbh, err := dbsqlite.Open(filepath.Join(t.TempDir(), "apikey_scopes.db"))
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

	u := &UserModel{
		ID:        "u-scope-1",
		UserName:  "scopeuser",
		Name:      "Scope User",
		Email:     "scope@example.com",
		Password:  "enc",
		RoleAdmin: true,
	}
	if err := store.Users.CreateUser(ctx, u); err != nil {
		t.Fatalf("CreateUser: %v", err)
	}

	// 1. Default scopes when empty -> "*".
	defaultKey := &APIKeyModel{
		ID:         "k-default",
		UserID:     u.ID,
		Name:       "legacy",
		APIKeyHash: "hash-default",
	}
	if err := store.Users.CreateAPIKey(ctx, defaultKey); err != nil {
		t.Fatalf("CreateAPIKey default: %v", err)
	}
	gotDef, err := store.Users.GetAPIKeyByHash(ctx, "hash-default")
	if err != nil || gotDef == nil {
		t.Fatalf("GetAPIKeyByHash default: %v", err)
	}
	if gotDef.Scopes != "*" {
		t.Errorf("default Scopes = %q, want *", gotDef.Scopes)
	}
	if gotDef.LastUsedAt.Valid || gotDef.LastUsedIP != "" {
		t.Errorf("expected empty telemetry initially, got (%v, %q)", gotDef.LastUsedAt, gotDef.LastUsedIP)
	}

	// 2. Explicit scopes + key prefix + UpdateAPIKeyLastUsed.
	scopedKey := &APIKeyModel{
		ID:         "k-scoped",
		UserID:     u.ID,
		Name:       "tv",
		APIKeyHash: "hash-scoped",
		KeyPrefix:  "abcd1234",
		Scopes:     "browse,stream",
	}
	if err := store.Users.CreateAPIKey(ctx, scopedKey); err != nil {
		t.Fatalf("CreateAPIKey scoped: %v", err)
	}

	usedAt := time.Now().UTC().Truncate(time.Second)
	if err := store.Users.UpdateAPIKeyLastUsed(ctx, scopedKey.ID, usedAt, "10.20.30.40"); err != nil {
		t.Fatalf("UpdateAPIKeyLastUsed: %v", err)
	}

	gotByID, err := store.Users.GetAPIKeyByID(ctx, scopedKey.ID)
	if err != nil || gotByID == nil {
		t.Fatalf("GetAPIKeyByID: %v", err)
	}
	if gotByID.KeyPrefix != "abcd1234" || gotByID.Scopes != "browse,stream" {
		t.Errorf("prefix/scopes = (%q, %q), want (abcd1234, browse,stream)", gotByID.KeyPrefix, gotByID.Scopes)
	}
	if !gotByID.LastUsedAt.Valid || !gotByID.LastUsedAt.Time.UTC().Equal(usedAt) || gotByID.LastUsedIP != "10.20.30.40" {
		t.Errorf("telemetry = (%v, %q), want (%v, 10.20.30.40)", gotByID.LastUsedAt, gotByID.LastUsedIP, usedAt)
	}

	// Verify ListAllAPIKeys and GetAPIKeysByUserID also scan the new columns.
	byUser, err := store.Users.GetAPIKeysByUserID(ctx, u.ID)
	if err != nil || len(byUser) != 2 {
		t.Fatalf("GetAPIKeysByUserID: len=%d err=%v", len(byUser), err)
	}
	all, err := store.Users.ListAllAPIKeys(ctx)
	if err != nil || len(all) < 2 {
		t.Fatalf("ListAllAPIKeys: len=%d err=%v", len(all), err)
	}
	foundScoped := false
	for _, rec := range all {
		if rec.ID == scopedKey.ID {
			foundScoped = true
			if rec.KeyPrefix != "abcd1234" || rec.Scopes != "browse,stream" || rec.LastUsedIP != "10.20.30.40" || !rec.LastUsedAt.Valid {
				t.Errorf("ListAllAPIKeys record mismatch: %+v", rec)
			}
		}
	}
	if !foundScoped {
		t.Fatalf("scoped key missing from ListAllAPIKeys")
	}
}
