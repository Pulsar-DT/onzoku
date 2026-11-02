// Package scanner implements the M1 library scanner (docs/milestones/
// m1-scanner.md): walk → stat (manifest) → parse → batched commit, with
// persisted progress and restart-consistent state. Full scans only;
// incremental diff is M2.
package scanner

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/ctag07/Lyra/internal/db"
	"github.com/ctag07/Lyra/internal/types"
)

const (
	commitBatchSize  = 50 // m1-scanner.md §3.3: batches ~50
	manifestBatch    = 500
	maxScanErrors    = 100
	artDirName       = "art"
	variousArtists   = "Various Artists"
)

// Engine drives full scans over the configured library paths.
type Engine struct {
	store   *db.Store
	paths   []string
	workers int
	dataDir string
	log     *slog.Logger

	mu         sync.Mutex
	activeID   int
	activeWait chan struct{}
}

// New creates a scanner engine. workers <= 0 means CPU count.
func New(store *db.Store, paths []string, workers int, dataDir string, log *slog.Logger) *Engine {
	if workers <= 0 {
		workers = runtime.NumCPU()
	}
	if log == nil {
		log = slog.Default()
	}
	return &Engine{store: store, paths: paths, workers: workers, dataDir: dataDir, log: log}
}

// RecoverOrphans marks stale 'scanning' rows interrupted (process died
// mid-scan; M1 does not resume) and clears the library scan flag.
func (e *Engine) RecoverOrphans(ctx context.Context) (int64, error) {
	n, err := e.store.Scanner.InterruptOrphans(ctx, time.Now())
	if err != nil {
		return 0, err
	}
	if n > 0 {
		e.log.Info("marked interrupted scan(s) from previous boot", "count", n)
	}
	return n, e.store.Scanner.ResetLibraryFlags(ctx)
}

// Start begins a full scan in the background. Idempotent: if a scan is
// already running it returns that scan's id (m1-scanner.md §3).
func (e *Engine) Start(ctx context.Context) (int, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.activeID != 0 {
		return e.activeID, nil
	}
	id, err := e.store.Scanner.InsertScanRow(ctx, time.Now())
	if err != nil {
		return 0, fmt.Errorf("insert scan row: %w", err)
	}
	e.activeID = id
	e.activeWait = make(chan struct{})
	go e.run(id)
	e.log.Info("scan started", "id", id, "libraries", e.paths)
	return id, nil
}

// Wait blocks until scan id finishes (test/conformance helper).
func (e *Engine) Wait(id int) {
	e.mu.Lock()
	ch := e.activeWait
	e.mu.Unlock()
	if ch != nil {
		<-ch
	}
}

// Running reports whether a scan is in flight.
func (e *Engine) Running() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.activeID != 0
}

// Status builds the extended ScanStatus (m1-scanner.md §3).
func (e *Engine) Status(ctx context.Context) (*types.ScanStatus, error) {
	rec, err := e.store.Scanner.GetLatestScan(ctx)
	if err != nil {
		return nil, err
	}
	count, err := e.store.Scanner.CountMediaFiles(ctx)
	if err != nil {
		return nil, err
	}
	st := &types.ScanStatus{Count: count}
	if rec == nil {
		return st, nil
	}
	st.Errors = parseErrors(rec.ErrorsJSON)
	if rec.Status == "scanning" {
		st.Scanning = true
		st.Phase = rec.Phase
		st.Processed = rec.Processed
		st.Total = rec.Total
		return st, nil
	}
	// finished: report lastScan + back-compat count
	if rec.FinishedAt.Valid {
		st.LastScan = rec.FinishedAt.Time.UTC().Format(time.RFC3339)
	} else if t, err := e.store.Scanner.MaxLibraryScanAt(ctx); err == nil && t.Valid {
		st.LastScan = t.Time.UTC().Format(time.RFC3339)
	}
	return st, nil
}

