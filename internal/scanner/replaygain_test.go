package scanner

import (
	"context"
	"database/sql"
	"io"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"testing"

	"github.com/rapidfuge/onzoku/internal/db"
	dbsqlite "github.com/rapidfuge/onzoku/internal/db/sqlite"
)

func almostEqual(a, b, tol float64) bool {
	return math.Abs(a-b) <= tol
}

func TestParseEBUR128Output(t *testing.T) {
	tests := []struct {
		name     string
		stderr   string
		wantGain float64
		wantPeak float64
		wantOK   bool
	}{
		{
			name: "normal loud track with per-frame lines",
			stderr: `[Parsed_ebur128_0 @ 0x7f1234] t: 0.199977   TARGET:-23 LUFS    M:-120.7 S:-120.7     I: -70.0 LUFS       LRA:   0.0 LU  FTPK: -18.1 dBFS  TPK: -18.1 dBFS
[Parsed_ebur128_0 @ 0x7f1234] Summary:

  Integrated loudness:
    I:         -14.2 LUFS
    Threshold: -24.2 LUFS

  Loudness range:
    LRA:         4.1 LU
    Threshold: -34.2 LUFS
    LRA low:   -16.5 LUFS
    LRA high:  -12.4 LUFS

  True peak:
    Peak:       -0.5 dBFS
`,
			wantGain: -3.8,
			wantPeak: math.Pow(10, -0.5/20.0),
			wantOK:   true,
		},
		{
			name: "quiet track positive gain",
			stderr: `  Integrated loudness:
    I:         -24.53 LUFS
    Threshold: -34.5 LUFS

  True peak:
    Peak:       -6.0 dBFS
`,
			wantGain: 6.53,
			wantPeak: math.Pow(10, -6.0/20.0),
			wantOK:   true,
		},
		{
			name: "clamps extreme loud gain and peak",
			stderr: `  Integrated loudness:
    I:         +18.0 LUFS
  True peak:
    Peak:      +10.0 dBFS
`,
			wantGain: -30.0,
			wantPeak: 2.0,
			wantOK:   true,
		},
		{
			name: "clamps extreme quiet gain and tiny peak",
			stderr: `  Integrated loudness:
    I:         -60.0 LUFS
  True peak:
    Peak:      -120.0 dBFS
`,
			wantGain: 30.0,
			wantPeak: 0.0001,
			wantOK:   true,
		},
		{
			name: "silence -inf integrated loudness",
			stderr: `  Integrated loudness:
    I:         -inf LUFS
    Threshold:   0.0 LUFS

  True peak:
    Peak:      -inf dBFS
`,
			wantOK: false,
		},
		{
			name: "silence -70 LUFS with -inf peak",
			stderr: `  Integrated loudness:
    I:         -70.0 LUFS
    Threshold:   0.0 LUFS

  True peak:
    Peak:      -inf dBFS
`,
			wantOK: false,
		},
		{
			name: "nan integrated loudness",
			stderr: `  Integrated loudness:
    I:         nan LUFS
  True peak:
    Peak:      -1.0 dBFS
`,
			wantOK: false,
		},
		{
			name: "nan peak",
			stderr: `  Integrated loudness:
    I:         -16.0 LUFS
  True peak:
    Peak:      nan dBFS
`,
			wantOK: false,
		},
		{
			name:   "empty output",
			stderr: "",
			wantOK: false,
		},
		{
			name:   "malformed output",
			stderr: "ffmpeg: invalid data found when processing input\n",
			wantOK: false,
		},
		{
			name: "malformed I line",
			stderr: `  Integrated loudness:
    I:         not-a-number LUFS
`,
			wantOK: false,
		},
		{
			name: "missing peak fallback",
			stderr: `  Integrated loudness:
    I:         -16.25 LUFS
    Threshold: -26.25 LUFS

  Loudness range:
    LRA:         3.2 LU
`,
			wantGain: -1.75,
			wantPeak: 1.0,
			wantOK:   true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			gain, peak, ok := ParseEBUR128Output(tc.stderr)
			if ok != tc.wantOK {
				t.Fatalf("ok = %v, want %v (gain=%v peak=%v)", ok, tc.wantOK, gain, peak)
			}
			if !tc.wantOK {
				return
			}
			if !almostEqual(gain, tc.wantGain, 1e-9) {
				t.Errorf("gain = %v, want %v", gain, tc.wantGain)
			}
			if !almostEqual(peak, tc.wantPeak, 1e-6) {
				t.Errorf("peak = %v, want %v", peak, tc.wantPeak)
			}
		})
	}
}

