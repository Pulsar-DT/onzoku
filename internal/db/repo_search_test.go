package db

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"testing"

	dbsqlite "github.com/rapidfuge/onzoku/internal/db/sqlite"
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
