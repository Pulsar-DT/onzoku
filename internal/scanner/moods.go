package scanner

import "strings"

// genreMoods is the fixed genre→moods fallback map (m1-scanner.md §4,
// tech-spec §5.2 delta v1.1). The scanner is the only 1.0 writer of
// moods_json: TMOO when present, else this map, else empty.
// Unknown genre → "" (no mood).
var genreMoods = map[string]string{
	// high energy
	"rock":        "energetic",
	"metal":       "aggressive",
	"punk":        "aggressive",
	"pop punk":    "energetic",
	"hip-hop":     "energetic",
	"rap":         "energetic",
	"house":       "energetic",
	"techno":      "energetic",
	"trance":      "energetic",
	"disco":       "energetic",
	"funk":        "energetic",
	"drum and bass": "energetic",
	"dubstep":     "energetic",
	"workout":     "energetic",
	"party":       "energetic",
	"pop":         "happy",
	"christmas":   "festive",
	"country":     "mellow",
	"folk":        "mellow",
	"jazz":        "chill",
	"blues":       "mellow",
	"classical":   "mellow",
	"ambient":     "chill",
	"lofi":        "chill",
	"lo-fi":       "chill",
	"loft":        "chill",
	"meditation":  "chill",
	"sleep":       "chill",
	"study":       "chill",
	"focus":       "chill",
	"coffee":      "chill",
	"evening":     "mellow",
	"night":       "chill",
	"morning":     "happy",
	"road trip":   "happy",
	"soul":        "mellow",
	"r&b":         "mellow",
	"rnb":         "mellow",
	"reggae":      "chill",
	"reggae/dancehall": "chill",
	"synthwave":   "nostalgic",
	"post-rock":   "mellow",
	"shoegaze":    "mellow",
	"indie":       "mellow",
	"indie rock":  "mellow",
	"acoustic":    "mellow",
	"ska":         "happy",
	"salsa":       "happy",
	"latin":       "happy",
	"opera":       "mellow",
}

// MoodsForGenre returns the fallback mood for a genre ("" = none).
// Matching is case-insensitive on the full string and, as a fallback,
// on the first word so "Rock (Live)" style tags still resolve.
func MoodsForGenre(genre string) string {
	g := strings.ToLower(strings.TrimSpace(genre))
	if g == "" {
		return ""
	}
	if m, ok := genreMoods[g]; ok {
		return m
	}
	if i := strings.IndexAny(g, "(/-"); i > 0 {
		if m, ok := genreMoods[strings.TrimSpace(g[:i])]; ok {
			return m
		}
	}
	return ""
}
