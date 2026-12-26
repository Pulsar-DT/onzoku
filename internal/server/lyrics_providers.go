package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pulsar-dt/onzoku/internal/types"
)

const (
	lyricsProviderTimeout     = 12 * time.Second
	lyricsProviderAcquireWait = 12 * time.Second
	lyricsProviderConcurrency = 4
	lyricsProviderMinGap      = 250 * time.Millisecond
	lyricsCacheHitTTL         = 30 * 24 * time.Hour
	lyricsCacheMissTTL        = 6 * time.Hour
)

const defaultLRCLibURL = "https://lrclib.net/api/get"

const defaultLRcRedBase = "https://lrc.red"

const defaultNeteaseBase = "https://interface3.music.163.com"

const providerUserAgent = "Onzoku/1.0 (OpenSubsonic media server; https://github.com/Pulsar-DT/onzoku)"

type lyricsProvider struct {
	log      *slog.Logger
	cacheDir string
	lrclib   string
	lrared   string
	netease  string
	client   *http.Client

	mu     sync.Mutex
	lastAt time.Time
	sem    chan struct{}
}

func newLyricsProvider(log *slog.Logger, dataDir string) *lyricsProvider {
	lrclib := os.Getenv("ONZOKU_LRCLIB_BASE")
	if lrclib == "" {
		lrclib = defaultLRCLibURL
	}
	lrared := os.Getenv("ONZOKU_LRARED_BASE")
	if lrared == "" {
		lrared = defaultLRcRedBase
	}
	netease := os.Getenv("ONZOKU_NETEASE_BASE")
	if netease == "" {
		netease = defaultNeteaseBase
	}
	return &lyricsProvider{
		log:      log,
		cacheDir: filepath.Join(dataDir, "lyrics"),
		lrclib:   lrclib,
		lrared:   strings.TrimRight(lrared, "/"),
		netease:  strings.TrimRight(netease, "/"),
		client:   &http.Client{Timeout: lyricsProviderTimeout},
		sem:      make(chan struct{}, lyricsProviderConcurrency),
	}
}

// SetBases applies the resolved provider endpoint overrides.
func (p *lyricsProvider) SetBases(lrclib, lrared, netease string) {
	if lrclib != "" {
		p.lrclib = lrclib
	}
	if lrared != "" {
		p.lrared = strings.TrimRight(lrared, "/")
	}
	if netease != "" {
		p.netease = strings.TrimRight(netease, "/")
	}
}

func (p *lyricsProvider) acquirePaced(ctx context.Context, maxWait time.Duration) bool {
	waitCtx := ctx
	var cancel context.CancelFunc
	if maxWait > 0 {
		waitCtx, cancel = context.WithTimeout(ctx, maxWait)
		defer cancel()
	}
	select {
	case p.sem <- struct{}{}:
	case <-waitCtx.Done():
		return false
	}
	// Only apply gentle pacing when all concurrent slots are saturated so
	// overlapping UI + preloader fetches don't serialize behind a sleep.
	var rem time.Duration
	p.mu.Lock()
	now := time.Now()
	if len(p.sem) >= cap(p.sem) {
		if gap := lyricsProviderMinGap - now.Sub(p.lastAt); gap > 0 {
			rem = gap
		}
	}
	if rem == 0 {
		p.lastAt = now
	}
	p.mu.Unlock()
	if rem > 0 {
		timer := time.NewTimer(rem)
		select {
		case <-timer.C:
		case <-waitCtx.Done():
			timer.Stop()
			<-p.sem
			return false
		}
		p.mu.Lock()
		p.lastAt = time.Now()
		p.mu.Unlock()
	}
	return true
}

func (p *lyricsProvider) acquireForTrace(ctx context.Context) bool {
	select {
	case p.sem <- struct{}{}:
		p.mu.Lock()
		p.lastAt = time.Now()
		p.mu.Unlock()
		return true
	case <-ctx.Done():
		return false
	}
}

func (p *lyricsProvider) release() { <-p.sem }

type providerStep struct {
	Provider  string `json:"provider"`
	Consulted bool   `json:"consulted"`
	Outcome   string `json:"outcome,omitempty"`
	Rank      string `json:"rank,omitempty"`
	Detail    string `json:"detail,omitempty"`
}

func rankName(rank int) string {
	switch rank {
	case 2:
		return "word"
	case 1:
		return "line"
	default:
		return "plain"
	}
}

func withSteps(src lyricsSource, steps []providerStep) lyricsSource {
	src.Steps = steps
	return src
}

type lyricsSource struct {
	Source       string
	WordSync     bool
	LineSync     bool
	Cached       bool
	Ref          string
	Instrumental bool
	Steps        []providerStep
}

func (s lyricsSource) timing() string {
	switch {
	case s.WordSync:
		return "word"
	case s.LineSync:
		return "line"
	case s.Source != "" && s.Source != "none":
		return "plain"
	default:
		return "-"
	}
}

type storedLyricsContext struct {
	Text   string
	Source string
	Path   string
	Skip   bool
}

type rawProviderResult struct {
	Fetched   bool
	Text      string
	PlainText string
	File      string
	TTML      string
	Synced    bool
	WordSync  bool
	Instr     bool
	Link      string
	Detail    string
}

