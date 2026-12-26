package main

import (
	"context"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/pulsar-dt/onzoku/internal/backup"
	"github.com/pulsar-dt/onzoku/internal/config"
	"github.com/pulsar-dt/onzoku/internal/logging"
	"github.com/pulsar-dt/onzoku/internal/server"
	"github.com/pulsar-dt/onzoku/internal/subsonic"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "restore" {
		os.Exit(runRestoreCLI(os.Args[2:], os.Stdout, os.Stderr))
	}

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
		_, _ = fmt.Fprintln(out, "       onzoku restore <bundle.tar.gz> [--data-dir <dir>] [--verify-only] [--allow-key-mismatch]")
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

func runRestoreCLI(args []string, stdout, stderr io.Writer) int {
	var (
		configPath             string
		dataDir                string
		dataAlias              string
		masterKeyFlag          string
		verifyOnly             bool
		allowMasterKeyMismatch bool
	)

	fs := flag.NewFlagSet("onzoku restore", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.StringVar(&configPath, "config", "", "path to JSON config file (default: $ONZOKU_CONFIG, else config.json if present)")
	fs.StringVar(&dataDir, "data-dir", "", "target data directory containing onzoku.db (default: $ONZOKU_DATA, else ./data)")
	fs.StringVar(&dataAlias, "data", "", "alias for --data-dir")
	fs.StringVar(&masterKeyFlag, "master-key", "", "AES master key for fingerprint verification (default: $ONZOKU_MASTER_KEY, config, or <data-dir>/master.key)")
	fs.BoolVar(&verifyOnly, "verify-only", false, "verify bundle checksums, SQLite integrity, and master-key compatibility without modifying any files")
	fs.BoolVar(&allowMasterKeyMismatch, "allow-key-mismatch", false, "proceed with restore even if master-key fingerprint mismatches (stored encrypted secrets will be unreadable)")
	fs.Usage = func() {
		_, _ = fmt.Fprintln(stderr, "Usage: onzoku restore <bundle.tar.gz> [flags]")
		fs.PrintDefaults()
	}

	// Support flags both before and after the positional <bundle.tar.gz> argument.
	reordered := reorderFlagsFirst(args, map[string]bool{
		"config":             true,
		"data-dir":           true,
		"data":               true,
		"master-key":         true,
		"verify-only":        false,
		"allow-key-mismatch": false,
	})
	if err := fs.Parse(reordered); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}

	if fs.NArg() != 1 {
		_, _ = fmt.Fprintln(stderr, "onzoku restore: expected exactly one <bundle.tar.gz> argument")
		fs.Usage()
		return 2
	}
	bundlePath := fs.Arg(0)

	if dataDir == "" {
		dataDir = dataAlias
	}
	loadOpts := config.LoadOptions{
		ConfigPath: configPath,
		DataDir:    dataDir,
	}
	conf, err := config.Load(loadOpts)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "onzoku restore: load config: %v\n", err)
		return 1
	}
	resolvedDataDir := conf.DataDir
	if dataDir != "" {
		resolvedDataDir = dataDir
	}

	masterKeyBytes, err := resolveMasterKeyForRestore(masterKeyFlag, conf.MasterKey, resolvedDataDir)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "onzoku restore: invalid master key: %v\n", err)
		return 1
	}

	res, err := backup.RestoreBundle(context.Background(), bundlePath, backup.RestoreOptions{
		DataDir:                resolvedDataDir,
		MasterKey:              masterKeyBytes,
		VerifyOnly:             verifyOnly,
		AllowMasterKeyMismatch: allowMasterKeyMismatch,
	})
	if res != nil {
		for _, w := range res.Warnings {
			_, _ = fmt.Fprintf(stderr, "WARNING: %s\n", w)
		}
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "onzoku restore: %v\n", err)
		return 1
	}

	if verifyOnly {
		_, _ = fmt.Fprintf(stdout, "Verified backup bundle %s (schema=%s, files=%d, sqlite=ok, master_key=%s)\n",
			bundlePath, res.Manifest.SchemaVersion, res.VerifiedFiles, res.MasterKeyStatus)
		return 0
	}

	_, _ = fmt.Fprintf(stdout, "Restored %s -> %s (schema=%s, master_key=%s)\n",
		bundlePath, res.TargetDBPath, res.Manifest.SchemaVersion, res.MasterKeyStatus)
	if res.ExistingBackupPath != "" {
		_, _ = fmt.Fprintf(stdout, "Previous database backed up to %s\n", res.ExistingBackupPath)
	}
	return 0
}

// resolveMasterKeyForRestore loads an existing master key (from CLI flag,
// config/env, or <dataDir>/master.key) without generating a new key file.
func resolveMasterKeyForRestore(flagKey, configKey, dataDir string) ([]byte, error) {
	raw := strings.TrimSpace(flagKey)
	if raw == "" {
		raw = strings.TrimSpace(configKey)
	}
	if raw == "" && dataDir != "" {
		data, err := os.ReadFile(filepath.Join(dataDir, "master.key"))
		if err == nil {
			raw = strings.TrimSpace(string(data))
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("read %s: %w", filepath.Join(dataDir, "master.key"), err)
		}
	}
	if raw == "" {
		return nil, nil
	}
	switch len(raw) {
	case 16, 24, 32:
		return []byte(raw), nil
	case 64:
		decoded, err := hex.DecodeString(raw)
		if err != nil {
			return nil, fmt.Errorf("master key must be 16, 24, or 32 bytes (or 64 hex chars): %w", err)
		}
		return decoded, nil
	default:
		return nil, fmt.Errorf("master key must be 16, 24, or 32 bytes long (got %d)", len(raw))
	}
}

// reorderFlagsFirst moves known flags ahead of positional arguments so both
// `onzoku restore bundle.tar.gz --verify-only` and
// `onzoku restore --verify-only bundle.tar.gz` parse cleanly with Go's flag package.
func reorderFlagsFirst(args []string, takesValue map[string]bool) []string {
	var flags, positionals []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			positionals = append(positionals, args[i+1:]...)
			break
		}
		if strings.HasPrefix(arg, "-") && arg != "-" {
			flags = append(flags, arg)
			trimmed := strings.TrimLeft(arg, "-")
			if !strings.Contains(trimmed, "=") && takesValue[trimmed] && i+1 < len(args) {
				i++
				flags = append(flags, args[i])
			}
			continue
		}
		positionals = append(positionals, arg)
	}
	return append(flags, positionals...)
}
