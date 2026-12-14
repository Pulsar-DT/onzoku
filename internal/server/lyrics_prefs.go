package server

import (
	"context"
	"encoding/json"
	"sort"
	"strings"

	"github.com/pulsar-dt/onzoku/internal/types"
)

type lyricPrefKey struct{}
type lyricAllowByModelKey struct{}

const (
	lyricPropKey             = "lyric_providers"
	lyricAllowByModelPropKey = "lrared_allow_by_model"
)

var lyricPrefCatalog = []types.OnzokuLyricProvider{
	{Provider: "lrclib", Quality: "word"},
	{Provider: "lrc.red", Quality: "word"},
	{Provider: "netease", Quality: "word"},
	{Provider: "embedded", Quality: "line"},
	{Provider: "lrclib", Quality: "line"},
	{Provider: "lrc.red", Quality: "line"},
	{Provider: "netease", Quality: "line"},
	{Provider: "embedded", Quality: "plain"},
	{Provider: "lrclib", Quality: "plain"},
}

var lyricPrefTiersByProvider = map[string][]string{
	"embedded": {"line", "plain"},
	"lrclib":   {"word", "line", "plain"},
	"lrc.red":  {"word", "line"},
	"netease":  {"word", "line"},
}

func lyricPrefKeyName(provider, quality string) string {
	return provider + ":" + quality
}

func isValidLyricPref(provider, quality string) bool {
	for _, t := range lyricPrefTiersByProvider[provider] {
		if t == quality {
			return true
		}
	}
	return false
}

func expandLegacyProvider(provider string) []string {
	if provider == "qq" {
		provider = "netease"
	}
	return lyricPrefTiersByProvider[provider]
}

func isTieredLyricPrefs(rows []types.OnzokuLyricProvider) bool {
	if len(rows) > 4 {
		return true
	}
	seen := make(map[string]bool, len(rows))
	for _, r := range rows {
		if r.Quality == "line" || r.Quality == "plain" {
			return true
		}
		if seen[r.Provider] {
			return true
		}
		seen[r.Provider] = true
	}
	return false
}

func lyricPrefSignature(rows []types.OnzokuLyricProvider) string {
	var b strings.Builder
	for _, r := range rows {
		b.WriteString(r.Provider)
		b.WriteByte(':')
		b.WriteString(r.Quality)
		b.WriteByte(':')
		if r.Enabled {
			b.WriteByte('1')
		} else {
			b.WriteByte('0')
		}
		b.WriteByte(';')
	}
	return b.String()
}

func defaultLyricPrefs() []types.OnzokuLyricProvider {
	rows := make([]types.OnzokuLyricProvider, 0, len(lyricPrefCatalog))
	for i, spec := range lyricPrefCatalog {
		rows = append(rows, types.OnzokuLyricProvider{
			Provider: spec.Provider,
			Enabled:  true,
			Order:    i,
			Quality:  spec.Quality,
		})
	}
	return rows
}

