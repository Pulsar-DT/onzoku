// Lyra — OpenSubsonic server binary.
//
// Configuration precedence: CLI flags > LYRA_* env vars > config file
// (JSON, optional) > defaults. See docs/milestones/m0-foundation.md §1.
package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/ctag07/Lyra/internal/config"
	"github.com/ctag07/Lyra/internal/logging"
	"github.com/ctag07/Lyra/internal/server"
	"github.com/ctag07/Lyra/internal/subsonic"
)

func main() {
	opts := config.LoadOptions{}
	fs := flag.NewFlagSet("lyra", flag.ExitOnError)
	fs.StringVar(&opts.ConfigPath, "config", "", "path to JSON config file (default: $LYRA_CONFIG, else config.json if present)")
	fs.StringVar(&opts.Host, "host", "", "listen host (default: $LYRA_HOST, else 0.0.0.0)")
	fs.IntVar(&opts.Port, "port", 0, "listen port (default: $LYRA_PORT, else 4100)")
	fs.StringVar(&opts.DataDir, "data", "", "data dir for DB, caches and logs (default: $LYRA_DATA, else ./data)")
	fs.StringVar(&opts.LogLevel, "log-level", "", "log level: debug/info/warn/error (default: $LYRA_LOG_LEVEL, else info)")
	fs.Usage = func() {
		out := fs.Output()
		_, _ = fmt.Fprintln(out, "Usage: lyra [flags]")
		_, _ = fmt.Fprintln(out, "Configuration precedence: flags > LYRA_* env vars > config file > defaults.")
		_, _ = fmt.Fprintln(out, "LYRA_MASTER_KEY (env) sets the AES key for password storage.")
		fs.PrintDefaults()
	}
	_ = fs.Parse(os.Args[1:])

	conf, err := config.Load(opts)
	if err != nil {
		fmt.Fprintf(os.Stderr, "lyra: %v\n", err)
		os.Exit(1)
	}
	logger, err := logging.New(conf.LogLevel, conf.LogFile(), conf.LogRing)
	if err != nil {
		fmt.Fprintf(os.Stderr, "lyra: %v\n", err)
		os.Exit(1)
	}
	log := logger.With("main")

	if err := subsonic.InitMasterKey(); err != nil {
		log.Error("master key", "error", err)
		os.Exit(1)
	}
	if subsonic.MasterKeyEphemeral() {
		log.Warn("LYRA_MASTER_KEY not set; using an ephemeral per-boot key — stored passwords will not survive restart")
	}

	srv, err := server.NewServer(conf, logger)
	if err != nil {
		log.Error("initializing server", "error", err)
		os.Exit(1)
	}
	if err := srv.Init(); err != nil {
		log.Error("initializing", "error", err)
		os.Exit(1)
	}
	log.Info("starting", "host", conf.Host, "port", conf.Port, "data", conf.DataDir)
	if err := srv.Run(); err != nil {
		log.Error("run", "error", err)
		os.Exit(1)
	}
	log.Info("bye")
}
