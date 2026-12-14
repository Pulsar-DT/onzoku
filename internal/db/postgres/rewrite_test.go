package postgres

import (
	"strings"
	"testing"
)

func TestRewrite(t *testing.T) {
	t.Run("dialect replacements and placeholders", func(t *testing.T) {
		in := `SELECT IFNULL(SUM(duration), 0) FROM user WHERE starred = 1 AND enabled = 0 LIMIT ? OFFSET ?`
		got := rewrite(in)
		want := `SELECT COALESCE(SUM(duration), 0) FROM "user" WHERE starred = TRUE AND enabled = FALSE LIMIT $1::bigint OFFSET $2::bigint`
		if got != want {
			t.Fatalf("rewrite:\n got: %s\nwant: %s", got, want)
		}
	})

	t.Run("user table quoting in all clauses", func(t *testing.T) {
		cases := []struct {
			in   string
			want string
		}{
			{"SELECT * FROM user WHERE id = ?", `SELECT * FROM "user" WHERE id = $1`},
			{"SELECT * FROM playlist p JOIN user u ON u.id = p.owner_id", `SELECT * FROM playlist p JOIN "user" u ON u.id = p.owner_id`},
			{"INSERT INTO user (id) VALUES (?)", `INSERT INTO "user" (id) VALUES ($1)`},
			{"UPDATE user SET name = ? WHERE id = ?", `UPDATE "user" SET name = $1 WHERE id = $2`},
		}
		for _, tc := range cases {
			if got := rewrite(tc.in); got != tc.want {
				t.Errorf("rewrite(%q) = %q, want %q", tc.in, got, tc.want)
			}
		}
	})

	t.Run("fts with placeholders after MATCH", func(t *testing.T) {
		in := `SELECT item_id, item_type FROM search_index WHERE text_content MATCH ? AND item_type = ? ORDER BY rank LIMIT ? OFFSET ?`
		got := rewrite(in)
		want := `SELECT item_id, item_type FROM search_index WHERE (tv @@ COALESCE(to_tsquery('english', (SELECT string_agg(tok || ':*', ' & ') FROM regexp_split_to_table(btrim(translate($1, '"*', ''), ' '), '[^[:alnum:]]+') AS tok WHERE tok <> '')), ''::tsquery) OR (btrim(translate($1, '"*', ''), ' ') <> '' AND NOT EXISTS (SELECT 1 FROM regexp_split_to_table(btrim(translate($1, '"*', ''), ' '), '\s+') AS tok WHERE tok <> '' AND text_content NOT ILIKE '%' || replace(replace(replace(tok, '\', '\\'), '%', '\%'), '_', '\_') || '%' ESCAPE '\'))) AND item_type = $2 ORDER BY ts_rank(tv, COALESCE(to_tsquery('english', (SELECT string_agg(tok || ':*', ' & ') FROM regexp_split_to_table(btrim(translate($1, '"*', ''), ' '), '[^[:alnum:]]+') AS tok WHERE tok <> '')), ''::tsquery)) DESC LIMIT $3::bigint OFFSET $4::bigint`
		if got != want {
			t.Fatalf("rewrite:\n got: %s\nwant: %s", got, want)
		}
	})

	t.Run("fts with placeholders before and after MATCH", func(t *testing.T) {
		in := `SELECT ?, item_id FROM search_index WHERE text_content MATCH ? AND item_type = ? ORDER BY rank LIMIT ? OFFSET ?`
		got := rewrite(in)
		want := `SELECT $1, item_id FROM search_index WHERE (tv @@ COALESCE(to_tsquery('english', (SELECT string_agg(tok || ':*', ' & ') FROM regexp_split_to_table(btrim(translate($2, '"*', ''), ' '), '[^[:alnum:]]+') AS tok WHERE tok <> '')), ''::tsquery) OR (btrim(translate($2, '"*', ''), ' ') <> '' AND NOT EXISTS (SELECT 1 FROM regexp_split_to_table(btrim(translate($2, '"*', ''), ' '), '\s+') AS tok WHERE tok <> '' AND text_content NOT ILIKE '%' || replace(replace(replace(tok, '\', '\\'), '%', '\%'), '_', '\_') || '%' ESCAPE '\'))) AND item_type = $3 ORDER BY ts_rank(tv, COALESCE(to_tsquery('english', (SELECT string_agg(tok || ':*', ' & ') FROM regexp_split_to_table(btrim(translate($2, '"*', ''), ' '), '[^[:alnum:]]+') AS tok WHERE tok <> '')), ''::tsquery)) DESC LIMIT $4::bigint OFFSET $5::bigint`
		if got != want {
			t.Fatalf("rewrite:\n got: %s\nwant: %s", got, want)
		}
	})
}

