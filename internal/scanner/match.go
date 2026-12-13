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
	return newTrackMatchIndex(cands).match(pf, false)
}

type trackPosKey struct {
	dir      string
	disc     int
	trackNum int
}

type trackMatchIndex struct {
	cands      []db.TrackMatchCandidate
	used       []bool
	byISRC     map[string][]int
	byMBZRec   map[string][]int
	byMBZTrack map[string][]int
	byAlbumDir map[trackPosKey][]int
	byFileDir  map[trackPosKey][]int
}

func newTrackMatchIndex(cands []db.TrackMatchCandidate) *trackMatchIndex {
	idx := &trackMatchIndex{
		cands:      cands,
		used:       make([]bool, len(cands)),
		byISRC:     make(map[string][]int, len(cands)),
		byMBZRec:   make(map[string][]int, len(cands)),
		byMBZTrack: make(map[string][]int, len(cands)),
		byAlbumDir: make(map[trackPosKey][]int, len(cands)),
		byFileDir:  make(map[trackPosKey][]int, len(cands)),
	}
	for i := range cands {
		c := &cands[i]
		if len(c.ISRC) > 0 {
			seen := make(map[string]struct{}, len(c.ISRC))
			for _, raw := range c.ISRC {
				code := strings.ToUpper(strings.TrimSpace(raw))
				if code == "" {
					continue
				}
				if _, dup := seen[code]; dup {
					continue
				}
				seen[code] = struct{}{}
				idx.byISRC[code] = append(idx.byISRC[code], i)
			}
		}
		if c.MBZRecordingID != "" {
			idx.byMBZRec[c.MBZRecordingID] = append(idx.byMBZRec[c.MBZRecordingID], i)
		}
		if c.MBZTrackID != "" {
			idx.byMBZTrack[c.MBZTrackID] = append(idx.byMBZTrack[c.MBZTrackID], i)
		}
		if c.TrackNumber > 0 {
			disc := c.DiscNumber
			if disc <= 0 {
				disc = 1
			}
			aDir := albumDirFor(c.Path)
			fDir := filepath.Dir(c.Path)
			ak := trackPosKey{dir: aDir, disc: disc, trackNum: c.TrackNumber}
			idx.byAlbumDir[ak] = append(idx.byAlbumDir[ak], i)
			fk := trackPosKey{dir: fDir, disc: disc, trackNum: c.TrackNumber}
			idx.byFileDir[fk] = append(idx.byFileDir[fk], i)
		}
	}
	return idx
}

func (idx *trackMatchIndex) MatchAndConsume(pf *ParsedFile) *db.TrackMatchCandidate {
	return idx.match(pf, true)
}

func (idx *trackMatchIndex) match(pf *ParsedFile, consume bool) *db.TrackMatchCandidate {
	if pf == nil || pf.Track == nil || len(idx.cands) == 0 {
		return nil
	}
	relDir := albumDirFor(pf.Path)

	pick := func(i int) *db.TrackMatchCandidate {
		if consume {
			idx.used[i] = true
		}
		return &idx.cands[i]
	}

	matchFromList := func(indices []int, allowDirFallback bool) (int, bool) {
		var avail []int
		for _, i := range indices {
			if !idx.used[i] {
				avail = append(avail, i)
			}
		}
		if len(avail) == 1 {
			return avail[0], true
		}
		if allowDirFallback {
			for _, i := range avail {
				m := &idx.cands[i]
				if albumDirFor(m.Path) == relDir || filepath.Dir(m.Path) == pf.Track.FolderID {
					return i, true
				}
			}
		}
		return 0, false
	}

	for _, code := range pf.Track.ISRCJSON {
		code = strings.ToUpper(strings.TrimSpace(code))
		if code == "" {
			continue
		}
		if i, ok := matchFromList(idx.byISRC[code], true); ok {
			return pick(i)
		}
	}

	if pf.Track.MusicBrainzRecordingID != "" {
		if i, ok := matchFromList(idx.byMBZRec[pf.Track.MusicBrainzRecordingID], true); ok {
			return pick(i)
		}
	}
	if pf.Track.MusicBrainzTrackID != "" {
		if i, ok := matchFromList(idx.byMBZTrack[pf.Track.MusicBrainzTrackID], false); ok {
			return pick(i)
		}
	}

	if pf.Track.TrackNumber > 0 {
		wantAlbum := strings.ToLower(strings.TrimSpace(pf.Track.Album))
		if wantAlbum != "" {
			disc := pf.Track.DiscNumber
			if disc <= 0 {
				disc = 1
			}
			ak := trackPosKey{dir: relDir, disc: disc, trackNum: pf.Track.TrackNumber}
			for _, i := range idx.byAlbumDir[ak] {
				if idx.used[i] {
					continue
				}
				if strings.ToLower(strings.TrimSpace(idx.cands[i].Album)) == wantAlbum {
					return pick(i)
				}
			}
			fk := trackPosKey{dir: pf.Track.FolderID, disc: disc, trackNum: pf.Track.TrackNumber}
			for _, i := range idx.byFileDir[fk] {
				if idx.used[i] {
					continue
				}
				if strings.ToLower(strings.TrimSpace(idx.cands[i].Album)) == wantAlbum {
					return pick(i)
				}
			}
		}
	}

	return nil
}
