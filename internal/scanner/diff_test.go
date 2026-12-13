package scanner

import (
	"reflect"
	"testing"

	"github.com/rapidfuge/onzoku/internal/db"
)

func srow(path, typ string, mtime, size int64, hash, mediaID string) db.ScanFileRow {
	return db.ScanFileRow{Path: path, Type: typ, Mtime: mtime, Size: size, Hash: hash, MediaFileID: mediaID}
}

func TestDiffFirstScan(t *testing.T) {
	plan := diff(nil, []db.ScanFileRow{
		srow("/lib/a.flac", "audio", 100, 10, "", ""),
		srow("/lib/b.flac", "audio", 100, 20, "", ""),
		srow("/lib/a.flac.lrc", "lrc", 100, 5, "", ""),
		srow("/lib/cover.jpg", "art", 100, 30, "", ""),
	}, map[string]string{})

	if !reflect.DeepEqual(plan.Add, []string{"/lib/a.flac", "/lib/b.flac"}) {
		t.Errorf("Add = %v", plan.Add)
	}
	if len(plan.Lyrics) != 1 || plan.Lyrics[0].Lrc != "/lib/a.flac.lrc" || !plan.Lyrics[0].Present || plan.Lyrics[0].Track != "/lib/a.flac" {
		t.Errorf("Lyrics = %+v", plan.Lyrics)
	}
	if len(plan.Cover) != 1 || plan.Cover[0].Kind != WorkCover || plan.Cover[0].Path != "/lib/cover.jpg" || !plan.Cover[0].Present {
		t.Errorf("Cover = %+v", plan.Cover)
	}
	if plan.Skipped != 0 || len(plan.Reparse) != 0 || len(plan.Delete) != 0 || len(plan.Move) != 0 || len(plan.Ambiguous) != 0 {
		t.Errorf("unexpected plan: %+v", plan)
	}
}

func TestDiffNoChangeSkipsAll(t *testing.T) {
	rows := []db.ScanFileRow{
		srow("/lib/a.flac", "audio", 100, 10, "", "t-a"),
		srow("/lib/b.ogg", "audio", 200, 20, "", "t-b"),
		srow("/lib/cover.jpg", "art", 100, 30, "", ""),
	}
	plan := diff(rows, rows, map[string]string{})
	if plan.Skipped != 2 {
		t.Errorf("Skipped = %d, want 2", plan.Skipped)
	}
	if plan.total() != 0 {
		t.Errorf("work items = %d, want 0: %+v", plan.total(), plan)
	}
}

func TestDiffModifiedReparses(t *testing.T) {
	old := []db.ScanFileRow{srow("/lib/a.flac", "audio", 100, 10, "", "t-a")}
	plan := diff(old, []db.ScanFileRow{srow("/lib/a.flac", "audio", 101, 10, "", "t-a")}, map[string]string{})
	if !reflect.DeepEqual(plan.Reparse, []string{"/lib/a.flac"}) {
		t.Errorf("Reparse = %v", plan.Reparse)
	}
	plan = diff(old, []db.ScanFileRow{srow("/lib/a.flac", "audio", 100, 11, "", "t-a")}, map[string]string{})
	if !reflect.DeepEqual(plan.Reparse, []string{"/lib/a.flac"}) {
		t.Errorf("Reparse = %v", plan.Reparse)
	}
}

func TestDiffDeleted(t *testing.T) {
	old := []db.ScanFileRow{
		srow("/lib/gone.flac", "audio", 100, 10, "", "t-gone"),
		srow("/lib/keep.flac", "audio", 100, 10, "", "t-keep"),
	}
	new := []db.ScanFileRow{srow("/lib/keep.flac", "audio", 100, 10, "", "t-keep")}
	plan := diff(old, new, map[string]string{})
	if len(plan.Delete) != 1 || plan.Delete[0].Path != "/lib/gone.flac" || plan.Delete[0].TrackID != "t-gone" {
		t.Errorf("Delete = %+v", plan.Delete)
	}
	if plan.Skipped != 1 {
		t.Errorf("Skipped = %d, want 1", plan.Skipped)
	}
}

