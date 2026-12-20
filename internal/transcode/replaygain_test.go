package transcode

import (
	"math"
	"testing"
)

func TestParseReplayGainMode(t *testing.T) {
	cases := []struct {
		in     string
		want   string
		wantOK bool
	}{
		{"", ReplayGainOff, true},
		{"off", ReplayGainOff, true},
		{"NONE", ReplayGainOff, true},
		{"track", ReplayGainTrack, true},
		{"  Track ", ReplayGainTrack, true},
		{"album", ReplayGainAlbum, true},
		{"ALBUM", ReplayGainAlbum, true},
		{"invalid", "", false},
	}
	for _, tc := range cases {
		got, ok := ParseReplayGainMode(tc.in)
		if got != tc.want || ok != tc.wantOK {
			t.Errorf("ParseReplayGainMode(%q) = (%q, %v), want (%q, %v)", tc.in, got, ok, tc.want, tc.wantOK)
		}
	}
}

func TestEffectiveReplayGainDBAndClippingPrevention(t *testing.T) {
	t.Run("disabled mode returns false", func(t *testing.T) {
		if g, ok := EffectiveReplayGainDB(ReplayGainOptions{
			Mode:         ReplayGainOff,
			HasTrackGain: true,
			TrackGain:    -6.0,
		}); ok || g != 0 {
			t.Fatalf("got (%v, %v), want (0, false)", g, ok)
		}
	})

	t.Run("track mode prefers track gain and falls back to album gain", func(t *testing.T) {
		g, ok := EffectiveReplayGainDB(ReplayGainOptions{
			Mode:         ReplayGainTrack,
			HasTrackGain: true,
			TrackGain:    -5.25,
			HasAlbumGain: true,
			AlbumGain:    -3.0,
		})
		if !ok || math.Abs(g-(-5.25)) > 1e-6 {
			t.Fatalf("track mode = (%v, %v), want (-5.25, true)", g, ok)
		}

		g2, ok2 := EffectiveReplayGainDB(ReplayGainOptions{
			Mode:         ReplayGainTrack,
			HasAlbumGain: true,
			AlbumGain:    -3.5,
		})
		if !ok2 || math.Abs(g2-(-3.5)) > 1e-6 {
			t.Fatalf("track fallback to album = (%v, %v), want (-3.5, true)", g2, ok2)
		}
	})

	t.Run("album mode prefers album gain and applies preamp", func(t *testing.T) {
		g, ok := EffectiveReplayGainDB(ReplayGainOptions{
			Mode:         ReplayGainAlbum,
			PreampDB:     2.0,
			HasTrackGain: true,
			TrackGain:    -8.0,
			HasAlbumGain: true,
			AlbumGain:    -6.0,
		})
		if !ok || math.Abs(g-(-4.0)) > 1e-6 {
			t.Fatalf("album + preamp = (%v, %v), want (-4.0, true)", g, ok)
		}
	})

	t.Run("prevent clipping clamps positive gain against peak", func(t *testing.T) {
		// Peak 0.5 allows at most -20*log10(0.5) ≈ +6.0206 dB without clipping.
		g, ok := EffectiveReplayGainDB(ReplayGainOptions{
			Mode:            ReplayGainTrack,
			PreampDB:        2.0,
			PreventClipping: true,
			HasTrackGain:    true,
			TrackGain:       8.0, // raw gain + preamp = +10.0 dB -> clamped to ~6.02 dB
			TrackPeak:       0.5,
		})
		want := -20.0 * math.Log10(0.5)
		if !ok || math.Abs(g-want) > 1e-4 {
			t.Fatalf("clamped gain = (%v, %v), want (~%v, true)", g, ok, want)
		}
		if filter := ReplayGainFilter(ReplayGainOptions{
			Mode:            ReplayGainTrack,
			PreampDB:        2.0,
			PreventClipping: true,
			HasTrackGain:    true,
			TrackGain:       8.0,
			TrackPeak:       0.5,
		}); filter != "volume=6.02dB" {
			t.Fatalf("ReplayGainFilter = %q, want volume=6.02dB", filter)
		}
	})

	t.Run("prevent clipping with peak >= 1.0 prevents any boost", func(t *testing.T) {
		// Peak 1.0 -> maxGain = 0.0 dB; a +3.0 dB gain clamps to 0.0 dB which is negligible -> no filter.
		if f := ReplayGainFilter(ReplayGainOptions{
			Mode:            ReplayGainTrack,
			PreventClipping: true,
			HasTrackGain:    true,
			TrackGain:       3.0,
			TrackPeak:       1.0,
		}); f != "" {
			t.Fatalf("expected empty filter when clamped to 0 dB, got %q", f)
		}
	})

	t.Run("negative gain formatted cleanly", func(t *testing.T) {
		f := ReplayGainFilter(ReplayGainOptions{
			Mode:            ReplayGainTrack,
			PreventClipping: true,
			HasTrackGain:    true,
			TrackGain:       -7.45,
			TrackPeak:       0.98,
		})
		if f != "volume=-7.45dB" {
			t.Fatalf("ReplayGainFilter = %q, want volume=-7.45dB", f)
		}
	})
}
