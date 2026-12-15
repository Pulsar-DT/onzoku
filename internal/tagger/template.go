package tagger

import (
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"unicode"
)

// TemplatePresets provides curated path template options for organizing tagged audio files.
var TemplatePresets = []TemplatePreset{
	{
		Name:        "Standard",
		Template:    "$albumartist/$album ($year)/$track - $title",
		Description: "Artist folder, album with release year, zero-padded track number",
	},
	{
		Name:        "Year Prefix",
		Template:    "$albumartist/$year - $album/$track - $title",
		Description: "Chronological album folders sorted by year under each artist",
	},
	{
		Name:        "Multi-Disc",
		Template:    "$albumartist/$album ($year)/Disc $disc/$track - $title",
		Description: "Separate disc subdirectories for multi-disc releases",
	},
	{
		Name:        "Flat Artist - Title",
		Template:    "$artist - $title",
		Description: "Single directory with artist and track title",
	},
}

// RenderPath renders a relative file path from a template, track tags, and file extension.
// Supported variables: $albumartist, $artist, $album, $year, $track, $disc, $title, $genre.
func RenderPath(tmpl string, tags TrackTags, ext string) string {
	if strings.TrimSpace(tmpl) == "" {
		tmpl = DefaultPathTemplate
	}

	artist := strings.TrimSpace(tags.Artist)
	if artist == "" && len(tags.Artists) > 0 {
		artist = strings.TrimSpace(strings.Join(tags.Artists, "; "))
	}
	if artist == "" {
		artist = "Unknown Artist"
	}

	albumArtist := strings.TrimSpace(tags.AlbumArtist)
	if albumArtist == "" && len(tags.AlbumArtists) > 0 {
		albumArtist = strings.TrimSpace(strings.Join(tags.AlbumArtists, "; "))
	}
	if albumArtist == "" {
		albumArtist = artist
	}

	album := strings.TrimSpace(tags.Album)
	if album == "" {
		album = "Unknown Album"
	}

	title := strings.TrimSpace(tags.Title)
	if title == "" {
		title = "Untitled"
	}

	genre := strings.TrimSpace(tags.Genre)
	if genre == "" {
		genre = "Unknown Genre"
	}

	year := "0000"
	if tags.Year > 0 {
		year = strconv.Itoa(tags.Year)
	}

	track := "00"
	if tags.Track > 0 {
		track = fmt.Sprintf("%02d", tags.Track)
	}

	disc := "1"
	if tags.Disc > 0 {
		disc = strconv.Itoa(tags.Disc)
	}

	// Single-pass replacement; $albumartist must precede $artist.
	replacer := strings.NewReplacer(
		"$albumartist", sanitizeSegment(albumArtist, "Unknown Artist"),
		"$artist", sanitizeSegment(artist, "Unknown Artist"),
		"$album", sanitizeSegment(album, "Unknown Album"),
		"$year", sanitizeSegment(year, "0000"),
		"$track", sanitizeSegment(track, "00"),
		"$disc", sanitizeSegment(disc, "1"),
		"$title", sanitizeSegment(title, "Untitled"),
		"$genre", sanitizeSegment(genre, "Unknown Genre"),
	)

	rendered := replacer.Replace(tmpl)

	// Split on both forward and back slashes and sanitize every path segment.
	rawParts := strings.FieldsFunc(rendered, func(r rune) bool {
		return r == '/' || r == '\\'
	})

	parts := make([]string, 0, len(rawParts))
	for _, p := range rawParts {
		clean := sanitizeSegment(p, "")
		if clean == "" || clean == "." || clean == ".." {
			continue
		}
		parts = append(parts, clean)
	}

	if len(parts) == 0 {
		parts = []string{"Untitled"}
	}

	cleanExt := sanitizeExt(ext)
	parts[len(parts)-1] = parts[len(parts)-1] + cleanExt

	return strings.Join(parts, "/")
}

