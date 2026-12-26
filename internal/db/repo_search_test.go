package db

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"testing"

	dbsqlite "github.com/pulsar-dt/onzoku/internal/db/sqlite"
)

func TestSearchMultilingualAndCJKSubstrings(t *testing.T) {
	ctx := context.Background()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	rawDB, err := dbsqlite.Open(filepath.Join(t.TempDir(), "search.db"))
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer func() { _ = rawDB.Close() }()

	if err := dbsqlite.Apply(rawDB, log); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	store, err := NewStore(rawDB)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}

	seedTrack := func(id, title, artist, album string) {
		t.Helper()
		_, err := rawDB.ExecContext(ctx, `
			INSERT INTO media_file (
				id, path, title, artist, album, album_artist, genre, year,
				track_number, disc_number, suffix, size, duration, bit_rate,
				sample_rate, channels, bit_depth, lyrics
			) VALUES (?, ?, ?, ?, ?, ?, '', 2024, 1, 1, 'flac', 1000, 180, 900, 44100, 2, 16, '[]')`,
			id, "/music/"+id+".flac", title, artist, album, artist,
		)
		if err != nil {
			t.Fatalf("insert track %s: %v", id, err)
		}
	}

	seedTrack("t-jp", "あなぐらぐらし / Hole Dwelling", "Kikuo", "きくおミク6")
	seedTrack("t-zh", "夜曲周杰伦", "周杰伦", "十一月的萧邦")
	seedTrack("t-ko", "봄날방탄소년단", "방탄소년단", "You Never Walk Alone")
	seedTrack("t-ru", "Москва Вечерняя", "Кино", "Группа крови")
	seedTrack("t-fr", "Café Étoile", "Édith", "Chansons")
	seedTrack("t-pct", "100% Pure_Sound", "Tester", "Special")

	cases := []struct {
		name   string
		query  string
		wantID string
	}{
		{"Japanese mid-word hiragana", "ぐらし", "t-jp"},
		{"Japanese prefix hiragana", "あなぐら", "t-jp"},
		{"Japanese katakana album substring", "ミク", "t-jp"},
		{"Japanese katakana query matching hiragana", "アナグラグラシ", "t-jp"},
		{"Japanese hiragana query matching katakana", "みく", "t-jp"},
		{"Japanese typo (missing char)", "あなぐらし", "t-jp"},
		{"Mixed Japanese + English", "ぐらし Kikuo", "t-jp"},
		{"English typo (transposition)", "kikou", "t-jp"},
		{"English typo (missing letter)", "hole dweling", "t-jp"},
		{"English substring", "Dwelling", "t-jp"},
		{"Chinese mid-word hanzi", "周杰伦", "t-zh"},
		{"Chinese album substring", "萧邦", "t-zh"},
		{"Korean mid-word hangul", "방탄", "t-ko"},
		{"Cyrillic lowercase query for capitalized title", "москва", "t-ru"},
		{"Cyrillic mid-word", "вечер", "t-ru"},
		{"Accented Latin folded", "cafe etoile", "t-fr"},
		{"Accented Latin exact", "Étoile", "t-fr"},
		{"LIKE wildcard escaping", "100%", "t-pct"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ids, err := store.Search.SearchByType(ctx, tc.query, "track", 10, 0)
			if err != nil {
				t.Fatalf("SearchByType(%q): %v", tc.query, err)
			}
			found := false
			for _, id := range ids {
				if id == tc.wantID {
					found = true
					break
				}
			}
			if !found {
				t.Fatalf("SearchByType(%q) = %v; want to include %q", tc.query, ids, tc.wantID)
			}

			all, err := store.Search.Search(ctx, tc.query, 10, 0)
			if err != nil {
				t.Fatalf("Search(%q): %v", tc.query, err)
			}
			foundAll := false
			for _, r := range all {
				if r.ItemID == tc.wantID && r.ItemType == "track" {
					foundAll = true
					break
				}
			}
			if !foundAll {
				t.Fatalf("Search(%q) = %+v; want to include track:%s", tc.query, all, tc.wantID)
			}
		})
	}
}