func (p *lyricsProvider) fetch(ctx context.Context, artist, title, album string, isrcs []string, durationSec float64, wantWords bool) (string, string, string, lyricsSource) {
	return p.fetchWithStored(ctx, artist, title, album, isrcs, durationSec, wantWords, storedLyricsContext{Skip: true})
}

func (p *lyricsProvider) fetchWithStored(ctx context.Context, artist, title, album string, isrcs []string, durationSec float64, wantWords bool, stCtx storedLyricsContext) (string, string, string, lyricsSource) {
	if artist == "" || title == "" {
		if !stCtx.Skip && stCtx.Text != "" {
			return stCtx.Text, "", "", lyricsSource{Source: "stored:" + stCtx.Source, LineSync: hasLRC(stCtx.Text), Ref: stCtx.Path}
		}
		return "", "", "", lyricsSource{}
	}

	steps := make([]providerStep, 0, 10)
	add := func(st providerStep) { steps = append(steps, st) }
	rankOf := func(file string, synced bool, text string) string {
		return rankName(timingRank(file, synced, text))
	}

	prefs := lyricPrefFrom(ctx)
	if prefs == nil {
		prefs = defaultLyricPrefs()
	}
	tiered := isTieredLyricPrefs(prefs)
	traceOpts := lyricTraceFrom(ctx)

	storedRank := rankName(0)
	if hasLRC(stCtx.Text) {
		storedRank = rankName(1)
	}
	storedMatchesTier := func(tier string) bool {
		if stCtx.Skip || strings.TrimSpace(stCtx.Text) == "" {
			return false
		}
		if tier == "line" {
			return hasLRC(stCtx.Text)
		}
		if tier == "plain" {
			return !hasLRC(stCtx.Text)
		}
		return true
	}
	stepNameFor := func(row types.OnzokuLyricProvider) string {
		if tiered && row.Quality != "" {
			return row.Provider + " (" + row.Quality + ")"
		}
		return row.Provider
	}
	findTierOrder := func(prov, tier string) (int, bool) {
		for _, row := range prefs {
			if row.Provider == prov && row.Enabled && (!tiered || row.Quality == tier) {
				return row.Order, true
			}
		}
		return 0, false
	}

	allowByModel := lyricAllowByModelFrom(ctx)
	var cached cacheEnvelope
	path := p.cachePath(artist, title, album, prefs, allowByModel)
	if traceOpts.SkipCache {
		add(providerStep{Provider: "cache", Consulted: false, Detail: "bypassed (live trace)"})
	} else if b, err := os.ReadFile(path); err == nil {
		if st, serr := os.Stat(path); serr == nil {
			ttl := lyricsCacheHitTTL
			if len(bytes.TrimSpace(b)) == 0 {
				ttl = lyricsCacheMissTTL
			}
			if time.Since(st.ModTime()) < ttl {
				env, ok := decodeCache(b)
				if !ok {
					add(providerStep{Provider: "cache", Consulted: true, Outcome: "miss", Detail: "recent miss (short-TTL marker)"})
					if !stCtx.Skip && stCtx.Text != "" {
						for _, row := range prefs {
							if row.Provider == "embedded" && row.Enabled && (!tiered || storedMatchesTier(row.Quality)) {
								return stCtx.Text, "", "", lyricsSource{Source: "stored:" + stCtx.Source, LineSync: hasLRC(stCtx.Text), Ref: stCtx.Path, Steps: steps}
							}
						}
					}
					return "", "", "", lyricsSource{Cached: true, Steps: steps}
				}
				cachedTier := rankOf(env.LyricFile, env.Synced, env.Text)
				cacheOrd, cacheEnabled := findTierOrder(env.Source, cachedTier)
				hasWordBefore := false
				if wantWords && !env.Words && !env.EnhancedChecked {
					if !tiered {
						hasWordBefore = true
					} else {
						for _, row := range prefs {
							if row.Order >= cacheOrd {
								break
							}
							if row.Enabled && row.Quality == "word" {
								hasWordBefore = true
								break
							}
						}
					}
				}
				if !cacheEnabled {
					add(providerStep{Provider: "cache", Consulted: true, Outcome: "miss", Rank: cachedTier, Detail: "ignored cache (provider " + env.Source + " disabled)"})
				} else if wantWords && !env.Words && hasWordBefore {
					cached = env
					add(providerStep{Provider: "cache", Consulted: true, Outcome: "miss", Rank: cachedTier, Detail: "ignored non-word cache (enhanced request)"})
				} else {
					// Before serving cached network lyrics, let any earlier enabled embedded tier win.
					if !stCtx.Skip && stCtx.Text != "" {
						for _, row := range prefs {
							if row.Order >= cacheOrd {
								break
							}
							if row.Provider == "embedded" && row.Enabled && (!tiered || storedMatchesTier(row.Quality)) {
								add(providerStep{Provider: "stored", Consulted: true, Outcome: "hit", Rank: storedRank, Detail: stCtx.Source + " (before cached " + env.Source + ")"})
								return stCtx.Text, "", "", lyricsSource{Source: "stored:" + stCtx.Source, LineSync: hasLRC(stCtx.Text), Ref: stCtx.Path, Steps: steps}
							}
						}
					}
					add(providerStep{Provider: "cache", Consulted: true, Outcome: "hit", Rank: cachedTier, Detail: "served from disk cache"})
					t, f, tt, sr := cacheServe(env)
					return t, f, tt, withSteps(sr, steps)
				}
			} else {
				add(providerStep{Provider: "cache", Consulted: true, Outcome: "miss", Detail: "stale entry (TTL expired)"})
			}
		} else {
			add(providerStep{Provider: "cache", Consulted: true, Outcome: "miss", Detail: "unreadable entry"})
		}
	} else {
		add(providerStep{Provider: "cache", Consulted: true, Outcome: "miss", Detail: "no entry"})
	}

	acquired := false
	if traceOpts.SkipCache || traceOpts.AllProviders {
		acquired = p.acquireForTrace(ctx)
	} else {
		acquired = p.acquirePaced(ctx, lyricsProviderAcquireWait)
	}
	if !acquired {
		p.log.Debug("provider busy or rate-limited; skipping", "artist", artist, "title", title)
		for _, row := range prefs {
			if row.Provider == "embedded" && row.Enabled && storedMatchesTier(row.Quality) && !traceOpts.AllProviders {
				add(providerStep{Provider: "stored", Consulted: true, Outcome: "hit", Rank: storedRank, Detail: stCtx.Source})
				return stCtx.Text, "", "", lyricsSource{Source: "stored:" + stCtx.Source, LineSync: hasLRC(stCtx.Text), Ref: stCtx.Path, Steps: steps}
			}
			if row.Provider == "embedded" {
				continue
			}
			add(providerStep{Provider: stepNameFor(row), Consulted: false, Detail: "provider rate-limited or busy"})
		}
		if cached.Text != "" {
			t, f, tt, sr := cacheServe(cached)
			return t, f, tt, withSteps(sr, steps)
		}
		return "", "", "", lyricsSource{Steps: steps}
	}
	defer p.release()

	fetched := make(map[string]rawProviderResult, 3)
	fetchBase := func(prov string) rawProviderResult {
		if r, ok := fetched[prov]; ok {
			return r
		}
		var res rawProviderResult
		res.Fetched = true
		switch prov {
		case "lrclib":
			t, pl, f, s2, i, l, det := p.fetchLRCLibWithPlain(ctx, artist, title, album, durationSec)
			res.Text, res.PlainText, res.File, res.Synced, res.WordSync, res.Instr, res.Link, res.Detail =
				t, pl, f, s2, f != "" && lyricFileHasWords(f), i, l, det
		case "lrc.red":
			t, f, tt, s2, l, det := p.fetchLRcRed(ctx, artist, title, isrcs, durationSec)
			res.Text, res.File, res.TTML, res.Synced, res.WordSync, res.Link, res.Detail =
				t, f, tt, s2, f != "" && lyricFileHasWords(f), l, det
		case "netease":
			t, f, s2, instr2, l, det := p.fetchNetease(ctx, artist, title, durationSec)
			res.Text, res.File, res.Synced, res.WordSync, res.Instr, res.Link, res.Detail =
				t, f, s2, f != "" && lyricFileHasWords(f), instr2, l, det
		}
		fetched[prov] = res
		return res
	}

	text, file, ttml, synced, link, instr, src := "", "", "", false, "", false, ""
	var fbText, fbFile, fbTtml string
	var fbSynced, fbInstr bool
	var fbLink, fbSrc string
	wordProviderTransientErr := false
	anyTransientErr := false
	recordHit := func(stepProv, winnerName, t, f, tt string, s2, i2 bool, l, det string, enabled bool) bool {
		rank := rankOf(f, s2, t)
		if !enabled {
			add(providerStep{Provider: stepProv, Consulted: true, Outcome: "hit", Rank: rank, Detail: det + " (disabled in preference)"})
			return false
		}
		if text != "" {
			add(providerStep{Provider: stepProv, Consulted: true, Outcome: "hit", Rank: rank, Detail: det + " (not selected; " + src + " won)"})
			return false
		}
		if !tiered && wantWords && rank != "word" {
			if fbText == "" {
				fbText, fbFile, fbTtml, fbSynced, fbInstr, fbLink, fbSrc = t, f, tt, s2, i2, l, winnerName
				add(providerStep{Provider: stepProv, Consulted: true, Outcome: "hit", Rank: rank, Detail: det + "; held as fallback, walk continues for word sync"})
			} else {
				add(providerStep{Provider: stepProv, Consulted: true, Outcome: "hit", Rank: rank, Detail: det + "; walk continues for word sync (fallback held: " + fbSrc + ")"})
			}
			return false
		}
		text, file, ttml, synced, instr, link, src = t, f, tt, s2, i2, l, winnerName
		add(providerStep{Provider: stepProv, Consulted: true, Outcome: "hit", Rank: rank, Detail: det})
		return true
	}

	for _, row := range prefs {
		stepName := stepNameFor(row)
		if text != "" && !traceOpts.AllProviders {
			add(providerStep{Provider: stepName, Consulted: false, Detail: "earlier hit in preference"})
			continue
		}
		if row.Provider == "embedded" {
			if stCtx.Skip {
				add(providerStep{Provider: stepName, Consulted: false, Detail: "skipped (provider-only request)"})
				continue
			}
			if !row.Enabled && !traceOpts.AllProviders {
				add(providerStep{Provider: stepName, Consulted: false, Detail: "disabled in preference"})
				continue
			}
			if tiered && !wantWords && row.Quality == "word" && !traceOpts.AllProviders {
				continue
			}
			if strings.TrimSpace(stCtx.Text) == "" {
				add(providerStep{Provider: stepName, Consulted: true, Outcome: "miss", Detail: "no non-blank stored lyric"})
				continue
			}
			if tiered && !storedMatchesTier(row.Quality) {
				add(providerStep{Provider: stepName, Consulted: true, Outcome: "miss", Rank: storedRank, Detail: "stored lyric is " + storedRank + " sync, not " + row.Quality})
				continue
			}
			recordHit(stepName, "stored:"+stCtx.Source, stCtx.Text, "", "", hasLRC(stCtx.Text), false, stCtx.Path, stCtx.Source, row.Enabled)
			continue
		}

		if tiered && !wantWords && row.Quality == "word" {
			if traceOpts.AllProviders {
				add(providerStep{Provider: stepName, Consulted: false, Detail: "skipped (classic request; word sync not requested)"})
			}
			continue
		}
		if !row.Enabled && !traceOpts.AllProviders {
			add(providerStep{Provider: stepName, Consulted: false, Detail: "disabled in preference"})
			continue
		}
		missDetail := func(det string) string {
			if !row.Enabled {
				return det + " (disabled in preference)"
			}
			return det
		}

		res := fetchBase(row.Provider)
		if row.Enabled && isTransientFetchDetail(res.Detail) {
			anyTransientErr = true
			if text == "" && wantWords && (!tiered || row.Quality == "word") {
				wordProviderTransientErr = true
			}
		}
		if res.Text == "" && res.PlainText == "" {
			add(providerStep{Provider: stepName, Consulted: true, Outcome: "miss", Detail: missDetail(res.Detail)})
			continue
		}
		if !tiered {
			recordHit(stepName, row.Provider, res.Text, res.File, res.TTML, res.Synced, res.Instr, res.Link, res.Detail, row.Enabled)
			continue
		}

		switch row.Quality {
		case "word":
			if !res.WordSync {
				add(providerStep{Provider: stepName, Consulted: true, Outcome: "miss", Rank: rankOf(res.File, res.Synced, res.Text), Detail: missDetail(res.Detail + " (no word sync)")})
				continue
			}
			recordHit(stepName, row.Provider, res.Text, res.File, res.TTML, true, res.Instr, res.Link, res.Detail, row.Enabled)
		case "line":
			if !res.Synced || res.Text == "" {
				add(providerStep{Provider: stepName, Consulted: true, Outcome: "miss", Rank: rankOf(res.File, res.Synced, res.Text), Detail: missDetail(res.Detail + " (no line sync)")})
				continue
			}
			recordHit(stepName, row.Provider, res.Text, "", res.TTML, true, res.Instr, res.Link, res.Detail, row.Enabled)
		case "plain":
			pt := res.PlainText
			if pt == "" && !res.Synced {
				pt = res.Text
			}
			if strings.TrimSpace(pt) == "" {
				add(providerStep{Provider: stepName, Consulted: true, Outcome: "miss", Rank: rankOf(res.File, res.Synced, res.Text), Detail: missDetail(res.Detail + " (no plain lyrics)")})
				continue
			}
			recordHit(stepName, row.Provider, pt, "", "", false, res.Instr, res.Link, res.Detail, row.Enabled)
		}
	}

	if text == "" && fbText != "" {
		if !traceOpts.SkipCache && cached.Text != "" &&
			timingRank(cached.LyricFile, cached.Synced, cached.Text) > timingRank(fbFile, fbSynced, fbText) {
			t, f, tt, sr := cacheServe(cached)
			return t, f, tt, withSteps(sr, steps)
		}
		text, file, ttml, synced, link, instr, src = fbText, fbFile, fbTtml, fbSynced, fbLink, fbInstr, fbSrc
	}
	text = strings.TrimSpace(text)
	if text != "" {
		words := file != "" && lyricFileHasWords(file)
		enhancedChecked := words || (wantWords && ctx.Err() == nil && !wordProviderTransientErr)
		if !traceOpts.SkipCache && !strings.HasPrefix(src, "stored:") {
			out, _ := json.Marshal(cacheEnvelope{
				Text:            text,
				LyricFile:       file,
				TTML:            ttml,
				Source:          src,
				Synced:          synced,
				Words:           words,
				EnhancedChecked: enhancedChecked,
				Link:            link,
				Instrumental:    instr,
			})
			if werr := writeLyricsCacheAtomic(path, out); werr != nil {
				p.log.Warn("write lyrics cache", "path", path, "err", werr)
			}
		}
		return text, file, ttml, lyricsSource{Source: src, WordSync: words, LineSync: synced, Cached: false, Ref: link, Instrumental: instr, Steps: steps}
	}
	if !traceOpts.SkipCache && cached.Text != "" {
		t, f, tt, sr := cacheServe(cached)
		return t, f, tt, withSteps(sr, steps)
	}
	if !traceOpts.SkipCache && ctx.Err() == nil && !anyTransientErr {
		if werr := writeLyricsCacheAtomic(path, nil); werr != nil {
			p.log.Warn("write lyrics cache", "path", path, "err", werr)
		}
	}
	return "", "", "", lyricsSource{Steps: steps}
}

