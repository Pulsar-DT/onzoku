package scanner

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"go.senan.xyz/taglib"

	"github.com/pulsar-dt/onzoku/internal/db"
	"github.com/pulsar-dt/onzoku/internal/types"
)

var audioExts = map[string]bool{
	"flac": true, "mp3": true, "ogg": true, "opus": true,
	"m4a": true, "m4b": true, "aac": true, "wav": true, "aiff": true,
	"ape": true, "wv": true, "dsf": true, "webm": true,
}

var artExts = map[string]bool{
	"jpg": true, "jpeg": true, "png": true, "gif": true,
	"bmp": true, "webp": true,
}

func Classify(ext string) string {
	switch ext {
	case "lrc":
		return "lrc"
	case "m3u", "m3u8":
		return "playlist"
	case "cue":
		return "cue"
	default:
		if audioExts[ext] {
			return "audio"
		}
		if artExts[ext] {
			return "art"
		}
		return "other"
	}
}

// IsAudioExt reports whether the extension (lowercase, without dot) is in the scanner audio whitelist.
func IsAudioExt(ext string) bool { return audioExts[strings.ToLower(ext)] }

// ArtistRef is one artist linked to a file (media_file_artists row).
type ArtistRef struct {
	ID          string
	Name        string
	SortName    string
	Role        string
	MBZArtistID string
}

// AlbumRef identifies an album for (de)duplication at commit time.
type AlbumRef struct {
	ID          string
	Name        string
	SortName    string
	AlbumArtist string
	Artists     []ArtistRef
}

// ParsedFile is the output of parseFile: everything the commit phase needs for one audio file.
type ParsedFile struct {
	Path     string
	Track    *db.TrackModel
	Artists  []ArtistRef
	Album    AlbumRef
	ArtBytes []byte
	ArtExt   string

	Mtime int64

	DiscArtBytes []byte
	DiscArtExt   string

	SidecarPath string
	SidecarText string
	Chapters    []db.MediaChapterModel
}

func stableID(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:])
}

// StableID is the exported deterministic-id helper.
func StableID(key string) string { return stableID(key) }

func artistID(name string) string { return stableID("artist|" + strings.ToLower(name)) }

// ArtistID is the exported artist-id helper.
func ArtistID(name string) string { return artistID(name) }

func albumID(albumArtist, album, dir string) string {
	return stableID("album|" + strings.ToLower(albumArtist) + "|" + strings.ToLower(album) + "|" + dir)
}

func albumDirFor(path string) string {
	parent := filepath.Dir(path)
	if isDiscFolder(filepath.Base(parent)) {
		return filepath.Dir(parent)
	}
	return parent
}

func isDiscFolder(base string) bool {
	b := strings.ToLower(strings.TrimSpace(base))
	if isDigitsOnly(b) {
		return true
	}
	for _, pre := range []string{"cd", "disc", "disk"} {
		rest, ok := strings.CutPrefix(b, pre)
		if !ok {
			continue
		}
		rest = strings.TrimLeft(rest, " \t._-")
		if isDigitsOnly(rest) {
			return true
		}
	}
	return false
}