func normalizeLyricPrefs(raw string) []types.OnzokuLyricProvider {
	if strings.TrimSpace(raw) == "" {
		return defaultLyricPrefs()
	}
	var stored []types.OnzokuLyricProvider
	if err := json.Unmarshal([]byte(raw), &stored); err != nil || len(stored) == 0 {
		return defaultLyricPrefs()
	}
	sort.SliceStable(stored, func(i, j int) bool { return stored[i].Order < stored[j].Order })
	seen := make(map[string]bool, len(lyricPrefCatalog))
	rows := make([]types.OnzokuLyricProvider, 0, len(lyricPrefCatalog))
	addRow := func(prov, qual string, enabled bool) {
		key := lyricPrefKeyName(prov, qual)
		if !seen[key] && isValidLyricPref(prov, qual) {
			seen[key] = true
			rows = append(rows, types.OnzokuLyricProvider{
				Provider: prov,
				Enabled:  enabled,
				Quality:  qual,
			})
		}
	}
	// Detect if any entry already uses explicit per-tier quality values.
	hasExplicitTiers := false
	for _, r := range stored {
		if r.Quality == "line" || r.Quality == "plain" || (r.Quality == "word" && strings.Contains(raw, `"line"`)) {
			hasExplicitTiers = true
			break
		}
	}
	if hasExplicitTiers {
		for _, r := range stored {
			prov := r.Provider
			if prov == "qq" {
				prov = "netease"
			}
			if isValidLyricPref(prov, r.Quality) {
				addRow(prov, r.Quality, r.Enabled)
			} else {
				for _, q := range expandLegacyProvider(prov) {
					addRow(prov, q, r.Enabled)
				}
			}
		}
	} else {
		// Upgrade legacy provider-level prefs while preserving tier semantics (word -> embedded:line -> line -> plain).
		provEnabled := make(map[string]bool, len(stored))
		provOrder := make([]string, 0, len(stored))
		for _, r := range stored {
			prov := r.Provider
			if prov == "qq" {
				prov = "netease"
			}
			if len(expandLegacyProvider(prov)) > 0 {
				if _, exists := provEnabled[prov]; !exists {
					provOrder = append(provOrder, prov)
				}
				provEnabled[prov] = r.Enabled
			}
		}
		for _, tier := range []string{"word", "line", "plain"} {
			if tier != "word" {
				if en, ok := provEnabled["embedded"]; ok {
					addRow("embedded", tier, en)
				} else {
					addRow("embedded", tier, true)
				}
			}
			for _, prov := range provOrder {
				if prov == "embedded" {
					continue
				}
				if isValidLyricPref(prov, tier) {
					addRow(prov, tier, provEnabled[prov])
				}
			}
		}
	}
	for _, spec := range lyricPrefCatalog {
		addRow(spec.Provider, spec.Quality, true)
	}
	for i := range rows {
		rows[i].Order = i
	}
	return rows
}

func ctxWithLyricPref(ctx context.Context, rows []types.OnzokuLyricProvider) context.Context {
	return context.WithValue(ctx, lyricPrefKey{}, rows)
}

func lyricPrefFrom(ctx context.Context) []types.OnzokuLyricProvider {
	if rows, ok := ctx.Value(lyricPrefKey{}).([]types.OnzokuLyricProvider); ok && rows != nil {
		return rows
	}
	return nil
}

func ctxWithLyricAllowByModel(ctx context.Context, allow bool) context.Context {
	return context.WithValue(ctx, lyricAllowByModelKey{}, allow)
}

func lyricAllowByModelFrom(ctx context.Context) bool {
	if allow, ok := ctx.Value(lyricAllowByModelKey{}).(bool); ok {
		return allow
	}
	return false
}

func parseAllowByModel(raw string) bool {
	v := strings.TrimSpace(strings.ToLower(raw))
	return v == "true" || v == "1"
}

func (s *Server) getUserAllowByModel(ctx context.Context, userID string) (bool, error) {
	raw, err := s.store.Users.GetUserProp(ctx, userID, lyricAllowByModelPropKey)
	if err != nil {
		return false, err
	}
	return parseAllowByModel(raw), nil
}

func (s *Server) setUserAllowByModel(ctx context.Context, userID string, allow bool) error {
	val := "false"
	if allow {
		val = "true"
	}
	return s.store.Users.SetUserProp(ctx, userID, lyricAllowByModelPropKey, val)
}

type lyricTraceOptions struct {
	SkipCache    bool
	AllProviders bool
}

type lyricTraceKey struct{}

func ctxWithLyricTrace(ctx context.Context, opts lyricTraceOptions) context.Context {
	return context.WithValue(ctx, lyricTraceKey{}, opts)
}

func lyricTraceFrom(ctx context.Context) lyricTraceOptions {
	if opts, ok := ctx.Value(lyricTraceKey{}).(lyricTraceOptions); ok {
		return opts
	}
	return lyricTraceOptions{}
}
