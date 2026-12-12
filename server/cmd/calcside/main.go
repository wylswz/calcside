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
	"calcside/internal/observability"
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
	observability.ConfigureDefaultLogger("calcside-api")
	if err := serve(cfg); err != nil {
		slog.Error("fatal", "err", err)
		os.Exit(1)
	}
}

func serve(cfg config.Config) error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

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

	// The run dispatcher and retention worker stop before audit flush/store close.
	if app.Retention != nil {
		app.Retention.Start(ctx)
		defer app.Retention.Stop()
	}
	if app.Runs != nil {
		app.Runs.Start()
		defer app.Runs.Stop()
	}

	srv := app.Server
	internalSrv := app.Internal
	shutdownDone := make(chan struct{})
	go func() {
		defer close(shutdownDone)
		<-ctx.Done()
		// 1. Immediately fail /readyz so ingress stops sending new traffic
		//    and background loops stop placing new work before HTTP drains.
		app.Ready.SetDraining()
		slog.Info("api draining on shutdown")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
		if internalSrv != nil {
			_ = internalSrv.Shutdown(shutdownCtx)
		}
	}()
	defer func() {
		stop()
		<-shutdownDone
	}()

	errCh := make(chan error, 2)
	if internalSrv != nil {
		slog.Info("listening internal", "addr", internalSrv.Addr)
		go func() {
			if err := internalSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
				stop()
				errCh <- fmt.Errorf("internal listener: %w", err)
				return
			}
			errCh <- nil
		}()
	}
	slog.Info("listening", "addr", srv.Addr)
	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		stop()
		return err
	}
	if internalSrv != nil {
		if err := <-errCh; err != nil {
			return err
		}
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
