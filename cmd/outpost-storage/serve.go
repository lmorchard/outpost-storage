package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/lmorchard/outpost-storage/internal/identity"
	"github.com/lmorchard/outpost-storage/internal/server"
	"github.com/lmorchard/outpost-storage/internal/store"
)

// shutdownGrace is how long in-flight requests get to finish on SIGTERM.
const shutdownGrace = 10 * time.Second

func cmdServe(args []string) int {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	common := &commonFlags{}
	common.bind(fs)
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}

	cfg, code := common.loadConfig()
	if code != exitOK {
		return code
	}

	// Construct the blinder before opening the database: a key that cannot be
	// used is a configuration error, and failing here keeps it out of the
	// "runtime error" bucket.
	blinder, err := identity.NewBlinder(cfg.HMACKey)
	if err != nil {
		fmt.Fprintf(os.Stderr, "config error: %v\n", err)
		return exitConfig
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	st, err := store.Open(ctx, cfg.DBPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "opening database: %v\n", err)
		return exitRuntime
	}
	defer st.Close()

	// Migrations run on every boot. Migrate is idempotent, and a service that
	// starts against a stale schema fails in confusing ways later.
	applied, err := st.Migrate(ctx)
	if err != nil {
		fmt.Fprintf(os.Stderr, "migrating: %v\n", err)
		return exitRuntime
	}
	schemaVersion, err := st.SchemaVersion(ctx)
	if err != nil {
		fmt.Fprintf(os.Stderr, "reading schema version: %v\n", err)
		return exitRuntime
	}

	srv, err := server.New(server.Options{
		Config:        cfg,
		Store:         st,
		Blinder:       blinder,
		Version:       version,
		SchemaVersion: schemaVersion,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "config error: %v\n", err)
		return exitConfig
	}

	httpSrv := &http.Server{
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	// Bind before announcing, so a port conflict is a clean exit rather than a
	// log line followed by silence.
	ln, err := net.Listen("tcp", cfg.Addr)
	if err != nil {
		fmt.Fprintf(os.Stderr, "listening on %s: %v\n", cfg.Addr, err)
		return exitRuntime
	}

	fmt.Fprintf(os.Stderr, "outpost-storage %s listening on %s (schema v%d, %d migration(s) applied)\n",
		version, cfg.Addr, schemaVersion, applied)

	errCh := make(chan error, 1)
	go func() {
		if err := httpSrv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
			return
		}
		errCh <- nil
	}()

	select {
	case err := <-errCh:
		if err != nil {
			fmt.Fprintf(os.Stderr, "server error: %v\n", err)
			return exitRuntime
		}
		return exitOK
	case <-ctx.Done():
	}

	// Graceful drain. A claim write in flight should land rather than be torn
	// down by a container restart.
	fmt.Fprintln(os.Stderr, "shutting down, draining in-flight requests")
	drainCtx, cancel := context.WithTimeout(context.Background(), shutdownGrace)
	defer cancel()

	if err := httpSrv.Shutdown(drainCtx); err != nil {
		fmt.Fprintf(os.Stderr, "shutdown error after drain: %v\n", err)
		_ = httpSrv.Close()
		return exitRuntime
	}
	return exitOK
}
