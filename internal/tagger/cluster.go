package tagger

import (
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"go.senan.xyz/taglib"
	"golang.org/x/text/unicode/norm"
)

// readTagsFunc allows tests to override tag reading when needed while using
// taglib.ReadTags in production.
var readTagsFunc = taglib.ReadTags

// FileCluster represents a Picard-style logical grouping of audio files:
// either a multi-track album/release cluster or a single loose track.
type FileCluster struct {
	Files       []string
	IsSingleton bool
	Label       string
	Album       string
	Artist      string
	MBReleaseID string
}

type clusterFileMeta struct {
	origIdx     int
	path        string
	dir         string
	albumDir    string
	base        string
	mbAlbumID   string
	album       string
	normAlbum   string
	albumArtist string
	artist      string
	title       string
	normTitle   string
	compilation bool
	trackNum    int
	discNum     int
}

var (
	clusterLeadingTrackRe = regexp.MustCompile(`^\s*(?:\[(\d{1,3})\]|(\d{1,2})-(\d{1,3})|(\d{1,3}))\s*(?:[-–—._)\]]\s*|\s+)`)
	clusterBareNumFileRe  = regexp.MustCompile(`^(\d{1,3})$`)
	clusterDiscFolderRe   = regexp.MustCompile(`(?i)^(?:cd|disc|disk)[\s._-]*(\d{1,2})(?:$|[\s._\-–—(\[\]:].*)$`)
	clusterFeatRe         = regexp.MustCompile(`(?i)\s*(?:[\(\[]\s*)?(?:feat\.?|ft\.?|featuring|with\s+|×)\s*.*$`)
	clusterDashSplitRe    = regexp.MustCompile(`\s+[-–—]\s+`)
	clusterCJKSlashRe     = regexp.MustCompile(`\s*[⧸／｜]\s*|\s+[|/]\s+`)
)

var genericAlbumNames = map[string]bool{
	"":              true,
	"unknown":       true,
	"unknown album": true,
	"[unknown]":     true,
	"single":        true,
	"singles":       true,
	"none":          true,
	"n/a":           true,
}

var variousArtistNames = map[string]bool{
	// English
	"various artists":    true,
	"various artist":     true,
	"various":            true,
	"various performers": true,
	"va":                 true,
	"v.a.":               true,
	"v.a":                true,
	"v/a":                true,
	"compilation":        true,
	// German
	"verschiedene interpreten": true,
	"verschiedene kunstler":    true,
	"verschiedene künstler":    true,
	"diverse":                  true,
	"diverse interpreten":      true,
	// French
	"artistes varies":   true,
	"artistes variés":   true,
	"artistes divers":   true,
	"multi-interpretes": true,
	"multi-interprètes": true,
	"multi-artistes":    true,
	// Spanish / Portuguese
	"varios artistas":    true,
	"vários artistas":    true,
	"artistas varios":    true,
	"artistas vários":    true,
	"interpretes varios": true,
	"intérpretes varios": true,
	"varios interpretes": true,
	"varios intérpretes": true,
	"vários intérpretes": true,
	// Italian
	"artisti vari": true,
	"autori vari":  true,
	"vari":         true,
	// Dutch
	"diverse artiesten":       true,
	"verschillende artiesten": true,
	// Polish
	"rozni wykonawcy": true,
	"różni wykonawcy": true,
	// Russian
	"разные исполнители": true,
	"сборник":            true,
	// Nordic
	"blandade artister":    true,
	"diverse kunstnere":    true,
	"forskellige kunstnere": true,
	"eri esittajia":        true,
	"eri esittäjiä":        true,
	// Czech / Slovak
	"ruzni interpreti": true,
	"různí interpreti": true,
	// Turkish
	"cesitli sanatcilar": true,
	"çeşitli sanatçılar": true,
	// Japanese
	"オムニバス":           true,
	"ヴァリアス・アーティスト":    true,
	"ヴァリアス・アーティスツ":    true,
	"様々なアーティスト":       true,
	// Chinese
	"群星":   true,
	"群星合唱": true,
	"合辑":   true,
	"合輯":   true,
	"羣星":   true,
	// Korean
	"여러 아티스트": true,
	"옴니버스":    true,
	"각종 아티스트": true,
}