func TestDiffMoveUnambiguous(t *testing.T) {
	old := []db.ScanFileRow{srow("/lib/old/x.flac", "audio", 100, 10, "", "t-x")}
	new := []db.ScanFileRow{srow("/lib/new/x.flac", "audio", 100, 10, "", "")}
	plan := diff(old, new, map[string]string{})
	if len(plan.Move) != 1 || plan.Move[0].Path != "/lib/new/x.flac" || plan.Move[0].TrackID != "t-x" {
		t.Errorf("Move = %+v", plan.Move)
	}
	if len(plan.Add) != 0 || len(plan.Delete) != 0 || len(plan.Ambiguous) != 0 {
		t.Errorf("unexpected: %+v", plan)
	}
}

func TestDiffMoveAmbiguous(t *testing.T) {
	old := []db.ScanFileRow{
		srow("/lib/a1.flac", "audio", 100, 10, "h1", "t1"),
		srow("/lib/a2.flac", "audio", 100, 10, "h2", "t2"),
	}
	new := []db.ScanFileRow{
		srow("/lib/b1.flac", "audio", 100, 10, "", ""),
		srow("/lib/b2.flac", "audio", 100, 10, "", ""),
	}
	plan := diff(old, new, map[string]string{})
	if len(plan.Ambiguous) != 1 {
		t.Fatalf("Ambiguous = %d, want 1: %+v", len(plan.Ambiguous), plan)
	}
	g := plan.Ambiguous[0]
	if len(g.Gone) != 2 || len(g.Appear) != 2 {
		t.Fatalf("group = %+v", g)
	}
	if g.Gone[0].Path != "/lib/a1.flac" || g.Gone[1].Path != "/lib/a2.flac" {
		t.Errorf("Gone order = %+v", g.Gone)
	}
	if g.Appear[0] != "/lib/b1.flac" || g.Appear[1] != "/lib/b2.flac" {
		t.Errorf("Appear order = %+v", g.Appear)
	}
}

func TestDiffDeleteUsesTracksMap(t *testing.T) {
	old := []db.ScanFileRow{srow("/lib/gone.flac", "audio", 100, 10, "", "")}
	plan := diff(old, nil, map[string]string{"/lib/gone.flac": "t-mapped"})
	if len(plan.Delete) != 1 || plan.Delete[0].TrackID != "t-mapped" {
		t.Errorf("Delete = %+v", plan.Delete)
	}
}

func TestDiffLrcSidecarLifecycle(t *testing.T) {
	baseOld := []db.ScanFileRow{srow("/lib/a.flac", "audio", 100, 10, "", "t-a")}
	baseNew := []db.ScanFileRow{srow("/lib/a.flac", "audio", 100, 10, "", "t-a")}
	lrc := srow("/lib/a.flac.lrc", "lrc", 100, 5, "", "")

	plan := diff(baseOld, append(append([]db.ScanFileRow{}, baseNew...), lrc), map[string]string{})
	if len(plan.Lyrics) != 1 || !plan.Lyrics[0].Present {
		t.Errorf("appeared: %+v", plan.Lyrics)
	}

	plan = diff(append(baseOld, lrc), append(append([]db.ScanFileRow{}, baseNew...), lrc), map[string]string{})
	if len(plan.Lyrics) != 0 {
		t.Errorf("unchanged: %+v", plan.Lyrics)
	}

	changed := lrc
	changed.Mtime = 101
	plan = diff(append(baseOld, lrc), append(append([]db.ScanFileRow{}, baseNew...), changed), map[string]string{})
	if len(plan.Lyrics) != 1 || !plan.Lyrics[0].Present {
		t.Errorf("edited: %+v", plan.Lyrics)
	}

	plan = diff(append(baseOld, lrc), baseNew, map[string]string{})
	if len(plan.Lyrics) != 1 || plan.Lyrics[0].Present {
		t.Errorf("deleted: %+v", plan.Lyrics)
	}

	plan = diff(append(baseOld, lrc), nil, map[string]string{})
	if len(plan.Lyrics) != 0 {
		t.Errorf("audio gone: %+v", plan.Lyrics)
	}
}