func TestSearchTrigramUsesIndexAndShortQueryFallback(t *testing.T) {
	ctx := context.Background()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	rawDB, err := dbsqlite.Open(filepath.Join(t.TempDir(), "trigram_plan.db"))
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer func() { _ = rawDB.Close() }()
	if err := dbsqlite.Apply(rawDB, log); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	store, err := NewStore(rawDB)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	if !store.Search.hasTrigram {
		t.Fatal("expected SearchRepo.hasTrigram == true after migration 030")
	}

	// Verify EXPLAIN QUERY PLAN for >=3-rune substring query uses the search_trigram FTS5 index.
	tri, short := splitTrigramTokens(cleanSearchTokens("ぐらし 6"))
	if len(tri) != 1 || tri[0] != "ぐらし" || len(short) != 1 || short[0] != "6" {
		t.Fatalf("splitTrigramTokens unexpected: tri=%v short=%v", tri, short)
	}
	q, args := buildTrigramSearchQuery(tri, short, "track", "", nil, 10, 0)
	rows, err := rawDB.QueryContext(ctx, "EXPLAIN QUERY PLAN "+q, args...)
	if err != nil {
		t.Fatalf("EXPLAIN QUERY PLAN: %v", err)
	}
	defer func() { _ = rows.Close() }()
	usedTrigramIndex := false
	for rows.Next() {
		var id, parent, notused int
		var detail string
		if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
			t.Fatalf("scan plan: %v", err)
		}
		if detail != "" && (containsSubstring(detail, "search_trigram") && containsSubstring(detail, "VIRTUAL TABLE INDEX")) {
			usedTrigramIndex = true
		}
	}
	if !usedTrigramIndex {
		t.Fatalf("expected EXPLAIN QUERY PLAN to use search_trigram VIRTUAL TABLE INDEX for query: %s", q)
	}

	// Seed a track and verify both mixed-length (trigram + short token) and pure 1-2 char queries work.
	_, err = rawDB.ExecContext(ctx, `
		INSERT INTO media_file (
			id, path, title, artist, album, album_artist, genre, year,
			track_number, disc_number, suffix, size, duration, bit_rate,
			sample_rate, channels, bit_depth, lyrics
		) VALUES ('t-mix', '/music/t-mix.flac', 'あなぐらぐらし', 'Kikuo', 'きくおミク6', 'Kikuo', 'Electronic', 2024, 1, 1, 'flac', 1000, 180, 900, 44100, 2, 16, '[]')`,
	)
	if err != nil {
		t.Fatalf("insert track: %v", err)
	}

	for _, query := range []string{"ぐらし 6", "ミク", "6", "ぐらし"} {
		ids, err := store.Search.SearchByType(ctx, query, "track", 10, 0)
		if err != nil {
			t.Fatalf("SearchByType(%q): %v", query, err)
		}
		if len(ids) != 1 || ids[0] != "t-mix" {
			t.Fatalf("SearchByType(%q) = %v, want [t-mix]", query, ids)
		}
	}
}

func containsSubstring(s, sub string) bool {
	return len(sub) == 0 || (len(s) >= len(sub) && indexString(s, sub) >= 0)
}

func indexString(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}

