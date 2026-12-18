package server

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/pulsar-dt/onzoku/internal/db"
	dbsqlite "github.com/pulsar-dt/onzoku/internal/db/sqlite"
	"github.com/pulsar-dt/onzoku/internal/scanner"
	"github.com/pulsar-dt/onzoku/internal/types"
)

func TestP0ClientCanDirectPlayEmptyLimitationValues(t *testing.T) {
	s := &Server{}
	info := &types.ClientInfo{
		DirectPlayProfiles: []types.DirectPlayProfile{
			{
				Protocols:   []string{"http"},
				Containers:  []string{"flac"},
				AudioCodecs: []string{"flac"},
			},
		},
		CodecProfiles: []types.CodecProfile{
			{
				Name: "flac",
				Limitations: []types.Limitation{
					{
						Name:       "audioBitrate",
						Comparison: "lessThan",
						Values:     []string{},
					},
				},
			},
		},
	}

	if !s.clientCanDirectPlay(info, &db.TrackModel{Channels: 2, SampleRate: 44100, BitDepth: 16}, "flac", "flac", 900000) {
		t.Fatal("expected clientCanDirectPlay to return true when limitation Values is empty")
	}
}

func TestP0ExecTxTranscodeNonNil(t *testing.T) {
	ctx := context.Background()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	dbh, err := dbsqlite.Open(filepath.Join(t.TempDir(), "tx_transcode.db"))
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = dbh.Close() })
	if err := dbsqlite.Apply(dbh, log); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	store, err := db.NewStore(dbh)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}

	err = store.ExecTx(ctx, func(txStore *db.Store) error {
		if txStore.Transcode == nil {
			t.Fatal("expected txStore.Transcode to be non-nil inside ExecTx")
		}
		_, err := txStore.Transcode.ListProfiles(ctx)
		return err
	})
	if err != nil {
		t.Fatalf("ExecTx: %v", err)
	}
}

func TestP0FSWatcherRapidStartStop(t *testing.T) {
	dir := t.TempDir()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	var calls atomic.Int32
	w := scanner.NewFSWatcher([]string{dir}, log, func() {
		calls.Add(1)
	})

	for i := 0; i < 25; i++ {
		if err := w.Start(); err != nil {
			t.Fatalf("iter %d: Start() error = %v", i, err)
		}
		// Trigger a filesystem event on some iterations to exercise handle() and schedule().
		if i%5 == 0 {
			p := filepath.Join(dir, "touch")
			_ = os.WriteFile(p, []byte("x"), 0o600)
			_ = os.Remove(p)
		}
		w.Stop()
	}
}