func parseErrors(b []byte) []string {
	var out []string
	if len(b) == 0 {
		return nil
	}
	if err := json.Unmarshal(b, &out); err != nil {
		return nil
	}
	return out
}

// run is the full scan: walk+manifest → parse → delete → finalize.
func (e *Engine) run(id int) {
	ctx := context.Background()
	defer func() {
		e.mu.Lock()
		e.activeID = 0
		wait := e.activeWait
		e.mu.Unlock()
		close(wait)
	}()

	walkStart := time.Now()
	walk, err := e.walk(ctx, id)
	walkDur := time.Since(walkStart)
	if err != nil {
		e.log.Error("scan walk failed", "id", id, "err", err)
		e.failScan(ctx, id, fmt.Sprintf("walk: %v", err))
		return
	}
	e.log.Info("scan walk complete", "id", id, "audio", len(walk.audio), "files", walk.fileCount, "walk_ms", walkDur.Milliseconds())
	if err := e.store.Scanner.MarkWalkDone(ctx, id, len(walk.audio)); err != nil {
		e.log.Error("mark walk done", "err", err)
	}

	albums := map[string]AlbumRef{} // album id → tag-derived identity
	errs := &scanErrors{}
	parseStart := time.Now()
	commitDur, err := e.parse(ctx, id, walk, errs, albums)
	if err != nil {
		e.log.Error("scan parse failed", "id", id, "err", err)
		// A failed commit batch means its files were not stored; record
		// it so getScanStatus shows why (M1 still completes the scan).
		errs.add("commit: " + err.Error())
	}
	parseDur := time.Since(parseStart)

	// Deletion: media_file rows whose path left the manifest.
	removed, err := e.deleteStale(ctx, walk)
	if err != nil {
		e.log.Error("delete stale rows", "err", err)
	} else {
		e.log.Info("stale rows deleted", "tracks", removed)
	}

	if err := e.finalize(ctx, id, walk, errs, albums); err != nil {
		e.log.Error("scan finalize failed", "id", id, "err", err)
	} else {
		e.log.Info("scan complete", "id", id, "audio", len(walk.audio), "errors", errs.len(),
			"walk_ms", walkDur.Milliseconds(), "parse_ms", parseDur.Milliseconds(),
			"commit_ms", commitDur.Milliseconds())
	}
}

// failScan records a fatal scan error and marks the row interrupted.
func (e *Engine) failScan(ctx context.Context, id int, msg string) {
	_ = e.store.Scanner.SetErrors(ctx, id, mustJSON([]string{msg}))
	_ = e.store.Scanner.InterruptScan(ctx, id, time.Now())
}

// --- walk + manifest ---

type walkResult struct {
	audio     []string
	fileCount int
	files     map[string]bool // all walked files (manifest keep set)
	dirs      map[string]bool // walked directories (folder keep set)
	dirCounts map[string]int  // audio files directly in dir
	libRoots  map[string]int  // library root path → library id
}

