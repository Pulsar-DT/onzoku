package db

import (
	"context"
	"database/sql"
	"io"
	"log/slog"
	"path/filepath"
	"sort"
	"testing"
	"time"

	dbsqlite "github.com/rapidfuge/onzoku/internal/db/sqlite"
)

func TestSetUserLibraryAccessReplace(t *testing.T) {
	ctx := context.Background()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	dbh, err := dbsqlite.Open(filepath.Join(t.TempDir(), "access.db"))
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = dbh.Close() })
	if err := dbsqlite.Apply(dbh, log); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	s, err := NewStore(dbh)
	if err != nil {
		t.Fatalf("store: %v", err)
	}

	libA, err := s.Scanner.UpsertLibrary(ctx, "A", "/a")
	if err != nil {
		t.Fatal(err)
	}
	libB, err := s.Scanner.UpsertLibrary(ctx, "B", "/b")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Users.CreateUser(ctx, &UserModel{ID: "u1", UserName: "u1", Password: "pw"}); err != nil {
		t.Fatal(err)
	}

	if err := s.Users.GrantLibraryAccess(ctx, "u1", libA); err != nil {
		t.Fatal(err)
	}
	if err := s.Users.GrantLibraryAccess(ctx, "u1", libB); err != nil {
		t.Fatal(err)
	}
	ids, err := s.Users.GetUserLibraryAccess(ctx, "u1")
	if err != nil {
		t.Fatal(err)
	}
	sort.Ints(ids)
	if len(ids) != 2 || ids[0] != libA || ids[1] != libB {
		t.Fatalf("after grants = %v, want [%d %d]", ids, libA, libB)
	}

	if err := s.ExecTx(ctx, func(st *Store) error {
		return st.Users.SetUserLibraryAccess(ctx, "u1", []int{libB})
	}); err != nil {
		t.Fatal(err)
	}
	ids, err = s.Users.GetUserLibraryAccess(ctx, "u1")
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) != 1 || ids[0] != libB {
		t.Fatalf("after replace = %v, want [%d]", ids, libB)
	}

	if err := s.ExecTx(ctx, func(st *Store) error {
		return st.Users.SetUserLibraryAccess(ctx, "u1", nil)
	}); err != nil {
		t.Fatal(err)
	}
	ids, err = s.Users.GetUserLibraryAccess(ctx, "u1")
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) != 0 {
		t.Fatalf("after clear = %v, want empty", ids)
	}
}

func TestFlexTime(t *testing.T) {
	cases := []struct {
		name string
		in   any
		want bool
		ts   string
	}{
		{"nil", nil, false, ""},
		{"sqlite mattn stored form", "2026-11-27 08:50:12.906334518+08:00", true, "2026-11-27T00:50:12.906334518Z"},
		{"sqlite second precision", "2026-11-27 08:50:12", true, "2026-11-27T08:50:12Z"},
		{"rfc3339 T form", "2026-11-27T00:50:12.5Z", true, "2026-11-27T00:50:12.5Z"},
		{"bytes", []byte("2026-11-27 08:50:12"), true, "2026-11-27T08:50:12Z"},
		{"garbage", "not a time", false, ""},
		{"int epoch (unhandled)", int64(1), false, ""},
	}
	for _, c := range cases {
		got := FlexTime(c.in)
		if got.Valid != c.want {
			t.Errorf("%s: Valid=%v want %v", c.name, got.Valid, c.want)
			continue
		}
		if c.want && got.Time.UTC().Format(time.RFC3339Nano) != c.ts {
			t.Errorf("%s: got %s want %s", c.name, got.Time.Format(time.RFC3339Nano), c.ts)
		}
	}
	if FlexTime(time.Time{}).Valid {
		t.Errorf("zero time.Time must be invalid")
	}
	if !FlexTime(time.Date(2026, 11, 27, 0, 50, 12, 0, time.UTC)).Valid {
		t.Errorf("real time.Time must be valid")
	}
}

