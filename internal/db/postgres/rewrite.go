package postgres

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
)

func rewrite(q string) string {
	q = strings.ReplaceAll(q, "IFNULL(", "COALESCE(")
	q = strings.ReplaceAll(q, "starred = 1", "starred = TRUE")
	q = strings.ReplaceAll(q, "starred = 0", "starred = FALSE")
	q = strings.ReplaceAll(q, "full_scan_in_progress = 1", "full_scan_in_progress = TRUE")
	q = strings.ReplaceAll(q, "full_scan_in_progress = 0", "full_scan_in_progress = FALSE")
	q = strings.ReplaceAll(q, "enabled = 1", "enabled = TRUE")
	q = strings.ReplaceAll(q, "enabled = 0", "enabled = FALSE")
	q = strings.ReplaceAll(q, "builtin = 1", "builtin = TRUE")
	q = strings.ReplaceAll(q, "builtin = 0", "builtin = FALSE")
	q = strings.ReplaceAll(q, "JOIN user ", `JOIN "user" `)
	q = strings.ReplaceAll(q, "FROM user ", `FROM "user" `)
	q = strings.ReplaceAll(q, "INTO user ", `INTO "user" `)
	q = strings.ReplaceAll(q, "UPDATE user ", `UPDATE "user" `)
	q = strings.ReplaceAll(q, "NULL, '', 0, '', '[]'", "NULL, '', FALSE, '', '[]'")
	q = strings.ReplaceAll(q, "LIMIT ?", "LIMIT ?::bigint")
	q = strings.ReplaceAll(q, "OFFSET ?", "OFFSET ?::bigint")
	q = rewriteFTS(q)
	return numbered(q)
}

func rewriteFTS(q string) string {
	const match = "WHERE text_content MATCH ?"
	i := strings.Index(q, match)
	if i < 0 {
		return q
	}
	n := countPlaceholders(q[:i]) + 1
	// Strip FTS5 quotes/prefix stars and surrounding spaces.
	term := `btrim(translate(` + dollar(n) + `, '"*', ''), ' ')`
	// Per-token prefix tsquery (tok1:* & tok2:*) for GIN index + ranking parity with SQLite FTS5.
	tsq := `COALESCE(to_tsquery('english', (SELECT string_agg(tok || ':*', ' & ') FROM regexp_split_to_table(` + term + `, '[^[:alnum:]]+') AS tok WHERE tok <> '')), ''::tsquery)`
	// Per-token ILIKE AND predicate for non-adjacent multi-word prefix/substring/stopword parity.
	escapedTok := `replace(replace(replace(tok, '\', '\\'), '%', '\%'), '_', '\_')`
	like := `(` + term + ` <> '' AND NOT EXISTS (SELECT 1 FROM regexp_split_to_table(` + term + `, '\s+') AS tok WHERE tok <> '' AND text_content NOT ILIKE '%' || ` + escapedTok + ` || '%' ESCAPE '\'))`
	q = strings.Replace(q, match, "WHERE (tv @@ "+tsq+" OR "+like+")", 1)
	q = strings.Replace(q, "ORDER BY rank", "ORDER BY ts_rank(tv, "+tsq+") DESC", 1)
	return q
}

func numbered(q string) string {
	used := existingOrdinals(q)
	n, inStr := 0, false
	var b strings.Builder
	for i := 0; i < len(q); i++ {
		c := q[i]
		if inStr {
			b.WriteByte(c)
			if c == '\'' {
				if i+1 < len(q) && q[i+1] == '\'' {
					b.WriteByte('\'')
					i++
				} else {
					inStr = false
				}
			}
			continue
		}
		switch c {
		case '\'':
			inStr = true
			b.WriteByte(c)
		case '?':
			n++
			for used[n] {
				n++
			}
			b.WriteString(dollar(n))
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

func existingOrdinals(q string) map[int]bool {
	used := make(map[int]bool)
	inStr := false
	for i := 0; i < len(q); i++ {
		switch c := q[i]; {
		case inStr:
			if c == '\'' {
				if i+1 < len(q) && q[i+1] == '\'' {
					i++
				} else {
					inStr = false
				}
			}
		case c == '\'':
			inStr = true
		case c == '$':
			if i+1 < len(q) && q[i+1] >= '0' && q[i+1] <= '9' {
				j := i + 1
				for j < len(q) && q[j] >= '0' && q[j] <= '9' {
					j++
				}
				if v, err := strconv.Atoi(q[i+1 : j]); err == nil && v > 0 {
					used[v] = true
				}
				i = j - 1
			}
		}
	}
	return used
}

func countPlaceholders(q string) int {
	n, inStr := 0, false
	for i := 0; i < len(q); i++ {
		switch c := q[i]; {
		case inStr:
			if c == '\'' {
				if i+1 < len(q) && q[i+1] == '\'' {
					i++
				} else {
					inStr = false
				}
			}
		case c == '\'':
			inStr = true
		case c == '?':
			n++
		}
	}
	return n
}

func dollar(n int) string { return "$" + strconv.Itoa(n) }

func isScanInsert(q string) bool {
	return strings.HasPrefix(q, "INSERT INTO scan (started_at")
}

var upsertPK = map[string][]string{
	"media_file_artists":  {"media_file_id", "artist_id", "role"},
	"user_library_access": {"user_id", "library_id"},
	"track_stats":         {"user_id", "media_file_id"},
	"album_stats":         {"user_id", "album_id"},
	"artist_stats":        {"user_id", "artist_id"},
	"bookmark":            {"user_id", "media_file_id"},
	"user_props":          {"user_id", "key"},
	"podcast_episode":     {"id"},
	"play_queue":          {"user_id"},
}

func translateUpsert(q string) (string, error) {
	replacePrefix := "INSERT OR REPLACE INTO "
	ignorePrefix := "INSERT OR IGNORE INTO "
	var table, cols string
	replace := true
	switch {
	case strings.HasPrefix(q, replacePrefix):
		table, cols = parseUpsertCols(q[len(replacePrefix):])
	case strings.HasPrefix(q, ignorePrefix):
		replace = false
		table, cols = parseUpsertCols(q[len(ignorePrefix):])
	default:
		return q, nil
	}
	pk, ok := upsertPK[table]
	if !ok {
		return "", fmt.Errorf("upsert: no conflict target for table %q", table)
	}
	suffix := "ON CONFLICT (" + strings.Join(pk, ", ") + ") "
	if replace {
		var set []string
		for _, c := range strings.Split(cols, ",") {
			c = strings.TrimSpace(c)
			if c != "" && !slices.Contains(pk, c) {
				set = append(set, c+" = excluded."+c)
			}
		}
		if len(set) == 0 {
			suffix += "DO NOTHING"
		} else {
			suffix += "DO UPDATE SET " + strings.Join(set, ", ")
		}
	} else {
		suffix += "DO NOTHING"
	}
	idx := strings.Index(strings.ToUpper(q), "VALUES")
	if idx < 0 {
		return "", fmt.Errorf("upsert: missing VALUES clause in query for table %q", table)
	}
	return "INSERT INTO " + table + " (" + cols + ") " + q[idx:] + " " + suffix, nil
}

func parseUpsertCols(s string) (table, cols string) {
	open := strings.Index(s, "(")
	if open < 0 {
		return "", ""
	}
	table = strings.TrimSpace(s[:open])
	end := strings.Index(s, ")")
	if end < 0 {
		return table, ""
	}
	return table, strings.TrimSpace(s[open+1 : end])
}
