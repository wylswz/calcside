// calcside is a multi-tenant Starlark execution sandbox server.
package main

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"calcside/cmd/calcside/internal/config"
	"calcside/cmd/calcside/internal/service/sandbox"
	"calcside/internal/telemetry"
)

func main() {
	if len(os.Args) < 2 || os.Args[1] != "serve" {
		fmt.Fprintln(os.Stderr, "usage: calcside serve [flags]")
		os.Exit(2)
	}
	cfg, err := config.Parse(os.Args[2:])
	if err != nil {
		fmt.Fprintln(os.Stderr, "config:", err)
		os.Exit(2)
	}
	if err := serve(cfg); err != nil {
		slog.Error("fatal", "err", err)
		os.Exit(1)
	}
}

func serve(cfg config.Config) error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	otelProv, err := telemetry.Init(ctx, cfg.OTel)
	if err != nil {
		return err
	}
	defer func() {
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = otelProv.Shutdown(sctx)
	}()

	app, cleanup, err := initializeApp(ctx, cfg)
	if err != nil {
		return err
	}
	defer cleanup()

	// Expiry is a status transition, so it is the API tier's to make.
	expired := make(chan struct{})
	go func() {
		defer close(expired)
		expireLoop(ctx, app.Sandbox, cfg.ReaperInterval)
	}()
	defer func() {
		stop()
		<-expired
	}()

	waitServing := app.startServing(ctx)
	defer func() {
		stop()
		waitServing()
	}()

	// The run dispatcher stops first at shutdown so in-flight handler
	// dispatches drain before audit flush/store close.
	if app.Runs != nil {
		app.Runs.Start()
		defer app.Runs.Stop()
	}

	srv := app.Server
	shutdownDone := make(chan struct{})
	go func() {
		defer close(shutdownDone)
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
	}()
	defer func() {
		stop()
		<-shutdownDone
	}()
	slog.Info("listening", "addr", srv.Addr)
	if err := srv.ListenAndServe(); err != http.ErrServerClosed {
		return err
	}
	return nil
}

// expireLoop sweeps instances whose sliding TTL elapsed. Nodes reclaim
// their own memory after a grace period, but only the API tier can
// record that an instance expired.
func expireLoop(ctx context.Context, svc *sandbox.Service, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-t.C:
			n, err := svc.ExpireDue(ctx, 200)
			if err != nil {
				slog.Error("expire sweep failed", "err", err)
			} else if n > 0 {
				slog.Info("expired instances", "count", n)
			}
		case <-ctx.Done():
			return
		}
	}
}