func TestDiffStemLrcSidecarLifecycle(t *testing.T) {
	baseOld := []db.ScanFileRow{srow("/lib/a.flac", "audio", 100, 10, "", "t-a")}
	baseNew := []db.ScanFileRow{srow("/lib/a.flac", "audio", 100, 10, "", "t-a")}
	lrc := srow("/lib/a.lrc", "lrc", 100, 5, "", "")

	plan := diff(baseOld, append(append([]db.ScanFileRow{}, baseNew...), lrc), map[string]string{})
	if len(plan.Lyrics) != 1 || !plan.Lyrics[0].Present || plan.Lyrics[0].Lrc != "/lib/a.lrc" || plan.Lyrics[0].Track != "/lib/a.flac" {
		t.Errorf("appeared: %+v", plan.Lyrics)
	}

	plan = diff(append(baseOld, lrc), append(append([]db.ScanFileRow{}, baseNew...), lrc), map[string]string{})
	if len(plan.Lyrics) != 0 {
		t.Errorf("unchanged: %+v", plan.Lyrics)
	}

	changed := lrc
	changed.Mtime = 101
	plan = diff(append(baseOld, lrc), append(append([]db.ScanFileRow{}, baseNew...), changed), map[string]string{})
	if len(plan.Lyrics) != 1 || !plan.Lyrics[0].Present || plan.Lyrics[0].Lrc != "/lib/a.lrc" || plan.Lyrics[0].Track != "/lib/a.flac" {
		t.Errorf("edited: %+v", plan.Lyrics)
	}

	plan = diff(append(baseOld, lrc), baseNew, map[string]string{})
	if len(plan.Lyrics) != 1 || plan.Lyrics[0].Present || plan.Lyrics[0].Lrc != "/lib/a.lrc" || plan.Lyrics[0].Track != "/lib/a.flac" {
		t.Errorf("deleted: %+v", plan.Lyrics)
	}

	plan = diff(append(baseOld, lrc), nil, map[string]string{})
	if len(plan.Lyrics) != 0 {
		t.Errorf("audio gone: %+v", plan.Lyrics)
	}
}

func TestDiffLrcWithoutAudio(t *testing.T) {
	plan := diff(nil, []db.ScanFileRow{srow("/lib/notes.txt.lrc", "lrc", 100, 5, "", "")}, map[string]string{})
	if len(plan.Lyrics) != 0 {
		t.Errorf("Lyrics = %+v", plan.Lyrics)
	}
}

func TestDiffNonCoverArtIgnored(t *testing.T) {
	old := []db.ScanFileRow{srow("/lib/back.jpg", "art", 100, 30, "", "")}
	new := []db.ScanFileRow{srow("/lib/back.jpg", "art", 101, 31, "", "")}
	plan := diff(old, new, map[string]string{})
	if plan.total() != 0 {
		t.Errorf("work items = %+v", plan)
	}
}

