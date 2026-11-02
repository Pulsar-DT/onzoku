package scanner

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"go.senan.xyz/taglib"

	"github.com/ctag07/Lyra/internal/db"
	"github.com/ctag07/Lyra/internal/types"
)

// M1 supported audio formats (m1-scanner.md §4): flac, mp3, ogg, opus,
// m4a, aac, wav, aiff, ape, wv, dsf.
var audioExts = map[string]bool{
	"flac": true, "mp3": true, "ogg": true, "opus": true,
	"m4a": true, "aac": true, "wav": true, "aiff": true,
	"ape": true, "wv": true, "dsf": true,
}

var artExts = map[string]bool{
	"jpg": true, "jpeg": true, "png": true, "gif": true,
	"bmp": true, "webp": true,
}

// Classify returns the scan_file manifest type for a file extension
// (lowercase, without dot): 'audio' | 'art' | 'lrc' | 'other'.
func Classify(ext string) string {
	switch ext {
	case "lrc":
		return "lrc"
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

// ArtistRef is one artist linked to a file (media_file_artists row).
type ArtistRef struct {
	ID       string
	Name     string
	SortName string
	Role     string // '' = main artist, else 'feat' | 'ft' | 'with'
}

// AlbumRef identifies an album for (de)duplication at commit time.
type AlbumRef struct {
	ID          string
	Name        string
	SortName    string
	AlbumArtist string
}

// ParsedFile is the output of parseFile: everything the commit phase
// needs for one audio file.
type ParsedFile struct {
	Path     string
	Track    *db.TrackModel
	Artists  []ArtistRef // main + featured, in tag order
	Album    AlbumRef
	ArtBytes []byte // first embedded picture (may be nil)
	ArtExt   string // file extension for extracted art, e.g. "jpg"
}

func stableID(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:])
}

func artistID(name string) string { return stableID("artist|" + strings.ToLower(name)) }

func albumID(albumArtist, album string) string {
	return stableID("album|" + strings.ToLower(albumArtist) + "|" + strings.ToLower(album))
}

func trackID(path string) string { return stableID("track|" + path) }

// leadingArticles are stripped for sort_* fields (m1-scanner.md §4:
// "sort_* = order value with leading articles stripped").
var leadingArticles = []string{"the ", "a ", "an ", "el ", "la ", "las ", "los ", "de ", "den ", "der ", "die "}

// stripLeadingArticle moves a leading article to the end for sorting:
// "The Wire" → "the Wire". No-op when the name is only the article.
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

// featingMarkers: marker text → media_file_artists role.
var featingMarkers = []struct {
	marker string
	role   string
}{
	{" feat.", "feat"},
	{" ft.", "ft"},
	{" with ", "with"},
}

// splitArtists splits one ARTIST tag value on feat./ft./with markers.
// The first segment is the main artist; later segments become
// media_file_artists roles, not separate combined names
// (m1-scanner.md §4).
func splitArtists(value string) []ArtistRef {
	segments := splitFeaturing(value)
	out := make([]ArtistRef, 0, len(segments))
	for _, seg := range segments {
		name := strings.TrimSpace(seg.text)
		if name == "" {
			continue
		}
		role := seg.role
		out = append(out, ArtistRef{
			ID:       artistID(name),
			Name:     name,
			SortName: stripLeadingArticle(name),
			Role:     role,
		})
	}
	return out
}

type splitSeg struct {
	text string
	role string // role this segment carries (set for i > 0)
}