var genericUploadDirNames = map[string]bool{
	"uploads":   true,
	"upload":    true,
	"incoming":  true,
	"downloads": true,
	"download":  true,
	"music":     true,
	"audio":     true,
	"singles":   true,
	"loose":     true,
	"misc":      true,
	"unsorted":  true,
	"inbox":     true,
	"tmp":       true,
	"temp":      true,
	"library":   true,
	"root":      true,
}

// ClusterFiles groups audio files into Picard-style album and singleton clusters
// using embedded metadata tags (when present) plus directory and filename heuristics.
func ClusterFiles(files []string) []FileCluster {
	return ClusterFilesWithRoot("", files)
}

// ClusterFilesWithRoot groups audio files into Picard-style album and singleton clusters,
// using rootDir to distinguish loose files placed in the upload/library root from files
// placed in dedicated album subdirectories.
func ClusterFilesWithRoot(rootDir string, files []string) []FileCluster {
	if len(files) == 0 {
		return nil
	}

	cleanRoot := ""
	if strings.TrimSpace(rootDir) != "" {
		cleanRoot = filepath.Clean(rootDir)
	}

	metas := make([]*clusterFileMeta, 0, len(files))
	seenPath := make(map[string]bool, len(files))
	for _, p := range files {
		if strings.TrimSpace(p) == "" {
			continue
		}
		if seenPath[p] {
			continue
		}
		seenPath[p] = true
		metas = append(metas, inspectClusterFile(len(metas), p))
	}
	if len(metas) == 0 {
		return nil
	}
	if len(metas) == 1 {
		return []FileCluster{buildFileCluster(metas, true)}
	}

	type grouped struct {
		firstIdx int
		cluster  FileCluster
	}
	var results []grouped
	emit := func(group []*clusterFileMeta, forceSingleton bool) {
		if len(group) == 0 {
			return
		}
		if forceSingleton || len(group) == 1 {
			for _, m := range group {
				results = append(results, grouped{
					firstIdx: m.origIdx,
					cluster:  buildFileCluster([]*clusterFileMeta{m}, true),
				})
			}
			return
		}
		minIdx := group[0].origIdx
		for _, m := range group[1:] {
			if m.origIdx < minIdx {
				minIdx = m.origIdx
			}
		}
		results = append(results, grouped{
			firstIdx: minIdx,
			cluster:  buildFileCluster(group, false),
		})
	}

	// Pass 1: Group files sharing a non-empty MusicBrainz Release ID.
	mbBuckets := make(map[string][]*clusterFileMeta)
	var mbOrder []string
	var withoutMB []*clusterFileMeta
	for _, m := range metas {
		if m.mbAlbumID != "" {
			key := strings.ToLower(m.mbAlbumID)
			if _, ok := mbBuckets[key]; !ok {
				mbOrder = append(mbOrder, key)
			}
			mbBuckets[key] = append(mbBuckets[key], m)
		} else {
			withoutMB = append(withoutMB, m)
		}
	}
	for _, key := range mbOrder {
		emit(mbBuckets[key], false)
	}

	// Pass 2: Group remaining files that have a non-empty normalized album tag.
	albumBuckets := make(map[string][]*clusterFileMeta)
	var albumOrder []string
	var untaggedAlbum []*clusterFileMeta
	for _, m := range withoutMB {
		if m.normAlbum != "" {
			if _, ok := albumBuckets[m.normAlbum]; !ok {
				albumOrder = append(albumOrder, m.normAlbum)
			}
			albumBuckets[m.normAlbum] = append(albumBuckets[m.normAlbum], m)
		} else {
			untaggedAlbum = append(untaggedAlbum, m)
		}
	}

	for _, normAlb := range albumOrder {
		bucket := albumBuckets[normAlb]
		if len(bucket) == 1 {
			emit(bucket, true)
			continue
		}

		// Sub-group within the same normalized album.
		subGroups := make(map[string][]*clusterFileMeta)
		var subOrder []string
		addSub := func(key string, m *clusterFileMeta) {
			if _, ok := subGroups[key]; !ok {
				subOrder = append(subOrder, key)
			}
			subGroups[key] = append(subGroups[key], m)
		}

		for _, m := range bucket {
			isVA := m.compilation || isVariousArtistsName(m.albumArtist) || isVariousArtistsName(m.artist)
			if isVA {
				addSub("__va__", m)
				continue
			}
			effArtist := effectiveClusterArtist(m)
			if effArtist != "" {
				addSub("art:"+effArtist, m)
			} else {
				addSub("empty:"+m.albumDir, m)
			}
		}

		// Merge sub-groups that reside in the same dedicated album-named subdirectory
		// (e.g. a compilation/soundtrack placed in a folder matching the album name),
		// unless every file is a loose single with title == album from different artists.
		dirMerge := make(map[string][]*clusterFileMeta)
		var dirOrder []string
		var unmergedKeys []string
		for _, k := range subOrder {
			grp := subGroups[k]
			// Check if all files in this sub-group share an album-named subdir.
			commonDir := grp[0].albumDir
			sameDir := true
			for _, m := range grp[1:] {
				if m.albumDir != commonDir {
					sameDir = false
					break
				}
			}
			if sameDir && isAlbumNamedSubdir(cleanRoot, commonDir, normAlb) {
				if _, ok := dirMerge[commonDir]; !ok {
					dirOrder = append(dirOrder, commonDir)
				}
				dirMerge[commonDir] = append(dirMerge[commonDir], grp...)
			} else {
				unmergedKeys = append(unmergedKeys, k)
			}
		}

		for _, dir := range dirOrder {
			merged := dirMerge[dir]
			if len(merged) > 1 && areDistinctSelfTitledSingles(merged) {
				// Loose singles where each track has title == album and a different artist.
				emit(merged, true)
				continue
			}
			emit(merged, false)
		}
		for _, k := range unmergedKeys {
			grp := subGroups[k]
			if len(grp) > 1 && strings.HasPrefix(k, "empty:") {
				// Files with same album tag and no artist tag: only cluster if in a dedicated subdir
				// or clearly sharing sequential track numbers.
				if isRootOrGenericDir(cleanRoot, grp[0].albumDir) && !hasSequentialTracks(grp) {
					emit(grp, true)
					continue
				}
			}
			emit(grp, false)
		}
	}

	// Pass 3: Files with empty album tags.
	// NEVER lump loose untagged files unless they reside in a dedicated non-root
	// subdirectory AND have clear sequential track numbering without conflicting artists.
	dirBuckets := make(map[string][]*clusterFileMeta)
	var dirOrder []string
	for _, m := range untaggedAlbum {
		if _, ok := dirBuckets[m.albumDir]; !ok {
			dirOrder = append(dirOrder, m.albumDir)
		}
		dirBuckets[m.albumDir] = append(dirBuckets[m.albumDir], m)
	}
	for _, dir := range dirOrder {
		bucket := dirBuckets[dir]
		if len(bucket) == 1 || isRootOrGenericDir(cleanRoot, dir) {
			emit(bucket, true)
			continue
		}
		if hasSequentialTracks(bucket) && !hasConflictingArtists(bucket, dir) {
			emit(bucket, false)
		} else {
			emit(bucket, true)
		}
	}

	sort.Slice(results, func(i, j int) bool {
		return results[i].firstIdx < results[j].firstIdx
	})
	out := make([]FileCluster, len(results))
	for i, r := range results {
		out[i] = r.cluster
	}
	return out
}