func TestDiffCoverArtLifecycle(t *testing.T) {
	audio := srow("/lib/album/a.flac", "audio", 100, 10, "", "t-a")
	cover := srow("/lib/album/cover.jpg", "art", 100, 30, "", "")

	// Appeared
	plan := diff([]db.ScanFileRow{audio}, []db.ScanFileRow{audio, cover}, map[string]string{})
	if len(plan.Cover) != 1 || plan.Cover[0].Kind != WorkCover || plan.Cover[0].Path != cover.Path || !plan.Cover[0].Present {
		t.Fatalf("appeared Cover = %+v", plan.Cover)
	}
	if plan.total() != 1 {
		t.Fatalf("appeared total = %d, want 1", plan.total())
	}

	// Unchanged
	plan = diff([]db.ScanFileRow{audio, cover}, []db.ScanFileRow{audio, cover}, map[string]string{})
	if len(plan.Cover) != 0 || plan.total() != 0 {
		t.Fatalf("unchanged plan = %+v, want 0 work", plan)
	}

	// Modified (mtime)
	modMtime := cover
	modMtime.Mtime = 101
	plan = diff([]db.ScanFileRow{audio, cover}, []db.ScanFileRow{audio, modMtime}, map[string]string{})
	if len(plan.Cover) != 1 || !plan.Cover[0].Present || plan.total() != 1 {
		t.Fatalf("modified mtime plan = %+v", plan)
	}

	// Modified (size)
	modSize := cover
	modSize.Size = 31
	plan = diff([]db.ScanFileRow{audio, cover}, []db.ScanFileRow{audio, modSize}, map[string]string{})
	if len(plan.Cover) != 1 || !plan.Cover[0].Present || plan.total() != 1 {
		t.Fatalf("modified size plan = %+v", plan)
	}

	// Deleted
	plan = diff([]db.ScanFileRow{audio, cover}, []db.ScanFileRow{audio}, map[string]string{})
	if len(plan.Cover) != 1 || plan.Cover[0].Present || plan.Cover[0].Path != cover.Path || plan.total() != 1 {
		t.Fatalf("deleted plan = %+v", plan)
	}
}

func TestDiffLrcCaseInsensitive(t *testing.T) {
	audio := srow("/lib/Album/Track01.flac", "audio", 100, 10, "", "t-1")
	lrcStem := srow("/lib/Album/track01.LRC", "lrc", 100, 5, "", "")
	lrcLegacy := srow("/lib/Album/TRACK01.FLAC.LRC", "lrc", 100, 5, "", "")

	plan := diff([]db.ScanFileRow{audio}, []db.ScanFileRow{audio, lrcStem}, map[string]string{})
	if len(plan.Lyrics) != 1 || plan.Lyrics[0].Track != audio.Path || plan.Lyrics[0].Lrc != lrcStem.Path || !plan.Lyrics[0].Present {
		t.Fatalf("stem case-insensitive Lyrics = %+v", plan.Lyrics)
	}

	plan = diff([]db.ScanFileRow{audio}, []db.ScanFileRow{audio, lrcLegacy}, map[string]string{})
	if len(plan.Lyrics) != 1 || plan.Lyrics[0].Track != audio.Path || plan.Lyrics[0].Lrc != lrcLegacy.Path || !plan.Lyrics[0].Present {
		t.Fatalf("legacy case-insensitive Lyrics = %+v", plan.Lyrics)
	}

	plan = diff([]db.ScanFileRow{audio, lrcStem}, []db.ScanFileRow{audio}, map[string]string{})
	if len(plan.Lyrics) != 1 || plan.Lyrics[0].Track != audio.Path || plan.Lyrics[0].Lrc != lrcStem.Path || plan.Lyrics[0].Present {
		t.Fatalf("deleted case-insensitive Lyrics = %+v", plan.Lyrics)
	}
}

func TestDiffResumeReAddsUnparsed(t *testing.T) {
	old := []db.ScanFileRow{srow("/lib/a.flac", "audio", 100, 10, "", "")}
	new := []db.ScanFileRow{srow("/lib/a.flac", "audio", 100, 10, "", "")}
	plan := diff(old, new, map[string]string{})
	if !reflect.DeepEqual(plan.Add, []string{"/lib/a.flac"}) {
		t.Errorf("Add = %v, want re-add", plan.Add)
	}
	if plan.Skipped != 0 {
		t.Errorf("Skipped = %d, want 0", plan.Skipped)
	}
}

func TestDiffResumeSkipsMapped(t *testing.T) {
	old := []db.ScanFileRow{srow("/lib/a.flac", "audio", 100, 10, "", "")}
	new := []db.ScanFileRow{srow("/lib/a.flac", "audio", 100, 10, "", "")}
	plan := diff(old, new, map[string]string{"/lib/a.flac": "t-a"})
	if plan.Skipped != 1 || len(plan.Add) != 0 {
		t.Errorf("plan = %+v, want skip", plan)
	}
}

