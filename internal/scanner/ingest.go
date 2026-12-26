package scanner

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strconv"

	"github.com/pulsar-dt/onzoku/internal/db"
	"github.com/pulsar-dt/onzoku/internal/types"
)

// IngestOne parses a single audio file and commits it to the library.
func (e *Engine) IngestOne(ctx context.Context, absPath string, libID int) (*ParsedFile, error) {
	return e.IngestOneWithID(ctx, absPath, libID, "")
}

// IngestOneWithID parses a single audio file and commits it to the library.
func (e *Engine) IngestOneWithID(ctx context.Context, absPath string, libID int, preserveTrackID string) (*ParsedFile, error) {
	e.ingestInFlight.Add(1)
	defer e.ingestInFlight.Add(-1)

	pf, err := parseFile(absPath)
	if err != nil {
		return nil, err
	}
	if preserveTrackID != "" {
		pf.Track.ID = preserveTrackID
	}
	if lrcPath, text, ok := readSidecarLRC(absPath); ok {
		pf.SidecarPath = lrcPath
		pf.SidecarText = text
	}
	e.maybeComputeReplayGain(ctx, pf)
	e.maybeExtractChapters(ctx, pf)

	if len(pf.ArtBytes) > 0 {
		artPath, err := extractArt(e.dataDir, pf.Track.ID, pf.ArtExt, pf.ArtBytes)
		if err != nil {
			if errors.Is(err, errInvalidCover) {
				e.log.Warn("scanner: skipping invalid embedded art", "track", pf.Track.ID, "err", err)
			} else {
				return nil, fmt.Errorf("extract art: %w", err)
			}
		} else {
			pf.Track.EmbedArtPath = artPath
		}
	}
	if len(pf.DiscArtBytes) > 0 {
		artPath, err := extractArt(e.dataDir, pf.Track.ID+"-disc", pf.DiscArtExt, pf.DiscArtBytes)
		if err != nil {
			if errors.Is(err, errInvalidCover) {
				e.log.Warn("scanner: skipping invalid embedded disc art", "track", pf.Track.ID, "err", err)
			} else {
				return nil, fmt.Errorf("extract disc art: %w", err)
			}
		} else {
			pf.Track.DiscArtPath = artPath
		}
	}

	e.writeMu.Lock()
	var oldAlbumID sql.NullString
	isUpdate := e.store.DB().QueryRowContext(ctx, `SELECT album_id FROM media_file WHERE id = ?`, pf.Track.ID).Scan(&oldAlbumID) == nil
	err = e.store.ExecTx(ctx, func(ts *db.Store) error {
		pf.Track.LibraryID = sql.NullInt64{Int64: int64(libID), Valid: true}
		seen := map[string]bool{}
		for _, a := range pf.Artists {
			if !seen[a.ID] {
				seen[a.ID] = true
				if err := ts.Scanner.UpsertArtist(ctx, a.ID, a.Name, a.SortName); err != nil {
					return err
				}
			}
			if a.MBZArtistID != "" {
				if err := ts.Scanner.SetArtistMBIDIfEmpty(ctx, a.ID, a.MBZArtistID); err != nil {
					return err
				}
			}
		}
		aa := pf.Album.AlbumArtist
		if len(pf.Album.Artists) > 0 {
			aa = pf.Album.Artists[0].Name
		}
		aaID := artistID(aa)
		if !seen[aaID] {
			if err := ts.Scanner.UpsertArtist(ctx, aaID, aa, stripLeadingArticle(aa)); err != nil {
				return err
			}
		}
		for _, a := range pf.Album.Artists {
			if !seen[a.ID] {
				seen[a.ID] = true
				if err := ts.Scanner.UpsertArtist(ctx, a.ID, a.Name, a.SortName); err != nil {
					return err
				}
			}
			if a.MBZArtistID != "" {
				if err := ts.Scanner.SetArtistMBIDIfEmpty(ctx, a.ID, a.MBZArtistID); err != nil {
					return err
				}
			}
		}
		if err := ts.Scanner.CreateAlbum(ctx, pf.Album.ID, libID, pf.Album.Name, pf.Album.SortName); err != nil {
			return err
		}
		if pf.SidecarText != "" {
			srcPath := pf.SidecarPath
			if srcPath == "" {
				srcPath = pf.Path + ".lrc"
			}
			entries := lyricsOf(pf.Track.Lyrics)
			entries = upsertEntry(entries, lyricSource(srcPath), pf.SidecarText)
			pf.Track.Lyrics = mustJSON(entries)
		}
		if err := ts.Scanner.UpsertTrack(ctx, pf.Track); err != nil {
			return err
		}
		if len(pf.Chapters) > 0 {
			if err := ts.Tracks.SetTrackChapters(ctx, pf.Track.ID, pf.Chapters); err != nil {
				return err
			}
		}
		roles := make([]db.ArtistRole, 0, len(pf.Artists))
		for _, a := range pf.Artists {
			roles = append(roles, db.ArtistRole{ArtistID: a.ID, Role: a.Role})
		}
		if err := ts.Scanner.SetTrackArtists(ctx, pf.Track.ID, roles); err != nil {
			return err
		}
		if err := ts.Scanner.UpsertScanFile(ctx, db.ScanFileRow{
			Path:  pf.Path,
			Type:  "audio",
			Mtime: pf.Mtime,
			Size:  pf.Track.Size,
		}); err != nil {
			return err
		}
		if err := ts.Scanner.SetScanFileMedia(ctx, pf.Path, pf.Track.ID); err != nil {
			return err
		}
		dir := filepath.Clean(filepath.Dir(absPath))
		parent := filepath.Dir(dir)
		name := filepath.Base(dir)
		if lib, lerr := ts.Core.GetLibrary(ctx, libID); lerr == nil && lib != nil && dir == filepath.Clean(lib.Path) {
			parent = ""
		} else if dir == parent {
			parent = ""
		}
		if err := ts.Scanner.UpsertFolder(ctx, dir, libID, parent, name); err != nil {
			return err
		}
		if isUpdate {
			_, _ = ts.Scanner.DeleteOrphanAlbums(ctx)
			_, _ = ts.Scanner.DeleteOrphanArtists(ctx)
		}
		return nil
	})
	if err == nil {
		e.recordIngested(absPath)
		if pf.SidecarPath != "" {
			e.recordIngested(pf.SidecarPath)
		}
	}
	e.writeMu.Unlock()
	if err == nil {
		if ferr := e.finalizeAlbum(ctx, pf.Album.ID, libID, pf); ferr != nil {
			e.log.Warn("ingest post-scan pass", "album", pf.Album.ID, "err", ferr)
		}
		if oldAlbumID.Valid && oldAlbumID.String != "" && oldAlbumID.String != pf.Album.ID {
			if ferr := e.finalizeAlbum(ctx, oldAlbumID.String, libID, nil); ferr != nil {
				e.log.Warn("ingest post-scan pass", "album", oldAlbumID.String, "err", ferr)
			}
		}
		if e.OnIngest != nil {
			e.OnIngest(pf)
		}
	}
	if err != nil {
		return nil, fmt.Errorf("ingest commit: %w", err)
	}
	return pf, nil
}