func inspectClusterFile(origIdx int, path string) *clusterFileMeta {
	dir := filepath.Clean(filepath.Dir(path))
	albumDir := dir
	folderDiscNum := 0
	if d, ok := parseClusterDiscFolder(filepath.Base(dir)); ok {
		albumDir = filepath.Dir(dir)
		folderDiscNum = d
	}
	base := filepath.Base(path)

	m := &clusterFileMeta{
		origIdx:  origIdx,
		path:     path,
		dir:      dir,
		albumDir: albumDir,
		base:     base,
		discNum:  1,
	}

	hasTagDisc := false
	tags, err := readTagsFunc(path)
	if err == nil && len(tags) > 0 {
		m.mbAlbumID = firstClusterTag(tags, "MUSICBRAINZ_ALBUMID", "MUSICBRAINZ ALBUM ID", "MB_ALBUMID")
		m.album = firstClusterTag(tags, "ALBUM")
		m.albumArtist = firstClusterTag(tags, "ALBUMARTIST", "ALBUM ARTIST")
		m.artist = firstClusterTag(tags, "ARTIST")
		m.title = firstClusterTag(tags, "TITLE")
		comp := strings.ToLower(firstClusterTag(tags, "COMPILATION"))
		m.compilation = comp == "1" || comp == "true" || comp == "yes"
		m.trackNum = parseClusterTrackNum(firstClusterTag(tags, "TRACKNUMBER", "TRACK"))
		if d := parseClusterTrackNum(firstClusterTag(tags, "DISCNUMBER", "DISC")); d > 0 {
			m.discNum = d
			hasTagDisc = true
		}
	}

	if !hasTagDisc && folderDiscNum > 0 {
		m.discNum = folderDiscNum
	}

	normAlb := normClusterKey(m.album)
	if !genericAlbumNames[normAlb] {
		m.normAlbum = normAlb
	}
	m.normTitle = normClusterKey(m.title)

	// If no track number tag, check filename for leading track number.
	if m.trackNum == 0 {
		disc, trk := parseFilenameTrackNumber(base)
		if trk > 0 {
			m.trackNum = trk
			if !hasTagDisc && disc > 0 {
				m.discNum = disc
			}
		}
	}

	return m
}