func TestRewriteFTS(t *testing.T) {
	t.Run("passthrough without MATCH", func(t *testing.T) {
		in := `SELECT id FROM artist WHERE name = ?`
		if got := rewriteFTS(in); got != in {
			t.Fatalf("got %q, want unchanged %q", got, in)
		}
	})

	t.Run("counts placeholders before MATCH ignoring string literals", func(t *testing.T) {
		in := `SELECT 'what?', ?, ? FROM search_index WHERE text_content MATCH ? ORDER BY rank`
		got := rewriteFTS(in)
		if !strings.Contains(got, `btrim(translate($3, '"*', ''), ' ')`) {
			t.Fatalf("expected $3 in rewritten query, got: %s", got)
		}
		if !strings.Contains(got, `ORDER BY ts_rank(tv, COALESCE(to_tsquery('english'`) {
			t.Fatalf("expected ts_rank with prefix tsquery, got: %s", got)
		}
	})
}

func TestNumbered(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "plain sequential",
			in:   "SELECT * FROM t WHERE a = ? AND b = ? AND c = ?",
			want: "SELECT * FROM t WHERE a = $1 AND b = $2 AND c = $3",
		},
		{
			name: "ignores ? inside strings and escaped quotes",
			in:   "SELECT 'it''s ? fine', ? FROM t WHERE x = '?' AND y = ?",
			want: "SELECT 'it''s ? fine', $1 FROM t WHERE x = '?' AND y = $2",
		},
		{
			name: "preserves existing ordinal at start",
			in:   "SELECT * FROM t WHERE a = $1 AND b = ? AND c = ?",
			want: "SELECT * FROM t WHERE a = $1 AND b = $2 AND c = $3",
		},
		{
			name: "fills ordinals before and after existing middle ordinal",
			in:   "SELECT ?, ? FROM t WHERE f($3) AND g($3) AND x = ? AND y = ?",
			want: "SELECT $1, $2 FROM t WHERE f($3) AND g($3) AND x = $4 AND y = $5",
		},
		{
			name: "ignores $N inside string literals",
			in:   "SELECT '$1', ? FROM t WHERE x = ?",
			want: "SELECT '$1', $1 FROM t WHERE x = $2",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := numbered(tc.in); got != tc.want {
				t.Errorf("numbered(%q)\n got: %q\nwant: %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestTranslateUpsert(t *testing.T) {
	t.Run("passthrough non-upsert", func(t *testing.T) {
		in := "INSERT INTO artist (id, name) VALUES (?, ?)"
		got, err := translateUpsert(in)
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if got != in {
			t.Fatalf("got %q, want %q", got, in)
		}
	})

	t.Run("insert or replace", func(t *testing.T) {
		in := "INSERT OR REPLACE INTO track_stats (user_id, media_file_id, play_count, rating) VALUES (?, ?, ?, ?)"
		got, err := translateUpsert(in)
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		want := "INSERT INTO track_stats (user_id, media_file_id, play_count, rating) VALUES (?, ?, ?, ?) ON CONFLICT (user_id, media_file_id) DO UPDATE SET play_count = excluded.play_count, rating = excluded.rating"
		if got != want {
			t.Fatalf("got:\n%s\nwant:\n%s", got, want)
		}
	})

	t.Run("insert or ignore", func(t *testing.T) {
		in := "INSERT OR IGNORE INTO user_library_access (user_id, library_id) VALUES (?, ?)"
		got, err := translateUpsert(in)
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		want := "INSERT INTO user_library_access (user_id, library_id) VALUES (?, ?) ON CONFLICT (user_id, library_id) DO NOTHING"
		if got != want {
			t.Fatalf("got:\n%s\nwant:\n%s", got, want)
		}
	})

	t.Run("lowercase values clause", func(t *testing.T) {
		in := "INSERT OR REPLACE INTO user_props (user_id, key, value) values (?, ?, ?)"
		got, err := translateUpsert(in)
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		want := "INSERT INTO user_props (user_id, key, value) values (?, ?, ?) ON CONFLICT (user_id, key) DO UPDATE SET value = excluded.value"
		if got != want {
			t.Fatalf("got:\n%s\nwant:\n%s", got, want)
		}
	})

	t.Run("missing VALUES clause returns error without panicking", func(t *testing.T) {
		in := "INSERT OR REPLACE INTO user_props (user_id, key, value) SELECT ?, ?, ?"
		_, err := translateUpsert(in)
		if err == nil {
			t.Fatal("expected error for missing VALUES clause, got nil")
		}
		if !strings.Contains(err.Error(), "VALUES") {
			t.Fatalf("expected error mentioning VALUES, got: %v", err)
		}
	})

	t.Run("unknown table returns error", func(t *testing.T) {
		in := "INSERT OR REPLACE INTO unknown_table (id, val) VALUES (?, ?)"
		_, err := translateUpsert(in)
		if err == nil {
			t.Fatal("expected error for unknown table, got nil")
		}
	})

	t.Run("replace with only PK columns uses DO NOTHING", func(t *testing.T) {
		in := "INSERT OR REPLACE INTO user_library_access (user_id, library_id) VALUES (?, ?)"
		got, err := translateUpsert(in)
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		want := "INSERT INTO user_library_access (user_id, library_id) VALUES (?, ?) ON CONFLICT (user_id, library_id) DO NOTHING"
		if got != want {
			t.Fatalf("got:\n%s\nwant:\n%s", got, want)
		}
	})
}
