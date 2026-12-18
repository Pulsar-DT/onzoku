package transcode

import "testing"

var builtin = []Profile{
	{ID: "opus-96", Format: "opus", BitRate: 96},
	{ID: "opus-128", Format: "opus", BitRate: 128},
	{ID: "opus-160", Format: "opus", BitRate: 160},
	{ID: "aac-96", Format: "aac", BitRate: 96},
	{ID: "aac-128", Format: "aac", BitRate: 128},
	{ID: "aac-160", Format: "aac", BitRate: 160},
	{ID: "mp3-128", Format: "mp3", BitRate: 128},
	{ID: "mp3-192", Format: "mp3", BitRate: 192},
	{ID: "mp3-320", Format: "mp3", BitRate: 320},
	{ID: "flac-copy", Format: "flac", BitRate: 0},
	{ID: "ogg-128", Format: "ogg", BitRate: 128},
}

func wantProfile(t *testing.T, d *Decision, id string) {
	t.Helper()
	if d == nil || d.Raw {
		t.Fatalf("expected transcode to %s, got %+v", id, d)
	}
	if d.Profile == nil || d.Profile.ID != id {
		t.Fatalf("expected profile %s, got %+v", id, d.Profile)
	}
}

func TestRawVariants(t *testing.T) {
	srcFlac := Source{Codec: "flac", Suffix: "flac", BitRate: 1000}

	if d, err := Resolve(Params{Format: "raw"}, Pref{}, srcFlac, builtin); err != nil || !d.Raw {
		t.Errorf("format=raw: want raw, got %+v err=%v", d, err)
	}
	if d, err := Resolve(Params{}, Pref{}, srcFlac, builtin); err != nil || !d.Raw {
		t.Errorf("no params: want raw, got %+v err=%v", d, err)
	}
	if d, err := Resolve(Params{MaxBitRate: 5000}, Pref{}, srcFlac, builtin); err != nil || !d.Raw {
		t.Errorf("flac @5000: want raw, got %+v err=%v", d, err)
	}
	mp3 := Source{Codec: "mp3", Suffix: "mp3"}
	if d, err := Resolve(Params{MaxBitRate: 64}, Pref{}, mp3, builtin); err != nil || !d.Raw {
		t.Errorf("mp3 unknown bitrate @64: want raw, got %+v err=%v", d, err)
	}
}

func TestFormatSet(t *testing.T) {
	srcFlac := Source{Codec: "flac", Suffix: "flac", BitRate: 1000}

	wantProfile(t, must(t, Params{Format: "mp3"}, Pref{}, srcFlac), "mp3-320")
	wantProfile(t, must(t, Params{Format: "opus", MaxBitRate: 96}, Pref{}, srcFlac), "opus-96")
	wantProfile(t, must(t, Params{Format: "opus", MaxBitRate: 150}, Pref{}, srcFlac), "opus-128")
	wantProfile(t, must(t, Params{Format: "opus", MaxBitRate: 999}, Pref{}, srcFlac), "opus-512")
	wantProfile(t, must(t, Params{Format: "mp3", MaxBitRate: 999}, Pref{}, srcFlac), "mp3-320")
	wantProfile(t, must(t, Params{Format: "opus", MaxBitRate: 10}, Pref{}, srcFlac), "opus-32")
	m4a := Source{Codec: "aac", Suffix: "m4a", BitRate: 160}
	wantProfile(t, must(t, Params{Format: "flac"}, Pref{}, m4a), "flac-copy")
	wantProfile(t, must(t, Params{Format: "flac", MaxBitRate: 320}, Pref{}, m4a), "flac-copy")
	if d, err := Resolve(Params{Format: "flac", MaxBitRate: 320}, Pref{}, srcFlac, builtin); err != nil || !d.Raw {
		t.Errorf("flac source with format=flac maxBitRate=320: want raw, got %+v err=%v", d, err)
	}
}

func TestExactTarget(t *testing.T) {
	srcFlac := Source{Codec: "flac", Suffix: "flac", BitRate: 1000}
	wantProfile(t, must(t, Params{Format: "opus", MaxBitRate: 320}, Pref{}, srcFlac), "opus-320")
	wantProfile(t, must(t, Params{Format: "aac", MaxBitRate: 256}, Pref{}, srcFlac), "aac-256")
	wantProfile(t, must(t, Params{Format: "ogg", MaxBitRate: 64}, Pref{}, srcFlac), "ogg-64")
	wantProfile(t, must(t, Params{Format: "opus", MaxBitRate: 160}, Pref{}, srcFlac), "opus-160")
	d := must(t, Params{Format: "mp3", MaxBitRate: 320}, Pref{}, srcFlac)
	if d.Profile.ID != "mp3-320" || d.Profile.BitRate != 320 {
		t.Errorf("exact hit: got %+v", d.Profile)
	}
	opus96 := Source{Codec: "opus", Suffix: "ogg", BitRate: 96}
	if d, err := Resolve(Params{Format: "opus", MaxBitRate: 320}, Pref{}, opus96, builtin); err != nil || !d.Raw {
		t.Errorf("opus 96 @320: want raw, got %+v err=%v", d, err)
	}
	opus256 := Source{Codec: "opus", Suffix: "ogg", BitRate: 256}
	wantProfile(t, must(t, Params{Format: "opus", MaxBitRate: 128}, Pref{}, opus256), "opus-128")
	if d, err := Resolve(Params{Format: "opus"}, Pref{}, opus256, builtin); err != nil || !d.Raw {
		t.Errorf("opus 256, no bitrate: want raw, got %+v err=%v", d, err)
	}
}