func isDigitsOnly(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func trackID(path string) string { return stableID("track|" + path) }

var leadingArticles = []string{"the ", "a ", "an ", "el ", "la ", "las ", "los ", "de ", "den ", "der ", "die "}

func stripLeadingArticle(s string) string {
	trimmed := strings.TrimSpace(s)
	lower := strings.ToLower(trimmed)
	for _, a := range leadingArticles {
		if strings.HasPrefix(lower, a) {
			rest := strings.TrimSpace(trimmed[len(a):])
			if rest == "" {
				return trimmed
			}
			return a + rest
		}
	}
	return trimmed
}

var featuringRe = regexp.MustCompile(`(?i) (?:feat\.|ft\.|with )`)

var artistSeparators = []string{";", "/"}

var genreSeparators = []string{";", ","}

func splitOnAny(s string, seps []string) []string {
	out := []string{s}
	for _, sep := range seps {
		var next []string
		for _, p := range out {
			next = append(next, strings.Split(p, sep)...)
		}
		out = next
	}
	return out
}

func splitArtists(value string) []ArtistRef {
	out := []ArtistRef{}
	seen := map[string]bool{}
	add := func(name, role string) {
		name = strings.TrimSpace(name)
		if name == "" {
			return
		}
		key := strings.ToLower(name)
		if seen[key] {
			return
		}
		seen[key] = true
		out = append(out, ArtistRef{
			ID:       artistID(name),
			Name:     name,
			SortName: stripLeadingArticle(name),
			Role:     role,
		})
	}
	for _, part := range splitOnAny(value, artistSeparators) {
		for _, seg := range splitFeaturing(part) {
			add(seg.text, seg.role)
		}
	}
	return out
}

func formatDisplayArtists(names []string) string {
	if len(names) == 0 {
		return "Unknown Artist"
	}
	return formatDisplayNames(names)
}

// formatDisplayNames renders a multi-name credit: a single name as-is, otherwise "A, B & C".
func formatDisplayNames(names []string) string {
	if len(names) == 1 {
		return names[0]
	}
	if len(names) == 0 {
		return ""
	}
	return strings.Join(names[:len(names)-1], ", ") + " & " + names[len(names)-1]
}

func splitAlbumArtistParts(credit string) []string {
	credit = strings.TrimSpace(credit)
	if credit == "" {
		return nil
	}
	if !strings.Contains(credit, ";") {
		return []string{credit}
	}
	out := []string{}
	seen := map[string]bool{}
	for _, p := range strings.Split(credit, ";") {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		key := strings.ToLower(p)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, p)
	}
	return out
}

func isVariousArtists(credit string) bool {
	return strings.EqualFold(credit, variousArtists)
}

func composerNames(vals []string) []string {
	out := []string{}
	seen := map[string]bool{}
	for _, v := range vals {
		for _, p := range splitOnAny(v, artistSeparators) {
			p = strings.TrimSpace(p)
			if p == "" {
				continue
			}
			key := strings.ToLower(p)
			if seen[key] {
				continue
			}
			seen[key] = true
			out = append(out, p)
		}
	}
	return out
}

type splitSeg struct {
	text string
	role string
}

func splitFeaturing(value string) []splitSeg {
	matches := featuringRe.FindAllStringIndex(value, -1)
	if len(matches) == 0 {
		return []splitSeg{{text: value}}
	}
	out := make([]splitSeg, 0, len(matches)+1)
	prev := 0
	for i, m := range matches {
		start, end := m[0], m[1]
		if start > prev {
			out = append(out, splitSeg{text: value[prev:start]})
		}
		segEnd := len(value)
		if i+1 < len(matches) {
			segEnd = matches[i+1][0]
		}
		role := ""
		switch strings.ToLower(value[start:end]) {
		case " feat.":
			role = "feat"
		case " ft.":
			role = "ft"
		case " with ":
			role = "with"
		}
		out = append(out, splitSeg{text: value[end:segEnd], role: role})
		prev = segEnd
	}
	return out
}

func first(vals []string) string {
	if len(vals) == 0 {
		return ""
	}
	return vals[0]
}

func parseTrackNumber(s string) int {
	s = strings.TrimSpace(s)
	if i := strings.IndexAny(s, "/"); i >= 0 {
		s = s[:i]
	}
	n, _ := strconv.Atoi(strings.TrimSpace(s))
	return n
}

func parseYear(s string) int {
	digits := ""
	for _, r := range s {
		if r >= '0' && r <= '9' {
			digits += string(r)
		}
		if len(digits) == 4 {
			break
		}
	}
	if len(digits) != 4 {
		return 0
	}
	y, _ := strconv.Atoi(digits)
	if y < 1900 || y > 2100 {
		return 0
	}
	return y
}

