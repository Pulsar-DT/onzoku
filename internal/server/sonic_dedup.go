package server

import (
	"math"
	"math/rand/v2"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/pulsar-dt/onzoku/internal/db"
	"github.com/pulsar-dt/onzoku/internal/sonic"
)

const (
	recentRadioTTL     = 30 * time.Minute
	recentRadioCap     = 120
	recentRadioPenalty = 0.12

	acousticDedupCosThreshold  = 0.985
	acousticDedupMaxDurDiffSec = 10.0
	acousticDedupMinDims       = 16
)

var (
	reParens   = regexp.MustCompile(`\(([^()]*)\)`)
	reBrackets = regexp.MustCompile(`\[([^\[\]]*)\]`)

	// Genuine musical variants that MUST be preserved so live/acoustic/remix/etc.
	// recordings are not falsely collapsed with studio originals.
	reMusicalVariant = regexp.MustCompile(
		`(?i)\b(?:live|acoustic|remix|re-?mix|instrumental|karaoke|demo|cover|sped\s+up|slowed|nightcore|dub|vip|orchestral|unplugged|piano)\b`,
	)

	// Edition/release/featured metadata inside parentheses or after a dash separator.
	reEditionNoise = regexp.MustCompile(
		`(?i)(?:\b(?:remaster(?:ed)?|single\s+version|album\s+version|radio\s+edit|deluxe(?:\s+edition)?|bonus(?:\s+track)?|explicit|clean|mono|stereo|feat\.?|ft\.?|featuring|with\s+\S|anniversary|expanded|special\s+edition|collector'?s|super\s+deluxe|reissue|original\s+(?:mix|version)|digital\s+remaster|version|edition|mix|master)\b|^\s*(?:19|20)\d{2}\s*$)`,
	)

	// Featured/collaborator artist splitters (only split when there is a non-empty primary prefix).
	reArtistFeatParen = regexp.MustCompile(`(?i)\s*[\(\[]\s*(?:feat\.?|ft\.?|featuring|with)\b[^\)\]]*[\)\]]`)
	reArtistSplitter  = regexp.MustCompile(`(?i)(?:\s+(?:feat\.?|ft\.?|featuring|with|x)\s+|\s*&\s*|\s*,\s*)`)
)

func normalizeAlphaNumSpace(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	lastSpace := true
	for _, r := range strings.ToLower(s) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
			lastSpace = false
		} else if !lastSpace {
			b.WriteByte(' ')
			lastSpace = true
		}
	}
	return strings.TrimSpace(b.String())
}

// canonicalTrackTitle normalizes a track title for cross-release deduplication.
// It strips edition/release parenthetical/bracket/dash suffixes (e.g. "(Remastered 2023)",
// "(Single Version)", "(Deluxe Edition)", "(Bonus Track)", "(Explicit)", "(feat. ...)", "[...]")
// while preserving genuine musical variants (live, acoustic, remix, instrumental, karaoke,
// demo, cover, sped up, slowed, nightcore, dub, vip, orchestral, unplugged, piano).
func canonicalTrackTitle(title string) string {
	raw := strings.TrimSpace(title)
	if raw == "" {
		return ""
	}

	s := raw

	// Strip non-variant bracketed segments [...].
	for {
		next := reBrackets.ReplaceAllStringFunc(s, func(m string) string {
			inner := strings.TrimSpace(m[1 : len(m)-1])
			if reMusicalVariant.MatchString(inner) {
				return " " + inner + " "
			}
			return " "
		})
		if next == s {
			break
		}
		s = next
	}

	// Strip edition/release/feat parenthetical segments (...), preserving musical variants.
	for {
		next := reParens.ReplaceAllStringFunc(s, func(m string) string {
			inner := strings.TrimSpace(m[1 : len(m)-1])
			if reMusicalVariant.MatchString(inner) {
				return " " + inner + " "
			}
			if reEditionNoise.MatchString(inner) {
				return " "
			}
			return " " + inner + " "
		})
		if next == s {
			break
		}
		s = next
	}

	// Strip trailing " - <edition noise>" suffixes (common in streaming/MB tags),
	// e.g. "Song Name - Remastered 2011" or "Song Name - Single Version",
	// while keeping "Song Name - Live" or "Song Name - Acoustic".
	for {
		idx := strings.LastIndex(s, " - ")
		if idx <= 0 {
			break
		}
		suffix := strings.TrimSpace(s[idx+3:])
		if suffix == "" || reMusicalVariant.MatchString(suffix) || !reEditionNoise.MatchString(suffix) {
			break
		}
		s = strings.TrimSpace(s[:idx])
	}

	norm := normalizeAlphaNumSpace(s)
	if norm == "" {
		return normalizeAlphaNumSpace(raw)
	}
	return norm
}

