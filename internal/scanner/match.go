package scanner

import (
	"path/filepath"
	"strings"

	"github.com/rapidfuge/onzoku/internal/db"
)

func MatchTrackCandidate(pf *ParsedFile, cands []db.TrackMatchCandidate) *db.TrackMatchCandidate {
	if pf == nil || pf.Track == nil || len(cands) == 0 {
		return nil
	}
	relDir := albumDirFor(pf.Path)

	for _, code := range pf.Track.ISRCJSON {
		code = strings.ToUpper(strings.TrimSpace(code))
		if code == "" {
			continue
		}
		var matches []*db.TrackMatchCandidate
		for i := range cands {
			for _, existing := range cands[i].ISRC {
				if strings.ToUpper(strings.TrimSpace(existing)) == code {
					matches = append(matches, &cands[i])
					break
				}
			}
		}
		if len(matches) == 1 {
			return matches[0]
		}
		for _, m := range matches {
			if albumDirFor(m.Path) == relDir || filepath.Dir(m.Path) == pf.Track.FolderID {
				return m
			}
		}
	}

	if pf.Track.MusicBrainzRecordingID != "" {
		var matches []*db.TrackMatchCandidate
		for i := range cands {
			if cands[i].MBZRecordingID == pf.Track.MusicBrainzRecordingID {
				matches = append(matches, &cands[i])
			}
		}
		if len(matches) == 1 {
			return matches[0]
		}
		for _, m := range matches {
			if albumDirFor(m.Path) == relDir || filepath.Dir(m.Path) == pf.Track.FolderID {
				return m
			}
		}
	}
	if pf.Track.MusicBrainzTrackID != "" {
		var matches []*db.TrackMatchCandidate
		for i := range cands {
			if cands[i].MBZTrackID == pf.Track.MusicBrainzTrackID {
				matches = append(matches, &cands[i])
			}
		}
		if len(matches) == 1 {
			return matches[0]
		}
	}

	if pf.Track.TrackNumber > 0 {
		disc := pf.Track.DiscNumber
		if disc <= 0 {
			disc = 1
		}
		wantAlbum := strings.ToLower(strings.TrimSpace(pf.Track.Album))
		for i := range cands {
			c := &cands[i]
			if c.TrackNumber != pf.Track.TrackNumber {
				continue
			}
			cd := c.DiscNumber
			if cd <= 0 {
				cd = 1
			}
			if cd != disc {
				continue
			}
			if albumDirFor(c.Path) != relDir && filepath.Dir(c.Path) != pf.Track.FolderID {
				continue
			}
			if wantAlbum != "" && strings.ToLower(strings.TrimSpace(c.Album)) == wantAlbum {
				return c
			}
		}
	}

	return nil
}
