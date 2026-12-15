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

	dbsqlite "github.com/pulsar-dt/onzoku/internal/db/sqlite"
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

	a := &ArtistModel{ID: "a1", Name: "Test Artist", Disambiguation: "German electronic duo", LargeImageURL: "/var/lib/onzoku/art/a1.jpg"}
	if got := a.ToAPI(); got.Disambiguation != "German electronic duo" || got.ArtistImageURL != "" {
		t.Errorf("local artist art should not leak into ToAPI(): disambiguation=%q artistImageUrl=%q", got.Disambiguation, got.ArtistImageURL)
	}
	a.LargeImageURL = "/rest/publicCover.view?id=ar-a1&token=tok"
	if got := a.ToAPI(); got.ArtistImageURL != "" {
		t.Errorf("relative artistImageUrl should not leak from ToAPI(): %q", got.ArtistImageURL)
	}
	a.LargeImageURL = "https://assets.fanart.tv/fanart/music/a1/artistthumb/thumb.jpg"
	if got := a.ToAPI(); got.ArtistImageURL != "https://assets.fanart.tv/fanart/music/a1/artistthumb/thumb.jpg" {
		t.Errorf("external artistImageUrl should be preserved in ToAPI(): %q", got.ArtistImageURL)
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

func TestPerfOptimizationsDB(t *testing.T) {
	ctx := context.Background()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	dbh, err := dbsqlite.Open(filepath.Join(t.TempDir(), "perf.db"))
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
	gen0 := s.Users.LibAccessGen()
	if err := s.Users.GrantLibraryAccess(ctx, "u1", libID); err != nil {
		t.Fatal(err)
	}
	if s.Users.LibAccessGen() <= gen0 {
		t.Fatalf("expected LibAccessGen to increment after GrantLibraryAccess")
	}
	if err := s.Scanner.UpsertFolder(ctx, "f1", libID, "", "f1"); err != nil {
		t.Fatal(err)
	}
	if err := s.Artists.CreateArtist(ctx, &ArtistModel{ID: "ar1", Name: "Artist One", SortArtistName: "artist one"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB().ExecContext(ctx,
		`INSERT INTO album (id, library_id, name, album_artist, album_artist_id, sort_album_name, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`,
		"al1", libID, "Album One", "Artist One", "ar1", "album one",
	); err != nil {
		t.Fatal(err)
	}
	for i, tid := range []string{"t1", "t2", "t3"} {
		if err := s.Scanner.UpsertTrack(ctx, &TrackModel{
			ID:        tid,
			LibraryID: sql.NullInt64{Int64: int64(libID), Valid: true},
			FolderID:  "f1",
			Path:      "/music/f1/" + tid + ".flac",
			Suffix:    "flac",
			Title:     "Song " + tid,
			SortTitle: "song " + tid,
			Artist:    "Artist One",
			ArtistID:  sql.NullString{String: "ar1", Valid: true},
			Album:     "Album One",
			AlbumID:   sql.NullString{String: "al1", Valid: true},
			Genre:     "Rock",
			Lyrics:    []byte("[]"),
			Duration:  float64(100 + i*10),
			Size:      1024,
		}); err != nil {
			t.Fatal(err)
		}
	}

	// Batch getters
	tracks, err := s.Tracks.GetTracksByIDs(ctx, "u1", []string{"t3", "t1", "t3", "missing"})
	if err != nil || len(tracks) != 2 || tracks["t1"] == nil || tracks["t3"] == nil {
		t.Fatalf("GetTracksByIDs = (%v, %v)", tracks, err)
	}
	albums, err := s.Albums.GetAlbumsByIDs(ctx, "u1", []string{"al1", "missing"})
	if err != nil || len(albums) != 1 || albums["al1"] == nil {
		t.Fatalf("GetAlbumsByIDs = (%v, %v)", albums, err)
	}
	artists, err := s.Artists.GetArtistsByIDs(ctx, "u1", []string{"ar1", "missing"})
	if err != nil || len(artists) != 1 || artists["ar1"] == nil {
		t.Fatalf("GetArtistsByIDs = (%v, %v)", artists, err)
	}

	// AppendPlaylistTracks fast path
	if err := s.Playlists.CreatePlaylist(ctx, &PlaylistModel{ID: "p1", OwnerID: "u1", Name: "Mix"}, []string{"t1"}); err != nil {
		t.Fatal(err)
	}
	if err := s.Playlists.AppendPlaylistTracks(ctx, "p1", []string{"t2", "t3"}); err != nil {
		t.Fatalf("AppendPlaylistTracks: %v", err)
	}
	plTracks, err := s.Playlists.GetPlaylistTracks(ctx, "u1", "p1")
	if err != nil || len(plTracks) != 3 || plTracks[0].ID != "t1" || plTracks[1].ID != "t2" || plTracks[2].ID != "t3" {
		t.Fatalf("GetPlaylistTracks after append = (%+v, %v)", plTracks, err)
	}
	pl, err := s.Playlists.GetPlaylist(ctx, "p1")
	if err != nil || pl == nil || pl.SongCount != 3 || int(pl.Duration) != 330 {
		t.Fatalf("GetPlaylist after append = (%+v, %v)", pl, err)
	}

	// SmartPlaylist EvaluateSummary parity with Evaluate
	sp := &SmartPlaylistModel{
		ID:       "sp1",
		UserID:   "u1",
		Name:     "All Rock",
		Rules:    SmartPlaylistRules{Match: "all", Conditions: []SmartPlaylistCondition{{Field: "genre", Op: "is", Value: "Rock"}}},
		SortBy:   "title",
		MaxItems: 10,
	}
	now := time.Now().UTC()
	evalTracks, err := s.SmartPlaylists.Evaluate(ctx, "u1", sp, now)
	if err != nil {
		t.Fatalf("Evaluate: %v", err)
	}
	summary, err := s.SmartPlaylists.EvaluateSummary(ctx, "u1", sp, now)
	if err != nil {
		t.Fatalf("EvaluateSummary: %v", err)
	}
	if summary.SongCount != len(evalTracks) || summary.TotalDuration != 330 || summary.FirstTrackID != evalTracks[0].ID {
		t.Fatalf("EvaluateSummary = %+v, want count=%d dur=330 first=%s", summary, len(evalTracks), evalTracks[0].ID)
	}

	// ScrobbleGen bump
	sGen0 := s.Interactions.ScrobbleGen()
	if err := s.Interactions.AddScrobble(ctx, "u1", "t1"); err != nil {
		t.Fatal(err)
	}
	if s.Interactions.ScrobbleGen() <= sGen0 {
		t.Fatalf("expected ScrobbleGen to increment after AddScrobble")
	}

	// RemoveListenBrainzSyncTracks chunked delete
	for _, tid := range []string{"t1", "t2", "t3"} {
		if err := s.Integrations.AddListenBrainzSyncTrack(ctx, "u1", tid); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Integrations.RemoveListenBrainzSyncTracks(ctx, "u1", []string{"t1", "t3"}); err != nil {
		t.Fatalf("RemoveListenBrainzSyncTracks: %v", err)
	}
	rem, err := s.Integrations.ListListenBrainzSyncTracks(ctx, "u1")
	if err != nil || len(rem) != 1 || rem[0] != "t2" {
		t.Fatalf("remaining sync tracks = (%v, %v), want [t2]", rem, err)
	}
}