func TestSearchTrigramTriggersSyncInsertUpdateDelete(t *testing.T) {
	ctx := context.Background()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	rawDB, err := dbsqlite.Open(filepath.Join(t.TempDir(), "trigram_triggers.db"))
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer func() { _ = rawDB.Close() }()
	if err := dbsqlite.Apply(rawDB, log); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	store, err := NewStore(rawDB)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}

	hasTrigramRow := func(itemType, itemID, sub string) bool {
		t.Helper()
		var got string
		err := rawDB.QueryRowContext(ctx,
			`SELECT item_id FROM search_trigram WHERE text_content MATCH ? AND item_type = ? AND item_id = ?`,
			`"`+sub+`"`, itemType, itemID,
		).Scan(&got)
		return err == nil && got == itemID
	}

	// 1. Artist: insert -> update -> delete
	if _, err := rawDB.ExecContext(ctx,
		`INSERT INTO artist (id, name, biography) VALUES ('ar-1', 'Supercalifragilistic', 'avantgarde synth')`,
	); err != nil {
		t.Fatalf("insert artist: %v", err)
	}
	if !hasTrigramRow("artist", "ar-1", "califrag") {
		t.Fatal("expected artist trigram match after insert")
	}
	if ids, err := store.Search.SearchByType(ctx, "califrag", "artist", 10, 0); err != nil || len(ids) != 1 || ids[0] != "ar-1" {
		t.Fatalf("SearchByType artist insert = %v, err=%v", ids, err)
	}

	if _, err := rawDB.ExecContext(ctx,
		`UPDATE artist SET name = 'MonolithOrchestra', biography = 'ambient cello' WHERE id = 'ar-1'`,
	); err != nil {
		t.Fatalf("update artist: %v", err)
	}
	if hasTrigramRow("artist", "ar-1", "califrag") {
		t.Fatal("stale artist trigram remained after update")
	}
	if !hasTrigramRow("artist", "ar-1", "lithOrch") {
		t.Fatal("expected updated artist trigram match")
	}

	if _, err := rawDB.ExecContext(ctx, `DELETE FROM artist WHERE id = 'ar-1'`); err != nil {
		t.Fatalf("delete artist: %v", err)
	}
	if hasTrigramRow("artist", "ar-1", "lithOrch") {
		t.Fatal("artist trigram remained after delete")
	}

	// 2. Album: insert -> update -> delete
	if _, err := rawDB.ExecContext(ctx,
		`INSERT INTO album (id, name, album_artist, description, library_id) VALUES ('al-1', 'HyperspaceOdyssey', 'Vangelis', 'cosmic', 1)`,
	); err != nil {
		t.Fatalf("insert album: %v", err)
	}
	if !hasTrigramRow("album", "al-1", "spaceOdy") {
		t.Fatal("expected album trigram match after insert")
	}
	if _, err := rawDB.ExecContext(ctx,
		`UPDATE album SET name = 'CaféRêverie', album_artist = 'Debussy' WHERE id = 'al-1'`,
	); err != nil {
		t.Fatalf("update album: %v", err)
	}
	if hasTrigramRow("album", "al-1", "spaceOdy") {
		t.Fatal("stale album trigram remained after update")
	}
	if !hasTrigramRow("album", "al-1", "ferev") {
		t.Fatal("expected diacritic-folded updated album trigram match for 'ferev' in 'CaféRêverie'")
	}
	if _, err := rawDB.ExecContext(ctx, `DELETE FROM album WHERE id = 'al-1'`); err != nil {
		t.Fatalf("delete album: %v", err)
	}
	if hasTrigramRow("album", "al-1", "ferev") {
		t.Fatal("album trigram remained after delete")
	}

	// 3. Track (media_file): insert -> update -> delete
	if _, err := rawDB.ExecContext(ctx, `
		INSERT INTO media_file (
			id, path, title, artist, album, album_artist, genre, year,
			track_number, disc_number, suffix, size, duration, bit_rate,
			sample_rate, channels, bit_depth, lyrics
		) VALUES ('tr-1', '/music/tr1.flac', '千本桜リミックス', '黒うさP', '初音ミク', '黒うさP', 'Vocaloid', 2011, 1, 1, 'flac', 1000, 240, 900, 44100, 2, 16, '[]')`,
	); err != nil {
		t.Fatalf("insert track: %v", err)
	}
	if !hasTrigramRow("track", "tr-1", "本桜リ") {
		t.Fatal("expected CJK track trigram match after insert")
	}
	if _, err := rawDB.ExecContext(ctx,
		`UPDATE media_file SET title = 'NightfallOverdrive', genre = 'Synthwave' WHERE id = 'tr-1'`,
	); err != nil {
		t.Fatalf("update track: %v", err)
	}
	if hasTrigramRow("track", "tr-1", "本桜リ") {
		t.Fatal("stale track trigram remained after update")
	}
	if !hasTrigramRow("track", "tr-1", "fallOver") {
		t.Fatal("expected updated track trigram match")
	}
	if _, err := rawDB.ExecContext(ctx, `DELETE FROM media_file WHERE id = 'tr-1'`); err != nil {
		t.Fatalf("delete track: %v", err)
	}
	if hasTrigramRow("track", "tr-1", "fallOver") {
		t.Fatal("track trigram remained after delete")
	}
}

