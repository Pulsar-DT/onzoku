package db_test

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/pulsar-dt/onzoku/internal/db"
	"github.com/pulsar-dt/onzoku/internal/db/sqlite"
)

func openScrobbleTargetsTestDB(t *testing.T) (*db.Store, *db.ScrobbleTargetsRepo) {
	t.Helper()
	sqlDB, err := sqlite.Open(":memory:")
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	if err := sqlite.Apply(sqlDB, nil); err != nil {
		_ = sqlDB.Close()
		t.Fatalf("sqlite.Apply: %v", err)
	}
	store, err := db.NewStore(sqlDB)
	if err != nil {
		_ = sqlDB.Close()
		t.Fatalf("db.NewStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	ctx := context.Background()
	for _, uid := range []string{"u1", "u2"} {
		if err := store.Users.CreateUser(ctx, &db.UserModel{
			ID:        uid,
			UserName:  uid,
			Password:  "pw",
			CreatedAt: time.Now(),
			UpdatedAt: time.Now(),
		}); err != nil {
			t.Fatalf("CreateUser(%s): %v", uid, err)
		}
	}
	repo, err := db.NewScrobbleTargetsRepo(store.DB())
	if err != nil {
		t.Fatalf("NewScrobbleTargetsRepo: %v", err)
	}
	return store, repo
}

func TestScrobbleTargetsRepoCRUDAndIsolation(t *testing.T) {
	store, repo := openScrobbleTargetsTestDB(t)
	ctx := context.Background()

	has, err := repo.HasEnabledForUser(ctx, "u1")
	if err != nil || has {
		t.Fatalf("HasEnabledForUser initially = (%v, %v), want (false, nil)", has, err)
	}

	t1 := &db.ScrobbleTarget{
		ID:                "st-001",
		UserID:            "u1",
		Name:              "My Maloja",
		BaseURL:           "https://maloja.example.com/apis/listenbrainz",
		Token:             "enc:v1:secret1",
		Username:          "alice",
		Enabled:           true,
		ScrobbleEnabled:   true,
		NowPlayingEnabled: true,
		LoveEnabled:       false,
	}
	t2 := &db.ScrobbleTarget{
		ID:                "st-002",
		UserID:            "u1",
		Name:              "My Koito",
		BaseURL:           "https://koito.example.com/apis/listenbrainz",
		Token:             "enc:v1:secret2",
		Username:          "alice_k",
		Enabled:           false,
		ScrobbleEnabled:   true,
		NowPlayingEnabled: false,
		LoveEnabled:       true,
	}
	if err := repo.Create(ctx, t1); err != nil {
		t.Fatalf("Create t1: %v", err)
	}
	if err := repo.Create(ctx, t2); err != nil {
		t.Fatalf("Create t2: %v", err)
	}

	has, err = repo.HasEnabledForUser(ctx, "u1")
	if err != nil || !has {
		t.Fatalf("HasEnabledForUser = (%v, %v), want (true, nil)", has, err)
	}

	got, err := repo.Get(ctx, "u1", "st-001")
	if err != nil || got == nil {
		t.Fatalf("Get t1: (%+v, %v)", got, err)
	}
	if got.Name != "My Maloja" || got.BaseURL != t1.BaseURL || got.Token != t1.Token || got.LoveEnabled {
		t.Fatalf("unexpected t1 fields: %+v", got)
	}

	// User isolation: u2 cannot read, update, or delete u1's target.
	if other, err := repo.Get(ctx, "u2", "st-001"); err != nil || other != nil {
		t.Fatalf("u2 Get u1 target = (%+v, %v), want (nil, nil)", other, err)
	}
	badUpdate := *t1
	badUpdate.UserID = "u2"
	badUpdate.Name = "Hijacked"
	if err := repo.Update(ctx, &badUpdate); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("u2 Update u1 target err = %v, want sql.ErrNoRows", err)
	}
	if err := repo.Delete(ctx, "u2", "st-001"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("u2 Delete u1 target err = %v, want sql.ErrNoRows", err)
	}

	all, err := repo.ListByUser(ctx, "u1")
	if err != nil || len(all) != 2 {
		t.Fatalf("ListByUser = (%d, %v), want 2", len(all), err)
	}
	enabled, err := repo.ListEnabledByUser(ctx, "u1")
	if err != nil || len(enabled) != 1 || enabled[0].ID != "st-001" {
		t.Fatalf("ListEnabledByUser = (%+v, %v), want [st-001]", enabled, err)
	}

	// Update t2 to enabled.
	t2.Enabled = true
	t2.Name = "Koito Updated"
	if err := repo.Update(ctx, t2); err != nil {
		t.Fatalf("Update t2: %v", err)
	}
	byID, err := repo.GetByID(ctx, "st-002")
	if err != nil || byID == nil || !byID.Enabled || byID.Name != "Koito Updated" {
		t.Fatalf("GetByID t2 = (%+v, %v)", byID, err)
	}

	// Delete t1.
	if err := repo.Delete(ctx, "u1", "st-001"); err != nil {
		t.Fatalf("Delete t1: %v", err)
	}
	if deleted, err := repo.Get(ctx, "u1", "st-001"); err != nil || deleted != nil {
		t.Fatalf("Get after delete = (%+v, %v), want (nil, nil)", deleted, err)
	}

	// EnqueueTargetOutboxRetry + service key helpers.
	if svc := db.OutboxServiceForTarget("st-002"); svc != "lbt:st-002" {
		t.Fatalf("OutboxServiceForTarget = %q, want lbt:st-002", svc)
	}
	if tid, ok := db.ParseOutboxTargetService("lbt:st-002"); !ok || tid != "st-002" {
		t.Fatalf("ParseOutboxTargetService = (%q, %v), want (st-002, true)", tid, ok)
	}
	if _, ok := db.ParseOutboxTargetService(db.OutboxServiceListenBrainz); ok {
		t.Fatal("ParseOutboxTargetService unexpectedly matched listenbrainz")
	}

	if err := store.Scanner.UpsertArtist(ctx, "ar1", "Artist", "Artist"); err != nil {
		t.Fatal(err)
	}
	if err := store.Scanner.CreateAlbum(ctx, "al1", 1, "Album", "Album"); err != nil {
		t.Fatal(err)
	}
	if err := store.Scanner.UpsertTrack(ctx, &db.TrackModel{
		ID: "tr1", FolderID: "/music", Path: "/music/tr1.flac", Title: "Song", Artist: "Artist", Album: "Album", Lyrics: []byte("[]"),
	}); err != nil {
		t.Fatal(err)
	}

	dueAt := time.Now().UTC().Add(5 * time.Minute)
	if err := repo.EnqueueTargetOutboxRetry(ctx, db.OutboxRow{
		UserID:    "u1",
		TrackID:   "tr1",
		Kind:      db.OutboxKindScrobble,
		EventTime: time.Now().UTC(),
	}, "st-002", 1, dueAt); err != nil {
		t.Fatalf("EnqueueTargetOutboxRetry: %v", err)
	}

	// Should not be claimed before dueAt.
	early, err := store.Integrations.ClaimOutbox(ctx, time.Now().UTC(), 10)
	if err != nil || len(early) != 0 {
		t.Fatalf("ClaimOutbox before dueAt = (%d, %v), want 0", len(early), err)
	}
	// Claimable at/after dueAt.
	claimed, err := store.Integrations.ClaimOutbox(ctx, dueAt.Add(time.Second), 10)
	if err != nil || len(claimed) != 1 {
		t.Fatalf("ClaimOutbox after dueAt = (%d, %v), want 1", len(claimed), err)
	}
	if claimed[0].Service != "lbt:st-002" || claimed[0].Attempts != 1 {
		t.Fatalf("claimed row = %+v, want service=lbt:st-002 attempts=1", claimed[0])
	}
}