func (p *lyricsProvider) cachePath(artist, title, album string, prefs []types.OnzokuLyricProvider, allowByModel bool) string {
	sig := ""
	if isTieredLyricPrefs(prefs) {
		sig = "\x00" + lyricPrefSignature(prefs)
	}
	if allowByModel {
		sig += "\x00bymodel=1"
	}
	key := sha256.Sum256([]byte(artist + "\x00" + title + "\x00" + album + sig))
	return filepath.Join(p.cacheDir, hex.EncodeToString(key[:])+".txt")
}

func (p *lyricsProvider) readCached(ctx context.Context, artist, title, album string) (cacheEnvelope, bool) {
	if artist == "" || title == "" {
		return cacheEnvelope{}, false
	}
	prefs := lyricPrefFrom(ctx)
	if prefs == nil {
		prefs = defaultLyricPrefs()
	}
	allowByModel := lyricAllowByModelFrom(ctx)
	path := p.cachePath(artist, title, album, prefs, allowByModel)
	b, err := os.ReadFile(path)
	if err != nil {
		return cacheEnvelope{}, false
	}
	st, err := os.Stat(path)
	if err != nil {
		return cacheEnvelope{}, false
	}
	ttl := lyricsCacheHitTTL
	if len(bytes.TrimSpace(b)) == 0 {
		ttl = lyricsCacheMissTTL
	}
	if time.Since(st.ModTime()) >= ttl {
		return cacheEnvelope{}, false
	}
	return decodeCache(b)
}