// canonicalPrimaryArtist normalizes an artist string to its primary artist name
// by stripping featured/collaborator suffixes (feat., ft., featuring, with, &, ,, x)
// and lowercasing.
func canonicalPrimaryArtist(artist string) string {
	raw := strings.TrimSpace(artist)
	if raw == "" {
		return ""
	}
	s := reArtistFeatParen.ReplaceAllString(raw, "")
	if loc := reArtistSplitter.FindStringIndex(s); loc != nil && loc[0] > 0 {
		s = s[:loc[0]]
	}
	norm := normalizeAlphaNumSpace(s)
	if norm == "" {
		return normalizeAlphaNumSpace(raw)
	}
	return norm
}

func normalizeDedupISRC(isrc string) string {
	var b strings.Builder
	b.Grow(len(isrc))
	for _, r := range strings.ToUpper(strings.TrimSpace(isrc)) {
		if (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func dedupDurationsCompatible(durA, durB float64) bool {
	if durA <= 0 || durB <= 0 {
		return true
	}
	maxD := math.Max(durA, durB)
	tol := math.Max(12.0, 0.10*maxD)
	return math.Abs(durA-durB) <= tol
}

type dedupVecEntry struct {
	primaryArtist string
	baseTitle     string
	duration      float64
	vec           []float32
}

// recordingDedupTracker detects and filters cross-release duplicate recordings
// (e.g. Album vs Single vs EP vs Deluxe vs Remaster copies of the same recording)
// using MediaFileID, MusicBrainzRecordingID, ISRC, canonical (primaryArtist, baseTitle)
// + duration bucket, and acoustic near-identity.
type recordingDedupTracker struct {
	seenIDs   map[string]struct{}
	seenMBIDs map[string]struct{}
	seenISRCs map[string]struct{}
	seenMeta  map[string][]float64
	seenVecs  []dedupVecEntry
}

func newRecordingDedupTracker() *recordingDedupTracker {
	return &recordingDedupTracker{
		seenIDs:   make(map[string]struct{}),
		seenMBIDs: make(map[string]struct{}),
		seenISRCs: make(map[string]struct{}),
		seenMeta:  make(map[string][]float64),
	}
}

func (d *recordingDedupTracker) addID(id string) {
	if d == nil || id == "" {
		return
	}
	d.seenIDs[id] = struct{}{}
}

func (d *recordingDedupTracker) isDuplicate(t *db.TrackModel, vec []float32) bool {
	if d == nil || t == nil {
		return false
	}
	if t.ID != "" {
		if _, ok := d.seenIDs[t.ID]; ok {
			return true
		}
	}
	if mbid := strings.ToLower(strings.TrimSpace(t.MusicBrainzRecordingID)); mbid != "" {
		if _, ok := d.seenMBIDs[mbid]; ok {
			return true
		}
	}
	for _, rawISRC := range t.ISRCJSON {
		if code := normalizeDedupISRC(rawISRC); code != "" {
			if _, ok := d.seenISRCs[code]; ok {
				return true
			}
		}
	}

	pa := canonicalPrimaryArtist(t.Artist)
	bt := canonicalTrackTitle(t.Title)
	if pa != "" && bt != "" {
		key := pa + "\x00" + bt
		for _, prevDur := range d.seenMeta[key] {
			if dedupDurationsCompatible(t.Duration, prevDur) {
				return true
			}
		}
	}

	if len(vec) >= acousticDedupMinDims && len(d.seenVecs) > 0 {
		for _, prev := range d.seenVecs {
			if len(prev.vec) != len(vec) {
				continue
			}
			sameArtist := pa != "" && prev.primaryArtist != "" && pa == prev.primaryArtist
			sameTitle := bt != "" && prev.baseTitle != "" && bt == prev.baseTitle
			if !sameArtist && !sameTitle {
				continue
			}
			if t.Duration > 0 && prev.duration > 0 && math.Abs(t.Duration-prev.duration) > acousticDedupMaxDurDiffSec {
				continue
			}
			if sonic.CosineSimilarity(vec, prev.vec) >= acousticDedupCosThreshold {
				return true
			}
		}
	}

	return false
}

func (d *recordingDedupTracker) add(t *db.TrackModel, vec []float32) {
	if d == nil || t == nil {
		return
	}
	if t.ID != "" {
		d.seenIDs[t.ID] = struct{}{}
	}
	if mbid := strings.ToLower(strings.TrimSpace(t.MusicBrainzRecordingID)); mbid != "" {
		d.seenMBIDs[mbid] = struct{}{}
	}
	for _, rawISRC := range t.ISRCJSON {
		if code := normalizeDedupISRC(rawISRC); code != "" {
			d.seenISRCs[code] = struct{}{}
		}
	}
	pa := canonicalPrimaryArtist(t.Artist)
	bt := canonicalTrackTitle(t.Title)
	if pa != "" && bt != "" {
		key := pa + "\x00" + bt
		d.seenMeta[key] = append(d.seenMeta[key], t.Duration)
	}
	if len(vec) >= acousticDedupMinDims {
		d.seenVecs = append(d.seenVecs, dedupVecEntry{
			primaryArtist: pa,
			baseTitle:     bt,
			duration:      t.Duration,
			vec:           vec,
		})
	}
}

// allowAndAdd returns true and records t if it is not a duplicate of any tracked
// recording; otherwise it returns false without modifying the tracker.
func (d *recordingDedupTracker) allowAndAdd(t *db.TrackModel, vec []float32) bool {
	if d.isDuplicate(t, vec) {
		return false
	}
	d.add(t, vec)
	return true
}

// --- Fresh RNG helpers ---

var freshRandCounter atomic.Uint64

func freshSeedInt64() int64 {
	c := freshRandCounter.Add(1)
	s := uint64(time.Now().UnixNano()) ^ (c * 0x9e3779b97f4a7c15) ^ rand.Uint64()
	if int64(s) == 0 {
		return 1
	}
	return int64(s)
}

func newFreshRand() *rand.Rand {
	s1 := uint64(freshSeedInt64())
	s2 := rand.Uint64() ^ (s1 * 0xbf58476d1ce4e5b9)
	return rand.New(rand.NewPCG(s1, s2))
}

func newSeededRand(seed int64) *rand.Rand {
	s := uint64(seed)
	return rand.New(rand.NewPCG(s, s^0x9e3779b97f4a7c15))
}

// --- Thread-safe per-user recently-served radio ring buffer ---

type recentRadioKey struct {
	srv    *Server
	userID string
}

type recentRadioEntry struct {
	id string
	at time.Time
}

type recentRadioRing struct {
	entries []recentRadioEntry
}

type recentRadioStore struct {
	mu    sync.Mutex
	rings map[recentRadioKey]*recentRadioRing
	nowFn func() time.Time
}

var globalRecentRadio = &recentRadioStore{
	rings: make(map[recentRadioKey]*recentRadioRing),
	nowFn: time.Now,
}

func (rs *recentRadioStore) now() time.Time {
	if rs.nowFn != nil {
		return rs.nowFn()
	}
	return time.Now()
}

func (rs *recentRadioStore) pruneLocked(ring *recentRadioRing, cutoff time.Time) {
	if ring == nil || len(ring.entries) == 0 {
		return
	}
	dst := ring.entries[:0]
	for _, e := range ring.entries {
		if !e.at.Before(cutoff) {
			dst = append(dst, e)
		}
	}
	ring.entries = dst
}

func (rs *recentRadioStore) penaltyMap(srv *Server, userID string) map[string]float64 {
	if srv == nil || userID == "" {
		return nil
	}
	now := rs.now()
	cutoff := now.Add(-recentRadioTTL)

	rs.mu.Lock()
	defer rs.mu.Unlock()

	key := recentRadioKey{srv: srv, userID: userID}
	ring := rs.rings[key]
	if ring == nil {
		return nil
	}
	rs.pruneLocked(ring, cutoff)
	if len(ring.entries) == 0 {
		delete(rs.rings, key)
		return nil
	}
	out := make(map[string]float64, len(ring.entries))
	for _, e := range ring.entries {
		out[e.id] = recentRadioPenalty
	}
	return out
}

func (rs *recentRadioStore) record(srv *Server, userID string, trackIDs []string) {
	if srv == nil || userID == "" || len(trackIDs) == 0 {
		return
	}
	now := rs.now()
	cutoff := now.Add(-recentRadioTTL)

	rs.mu.Lock()
	defer rs.mu.Unlock()

	key := recentRadioKey{srv: srv, userID: userID}
	ring := rs.rings[key]
	if ring == nil {
		ring = &recentRadioRing{}
		rs.rings[key] = ring
	}
	rs.pruneLocked(ring, cutoff)

	// Refresh timestamps for any re-served IDs and append new entries.
	incoming := make(map[string]struct{}, len(trackIDs))
	for _, id := range trackIDs {
		if id != "" {
			incoming[id] = struct{}{}
		}
	}
	if len(incoming) == 0 {
		return
	}
	kept := ring.entries[:0]
	for _, e := range ring.entries {
		if _, dup := incoming[e.id]; !dup {
			kept = append(kept, e)
		}
	}
	ring.entries = kept

	seenAdded := make(map[string]struct{}, len(trackIDs))
	for _, id := range trackIDs {
		if id == "" {
			continue
		}
		if _, dup := seenAdded[id]; dup {
			continue
		}
		seenAdded[id] = struct{}{}
		ring.entries = append(ring.entries, recentRadioEntry{id: id, at: now})
	}

	if len(ring.entries) > recentRadioCap {
		ring.entries = append([]recentRadioEntry(nil), ring.entries[len(ring.entries)-recentRadioCap:]...)
	}
}

func (s *Server) recentRadioPenaltyMap(userID string) map[string]float64 {
	return globalRecentRadio.penaltyMap(s, userID)
}

func (s *Server) recordRecentRadio(userID string, trackIDs []string) {
	globalRecentRadio.record(s, userID, trackIDs)
}