func parseDateValue(s string) string {
	s = strings.TrimSpace(s)
	parts := strings.FieldsFunc(s, func(r rune) bool {
		return r == '-' || r == '/' || r == '.' || r == ' '
	})
	if len(parts) == 0 || len(parts) > 3 {
		return ""
	}
	y, err := strconv.Atoi(parts[0])
	if err != nil || y < 1000 || y > 9999 {
		return ""
	}
	out := fmt.Sprintf("%04d", y)
	if len(parts) == 1 {
		return out
	}
	m, err := strconv.Atoi(parts[1])
	if err != nil || m < 1 || m > 12 {
		return ""
	}
	out += fmt.Sprintf("-%02d", m)
	if len(parts) == 3 {
		d, err := strconv.Atoi(parts[2])
		if err != nil || d < 1 || d > 31 {
			return ""
		}
		out += fmt.Sprintf("-%02d", d)
	}
	return out
}

func parseReplayGain(s string) float64 {
	s = strings.TrimSpace(s)
	s = strings.TrimSuffix(s, " dB")
	s = strings.TrimSpace(s)
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0
	}
	return f
}

// NormalizeExplicitStatus normalizes a user- or API-supplied explicit status
// into one of "", "explicit", or "clean". The second return value is false
// when raw is non-empty and unrecognized.
func NormalizeExplicitStatus(raw string) (string, bool) {
	v := strings.ToLower(strings.TrimSpace(raw))
	switch v {
	case "", "none", "unset", "unknown":
		return "", true
	case "explicit", "true", "1", "yes", "y", "4":
		return "explicit", true
	case "clean", "false", "0", "no", "n", "2", "edited":
		return "clean", true
	default:
		return "", false
	}
}

func parseExplicit(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "explicit", "true", "1", "yes", "y", "4":
		return "explicit"
	case "clean", "false", "0", "no", "n", "2", "edited":
		return "clean"
	}
	return ""
}

func parseITunesAdvisory(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "1", "4", "explicit", "true", "yes", "y":
		return "explicit"
	case "2", "clean", "edited", "false", "no", "n":
		return "clean"
	case "0", "none", "unset":
		// In iTunes/MP4 rtng and ITUNESADVISORY tags, 0 means "none/unspecified".
		return ""
	}
	return ""
}

// ParseExplicitFromTags extracts the normalized explicit status ("explicit",
// "clean", or "") from a TagLib PropertyMap across standard Vorbis, ID3v2,
// MP4/iTunes, and APE tag keys.
func ParseExplicitFromTags(tags map[string][]string) string {
	if len(tags) == 0 {
		return ""
	}
	if v := parseExplicit(first(tags["EXPLICIT"])); v != "" {
		return v
	}
	advisoryKeys := []string{
		"ITUNESADVISORY",
		"RTNG",
		"ADVISORY",
		"CONTENTADVISORY",
		"PARENTAL_ADVISORY",
		"PARENTALADVISORY",
	}
	for _, key := range advisoryKeys {
		if v := parseITunesAdvisory(first(tags[key])); v != "" {
			return v
		}
	}
	// Fallback for non-canonical or custom-prefixed keys (e.g. TXXX:ITUNESADVISORY
	// or ----:com.apple.iTunes:EXPLICIT).
	for k, vals := range tags {
		upper := strings.ToUpper(strings.TrimSpace(k))
		if upper == "EXPLICIT" || strings.HasSuffix(upper, ":EXPLICIT") {
			if v := parseExplicit(first(vals)); v != "" {
				return v
			}
		}
		if upper == "ITUNESADVISORY" || strings.HasSuffix(upper, ":ITUNESADVISORY") ||
			upper == "RTNG" || strings.HasSuffix(upper, ":RTNG") ||
			upper == "ADVISORY" || strings.HasSuffix(upper, ":ADVISORY") ||
			upper == "CONTENTADVISORY" || strings.HasSuffix(upper, ":CONTENTADVISORY") ||
			upper == "PARENTAL_ADVISORY" || upper == "PARENTALADVISORY" {
			if v := parseITunesAdvisory(first(vals)); v != "" {
				return v
			}
		}
	}
	return ""
}

