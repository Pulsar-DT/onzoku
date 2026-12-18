package db

import (
	"context"
	"sort"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// normalizeSearchText folds case, fullwidth ASCII, Japanese Katakana->Hiragana,
// and strips combining diacritical marks so searches match across scripts and accents.
func normalizeSearchText(s string) string {
	if s == "" {
		return ""
	}
	nfd := norm.NFD.String(s)
	var b strings.Builder
	b.Grow(len(nfd))
	for _, r := range nfd {
		if unicode.Is(unicode.Mn, r) {
			continue
		}
		// Fullwidth ASCII (!..~) -> halfwidth ASCII
		if r >= 0xFF01 && r <= 0xFF5E {
			r -= 0xFEE0
		} else if r == 0x3000 { // Ideographic space
			r = ' '
		}
		// Katakana (ァ..ヶ) -> Hiragana (ぁ..ゖ)
		if r >= 0x30A1 && r <= 0x30F6 {
			r -= 0x60
		}
		b.WriteRune(unicode.ToLower(r))
	}
	return b.String()
}

func isCJKOrNoSpaceRune(r rune) bool {
	return unicode.Is(unicode.Han, r) ||
		unicode.Is(unicode.Hiragana, r) ||
		unicode.Is(unicode.Katakana, r) ||
		unicode.Is(unicode.Hangul, r) ||
		unicode.Is(unicode.Thai, r)
}

func hasNoSpaceScript(runes []rune) bool {
	for _, r := range runes {
		if isCJKOrNoSpaceRune(r) {
			return true
		}
	}
	return false
}

// damerauLevenshteinBounded computes optimal string alignment distance between
// a and b, returning maxDist+1 early if the distance exceeds maxDist.
func damerauLevenshteinBounded(a, b []rune, maxDist int) int {
	la, lb := len(a), len(b)
	diff := la - lb
	if diff < 0 {
		diff = -diff
	}
	if diff > maxDist {
		return maxDist + 1
	}
	if la == 0 {
		return lb
	}
	if lb == 0 {
		return la
	}

	prev2 := make([]int, lb+1)
	prev1 := make([]int, lb+1)
	curr := make([]int, lb+1)
	for j := 0; j <= lb; j++ {
		prev1[j] = j
	}
	for i := 1; i <= la; i++ {
		curr[0] = i
		rowMin := i
		ai := a[i-1]
		for j := 1; j <= lb; j++ {
			cost := 1
			if ai == b[j-1] {
				cost = 0
			}
			del := prev1[j] + 1
			ins := curr[j-1] + 1
			sub := prev1[j-1] + cost
			v := del
			if ins < v {
				v = ins
			}
			if sub < v {
				v = sub
			}
			if i > 1 && j > 1 && ai == b[j-2] && a[i-2] == b[j-1] {
				trans := prev2[j-2] + 1
				if trans < v {
					v = trans
				}
			}
			curr[j] = v
			if v < rowMin {
				rowMin = v
			}
		}
		if rowMin > maxDist {
			return maxDist + 1
		}
		prev2, prev1, curr = prev1, curr, prev2
	}
	return prev1[lb]
}

func maxFuzzyDist(qLen int) int {
	switch {
	case qLen <= 2:
		return 0
	case qLen <= 5:
		return 1
	default:
		return 2
	}
}

func splitNormalizedWords(normText string) [][]rune {
	var words [][]rune
	var cur []rune
	for _, r := range normText {
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			cur = append(cur, r)
		} else if len(cur) > 0 {
			words = append(words, cur)
			cur = nil
		}
	}
	if len(cur) > 0 {
		words = append(words, cur)
	}
	return words
}