func (e *Engine) walk(ctx context.Context, scanID int) (*walkResult, error) {
	res := &walkResult{dirs: map[string]bool{}, dirCounts: map[string]int{}, libRoots: map[string]int{}, files: map[string]bool{}}

	// Grant every user access to each library row we upsert (M1 is
	// single-status over the configured set).
	users, err := e.store.Users.GetAllUsers(ctx)
	if err != nil {
		return nil, fmt.Errorf("list users: %w", err)
	}

	manifest := make([]db.ScanFileRow, 0, manifestBatch)
	flush := func() error {
		if len(manifest) == 0 {
			return nil
		}
		rows := manifest
		manifest = make([]db.ScanFileRow, 0, manifestBatch)
		return e.store.ExecTx(ctx, func(ts *db.Store) error {
			for _, row := range rows {
				if err := ts.Scanner.UpsertScanFile(ctx, row); err != nil {
					return err
				}
			}
			return nil
		})
	}

	for _, p := range e.paths {
		abs, err := filepath.Abs(p)
		if err != nil {
			return nil, fmt.Errorf("abs %q: %w", p, err)
		}
		info, err := os.Stat(abs)
		if err != nil {
			e.log.Warn("library path missing, skipping", "path", abs, "err", err)
			continue
		}
		if !info.IsDir() {
			e.log.Warn("library path is not a directory, skipping", "path", abs)
			continue
		}
		libID, err := e.store.Scanner.UpsertLibrary(ctx, filepath.Base(abs), abs)
		if err != nil {
			return nil, fmt.Errorf("upsert library %q: %w", abs, err)
		}
		for _, u := range users {
			if err := e.store.Users.GrantLibraryAccess(ctx, u.ID, libID); err != nil {
				return nil, fmt.Errorf("grant library access: %w", err)
			}
		}
		res.libRoots[abs] = libID
		if err := e.store.Scanner.FlagLibraryScanning(ctx, libID); err != nil {
			e.log.Warn("flag library scanning", "lib", libID, "err", err)
		}

		walkErr := filepath.WalkDir(abs, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				if os.IsNotExist(err) {
					return nil // deleted mid-walk
				}
				return err
			}
			name := d.Name()
			if strings.HasPrefix(name, ".") {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			if d.IsDir() {
				res.dirs[path] = true
				parent := ""
				if path != abs {
					parent = filepath.Dir(path)
				}
				if err := e.store.Scanner.UpsertFolder(ctx, path, libID, parent, name); err != nil {
					return fmt.Errorf("upsert folder %q: %w", path, err)
				}
				return nil
			}
			fi, err := d.Info()
			if err != nil {
				return nil // vanished mid-walk
			}
			ext := strings.TrimPrefix(strings.ToLower(filepath.Ext(path)), ".")
			res.fileCount++
			res.files[path] = true
			manifest = append(manifest, db.ScanFileRow{
				Path:  path,
				Type:  Classify(ext),
				Mtime: fi.ModTime().Unix(),
				Size:  fi.Size(),
			})
			if len(manifest) >= manifestBatch {
				if err := flush(); err != nil {
					return fmt.Errorf("manifest flush: %w", err)
				}
			}
			if Classify(ext) == "audio" {
				res.audio = append(res.audio, path)
				res.dirCounts[filepath.Dir(path)]++
			}
			return nil
		})
		if walkErr != nil {
			return nil, fmt.Errorf("walk %q: %w", abs, walkErr)
		}
	}
	if err := flush(); err != nil {
		return nil, err
	}
	return res, nil
}

// --- parse ---

type scanErrors struct {
	mu   sync.Mutex
	list []string
}

func (s *scanErrors) add(msg string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.list) < maxScanErrors {
		s.list = append(s.list, msg)
	}
}

func (s *scanErrors) len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.list)
}

func (s *scanErrors) snapshot() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, len(s.list))
	copy(out, s.list)
	return out
}

