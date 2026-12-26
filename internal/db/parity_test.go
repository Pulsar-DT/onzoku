package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	dbpostgres "github.com/pulsar-dt/onzoku/internal/db/postgres"
	dbsqlite "github.com/pulsar-dt/onzoku/internal/db/sqlite"
	"github.com/pulsar-dt/onzoku/internal/types"
)

type fp struct {
	t     *testing.T
	lines []string
}

func (f *fp) op(name string, err error) {
	if err != nil {
		f.t.Fatalf("op %s: %v", name, err)
	}
}

func (f *fp) line(name, format string, args ...any) {
	f.lines = append(f.lines, fmt.Sprintf(name+" = "+format, args...))
}

func (f *fp) ids(name string, ids []string) {
	s := append([]string(nil), ids...)
	sort.Strings(s)
	f.line(name, "%q", s)
}

func (f *fp) pin(name, got, want string) {
	if got != want {
		f.t.Fatalf("%s = %q, want %q", name, got, want)
	}
}

func canonJSON(b []byte) string {
	if len(b) == 0 {
		return "null"
	}
	var v any
	if err := json.Unmarshal(b, &v); err != nil {
		return string(b)
	}
	out, _ := json.Marshal(v)
	return string(out)
}

func canonBytes(b []byte) string { return canonJSON(b) }

func sortedPaths(m map[string]string) string {
	pairs := make([]string, 0, len(m))
	for id, p := range m {
		pairs = append(pairs, id+"="+p)
	}
	sort.Strings(pairs)
	return strings.Join(pairs, " ")
}

func TestRepoParity(t *testing.T) {
	ctx := context.Background()

	fpA := runSQLiteLeg(t, ctx)
	fpB := runSQLiteLeg(t, ctx)
	assertSameFP(t, "sqlite run1 vs run2", fpA, fpB)

	if dsn := os.Getenv("ONZOKU_PARITY_PG_DSN"); dsn != "" {
		fpPG := runPGLeg(t, ctx, dsn)
		assertSameFP(t, "sqlite vs postgres", fpA, fpPG)
	} else {
		t.Logf("ONZOKU_PARITY_PG_DSN unset; PG leg skipped (%d fingerprint lines on sqlite)", len(fpA))
	}
}

func assertSameFP(t *testing.T, label string, a, b []string) {
	t.Helper()
	if len(a) != len(b) {
		t.Fatalf("%s: %d vs %d fingerprint lines", label, len(a), len(b))
	}
	for i := range a {
		if a[i] != b[i] {
			t.Fatalf("%s: line %d differs:\n  %s\n  %s", label, i, a[i], b[i])
		}
	}
}

func runSQLiteLeg(t *testing.T, ctx context.Context) []string {
	t.Helper()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	dbh, err := dbsqlite.Open(filepath.Join(t.TempDir(), "parity.db"))
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = dbh.Close() })
	if err := dbsqlite.Apply(dbh, log); err != nil {
		t.Fatalf("sqlite migrate: %v", err)
	}
	if _, err := dbh.Exec(`DELETE FROM library WHERE id = 1 AND name = 'Music Library'`); err != nil {
		t.Fatalf("sqlite drop seeded library: %v", err)
	}
	if _, err := dbh.Exec(`DELETE FROM sqlite_sequence WHERE name = 'library'`); err != nil {
		t.Fatalf("sqlite reset library sequence: %v", err)
	}
	store, err := NewStore(dbh)
	if err != nil {
		t.Fatalf("new store: %v", err)
	}
	return runScenario(t, ctx, store)
}

func runPGLeg(t *testing.T, ctx context.Context, dsn string) []string {
	t.Helper()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	dbh, err := dbpostgres.Open(dsn)
	if err != nil {
		t.Fatalf("open postgres: %v", err)
	}
	t.Cleanup(func() { _ = dbh.Close() })
	if err := dbpostgres.Migrate(dbh, log); err != nil {
		t.Fatalf("postgres migrate: %v", err)
	}
	if _, err := dbh.Exec(`TRUNCATE "user", user_props, user_api_key, user_library_access,
		playlist, playlist_tracks, track_stats, album_stats, artist_stats,
		scrobbles, bookmark, chat_message, share, share_file, search_index,
		media_file, media_file_artists, album_artists, library_artist,
		internet_radio, podcast_channel, podcast_episode, scan_file, scan,
		folder, album, artist, library RESTART IDENTITY CASCADE`); err != nil {
		t.Fatalf("postgres truncate: %v", err)
	}
	store, err := NewStore(dbh)
	if err != nil {
		t.Fatalf("new store: %v", err)
	}
	return runScenario(t, ctx, store)
}

const (
	u1, u2         = "u1", "u2"
	a1, a2, a3, a4 = "a1", "a2", "a3", "a4"
	al1, al2, al3  = "al1", "al2", "al3"
	t1, t2, t3     = "t1", "t2", "t3"
	t4, t5, t6, t7 = "t4", "t5", "t6", "t7"
	f1, f2         = "f1", "f2"
	va             = "va"
)

var fixedNow = time.Date(2026, 11, 12, 12, 0, 0, 0, time.UTC)

func track(libID int, id, path, title, artist, album, genre string, year, trk int, artistID, albumID string) *TrackModel {
	return &TrackModel{
		ID:                  id,
		LibraryID:           sql.NullInt64{Int64: int64(libID), Valid: libID > 0},
		Path:                path,
		Title:               title,
		Artist:              artist,
		ArtistID:            sql.NullString{String: artistID, Valid: artistID != ""},
		Album:               album,
		AlbumID:             sql.NullString{String: albumID, Valid: albumID != ""},
		Genre:               genre,
		Year:                year,
		TrackNumber:         trk,
		DiscNumber:          1,
		SortTitle:           title,
		SortName:            artist,
		FolderID:            f1,
		Suffix:              "flac",
		Size:                1000,
		Duration:            2.0,
		BitRate:             900,
		SampleRate:          44100,
		Channels:            1,
		BitDepth:            16,
		BirthTime:           sql.NullTime{Time: fixedNow, Valid: true},
		Lyrics:              []byte("[]"),
		ReleaseDate:         "",
		OriginalReleaseDate: "",
		Version:             "",
		Label:               "",
		ReleaseType:         "",
		MBZReleaseGroupID:   "",
	}
}

func trackFingerprint(f *fp, name string, tr *TrackModel) {
	f.line(name,
		"%s|%s|%s|%s|y=%d|trk=%d|disc=%d|dur=%.1f|br=%d|sr=%d|ch=%d|bd=%d|bpm=%d|rg=%.2f/%.2f/%.2f/%.2f|mood=%s|isrc=%s|genre=%s|exp=%s|comp=%s|cmt=%s|lyrics=%s|size=%d|sfx=%s|starred=%v|aid=%s|rel=%s|orig=%s|ver=%s|rgid=%s|lbl=%s|rtype=%s",
		tr.Title, tr.Artist, tr.Album, tr.Genre, tr.Year, tr.TrackNumber, tr.DiscNumber,
		tr.Duration, tr.BitRate, tr.SampleRate, tr.Channels, tr.BitDepth, tr.BPM,
		tr.RGTrackGain.Float64, tr.RGTrackPeak.Float64, tr.RGAlbumGain.Float64, tr.RGAlbumPeak.Float64,
		canonJSON(mustJSON(tr.MoodsJSON)), canonJSON(mustJSON(tr.ISRCJSON)),
		canonJSON(mustJSON(tr.GenresJSON)), tr.ExplicitStatus, tr.DisplayComposer, tr.Comment,
		canonBytes(tr.Lyrics), tr.Size, tr.Suffix, tr.StarredAt.Valid,
		tr.AlbumID.String, tr.ReleaseDate, tr.OriginalReleaseDate, tr.Version, tr.MBZReleaseGroupID, tr.Label, tr.ReleaseType)
}

func mustJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

func runScenario(t *testing.T, ctx context.Context, s *Store) []string {
	t.Helper()
	f := &fp{t: t}

	f.op("user.create.u1", s.Users.CreateUser(ctx, &UserModel{
		ID: u1, UserName: "user1", Name: "User One", Password: "pw1",
		RoleAdmin: true, RoleSettings: true, RoleStream: true, RoleDownload: true,
		RolePlaylist: true, RoleShare: true,
	}))
	f.op("user.create.u2", s.Users.CreateUser(ctx, &UserModel{
		ID: u2, UserName: "user2", Name: "User Two", Password: "pw2",
		RoleSettings: true, RoleStream: true,
	}))

	libID, err := s.Scanner.UpsertLibrary(ctx, "Lib", "/lib")
	f.op("library.upsert", err)
	f.line("library.upsert", "%d", libID)
	f.pin("library.first.id", fmt.Sprint(libID), "1")
	f.op("access.grant.u1", s.Users.GrantLibraryAccess(ctx, u1, libID))

	lib, err := s.Core.GetLibrary(ctx, libID)
	f.op("library.get", err)
	f.line("library.get", "%s|%s|songs=%d", lib.Name, lib.Path, lib.TotalSongs)
	libs, err := s.Core.GetAllLibraries(ctx)
	f.op("library.all", err)
	f.line("library.all", "n=%d", len(libs))

	again, err := s.Scanner.UpsertLibrary(ctx, "Lib", "/lib")
	f.op("library.upsert.dup", err)
	f.pin("library.upsert.idempotent", fmt.Sprint(again), fmt.Sprint(libID))

	f.op("folder.upsert.f1", s.Scanner.UpsertFolder(ctx, f1, libID, "", "lib"))
	f.op("folder.upsert.f2", s.Scanner.UpsertFolder(ctx, f2, libID, f1, "sub"))
	f.op("folder.count.f1", s.Scanner.SetFolderCount(ctx, f1, 3))
	f.op("folder.count.f2", s.Scanner.SetFolderCount(ctx, f2, 1))
	roots, err := s.Core.GetRootFolders(ctx, libID)
	f.op("folder.roots", err)
	f.line("folder.roots", "n=%d", len(roots))
	kids, err := s.Core.GetFoldersByParent(ctx, u1, f1)
	f.op("folder.kids", err)
	f.line("folder.kids", "n=%d", len(kids))
	fold, err := s.Core.GetFolder(ctx, u1, f2)
	f.op("folder.get", err)
	f.line("folder.get", "%s|files=%d", fold.Name, fold.NumAudioFiles)
	f.op("folder.update", s.Core.UpdateFolder(ctx, f2, 2))
	fold, err = s.Core.GetFolder(ctx, u1, f2)
	f.op("folder.get2", err)
	f.line("folder.get2", "files=%d", fold.NumAudioFiles)
	f.op("folder.delete", s.Core.DeleteFolder(ctx, f2))
	kids, err = s.Core.GetFoldersByParent(ctx, u1, f1)
	f.op("folder.kids2", err)
	f.line("folder.kids.after.delete", "n=%d", len(kids))

	f.op("scan.batch1", s.ExecTx(ctx, func(st *Store) error {
		if err := st.Scanner.UpsertArtist(ctx, a1, "Test Artist", "Test, Artist"); err != nil {
			return err
		}
		if err := st.Scanner.UpsertArtist(ctx, a2, "Guest One", "Guest, One"); err != nil {
			return err
		}
		if err := st.Scanner.UpsertArtist(ctx, a3, "Zeta Artist", "Zeta, Artist"); err != nil {
			return err
		}
		if err := st.Scanner.CreateAlbum(ctx, al1, libID, "Album One", "One, Album"); err != nil {
			return err
		}
		t1f := track(libID, t1, "/lib/album1/track-a.flac", "Track A", "Test Artist", "Album One", "Ambient", 2020, 1, a1, al1)
		t1f.BPM = 120
		t1f.RGTrackGain = sql.NullFloat64{Float64: -8.5, Valid: true}
		t1f.RGTrackPeak = sql.NullFloat64{Float64: 0.95, Valid: true}
		t1f.RGAlbumGain = sql.NullFloat64{Float64: -9.1, Valid: true}
		t1f.RGAlbumPeak = sql.NullFloat64{Float64: 0.91, Valid: true}
		t1f.MoodsJSON = JSONSlice[string]{"chill", "relaxed"}
		t1f.ISRCJSON = JSONSlice[string]{"USX120000001"}
		t1f.GenresJSON = JSONSlice[types.ItemGenre]{{Name: "Ambient"}}
		t1f.ExplicitStatus = "explicit"
		t1f.DisplayComposer = "Composer One"
		t1f.Comment = "parity comment"
		t1f.Lyrics = []byte(`[{"source":"embedded","text":"hello parity"}]`)
		t1f.ReleaseDate = "2020-06-15"
		t1f.Version = "Deluxe"
		t1f.Label = "Fix Records"
		t1f.ReleaseType = "digital"
		t1f.MBZReleaseGroupID = "rg-parity"
		if err := st.Scanner.UpsertTrack(ctx, t1f); err != nil {
			return err
		}
		t2f := track(libID, t2, "/lib/album1/track-b.flac", "Track B", "Test Artist", "Album One", "Ambient", 2020, 2, a1, al1)
		t2f.ReleaseDate = "2020-06-15"
		if err := st.Scanner.UpsertTrack(ctx, t2f); err != nil {
			return err
		}
		t3f := track(libID, t3, "/lib/album1/track-c.mp3", "Track C", "Test Artist", "Album One", "Rock", 2021, 3, a1, al1)
		t3f.ReleaseDate = "2020-06-15"
		if err := st.Scanner.UpsertTrack(ctx, t3f); err != nil {
			return err
		}
		if err := st.Scanner.SetTrackArtists(ctx, t1, []ArtistRole{{ArtistID: a1}}); err != nil {
			return err
		}
		if err := st.Scanner.SetTrackArtists(ctx, t2, []ArtistRole{{ArtistID: a1}, {ArtistID: a2, Role: "feat"}}); err != nil {
			return err
		}
		if err := st.Scanner.SetTrackArtists(ctx, t3, []ArtistRole{{ArtistID: a1}}); err != nil {
			return err
		}
		for _, p := range []string{"/lib/album1/track-a.flac", "/lib/album1/track-b.flac", "/lib/album1/track-c.mp3"} {
			if err := st.Scanner.UpsertScanFile(ctx, ScanFileRow{Path: p, Type: "audio", Mtime: 1700000000, Size: 1000}); err != nil {
				return err
			}
		}
		return st.Scanner.UpsertScanFile(ctx, ScanFileRow{Path: "/lib/readme.txt", Type: "other", Mtime: 1700000000, Size: 10})
	}))

	f.op("scan.batch2", s.ExecTx(ctx, func(st *Store) error {
		t3u := track(libID, t3, "/lib/album1/track-c.mp3", "Track C", "Test Artist", "Album One", "Rock", 2022, 3, a1, al1)
		t3u.Comment = "updated"
		t3u.ReleaseDate = "2020-06-15"
		if err := st.Scanner.UpsertTrack(ctx, t3u); err != nil {
			return err
		}
		if err := st.Scanner.CreateAlbum(ctx, al2, libID, "Best Of", "Of, Best"); err != nil {
			return err
		}
		if err := st.Scanner.UpsertArtist(ctx, a4, "Ghost Artist", "Ghost, Artist"); err != nil {
			return err
		}
		t4f := track(libID, t4, "/lib/best-of/d.flac", "Track D", "Zeta Artist", "Best Of", "Rock", 2019, 1, a3, al2)
		t4f.ReleaseDate = "2019-03"
		if err := st.Scanner.UpsertTrack(ctx, t4f); err != nil {
			return err
		}
		if err := st.Scanner.UpsertTrack(ctx, track(libID, t5, "/lib/best-of/e.flac", "Track E", "Test Artist", "Best Of", "Ambient", 2020, 2, a1, al2)); err != nil {
			return err
		}
		if err := st.Scanner.UpsertTrack(ctx, track(libID, t6, "/lib/best-of/f.flac", "Track F", "Guest One", "Best Of", "", 2021, 3, a2, al2)); err != nil {
			return err
		}
		if err := st.Scanner.UpsertTrack(ctx, track(libID, t7, "/lib/best-of/g.flac", "Track G", "Ghost Artist", "Best Of", "Jazz", 2018, 4, a4, al2)); err != nil {
			return err
		}
		if err := st.Scanner.SetTrackArtists(ctx, t4, []ArtistRole{{ArtistID: a3}}); err != nil {
			return err
		}
		if err := st.Scanner.SetTrackArtists(ctx, t5, []ArtistRole{{ArtistID: a1}}); err != nil {
			return err
		}
		if err := st.Scanner.SetTrackArtists(ctx, t6, []ArtistRole{{ArtistID: a2}}); err != nil {
			return err
		}
		if err := st.Scanner.SetTrackArtists(ctx, t7, []ArtistRole{{ArtistID: a4}}); err != nil {
			return err
		}
		if err := st.Scanner.UpsertScanFile(ctx, ScanFileRow{Path: "/lib/album1/track-a.flac", Type: "audio", Mtime: 1700000000, Size: 1000}); err != nil {
			return err
		}
		for _, p := range []string{"/lib/best-of/d.flac", "/lib/best-of/e.flac", "/lib/best-of/f.flac", "/lib/best-of/g.flac"} {
			if err := st.Scanner.UpsertScanFile(ctx, ScanFileRow{Path: p, Type: "audio", Mtime: 1700000000, Size: 1000}); err != nil {
				return err
			}
		}
		return st.FinalizeAlbums(ctx, al1, al2)
	}))

	n, size, dur, err := s.Scanner.MediaStats(ctx)
	f.op("scan.medstats", err)
	f.line("scan.medstats", "%d|%d|%.1f", n, size, dur)
	cnt, err := s.Scanner.CountMediaFiles(ctx)
	f.op("scan.count", err)
	f.line("scan.count", "%d", cnt)
	f.pin("scan.count.value", fmt.Sprint(cnt), "7")
	paths, err := s.Scanner.ListTrackPaths(ctx)
	f.op("scan.paths", err)
	f.line("scan.paths", "%s", sortedPaths(paths))
	alc, err := s.Scanner.CountAlbumsForLibrary(ctx, libID)
	f.op("scan.albumcount", err)
	f.line("scan.albumcount", "%d", alc)

	artists, err := s.Artists.GetArtists(ctx, u1, 0, "name")
	f.op("artist.list", err)
	names := make([]string, 0, len(artists))
	for _, a := range artists {
		names = append(names, a.Name)
	}
	f.line("artist.list", "%q", names)
	ar, err := s.Artists.GetArtist(ctx, u1, a1)
	f.op("artist.get", err)
	f.line("artist.get", "%s|albums=%d", ar.Name, ar.AlbumCount)
	okID, err := s.Artists.IsArtistID(ctx, a1)
	f.op("artist.isid", err)
	f.line("artist.isid", "%v|%v", okID, func() bool { b, e := s.Artists.IsArtistID(ctx, "zz"); f.op("artist.isid.miss", e); return b }())

	alb, err := s.Albums.GetAlbum(ctx, u1, al1)
	f.op("album.get", err)
	f.line("album.get", "%s|%s|n=%d|y=%d-%d|g=%s|comp=%v|mood=%s|rel=%s|orig=%s|ver=%s|rgid=%s|exp=%s|lbl=%s|rt=%s",
		alb.Name, alb.AlbumArtist, alb.SongCount, alb.MinYear, alb.MaxYear, alb.Genre, alb.Compilation,
		canonJSON(mustJSON(alb.MoodsJSON)), alb.ReleaseDate, alb.OriginalReleaseDate, alb.Version,
		alb.MusicBrainzReleaseGroupID, alb.ExplicitStatus,
		canonJSON(mustJSON(alb.RecordLabelsJSON)), canonJSON(mustJSON(alb.ReleaseTypesJSON)))
	alb2, err := s.Albums.GetAlbum(ctx, u1, al2)
	f.op("album.get2", err)
	f.line("album.get2", "%s|%s|n=%d|comp=%v|rel=%s|ver=%s", alb2.Name, alb2.AlbumArtist, alb2.SongCount, alb2.Compilation, alb2.ReleaseDate, alb2.Version)
	als, err := s.Albums.GetAlbumsByArtist(ctx, u1, a1)
	f.op("album.byartist", err)
	aid := make([]string, 0, len(als))
	for _, a := range als {
		aid = append(aid, a.ID)
	}
	f.line("album.byartist", "%q", aid)
	page1, err := s.Albums.GetAlbumList(ctx, u1, "alphabeticalbyname", 1, 0, 0, 0, "", 0)
	f.op("album.page1", err)
	page2, err := s.Albums.GetAlbumList(ctx, u1, "alphabeticalbyname", 1, 1, 0, 0, "", 0)
	f.op("album.page2", err)
	f.line("album.pages", "%q|%q", albumNames(page1), albumNames(page2))

	tr, err := s.Tracks.GetTrack(ctx, u1, t1)
	f.op("track.get", err)
	trackFingerprint(f, "track.get", tr)
	f.pin("track.get.title", tr.Title, "Track A")
	f.pin("track.get.year.after.rescan", fmt.Sprint(tr.Year), "2020")
	tr3, err := s.Tracks.GetTrack(ctx, u1, t3)
	f.op("track.get3", err)
	f.pin("track.rescan.update.year", fmt.Sprint(tr3.Year), "2022")
	f.pin("track.rescan.update.comment", tr3.Comment, "updated")
	byAlb1, err := s.Tracks.GetTracksByAlbum(ctx, u1, al1)
	f.op("track.byalbum1", err)
	f.ids("track.byalbum1", idsOf(byAlb1))
	byAlb2, err := s.Tracks.GetTracksByAlbum(ctx, u1, al2)
	f.op("track.byalbum2", err)
	f.ids("track.byalbum2", idsOf(byAlb2))
	missing, err := s.Tracks.GetTrack(ctx, u1, "nope")
	f.op("track.get.missing", err)
	f.line("track.get.missing", "%v", missing == nil)

	gs, err := s.Tracks.GetGenreStats(ctx, u1)
	f.op("track.genrestats", err)
	f.line("track.genrestats", "%s", genreStatsLine(gs))
	rock, err := s.Tracks.GetSongsByGenre(ctx, u1, "Rock", 10, 0)
	f.op("track.bygenre", err)
	f.ids("track.bygenre", idsOf(rock))
	rock1, err := s.Tracks.GetSongsByGenre(ctx, u1, "Rock", 1, 0)
	f.op("track.bygenre.p1", err)
	rock2, err := s.Tracks.GetSongsByGenre(ctx, u1, "Rock", 1, 1)
	f.op("track.bygenre.p2", err)
	f.line("track.bygenre.pages", "%q|%q", idsOf(rock1), idsOf(rock2))
	rand, err := s.Tracks.GetRandomSongs(ctx, u1, 3, "Rock", 0, 0, libID)
	f.op("track.random", err)
	f.ids("track.random.rock", idsOf(rand))
	rand2, err := s.Tracks.GetRandomSongs(ctx, u1, 2, "", 2019, 2020, 0)
	f.op("track.random.year", err)
	f.line("track.random.year", "n=%d", len(rand2))
	byArtist, err := s.Tracks.GetTracksByArtist(ctx, u1, a1, 10)
	f.op("track.byartist", err)
	f.ids("track.byartist", idsOf(byArtist))
	f.pin("track.byartist.count", fmt.Sprint(len(byArtist)), "4")
	byArtist1, err := s.Tracks.GetTracksByArtist(ctx, u1, a1, 2)
	f.op("track.byartist.limit", err)
	f.ids("track.byartist.limit", idsOf(byArtist1))
	byGens, err := s.Tracks.GetTracksByGenresExcludingArtist(ctx, u1, []string{"Ambient", "Rock"}, a1, 10)
	f.op("track.bygens.xartist", err)
	f.ids("track.bygens.xartist", idsOf(byGens))
	f.pin("track.bygens.xartist.value", strings.Join(idsOf(byGens), ","), "t4")
	byGensNone, err := s.Tracks.GetTracksByGenresExcludingArtist(ctx, u1, nil, a1, 10)
	f.op("track.bygens.xartist.none", err)
	f.line("track.bygens.xartist.none", "n=%d", len(byGensNone))

	sr, err := s.Search.Search(ctx, "Test", 20, 0)
	f.op("search.test", err)
	f.line("search.test", "%s", searchLine(sr))
	f.pin("search.test.has.a1", hasPair(sr, "artist", a1), "true")
	sr, err = s.Search.Search(ctx, "Tes", 20, 0)
	f.op("search.tes", err)
	f.line("search.tes", "%s", searchLine(sr))
	f.pin("search.tes.has.a1", hasPair(sr, "artist", a1), "true")
	sr, err = s.Search.Search(ctx, "One", 20, 0)
	f.op("search.one", err)
	f.line("search.one", "%s", searchLine(sr))
	f.pin("search.one.has.al1", hasPair(sr, "album", al1), "true")
	sr, err = s.Search.Search(ctx, "Ghost", 20, 0)
	f.op("search.ghost", err)
	f.line("search.ghost", "%s", searchLine(sr))
	f.pin("search.ghost.has.a4", hasPair(sr, "artist", a4), "true")
	ids, err := s.Search.SearchByType(ctx, "Best", "album", 20, 0)
	f.op("search.type.album", err)
	f.ids("search.type.album", ids)
	ids, err = s.Search.SearchByType(ctx, "Track", "track", 20, 0)
	f.op("search.type.track", err)
	f.ids("search.type.track", ids)
	f.pin("search.type.track.count", fmt.Sprint(len(ids)), "7")
	ids, err = s.Search.SearchByType(ctx, "Ghost", "artist", 20, 0)
	f.op("search.type.artist", err)
	f.ids("search.type.artist", ids)
	ids, err = s.Search.SearchByType(ctx, "Track", "track", 3, 2)
	f.op("search.type.window", err)
	f.line("search.type.window", "n=%d", len(ids))
	sr, err = s.Search.Search(ctx, "zzz", 20, 0)
	f.op("search.miss", err)
	f.line("search.miss", "%d", len(sr))
	sr, err = s.Search.Search(ctx, "", 20, 0)
	f.op("search.empty", err)
	f.line("search.empty", "%v", sr == nil)

	f.op("star.t1", s.Interactions.SetTrackStarred(ctx, u1, t1, true))
	f.op("star.t3", s.Interactions.SetTrackStarred(ctx, u1, t3, true))
	ids, err = s.Interactions.GetStarredTrackIDs(ctx, u1)
	f.op("star.list", err)
	f.ids("star.list", ids)
	f.op("star.unstar.t3", s.Interactions.SetTrackStarred(ctx, u1, t3, false))
	ids, err = s.Interactions.GetStarredTrackIDs(ctx, u1)
	f.op("star.list2", err)
	f.ids("star.list2", ids)
	tr, err = s.Tracks.GetTrack(ctx, u1, t1)
	f.op("track.starred.join", err)
	f.line("track.starred.join", "starred=%v", tr.StarredAt.Valid)
	f.op("star.album", s.Interactions.SetAlbumStarred(ctx, u1, al1, true))
	ids, err = s.Interactions.GetStarredAlbumIDs(ctx, u1)
	f.op("star.album.list", err)
	f.ids("star.album.list", ids)
	f.op("star.artist", s.Interactions.SetArtistStarred(ctx, u1, a1, true))
	ids, err = s.Interactions.GetStarredArtistIDs(ctx, u1)
	f.op("star.artist.list", err)
	f.ids("star.artist.list", ids)
	sa, err := s.Artists.GetStarredArtists(ctx, u1)
	f.op("star.artist.models", err)
	f.line("star.artist.models", "%q", namesOf(sa))
	for i := 0; i < 3; i++ {
		f.op("scrobble", s.Interactions.AddScrobble(ctx, u1, t1))
	}
	f.op("stats.set", s.Interactions.SetTrackStats(ctx, u1, t1, &TrackStatsModel{
		PlayCount: 7, PlayDate: sql.NullTime{Time: fixedNow, Valid: true},
		Rating: 5, Starred: true, StarredAt: sql.NullTime{Time: fixedNow, Valid: true},
	}))
	ts, err := s.Interactions.GetTrackStats(ctx, u1, t1)
	f.op("stats.get", err)
	f.line("stats.get", "%d|%d|%v", ts.PlayCount, ts.Rating, ts.Starred)
	ts, err = s.Interactions.GetTrackStats(ctx, u1, t2)
	f.op("stats.get.missing", err)
	f.line("stats.get.missing", "%v", ts == nil)
	f.op("stats.album.set", s.Interactions.SetAlbumStats(ctx, u1, al1, &AlbumStatsModel{Rating: 4}))
	as, err := s.Interactions.GetAlbumStats(ctx, u1, al1)
	f.op("stats.album.get", err)
	f.line("stats.album.get", "%d|%v", as.Rating, as.Starred)
	f.op("access.grant.u2", s.Users.GrantLibraryAccess(ctx, u2, libID))
	f.op("stats.album.set.u2", s.Interactions.SetAlbumStats(ctx, u2, al2, &AlbumStatsModel{Rating: 5}))
	f.op("stats.set.u2", s.Interactions.SetTrackStats(ctx, u2, t4, &TrackStatsModel{
		PlayCount: 1,
		PlayDate:  sql.NullTime{Time: fixedNow.Add(time.Hour), Valid: true},
	}))
	for _, typ := range []string{"newest", "highest", "frequent", "recent", "alphabeticalbyname"} {
		for _, u := range []string{u1, u2} {
			list, err := s.Albums.GetAlbumList(ctx, u, typ, 50, 0, 0, 0, "", 0)
			f.op("list."+u+"."+typ, err)
			f.line("list."+u+"."+typ, "%q", albumNames(list))
		}
	}
	f.op("bookmark.set", s.Interactions.SetBookmark(ctx, u1, t2, 12.5, "resume"))
	bms, err := s.Interactions.GetBookmarks(ctx, u1)
	f.op("bookmark.get", err)
	f.line("bookmark.get", "%d|pos=%.1f", len(bms), bms[0].Position)
	f.op("bookmark.move", s.Interactions.SetBookmark(ctx, u1, t2, 42.0, "later"))
	bms, err = s.Interactions.GetBookmarks(ctx, u1)
	f.op("bookmark.get2", err)
	f.line("bookmark.get2", "%d|pos=%.1f", len(bms), bms[0].Position)
	f.op("bookmark.del", s.Interactions.DeleteBookmark(ctx, u1, t2))
	bms, err = s.Interactions.GetBookmarks(ctx, u1)
	f.op("bookmark.get3", err)
	f.line("bookmark.get3", "%d", len(bms))
	f.op("chat.1", s.Interactions.AddChatMessage(ctx, u1, "hello"))
	f.op("chat.2", s.Interactions.AddChatMessage(ctx, u2, "world"))
	cms, err := s.Interactions.GetChatMessages(ctx, 0)
	f.op("chat.get", err)
	pairs := make([]string, 0, len(cms))
	for _, c := range cms {
		pairs = append(pairs, c.UserName+":"+c.Message)
	}
	sort.Strings(pairs)
	f.line("chat.get", "%q", pairs)

	exp1 := fixedNow.Add(24 * time.Hour)
	exp2 := fixedNow.Add(48 * time.Hour)
	f.op("share.create", s.Interactions.CreateShare(ctx, u1, "sh1", "desc1", "", &exp1, []string{t1, t2}))
	files, err := s.Interactions.GetShareFiles(ctx, "sh1")
	f.op("share.files", err)
	f.ids("share.files", files)
	shs, err := s.Interactions.GetShares(ctx, u1)
	f.op("share.list", err)
	f.line("share.list", "%d|%s|%s|%s|%v", len(shs), shs[0].ID, shs[0].Description, shs[0].Expires.Time.Format(time.RFC3339), shs[0].Password != "")
	pw := "hash1"
	f.op("share.update", s.Interactions.UpdateShare(ctx, "sh1", "desc2", &pw, &exp2))
	sh, err := s.Interactions.GetShare(ctx, "sh1")
	f.op("share.get", err)
	f.line("share.get", "%s|%s|%v", sh.Description, sh.Expires.Time.Format(time.RFC3339), sh.Password == "hash1")
	clear := ""
	f.op("share.update.clearpw", s.Interactions.UpdateShare(ctx, "sh1", "desc2", &clear, &exp2))
	sh, err = s.Interactions.GetShare(ctx, "sh1")
	f.op("share.get.cleared", err)
	f.line("share.get.cleared", "%v", sh.Password == "")
	absent := "keep"
	f.op("share.update.nopw", s.Interactions.UpdateShare(ctx, "sh1", "desc3", nil, &exp2))
	sh, err = s.Interactions.GetShare(ctx, "sh1")
	f.op("share.get.nopw", err)
	f.line("share.get.nopw", "%s|%v", sh.Description, sh.Password == "")
	_ = absent
	f.op("share.create2", s.Interactions.CreateShare(ctx, u1, "sh2", "d2", "", nil, []string{t4}))
	f.op("share.del", s.Interactions.DeleteShare(ctx, "sh2"))
	shs, err = s.Interactions.GetShares(ctx, u1)
	f.op("share.list2", err)
	f.line("share.list2", "%d", len(shs))

	f.op("pl.create", s.Playlists.CreatePlaylist(ctx, &PlaylistModel{ID: "p1", OwnerID: u1, Name: "Mix", Comment: "c1"}, []string{t1, t2, t3}))
	pms, err := s.Playlists.GetPlaylistsByUser(ctx, u1)
	f.op("pl.list", err)
	f.line("pl.list", "%d|%s|%s|%v", len(pms), pms[0].Name, pms[0].Comment, pms[0].Public)
	pm, err := s.Playlists.GetPlaylist(ctx, "p1")
	f.op("pl.get", err)
	f.line("pl.get", "%s|songs=%d", pm.Name, pm.SongCount)
	ptracks, err := s.Playlists.GetPlaylistTracks(ctx, u1, "p1")
	f.op("pl.tracks", err)
	f.ids("pl.tracks", idsOf(ptracks))
	f.op("pl.tracks.update", s.Playlists.UpdatePlaylistTracks(ctx, "p1", []string{t1, t2}))
	ptracks, err = s.Playlists.GetPlaylistTracks(ctx, u1, "p1")
	f.op("pl.tracks2", err)
	f.ids("pl.tracks2", idsOf(ptracks))
	f.op("pl.meta", s.Playlists.UpdatePlaylistMetadata(ctx, "p1", "Mix2", "c2", true))
	pm, err = s.Playlists.GetPlaylist(ctx, "p1")
	f.op("pl.get2", err)
	f.line("pl.get2", "%s|%v", pm.Name, pm.Public)
	f.op("pl.create2", s.Playlists.CreatePlaylist(ctx, &PlaylistModel{ID: "p2", OwnerID: u1, Name: "Two"}, []string{t4}))
	f.op("pl.del", s.Playlists.DeletePlaylist(ctx, "p2"))
	pms, err = s.Playlists.GetPlaylistsByUser(ctx, u1)
	f.op("pl.list2", err)
	f.line("pl.list2", "%d", len(pms))

	id1, err := s.Scanner.InsertScanRow(ctx, fixedNow, libID)
	f.op("scanrow.insert", err)
	f.pin("scanrow.first.id", fmt.Sprint(id1), "1")
	f.op("scanrow.walk", s.Scanner.MarkWalkDone(ctx, id1, 7))
	f.op("scanrow.bump1", s.Scanner.BumpProcessed(ctx, id1, 3))
	f.op("scanrow.bump2", s.Scanner.BumpProcessed(ctx, id1, 4))
	rec, err := s.Scanner.GetLatestScan(ctx)
	f.op("scanrow.latest", err)
	f.line("scanrow.latest", "%s|%d|%d", rec.Status, rec.Total, rec.Processed)
	f.op("scanrow.complete", s.Scanner.Complete(ctx, id1, fixedNow))
	rec, err = s.Scanner.GetLatestScan(ctx)
	f.op("scanrow.latest2", err)
	f.line("scanrow.latest2", "%s|finished=%v", rec.Status, rec.FinishedAt.Valid)
	id2, err := s.Scanner.InsertScanRow(ctx, fixedNow, libID)
	f.op("scanrow.insert2", err)
	f.pin("scanrow.second.id", fmt.Sprint(id2), "2")
	nOrphans, err := s.Scanner.InterruptOrphans(ctx, fixedNow)
	f.op("scanrow.orphans", err)
	f.line("scanrow.orphans", "%d", nOrphans)
	f.pin("scanrow.orphans.value", fmt.Sprint(nOrphans), "1")
	rec, err = s.Scanner.GetLatestScan(ctx)
	f.op("scanrow.latest3", err)
	f.line("scanrow.latest3", "%d|%s", rec.ID, rec.Status)
	id3, err := s.Scanner.InsertScanRow(ctx, fixedNow, libID)
	f.op("scanrow.insert3", err)
	f.pin("scanrow.third.id", fmt.Sprint(id3), "3")
	f.op("scanrow.interrupt", s.Scanner.InterruptScan(ctx, id3, fixedNow))
	rec, err = s.Scanner.GetLatestScan(ctx)
	f.op("scanrow.latest4", err)
	f.line("scanrow.latest4", "%d|%s", rec.ID, rec.Status)

	f.op("del.track", s.Scanner.DeleteTrack(ctx, t7))
	cnt, err = s.Scanner.CountMediaFiles(ctx)
	f.op("del.count", err)
	f.line("del.count", "%d", cnt)
	gs, err = s.Tracks.GetGenreStats(ctx, u1)
	f.op("del.genrestats", err)
	f.line("del.genrestats", "%s", genreStatsLine(gs))
	nArtists, err := s.Scanner.DeleteOrphanArtists(ctx)
	f.op("del.orphanartists", err)
	f.line("del.orphanartists", "%d", nArtists)
	f.pin("del.orphanartists.value", fmt.Sprint(nArtists), "2")
	nArtists2, err := s.Scanner.DeleteOrphanArtists(ctx)
	f.op("del.orphanartists2", err)
	f.line("del.orphanartists2", "%d", nArtists2)
	f.op("del.album.create", s.Scanner.CreateAlbum(ctx, al3, libID, "Orphan Album", "Orphan, Album"))
	nAlbums, err := s.Scanner.DeleteOrphanAlbums(ctx)
	f.op("del.orphanalbums", err)
	f.line("del.orphanalbums", "%d", nAlbums)
	sr, err = s.Search.Search(ctx, "Ghost", 20, 0)
	f.op("del.search", err)
	f.line("del.search.ghost", "%d", len(sr))

	f.op("scanfile.clear", s.Scanner.ClearScanFiles(ctx))
	f.op("scanfile.upsert", s.Scanner.UpsertScanFile(ctx, ScanFileRow{Path: "/lib/album1/track-a.flac", Type: "audio", Mtime: 1700000000, Size: 1000}))
	f.op("scanfile.upsert2", s.Scanner.UpsertScanFile(ctx, ScanFileRow{Path: "/lib/readme.txt", Type: "other", Mtime: 1700000000, Size: 10}))
	f.op("scanfile.link", s.Scanner.SetScanFileMedia(ctx, "/lib/album1/track-a.flac", t1))
	nDel, err := s.Scanner.DeleteScanFilesNotIn(ctx, "", map[string]bool{"/lib/album1/track-a.flac": true})
	f.op("scanfile.prune", err)
	f.line("scanfile.prune", "%d", nDel)
	f.pin("scanfile.prune.value", fmt.Sprint(nDel), "1")
	f.op("scanfile.upsert3", s.Scanner.UpsertScanFile(ctx, ScanFileRow{Path: "/libb2/other/x.flac", Type: "audio", Mtime: 1700000000, Size: 10}))
	nDel2, err := s.Scanner.DeleteScanFilesNotIn(ctx, "/lib", map[string]bool{"/lib/album1/track-a.flac": true})
	f.op("scanfile.prune.prefix", err)
	f.line("scanfile.prune.prefix", "%d", nDel2)
	f.pin("scanfile.prune.prefix.value", fmt.Sprint(nDel2), "0")
	nDel3, err := s.Scanner.DeleteScanFilesNotIn(ctx, "/libb2", nil)
	f.op("scanfile.prune.prefixempty", err)
	f.line("scanfile.prune.prefixempty", "%d", nDel3)
	f.pin("scanfile.prune.prefixempty.value", fmt.Sprint(nDel3), "1")
	paths, err = s.Scanner.ListTrackPaths(ctx)
	f.op("del.paths", err)
	f.line("del.paths", "n=%d", len(paths))

	srows, err := s.Scanner.ListScanFiles(ctx)
	f.op("m2.scanfiles.list", err)
	f.pin("m2.scanfiles.n", fmt.Sprint(len(srows)), "1")
	f.op("m2.scanfiles.hash", s.Scanner.SetScanFileHash(ctx, "/lib/album1/track-a.flac", "deadbeefcafe"))
	srows, err = s.Scanner.ListScanFiles(ctx)
	f.op("m2.scanfiles.list2", err)
	f.line("m2.scanfiles.hash", "%s|%s|%s", srows[0].Path, srows[0].Hash, srows[0].MediaFileID)
	f.pin("m2.scanfiles.hash.value", srows[0].Hash, "deadbeefcafe")
	f.pin("m2.scanfiles.media", srows[0].MediaFileID, t1)

	lyr, err := s.Scanner.GetLyrics(ctx, t1)
	f.op("m2.lyrics.get0", err)
	f.line("m2.lyrics.get0", "%s", canonBytes(lyr))
	f.op("m2.lyrics.set", s.Scanner.SetLyrics(ctx, t1, []byte(`[{"text":"l1","source":"sidecar:/lib/album1/track-a.flac.lrc"}]`)))
	lyr, err = s.Scanner.GetLyrics(ctx, t1)
	f.op("m2.lyrics.get", err)
	f.line("m2.lyrics.get", "%s", canonBytes(lyr))
	trackLyr, err := s.Tracks.GetTrackLyrics(ctx, u1, t1)
	f.op("m2.tracks.lyrics.get", err)
	f.line("m2.tracks.lyrics.get", "%s", canonBytes(trackLyr))

	f.op("m2.move", s.Scanner.MoveTrack(ctx, t2, "/lib/album1/track-b.moved.flac", f2))
	paths, err = s.Scanner.ListTrackPaths(ctx)
	f.op("m2.move.paths", err)
	f.pin("m2.move.path", paths[t2], "/lib/album1/track-b.moved.flac")
	tm, err := s.Tracks.GetTrack(ctx, u1, t2)
	f.op("m2.move.track", err)
	f.pin("m2.move.folder", tm.FolderID, f2)

	id4, err := s.Scanner.InsertScanRow(ctx, fixedNow, libID)
	f.op("m2.scanrow.insert4", err)
	f.pin("m2.scanrow.insert4.id", fmt.Sprint(id4), "4")
	actID, err := s.Scanner.ActiveScanForLibrary(ctx, libID)
	f.op("m2.scanrow.active", err)
	f.pin("m2.scanrow.active.id", fmt.Sprint(actID), "4")
	actives, err := s.Scanner.ListActiveScans(ctx)
	f.op("m2.scanrow.listactive", err)
	f.line("m2.scanrow.listactive", "%d", len(actives))
	f.pin("m2.scanrow.listactive.n", fmt.Sprint(len(actives)), "1")
	f.op("m2.scanrow.complete4", s.Scanner.Complete(ctx, id4, fixedNow))
	actives, err = s.Scanner.ListActiveScans(ctx)
	f.op("m2.scanrow.listactive2", err)
	f.pin("m2.scanrow.listactive2.n", fmt.Sprint(len(actives)), "0")
	lpl, err := s.Scanner.LatestPerLibrary(ctx)
	f.op("m2.scanrow.latestperlib", err)
	f.line("m2.scanrow.latestperlib", "%d|%d|%s", len(lpl), lpl[0].ID, lpl[0].Status)

	folders, err := s.Scanner.ListFolderIDs(ctx)
	f.op("m2.folders.list", err)
	f.line("m2.folders.list", "%d", len(folders))
	ndel, err := s.Scanner.DeleteFoldersNotIn(ctx, "", map[string]bool{f1: true})
	f.op("m2.folders.prune", err)
	f.line("m2.folders.prune", "%d", ndel)

	alids, err := s.Scanner.ListAlbumIDs(ctx)
	f.op("m2.cover.albumids", err)
	f.line("m2.cover.albumids", "%d", len(alids))
	first, err := s.Scanner.AlbumFirstArt(ctx, al1)
	f.op("m2.cover.firstart", err)
	f.line("m2.cover.firstart", "%q", first)
	info, err := s.Scanner.AlbumCoverInfo(ctx, al1)
	f.op("m2.cover.info0", err)
	f.line("m2.cover.info0", "%v", info != nil)
	f.op("m2.cover.set", s.Scanner.SetAlbumCover(ctx, al1, "/data/art/album/"+al1+".120.jpg", "/data/art/album/"+al1+".220.jpg", "/data/art/album/"+al1+".384.jpg", "/data/art/album/"+al1+".jpg", "embedded"))
	info, err = s.Scanner.AlbumCoverInfo(ctx, al1)
	f.op("m2.cover.info", err)
	if info != nil {
		f.line("m2.cover.info", "%s|%s|%s|%s", info.CoverSource, info.EmbedArtPath, info.SmallURL, info.LargeURL)
	}
	embeds, err := s.Scanner.MediaEmbedArtPaths(ctx)
	f.op("m2.cover.embeds", err)
	f.line("m2.cover.embeds", "%d", len(embeds))
	cands, err := s.Scanner.AlbumsNeedingCAA(ctx)
	f.op("m2.cover.caa", err)
	f.line("m2.cover.caa", "%d", len(cands))
	modes, err := s.Scanner.ArtistCoverModes(ctx)
	f.op("m2.cover.modes", err)
	f.line("m2.cover.modes", "%d", len(modes))
	f.op("m2.cover.artist", s.Scanner.SetArtistCover(ctx, a1, "/data/art/album/"+al1+".384.jpg"))
	dirs, err := s.Scanner.AlbumDirs(ctx, al1)
	f.op("m2.cover.dirs", err)
	f.line("m2.cover.dirs", "%d", len(dirs))

	expKey := fixedNow.Add(30 * 24 * time.Hour)
	f.op("key.create", s.Users.CreateAPIKey(ctx, &APIKeyModel{ID: "k1", UserID: u1, Name: "cli", APIKeyHash: "hash-abc", CreatedAt: fixedNow, ExpiresAt: sql.NullTime{Time: expKey, Valid: true}}))
	k, err := s.Users.GetAPIKeyByHash(ctx, "hash-abc")
	f.op("key.get", err)
	f.line("key.get", "%s|%s", k.ID, k.Name)
	k, err = s.Users.GetAPIKeyByHash(ctx, "nope")
	f.op("key.get.missing", err)
	f.line("key.get.missing", "%v", k == nil)

	_, err = s.DB().ExecContext(ctx, `DELETE FROM scrobbles`)
	f.op("m5.scrobbles.reset", err)

	updated, err := s.Integrations.RecordScrobble(ctx, u1, t1, fixedNow.Add(-40*time.Minute), fixedNow.Add(-30*time.Minute))
	f.op("m5.scrobble.t1.insert", err)
	f.line("m5.scrobble.t1.insert", "updated=%v", updated)
	updated, err = s.Integrations.RecordScrobble(ctx, u1, t1, fixedNow.Add(-35*time.Minute), fixedNow.Add(-20*time.Minute))
	f.op("m5.scrobble.t1.dedupe", err)
	f.line("m5.scrobble.t1.dedupe", "updated=%v", updated)
	updated, err = s.Integrations.RecordScrobble(ctx, u1, t1, fixedNow, fixedNow)
	f.op("m5.scrobble.t1.age", err)
	f.line("m5.scrobble.t1.age", "updated=%v", updated)
	updated, err = s.Integrations.RecordScrobble(ctx, u1, t2, fixedNow.Add(-20*time.Minute), fixedNow)
	f.op("m5.scrobble.t2", err)
	f.line("m5.scrobble.t2", "updated=%v", updated)
	updated, err = s.Integrations.RecordScrobble(ctx, u2, t1, fixedNow.Add(-5*time.Minute), fixedNow)
	f.op("m5.scrobble.u2", err)
	f.line("m5.scrobble.u2", "updated=%v", updated)

	scrobLine := func(name string, rows []Scrobble) {
		f.line(name, "n=%d", len(rows))
		for _, r := range rows {
			f.line(name, "%s|%d", r.MediaFileID, r.SubmissionTime.UnixMilli())
		}
	}
	rows, err := s.Integrations.GetScrobbles(ctx, u1, time.Time{}, time.Time{}, "", 100, 0)
	f.op("m5.scrobbles.all", err)
	scrobLine("m5.scrobbles.all", rows)
	rows, err = s.Integrations.GetScrobbles(ctx, u1, fixedNow.Add(-25*time.Minute), time.Time{}, "", 100, 0)
	f.op("m5.scrobbles.from", err)
	scrobLine("m5.scrobbles.from", rows)
	rows, err = s.Integrations.GetScrobbles(ctx, u1, time.Time{}, fixedNow.Add(-15*time.Minute), "", 100, 0)
	f.op("m5.scrobbles.to", err)
	scrobLine("m5.scrobbles.to", rows)
	rows, err = s.Integrations.GetScrobbles(ctx, u1, time.Time{}, time.Time{}, t1, 100, 0)
	f.op("m5.scrobbles.id", err)
	scrobLine("m5.scrobbles.id", rows)
	rows, err = s.Integrations.GetScrobbles(ctx, u1, time.Time{}, time.Time{}, "", 1, 0)
	f.op("m5.scrobbles.limit", err)
	scrobLine("m5.scrobbles.limit", rows)
	rows, err = s.Integrations.GetScrobbles(ctx, u2, time.Time{}, time.Time{}, "", 100, 0)
	f.op("m5.scrobbles.u2", err)
	scrobLine("m5.scrobbles.u2", rows)

	f.op("m5.lb.set", s.Integrations.SetListenBrainzLink(ctx, &ListenBrainzLink{UserID: u1, Token: "lb", Username: "lbuser", LinkedAt: fixedNow}))
	lb, err := s.Integrations.GetListenBrainzLink(ctx, u1)
	f.op("m5.lb.get", err)
	f.line("m5.lb.get", "%s|%s", lb.Token, lb.Username)
	lb, err = s.Integrations.GetListenBrainzLink(ctx, u2)
	f.op("m5.lb.get.missing", err)
	f.line("m5.lb.get.missing", "%v", lb == nil)

	f.op("m5.outbox.enqueue", s.Integrations.EnqueueOutbox(ctx, []OutboxRow{
		{UserID: u1, TrackID: t1, Service: OutboxServiceListenBrainz, Kind: OutboxKindScrobble, EventTime: fixedNow.Add(-time.Hour)},
		{UserID: u1, TrackID: t2, Service: OutboxServiceListenBrainz, Kind: OutboxKindScrobble, EventTime: fixedNow.Add(-50 * time.Minute)},
		{UserID: u2, TrackID: t1, Service: OutboxServiceListenBrainz, Kind: OutboxKindLove, EventTime: fixedNow},
	}))
	claimed, err := s.Integrations.ClaimOutbox(ctx, time.Now().Add(time.Hour), 500)
	f.op("m5.outbox.claim", err)
	f.line("m5.outbox.claim", "n=%d", len(claimed))
	for _, r := range claimed {
		f.line("m5.outbox.claim", "%d|%s|%s|%s|%s|at=%d", r.ID, r.UserID, r.Service, r.Kind, r.TrackID, r.Attempts)
	}
	claimed, err = s.Integrations.ClaimOutbox(ctx, time.Now().Add(time.Hour), 2)
	f.op("m5.outbox.claim.capped", err)
	f.line("m5.outbox.claim.capped", "n=%d", len(claimed))
	if len(claimed) > 0 {
		f.op("m5.outbox.retry", s.Integrations.OutboxRetry(ctx, []int64{claimed[0].ID}, fixedNow.Add(2*time.Hour)))
		mid, err := s.Integrations.ClaimOutbox(ctx, fixedNow.Add(1*time.Hour), 500)
		f.op("m5.outbox.claim.mid", err)
		midIDs := make([]string, 0, len(mid))
		for _, r := range mid {
			midIDs = append(midIDs, fmt.Sprint(r.ID))
		}
		f.line("m5.outbox.claim.mid", "%s", strings.Join(midIDs, ","))
		f.op("m5.outbox.done", s.Integrations.OutboxDone(ctx, []int64{claimed[1].ID}))
	}
	dropped, err := s.Integrations.DropOutboxService(ctx, u2, OutboxServiceListenBrainz)
	f.op("m5.outbox.drop.u2.lb", err)
	f.line("m5.outbox.drop.u2.lb", "%d", dropped)
	left, err := s.Integrations.ClaimOutbox(ctx, time.Now().Add(time.Hour), 500)
	f.op("m5.outbox.claim.final", err)
	f.line("m5.outbox.claim.final", "n=%d", len(left))

	tok, err := s.Interactions.GetOrCreateCoverShare(ctx, "al-"+al1, u1)
	f.op("m5.covershare.create", err)
	cs, err := s.Interactions.GetCoverShareByToken(ctx, tok)
	f.op("m5.covershare.bytoken", err)
	f.line("m5.covershare.bytoken", "%s|%s", cs.CoverID, cs.UserID)

	f.op("m5.lb.delete", s.Integrations.DeleteListenBrainzLink(ctx, u1))
	lb, err = s.Integrations.GetListenBrainzLink(ctx, u1)
	f.op("m5.lb.get.deleted", err)
	f.line("m5.lb.get.deleted", "%v", lb == nil)

	lib2ID, err := s.Scanner.UpsertLibrary(ctx, "Lib2", "/lib2")
	f.op("m6.library2.upsert", err)
	f.pin("m6.library2.id", fmt.Sprint(lib2ID), "2")
	f.op("m6.access.grant.u2.lib2", s.Users.GrantLibraryAccess(ctx, u2, lib2ID))
	f.op("m6.access.set.u2", s.ExecTx(ctx, func(st *Store) error {
		return st.Users.SetUserLibraryAccess(ctx, u2, []int{lib2ID})
	}))
	u2libs, err := s.Users.GetUserLibraryAccess(ctx, u2)
	f.op("m6.access.list.u2", err)
	f.line("m6.access.list.u2", "%v", u2libs)

	t9 := track(lib2ID, "t9", "/lib2/x/y.flac", "Track Nine", "M6 Artist", "M6 Album", "Ambient", 2024, 1, "", "")
	t9.LibraryID = sql.NullInt64{Int64: int64(lib2ID), Valid: true}
	t9.FolderID = "/lib2"
	f.op("m6.track.t9", s.Tracks.CreateTrack(ctx, t9))
	tr9, err := s.Tracks.GetTrack(ctx, u2, "t9")
	f.op("m6.track.u2.t9", err)
	f.line("m6.track.u2.t9", "%v", tr9 != nil)
	tr1u2, err := s.Tracks.GetTrack(ctx, u2, t1)
	f.op("m6.track.u2.t1", err)
	f.line("m6.track.u2.t1", "%v", tr1u2 == nil)
	tr9u1, err := s.Tracks.GetTrack(ctx, u1, "t9")
	f.op("m6.track.u1.t9", err)
	f.line("m6.track.u1.t9", "%v", tr9u1 == nil)
	f.op("m6.access.set.u2.empty", s.ExecTx(ctx, func(st *Store) error {
		return st.Users.SetUserLibraryAccess(ctx, u2, nil)
	}))
	tr9u2b, err := s.Tracks.GetTrack(ctx, u2, "t9")
	f.op("m6.track.u2.t9.after.revoke", err)
	f.line("m6.track.u2.t9.after.revoke", "%v", tr9u2b == nil)
	f.op("m6.access.set.u2.restore", s.ExecTx(ctx, func(st *Store) error {
		return st.Users.SetUserLibraryAccess(ctx, u2, []int{lib2ID})
	}))

	chID := "pch1"
	f.op("m6.podcast.channel", s.Extras.CreateChannel(ctx, &PodcastChannelModel{
		ID: chID, URL: "https://feed.example/rss", Title: "M6 Show",
		Status: "completed", AddedAt: fixedNow, UpdatedAt: fixedNow,
	}))
	ch, err := s.Extras.GetChannel(ctx, chID)
	f.op("m6.podcast.channel.get", err)
	f.line("m6.podcast.channel.get", "%s|%s|%s", ch.Title, ch.URL, ch.Status)
	f.op("m6.podcast.ep1", s.Extras.UpsertEpisode(ctx, &PodcastEpisodeModel{
		ID: "pe1", ChannelID: chID, Title: "Ep 2", Status: "new",
		PublishDate: sql.NullTime{Time: fixedNow, Valid: true}, CreatedAt: fixedNow,
	}))
	f.op("m6.podcast.ep2", s.Extras.UpsertEpisode(ctx, &PodcastEpisodeModel{
		ID: "pe2", ChannelID: chID, Title: "Ep 1", Status: "new",
		PublishDate: sql.NullTime{Time: fixedNow.Add(-24 * time.Hour), Valid: true}, CreatedAt: fixedNow,
	}))
	eps, err := s.Extras.GetEpisodesByChannel(ctx, chID)
	f.op("m6.podcast.eps", err)
	epsSorted := make([]string, 0, len(eps))
	for _, e := range eps {
		epsSorted = append(epsSorted, e.Title)
	}
	sort.Strings(epsSorted)
	f.line("m6.podcast.eps", "%q", epsSorted)
	newest, err := s.Extras.GetNewestEpisodes(ctx, 10)
	f.op("m6.podcast.newest", err)
	if len(newest) > 0 {
		f.line("m6.podcast.newest", "%s", newest[0].Title)
	}
	f.op("m6.podcast.delchannel", s.Extras.DeleteChannel(ctx, chID))
	ch, err = s.Extras.GetChannel(ctx, chID)
	f.op("m6.podcast.channel.deleted", err)
	f.line("m6.podcast.channel.deleted", "%v", ch == nil)
	epGone, err := s.Extras.GetEpisode(ctx, "pe1")
	f.op("m6.podcast.ep.cascade", err)
	f.line("m6.podcast.ep.cascade", "%v", epGone == nil)

	return f.lines
}

