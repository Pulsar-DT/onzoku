package scanner

import "strings"

var genreMoods = map[string]string{
	"rock":             "energetic",
	"metal":            "aggressive",
	"punk":             "aggressive",
	"pop punk":         "energetic",
	"hip-hop":          "energetic",
	"rap":              "energetic",
	"house":            "energetic",
	"techno":           "energetic",
	"trance":           "energetic",
	"disco":            "energetic",
	"funk":             "energetic",
	"drum and bass":    "energetic",
	"dubstep":          "energetic",
	"workout":          "energetic",
	"party":            "energetic",
	"pop":              "happy",
	"christmas":        "festive",
	"country":          "mellow",
	"folk":             "mellow",
	"jazz":             "chill",
	"blues":            "mellow",
	"classical":        "mellow",
	"ambient":          "chill",
	"lofi":             "chill",
	"lo-fi":            "chill",
	"loft":             "chill",
	"meditation":       "chill",
	"sleep":            "chill",
	"study":            "chill",
	"focus":            "chill",
	"coffee":           "chill",
	"evening":          "mellow",
	"night":            "chill",
	"morning":          "happy",
	"road trip":        "happy",
	"soul":             "mellow",
	"r&b":              "mellow",
	"rnb":              "mellow",
	"reggae":           "chill",
	"reggae/dancehall": "chill",
	"synthwave":        "nostalgic",
	"post-rock":        "mellow",
	"shoegaze":         "mellow",
	"indie":            "mellow",
	"indie rock":       "mellow",
	"acoustic":         "mellow",
	"ska":              "happy",
	"salsa":            "happy",
	"latin":            "happy",
	"opera":            "mellow",
}

// MoodsForGenre returns the fallback mood for a genre ("" = none).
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

var audioMuseExtraMoods = map[string]string{
	"electronic":       "energetic",
	"dance":            "energetic",
	"indie":            "mellow",
	"rnb":              "mellow",
	"soul":             "mellow",
	"female vocalists": "mellow",
	"80s":              "nostalgic",
	"chillout":         "chill",
}

func AudioMuseMood(label string) string {
	label = strings.ToLower(strings.TrimSpace(label))
	if label == "" {
		return ""
	}
	if m := MoodsForGenre(label); m != "" {
		return m
	}
	return audioMuseExtraMoods[label]
}