func TestComputeTrackReplayGainMissingFFmpeg(t *testing.T) {
	_, _, ok := ComputeTrackReplayGain(context.Background(), "/nonexistent/ffmpeg-binary", "/tmp/song.flac")
	if ok {
		t.Fatal("expected ok=false when ffmpeg binary does not exist")
	}
}

func TestComputeTrackReplayGainWithFakeFFmpeg(t *testing.T) {
	script := filepath.Join(t.TempDir(), "fake-ffmpeg.sh")
	body := `#!/bin/sh
cat >&2 <<'EOF'
[Parsed_ebur128_0 @ 0x1] Summary:

  Integrated loudness:
    I:         -14.2 LUFS
    Threshold: -24.2 LUFS

  True peak:
    Peak:       -1.0 dBFS
EOF
`
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}

	gain, peak, ok := ComputeTrackReplayGain(context.Background(), script, "/tmp/dummy.flac")
	if !ok {
		t.Fatal("expected ok=true from fake ffmpeg")
	}
	if !almostEqual(gain, -3.8, 1e-9) {
		t.Errorf("gain = %v, want -3.8", gain)
	}
	wantPeak := math.Pow(10, -1.0/20.0)
	if !almostEqual(peak, wantPeak, 1e-6) {
		t.Errorf("peak = %v, want %v", peak, wantPeak)
	}
}

func TestTailBufferBoundsMemoryAndKeepsSummary(t *testing.T) {
	tb := &tailBuffer{max: 128}
	for i := 0; i < 100; i++ {
		_, _ = tb.Write([]byte("0123456789abcdef0123456789abcdef\n"))
	}
	summary := "Summary:\n  Integrated loudness:\n    I: -14.0 LUFS\n"
	_, _ = tb.Write([]byte(summary))
	got := tb.String()
	if len(got) > 128 {
		t.Fatalf("tailBuffer exceeded max: len=%d", len(got))
	}
	if len(got) < len(summary) || got[len(got)-len(summary):] != summary {
		t.Fatalf("tailBuffer lost trailing summary: got %q", got)
	}
}

func TestComputeAlbumReplayGain(t *testing.T) {
	if _, _, _, ok := ComputeAlbumReplayGain(nil); ok {
		t.Fatal("expected ok=false for empty track slice")
	}

	// Identical tracks -> album gain equals track gain, peak equals max peak.
	gain, peak, hasPeak, ok := ComputeAlbumReplayGain([]trackReplayGain{
		{GainDB: -4.5, PeakLinear: 0.8, HasPeak: true, Duration: 180},
		{GainDB: -4.5, PeakLinear: 0.95, HasPeak: true, Duration: 240},
	})
	if !ok || !hasPeak {
		t.Fatalf("expected ok=true hasPeak=true, got ok=%v hasPeak=%v", ok, hasPeak)
	}
	if !almostEqual(gain, -4.5, 1e-9) {
		t.Errorf("gain = %v, want -4.5", gain)
	}
	if !almostEqual(peak, 0.95, 1e-9) {
		t.Errorf("peak = %v, want 0.95", peak)
	}

	// Energy-weighted average: loud track (-8 dB) + quiet track (+2 dB) equal duration.
	// Mean energy = (10^0.8 + 10^-0.2) / 2 = 3.47025..., gain = -10*log10(mean) = -5.40 dB.
	gain, peak, hasPeak, ok = ComputeAlbumReplayGain([]trackReplayGain{
		{GainDB: -8.0, PeakLinear: 0.99, HasPeak: true, Duration: 200},
		{GainDB: 2.0, PeakLinear: 0.40, HasPeak: true, Duration: 200},
	})
	if !ok || !hasPeak {
		t.Fatalf("expected ok=true hasPeak=true, got ok=%v hasPeak=%v", ok, hasPeak)
	}
	if !almostEqual(gain, -5.4, 1e-9) {
		t.Errorf("energy-weighted gain = %v, want -5.4", gain)
	}
	if !almostEqual(peak, 0.99, 1e-9) {
		t.Errorf("max peak = %v, want 0.99", peak)
	}
}