func idsOf(trs []*TrackModel) []string {
	out := make([]string, 0, len(trs))
	for _, tr := range trs {
		out = append(out, tr.ID)
	}
	return out
}

func namesOf(as []*ArtistModel) []string {
	out := make([]string, 0, len(as))
	for _, a := range as {
		out = append(out, a.Name)
	}
	return out
}

func albumNames(als []*AlbumModel) []string {
	out := make([]string, 0, len(als))
	for _, a := range als {
		out = append(out, a.Name)
	}
	return out
}

func genreStatsLine(gs []types.Genre) string {
	out := make([]string, 0, len(gs))
	for _, g := range gs {
		out = append(out, fmt.Sprintf("%s:%d/%d", g.Value, g.SongCount, g.AlbumCount))
	}
	sort.Strings(out)
	return strings.Join(out, " ")
}

func searchLine(sr []SearchResultModel) string {
	pairs := make([]string, 0, len(sr))
	for _, r := range sr {
		pairs = append(pairs, r.ItemType+":"+r.ItemID)
	}
	sort.Strings(pairs)
	return strings.Join(pairs, " ")
}

func hasPair(sr []SearchResultModel, itemType, id string) string {
	for _, r := range sr {
		if r.ItemType == itemType && r.ItemID == id {
			return "true"
		}
	}
	return "false"
}