func (e *Engine) finalizeAlbum(ctx context.Context, albumID string, libID int, pf *ParsedFile) error {
	aggs, err := e.store.Scanner.AlbumAggForAlbum(ctx, albumID)
	if err != nil {
		return fmt.Errorf("album agg: %w", err)
	}
	if len(aggs) == 0 {
		return nil
	}
	a := aggs[0]

	artistModes, _ := groupNames(e.store.Scanner.AlbumArtistModesForAlbum(ctx, albumID))
	_, artistNames := groupNames(e.store.Scanner.AlbumMainArtistsForAlbum(ctx, albumID))
	genreModes, genreNames := groupNames(e.store.Scanner.AlbumGenreModesForAlbum(ctx, albumID))
	moods, err := e.store.Scanner.AlbumMoodsForAlbum(ctx, albumID)
	if err != nil {
		return fmt.Errorf("album moods: %w", err)
	}

	dateRelease := map[string]string{}
	if rows, e2 := e.store.Scanner.AlbumReleaseDateModesForAlbum(ctx, albumID); e2 == nil {
		dateRelease, _ = pickDateMode(rows, nil)
	}
	dateOriginal := map[string]string{}
	if rows, e2 := e.store.Scanner.AlbumOriginalDateModesForAlbum(ctx, albumID); e2 == nil {
		dateOriginal, _ = pickDateMode(rows, nil)
	}
	versionModes := map[string]string{}
	if rows, e2 := e.store.Scanner.AlbumVersionModesForAlbum(ctx, albumID); e2 == nil {
		versionModes, _ = groupNames(rows, nil)
	}
	rgidModes := map[string]string{}
	if rows, e2 := e.store.Scanner.AlbumReleaseGroupIDModesForAlbum(ctx, albumID); e2 == nil {
		rgidModes, _ = groupNames(rows, nil)
	}
	explicitModes := map[string]string{}
	if rows, e2 := e.store.Scanner.AlbumExplicitModesForAlbum(ctx, albumID); e2 == nil {
		explicitModes = rollupAlbumExplicit(rows)
	}

	names := artistNames[albumID]
	sort.Strings(names)
	albumArtist := artistModes[albumID]
	if albumArtist == "" && pf != nil {
		albumArtist = pf.Album.AlbumArtist
	}
	compilation := isVariousArtists(albumArtist)
	parts := splitAlbumArtistParts(albumArtist)
	if len(parts) == 0 {
		parts = []string{albumArtist}
	}
	displayArtist := albumArtist
	listArtists := names
	if len(parts) > 1 {
		listArtists = parts
		displayArtist = formatDisplayArtists(parts)
	}
	name := ""
	if pf != nil {
		name = pf.Album.Name
	}
	if name == "" {
		name = a.Name
	}
	if name == "" {
		name = albumID
	}
	agg := db.AlbumAgg{
		ID:              albumID,
		Name:            name,
		AlbumArtist:     albumArtist,
		AlbumArtistID:   artistID(parts[0]),
		DisplayArtist:   displayArtist,
		Compilation:     compilation,
		Genre:           genreModes[albumID],
		SongCount:       a.Count,
		Duration:        a.Duration,
		Size:            a.Size,
		MinYear:         a.MinYear,
		MaxYear:         a.MaxYear,
		OrderAlbumName:  name,
		OrderArtistName: parts[0],
		SortAlbumName:   stripLeadingArticle(name),
		SortArtistName:  stripLeadingArticle(parts[0]),
	}
	for _, n := range listArtists {
		agg.ArtistsJSON = append(agg.ArtistsJSON, types.ArtistID3{ID: artistID(n), Name: n, SortName: stripLeadingArticle(n)})
	}
	for _, gn := range genreNames[albumID] {
		agg.GenresJSON = append(agg.GenresJSON, types.ItemGenre{Name: gn})
	}
	agg.MoodsJSON = dedupStrings(moods)
	agg.ReleaseDate = dateRelease[albumID]
	agg.OriginalReleaseDate = dateOriginal[albumID]
	agg.Version = versionModes[albumID]
	agg.MBZReleaseGroupID = rgidModes[albumID]
	agg.ExplicitStatus = explicitModes[albumID]
	if labels, e2 := e.store.Scanner.AlbumLabelRowsForAlbum(ctx, albumID); e2 == nil {
		for _, l := range labels {
			agg.LabelsJSON = append(agg.LabelsJSON, types.RecordLabel{Name: l})
		}
	}
	if rts, e2 := e.store.Scanner.AlbumReleaseTypeRowsForAlbum(ctx, albumID); e2 == nil {
		for _, rt := range rts {
			agg.ReleaseTypesJSON = append(agg.ReleaseTypesJSON, rt)
		}
	}
	if tracks, err := e.store.Scanner.AlbumArtTracksForAlbum(ctx, albumID); err == nil && len(tracks) > 0 {
		agg.EmbedArtPath = tracks[0].EmbedArtPath
	}
	if rows, err := e.store.Scanner.AlbumReleaseIDModesForAlbum(ctx, albumID); err == nil && len(rows) > 0 {
		agg.MBZAlbumID = rows[0].Name
	}
	discSubs := map[int]string{}
	if rows, err := e.store.Scanner.AlbumDiscSubtitlesForAlbum(ctx, albumID); err != nil {
		e.log.Warn("scanner: album disc subtitles for album", "album", albumID, "err", err)
	} else {
		for _, r := range rows {
			if _, seen := discSubs[r.DiscNumber]; !seen {
				discSubs[r.DiscNumber] = r.Value
			}
		}
	}
	discArt := map[int]string{}
	if rows, err := e.store.Scanner.AlbumDiscArtForAlbum(ctx, albumID); err == nil {
		for _, r := range rows {
			if _, seen := discArt[r.DiscNumber]; !seen {
				discArt[r.DiscNumber] = r.Value
			}
		}
	}
	if len(discSubs) > 0 || len(discArt) > 0 {
		nums := map[int]bool{}
		for n := range discSubs {
			nums[n] = true
		}
		for n := range discArt {
			nums[n] = true
		}
		ns := make([]int, 0, len(nums))
		for n := range nums {
			ns = append(ns, n)
		}
		sort.Ints(ns)
		for _, n := range ns {
			dt := types.DiscTitle{Disc: n, Title: discSubs[n]}
			if p := discArt[n]; p != "" {
				dt.CoverArt = "al-" + albumID + "-d" + strconv.Itoa(n)
			}
			if dt.Title != "" || dt.CoverArt != "" {
				agg.DiscTitlesJSON = append(agg.DiscTitlesJSON, dt)
			}
		}
	}
	type artistDisambig struct {
		artistID string
		value    string
	}
	var disambigs []artistDisambig
	if rows, err := e.store.Scanner.ArtistDisambiguationModesForAlbum(ctx, albumID); err == nil {
		seen := map[string]bool{}
		for _, r := range rows {
			if seen[r.ArtistID] {
				continue
			}
			seen[r.ArtistID] = true
			disambigs = append(disambigs, artistDisambig{artistID: r.ArtistID, value: r.Value})
		}
	}

	var dir string
	var folderCount int
	var folderCountErr error
	if pf != nil && pf.Path != "" {
		dir = filepath.Dir(pf.Path)
		folderCount, folderCountErr = e.store.Scanner.MediaCountForFolder(ctx, dir)
	}

	e.writeMu.Lock()
	txErr := e.store.ExecTx(ctx, func(ts *db.Store) error {
		for _, p := range parts {
			if err := ts.Scanner.UpsertArtist(ctx, artistID(p), p, stripLeadingArticle(p)); err != nil {
				return err
			}
		}
		if err := ts.Scanner.FinalizeAlbum(ctx, &agg); err != nil {
			return err
		}
		for _, d := range disambigs {
			_ = ts.Scanner.SetArtistDisambiguation(ctx, d.artistID, d.value)
		}
		if dir != "" && folderCountErr == nil {
			_ = ts.Scanner.SetFolderCount(ctx, dir, folderCount)
		}
		songs, size, dur, err := ts.Scanner.LibraryMediaStats(ctx, libID)
		if err != nil {
			return fmt.Errorf("library stats: %w", err)
		}
		artists, err := ts.Scanner.LibraryArtistCount(ctx, libID)
		if err != nil {
			return fmt.Errorf("library artists: %w", err)
		}
		albums, err := ts.Scanner.CountAlbumsForLibrary(ctx, libID)
		if err != nil {
			return fmt.Errorf("library albums: %w", err)
		}
		return ts.Scanner.SetLibraryTotals(ctx, libID, songs, albums, artists, size, dur)
	})
	e.writeMu.Unlock()
	if txErr != nil {
		return txErr
	}

	e.fillAlbumReplayGain(ctx, albumID)
	if err := e.resolveAlbumCover(ctx, albumID); err != nil {
		return err
	}
	e.setArtistCoverForAlbum(ctx, albumID)
	return nil
}

func (e *Engine) setArtistCoverForAlbum(ctx context.Context, albumID string) {
	rows, err := e.store.Scanner.ArtistCoverModesForAlbum(ctx, albumID)
	if err != nil {
		return
	}
	best := map[string]string{}
	for _, r := range rows {
		if _, ok := best[r.ArtistID]; !ok {
			best[r.ArtistID] = r.Cover
		}
	}
	type coverUpdate struct {
		id    string
		cover string
	}
	var updates []coverUpdate
	for id, cover := range best {
		if fileExists(cover) {
			updates = append(updates, coverUpdate{id: id, cover: cover})
		}
	}
	if len(updates) == 0 {
		return
	}
	e.writeMu.Lock()
	_ = e.store.ExecTx(ctx, func(ts *db.Store) error {
		for _, u := range updates {
			_ = ts.Scanner.SetArtistCover(ctx, u.id, u.cover)
		}
		return nil
	})
	e.writeMu.Unlock()
}