func TestMaybeComputeReplayGainAndFillAlbum(t *testing.T) {
	ctx := context.Background()
	data := t.TempDir()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	dbh, err := dbsqlite.Open(filepath.Join(data, "rg.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbh.Close() })
	if err := dbsqlite.Apply(dbh, log); err != nil {
		t.Fatal(err)
	}
	store, err := db.NewStore(dbh)
	if err != nil {
		t.Fatal(err)
	}

	eng := New(store, nil, 1, 50, data, log)
	called := 0
	eng.computeRGFn = func(_ context.Context, _ string, _ string) (float64, float64, bool) {
		called++
		return -3.25, 0.91, true
	}

	// Disabled by default on New(): should not invoke computeRGFn.
	pf := &ParsedFile{Path: "/music/a.flac", Track: &db.TrackModel{ID: "t1"}}
	eng.maybeComputeReplayGain(ctx, pf)
	if called != 0 || pf.Track.RGTrackGain.Valid {
		t.Fatalf("disabled: called=%d valid=%v, want 0/false", called, pf.Track.RGTrackGain.Valid)
	}

	// Enabled: skips when RGTrackGain already present from tags.
	eng.SetReplayGain(true, "ffmpeg")
	tagged := &ParsedFile{
		Path: "/music/b.flac",
		Track: &db.TrackModel{
			ID:          "t2",
			RGTrackGain: sql.NullFloat64{Float64: -6.0, Valid: true},
			RGTrackPeak: sql.NullFloat64{Float64: 0.85, Valid: true},
		},
	}
	eng.maybeComputeReplayGain(ctx, tagged)
	if called != 0 || tagged.Track.RGTrackGain.Float64 != -6.0 {
		t.Fatalf("tagged: called=%d gain=%v, want 0/-6.0", called, tagged.Track.RGTrackGain.Float64)
	}

	// Enabled: computes when RGTrackGain is missing.
	eng.maybeComputeReplayGain(ctx, pf)
	if called != 1 || !pf.Track.RGTrackGain.Valid || pf.Track.RGTrackGain.Float64 != -3.25 || !pf.Track.RGTrackPeak.Valid || pf.Track.RGTrackPeak.Float64 != 0.91 {
		t.Fatalf("computed: called=%d gain=%+v peak=%+v", called, pf.Track.RGTrackGain, pf.Track.RGTrackPeak)
	}

	// Album ReplayGain aggregation for tracks missing rg_album_gain.
	libID, err := store.Scanner.UpsertLibrary(ctx, "lib", "/music")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Scanner.CreateAlbum(ctx, "alb-1", libID, "Album", "Album"); err != nil {
		t.Fatal(err)
	}
	for _, tr := range []*db.TrackModel{
		{
			ID: "tr-1", LibraryID: sql.NullInt64{Int64: int64(libID), Valid: true},
			AlbumID: sql.NullString{String: "alb-1", Valid: true}, Path: "/music/1.flac", FolderID: "/music",
			Title: "One", Duration: 200, Lyrics: []byte("[]"),
			RGTrackGain: sql.NullFloat64{Float64: -8.0, Valid: true},
			RGTrackPeak: sql.NullFloat64{Float64: 0.98, Valid: true},
		},
		{
			ID: "tr-2", LibraryID: sql.NullInt64{Int64: int64(libID), Valid: true},
			AlbumID: sql.NullString{String: "alb-1", Valid: true}, Path: "/music/2.flac", FolderID: "/music",
			Title: "Two", Duration: 200, Lyrics: []byte("[]"),
			RGTrackGain: sql.NullFloat64{Float64: 2.0, Valid: true},
			RGTrackPeak: sql.NullFloat64{Float64: 0.40, Valid: true},
		},
	} {
		if err := store.Scanner.UpsertTrack(ctx, tr); err != nil {
			t.Fatal(err)
		}
	}

	eng.fillAlbumReplayGain(ctx, "alb-1")

	for _, id := range []string{"tr-1", "tr-2"} {
		var ag, ap sql.NullFloat64
		if err := store.DB().QueryRowContext(ctx, `SELECT rg_album_gain, rg_album_peak FROM media_file WHERE id = ?`, id).Scan(&ag, &ap); err != nil {
			t.Fatal(err)
		}
		if !ag.Valid || !almostEqual(ag.Float64, -5.4, 1e-9) {
			t.Errorf("%s rg_album_gain = %+v, want -5.4", id, ag)
		}
		if !ap.Valid || !almostEqual(ap.Float64, 0.98, 1e-9) {
			t.Errorf("%s rg_album_peak = %+v, want 0.98", id, ap)
		}
	}
}
