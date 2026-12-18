package main

import (
	"context"
	"errors"
	"log"
	"net"
	"net/http"
	"time"
)

// runServeListener starts the HTTP server: graceful-shutdown wiring, TCP
// listen, then blocking serve. On success the startup owner turn is completed.
func runServeListener(d *serveDeps, handler http.Handler) error {
	ctx := d.ctx
	cfg := d.cfg

	// Keep the server-wide WriteTimeout at zero: it is an absolute response
	// deadline and would terminate legitimate SSE and MCP streams. Those
	// handlers retain their own bounded work deadlines.
	if err := d.probeStore(ctx); err != nil {
		return err
	}
	srv := &http.Server{
		Addr: cfg.Server.Addr, Handler: d.admitStoreRequests(handler),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       15 * time.Second,
		IdleTimeout:       120 * time.Second,
		BaseContext:       t421ExactReadServerBaseContext(ctx, d.exactReads || cfg.Storage.Backend == "postgresql"),
	}
	shutdownErr := make(chan error, 1)
	d.runBackground(func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		err := srv.Shutdown(shutdownCtx)
		if err != nil {
			_ = srv.Close()
		}
		shutdownErr <- err
	})

	listener, err := net.Listen("tcp", cfg.Server.Addr)
	if err != nil {
		d.stopBackground()
		return serverTerminalError(
			err, <-shutdownErr, d.exact.reportFailed, d.exact.readFailed,
		)
	}
	log.Printf("phebs %s listening on %s (data: %s)", version, cfg.Server.Addr, cfg.Server.DataDir)
	reportT4013Startup("http_ready")
	d.startup.complete()
	serveErr := srv.Serve(listener)
	// A forced close must not be reported as a clean PostgreSQL stop.
	// Preserve the legacy profile's terminal error policy.
	d.stopBackground()
	shutdown := <-shutdownErr
	terminal := serverTerminalError(serveErr, shutdown, d.exact.reportFailed, d.exact.readFailed)
	if cfg.Storage.Backend == "postgresql" {
		return errors.Join(terminal, shutdown)
	}
	return terminal
}
