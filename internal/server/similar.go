package server

import "github.com/pulsar-dt/onzoku/internal/db"

func rankSimilar(own, fill []*db.TrackModel, count int) []*db.TrackModel {
	seen := make(map[string]bool)
	out := make([]*db.TrackModel, 0, count)
	add := func(t *db.TrackModel) {
		if t == nil || seen[t.ID] {
			return
		}
		if count > 0 && len(out) >= count {
			return
		}
		seen[t.ID] = true
		out = append(out, t)
	}
	for _, t := range own {
		add(t)
	}
	for _, t := range fill {
		add(t)
	}
	return out
}

func genresOf(tracks []*db.TrackModel) []string {
	seen := make(map[string]bool)
	var out []string
	for _, t := range tracks {
		if t == nil || t.Genre == "" || seen[t.Genre] {
			continue
		}
		seen[t.Genre] = true
		out = append(out, t.Genre)
	}
	return out
}