func TestFormatNativeMatch(t *testing.T) {
	mp3128 := Source{Codec: "mp3", Suffix: "mp3", BitRate: 128}
	if d, err := Resolve(Params{Format: "mp3", MaxBitRate: 128}, Pref{}, mp3128, builtin); err != nil || !d.Raw {
		t.Errorf("mp3 128 @128: want raw, got %+v err=%v", d, err)
	}
	mp3320 := Source{Codec: "mp3", Suffix: "mp3", BitRate: 320}
	wantProfile(t, must(t, Params{Format: "mp3", MaxBitRate: 128}, Pref{}, mp3320), "mp3-128")
}

func TestMaxBitRateOnly(t *testing.T) {
	wav := Source{Codec: "pcm", Suffix: "wav", BitRate: 1411}
	wantProfile(t, must(t, Params{MaxBitRate: 128}, Pref{}, wav), "opus-128")
	wantProfile(t, must(t, Params{MaxBitRate: 200}, Pref{}, wav), "mp3-192")
	wantProfile(t, must(t, Params{MaxBitRate: 64}, Pref{}, wav), "opus-96")
	flac1400 := Source{Codec: "flac", Suffix: "flac", BitRate: 1400}
	wantProfile(t, must(t, Params{MaxBitRate: 128}, Pref{}, flac1400), "opus-128")
}

func TestPrefFillsOnlyUnset(t *testing.T) {
	srcFlac := Source{Codec: "flac", Suffix: "flac", BitRate: 1000}
	wantProfile(t, must(t, Params{Format: "mp3"}, Pref{Format: "opus"}, srcFlac), "mp3-320")
	wantProfile(t, must(t, Params{}, Pref{Format: "opus", BitRate: 96}, srcFlac), "opus-96")
	wantProfile(t, must(t, Params{Format: "mp3", MaxBitRate: 128}, Pref{BitRate: 96}, srcFlac), "mp3-128")
}

func TestUnknownFormat(t *testing.T) {
	srcFlac := Source{Codec: "flac", Suffix: "flac", BitRate: 1000}
	d, err := Resolve(Params{Format: "wav"}, Pref{}, srcFlac, builtin)
	if err != nil {
		t.Fatalf("unknown format must not error, got %v", err)
	}
	if !d.Unknown || d.Raw {
		t.Errorf("unknown format: want Unknown, got %+v", d)
	}
}

func TestDisabledProfiles(t *testing.T) {
	srcFlac := Source{Codec: "flac", Suffix: "flac", BitRate: 1000}
	enabled := []Profile{builtin[0], builtin[1], builtin[10]}
	d, err := Resolve(Params{Format: "mp3"}, Pref{}, srcFlac, enabled)
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if d.Profile == nil || d.Profile.Format != "mp3" {
		t.Errorf("format=mp3 with no mp3 profile: got %+v", d.Profile)
	}
	wantProfile(t, must(t, Params{MaxBitRate: 128}, Pref{}, srcFlac, enabled), "opus-128")
}

func must(t *testing.T, client Params, pref Pref, src Source, profiles ...[]Profile) *Decision {
	t.Helper()
	ps := builtin
	if len(profiles) > 0 {
		ps = profiles[0]
	}
	d, err := Resolve(client, pref, src, ps)
	if err != nil {
		t.Fatalf("Resolve(%+v, %+v, %s): %v", client, pref, src.Codec, err)
	}
	return d
}

func TestCodecForSuffix(t *testing.T) {
	cases := map[string]string{
		"flac": "flac", "ogg": "vorbis", ".ogg": "vorbis", "oga": "vorbis",
		"opus": "opus", "m4a": "aac", "mp4": "aac",
		"aac": "aac", "mp3": "mp3", "wav": "pcm", "aiff": "pcm",
		"ape": "ape", "wv": "wv", "dsf": "dsf", "alac": "alac", "xyz": "",
	}
	for suffix, want := range cases {
		if got := CodecForSuffix(suffix); got != want {
			t.Errorf("CodecForSuffix(%q) = %q, want %q", suffix, got, want)
		}
	}
	if got := CodecForTrack("m4a", 16); got != "alac" {
		t.Errorf("CodecForTrack(m4a, 16) = %q, want alac", got)
	}
	if got := CodecForTrack("m4a", 0); got != "aac" {
		t.Errorf("CodecForTrack(m4a, 0) = %q, want aac", got)
	}
}

func TestContainerFor(t *testing.T) {
	c, ct, sfx, ok := ContainerFor("aac")
	if !ok || c != "mp4" || ct != "audio/mp4" || sfx != ".m4a" {
		t.Errorf("ContainerFor(aac) = %q %q %q %v", c, ct, sfx, ok)
	}
	if _, _, _, ok := ContainerFor("xyz"); ok {
		t.Error("ContainerFor(xyz) should be unknown")
	}
}