// PreviewTemplate returns realistic sample rendered paths for a template string.
func PreviewTemplate(tmpl string) []string {
	samples := []struct {
		tags TrackTags
		ext  string
	}{
		{
			tags: TrackTags{
				AlbumArtist: "Daft Punk",
				Artist:      "Daft Punk",
				Album:       "Discovery",
				Year:        2001,
				Disc:        1,
				Track:       1,
				Title:       "One More Time",
				Genre:       "Electronic",
			},
			ext: ".flac",
		},
		{
			tags: TrackTags{
				AlbumArtist: "Various Artists",
				Artist:      "Nujabes",
				Album:       "Samurai Champloo Music Record: Departure",
				Year:        2004,
				Disc:        2,
				Track:       7,
				Title:       "Aruarian Dance",
				Genre:       "Hip-Hop",
			},
			ext: ".mp3",
		},
		{
			tags: TrackTags{
				AlbumArtist: "Radiohead",
				Artist:      "Radiohead",
				Album:       "In Rainbows",
				Year:        2007,
				Disc:        1,
				Track:       10,
				Title:       "Videotape",
				Genre:       "Alternative",
			},
			ext: ".opus",
		},
	}

	out := make([]string, 0, len(samples))
	for _, s := range samples {
		out = append(out, RenderPath(tmpl, s.tags, s.ext))
	}
	return out
}

// SafeDestPath resolves relPath under rootDir and verifies that the resulting
// path is strictly contained within rootDir (preventing path traversal).
func SafeDestPath(rootDir, relPath string) (string, error) {
	if strings.TrimSpace(rootDir) == "" {
		return "", errors.New("root directory is empty")
	}
	if strings.TrimSpace(relPath) == "" {
		return "", errors.New("relative path is empty")
	}
	if filepath.IsAbs(relPath) || strings.HasPrefix(relPath, "/") || strings.HasPrefix(relPath, "\\") {
		return "", errors.New("destination path must be relative")
	}

	// Reject any explicit traversal segments even before cleaning.
	for _, seg := range strings.FieldsFunc(relPath, func(r rune) bool { return r == '/' || r == '\\' }) {
		if seg == ".." {
			return "", errors.New("destination path contains parent directory traversal")
		}
	}

	absRoot, err := filepath.Abs(rootDir)
	if err != nil {
		return "", fmt.Errorf("resolve root directory: %w", err)
	}

	joined := filepath.Join(absRoot, filepath.FromSlash(relPath))
	absDest, err := filepath.Abs(joined)
	if err != nil {
		return "", fmt.Errorf("resolve destination path: %w", err)
	}

	rel, err := filepath.Rel(absRoot, absDest)
	if err != nil {
		return "", fmt.Errorf("verify destination containment: %w", err)
	}
	if rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", errors.New("destination path escapes root directory")
	}

	return absDest, nil
}

// sanitizeSegment removes unsafe filename characters and control characters.
func sanitizeSegment(s, fallback string) string {
	var b strings.Builder
	b.Grow(len(s))

	for _, r := range s {
		if r < 0x20 || r == 0x7f || unicode.IsControl(r) {
			continue
		}
		switch r {
		case '/', '\\', ':', '*', '?', '"', '<', '>', '|':
			b.WriteRune('_')
		default:
			b.WriteRune(r)
		}
	}

	cleaned := strings.Join(strings.Fields(b.String()), " ")
	cleaned = strings.Trim(cleaned, ". ")

	if cleaned == "" || cleaned == "." || cleaned == ".." {
		return fallback
	}
	return cleaned
}

func sanitizeExt(ext string) string {
	ext = strings.TrimSpace(ext)
	if ext == "" {
		return ""
	}
	if !strings.HasPrefix(ext, ".") {
		ext = "." + ext
	}
	var b strings.Builder
	b.WriteByte('.')
	for _, r := range ext[1:] {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '-' || r == '_' {
			b.WriteRune(unicode.ToLower(r))
		}
	}
	if b.Len() == 1 {
		return ""
	}
	return b.String()
}