func buildFileCluster(group []*clusterFileMeta, isSingleton bool) FileCluster {
	sorted := append([]*clusterFileMeta(nil), group...)
	if !isSingleton && len(sorted) > 1 {
		sort.SliceStable(sorted, func(i, j int) bool {
			if sorted[i].discNum != sorted[j].discNum {
				return sorted[i].discNum < sorted[j].discNum
			}
			if sorted[i].trackNum != sorted[j].trackNum {
				if sorted[i].trackNum == 0 {
					return false
				}
				if sorted[j].trackNum == 0 {
					return true
				}
				return sorted[i].trackNum < sorted[j].trackNum
			}
			return sorted[i].path < sorted[j].path
		})
	}

	files := make([]string, len(sorted))
	var album, artist, mbReleaseID string
	for i, m := range sorted {
		files[i] = m.path
		if album == "" && m.normAlbum != "" {
			album = m.album
		}
		if mbReleaseID == "" && m.mbAlbumID != "" {
			mbReleaseID = m.mbAlbumID
		}
		if artist == "" {
			if m.albumArtist != "" {
				artist = m.albumArtist
			} else if m.artist != "" {
				artist = m.artist
			}
		}
	}

	label := ""
	if isSingleton {
		m := sorted[0]
		if m.artist != "" && m.title != "" {
			label = m.artist + " - " + m.title
		} else if m.title != "" {
			label = m.title
		} else {
			label = strings.TrimSuffix(m.base, filepath.Ext(m.base))
		}
	} else {
		if artist != "" && album != "" {
			label = artist + " - " + album
		} else if album != "" {
			label = album
		} else {
			label = filepath.Base(sorted[0].albumDir)
		}
	}

	return FileCluster{
		Files:       files,
		IsSingleton: isSingleton,
		Label:       label,
		Album:       album,
		Artist:      artist,
		MBReleaseID: mbReleaseID,
	}
}