func TestSearchTrigramLibraryAccessIsolation(t *testing.T) {
	ctx := context.Background()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	rawDB, err := dbsqlite.Open(filepath.Join(t.TempDir(), "trigram_access.db"))
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer func() { _ = rawDB.Close() }()
	if err := dbsqlite.Apply(rawDB, log); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	store, err := NewStore(rawDB)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}

	// Create two libraries, a user, and grant u1 only lib 1.
	for _, q := range []string{
		`INSERT OR IGNORE INTO library (id, name, path) VALUES (1, 'Lib1', '/lib1'), (2, 'Lib2', '/lib2')`,
		`INSERT INTO user (id, user_name, name, password, role_admin, created_at, updated_at) VALUES ('u1', 'alice', 'Alice', 'hash', 0, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`,
		`INSERT INTO user_library_access (user_id, library_id) VALUES ('u1', 1)`,
		`INSERT INTO artist (id, name, biography) VALUES ('ar-lib1', 'zzAlphaWave', ''), ('ar-lib2', 'yyAlphaWave', '')`,
		`INSERT INTO library_artist (library_id, artist_id) VALUES (1, 'ar-lib1'), (2, 'ar-lib2')`,
		`INSERT INTO album (id, name, album_artist, album_artist_id, library_id) VALUES ('al-lib1', 'zzAlphaDisc', 'zzAlphaWave', 'ar-lib1', 1), ('al-lib2', 'yyAlphaDisc', 'yyAlphaWave', 'ar-lib2', 2)`,
		`INSERT INTO media_file (id, path, title, artist, album, album_artist, library_id, genre, year, track_number, disc_number, suffix, size, duration, bit_rate, sample_rate, channels, bit_depth, lyrics)
		 VALUES ('t-lib1', '/lib1/a.flac', 'zzAlphaTrack', 'zzAlphaWave', 'zzAlphaDisc', 'zzAlphaWave', 1, '', 2024, 1, 1, 'flac', 100, 60, 320, 44100, 2, 16, '[]'),
		        ('t-lib2', '/lib2/b.flac', 'yyAlphaTrack', 'yyAlphaWave', 'yyAlphaDisc', 'yyAlphaWave', 2, '', 2024, 1, 1, 'flac', 100, 60, 320, 44100, 2, 16, '[]')`,
	} {
		if _, err := rawDB.ExecContext(ctx, q); err != nil {
			t.Fatalf("seed %q: %v", q, err)
		}
	}

	// Mid-word substring "Alpha" (misses FTS5 prefix, hits search_trigram).
	for _, tc := range []struct {
		typ  string
		want string
	}{
		{"track", "t-lib1"},
		{"album", "al-lib1"},
		{"artist", "ar-lib1"},
	} {
		ids, err := store.Search.SearchByTypeForUser(ctx, "Alpha", tc.typ, "u1", 0, 10, 0)
		if err != nil {
			t.Fatalf("SearchByTypeForUser(%s): %v", tc.typ, err)
		}
		if len(ids) != 1 || ids[0] != tc.want {
			t.Fatalf("SearchByTypeForUser(%s, lib=0) = %v, want [%s]", tc.typ, ids, tc.want)
		}
		// Explicit forbidden library must return empty.
		forbidden, err := store.Search.SearchByTypeForUser(ctx, "Alpha", tc.typ, "u1", 2, 10, 0)
		if err != nil {
			t.Fatalf("SearchByTypeForUser(%s, lib=2): %v", tc.typ, err)
		}
		if len(forbidden) != 0 {
			t.Fatalf("SearchByTypeForUser(%s, lib=2) = %v, want empty", tc.typ, forbidden)
		}
	}
}