func (p *lyricsProvider) writeCache(ctx context.Context, artist, title, album string, env cacheEnvelope) error {
	if artist == "" || title == "" {
		return nil
	}
	prefs := lyricPrefFrom(ctx)
	if prefs == nil {
		prefs = defaultLyricPrefs()
	}
	allowByModel := lyricAllowByModelFrom(ctx)
	path := p.cachePath(artist, title, album, prefs, allowByModel)
	out, err := json.Marshal(env)
	if err != nil {
		return err
	}
	return writeLyricsCacheAtomic(path, out)
}

func (p *lyricsProvider) invalidateCache(ctx context.Context, artist, title, album string) {
	if artist == "" || title == "" {
		return
	}
	prefs := lyricPrefFrom(ctx)
	if prefs == nil {
		prefs = defaultLyricPrefs()
	}
	allowByModel := lyricAllowByModelFrom(ctx)
	paths := []string{
		p.cachePath(artist, title, album, prefs, allowByModel),
		p.cachePath(artist, title, album, prefs, !allowByModel),
		p.cachePath(artist, title, album, defaultLyricPrefs(), false),
		p.cachePath(artist, title, album, defaultLyricPrefs(), true),
		p.cachePath(artist, title, album, nil, false),
		p.cachePath(artist, title, album, nil, true),
	}
	seen := make(map[string]bool, len(paths))
	for _, path := range paths {
		if seen[path] {
			continue
		}
		seen[path] = true
		_ = os.Remove(path)
	}
}

func writeLyricsCacheAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".lrc-*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmp)
		}
	}()
	if len(data) > 0 {
		if _, err := f.Write(data); err != nil {
			_ = f.Close()
			return err
		}
	}
	if err := f.Chmod(0o644); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func cacheServe(env cacheEnvelope) (string, string, string, lyricsSource) {
	src := env.Source
	if src == "" {
		src = "unknown"
	}
	return env.Text, env.LyricFile, env.TTML, lyricsSource{Source: src, WordSync: env.Words, LineSync: env.Synced, Cached: true, Ref: env.Link, Instrumental: env.Instrumental}
}

func timingRank(lyricFile string, synced bool, text string) int {
	if lyricFile != "" && lyricFileHasWords(lyricFile) {
		return 2
	}
	if synced || hasLRC(text) {
		return 1
	}
	return 0
}

type cacheEnvelope struct {
	Text            string `json:"text"`
	LyricFile       string `json:"lyricsfile,omitempty"`
	TTML            string `json:"ttml,omitempty"`
	Source          string `json:"source,omitempty"`
	Synced          bool   `json:"synced,omitempty"`
	Words           bool   `json:"words,omitempty"`
	EnhancedChecked bool   `json:"enhancedChecked,omitempty"`
	Link            string `json:"link,omitempty"`
	Instrumental    bool   `json:"instrumental,omitempty"`
}

func isTransientFetchDetail(det string) bool {
	if det == "" {
		return false
	}
	if strings.Contains(det, "provider status Not Found") {
		return false
	}
	return strings.Contains(det, "request failed") ||
		strings.Contains(det, "search failed") ||
		strings.Contains(det, "fetch failed")
}

func decodeCache(b []byte) (env cacheEnvelope, ok bool) {
	if len(bytes.TrimSpace(b)) == 0 {
		return cacheEnvelope{}, false
	}
	if t := bytes.TrimLeft(b, " \t\r\n"); len(t) > 0 && t[0] == '{' {
		var e cacheEnvelope
		if err := json.Unmarshal(b, &e); err == nil {
			if e.LyricFile != "" {
				e.Synced = true
				e.Words = lyricFileHasWords(e.LyricFile)
			}
			e.Text = strings.TrimSpace(e.Text)
			return e, true
		}
	}
	text := strings.TrimSpace(string(b))
	return cacheEnvelope{Text: text, Synced: hasLRC(text)}, true
}