func (s *Store) FinalizeAlbums(ctx context.Context, al1, al2 string) error {
	if err := s.Scanner.FinalizeAlbum(ctx, &AlbumAgg{
		ID: al1, Name: "Album One",
		AlbumArtist: "Test Artist", AlbumArtistID: a1,
		ArtistsJSON:   JSONSlice[types.ArtistID3]{{ID: a1, Name: "Test Artist"}},
		DisplayArtist: "Test Artist",
		Genre:         "Ambient",
		GenresJSON:    JSONSlice[types.ItemGenre]{{Name: "Ambient"}},
		MoodsJSON:     JSONSlice[string]{"chill", "relaxed"},
		SongCount:     3, Duration: 6.0, Size: 3000,
		MinYear: 2020, MaxYear: 2022,
		EmbedArtPath:      "/lib/album1/cover.png",
		SortAlbumName:     "One, Album",
		ReleaseDate:       "2020-06-15",
		Version:           "Deluxe",
		MBZReleaseGroupID: "rg-parity",
		ExplicitStatus:    "explicit",
		LabelsJSON:        JSONSlice[types.RecordLabel]{{Name: "Fix Records"}},
		ReleaseTypesJSON:  JSONSlice[string]{"digital"},
	}); err != nil {
		return err
	}
	if err := s.Scanner.UpsertArtist(ctx, va, "Various Artists", "Various Artists"); err != nil {
		return err
	}
	return s.Scanner.FinalizeAlbum(ctx, &AlbumAgg{
		ID: al2, Name: "Best Of",
		AlbumArtist: "Various Artists", AlbumArtistID: va,
		SongCount: 4, Duration: 8.0, Size: 4000,
		MinYear: 2018, MaxYear: 2021,
		Compilation:   true,
		SortAlbumName: "Of, Best",
		ReleaseDate:   "2019-03",
	})
}
