package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/pulsar-dt/onzoku/internal/config"
	"github.com/pulsar-dt/onzoku/internal/logging"
	"github.com/pulsar-dt/onzoku/internal/server"
	"github.com/pulsar-dt/onzoku/internal/subsonic"
)

func main() {
	opts := config.LoadOptions{}
	fs := flag.NewFlagSet("onzoku", flag.ExitOnError)
	fs.StringVar(&opts.ConfigPath, "config", "", "path to JSON config file (default: $ONZOKU_CONFIG, else config.json if present)")
	fs.StringVar(&opts.Host, "host", "", "listen host (default: $ONZOKU_HOST, else 0.0.0.0)")
	fs.IntVar(&opts.Port, "port", 0, "listen port (default: $ONZOKU_PORT, else 4100)")
	fs.StringVar(&opts.DataDir, "data", "", "data dir for DB, caches and logs (default: $ONZOKU_DATA, else ./data)")
	fs.StringVar(&opts.LogLevel, "log-level", "", "log level: debug/info/warn/error (default: $ONZOKU_LOG_LEVEL, else info)")
	fs.Usage = func() {
		out := fs.Output()
		_, _ = fmt.Fprintln(out, "Usage: onzoku [flags]")
		_, _ = fmt.Fprintln(out, "Configuration precedence: flags > ONZOKU_* env vars > config file > defaults.")
		_, _ = fmt.Fprintln(out, "ONZOKU_MASTER_KEY (env) or masterKey (config) sets the AES key for password storage.")
		fs.PrintDefaults()
	}
	_ = fs.Parse(os.Args[1:])

	conf, err := config.Load(opts)
	if err != nil {
		fmt.Fprintf(os.Stderr, "onzoku: %v\n", err)
		os.Exit(1)
	}
	logger, err := logging.New(conf.LogLevel, conf.LogFile(), conf.LogRing)
	if err != nil {
		fmt.Fprintf(os.Stderr, "onzoku: %v\n", err)
		os.Exit(1)
	}
	defer func() { _ = logger.Close() }()
	log := logger.With("main")

	if err := subsonic.InitOrLoadMasterKey(conf.MasterKey, conf.DataDir, log); err != nil {
		log.Error("master key", "error", err)
		os.Exit(1)
	}
	if subsonic.MasterKeyEphemeral() {
		log.Warn("master key not set (ONZOKU_MASTER_KEY / masterKey); using an ephemeral per-boot key — stored passwords will not survive restart")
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