func hasLRC(text string) bool {
	text = strings.TrimPrefix(text, "\uFEFF")
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimRight(line, " \t\r")
		if line == "" {
			continue
		}
		return strings.HasPrefix(line, "[") && strings.Contains(line, ":")
	}
	return false
}

func hasLyricLines(text string) bool {
	text = strings.TrimPrefix(text, "\uFEFF")
	for _, line := range strings.Split(text, "\n") {
		v := strings.TrimRight(line, " \t\r")
		if v == "" {
			continue
		}
		if strings.HasPrefix(v, "[") {
			if i := strings.Index(v, "]"); i >= 0 {
				v = v[i+1:]
			}
		}
		if strings.TrimSpace(v) != "" {
			return true
		}
	}
	return false
}

type lrclibResult struct {
	ID           int     `json:"id"`
	TrackName    string  `json:"trackName"`
	ArtistName   string  `json:"artistName"`
	Duration     float64 `json:"duration"`
	SyncedLyrics string  `json:"syncedLyrics"`
	PlainLyrics  string  `json:"plainLyrics"`
	Instrumental bool    `json:"instrumental"`
	LyricFile    string  `json:"lyricsfile"`
}

type lrclibHit struct {
	Text         string
	PlainText    string
	LyricFile    string
	Synced       bool
	Instrumental bool
	Link         string
}

func lrclibBest(results []lrclibResult) (string, string, bool, bool, string) {
	t, _, f, s, i, l := lrclibBestWithPlain(results)
	return t, f, s, i, l
}

func lrclibBestWithPlain(results []lrclibResult) (string, string, string, bool, bool, string) {
	best, bestPlain, bestRank, bestSynced := "", "", 0, false
	bestFile, bestLink := "", ""
	bestInstrumental := false
	for _, r := range results {
		text := r.SyncedLyrics
		if text == "" {
			text = r.PlainLyrics
		}
		if text == "" {
			continue
		}
		rank := 1
		if r.LyricFile != "" && lyricFileHasWords(r.LyricFile) {
			rank = 5
		} else if r.SyncedLyrics != "" {
			rank = 3
		}
		if !r.Instrumental {
			rank += 2
		}
		if rank > bestRank {
			link := ""
			if r.ID > 0 {
				link = fmt.Sprintf("https://lrclib.net/track/%d", r.ID)
			}
			bestRank, best, bestPlain, bestFile, bestSynced, bestInstrumental, bestLink =
				rank, text, r.PlainLyrics, r.LyricFile, r.SyncedLyrics != "", r.Instrumental, link
		}
	}
	return best, bestPlain, bestFile, bestSynced, bestInstrumental, bestLink
}

func filterLRCLibSearch(results []lrclibResult, artist, title string, durationSec float64) []lrclibResult {
	wantTitle := strings.ToLower(strings.TrimSpace(title))
	wantArtist := strings.ToLower(strings.TrimSpace(artist))
	out := make([]lrclibResult, 0, len(results))
	for _, r := range results {
		if r.TrackName != "" && strings.ToLower(strings.TrimSpace(r.TrackName)) != wantTitle {
			continue
		}
		if r.ArtistName != "" && wantArtist != "" && !strings.Contains(strings.ToLower(r.ArtistName), wantArtist) && !strings.Contains(wantArtist, strings.ToLower(r.ArtistName)) {
			continue
		}
		if durationSec >= 1 && r.Duration >= 1 && math.Abs(r.Duration-durationSec) > 4 {
			continue
		}
		out = append(out, r)
	}
	return out
}

func (p *lyricsProvider) fetchLRCLibWithPlain(ctx context.Context, artist, title, album string, durationSec float64) (string, string, string, bool, bool, string, string) {
	q := url.Values{}
	q.Set("artist_name", artist)
	q.Set("track_name", title)
	if album != "" {
		q.Set("album_name", album)
	}
	if durationSec >= 1 && durationSec <= 3600 {
		q.Set("duration", strconv.Itoa(int(durationSec)))
	}
	decodeOneOrMany := func(filterSearch bool) func([]byte) (lrclibHit, bool) {
		return func(b []byte) (lrclibHit, bool) {
			var results []lrclibResult
			if t := bytes.TrimLeft(b, " \t\r\n"); len(t) > 0 && t[0] != '[' {
				var one lrclibResult
				if err := json.Unmarshal(b, &one); err != nil {
					return lrclibHit{}, false
				}
				results = []lrclibResult{one}
			} else if err := json.Unmarshal(b, &results); err != nil {
				return lrclibHit{}, false
			}
			if filterSearch {
				results = filterLRCLibSearch(results, artist, title, durationSec)
			}
			text, plain, file, synced, instr, link := lrclibBestWithPlain(results)
			return lrclibHit{Text: text, PlainText: plain, LyricFile: file, Synced: synced, Instrumental: instr, Link: link}, text != "" || plain != ""
		}
	}
	hit, err := getJSON(p.client, ctx, p.lrclib+"?"+q.Encode(), 1<<20, decodeOneOrMany(false))
	if err != nil {
		// Fall back to /api/search when /api/get returns 404 (e.g., deluxe/compilation album tag mismatch).
		if se, ok := err.(*statusError); ok && se.code == http.StatusNotFound && strings.HasSuffix(p.lrclib, "/api/get") {
			sq := url.Values{}
			sq.Set("artist_name", artist)
			sq.Set("track_name", title)
			searchURL := strings.TrimSuffix(p.lrclib, "/api/get") + "/api/search?" + sq.Encode()
			if shit, serr := getJSON(p.client, ctx, searchURL, 2<<20, decodeOneOrMany(true)); serr == nil && (shit.Text != "" || shit.PlainText != "") {
				hit = shit
				err = nil
			}
		}
	}
	if err != nil {
		p.log.Debug("lrclib fetch failed", "err", err, "artist", artist, "title", title)
		return "", "", "", false, false, "", "request failed (" + err.Error() + ")"
	}
	det := "no matching record"
	if hit.Text != "" || hit.PlainText != "" {
		det = "matched record"
		if hit.Instrumental {
			det += " (flagged instrumental)"
		}
	}
	return hit.Text, hit.PlainText, hit.LyricFile, hit.Synced, hit.Instrumental, hit.Link, det
}