// fuzzyScoreCandidate returns a score in (0, 1] if every query token matches
// normText (either as a normalized substring or within bounded edit distance),
// or 0 if any token fails to match.
func fuzzyScoreCandidate(qTokens []string, qRunes [][]rune, normText string) float64 {
	if len(qTokens) == 0 || normText == "" {
		return 0
	}
	var words [][]rune
	var textRunes []rune
	total := 0.0

	for i, qt := range qTokens {
		if strings.Contains(normText, qt) {
			total += 1.0
			continue
		}
		qr := qRunes[i]
		maxDist := maxFuzzyDist(len(qr))
		if maxDist == 0 {
			return 0
		}

		bestDist := maxDist + 1
		if hasNoSpaceScript(qr) {
			if textRunes == nil {
				textRunes = []rune(normText)
			}
			// Slide windows of length len(qr)-maxDist .. len(qr)+maxDist across textRunes.
			minW := len(qr) - maxDist
			if minW < 1 {
				minW = 1
			}
			maxW := len(qr) + maxDist
			n := len(textRunes)
			for start := 0; start < n && bestDist > 1; start++ {
				if !isCJKOrNoSpaceRune(textRunes[start]) {
					continue
				}
				for w := minW; w <= maxW; w++ {
					end := start + w
					if end > n {
						break
					}
					d := damerauLevenshteinBounded(qr, textRunes[start:end], bestDist-1)
					if d < bestDist {
						bestDist = d
						if bestDist == 1 {
							break
						}
					}
				}
			}
		} else {
			if words == nil {
				words = splitNormalizedWords(normText)
			}
			for _, w := range words {
				// Compare against full word and prefix of similar length (for partial typing).
				d := damerauLevenshteinBounded(qr, w, bestDist-1)
				if d < bestDist {
					bestDist = d
					if bestDist == 1 {
						break
					}
				}
				if len(w) > len(qr)+maxDist {
					pref := w[:len(qr)]
					dp := damerauLevenshteinBounded(qr, pref, bestDist-1)
					if dp < bestDist {
						bestDist = dp
						if bestDist == 1 {
							break
						}
					}
				}
			}
		}

		if bestDist > maxDist {
			return 0
		}
		// Higher score for smaller edit distance relative to token length.
		score := 1.0 - float64(bestDist)/float64(len(qr)+1)
		if score <= 0.1 {
			score = 0.1
		}
		total += score
	}

	return total / float64(len(qTokens))
}

type fuzzyHit struct {
	itemID   string
	itemType string
	score    float64
}

func (r *SearchRepo) fuzzySearch(
	ctx context.Context,
	tokens []string,
	itemType string,
	accessSQL string,
	accessArgs []any,
	seen map[string]struct{},
	need int,
	skipOffset int,
) ([]SearchResultModel, error) {
	if need <= 0 || len(tokens) == 0 {
		return nil, nil
	}
	qTokens := make([]string, 0, len(tokens))
	qRunes := make([][]rune, 0, len(tokens))
	for _, t := range tokens {
		nt := normalizeSearchText(t)
		if nt == "" {
			continue
		}
		qTokens = append(qTokens, nt)
		qRunes = append(qRunes, []rune(nt))
	}
	if len(qTokens) == 0 {
		return nil, nil
	}

	var b strings.Builder
	args := make([]any, 0, 1+len(accessArgs))
	b.WriteString(`SELECT item_id, item_type, text_content FROM search_index`)
	hasWhere := false
	if itemType != "" {
		b.WriteString(` WHERE item_type = ?`)
		args = append(args, itemType)
		hasWhere = true
	}
	if accessSQL != "" {
		if hasWhere {
			b.WriteString(` AND (`)
		} else {
			b.WriteString(` WHERE (`)
		}
		b.WriteString(accessSQL)
		b.WriteByte(')')
		args = append(args, accessArgs...)
	}
	rows, err := r.db.QueryContext(ctx, b.String(), args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	type fuzzyCandidate struct {
		id      string
		typ     string
		content string
	}

	var candidates []fuzzyCandidate
	for rows.Next() {
		var c fuzzyCandidate
		if err := rows.Scan(&c.id, &c.typ, &c.content); err != nil {
			_ = rows.Close()
			return nil, err
		}
		key := c.typ + ":" + c.id
		if itemType != "" {
			key = c.id
		}
		if _, exists := seen[key]; exists {
			continue
		}
		candidates = append(candidates, c)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, err
	}
	// Release the SQLite connection before CPU-intensive normalization and fuzzy scoring.
	_ = rows.Close()

	var hits []fuzzyHit
	for _, c := range candidates {
		score := fuzzyScoreCandidate(qTokens, qRunes, normalizeSearchText(c.content))
		if score > 0 {
			hits = append(hits, fuzzyHit{itemID: c.id, itemType: c.typ, score: score})
		}
	}
	if len(hits) == 0 {
		return nil, nil
	}

	sort.SliceStable(hits, func(i, j int) bool {
		return hits[i].score > hits[j].score
	})
	if skipOffset >= len(hits) {
		return nil, nil
	}
	hits = hits[skipOffset:]
	if len(hits) > need {
		hits = hits[:need]
	}
	out := make([]SearchResultModel, 0, len(hits))
	for _, h := range hits {
		out = append(out, SearchResultModel{ItemID: h.itemID, ItemType: h.itemType})
	}
	return out, nil
}