func firstClusterTag(tags map[string][]string, keys ...string) string {
	for _, k := range keys {
		if vals, ok := tags[k]; ok {
			for _, v := range vals {
				if s := strings.TrimSpace(v); s != "" {
					return s
				}
			}
		}
	}
	for tk, vals := range tags {
		for _, k := range keys {
			if strings.EqualFold(tk, k) {
				for _, v := range vals {
					if s := strings.TrimSpace(v); s != "" {
						return s
					}
				}
			}
		}
	}
	return ""
}

func normClusterKey(s string) string {
	s = norm.NFKC.String(s)
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" {
		return ""
	}
	return strings.Join(strings.Fields(s), " ")
}

func effectiveClusterArtist(m *clusterFileMeta) string {
	raw := m.albumArtist
	if raw == "" {
		raw = m.artist
	}
	return normPrimaryArtist(raw)
}

func normPrimaryArtist(raw string) string {
	s := norm.NFKC.String(strings.TrimSpace(raw))
	if s == "" {
		return ""
	}
	if idx := strings.Index(s, ";"); idx > 0 {
		s = s[:idx]
	}
	s = clusterFeatRe.ReplaceAllString(s, "")
	return normClusterKey(s)
}

func isVariousArtistsName(s string) bool {
	return variousArtistNames[normClusterKey(s)]
}

func parseClusterDiscFolder(base string) (int, bool) {
	b := strings.TrimSpace(base)
	if b == "" {
		return 0, false
	}
	m := clusterDiscFolderRe.FindStringSubmatch(b)
	if m == nil {
		return 0, false
	}
	n, err := strconv.Atoi(m[1])
	if err != nil || n <= 0 {
		return 0, false
	}
	return n, true
}

func isClusterDiscFolder(base string) bool {
	_, ok := parseClusterDiscFolder(base)
	return ok
}

func isRootOrGenericDir(cleanRoot, dir string) bool {
	cleanDir := filepath.Clean(dir)
	if cleanDir == "." || cleanDir == string(filepath.Separator) {
		return true
	}
	if cleanRoot != "" && cleanDir == cleanRoot {
		return true
	}
	base := normClusterKey(filepath.Base(cleanDir))
	return genericUploadDirNames[base]
}

func isAlbumNamedSubdir(cleanRoot, albumDir, normAlbum string) bool {
	if normAlbum == "" || isRootOrGenericDir(cleanRoot, albumDir) {
		return false
	}
	normDir := normClusterKey(filepath.Base(albumDir))
	if normDir == "" {
		return false
	}
	if normDir == normAlbum {
		return true
	}
	if len(normAlbum) >= 3 && strings.Contains(normDir, normAlbum) {
		return true
	}
	if len(normDir) >= 3 && strings.Contains(normAlbum, normDir) {
		return true
	}
	return false
}

func areDistinctSelfTitledSingles(group []*clusterFileMeta) bool {
	if len(group) < 2 {
		return false
	}
	artists := make(map[string]bool)
	for _, m := range group {
		if m.normTitle == "" || m.normAlbum == "" || m.normTitle != m.normAlbum {
			return false
		}
		a := effectiveClusterArtist(m)
		if a != "" {
			artists[a] = true
		}
	}
	return len(artists) > 1
}

func parseClusterTrackNum(raw string) int {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0
	}
	if idx := strings.Index(raw, "/"); idx >= 0 {
		raw = raw[:idx]
	}
	n, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || n < 0 {
		return 0
	}
	return n
}