type lrcredSearchHit struct {
	ISRC     string  `json:"isrc"`
	Title    string  `json:"title"`
	Artist   string  `json:"artist"`
	Duration float64 `json:"duration"`
}

func lrcredBest(hits []lrcredSearchHit, artist, title string, durationSec float64) string {
	want := strings.ToLower(strings.TrimSpace(title))
	best, bestRank := "", 0
	for _, h := range hits {
		if strings.ToLower(strings.TrimSpace(h.Title)) != want || h.ISRC == "" {
			continue
		}
		rank := 1
		if strings.EqualFold(strings.TrimSpace(h.Artist), strings.TrimSpace(artist)) {
			rank++
		}
		if durationSec >= 1 && h.Duration > 0 &&
			math.Abs(h.Duration-durationSec) <= 2 {
			rank++
		}
		if rank > bestRank {
			best, bestRank = h.ISRC, rank
		}
	}
	return best
}

type lrcredTrack struct {
	Title    string  `json:"title"`
	Artist   string  `json:"artist"`
	Duration float64 `json:"duration"`
	Sync     string  `json:"sync"`
	Page     string  `json:"page"`
	Files    struct {
		TTML       string `json:"ttml"`
		LRC        string `json:"lrc"`
		LyricsFile string `json:"lyricsfile"`
	} `json:"files"`
}

func validISRC(s string) string {
	s = strings.ToUpper(strings.TrimSpace(s))
	if len(s) != 12 && len(s) != 13 {
		return ""
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < 'A' || c > 'Z') && (c < '0' || c > '9') {
			return ""
		}
	}
	return s
}

func (p *lyricsProvider) lrcredRecord(ctx context.Context, isrc string) (lrcredTrack, string, error) {
	t, err := getJSON(p.client, ctx, p.lrared+"/s/"+isrc+".json", 1<<20,
		func(b []byte) (lrcredTrack, bool) {
			var t lrcredTrack
			if err := json.Unmarshal(b, &t); err != nil {
				return lrcredTrack{}, false
			}
			return t, t.Sync == "word" || t.Sync == "line"
		})
	if err != nil {
		if se, ok := err.(*statusError); ok && se.code == http.StatusNotFound {
			return lrcredTrack{}, "not found", err
		}
		return lrcredTrack{}, "request failed", err
	}
	if t.Sync != "word" && t.Sync != "line" {
		return lrcredTrack{}, "untimed (no timed record for this ISRC)", nil
	}
	if !lyricAllowByModelFrom(ctx) && p.lrcredByModel(ctx, isrc) {
		return lrcredTrack{}, "model-generated (byModel disabled)", nil
	}
	return t, "", nil
}

func (p *lyricsProvider) lrcredByModel(ctx context.Context, isrc string) bool {
	type song struct {
		ByModel *bool `json:"byModel"`
	}
	s, err := getJSON(p.client, ctx, p.lrared+"/s/"+isrc+".song.json", 1<<20,
		func(b []byte) (song, bool) {
			var d song
			if err := json.Unmarshal(b, &d); err != nil {
				return song{}, false
			}
			return d, true
		})
	if err != nil {
		return false
	}
	return s.ByModel != nil && *s.ByModel
}