// splitFeaturing finds every feat./ft./with marker and slices the value
// into segments; segments after a marker carry that marker's role.
// "A feat. B with C" → [A(''), B('feat'), C('with')].
func splitFeaturing(value string) []splitSeg {
	type cut struct {
		start int // marker text begins here
		end   int // marker text ends here (segment starts here)
		role  string
	}
	var cuts []cut
	lower := strings.ToLower(value)
	for _, m := range featingMarkers {
		for from := 0; ; {
			pos := strings.Index(lower[from:], m.marker)
			if pos < 0 {
				break
			}
			abs := from + pos
			cuts = append(cuts, cut{start: abs, end: abs + len(m.marker), role: m.role})
			from = abs + len(m.marker)
		}
	}
	if len(cuts) == 0 {
		return []splitSeg{{text: value}}
	}
	for i := 1; i < len(cuts); i++ {
		for j := i; j > 0 && cuts[j].start < cuts[j-1].start; j-- {
			cuts[j], cuts[j-1] = cuts[j-1], cuts[j]
		}
	}
	out := []splitSeg{}
	prev := 0
	for i, c := range cuts {
		out = append(out, splitSeg{text: value[prev:c.start]})
		end := len(value)
		if i+1 < len(cuts) {
			end = cuts[i+1].start
		}
		out = append(out, splitSeg{text: value[c.end:end], role: c.role})
		prev = end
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

// parseReplayGain parses "-8.5 dB" / "0.95" into a float.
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

func parseExplicit(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "true", "1", "yes":
		return "explicit"
	case "false", "0", "no":
		return "clean"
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

// parseFile reads tags + properties for one audio file and maps them to
// a ParsedFile (m1-scanner.md §4).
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
		// media_file.lyrics is NOT NULL default '[]'; a nil []byte would
		// bind as NULL, so always start empty-JSON.
		Lyrics: []byte("[]"),
	}

	// --- identity / naming ---
	title := first(tags["TITLE"])
	if title == "" {
		title = strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	}
	album := first(tags["ALBUM"])
	if album == "" {
		album = filepath.Base(filepath.Dir(path))
	}

	artistRefs := []ArtistRef{}
	for _, v := range tags["ARTIST"] {
		refs := splitArtists(v)
		if len(refs) > 0 {
			artistRefs = append(artistRefs, refs...)
		}
	}
	if len(artistRefs) == 0 {
		artistRefs = []ArtistRef{{
			ID: artistID("Unknown Artist"), Name: "Unknown Artist", SortName: "Unknown Artist",
		}}
	}
	mainArtist := artistRefs[0]

	albumArtist := first(tags["ALBUMARTIST"])
	if albumArtist == "" {
		albumArtist = mainArtist.Name
	}

	albumID := albumID(albumArtist, album)
	track.AlbumID = nullStr(albumID)
	track.Title = title
	track.Album = album
	track.Artist = mainArtist.Name
	track.ArtistID = nullStr(mainArtist.ID)
	track.AlbumArtist = albumArtist
	track.Genre = first(tags["GENRE"])
	track.Year = parseYear(first(tags["DATE"]))
	track.DisplayArtist = mainArtist.Name
	track.DisplayAlbumArtist = albumArtist
	track.DisplayComposer = first(tags["COMPOSER"])
	track.Comment = first(tags["DESCRIPTION"])
	track.ExplicitStatus = parseExplicit(first(tags["EXPLICIT"]))

	track.OrderTitle = title
	track.SortTitle = stripLeadingArticle(title)
	track.SortName = track.SortTitle // OpenSubsonic sortName = title sans articles

	// --- structured lists ---
	for _, g := range tags["GENRE"] {
		track.GenresJSON = append(track.GenresJSON, types.ItemGenre{Name: g})
	}
	for _, a := range artistRefs {
		track.ArtistsJSON = append(track.ArtistsJSON, types.ArtistID3{ID: a.ID, Name: a.Name, SortName: a.SortName})
	}
	for _, v := range tags["ALBUMARTIST"] {
		track.AlbumArtistsJSON = append(track.AlbumArtistsJSON, types.ArtistID3{ID: artistID(v), Name: v, SortName: stripLeadingArticle(v)})
	}
	if vals := tags["ISRC"]; len(vals) > 0 {
		track.ISRCJSON = db.JSONSlice[string](vals)
	}

	// --- moods: TMOO, else genre map (delta v1.1), else [] ---
	if vals := tags["TMOO"]; len(vals) > 0 {
		track.MoodsJSON = db.JSONSlice[string](vals)
	} else if m := MoodsForGenre(track.Genre); m != "" {
		track.MoodsJSON = []string{m}
	}

	// --- sequencing / tempo ---
	track.TrackNumber = parseTrackNumber(first(tags["TRACKNUMBER"]))
	track.DiscNumber = parseTrackNumber(first(tags["DISCNUMBER"]))
	if s := first(tags["BPM"]); s != "" {
		if n, err := strconv.Atoi(strings.TrimSpace(s)); err == nil {
			track.BPM = n
		}
	}

	// --- embedded lyrics (USLT): stored as [{"text","source":"embedded"}] ---
	// TagLib surfaces unsynced lyrics under LYRICS (FLAC vorbis field) or
	// USLT (mp3 frame / m4a atom) depending on container.
	if l := first(append(tags["LYRICS"], tags["USLT"]...)); l != "" {
		if b, err := json.Marshal([]map[string]string{{"text": l, "source": "embedded"}}); err == nil {
			track.Lyrics = b
		}
	}

	// --- replay gain ---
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

	// --- probe: duration/bitrate/rate/channels/depth (delta v1.4) ---
	track.Duration = props.Length.Seconds()
	track.BitRate = int(props.BitRate)
	track.SampleRate = int(props.SampleRate)
	track.Channels = int(props.Channels)
	track.BitDepth = int(props.BitDepth)
	if track.Duration <= 0 {
		// Probe had no duration (rare); fall back to a duration tag.
		if s := first(tags["DURATION"]); s != "" {
			if n, err := strconv.ParseFloat(s, 64); err == nil {
				track.Duration = n
			}
		}
	}

	// --- embedded art: first picture (front cover when present) ---
	var artBytes []byte
	var artExt string
	if len(props.Images) > 0 {
		if img, err := taglib.ReadImage(path); err == nil && len(img) > 0 {
			artBytes = img
			artExt = mimeExt(firstImageMime(props.Images))
		}
	}

	return &ParsedFile{
		Path:    path,
		Track:   track,
		Artists: artistRefs,
		Album: AlbumRef{
			ID:          albumID,
			Name:        album,
			SortName:    stripLeadingArticle(album),
			AlbumArtist: albumArtist,
		},
		ArtBytes: artBytes,
		ArtExt:   artExt,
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