// parse runs the worker pool and batched commits. It returns the total
// time spent inside commit batches (serial single-writer work, exposed
// in the scan-complete log so parse vs commit bottlenecks are visible).
func (e *Engine) parse(ctx context.Context, id int, walk *walkResult, errs *scanErrors, albums map[string]AlbumRef) (time.Duration, error) {
	jobs := make(chan string, e.workers*2)
	type result struct {
		path string
		pf   *ParsedFile
		err  error
	}
	results := make(chan result, e.workers*2)

	var wg sync.WaitGroup
	for i := 0; i < e.workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for path := range jobs {
				pf, err := parseFile(path)
				results <- result{path: path, pf: pf, err: err}
			}
		}()
	}
	go func() {
		wg.Wait()
		close(results)
	}()

	var commitNanos int64
	commit := func(batch []*ParsedFile) error {
		start := time.Now()
		defer func() { commitNanos += time.Since(start).Nanoseconds() }()
		if len(batch) > 0 {
			err := e.store.ExecTx(ctx, func(ts *db.Store) error {
				for _, pf := range batch {
					libID := libForPath(walk.libRoots, pf.Path)
					pf.Track.LibraryID = sql.NullInt64{Int64: int64(libID), Valid: true}
					// artist rows (track artists + album artist)
					seen := map[string]bool{}
					for _, a := range pf.Artists {
						if !seen[a.ID] {
							seen[a.ID] = true
							if err := ts.Scanner.UpsertArtist(ctx, a.ID, a.Name, a.SortName); err != nil {
								return err
							}
						}
					}
					aa := pf.Album.AlbumArtist
					aaID := artistID(aa)
					if !seen[aaID] {
						if err := ts.Scanner.UpsertArtist(ctx, aaID, aa, stripLeadingArticle(aa)); err != nil {
							return err
						}
					}
					if err := ts.Scanner.CreateAlbum(ctx, pf.Album.ID, libID, pf.Album.Name, pf.Album.SortName); err != nil {
						return err
					}
					// embedded art → $DATA/art/<trackID>.<ext> (stable path)
					if len(pf.ArtBytes) > 0 {
						artPath, err := extractArt(e.dataDir, pf.Track.ID, pf.ArtExt, pf.ArtBytes)
						if err != nil {
							return fmt.Errorf("extract art: %w", err)
						}
						pf.Track.EmbedArtPath = artPath
					}
					if err := ts.Scanner.UpsertTrack(ctx, pf.Track); err != nil {
						return err
					}
					roles := make([]db.ArtistRole, 0, len(pf.Artists))
					for _, a := range pf.Artists {
						roles = append(roles, db.ArtistRole{ArtistID: a.ID, Role: a.Role})
					}
					if err := ts.Scanner.SetTrackArtists(ctx, pf.Track.ID, roles); err != nil {
						return err
					}
					if err := ts.Scanner.SetScanFileMedia(ctx, pf.Path, pf.Track.ID); err != nil {
						return err
					}
				}
				return nil
			})
			if err != nil {
				return err
			}
			for _, pf := range batch {
				albums[pf.Album.ID] = pf.Album
			}
		}
		if err := e.store.Scanner.BumpProcessed(ctx, id, len(batch)); err != nil {
			return err
		}
		return nil
	}

	batch := make([]*ParsedFile, 0, commitBatchSize)
	flushBatch := func() error {
		if err := commit(batch); err != nil {
			return err
		}
		batch = make([]*ParsedFile, 0, commitBatchSize)
		return nil
	}

	go func() {
		for _, path := range walk.audio {
			jobs <- path
		}
		close(jobs)
	}()

	var lastErr error
	for r := range results {
		if r.err != nil {
			msg := fmt.Sprintf("%s: %v", r.path, r.err)
			errs.add(msg)
			_ = e.store.Scanner.SetErrors(ctx, id, mustJSON(errs.snapshot()))
			continue
		}
		batch = append(batch, r.pf)
		if len(batch) >= commitBatchSize {
			if err := flushBatch(); err != nil {
				lastErr = err
				break
			}
		}
	}
	if lastErr == nil {
		lastErr = flushBatch()
	}
	return time.Duration(commitNanos), lastErr
}

// libForPath maps a file path to its library id by longest root prefix.
func libForPath(roots map[string]int, path string) int {
	best := 0
	bestLen := -1
	for root, id := range roots {
		if strings.HasPrefix(path, root+string(filepath.Separator)) || path == root {
			if len(root) > bestLen {
				best, bestLen = id, len(root)
			}
		}
	}
	return best
}

// extractArt writes embedded art to $DATA/art/<trackID>.<ext>.
func extractArt(dataDir, trackID, ext string, data []byte) (string, error) {
	dir := filepath.Join(dataDir, artDirName)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	p := filepath.Join(dir, trackID+"."+ext)
	if err := os.WriteFile(p, data, 0o644); err != nil {
		return "", err
	}
	return p, nil
}