func parseFilenameTrackNumber(base string) (disc int, track int) {
	stem := strings.TrimSuffix(base, filepath.Ext(base))
	stem = strings.TrimSpace(stem)
	if stem == "" {
		return 0, 0
	}
	if m := clusterBareNumFileRe.FindStringSubmatch(stem); m != nil {
		n, _ := strconv.Atoi(m[1])
		return 0, n
	}
	if m := clusterLeadingTrackRe.FindStringSubmatch(stem); m != nil {
		switch {
		case m[1] != "":
			n, _ := strconv.Atoi(m[1])
			return 0, n
		case m[2] != "" && m[3] != "":
			d, _ := strconv.Atoi(m[2])
			t, _ := strconv.Atoi(m[3])
			return d, t
		case m[4] != "":
			n, _ := strconv.Atoi(m[4])
			return 0, n
		}
	}
	return 0, 0
}

func hasSequentialTracks(group []*clusterFileMeta) bool {
	if len(group) < 2 {
		return false
	}
	byDisc := make(map[int][]int)
	seen := make(map[[2]int]bool)
	for _, m := range group {
		if m.trackNum <= 0 {
			return false
		}
		key := [2]int{m.discNum, m.trackNum}
		if seen[key] {
			return false
		}
		seen[key] = true
		byDisc[m.discNum] = append(byDisc[m.discNum], m.trackNum)
	}
	for _, nums := range byDisc {
		sort.Ints(nums)
		minN := nums[0]
		maxN := nums[len(nums)-1]
		if minN > 2 {
			return false
		}
		if maxN-minN > len(nums)+2 {
			return false
		}
	}
	return true
}

func hasConflictingArtists(group []*clusterFileMeta, albumDir string) bool {
	dirName := normClusterKey(filepath.Base(albumDir))
	if strings.Contains(dirName, "various") || strings.Contains(dirName, "soundtrack") ||
		strings.Contains(dirName, "compilation") || strings.Contains(dirName, " ost") ||
		strings.HasPrefix(dirName, "ost ") || dirName == "ost" {
		return false
	}

	artists := make(map[string]bool)
	for _, m := range group {
		if a := effectiveClusterArtist(m); a != "" {
			artists[a] = true
			continue
		}
		if a := extractFilenameArtistHint(m.base); a != "" {
			artists[a] = true
		}
	}
	return len(artists) > 1
}

// extractFilenameArtistHint extracts a normalized artist hint from a filename
// only when the filename clearly encodes an artist alongside a track title
// (e.g., "01 - Artist - Title.flac", "Artist - Title.flac", or "Title ⧸ Artist.flac").
// A simple "01 - Title.flac" returns "" (no artist prefix).
func extractFilenameArtistHint(base string) string {
	stem := strings.TrimSuffix(base, filepath.Ext(base))
	stem = strings.TrimSpace(stem)
	if stem == "" {
		return ""
	}
	hadLeadingTrack := false
	if loc := clusterLeadingTrackRe.FindStringIndex(stem); loc != nil {
		hadLeadingTrack = true
		stem = strings.TrimSpace(stem[loc[1]:])
	}
	if stem == "" {
		return ""
	}
	if parts := clusterCJKSlashRe.Split(stem, 2); len(parts) == 2 {
		return normPrimaryArtist(parts[1])
	}
	if parts := clusterDashSplitRe.Split(stem, -1); len(parts) >= 2 {
		// When there was NO leading track number ("Artist - Title"), parts[0] is Artist.
		// When there WAS a leading track number ("01 - Artist - Title"), parts[0] is Artist.
		// Note: for "01 - Title", clusterLeadingTrackRe already stripped "01 - ", leaving
		// only 1 part ("Title"), so len(parts) < 2 and we return "".
		_ = hadLeadingTrack
		return normPrimaryArtist(parts[0])
	}
	return ""
}