func (p *lyricsProvider) fetchLRcRed(ctx context.Context, artist, title string, isrcs []string, durationSec float64) (string, string, string, bool, string, string) {
	track, ok := lrcredTrack{}, false
	seen := make(map[string]bool, len(isrcs))
	var notes []string
	detail := ""
	for _, raw := range isrcs {
		isrc := validISRC(raw)
		if isrc == "" || seen[isrc] {
			continue
		}
		seen[isrc] = true
		t, reason, err := p.lrcredRecord(ctx, isrc)
		if err != nil {
			p.log.Debug("lrc.red isrc failed", "err", err, "isrc", isrc)
			notes = append(notes, isrc+": "+reason)
			continue
		}
		if t.Sync != "word" && t.Sync != "line" {
			notes = append(notes, isrc+": "+reason)
			continue
		}
		if t.Duration > 0 && durationSec >= 1 &&
			math.Abs(t.Duration-durationSec) > 2 {
			p.log.Debug("lrc.red isrc duration mismatch", "isrc", isrc,
				"record", t.Duration, "track", durationSec)
			notes = append(notes, fmt.Sprintf("%s: duration mismatch (%.0fs vs %.0fs)", isrc, t.Duration, durationSec))
			continue
		}
		track, ok = t, true
		detail = "direct stored-ISRC match " + isrc + " (" + t.Sync + " sync)"
		break
	}
	if !ok {
		isrc, err := getJSON(p.client, ctx, p.lrared+"/search.json?q="+url.QueryEscape(strings.TrimSpace(artist+" "+title)), 1<<20,
			func(b []byte) (string, bool) {
				var s struct {
					Hits []lrcredSearchHit `json:"hits"`
				}
				if err := json.Unmarshal(b, &s); err != nil {
					return "", false
				}
				i := lrcredBest(s.Hits, artist, title, durationSec)
				return i, i != ""
			})
		if err != nil {
			p.log.Debug("lrc.red search failed", "err", err, "artist", artist, "title", title)
			return "", "", "", false, "", notesPrefix(notes) + "search failed (" + err.Error() + ")"
		}
		if isrc == "" {
			return "", "", "", false, "", notesPrefix(notes) + "no search match"
		}
		t, reason, err := p.lrcredRecord(ctx, isrc)
		if err != nil {
			p.log.Debug("lrc.red track failed", "err", err, "isrc", isrc)
			return "", "", "", false, "", notesPrefix(notes) + "search match " + isrc + ", record " + reason
		}
		if t.Sync != "word" && t.Sync != "line" {
			return "", "", "", false, "", notesPrefix(notes) + "search match " + isrc + ", but " + reason
		}
		track = t
		detail = "title+artist search match " + isrc + " (" + t.Sync + " sync)"
	}
	if track.Files.LRC == "" {
		return "", "", "", false, "", detail + "; record carried no LRC"
	}

	lrcURL := p.lrcredURL(track.Files.LRC)
	if lrcURL == "" {
		return "", "", "", false, "", detail + "; rejected non-same-origin LRC URL"
	}

	text, err := getJSON(p.client, ctx, lrcURL, 2<<20,
		func(b []byte) (string, bool) {
			t := strings.TrimSpace(stripLRCWordMarkers(string(b)))
			return t, t != "" && hasLRC(t)
		})
	if err != nil || text == "" {
		if err != nil {
			p.log.Debug("lrc.red lrc failed", "err", err, "lrc", track.Files.LRC)
		}
		return "", "", "", false, "", detail + "; LRC fetch failed"
	}

	file := ""
	if track.Sync == "word" && track.Files.LyricsFile != "" {
		if fileURL := p.lrcredURL(track.Files.LyricsFile); fileURL != "" {
			if y, yerr := getJSON(p.client, ctx, fileURL, 2<<20,
				func(b []byte) (string, bool) {
					t := strings.TrimSpace(string(b))
					return t, t != ""
				}); yerr == nil {
				file = y
			}
		}
	}
	ttml := ""
	if track.Files.TTML != "" {
		if ttmlURL := p.lrcredURL(track.Files.TTML); ttmlURL != "" {
			if x, terr := getJSON(p.client, ctx, ttmlURL, 2<<20,
				func(b []byte) (string, bool) {
					t := strings.TrimSpace(string(b))
					return t, t != ""
				}); terr == nil {
				ttml = x
			}
		}
	}
	return text, file, ttml, true, p.lrcredURL(track.Page), detail
}

func notesPrefix(notes []string) string {
	if len(notes) == 0 {
		return ""
	}
	return strings.Join(notes, "; ") + "; "
}

func (p *lyricsProvider) lrcredURL(u string) string {
	u = strings.TrimSpace(u)
	if u == "" {
		return ""
	}
	base, err := url.Parse(strings.TrimSpace(p.lrared))
	if err != nil || base == nil || (base.Scheme != "http" && base.Scheme != "https") || base.Host == "" {
		return ""
	}
	ref, err := url.Parse(u)
	if err != nil {
		return ""
	}
	resolved := base.ResolveReference(ref)
	if resolved.User != nil {
		return ""
	}
	if !strings.EqualFold(resolved.Scheme, base.Scheme) || !strings.EqualFold(resolved.Host, base.Host) {
		return ""
	}
	return resolved.String()
}

func getJSON[T any](client *http.Client, ctx context.Context, rawURL string, maxBytes int64,
	decode func([]byte) (T, bool)) (T, error) {

	var zero T
	ctx, cancel := context.WithTimeout(ctx, lyricsProviderTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return zero, err
	}
	req.Header.Set("User-Agent", providerUserAgent)
	resp, err := client.Do(req)
	if err != nil {
		return zero, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return zero, &statusError{code: resp.StatusCode}
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes))
	if err != nil {
		return zero, err
	}
	v, _ := decode(b)
	return v, nil
}

type statusError struct{ code int }

func (e *statusError) Error() string {
	return "provider status " + http.StatusText(e.code)
}