// --- deletion (m1-scanner.md §3.4) ---

func (e *Engine) deleteStale(ctx context.Context, walk *walkResult) (int, error) {
	audioSet := make(map[string]bool, len(walk.audio))
	for _, p := range walk.audio {
		audioSet[p] = true
	}
	tracks, err := e.store.Scanner.ListTrackPaths(ctx)
	if err != nil {
		return 0, err
	}
	var removed int
	manifestRemoved := int64(0)
	err = e.store.ExecTx(ctx, func(ts *db.Store) error {
		for id, p := range tracks {
			if audioSet[p] {
				continue
			}
			if err := ts.Scanner.DeleteTrack(ctx, id); err != nil {
				return err
			}
			removed++
		}
		var merr error
		manifestRemoved, merr = ts.Scanner.DeleteScanFilesNotIn(ctx, walk.files)
		if merr != nil {
			return merr
		}
		if _, err := ts.Scanner.DeleteFoldersNotIn(ctx, walk.dirs); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	if manifestRemoved > 0 {
		e.log.Info("stale manifest rows deleted", "files", manifestRemoved)
	}
	// Orphaned albums/artists.
	if _, err := e.store.Scanner.DeleteOrphanAlbums(ctx); err != nil {
		return removed, err
	}
	if _, err := e.store.Scanner.DeleteOrphanArtists(ctx); err != nil {
		return removed, err
	}
	return removed, nil
}

// --- finalize ---

func (e *Engine) finalize(ctx context.Context, id int, walk *walkResult, errs *scanErrors, albums map[string]AlbumRef) error {
	now := time.Now()

	// Per-album aggregates.
	aggs, err := e.store.Scanner.AlbumAggRows(ctx)
	if err != nil {
		return err
	}
	artistModes, _ := groupNames(e.store.Scanner.AlbumArtistModes(ctx))
	// Distinct main (role='') track artists per album: feeds the album's
	// artists_json and the compilation heuristic (an album with more than
	// one distinct track artist is a compilation; featured artists don't
	// count).
	_, artistNames := groupNames(e.store.Scanner.AlbumMainArtists(ctx))
	genreModes, genreNames := groupNames(e.store.Scanner.AlbumGenreModes(ctx))
	moods, err := e.store.Scanner.AlbumMoodsRows(ctx)
	if err != nil {
		return err
	}
	artFirst := map[string]db.AlbumArtTrack{}
	if tracks, err := e.store.Scanner.AlbumArtTracks(ctx); err == nil {
		for _, t := range tracks { // ordered by album, track_number, path
			if _, ok := artFirst[t.AlbumID]; !ok {
				artFirst[t.AlbumID] = t
			}
		}
	}

	for _, a := range aggs {
		ref := albums[a.AlbumID]
		names := artistNames[a.AlbumID]
		sort.Strings(names)
		albumArtist := artistModes[a.AlbumID]
		compilation := len(names) > 1
		if compilation {
			albumArtist = variousArtists
		}
		if albumArtist == "" {
			albumArtist = ref.AlbumArtist
		}
		if ref.Name == "" {
			ref = AlbumRef{ID: a.AlbumID, Name: a.AlbumID}
		}
		// The display album artist (e.g. a synthesized "Various Artists"
		// for compilations) must exist as an artist row: album has an FK
		// to it. UpsertArtist is idempotent.
		if err := e.store.Scanner.UpsertArtist(ctx, artistID(albumArtist), albumArtist, stripLeadingArticle(albumArtist)); err != nil {
			return err
		}
		agg := db.AlbumAgg{
			ID:              a.AlbumID,
			Name:            ref.Name,
			AlbumArtist:     albumArtist,
			AlbumArtistID:   artistID(albumArtist),
			DisplayArtist:   albumArtist,
			Compilation:     compilation,
			Genre:           genreModes[a.AlbumID],
			SongCount:       a.Count,
			Duration:        a.Duration,
			Size:            a.Size,
			MinYear:         a.MinYear,
			MaxYear:         a.MaxYear,
			OrderAlbumName:  ref.Name,
			OrderArtistName: albumArtist,
			SortAlbumName:   stripLeadingArticle(ref.Name),
			SortArtistName:  stripLeadingArticle(albumArtist),
		}
		for _, n := range names {
			agg.ArtistsJSON = append(agg.ArtistsJSON, types.ArtistID3{ID: artistID(n), Name: n, SortName: stripLeadingArticle(n)})
		}
		for _, gn := range genreNames[a.AlbumID] {
			agg.GenresJSON = append(agg.GenresJSON, types.ItemGenre{Name: gn})
		}
		agg.MoodsJSON = dedupStrings(moods[a.AlbumID])
		if t, ok := artFirst[a.AlbumID]; ok {
			agg.EmbedArtPath = t.EmbedArtPath
		}
		if err := e.store.Scanner.FinalizeAlbum(ctx, &agg); err != nil {
			return err
		}
	}

	// Folder counts (audio files directly in each walked directory).
	for dir, n := range walk.dirCounts {
		_ = e.store.Scanner.SetFolderCount(ctx, dir, n)
	}
	for dir := range walk.dirs {
		if _, ok := walk.dirCounts[dir]; !ok {
			_ = e.store.Scanner.SetFolderCount(ctx, dir, 0)
		}
	}

	// Artist cover fallback: first embedded-art file per artist.
	if ids, err := e.store.Scanner.ListArtistIDs(ctx); err == nil {
		for _, id := range ids {
			if art, err := e.store.Scanner.FirstArtByArtist(ctx, id); err == nil && art != "" {
				_ = e.store.Scanner.SetArtistCover(ctx, id, art)
			}
		}
	}

	// Library stats.
	songs, size, dur, err := e.store.Scanner.MediaStats(ctx)
	if err != nil {
		return err
	}
	artists, err := e.store.Scanner.CountArtistsReferenced(ctx)
	if err != nil {
		return err
	}
	for root, libID := range walk.libRoots {
		albumCount, err := e.store.Scanner.CountAlbumsForLibrary(ctx, libID)
		if err != nil {
			return err
		}
		_ = root
		if err := e.store.Scanner.SetLibraryStats(ctx, libID, now, false, songs, albumCount, artists, size, dur); err != nil {
			return err
		}
	}

	// Close the scan row.
	if len(errs.snapshot()) > 0 {
		_ = e.store.Scanner.SetErrors(ctx, id, mustJSON(errs.snapshot()))
	}
	return e.store.Scanner.Complete(ctx, id, now)
}

// --- helpers ---

func mustJSON(v any) []byte {
	b, _ := json.Marshal(v)
	return b
}

func dedupStrings(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

// groupNames reduces (album_id, name, count) rows into two maps per
// album: the mode name (highest count; ties broken alphabetically) and
// the full set of distinct names.
func groupNames(rows []db.NameCount, err error) (modes map[string]string, all map[string][]string) {
	modes = map[string]string{}
	all = map[string][]string{}
	if err != nil || len(rows) == 0 {
		return modes, all
	}
	best := map[string]*db.NameCount{}
	for i := range rows {
		r := &rows[i]
		if !contains(all[r.AlbumID], r.Name) {
			all[r.AlbumID] = append(all[r.AlbumID], r.Name)
		}
		cur, ok := best[r.AlbumID]
		if !ok || r.Count > cur.Count || (r.Count == cur.Count && r.Name < cur.Name) {
			best[r.AlbumID] = r
		}
	}
	for id, r := range best {
		modes[id] = r.Name
	}
	return modes, all
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}