func mimeExt(mime string) string {
	switch mime {
	case "image/png":
		return "png"
	case "image/gif":
		return "gif"
	case "image/webp":
		return "webp"
	case "image/bmp":
		return "bmp"
	default:
		return "jpg"
	}
}

func nullStr(s string) sql.NullString {
	if s == "" {
		return sql.NullString{}
	}
	return sql.NullString{String: s, Valid: true}
}

func nullFloat(f float64) sql.NullFloat64 {
	if f == 0 {
		return sql.NullFloat64{}
	}
	return sql.NullFloat64{Float64: f, Valid: true}
}

// ParseFile reads tags + properties for one audio file and maps them to a ParsedFile.
func ParseFile(path string) (*ParsedFile, error) { return parseFile(path) }

func parseFile(path string) (*ParsedFile, error) {
	tags, err := taglib.ReadTags(path)
	if err != nil {
		return nil, fmt.Errorf("read tags: %w", err)
	}
	props, err := taglib.ReadProperties(path)
	if err != nil {
		return nil, fmt.Errorf("read properties: %w", err)
	}

	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("stat: %w", err)
	}

	ext := strings.TrimPrefix(strings.ToLower(filepath.Ext(path)), ".")
	track := &db.TrackModel{
		ID:       trackID(path),
		FolderID: filepath.Dir(path),
		Path:     path,
		Size:     info.Size(),
		Suffix:   ext,
		Lyrics:   []byte("[]"),
	}

	title := first(tags["TITLE"])
	if title == "" {
		title = strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	}
	album := first(tags["ALBUM"])
	if album == "" {
		album = filepath.Base(filepath.Dir(path))
	}

	artistRefs := []ArtistRef{}
	seenArtist := map[string]bool{}
	for _, v := range tags["ARTIST"] {
		for _, a := range splitArtists(v) {
			key := strings.ToLower(a.Name)
			if seenArtist[key] {
				continue
			}
			seenArtist[key] = true
			artistRefs = append(artistRefs, a)
		}
	}
	if len(artistRefs) == 0 {
		artistRefs = []ArtistRef{{
			ID: artistID("Unknown Artist"), Name: "Unknown Artist", SortName: "Unknown Artist",
		}}
	}
	mainArtist := artistRefs[0]

	var albumArtistParts []ArtistRef
	seenAA := map[string]bool{}
	for _, v := range tags["ALBUMARTIST"] {
		for _, p := range splitOnAny(v, artistSeparators) {
			p = strings.TrimSpace(p)
			if p == "" {
				continue
			}
			key := strings.ToLower(p)
			if seenAA[key] {
				continue
			}
			seenAA[key] = true
			albumArtistParts = append(albumArtistParts, ArtistRef{
				ID:       artistID(p),
				Name:     p,
				SortName: stripLeadingArticle(p),
			})
		}
	}
	albumArtist := mainArtist.Name
	albumArtistKey := mainArtist.Name
	if len(albumArtistParts) > 0 {
		albumArtistKey = albumArtistParts[0].Name
		albumArtist = strings.Join(tags["ALBUMARTIST"], "; ")
	}

	albumID := albumID(albumArtistKey, album, albumDirFor(path))
	track.AlbumID = nullStr(albumID)
	track.Title = title
	track.Album = album
	track.Artist = mainArtist.Name
	track.ArtistID = nullStr(mainArtist.ID)
	track.AlbumArtist = albumArtist
	dateTag := first(tags["DATE"])
	if dateTag == "" {
		dateTag = first(tags["YEAR"])
	}
	track.Year = parseYear(dateTag)
	track.ReleaseDate = parseDateValue(dateTag)
	track.OriginalReleaseDate = parseDateValue(first(tags["ORIGINALDATE"]))
	track.Version = first(tags["VERSION"])
	track.MBZReleaseGroupID = first(tags["MUSICBRAINZ_RELEASEGROUPID"])
	track.Label = first(tags["LABEL"])
	track.ReleaseType = first(tags["RELEASETYPE"])
	track.DisplayComposer = formatDisplayNames(composerNames(tags["COMPOSER"]))
	track.Comment = first(tags["COMMENT"])
	if track.Comment == "" {
		track.Comment = first(tags["DESCRIPTION"])
	}
	track.ExplicitStatus = ParseExplicitFromTags(tags)

	trackArtistNames := make([]string, len(artistRefs))
	for i, a := range artistRefs {
		trackArtistNames[i] = a.Name
	}
	track.DisplayArtist = formatDisplayArtists(trackArtistNames)
	albumArtistNames := make([]string, len(albumArtistParts))
	for i, a := range albumArtistParts {
		albumArtistNames[i] = a.Name
	}
	if len(albumArtistNames) == 0 {
		albumArtistNames = trackArtistNames
	}
	track.DisplayAlbumArtist = formatDisplayArtists(albumArtistNames)

	track.OrderTitle = title
	track.SortTitle = stripLeadingArticle(title)
	track.SortName = track.SortTitle

	seenGenre := map[string]bool{}
	for _, v := range tags["GENRE"] {
		for _, g := range splitOnAny(v, genreSeparators) {
			g = strings.TrimSpace(g)
			if g == "" {
				continue
			}
			key := strings.ToLower(g)
			if seenGenre[key] {
				continue
			}
			seenGenre[key] = true
			track.GenresJSON = append(track.GenresJSON, types.ItemGenre{Name: g})
			if track.Genre == "" {
				track.Genre = g
			}
		}
	}
	for _, a := range artistRefs {
		track.ArtistsJSON = append(track.ArtistsJSON, types.ArtistID3{ID: a.ID, Name: a.Name, SortName: a.SortName})
	}
	for _, a := range albumArtistParts {
		track.AlbumArtistsJSON = append(track.AlbumArtistsJSON, types.ArtistID3{ID: a.ID, Name: a.Name, SortName: a.SortName})
	}
	if len(track.AlbumArtistsJSON) == 0 {
		track.AlbumArtistsJSON = append(track.AlbumArtistsJSON, types.ArtistID3{ID: mainArtist.ID, Name: mainArtist.Name, SortName: mainArtist.SortName})
	}
	if vals := tags["ISRC"]; len(vals) > 0 {
		track.ISRCJSON = db.JSONSlice[string](vals)
	}

	track.MusicBrainzRecordingID = first(tags["MUSICBRAINZ_TRACKID"])
	track.MusicBrainzTrackID = first(tags["MUSICBRAINZ_RELEASETRACKID"])
	track.MBZAlbumReleaseID = first(tags["MUSICBRAINZ_ALBUMID"])
	if mbids := tags["MUSICBRAINZ_ARTISTID"]; len(mbids) > 0 {
		for i := range artistRefs {
			if i < len(mbids) {
				artistRefs[i].MBZArtistID = strings.TrimSpace(mbids[i])
			}
		}
	}
	if ambids := tags["MUSICBRAINZ_ALBUMARTISTID"]; len(ambids) > 0 {
		for i := range albumArtistParts {
			if i < len(ambids) {
				albumArtistParts[i].MBZArtistID = strings.TrimSpace(ambids[i])
			}
		}
	}

	if vals := tags["TMOO"]; len(vals) > 0 {
		track.MoodsJSON = db.JSONSlice[string](vals)
	} else if m := MoodsForGenre(track.Genre); m != "" {
		track.MoodsJSON = []string{m}
	}

	track.TrackNumber = parseTrackNumber(first(tags["TRACKNUMBER"]))
	track.DiscNumber = parseTrackNumber(first(tags["DISCNUMBER"]))
	if s := first(tags["BPM"]); s != "" {
		if n, err := strconv.Atoi(strings.TrimSpace(s)); err == nil {
			track.BPM = n
		}
	}

	for _, g := range tags["GROUPING"] {
		if g = strings.TrimSpace(g); g != "" {
			track.GroupingsJSON = append(track.GroupingsJSON, g)
		}
	}
	if len(track.GroupingsJSON) > 0 {
		track.GroupingsJSON = db.JSONSlice[string](dedupStrings(track.GroupingsJSON))
	}
	track.Work = first(tags["WORK"])
	track.MBZWorkID = first(tags["MUSICBRAINZ_WORKID"])
	track.MovementName = first(tags["MOVEMENTNAME"])
	if s := first(tags["MOVEMENTNUMBER"]); s != "" {
		track.MovementNumber, _ = strconv.Atoi(strings.TrimSpace(s))
	}
	if s := first(tags["MOVEMENTCOUNT"]); s != "" {
		track.MovementCount, _ = strconv.Atoi(strings.TrimSpace(s))
	}
	track.DiscSubtitle = first(tags["DISCSUBTITLE"])
	track.Disambiguation = first(tags["DISAMBIGUATION"])

	if l := first(append(tags["LYRICS"], tags["USLT"]...)); l != "" {
		if b, err := json.Marshal([]map[string]string{{"text": l, "source": "embedded"}}); err == nil {
			track.Lyrics = b
		}
	}

	if v := first(tags["REPLAYGAIN_TRACK_GAIN"]); v != "" {
		track.RGTrackGain = nullFloat(parseReplayGain(v))
	}
	if v := first(tags["REPLAYGAIN_TRACK_PEAK"]); v != "" {
		track.RGTrackPeak = nullFloat(parseReplayGain(v))
	}
	if v := first(tags["REPLAYGAIN_ALBUM_GAIN"]); v != "" {
		track.RGAlbumGain = nullFloat(parseReplayGain(v))
	}
	if v := first(tags["REPLAYGAIN_ALBUM_PEAK"]); v != "" {
		track.RGAlbumPeak = nullFloat(parseReplayGain(v))
	}

	track.Duration = props.Length.Seconds()
	track.BitRate = int(props.BitRate)
	track.SampleRate = int(props.SampleRate)
	track.Channels = int(props.Channels)
	track.BitDepth = int(props.BitDepth)
	if track.Duration <= 0 {
		if s := first(tags["DURATION"]); s != "" {
			if n, err := strconv.ParseFloat(s, 64); err == nil {
				track.Duration = n
			}
		}
	}

	var artBytes []byte
	var artExt string
	if len(props.Images) > 0 {
		if img, err := taglib.ReadImage(path); err == nil && len(img) > 0 {
			artBytes = img
			artExt = mimeExt(firstImageMime(props.Images))
		}
	}

	var discArtBytes []byte
	var discArtExt string
	for idx, img := range props.Images {
		if strings.EqualFold(img.Type, "Front Cover") {
			continue
		}
		if b, err := taglib.ReadImageOptions(path, idx); err == nil && len(b) > 0 {
			discArtBytes = b
			discArtExt = mimeExt(img.MIMEType)
			break
		}
	}

	return &ParsedFile{
		Path:    path,
		Track:   track,
		Artists: artistRefs,
		Mtime:   info.ModTime().Unix(),
		Album: AlbumRef{
			ID:          albumID,
			Name:        album,
			SortName:    stripLeadingArticle(album),
			AlbumArtist: albumArtist,
			Artists:     albumArtistParts,
		},
		ArtBytes:     artBytes,
		ArtExt:       artExt,
		DiscArtBytes: discArtBytes,
		DiscArtExt:   discArtExt,
	}, nil
}

func firstImageMime(imgs []taglib.ImageDesc) string {
	for _, i := range imgs {
		if i.MIMEType != "" {
			return i.MIMEType
		}
	}
	return ""
}