func TestModelToAPIEmission(t *testing.T) {
	m := &TrackModel{ID: "t1", Title: "T", Artist: "A"}
	c := m.ToAPI()
	if c.Works != nil || c.Movements != nil || c.Groupings != nil {
		t.Errorf("empty: works=%v movements=%v groupings=%v, want all absent",
			c.Works, c.Movements, c.Groupings)
	}

	m = &TrackModel{ID: "t2", Title: "T", Artist: "A", Work: "Symphony No. 5", MBZWorkID: "b4fa15c7-4f48-4c4f-9c8b-1f1a2d3e4f5a"}
	c = m.ToAPI()
	if len(c.Works) != 1 || c.Works[0].Name != "Symphony No. 5" || c.Works[0].MusicBrainzID != m.MBZWorkID {
		t.Errorf("work: %+v", c.Works)
	}

	m = &TrackModel{ID: "t3", Title: "T", Artist: "A", MovementNumber: 3, MovementCount: 5, MovementName: "Allegro"}
	c = m.ToAPI()
	if len(c.Movements) != 1 || c.Movements[0].Number != 3 || c.Movements[0].Count != 5 || c.Movements[0].Name != "Allegro" {
		t.Errorf("movement: %+v", c.Movements)
	}

	m = &TrackModel{ID: "t4", Title: "T", Artist: "A", GroupingsJSON: JSONSlice[string]{"[Video]", "Remix"}}
	c = m.ToAPI()
	if len(c.Groupings) != 2 || c.Groupings[0] != "[Video]" || c.Groupings[1] != "Remix" {
		t.Errorf("groupings: %v", c.Groupings)
	}

	a := &ArtistModel{ID: "a1", Name: "Test Artist", Disambiguation: "German electronic duo"}
	if got := a.ToAPI(); got.Disambiguation != "German electronic duo" {
		t.Errorf("disambiguation: %q", got.Disambiguation)
	}

	r := &RadioStationModel{ID: "r1", Name: "Station", StreamURL: "https://s.example/live"}
	if got := r.ToAPI(); got.HomeURL != "" || got.CoverArt != "" {
		t.Errorf("bare radio: homePageUrl=%q coverArt=%q", got.HomeURL, got.CoverArt)
	}
	r.HomepageURL = "https://station.example"
	r.CoverArtPath = "/data/art/radio/r1.jpg"
	if got := r.ToAPI(); got.HomeURL != "https://station.example" || got.CoverArt != "ir-r1" {
		t.Errorf("radio: %+v", got)
	}

	alb := &AlbumModel{ID: "a1", Name: "N", ReleaseTypesJSON: JSONSlice[string]{"album"}, EnrichedReleaseType: "single", EnrichedReleaseTypeSource: "tag"}
	if got := alb.ToAPI(); len(got.ReleaseTypes) != 1 || got.ReleaseTypes[0] != "album" {
		t.Errorf("tagged releaseTypes: %v", got.ReleaseTypes)
	}
	alb = &AlbumModel{ID: "a2", Name: "N", ReleaseTypesJSON: JSONSlice[string]{" "}, EnrichedReleaseType: "ep", EnrichedReleaseTypeSource: "heuristic"}
	if got := alb.ToAPI(); len(got.ReleaseTypes) != 1 || got.ReleaseTypes[0] != "ep" || got.EnrichedReleaseTypeSource != "heuristic" {
		t.Errorf("heuristic releaseTypes: %+v", got)
	}
}

func TestPlaylistFractionalDurationScan(t *testing.T) {
	ctx := context.Background()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	dbh, err := dbsqlite.Open(filepath.Join(t.TempDir(), "playlist.db"))
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = dbh.Close() })
	if err := dbsqlite.Apply(dbh, log); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	s, err := NewStore(dbh)
	if err != nil {
		t.Fatalf("store: %v", err)
	}

	if err := s.Users.CreateUser(ctx, &UserModel{ID: "u1", UserName: "u1", Password: "pw"}); err != nil {
		t.Fatal(err)
	}
	libID, err := s.Scanner.UpsertLibrary(ctx, "Lib", "/music")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Scanner.UpsertFolder(ctx, "f1", libID, "", "f1"); err != nil {
		t.Fatal(err)
	}
	if err := s.Scanner.UpsertTrack(ctx, &TrackModel{
		ID:        "t1",
		LibraryID: sql.NullInt64{Int64: int64(libID), Valid: true},
		FolderID:  "f1",
		Path:      "/music/f1/t1.flac",
		Suffix:    "flac",
		Title:     "Song",
		Lyrics:    []byte("[]"),
		Duration:  214.37,
		Size:      5120,
	}); err != nil {
		t.Fatal(err)
	}

	if err := s.Playlists.CreatePlaylist(ctx, &PlaylistModel{ID: "p1", OwnerID: "u1", Name: "Mix"}, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.Playlists.UpdatePlaylistTracks(ctx, "p1", []string{"t1"}); err != nil {
		t.Fatal(err)
	}

	all, err := s.Playlists.GetPlaylists(ctx)
	if err != nil {
		t.Fatalf("GetPlaylists after fractional track add: %v", err)
	}
	if len(all) != 1 || all[0].SongCount != 1 || all[0].ToAPI().Duration != 214 {
		t.Fatalf("GetPlaylists = %+v", all)
	}
	byUser, err := s.Playlists.GetPlaylistsByUser(ctx, "u1")
	if err != nil {
		t.Fatalf("GetPlaylistsByUser: %v", err)
	}
	if len(byUser) != 1 || byUser[0].ToAPI().Duration != 214 {
		t.Fatalf("GetPlaylistsByUser = %+v", byUser)
	}
	single, err := s.Playlists.GetPlaylist(ctx, "p1")
	if err != nil || single == nil || single.ToAPI().Duration != 214 {
		t.Fatalf("GetPlaylist = (%+v, %v)", single, err)
	}
}
