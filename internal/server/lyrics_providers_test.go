package server

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"sync/atomic"
	"testing"

	"github.com/pulsar-dt/onzoku/internal/types"
)

func TestLRcRedURLSameOriginRestriction(t *testing.T) {
	p := &lyricsProvider{
		lrared: "https://lrc.red",
	}

	cases := []struct {
		name string
		in   string
		want string
	}{
		{"relative path", "/s/USRC12345678.lrc", "https://lrc.red/s/USRC12345678.lrc"},
		{"relative no slash", "s/USRC12345678.lrc", "https://lrc.red/s/USRC12345678.lrc"},
		{"same origin absolute", "https://lrc.red/s/USRC12345678.lrc", "https://lrc.red/s/USRC12345678.lrc"},
		{"different host", "https://evil.example/secret", ""},
		{"private ip", "http://127.0.0.1:8080/admin", ""},
		{"metadata ip", "http://169.254.169.254/latest/meta-data/", ""},
		{"protocol relative", "//evil.example/foo", ""},
		{"scheme downgrade", "http://lrc.red/s/USRC12345678.lrc", ""},
		{"different port", "https://lrc.red:8443/s/USRC12345678.lrc", ""},
		{"userinfo smuggling", "https://user@lrc.red/s/foo", ""},
		{"javascript scheme", "javascript:alert(1)", ""},
		{"empty", "", ""},
	}
	for _, tc := range cases {
		if got := p.lrcredURL(tc.in); got != tc.want {
			t.Errorf("%s: lrcredURL(%q) = %q, want %q", tc.name, tc.in, got, tc.want)
		}
	}
}

func TestLyricsProviderDoesNotNegativeCacheTransientError(t *testing.T) {
	var calls atomic.Int32
	var status atomic.Int32
	status.Store(http.StatusTooManyRequests)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		st := int(status.Load())
		if st != http.StatusOK {
			w.WriteHeader(st)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":1,"trackName":"Song","artistName":"Artist","syncedLyrics":"[00:01.00]Hello world"}`))
	}))
	defer srv.Close()

	cacheDir := t.TempDir()
	p := newLyricsProvider(slog.New(slog.NewTextHandler(io.Discard, nil)), cacheDir)
	p.lrclib = srv.URL + "/api/get"
	p.lrared = ""
	p.netease = ""

	prefs := []types.OnzokuLyricProvider{
		{Provider: "lrclib", Enabled: true, Order: 1},
	}
	ctx := ctxWithLyricPref(context.Background(), prefs)

	// 1. 429 transient error must NOT write a negative cache file.
	text, _, _, _ := p.fetch(ctx, "Artist", "Song", "Album", nil, 180, false)
	if text != "" {
		t.Fatalf("expected empty lyrics on 429, got %q", text)
	}
	cachePath := p.cachePath("Artist", "Song", "Album", prefs, false)
	if _, err := os.Stat(cachePath); err == nil {
		t.Fatalf("expected no negative cache file after transient 429 error, but %s exists", cachePath)
	}

	// 2. Provider recovers -> subsequent request fetches fresh lyrics instead of hitting a 6h negative cache.
	status.Store(http.StatusOK)
	text, _, _, _ = p.fetch(ctx, "Artist", "Song", "Album", nil, 180, false)
	if text == "" {
		t.Fatal("expected lyrics after provider recovery")
	}
	if calls.Load() < 2 {
		t.Fatalf("expected second HTTP call after transient 429, got %d", calls.Load())
	}

	// 3. Definitive 404 DOES write a negative cache file.
	status.Store(http.StatusNotFound)
	text, _, _, _ = p.fetch(ctx, "Artist", "MissingSong", "Album", nil, 180, false)
	if text != "" {
		t.Fatalf("expected empty lyrics on 404, got %q", text)
	}
	missPath := p.cachePath("Artist", "MissingSong", "Album", prefs, false)
	if _, err := os.Stat(missPath); err != nil {
		t.Fatalf("expected negative cache file after definitive 404, stat err=%v", err)
	}
}