func TestDiffResumeLyricsAtParse(t *testing.T) {
	old := []db.ScanFileRow{
		srow("/lib/a.flac", "audio", 100, 10, "", ""),
		srow("/lib/a.flac.lrc", "lrc", 100, 5, "", ""),
	}
	new := []db.ScanFileRow{
		srow("/lib/a.flac", "audio", 100, 10, "", ""),
		srow("/lib/a.flac.lrc", "lrc", 100, 5, "", ""),
	}
	plan := diff(old, new, map[string]string{})
	if !reflect.DeepEqual(plan.Add, []string{"/lib/a.flac"}) {
		t.Errorf("Add = %v, want re-add", plan.Add)
	}
	if len(plan.Lyrics) != 0 {
		t.Errorf("Lyrics = %+v, want none (parse merges the sidecar)", plan.Lyrics)
	}
}

func TestDiffCleanRescanZeroWork(t *testing.T) {
	rows := []db.ScanFileRow{
		srow("/lib/a.flac", "audio", 100, 10, "", "t-a"),
		srow("/lib/a.flac.lrc", "lrc", 100, 5, "", ""),
	}
	plan := diff(rows, rows, map[string]string{"/lib/a.flac": "t-a"})
	if plan.total() != 0 || plan.Skipped != 1 {
		t.Errorf("plan = %+v, want all skipped", plan)
	}
}

func TestDiffMediaOnlyOrphanDeleted(t *testing.T) {
	plan := diff(nil, nil, map[string]string{"/lib/users/bob/x.mp3": "t-x"})
	if len(plan.Delete) != 1 || plan.Delete[0].Path != "/lib/users/bob/x.mp3" || plan.Delete[0].TrackID != "t-x" {
		t.Errorf("Delete = %+v", plan.Delete)
	}
	if plan.total() != 1 {
		t.Errorf("plan = %+v", plan)
	}
}

func TestDiffMediaOnlyOrphanMixed(t *testing.T) {
	old := []db.ScanFileRow{srow("/lib/keep.flac", "audio", 100, 10, "", "t-keep")}
	new := []db.ScanFileRow{srow("/lib/keep.flac", "audio", 100, 10, "", "t-keep")}
	tracks := map[string]string{
		"/lib/keep.flac":          "t-keep",
		"/lib/users/admin/y.flac": "t-y",
	}
	plan := diff(old, new, tracks)
	if len(plan.Delete) != 1 || plan.Delete[0].TrackID != "t-y" {
		t.Errorf("Delete = %+v", plan.Delete)
	}
	if plan.Skipped != 1 || plan.total() != 1 {
		t.Errorf("plan = %+v", plan)
	}
}

func TestDiffMediaOnlyOrphanNoFalseMove(t *testing.T) {
	new := []db.ScanFileRow{srow("/lib/new.mp3", "audio", 100, 10, "", "")}
	tracks := map[string]string{"/lib/gone.mp3": "t-gone"}
	plan := diff(nil, new, tracks)
	if len(plan.Delete) != 1 || plan.Delete[0].TrackID != "t-gone" {
		t.Errorf("Delete = %+v", plan.Delete)
	}
	if !reflect.DeepEqual(plan.Add, []string{"/lib/new.mp3"}) {
		t.Errorf("Add = %v", plan.Add)
	}
	if len(plan.Move) != 0 || len(plan.Ambiguous) != 0 {
		t.Errorf("plan = %+v", plan)
	}
}

func TestDiffMediaOnlyOnDiskReadded(t *testing.T) {
	new := []db.ScanFileRow{srow("/lib/uploaded.mp3", "audio", 100, 10, "", "")}
	tracks := map[string]string{"/lib/uploaded.mp3": "t-up"}
	plan := diff(nil, new, tracks)
	if !reflect.DeepEqual(plan.Add, []string{"/lib/uploaded.mp3"}) {
		t.Errorf("Add = %v", plan.Add)
	}
	if len(plan.Delete) != 0 {
		t.Errorf("Delete = %+v", plan.Delete)
	}
}
