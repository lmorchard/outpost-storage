// Command outpost-storage serves small per-user keyed state to static web
// outposts. See docs/SPEC.md for the contract and docs/IMPLEMENTATION-v0.md for
// the milestone this command implements.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/lmorchard/outpost-storage/internal/config"
	"github.com/lmorchard/outpost-storage/internal/store"
)

// version is injected at build time via -ldflags.
var version = "dev"

// Exit codes, documented in docs/IMPLEMENTATION-v0.md §3 so operators can branch
// on them in scripts.
const (
	exitOK       = 0
	exitRuntime  = 1
	exitUsage    = 2
	exitConfig   = 3
	exitConflict = 4
)

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	if len(args) == 0 {
		usage(os.Stderr)
		return exitUsage
	}

	switch args[0] {
	case "serve":
		return cmdServe(args[1:])
	case "migrate":
		return cmdMigrate(args[1:])
	case "namespace":
		return cmdNamespace(args[1:])
	case "invite":
		return cmdInvite(args[1:])
	case "version", "-v", "--version":
		fmt.Printf("outpost-storage %s\n", version)
		return exitOK
	case "help", "-h", "--help":
		usage(os.Stdout)
		return exitOK
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n\n", args[0])
		usage(os.Stderr)
		return exitUsage
	}
}

func usage(w *os.File) {
	fmt.Fprint(w, `outpost-storage — per-user keyed state for static outposts

usage: outpost-storage <command> [flags]

commands:
  serve      run the HTTP server
  migrate    apply database migrations and exit
  namespace  add | list | show
  invite     create | list | revoke
  version    print the build version
  help       print this message

Common flags:
  --addr      listen address        (env OUTPOST_STORAGE_ADDR)
  --db        database path         (env OUTPOST_STORAGE_DB)
  --env-file  path to a .env file   (env OUTPOST_STORAGE_ENV_FILE)

The environment variable OUTPOST_STORAGE_HMAC_KEY is required and has no
default. Losing it is data loss, not key loss: stored records are keyed by an
HMAC under it and cannot be recovered without it.
`)
}

// commonFlags is the flag set shared by serve and migrate.
type commonFlags struct {
	addr     string
	db       string
	envFile  string
	logLevel string
}

// bindCommon attaches the shared flags to a FlagSet.
func (c *commonFlags) bind(fs *flag.FlagSet) {
	fs.StringVar(&c.addr, "addr", "", "listen address (env OUTPOST_STORAGE_ADDR)")
	fs.StringVar(&c.db, "db", "", "database path (env OUTPOST_STORAGE_DB)")
	fs.StringVar(&c.envFile, "env-file", "", "path to a .env file (env OUTPOST_STORAGE_ENV_FILE)")
	fs.StringVar(&c.logLevel, "log-level", "", "log level: debug, info, warn, error")
}

// loadConfig resolves configuration and maps failures onto exit codes.
func (c *commonFlags) loadConfig() (*config.Config, int) {
	cfg, err := config.Load(config.Flags{
		Addr:     c.addr,
		DBPath:   c.db,
		EnvFile:  c.envFile,
		LogLevel: c.logLevel,
	})
	if err != nil {
		// A missing or malformed HMAC key is a configuration error, not a crash:
		// it deserves its own exit code so a deploy script can tell it apart
		// from a database that failed to open.
		fmt.Fprintf(os.Stderr, "config error: %v\n", err)
		if errors.Is(err, config.ErrMissingHMACKey) {
			fmt.Fprintln(os.Stderr, "")
			fmt.Fprintln(os.Stderr, "Generate one with: openssl rand -hex 32")
			fmt.Fprintln(os.Stderr, "Store it in the password manager BEFORE the first record is written.")
		}
		return nil, exitConfig
	}
	if err := cfg.Validate(); err != nil {
		fmt.Fprintf(os.Stderr, "config error: %v\n", err)
		return nil, exitConfig
	}
	return cfg, exitOK
}

func cmdMigrate(args []string) int {
	fs := flag.NewFlagSet("migrate", flag.ContinueOnError)
	common := &commonFlags{}
	common.bind(fs)
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}

	cfg, code := common.loadConfig()
	if code != exitOK {
		return code
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	st, err := store.Open(ctx, cfg.DBPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "opening database: %v\n", err)
		return exitRuntime
	}
	defer st.Close()

	applied, err := st.Migrate(ctx)
	if err != nil {
		fmt.Fprintf(os.Stderr, "migrating: %v\n", err)
		return exitRuntime
	}

	current, err := st.SchemaVersion(ctx)
	if err != nil {
		fmt.Fprintf(os.Stderr, "reading schema version: %v\n", err)
		return exitRuntime
	}

	if applied == 0 {
		fmt.Printf("schema up to date at version %d, nothing to apply\n", current)
	} else {
		fmt.Printf("applied %d migration(s); schema now at version %d\n", applied, current)
	}
	return exitOK
}
